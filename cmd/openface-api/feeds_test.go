package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

type parsedTorznabCaps struct {
	XMLName xml.Name `xml:"caps"`
	Server  struct {
		Version string `xml:"version,attr"`
		Title   string `xml:"title,attr"`
		URL     string `xml:"url,attr"`
	} `xml:"server"`
	Limits struct {
		Max     int `xml:"max,attr"`
		Default int `xml:"default,attr"`
	} `xml:"limits"`
	Searching struct {
		Search struct {
			Available       string `xml:"available,attr"`
			SupportedParams string `xml:"supportedParams,attr"`
		} `xml:"search"`
	} `xml:"searching"`
	Categories struct {
		Category []struct {
			ID      string `xml:"id,attr"`
			Name    string `xml:"name,attr"`
			Subcats []struct {
				ID   string `xml:"id,attr"`
				Name string `xml:"name,attr"`
			} `xml:"subcat"`
		} `xml:"category"`
	} `xml:"categories"`
}

type parsedRSSDoc struct {
	XMLName xml.Name `xml:"rss"`
	Version string   `xml:"version,attr"`
	Channel struct {
		Title       string `xml:"title"`
		Description string `xml:"description"`
		AtomLink    struct {
			Href string `xml:"href,attr"`
		} `xml:"http://www.w3.org/2005/Atom link"`
		Links []string `xml:"link"`
		Items       []struct {
			Title       string `xml:"title"`
			GUID        string `xml:"guid"`
			Link        string `xml:"link"`
			PubDate     string `xml:"pubDate"`
			Description string `xml:"description"`
			Enclosure   struct {
				URL    string `xml:"url,attr"`
				Length int64  `xml:"length,attr"`
				Type   string `xml:"type,attr"`
			} `xml:"enclosure"`
			Attrs []struct {
				Name  string `xml:"name,attr"`
				Value string `xml:"value,attr"`
			} `xml:"http://torznab.com/schemas/2015/feed attr"`
		} `xml:"item"`
	} `xml:"channel"`
}

