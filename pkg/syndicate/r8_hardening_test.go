package syndicate

import (
	"testing"

	"github.com/openface-ai/openface/pkg/manifest"
)

// [R8 Finding 1] Syndicate host checks delegate to fastfetch and reject non-canonical IPv6
// literals like [::ffff:0169.0254.0169.0254] and [::ffff:0127.0.0.1] across NIP-35 WebSeeds,
// trackers, relay URLs, and outbound webhook URLs.
func TestR8_SyndicateRejectsNonCanonicalIPv6AndIPv4Hosts(t *testing.T) {
	badHosts := []string{
		"[::ffff:0169.0254.0169.0254]",
		"::ffff:0169.0254.0169.0254",
		"[::ffff:0127.0.0.1]",
		"::ffff:0127.0.0.1",
		"[::ffff:169.254.169.254]",
		"::ffff:169.254.169.254",
		"[::ffff:7f00:1]",
		"[::1]",
		"0177.0.0.1",
		"2130706433",
		"0xa9fea9fe",
		"127.1",
		"[openface.co]",
		"[1.1.1.1]",
		"khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion",
	}
	for _, h := range badHosts {
		if isPublicHost(h) {
			t.Errorf("SECURITY: syndicate isPublicHost(%q) must be false", h)
		}
	}

	goodHosts := []string{
		"openface.co",
		"1.1.1.1",
		"2001:4860:4860::8888",
		"[2001:4860:4860::8888]",
	}
	for _, h := range goodHosts {
		if !isPublicHost(h) {
			t.Errorf("syndicate isPublicHost(%q) expected true", h)
		}
	}

	for _, u := range []string{
		"https://[::ffff:0169.0254.0169.0254]/ws/",
		"https://[::ffff:0127.0.0.1]/ws/",
		"https://[::ffff:169.254.169.254]/ws/",
		"https://[::ffff:7f00:1]/ws/",
		"https://0xa9fea9fe/ws/",
		"https://127.1/ws/",
	} {
		if isSafePublicWebSeedURL(u) {
			t.Errorf("SECURITY: syndicate isSafePublicWebSeedURL(%q) must be false", u)
		}
	}
	for _, u := range []string{
		"https://[2001:4860:4860::8888]/ws/",
		"https://openface.co/ws/",
		"http://" + manifest.DefaultTorOnionHost + "/ws/",
		"https://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion/ws/",
	} {
		if !isSafePublicWebSeedURL(u) {
			t.Errorf("syndicate isSafePublicWebSeedURL(%q) expected true", u)
		}
	}

	for _, tr := range []string{
		"udp://[::ffff:0169.0254.0169.0254]:6969/announce",
		"https://[::ffff:0169.0254.0169.0254]/announce",
		"udp://[::ffff:0127.0.0.1]:6969/announce",
		"https://[::ffff:0127.0.0.1]/announce",
	} {
		if isSafePublicTrackerURL(tr) {
			t.Errorf("SECURITY: syndicate isSafePublicTrackerURL(%q) must be false", tr)
		}
	}

	// Relay URL validation MUST reject malformed/non-canonical IPv6 and numeric IPv4 literals.
	for _, relay := range []string{
		"wss://[::ffff:0169.0254.0169.0254]/relay",
		"wss://[::ffff:0127.0.0.1]/relay",
		"wss://[::ffff:169.254.169.254]/relay",
		"wss://0xa9fea9fe/relay",
		"wss://onion/relay",
	} {
		if _, err := ValidateRelayURL(relay, false); err == nil {
			t.Errorf("SECURITY: ValidateRelayURL(%q, false) must fail", relay)
		}
	}
	// Even with allowInsecure=true, malformed IPv6 and non-canonical IPv4 literals must fail.
	for _, relay := range []string{
		"ws://[::ffff:0169.0254.0169.0254]/relay",
		"ws://[::ffff:0127.0.0.1]/relay",
		"ws://0xa9fea9fe/relay",
	} {
		if _, err := ValidateRelayURL(relay, true); err == nil {
			t.Errorf("SECURITY: ValidateRelayURL(%q, true) must fail", relay)
		}
	}

	// Outbound webhook URL validation MUST reject malformed/non-canonical IPv6 and numeric IPv4 literals.
	for _, hook := range []string{
		"https://[::ffff:0169.0254.0169.0254]/hook",
		"https://[::ffff:0127.0.0.1]/hook",
		"https://[::ffff:169.254.169.254]/hook",
		"https://0xa9fea9fe/hook",
		"https://onion/hook",
	} {
		if _, err := validateOutboundHTTPSURL(hook, false); err == nil {
			t.Errorf("SECURITY: validateOutboundHTTPSURL(%q, false) must fail", hook)
		}
	}
	for _, hook := range []string{
		"http://[::ffff:0169.0254.0169.0254]/hook",
		"http://[::ffff:0127.0.0.1]/hook",
		"http://0xa9fea9fe/hook",
	} {
		if _, err := validateOutboundHTTPSURL(hook, true); err == nil {
			t.Errorf("SECURITY: validateOutboundHTTPSURL(%q, true) must fail", hook)
		}
	}
}
