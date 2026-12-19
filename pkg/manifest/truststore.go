package manifest

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

const (
	// MaxTrustStoreBytes bounds ~/.openface/witnesses.json reads to 256 KiB.
	MaxTrustStoreBytes int64 = 256 << 10
	// MaxUserWitnessEntries caps user-added witness entries to avoid unbounded verification cost.
	MaxUserWitnessEntries = 256
	// MaxWitnessLabelRunes caps sanitized user witness labels.
	MaxWitnessLabelRunes = 64

	trustStoreFileVersion = 1
)

// TrustedWitnessEntry represents either a built-in pinned OpenFace witness or a
// user-added Ed25519 witness stored in ~/.openface/witnesses.json.
type TrustedWitnessEntry struct {
	PublicKeyHex string    `json:"public_key_hex"`
	Label        string    `json:"label"`
	AddedAt      time.Time `json:"added_at,omitempty"`
	BuiltIn      bool      `json:"built_in,omitempty"`
}

type trustStoreFile struct {
	Version   int                   `json:"version"`
	Witnesses []TrustedWitnessEntry `json:"witnesses"`
}

// DefaultTrustStorePath returns ~/.openface/witnesses.json (honoring OPENFACE_HOME).
// Returns "" if neither OPENFACE_HOME nor os.UserHomeDir() resolves (never falling back to /tmp).
func DefaultTrustStorePath() string {
	if env := strings.TrimSpace(os.Getenv("OPENFACE_HOME")); env != "" {
		return filepath.Join(env, "witnesses.json")
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".openface", "witnesses.json")
	}
	return ""
}

const errNoTrustStorePath = "manifest: cannot determine witness trust store path: set HOME or OPENFACE_HOME or pass --store"

func resolveTrustStorePath(path string) string {
	p := strings.TrimSpace(path)
	if p == "" {
		return DefaultTrustStorePath()
	}
	return filepath.Clean(p)
}

func sanitizeWitnessLabel(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	prevSpace := false
	runes := 0
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' {
			r = ' '
		}
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			continue
		}
		if unicode.IsSpace(r) {
			if prevSpace || b.Len() == 0 {
				continue
			}
			prevSpace = true
			b.WriteByte(' ')
			runes++
		} else {
			prevSpace = false
			b.WriteRune(r)
			runes++
		}
		if runes >= MaxWitnessLabelRunes {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func isBuiltInWitnessKey(pkHex string) bool {
	norm := strings.ToLower(strings.TrimSpace(pkHex))
	for _, k := range DefaultTrustedWitnessKeys {
		if strings.EqualFold(strings.TrimSpace(k), norm) {
			return true
		}
	}
	return false
}

func isHexPrefixAtLeast(s string, minLen int) bool {
	if len(s) < minLen || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

// LoadUserWitnesses loads and strictly validates user-added Ed25519 witnesses from path
// (defaults to DefaultTrustStorePath). When path resolves to "" (no HOME/OPENFACE_HOME),
// returns nil, nil. A missing file returns an empty slice and nil error.
// Symlinks, non-regular files, files > 256 KiB, corrupt JSON (including JSON null),
// group/world-writable or foreign-owned trust stores on Unix, and non-canonical or small-order
// Ed25519 public keys are rejected with clear errors.
func LoadUserWitnesses(path string) ([]TrustedWitnessEntry, error) {
	p := resolveTrustStorePath(path)
	if p == "" {
		return nil, nil
	}
	raw, err := readTrustStoreFileBounded(p, MaxTrustStoreBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []TrustedWitnessEntry{}, nil
		}
		return nil, err
	}

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("manifest: witness trust store %s is empty (corrupt JSON)", p)
	}

	var parsed []TrustedWitnessEntry
	switch trimmed[0] {
	case '[':
		if err := json.Unmarshal(trimmed, &parsed); err != nil {
			return nil, fmt.Errorf("manifest: parse witness trust store %s: %w", p, err)
		}
	case '{':
		var doc trustStoreFile
		if err := json.Unmarshal(trimmed, &doc); err != nil {
			return nil, fmt.Errorf("manifest: parse witness trust store %s: %w", p, err)
		}
		if doc.Version != 0 && doc.Version != trustStoreFileVersion {
			return nil, fmt.Errorf("manifest: unsupported witness trust store version %d in %s", doc.Version, p)
		}
		parsed = doc.Witnesses
	default:
		return nil, fmt.Errorf("manifest: witness trust store %s must contain a JSON object or array (corrupt JSON)", p)
	}

	if len(parsed) > MaxUserWitnessEntries {
		return nil, fmt.Errorf("manifest: witness trust store %s exceeds maximum %d entries", p, MaxUserWitnessEntries)
	}

	out := make([]TrustedWitnessEntry, 0, len(parsed))
	seen := make(map[string]bool, len(parsed))
	for i, entry := range parsed {
		pk, ok := ParseCanonicalEd25519PublicKey(entry.PublicKeyHex)
		if !ok {
			return nil, fmt.Errorf("manifest: witness trust store %s entry %d has invalid or small-order Ed25519 key %q", p, i, entry.PublicKeyHex)
		}
		pkHex := hex.EncodeToString(pk[:])
		if seen[pkHex] {
			continue
		}
		seen[pkHex] = true
		out = append(out, TrustedWitnessEntry{
			PublicKeyHex: pkHex,
			Label:        sanitizeWitnessLabel(entry.Label),
			AddedAt:      entry.AddedAt.UTC(),
			BuiltIn:      false,
		})
	}
	return out, nil
}

