package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/openface-ai/openface/pkg/hwfit"
	"github.com/openface-ai/openface/pkg/localui"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/p2p"
)

type uiDayPoint struct {
	Date            string `json:"date"`
	UploadedBytes   int64  `json:"uploaded_bytes"`
	DownloadedBytes int64  `json:"downloaded_bytes"`
}

type uiMilestone struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Earned      bool   `json:"earned"`
}

type uiArchiveItem struct {
	RepoID            string `json:"repo_id"`
	RepoType          string `json:"repo_type,omitempty"`
	Subset            string `json:"subset,omitempty"`
	InfoHashV2        string `json:"infohash_v2"`
	SizeBytes         int64  `json:"size_bytes"`
	Source            string `json:"source"`
	Path              string `json:"path,omitempty"`
	Tier              *int   `json:"tier,omitempty"`
	Rescued           bool   `json:"rescued,omitempty"`
	Endangered        bool   `json:"endangered,omitempty"`
	UpstreamAhead     bool   `json:"upstream_ahead,omitempty"`
	UpstreamCommitSHA string `json:"upstream_commit_sha,omitempty"`
}

type uiLocalStatus struct {
	DaemonRunning         bool            `json:"daemon_running"`
	DaemonPID             int             `json:"daemon_pid,omitempty"`
	Autostart             bool            `json:"autostart"`
	UploadCapBytes        int64           `json:"upload_cap_bytes"`
	DownloadCapBytes      int64           `json:"download_cap_bytes,omitempty"`
	BandwidthSchedule     string          `json:"bandwidth_schedule,omitempty"`
	PinnedRepos           []string        `json:"pinned_repos,omitempty"`
	MinFreeDiskBytes      int64           `json:"min_free_disk_bytes,omitempty"`
	DiskFreeBytes         int64           `json:"disk_free_bytes,omitempty"`
	SystemMemoryGB        int             `json:"system_memory_gb,omitempty"`
	NATStatus             *p2p.NATStatus  `json:"nat_status,omitempty"`
	SeededArchiveCount    int             `json:"seeded_archive_count"`
	TotalSeededBytes      int64           `json:"total_seeded_bytes"`
	Tier0Count            int             `json:"tier0_count"`
	EndangeredCount       int             `json:"endangered_count"`
	RescuedCount          int             `json:"rescued_count"`
	UploadedTodayBytes    int64           `json:"uploaded_today_bytes"`
	Uploaded7dBytes       int64           `json:"uploaded_7d_bytes"`
	Uploaded30dBytes      int64           `json:"uploaded_30d_bytes"`
	LifetimeUploadedBytes int64           `json:"lifetime_uploaded_bytes"`
	ActiveDays            int             `json:"active_days"`
	Last14Days            []uiDayPoint    `json:"last_14_days"`
	Milestones            []uiMilestone   `json:"milestones"`
	Archives              []uiArchiveItem `json:"archives"`
}

func resolveSeederDataDir(explicit string) string {
	dir := strings.TrimSpace(explicit)
	if dir != "" {
		return dir
	}
	var candidates []string
	if envDir := strings.TrimSpace(os.Getenv("OPENFACE_DATA_DIR")); envDir != "" {
		candidates = append(candidates, envDir)
	}
	if userHome, err := os.UserHomeDir(); err == nil && userHome != "" {
		candidates = append(candidates, filepath.Join(userHome, ".openface-seeder"))
	}
	for _, cand := range candidates {
		if _, err := os.Stat(filepath.Join(cand, "seeder_state.json")); err == nil {
			return cand
		}
		if _, err := os.Stat(filepath.Join(cand, "seeder_stats.json")); err == nil {
			return cand
		}
	}
	return ""
}

