// Package localui implements the interactive localhost-only OpenFace desktop web UI
// (`openface ui`), embedded directly inside the single static CLI binary with zero
// external runtime dependencies, DNS-rebinding protection, and per-session CSRF tokens.
package localui

import (
	"bufio"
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
	"github.com/openface-ai/openface/pkg/manifest"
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
	validRepoIDRe        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}/[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	validHex64Re         = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	validGlobRe          = regexp.MustCompile(`^[A-Za-z0-9._/*? +@()\[\]-]{1,256}$`)
	validUploadCap       = regexp.MustCompile(`^(?i)(0|[1-9][0-9]{0,5}(B|KB|KIB|MB|MIB|GB|GIB|TB|TIB)?)$`)
	validStorageBudgetRe = regexp.MustCompile(`^(?i)([1-9][0-9]{0,4}(GB|TB))$`)
	validOllamaName      = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,127}$`)
)

// Config configures the local interactive OpenFace UI server.
type Config struct {
	ListenAddr       string // Must be loopback (default "127.0.0.1:8787")
	CatalogAPI       string // e.g. "https://openface.co"
	Version          string
	SeedHome         string // Optional `--home` state dir forwarded to `seed` and `cross-seed --daemon`
	SnapshotCacheDir string // Optional catalog snapshot cache dir override (defaults to ~/.openface/cache)
	TrustedWitnesses string // Optional comma-separated Ed25519 witness keys for self-hosted catalogs
	AllowUnverified  bool   // Optional opt-out for unsigned self-hosted catalogs
	ExecutablePath   string // Path to `openface` binary for managed pull/seed jobs
	StatusProvider   func() any
	HTTPClient       *http.Client // optional override for testing catalog fetches
	UpdateCheckURL   string       // optional override for testing GitHub release update check
	UpdateHTTPClient *http.Client // optional override for testing release update check
}

// SeedUIConfig persists local UI spare-disk pledge presets and pause state.
type SeedUIConfig struct {
	StorageBudget string    `json:"storage_budget"`
	Paused        bool      `json:"paused"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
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
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`   // "pull", "cross-seed", "seed", "dedupe"
	Title      string    `json:"title"`
	Status     string    `json:"status"` // "running", "completed", "failed", "canceled"
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at,omitempty"`
	Error      string    `json:"error,omitempty"`
	Logs       []string  `json:"logs"`

	cancel context.CancelFunc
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

	mu         sync.Mutex
	jobs       map[string]*Job
	jobOrder   []string
	lastScan   *scanSummary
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
		cfg.Version = "0.4.3"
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
		cfg:          cfg,
		csrfToken:    csrf,
		httpClient:   client,
		updateClient: updateClient,
		indexHTML:    []byte(rendered),
		baseCtx:      baseCtx,
		baseCancel:   baseCancel,
		findSem:      make(chan struct{}, maxConcurrentFindReqs),
		jobs:         make(map[string]*Job),
	}, nil
}

// Close cancels all running subprocess jobs and waits briefly for them to exit cleanly.
func (s *Server) Close() {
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
	s.proxyCatalogJSON(w, r.Context(), target)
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
	if !validRepoIDRe.MatchString(repoID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid repo_id"})
		return
	}
	target := fmt.Sprintf("%s/api/v1/repos/%s/%s", s.cfg.CatalogAPI, repoType, repoID)
	if sub := strings.TrimSpace(r.URL.Query().Get("subset")); sub != "" {
		target += "?subset=" + url.QueryEscape(sub)
	}
	s.proxyCatalogJSON(w, r.Context(), target)
}

