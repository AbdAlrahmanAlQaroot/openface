// Package hfproxy implements a drop-in Hugging Face Hub HTTP API proxy (`HF_ENDPOINT`)
// so tools like transformers, huggingface_hub, vllm, and diffusers pull SHA-256 verified files
// via OpenFace's hybrid P2P BitTorrent + 16x parallel multi-range WebSeed engine.
package hfproxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

// P2PFileFetcher allows an optional native BitTorrent/DHT engine to supply verified
// individual files on demand (with exact BEP-52 piece alignment) before or after WebSeeds.
type P2PFileFetcher interface {
	FetchFile(ctx context.Context, entry *catalog.Entry, relPath, destPath string) error
}

// P2PTorrentFetcher is an optional extension implemented by p2p.Engine so raw cached
// .torrent bytes can be passed directly for zero-latency metadata resolution.
type P2PTorrentFetcher interface {
	FetchFileWithTorrent(ctx context.Context, entry *catalog.Entry, torrentBytes []byte, relPath, destPath string) error
}

// Config configures an hfproxy.Server including optional restricted-network proxy and mirror overrides.
type Config struct {
	CatalogAPI       string
	CacheDir         string
	LocalStore       *catalog.Store
	UpstreamHF       string
	AuthToken        string
	Concurrency      int
	P2P              P2PFileFetcher
	TrustedWitnesses map[string]bool
	AllowUnverified  bool
	OnVerifiedFile   func(entry *catalog.Entry, relPath, cachePath string)
	HFMirrors        []string // Optional Hugging Face mirror base URLs (e.g. https://hf-mirror.com)
	WebSeedProxyURL  string   // Optional proxy URL for WebSeed/HF downloads and upstream HTTP fallback
	CatalogProxyURL  string   // Optional proxy URL for CatalogAPI lookups (direct / env when empty, isolated from WebSeedProxyURL)
}

// Server serves Hugging Face Hub compatible endpoints backed by local verified cache,
// native BitTorrent P2P swarm, and parallel multi-range WebSeed acceleration.
type Server struct {
	CatalogAPI        string // e.g. "http://127.0.0.1:8080" or "https://openface.co"
	CacheDir          string
	UpstreamHF        string
	AuthToken         string // Optional HF_TOKEN (sent strictly to huggingface.co only)
	Concurrency       int
	HFMirrors         []string     // Optional Hugging Face mirror base URLs appended for HF candidates
	WebSeedProxyURL   string       // Optional proxy URL for WebSeed/HF downloads (http/https/socks5/socks5h)
	CatalogProxyURL   string       // Optional proxy URL for CatalogAPI lookups
	HTTPClient        *http.Client
	CatalogHTTPClient *http.Client // Optional dedicated HTTP client for CatalogAPI lookups (falls back to HTTPClient)
	LocalStore        *catalog.Store
	P2P               P2PFileFetcher  // Optional embedded BitTorrent P2P engine
	TrustedWitnesses  map[string]bool // Optional explicit Ed25519 witness key set (hex)
	AllowUnverified   bool            // Set true to bypass Ed25519 witness verification on remote catalogs
	// OnVerifiedFile, when non-nil, is invoked after a manifest-verified file (with pinned
	// SHA-256 and a canonical torrent blob) is written to or served from CacheDir.
	// Never invoked for unverified/hash-less upstream files or when AllowUnverified is true.
	OnVerifiedFile func(entry *catalog.Entry, relPath, cachePath string)

	fetchLockMu sync.Mutex
	fetchLocks  map[string]*pathLockEntry
}

type pathLockEntry struct {
	sem  chan struct{}
	refs int
}

// lockCachePath serializes concurrent cache-miss fetches targeting the exact same verified
// cachePath so simultaneous requests coalesce instead of stampeding upstream/P2P.
func (s *Server) lockCachePath(ctx context.Context, key string) (func(), error) {
	s.fetchLockMu.Lock()
	if s.fetchLocks == nil {
		s.fetchLocks = make(map[string]*pathLockEntry)
	}
	ent, ok := s.fetchLocks[key]
	if !ok {
		ent = &pathLockEntry{sem: make(chan struct{}, 1)}
		s.fetchLocks[key] = ent
	}
	ent.refs++
	s.fetchLockMu.Unlock()

	releaseRef := func() {
		s.fetchLockMu.Lock()
		ent.refs--
		if ent.refs <= 0 {
			delete(s.fetchLocks, key)
		}
		s.fetchLockMu.Unlock()
	}

	select {
	case ent.sem <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() {
				<-ent.sem
				releaseRef()
			})
		}, nil
	case <-ctx.Done():
		releaseRef()
		return nil, ctx.Err()
	}
}

// NewServer constructs a high-speed drop-in HF_ENDPOINT compatibility proxy.
func NewServer(catalogAPI, cacheDir string, store *catalog.Store) (*Server, error) {
	return NewServerWithConfig(Config{
		CatalogAPI: catalogAPI,
		CacheDir:   cacheDir,
		LocalStore: store,
	})
}

