package mirror

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func makeResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(bytes.NewBufferString(body)),
	}
}

func TestBuildCandidateListDefaultVsCustom(t *testing.T) {
	t.Setenv("OPENFACE_MIRRORS", "")

	// Default primary automatically appends all built-in clearnet HTTPS failover mirrors (excluding Tor .onion).
	def := BuildCandidateList("https://openface.co/", nil)
	wantClearnet := 0
	hasTorMirror := false
	for _, m := range DefaultMirrors {
		if m.Network == "tor" {
			hasTorMirror = true
		} else {
			wantClearnet++
		}
	}
	if !hasTorMirror {
		t.Fatalf("expected a built-in Tor .onion mirror in DefaultMirrors")
	}
	if len(def) != wantClearnet {
		t.Fatalf("expected %d default clearnet candidates, got %d (%v)", wantClearnet, len(def), def)
	}
	if def[0] != "https://openface.co" {
		t.Fatalf("expected primary first, got %q", def[0])
	}
	hasFI, hasCX := false, false
	for _, u := range def {
		if u == "https://openface.fi" {
			hasFI = true
		}
		if u == "https://openface.cx" {
			hasCX = true
		}
	}
	if !hasFI || !hasCX {
		t.Fatalf("expected built-in fallback domains https://openface.fi and https://openface.cx in candidates, got %v", def)
	}
	fiList := BuildCandidateList("https://openface.fi", nil)
	if len(fiList) != wantClearnet || fiList[0] != "https://openface.fi" {
		t.Fatalf("expected https://openface.fi primary to keep full official failover list, got %v", fiList)
	}
	if all := ListMirrors(""); len(all) != len(DefaultMirrors) {
		t.Fatalf("expected ListMirrors to expose all %d mirrors including Tor, got %d", len(DefaultMirrors), len(all))
	}

	// Custom localhost/private mirror must NOT silently append public openface.co mirrors.
	custom := BuildCandidateList("http://127.0.0.1:8080", nil)
	if len(custom) != 1 || custom[0] != "http://127.0.0.1:8080" {
		t.Fatalf("expected strictly custom primary, got %v", custom)
	}

	// Explicit extra mirrors are appended & deduplicated.
	withExtra := BuildCandidateList("http://127.0.0.1:8080", []string{"https://mirror-a.example,http://127.0.0.1:8080/"})
	if len(withExtra) != 2 || withExtra[1] != "https://mirror-a.example" {
		t.Fatalf("unexpected extra list: %v", withExtra)
	}

	// Regional official HTTPS mirrors and trailing-dot official hosts get full official failover.
	for _, official := range []string{
		"https://us.mirror.openface.co",
		"https://nl.mirror.openface.fi",
		"https://openface.co.",
	} {
		list := BuildCandidateList(official, nil)
		if len(list) < wantClearnet || list[0] != official {
			t.Fatalf("expected official mirror %q to get full official Tier-1 failover, got %v", official, list)
		}
	}

	// Cleartext http://openface.co and lookalike domains MUST NOT be treated as official HTTPS gateways.
	for _, nonOfficial := range []string{
		"http://openface.co",
		"http://us.mirror.openface.co",
		"https://evilopenface.co",
	} {
		list := BuildCandidateList(nonOfficial, nil)
		if len(list) != 1 || list[0] != nonOfficial {
			t.Fatalf("SECURITY: expected non-official %q to stay isolated without appending official mirrors, got %v", nonOfficial, list)
		}
	}
}

func TestGetWithFailover(t *testing.T) {
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Host {
			case "down.example":
				return nil, errors.New("connection refused")
			case "bad.example":
				return makeResp(http.StatusBadGateway, "upstream down"), nil
			case "good.example":
				return makeResp(http.StatusOK, "mirror-ok"), nil
			default:
				return makeResp(http.StatusNotFound, "missing"), nil
			}
		}),
	}

	resp, winner, err := GetWithFailover(context.Background(), client,
		[]string{"https://down.example", "https://bad.example", "https://good.example"},
		"/api/v1/stats")
	if err != nil {
		t.Fatalf("GetWithFailover failed: %v", err)
	}
	defer resp.Body.Close()
	if winner != "https://good.example" {
		t.Fatalf("expected winner https://good.example, got %s", winner)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "mirror-ok" {
		t.Fatalf("unexpected body %q", string(body))
	}
}

func TestGetWithFailoverDoesNotMask404(t *testing.T) {
	fallbackCalled := false
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "backup.example" {
				fallbackCalled = true
				return makeResp(http.StatusOK, "should-not-hit"), nil
			}
			return makeResp(http.StatusNotFound, "not found"), nil
		}),
	}

	resp, winner, err := GetWithFailover(context.Background(), client,
		[]string{"https://primary.example", "https://backup.example"},
		"/api/v1/repos/model/missing/repo")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || winner != "https://primary.example" || fallbackCalled {
		t.Fatalf("expected direct 404 from primary without hitting fallback (status=%d winner=%s fallbackCalled=%v)", resp.StatusCode, winner, fallbackCalled)
	}
}

