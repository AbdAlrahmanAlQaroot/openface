package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	sha256simd "github.com/minio/sha256-simd"

	"github.com/openface-ai/openface/pkg/hfclient"
	"github.com/openface-ai/openface/pkg/seeder"
)

const (
	dedupePreHashThreshold int64 = 64 << 10  // 64 KiB: apply 4 KiB head + 4 KiB tail quick pre-hash
	dedupePreHashChunk     int64 = 4 << 10   // 4 KiB head + 4 KiB tail
	dedupeHashBufSize            = 512 << 10 // 512 KiB reusable buffer per hashing worker
)

type dedupeDuplicate struct {
	KeeperPath string `json:"keeper_path"`
	TargetPath string `json:"target_path"`
	SHA256     string `json:"sha256"`
	SizeBytes  int64  `json:"size_bytes"`
	Applied    bool   `json:"applied"`
	SkipReason string `json:"skip_reason,omitempty"`
}

type dedupeReport struct {
	Dirs             []string          `json:"dirs"`
	Apply            bool              `json:"apply"`
	MinSizeBytes     int64             `json:"min_size_bytes"`
	FilesScanned     int               `json:"files_scanned"`
	SymlinksSkipped  int               `json:"symlinks_skipped"`
	CandidatesHashed int               `json:"candidates_hashed"`
	AlreadyLinked    int               `json:"already_linked"`
	DuplicatesFound  int               `json:"duplicates_found"`
	DuplicatesLinked int               `json:"duplicates_linked"`
	ReclaimableBytes int64             `json:"reclaimable_bytes"`
	ReclaimedBytes   int64             `json:"reclaimed_bytes"`
	Items            []dedupeDuplicate `json:"items"`
}

type dedupeOptions struct {
	Dirs         []string
	MinSizeBytes int64
	Apply        bool
}

func cmdDedupe(args []string) error {
	fs := flag.NewFlagSet("dedupe", flag.ExitOnError)
	var dirs multiStringFlag
	fs.Var(&dirs, "dir", "Directory to scan for duplicate weight blobs (repeatable; defaults to ~/.cache/huggingface/hub)")
	fs.Var(&dirs, "cache-dir", "Alias for --dir")
	minSizeStr := fs.String("min-size", "1MB", "Minimum file size to consider for deduplication (e.g. 1MB, 10MB)")
	apply := fs.Bool("apply", false, "Replace duplicate files with same-filesystem hardlinks (default: dry-run)")
	asJSON := fs.Bool("json", false, "Output deduplication report as JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	for _, pos := range fs.Args() {
		if s := strings.TrimSpace(pos); s != "" {
			dirs = append(dirs, s)
		}
	}
	if len(dirs) == 0 {
		defDir := strings.TrimSpace(hfclient.DefaultHFCacheDir())
		if defDir == "" {
			return fmt.Errorf("cannot determine default Hugging Face cache directory (pass --dir /path/to/hub)")
		}
		dirs = []string{defDir}
	}
	minBytes, err := seeder.ParseByteSize(*minSizeStr)
	if err != nil {
		return fmt.Errorf("invalid --min-size %q: %w", *minSizeStr, err)
	}
	if minBytes < 1 {
		return fmt.Errorf("invalid --min-size %q: must be at least 1 byte", *minSizeStr)
	}

	rep, err := runDedupe(dedupeOptions{
		Dirs:         dirs,
		MinSizeBytes: minBytes,
		Apply:        *apply,
	})
	if err != nil {
		return err
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}

	mode := "DRY-RUN"
	if rep.Apply {
		mode = "APPLIED"
	}
	fmt.Printf("[openface dedupe] (%s) scanned %d regular files (%d symlinks untouched, %d hashed, %d already hardlinked)\n",
		mode, rep.FilesScanned, rep.SymlinksSkipped, rep.CandidatesHashed, rep.AlreadyLinked)
	if rep.DuplicatesFound == 0 {
		fmt.Println("No duplicate weight blobs found.")
		return nil
	}
	for i, it := range rep.Items {
		if i < 25 {
			status := "would hardlink"
			if it.Applied {
				status = "hardlinked"
			} else if it.SkipReason != "" {
				status = "skipped: " + it.SkipReason
			}
			fmt.Printf("  - %s (%s) -> %s [%s]\n", it.TargetPath, formatSeedBytes(it.SizeBytes), it.KeeperPath, status)
		}
	}
	if len(rep.Items) > 25 {
		fmt.Printf("  ... and %d more duplicate(s)\n", len(rep.Items)-25)
	}
	if rep.Apply {
		fmt.Printf("[OK] Deduplicated %d/%d file(s), reclaimed %s of disk space.\n",
			rep.DuplicatesLinked, rep.DuplicatesFound, formatSeedBytes(rep.ReclaimedBytes))
	} else {
		fmt.Printf("Found %d duplicate file(s) (%s reclaimable). Re-run with --apply to hardlink safely in place.\n",
			rep.DuplicatesFound, formatSeedBytes(rep.ReclaimableBytes))
	}
	return nil
}

