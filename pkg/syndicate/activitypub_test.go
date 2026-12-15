package syndicate

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

func TestActivityPubWebFingerAndActorDocument(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(ed25519.PublicKey(pub))
	if err != nil {
		t.Fatal(err)
	}
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}))

	privDER, err := x509.MarshalPKCS8PrivateKey(ed25519.PrivateKey(priv))
	if err != nil {
		t.Fatal(err)
	}
	privPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER}))

	cfg := ActivityPubConfig{
		Domain:       "openface.co",
		BaseURL:      "https://openface.co",
		PublicKeyPEM: pubPEM,
	}

	// Case-insensitive WebFinger match.
	rawWF, ok, err := BuildWebFinger(cfg, "ACCT:Archive@OPENFACE.CO")
	if err != nil || !ok {
		t.Fatalf("BuildWebFinger failed: ok=%v err=%v", ok, err)
	}
	var wf struct {
		Subject string `json:"subject"`
		Links   []struct {
			Rel  string `json:"rel"`
			Type string `json:"type"`
			Href string `json:"href"`
		} `json:"links"`
	}
	if err := json.Unmarshal(rawWF, &wf); err != nil {
		t.Fatalf("unmarshal webfinger: %v", err)
	}
	if wf.Subject != "acct:archive@openface.co" {
		t.Fatalf("unexpected subject %q", wf.Subject)
	}
	foundSelf := false
	for _, l := range wf.Links {
		if l.Rel == "self" && l.Type == "application/activity+json" && l.Href == "https://openface.co/ap/actor" {
			foundSelf = true
		}
	}
	if !foundSelf {
		t.Fatalf("missing self link to /ap/actor in WebFinger: %s", string(rawWF))
	}

	// Unknown user must return found=false without error.
	if _, ok, err := BuildWebFinger(cfg, "acct:nobody@openface.co"); err != nil || ok {
		t.Fatalf("expected unknown resource to return found=false, got ok=%v err=%v", ok, err)
	}

	// Actor document contains Service fields + publicKey.
	rawActor, err := BuildActorDocument(cfg)
	if err != nil {
		t.Fatalf("BuildActorDocument: %v", err)
	}
	var actor map[string]any
	if err := json.Unmarshal(rawActor, &actor); err != nil {
		t.Fatalf("unmarshal actor: %v", err)
	}
	if actor["type"] != "Service" || actor["id"] != "https://openface.co/ap/actor" ||
		actor["preferredUsername"] != "archive" || actor["outbox"] != "https://openface.co/ap/outbox" ||
		actor["inbox"] != "https://openface.co/ap/inbox" {
		t.Fatalf("unexpected actor fields: %+v", actor)
	}
	pkObj, ok := actor["publicKey"].(map[string]any)
	if !ok || pkObj["id"] != "https://openface.co/ap/actor#main-key" || pkObj["publicKeyPem"] != strings.TrimSpace(pubPEM) {
		t.Fatalf("unexpected actor publicKey: %+v", actor["publicKey"])
	}

	// SECURITY: Private key PEM MUST be rejected so keys can never leak into public actor JSON!
	badCfg := cfg
	badCfg.PublicKeyPEM = privPEM
	if _, err := BuildActorDocument(badCfg); err == nil {
		t.Fatal("SECURITY: BuildActorDocument accepted a PRIVATE KEY PEM")
	}

	// Read-only inbox rejects unsolicited POST cleanly.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/ap/inbox", strings.NewReader(`{"type":"Create"}`))
	HandleActivityPubReadOnlyInbox(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 Method Not Allowed from read-only inbox, got %d", rec.Code)
	}
}