func addFeedTestRepo(t *testing.T, store *catalog.Store, repoType, repoID, subset string, tier int, summary string, files []manifest.FileEntry, verified bool) *catalog.Entry {
	t.Helper()
	packName := strings.ReplaceAll(repoID, "/", "--")
	if subset != "" {
		packName += "--" + subset
	}
	packName += "@rev1"
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "payload.bin",
			Size:    16,
			Open: func() (io.ReadCloser, error) {
				sum := sha256.Sum256([]byte(packName))
				return io.NopCloser(bytes.NewReader(sum[:16])), nil
			},
		},
	}, torrentpack.PackOptions{Name: packName})
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, f := range files {
		total += f.SizeBytes
	}
	if total == 0 {
		total = pack.TotalBytes
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         repoID,
		RepoType:       repoType,
		Revision:       "rev1",
		Subset:         subset,
		License:        "Apache-2.0",
		Tier:           tier,
		Summary:        summary,
		TotalSizeBytes: total,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
		Files:          files,
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}
	var blob []byte
	if verified {
		blob = pack.TorrentBytes
	}
	e, err := store.UpsertManifest(m, blob)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestTorznabCapsAndRSSFeedsAndXMLEscapingAndFilters(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// 1. Official Tier-0 safe verified model with XML special chars in summary (<>&")!
	xmlHostileSummary := `Safe model with <script>alert("xss")</script> & "quotes" < >`
	qwenEntry := addFeedTestRepo(t, store, "model", "Qwen/Qwen3-0.6B-FP8", "", 0, xmlHostileSummary, []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 1_500_000_000},
	}, true)
	store.RecordHeartbeatFromSource("seeder-1", "eu", "198.51.100.1", []string{qwenEntry.Manifest.InfoHashV2}, nil)

	// 2. Verified official dataset subset that is RESCUED upstream.
	dsEntry := addFeedTestRepo(t, store, "dataset", "HuggingFaceFW/fineweb-2", "eng_Latn", 0, "Rescued corpus", []manifest.FileEntry{
		{Path: "data/000.parquet", SizeBytes: 4_000_000_000},
	}, true)
	t0 := time.Now().UTC().Add(-8 * time.Hour)
	store.RecordUpstreamCheck("dataset", "HuggingFaceFW/fineweb-2", catalog.UpstreamDeleted, "", t0)
	store.RecordUpstreamCheck("dataset", "HuggingFaceFW/fineweb-2", catalog.UpstreamDeleted, "", t0.Add(3*time.Hour))
	store.RecordUpstreamCheck("dataset", "HuggingFaceFW/fineweb-2", catalog.UpstreamDeleted, "", t0.Add(7*time.Hour))

	// 3. Verified non-official Tier-2 model with pickle file (unsafe).
	_ = addFeedTestRepo(t, store, "model", "indie-lab/pickle-fork", "", 2, "Legacy pickle weights", []manifest.FileEntry{
		{Path: "pytorch_model.bin", SizeBytes: 250_000_000},
	}, true)

	// 4. Unverified placeholder (HasTorrentBlob == false) -> MUST NEVER appear in feeds!
	_ = addFeedTestRepo(t, store, "model", "Qwen/Unverified-Placeholder", "", 0, "Not indexed yet", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 999_000_000},
	}, false)

	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})

	// Test 1: Torznab ?t=caps
	recCaps := httptest.NewRecorder()
	reqCaps := httptest.NewRequest(http.MethodGet, "/api/v1/torznab?t=caps", nil)
	reqCaps.Host = "openface.co"
	h.ServeHTTP(recCaps, reqCaps)
	if recCaps.Code != http.StatusOK {
		t.Fatalf("caps status=%d body=%s", recCaps.Code, recCaps.Body.String())
	}
	var caps parsedTorznabCaps
	if err := xml.Unmarshal(recCaps.Body.Bytes(), &caps); err != nil {
		t.Fatalf("xml.Unmarshal caps failed: %v\nbody=%s", err, recCaps.Body.String())
	}
	if caps.Searching.Search.Available != "yes" || caps.Limits.Max != 200 || caps.Limits.Default != 50 {
		t.Fatalf("unexpected caps metadata: %+v", caps)
	}
	if len(caps.Categories.Category) != 1 || caps.Categories.Category[0].ID != "8000" || len(caps.Categories.Category[0].Subcats) != 2 {
		t.Fatalf("unexpected caps categories: %+v", caps.Categories)
	}

	// Test 2: Full RSS feed emits ONLY the 3 verified entries (excludes Unverified-Placeholder) & escapes XML chars!
	recRSS := httptest.NewRecorder()
	reqRSS := httptest.NewRequest(http.MethodGet, "/api/v1/rss", nil)
	reqRSS.Host = "openface.co"
	h.ServeHTTP(recRSS, reqRSS)
	if recRSS.Code != http.StatusOK {
		t.Fatalf("rss status=%d body=%s", recRSS.Code, recRSS.Body.String())
	}
	etag1 := recRSS.Header().Get("ETag")
	if etag1 == "" {
		t.Fatal("expected non-empty ETag on /api/v1/rss")
	}
	if strings.Contains(recRSS.Body.String(), "<script>") {
		t.Fatalf("SECURITY: raw unescaped <script> tag leaked into RSS XML!")
	}
	var rss parsedRSSDoc
	if err := xml.Unmarshal(recRSS.Body.Bytes(), &rss); err != nil {
		t.Fatalf("xml.Unmarshal rss failed: %v\nbody=%s", err, recRSS.Body.String())
	}
	if rss.Version != "2.0" || len(rss.Channel.Items) != 3 {
		t.Fatalf("expected 3 verified items in RSS (excluding unverified placeholder), got %d", len(rss.Channel.Items))
	}

	foundQwen := false
	foundDS := false
	for _, it := range rss.Channel.Items {
		if strings.Contains(it.Title, "Unverified-Placeholder") {
			t.Fatalf("unverified entry leaked into feed: %+v", it)
		}
		attrs := make(map[string]string, len(it.Attrs))
		for _, a := range it.Attrs {
			attrs[a.Name] = a.Value
		}
		if attrs["downloadvolumefactor"] != "0" || attrs["uploadvolumefactor"] != "1" {
			t.Fatalf("unexpected volume factors on %s: %+v", it.Title, attrs)
		}
		if len(attrs["infohash"]) != 40 || len(attrs["infohash_v2"]) != 64 || !strings.HasPrefix(attrs["magneturl"], "magnet:?") {
			t.Fatalf("invalid torznab hashes/magnet on %s: %+v", it.Title, attrs)
		}
		if it.Enclosure.Type != "application/x-bittorrent" || it.Enclosure.Length <= 0 {
			t.Fatalf("invalid enclosure on %s: %+v", it.Title, it.Enclosure)
		}
		if it.Title == "Qwen/Qwen3-0.6B-FP8" {
			foundQwen = true
			if !strings.Contains(it.Description, xmlHostileSummary) {
				t.Fatalf("XML round-trip description did not preserve escaped special chars: %q", it.Description)
			}
			wantEnc := "https://openface.co/api/v1/repos/model/Qwen/Qwen3-0.6B-FP8/torrent"
			if it.Enclosure.URL != wantEnc {
				t.Fatalf("unexpected enclosure URL: got %q want %q", it.Enclosure.URL, wantEnc)
			}
			if attrs["category"] != "8010" || attrs["seeders"] != "1" {
				t.Fatalf("unexpected Qwen attrs: %+v", attrs)
			}
		}
		if strings.HasPrefix(it.Title, "HuggingFaceFW/fineweb-2") {
			foundDS = true
			wantEnc := "https://openface.co/api/v1/repos/dataset/HuggingFaceFW/fineweb-2/torrent?subset=eng_Latn"
			if it.Enclosure.URL != wantEnc {
				t.Fatalf("unexpected dataset subset enclosure URL: got %q want %q", it.Enclosure.URL, wantEnc)
			}
			if attrs["category"] != "8020" || attrs["infohash_v2"] != dsEntry.Manifest.InfoHashV2 {
				t.Fatalf("unexpected dataset attrs: %+v", attrs)
			}
		}
	}
	if !foundQwen || !foundDS {
		t.Fatalf("missing expected verified entries in RSS feed: qwen=%v ds=%v", foundQwen, foundDS)
	}

	// Test 3: Enclosure URL actually downloads the real .torrent blob end-to-end!
	recTor := httptest.NewRecorder()
	h.ServeHTTP(recTor, httptest.NewRequest(http.MethodGet, "/api/v1/repos/dataset/HuggingFaceFW/fineweb-2/torrent?subset=eng_Latn", nil))
	if recTor.Code != http.StatusOK || recTor.Header().Get("Content-Type") != "application/x-bittorrent" || recTor.Body.Len() == 0 {
		t.Fatalf("enclosure torrent download failed: code=%d ct=%q len=%d", recTor.Code, recTor.Header().Get("Content-Type"), recTor.Body.Len())
	}

	// Test 4: ETag / If-None-Match 304 Not Modified hit!
	rec304 := httptest.NewRecorder()
	req304 := httptest.NewRequest(http.MethodGet, "/api/v1/rss", nil)
	req304.Host = "openface.co"
	req304.Header.Set("If-None-Match", etag1)
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("expected 304 Not Modified with empty body, got code=%d len=%d", rec304.Code, rec304.Body.Len())
	}

	// Test 5: Filter combinations on /api/v1/torznab?t=search, ?t=tvsearch, /feed.xml, /api/v1/feed.xml:
	// tier=0, official=1, rescued=1, status=rescued, format=safetensors/gguf, safe=1, q=..., type=...
	checkCount := func(urlPath string, want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, urlPath, nil)
		req.Host = "openface.co"
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", urlPath, rec.Code, rec.Body.String())
		}
		var doc parsedRSSDoc
		if err := xml.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatalf("%s xml.Unmarshal failed: %v", urlPath, err)
		}
		if len(doc.Channel.Items) != want {
			t.Fatalf("%s expected %d items, got %d", urlPath, want, len(doc.Channel.Items))
		}
	}
	checkCount("/api/v1/torznab?t=search&tier=0", 2)
	checkCount("/api/v1/torznab?t=tvsearch&tier=0", 2)
	checkCount("/api/v1/torznab?t=search&official=1", 2)
	checkCount("/api/v1/torznab?t=search&rescued=1", 1)
	checkCount("/api/v1/torznab?t=search&status=rescued", 1)
	checkCount("/feed.xml?status=rescued", 1)
	checkCount("/api/v1/feed.xml?format=safetensors", 1)
	checkCount("/api/v1/feed.xml?format=gguf", 0)
	checkCount("/api/v1/torznab?t=search&safe=1", 2) // excludes pickle-fork!
	checkCount("/api/v1/torznab?t=search&type=model&safe=1", 1)
	checkCount("/api/v1/torznab?t=search&cat=8020", 1)
	checkCount("/api/v1/torznab?t=search&q=pickle", 1)

	// Test 5b: HEAD /feed.xml and HEAD /api/v1/feed.xml return 200 with empty body and ETag.
	for _, aliasPath := range []string{"/feed.xml", "/api/v1/feed.xml"} {
		recHead := httptest.NewRecorder()
		reqHead := httptest.NewRequest(http.MethodHead, aliasPath, nil)
		reqHead.Host = "openface.co"
		h.ServeHTTP(recHead, reqHead)
		if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 || recHead.Header().Get("ETag") == "" {
			t.Fatalf("HEAD %s failed: code=%d bodyLen=%d etag=%q", aliasPath, recHead.Code, recHead.Body.Len(), recHead.Header().Get("ETag"))
		}
	}

	// Test 5c: Add a GGUF verified model and verify ?format=gguf matches strictly it.
	_ = addFeedTestRepo(t, store, "model", "bartowski/Qwen3-8B-GGUF", "", 1, "GGUF quant", []manifest.FileEntry{
		{Path: "Qwen3-8B-Q4_K_M.gguf", SizeBytes: 4_500_000_000},
	}, true)
	checkCount("/feed.xml?format=gguf", 1)

	// Test 6: Catalog mutation invalidates cached feed ETag.
	_ = addFeedTestRepo(t, store, "model", "Qwen/Qwen3-New", "", 0, "Fresh release", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 128},
	}, true)
	recAfter := httptest.NewRecorder()
	reqAfter := httptest.NewRequest(http.MethodGet, "/api/v1/rss", nil)
	reqAfter.Host = "openface.co"
	reqAfter.Header.Set("If-None-Match", etag1)
	h.ServeHTTP(recAfter, reqAfter)
	if recAfter.Code != http.StatusOK || recAfter.Header().Get("ETag") == etag1 {
		t.Fatalf("expected catalog mutation to invalidate ETag and return 200, got code=%d etag=%q", recAfter.Code, recAfter.Header().Get("ETag"))
	}
}