type dedupeFile struct {
	path    string
	info    os.FileInfo
	size    int64
	dev     uint64
	vol     string
	uid     uint32
	gid     uint32
	nlink   uint64
	hasUnix bool
}

type dedupePartitionKey struct {
	sha     string
	dev     uint64
	vol     string
	perm    os.FileMode
	uid     uint32
	gid     uint32
	hasUnix bool
}

type dedupeInodeGroup struct {
	rep   dedupeFile
	paths []dedupeFile
}

func normalizeDedupeVolume(vol string) string {
	return strings.ToUpper(strings.TrimSpace(vol))
}

func buildDedupePartitionKey(sum string, f dedupeFile) dedupePartitionKey {
	return dedupePartitionKey{
		sha:     sum,
		dev:     f.dev,
		vol:     normalizeDedupeVolume(f.vol),
		perm:    f.info.Mode().Perm(),
		uid:     f.uid,
		gid:     f.gid,
		hasUnix: f.hasUnix,
	}
}

type dedupePreHashKey struct {
	pre     [32]byte
	dev     uint64
	vol     string
	perm    os.FileMode
	uid     uint32
	gid     uint32
	hasUnix bool
}

func buildDedupePreHashKey(pre [32]byte, f dedupeFile) dedupePreHashKey {
	return dedupePreHashKey{
		pre:     pre,
		dev:     f.dev,
		vol:     normalizeDedupeVolume(f.vol),
		perm:    f.info.Mode().Perm(),
		uid:     f.uid,
		gid:     f.gid,
		hasUnix: f.hasUnix,
	}
}