func TestActivityPubOutboxFiltersAndHTMLEscapes(t *testing.T) {
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}

	// Tier-0 entry with hostile XSS payloads in Summary, Subset, and javascript: MagnetURI.
	tier0 := makeSignedCatalogEntry(t, "model", "Qwen/Qwen3-32B", `q4"><script>alert(1)</script>`, "rev1", 0, catalog.UpstreamAlive, priv)
	tier0.Manifest.Summary = `<img src=x onerror=alert(1)> & "fast" weights`
	tier0.Manifest.MagnetURI = `javascript:alert(1)`
	// Re-sign after modifying Subset/MagnetURI/Summary.
	tier0.Manifest.Attestations = nil
	if err := tier0.Manifest.Sign("openface-witness-test", priv); err != nil {
		t.Fatal(err)
	}

	// Tier-2 RESCUED entry MUST be included!
	rescued := makeSignedCatalogEntry(t, "dataset", "Lab/Deleted-DS", "", "rev2", 2, catalog.UpstreamDeleted, priv)

	// Tier-2 alive (non-Tier-0, non-RESCUED) MUST be excluded!
	tier2Alive := makeSignedCatalogEntry(t, "model", "Other/Tier2-Alive", "", "rev3", 2, catalog.UpstreamAlive, priv)

	cfg := ActivityPubConfig{
		Domain:         "openface.co",
		BaseURL:        "https://openface.co",
		MaxOutboxItems: 10,
	}

	// Page 0 -> OrderedCollection root.
	rootRaw, err := BuildOutboxCollection(cfg, []catalog.Entry{tier0, rescued, tier2Alive}, 0)
	if err != nil {
		t.Fatalf("BuildOutboxCollection(0): %v", err)
	}
	var root map[string]any
	if err := json.Unmarshal(rootRaw, &root); err != nil {
		t.Fatal(err)
	}
	if root["type"] != "OrderedCollection" || int(root["totalItems"].(float64)) != 2 {
		t.Fatalf("expected OrderedCollection with totalItems=2, got %s", string(rootRaw))
	}

	// Page 1 -> OrderedCollectionPage with Create -> Note items.
	pageRaw, err := BuildOutboxCollection(cfg, []catalog.Entry{tier0, rescued, tier2Alive}, 1)
	if err != nil {
		t.Fatalf("BuildOutboxCollection(1): %v", err)
	}
	var page struct {
		Type         string `json:"type"`
		TotalItems   int    `json:"totalItems"`
		OrderedItems []struct {
			Type   string `json:"type"`
			Object struct {
				Type    string `json:"type"`
				Content string `json:"content"`
			} `json:"object"`
		} `json:"orderedItems"`
	}
	if err := json.Unmarshal(pageRaw, &page); err != nil {
		t.Fatalf("unmarshal outbox page: %v", err)
	}
	if page.Type != "OrderedCollectionPage" || len(page.OrderedItems) != 2 {
		t.Fatalf("expected 2 Create activities, got type=%s count=%d", page.Type, len(page.OrderedItems))
	}

	joinedContent := ""
	for _, it := range page.OrderedItems {
		if it.Type != "Create" || it.Object.Type != "Note" {
			t.Fatalf("unexpected activity/object types: %s -> %s", it.Type, it.Object.Type)
		}
		c := it.Object.Content
		joinedContent += c
		// SECURITY: zero raw/unescaped HTML injection tags or attribute breakouts!
		if strings.Contains(c, "<script>") || strings.Contains(c, "<img ") || strings.Contains(c, `q4">`) || strings.Contains(c, "javascript:") {
			t.Fatalf("SECURITY: unescaped HTML injection found in ActivityPub Note content: %s", c)
		}
		if !strings.Contains(c, "#<span>OpenFace</span>") || !strings.Contains(c, "#<span>OpenSourceAI</span>") {
			t.Fatalf("missing required hashtags in ActivityPub Note: %s", c)
		}
		if !strings.Contains(c, "magnet:?") {
			t.Fatalf("missing magnet URI in ActivityPub Note: %s", c)
		}
	}
	if !strings.Contains(joinedContent, "&lt;script&gt;alert(1)&lt;/script&gt;") ||
		!strings.Contains(joinedContent, "&lt;img src=x onerror=alert(1)&gt;") {
		t.Fatalf("expected HTML-escaped script/img tags in Note content: %s", joinedContent)
	}
	if !strings.Contains(joinedContent, "RESCUED Archive") {
		t.Fatalf("expected RESCUED badge in Note content: %s", joinedContent)
	}
	if strings.Contains(joinedContent, "Tier2-Alive") {
		t.Fatalf("expected non-Tier0 non-RESCUED archive to be excluded from outbox")
	}

	// Pagination check (MaxOutboxItems = 1 across 2 eligible items -> page 1 has next, page 2 has prev).
	pagedCfg := cfg
	pagedCfg.MaxOutboxItems = 1
	p1Raw, err := BuildOutboxCollection(pagedCfg, []catalog.Entry{tier0, rescued, tier2Alive}, 1)
	if err != nil {
		t.Fatal(err)
	}
	var p1 map[string]any
	_ = json.Unmarshal(p1Raw, &p1)
	if p1["next"] != "https://openface.co/ap/outbox?page=2" || p1["prev"] != nil {
		t.Fatalf("unexpected page 1 links: %+v", p1)
	}
	p2Raw, err := BuildOutboxCollection(pagedCfg, []catalog.Entry{tier0, rescued, tier2Alive}, 2)
	if err != nil {
		t.Fatal(err)
	}
	var p2 map[string]any
	_ = json.Unmarshal(p2Raw, &p2)
	if p2["prev"] != "https://openface.co/ap/outbox?page=1" || p2["next"] != nil {
		t.Fatalf("unexpected page 2 links: %+v", p2)
	}
}

