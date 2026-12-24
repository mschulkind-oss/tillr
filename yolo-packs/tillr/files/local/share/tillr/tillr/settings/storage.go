package settings

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// Default [storage] values (tiered-storage-and-event-compaction.md, Section 3 and Section 4).
const (
	DefaultStorageTerminalGraceDays             int64 = 7
	DefaultStorageArchiveRetentionDays          int64 = 0
	DefaultStorageRawRetentionHours             int64 = 24
	DefaultStorageRollup5mDays                  int64 = 14
	DefaultStorageRollup1hDays                  int64 = 90
	DefaultStoragePayloadCompressThresholdBytes int64 = 1024
	DefaultStorageCompactionSizeThresholdMB     int64 = 50
)

// Storage configures retention, compaction thresholds, and optional Tier-1/Tier-2
// filesystem roots ([storage] in .tillr.toml). ArchiveRetentionDays of 0 keeps archive
// bundles permanently; TerminalGraceDays of 0 makes terminal items eligible immediately.
type Storage struct {
	TerminalGraceDays             int64
	ArchiveRetentionDays          int64
	RawRetentionHours             int64
	Rollup5mDays                  int64
	Rollup1hDays                  int64
	PayloadCompressThresholdBytes int64
	CompactionSizeThresholdMB     int64
	ScratchDir                    string
	EphemeralDir                  string
}

// DefaultStorage returns the defaults used when [storage] is absent.
func DefaultStorage() Storage {
	return Storage{
		TerminalGraceDays:             DefaultStorageTerminalGraceDays,
		ArchiveRetentionDays:          DefaultStorageArchiveRetentionDays,
		RawRetentionHours:             DefaultStorageRawRetentionHours,
		Rollup5mDays:                  DefaultStorageRollup5mDays,
		Rollup1hDays:                  DefaultStorageRollup1hDays,
		PayloadCompressThresholdBytes: DefaultStoragePayloadCompressThresholdBytes,
		CompactionSizeThresholdMB:     DefaultStorageCompactionSizeThresholdMB,
	}
}

// ReadStorage reads only <root>/.tillr.toml's [storage] table.
func ReadStorage(root string) (Storage, error) {
	path := filepath.Join(root, ".tillr.toml")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return DefaultStorage(), nil
	}
	if err != nil {
		return Storage{}, fmt.Errorf("%s: expected a readable settings file: %w", path, err)
	}
	return ParseStorage(path, raw)
}

// ParseStorage parses only the [storage] table from bytes already read.
func ParseStorage(path string, raw []byte) (Storage, error) {
	var tables map[string]any
	if err := toml.Unmarshal(raw, &tables); err != nil {
		return Storage{}, fmt.Errorf("%s: expected valid TOML: %w", path, err)
	}
	rawStorage, present := tables["storage"]
	if !present {
		return DefaultStorage(), nil
	}
	values, ok := rawStorage.(map[string]any)
	if !ok {
		return Storage{}, fmt.Errorf("%s: storage: expected a table", path)
	}
	return parseStorage(path, values)
}