func TestFeedsLimitCappingAndFallbackV2InfoHash(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Populate 210 verified entries directly via UpsertManifest to verify default=50 and hard cap=200.
	for i := 0; i < 210; i++ {
		packName := fmt.Sprintf("Qwen--Model%03d@rev1", i)
		pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
			{RelPath: "w.safetensors", Size: 8, Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader([]byte(fmt.Sprintf("%08d", i)))), nil
			}},
		}, torrentpack.PackOptions{Name: packName})
		if err != nil {
			t.Fatal(err)
		}
		ih1 := pack.InfoHashV1
		magURI := pack.MagnetURI
		if i == 0 {
			// Exercise v2-only fallback (infohash attr falls back to v2[:40]).
			ih1 = ""
			magURI = "magnet:?xt=urn:btmh:1220" + pack.InfoHashV2
		}
		_, err = store.UpsertManifest(manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         fmt.Sprintf("Qwen/Model%03d", i),
			RepoType:       "model",
			Revision:       "rev1",
			TotalSizeBytes: pack.TotalBytes,
			PieceLength:    pack.PieceLength,
			InfoHashV1:     ih1,
			InfoHashV2:     pack.InfoHashV2,
			MagnetURI:      magURI,
		}, pack.TorrentBytes)
		if err != nil {
			t.Fatal(err)
		}
	}

	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})

	// Default limit = 50
	recDef := httptest.NewRecorder()
	h.ServeHTTP(recDef, httptest.NewRequest(http.MethodGet, "/api/v1/rss", nil))
	var docDef parsedRSSDoc
	if err := xml.Unmarshal(recDef.Body.Bytes(), &docDef); err != nil {
		t.Fatal(err)
	}
	if len(docDef.Channel.Items) != 50 {
		t.Fatalf("expected default RSS limit 50, got %d", len(docDef.Channel.Items))
	}

	// Hard cap limit = 200 even when requesting limit=500
	recCap := httptest.NewRecorder()
	h.ServeHTTP(recCap, httptest.NewRequest(http.MethodGet, "/api/v1/torznab?t=search&limit=500", nil))
	var docCap parsedRSSDoc
	if err := xml.Unmarshal(recCap.Body.Bytes(), &docCap); err != nil {
		t.Fatal(err)
	}
	if len(docCap.Channel.Items) != 200 {
		t.Fatalf("expected hard-capped Torznab limit 200, got %d", len(docCap.Channel.Items))
	}

	// Verify v2-only entry (Model000) fell back to v2[:40] for infohash attr.
	recV2 := httptest.NewRecorder()
	h.ServeHTTP(recV2, httptest.NewRequest(http.MethodGet, "/api/v1/torznab?t=search&q=Model000", nil))
	var docV2 parsedRSSDoc
	if err := xml.Unmarshal(recV2.Body.Bytes(), &docV2); err != nil {
		t.Fatal(err)
	}
	if len(docV2.Channel.Items) != 1 {
		t.Fatalf("expected 1 match for Model000, got %d", len(docV2.Channel.Items))
	}
	attrs := make(map[string]string)
	for _, a := range docV2.Channel.Items[0].Attrs {
		attrs[a.Name] = a.Value
	}
	if len(attrs["infohash_v2"]) != 64 || attrs["infohash"] != attrs["infohash_v2"][:40] {
		t.Fatalf("expected infohash fallback to infohash_v2[:40], got ih=%q ih2=%q", attrs["infohash"], attrs["infohash_v2"])
	}
}