func runDedupe(opts dedupeOptions) (*dedupeReport, error) {
	rep := &dedupeReport{
		Dirs:         opts.Dirs,
		Apply:        opts.Apply,
		MinSizeBytes: opts.MinSizeBytes,
		Items:        []dedupeDuplicate{},
	}

	bySize := make(map[int64][]dedupeFile)
	seenPaths := make(map[string]bool)

	for _, rawDir := range opts.Dirs {
		trimmed := strings.TrimSpace(rawDir)
		if trimmed == "" {
			return nil, fmt.Errorf("dedupe: empty directory path")
		}
		absDir, err := filepath.Abs(trimmed)
		if err != nil {
			return nil, fmt.Errorf("dedupe: resolve %q: %w", rawDir, err)
		}
		// Resolve a symlinked cache root (common when ~/.cache/huggingface is moved to another drive)
		// while still leaving every symlink inside the tree strictly untouched.
		resolvedRoot, err := filepath.EvalSymlinks(absDir)
		if err != nil {
			return nil, fmt.Errorf("dedupe: resolve %q: %w", absDir, err)
		}
		info, err := os.Stat(resolvedRoot)
		if err != nil {
			return nil, fmt.Errorf("dedupe: stat %q: %w", resolvedRoot, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("dedupe: %q is not a directory", resolvedRoot)
		}
		err = filepath.WalkDir(resolvedRoot, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil // skip unreadable subdirectories best-effort
			}
			if d.Type()&os.ModeSymlink != 0 {
				rep.SymlinksSkipped++
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			base := filepath.Base(p)
			if strings.HasPrefix(base, ".openface-dedupe-") || strings.Contains(base, ".openface-dedupe.tmp.") {
				return nil
			}
			clean := filepath.Clean(p)
			if seenPaths[clean] {
				return nil
			}
			seenPaths[clean] = true
			fi, err := os.Lstat(clean)
			if err != nil || !fi.Mode().IsRegular() {
				return nil
			}
			rep.FilesScanned++
			if fi.Size() < opts.MinSizeBytes {
				return nil
			}
			dev, uid, gid, nlink, hasUnix := fileSystemMeta(fi)
			bySize[fi.Size()] = append(bySize[fi.Size()], dedupeFile{
				path:    clean,
				info:    fi,
				size:    fi.Size(),
				dev:     dev,
				vol:     dedupeVolumeKey(clean),
				uid:     uid,
				gid:     gid,
				nlink:   nlink,
				hasUnix: hasUnix,
			})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	// Deterministic size ordering (largest first so biggest wins show up at the top).
	sizes := make([]int64, 0, len(bySize))
	for sz, group := range bySize {
		if len(group) >= 2 {
			sizes = append(sizes, sz)
		}
	}
	sort.Slice(sizes, func(i, j int) bool { return sizes[i] > sizes[j] })

	type dedupeSizeBatch struct {
		size       int64
		candidates []dedupeInodeGroup
		jobStart   int
	}
	type dedupeHashJob struct {
		file dedupeFile
	}

	var batches []dedupeSizeBatch
	var hashJobs []dedupeHashJob

	for _, sz := range sizes {
		group := bySize[sz]
		sort.Slice(group, func(i, j int) bool { return group[i].path < group[j].path })

		// Group sibling paths that share the exact same underlying inode together instead of
		// discarding them, so --apply relinks EVERY path of a duplicate inode onto the keeper
		// and actually reclaims disk space even when duplicate inodes already have nlink > 1.
		inodeGroups := make([]dedupeInodeGroup, 0, len(group))
		for _, f := range group {
			matchedIdx := -1
			for idx := range inodeGroups {
				if os.SameFile(f.info, inodeGroups[idx].rep.info) {
					matchedIdx = idx
					break
				}
			}
			if matchedIdx >= 0 {
				inodeGroups[matchedIdx].paths = append(inodeGroups[matchedIdx].paths, f)
			} else {
				inodeGroups = append(inodeGroups, dedupeInodeGroup{
					rep:   f,
					paths: []dedupeFile{f},
				})
			}
		}
		if len(inodeGroups) < 2 {
			for _, ig := range inodeGroups {
				if len(ig.paths) > 1 {
					rep.AlreadyLinked += len(ig.paths) - 1
				}
			}
			continue
		}

		// Pre-filter by (4 KiB head + 4 KiB tail quick pre-hash for >= 64 KiB, filesystem device/volume,
		// permission bits, uid, gid) so non-matching same-size files are discarded in microseconds
		// before reading gigabytes for full-file SHA-256 verification.
		preBuckets := make(map[dedupePreHashKey][]int, len(inodeGroups))
		for idx, ig := range inodeGroups {
			var pre [32]byte
			if sz >= dedupePreHashThreshold {
				var err error
				pre, err = dedupeQuickPreHash(ig.rep)
				if err != nil {
					continue
				}
			}
			pk := buildDedupePreHashKey(pre, ig.rep)
			preBuckets[pk] = append(preBuckets[pk], idx)
		}

		keep := make([]bool, len(inodeGroups))
		keepCount := 0
		for _, idxs := range preBuckets {
			if len(idxs) >= 2 {
				for _, idx := range idxs {
					keep[idx] = true
					keepCount++
				}
			} else if len(idxs) == 1 && len(inodeGroups[idxs[0]].paths) > 1 {
				rep.AlreadyLinked += len(inodeGroups[idxs[0]].paths) - 1
			}
		}
		if keepCount < 2 {
			continue
		}

		batch := dedupeSizeBatch{
			size:       sz,
			candidates: make([]dedupeInodeGroup, 0, keepCount),
			jobStart:   len(hashJobs),
		}
		for idx, ig := range inodeGroups {
			if !keep[idx] {
				continue
			}
			batch.candidates = append(batch.candidates, ig)
			hashJobs = append(hashJobs, dedupeHashJob{file: ig.rep})
		}
		batches = append(batches, batch)
	}

	// Parallelize mandatory full-file SHA-256 verification across min(4, runtime.NumCPU()) workers
	// using sha256-simd + reusable 512 KiB read buffers while preserving O_NOFOLLOW + TOCTOU guards.
	fullSums := make([]string, len(hashJobs))
	if len(hashJobs) > 0 {
		workers := defaultHashConcurrency()
		if len(hashJobs) < workers {
			workers = len(hashJobs)
		}
		var next atomic.Int64
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				h := sha256simd.New()
				buf := make([]byte, dedupeHashBufSize)
				for {
					pos := int(next.Add(1) - 1)
					if pos >= len(hashJobs) {
						return
					}
					sum, err := dedupeSHA256WithBuf(hashJobs[pos].file, h, buf)
					if err == nil {
						fullSums[pos] = sum
					}
				}
			}()
		}
		wg.Wait()
	}

	for _, batch := range batches {
		sz := batch.size
		// Partition strictly by full-file (sha256, filesystem device/volume, permission bits, uid, gid)
		// so we never hardlink without full-file SHA-256 verification and never cross security boundaries.
		byPart := make(map[dedupePartitionKey][]dedupeInodeGroup)
		for i, ig := range batch.candidates {
			sum := fullSums[batch.jobStart+i]
			if sum == "" {
				continue
			}
			rep.CandidatesHashed++
			pk := buildDedupePartitionKey(sum, ig.rep)
			byPart[pk] = append(byPart[pk], ig)
		}

		keys := make([]dedupePartitionKey, 0, len(byPart))
		for k, list := range byPart {
			if len(list) >= 2 {
				keys = append(keys, k)
			} else if len(list) == 1 && len(list[0].paths) > 1 {
				rep.AlreadyLinked += len(list[0].paths) - 1
			}
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].sha != keys[j].sha {
				return keys[i].sha < keys[j].sha
			}
			if keys[i].dev != keys[j].dev {
				return keys[i].dev < keys[j].dev
			}
			if keys[i].vol != keys[j].vol {
				return keys[i].vol < keys[j].vol
			}
			if keys[i].perm != keys[j].perm {
				return keys[i].perm < keys[j].perm
			}
			if keys[i].uid != keys[j].uid {
				return keys[i].uid < keys[j].uid
			}
			return keys[i].gid < keys[j].gid
		})

		for _, pk := range keys {
			list := byPart[pk]
			// Prefer keeping an inode that has links outside our scan (so fully-scanned duplicate
			// inodes can be freed), then higher scanned link count (fewer relinks), then path order.
			sort.Slice(list, func(i, j int) bool {
				extI := list[i].rep.hasUnix && list[i].rep.nlink > uint64(len(list[i].paths))
				extJ := list[j].rep.hasUnix && list[j].rep.nlink > uint64(len(list[j].paths))
				if extI != extJ {
					return extI
				}
				if len(list[i].paths) != len(list[j].paths) {
					return len(list[i].paths) > len(list[j].paths)
				}
				return list[i].rep.path < list[j].rep.path
			})
			keeper := list[0]
			if len(keeper.paths) > 1 {
				rep.AlreadyLinked += len(keeper.paths) - 1
			}
			for _, dupGroup := range list[1:] {
				allLinksScanned := !dupGroup.rep.hasUnix || dupGroup.rep.nlink <= uint64(len(dupGroup.paths))
				if allLinksScanned {
					rep.ReclaimableBytes += sz
				}
				allSucceeded := true
				anyLinked := false
				for _, dup := range dupGroup.paths {
					item := dedupeDuplicate{
						KeeperPath: keeper.rep.path,
						TargetPath: dup.path,
						SHA256:     pk.sha,
						SizeBytes:  sz,
					}
					rep.DuplicatesFound++
					if opts.Apply {
						alreadySame, err := atomicHardlinkReplace(keeper.rep, dup)
						if err != nil {
							item.SkipReason = err.Error()
							allSucceeded = false
						} else if alreadySame {
							rep.AlreadyLinked++
							item.SkipReason = "already linked"
						} else {
							item.Applied = true
							rep.DuplicatesLinked++
							anyLinked = true
						}
					}
					rep.Items = append(rep.Items, item)
				}
				if opts.Apply && allLinksScanned && allSucceeded && anyLinked {
					rep.ReclaimedBytes += sz
				}
			}
		}
	}

	return rep, nil
}

