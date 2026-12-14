// Package btclient provides lightweight, stdlib-only RPC integrations for pushing
// verified OpenFace .torrent archives directly into existing BitTorrent daemons
// (qBittorrent Web UI API v2 and Transmission JSON-RPC) in paused+recheck mode
// so operators can cross-seed existing weights with zero duplicate disk usage.
package btclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ErrAuth signals an authentication or authorization failure so batch callers can abort
// immediately rather than triggering rate-limit / IP bans on repeated retries.
var ErrAuth = errors.New("btclient: authentication failed")

// AddRequest describes a verified torrent to add to an external BitTorrent client
// pointing at an already-staged local directory.
type AddRequest struct {
	TorrentBytes []byte
	FileName     string // e.g. "<infohash_v2>.torrent"
	SavePath     string // directory containing the torrent's root folder
	InfoHashV1   string // 40-char hex (used for qBittorrent recheck)
	InfoHashV2   string // 64-char hex (fallback hash for v2-only clients)
	Category     string // optional qBittorrent category/label (defaults to "openface")
}

// Client pushes torrents into an external BitTorrent daemon in paused+recheck mode.
type Client interface {
	Name() string
	AddPausedAndRecheck(ctx context.Context, req AddRequest) error
}

func validateBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, errors.New("btclient: invalid RPC URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("btclient: unsupported URL scheme %q (expected http or https)", u.Scheme)
	}
	if u.Host == "" {
		return nil, errors.New("btclient: RPC URL missing host")
	}
	if u.User != nil {
		return nil, errors.New("btclient: do not embed credentials in RPC URL (use --qbt-user/OPENFACE_QBT_PASS or --transmission-user/OPENFACE_TRANSMISSION_PASS)")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("btclient: RPC URL must not contain query parameters or fragments")
	}
	return u, nil
}

func newSafeHTTPClient(jar http.CookieJar, origHost, origScheme string) *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		Jar:     jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("btclient: too many redirects")
			}
			scheme := strings.ToLower(req.URL.Scheme)
			if scheme != "http" && scheme != "https" {
				return fmt.Errorf("btclient: refused redirect to unsupported scheme %q", req.URL.Scheme)
			}
			// Never leak RPC credentials or session cookies across hosts or downgrade HTTPS -> HTTP.
			if !strings.EqualFold(req.URL.Host, origHost) {
				return fmt.Errorf("btclient: refused cross-host redirect to %q", req.URL.Host)
			}
			if origScheme == "https" && scheme != "https" {
				return errors.New("btclient: refused https->http redirect downgrade")
			}
			return nil
		},
	}
}

// QBittorrentClient talks to qBittorrent's Web UI API v2.
type QBittorrentClient struct {
	baseURL      string
	username     string
	password     string
	client       *http.Client
	mu           sync.Mutex
	loggedIn     bool
	pollBackoffs []time.Duration // optional override for tests; defaults to defaultQBitPollBackoffs
}

var defaultQBitPollBackoffs = []time.Duration{
	250 * time.Millisecond,
	500 * time.Millisecond,
	750 * time.Millisecond,
	1000 * time.Millisecond,
}

// NewQBittorrent creates a qBittorrent Web UI API v2 client (e.g. http://127.0.0.1:8080).
func NewQBittorrent(baseURL, username, password string) (*QBittorrentClient, error) {
	u, err := validateBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	jar, _ := cookiejar.New(nil)
	return &QBittorrentClient{
		baseURL:  strings.TrimRight(u.String(), "/"),
		username: username,
		password: password,
		client:   newSafeHTTPClient(jar, u.Host, u.Scheme),
	}, nil
}

func (q *QBittorrentClient) Name() string { return "qBittorrent" }

func (q *QBittorrentClient) login(ctx context.Context) error {
	return q.loginForce(ctx, false)
}

