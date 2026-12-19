// Package localui implements the interactive localhost-only OpenFace desktop web UI
// (`openface ui`), embedded directly inside the single static CLI binary with zero
// external runtime dependencies, DNS-rebinding protection, and per-session CSRF tokens.
package localui

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/crossseed"
	"github.com/openface-ai/openface/pkg/localmodels"
	"github.com/openface-ai/openface/pkg/localrun"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/seeder"
	"github.com/openface-ai/openface/pkg/snapshotcache"
	"github.com/openface-ai/openface/pkg/updater"
)

//go:embed ui.html app.js logo.png
var uiAssets embed.FS

const (
	maxRetainedJobs          = 40
	maxConcurrentJobs        = 6
	maxConcurrentFindReqs    = 2
	maxFindFileBytes         = int64(128) << 30 // 128 GiB safety cap for local SHA-256 verification
	updateCheckCacheTTL      = 6 * time.Hour
	updateCheckErrorCacheTTL = 5 * time.Minute
	updateCheckTimeout       = 5 * time.Second
)

var (
	errNotRegularFile = errors.New("path must point to a regular file")
	errFileTooLarge   = errors.New("file exceeds maximum supported size (128 GiB)")
)

var (
	validRepoIDRe        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}(?:/[A-Za-z0-9][A-Za-z0-9._-]{0,127})?$`)
	validSubsetRe        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	validHex64Re         = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	validGlobRe          = regexp.MustCompile(`^[A-Za-z0-9._/*? +@()\[\]-]{1,256}$`)
	validUploadCap       = regexp.MustCompile(`^(?i)(0|[1-9][0-9]{0,5}(B|KB|KIB|MB|MIB|GB|GIB|TB|TIB)?)$`)
	validStorageBudgetRe = regexp.MustCompile(`^(?i)([1-9][0-9]{0,4}(GB|TB))$`)
	validOllamaName      = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,127}$`)
)

func isValidRepoID(id string) bool {
	return validRepoIDRe.MatchString(id) && !strings.Contains(id, "..")
}

// Config configures the local interactive OpenFace UI server.
type Config struct {
	ListenAddr       string // Must be loopback (default "127.0.0.1:8787")
	CatalogAPI       string // e.g. "https://openface.co"
	Version          string
	SeedHome         string // Optional `--home` state dir forwarded to `seed` and `cross-seed --daemon`
	SeederDataDir    string // Optional autonomous `openface-seeder` data dir (defaults to OPENFACE_DATA_DIR or ~/.openface-seeder)
	SnapshotCacheDir string // Optional catalog snapshot cache dir override (defaults to ~/.openface/cache)
	Offline          bool   // When true, serve catalog discovery & lookups exclusively from verified local snapshot cache
	TrustedWitnesses string // Optional comma-separated Ed25519 witness keys for self-hosted catalogs
	AllowUnverified  bool   // Optional opt-out for unsigned self-hosted catalogs
	ExecutablePath   string // Path to `openface` binary for managed pull/seed jobs
	StatusProvider   func() any
	HTTPClient       *http.Client // optional override for testing catalog fetches
	UpdateCheckURL   string       // optional override for testing GitHub release update check
	UpdateHTTPClient *http.Client // optional override for testing release update check
}

// SeedUIConfig persists local UI spare-disk pledge presets, seeder controls, and pause state.
type SeedUIConfig struct {
	StorageBudget    string    `json:"storage_budget"`
	Paused           bool      `json:"paused"`
	MaxDownload      string    `json:"max_download"`
	Schedule         string    `json:"schedule"`
	Pin              []string  `json:"pin"`
	ModelsOnly       bool      `json:"models_only"`
	OnlyOrg          string    `json:"only_org"`
	MinFreeDisk      string    `json:"min_free_disk"`
	UPnP             *bool     `json:"upnp,omitempty"`
	UpdatedAt        time.Time `json:"updated_at,omitempty"`
	ExplicitControls []string  `json:"explicit_controls"`
	DaemonPolicyHash string    `json:"daemon_policy_hash,omitempty"`
}

type updateCheckResult struct {
	CurrentVersion  string    `json:"current_version"`
	LatestVersion   string    `json:"latest_version,omitempty"`
	UpdateAvailable bool      `json:"update_available"`
	ReleaseURL      string    `json:"release_url,omitempty"`
	CheckedAt       time.Time `json:"checked_at,omitempty"`
	Cached          bool      `json:"cached,omitempty"`
	Disabled        bool      `json:"disabled,omitempty"`
	Error           string    `json:"error,omitempty"`
}

type updateCheckFlight struct {
	done chan struct{}
	res  updateCheckResult
}

// Job represents an asynchronous local CLI task (pull, cross-seed, seed, dedupe).
type Job struct {
	ID             string    `json:"id"`
	Kind           string    `json:"kind"`   // "pull", "cross-seed", "seed", "dedupe"
	Title          string    `json:"title"`
	Status         string    `json:"status"` // "running", "completed", "failed", "canceled"
	StartedAt      time.Time `json:"started_at"`
	FinishedAt     time.Time `json:"finished_at,omitempty"`
	Error          string    `json:"error,omitempty"`
	Logs           []string  `json:"logs"`
	P2PBps         int64     `json:"p2p_bps,omitempty"`
	WebSeedBps     int64     `json:"webseed_bps,omitempty"`
	ConnectedPeers int       `json:"connected_peers,omitempty"`
	ResumedBytes   int64     `json:"resumed_bytes,omitempty"`

	cancel context.CancelFunc
}

type pendingPolicyUpdate struct {
	prevHash   string
	targetHash string
}

// Server serves the localhost interactive UI and protected local control API.
type Server struct {
	cfg          Config
	csrfToken    string
	httpClient   *http.Client
	updateClient *http.Client
	indexHTML    []byte

	baseCtx    context.Context
	baseCancel context.CancelFunc
	jobWG      sync.WaitGroup
	findSem    chan struct{}
	runMgr     *localrun.Manager

	runStartMu     sync.Mutex
	inFlightStarts int

	mu            sync.Mutex
	jobs          map[string]*Job
	jobOrder      []string
	btNativeRepos map[string]bool
	lastScan      *scanSummary
	scanning   bool
	scanSeq    uint64
	scanStatus string
	scanError  string
	scanCancel context.CancelFunc

	updateMu       sync.Mutex
	updateCache    *updateCheckResult
	updateCachedAt time.Time
	updateCacheTTL time.Duration
	updateInFlight *updateCheckFlight

	natMu       sync.Mutex
	natCache    *p2p.NATStatus
	natCachedAt time.Time
	natPort     int
	natUPnP     bool
	natInFlight *natProbeFlight

	pendingPolicyMu      sync.Mutex
	pendingPolicyUpdates map[string]pendingPolicyUpdate

	// Optional unexported overrides for deterministic unit testing.
	runBinOverride   string
	scanOptsOverride *localmodels.ScanOptions
	natProbeFn       func(ctx context.Context, listenPort int, upnpEnabled bool) p2p.NATStatus
	hwMemGBFn        func() int
	detectRunnersFn  func() []localrun.RunnerInfo
	ollamaLookPathFn func(string) (string, error)
	ollamaRemoveFn   func(ctx context.Context, bin, repoID, ollamaDir string) error
}

type scanSummary struct {
	ScannedAt   time.Time                    `json:"scanned_at"`
	Discovered  []crossseed.DiscoveredSource `json:"discovered_sources"`
	DirsScanned []string                     `json:"dirs_scanned"`
	Result      *crossseed.ScanResult        `json:"result"`
}

// IsLoopbackListenAddr reports whether addr binds strictly to a loopback host.
func IsLoopbackListenAddr(addr string) bool {
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return false
	}
	if p, perr := strconv.Atoi(portStr); perr != nil || p < 0 || p > 65535 {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// NewServer constructs a hardened localhost-only interactive UI server.
func NewServer(cfg Config) (*Server, error) {
	if strings.TrimSpace(cfg.ListenAddr) == "" {
		cfg.ListenAddr = "127.0.0.1:8787"
	}
	if !IsLoopbackListenAddr(cfg.ListenAddr) {
		return nil, fmt.Errorf("localui: refusing non-loopback listen address %q (bind strictly to 127.0.0.1 or [::1])", cfg.ListenAddr)
	}
	if strings.TrimSpace(cfg.CatalogAPI) == "" {
		cfg.CatalogAPI = "https://openface.co"
	}
	cfg.CatalogAPI = strings.TrimRight(strings.TrimSpace(cfg.CatalogAPI), "/")
	parsedAPI, err := url.Parse(cfg.CatalogAPI)
	if err != nil || (parsedAPI.Scheme != "http" && parsedAPI.Scheme != "https") || parsedAPI.Host == "" {
		return nil, errors.New("localui: invalid catalog API URL (must be http:// or https:// with host)")
	}
	if parsedAPI.User != nil {
		return nil, errors.New("localui: catalog API URL must not embed credentials")
	}
	if parsedAPI.RawQuery != "" || parsedAPI.Fragment != "" {
		return nil, errors.New("localui: catalog API URL must not contain query parameters or fragments")
	}

	if cfg.Version == "" {
		cfg.Version = "0.5.0"
	}
	if cfg.ExecutablePath == "" {
		if exe, err := os.Executable(); err == nil {
			cfg.ExecutablePath = exe
		}
	}

	var tok [32]byte
	if _, err := rand.Read(tok[:]); err != nil {
		return nil, fmt.Errorf("localui: generate csrf token: %w", err)
	}
	csrf := hex.EncodeToString(tok[:])

	rawHTML, err := uiAssets.ReadFile("ui.html")
	if err != nil {
		return nil, err
	}
	rendered := strings.ReplaceAll(string(rawHTML), "{{CSRF_TOKEN}}", csrf)
	rendered = strings.ReplaceAll(rendered, "{{VERSION}}", html.EscapeString(cfg.Version))

	client := cfg.HTTPClient
	if client == nil {
		origHost := parsedAPI.Host
		origScheme := strings.ToLower(parsedAPI.Scheme)
		client = &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 3 {
					return errors.New("localui: too many catalog redirects")
				}
				scheme := strings.ToLower(req.URL.Scheme)
				if scheme != "http" && scheme != "https" {
					return fmt.Errorf("localui: refused redirect to scheme %q", req.URL.Scheme)
				}
				if origScheme == "https" && scheme != "https" {
					return errors.New("localui: refused https->http redirect downgrade")
				}
				if !strings.EqualFold(req.URL.Host, origHost) {
					return fmt.Errorf("localui: refused cross-host catalog redirect to %q", req.URL.Host)
				}
				return nil
			},
		}
	}

	updateClient := cfg.UpdateHTTPClient
	if updateClient == nil {
		if cfg.UpdateCheckURL != "" && cfg.HTTPClient != nil {
			updateClient = cfg.HTTPClient
		} else {
			updateClient = &http.Client{
				Timeout: updateCheckTimeout,
				CheckRedirect: func(req *http.Request, via []*http.Request) error {
					if len(via) >= 5 {
						return errors.New("localui: too many update redirects")
					}
					if !strings.EqualFold(req.URL.Scheme, "https") {
						return fmt.Errorf("localui: refused non-HTTPS update redirect to %q", req.URL.Scheme)
					}
					host := strings.ToLower(req.URL.Hostname())
					if host != "github.com" && host != "api.github.com" && !strings.HasSuffix(host, ".github.com") {
						return fmt.Errorf("localui: refused redirect to untrusted update host %q", host)
					}
					return nil
				},
			}
		}
	}

	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &Server{
		cfg:                  cfg,
		csrfToken:            csrf,
		httpClient:           client,
		updateClient:         updateClient,
		indexHTML:            []byte(rendered),
		baseCtx:              baseCtx,
		baseCancel:           baseCancel,
		findSem:              make(chan struct{}, maxConcurrentFindReqs),
		runMgr:               localrun.NewManager(),
		jobs:                 make(map[string]*Job),
		btNativeRepos:        make(map[string]bool),
		pendingPolicyUpdates: make(map[string]pendingPolicyUpdate),
	}, nil
}

// Close terminates all running local inference servers and subprocess jobs cleanly.
func (s *Server) Close() {
	if s.runMgr != nil {
		s.runMgr.StopAll()
	}
	if s.baseCancel != nil {
		s.baseCancel()
	}
	done := make(chan struct{})
	go func() {
		s.jobWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
	}
}

// CSRFToken returns the active per-session CSRF token (useful in tests).
func (s *Server) CSRFToken() string { return s.csrfToken }

// Handler builds the hardened HTTP handler with Host, Origin, CSP, and CSRF enforcement.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/app.js", s.handleAppJS)
	mux.HandleFunc("/logo.png", s.handleLogo)
	mux.HandleFunc("/api/local/status", s.handleLocalStatus)
	mux.HandleFunc("/api/catalog/search", s.handleCatalogSearch)
	mux.HandleFunc("/api/catalog/repo", s.handleCatalogRepo)
	mux.HandleFunc("/api/discover", s.handleCatalogSearch)
	mux.HandleFunc("/api/repo", s.handleCatalogRepo)
	mux.HandleFunc("/api/jobs", s.handleJobs)
	mux.HandleFunc("/api/jobs/pull", s.handlePullJob)
	mux.HandleFunc("/api/jobs/cancel", s.handleCancelJob)
	mux.HandleFunc("/api/cross-seed/scan", s.handleCrossSeedScan)
	mux.HandleFunc("/api/cross-seed/scan/cancel", s.handleCrossSeedScanCancel)
	mux.HandleFunc("/api/cross-seed/seed", s.handleCrossSeedSeed)
	mux.HandleFunc("/api/seed/control", s.handleSeedControl)
	mux.HandleFunc("/api/seed/config", s.handleSeedConfig)
	mux.HandleFunc("/api/seed/rm", s.handleSeedRemove)
	mux.HandleFunc("/api/dedupe", s.handleDedupe)
	mux.HandleFunc("/api/find", s.handleFindFile)
	mux.HandleFunc("/api/update-check", s.handleUpdateCheck)
	mux.HandleFunc("/api/run/start", s.handleRunStart)
	mux.HandleFunc("/api/run/stop", s.handleRunStop)
	mux.HandleFunc("/api/run/status", s.handleRunStatus)
	mux.HandleFunc("/api/models", s.handleModelsList)
	mux.HandleFunc("/api/models/remove", s.handleModelsRemove)
	mux.HandleFunc("/api/hwfit", s.handleHWFit)
	mux.HandleFunc("/api/nat", s.handleNATStatus)
	return s.withSecurityMiddleware(mux)
}

func (s *Server) withSecurityMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 1. Block DNS rebinding & cross-site browser probes: Host must be loopback,
		// Sec-Fetch-Site must be absent/"none"/"same-origin", and any Origin header (even on GET/HEAD)
		// must match this loopback host exactly.
		if !isLoopbackHostHeader(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if site := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); site != "" &&
			!strings.EqualFold(site, "none") && !strings.EqualFold(site, "same-origin") {
			http.Error(w, "cross-site requests are not served", http.StatusForbidden)
			return
		}
		if orig := strings.TrimSpace(r.Header.Get("Origin")); orig != "" && !isMatchingLoopbackOrigin(orig, r.Host) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden origin"})
			return
		}

		// 2. Hardened browser headers (zero inline script execution, same-origin resource isolation).
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")

		// 3. Enforce per-session CSRF token on all state-changing methods.
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			gotTok := r.Header.Get("X-OpenFace-Token")
			if subtle.ConstantTimeCompare([]byte(gotTok), []byte(s.csrfToken)) != 1 {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "missing or invalid CSRF token"})
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

func isLoopbackHostHeader(hostHeader string) bool {
	h := strings.TrimSpace(hostHeader)
	if h == "" {
		return false
	}
	host := h
	if strings.HasPrefix(h, "[") {
		if parsedHost, portStr, err := net.SplitHostPort(h); err == nil {
			if p, perr := strconv.Atoi(portStr); perr != nil || p < 1 || p > 65535 {
				return false
			}
			host = parsedHost
		} else if strings.HasSuffix(h, "]") && strings.Count(h, "[") == 1 && strings.Count(h, "]") == 1 {
			host = h[1 : len(h)-1]
		} else {
			return false
		}
	} else if strings.Contains(h, ":") {
		parsedHost, portStr, err := net.SplitHostPort(h)
		if err != nil {
			return false
		}
		if p, perr := strconv.Atoi(portStr); perr != nil || p < 1 || p > 65535 {
			return false
		}
		host = parsedHost
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isMatchingLoopbackOrigin(origin, reqHost string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if !isLoopbackHostHeader(u.Host) {
		return false
	}
	return strings.EqualFold(u.Host, strings.TrimSpace(reqHost))
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(s.indexHTML)
}

func (s *Server) handleAppJS(w http.ResponseWriter, r *http.Request) {
	raw, err := uiAssets.ReadFile("app.js")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *Server) handleLogo(w http.ResponseWriter, r *http.Request) {
	raw, err := uiAssets.ReadFile("logo.png")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *Server) handleLocalStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET required"})
		return
	}
	var st any = map[string]any{}
	if s.cfg.StatusProvider != nil {
		st = s.cfg.StatusProvider()
	}
	s.mu.Lock()
	scan := s.lastScan
	scanning := s.scanning
	scanStatus := s.scanStatus
	scanError := s.scanError
	seedCfg := s.loadSeedUIConfig()
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"version":     s.cfg.Version,
		"catalog_api": s.cfg.CatalogAPI,
		"offline":     s.cfg.Offline,
		"status":      st,
		"seed_config": seedCfg,
		"last_scan":   scan,
		"scanning":    scanning,
		"scan_status": scanStatus,
		"scan_error":  scanError,
	})
}

func (s *Server) handleCatalogSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET required"})
		return
	}
	if s.cfg.Offline {
		s.serveOfflineCatalogSearch(w, r, nil)
		return
	}
	q := url.Values{}
	for _, k := range []string{"q", "type", "format", "official", "tier", "status", "health", "limit", "offset", "page", "sort"} {
		if v := strings.TrimSpace(r.URL.Query().Get(k)); v != "" {
			q.Set(k, v)
		}
	}
	if q.Get("limit") == "" {
		q.Set("limit", "18")
	}
	q.Set("slim", "1")
	target := s.cfg.CatalogAPI + "/api/v1/repos?" + q.Encode()
	status, body, shouldFallback, err := s.fetchCatalogUpstream(r.Context(), target)
	if shouldFallback {
		s.serveOfflineCatalogSearch(w, r, err)
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "catalog unreachable: " + err.Error()})
		return
	}
	if status == http.StatusOK {
		s.noteCatalogSearchEntries(body)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func btNativeCacheKey(repoType, repoID, subset string) string {
	rt := strings.ToLower(strings.TrimSpace(repoType))
	if rt != "dataset" {
		rt = "model"
	}
	return rt + "\x00" + strings.ToLower(strings.TrimSpace(repoID)) + "\x00" + strings.ToLower(strings.TrimSpace(subset))
}

func (s *Server) recordBTNativeEntry(e *catalog.Entry) {
	if e == nil || strings.TrimSpace(e.Manifest.RepoID) == "" {
		return
	}
	key := btNativeCacheKey(e.Manifest.RepoType, e.Manifest.RepoID, e.Manifest.Subset)
	isBT := catalog.IsBitTorrentNativeEntry(e)
	s.mu.Lock()
	if s.btNativeRepos == nil {
		s.btNativeRepos = make(map[string]bool)
	}
	if isBT {
		if len(s.btNativeRepos) < 4096 {
			s.btNativeRepos[key] = true
		}
	} else {
		delete(s.btNativeRepos, key)
	}
	s.mu.Unlock()
}

func (s *Server) noteCatalogSearchEntries(body []byte) {
	var payload struct {
		Items []catalog.Entry `json:"items"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return
	}
	for i := range payload.Items {
		s.recordBTNativeEntry(&payload.Items[i])
	}
}

func (s *Server) noteCatalogRepoEntry(body []byte) {
	var entry catalog.Entry
	if err := json.Unmarshal(body, &entry); err != nil {
		return
	}
	s.recordBTNativeEntry(&entry)
}

func (s *Server) isKnownBitTorrentNative(repoType, repoID, subset string) bool {
	key := btNativeCacheKey(repoType, repoID, subset)
	s.mu.Lock()
	ok := s.btNativeRepos[key]
	s.mu.Unlock()
	return ok
}

func isValidRevisionParam(raw string) bool {
	if raw == "" || len(raw) > 64 {
		return false
	}
	if raw == "." || strings.Contains(raw, "..") || strings.ContainsAny(raw, "/\\ \t\r\n") || strings.HasPrefix(raw, "-") {
		return false
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func (s *Server) handleCatalogRepo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET required"})
		return
	}
	repoType := strings.TrimSpace(r.URL.Query().Get("type"))
	if repoType != "model" && repoType != "dataset" {
		repoType = "model"
	}
	repoID := strings.TrimSpace(r.URL.Query().Get("repo"))
	if !isValidRepoID(repoID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid repo_id"})
		return
	}
	sub := strings.TrimSpace(r.URL.Query().Get("subset"))
	rawRev := r.URL.Query().Get("rev")
	if rawRev == "" {
		rawRev = r.URL.Query().Get("revision")
	}
	rev := ""
	if rawRev != "" {
		if strings.EqualFold(rawRev, "main") {
			rev = ""
		} else if !isValidRevisionParam(rawRev) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid rev parameter"})
			return
		} else {
			rev = rawRev
		}
	}
	if s.cfg.Offline {
		s.serveOfflineCatalogRepo(w, r, repoType, repoID, sub, rev, nil)
		return
	}
	target := fmt.Sprintf("%s/api/v1/repos/%s/%s", s.cfg.CatalogAPI, repoType, repoID)
	if rev != "" {
		target = fmt.Sprintf("%s/api/v1/repos/%s/%s/revisions/%s", s.cfg.CatalogAPI, repoType, repoID, url.PathEscape(rev))
	}
	if sub != "" {
		target += "?subset=" + url.QueryEscape(sub)
	}
	status, body, shouldFallback, err := s.fetchCatalogUpstream(r.Context(), target)
	if shouldFallback {
		s.serveOfflineCatalogRepo(w, r, repoType, repoID, sub, rev, err)
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "catalog unreachable: " + err.Error()})
		return
	}
	if status == http.StatusOK {
		s.noteCatalogRepoEntry(body)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (s *Server) handleJobs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET required"})
		return
	}
	s.mu.Lock()
	out := make([]Job, 0, len(s.jobOrder))
	for i := len(s.jobOrder) - 1; i >= 0; i-- {
		if j, ok := s.jobs[s.jobOrder[i]]; ok {
			cp := *j
			cp.Logs = append([]string(nil), j.Logs...)
			out = append(out, cp)
		}
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"jobs": out})
}

func (s *Server) handlePullJob(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req struct {
		RepoID        string `json:"repo_id"`
		RepoType      string `json:"repo_type"`
		Subset        string `json:"subset"`
		Revision      string `json:"revision"`
		Rev           string `json:"rev"`
		Include       string `json:"include"`
		ExactFile     string `json:"exact_file"`
		MMProjFile    string `json:"mmproj_file"`
		IncludeMMProj *bool  `json:"include_mmproj"`
		OutDir           string `json:"out_dir"`
		UseP2P           bool   `json:"p2p"`
		BitTorrentNative bool   `json:"bittorrent_native"`
		UpstreamStatus   string `json:"upstream_status"`
		HFCache          bool   `json:"hf_cache"`
		SeedAfter     bool   `json:"seed"`
		Ollama        bool   `json:"ollama"`
		OllamaName    string `json:"ollama_name"`
		LMStudio      bool   `json:"lmstudio"`
		ComfyUI       bool   `json:"comfyui"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	repoID := strings.TrimSpace(req.RepoID)
	if !isValidRepoID(repoID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid repository ID (expected repo or org/repo)"})
		return
	}
	repoType := strings.TrimSpace(req.RepoType)
	if repoType == "" {
		repoType = "model"
	}
	if repoType != "model" && repoType != "dataset" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "repo_type must be model or dataset"})
		return
	}
	subset := strings.TrimSpace(req.Subset)
	if subset != "" && (!validSubsetRe.MatchString(subset) || strings.Contains(subset, "..")) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid subset label"})
		return
	}
	rawRev := req.Revision
	if rawRev == "" {
		rawRev = req.Rev
	}
	rev := ""
	if rawRev != "" && !strings.EqualFold(rawRev, "main") {
		if !isValidRevisionParam(rawRev) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid revision parameter"})
			return
		}
		rev = rawRev
	}
	inc := strings.TrimSpace(req.Include)
	exactFile := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(req.ExactFile)), "/")
	if inc != "" && exactFile != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "include and exact_file are mutually exclusive"})
		return
	}
	var outDir string
	if strings.TrimSpace(req.OutDir) != "" {
		cleaned, ok := cleanOutDir(req.OutDir)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid out_dir path"})
			return
		}
		outDir = cleaned
	}
	args := []string{"pull", "--catalog", s.cfg.CatalogAPI, "--type", repoType, "--repo", repoID}
	if subset != "" {
		args = append(args, "--subset", subset)
	}
	if rev != "" {
		args = append(args, "--rev", rev)
	}
	if strings.TrimSpace(s.cfg.TrustedWitnesses) != "" {
		args = append(args, "--trusted-witnesses", strings.TrimSpace(s.cfg.TrustedWitnesses))
	}
	if s.cfg.AllowUnverified {
		args = append(args, "--allow-unverified")
	}
	isBTNative := req.BitTorrentNative ||
		strings.EqualFold(strings.TrimSpace(req.UpstreamStatus), catalog.UpstreamBitTorrentNative) ||
		s.isKnownBitTorrentNative(repoType, repoID, subset)
	if !isBTNative && !req.UseP2P && !s.cfg.Offline && strings.TrimSpace(s.cfg.SnapshotCacheDir) != "" {
		if entries, _, snapErr := s.loadOfflineSnapshot(r.Context()); snapErr == nil {
			if found, ok := findOfflineRepoEntry(entries, repoType, repoID, subset); ok {
				isBTNative = catalog.IsBitTorrentNativeEntry(&found)
			}
		}
	}
	if s.cfg.Offline {
		args = append(args, "--offline", "--p2p")
	} else if req.UseP2P {
		args = append(args, "--p2p")
	} else if !isBTNative {
		args = append(args, "--http")
	}
	if req.HFCache {
		args = append(args, "--hf-cache")
	} else if outDir != "" {
		args = append(args, "--out", outDir)
	}
	mmprojFile := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(req.MMProjFile)), "/")
	wantMMProj := req.IncludeMMProj == nil || *req.IncludeMMProj
	if mmprojFile != "" && wantMMProj {
		lowerMM := strings.ToLower(mmprojFile)
		if len(mmprojFile) > 256 || strings.Contains(mmprojFile, "..") || strings.ContainsAny(mmprojFile, "\\\x00\r\n:") ||
			strings.HasPrefix(mmprojFile, "-") || !strings.HasSuffix(lowerMM, ".gguf") || !strings.Contains(lowerMM, "mmproj") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid mmproj_file path"})
			return
		}
	}
	if exactFile != "" {
		if len(exactFile) > 256 || strings.Contains(exactFile, "..") || strings.ContainsAny(exactFile, "\\\x00\r\n:") || strings.HasPrefix(exactFile, "-") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid exact_file path"})
			return
		}
		args = append(args, "--file", exactFile)
		if mmprojFile != "" && wantMMProj && mmprojFile != exactFile {
			args = append(args, "--file", mmprojFile)
		}
	} else if inc != "" {
		if !validGlobRe.MatchString(inc) || strings.Contains(inc, "..") || strings.HasPrefix(inc, "-") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid include pattern"})
			return
		}
		args = append(args, "--include", inc)
		if mmprojFile != "" && wantMMProj && mmprojFile != inc {
			args = append(args, "--include", mmprojFile)
		}
	}
	if req.IncludeMMProj != nil && !*req.IncludeMMProj {
		args = append(args, "--no-mmproj")
	}
	if req.SeedAfter {
		args = append(args, "--seed")
	} else {
		args = append(args, "--no-seed")
	}
	if req.Ollama {
		args = append(args, "--ollama")
		if on := strings.TrimSpace(req.OllamaName); on != "" {
			if !validOllamaName.MatchString(on) || strings.Contains(on, "..") {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid ollama model name"})
				return
			}
			args = append(args, "--ollama-name", on)
		}
	}
	if req.LMStudio {
		args = append(args, "--lmstudio")
	}
	if req.ComfyUI {
		args = append(args, "--comfyui")
	}

	title := "Pull " + repoID
	if subset != "" {
		title += " [" + subset + "]"
	}
	if exactFile != "" {
		title += " (" + filepath.Base(exactFile) + ")"
	} else if inc != "" {
		title += " (" + inc + ")"
	}
	job, err := s.startSubprocessJob("pull", title, args)
	if err != nil {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	s.mu.Lock()
	j, ok := s.jobs[strings.TrimSpace(req.ID)]
	if ok && j.Status == "running" && j.cancel != nil {
		j.Status = "canceled"
		j.FinishedAt = time.Now().UTC()
		j.cancel()
		if upd, hasPending := s.getPendingPolicyUpdate(j.ID); hasPending {
			s.reconcilePendingPolicyLocked(upd, context.Canceled)
		}
	}
	s.mu.Unlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "job not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "canceled", "id": req.ID})
}

func cleanExtraDir(raw string) (string, bool) {
	p := strings.TrimSpace(raw)
	if p == "" || len(p) > 512 || strings.ContainsAny(p, "\r\n\x00") {
		return "", false
	}
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			p = home
		}
	} else if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~\\") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			p = filepath.Join(home, p[2:])
		}
	}
	cleaned := filepath.Clean(p)
	if cleaned == "" || strings.HasPrefix(cleaned, "-") {
		return "", false
	}
	return cleaned, true
}

func cleanOutDir(raw string) (string, bool) {
	p := strings.TrimSpace(raw)
	if p == "" || len(p) > 512 {
		return "", false
	}
	if strings.ContainsAny(p, "\r\n\x00;|&$`<>\"'") {
		return "", false
	}
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return "", false
		}
	}
	if strings.HasPrefix(p, "-") {
		return "", false
	}
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			p = home
		}
	} else if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~\\") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			p = filepath.Join(home, p[2:])
		}
	}
	cleaned := filepath.Clean(p)
	if cleaned == "" || strings.HasPrefix(cleaned, "-") {
		return "", false
	}
	return cleaned, true
}

func formatScanBytes(n int64) string {
	if n < 1000 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	val := float64(n)
	idx := -1
	for val >= 1000 && idx < len(units)-1 {
		val /= 1000
		idx++
	}
	return fmt.Sprintf("%.1f %s", val, units[idx])
}

func (s *Server) handleCrossSeedScan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req struct {
		Auto      bool     `json:"auto"`
		ExtraDirs []string `json:"dirs"`
		Refresh   bool     `json:"refresh"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if !req.Auto && len(req.ExtraDirs) == 0 {
		req.Auto = true
	}

	var validExtra []string
	for _, raw := range req.ExtraDirs {
		if cleaned, ok := cleanExtraDir(raw); ok {
			validExtra = append(validExtra, cleaned)
		} else if strings.TrimSpace(raw) != "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid directory path"})
			return
		}
	}

	s.mu.Lock()
	if s.scanning {
		s.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a local scan is already in progress"})
		return
	}
	scanCtx, scanCancel := context.WithCancel(s.baseCtx)
	s.scanSeq++
	mySeq := s.scanSeq
	s.scanning = true
	s.scanCancel = scanCancel
	s.scanStatus = "Discovering local model caches…"
	s.scanError = ""
	s.mu.Unlock()

	s.jobWG.Add(1)
	go func() {
		defer s.jobWG.Done()
		defer scanCancel()
		defer func() {
			if rec := recover(); rec != nil {
				s.mu.Lock()
				if s.scanSeq == mySeq {
					s.scanError = fmt.Sprintf("scan panicked: %v", rec)
					s.scanStatus = "Scan failed"
					s.scanning = false
					s.scanCancel = nil
				}
				s.mu.Unlock()
				return
			}
			s.mu.Lock()
			if s.scanSeq == mySeq {
				s.scanning = false
				s.scanCancel = nil
			}
			s.mu.Unlock()
		}()

		setStatus := func(msg string) {
			s.mu.Lock()
			if s.scanSeq == mySeq {
				s.scanStatus = msg
			}
			s.mu.Unlock()
		}
		setErr := func(msg string) {
			s.mu.Lock()
			if s.scanSeq == mySeq {
				s.scanError = msg
				s.scanStatus = "Scan failed"
			}
			s.mu.Unlock()
		}

		var dirs []string
		var discovered []crossseed.DiscoveredSource
		if req.Auto {
			discovered = crossseed.DiscoverDefaultModelDirs()
			for _, src := range discovered {
				dirs = append(dirs, src.Path)
			}
		}
		dirs = append(dirs, validExtra...)

		if scanCtx.Err() != nil {
			return
		}
		if len(dirs) == 0 {
			sum := &scanSummary{
				ScannedAt:   time.Now().UTC(),
				Discovered:  discovered,
				DirsScanned: []string{},
				Result:      &crossseed.ScanResult{},
			}
			s.mu.Lock()
			if s.scanSeq == mySeq {
				s.lastScan = sum
				s.scanStatus = "Scan complete (no local model folders found)"
			}
			s.mu.Unlock()
			return
		}

		setStatus("Loading Ed25519-verified catalog snapshot…")
		entries, _, err := snapshotcache.Load(scanCtx, snapshotcache.Options{
			APIURL:              s.cfg.CatalogAPI,
			CacheDir:            s.cfg.SnapshotCacheDir,
			ForceRefresh:        req.Refresh && !s.cfg.Offline,
			OfflineOnly:         s.cfg.Offline,
			TrustedWitnessesCSV: s.cfg.TrustedWitnesses,
			AllowUnverified:     s.cfg.AllowUnverified,
			Client:              s.httpClient,
		})
		if err != nil {
			if scanCtx.Err() != nil {
				return
			}
			setErr("load verified catalog snapshot: " + err.Error())
			return
		}
		if scanCtx.Err() != nil {
			return
		}

		setStatus(fmt.Sprintf("Scanning %d folder(s) by exact size + SHA-256…", len(dirs)))
		idx := snapshotcache.BuildFileIndex(entries)
		res, err := crossseed.ScanContext(scanCtx, idx, crossseed.ScanOptions{
			Dirs:          dirs,
			HashCachePath: crossseed.DefaultHashCachePath(),
			OnProgress: func(hashedFiles int, hashedBytes int64, currentPath string) {
				if scanCtx.Err() != nil {
					return
				}
				base := filepath.Base(currentPath)
				setStatus(fmt.Sprintf("Hashed %d candidate(s) (%s) · %s", hashedFiles, formatScanBytes(hashedBytes), base))
			},
		})
		if err != nil {
			if scanCtx.Err() != nil {
				return
			}
			setErr(err.Error())
			return
		}
		if scanCtx.Err() != nil {
			return
		}

		sum := &scanSummary{
			ScannedAt:   time.Now().UTC(),
			Discovered:  discovered,
			DirsScanned: dirs,
			Result:      res,
		}
		s.mu.Lock()
		if s.scanSeq == mySeq {
			s.lastScan = sum
			s.scanStatus = fmt.Sprintf("Scan complete · %d archive(s) matched", len(res.Matches))
			s.scanError = ""
		}
		s.mu.Unlock()
	}()

	writeJSON(w, http.StatusAccepted, map[string]any{
		"scanning":    true,
		"scan_status": "Discovering local model caches…",
	})
}

func (s *Server) handleCrossSeedScanCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	s.mu.Lock()
	wasScanning := s.scanning
	cancel := s.scanCancel
	if wasScanning {
		s.scanSeq++
		s.scanning = false
		s.scanCancel = nil
		s.scanStatus = "Scan canceled"
		s.scanError = ""
	}
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"canceled":    wasScanning,
		"scanning":    false,
		"scan_status": "Scan canceled",
	})
}

func (s *Server) handleCrossSeedSeed(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req struct {
		Auto      bool     `json:"auto"`
		ExtraDirs []string `json:"dirs"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	args := []string{"cross-seed", "--api", s.cfg.CatalogAPI, "--daemon"}
	if strings.TrimSpace(s.cfg.SeedHome) != "" {
		args = append(args, "--home", filepath.Clean(s.cfg.SeedHome))
	}
	if strings.TrimSpace(s.cfg.TrustedWitnesses) != "" {
		args = append(args, "--trusted-witnesses", strings.TrimSpace(s.cfg.TrustedWitnesses))
	}
	if s.cfg.AllowUnverified {
		args = append(args, "--allow-unverified")
	}
	var validDirs []string
	for _, raw := range req.ExtraDirs {
		if cleaned, ok := cleanExtraDir(raw); ok {
			validDirs = append(validDirs, cleaned)
		} else if strings.TrimSpace(raw) != "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid directory path"})
			return
		}
	}
	if !req.Auto && len(validDirs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enable auto discovery or supply at least one valid directory"})
		return
	}
	if req.Auto {
		args = append(args, "--auto")
	}
	for _, d := range validDirs {
		args = append(args, "--dir", d)
	}
	job, err := s.startSubprocessJob("cross-seed", "Cross-Seed Matched Weights (0 Extra Disk)", args)
	if err != nil {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleSeedControl(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req struct {
		Action    string `json:"action"` // "on", "off", "cap"
		MaxUpload string `json:"max_upload"`
		Autostart bool   `json:"autostart"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	capStr := strings.TrimSpace(req.MaxUpload)
	switch req.Action {
	case "on":
		if capStr != "" && !validUploadCap.MatchString(capStr) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid max_upload value"})
			return
		}
	case "off":
	case "cap":
		if !validUploadCap.MatchString(capStr) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid max_upload value (e.g. 5MB, 25MB, 0)"})
			return
		}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "action must be on, off, or cap"})
		return
	}

	s.mu.Lock()
	if running := s.countRunningJobsLocked(); running >= maxConcurrentJobs {
		s.mu.Unlock()
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"error": fmt.Sprintf("too many active jobs (%d running); wait for one to finish or cancel an active task", running),
		})
		return
	}
	prevDaemonHash := s.currentDaemonPolicyHash()
	savedSeedCfg := s.loadSeedUIConfig()
	pendingResets := s.computePendingDaemonResets(savedSeedCfg)

	var args []string
	var title string
	var nextPaused *bool
	spawningSeedOn := false
	switch req.Action {
	case "on":
		spawningSeedOn = true
		args = []string{"seed", "on", "--api", s.cfg.CatalogAPI}
		if strings.TrimSpace(s.cfg.SeedHome) != "" {
			args = append(args, "--home", filepath.Clean(s.cfg.SeedHome))
		}
		if req.Autostart {
			args = append(args, "--autostart")
		}
		if capStr != "" {
			args = append(args, "--max-upload", capStr)
		}
		args = appendSeedControlFlagsWithResets(args, savedSeedCfg, pendingResets)
		title = "Start Background Seeder"
		p := false
		nextPaused = &p
	case "off":
		args = []string{"seed", "off"}
		if strings.TrimSpace(s.cfg.SeedHome) != "" {
			args = append(args, "--home", filepath.Clean(s.cfg.SeedHome))
		}
		title = "Stop Background Seeder"
		p := true
		nextPaused = &p
	case "cap":
		spawningSeedOn = true
		args = []string{"seed", "on", "--api", s.cfg.CatalogAPI, "--max-upload", capStr}
		if strings.TrimSpace(s.cfg.SeedHome) != "" {
			args = append(args, "--home", filepath.Clean(s.cfg.SeedHome))
		}
		args = appendSeedControlFlagsWithResets(args, savedSeedCfg, pendingResets)
		title = "Update Upload Cap (" + capStr + ")"
		p := false
		nextPaused = &p
	}

	job, ctx, cancel, err := s.registerSubprocessJobLocked("seed", title, args)
	if err != nil {
		s.mu.Unlock()
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
		return
	}
	if nextPaused != nil {
		oldDiskHash := strings.TrimSpace(savedSeedCfg.DaemonPolicyHash)
		hadExplicit := len(savedSeedCfg.ExplicitControls) > 0
		savedSeedCfg.Paused = *nextPaused
		if hadExplicit {
			savedSeedCfg.DaemonPolicyHash = prevDaemonHash
		}
		if s.saveSeedUIConfig(savedSeedCfg) == nil && hadExplicit && oldDiskHash != savedSeedCfg.DaemonPolicyHash {
			s.advancePendingPolicyPrevHash(oldDiskHash, savedSeedCfg.DaemonPolicyHash)
		}
	}
	if spawningSeedOn {
		targetHash := computePolicyHashFromSeedUIConfig(savedSeedCfg)
		s.setPendingPolicyUpdate(job.ID, pendingPolicyUpdate{
			prevHash:   prevDaemonHash,
			targetHash: targetHash,
		})
	}
	s.mu.Unlock()

	s.launchSubprocessJob(job.ID, ctx, cancel, args)
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleSeedRemove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req struct {
		Repo string `json:"repo"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	target := strings.TrimSpace(req.Repo)
	if !isValidRepoID(target) && !validHex64Re.MatchString(target) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid repo identifier (expected repo, org/repo, or 64-char hex infohash)"})
		return
	}
	args := []string{"seed", "rm"}
	if strings.TrimSpace(s.cfg.SeedHome) != "" {
		args = append(args, "--home", filepath.Clean(s.cfg.SeedHome))
	}
	args = append(args, target)
	job, err := s.startSubprocessJob("seed", "Remove Seeded Archive ("+target+")", args)
	if err != nil {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleDedupe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req struct {
		Apply   bool     `json:"apply"`
		DryRun  *bool    `json:"dry_run"`
		Dirs    []string `json:"dirs"`
		MinSize string   `json:"min_size"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	apply := req.Apply
	if req.DryRun != nil && *req.DryRun {
		apply = false
	}
	args := []string{"dedupe"}
	for _, raw := range req.Dirs {
		if cleaned, ok := cleanExtraDir(raw); ok {
			args = append(args, "--dir", cleaned)
		} else if strings.TrimSpace(raw) != "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid directory path"})
			return
		}
	}
	if ms := strings.TrimSpace(req.MinSize); ms != "" {
		if ms == "0" || !validUploadCap.MatchString(ms) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid min_size value (e.g. 1MB, 10MB)"})
			return
		}
		args = append(args, "--min-size", ms)
	}
	title := "Reclaim Disk — Dedupe Dry-Run Scan"
	if apply {
		args = append(args, "--apply")
		title = "Reclaim Disk — Apply Dedupe Hardlinks"
	}
	job, err := s.startSubprocessJob("dedupe", title, args)
	if err != nil {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) resolveSeedHome() string {
	if h := strings.TrimSpace(s.cfg.SeedHome); h != "" {
		return filepath.Clean(h)
	}
	if env := strings.TrimSpace(os.Getenv("OPENFACE_HOME")); env != "" {
		return filepath.Join(env, "seed")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".openface", "seed")
	}
	return filepath.Join(os.TempDir(), "openface-seed")
}

func (s *Server) seedUIConfigPath() string {
	return filepath.Join(s.resolveSeedHome(), "localui_config.json")
}

func formatDecimalByteValue(val float64, suffix string) string {
	s := fmt.Sprintf("%.2f", val)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(s, "0")
		s = strings.TrimRight(s, ".")
	}
	return s + suffix
}

func formatSeedConfigByteSize(n int64) string {
	if n <= 0 {
		return ""
	}
	type unitDef struct {
		suffix string
		mult   int64
		clean  int64
	}
	exactUnits := []unitDef{
		{"TB", 1_000_000_000_000, 999999},
		{"TiB", 1 << 40, 999999},
		{"GB", 1_000_000_000, 999},
		{"GiB", 1 << 30, 1023},
		{"MB", 1_000_000, 999},
		{"MiB", 1 << 20, 1023},
		{"KB", 1_000, 999},
		{"KiB", 1 << 10, 1023},
	}
	// 1. Clean exact binary/decimal integer multiples first (e.g. 15MB, 10GB, 1MiB, 2KiB).
	for _, u := range exactUnits {
		if n%u.mult == 0 {
			q := n / u.mult
			if q > 0 && q <= u.clean {
				return fmt.Sprintf("%d%s", q, u.suffix)
			}
		}
	}
	// 2. Exact bytes when within the 6-digit validator ceiling (e.g. 1500 -> "1500B", 1536 -> "1536B").
	if n <= 999999 {
		return fmt.Sprintf("%dB", n)
	}
	// 3. Exact 2-decimal formatting (e.g. 1500000 -> "1.5MB", 1500000000 -> "1.5GB"),
	// verified against seeder.ParseByteSize and validMinFreeDiskRe so float64 truncation
	// can never silently lose bytes.
	for _, u := range exactUnits {
		if n >= u.mult {
			cand := formatDecimalByteValue(float64(n)/float64(u.mult), u.suffix)
			if validMinFreeDiskRe.MatchString(cand) {
				if parsed, err := seeder.ParseByteSize(cand); err == nil && parsed == n {
					return cand
				}
			}
		}
	}
	// 4. Exact integer multiples up to 999999 (e.g. 1140000 -> "1140KB" where 1.14MB truncates in float64).
	for _, u := range exactUnits {
		if n%u.mult == 0 {
			q := n / u.mult
			if q > 0 && q <= 999999 {
				return fmt.Sprintf("%d%s", q, u.suffix)
			}
		}
	}
	// 5. High-precision 2-decimal fallback (finest fitting decimal unit first, e.g. 1234567 -> "1234.57KB")
	// before falling back to lossy integer division.
	for _, u := range []unitDef{
		{"KB", 1_000, 999999},
		{"MB", 1_000_000, 999999},
		{"GB", 1_000_000_000, 999999},
		{"TB", 1_000_000_000_000, 999999},
	} {
		if n >= u.mult {
			cand := formatDecimalByteValue(float64(n)/float64(u.mult), u.suffix)
			if validMinFreeDiskRe.MatchString(cand) {
				if parsed, err := seeder.ParseByteSize(cand); err == nil && parsed > 0 {
					return cand
				}
			}
		}
	}
	// 6. Defensive integer fallback.
	for _, u := range []unitDef{
		{"TB", 1_000_000_000_000, 999999},
		{"GB", 1_000_000_000, 999999},
		{"MB", 1_000_000, 999999},
		{"KB", 1_000, 999999},
		{"B", 1, 999999},
	} {
		if n >= u.mult {
			q := n / u.mult
			if q > 0 && q <= 999999 {
				return fmt.Sprintf("%d%s", q, u.suffix)
			}
		}
	}
	return ""
}

var knownSeedControlKeys = map[string]bool{
	"max_download":  true,
	"schedule":      true,
	"pin":           true,
	"models_only":   true,
	"only_org":      true,
	"min_free_disk": true,
	"upnp":          true,
}

func hasNonNullRawKey(rawFields map[string]json.RawMessage, key string) bool {
	rawVal, ok := rawFields[key]
	if !ok {
		return false
	}
	trimmed := strings.TrimSpace(string(rawVal))
	return trimmed != "" && trimmed != "null"
}

func sortedControlKeys(set map[string]bool) []string {
	if len(set) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		if knownSeedControlKeys[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func mergeExplicitControls(existing, added []string) []string {
	set := make(map[string]bool, len(existing)+len(added))
	for _, k := range existing {
		if knownSeedControlKeys[k] {
			set[k] = true
		}
	}
	for _, k := range added {
		if knownSeedControlKeys[k] {
			set[k] = true
		}
	}
	return sortedControlKeys(set)
}

func computePolicyHashFromValues(
	maxDownBps int64,
	schedule string,
	pins []string,
	modelsOnly bool,
	onlyOrgs []string,
	minFreeBytes int64,
	disableUPnP bool,
) string {
	if maxDownBps < 0 {
		maxDownBps = 0
	}
	if minFreeBytes < 0 {
		minFreeBytes = 0
	}
	normStrList := func(vals []string) []string {
		seen := make(map[string]bool, len(vals))
		out := make([]string, 0, len(vals))
		for _, entry := range vals {
			for _, part := range strings.Split(entry, ",") {
				s := strings.ToLower(strings.TrimSpace(part))
				if s == "" || s == "none" || seen[s] {
					continue
				}
				seen[s] = true
				out = append(out, s)
			}
		}
		sort.Strings(out)
		return out
	}
	payload := struct {
		MaxDownloadBps    int64    `json:"max_download_bps"`
		BandwidthSchedule string   `json:"bandwidth_schedule"`
		PinnedRepos       []string `json:"pinned_repos"`
		ModelsOnly        bool     `json:"models_only"`
		OnlyOrgs          []string `json:"only_orgs"`
		MinFreeDiskBytes  int64    `json:"min_free_disk_bytes"`
		DisableUPnP       bool     `json:"disable_upnp"`
	}{
		MaxDownloadBps:    maxDownBps,
		BandwidthSchedule: strings.TrimSpace(schedule),
		PinnedRepos:       normStrList(pins),
		ModelsOnly:        modelsOnly,
		OnlyOrgs:          normStrList(onlyOrgs),
		MinFreeDiskBytes:  minFreeBytes,
		DisableUPnP:       disableUPnP,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// computeDaemonPolicyHash parses <seedHome>/config.json and computes a deterministic SHA-256
// hex digest over ONLY the seeder policy fields (excluding enabled, prompted, autostart,
// max_upload_bps, api, peer_id, region, listen_port, storage_budget, etc.).
// If config.json is empty or unreadable/invalid JSON, it returns "".
func computeDaemonPolicyHash(rawConfigJSON []byte) string {
	if len(bytes.TrimSpace(rawConfigJSON)) == 0 {
		return ""
	}
	var cliCfg struct {
		MaxDownloadBytesPerS int64    `json:"max_download_bps"`
		BandwidthSchedule    string   `json:"bandwidth_schedule"`
		PinnedRepos          []string `json:"pinned_repos"`
		ModelsOnly           bool     `json:"models_only"`
		OnlyOrgs             []string `json:"only_orgs"`
		MinFreeDiskBytes     int64    `json:"min_free_disk_bytes"`
		DisableUPnP          bool     `json:"disable_upnp"`
	}
	if json.Unmarshal(rawConfigJSON, &cliCfg) != nil {
		return ""
	}
	return computePolicyHashFromValues(
		cliCfg.MaxDownloadBytesPerS,
		cliCfg.BandwidthSchedule,
		cliCfg.PinnedRepos,
		cliCfg.ModelsOnly,
		cliCfg.OnlyOrgs,
		cliCfg.MinFreeDiskBytes,
		cliCfg.DisableUPnP,
	)
}

func computePolicyHashFromSeedUIConfig(cfg SeedUIConfig) string {
	var maxDownBps int64
	if md := strings.TrimSpace(cfg.MaxDownload); md != "" && md != "0" {
		if n, err := seeder.ParseByteSize(md); err == nil && n > 0 {
			maxDownBps = n
		}
	}
	var minFreeBytes int64
	if mfd := strings.TrimSpace(cfg.MinFreeDisk); mfd != "" && mfd != "0" {
		if n, err := seeder.ParseByteSize(mfd); err == nil && n > 0 {
			minFreeBytes = n
		}
	}
	var onlyOrgs []string
	if strings.TrimSpace(cfg.OnlyOrg) != "" {
		onlyOrgs = []string{cfg.OnlyOrg}
	}
	disableUPnP := cfg.UPnP != nil && !*cfg.UPnP
	return computePolicyHashFromValues(
		maxDownBps,
		cfg.Schedule,
		cfg.Pin,
		cfg.ModelsOnly,
		onlyOrgs,
		minFreeBytes,
		disableUPnP,
	)
}

func (s *Server) currentDaemonPolicyHash() string {
	rawDaemon, err := os.ReadFile(filepath.Join(s.resolveSeedHome(), "config.json"))
	if err != nil {
		return ""
	}
	return computeDaemonPolicyHash(rawDaemon)
}

func (s *Server) setPendingPolicyUpdate(jobID string, upd pendingPolicyUpdate) {
	if strings.TrimSpace(jobID) == "" {
		return
	}
	s.pendingPolicyMu.Lock()
	if s.pendingPolicyUpdates == nil {
		s.pendingPolicyUpdates = make(map[string]pendingPolicyUpdate)
	}
	s.pendingPolicyUpdates[jobID] = upd
	s.pendingPolicyMu.Unlock()
}

func (s *Server) getPendingPolicyUpdate(jobID string) (pendingPolicyUpdate, bool) {
	s.pendingPolicyMu.Lock()
	upd, ok := s.pendingPolicyUpdates[jobID]
	s.pendingPolicyMu.Unlock()
	return upd, ok
}

func (s *Server) popPendingPolicyUpdate(jobID string) (pendingPolicyUpdate, bool) {
	s.pendingPolicyMu.Lock()
	upd, ok := s.pendingPolicyUpdates[jobID]
	if ok {
		delete(s.pendingPolicyUpdates, jobID)
	}
	s.pendingPolicyMu.Unlock()
	return upd, ok
}

func (s *Server) advancePendingPolicyPrevHash(oldHash, newHash string) {
	if oldHash == newHash {
		return
	}
	s.pendingPolicyMu.Lock()
	for id, upd := range s.pendingPolicyUpdates {
		if upd.prevHash == oldHash {
			upd.prevHash = newHash
			s.pendingPolicyUpdates[id] = upd
		}
	}
	s.pendingPolicyMu.Unlock()
}

func (s *Server) snapshotPendingPolicyUpdates() []pendingPolicyUpdate {
	s.pendingPolicyMu.Lock()
	if len(s.pendingPolicyUpdates) == 0 {
		s.pendingPolicyMu.Unlock()
		return nil
	}
	out := make([]pendingPolicyUpdate, 0, len(s.pendingPolicyUpdates))
	for _, upd := range s.pendingPolicyUpdates {
		out = append(out, upd)
	}
	s.pendingPolicyMu.Unlock()
	return out
}

// reconcilePendingPolicyLocked reconciles localui_config.json's DaemonPolicyHash after a
// `seed on` job finishes or is canceled. Caller MUST hold s.mu.
func (s *Server) reconcilePendingPolicyLocked(upd pendingPolicyUpdate, jobErr error) {
	currentHash := s.currentDaemonPolicyHash()
	raw, err := os.ReadFile(s.seedUIConfigPath())
	if err != nil {
		return
	}
	var disk SeedUIConfig
	if json.Unmarshal(raw, &disk) != nil {
		return
	}
	oldDiskHash := strings.TrimSpace(disk.DaemonPolicyHash)
	if jobErr == nil {
		if oldDiskHash == upd.prevHash || (upd.targetHash != "" && oldDiskHash == upd.targetHash) {
			if oldDiskHash != currentHash {
				disk.DaemonPolicyHash = currentHash
				if s.saveSeedUIConfig(disk) == nil {
					s.advancePendingPolicyPrevHash(oldDiskHash, currentHash)
				}
			}
		}
		return
	}
	// Failed or canceled: only advance DaemonPolicyHash if config.json actually reached
	// upd.targetHash (e.g. `seed on` wrote config.json before a later daemon-launch error).
	// Otherwise leave DaemonPolicyHash intact at upd.prevHash so saved UI controls are never wiped.
	if upd.targetHash != "" && currentHash == upd.targetHash && oldDiskHash == upd.prevHash && oldDiskHash != currentHash {
		disk.DaemonPolicyHash = currentHash
		if s.saveSeedUIConfig(disk) == nil {
			s.advancePendingPolicyPrevHash(oldDiskHash, currentHash)
		}
	}
}

// resolveEffectiveUIControls determines which control fields in localui_config.json remain
// authoritative over CLI <seedHome>/config.json using deterministic DaemonPolicyHash matching.
// Unrelated writes (storage_budget / paused) do not mark control fields as explicit, non-policy
// rewrites of <seedHome>/config.json (e.g. `seed off`, `cross-seed --daemon`) preserve unsynced
// UI controls because the policy hash is unchanged, and any CLI policy edit changes the hash so
// CLI values take precedence cleanly regardless of filesystem mtime granularity or clock skew.
func resolveEffectiveUIControls(
	rawFields map[string]json.RawMessage,
	disk SeedUIConfig,
	hasDaemonCfg bool,
	currentDaemonHash string,
	pendingUpdates []pendingPolicyUpdate,
) map[string]bool {
	savedHash := strings.TrimSpace(disk.DaemonPolicyHash)
	hasMeta := hasNonNullRawKey(rawFields, "explicit_controls") || savedHash != ""
	if hasMeta {
		explicit := make(map[string]bool, len(disk.ExplicitControls))
		for _, k := range disk.ExplicitControls {
			if knownSeedControlKeys[k] {
				explicit[k] = true
			}
		}
		if len(explicit) == 0 {
			return nil
		}
		if !hasDaemonCfg || currentDaemonHash == "" {
			return explicit
		}
		if savedHash == currentDaemonHash {
			return explicit
		}
		for _, upd := range pendingUpdates {
			if upd.prevHash == savedHash && upd.targetHash != "" && upd.targetHash == currentDaemonHash {
				return explicit
			}
		}
		return nil
	}

	// Legacy localui_config.json without explicit_controls / daemon_policy_hash metadata.
	if hasDaemonCfg && currentDaemonHash != "" {
		return nil
	}
	explicit := make(map[string]bool)
	for k := range knownSeedControlKeys {
		if hasNonNullRawKey(rawFields, k) {
			explicit[k] = true
		}
	}
	if len(explicit) == 0 {
		return nil
	}
	return explicit
}

func (s *Server) loadSeedUIConfig() SeedUIConfig {
	cfg := SeedUIConfig{StorageBudget: "500GB"}

	// 1. Hydrate from CLI daemon <seedHome>/config.json when present so CLI-configured
	// policies are surfaced in the UI and preserved when localui_config.json is missing,
	// omits explicit overrides for a control field, or has a stale DaemonPolicyHash.
	daemonExplicitNoMinFreeDisk := false
	hasDaemonCfg := false
	currentDaemonHash := ""
	daemonCfgPath := filepath.Join(s.resolveSeedHome(), "config.json")
	if rawDaemon, err := os.ReadFile(daemonCfgPath); err == nil {
		hasDaemonCfg = true
		currentDaemonHash = computeDaemonPolicyHash(rawDaemon)
		var rawDaemonFields map[string]json.RawMessage
		_ = json.Unmarshal(rawDaemon, &rawDaemonFields)
		var cliCfg struct {
			Enabled               bool     `json:"enabled"`
			MaxDownloadBytesPerS  int64    `json:"max_download_bps"`
			BandwidthSchedule     string   `json:"bandwidth_schedule"`
			PinnedRepos           []string `json:"pinned_repos"`
			ModelsOnly            bool     `json:"models_only"`
			OnlyOrgs              []string `json:"only_orgs"`
			MinFreeDiskBytes      int64    `json:"min_free_disk_bytes"`
			MinFreeDiskConfigured bool     `json:"min_free_disk_configured,omitempty"`
			DisableUPnP           bool     `json:"disable_upnp"`
		}
		if json.Unmarshal(rawDaemon, &cliCfg) == nil {
			if cliCfg.MaxDownloadBytesPerS > 0 {
				if md, nErr := normalizeRateCap(formatSeedConfigByteSize(cliCfg.MaxDownloadBytesPerS)); nErr == nil && md != "" {
					cfg.MaxDownload = md
				}
			}
			if strings.TrimSpace(cliCfg.BandwidthSchedule) != "" {
				if sched, nErr := normalizeBandwidthSchedule(cliCfg.BandwidthSchedule); nErr == nil && sched != "" {
					cfg.Schedule = sched
				}
			}
			if len(cliCfg.PinnedRepos) > 0 {
				if pins, nErr := normalizePinList(cliCfg.PinnedRepos); nErr == nil && len(pins) > 0 {
					cfg.Pin = pins
				}
			}
			if cliCfg.ModelsOnly {
				cfg.ModelsOnly = true
			}
			if len(cliCfg.OnlyOrgs) > 0 {
				if orgs, nErr := normalizeOnlyOrgCSV(strings.Join(cliCfg.OnlyOrgs, ",")); nErr == nil && orgs != "" {
					cfg.OnlyOrg = orgs
				}
			}
			if cliCfg.MinFreeDiskBytes > 0 {
				if mfd, nErr := normalizeMinFreeDisk(formatSeedConfigByteSize(cliCfg.MinFreeDiskBytes)); nErr == nil && mfd != "" {
					cfg.MinFreeDisk = mfd
				}
			} else if cliCfg.MinFreeDiskBytes == 0 && (hasNonNullRawKey(rawDaemonFields, "min_free_disk_bytes") || cliCfg.MinFreeDiskConfigured || cliCfg.Enabled) {
				daemonExplicitNoMinFreeDisk = true
				cfg.MinFreeDisk = "0"
			}
			if cliCfg.DisableUPnP {
				v := false
				cfg.UPnP = &v
			}
		}
	}

	// 2. Overlay explicit localui_config.json values.
	localUISetMinFreeDisk := false
	uiCfgPath := s.seedUIConfigPath()
	raw, err := os.ReadFile(uiCfgPath)
	if err == nil {
		var disk SeedUIConfig
		var rawFields map[string]json.RawMessage
		if json.Unmarshal(raw, &disk) == nil {
			_ = json.Unmarshal(raw, &rawFields)
			if b := normalizeStorageBudget(disk.StorageBudget); b != "" {
				cfg.StorageBudget = b
			}
			cfg.Paused = disk.Paused
			cfg.UpdatedAt = disk.UpdatedAt

			explicit := resolveEffectiveUIControls(rawFields, disk, hasDaemonCfg, currentDaemonHash, s.snapshotPendingPolicyUpdates())
			if len(explicit) > 0 {
				cfg.ExplicitControls = sortedControlKeys(explicit)
				cfg.DaemonPolicyHash = strings.TrimSpace(disk.DaemonPolicyHash)
				if explicit["max_download"] {
					if md, err := normalizeRateCap(disk.MaxDownload); err == nil {
						cfg.MaxDownload = md
					}
				}
				if explicit["schedule"] {
					if sched, err := normalizeBandwidthSchedule(disk.Schedule); err == nil {
						cfg.Schedule = sched
					}
				}
				if explicit["pin"] {
					if pins, err := normalizePinList(disk.Pin); err == nil {
						cfg.Pin = pins
					}
				}
				if explicit["models_only"] {
					cfg.ModelsOnly = disk.ModelsOnly
				}
				if explicit["only_org"] {
					if orgs, err := normalizeOnlyOrgCSV(disk.OnlyOrg); err == nil {
						cfg.OnlyOrg = orgs
					}
				}
				if explicit["min_free_disk"] {
					if mfd, err := normalizeMinFreeDisk(disk.MinFreeDisk); err == nil {
						localUISetMinFreeDisk = true
						if mfd == "" {
							cfg.MinFreeDisk = "0"
						} else {
							cfg.MinFreeDisk = mfd
						}
					}
				}
				if explicit["upnp"] && disk.UPnP != nil {
					v := *disk.UPnP
					cfg.UPnP = &v
				}
			}
		}
	}

	// Default MinFreeDisk to 10GB only when neither localui_config.json explicitly set
	// min_free_disk nor daemon config.json explicitly configured min_free_disk_bytes: 0.
	if cfg.MinFreeDisk == "" && !localUISetMinFreeDisk && !daemonExplicitNoMinFreeDisk {
		cfg.MinFreeDisk = "10GB"
	}
	if cfg.Pin == nil {
		cfg.Pin = []string{}
	}
	if cfg.ExplicitControls == nil {
		cfg.ExplicitControls = []string{}
	}
	return cfg
}

func hasNonEmptyTrimmed(vals []string) bool {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

// computePendingDaemonResets detects control keys that the user explicitly saved as
// cleared/empty in localui_config.json (e.g. via Save with apply_daemon=false) while
// the daemon's <seedHome>/config.json still retains non-default restrictions.
// When localui_config.json or <seedHome>/config.json is absent, or when CLI policy fields
// changed (DaemonPolicyHash mismatch), or when only storage_budget/paused was saved,
// zero reset flags are returned so CLI-configured policies and safety floors stay untouched.
func (s *Server) computePendingDaemonResets(cfg SeedUIConfig) seedControlResets {
	var resets seedControlResets
	uiCfgPath := s.seedUIConfigPath()
	rawUI, err := os.ReadFile(uiCfgPath)
	if err != nil {
		return resets
	}
	var disk SeedUIConfig
	var rawFields map[string]json.RawMessage
	if json.Unmarshal(rawUI, &disk) != nil || json.Unmarshal(rawUI, &rawFields) != nil || len(rawFields) == 0 {
		return resets
	}
	daemonCfgPath := filepath.Join(s.resolveSeedHome(), "config.json")
	rawDaemon, err := os.ReadFile(daemonCfgPath)
	if err != nil {
		return resets
	}
	currentDaemonHash := computeDaemonPolicyHash(rawDaemon)
	var cliCfg struct {
		MaxDownloadBytesPerS int64    `json:"max_download_bps"`
		BandwidthSchedule    string   `json:"bandwidth_schedule"`
		PinnedRepos          []string `json:"pinned_repos"`
		ModelsOnly           bool     `json:"models_only"`
		OnlyOrgs             []string `json:"only_orgs"`
		MinFreeDiskBytes     int64    `json:"min_free_disk_bytes"`
	}
	if json.Unmarshal(rawDaemon, &cliCfg) != nil {
		return resets
	}
	explicit := resolveEffectiveUIControls(rawFields, disk, true, currentDaemonHash, s.snapshotPendingPolicyUpdates())
	if len(explicit) == 0 {
		return resets
	}

	if explicit["max_download"] && (cfg.MaxDownload == "" || cfg.MaxDownload == "0") && cliCfg.MaxDownloadBytesPerS > 0 {
		resets.MaxDownload = true
	}
	if explicit["schedule"] && cfg.Schedule == "" && strings.TrimSpace(cliCfg.BandwidthSchedule) != "" {
		resets.Schedule = true
	}
	if explicit["pin"] && len(cfg.Pin) == 0 && hasNonEmptyTrimmed(cliCfg.PinnedRepos) {
		resets.Pin = true
	}
	if explicit["models_only"] && !cfg.ModelsOnly && cliCfg.ModelsOnly {
		resets.ModelsOnly = true
	}
	if explicit["only_org"] && cfg.OnlyOrg == "" && hasNonEmptyTrimmed(cliCfg.OnlyOrgs) {
		resets.OnlyOrg = true
	}
	if explicit["min_free_disk"] && (cfg.MinFreeDisk == "" || cfg.MinFreeDisk == "0") && cliCfg.MinFreeDiskBytes > 0 {
		resets.MinFreeDisk = true
	}
	return resets
}

func (s *Server) saveSeedUIConfig(cfg SeedUIConfig) error {
	dst := s.seedUIConfigPath()
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if cfg.Pin == nil {
		cfg.Pin = []string{}
	}
	if cfg.ExplicitControls == nil {
		cfg.ExplicitControls = []string{}
	}
	cfg.UpdatedAt = time.Now().UTC()
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(dir, ".localui-cfg-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func (s *Server) updateSeedPausedState(paused bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg := s.loadSeedUIConfig()
	cfg.Paused = paused
	_ = s.saveSeedUIConfig(cfg)
}

func normalizeStorageBudget(raw string) string {
	s := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(raw), " ", ""))
	if !validStorageBudgetRe.MatchString(s) {
		return ""
	}
	return s
}

func (s *Server) handleSeedConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.mu.Lock()
		cfg := s.loadSeedUIConfig()
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, cfg)
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET or POST required"})
		return
	}
	var req struct {
		StorageBudget string    `json:"storage_budget"`
		Paused        *bool     `json:"paused"`
		ApplyDaemon   bool      `json:"apply_daemon"`
		Autostart     bool      `json:"autostart"`
		MaxDownload   *string   `json:"max_download"`
		Schedule      *string   `json:"schedule"`
		Pin           *[]string `json:"pin"`
		ModelsOnly    *bool     `json:"models_only"`
		OnlyOrg       *string   `json:"only_org"`
		MinFreeDisk   *string   `json:"min_free_disk"`
		UPnP          *bool     `json:"upnp"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}

	var normBudget string
	if strings.TrimSpace(req.StorageBudget) != "" {
		normBudget = normalizeStorageBudget(req.StorageBudget)
		if normBudget == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid storage_budget (expected e.g. 50GB, 100GB, 500GB, 1TB, 2TB)"})
			return
		}
	}
	var normMaxDown string
	if req.MaxDownload != nil {
		var err error
		normMaxDown, err = normalizeRateCap(*req.MaxDownload)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	var normSchedule string
	if req.Schedule != nil {
		var err error
		normSchedule, err = normalizeBandwidthSchedule(*req.Schedule)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid schedule: " + err.Error()})
			return
		}
	}
	var normPins []string
	if req.Pin != nil {
		var err error
		normPins, err = normalizePinList(*req.Pin)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	var normOnlyOrg string
	if req.OnlyOrg != nil {
		var err error
		normOnlyOrg, err = normalizeOnlyOrgCSV(*req.OnlyOrg)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	var normMinFree string
	if req.MinFreeDisk != nil {
		var err error
		normMinFree, err = normalizeMinFreeDisk(*req.MinFreeDisk)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if normMinFree == "" {
			normMinFree = "0"
		}
	}
	if req.Paused != nil && !req.ApplyDaemon {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "apply_daemon must be true when toggling paused state"})
		return
	}

	var submittedControls []string
	if req.MaxDownload != nil {
		submittedControls = append(submittedControls, "max_download")
	}
	if req.Schedule != nil {
		submittedControls = append(submittedControls, "schedule")
	}
	if req.Pin != nil {
		submittedControls = append(submittedControls, "pin")
	}
	if req.ModelsOnly != nil {
		submittedControls = append(submittedControls, "models_only")
	}
	if req.OnlyOrg != nil {
		submittedControls = append(submittedControls, "only_org")
	}
	if req.MinFreeDisk != nil {
		submittedControls = append(submittedControls, "min_free_disk")
	}
	if req.UPnP != nil {
		submittedControls = append(submittedControls, "upnp")
	}

	// Build candidate config, persist localui_config.json with factual prevDaemonHash
	// (NEVER speculatively overwriting DaemonPolicyHash with targetHash before `seed on` succeeds),
	// and register pending policy updates atomically under s.mu BEFORE launching the subprocess
	// goroutine so fast-exiting `seed on` jobs have zero race window with finishJob.
	var (
		job            *Job
		launchArgs     []string
		launchCtx      context.Context
		launchCancel   context.CancelFunc
		saved          SeedUIConfig
		spawningSeedOn bool
	)

	s.mu.Lock()
	if req.ApplyDaemon {
		if running := s.countRunningJobsLocked(); running >= maxConcurrentJobs {
			s.mu.Unlock()
			writeJSON(w, http.StatusTooManyRequests, map[string]string{
				"error": fmt.Sprintf("too many active jobs (%d running); wait for one to finish or cancel an active task", running),
			})
			return
		}
	}
	prevDaemonHash := s.currentDaemonPolicyHash()
	cfg := s.loadSeedUIConfig()
	pendingResets := s.computePendingDaemonResets(cfg)
	oldDiskHash := strings.TrimSpace(cfg.DaemonPolicyHash)
	hadExplicit := len(cfg.ExplicitControls) > 0

	if normBudget != "" {
		cfg.StorageBudget = normBudget
	}
	if req.Paused != nil {
		cfg.Paused = *req.Paused
	}
	if req.MaxDownload != nil {
		cfg.MaxDownload = normMaxDown
	}
	if req.Schedule != nil {
		cfg.Schedule = normSchedule
	}
	if req.Pin != nil {
		cfg.Pin = normPins
	}
	if req.ModelsOnly != nil {
		cfg.ModelsOnly = *req.ModelsOnly
	}
	if req.OnlyOrg != nil {
		cfg.OnlyOrg = normOnlyOrg
	}
	if req.MinFreeDisk != nil {
		cfg.MinFreeDisk = normMinFree
	}
	if req.UPnP != nil {
		v := *req.UPnP
		cfg.UPnP = &v
	}

	applyResets := pendingResets
	if req.MaxDownload != nil {
		applyResets.MaxDownload = true
	}
	if req.Schedule != nil {
		applyResets.Schedule = true
	}
	if req.Pin != nil {
		applyResets.Pin = true
	}
	if req.ModelsOnly != nil {
		applyResets.ModelsOnly = true
	}
	if req.OnlyOrg != nil {
		applyResets.OnlyOrg = true
	}
	if req.MinFreeDisk != nil {
		applyResets.MinFreeDisk = true
	}

	if len(submittedControls) > 0 {
		cfg.ExplicitControls = mergeExplicitControls(cfg.ExplicitControls, submittedControls)
		cfg.DaemonPolicyHash = prevDaemonHash
	} else if hadExplicit {
		cfg.DaemonPolicyHash = prevDaemonHash
	}
	if cfg.Pin == nil {
		cfg.Pin = []string{}
	}

	var title string
	if req.ApplyDaemon {
		if req.Paused != nil && *req.Paused {
			launchArgs = []string{"seed", "off", "--keep-autostart"}
			if strings.TrimSpace(s.cfg.SeedHome) != "" {
				launchArgs = append(launchArgs, "--home", filepath.Clean(s.cfg.SeedHome))
			}
			title = "Pause Background Seeder"
		} else {
			spawningSeedOn = true
			launchArgs = []string{"seed", "on", "--api", s.cfg.CatalogAPI}
			if strings.TrimSpace(s.cfg.SeedHome) != "" {
				launchArgs = append(launchArgs, "--home", filepath.Clean(s.cfg.SeedHome))
			}
			if req.Autostart {
				launchArgs = append(launchArgs, "--autostart")
			}
			launchArgs = appendSeedControlFlagsWithResets(launchArgs, cfg, applyResets)
			if req.Paused != nil {
				title = "Resume Background Seeder"
			} else {
				title = "Apply Background Seeder Settings"
			}
		}
	}

	if err := s.saveSeedUIConfig(cfg); err != nil {
		s.mu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "save seeder config: " + err.Error()})
		return
	}
	if hadExplicit && oldDiskHash != cfg.DaemonPolicyHash {
		s.advancePendingPolicyPrevHash(oldDiskHash, cfg.DaemonPolicyHash)
	}
	saved = cfg

	if req.ApplyDaemon {
		j, ctx, cancel, err := s.registerSubprocessJobLocked("seed", title, launchArgs)
		if err != nil {
			s.mu.Unlock()
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
			return
		}
		job = &j
		launchCtx = ctx
		launchCancel = cancel
		if spawningSeedOn {
			targetHash := computePolicyHashFromSeedUIConfig(cfg)
			s.setPendingPolicyUpdate(job.ID, pendingPolicyUpdate{
				prevHash:   prevDaemonHash,
				targetHash: targetHash,
			})
		}
	}
	s.mu.Unlock()

	if job != nil {
		s.launchSubprocessJob(job.ID, launchCtx, launchCancel, launchArgs)
	}

	resp := map[string]any{
		"storage_budget": saved.StorageBudget,
		"paused":         saved.Paused,
		"max_download":   saved.MaxDownload,
		"schedule":       saved.Schedule,
		"pin":            saved.Pin,
		"models_only":    saved.ModelsOnly,
		"only_org":       saved.OnlyOrg,
		"min_free_disk":  saved.MinFreeDisk,
		"upnp":           saved.UPnP,
		"updated_at":     saved.UpdatedAt,
	}
	if job != nil {
		resp["job"] = job
	}
	writeJSON(w, http.StatusOK, resp)
}

func cleanLocalFilePath(raw string) (string, bool) {
	p := strings.TrimSpace(raw)
	if p == "" || len(p) > 1024 {
		return "", false
	}
	if strings.ContainsAny(p, "\r\n\x00") || strings.HasPrefix(p, "-") {
		return "", false
	}
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return "", false
		}
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~\\") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			p = filepath.Join(home, p[2:])
		}
	}
	cleaned := filepath.Clean(p)
	if cleaned == "" || cleaned == "." || strings.HasPrefix(cleaned, "-") {
		return "", false
	}
	return cleaned, true
}

func hashOpenedRegularFile(ctx context.Context, f *os.File, expectedSize int64) (string, error) {
	if expectedSize < 0 {
		return "", errors.New("invalid negative file size")
	}
	if expectedSize > maxFindFileBytes {
		return "", errFileTooLarge
	}
	h := sha256.New()
	lr := io.LimitReader(f, expectedSize+1)
	buf := make([]byte, 256<<10)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, rerr := lr.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
			written += int64(n)
			if written > expectedSize {
				return "", fmt.Errorf("file grew while hashing (exceeded %d bytes)", expectedSize)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}
	if written != expectedSize {
		return "", fmt.Errorf("file changed while hashing (read %d of %d bytes)", written, expectedSize)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *Server) handleFindFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	select {
	case s.findSem <- struct{}{}:
		defer func() { <-s.findSem }()
	default:
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many concurrent file verification requests (max 2); please retry shortly"})
		return
	}
	var req struct {
		Path    string `json:"path"`
		Refresh bool   `json:"refresh"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	cleaned, ok := cleanLocalFilePath(req.Path)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid local file path"})
		return
	}
	f, fi, err := openRegularFile(cleaned)
	if err != nil {
		if errors.Is(err, errNotRegularFile) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": errNotRegularFile.Error()})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "file not found or unreadable: " + err.Error()})
		return
	}
	defer f.Close()
	size := fi.Size()
	if size < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid file size"})
		return
	}
	if size > maxFindFileBytes {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errFileTooLarge.Error()})
		return
	}

	wantSHA, err := hashOpenedRegularFile(r.Context(), f, size)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "hash local file: " + err.Error()})
		return
	}

	entries, info, err := snapshotcache.Load(r.Context(), snapshotcache.Options{
		APIURL:              s.cfg.CatalogAPI,
		CacheDir:            s.cfg.SnapshotCacheDir,
		ForceRefresh:        req.Refresh && !s.cfg.Offline,
		OfflineOnly:         s.cfg.Offline,
		TrustedWitnessesCSV: s.cfg.TrustedWitnesses,
		AllowUnverified:     s.cfg.AllowUnverified,
		Client:              s.httpClient,
	})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "load verified catalog snapshot: " + err.Error()})
		return
	}
	idx := snapshotcache.BuildFileIndex(entries)
	refs := idx.BySHA256[wantSHA]

	type findMatch struct {
		RepoID      string   `json:"repo_id"`
		RepoType    string   `json:"repo_type"`
		Subset      string   `json:"subset,omitempty"`
		Revision    string   `json:"revision"`
		FilePath    string   `json:"file_path"`
		SizeBytes   int64    `json:"size_bytes"`
		SHA256      string   `json:"sha256"`
		InfoHashV2  string   `json:"infohash_v2"`
		OfficialOrg bool     `json:"official_org"`
		HasPickle   bool     `json:"has_pickle_files,omitempty"`
		HasPython   bool     `json:"has_python_code,omitempty"`
		Witnesses   []string `json:"witnesses,omitempty"`
	}
	matches := make([]findMatch, 0, len(refs))
	for _, ref := range refs {
		sec := manifest.EffectiveSecurity(ref.Entry.Manifest)
		var witnesses []string
		for _, att := range ref.Entry.Manifest.Attestations {
			witnesses = append(witnesses, manifest.DisplayWitnessLabel(att))
		}
		matches = append(matches, findMatch{
			RepoID:      ref.Entry.Manifest.RepoID,
			RepoType:    ref.Entry.Manifest.RepoType,
			Subset:      ref.Entry.Manifest.Subset,
			Revision:    ref.Entry.Manifest.Revision,
			FilePath:    ref.File.Path,
			SizeBytes:   ref.File.SizeBytes,
			SHA256:      wantSHA,
			InfoHashV2:  ref.Entry.Manifest.InfoHashV2,
			OfficialOrg: catalog.IsOfficialOrg(ref.Entry.Manifest.RepoID),
			HasPickle:   sec.HasPickleFiles,
			HasPython:   sec.HasPythonCode,
			Witnesses:   witnesses,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"path":             cleaned,
		"file_name":        filepath.Base(cleaned),
		"size_bytes":       fi.Size(),
		"sha256":           wantSHA,
		"verified_catalog": info.VerifiedEntries,
		"from_cache":       info.FromCache,
		"matches":          matches,
	})
}

func (s *Server) fetchUpdateCheck(curVer string) updateCheckResult {
	targetURL := strings.TrimSpace(s.cfg.UpdateCheckURL)
	if targetURL == "" {
		targetURL = updater.DefaultLatestAPIURL
	}

	parentCtx := s.baseCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, updateCheckTimeout)
	defer cancel()

	checkedAt := time.Now().UTC()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return updateCheckResult{
			CurrentVersion: curVer,
			CheckedAt:      checkedAt,
			Error:          err.Error(),
		}
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "openface-localui/"+curVer)

	resp, err := s.updateClient.Do(req)
	if err != nil {
		return updateCheckResult{
			CurrentVersion: curVer,
			CheckedAt:      checkedAt,
			Error:          err.Error(),
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return updateCheckResult{
			CurrentVersion: curVer,
			CheckedAt:      checkedAt,
			Error:          fmt.Sprintf("release check HTTP %d", resp.StatusCode),
		}
	}
	var payload struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512<<10)).Decode(&payload); err != nil {
		return updateCheckResult{
			CurrentVersion: curVer,
			CheckedAt:      checkedAt,
			Error:          "decode release metadata: " + err.Error(),
		}
	}
	if !updater.IsSafeReleaseTag(payload.TagName) {
		return updateCheckResult{
			CurrentVersion: curVer,
			CheckedAt:      checkedAt,
			Error:          "unexpected release tag",
		}
	}

	latest := updater.NormalizeVersion(payload.TagName)
	relURL := strings.TrimSpace(payload.HTMLURL)
	if !strings.HasPrefix(relURL, "https://github.com/openface-ai/openface/releases/") || strings.Contains(relURL, "..") {
		relURL = "https://github.com/openface-ai/openface/releases/tag/v" + latest
	}
	return updateCheckResult{
		CurrentVersion:  curVer,
		LatestVersion:   latest,
		UpdateAvailable: updater.CompareSemver(curVer, latest) < 0,
		ReleaseURL:      relURL,
		CheckedAt:       time.Now().UTC(),
		Cached:          false,
	}
}

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET required"})
		return
	}
	curVer := updater.NormalizeVersion(s.cfg.Version)
	if s.cfg.Offline || (updater.Disabled() && strings.TrimSpace(s.cfg.UpdateCheckURL) == "") {
		writeJSON(w, http.StatusOK, updateCheckResult{
			CurrentVersion:  curVer,
			UpdateAvailable: false,
			Disabled:        true,
		})
		return
	}

	s.updateMu.Lock()
	if s.updateCache != nil && time.Since(s.updateCachedAt) < s.updateCacheTTL {
		cached := *s.updateCache
		cached.Cached = true
		s.updateMu.Unlock()
		writeJSON(w, http.StatusOK, cached)
		return
	}
	if flight := s.updateInFlight; flight != nil {
		s.updateMu.Unlock()
		select {
		case <-flight.done:
			res := flight.res
			res.Cached = true
			writeJSON(w, http.StatusOK, res)
		case <-r.Context().Done():
			writeJSON(w, http.StatusOK, updateCheckResult{
				CurrentVersion: curVer,
				Error:          r.Context().Err().Error(),
			})
		}
		return
	}
	flight := &updateCheckFlight{done: make(chan struct{})}
	s.updateInFlight = flight
	s.updateMu.Unlock()

	var res updateCheckResult
	completed := false
	finishFlight := func() {
		if completed {
			return
		}
		completed = true
		ttl := updateCheckCacheTTL
		if res.Error != "" {
			ttl = updateCheckErrorCacheTTL
		}
		s.updateMu.Lock()
		flight.res = res
		if s.baseCtx == nil || s.baseCtx.Err() == nil {
			cachedCopy := res
			s.updateCache = &cachedCopy
			s.updateCachedAt = time.Now()
			s.updateCacheTTL = ttl
		}
		if s.updateInFlight == flight {
			s.updateInFlight = nil
		}
		close(flight.done)
		s.updateMu.Unlock()
	}
	defer func() {
		if !completed {
			res = updateCheckResult{
				CurrentVersion: curVer,
				CheckedAt:      time.Now().UTC(),
				Error:          "update check aborted",
			}
			finishFlight()
		}
	}()

	res = s.fetchUpdateCheck(curVer)
	finishFlight()
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) countRunningJobsLocked() int {
	running := 0
	for _, existing := range s.jobs {
		if existing.Status == "running" {
			running++
		}
	}
	return running
}

// registerSubprocessJobLocked checks concurrency limits and inserts a running Job into s.jobs.
// Caller MUST hold s.mu.
func (s *Server) registerSubprocessJobLocked(kind, title string, args []string) (Job, context.Context, context.CancelFunc, error) {
	if running := s.countRunningJobsLocked(); running >= maxConcurrentJobs {
		return Job{}, nil, nil, fmt.Errorf("too many active jobs (%d running); wait for one to finish or cancel an active task", running)
	}

	var idBytes [6]byte
	_, _ = rand.Read(idBytes[:])
	id := hex.EncodeToString(idBytes[:])

	ctx, cancel := context.WithCancel(s.baseCtx)
	j := &Job{
		ID:        id,
		Kind:      kind,
		Title:     title,
		Status:    "running",
		StartedAt: time.Now().UTC(),
		Logs:      []string{"$ openface " + strings.Join(args, " ")},
		cancel:    cancel,
	}

	s.jobs[id] = j
	s.jobOrder = append(s.jobOrder, id)
	// Evict only completed/failed/canceled entries beyond maxRetainedJobs so running jobs
	// always stay visible and cancelable with bounded memory.
	for len(s.jobOrder) > maxRetainedJobs {
		evicted := false
		for idx, oid := range s.jobOrder {
			if oj, ok := s.jobs[oid]; !ok || oj.Status != "running" {
				delete(s.jobs, oid)
				s.jobOrder = append(s.jobOrder[:idx], s.jobOrder[idx+1:]...)
				evicted = true
				break
			}
		}
		if !evicted {
			break
		}
	}
	snap := *j
	snap.Logs = append([]string(nil), j.Logs...)
	return snap, ctx, cancel, nil
}

func (s *Server) launchSubprocessJob(id string, ctx context.Context, cancel context.CancelFunc, args []string) {
	s.jobWG.Add(1)
	go func() {
		defer s.jobWG.Done()
		defer cancel()
		if s.cfg.ExecutablePath == "" {
			s.finishJob(id, errors.New("openface executable path unavailable"))
			return
		}
		cmd := exec.CommandContext(ctx, s.cfg.ExecutablePath, args...)
		cmd.WaitDelay = 3 * time.Second
		var cleanEnv []string
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "OPENFACE_QBT_URL=") || strings.HasPrefix(kv, "OPENFACE_TRANSMISSION_URL=") {
				continue
			}
			cleanEnv = append(cleanEnv, kv)
		}
		cmd.Env = append(cleanEnv, "OPENFACE_NO_UPDATE_CHECK=1")
		pr, pw := io.Pipe()
		cmd.Stdout = pw
		cmd.Stderr = pw

		if err := cmd.Start(); err != nil {
			_ = pw.Close()
			_ = pr.Close()
			s.finishJob(id, err)
			return
		}

		readDone := make(chan struct{})
		go func() {
			defer close(readDone)
			defer pr.Close()
			sc := bufio.NewScanner(pr)
			sc.Buffer(make([]byte, 8<<10), 256<<10)
			// Split on either \n or \r so live progress bars stream smoothly.
			sc.Split(scanLinesOrCR)
			for sc.Scan() {
				line := strings.TrimSpace(sc.Text())
				if line == "" {
					continue
				}
				s.appendJobLog(id, line)
			}
			// Always drain remaining output if Scanner stops early (e.g. ErrTooLong)
			// so the synchronous io.PipeWriter never deadlocks cmd.Wait().
			_, _ = io.Copy(io.Discard, pr)
		}()

		waitErr := cmd.Wait()
		_ = pw.Close()
		<-readDone
		s.finishJob(id, waitErr)
	}()
}

func (s *Server) startSubprocessJob(kind, title string, args []string) (Job, error) {
	s.mu.Lock()
	snap, ctx, cancel, err := s.registerSubprocessJobLocked(kind, title, args)
	s.mu.Unlock()
	if err != nil {
		return Job{}, err
	}
	s.launchSubprocessJob(snap.ID, ctx, cancel, args)
	return snap, nil
}

func scanLinesOrCR(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	for i, b := range data {
		if b == '\n' || b == '\r' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func (s *Server) appendJobLog(id, line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return
	}
	if j.Kind == "pull" {
		parseJobTelemetryLine(j, line)
	}
	// Replace trailing live progress line instead of flooding memory.
	if len(j.Logs) > 0 {
		prev := j.Logs[len(j.Logs)-1]
		if (strings.HasPrefix(line, "[p2p]") && strings.HasPrefix(prev, "[p2p]")) ||
			(strings.Contains(line, "% (") && strings.Contains(prev, "% (") && strings.Contains(line, "ETA ") && strings.Contains(prev, "ETA ")) {
			j.Logs[len(j.Logs)-1] = line
			return
		}
	}
	j.Logs = append(j.Logs, line)
	if len(j.Logs) > 200 {
		j.Logs = j.Logs[len(j.Logs)-200:]
	}
}

func (s *Server) finishJob(id string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	upd, hasPending := s.popPendingPolicyUpdate(id)
	j, ok := s.jobs[id]
	if !ok {
		if hasPending {
			s.reconcilePendingPolicyLocked(upd, err)
		}
		return
	}
	j.FinishedAt = time.Now().UTC()
	if j.Status == "canceled" {
		if hasPending {
			s.reconcilePendingPolicyLocked(upd, context.Canceled)
		}
		return
	}
	if err != nil {
		j.Status = "failed"
		j.Error = err.Error()
	} else {
		j.Status = "completed"
	}
	if hasPending {
		s.reconcilePendingPolicyLocked(upd, err)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// SortedKeys helper keeps deterministic JSON ordering where needed.
func SortedKeys(m map[string]int64) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