// AddUserWitness validates pubHex as a canonical non-small-order Ed25519 public key,
// sanitizes label, and atomically persists it (0600 in 0700 dir, refusing symlinks)
// into path (defaults to DefaultTrustStorePath).
func AddUserWitness(path, pubHex, label string) (TrustedWitnessEntry, error) {
	p := resolveTrustStorePath(path)
	if p == "" {
		return TrustedWitnessEntry{}, errors.New(errNoTrustStorePath)
	}
	pk, ok := ParseCanonicalEd25519PublicKey(pubHex)
	if !ok {
		return TrustedWitnessEntry{}, fmt.Errorf("manifest: rejected invalid, non-canonical, or small-order Ed25519 witness key %q", pubHex)
	}
	pkHex := hex.EncodeToString(pk[:])
	if isBuiltInWitnessKey(pkHex) {
		return TrustedWitnessEntry{}, fmt.Errorf("manifest: witness key %s is already trusted as a built-in witness", pkHex[:12])
	}

	cleanLabel := sanitizeWitnessLabel(label)
	if err := checkTrustStoreWriteTargets(p); err != nil {
		return TrustedWitnessEntry{}, err
	}

	existing, err := LoadUserWitnesses(p)
	if err != nil {
		return TrustedWitnessEntry{}, err
	}

	now := time.Now().UTC().Truncate(time.Second)
	entry := TrustedWitnessEntry{
		PublicKeyHex: pkHex,
		Label:        cleanLabel,
		AddedAt:      now,
		BuiltIn:      false,
	}

	updated := false
	for i := range existing {
		if existing[i].PublicKeyHex == pkHex {
			existing[i].Label = cleanLabel
			existing[i].AddedAt = now
			existing[i].BuiltIn = false
			updated = true
			break
		}
	}
	if !updated {
		if len(existing) >= MaxUserWitnessEntries {
			return TrustedWitnessEntry{}, fmt.Errorf("manifest: witness trust store reached maximum %d user entries", MaxUserWitnessEntries)
		}
		existing = append(existing, entry)
	}

	if err := saveUserWitnessesAtomic(p, existing); err != nil {
		return TrustedWitnessEntry{}, err
	}
	return entry, nil
}