func (q *QBittorrentClient) loginForce(ctx context.Context, force bool) error {
	if q.username == "" && q.password == "" {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.loggedIn && !force {
		return nil
	}
	form := url.Values{}
	form.Set("username", q.username)
	form.Set("password", q.password)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, q.baseURL+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", q.baseURL+"/")
	resp, err := q.client.Do(req)
	if err != nil {
		return fmt.Errorf("qBittorrent login: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	trimmed := strings.TrimSpace(string(body))
	if resp.StatusCode != http.StatusOK || trimmed != "Ok." {
		q.loggedIn = false
		return fmt.Errorf("%w: qBittorrent login failed (HTTP %d): %s", ErrAuth, resp.StatusCode, trimmed)
	}
	q.loggedIn = true
	return nil
}

func (q *QBittorrentClient) buildAddBody(addReq AddRequest) ([]byte, string, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fname := addReq.FileName
	if fname == "" {
		fname = "openface.torrent"
	}
	fw, err := mw.CreateFormFile("torrents", fname)
	if err != nil {
		return nil, "", err
	}
	if _, err := fw.Write(addReq.TorrentBytes); err != nil {
		return nil, "", err
	}
	if addReq.SavePath != "" {
		_ = mw.WriteField("savepath", addReq.SavePath)
	}
	cat := strings.TrimSpace(addReq.Category)
	if cat == "" {
		cat = "openface"
	}
	_ = mw.WriteField("category", cat)
	_ = mw.WriteField("autoTMM", "false")
	// Set both paused (qBit 4.x) and stopped (qBit 5.x) so the torrent never downloads before recheck.
	_ = mw.WriteField("paused", "true")
	_ = mw.WriteField("stopped", "true")
	_ = mw.WriteField("skip_checking", "false")
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), mw.FormDataContentType(), nil
}

// AddPausedAndRecheck uploads the .torrent paused/stopped pointing at req.SavePath
// and triggers a local hash recheck so qBittorrent verifies existing files without re-downloading.
func (q *QBittorrentClient) AddPausedAndRecheck(ctx context.Context, addReq AddRequest) error {
	if len(addReq.TorrentBytes) == 0 {
		return errors.New("btclient: empty torrent bytes")
	}
	if err := q.login(ctx); err != nil {
		return err
	}

	rawBody, contentType, err := q.buildAddBody(addReq)
	if err != nil {
		return err
	}

	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, q.baseURL+"/api/v2/torrents/add", bytes.NewReader(rawBody))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Referer", q.baseURL+"/")
		resp, err := q.client.Do(req)
		if err != nil {
			return fmt.Errorf("qBittorrent torrents/add: %w", err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		trimmed := strings.TrimSpace(string(body))

		if resp.StatusCode == http.StatusForbidden {
			if attempt == 0 && (q.username != "" || q.password != "") {
				if lerr := q.loginForce(ctx, true); lerr != nil {
					return lerr
				}
				continue
			}
			return fmt.Errorf("%w: qBittorrent torrents/add HTTP 403: %s", ErrAuth, trimmed)
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("qBittorrent torrents/add HTTP %d: %s", resp.StatusCode, trimmed)
		}
		if trimmed != "Ok." {
			return fmt.Errorf("qBittorrent torrents/add rejected torrent: %s", trimmed)
		}
		break
	}

	// Poll /api/v2/torrents/info?hashes=<hash> until qBittorrent registers the added torrent,
	// then trigger explicit recheck and surface any RPC errors.
	targetHash := strings.ToLower(strings.TrimSpace(addReq.InfoHashV1))
	if ih2 := strings.ToLower(strings.TrimSpace(addReq.InfoHashV2)); targetHash == "" && len(ih2) >= 40 {
		targetHash = ih2[:40]
	}
	if targetHash != "" {
		if err := q.waitForTorrentRegistered(ctx, targetHash); err != nil {
			return err
		}
		if err := q.recheckTorrent(ctx, targetHash); err != nil {
			return err
		}
	}
	return nil
}

func (q *QBittorrentClient) waitForTorrentRegistered(ctx context.Context, targetHash string) error {
	backoffs := q.pollBackoffs
	if len(backoffs) == 0 {
		backoffs = defaultQBitPollBackoffs
	}
	const maxAttempts = 5
	infoURL := q.baseURL + "/api/v2/torrents/info?hashes=" + url.QueryEscape(targetHash)
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			delay := backoffs[min(attempt-1, len(backoffs)-1)]
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		found, err := q.checkTorrentRegistered(ctx, infoURL)
		if err != nil {
			if errors.Is(err, ErrAuth) {
				return err
			}
			lastErr = err
			continue
		}
		if found {
			return nil
		}
		lastErr = nil
	}
	if lastErr != nil {
		return fmt.Errorf("qBittorrent torrents/info poll failed for %s: %w", targetHash, lastErr)
	}
	return fmt.Errorf("qBittorrent torrent %s not registered after %d polls", targetHash, maxAttempts)
}

func (q *QBittorrentClient) checkTorrentRegistered(ctx context.Context, infoURL string) (bool, error) {
	for authAttempt := 0; authAttempt < 2; authAttempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, infoURL, nil)
		if err != nil {
			return false, err
		}
		req.Header.Set("Referer", q.baseURL+"/")
		resp, err := q.client.Do(req)
		if err != nil {
			return false, err
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusForbidden {
			if authAttempt == 0 && (q.username != "" || q.password != "") {
				if lerr := q.loginForce(ctx, true); lerr != nil {
					return false, lerr
				}
				continue
			}
			return false, fmt.Errorf("%w: qBittorrent torrents/info HTTP 403", ErrAuth)
		}
		if resp.StatusCode != http.StatusOK {
			return false, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		if readErr != nil {
			return false, readErr
		}
		var items []map[string]any
		if err := json.Unmarshal(body, &items); err != nil {
			return false, fmt.Errorf("decode torrents/info: %w", err)
		}
		return len(items) > 0, nil
	}
	return false, fmt.Errorf("qBittorrent torrents/info failed")
}

func (q *QBittorrentClient) recheckTorrent(ctx context.Context, targetHash string) error {
	form := url.Values{}
	form.Set("hashes", targetHash)
	encoded := form.Encode()
	for authAttempt := 0; authAttempt < 2; authAttempt++ {
		rcReq, err := http.NewRequestWithContext(ctx, http.MethodPost, q.baseURL+"/api/v2/torrents/recheck", strings.NewReader(encoded))
		if err != nil {
			return fmt.Errorf("qBittorrent torrents/recheck: %w", err)
		}
		rcReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rcReq.Header.Set("Referer", q.baseURL+"/")
		rcResp, err := q.client.Do(rcReq)
		if err != nil {
			return fmt.Errorf("qBittorrent torrents/recheck: %w", err)
		}
		body, _ := io.ReadAll(io.LimitReader(rcResp.Body, 512))
		rcResp.Body.Close()
		trimmed := strings.TrimSpace(string(body))
		if rcResp.StatusCode == http.StatusForbidden {
			if authAttempt == 0 && (q.username != "" || q.password != "") {
				if lerr := q.loginForce(ctx, true); lerr != nil {
					return lerr
				}
				continue
			}
			return fmt.Errorf("%w: qBittorrent torrents/recheck HTTP 403: %s", ErrAuth, trimmed)
		}
		if rcResp.StatusCode != http.StatusOK {
			return fmt.Errorf("qBittorrent torrents/recheck HTTP %d: %s", rcResp.StatusCode, trimmed)
		}
		return nil
	}
	return fmt.Errorf("qBittorrent torrents/recheck failed")
}

// TransmissionClient talks to Transmission's JSON-RPC endpoint (/transmission/rpc).
type TransmissionClient struct {
	rpcURL    string
	username  string
	password  string
	mu        sync.Mutex
	sessionID string
	client    *http.Client
}

// NewTransmission creates a Transmission RPC client.
// Accepts either a base URL (http://127.0.0.1:9091) or full RPC path (http://127.0.0.1:9091/transmission/rpc).
func NewTransmission(rawURL, username, password string) (*TransmissionClient, error) {
	u, err := validateBaseURL(rawURL)
	if err != nil {
		return nil, err
	}
	rpcURL := strings.TrimRight(u.String(), "/")
	if !strings.HasSuffix(u.Path, "/transmission/rpc") {
		rpcURL += "/transmission/rpc"
	}
	return &TransmissionClient{
		rpcURL:   rpcURL,
		username: username,
		password: password,
		client:   newSafeHTTPClient(nil, u.Host, u.Scheme),
	}, nil
}

func (t *TransmissionClient) Name() string { return "Transmission" }

func (t *TransmissionClient) getSessionID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessionID
}

