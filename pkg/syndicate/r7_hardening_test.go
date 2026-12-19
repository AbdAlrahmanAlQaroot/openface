package syndicate

import (
	"testing"

	"github.com/openface-ai/openface/pkg/manifest"
)

// [P2-8] Unified WebSeed .onion validation in pkg/syndicate: reject bare "onion" and invalid
// .onion labels on BOTH https:// and http://, while accepting valid http/https .onion mirrors
// and keeping non-.onion WebSeeds strictly HTTPS.
func TestR7_SyndicateWebSeedOnionValidation(t *testing.T) {
	badURLs := []string{
		"http://onion/ws/",
		"https://onion/ws/",
		"https://onion./ws/",
		"http://.onion/ws/",
		"https://.onion/ws/",
		"http://..onion/ws/",
		"https://..onion/ws/",
		"http://-bad.onion/ws/",
		"https://-bad.onion/ws/",
		"http://bad-.onion/ws/",
		"https://bad-.onion/ws/",
		"http://bad_host.onion/ws/",
		"https://bad_host.onion/ws/",
		"http://openface.co/ws/",
		"http://127.0.0.1/ws/",
		"https://169.254.169.254/latest/meta-data/",
	}
	for _, u := range badURLs {
		if isSafePublicWebSeedURL(u) {
			t.Errorf("SECURITY: syndicate isSafePublicWebSeedURL(%q) must be false", u)
		}
	}

	goodURLs := []string{
		"http://" + manifest.DefaultTorOnionHost + "/ws/",
		"http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion/ws/",
		"https://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion/ws/",
		"https://openface.co/ws/",
	}
	for _, u := range goodURLs {
		if !isSafePublicWebSeedURL(u) {
			t.Errorf("syndicate isSafePublicWebSeedURL(%q) expected true", u)
		}
	}
}
