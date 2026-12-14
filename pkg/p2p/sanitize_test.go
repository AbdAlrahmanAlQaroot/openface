package p2p

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anacrolix/torrent/metainfo"
)

// M-6: sanitizeMetaInfo, sanitizeMagnetURI, and safeWebSeedRoundTripper must strip untrusted
// root trackers and unsafe/internal/trailing-dot WebSeeds while preserving public HTTPS WebSeeds.
func TestSanitizeMetaInfoStripsUntrustedTrackersAndUnsafeWebSeeds(t *testing.T) {
	mi := &metainfo.MetaInfo{
		Announce: "http://evil-tracker.example/announce",
		AnnounceList: metainfo.AnnounceList{
			{"udp://rogue.example:6969/announce"},
		},
		UrlList: metainfo.UrlList{
			"https://openface.co/ws/model/org/repo/rev/",
			"http://openface.co/ws/model/org/repo/rev/",  // cleartext HTTP rejected
			"https://127.0.0.1:8080/internal/",           // loopback rejected
			"https://169.254.169.254/latest/meta-data/",  // metadata IP rejected
			"https://10.0.0.1/secret/",                   // private RFC1918 rejected
			"https://user:pass@mirror.example/ws/",       // userinfo rejected
			"https://nas.local/ws/",                      // .local rejected
			"https://localhost./ws/",                     // trailing-dot localhost rejected
			"https://metadata.google.internal./ws/",      // trailing-dot .internal rejected
			"file:///etc/passwd",                         // non-HTTP scheme rejected
			"https://huggingface.co/org/repo/resolve/rev/", // public HTTPS kept
		},
	}

	sanitizeMetaInfo(mi)

	if mi.Announce != "" || len(mi.AnnounceList) != 0 {
		t.Fatalf("SECURITY: root announce trackers were not stripped: announce=%q list=%v", mi.Announce, mi.AnnounceList)
	}
	if len(mi.UrlList) != 2 ||
		mi.UrlList[0] != "https://openface.co/ws/model/org/repo/rev/" ||
		mi.UrlList[1] != "https://huggingface.co/org/repo/resolve/rev/" {
		t.Fatalf("unexpected sanitized UrlList: %v", mi.UrlList)
	}

	// sanitizeMagnetURI strips unsafe ws=/tr= params while keeping public HTTPS ws= and UDP trackers.
	rawMag := "magnet:?xt=urn:btmh:1220" + strings.Repeat("a", 64) +
		"&ws=http://169.254.169.254/meta&ws=https://openface.co/ws/a/" +
		"&tr=http://127.0.0.1:9999/announce&tr=udp://tracker.openface.co:6969/announce"
	cleanMag := sanitizeMagnetURI(rawMag)
	if strings.Contains(cleanMag, "169.254.169.254") || strings.Contains(cleanMag, "127.0.0.1") {
		t.Fatalf("SECURITY: sanitizeMagnetURI leaked unsafe ws=/tr=: %s", cleanMag)
	}
	if !strings.Contains(cleanMag, "openface.co") || !strings.Contains(cleanMag, "tracker.openface.co") {
		t.Fatalf("expected safe ws= and tr= preserved in magnet: %s", cleanMag)
	}

	// safeWebSeedRoundTripper refuses cleartext HTTP and private/metadata URLs even on redirect hops.
	rt := safeWebSeedRoundTripper{inner: http.DefaultTransport}
	for _, bad := range []string{"http://openface.co/a", "https://127.0.0.1/a", "https://localhost./a"} {
		if _, err := rt.RoundTrip(httptest.NewRequest(http.MethodGet, bad, nil)); err == nil {
			t.Fatalf("SECURITY: safeWebSeedRoundTripper allowed %s", bad)
		}
	}
}
