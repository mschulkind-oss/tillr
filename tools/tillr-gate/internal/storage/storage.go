package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr/settings"
)

const (
	// EphemeralDirEnv overrides the Tier-1 ephemeral scratch root (default os.TempDir()).
	EphemeralDirEnv = "TILLR_EPHEMERAL_DIR"
	// ScratchDirEnv names the Tier-2 fast local scratch root for rebuildable caches and
	// conservative Tier-1 spillover.
	ScratchDirEnv = "TILLR_SCRATCH_DIR"
	// Tier1MinFreeBytesEnv overrides the minimum free bytes required on Tier 1 before
	// spilling to Tier 2 (default 2 GiB).
	Tier1MinFreeBytesEnv = "TILLR_TIER1_MIN_FREE_BYTES"
	// Tier1MinFreePctEnv overrides the minimum free percentage of filesystem capacity
	// required on Tier 1 before spilling to Tier 2 (default 25).
	Tier1MinFreePctEnv = "TILLR_TIER1_MIN_FREE_PCT"
	// Tier1MinFreeInodesEnv overrides the minimum free inode count required on Tier 1.
	Tier1MinFreeInodesEnv = "TILLR_TIER1_MIN_FREE_INODES"
	// Tier1MinFreeInodePctEnv overrides the minimum free percentage of filesystem inodes.
	Tier1MinFreeInodePctEnv = "TILLR_TIER1_MIN_FREE_INODE_PCT"

	// DefaultTier1MinFreeBytes is the default absolute free-space floor for Tier 1 (2 GiB).
	DefaultTier1MinFreeBytes uint64 = 2 << 30
	// DefaultTier1MinFreePct is the default percentage free-space floor for Tier 1 (25%).
	DefaultTier1MinFreePct uint64 = 25
	// DefaultTier1MinFreeInodes is the conservative inode floor for Tier 1 scratch.
	DefaultTier1MinFreeInodes uint64 = 10_000
	// DefaultTier1MinFreeInodePct is the conservative percentage floor for Tier 1 inodes.
	DefaultTier1MinFreeInodePct uint64 = 1
	// DefaultScratchMinFreeBytes is the hard fail-fast floor for the selected scratch mount.
	DefaultScratchMinFreeBytes uint64 = 256 << 20
	// DefaultScratchMinFreeInodes is the hard fail-fast floor for the selected scratch mount.
	DefaultScratchMinFreeInodes uint64 = 1_024
)

// ResolveGateCacheRoot returns the base directory for rebuildable gate caches
// (results/, evidence/, test-verdicts/, go-mod-identity/) for a repository identified
// by gitCommonDir.
//
// When TILLR_SCRATCH_DIR (Tier 2) is set, caches are placed under a per-repository
// hashed subdirectory of TILLR_SCRATCH_DIR so they do not churn Tier-3 .git/ storage.
// When TILLR_SCRATCH_DIR is unset, it falls back cleanly to <gitCommonDir>/tillr-gate.
func ResolveGateCacheRoot(gitCommonDir string) string {
	clean := filepath.Clean(strings.TrimSpace(gitCommonDir))
	repoRoot := storageRepoRoot(clean)
	scratch, _ := settings.ResolveScratchDir(repoRoot, os.Getenv)
	if scratch != "" {
		canonical := clean
		if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != "" {
			canonical = resolved
		}
		sum := sha256.Sum256([]byte(canonical))
		slug := hex.EncodeToString(sum[:8])
		return filepath.Join(scratch, "tillr-gate-cache", slug, "tillr-gate")
	}
	return filepath.Join(clean, "tillr-gate")
}

// ScratchDir returns the configured Tier-2 scratch root: TILLR_SCRATCH_DIR when set,
// otherwise [storage] scratch_dir (relative paths rooted at the repository root). It
// returns "" when neither is set or the configuration cannot be read.
func ScratchDir() string {
	dir, _ := settings.ResolveScratchDir(storageRepoRoot(""), os.Getenv)
	return dir
}

// ResolveEphemeralDir returns a Tier-1 scratch root (TILLR_EPHEMERAL_DIR, defaulting
// to os.TempDir()) when Tier 1 satisfies the conservative free-space floor. When Tier 1
// headroom is tight or cannot be probed, it spills safely to Tier 2 (TILLR_SCRATCH_DIR,
// or fallbackDir when TILLR_SCRATCH_DIR is unset; if both are empty, returns Tier 1).
func ResolveEphemeralDir(fallbackDir string) string {
	dir, _ := ResolveEphemeralDirWithStatus(fallbackDir)
	return dir
}

