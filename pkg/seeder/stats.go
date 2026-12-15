package seeder

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const (
	statsFilename     = "seeder_stats.json"
	statsSchemaVer    = 1
	maxDailyRetention = 365
	recentDailyWindow = 14
	statsSaveInterval = 30 * time.Second
	rateHistoryWindow = 15 * time.Minute
	maxRateSamples    = 360
)

// DailyTransfer records verified local upload/download bytes for one UTC calendar day.
type DailyTransfer struct {
	Uploaded   int64 `json:"uploaded"`
	Downloaded int64 `json:"downloaded"`
}

// DailyHistoryPoint is one UTC calendar day in the rolling chart series returned by Summary().
type DailyHistoryPoint struct {
	Date       string `json:"date"`
	Uploaded   int64  `json:"uploaded"`
	Downloaded int64  `json:"downloaded"`
}

// RateHistoryPoint is one sampled upload/download transfer rate in the rolling in-memory
// bandwidth window (last 15 minutes) returned by Summary() and /api/stats.
type RateHistoryPoint struct {
	Timestamp       time.Time `json:"timestamp"`
	UploadRateBps   float64   `json:"upload_rate_bps"`
	DownloadRateBps float64   `json:"download_rate_bps"`
}

// Milestone represents a 100% locally evaluated contributor milestone.
// Scope is always "local" to keep locally recorded history distinct from future public verification.
type Milestone struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Category    string    `json:"category"`
	Scope       string    `json:"scope"`
	Description string    `json:"description"`
	Earned      bool      `json:"earned"`
	EarnedAt    time.Time `json:"earned_at,omitzero"`
}

// NextMilestone tracks progress toward the operator's next measurable local delivery target.
type NextMilestone struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Current     int64   `json:"current"`
	Target      int64   `json:"target"`
	Unit        string  `json:"unit"`
	Percent     float64 `json:"percent"`
}

// MilestoneInput carries the local counters used to evaluate starter milestones deterministically.
type MilestoneInput struct {
	LifetimeUploaded int64
	SeededBytes      int64
	ArchivesSeeded   int
	ActiveDays       int
	Tier0Count       int
	EndangeredCount  int
	RescuedCount     int
	PersistedEarned  map[string]time.Time
	Now              time.Time
}

// PersistedStats is written atomically to <data-dir>/seeder_stats.json (100% local, zero central tracking).
type PersistedStats struct {
	Version            int                      `json:"version"`
	StartedAt          time.Time                `json:"started_at"`
	UpdatedAt          time.Time                `json:"updated_at"`
	LifetimeUploaded   int64                    `json:"lifetime_uploaded"`
	LifetimeDownloaded int64                    `json:"lifetime_downloaded"`
	Daily              map[string]DailyTransfer `json:"daily,omitempty"`
	EarnedMilestones   map[string]time.Time     `json:"earned_milestones,omitempty"`
}

// StatsSummary provides aggregated daily, weekly, monthly, lifetime, chart, and live transfer telemetry.
type StatsSummary struct {
	StartedAt            time.Time            `json:"started_at"`
	UpdatedAt            time.Time            `json:"updated_at"`
	LifetimeUploaded     int64                `json:"lifetime_uploaded"`
	LifetimeDownloaded   int64                `json:"lifetime_downloaded"`
	TodayUploaded        int64                `json:"today_uploaded"`
	TodayDownloaded      int64                `json:"today_downloaded"`
	Last7DaysUploaded    int64                `json:"last_7d_uploaded"`
	Last7DaysDownloaded  int64                `json:"last_7d_downloaded"`
	Last30DaysUploaded   int64                `json:"last_30d_uploaded"`
	Last30DaysDownloaded int64                `json:"last_30d_downloaded"`
	ActiveDays           int                  `json:"active_days"`
	RecentDaily          []DailyHistoryPoint  `json:"recent_daily,omitempty"`
	RecentRates          []RateHistoryPoint   `json:"recent_rates,omitempty"`
	UploadRateBps        float64              `json:"upload_rate_bps"`
	DownloadRateBps      float64              `json:"download_rate_bps"`
	ActiveTorrents       int                  `json:"active_torrents"`
	ActivePeers          int                  `json:"active_peers"`
	SeededBytes          int64                `json:"seeded_bytes"`
	PersistedEarned      map[string]time.Time `json:"-"`
}