func TestFeedsHostSpoofingSchemeCacheIsolationAndVaryHost(t *testing.T) {
	// 1. safeFeedBaseHost strictly validates RFC 1123 [a-z0-9.-] + single :port (1..65535).
	for _, badHost := range []string{
		"",
		"openface.co|q=evil",
		"evil.com:80:443",
		"openface.co:0",
		"openface.co:65536",
		"openface.co:080",
		"openface.co:+80",
		"evil host",
		"-bad.example.com",
		"bad-.example.com",
		"foo..bar.com",
		"openface.co/path",
		"[::1]:8080",
		"openface.co?a=b",
	} {
		if got := safeFeedBaseHost(badHost); got != "openface.co" {
			t.Errorf("SECURITY: safeFeedBaseHost(%q) = %q, want fallback \"openface.co\"", badHost, got)
		}
	}
	for _, good := range []struct {
		in, want string
	}{
		{"OPENFACE.CO", "openface.co"},
		{"eu.openface.co:8443", "eu.openface.co:8443"},
		{"127.0.0.1:8080", "127.0.0.1:8080"},
		{"localhost:8080", "localhost:8080"},
		{"khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion", "khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion"},
	} {
		if got := safeFeedBaseHost(good.in); got != good.want {
			t.Errorf("safeFeedBaseHost(%q) = %q, want %q", good.in, got, good.want)
		}
	}

	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = addFeedTestRepo(t, store, "model", "Qwen/Qwen3-FeedTest", "", 0, "Feed model", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 1024},
	}, true)
	_ = addFeedTestRepo(t, store, "dataset", "HuggingFaceFW/ds-feed", "", 0, "Feed dataset", []manifest.FileEntry{
		{Path: "data.parquet", SizeBytes: 2048},
	}, true)

	proxyCIDRs := parseCIDRs([]string{"127.0.0.0/8"})
	h := buildRouter(store, "", apiConfig{
		upstreamHF:        "https://huggingface.co",
		trustProxy:        true,
		trustedProxyCIDRs: proxyCIDRs,
	})

	// 2. .onion Host and loopback Host emit http:// links AND Vary: Host on both RSS and ?t=caps.
	for _, host := range []string{"openfaceabc123.onion", "127.0.0.1:8080", "localhost:8080"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/rss", nil)
		req.Host = host
		req.RemoteAddr = "198.51.100.10:1234"
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("rss(%s) status=%d", host, rec.Code)
		}
		if got := rec.Header().Get("Vary"); got != "Host" {
			t.Fatalf("expected Vary: Host on rss(%s), got %q", host, got)
		}
		var doc parsedRSSDoc
		if err := xml.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if want := "http://" + host; len(doc.Channel.Links) == 0 || doc.Channel.Links[0] != want {
			t.Fatalf("expected http:// link %q for %s, got %v", want, host, doc.Channel.Links)
		}
		if wantAtom := "http://" + host + "/api/v1/rss"; doc.Channel.AtomLink.Href != wantAtom {
			t.Fatalf("expected atom:link %q for %s, got %q", wantAtom, host, doc.Channel.AtomLink.Href)
		}
		if len(doc.Channel.Items) == 0 || !strings.HasPrefix(doc.Channel.Items[0].Enclosure.URL, "http://"+host+"/") {
			t.Fatalf("expected item enclosure under http://%s/, got %+v", host, doc.Channel.Items)
		}

		recCaps := httptest.NewRecorder()
		reqCaps := httptest.NewRequest(http.MethodGet, "/api/v1/torznab?t=caps", nil)
		reqCaps.Host = host
		reqCaps.RemoteAddr = "198.51.100.10:1234"
		h.ServeHTTP(recCaps, reqCaps)
		if recCaps.Header().Get("Vary") != "Host" {
			t.Fatalf("expected Vary: Host on caps(%s), got %q", host, recCaps.Header().Get("Vary"))
		}
		var caps parsedTorznabCaps
		if err := xml.Unmarshal(recCaps.Body.Bytes(), &caps); err != nil {
			t.Fatal(err)
		}
		if want := "http://" + host; caps.Server.URL != want {
			t.Fatalf("expected caps URL %q for %s, got %q", want, host, caps.Server.URL)
		}
	}

	// 3. X-Forwarded-Proto: http is respected ONLY from trusted proxy CIDR; ignored from untrusted remote IP.
	reqUntrusted := httptest.NewRequest(http.MethodGet, "/api/v1/rss", nil)
	reqUntrusted.Host = "openface.co"
	reqUntrusted.RemoteAddr = "203.0.113.55:4444"
	reqUntrusted.Header.Set("X-Forwarded-Proto", "http")
	recUntrusted := httptest.NewRecorder()
	h.ServeHTTP(recUntrusted, reqUntrusted)
	var docUntrusted parsedRSSDoc
	if err := xml.Unmarshal(recUntrusted.Body.Bytes(), &docUntrusted); err != nil {
		t.Fatal(err)
	}
	if len(docUntrusted.Channel.Links) == 0 || docUntrusted.Channel.Links[0] != "https://openface.co" {
		t.Fatalf("SECURITY: untrusted X-Forwarded-Proto downgraded link to %v", docUntrusted.Channel.Links)
	}

	reqTrusted := httptest.NewRequest(http.MethodGet, "/api/v1/rss", nil)
	reqTrusted.Host = "openface.co"
	reqTrusted.RemoteAddr = "127.0.0.1:4444"
	reqTrusted.Header.Set("X-Forwarded-Proto", "http")
	recTrusted := httptest.NewRecorder()
	h.ServeHTTP(recTrusted, reqTrusted)
	var docTrusted parsedRSSDoc
	if err := xml.Unmarshal(recTrusted.Body.Bytes(), &docTrusted); err != nil {
		t.Fatal(err)
	}
	if len(docTrusted.Channel.Links) == 0 || docTrusted.Channel.Links[0] != "http://openface.co" {
		t.Fatalf("expected trusted proxy X-Forwarded-Proto: http to produce http://openface.co, got %v", docTrusted.Channel.Links)
	}

	// 4. Structured cache key prevents '|' delimiter collision, and query >256 bytes is capped safely.
	recPipe := httptest.NewRecorder()
	reqPipe := httptest.NewRequest(http.MethodGet, "/api/v1/rss?q=nonexistent%7Ctype%3Ddataset", nil)
	reqPipe.Host = "openface.co"
	h.ServeHTTP(recPipe, reqPipe)
	var docPipe parsedRSSDoc
	if err := xml.Unmarshal(recPipe.Body.Bytes(), &docPipe); err != nil {
		t.Fatal(err)
	}
	if len(docPipe.Channel.Items) != 0 {
		t.Fatalf("expected 0 items for literal pipe query, got %d", len(docPipe.Channel.Items))
	}

	longQ := strings.Repeat("a", 1024)
	if got := truncateUTF8Bytes(longQ, maxFeedQueryBytes); len(got) != maxFeedQueryBytes {
		t.Fatalf("expected query capped to %d bytes, got %d", maxFeedQueryBytes, len(got))
	}
	// Multi-byte UTF-8 boundary truncation preserves valid UTF-8.
	utf8Q := strings.Repeat("é", 200) // 2 bytes each -> 400 bytes
	if got := truncateUTF8Bytes(utf8Q, maxFeedQueryBytes); len(got) > maxFeedQueryBytes || len(got) == 0 {
		t.Fatalf("unexpected UTF-8 truncated length %d", len(got))
	}
}

