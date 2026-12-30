package lanepool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/mschulkind-oss/tillr/settings"
	"golang.org/x/sys/unix"
)

// DedupOptions configures tracked large-file deduplication in a worktree.
type DedupOptions struct {
	Mode          string
	MinBytes      int64
	Patterns      []string
	CacheDir      string
	GitEnv        []string
	ForceHardlink bool
}

// DedupResult summarizes worktree deduplication actions.
type DedupResult struct {
	Reflinked     int
	Hardlinked    int
	AlreadyLinked int
	Skipped       int
}

// BlobCacheDir returns the shared same-filesystem blob cache directory for
// worktree (preferring laneRoot/.blob-cache when laneRoot is set).
func BlobCacheDir(laneRoot, worktree string) string {
	if laneRoot != "" {
		return filepath.Join(laneRoot, ".blob-cache")
	}
	if filepath.Base(worktree) == "worktree" {
		return filepath.Join(filepath.Dir(filepath.Dir(worktree)), ".blob-cache")
	}
	return filepath.Join(filepath.Dir(worktree), ".blob-cache")
}

// ScopeTouchesExcluded reports whether any allowed path in scope overlaps with
// any sparse-checkout exclusion pattern. When allowedPaths is empty
// (unrestricted scope), it returns true so no tracked files are hidden.
func ScopeTouchesExcluded(allowedPaths, excludePatterns []string) bool {
	if len(excludePatterns) == 0 {
		return false
	}
	if len(allowedPaths) == 0 {
		return true
	}
	for _, rawAllowed := range allowedPaths {
		a := normalizeRepoRelPattern(rawAllowed)
		if a == "" || a == "*" || a == "**" {
			return true
		}
		for _, rawExcl := range excludePatterns {
			e := normalizeRepoRelPattern(rawExcl)
			if e == "" {
				continue
			}
			if patternsOverlap(a, e) {
				return true
			}
		}
	}
	return false
}

func normalizeRepoRelPattern(p string) string {
	p = strings.TrimSpace(filepath.ToSlash(p))
	p = strings.TrimPrefix(p, "./")
	p = strings.Trim(p, "/")
	return p
}

func patternsOverlap(a, b string) bool {
	if a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/") {
		return true
	}
	aPrefix := staticGlobPrefix(a)
	bPrefix := staticGlobPrefix(b)
	if aPrefix != "" && bPrefix != "" {
		if aPrefix == bPrefix || strings.HasPrefix(aPrefix, bPrefix+"/") || strings.HasPrefix(bPrefix, aPrefix+"/") {
			return true
		}
	}
	if hasGlobMeta(a) && matchRepoPattern(a, b) {
		return true
	}
	if hasGlobMeta(b) && matchRepoPattern(b, a) {
		return true
	}
	return false
}

func staticGlobPrefix(p string) string {
	idx := strings.IndexAny(p, "*?[")
	if idx < 0 {
		return p
	}
	prefix := p[:idx]
	slash := strings.LastIndex(prefix, "/")
	if slash < 0 {
		return ""
	}
	return prefix[:slash]
}

func hasGlobMeta(p string) bool {
	return strings.ContainsAny(p, "*?[")
}

func matchRepoPattern(pattern, target string) bool {
	pattern = normalizeRepoRelPattern(pattern)
	target = normalizeRepoRelPattern(target)
	if pattern == "" {
		return false
	}
	if !strings.Contains(pattern, "/") {
		base := target
		if idx := strings.LastIndex(target, "/"); idx >= 0 {
			base = target[idx+1:]
		}
		if ok, err := filepath.Match(pattern, base); err == nil && ok {
			return true
		}
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(target, "/"))
}

func matchSegments(pat, tgt []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			if len(pat) == 1 {
				return true
			}
			for i := 0; i <= len(tgt); i++ {
				if matchSegments(pat[1:], tgt[i:]) {
					return true
				}
			}
			return false
		}
		if len(tgt) == 0 {
			return false
		}
		ok, err := filepath.Match(pat[0], tgt[0])
		if err != nil || !ok {
			return false
		}
		pat = pat[1:]
		tgt = tgt[1:]
	}
	return len(tgt) == 0
}