// StatsStore tracks rolling daily/weekly/monthly/lifetime transfer counters locally on disk.
type StatsStore struct {
	mu             sync.Mutex
	path           string
	data           PersistedStats
	prevSessionUp  int64
	prevSessionDn  int64
	hasSessionBase bool
	lastSampleTime time.Time
	lastSavedTime  time.Time
	uploadRateBps  float64
	downloadRate   float64
	rateHistory    []RateHistoryPoint
	activeTorrents int
	activePeers    int
	seededBytes    int64
	dirty          bool
}

// OpenStatsStore loads an existing seeder_stats.json under dir or initializes a fresh store.
func OpenStatsStore(dir string) *StatsStore {
	now := time.Now().UTC().Truncate(time.Second)
	st := &StatsStore{
		path: filepath.Join(dir, statsFilename),
		data: PersistedStats{
			Version:          statsSchemaVer,
			StartedAt:        now,
			UpdatedAt:        now,
			Daily:            make(map[string]DailyTransfer),
			EarnedMilestones: make(map[string]time.Time),
		},
	}
	if raw, err := os.ReadFile(st.path); err == nil {
		var loaded PersistedStats
		if json.Unmarshal(raw, &loaded) == nil {
			if loaded.Daily == nil {
				loaded.Daily = make(map[string]DailyTransfer)
			}
			if loaded.EarnedMilestones == nil {
				loaded.EarnedMilestones = make(map[string]time.Time)
			}
			if loaded.StartedAt.IsZero() {
				loaded.StartedAt = now
			}
			loaded.Version = statsSchemaVer
			st.data = loaded
		}
	}
	return st
}