func TestFeedCache30sHeartbeatRefreshAndImmediateContentRebuild(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := addFeedTestRepo(t, store, "model", "Qwen/Qwen3-FeedHB", "", 0, "HB refresh model", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 1024},
	}, true)
	svc := newFeedService(store, apiConfig{upstreamHF: "https://huggingface.co"})

	fetchRSS := func() (etag string, seeders string) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/rss", nil)
		req.Host = "openface.co"
		svc.handleRSS(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("rss status=%d body=%s", rec.Code, rec.Body.String())
		}
		var doc parsedRSSDoc
		if err := xml.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatalf("unmarshal rss: %v", err)
		}
		if len(doc.Channel.Items) == 0 {
			t.Fatal("expected at least 1 RSS item")
		}
		for _, it := range doc.Channel.Items {
			if it.Title == "Qwen/Qwen3-FeedHB" {
				for _, a := range it.Attrs {
					if a.Name == "seeders" {
						return rec.Header().Get("ETag"), a.Value
					}
				}
			}
		}
		t.Fatal("Qwen/Qwen3-FeedHB missing from feed")
		return "", ""
	}

	// 1. Initial render: 0 seeders.
	etag0, seeders0 := fetchRSS()
	if seeders0 != "0" {
		t.Fatalf("expected initial seeders=0, got %q", seeders0)
	}

	// 2. Heartbeat updates HeartbeatVersion without busting CatalogVersion; within 30s cache stays warm!
	catVerBefore := store.CatalogVersion()
	hbVerBefore := store.HeartbeatVersion()
	store.RecordHeartbeatFromSource("seeder-hb-1", "eu", "198.51.100.1", []string{e.Manifest.InfoHashV2}, nil)
	if store.CatalogVersion() != catVerBefore {
		t.Fatalf("expected CatalogVersion unchanged on heartbeat")
	}
	if store.HeartbeatVersion() <= hbVerBefore {
		t.Fatalf("expected HeartbeatVersion to increment on heartbeat")
	}
	etagWarm, seedersWarm := fetchRSS()
	if etagWarm != etag0 || seedersWarm != "0" {
		t.Fatalf("expected feed cache to absorb heartbeat within 30s cooldown: got etag=%q seeders=%q", etagWarm, seedersWarm)
	}

	// 3. Backdate cached entry's builtAt beyond 30s cooldown -> next request rebuilds with fresh seeder count!
	svc.cache.mu.Lock()
	for _, el := range svc.cache.items {
		ent := el.Value.(*feedCacheEntry)
		ent.val.builtAt = time.Now().Add(-31 * time.Second)
	}
	svc.cache.mu.Unlock()

	etagRefreshed, seedersRefreshed := fetchRSS()
	if seedersRefreshed != "1" || etagRefreshed == etag0 {
		t.Fatalf("expected feed cache to refresh after 30s heartbeat cooldown: seeders=%q etag=%q (old=%q)",
			seedersRefreshed, etagRefreshed, etag0)
	}

	// 4. Content mutation (CatalogVersion bump) rebuilds IMMEDIATELY even when builtAt < 30s!
	_ = addFeedTestRepo(t, store, "model", "Qwen/Qwen3-FeedHB-New", "", 0, "Immediate content mutation", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 2048},
	}, true)
	etagMutated, _ := fetchRSS()
	if etagMutated == etagRefreshed {
		t.Fatalf("expected content CatalogVersion mutation to rebuild feed immediately")
	}
}