func dedupeQuickPreHash(f dedupeFile) ([32]byte, error) {
	var zero [32]byte
	fh, err := openNoFollow(f.path)
	if err != nil {
		return zero, err
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return zero, fmt.Errorf("not a regular file")
	}
	if !sameUnchangedFile(f.info, fi) {
		return zero, fmt.Errorf("file modified during scan")
	}
	var sample [2 * dedupePreHashChunk]byte
	if _, err := fh.ReadAt(sample[:dedupePreHashChunk], 0); err != nil {
		return zero, err
	}
	if _, err := fh.ReadAt(sample[dedupePreHashChunk:], f.size-dedupePreHashChunk); err != nil {
		return zero, err
	}
	fiAfter, err := fh.Stat()
	if err != nil || !sameUnchangedFile(f.info, fiAfter) {
		return zero, fmt.Errorf("file modified while pre-hashing")
	}
	return sha256simd.Sum256(sample[:]), nil
}

func dedupeSHA256WithBuf(f dedupeFile, h hash.Hash, buf []byte) (string, error) {
	fh, err := openNoFollow(f.path)
	if err != nil {
		return "", err
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("not a regular file")
	}
	if !sameUnchangedFile(f.info, fi) {
		return "", fmt.Errorf("file modified during scan")
	}
	h.Reset()
	n, err := io.CopyBuffer(h, fh, buf)
	if err != nil {
		return "", err
	}
	if n != f.size {
		return "", fmt.Errorf("file size changed during hashing")
	}
	// Verify file metadata did not change while hashing.
	fiAfter, err := fh.Stat()
	if err != nil || !sameUnchangedFile(f.info, fiAfter) {
		return "", fmt.Errorf("file modified while hashing")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func dedupeSHA256(f dedupeFile) (string, error) {
	return dedupeSHA256WithBuf(f, sha256simd.New(), make([]byte, dedupeHashBufSize))
}

func sameUnchangedFile(orig, cur os.FileInfo) bool {
	if orig == nil || cur == nil || !cur.Mode().IsRegular() {
		return false
	}
	if !os.SameFile(orig, cur) {
		return false
	}
	if orig.Size() != cur.Size() || !orig.ModTime().Equal(cur.ModTime()) || orig.Mode().Perm() != cur.Mode().Perm() {
		return false
	}
	d1, u1, g1, _, ok1 := fileSystemMeta(orig)
	d2, u2, g2, _, ok2 := fileSystemMeta(cur)
	if ok1 && ok2 && (d1 != d2 || u1 != u2 || g1 != g2) {
		return false
	}
	return true
}

// atomicHardlinkReplace replaces dup with a hardlink to keeper safely:
// it re-verifies neither file changed since hashing (inode, size, mtime, mode, owner),
// creates a short random sibling temp hardlink first (failing cleanly without touching target
// on EXDEV), then atomically renames over target.
func atomicHardlinkReplace(keeper, dup dedupeFile) (bool, error) {
	kInfo, err := os.Lstat(keeper.path)
	if err != nil || !sameUnchangedFile(keeper.info, kInfo) {
		return false, fmt.Errorf("keeper changed since hashing (skipped safely)")
	}
	tInfo, err := os.Lstat(dup.path)
	if err != nil || !sameUnchangedFile(dup.info, tInfo) {
		return false, fmt.Errorf("target changed since hashing (skipped safely)")
	}
	if os.SameFile(kInfo, tInfo) {
		return true, nil
	}

	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return false, fmt.Errorf("generate temp suffix: %w", err)
	}
	tmp := filepath.Join(filepath.Dir(dup.path), ".openface-dedupe-"+hex.EncodeToString(rnd[:])+".tmp")
	if err := os.Link(keeper.path, tmp); err != nil {
		return false, fmt.Errorf("hardlink failed (possibly different filesystem): %w", err)
	}
	// Verify tmp points to the exact hashed keeper inode (guards against symlink swap before link).
	tmpInfo, err := os.Lstat(tmp)
	if err != nil || !sameUnchangedFile(keeper.info, tmpInfo) {
		_ = os.Remove(tmp)
		return false, fmt.Errorf("keeper changed during hardlink (skipped safely)")
	}
	// Re-verify target right before atomic rename.
	tInfo2, err := os.Lstat(dup.path)
	if err != nil || !sameUnchangedFile(dup.info, tInfo2) {
		_ = os.Remove(tmp)
		return false, fmt.Errorf("target changed before replace (skipped safely)")
	}
	if err := os.Rename(tmp, dup.path); err != nil {
		_ = os.Remove(tmp)
		return false, fmt.Errorf("atomic replace failed: %w", err)
	}
	return false, nil
}