func buildLocalUIStatus(seedHome, seederDir string, now time.Time) uiLocalStatus {
	report := buildLocalStatusReport(seedHome, seederDir, defaultSnapshotCachePath(), now)
	seedCfg := loadSeedConfig(seedHome)

	// Normalize 14-day UTC series so the chart always has 14 clean columns.
	byDay := make(map[string]uiDayPoint, len(report.Transfer.RecentDaily))
	for _, pt := range report.Transfer.RecentDaily {
		byDay[pt.Date] = uiDayPoint{
			Date:            pt.Date,
			UploadedBytes:   pt.Uploaded,
			DownloadedBytes: pt.Downloaded,
		}
	}
	days := make([]uiDayPoint, 0, 14)
	todayUTC := now.UTC().Truncate(24 * time.Hour)
	for i := 13; i >= 0; i-- {
		d := todayUTC.AddDate(0, 0, -i).Format("2006-01-02")
		if pt, ok := byDay[d]; ok {
			days = append(days, pt)
		} else {
			days = append(days, uiDayPoint{Date: d})
		}
	}

	ms := make([]uiMilestone, 0, len(report.Milestones))
	for _, m := range report.Milestones {
		ms = append(ms, uiMilestone{
			ID:          m.ID,
			Title:       m.Name,
			Description: m.Description,
			Earned:      m.Earned,
		})
	}

	regPaths := make(map[string]string)
	for _, entry := range loadSeedRegistry(seedHome) {
		lh := strings.ToLower(strings.TrimSpace(entry.InfoHashV2))
		if lh == "" {
			continue
		}
		p := strings.TrimSpace(entry.SourceDir)
		if p == "" && len(entry.FileMap) > 0 {
			keys := make([]string, 0, len(entry.FileMap))
			for k := range entry.FileMap {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			if first := strings.TrimSpace(entry.FileMap[keys[0]]); first != "" {
				p = filepath.Dir(first)
			}
		}
		if p != "" {
			regPaths[lh] = p
		}
	}

	archives := make([]uiArchiveItem, 0, len(report.Archives))
	for _, a := range report.Archives {
		p := regPaths[strings.ToLower(strings.TrimSpace(a.InfoHashV2))]
		if p == "" && a.Source == "openface-seeder" && seederDir != "" {
			p = seederDir
		}
		archives = append(archives, uiArchiveItem{
			RepoID:            a.RepoID,
			RepoType:          a.RepoType,
			Subset:            a.Subset,
			InfoHashV2:        a.InfoHashV2,
			SizeBytes:         a.SizeBytes,
			Source:            a.Source,
			Path:              p,
			Tier:              a.Tier,
			Rescued:           a.Rescued,
			Endangered:        a.Endangered,
			UpstreamAhead:     a.UpstreamAhead,
			UpstreamCommitSHA: a.UpstreamCommitSHA,
		})
	}

	sysMemGB := report.SystemMemoryGB
	if sysMemGB <= 0 {
		sysMemGB = hwfit.DetectSystemMemoryGB()
	}

	return uiLocalStatus{
		DaemonRunning:         report.SeedDaemonRunning,
		DaemonPID:             report.SeedDaemonPID,
		Autostart:             seedCfg.Autostart,
		UploadCapBytes:        seedCfg.MaxUploadBytesPerS,
		DownloadCapBytes:      seedCfg.MaxDownloadBytesPerS,
		BandwidthSchedule:     seedCfg.BandwidthSchedule,
		PinnedRepos:           append([]string(nil), seedCfg.PinnedRepos...),
		MinFreeDiskBytes:      seedCfg.MinFreeDiskBytes,
		DiskFreeBytes:         report.DiskFreeBytes,
		SystemMemoryGB:        sysMemGB,
		NATStatus:             report.NATStatus,
		SeededArchiveCount:    report.ArchivesSeeded,
		TotalSeededBytes:      report.TotalSeededBytes,
		Tier0Count:            report.Tier0Count,
		EndangeredCount:       report.EndangeredCount,
		RescuedCount:          report.RescuedCount,
		UploadedTodayBytes:    report.Transfer.TodayUploaded,
		Uploaded7dBytes:       report.Transfer.Last7DaysUploaded,
		Uploaded30dBytes:      report.Transfer.Last30DaysUploaded,
		LifetimeUploadedBytes: report.Transfer.LifetimeUploaded,
		ActiveDays:            report.Transfer.ActiveDays,
		Last14Days:            days,
		Milestones:            ms,
		Archives:              archives,
	}
}

func cmdUI(args []string) error {
	fs := flag.NewFlagSet("ui", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:8787", "Loopback address to bind (must be 127.0.0.1, [::1], or localhost)")
	apiURL := fs.String("api", "https://openface.co", "OpenFace catalog API URL")
	seedHome := fs.String("home", defaultSeedHome(), "State directory for `openface seed` background daemon")
	dataDir := fs.String("data-dir", "", "Optional `openface-seeder` data directory (auto-detected if omitted)")
	trustedWitnesses := fs.String("trusted-witnesses", os.Getenv("OPENFACE_TRUSTED_WITNESSES"), "Optional comma-separated Ed25519 witness public keys (hex)")
	allowUnverified := fs.Bool("allow-unverified", false, "Allow self-hosted catalogs without trusted Ed25519 witness signatures (unsafe)")
	offline := fs.Bool("offline", false, "Serve catalog discovery & lookups exclusively from verified local snapshot cache (zero outbound catalog traffic)")
	noOpen := fs.Bool("no-open", false, "Do not automatically open the browser tab")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	if strings.TrimSpace(*trustedWitnesses) != "" {
		if _, err := manifest.ParseTrustedWitnessKeysStrict(*trustedWitnesses); err != nil {
			return fmt.Errorf("invalid --trusted-witnesses: %w", err)
		}
	}

	explicitAddr := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "addr" {
			explicitAddr = true
		}
	})

	resolvedSeederDir := resolveSeederDataDir(*dataDir)
	exePath, _ := os.Executable()

	srv, err := localui.NewServer(localui.Config{
		ListenAddr:       *addr,
		CatalogAPI:       *apiURL,
		Version:          version,
		SeedHome:         *seedHome,
		SeederDataDir:    resolvedSeederDir,
		Offline:          *offline,
		TrustedWitnesses: *trustedWitnesses,
		AllowUnverified:  *allowUnverified,
		ExecutablePath:   exePath,
		StatusProvider: func() any {
			return buildLocalUIStatus(*seedHome, resolvedSeederDir, time.Now().UTC())
		},
	})
	if err != nil {
		return err
	}
	defer srv.Close()

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		if !explicitAddr {
			// Default port 8787 busy — gracefully fall back to an ephemeral loopback port.
			ln, err = net.Listen("tcp", "127.0.0.1:0")
		}
		if err != nil {
			return fmt.Errorf("bind local UI listener on %s: %w", *addr, err)
		}
	}
	defer ln.Close()

	boundURL := "http://" + ln.Addr().String()
	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	modeNote := "loopback only, CSRF + DNS-rebinding protected"
	if *offline {
		modeNote += ", offline snapshot mode"
	}
	fmt.Printf("OpenFace Local App v%s listening at %s (%s)\n", version, boundURL, modeNote)
	fmt.Println("Press Ctrl+C to stop.")

	if !*noOpen {
		go openLoopbackBrowser(boundURL)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		if serveErr := httpSrv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
		return nil
	case serveErr := <-errCh:
		return serveErr
	}
}

func openLoopbackBrowser(rawURL string) {
	if !strings.HasPrefix(rawURL, "http://127.0.0.1:") && !strings.HasPrefix(rawURL, "http://[::1]:") && !strings.HasPrefix(rawURL, "http://localhost:") {
		return
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	default:
		cmd = exec.Command("xdg-open", rawURL)
	}
	if err := cmd.Start(); err == nil {
		_ = cmd.Wait()
	}
}