func TestActivityPubMultiBlockPEMPrivateKeyLeakRejectedAndOutboxOverflowSafe(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(ed25519.PublicKey(pub))
	if err != nil {
		t.Fatal(err)
	}
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}))
	privDER, err := x509.MarshalPKCS8PrivateKey(ed25519.PrivateKey(priv))
	if err != nil {
		t.Fatal(err)
	}
	privPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER}))

	// 1. Concatenated PUBLIC KEY + PRIVATE KEY PEM MUST be rejected!
	concatPEM := pubPEM + "\n" + privPEM
	if _, err := ValidatePublicKeyPEM(concatPEM); err == nil {
		t.Fatal("SECURITY: ValidatePublicKeyPEM accepted concatenated PUBLIC + PRIVATE KEY PEM")
	}
	if _, err := BuildActorDocument(ActivityPubConfig{
		Domain:       "openface.co",
		BaseURL:      "https://openface.co",
		PublicKeyPEM: concatPEM,
	}); err == nil {
		t.Fatal("SECURITY: BuildActorDocument accepted concatenated PUBLIC + PRIVATE KEY PEM")
	}

	// 2. Trailing data / duplicate PUBLIC KEY block / invalid DER / private comment MUST be rejected!
	for _, bad := range []struct {
		name string
		pem  string
	}{
		{"two_public_blocks", pubPEM + "\n" + pubPEM},
		{"trailing_garbage", pubPEM + "\nextra-trailing-text"},
		{"lowercase_private_comment", "private note\n" + pubPEM},
		{"corrupt_der_bytes", string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: []byte("not-valid-der")}))},
		{"pem_headers", string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Headers: map[string]string{"Proc-Type": "4,ENCRYPTED"}, Bytes: pubDER}))},
	} {
		if _, err := ValidatePublicKeyPEM(bad.pem); err == nil {
			t.Errorf("SECURITY: ValidatePublicKeyPEM(%s) accepted invalid PEM", bad.name)
		}
	}

	// 3. Valid PKCS#1 RSA PUBLIC KEY and PKIX PUBLIC KEY both validate and re-encode canonically.
	rsaPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkcs1PEM := string(pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PUBLIC KEY",
		Bytes: x509.MarshalPKCS1PublicKey(&rsaPriv.PublicKey),
	}))
	canonRSA, err := ValidatePublicKeyPEM("\n  " + pkcs1PEM + "  \n")
	if err != nil || !strings.HasPrefix(canonRSA, "-----BEGIN RSA PUBLIC KEY-----") {
		t.Fatalf("expected valid PKCS#1 RSA PUBLIC KEY to succeed, got canon=%q err=%v", canonRSA, err)
	}

	// 4. Outbox integer overflow safety: page = math.MaxInt/50 + 2 and math.MaxInt MUST NOT panic!
	entry := makeSignedCatalogEntry(t, "model", "Qwen/Overflow-Safe", "", "rev1", 0, catalog.UpstreamAlive, priv)
	cfg := ActivityPubConfig{
		Domain:         "openface.co",
		BaseURL:        "https://openface.co",
		MaxOutboxItems: 50,
	}
	for _, hugePage := range []int{math.MaxInt/50 + 2, math.MaxInt} {
		raw, err := BuildOutboxCollection(cfg, []catalog.Entry{entry}, hugePage)
		if err != nil {
			t.Fatalf("BuildOutboxCollection(page=%d) failed: %v", hugePage, err)
		}
		var pageDoc struct {
			Type         string `json:"type"`
			TotalItems   int    `json:"totalItems"`
			OrderedItems []any  `json:"orderedItems"`
		}
		if err := json.Unmarshal(raw, &pageDoc); err != nil {
			t.Fatalf("unmarshal overflow page %d: %v", hugePage, err)
		}
		if pageDoc.Type != "OrderedCollectionPage" || pageDoc.TotalItems != 1 || len(pageDoc.OrderedItems) != 0 {
			t.Fatalf("unexpected overflow page %d doc: %+v", hugePage, pageDoc)
		}
	}
}

