package lanepool

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
	"github.com/mschulkind-oss/tillr/ephemeraltag"
)

// SharedCacheSpec maps a language/package-manager cache environment variable
// to its subdirectory name under the Tier-2 caches root.
type SharedCacheSpec struct {
	EnvVar string
	Subdir string
}

// SharedLanguageCaches lists the non-Go language caches propagated onto Tier 2
// when unset. GOCACHE and GOMODCACHE are intentionally excluded so the existing
// GOCACHE overlay / Landlock behavior is untouched.
var SharedLanguageCaches = []SharedCacheSpec{
	{EnvVar: "UV_CACHE_DIR", Subdir: "uv"},
	{EnvVar: "NPM_CONFIG_CACHE", Subdir: "npm"},
	{EnvVar: "PNPM_STORE_DIR", Subdir: "pnpm"},
	{EnvVar: "CARGO_HOME", Subdir: "cargo"},
	{EnvVar: "PIP_CACHE_DIR", Subdir: "pip"},
}

// Tier2CacheBase returns the Tier-2 directory holding shared language caches:
//  1. <tier2Override>/caches when tier2Override is set;
//  2. <scratchDir>/caches when scratchDir (TILLR_SCRATCH_DIR) is set;
//  3. <laneRoot>/.caches when laneRoot is set;
//  4. "" otherwise.
func Tier2CacheBase(scratchDir, laneRoot, tier2Override string) string {
	if base := strings.TrimSpace(tier2Override); base != "" {
		return filepath.Join(filepath.Clean(base), "caches")
	}
	if base := strings.TrimSpace(scratchDir); base != "" {
		return filepath.Join(filepath.Clean(base), "caches")
	}
	if base := strings.TrimSpace(laneRoot); base != "" {
		return filepath.Join(filepath.Clean(base), ".caches")
	}
	return ""
}

// SharedCacheEnv appends Tier-2 shared language cache environment variables
// (UV_CACHE_DIR, NPM_CONFIG_CACHE, PNPM_STORE_DIR, CARGO_HOME, PIP_CACHE_DIR)
// to env when each variable is currently unset or empty in env.
// Already-set values are preserved, and GOCACHE/GOMODCACHE are never modified.
func SharedCacheEnv(env []string, scratchDir, laneRoot, tier2Override string) []string {
	if strings.TrimSpace(scratchDir) == "" {
		scratchDir = envLookup(env, detachedpool.ScratchDirEnv)
		if scratchDir == "" {
			scratchDir = os.Getenv(detachedpool.ScratchDirEnv)
		}
	}
	cacheBase := Tier2CacheBase(scratchDir, laneRoot, tier2Override)
	if cacheBase == "" {
		return env
	}
	_ = os.MkdirAll(cacheBase, 0o755)
	ephemeraltag.MarkCacheDir(cacheBase)
	out := append([]string(nil), env...)
	for _, spec := range SharedLanguageCaches {
		if strings.TrimSpace(envLookup(out, spec.EnvVar)) != "" {
			continue
		}
		dir := filepath.Join(cacheBase, spec.Subdir)
		_ = os.MkdirAll(dir, 0o755)
		out = append(out, spec.EnvVar+"="+dir)
	}
	return out
}

func envLookup(env []string, key string) string {
	prefix := key + "="
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], prefix); ok {
			return v
		}
	}
	return ""
}