// ResolveEphemeralDirWithStatus is ResolveEphemeralDir plus a boolean reporting whether
// Tier 1 headroom was insufficient and allocation spilled to Tier 2 / fallback.
func ResolveEphemeralDirWithStatus(fallbackDir string) (string, bool) {
	repoRoot := storageRepoRoot("")
	tier1, _ := settings.ResolveEphemeralDir(repoRoot, os.Getenv)
	if tier1 == "" {
		tier1 = defaultEphemeralDir()
	}
	if HasTier1Headroom(tier1) {
		return tier1, false
	}
	if tier2, _ := settings.ResolveScratchDir(repoRoot, os.Getenv); tier2 != "" {
		return tier2, true
	}
	if fb := strings.TrimSpace(fallbackDir); fb != "" {
		return fb, true
	}
	return tier1, true
}

// HasTier1Headroom reports whether dir's filesystem has at least
// max(minFreePct% of total, minFreeBytes) available bytes.
func HasTier1Headroom(dir string) bool {
	probeDir := nearestExistingDir(dir)
	if probeDir == "" {
		return false
	}
	total, avail, inodes, freeInodes, err := statfsHeadroom(probeDir)
	if err != nil || total == 0 {
		return false
	}
	minBytes := parseEnvUint64(Tier1MinFreeBytesEnv, DefaultTier1MinFreeBytes)
	minPct := parseEnvUint64(Tier1MinFreePctEnv, DefaultTier1MinFreePct)
	minInodes := parseEnvUint64(Tier1MinFreeInodesEnv, DefaultTier1MinFreeInodes)
	minInodePct := parseEnvUint64(Tier1MinFreeInodePctEnv, DefaultTier1MinFreeInodePct)
	if minPct > 100 || minInodePct > 100 {
		return false
	}
	pctBytes := percentageOf(total, minPct)
	requiredBytes := max(minBytes, pctBytes)
	pctInodes := percentageOf(inodes, minInodePct)
	requiredInodes := max(minInodes, pctInodes)
	return avail >= requiredBytes && (inodes == 0 || freeInodes >= requiredInodes)
}

func defaultEphemeralDir() string {
	if tmp := strings.TrimSpace(os.Getenv("TMPDIR")); tmp != "" {
		return tmp
	}
	return preferredTempRoot("/tmp", "/var/tmp")
}

// preferredTempRoot keeps temporary allocations on primary unless alternate is a distinct,
// writable filesystem with strictly more free bytes and at least as many free inodes.
var tempRootHeadroomFn = statfsHeadroom
var sameTempFilesystemFn = sameFilesystem

func preferredTempRoot(primary, alternate string) string {
	if !writableDirectory(primary) || !writableDirectory(alternate) {
		return primary
	}
	primaryTotal, primaryAvail, primaryInodes, primaryFreeInodes, primaryErr := tempRootHeadroomFn(primary)
	alternateTotal, alternateAvail, alternateInodes, alternateFreeInodes, alternateErr := tempRootHeadroomFn(alternate)
	if primaryErr != nil || alternateErr != nil || primaryTotal == 0 || alternateTotal == 0 || sameTempFilesystemFn(primary, alternate) {
		return primary
	}
	if alternateAvail <= primaryAvail {
		return primary
	}
	if primaryInodes != 0 && alternateInodes != 0 && alternateFreeInodes < primaryFreeInodes {
		return primary
	}
	return alternate
}

func writableDirectory(dir string) bool {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	probe, err := os.CreateTemp(dir, ".tillr-temp-probe-*")
	if err != nil {
		return false
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return true
}

// HasScratchHeadroom reports whether the selected scratch mount has enough room to
// start a check. ResolveEphemeralDir handles percentage-based spillover; this hard
// floor avoids refusing a healthy spill target merely because it has less than the
// preferred percentage of a very large filesystem free.
func HasScratchHeadroom(dir string) bool {
	probeDir := nearestExistingDir(dir)
	if probeDir == "" {
		return false
	}
	_, avail, inodes, freeInodes, err := statfsHeadroom(probeDir)
	if err != nil {
		return false
	}
	minBytes := parseEnvUint64(Tier1MinFreeBytesEnv, DefaultScratchMinFreeBytes)
	minInodes := parseEnvUint64(Tier1MinFreeInodesEnv, DefaultScratchMinFreeInodes)
	return avail >= minBytes && (inodes == 0 || freeInodes >= minInodes)
}

func percentageOf(total, pct uint64) uint64 {
	return (total/100)*pct + ((total%100)*pct)/100
}

func parseEnvUint64(key string, fallback uint64) uint64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return fallback
	}
	return v
}

func storageRepoRoot(gitCommonDir string) string {
	if clean := filepath.Clean(strings.TrimSpace(gitCommonDir)); clean != "." && clean != "" {
		if filepath.Base(clean) == ".git" {
			return filepath.Dir(clean)
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "."
	}
	for dir := cwd; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".tillr.toml")); err == nil {
			return dir
		}
		if parent := filepath.Dir(dir); parent == dir {
			break
		}
	}
	return cwd
}

func nearestExistingDir(dir string) string {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || clean == "." {
		return ""
	}
	cur := clean
	for {
		if info, err := os.Stat(cur); err == nil && info.IsDir() {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}