// RemoveUserWitness removes a user-added witness matching keyOrLabel by full hex pubkey,
// hex prefix (>= 12 chars), or exact label. Attempting to remove any built-in OpenFace
// witness key or label is unconditionally refused.
func RemoveUserWitness(path, keyOrLabel string) (bool, error) {
	p := resolveTrustStorePath(path)
	if p == "" {
		return false, errors.New(errNoTrustStorePath)
	}
	query := strings.TrimSpace(keyOrLabel)
	if query == "" {
		return false, errors.New("manifest: witness key or label is required")
	}

	// Unconditionally refuse removing any built-in pinned witness by key, prefix >= 12, or label.
	queryLower := strings.ToLower(query)
	for _, bk := range DefaultTrustedWitnessKeys {
		norm := strings.ToLower(strings.TrimSpace(bk))
		if queryLower == norm || (isHexPrefixAtLeast(query, 12) && strings.HasPrefix(norm, queryLower)) {
			return false, fmt.Errorf("manifest: cannot remove built-in trusted witness %q", query)
		}
		if name := DefaultTrustedWitnessNames[norm]; name != "" && strings.EqualFold(query, name) {
			return false, fmt.Errorf("manifest: cannot remove built-in trusted witness %q", query)
		}
	}

	if err := checkTrustStoreWriteTargets(p); err != nil {
		return false, err
	}

	existing, err := LoadUserWitnesses(p)
	if err != nil {
		return false, err
	}
	if len(existing) == 0 {
		return false, nil
	}

	var matched []int
	isPrefix := isHexPrefixAtLeast(query, 12)
	for i, e := range existing {
		if strings.EqualFold(e.PublicKeyHex, query) ||
			(isPrefix && strings.HasPrefix(e.PublicKeyHex, queryLower)) ||
			(e.Label != "" && e.Label == query) {
			matched = append(matched, i)
		}
	}
	if len(matched) == 0 {
		return false, nil
	}
	if len(matched) > 1 {
		return false, fmt.Errorf("manifest: ambiguous witness selector %q matches %d entries; specify full 64-char hex public key", query, len(matched))
	}

	idx := matched[0]
	next := make([]TrustedWitnessEntry, 0, len(existing)-1)
	next = append(next, existing[:idx]...)
	next = append(next, existing[idx+1:]...)

	if err := saveUserWitnessesAtomic(p, next); err != nil {
		return false, err
	}
	return true, nil
}

// ListEffectiveWitnesses returns all built-in pinned OpenFace witnesses followed by
// user-added Ed25519 witnesses from path (defaults to DefaultTrustStorePath).
func ListEffectiveWitnesses(path string) ([]TrustedWitnessEntry, error) {
	p := resolveTrustStorePath(path)
	userEntries, err := LoadUserWitnesses(p)
	if err != nil {
		return nil, err
	}

	out := make([]TrustedWitnessEntry, 0, len(DefaultTrustedWitnessKeys)+len(userEntries))
	seen := make(map[string]bool, len(DefaultTrustedWitnessKeys)+len(userEntries))
	for _, k := range DefaultTrustedWitnessKeys {
		norm := strings.ToLower(strings.TrimSpace(k))
		if norm == "" || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, TrustedWitnessEntry{
			PublicKeyHex: norm,
			Label:        DefaultTrustedWitnessNames[norm],
			BuiltIn:      true,
		})
	}
	for _, e := range userEntries {
		if seen[e.PublicKeyHex] {
			continue
		}
		seen[e.PublicKeyHex] = true
		e.BuiltIn = false
		out = append(out, e)
	}
	return out, nil
}