func matchesAnyPattern(relPath string, patterns []string) bool {
	for _, p := range patterns {
		if matchRepoPattern(p, relPath) {
			return true
		}
	}
	return false
}

// ApplySparseCheckout configures git sparse-checkout in worktree to exclude
// excludePatterns while keeping all other tracked files.
func ApplySparseCheckout(ctx context.Context, worktree string, excludePatterns []string, gitEnv []string) error {
	args := []string{"sparse-checkout", "set", "--no-cone", "/*"}
	added := false
	for _, raw := range excludePatterns {
		p := normalizeRepoRelPattern(raw)
		if p == "" {
			continue
		}
		added = true
		if !strings.Contains(p, "/") && hasGlobMeta(p) {
			args = append(args, "!"+p)
			continue
		}
		args = append(args, "!/"+p)
		if !hasGlobMeta(p) {
			args = append(args, "!/"+p+"/")
		}
	}
	if !added {
		return nil
	}
	if _, err := runSlotGit(ctx, worktree, "", gitEnv, args...); err != nil {
		return fmt.Errorf("applying sparse-checkout in %s: %w", worktree, err)
	}
	return nil
}

// DisableSparseCheckout disables git sparse-checkout in worktree if enabled,
// restoring full checkout on subsequent checkouts.
func DisableSparseCheckout(ctx context.Context, worktree string, gitEnv []string) error {
	gitDirOut, err := runSlotGit(ctx, worktree, "", gitEnv, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return nil
	}
	gitDir := strings.TrimSpace(gitDirOut)
	if gitDir == "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(gitDir, "info", "sparse-checkout")); os.IsNotExist(err) {
		return nil
	}
	if _, err := runSlotGit(ctx, worktree, "", gitEnv, "sparse-checkout", "disable"); err != nil {
		return fmt.Errorf("disabling sparse-checkout in %s: %w", worktree, err)
	}
	return nil
}

type trackedBlob struct {
	mode string
	sha  string
	size int64
	path string
}

// DedupWorktree deduplicates unchanged large tracked files in worktree against
// a shared same-FS content-addressed blob cache using FICLONE reflinks (when
// supported) or read-only (chmod a-w) hardlinks.
func DedupWorktree(ctx context.Context, worktree string, opts DedupOptions) (DedupResult, error) {
	var res DedupResult
	mode := opts.Mode
	if mode == "" || mode == settings.WorktreeDedupOff {
		return res, nil
	}
	minBytes := opts.MinBytes
	if minBytes <= 0 {
		minBytes = settings.DefaultWorktreeDedupMinBytes
	}
	cacheDir := opts.CacheDir
	if cacheDir == "" {
		cacheDir = BlobCacheDir("", worktree)
	}

	blobs, err := listDedupCandidates(ctx, worktree, minBytes, opts.Patterns, opts.GitEnv)
	if err != nil {
		return res, err
	}
	if len(blobs) == 0 {
		return res, nil
	}

	dirty, err := dirtyWorktreePaths(ctx, worktree, opts.GitEnv)
	if err != nil {
		return res, err
	}

	for _, b := range blobs {
		if dirty[b.path] {
			res.Skipped++
			continue
		}
		dst := filepath.Join(worktree, filepath.FromSlash(b.path))
		dstInfo, err := os.Lstat(dst)
		if err != nil || dstInfo.Mode()&os.ModeSymlink != 0 || !dstInfo.Mode().IsRegular() || dstInfo.Size() != b.size {
			res.Skipped++
			continue
		}

		roMode := os.FileMode(0o444)
		rwMode := os.FileMode(0o644)
		if b.mode == "100755" {
			roMode = 0o555
			rwMode = 0o755
		}

		cachePath, err := ensureBlobInCache(cacheDir, b.sha, roMode, dst)
		if err != nil {
			return res, err
		}

		if (mode == settings.WorktreeDedupAuto || mode == settings.WorktreeDedupReflink) && !opts.ForceHardlink {
			cloned, cloneErr := tryReflinkReplace(cachePath, dst, rwMode)
			if cloneErr == nil && cloned {
				res.Reflinked++
				continue
			}
			if cloneErr != nil && !isReflinkUnsupported(cloneErr) {
				return res, cloneErr
			}
			if mode == settings.WorktreeDedupReflink {
				res.Skipped++
				continue
			}
		}

		linked, already, linkErr := hardlinkReplace(cachePath, dst, dstInfo)
		if linkErr != nil {
			if errors.Is(linkErr, syscall.EXDEV) {
				res.Skipped++
				continue
			}
			return res, linkErr
		}
		if already {
			res.AlreadyLinked++
		} else if linked {
			res.Hardlinked++
		}
	}

	if res.Hardlinked > 0 || res.Reflinked > 0 {
		_, _ = runSlotGit(ctx, worktree, "", opts.GitEnv, "update-index", "--refresh", "-q")
	}
	return res, nil
}