// RecordSessionCounters incorporates cumulative session counters from p2p.Engine.Stats(),
// handling process restarts cleanly via delta tracking and periodically flushing to disk.
func (s *StatsStore) RecordSessionCounters(now time.Time, sessionUploaded, sessionDownloaded int64, activeTorrents, activePeers int, seededBytes int64) {
	if s == nil {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	if sessionUploaded < 0 {
		sessionUploaded = 0
	}
	if sessionDownloaded < 0 {
		sessionDownloaded = 0
	}

	var dUp, dDn int64
	if !s.hasSessionBase {
		dUp = sessionUploaded
		dDn = sessionDownloaded
		s.hasSessionBase = true
	} else {
		if sessionUploaded >= s.prevSessionUp {
			dUp = sessionUploaded - s.prevSessionUp
		} else {
			dUp = sessionUploaded
		}
		if sessionDownloaded >= s.prevSessionDn {
			dDn = sessionDownloaded - s.prevSessionDn
		} else {
			dDn = sessionDownloaded
		}
		if dt := now.Sub(s.lastSampleTime).Seconds(); dt > 0.1 {
			s.uploadRateBps = float64(dUp) / dt
			s.downloadRate = float64(dDn) / dt
			s.rateHistory = append(s.rateHistory, RateHistoryPoint{
				Timestamp:       now.Truncate(time.Second),
				UploadRateBps:   s.uploadRateBps,
				DownloadRateBps: s.downloadRate,
			})
			s.pruneRateHistoryLocked(now)
		}
	}

	s.prevSessionUp = sessionUploaded
	s.prevSessionDn = sessionDownloaded
	s.lastSampleTime = now
	s.activeTorrents = activeTorrents
	s.activePeers = activePeers
	s.seededBytes = seededBytes

	if dUp > 0 || dDn > 0 {
		dayKey := now.Format("2006-01-02")
		cur := s.data.Daily[dayKey]
		cur.Uploaded += dUp
		cur.Downloaded += dDn
		s.data.Daily[dayKey] = cur
		s.data.LifetimeUploaded += dUp
		s.data.LifetimeDownloaded += dDn
		s.data.UpdatedAt = now.Truncate(time.Second)
		s.pruneOldDaysLocked(now)
		s.dirty = true
	}

	if s.dirty && (s.lastSavedTime.IsZero() || now.Sub(s.lastSavedTime) >= statsSaveInterval) {
		_ = s.saveLocked(now)
	}
}

// RecordMilestones permanently persists any newly achieved local milestone timestamps
// without overwriting earlier achievements or writing to disk when nothing changed.
func (s *StatsStore) RecordMilestones(now time.Time, archivesSeeded, tier0Count, endangeredCount, rescuedCount int) {
	if s == nil {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC().Truncate(time.Second)

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.data.EarnedMilestones == nil {
		s.data.EarnedMilestones = make(map[string]time.Time)
	}
	sum := summarizePersisted(s.data, now)
	seeded := s.seededBytes
	milestones, _ := EvaluateLocalMilestones(MilestoneInput{
		LifetimeUploaded: sum.LifetimeUploaded,
		SeededBytes:      seeded,
		ArchivesSeeded:   archivesSeeded,
		ActiveDays:       sum.ActiveDays,
		Tier0Count:       tier0Count,
		EndangeredCount:  endangeredCount,
		RescuedCount:     rescuedCount,
		PersistedEarned:  s.data.EarnedMilestones,
		Now:              now,
	})
	added := false
	for _, m := range milestones {
		if m.Earned {
			if _, exists := s.data.EarnedMilestones[m.ID]; !exists {
				s.data.EarnedMilestones[m.ID] = now
				added = true
			}
		}
	}
	if added {
		s.dirty = true
	}
}

// Flush immediately persists any pending transfer counter deltas atomically to disk.
func (s *StatsStore) Flush() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dirty {
		return nil
	}
	return s.saveLocked(time.Now().UTC())
}

// Summary computes rolling today / 7-day / 30-day / lifetime totals, 14-day daily chart, and live rates.
func (s *StatsStore) Summary(now time.Time) StatsSummary {
	if s == nil {
		return StatsSummary{}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()

	s.mu.Lock()
	defer s.mu.Unlock()
	sum := summarizePersisted(s.data, now)
	sum.UploadRateBps = s.uploadRateBps
	sum.DownloadRateBps = s.downloadRate
	sum.ActiveTorrents = s.activeTorrents
	sum.ActivePeers = s.activePeers
	sum.SeededBytes = s.seededBytes
	if len(s.rateHistory) > 0 {
		cutoff := now.Add(-rateHistoryWindow)
		rates := make([]RateHistoryPoint, 0, len(s.rateHistory))
		for _, pt := range s.rateHistory {
			if !pt.Timestamp.Before(cutoff) && !pt.Timestamp.After(now.Add(time.Second)) {
				rates = append(rates, pt)
			}
		}
		if len(rates) > 0 {
			sum.RecentRates = rates
		}
	}
	return sum
}

// ReadStatsSummary loads a persisted seeder_stats.json file read-only for CLI status displays.
func ReadStatsSummary(dir string, now time.Time) (StatsSummary, bool) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	raw, err := os.ReadFile(filepath.Join(dir, statsFilename))
	if err != nil {
		return StatsSummary{}, false
	}
	var loaded PersistedStats
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return StatsSummary{}, false
	}
	return summarizePersisted(loaded, now.UTC()), true
}

