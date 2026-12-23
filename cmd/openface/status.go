package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/hwfit"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/seeder"
	"github.com/openface-ai/openface/pkg/snapshotcache"
)

type localStatusReport struct {
	SeedDaemonRunning bool                  `json:"seed_daemon_running"`
	SeedDaemonPID     int                   `json:"seed_daemon_pid,omitempty"`
	SeedHome          string                `json:"seed_home"`
	SeederDataDir     string                `json:"seeder_data_dir,omitempty"`
	ArchivesSeeded    int                   `json:"archives_seeded"`
	TotalSeededBytes  int64                 `json:"total_seeded_bytes"`
	Tier0Count        int                   `json:"tier0_count"`
	EndangeredCount   int                   `json:"endangered_count"`
	RescuedCount      int                   `json:"rescued_count"`
	NATStatus         *p2p.NATStatus        `json:"nat_status,omitempty"`
	DownloadCapBytes  int64                 `json:"download_cap_bytes,omitempty"`
	BandwidthSchedule string                `json:"bandwidth_schedule,omitempty"`
	PinnedRepos       []string              `json:"pinned_repos,omitempty"`
	MinFreeDiskBytes  int64                 `json:"min_free_disk_bytes,omitempty"`
	DiskFreeBytes     int64                 `json:"disk_free_bytes,omitempty"`
	SystemMemoryGB    int                   `json:"system_memory_gb,omitempty"`
	ProxyConfig       *statusProxySummary   `json:"proxy_config,omitempty"`
	Trackers          *statusTrackerSummary `json:"trackers,omitempty"`
	HFMirrors         []string              `json:"hf_mirrors,omitempty"`
	Transfer          seeder.StatsSummary   `json:"transfer"`
	Milestones        []seeder.Milestone    `json:"milestones,omitempty"`
	NextMilestone     *seeder.NextMilestone `json:"next_milestone,omitempty"`
	Archives          []statusArchiveItem   `json:"archives"`
}

type statusProxySummary struct {
	Global          string `json:"global,omitempty"`
	Catalog         string `json:"catalog,omitempty"`
	WebSeed         string `json:"webseed,omitempty"`
	P2P             string `json:"p2p,omitempty"`
	Tracker         string `json:"tracker,omitempty"`
	DirectPeerConns bool   `json:"direct_peer_conns,omitempty"`
	Summary         string `json:"summary,omitempty"`
}

type statusTrackerSummary struct {
	Mode        string   `json:"mode"` // "custom", "custom+extra", or "default+extra"
	TotalCount  int      `json:"total_count"`
	CustomCount int      `json:"custom_count,omitempty"`
	ExtraCount  int      `json:"extra_count,omitempty"`
	ActiveURLs  []string `json:"active_urls,omitempty"`
}

type statusArchiveItem struct {
	RepoID            string `json:"repo_id"`
	RepoType          string `json:"repo_type,omitempty"`
	Subset            string `json:"subset,omitempty"`
	InfoHashV2        string `json:"infohash_v2"`
	SizeBytes         int64  `json:"size_bytes"`
	Source            string `json:"source"` // "seed-daemon" or "openface-seeder"
	Tier              *int   `json:"tier,omitempty"`
	Rescued           bool   `json:"rescued,omitempty"`
	Endangered        bool   `json:"endangered,omitempty"`
	UpstreamAhead     bool   `json:"upstream_ahead,omitempty"`
	UpstreamCommitSHA string `json:"upstream_commit_sha,omitempty"`
}

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	home := fs.String("home", defaultSeedHome(), "State directory for `openface seed` background daemon")
	dataDir := fs.String("data-dir", "", "Optional `openface-seeder` data directory (auto-detects OPENFACE_DATA_DIR or ~/.openface-seeder)")
	jsonOut := fs.Bool("json", false, "Output machine-readable JSON")
	markdownOut := fs.Bool("markdown", false, "Output a copyable Markdown archival impact card")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	resolvedSeederDir := strings.TrimSpace(*dataDir)
	if resolvedSeederDir == "" {
		var candidates []string
		if envDir := strings.TrimSpace(os.Getenv("OPENFACE_DATA_DIR")); envDir != "" {
			candidates = append(candidates, envDir)
		}
		if userHome, err := os.UserHomeDir(); err == nil && userHome != "" {
			candidates = append(candidates, filepath.Join(userHome, ".openface-seeder"))
		}
		for _, cand := range candidates {
			if _, statErr := os.Stat(filepath.Join(cand, "seeder_state.json")); statErr == nil {
				resolvedSeederDir = cand
				break
			}
			if _, statErr := os.Stat(filepath.Join(cand, "seeder_stats.json")); statErr == nil {
				resolvedSeederDir = cand
				break
			}
		}
	}

	report := buildLocalStatusReport(*home, resolvedSeederDir, defaultSnapshotCachePath(), time.Now().UTC())
	seedCfg := loadSeedConfig(*home)
	probeCtx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	natSt := p2p.ProbePortNAT(probeCtx, seedCfg.ListenPort, !seedCfg.DisableUPnP)
	cancel()
	report.NATStatus = &natSt

	if *jsonOut {
		raw, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(raw))
		return nil
	}
	if *markdownOut {
		fmt.Print(renderStatusMarkdown(report))
		return nil
	}

	fmt.Print(renderStatusText(report))
	return nil
}