func listDedupCandidates(ctx context.Context, worktree string, minBytes int64, patterns []string, gitEnv []string) ([]trackedBlob, error) {
	out, err := runSlotGit(ctx, worktree, "", gitEnv, "ls-tree", "-r", "-l", "-z", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("listing tracked blobs in %s: %w", worktree, err)
	}
	var outBlobs []trackedBlob
	for _, rec := range bytes.Split([]byte(out), []byte{0}) {
		if len(rec) == 0 {
			continue
		}
		tab := bytes.IndexByte(rec, '\t')
		if tab < 0 {
			continue
		}
		meta := strings.Fields(string(rec[:tab]))
		if len(meta) < 4 {
			continue
		}
		mode, objType, sha, sizeStr := meta[0], meta[1], meta[2], meta[3]
		if objType != "blob" || (mode != "100644" && mode != "100755") {
			continue
		}
		size, err := strconv.ParseInt(sizeStr, 10, 64)
		if err != nil || size < minBytes {
			continue
		}
		relPath := string(rec[tab+1:])
		if len(patterns) > 0 && !matchesAnyPattern(relPath, patterns) {
			continue
		}
		outBlobs = append(outBlobs, trackedBlob{
			mode: mode,
			sha:  sha,
			size: size,
			path: relPath,
		})
	}
	return outBlobs, nil
}

func dirtyWorktreePaths(ctx context.Context, worktree string, gitEnv []string) (map[string]bool, error) {
	out, err := runSlotGit(ctx, worktree, "", gitEnv, "--no-optional-locks", "status", "--porcelain", "-z")
	if err != nil {
		return nil, fmt.Errorf("checking worktree status in %s: %w", worktree, err)
	}
	dirty := make(map[string]bool)
	parts := bytes.Split([]byte(out), []byte{0})
	for i := 0; i < len(parts); i++ {
		rec := parts[i]
		if len(rec) < 4 {
			continue
		}
		xy := rec[:2]
		path := string(rec[3:])
		dirty[path] = true
		if xy[0] == 'R' || xy[0] == 'C' || xy[1] == 'R' || xy[1] == 'C' {
			if i+1 < len(parts) && len(parts[i+1]) > 0 {
				dirty[string(parts[i+1])] = true
				i++
			}
		}
	}
	return dirty, nil
}