// NewServerWithConfig constructs a drop-in HF_ENDPOINT compatibility proxy with full
// restricted-network configuration (optional HF mirrors and dedicated WebSeed/Catalog proxies).
func NewServerWithConfig(cfg Config) (*Server, error) {
	var hfMirrors []string
	if len(cfg.HFMirrors) > 0 {
		parsed, err := fastfetch.ParseHFMirrors(strings.Join(cfg.HFMirrors, ","))
		if err != nil {
			return nil, fmt.Errorf("hfproxy: invalid HF mirrors: %w", err)
		}
		hfMirrors = parsed
	}
	webSeedProxy := strings.TrimSpace(cfg.WebSeedProxyURL)
	if webSeedProxy != "" {
		if _, err := fastfetch.ValidateProxyURL(webSeedProxy); err != nil {
			return nil, fmt.Errorf("hfproxy: invalid WebSeed proxy URL: %w", err)
		}
	}
	catalogProxy := strings.TrimSpace(cfg.CatalogProxyURL)
	if catalogProxy != "" {
		if _, err := fastfetch.ValidateProxyURL(catalogProxy); err != nil {
			return nil, fmt.Errorf("hfproxy: invalid catalog proxy URL: %w", err)
		}
	}

	cleanCache := filepath.Clean(cfg.CacheDir)
	if fi, err := os.Lstat(cleanCache); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("hfproxy: refusing symlink cache directory %q", cleanCache)
		}
		if !fi.IsDir() {
			return nil, fmt.Errorf("hfproxy: cache path %q is not a directory", cleanCache)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if err := os.MkdirAll(cleanCache, 0o700); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(cleanCache)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return nil, fmt.Errorf("hfproxy: cache directory %q is not a real directory", cleanCache)
	}

	conc := cfg.Concurrency
	if conc <= 0 {
		conc = fastfetch.DefaultConcurrency
	}
	upstreamHF := strings.TrimRight(strings.TrimSpace(cfg.UpstreamHF), "/")
	if upstreamHF == "" {
		upstreamHF = "https://huggingface.co"
	}

	var allowedLocalHosts []string
	if parsedCat, err := url.Parse(strings.TrimSpace(cfg.CatalogAPI)); err == nil && parsedCat.Hostname() != "" {
		allowedLocalHosts = append(allowedLocalHosts, parsedCat.Hostname())
	}

	var webTransport *http.Transport
	if webSeedProxy != "" {
		webTransport, err = fastfetch.NewSafeTransportWithProxyOptions(true, conc, webSeedProxy, allowedLocalHosts...)
		if err != nil {
			return nil, fmt.Errorf("hfproxy: build WebSeed transport: %w", err)
		}
	} else {
		webTransport = fastfetch.NewSafeTransport(true, conc, allowedLocalHosts...)
	}

	var catalogClient *http.Client
	if catalogProxy != "" && catalogProxy != webSeedProxy {
		catTr, err := fastfetch.NewSafeTransportWithProxyOptions(true, 4, catalogProxy, allowedLocalHosts...)
		if err != nil {
			return nil, fmt.Errorf("hfproxy: build catalog transport: %w", err)
		}
		catalogClient = &http.Client{
			Transport:     catTr,
			Timeout:       0,
			CheckRedirect: fastfetch.SafeCheckRedirect,
		}
	} else if webSeedProxy != "" && catalogProxy == "" {
		// Split-proxy isolation: when only WebSeedProxyURL is configured (no CatalogProxyURL),
		// build a dedicated direct CatalogHTTPClient so catalog lookups never leak through --webseed-proxy.
		catTr := fastfetch.NewSafeTransport(true, 4, allowedLocalHosts...)
		catalogClient = &http.Client{
			Transport:     catTr,
			Timeout:       0,
			CheckRedirect: fastfetch.SafeCheckRedirect,
		}
	}

	return &Server{
		CatalogAPI:      strings.TrimRight(cfg.CatalogAPI, "/"),
		CacheDir:        cleanCache,
		UpstreamHF:      upstreamHF,
		AuthToken:       cfg.AuthToken,
		Concurrency:     conc,
		HFMirrors:       hfMirrors,
		WebSeedProxyURL: webSeedProxy,
		CatalogProxyURL: catalogProxy,
		HTTPClient: &http.Client{
			Transport:     webTransport,
			Timeout:       0,
			CheckRedirect: fastfetch.SafeCheckRedirect,
		},
		CatalogHTTPClient: catalogClient,
		LocalStore:        cfg.LocalStore,
		P2P:               cfg.P2P,
		TrustedWitnesses:  cfg.TrustedWitnesses,
		AllowUnverified:   cfg.AllowUnverified,
		OnVerifiedFile:    cfg.OnVerifiedFile,
	}, nil
}

func (s *Server) catalogHTTPClient() *http.Client {
	if s.CatalogHTTPClient != nil {
		return s.CatalogHTTPClient
	}
	return s.HTTPClient
}