func defaultSnapshotCachePath() string {
	return filepath.Join(snapshotcache.DefaultCacheDir(), "catalog-snapshot.jsonl")
}

func loadCatalogMetadataByHash(snapshotPath string) map[string]catalog.Entry {
	out := make(map[string]catalog.Entry)
	if strings.TrimSpace(snapshotPath) == "" {
		return out
	}
	f, err := os.Open(snapshotPath)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 32<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e catalog.Entry
		if json.Unmarshal([]byte(line), &e) != nil || e.Manifest.InfoHashV2 == "" {
			continue
		}
		out[strings.ToLower(strings.TrimSpace(e.Manifest.InfoHashV2))] = e
	}
	return out
}

func buildLocalStatusReport(seedHome, seederDataDir, snapshotPath string, now time.Time) localStatusReport {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	seedCfg := loadSeedConfig(seedHome)
	rep := localStatusReport{
		SeedHome:          seedHome,
		SeederDataDir:     seederDataDir,
		DownloadCapBytes:  seedCfg.MaxDownloadBytesPerS,
		BandwidthSchedule: seedCfg.BandwidthSchedule,
		PinnedRepos:       append([]string(nil), seedCfg.PinnedRepos...),
		MinFreeDiskBytes:  seedCfg.MinFreeDiskBytes,
		SystemMemoryGB:    hwfit.DetectSystemMemoryGB(),
	}
	if freeB, err := seeder.AvailableDiskBytes(nearestExistingPath(seedHome)); err == nil && freeB >= 0 {
		rep.DiskFreeBytes = freeB
	}
	// Non-blocking NAT snapshot (zero UPnP multicast delay inside report builder; cmdStatus enriches with live UPnP probe).
	natSnap := p2p.ProbePortNAT(context.Background(), seedCfg.ListenPort, false)
	natSnap.UPnPEnabled = !seedCfg.DisableUPnP
	rep.NATStatus = &natSnap

	if pid, running := isSeedDaemonRunning(seedHome); running {
		rep.SeedDaemonRunning = true
		rep.SeedDaemonPID = pid
	}

	// Populate redacted proxy configuration, HF mirrors, and configured tracker summary.
	effProxies := fastfetch.ResolveProxyConfigWithTracker(seedCfg.ProxyURL, seedCfg.CatalogProxyURL, seedCfg.WebSeedProxyURL, seedCfg.P2PProxyURL, seedCfg.TrackerProxyURL)
	directPeers := seedCfg.DirectPeerConns
	if !directPeers {
		if envProxyPeers, envSet, bErr := parseOptionalBoolEnv("OPENFACE_PROXY_PEER_CONNECTIONS"); bErr == nil && envSet {
			directPeers = !envProxyPeers
		}
	}
	if !effProxies.IsEmpty() {
		effNetForSummary := resolvedNetworkConfig{
			Proxies:         effProxies,
			DirectPeerConns: directPeers,
		}
		rep.ProxyConfig = &statusProxySummary{
			Global:          fastfetch.RedactProxyURL(effProxies.Global),
			Catalog:         fastfetch.RedactProxyURL(effProxies.Catalog),
			WebSeed:         fastfetch.RedactProxyURL(effProxies.WebSeed),
			P2P:             fastfetch.RedactProxyURL(effProxies.P2P),
			Tracker:         fastfetch.RedactProxyURL(effProxies.Tracker),
			DirectPeerConns: directPeers,
			Summary:         effNetForSummary.redactedProxySummary(),
		}
	}
	if effNet, nErr := resolveSeedNetworkConfig(seedCfg, nil); nErr == nil {
		if len(effNet.HFMirrors) > 0 {
			rep.HFMirrors = append([]string(nil), effNet.HFMirrors...)
		}
		if len(effNet.Trackers) > 0 || len(effNet.ExtraTrackers) > 0 {
			effTrackers := effNet.effectiveTrackers()
			mode := "default+extra"
			if len(effNet.Trackers) > 0 {
				mode = "custom"
				if len(effNet.ExtraTrackers) > 0 {
					mode = "custom+extra"
				}
			}
			rep.Trackers = &statusTrackerSummary{
				Mode:        mode,
				TotalCount:  len(effTrackers),
				CustomCount: len(effNet.Trackers),
				ExtraCount:  len(effNet.ExtraTrackers),
				ActiveURLs:  effTrackers,
			}
		}
	}

	catalogByHash := loadCatalogMetadataByHash(snapshotPath)
	seen := make(map[string]bool)

	addArchive := func(repoID, repoType, subset, ih string, sizeBytes int64, source string, fallbackTier *int, fallbackEndangered, fallbackRescued bool) {
		lh := strings.ToLower(strings.TrimSpace(ih))
		if lh == "" || seen[lh] {
			return
		}
		seen[lh] = true
		item := statusArchiveItem{
			RepoID:     repoID,
			RepoType:   repoType,
			Subset:     subset,
			InfoHashV2: lh,
			SizeBytes:  sizeBytes,
			Source:     source,
		}
		if entry, ok := catalogByHash[lh]; ok {
			tier := entry.Manifest.Tier
			item.Tier = &tier
			if tier == 0 {
				rep.Tier0Count++
			}
			if entry.Health == catalog.HealthEndangered {
				item.Endangered = true
				rep.EndangeredCount++
			}
			if catalog.IsRescuedUpstream(entry.UpstreamStatus) {
				item.Rescued = true
				rep.RescuedCount++
			}
			if entry.UpstreamAhead {
				item.UpstreamAhead = true
				sha := strings.TrimSpace(entry.UpstreamCommitSHA)
				if sha == "" {
					sha = strings.TrimSpace(entry.UpstreamLatestRev)
				}
				item.UpstreamCommitSHA = sha
			}
		} else {
			if fallbackTier != nil {
				t := *fallbackTier
				item.Tier = &t
				if t == 0 {
					rep.Tier0Count++
				}
			}
			if fallbackEndangered {
				item.Endangered = true
				rep.EndangeredCount++
			}
			if fallbackRescued {
				item.Rescued = true
				rep.RescuedCount++
			}
		}
		rep.Archives = append(rep.Archives, item)
		rep.TotalSeededBytes += sizeBytes
	}

	// 1. Load local `openface seed` / `cross-seed` registry
	for _, it := range loadSeedRegistry(seedHome) {
		addArchive(it.RepoID, it.RepoType, it.Subset, it.InfoHashV2, it.SizeBytes, "seed-daemon", nil, false, false)
	}

	// 2. Load `openface-seeder` state if present
	if seederDataDir != "" {
		if raw, err := os.ReadFile(filepath.Join(seederDataDir, "seeder_state.json")); err == nil {
			var adopted []struct {
				RepoID     string `json:"repo_id"`
				RepoType   string `json:"repo_type"`
				Subset     string `json:"subset,omitempty"`
				InfoHashV2 string `json:"infohash_v2"`
				SizeBytes  int64  `json:"size_bytes"`
				Tier       *int   `json:"tier,omitempty"`
				Endangered bool   `json:"endangered,omitempty"`
				Rescued    bool   `json:"rescued,omitempty"`
			}
			if json.Unmarshal(raw, &adopted) == nil {
				for _, a := range adopted {
					addArchive(a.RepoID, a.RepoType, a.Subset, a.InfoHashV2, a.SizeBytes, "openface-seeder", a.Tier, a.Endangered, a.Rescued)
				}
			}
		}
	}

	sort.Slice(rep.Archives, func(i, j int) bool {
		if rep.Archives[i].SizeBytes != rep.Archives[j].SizeBytes {
			return rep.Archives[i].SizeBytes > rep.Archives[j].SizeBytes
		}
		return rep.Archives[i].RepoID < rep.Archives[j].RepoID
	})
	rep.ArchivesSeeded = len(rep.Archives)

	// Merge persistent local transfer counters from both seedHome and seederDataDir (if distinct).
	mergedEarned := make(map[string]time.Time)
	recentByDate := make(map[string]seeder.DailyTransfer)
	var recentOrder []string
	mergeStats := func(dir string) {
		if dir == "" {
			return
		}
		if sum, ok := seeder.ReadStatsSummary(dir, now); ok {
			rep.Transfer.LifetimeUploaded += sum.LifetimeUploaded
			rep.Transfer.LifetimeDownloaded += sum.LifetimeDownloaded
			rep.Transfer.TodayUploaded += sum.TodayUploaded
			rep.Transfer.TodayDownloaded += sum.TodayDownloaded
			rep.Transfer.Last7DaysUploaded += sum.Last7DaysUploaded
			rep.Transfer.Last7DaysDownloaded += sum.Last7DaysDownloaded
			rep.Transfer.Last30DaysUploaded += sum.Last30DaysUploaded
			rep.Transfer.Last30DaysDownloaded += sum.Last30DaysDownloaded
			if sum.ActiveDays > rep.Transfer.ActiveDays {
				rep.Transfer.ActiveDays = sum.ActiveDays
			}
			for _, pt := range sum.RecentDaily {
				if _, seenDay := recentByDate[pt.Date]; !seenDay {
					recentOrder = append(recentOrder, pt.Date)
				}
				cur := recentByDate[pt.Date]
				cur.Uploaded += pt.Uploaded
				cur.Downloaded += pt.Downloaded
				recentByDate[pt.Date] = cur
			}
			for id, ts := range sum.PersistedEarned {
				if prev, exists := mergedEarned[id]; !exists || (!ts.IsZero() && ts.Before(prev)) {
					mergedEarned[id] = ts
				}
			}
			if rep.Transfer.StartedAt.IsZero() || (!sum.StartedAt.IsZero() && sum.StartedAt.Before(rep.Transfer.StartedAt)) {
				rep.Transfer.StartedAt = sum.StartedAt
			}
			if sum.UpdatedAt.After(rep.Transfer.UpdatedAt) {
				rep.Transfer.UpdatedAt = sum.UpdatedAt
			}
		}
	}
	mergeStats(seedHome)
	if seederDataDir != "" && !isSameDirectory(seedHome, seederDataDir) {
		mergeStats(seederDataDir)
	}
	if len(recentOrder) > 0 {
		sort.Strings(recentOrder)
		rep.Transfer.RecentDaily = make([]seeder.DailyHistoryPoint, 0, len(recentOrder))
		for _, d := range recentOrder {
			dt := recentByDate[d]
			rep.Transfer.RecentDaily = append(rep.Transfer.RecentDaily, seeder.DailyHistoryPoint{
				Date:       d,
				Uploaded:   dt.Uploaded,
				Downloaded: dt.Downloaded,
			})
		}
	}
	rep.Transfer.SeededBytes = rep.TotalSeededBytes
	rep.Milestones, rep.NextMilestone = seeder.EvaluateLocalMilestones(seeder.MilestoneInput{
		LifetimeUploaded: rep.Transfer.LifetimeUploaded,
		SeededBytes:      rep.TotalSeededBytes,
		ArchivesSeeded:   rep.ArchivesSeeded,
		ActiveDays:       rep.Transfer.ActiveDays,
		Tier0Count:       rep.Tier0Count,
		EndangeredCount:  rep.EndangeredCount,
		RescuedCount:     rep.RescuedCount,
		PersistedEarned:  mergedEarned,
		Now:              now,
	})
	return rep
}