func TestValidatePublicKeyPEMKeyTypesStrengthEd25519AndLine1Header(t *testing.T) {
	// 1. Allowed key types: RSA >= 2048 (PKIX + PKCS#1), ECDSA P-256, valid Ed25519.
	rsa2048, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsa2048PKIX, err := x509.MarshalPKIXPublicKey(&rsa2048.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	rsa2048PEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: rsa2048PKIX}))
	if canon, err := ValidatePublicKeyPEM(rsa2048PEM); err != nil || !strings.HasPrefix(canon, "-----BEGIN PUBLIC KEY-----") {
		t.Fatalf("expected 2048-bit RSA PKIX to succeed, got canon=%q err=%v", canon, err)
	}

	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecPKIX, err := x509.MarshalPKIXPublicKey(&ecKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	ecPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: ecPKIX}))
	if canon, err := ValidatePublicKeyPEM(ecPEM); err != nil || !strings.HasPrefix(canon, "-----BEGIN PUBLIC KEY-----") {
		t.Fatalf("expected ECDSA P-256 PKIX to succeed, got canon=%q err=%v", canon, err)
	}

	edPub, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	edPKIX, err := x509.MarshalPKIXPublicKey(ed25519.PublicKey(edPub))
	if err != nil {
		t.Fatal(err)
	}
	edPEM := string(pem.EncodeToMemory(&pem.Block{Type: "ED25519 PUBLIC KEY", Bytes: edPKIX}))
	if canon, err := ValidatePublicKeyPEM(edPEM); err != nil || !strings.HasPrefix(canon, "-----BEGIN PUBLIC KEY-----") {
		t.Fatalf("expected valid Ed25519 ED25519 PUBLIC KEY to succeed, got canon=%q err=%v", canon, err)
	}

	// 2. Rejected: X25519 (*ecdh.PublicKey) is a key-exchange key, NOT a signing key!
	x25519Priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	x25519PKIX, err := x509.MarshalPKIXPublicKey(x25519Priv.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	x25519PEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: x25519PKIX}))
	if _, err := ValidatePublicKeyPEM(x25519PEM); err == nil {
		t.Fatal("SECURITY: ValidatePublicKeyPEM accepted X25519 *ecdh.PublicKey")
	}

	// 3. Rejected: weak 1024-bit RSA (both PKIX and PKCS#1)!
	rsa1024, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	rsa1024PKIX, err := x509.MarshalPKIXPublicKey(&rsa1024.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ValidatePublicKeyPEM(string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: rsa1024PKIX}))); err == nil {
		t.Fatal("SECURITY: ValidatePublicKeyPEM accepted weak 1024-bit PKIX RSA key")
	}
	if _, err := ValidatePublicKeyPEM(string(pem.EncodeToMemory(&pem.Block{Type: "RSA PUBLIC KEY", Bytes: x509.MarshalPKCS1PublicKey(&rsa1024.PublicKey)}))); err == nil {
		t.Fatal("SECURITY: ValidatePublicKeyPEM accepted weak 1024-bit PKCS#1 RSA key")
	}

	// 4. Rejected: small-order Ed25519 public key (identity point)!
	smallOrder := make(ed25519.PublicKey, ed25519.PublicKeySize)
	smallOrder[0] = 1
	smallOrderPKIX, err := x509.MarshalPKIXPublicKey(smallOrder)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ValidatePublicKeyPEM(string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: smallOrderPKIX}))); err == nil {
		t.Fatal("SECURITY: ValidatePublicKeyPEM accepted small-order Ed25519 key")
	}

	// 5. Rejected: mismatched ED25519 PUBLIC KEY header wrapping RSA key!
	if _, err := ValidatePublicKeyPEM(string(pem.EncodeToMemory(&pem.Block{Type: "ED25519 PUBLIC KEY", Bytes: rsa2048PKIX}))); err == nil {
		t.Fatal("SECURITY: ValidatePublicKeyPEM accepted RSA key inside ED25519 PUBLIC KEY block")
	}

	// 6. Rejected: invalid line-1 BEGIN preamble or trailing text on line 1!
	validEdStdPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: edPKIX}))
	for _, bad := range []struct {
		name string
		pem  string
	}{
		{"bogus_begin_preamble", "-----BEGIN BOGUS-----\n" + validEdStdPEM},
		{"line1_trailing_comment", strings.Replace(validEdStdPEM, "-----BEGIN PUBLIC KEY-----", "-----BEGIN PUBLIC KEY----- extra", 1)},
		{"duplicate_begin_line", "-----BEGIN PUBLIC KEY-----\n" + validEdStdPEM},
	} {
		if _, err := ValidatePublicKeyPEM(bad.pem); err == nil {
			t.Errorf("SECURITY: ValidatePublicKeyPEM(%s) accepted malformed line-1 header", bad.name)
		}
	}
}