func TestMultiOrgFilterAndJSONFeed11Compliance(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	eQwen := addFeedTestRepo(t, store, "model", "Qwen/Qwen3-32B-FP8", "", 0, "Official Qwen model", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 32_000_000_000},
	}, true)
	store.UpdateTrackerScrape(eQwen.Manifest.InfoHashV1, 22)

	eDeepSeek := addFeedTestRepo(t, store, "model", "deepseek-ai/DeepSeek-R1", "", 0, "Rescued DeepSeek model", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 60_000_000_000},
	}, true)
	t0 := time.Now().UTC().Add(-8 * time.Hour)
	store.RecordUpstreamCheck("model", "deepseek-ai/DeepSeek-R1", catalog.UpstreamDeleted, "", t0)
	store.RecordUpstreamCheck("model", "deepseek-ai/DeepSeek-R1", catalog.UpstreamDeleted, "", t0.Add(3*time.Hour))
	store.RecordUpstreamCheck("model", "deepseek-ai/DeepSeek-R1", catalog.UpstreamDeleted, "", t0.Add(7*time.Hour))

	_ = addFeedTestRepo(t, store, "model", "mistralai/Mistral-Small-24B", "", 1, "Mistral model", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 24_000_000_000},
	}, true)

	// Unverified entry in Qwen -> MUST NOT appear in JSON Feed!
	_ = addFeedTestRepo(t, store, "model", "Qwen/Unverified-JSONFeed", "", 0, "Unverified", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 1024},
	}, false)

	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})

	// 1. Multi-org ?org=deepseek-ai,Qwen across RSS, Torznab, and JSON Feed 1.1!
	for _, xmlPath := range []string{
		"/feed.xml?org=deepseek-ai,Qwen",
		"/api/v1/rss?org=QWEN,deepseek-ai",
		"/api/v1/torznab?t=search&org=deepseek-ai,qwen",
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, xmlPath, nil)
		req.Host = "openface.co"
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", xmlPath, rec.Code, rec.Body.String())
		}
		var doc parsedRSSDoc
		if err := xml.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatalf("%s xml.Unmarshal: %v", xmlPath, err)
		}
		if len(doc.Channel.Items) != 2 {
			t.Fatalf("%s expected 2 items (deepseek-ai + Qwen), got %d", xmlPath, len(doc.Channel.Items))
		}
		for _, it := range doc.Channel.Items {
			if strings.HasPrefix(it.Title, "mistralai/") || strings.Contains(it.Title, "Unverified") {
				t.Fatalf("%s leaked unexpected item %q", xmlPath, it.Title)
			}
		}
	}

	// 2. Cap at 25 orgs: 26th org ("mistralai") is excluded when preceded by 25 dummy orgs.
	var manyOrgs []string
	for i := 0; i < 25; i++ {
		manyOrgs = append(manyOrgs, fmt.Sprintf("org-%02d", i))
	}
	manyOrgs = append(manyOrgs, "mistralai")
	recCapOrg := httptest.NewRecorder()
	reqCapOrg := httptest.NewRequest(http.MethodGet, "/feed.json?org="+strings.Join(manyOrgs, ","), nil)
	reqCapOrg.Host = "openface.co"
	h.ServeHTTP(recCapOrg, reqCapOrg)
	if recCapOrg.Code != http.StatusOK {
		t.Fatalf("capped org feed.json status=%d", recCapOrg.Code)
	}
	var cappedFeed jsonFeedDocument
	if err := json.Unmarshal(recCapOrg.Body.Bytes(), &cappedFeed); err != nil {
		t.Fatalf("unmarshal capped feed.json: %v", err)
	}
	if len(cappedFeed.Items) != 0 {
		t.Fatalf("expected 26th org to be capped out (max 25), got %d items", len(cappedFeed.Items))
	}

	// 3. JSON Feed 1.1 on both /feed.json and /api/v1/feed.json!
	for _, jsonPath := range []string{"/feed.json?org=deepseek-ai,Qwen", "/api/v1/feed.json?org=QWEN,deepseek-ai"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, jsonPath, nil)
		req.Host = "openface.co"
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", jsonPath, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/feed+json; charset=utf-8" {
			t.Fatalf("%s Content-Type=%q, want application/feed+json; charset=utf-8", jsonPath, ct)
		}
		etag := rec.Header().Get("ETag")
		if etag == "" {
			t.Fatalf("%s missing ETag", jsonPath)
		}

		var doc jsonFeedDocument
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatalf("%s json.Unmarshal failed: %v", jsonPath, err)
		}
		if doc.Version != "https://jsonfeed.org/version/1.1" {
			t.Fatalf("%s version=%q, want JSON Feed 1.1", jsonPath, doc.Version)
		}
		if len(doc.Items) != 2 {
			t.Fatalf("%s expected 2 items, got %d", jsonPath, len(doc.Items))
		}
		foundQwen, foundDS := false, false
		for _, it := range doc.Items {
			if it.OpenFace == nil {
				t.Fatalf("missing _openface extension on item %s", it.Title)
			}
			if !strings.HasPrefix(it.ExternalURL, "magnet:?") || !strings.HasPrefix(it.OpenFace.MagnetURI, "magnet:?") {
				t.Fatalf("missing magnet URI on %s", it.Title)
			}
			if len(it.OpenFace.InfoHashV2) != 64 || it.OpenFace.SHA256 != it.OpenFace.InfoHashV2 {
				t.Fatalf("missing/invalid SHA-256 / infohash_v2 on %s: %+v", it.Title, it.OpenFace)
			}
			if len(it.Attachments) != 1 || it.Attachments[0].MimeType != "application/x-bittorrent" || !strings.HasSuffix(it.Attachments[0].URL, "/torrent") {
				t.Fatalf("missing .torrent attachment on %s: %+v", it.Title, it.Attachments)
			}
			hasTag := func(want string) bool {
				for _, tg := range it.Tags {
					if tg == want {
						return true
					}
				}
				return false
			}
			if !hasTag("official") {
				t.Fatalf("expected official tag on %s, got tags=%v", it.Title, it.Tags)
			}
			if it.Title == "Qwen/Qwen3-32B-FP8" {
				foundQwen = true
				if it.OpenFace.SeederCount != 22 || it.OpenFace.Format != "FP8" {
					t.Fatalf("unexpected Qwen _openface metadata: %+v", it.OpenFace)
				}
			}
			if it.Title == "deepseek-ai/DeepSeek-R1" {
				foundDS = true
				if !hasTag("RESCUED") || it.OpenFace.InfoHashV2 != eDeepSeek.Manifest.InfoHashV2 {
					t.Fatalf("expected RESCUED tag on DeepSeek-R1, got tags=%v", it.Tags)
				}
			}
		}
		if !foundQwen || !foundDS {
			t.Fatalf("%s missing expected items: qwen=%v ds=%v", jsonPath, foundQwen, foundDS)
		}

		// Conditional 304 Not Modified
		rec304 := httptest.NewRecorder()
		req304 := httptest.NewRequest(http.MethodGet, jsonPath, nil)
		req304.Host = "openface.co"
		req304.Header.Set("If-None-Match", etag)
		h.ServeHTTP(rec304, req304)
		if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
			t.Fatalf("%s expected 304 Not Modified, got %d len=%d", jsonPath, rec304.Code, rec304.Body.Len())
		}

		// HEAD support
		recHead := httptest.NewRecorder()
		reqHead := httptest.NewRequest(http.MethodHead, jsonPath, nil)
		reqHead.Host = "openface.co"
		h.ServeHTTP(recHead, reqHead)
		if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 || recHead.Header().Get("ETag") != etag {
			t.Fatalf("HEAD %s failed: code=%d len=%d", jsonPath, recHead.Code, recHead.Body.Len())
		}
	}

	// 4. Concurrent singleflight race check on /feed.json
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/feed.json?limit=999", nil)
			req.Host = "openface.co"
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent /feed.json status=%d", rec.Code)
			}
		}()
	}
	wg.Wait()
}