func ensureBlobInCache(cacheDir, sha string, roMode os.FileMode, srcPath string) (string, error) {
	if len(sha) < 2 {
		return "", fmt.Errorf("invalid blob sha %q", sha)
	}
	subDir := filepath.Join(cacheDir, sha[:2])
	cachePath := filepath.Join(subDir, fmt.Sprintf("%s-%04o", sha, roMode))
	if info, err := os.Stat(cachePath); err == nil && info.Mode().IsRegular() {
		if info.Mode().Perm() != roMode {
			_ = os.Chmod(cachePath, roMode)
		}
		return cachePath, nil
	}
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		return "", fmt.Errorf("creating blob cache directory %s: %w", subDir, err)
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer src.Close()

	tmp, err := os.CreateTemp(subDir, ".blob-*")
	if err != nil {
		return "", fmt.Errorf("creating temp blob in %s: %w", subDir, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Chmod(roMode); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	// Use os.Link so an already-populated cache inode is never replaced under
	// concurrent lanes.
	if err := os.Link(tmpName, cachePath); err != nil && !os.IsExist(err) {
		return "", fmt.Errorf("linking blob into cache %s: %w", cachePath, err)
	}
	_ = os.Remove(tmpName)
	cleanup = false
	return cachePath, nil
}

func tryReflinkReplace(cachePath, dst string, rwMode os.FileMode) (bool, error) {
	src, err := os.Open(cachePath)
	if err != nil {
		return false, err
	}
	defer src.Close()

	tmp, err := os.CreateTemp(filepath.Dir(dst), ".tillr-reflink-*")
	if err != nil {
		return false, err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := unix.IoctlFileClone(int(tmp.Fd()), int(src.Fd())); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Chmod(rwMode); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return false, err
	}
	cleanup = false
	return true, nil
}

func isReflinkUnsupported(err error) bool {
	return errors.Is(err, syscall.ENOTTY) ||
		errors.Is(err, syscall.EOPNOTSUPP) ||
		errors.Is(err, syscall.ENOTSUP) ||
		errors.Is(err, syscall.EXDEV) ||
		errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.ENOSYS)
}

func hardlinkReplace(cachePath, dst string, dstInfo os.FileInfo) (linked, already bool, err error) {
	cacheInfo, err := os.Stat(cachePath)
	if err != nil {
		return false, false, err
	}
	if sameInode(cacheInfo, dstInfo) && dstInfo.Mode().Perm()&0o222 == 0 {
		return false, true, nil
	}
	tmpProbe, err := os.CreateTemp(filepath.Dir(dst), ".tillr-link-*")
	if err != nil {
		return false, false, err
	}
	tmpName := tmpProbe.Name()
	_ = tmpProbe.Close()
	_ = os.Remove(tmpName)
	defer func() {
		_ = os.Remove(tmpName)
	}()

	if err := os.Link(cachePath, tmpName); err != nil {
		return false, false, err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return false, false, err
	}
	return true, false, nil
}

func sameInode(a, b os.FileInfo) bool {
	sa, okA := a.Sys().(*syscall.Stat_t)
	sb, okB := b.Sys().(*syscall.Stat_t)
	if !okA || !okB {
		return false
	}
	return sa.Dev == sb.Dev && sa.Ino == sb.Ino
}

// UnshareFile breaks a multi-hardlinked file at path into a private writable
// copy (copy-on-write) without modifying the shared cache inode. Returns true
// if the file was unshared, or false if it was already private.
func UnshareFile(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Nlink <= 1 {
		return false, nil
	}
	src, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer src.Close()

	tmp, err := os.CreateTemp(filepath.Dir(path), ".tillr-unshare-*")
	if err != nil {
		return false, err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return false, err
	}
	writableMode := info.Mode().Perm() | 0o200
	if err := tmp.Chmod(writableMode); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return false, err
	}
	cleanup = false
	return true, nil
}

// UnshareWorktree breaks any multi-hardlinked regular files in worktree into
// private writable copies before a checkout, reset, or write.
func UnshareWorktree(worktree string) (int, error) {
	unshared := 0
	err := filepath.WalkDir(worktree, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsNotExist(walkErr) {
				return nil
			}
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		did, err := UnshareFile(path)
		if err != nil {
			return err
		}
		if did {
			unshared++
		}
		return nil
	})
	return unshared, err
}