// Handler returns the http.Handler implementing HF_ENDPOINT compatibility.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","service":"openface-hf-proxy","parallel_webseed":true}`))
	})
	mux.HandleFunc("/api/models/", s.handleRepoMeta("model"))
	mux.HandleFunc("/api/datasets/", s.handleRepoMeta("dataset"))
	mux.HandleFunc("/", s.handleResolve)
	return localOnly(mux)
}

// localOnly refuses requests a web page could aim at the local proxy: a DNS-rebound hostname
// (which would let a page read private repos fetched with the user's HF token) or a
// cross-site subresource/fetch that could exfiltrate data or trigger large downloads.
// HF clients address the proxy by IP literal or "localhost" and send no browser fetch headers.
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		host = strings.Trim(host, "[]")
		if !strings.EqualFold(host, "localhost") && net.ParseIP(host) == nil {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && !strings.EqualFold(site, "none") && !strings.EqualFold(site, "same-origin") {
			http.Error(w, "cross-site requests are not served", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || !sameHostNormalized(u.Host, r.Host, u.Scheme) {
				http.Error(w, "cross-origin requests are not served", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func sameHostNormalized(originHost, reqHost, scheme string) bool {
	norm := func(h, defaultPort string) string {
		h = strings.ToLower(strings.TrimSpace(h))
		if host, port, err := net.SplitHostPort(h); err == nil {
			if port == defaultPort {
				if strings.Contains(host, ":") {
					return "[" + host + "]"
				}
				return host
			}
			return h
		}
		return h
	}
	defPort := "80"
	if strings.EqualFold(scheme, "https") {
		defPort = "443"
	}
	return norm(originHost, defPort) == norm(reqHost, defPort)
}

func revMatchesEntry(reqRev, manifestRev string) bool {
	reqRev = strings.TrimSpace(reqRev)
	if reqRev == "" || strings.EqualFold(reqRev, "main") {
		return true
	}
	return manifestRev != "" && strings.EqualFold(reqRev, strings.TrimSpace(manifestRev))
}

func (s *Server) handleRepoMeta(repoType string) http.HandlerFunc {
	prefix := "/api/models/"
	if repoType == "dataset" {
		prefix = "/api/datasets/"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		rawPath := strings.Trim(strings.TrimPrefix(r.URL.Path, prefix), "/")
		isTree := false
		treePrefix := ""
		reqRev := ""
		repoID := rawPath

		if idx := strings.Index(rawPath, "/tree/"); idx >= 0 {
			isTree = true
			repoID = rawPath[:idx]
			afterTree := rawPath[idx+len("/tree/"):]
			if slash := strings.Index(afterTree, "/"); slash >= 0 {
				reqRev = afterTree[:slash]
				treePrefix = strings.Trim(afterTree[slash+1:], "/")
			} else {
				reqRev = afterTree
			}
		} else if idx := strings.Index(rawPath, "/revision/"); idx >= 0 {
			repoID = rawPath[:idx]
			reqRev = strings.Trim(rawPath[idx+len("/revision/"):], "/")
		}
		if repoID == "" || strings.Contains(repoID, "..") || strings.ContainsAny(repoID, "\\\r\n ") {
			http.NotFound(w, r)
			return
		}

		entry, ok := s.lookupEntry(r.Context(), repoType, repoID)
		if ok && len(entry.Manifest.Files) > 0 && revMatchesEntry(reqRev, entry.Manifest.Revision) {
			if isTree {
				items := make([]map[string]any, 0, len(entry.Manifest.Files))
				for _, f := range entry.Manifest.Files {
					if treePrefix != "" && !strings.HasPrefix(f.Path, treePrefix+"/") && f.Path != treePrefix {
						continue
					}
					item := map[string]any{
						"type": "file",
						"oid":  f.SHA256,
						"size": f.SizeBytes,
						"path": f.Path,
					}
					if f.SHA256 != "" {
						item["lfs"] = map[string]any{
							"oid":  f.SHA256,
							"size": f.SizeBytes,
						}
					}
					items = append(items, item)
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-OpenFace-Source", "catalog")
				_ = json.NewEncoder(w).Encode(items)
				return
			}

			siblings := make([]map[string]any, 0, len(entry.Manifest.Files))
			for _, f := range entry.Manifest.Files {
				siblings = append(siblings, map[string]any{
					"rfilename": f.Path,
					"size":      f.SizeBytes,
					"lfs": map[string]any{
						"sha256": f.SHA256,
						"size":   f.SizeBytes,
					},
				})
			}
			resp := map[string]any{
				"id":       entry.Manifest.RepoID,
				"modelId":  entry.Manifest.RepoID,
				"sha":      entry.Manifest.Revision,
				"tags":     entry.Manifest.Tags,
				"siblings": siblings,
				"openface": map[string]any{
					"infohash_v2": entry.Manifest.InfoHashV2,
					"magnet_uri":  entry.Manifest.MagnetURI,
					"health":      entry.Health,
					"seeders":     entry.SeederCount,
				},
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-OpenFace-Source", "catalog")
			_ = json.NewEncoder(w).Encode(resp)
			return
		}

		s.proxyUpstreamGET(w, r, s.UpstreamHF+r.URL.RequestURI())
	}
}

func (s *Server) handleResolve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/")
	repoType := "model"
	if strings.HasPrefix(p, "datasets/") {
		repoType = "dataset"
		p = strings.TrimPrefix(p, "datasets/")
	}

	parts := strings.SplitN(p, "/resolve/", 2)
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	repoID := parts[0]
	rest := strings.SplitN(parts[1], "/", 2)
	if len(rest) != 2 {
		http.NotFound(w, r)
		return
	}
	rev, filePath := rest[0], rest[1]

	// 1. Strict cache path containment (prevents directory traversal and symlink escapes via rev or filePath).
	cachePath, err := s.localFilePath(repoType, repoID, rev, filePath)
	if err != nil {
		http.Error(w, "invalid repository path", http.StatusBadRequest)
		return
	}

	var expectedSHA string
	var matchedFile *manifest.FileEntry
	var candidates []string
	escapedFilePath := escapePathSegments(filePath)
	entry, hasEntry := s.lookupEntry(r.Context(), repoType, repoID)
	// Honor commit pinning: only serve from the catalog entry when the caller requested
	// "main" or the exact archived commit revision. Other commits go directly to Hugging Face.
	if hasEntry && !revMatchesEntry(rev, entry.Manifest.Revision) {
		entry = nil
		hasEntry = false
	}
	if hasEntry {
		for i := range entry.Manifest.Files {
			if entry.Manifest.Files[i].Path == filePath {
				matchedFile = &entry.Manifest.Files[i]
				expectedSHA = matchedFile.SHA256
				break
			}
		}
		// Key verified cache files by immutable archived commit SHA (never mutable "main")
		// so upstream branch updates never overwrite or invalidate active zero-copy seed symlinks.
		if matchedFile != nil && expectedSHA != "" {
			if pinnedRev := strings.TrimSpace(entry.Manifest.Revision); pinnedRev != "" {
				if revPath, rErr := s.localFilePath(repoType, repoID, pinnedRev, filePath); rErr == nil {
					cachePath = revPath
				}
			}
		}
		canonRoot := torrentpack.CanonicalSubsetName(entry.Manifest.RepoID, entry.Manifest.Subset, entry.Manifest.Revision)
		// Mirrors/WebSeeds may only serve files that the signed manifest explicitly lists
		// with a SHA-256 digest so every byte is cryptographically verified. Unlisted files
		// (e.g. unarchived modeling_*.py or new config files) come from Hugging Face alone.
		var webSeeds []string
		if matchedFile != nil && matchedFile.SHA256 != "" {
			webSeeds = entry.Manifest.WebSeeds
		}
		hasTorProxy := hasSocks5hProxyEnv() || isSocks5hProxyURL(s.WebSeedProxyURL)
		for _, ws := range webSeeds {
			if strings.HasPrefix(ws, "https://") || strings.HasPrefix(ws, "http://") {
				if isOnionWebSeedURL(ws) && !hasTorProxy {
					continue
				}
				base := strings.TrimRight(ws, "/")
				if strings.Contains(base, "/ws/") {
					candidates = append(candidates, base+"/"+url.PathEscape(canonRoot)+"/"+escapedFilePath)
				} else {
					candidates = append(candidates, base+"/"+escapedFilePath)
				}
			}
		}
		if matchedFile != nil && matchedFile.SHA256 != "" && len(s.HFMirrors) > 0 {
			if pinnedRev := strings.TrimSpace(entry.Manifest.Revision); pinnedRev != "" {
				candidates = append(candidates, fastfetch.BuildHFMirrorFileURLs(s.HFMirrors, repoType, repoID, pinnedRev, filePath)...)
			}
		}
	}

	// Serve from local verified cache only when it is a real regular file (never a symlink)
	// and matches any known manifest size + SHA-256 sidecar/digest.
	if r.Method != http.MethodHead && verifyCachedHit(cachePath, matchedFile, expectedSHA) {
		s.notifyVerifiedFile(entry, filePath, cachePath, expectedSHA)
		w.Header().Set("X-OpenFace-Cache", "HIT")
		http.ServeFile(w, r, cachePath)
		return
	}

	escapedRepoID := escapePathSegments(repoID)
	escapedRev := url.PathEscape(rev)
	hfURL := fmt.Sprintf("%s/%s/resolve/%s/%s", s.UpstreamHF, escapedRepoID, escapedRev, escapedFilePath)
	if repoType == "dataset" {
		hfURL = fmt.Sprintf("%s/datasets/%s/resolve/%s/%s", s.UpstreamHF, escapedRepoID, escapedRev, escapedFilePath)
	}
	candidates = append(candidates, hfURL)

	if r.Method == http.MethodHead {
		if matchedFile != nil && matchedFile.SHA256 != "" {
			w.Header().Set("Content-Length", strconv.FormatInt(matchedFile.SizeBytes, 10))
			w.Header().Set("X-Linked-Size", strconv.FormatInt(matchedFile.SizeBytes, 10))
			w.Header().Set("ETag", `"`+matchedFile.SHA256+`"`)
			w.Header().Set("X-Linked-ETag", `"`+matchedFile.SHA256+`"`)
			if entry.Manifest.Revision != "" {
				w.Header().Set("X-Repo-Commit", entry.Manifest.Revision)
			}
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("X-OpenFace-Source", "catalog")
			w.WriteHeader(http.StatusOK)
			return
		}
		s.proxyUpstreamHEAD(w, r, hfURL)
		return
	}

	// Single-flight per verified cachePath so concurrent cache-miss requests wait for the first
	// download to finish and then serve directly from verified cache without stampeding upstream.
	var unlockCache func()
	if expectedSHA != "" {
		var lockErr error
		unlockCache, lockErr = s.lockCachePath(r.Context(), cachePath)
		if lockErr != nil {
			http.Error(w, "request canceled while waiting for cache fetch", http.StatusGatewayTimeout)
			return
		}
		defer unlockCache()
		if verifyCachedHit(cachePath, matchedFile, expectedSHA) {
			unlockCache()
			s.notifyVerifiedFile(entry, filePath, cachePath, expectedSHA)
			w.Header().Set("X-OpenFace-Cache", "HIT")
			http.ServeFile(w, r, cachePath)
			return
		}
	}

	// 2. If native P2P engine is enabled and the swarm is healthy (>=3 seeders), prefer P2P first
	// for files with a manifest-pinned SHA-256 digest.
	p2pTried := false
	if s.P2P != nil && hasEntry && entry.HasTorrentBlob && matchedFile != nil && expectedSHA != "" && entry.SeederCount >= 3 {
		p2pTried = true
		if err := s.fetchViaP2PVerified(r.Context(), entry, filePath, cachePath, expectedSHA); err == nil {
			if unlockCache != nil {
				unlockCache()
			}
			s.notifyVerifiedFile(entry, filePath, cachePath, expectedSHA)
			w.Header().Set("X-OpenFace-Cache", "MISS-P2P-VERIFIED")
			http.ServeFile(w, r, cachePath)
			return
		} else {
			log.Printf("[hfproxy] P2P fetch fallback to parallel WebSeed for %s/%s: %v", repoID, filePath, err)
		}
	}

	// 3. Parallel multi-range HTTP/WebSeed accelerated fetch with mandatory SHA-256 & size verification.
	// For hash-less upstream files (unlisted or uncataloged), use a unique per-request temp file so
	// concurrent downloads never race on os.Remove(cachePath) and pre-existing stale files are purged.
	destPath := cachePath
	if expectedSHA == "" {
		_ = os.Remove(cachePath)
		_ = os.Remove(cachePath + ".sha256")
		if err := os.MkdirAll(filepath.Dir(cachePath), 0o700); err != nil {
			http.Error(w, fmt.Sprintf("openface proxy cache dir error: %v", err), http.StatusInternalServerError)
			return
		}
		tmpF, err := os.CreateTemp(filepath.Dir(cachePath), ".unverified-*")
		if err != nil {
			http.Error(w, fmt.Sprintf("openface proxy temp error: %v", err), http.StatusInternalServerError)
			return
		}
		destPath = tmpF.Name()
		_ = tmpF.Close()
		defer func() {
			_ = os.Remove(destPath)
			_ = os.Remove(destPath + ".sha256")
		}()
	}
	var expectedSize int64
	hasExpectedSize := false
	if matchedFile != nil && matchedFile.SizeBytes >= 0 {
		expectedSize = matchedFile.SizeBytes
		hasExpectedSize = true
	}
	var downloadHFMirrors []string
	if expectedSHA != "" {
		downloadHFMirrors = s.HFMirrors
	}
	res, err := fastfetch.Download(r.Context(), fastfetch.Options{
		URLs:            candidates,
		DestPath:        destPath,
		ExpectedSHA256:  expectedSHA,
		ExpectedSize:    expectedSize,
		HasExpectedSize: hasExpectedSize,
		Concurrency:     s.Concurrency,
		AuthToken:       s.AuthToken,
		ProxyURL:        s.WebSeedProxyURL,
		HFMirrors:       downloadHFMirrors,
		HTTPClient:      s.HTTPClient,
	})
	if err != nil {
		safeErr := fastfetch.RedactURLError(err)
		// 4. Anti-shutdown failover: if upstream WebSeeds fail (origin offline/blocked),
		// always attempt P2P swarm recovery for manifest-verified files even with 1-2 seeders or DHT-only discovery.
		if !p2pTried && s.P2P != nil && hasEntry && entry.HasTorrentBlob && matchedFile != nil && expectedSHA != "" {
			log.Printf("[hfproxy] WebSeeds unavailable for %s/%s (%v); attempting P2P swarm recovery...", repoID, filePath, safeErr)
			if p2pErr := s.fetchViaP2PVerified(r.Context(), entry, filePath, cachePath, expectedSHA); p2pErr == nil {
				if unlockCache != nil {
					unlockCache()
				}
				s.notifyVerifiedFile(entry, filePath, cachePath, expectedSHA)
				w.Header().Set("X-OpenFace-Cache", "MISS-P2P-FAILOVER")
				http.ServeFile(w, r, cachePath)
				return
			} else {
				log.Printf("[hfproxy] P2P failover also failed for %s/%s: %v", repoID, filePath, fastfetch.RedactURLError(p2pErr))
			}
		}
		log.Printf("[hfproxy] fetch failed for %s@%s/%s: %v", repoID, rev, filePath, safeErr)
		http.Error(w, fmt.Sprintf("openface proxy fetch failed: %v", safeErr), http.StatusBadGateway)
		return
	}

	if expectedSHA != "" {
		if res.SHA256Hex != "" {
			writeCacheSHASidecar(cachePath, res.SHA256Hex)
		}
		if unlockCache != nil {
			unlockCache()
		}
		s.notifyVerifiedFile(entry, filePath, cachePath, expectedSHA)
		w.Header().Set("X-OpenFace-Cache", "MISS-VERIFIED")
	} else {
		w.Header().Set("X-OpenFace-Cache", "MISS-UPSTREAM")
	}
	w.Header().Set("X-OpenFace-Chunks", fmt.Sprintf("%d", res.ParallelChunks))
	http.ServeFile(w, r, destPath)
}

func (s *Server) notifyVerifiedFile(entry *catalog.Entry, relPath, cachePath, expectedSHA string) {
	if s.OnVerifiedFile == nil || s.AllowUnverified || expectedSHA == "" || entry == nil || !entry.HasTorrentBlob {
		return
	}
	s.OnVerifiedFile(entry, relPath, cachePath)
}

func (s *Server) fetchViaP2PVerified(ctx context.Context, entry *catalog.Entry, filePath, cachePath, expectedSHA string) error {
	if err := s.fetchViaP2P(ctx, entry, filePath, cachePath); err != nil {
		return err
	}
	if expectedSHA != "" {
		got, err := sha256File(cachePath)
		if err != nil {
			_ = os.Remove(cachePath)
			return err
		}
		if !strings.EqualFold(got, expectedSHA) {
			_ = os.Remove(cachePath)
			return fmt.Errorf("P2P SHA-256 mismatch for %s (got=%s want=%s)", filePath, got, expectedSHA)
		}
		writeCacheSHASidecar(cachePath, got)
	}
	return nil
}

func verifyCachedHit(cachePath string, matchedFile *manifest.FileEntry, expectedSHA string) bool {
	// Refuse hash-less cache hits so previously cached unverified/poisoned files can never be served.
	if expectedSHA == "" {
		return false
	}
	fi, err := os.Lstat(cachePath)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	if matchedFile != nil && matchedFile.SizeBytes >= 0 && fi.Size() != matchedFile.SizeBytes {
		_ = os.Remove(cachePath)
		_ = os.Remove(cachePath + ".sha256")
		return false
	}
	if raw, err := os.ReadFile(cachePath + ".sha256"); err == nil {
		if strings.EqualFold(strings.TrimSpace(string(raw)), expectedSHA) {
			return true
		}
	}
	// Sidecar missing or stale (e.g. mutable "main" branch advanced): verify file hash once.
	got, err := sha256File(cachePath)
	if err != nil || !strings.EqualFold(got, expectedSHA) {
		_ = os.Remove(cachePath)
		_ = os.Remove(cachePath + ".sha256")
		return false
	}
	writeCacheSHASidecar(cachePath, got)
	return true
}

func writeCacheSHASidecar(cachePath, shaHex string) {
	sha := strings.ToLower(strings.TrimSpace(shaHex))
	if sha == "" {
		return
	}
	writeFileAtomicMode(cachePath+".sha256", []byte(sha+"\n"), 0o600)
}

func writeFileAtomicMode(dst string, data []byte, perm os.FileMode) {
	dir := filepath.Dir(dst)
	f, err := os.CreateTemp(dir, ".openface-proxy-*.tmp")
	if err != nil {
		return
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
	}
}

func escapePathSegments(p string) string {
	segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

func sha256File(path string) (string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *Server) fetchViaP2P(ctx context.Context, entry *catalog.Entry, filePath, cachePath string) error {
	if tf, ok := s.P2P.(P2PTorrentFetcher); ok && entry.HasTorrentBlob {
		if tb := s.lookupTorrentBytes(ctx, entry.Manifest.InfoHashV2); len(tb) > 0 {
			return tf.FetchFileWithTorrent(ctx, entry, tb, filePath, cachePath)
		}
	}
	return s.P2P.FetchFile(ctx, entry, filePath, cachePath)
}

func (s *Server) lookupTorrentBytes(ctx context.Context, infoHashV2 string) []byte {
	ih := strings.ToLower(strings.TrimSpace(infoHashV2))
	if len(ih) != 64 {
		return nil
	}
	if s.LocalStore != nil {
		if b, err := s.LocalStore.ReadTorrentBytes(ih); err == nil && len(b) > 0 {
			if sanitized, serr := p2p.SanitizeTorrentBytes(b); serr == nil && len(sanitized) > 0 {
				return sanitized
			}
		}
	}
	tCache := filepath.Join(s.CacheDir, "_torrents", ih+".torrent")
	if fi, err := os.Lstat(tCache); err == nil && fi.Mode().IsRegular() {
		if b, err := os.ReadFile(tCache); err == nil && len(b) > 0 {
			if _, gotV2, verr := torrentpack.VerifyTorrentInfoHashes(b); verr == nil && strings.EqualFold(gotV2, ih) {
				if sanitized, serr := p2p.SanitizeTorrentBytes(b); serr == nil && len(sanitized) > 0 {
					if p2p.ValidateTorrentOuterDict(b) != nil {
						writeFileAtomicMode(tCache, sanitized, 0o600)
					}
					return sanitized
				}
			}
			_ = os.Remove(tCache)
		}
	}
	if s.CatalogAPI == "" {
		return nil
	}
	tCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tCtx, http.MethodGet, fmt.Sprintf("%s/api/v1/torrents/%s.torrent", s.CatalogAPI, ih), nil)
	if err != nil {
		return nil
	}
	resp, err := s.catalogHTTPClient().Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			resp.Body.Close()
		}
		return nil
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil || len(raw) == 0 {
		return nil
	}
	if _, gotV2, err := torrentpack.VerifyTorrentInfoHashes(raw); err != nil || !strings.EqualFold(gotV2, ih) {
		return nil
	}
	sanitized, err := p2p.SanitizeTorrentBytes(raw)
	if err != nil || len(sanitized) == 0 {
		return nil
	}
	_ = os.MkdirAll(filepath.Dir(tCache), 0o700)
	writeFileAtomicMode(tCache, sanitized, 0o600)
	return sanitized
}

func (s *Server) lookupEntry(ctx context.Context, repoType, repoID string) (*catalog.Entry, bool) {
	if s.LocalStore != nil {
		if e, ok := s.LocalStore.Get(repoType, repoID); ok {
			return e, true
		}
	}
	if s.CatalogAPI == "" {
		return nil, false
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	u := fmt.Sprintf("%s/api/v1/repos/%s/%s", s.CatalogAPI, repoType, repoID)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, false
	}
	resp, err := s.catalogHTTPClient().Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			resp.Body.Close()
		}
		return nil, false
	}
	defer resp.Body.Close()
	var e catalog.Entry
	if err := json.NewDecoder(io.LimitReader(resp.Body, 25<<20)).Decode(&e); err != nil {
		return nil, false
	}
	// Cryptographically bind returned manifest identity to the exact requested repo (defeats mirror substitution attacks).
	gotType := strings.ToLower(strings.TrimSpace(e.Manifest.RepoType))
	if gotType == "" {
		gotType = "model"
	}
	if !strings.EqualFold(strings.Trim(e.Manifest.RepoID, "/"), strings.Trim(repoID, "/")) || gotType != strings.ToLower(repoType) || strings.TrimSpace(e.Manifest.Subset) != "" {
		log.Printf("[hfproxy] SECURITY: rejected substituted or partial-subset manifest for %s:%s (gateway returned %s:%s subset=%q)", repoType, repoID, gotType, e.Manifest.RepoID, e.Manifest.Subset)
		return nil, false
	}
	if !s.AllowUnverified {
		var trusted map[string]bool
		var enforce bool
		if len(s.TrustedWitnesses) > 0 {
			trusted = s.TrustedWitnesses
			enforce = true
		} else {
			trusted, enforce = manifest.ResolveTrustedWitnessKeys(s.CatalogAPI, "")
		}
		// Any entry that can steer downloads (torrent, file list, or WebSeeds) must carry a
		// trusted Ed25519 witness signature; checking VerifyTrustedWitness directly when enforcing
		// ensures a bogus extra attestation cannot shadow/DoS a valid trusted witness (L-1).
		if enforce && (e.HasTorrentBlob || len(e.Manifest.Files) > 0 || len(e.Manifest.WebSeeds) > 0) {
			if _, ok := e.Manifest.VerifyTrustedWitness(trusted); !ok {
				log.Printf("[hfproxy] SECURITY: rejected unverified or tampered manifest for %s from %s (no trusted Ed25519 witness signature)", repoID, s.CatalogAPI)
				return nil, false
			}
		} else if e.Manifest.HasInvalidAttestation() {
			log.Printf("[hfproxy] SECURITY: rejected tampered manifest signature for %s", repoID)
			return nil, false
		}
	}
	return &e, true
}

func isOnionWebSeedURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	h := strings.TrimRight(strings.ToLower(strings.TrimSpace(strings.Trim(u.Hostname(), "[]"))), ".")
	return h == "onion" || strings.HasSuffix(h, ".onion")
}

func isSocks5hProxyURL(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && strings.EqualFold(u.Scheme, "socks5h") && u.Host != "" && !strings.HasSuffix(u.Host, ":")
}

func hasSocks5hProxyEnv() bool {
	noProxy := strings.TrimSpace(os.Getenv("NO_PROXY"))
	if noProxy == "" {
		noProxy = strings.TrimSpace(os.Getenv("no_proxy"))
	}
	for _, entry := range strings.Split(noProxy, ",") {
		if strings.TrimSpace(entry) == "*" {
			return false
		}
	}
	firstNonEmpty := func(a, b string) string {
		if v := strings.TrimSpace(os.Getenv(a)); v != "" {
			return v
		}
		return strings.TrimSpace(os.Getenv(b))
	}
	for _, raw := range []string{
		firstNonEmpty("ALL_PROXY", "all_proxy"),
		firstNonEmpty("HTTP_PROXY", "http_proxy"),
		firstNonEmpty("HTTPS_PROXY", "https_proxy"),
	} {
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || !strings.EqualFold(u.Scheme, "socks5h") || u.Host == "" || strings.HasSuffix(u.Host, ":") {
			continue
		}
		return true
	}
	return false
}

func isHFTargetHost(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "huggingface.co" || strings.HasSuffix(h, ".huggingface.co")
}

func (s *Server) proxyUpstreamGET(w http.ResponseWriter, r *http.Request, target string) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
	if err != nil {
		safeErr := fastfetch.RedactURLError(err)
		http.Error(w, safeErr.Error(), http.StatusBadGateway)
		return
	}
	req.Header.Set("User-Agent", "openface-proxy/1.0 (+https://openface.co)")
	if s.AuthToken != "" && isHFTargetHost(target) {
		req.Header.Set("Authorization", "Bearer "+s.AuthToken)
	}
	resp, err := s.HTTPClient.Do(req)
	if err != nil {
		safeErr := fastfetch.RedactURLError(err)
		log.Printf("[hfproxy] upstream GET failed for %s: %v", fastfetch.RedactURLForLog(target), safeErr)
		http.Error(w, safeErr.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("X-OpenFace-Source", "upstream-fallback")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (s *Server) proxyUpstreamHEAD(w http.ResponseWriter, r *http.Request, target string) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodHead, target, nil)
	if err != nil {
		safeErr := fastfetch.RedactURLError(err)
		http.Error(w, safeErr.Error(), http.StatusBadGateway)
		return
	}
	if s.AuthToken != "" && isHFTargetHost(target) {
		req.Header.Set("Authorization", "Bearer "+s.AuthToken)
	}
	resp, err := s.HTTPClient.Do(req)
	if err != nil {
		safeErr := fastfetch.RedactURLError(err)
		log.Printf("[hfproxy] upstream HEAD failed for %s: %v", fastfetch.RedactURLForLog(target), safeErr)
		http.Error(w, safeErr.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for _, h := range []string{"Content-Length", "Content-Type", "ETag", "X-Linked-Size", "X-Linked-ETag", "X-Repo-Commit"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
}

func (s *Server) localFilePath(repoType, repoID, rev, filePath string) (string, error) {
	if repoType != "model" && repoType != "dataset" {
		return "", fmt.Errorf("invalid repo type")
	}
	if rev == "" || rev == "." || rev == ".." || strings.Contains(rev, "..") || strings.ContainsAny(rev, "/\\\x00:") {
		return "", fmt.Errorf("invalid revision")
	}
	trimmedRepo := strings.Trim(repoID, "/")
	if trimmedRepo == "" || strings.ContainsAny(trimmedRepo, "\\\x00:") {
		return "", fmt.Errorf("invalid repo id")
	}
	for _, seg := range strings.Split(trimmedRepo, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.Contains(seg, "..") {
			return "", fmt.Errorf("invalid repo id")
		}
	}
	cleanRepo := strings.ReplaceAll(trimmedRepo, "/", "--")
	if cleanRepo == "" || cleanRepo == "." || cleanRepo == ".." {
		return "", fmt.Errorf("invalid normalized repo id")
	}
	// Validate every path segment BEFORE cleaning so traversal payloads like "../../etc/passwd"
	// are rejected outright instead of being silently collapsed.
	if filePath == "" || strings.HasPrefix(filePath, "/") || strings.ContainsAny(filePath, "\\\x00:") {
		return "", fmt.Errorf("invalid file path")
	}
	segs := strings.Split(filePath, "/")
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid file path segment")
		}
	}
	absRoot, err := filepath.Abs(s.CacheDir)
	if err != nil {
		return "", err
	}
	relParts := append([]string{absRoot, repoType, cleanRepo, rev}, segs...)
	target := filepath.Join(relParts...)
	if !strings.HasPrefix(target, absRoot+string(filepath.Separator)) {
		return "", fmt.Errorf("path escapes cache root")
	}
	// Reject symlinks anywhere along existing directories or the target file itself.
	cur := absRoot
	for _, part := range relParts[1:] {
		cur = filepath.Join(cur, part)
		if fi, err := os.Lstat(cur); err == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("symlink not allowed in cache path")
			}
		} else {
			break
		}
	}
	return target, nil
}