// EvaluateLocalMilestones computes earned local milestones and the next measurable delivery target.
// Previously persisted milestones remain earned so routine restarts/maintenance never erase history.
func EvaluateLocalMilestones(in MilestoneInput) ([]Milestone, *NextMilestone) {
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC().Truncate(time.Second)

	const (
		gb50  int64 = 50_000_000_000
		gb100 int64 = 100_000_000_000
		tb1   int64 = 1_000_000_000_000
		tb10  int64 = 10_000_000_000_000
		tb100 int64 = 100_000_000_000_000
	)

	defs := []struct {
		id       string
		name     string
		category string
		desc     string
		met      bool
	}{
		{
			id:       "hello_swarm",
			name:     "Hello, Swarm",
			category: "onboarding",
			desc:     "Seeding at least 1 verified OpenFace archive",
			met:      in.ArchivesSeeded >= 1,
		},
		{
			id:       "first_seed",
			name:     "First Seed",
			category: "delivery",
			desc:     "Completed your first verified P2P upload",
			met:      in.LifetimeUploaded > 0,
		},
		{
			id:       "club_100gb",
			name:     "100 GB Club",
			category: "delivery",
			desc:     "Delivered 100 GB cumulatively to the swarm",
			met:      in.LifetimeUploaded >= gb100,
		},
		{
			id:       "terabyte_club",
			name:     "Terabyte Club",
			category: "delivery",
			desc:     "Delivered 1 TB cumulatively to the swarm",
			met:      in.LifetimeUploaded >= tb1,
		},
		{
			id:       "heavy_hauler_10tb",
			name:     "Heavy Hauler",
			category: "delivery",
			desc:     "Delivered 10 TB cumulatively to the swarm",
			met:      in.LifetimeUploaded >= tb10,
		},
		{
			id:       "small_but_mighty",
			name:     "Small but Mighty",
			category: "efficiency",
			desc:     "Delivered 2x+ your committed storage (>= 50 GB uploaded)",
			met:      in.SeededBytes > 0 && in.LifetimeUploaded >= gb50 && in.LifetimeUploaded >= 2*in.SeededBytes,
		},
		{
			id:       "dependable_7d",
			name:     "Dependable",
			category: "reliability",
			desc:     "Active across at least 7 distinct UTC calendar days",
			met:      in.ActiveDays >= 7,
		},
		{
			id:       "quiet_guardian",
			name:     "Quiet Guardian",
			category: "preservation",
			desc:     "Keeping at least 1 Tier-0 or Endangered (<3 seeders) archive online",
			met:      in.Tier0Count > 0 || in.EndangeredCount > 0,
		},
		{
			id:       "first_rescue",
			name:     "First Rescue",
			category: "rescue",
			desc:     "Preserving at least 1 confirmed upstream-deleted/gated RESCUED archive",
			met:      in.RescuedCount > 0,
		},
	}

	out := make([]Milestone, 0, len(defs))
	for _, d := range defs {
		earnedAt := time.Time{}
		earned := d.met
		if in.PersistedEarned != nil {
			if ts, ok := in.PersistedEarned[d.id]; ok && !ts.IsZero() {
				earned = true
				earnedAt = ts.UTC()
			}
		}
		if earned && earnedAt.IsZero() {
			earnedAt = now
		}
		out = append(out, Milestone{
			ID:          d.id,
			Name:        d.name,
			Category:    d.category,
			Scope:       "local",
			Description: d.desc,
			Earned:      earned,
			EarnedAt:    earnedAt,
		})
	}

	deliveryLadder := []struct {
		id     string
		name   string
		desc   string
		target int64
	}{
		{"first_seed", "First Seed", "Deliver your first 1 MB of verified weights", 1_000_000},
		{"club_100gb", "100 GB Club", "Deliver 100 GB cumulatively to the swarm", gb100},
		{"terabyte_club", "Terabyte Club", "Deliver 1 TB cumulatively to the swarm", tb1},
		{"heavy_hauler_10tb", "Heavy Hauler", "Deliver 10 TB cumulatively to the swarm", tb10},
		{"archivist_100tb", "100 TB Archivist", "Deliver 100 TB cumulatively to the swarm", tb100},
	}
	var next *NextMilestone
	for _, step := range deliveryLadder {
		if in.LifetimeUploaded < step.target {
			pct := 0.0
			if step.target > 0 && in.LifetimeUploaded > 0 {
				pct = float64(in.LifetimeUploaded) * 100 / float64(step.target)
				if pct > 100 {
					pct = 100
				}
			}
			next = &NextMilestone{
				ID:          step.id,
				Name:        step.name,
				Description: step.desc,
				Current:     in.LifetimeUploaded,
				Target:      step.target,
				Unit:        "bytes",
				Percent:     pct,
			}
			break
		}
	}
	return out, next
}