func (s *Server) proxyCatalogJSON(w http.ResponseWriter, ctx context.Context, target string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "openface-localui/"+s.cfg.Version)
	resp, err := s.httpClient.Do(req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "catalog unreachable: " + err.Error()})
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(resp.StatusCode)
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
		RepoID     string `json:"repo_id"`
		RepoType   string `json:"repo_type"`
		Include    string `json:"include"`
		ExactFile  string `json:"exact_file"`
		OutDir     string `json:"out_dir"`
		UseP2P     bool   `json:"p2p"`
		HFCache    bool   `json:"hf_cache"`
		SeedAfter  bool   `json:"seed"`
		Ollama     bool   `json:"ollama"`
		OllamaName string `json:"ollama_name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	repoID := strings.TrimSpace(req.RepoID)
	if !validRepoIDRe.MatchString(repoID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid repository ID (expected org/repo)"})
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
	if strings.TrimSpace(s.cfg.TrustedWitnesses) != "" {
		args = append(args, "--trusted-witnesses", strings.TrimSpace(s.cfg.TrustedWitnesses))
	}
	if s.cfg.AllowUnverified {
		args = append(args, "--allow-unverified")
	}
	if req.UseP2P {
		args = append(args, "--p2p")
	} else {
		args = append(args, "--http")
	}
	if req.HFCache {
		args = append(args, "--hf-cache")
	} else if outDir != "" {
		args = append(args, "--out", outDir)
	}
	if exactFile != "" {
		if len(exactFile) > 256 || strings.Contains(exactFile, "..") || strings.ContainsAny(exactFile, "\\\x00\r\n:") || strings.HasPrefix(exactFile, "-") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid exact_file path"})
			return
		}
		args = append(args, "--file", exactFile)
	} else if inc != "" {
		if !validGlobRe.MatchString(inc) || strings.Contains(inc, "..") || strings.HasPrefix(inc, "-") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid include pattern"})
			return
		}
		args = append(args, "--include", inc)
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

	title := "Pull " + repoID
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
			ForceRefresh:        req.Refresh,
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
	var args []string
	var title string
	var nextPaused *bool
	switch req.Action {
	case "on":
		args = []string{"seed", "on", "--api", s.cfg.CatalogAPI}
		if strings.TrimSpace(s.cfg.SeedHome) != "" {
			args = append(args, "--home", filepath.Clean(s.cfg.SeedHome))
		}
		if req.Autostart {
			args = append(args, "--autostart")
		}
		if capStr := strings.TrimSpace(req.MaxUpload); capStr != "" {
			if !validUploadCap.MatchString(capStr) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid max_upload value"})
				return
			}
			args = append(args, "--max-upload", capStr)
		}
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
		capStr := strings.TrimSpace(req.MaxUpload)
		if !validUploadCap.MatchString(capStr) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid max_upload value (e.g. 5MB, 25MB, 0)"})
			return
		}
		args = []string{"seed", "on", "--api", s.cfg.CatalogAPI, "--max-upload", capStr}
		if strings.TrimSpace(s.cfg.SeedHome) != "" {
			args = append(args, "--home", filepath.Clean(s.cfg.SeedHome))
		}
		title = "Update Upload Cap (" + capStr + ")"
		p := false
		nextPaused = &p
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "action must be on, off, or cap"})
		return
	}
	job, err := s.startSubprocessJob("seed", title, args)
	if err != nil {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
		return
	}
	if nextPaused != nil {
		s.updateSeedPausedState(*nextPaused)
	}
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
	if !validRepoIDRe.MatchString(target) && !validHex64Re.MatchString(target) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid repo identifier (expected org/repo or 64-char hex infohash)"})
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

func (s *Server) loadSeedUIConfig() SeedUIConfig {
	cfg := SeedUIConfig{StorageBudget: "500GB"}
	raw, err := os.ReadFile(s.seedUIConfigPath())
	if err == nil {
		var disk SeedUIConfig
		if json.Unmarshal(raw, &disk) == nil {
			if b := normalizeStorageBudget(disk.StorageBudget); b != "" {
				cfg.StorageBudget = b
			}
			cfg.Paused = disk.Paused
			cfg.UpdatedAt = disk.UpdatedAt
		}
	}
	return cfg
}

func (s *Server) saveSeedUIConfig(cfg SeedUIConfig) error {
	dst := s.seedUIConfigPath()
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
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
		StorageBudget string `json:"storage_budget"`
		Paused        *bool  `json:"paused"`
		ApplyDaemon   bool   `json:"apply_daemon"`
		Autostart     bool   `json:"autostart"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&req); err != nil {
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
	if req.Paused != nil && !req.ApplyDaemon {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "apply_daemon must be true when toggling paused state"})
		return
	}

	var job *Job
	if req.Paused != nil {
		var args []string
		var title string
		if *req.Paused {
			args = []string{"seed", "off", "--keep-autostart"}
			if strings.TrimSpace(s.cfg.SeedHome) != "" {
				args = append(args, "--home", filepath.Clean(s.cfg.SeedHome))
			}
			title = "Pause Background Seeder"
		} else {
			args = []string{"seed", "on", "--api", s.cfg.CatalogAPI}
			if strings.TrimSpace(s.cfg.SeedHome) != "" {
				args = append(args, "--home", filepath.Clean(s.cfg.SeedHome))
			}
			if req.Autostart {
				args = append(args, "--autostart")
			}
			title = "Resume Background Seeder"
		}
		j, err := s.startSubprocessJob("seed", title, args)
		if err != nil {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
			return
		}
		job = &j
	}

	s.mu.Lock()
	cfg := s.loadSeedUIConfig()
	if normBudget != "" {
		cfg.StorageBudget = normBudget
	}
	if req.Paused != nil {
		cfg.Paused = *req.Paused
	}
	if err := s.saveSeedUIConfig(cfg); err != nil {
		s.mu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "save seeder config: " + err.Error()})
		return
	}
	saved := cfg
	s.mu.Unlock()

	resp := map[string]any{
		"storage_budget": saved.StorageBudget,
		"paused":         saved.Paused,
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
		ForceRefresh:        req.Refresh,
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
	if updater.Disabled() && strings.TrimSpace(s.cfg.UpdateCheckURL) == "" {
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

func (s *Server) startSubprocessJob(kind, title string, args []string) (Job, error) {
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

	s.mu.Lock()
	running := 0
	for _, existing := range s.jobs {
		if existing.Status == "running" {
			running++
		}
	}
	if running >= maxConcurrentJobs {
		s.mu.Unlock()
		cancel()
		return Job{}, fmt.Errorf("too many active jobs (%d running); wait for one to finish or cancel an active task", running)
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
	s.mu.Unlock()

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
	// Replace trailing live progress line instead of flooding memory.
	if len(j.Logs) > 0 && (strings.HasPrefix(line, "[p2p]") && strings.HasPrefix(j.Logs[len(j.Logs)-1], "[p2p]")) {
		j.Logs[len(j.Logs)-1] = line
		return
	}
	j.Logs = append(j.Logs, line)
	if len(j.Logs) > 200 {
		j.Logs = j.Logs[len(j.Logs)-200:]
	}
}

func (s *Server) finishJob(id string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return
	}
	j.FinishedAt = time.Now().UTC()
	if j.Status == "canceled" {
		return
	}
	if err != nil {
		j.Status = "failed"
		j.Error = err.Error()
	} else {
		j.Status = "completed"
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