func isSameDirectory(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	fiA, errA := os.Stat(a)
	fiB, errB := os.Stat(b)
	if errA == nil && errB == nil {
		return os.SameFile(fiA, fiB)
	}
	return false
}

func renderStatusText(r localStatusReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "OpenFace Local Preservation Status (100%% local, zero central tracking)\n")
	fmt.Fprintf(&b, "=====================================================================\n")
	if r.SeedDaemonRunning {
		fmt.Fprintf(&b, "  Background Daemon : RUNNING (pid=%d, home=%s)\n", r.SeedDaemonPID, r.SeedHome)
	} else {
		fmt.Fprintf(&b, "  Background Daemon : STOPPED (start with: openface seed on)\n")
	}
	if r.SeederDataDir != "" {
		fmt.Fprintf(&b, "  Auto-Seeder Dir   : %s\n", r.SeederDataDir)
	}
	fmt.Fprintf(&b, "  Archives Seeded   : %d (%s total)\n", r.ArchivesSeeded, formatSeedBytes(r.TotalSeededBytes))
	if r.Tier0Count > 0 || r.EndangeredCount > 0 || r.RescuedCount > 0 {
		fmt.Fprintf(&b, "  Preservation Tier : %d Tier-0 Noah's Ark · %d Endangered · %d Rescued\n",
			r.Tier0Count, r.EndangeredCount, r.RescuedCount)
	}
	if r.NATStatus != nil {
		natLabel := r.NATStatus.ExternalReachable
		if natLabel == "" {
			natLabel = p2p.NATReachableUnknown
		}
		if r.NATStatus.UPnPMapped {
			natLabel = "open (UPnP)"
		}
		fmt.Fprintf(&b, "  NAT / Port        : %s (port %d)\n", natLabel, r.NATStatus.ListenPort)
	}
	if r.DownloadCapBytes > 0 {
		fmt.Fprintf(&b, "  Download Cap      : %s/s\n", formatSeedBytes(r.DownloadCapBytes))
	}
	if r.BandwidthSchedule != "" {
		fmt.Fprintf(&b, "  Schedule          : %s\n", r.BandwidthSchedule)
	}
	if len(r.PinnedRepos) > 0 {
		fmt.Fprintf(&b, "  Pinned Repos      : %s\n", strings.Join(r.PinnedRepos, ", "))
	}
	if r.DiskFreeBytes > 0 {
		floorNote := ""
		if r.MinFreeDiskBytes > 0 {
			floorNote = fmt.Sprintf(" (min floor %s)", formatSeedBytes(r.MinFreeDiskBytes))
		}
		fmt.Fprintf(&b, "  Disk Free         : %s%s\n", formatSeedBytes(r.DiskFreeBytes), floorNote)
	}
	if r.SystemMemoryGB > 0 {
		fmt.Fprintf(&b, "  System Memory     : %d GB (tier %d GB)\n", r.SystemMemoryGB, hwfit.NearestVRAMBucket(r.SystemMemoryGB))
	}
	if r.ProxyConfig != nil && r.ProxyConfig.Summary != "" {
		fmt.Fprintf(&b, "  Proxy Routing     : %s\n", r.ProxyConfig.Summary)
	}
	if len(r.HFMirrors) > 0 {
		fmt.Fprintf(&b, "  HF Mirrors        : %s\n", strings.Join(r.HFMirrors, ", "))
	}
	if r.Trackers != nil {
		statusWord := "configured"
		if r.SeedDaemonRunning {
			statusWord = "active"
		}
		fmt.Fprintf(&b, "  Trackers          : %d %s (%s)\n", r.Trackers.TotalCount, statusWord, r.Trackers.Mode)
	}
	fmt.Fprintf(&b, "\nTransfer Totals (Local Persistent Counters)\n")
	fmt.Fprintf(&b, "  Today             : ↑ %-10s  ↓ %s\n", formatSeedBytes(r.Transfer.TodayUploaded), formatSeedBytes(r.Transfer.TodayDownloaded))
	fmt.Fprintf(&b, "  Last 7 Days       : ↑ %-10s  ↓ %s\n", formatSeedBytes(r.Transfer.Last7DaysUploaded), formatSeedBytes(r.Transfer.Last7DaysDownloaded))
	fmt.Fprintf(&b, "  Last 30 Days      : ↑ %-10s  ↓ %s\n", formatSeedBytes(r.Transfer.Last30DaysUploaded), formatSeedBytes(r.Transfer.Last30DaysDownloaded))
	fmt.Fprintf(&b, "  Lifetime          : ↑ %-10s  ↓ %s\n", formatSeedBytes(r.Transfer.LifetimeUploaded), formatSeedBytes(r.Transfer.LifetimeDownloaded))
	if r.TotalSeededBytes > 0 && r.Transfer.Last30DaysUploaded > 0 {
		fmt.Fprintf(&b, "\n  Impact            : Your %s seeded storage helped deliver %s over the last 30 days.\n",
			formatSeedBytes(r.TotalSeededBytes), formatSeedBytes(r.Transfer.Last30DaysUploaded))
	}

	var earnedNames []string
	for _, m := range r.Milestones {
		if m.Earned {
			earnedNames = append(earnedNames, m.Name)
		}
	}
	if len(earnedNames) > 0 || r.NextMilestone != nil {
		fmt.Fprintf(&b, "\nLocal Milestones (%d/%d earned · 100%% local)\n", len(earnedNames), len(r.Milestones))
		if len(earnedNames) > 0 {
			fmt.Fprintf(&b, "  Earned            : %s\n", strings.Join(earnedNames, " · "))
		}
		if r.NextMilestone != nil {
			nm := r.NextMilestone
			fmt.Fprintf(&b, "  Next Target       : %s — %s / %s (%.1f%%)\n",
				nm.Name, formatSeedBytes(nm.Current), formatSeedBytes(nm.Target), nm.Percent)
		}
	}

	if len(r.Archives) > 0 {
		fmt.Fprintf(&b, "\nTop Seeded Archives\n")
		limit := len(r.Archives)
		if limit > 12 {
			limit = 12
		}
		for _, a := range r.Archives[:limit] {
			lbl := a.RepoID
			if a.Subset != "" {
				lbl += " [" + a.Subset + "]"
			}
			var badges []string
			if a.Rescued {
				badges = append(badges, "RESCUED")
			}
			if a.Tier != nil && *a.Tier == 0 {
				badges = append(badges, "Tier-0")
			}
			if a.Endangered {
				badges = append(badges, "Endangered")
			}
			if a.UpstreamAhead {
				badges = append(badges, "UPSTREAM AHEAD")
			}
			tag := ""
			if len(badges) > 0 {
				tag = "  [" + strings.Join(badges, ", ") + "]"
			}
			fmt.Fprintf(&b, "  - %-44s %9s%s\n", lbl, formatSeedBytes(a.SizeBytes), tag)
		}
		if len(r.Archives) > limit {
			fmt.Fprintf(&b, "  ... and %d more archive(s)\n", len(r.Archives)-limit)
		}
	}
	fmt.Fprintf(&b, "\nTip: run `openface ui` for the interactive local web app, `openface status --markdown` for a shareable impact badge, or `openface-seeder --metrics-addr 127.0.0.1:9090` for a live local web dashboard.\n")
	return b.String()
}