func TestGetWithFailoverOn451And403AndHeaderSubTimeout(t *testing.T) {
	orig := DefaultPerAttemptTimeout
	DefaultPerAttemptTimeout = 60 * time.Millisecond
	t.Cleanup(func() { DefaultPerAttemptTimeout = orig })

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Host {
			case "blocked451.example":
				return makeResp(http.StatusUnavailableForLegalReasons, "censored"), nil
			case "waf403.example":
				return makeResp(http.StatusForbidden, "isp waf block"), nil
			case "blackhole.example":
				<-r.Context().Done()
				return nil, r.Context().Err()
			case "healthy.example":
				return makeResp(http.StatusOK, "rescued-from-mirror"), nil
			default:
				return makeResp(http.StatusNotFound, "missing"), nil
			}
		}),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	start := time.Now()
	resp, winner, err := GetWithFailover(ctx, client,
		[]string{"https://blocked451.example", "https://waf403.example", "https://blackhole.example", "https://healthy.example"},
		"/api/v1/stats")
	if err != nil {
		t.Fatalf("GetWithFailover failed: %v", err)
	}
	defer resp.Body.Close()
	if winner != "https://healthy.example" {
		t.Fatalf("expected https://healthy.example, got %s", winner)
	}
	if time.Since(start) > 1*time.Second {
		t.Fatalf("blackholed mirror consumed too much of caller deadline: %v", time.Since(start))
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "rescued-from-mirror" {
		t.Fatalf("unexpected body: %q", string(body))
	}
}

func TestPostJSONWithFailover(t *testing.T) {
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "primary.example" {
				return makeResp(http.StatusServiceUnavailable, "busy"), nil
			}
			body, _ := io.ReadAll(r.Body)
			if string(body) != `{"ok":true}` {
				t.Fatalf("expected preserved JSON body on failover, got %q", string(body))
			}
			return makeResp(http.StatusOK, "accepted"), nil
		}),
	}

	resp, winner, err := PostJSONWithFailover(context.Background(), client,
		[]string{"https://primary.example", "https://mirror.example"},
		"/api/v1/swarm/heartbeat",
		[]byte(`{"ok":true}`))
	if err != nil {
		t.Fatalf("PostJSONWithFailover failed: %v", err)
	}
	defer resp.Body.Close()
	if winner != "https://mirror.example" || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected mirror winner 200, got %s %d", winner, resp.StatusCode)
	}
}

func TestGetWithFailoverDynamicDeadlineShareProbesFallbackMirrors(t *testing.T) {
	// 1. Verify doctor's 8s deadline shares cleanly across 3 and 7 mirrors even when DefaultPerAttemptTimeout == 8s.
	ctx8s, cancel8s := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel8s()
	share3 := computeAttemptTimeout(ctx8s, 3, false)
	if share3 < 2*time.Second || share3 > 3*time.Second {
		t.Fatalf("expected 8s/3 dynamic share in [2s,3s], got %v", share3)
	}
	share7 := computeAttemptTimeout(ctx8s, 7, false)
	if share7 != minDynamicAttemptTimeout {
		t.Fatalf("expected 8s/7 dynamic share floored at %v, got %v", minDynamicAttemptTimeout, share7)
	}

	// 2. End-to-end: with DefaultPerAttemptTimeout at production 8s and a tight 600ms caller deadline,
	//    blackholed openface.co + openface.fi MUST still time out early and reach openface.cx!
	var tried []string
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			tried = append(tried, r.URL.Host)
			switch r.URL.Host {
			case "openface.co", "openface.fi":
				<-r.Context().Done()
				return nil, r.Context().Err()
			case "openface.cx":
				return makeResp(http.StatusOK, "cx-rescued"), nil
			default:
				return makeResp(http.StatusNotFound, "missing"), nil
			}
		}),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()

	resp, winner, err := GetWithFailover(ctx, client,
		[]string{"https://openface.co", "https://openface.fi", "https://openface.cx"},
		"/api/v1/stats")
	if err != nil {
		t.Fatalf("expected dynamic deadline share to rescue via openface.cx, got err=%v (tried=%v)", err, tried)
	}
	defer resp.Body.Close()
	if winner != "https://openface.cx" {
		t.Fatalf("expected winner https://openface.cx, got %q (tried=%v)", winner, tried)
	}
	if len(tried) != 3 || tried[0] != "openface.co" || tried[1] != "openface.fi" || tried[2] != "openface.cx" {
		t.Fatalf("expected ordered probes [openface.co openface.fi openface.cx], got %v", tried)
	}
}