func TestFeedsOriginPinnedWhenPublicURLOrAPDomainConfigured(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = addFeedTestRepo(t, store, "model", "Qwen/Qwen3-Pinned", "", 0, "Pinned feed test", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 1024},
	}, true)

	for _, tc := range []struct {
		name      string
		cfg       apiConfig
		wantBase  string
	}{
		{
			name:     "publicURL configured",
			cfg:      apiConfig{publicURL: "https://openface.co", upstreamHF: "https://huggingface.co"},
			wantBase: "https://openface.co",
		},
		{
			name:     "apDomain configured",
			cfg:      apiConfig{apDomain: "mirror.openface.co", upstreamHF: "https://huggingface.co"},
			wantBase: "https://mirror.openface.co",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := newFeedService(store, tc.cfg)
			for _, ep := range []struct {
				path    string
				handler http.HandlerFunc
			}{
				{"/api/v1/rss", svc.handleRSS},
				{"/api/v1/torznab", svc.handleTorznab},
				{"/api/v1/torznab?t=caps", svc.handleTorznab},
				{"/api/v1/feed.json", svc.handleJSONFeed},
			} {
				for i := 0; i < 10; i++ {
					rec := httptest.NewRecorder()
					req := httptest.NewRequest(http.MethodGet, ep.path, nil)
					req.Host = "poison-" + string(rune('a'+i)) + ".evil.example"
					ep.handler(rec, req)
					if rec.Code != http.StatusOK {
						t.Fatalf("%s status=%d", ep.path, rec.Code)
					}
					body := rec.Body.String()
					if strings.Contains(body, "evil.example") {
						t.Fatalf("SECURITY: %s leaked spoofed Host into response when origin is pinned", ep.path)
					}
					if !strings.Contains(body, tc.wantBase) {
						t.Fatalf("%s missing pinned base %q in body:\n%s", ep.path, tc.wantBase, body)
					}
				}
			}
			// 4 distinct endpoint kinds * 10 distinct spoofed Host headers MUST produce ONLY 4 cache entries!
			svc.cache.mu.Lock()
			gotEntries := len(svc.cache.items)
			svc.cache.mu.Unlock()
			if gotEntries != 4 {
				t.Fatalf("SECURITY: pinned feed cache thrashed to %d entries across spoofed Host headers (expected 4)", gotEntries)
			}
		})
	}
}
