package btclient

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestQBittorrentAddPausedAndRecheck(t *testing.T) {
	var gotLogin, gotAdd, gotRecheck bool
	var gotSavePath, gotPaused, gotStopped, gotSkipChecking, gotCategory, gotRecheckHash string
	var gotTorrentBytes []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			_ = r.ParseForm()
			if r.FormValue("username") != "admin" || r.FormValue("password") != "secret123" {
				http.Error(w, "Fails.", http.StatusOK)
				return
			}
			gotLogin = true
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "test-sid", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/add":
			c, err := r.Cookie("SID")
			if err != nil || c.Value != "test-sid" {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			mr, err := r.MultipartReader()
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			for {
				p, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatalf("NextPart: %v", err)
				}
				raw, _ := io.ReadAll(p)
				switch p.FormName() {
				case "torrents":
					gotTorrentBytes = raw
				case "savepath":
					gotSavePath = string(raw)
				case "paused":
					gotPaused = string(raw)
				case "stopped":
					gotStopped = string(raw)
				case "skip_checking":
					gotSkipChecking = string(raw)
				case "category":
					gotCategory = string(raw)
				}
			}
			gotAdd = true
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/recheck":
			_ = r.ParseForm()
			gotRecheckHash = r.FormValue("hashes")
			gotRecheck = true
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := NewQBittorrent(srv.URL, "admin", "secret123")
	if err != nil {
		t.Fatal(err)
	}
	wantBytes := []byte("d4:infod4:name4:teste")
	err = client.AddPausedAndRecheck(context.Background(), AddRequest{
		TorrentBytes: wantBytes,
		FileName:     "demo.torrent",
		SavePath:     "/mnt/nas/cross-seed",
		InfoHashV1:   "0123456789abcdef0123456789abcdef01234567",
	})
	if err != nil {
		t.Fatalf("AddPausedAndRecheck failed: %v", err)
	}
	if !gotLogin || !gotAdd || !gotRecheck {
		t.Fatalf("expected login=%v add=%v recheck=%v to all be true", gotLogin, gotAdd, gotRecheck)
	}
	if string(gotTorrentBytes) != string(wantBytes) {
		t.Fatalf("torrent bytes mismatch")
	}
	if gotSavePath != "/mnt/nas/cross-seed" || gotPaused != "true" || gotStopped != "true" || gotSkipChecking != "false" || gotCategory != "openface" {
		t.Fatalf("unexpected qBit add fields: save=%q paused=%q stopped=%q skip=%q cat=%q",
			gotSavePath, gotPaused, gotStopped, gotSkipChecking, gotCategory)
	}
	if gotRecheckHash != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("unexpected recheck hash %q", gotRecheckHash)
	}
}

func TestTransmissionSessionHandshakeAddAndVerify(t *testing.T) {
	var gotAdd, gotVerify bool
	var gotDir string
	var gotPaused bool
	var gotMetainfo string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/transmission/rpc" {
			http.NotFound(w, r)
			return
		}
		user, pass, ok := r.BasicAuth()
		if !ok || user != "tr" || pass != "pw" {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("X-Transmission-Session-Id") != "sess-42" {
			w.Header().Set("X-Transmission-Session-Id", "sess-42")
			w.WriteHeader(http.StatusConflict)
			return
		}
		var req struct {
			Method    string         `json:"method"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch req.Method {
		case "torrent-add":
			gotAdd = true
			gotDir, _ = req.Arguments["download-dir"].(string)
			gotPaused, _ = req.Arguments["paused"].(bool)
			gotMetainfo, _ = req.Arguments["metainfo"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": "success",
				"arguments": map[string]any{
					"torrent-added": map[string]any{"id": 7, "name": "demo"},
				},
			})
		case "torrent-verify":
			gotVerify = true
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{}})
		default:
			http.Error(w, "unknown method", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	client, err := NewTransmission(srv.URL, "tr", "pw")
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte("dummy-torrent-payload")
	if err := client.AddPausedAndRecheck(context.Background(), AddRequest{
		TorrentBytes: raw,
		SavePath:     "/data/cross-seed",
	}); err != nil {
		t.Fatalf("Transmission AddPausedAndRecheck failed: %v", err)
	}
	if !gotAdd || !gotVerify {
		t.Fatalf("expected add=%v and verify=%v", gotAdd, gotVerify)
	}
	if gotDir != "/data/cross-seed" || !gotPaused || gotMetainfo != base64.StdEncoding.EncodeToString(raw) {
		t.Fatalf("unexpected Transmission args: dir=%q paused=%v", gotDir, gotPaused)
	}
}

func TestValidateBaseURLRejectsNonHTTP(t *testing.T) {
	for _, bad := range []string{
		"", "file:///etc/passwd", "ftp://127.0.0.1:8080", "http://",
		"http://user:secretpass@127.0.0.1:8080", "http://127.0.0.1:8080?foo=bar", "http://127.0.0.1:8080#frag",
	} {
		_, err := NewQBittorrent(bad, "", "")
		if err == nil {
			t.Fatalf("expected error for invalid URL %q", bad)
		}
		if strings.Contains(err.Error(), "secretpass") {
			t.Fatalf("error leaked URL password: %v", err)
		}
	}
	// Verify cross-host redirects are refused so credentials never leak.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("Ok."))
	}))
	defer other.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/api/v2/auth/login", http.StatusFound)
	}))
	defer redir.Close()
	q, err := NewQBittorrent(redir.URL, "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	if err := q.AddPausedAndRecheck(context.Background(), AddRequest{TorrentBytes: []byte("x")}); err == nil || !strings.Contains(err.Error(), "cross-host") {
		t.Fatalf("expected cross-host redirect block, got %v", err)
	}
}

func TestQBittorrentRejectsHTTP200FailsAndReloginsOn403(t *testing.T) {
	// 1. HTTP 200 with "Fails." must return an error, never silent success.
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/torrents/add" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("Fails."))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Ok."))
	}))
	defer failSrv.Close()

	qFail, err := NewQBittorrent(failSrv.URL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := qFail.AddPausedAndRecheck(context.Background(), AddRequest{TorrentBytes: []byte("x")}); err == nil || !strings.Contains(err.Error(), "Fails.") {
		t.Fatalf("expected HTTP 200 Fails. to return error, got %v", err)
	}

	// 2. Expired cookie (HTTP 403 on torrents/add) triggers single re-login and succeeds.
	logins := 0
	adds := 0
	reloginSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			logins++
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/add":
			adds++
			if adds == 1 {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte("Ok."))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer reloginSrv.Close()

	qRelogin, err := NewQBittorrent(reloginSrv.URL, "admin", "pw")
	if err != nil {
		t.Fatal(err)
	}
	if err := qRelogin.AddPausedAndRecheck(context.Background(), AddRequest{TorrentBytes: []byte("x")}); err != nil {
		t.Fatalf("expected 403 re-login retry to succeed, got %v", err)
	}
	if logins != 2 || adds != 2 {
		t.Fatalf("expected 2 logins and 2 add attempts, got logins=%d adds=%d", logins, adds)
	}
}
