package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/openface-ai/openface/pkg/hfclient"
	"github.com/openface-ai/openface/pkg/seeder"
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
	minSizeStr := fs.String("min-size", "1MB", "Minimum file size to consider for deduplication (e.g. 1MB, 10MB)")
	apply := fs.Bool("apply", false, "Replace duplicate files with same-filesystem hardlinks (default: dry-run)")
	asJSON := fs.Bool("json", false, "Output deduplication report as JSON")
	if err := fs.Parse(reorderFlags(args, map[string]bool{
		"apply": true, "json": true, "h": true, "help": true,
	})); err != nil {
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
	uid     uint32
	gid     uint32
	nlink   uint64
	hasUnix bool
}

type dedupePartitionKey struct {
	sha     string
	dev     uint64
	perm    os.FileMode
	uid     uint32
	gid     uint32
	hasUnix bool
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

	for _, sz := range sizes {
		group := bySize[sz]
		sort.Slice(group, func(i, j int) bool { return group[i].path < group[j].path })

		// Collapse files that already share the exact same underlying inode (already hardlinked).
		uniqueInodes := make([]dedupeFile, 0, len(group))
		for _, f := range group {
			already := false
			for _, u := range uniqueInodes {
				if os.SameFile(f.info, u.info) {
					already = true
					rep.AlreadyLinked++
					break
				}
			}
			if !already {
				uniqueInodes = append(uniqueInodes, f)
			}
		}
		if len(uniqueInodes) < 2 {
			continue
		}

		// Hash only distinct same-size inodes using O_NOFOLLOW + post-open verification,
		// partitioning by (sha256, filesystem device, permission bits, uid, gid) so we never
		// cross filesystems or silently relax permissions/ownership boundaries.
		byPart := make(map[dedupePartitionKey][]dedupeFile)
		for _, f := range uniqueInodes {
			sum, err := dedupeSHA256(f)
			if err != nil {
				continue
			}
			rep.CandidatesHashed++
			pk := dedupePartitionKey{
				sha:     sum,
				dev:     f.dev,
				perm:    f.info.Mode().Perm(),
				uid:     f.uid,
				gid:     f.gid,
				hasUnix: f.hasUnix,
			}
			byPart[pk] = append(byPart[pk], f)
		}

		keys := make([]dedupePartitionKey, 0, len(byPart))
		for k, list := range byPart {
			if len(list) >= 2 {
				keys = append(keys, k)
			}
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].sha != keys[j].sha {
				return keys[i].sha < keys[j].sha
			}
			if keys[i].dev != keys[j].dev {
				return keys[i].dev < keys[j].dev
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
			keeper := list[0]
			for _, dup := range list[1:] {
				reclaim := sz
				if dup.hasUnix && dup.nlink > 1 {
					reclaim = 0
				}
				item := dedupeDuplicate{
					KeeperPath: keeper.path,
					TargetPath: dup.path,
					SHA256:     pk.sha,
					SizeBytes:  sz,
				}
				rep.DuplicatesFound++
				rep.ReclaimableBytes += reclaim
				if opts.Apply {
					alreadySame, err := atomicHardlinkReplace(keeper, dup)
					if err != nil {
						item.SkipReason = err.Error()
					} else if alreadySame {
						rep.AlreadyLinked++
						item.SkipReason = "already linked"
					} else {
						item.Applied = true
						rep.DuplicatesLinked++
						rep.ReclaimedBytes += reclaim
					}
				}
				rep.Items = append(rep.Items, item)
			}
		}
	}

	return rep, nil
}

func dedupeSHA256(f dedupeFile) (string, error) {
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
	h := sha256.New()
	n, err := io.Copy(h, fh)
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
