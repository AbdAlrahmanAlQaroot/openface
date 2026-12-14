package btclient

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type handlerRoundTripper http.HandlerFunc

func (h handlerRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	h(rec, r)
	resp := rec.Result()
	resp.Request = r
	return resp, nil
}

func TestQBittorrentAddPausedAndRecheck(t *testing.T) {
	var gotLogin, gotAdd, gotRecheck bool
	var infoPolls int
	var gotSavePath, gotPaused, gotStopped, gotSkipChecking, gotCategory, gotRecheckHash string
	var gotTorrentBytes []byte

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		case "/api/v2/torrents/info":
			infoPolls++
			if infoPolls < 3 {
				_, _ = w.Write([]byte("[]"))
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"hash": r.URL.Query().Get("hashes")},
			})
		case "/api/v2/torrents/recheck":
			if infoPolls < 3 {
				t.Errorf("recheck called before torrent registered via torrents/info")
			}
			_ = r.ParseForm()
			gotRecheckHash = r.FormValue("hashes")
			gotRecheck = true
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	})

	client, err := NewQBittorrent("http://qbit.local:8080", "admin", "secret123")
	if err != nil {
		t.Fatal(err)
	}
	client.client.Transport = handlerRoundTripper(handler)
	client.pollBackoffs = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond}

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
	if !gotLogin || !gotAdd || !gotRecheck || infoPolls != 3 {
		t.Fatalf("expected login=%v add=%v recheck=%v infoPolls=%d", gotLogin, gotAdd, gotRecheck, infoPolls)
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

func TestQBittorrentPollTimeoutAndRecheckError(t *testing.T) {
	// 1. Torrent never appears in torrents/info -> returns error after 5 polls.
	var polls int
	neverClient, err := NewQBittorrent("http://qbit.local:8080", "", "")
	if err != nil {
		t.Fatal(err)
	}
	neverClient.pollBackoffs = []time.Duration{time.Millisecond}
	neverClient.client.Transport = handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/add":
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			polls++
			_, _ = w.Write([]byte("[]"))
		default:
			http.NotFound(w, r)
		}
	})
	if err := neverClient.AddPausedAndRecheck(context.Background(), AddRequest{
		TorrentBytes: []byte("x"),
		InfoHashV1:   strings.Repeat("a", 40),
	}); err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("expected not-registered error, got %v", err)
	}
	if polls != 5 {
		t.Fatalf("expected 5 polls, got %d", polls)
	}

	// 2. Recheck returns HTTP 500 -> propagated as error.
	errClient, err := NewQBittorrent("http://qbit.local:8080", "", "")
	if err != nil {
		t.Fatal(err)
	}
	errClient.pollBackoffs = []time.Duration{time.Millisecond}
	errClient.client.Transport = handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/add":
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			_, _ = w.Write([]byte(`[{"hash":"aaaa"}]`))
		case "/api/v2/torrents/recheck":
			http.Error(w, "recheck boom", http.StatusInternalServerError)
		}
	})
	if err := errClient.AddPausedAndRecheck(context.Background(), AddRequest{
		TorrentBytes: []byte("x"),
		InfoHashV1:   strings.Repeat("a", 40),
	}); err == nil || !strings.Contains(err.Error(), "recheck") {
		t.Fatalf("expected recheck HTTP 500 error, got %v", err)
	}
}