func summarizePersisted(p PersistedStats, now time.Time) StatsSummary {
	todayKey := now.Format("2006-01-02")
	cutoff7 := now.AddDate(0, 0, -6).Format("2006-01-02")
	cutoff30 := now.AddDate(0, 0, -29).Format("2006-01-02")

	sum := StatsSummary{
		StartedAt:          p.StartedAt,
		UpdatedAt:          p.UpdatedAt,
		LifetimeUploaded:   p.LifetimeUploaded,
		LifetimeDownloaded: p.LifetimeDownloaded,
	}
	if len(p.EarnedMilestones) > 0 {
		sum.PersistedEarned = make(map[string]time.Time, len(p.EarnedMilestones))
		for k, v := range p.EarnedMilestones {
			sum.PersistedEarned[k] = v
		}
	}
	if td, ok := p.Daily[todayKey]; ok {
		sum.TodayUploaded = td.Uploaded
		sum.TodayDownloaded = td.Downloaded
	}
	for day, dt := range p.Daily {
		if dt.Uploaded > 0 || dt.Downloaded > 0 {
			sum.ActiveDays++
		}
		if day > todayKey {
			continue
		}
		if day >= cutoff7 {
			sum.Last7DaysUploaded += dt.Uploaded
			sum.Last7DaysDownloaded += dt.Downloaded
		}
		if day >= cutoff30 {
			sum.Last30DaysUploaded += dt.Uploaded
			sum.Last30DaysDownloaded += dt.Downloaded
		}
	}

	recent := make([]DailyHistoryPoint, 0, recentDailyWindow)
	for offset := recentDailyWindow - 1; offset >= 0; offset-- {
		dayKey := now.AddDate(0, 0, -offset).Format("2006-01-02")
		dt := p.Daily[dayKey]
		recent = append(recent, DailyHistoryPoint{
			Date:       dayKey,
			Uploaded:   dt.Uploaded,
			Downloaded: dt.Downloaded,
		})
	}
	sum.RecentDaily = recent
	return sum
}

func (s *StatsStore) pruneRateHistoryLocked(now time.Time) {
	cutoff := now.Add(-rateHistoryWindow)
	drop := 0
	for drop < len(s.rateHistory) && s.rateHistory[drop].Timestamp.Before(cutoff) {
		drop++
	}
	if drop > 0 {
		s.rateHistory = append([]RateHistoryPoint(nil), s.rateHistory[drop:]...)
	}
	if len(s.rateHistory) > maxRateSamples {
		excess := len(s.rateHistory) - maxRateSamples
		s.rateHistory = append([]RateHistoryPoint(nil), s.rateHistory[excess:]...)
	}
}

func (s *StatsStore) pruneOldDaysLocked(now time.Time) {
	if len(s.data.Daily) <= maxDailyRetention {
		return
	}
	cutoff := now.AddDate(0, 0, -maxDailyRetention).Format("2006-01-02")
	for day := range s.data.Daily {
		if day < cutoff {
			delete(s.data.Daily, day)
		}
	}
	if len(s.data.Daily) <= maxDailyRetention {
		return
	}
	keys := make([]string, 0, len(s.data.Daily))
	for k := range s.data.Daily {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i := 0; i < len(keys)-maxDailyRetention; i++ {
		delete(s.data.Daily, keys[i])
	}
}

func (s *StatsStore) saveLocked(now time.Time) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	s.data.UpdatedAt = now.UTC().Truncate(time.Second)
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".seeder-stats-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := renameWithRetry(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	s.lastSavedTime = now
	s.dirty = false
	return nil
}

// renameWithRetry retries atomic file rename briefly to tolerate transient Windows antivirus/reader locks.
func renameWithRetry(src, dst string) error {
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		if err = os.Rename(src, dst); err == nil {
			return nil
		}
		time.Sleep(time.Duration(attempt+1) * 15 * time.Millisecond)
	}
	return err
}