func renderStatusMarkdown(r localStatusReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "### OpenFace Archival Node Impact\n\n")
	fmt.Fprintf(&b, "| Metric | Value |\n| :--- | :--- |\n")
	fmt.Fprintf(&b, "| **Verified Archives Seeded** | `%d` (`%s`) |\n", r.ArchivesSeeded, formatSeedBytes(r.TotalSeededBytes))
	fmt.Fprintf(&b, "| **Tier-0 / Endangered / Rescued** | `%d` Tier-0 · `%d` Endangered · `%d` Rescued |\n",
		r.Tier0Count, r.EndangeredCount, r.RescuedCount)
	fmt.Fprintf(&b, "| **Uploaded (7d / 30d / Lifetime)** | `%s` / `%s` / `%s` |\n",
		formatSeedBytes(r.Transfer.Last7DaysUploaded),
		formatSeedBytes(r.Transfer.Last30DaysUploaded),
		formatSeedBytes(r.Transfer.LifetimeUploaded))
	var earned []string
	for _, m := range r.Milestones {
		if m.Earned {
			earned = append(earned, m.Name)
		}
	}
	if len(earned) > 0 {
		fmt.Fprintf(&b, "| **Local Milestones** | %s |\n", strings.Join(earned, " · "))
	}
	fmt.Fprintf(&b, "\n*Preserving open-source AI weights & datasets with [OpenFace](https://openface.co) — 100%% local telemetry.*\n")
	return b.String()
}
