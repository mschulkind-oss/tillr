package pack

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultCacheRoot returns the durable content-addressed pack cache directory:
// $XDG_CACHE_HOME/tillr/packs, or <UserCacheDir>/tillr/packs, never /tmp.
func DefaultCacheRoot() (string, error) {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); xdg != "" {
		clean := filepath.Clean(xdg)
		if isTmpDir(clean) {
			return "", fmt.Errorf("XDG_CACHE_HOME %q must not point to /tmp", xdg)
		}
		return filepath.Join(clean, "tillr", "packs"), nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("resolve user cache dir (set XDG_CACHE_HOME): %w", err)
	}
	clean := filepath.Clean(base)
	if clean == "" || isTmpDir(clean) {
		return "", fmt.Errorf("user cache dir %q is not a durable cache root (set XDG_CACHE_HOME)", base)
	}
	return filepath.Join(clean, "tillr", "packs"), nil
}

func isTmpDir(clean string) bool {
	return clean == "/tmp" || strings.HasPrefix(clean, "/tmp/")
}

// CacheEntryDir returns the content-addressed directory for treeSHA256 under cacheRoot.
func CacheEntryDir(cacheRoot, treeSHA256 string) string {
	return filepath.Join(cacheRoot, treeSHA256)
}

// LookupCachedPack verifies that treeSHA256 exists in cacheRoot and that its
// recomputed tree_sha256 matches treeSHA256. It is strictly read-only.
func LookupCachedPack(cacheRoot, treeSHA256 string) (string, error) {
	if !hex64Pattern.MatchString(treeSHA256) {
		return "", fmt.Errorf("invalid tree_sha256 %q", treeSHA256)
	}
	dir := CacheEntryDir(cacheRoot, treeSHA256)
	info, err := os.Stat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("pack cache miss for %s at %s (run tillr pack sync)", treeSHA256, filepath.ToSlash(dir))
		}
		return "", fmt.Errorf("stat cached pack %s: %w", filepath.ToSlash(dir), err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("cached pack %s is not a directory", filepath.ToSlash(dir))
	}
	actual, err := ComputeTreeSHA256Dir(dir)
	if err != nil {
		return "", fmt.Errorf("verify cached pack %s: %w", filepath.ToSlash(dir), err)
	}
	if actual != treeSHA256 {
		return "", fmt.Errorf("cached pack %s tree_sha256 mismatch: want %s, got %s", filepath.ToSlash(dir), treeSHA256, actual)
	}
	return dir, nil
}

// commitToCache atomically moves a validated, extracted staging directory
// (already created as a sibling inside cacheRoot) into <cacheRoot>/<treeSHA256>.
func commitToCache(cacheRoot, stagingDir, treeSHA256 string) (string, error) {
	finalDir := CacheEntryDir(cacheRoot, treeSHA256)
	if info, err := os.Stat(finalDir); err == nil && info.IsDir() {
		actual, verifyErr := ComputeTreeSHA256Dir(finalDir)
		if verifyErr == nil && actual == treeSHA256 {
			return finalDir, nil
		}
		return "", fmt.Errorf("existing cache entry %s is corrupted (want %s, got %s)", filepath.ToSlash(finalDir), treeSHA256, actual)
	}
	if err := os.Rename(stagingDir, finalDir); err != nil {
		// Check if a concurrent writer finished first.
		if info, statErr := os.Stat(finalDir); statErr == nil && info.IsDir() {
			actual, verifyErr := ComputeTreeSHA256Dir(finalDir)
			if verifyErr == nil && actual == treeSHA256 {
				return finalDir, nil
			}
		}
		return "", fmt.Errorf("atomic rename into cache %s: %w", filepath.ToSlash(finalDir), err)
	}
	return finalDir, nil
}
