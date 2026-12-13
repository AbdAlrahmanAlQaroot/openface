package main

import (
	"strings"
	"testing"
)

func TestParseRawPullTarget(t *testing.T) {
	// Normal HF repo ID -> not raw.
	if tgt, isRaw, err := parseRawPullTarget("Qwen/Qwen3-0.6B-FP8"); isRaw || err != nil || tgt != nil {
		t.Fatalf("expected normal repo ID to return isRaw=false, got tgt=%+v isRaw=%v err=%v", tgt, isRaw, err)
	}

	// Bare 40-char hex v1 infohash.
	ih1 := strings.Repeat("a", 40)
	tgt, isRaw, err := parseRawPullTarget(ih1)
	if !isRaw || err != nil || tgt == nil || tgt.Kind != "infohash_v1" {
		t.Fatalf("expected v1 infohash match, got tgt=%+v isRaw=%v err=%v", tgt, isRaw, err)
	}
	if !strings.Contains(tgt.MagnetURI, "xt=urn:btih:"+ih1) || !strings.Contains(tgt.MagnetURI, "tr=") {
		t.Fatalf("unexpected v1 synthesized magnet: %s", tgt.MagnetURI)
	}

	// Bare 64-char hex v2 infohash.
	ih2 := strings.Repeat("b", 64)
	tgt2, isRaw2, err2 := parseRawPullTarget(strings.ToUpper(ih2))
	if !isRaw2 || err2 != nil || tgt2 == nil || tgt2.Kind != "infohash_v2" {
		t.Fatalf("expected v2 infohash match, got tgt=%+v isRaw=%v err=%v", tgt2, isRaw2, err2)
	}
	if !strings.Contains(tgt2.MagnetURI, "xt=urn:btmh:1220"+ih2) {
		t.Fatalf("unexpected v2 synthesized magnet: %s", tgt2.MagnetURI)
	}

	// Raw magnet URI without trackers gets default trackers appended.
	mag := "magnet:?xt=urn:btmh:1220" + ih2 + "&dn=test"
	tgt3, isRaw3, err3 := parseRawPullTarget(mag)
	if !isRaw3 || err3 != nil || tgt3 == nil || tgt3.Kind != "magnet" {
		t.Fatalf("expected magnet match, got tgt=%+v isRaw=%v err=%v", tgt3, isRaw3, err3)
	}
	if !strings.Contains(tgt3.MagnetURI, "&tr=") {
		t.Fatalf("expected default trackers appended to bare magnet: %s", tgt3.MagnetURI)
	}

	// Invalid magnet without xt topic -> rejected cleanly.
	if _, isRawBad, errBad := parseRawPullTarget("magnet:?dn=missing-xt"); !isRawBad || errBad == nil {
		t.Fatalf("expected error for magnet missing xt, got isRaw=%v err=%v", isRawBad, errBad)
	}

	// Hostile magnet with ws/xs/as/x.pe/private trackers/path-traversal xt -> strictly sanitized!
	hostile := "magnet:?xt=urn:btmh:1220" + ih2 +
		"&dn=evil/../../name%1B%5B31m" +
		"&ws=http://169.254.169.254/latest/meta-data/" +
		"&xs=http://127.0.0.1:8080/evil.torrent" +
		"&as=http://10.0.0.1/secret" +
		"&x.pe=127.0.0.1:6881" +
		"&tr=http://127.0.0.1:9000/announce" +
		"&tr=udp://127.0.0.1:6969/announce" +
		"&tr=udp://169.254.169.254:6969/announce" +
		"&tr=udp://tracker.opentrackr.org:1337/announce#frag"
	tgtSan, isRawSan, errSan := parseRawPullTarget(hostile)
	if !isRawSan || errSan != nil || tgtSan == nil {
		t.Fatalf("expected sanitized magnet to parse, got tgt=%+v err=%v", tgtSan, errSan)
	}
	for _, forbidden := range []string{"ws=", "xs=", "as=", "x.pe=", "169.254.169.254", "127.0.0.1", "10.0.0.1", "#frag", "\x1b"} {
		if strings.Contains(tgtSan.MagnetURI, forbidden) {
			t.Fatalf("sanitized magnet leaked forbidden token %q: %s", forbidden, tgtSan.MagnetURI)
		}
	}
	if !strings.Contains(tgtSan.MagnetURI, "tracker.opentrackr.org") {
		t.Fatalf("expected safe public UDP tracker preserved: %s", tgtSan.MagnetURI)
	}

	// Malformed short/non-hex xt -> rejected by metainfo.ParseMagnetV2Uri!
	if _, isRawShort, errShort := parseRawPullTarget("magnet:?xt=urn:btih:../../../../etc/passwd"); !isRawShort || errShort == nil {
		t.Fatalf("expected path-traversal xt to be rejected, got isRaw=%v err=%v", isRawShort, errShort)
	}

	// pullRawMagnetTarget must fail closed on --verify-hf, --trusted-witnesses, --seed, --catalog-only, --revision
	if err := pullRawMagnetTarget(nil, tgtSan, rawPullOptions{VerifyHF: true}); err == nil {
		t.Fatal("expected raw pull to reject --verify-hf")
	}
	if err := pullRawMagnetTarget(nil, tgtSan, rawPullOptions{TrustedWitnesses: "abcd"}); err == nil {
		t.Fatal("expected raw pull to reject --trusted-witnesses")
	}
	if err := pullRawMagnetTarget(nil, tgtSan, rawPullOptions{ForceSeed: true}); err == nil {
		t.Fatal("expected raw pull to reject --seed")
	}
	if err := pullRawMagnetTarget(nil, tgtSan, rawPullOptions{CatalogOnly: true}); err == nil {
		t.Fatal("expected raw pull to reject --catalog-only")
	}
}