func ancestorDirs(absPath string) []string {
	var dirs []string
	cur := filepath.Dir(absPath)
	for {
		dirs = append(dirs, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	for i, j := 0, len(dirs)-1; i < j; i, j = i+1, j-1 {
		dirs[i], dirs[j] = dirs[j], dirs[i]
	}
	return dirs
}

// checkTrustStoreAncestors walks every existing ancestor directory of path from root down
// via os.Lstat and fails closed if any existing ancestor is a symlink (excluding verified
// read-only root-owned OS volume symlinks such as /var -> private/var on macOS) or non-directory.
func checkTrustStoreAncestors(path string) error {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("manifest: resolve witness trust store path %s: %w", path, err)
	}
	for _, dir := range ancestorDirs(absPath) {
		lfi, err := os.Lstat(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// Remaining deeper directories do not exist yet.
				break
			}
			return fmt.Errorf("manifest: stat witness trust store ancestor %s: %w", dir, err)
		}
		if lfi.Mode()&os.ModeSymlink != 0 {
			if isTrustedOSSystemSymlink(dir, lfi) {
				continue
			}
			return fmt.Errorf("manifest: refusing symlinked ancestor directory %s for witness trust store %s", dir, path)
		}
		if !lfi.IsDir() {
			return fmt.Errorf("manifest: refusing non-directory ancestor %s for witness trust store %s", dir, path)
		}
	}
	return nil
}

func checkTrustStoreWriteTargets(path string) error {
	if err := checkTrustStoreAncestors(path); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if lfi, err := os.Lstat(dir); err == nil {
		if lfi.Mode()&os.ModeSymlink != 0 || !lfi.IsDir() {
			return fmt.Errorf("manifest: refusing to write witness trust store inside symlink or non-directory %s", dir)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("manifest: stat witness trust store dir %s: %w", dir, err)
	}
	if lfi, err := os.Lstat(path); err == nil {
		if lfi.Mode()&os.ModeSymlink != 0 || !lfi.Mode().IsRegular() {
			return fmt.Errorf("manifest: refusing to overwrite symlink or non-regular witness trust store %s", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("manifest: stat witness trust store %s: %w", path, err)
	}
	return nil
}

func saveUserWitnessesAtomic(path string, entries []TrustedWitnessEntry) error {
	if err := checkTrustStoreWriteTargets(path); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("manifest: create witness trust store dir %s: %w", dir, err)
	}
	if err := checkTrustStoreAncestors(path); err != nil {
		return err
	}
	if lfi, err := os.Lstat(dir); err != nil {
		return fmt.Errorf("manifest: stat witness trust store dir %s: %w", dir, err)
	} else if lfi.Mode()&os.ModeSymlink != 0 || !lfi.IsDir() {
		return fmt.Errorf("manifest: refusing to write witness trust store inside symlink or non-directory %s", dir)
	}

	persisted := make([]TrustedWitnessEntry, 0, len(entries))
	for _, e := range entries {
		e.BuiltIn = false
		persisted = append(persisted, e)
	}
	doc := trustStoreFile{
		Version:   trustStoreFileVersion,
		Witnesses: persisted,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("manifest: marshal witness trust store: %w", err)
	}
	raw = append(raw, '\n')
	if int64(len(raw)) > MaxTrustStoreBytes {
		return fmt.Errorf("manifest: serialized witness trust store exceeds %d byte limit", MaxTrustStoreBytes)
	}

	tmp, err := os.CreateTemp(dir, ".witnesses-*.tmp")
	if err != nil {
		return fmt.Errorf("manifest: create temp witness trust store: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("manifest: chmod temp witness trust store: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("manifest: write temp witness trust store: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("manifest: sync temp witness trust store: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("manifest: close temp witness trust store: %w", err)
	}
	// Re-check destination immediately before atomic rename to narrow symlink race window.
	if lfi, err := os.Lstat(path); err == nil {
		if lfi.Mode()&os.ModeSymlink != 0 || !lfi.Mode().IsRegular() {
			return fmt.Errorf("manifest: refusing to overwrite symlink or non-regular witness trust store %s", path)
		}
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("manifest: commit witness trust store %s: %w", path, err)
	}
	cleanup = false
	invalidateUserWitnessLabelCache()
	return nil
}