func parseStorage(path string, values map[string]any) (Storage, error) {
	s := DefaultStorage()
	for _, key := range keys(values) {
		full := "storage." + key
		val := values[key]
		if key == "scratch_dir" || key == "ephemeral_dir" {
			value, ok := val.(string)
			if !ok || strings.ContainsRune(value, '\x00') {
				return Storage{}, fmt.Errorf("%s: %s: expected a path string without NUL bytes", path, full)
			}
			value = strings.TrimSpace(value)
			if key == "scratch_dir" {
				s.ScratchDir = value
			} else {
				s.EphemeralDir = value
			}
			continue
		}
		var target *int64
		minimum := int64(1)
		switch key {
		case "terminal_grace_days":
			target, minimum = &s.TerminalGraceDays, 0
		case "archive_retention_days":
			target, minimum = &s.ArchiveRetentionDays, 0
		case "raw_retention_hours":
			target = &s.RawRetentionHours
		case "rollup_5m_days":
			target = &s.Rollup5mDays
		case "rollup_1h_days":
			target = &s.Rollup1hDays
		case "payload_compress_threshold_bytes":
			target = &s.PayloadCompressThresholdBytes
		case "compaction_size_threshold_mb":
			target = &s.CompactionSizeThresholdMB
		default:
			return Storage{}, fmt.Errorf("%s: %s: expected a known storage key (terminal_grace_days, archive_retention_days, raw_retention_hours, rollup_5m_days, rollup_1h_days, payload_compress_threshold_bytes, compaction_size_threshold_mb, scratch_dir or ephemeral_dir)", path, full)
		}
		n, ok := val.(int64)
		if !ok || n < minimum {
			if minimum == 0 {
				return Storage{}, fmt.Errorf("%s: %s: expected a non-negative integer", path, full)
			}
			return Storage{}, fmt.Errorf("%s: %s: expected a positive integer", path, full)
		}
		*target = n
	}
	return s, nil
}

// ResolveScratchDir returns TILLR_SCRATCH_DIR when set, otherwise [storage]
// scratch_dir. Relative configured paths are rooted at repoRoot.
func ResolveScratchDir(repoRoot string, getenv func(string) string) (string, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if dir := strings.TrimSpace(getenv("TILLR_SCRATCH_DIR")); dir != "" {
		return canonicalStoragePath(repoRoot, dir), nil
	}
	cfg, err := ReadStorage(repoRoot)
	if err != nil {
		return "", err
	}
	return canonicalStoragePath(repoRoot, cfg.ScratchDir), nil
}

// ResolveEphemeralDir returns TILLR_EPHEMERAL_DIR when set, otherwise [storage]
// ephemeral_dir. Relative configured paths are rooted at repoRoot.
func ResolveEphemeralDir(repoRoot string, getenv func(string) string) (string, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if dir := strings.TrimSpace(getenv("TILLR_EPHEMERAL_DIR")); dir != "" {
		return canonicalStoragePath(repoRoot, dir), nil
	}
	cfg, err := ReadStorage(repoRoot)
	if err != nil {
		return "", err
	}
	return canonicalStoragePath(repoRoot, cfg.EphemeralDir), nil
}

func canonicalStoragePath(repoRoot, dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if !filepath.IsAbs(dir) && repoRoot != "" {
		dir = filepath.Join(repoRoot, dir)
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	}
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(dir)); err == nil {
		return filepath.Join(resolved, filepath.Base(dir))
	}
	return filepath.Clean(dir)
}

// RepoStorageScope isolates one repository under a shared Tier-2 root.
func RepoStorageScope(repoRoot string) string {
	key := canonicalStoragePath("", repoRoot)
	sum := sha256.Sum256([]byte(key))
	name := strings.ToLower(filepath.Base(key))
	var slug strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			slug.WriteRune(r)
		} else {
			slug.WriteByte('-')
		}
	}
	clean := strings.Trim(slug.String(), "-")
	if clean == "" {
		clean = "repo"
	}
	return clean + "-" + hex.EncodeToString(sum[:8])
}

// Tier2Path returns an artifact path under <scratch>/<repo-scope>, or "" when no
// scratch root is configured.
func Tier2Path(repoRoot, name string, getenv func(string) string) (string, error) {
	scratch, err := ResolveScratchDir(repoRoot, getenv)
	if err != nil || scratch == "" {
		return "", err
	}
	return filepath.Join(scratch, RepoStorageScope(repoRoot), name), nil
}

// EffectiveLoopDir returns the repository-scoped Tier-2 loop directory when
// configured, otherwise the historical <repoRoot>/.tillr/loop path.
func EffectiveLoopDir(repoRoot string) string {
	if tier2, err := Tier2Path(repoRoot, "loop", os.Getenv); err == nil && tier2 != "" {
		return tier2
	}
	return filepath.Join(repoRoot, ".tillr", "loop")
}