func TestTransmissionSessionHandshakeAddDuplicateAndVerifyErrors(t *testing.T) {
	var gotAdd, gotVerify bool
	var gotDir string
	var gotPaused bool
	var gotMetainfo string
	var verifiedIDs []any
	mode := "added"

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			switch mode {
			case "added":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"result": "success",
					"arguments": map[string]any{
						"torrent-added": map[string]any{"id": 7, "name": "demo"},
					},
				})
			case "duplicate":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"result": "success",
					"arguments": map[string]any{
						"torrent-duplicate": map[string]any{"id": 9, "hashString": "abc123"},
					},
				})
			case "duplicate-hash-only":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"result": "success",
					"arguments": map[string]any{
						"torrent-duplicate": map[string]any{"hashString": "hash-only-99"},
					},
				})
			case "verify-fail":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"result": "success",
					"arguments": map[string]any{
						"torrent-added": map[string]any{"id": 11},
					},
				})
			}
		case "torrent-verify":
			gotVerify = true
			if ids, ok := req.Arguments["ids"].([]any); ok {
				verifiedIDs = ids
			}
			if mode == "verify-fail" {
				_ = json.NewEncoder(w).Encode(map[string]any{"result": "invalid argument", "arguments": map[string]any{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{}})
		default:
			http.Error(w, "unknown method", http.StatusBadRequest)
		}
	})

	client, err := NewTransmission("http://tr.local:9091", "tr", "pw")
	if err != nil {
		t.Fatal(err)
	}
	client.client.Transport = handlerRoundTripper(handler)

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

	// Duplicate response triggers verify cleanly using duplicate id.
	mode = "duplicate"
	verifiedIDs = nil
	if err := client.AddPausedAndRecheck(context.Background(), AddRequest{TorrentBytes: raw}); err != nil {
		t.Fatalf("expected torrent-duplicate to succeed cleanly, got %v", err)
	}
	if len(verifiedIDs) != 1 || verifiedIDs[0] != float64(9) {
		t.Fatalf("expected duplicate id 9 verified, got %#v", verifiedIDs)
	}

	// Duplicate with hashString fallback.
	mode = "duplicate-hash-only"
	verifiedIDs = nil
	if err := client.AddPausedAndRecheck(context.Background(), AddRequest{TorrentBytes: raw}); err != nil {
		t.Fatalf("expected duplicate hashString fallback to succeed, got %v", err)
	}
	if len(verifiedIDs) != 1 || verifiedIDs[0] != "hash-only-99" {
		t.Fatalf("expected hashString verified, got %#v", verifiedIDs)
	}

	// torrent-verify failure MUST propagate as error!
	mode = "verify-fail"
	if err := client.AddPausedAndRecheck(context.Background(), AddRequest{TorrentBytes: raw}); err == nil || !strings.Contains(err.Error(), "torrent-verify") {
		t.Fatalf("expected torrent-verify error to propagate, got %v", err)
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
	q, err := NewQBittorrent("http://redir.local:8080", "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	q.client.Transport = handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://evil.other:8080/api/v2/auth/login", http.StatusFound)
	})
	if err := q.AddPausedAndRecheck(context.Background(), AddRequest{TorrentBytes: []byte("x")}); err == nil || !strings.Contains(err.Error(), "cross-host") {
		t.Fatalf("expected cross-host redirect block, got %v", err)
	}
}

func TestQBittorrentRejectsHTTP200FailsAndReloginsOn403(t *testing.T) {
	// 1. HTTP 200 with "Fails." must return an error, never silent success.
	qFail, err := NewQBittorrent("http://qbit.local:8080", "", "")
	if err != nil {
		t.Fatal(err)
	}
	qFail.client.Transport = handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/torrents/add" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("Fails."))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Ok."))
	})
	if err := qFail.AddPausedAndRecheck(context.Background(), AddRequest{TorrentBytes: []byte("x")}); err == nil || !strings.Contains(err.Error(), "Fails.") {
		t.Fatalf("expected HTTP 200 Fails. to return error, got %v", err)
	}

	// 2. Expired cookie (HTTP 403 on torrents/add) triggers single re-login and succeeds.
	var logins, adds atomic.Int32
	qRelogin, err := NewQBittorrent("http://qbit.local:8080", "admin", "pw")
	if err != nil {
		t.Fatal(err)
	}
	qRelogin.client.Transport = handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			logins.Add(1)
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/add":
			if adds.Add(1) == 1 {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte("Ok."))
		default:
			w.WriteHeader(http.StatusOK)
		}
	})
	if err := qRelogin.AddPausedAndRecheck(context.Background(), AddRequest{TorrentBytes: []byte("x")}); err != nil {
		t.Fatalf("expected 403 re-login retry to succeed, got %v", err)
	}
	if logins.Load() != 2 || adds.Load() != 2 {
		t.Fatalf("expected 2 logins and 2 add attempts, got logins=%d adds=%d", logins.Load(), adds.Load())
	}
}

func TestClientsConcurrentRaceSafety(t *testing.T) {
	q, err := NewQBittorrent("http://qbit.local:8080", "admin", "pw")
	if err != nil {
		t.Fatal(err)
	}
	q.pollBackoffs = []time.Duration{time.Millisecond}
	q.client.Transport = handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login", "/api/v2/torrents/add":
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			_, _ = w.Write([]byte(`[{"hash":"aaaa"}]`))
		case "/api/v2/torrents/recheck":
			w.WriteHeader(http.StatusOK)
		}
	})

	tr, err := NewTransmission("http://tr.local:9091", "tr", "pw")
	if err != nil {
		t.Fatal(err)
	}
	tr.client.Transport = handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Transmission-Session-Id") != "sess-race" {
			w.Header().Set("X-Transmission-Session-Id", "sess-race")
			w.WriteHeader(http.StatusConflict)
			return
		}
		var req struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Method == "torrent-add" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result":    "success",
				"arguments": map[string]any{"torrent-added": map[string]any{"id": 1}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{}})
	})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := q.AddPausedAndRecheck(context.Background(), AddRequest{
				TorrentBytes: []byte("t"),
				InfoHashV1:   strings.Repeat("a", 40),
			}); err != nil {
				t.Errorf("concurrent qbit error: %v", err)
			}
		}()
		go func() {
			defer wg.Done()
			if err := tr.AddPausedAndRecheck(context.Background(), AddRequest{
				TorrentBytes: []byte("t"),
			}); err != nil {
				t.Errorf("concurrent transmission error: %v", err)
			}
		}()
	}
	wg.Wait()
}