func (t *TransmissionClient) setSessionID(sid string) {
	t.mu.Lock()
	t.sessionID = sid
	t.mu.Unlock()
}

func (t *TransmissionClient) rpcCall(ctx context.Context, method string, args map[string]any) (map[string]any, error) {
	payload, err := json.Marshal(map[string]any{
		"method":    method,
		"arguments": args,
	})
	if err != nil {
		return nil, err
	}

	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.rpcURL, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if sid := t.getSessionID(); sid != "" {
			req.Header.Set("X-Transmission-Session-Id", sid)
		}
		if t.username != "" || t.password != "" {
			req.SetBasicAuth(t.username, t.password)
		}
		resp, err := t.client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("Transmission %s: %w", method, err)
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			return nil, fmt.Errorf("%w: Transmission %s HTTP %d: %s", ErrAuth, method, resp.StatusCode, strings.TrimSpace(string(body)))
		}
		if resp.StatusCode == http.StatusConflict {
			sid := resp.Header.Get("X-Transmission-Session-Id")
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
			resp.Body.Close()
			if sid == "" {
				return nil, fmt.Errorf("Transmission %s: HTTP 409 missing X-Transmission-Session-Id", method)
			}
			if attempt == 1 {
				return nil, fmt.Errorf("Transmission %s: HTTP 409 rejected X-Transmission-Session-Id after retry", method)
			}
			t.setSessionID(sid)
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("Transmission %s HTTP %d: %s", method, resp.StatusCode, strings.TrimSpace(string(body)))
		}
		var out struct {
			Result    string         `json:"result"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, fmt.Errorf("Transmission %s decode: %w", method, err)
		}
		if out.Result != "success" {
			return nil, fmt.Errorf("Transmission %s failed: %s", method, out.Result)
		}
		return out.Arguments, nil
	}
	return nil, fmt.Errorf("Transmission %s: handshake failed", method)
}

// AddPausedAndRecheck calls Transmission torrent-add (paused: true, download-dir: req.SavePath)
// and immediately triggers torrent-verify on the returned torrent ID (handling both newly added
// and already-present torrent-duplicate responses cleanly).
func (t *TransmissionClient) AddPausedAndRecheck(ctx context.Context, addReq AddRequest) error {
	if len(addReq.TorrentBytes) == 0 {
		return errors.New("btclient: empty torrent bytes")
	}
	args := map[string]any{
		"metainfo": base64.StdEncoding.EncodeToString(addReq.TorrentBytes),
		"paused":   true,
	}
	if addReq.SavePath != "" {
		args["download-dir"] = addReq.SavePath
	}
	res, err := t.rpcCall(ctx, "torrent-add", args)
	if err != nil {
		return err
	}
	var entry map[string]any
	if added, ok := res["torrent-added"].(map[string]any); ok {
		entry = added
	} else if dup, ok := res["torrent-duplicate"].(map[string]any); ok {
		entry = dup
	} else {
		return fmt.Errorf("Transmission torrent-add: response missing torrent-added and torrent-duplicate")
	}
	id := entry["id"]
	if id == nil {
		if hs, ok := entry["hashString"].(string); ok && strings.TrimSpace(hs) != "" {
			id = strings.TrimSpace(hs)
		}
	}
	if id == nil {
		return fmt.Errorf("Transmission torrent-add: response missing torrent id/hashString")
	}
	if _, err := t.rpcCall(ctx, "torrent-verify", map[string]any{
		"ids": []any{id},
	}); err != nil {
		return fmt.Errorf("Transmission torrent-verify: %w", err)
	}
	return nil
}
