package lanepool

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// SelectiveClean runs `git clean -ffdx` in worktree while excluding every path
// in preservePaths via `-e <path>` so heavy dependency trees survive across runs.
func SelectiveClean(ctx context.Context, worktree string, preservePaths []string, gitEnv []string) error {
	return selectiveCleanSlot(ctx, worktree, "", preservePaths, gitEnv)
}

func selectiveCleanSlot(ctx context.Context, worktree, repoRoot string, preservePaths []string, gitEnv []string) error {
	if _, err := verifyLinkedWorktree(ctx, worktree, repoRoot, gitEnv); err != nil {
		return fmt.Errorf("refusing git clean in %s: %w", worktree, err)
	}
	args := []string{"clean", "-ffdx"}
	for _, raw := range preservePaths {
		clean := normalizePreservePath(raw)
		if clean == "" {
			continue
		}
		args = append(args, "-e", clean)
	}
	if _, err := runSlotGit(ctx, worktree, repoRoot, gitEnv, args...); err != nil {
		return fmt.Errorf("git -C %s %s: %w", worktree, strings.Join(args, " "), err)
	}
	return nil
}

type slotSyncState struct {
	LockfileHash  string   `json:"lockfile_hash,omitempty"`
	SyncedAt      string   `json:"synced_at,omitempty"`
	PreservePaths []string `json:"preserve_paths,omitempty"`
}

// SyncDeps runs lockfile-hash-gated dependency sync in worktree.
//
// When lockfiles are configured and their combined SHA-256 matches the last
// synced hash in stateFile (and all preservePaths exist on disk), depsSyncCmd is
// skipped (ran=false). Otherwise depsSyncCmd is executed. If the first attempt
// fails (corrupted preserved dependency tree), SyncDeps automatically wipes all
// preservePaths inside worktree and retries depsSyncCmd once (retried=true).
// If the retry also fails, the error is returned for normal escalation.
func SyncDeps(ctx context.Context, worktree, stateFile string, preservePaths, lockfiles, depsSyncCmd []string, env []string) (ran bool, retried bool, err error) {
	if len(depsSyncCmd) == 0 {
		return false, false, nil
	}
	currentHash, err := HashLockfiles(worktree, lockfiles)
	if err != nil {
		return false, false, fmt.Errorf("hashing lockfiles: %w", err)
	}
	if currentHash != "" && stateFile != "" && allPreservePathsExist(worktree, preservePaths) {
		if prev, err := readSlotSyncState(stateFile); err == nil && prev.LockfileHash == currentHash {
			return false, false, nil
		}
	}

	ran = true
	firstErr := runDepsSyncCmd(ctx, worktree, depsSyncCmd, env)
	if firstErr == nil {
		if stateFile != "" && currentHash != "" {
			_ = writeSlotSyncState(stateFile, slotSyncState{
				LockfileHash:  currentHash,
				SyncedAt:      time.Now().UTC().Format(time.RFC3339),
				PreservePaths: append([]string(nil), preservePaths...),
			})
		}
		return ran, false, nil
	}

	// Self-healing on corruption: wipe this slot's preserve_paths, clear saved
	// lockfile state, and retry deps_sync_cmd once.
	retried = true
	if stateFile != "" {
		_ = os.Remove(stateFile)
	}
	for _, raw := range preservePaths {
		clean := normalizePreservePath(raw)
		if clean == "" {
			continue
		}
		_ = os.RemoveAll(filepath.Join(worktree, filepath.FromSlash(clean)))
	}
	retryErr := runDepsSyncCmd(ctx, worktree, depsSyncCmd, env)
	if retryErr != nil {
		return ran, retried, fmt.Errorf("deps sync failed (%v); auto-wipe retry also failed: %w", firstErr, retryErr)
	}
	if stateFile != "" && currentHash != "" {
		_ = writeSlotSyncState(stateFile, slotSyncState{
			LockfileHash:  currentHash,
			SyncedAt:      time.Now().UTC().Format(time.RFC3339),
			PreservePaths: append([]string(nil), preservePaths...),
		})
	}
	return ran, retried, nil
}

// HashLockfiles computes a deterministic SHA-256 hex digest over the configured
// lockfiles in worktree. Returns "" when lockfiles is empty.
func HashLockfiles(worktree string, lockfiles []string) (string, error) {
	if len(lockfiles) == 0 {
		return "", nil
	}
	sorted := make([]string, 0, len(lockfiles))
	for _, raw := range lockfiles {
		clean := normalizePreservePath(raw)
		if clean != "" {
			sorted = append(sorted, clean)
		}
	}
	if len(sorted) == 0 {
		return "", nil
	}
	sort.Strings(sorted)
	h := sha256.New()
	for _, rel := range sorted {
		_, _ = io.WriteString(h, rel)
		_, _ = h.Write([]byte{0})
		p := filepath.Join(worktree, filepath.FromSlash(rel))
		data, err := os.ReadFile(p)
		if os.IsNotExist(err) {
			_, _ = io.WriteString(h, "<missing>\x00")
			continue
		}
		if err != nil {
			return "", fmt.Errorf("reading lockfile %s: %w", rel, err)
		}
		_, _ = fmt.Fprintf(h, "%d\x00", len(data))
		_, _ = h.Write(data)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func allPreservePathsExist(worktree string, preservePaths []string) bool {
	for _, raw := range preservePaths {
		clean := normalizePreservePath(raw)
		if clean == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(worktree, filepath.FromSlash(clean))); err != nil {
			return false
		}
	}
	return true
}

func runDepsSyncCmd(ctx context.Context, worktree string, argv []string, env []string) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = worktree
	subprocenv.Tool(env).Apply(cmd)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := procgroup.Signal(cmd.Process.Pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		if err != nil {
			return cmd.Process.Signal(syscall.SIGTERM)
		}
		return nil
	}
	cmd.WaitDelay = 10 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("command %q failed: %w: %s", strings.Join(argv, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func readSlotSyncState(path string) (slotSyncState, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return slotSyncState{}, err
	}
	var st slotSyncState
	if err := json.Unmarshal(raw, &st); err != nil {
		return slotSyncState{}, err
	}
	return st, nil
}

func writeSlotSyncState(path string, st slotSyncState) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".slot-state-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}

func normalizePreservePath(raw string) string {
	trimmed := strings.TrimSuffix(strings.TrimSpace(raw), "/")
	if trimmed == "" || trimmed == "." {
		return ""
	}
	clean := filepath.ToSlash(filepath.Clean(trimmed))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") || clean == ".git" || strings.HasPrefix(clean, ".git/") {
		return ""
	}
	return clean
}

func canonicalSlotPath(path string) string {
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	path = filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	var tail []string
	cur := path
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return path
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Join(parts...)
		}
	}
}

// slotGitSpec returns the Git profile for commands targeting slotPath, with
// GIT_CEILING_DIRECTORIES set so git can never ascend past slotPath into a parent
// repository (such as RepoRoot/.git when slots live under <repo>/.tillr/items/.pool-lanes).
func slotGitSpec(slotPath, repoRoot string, extraEnv []string) subprocenv.SubprocessEnvSpec {
	var ceilings []string
	seen := map[string]bool{}
	addCeiling := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		clean := filepath.Clean(dir)
		if !filepath.IsAbs(clean) {
			if abs, err := filepath.Abs(clean); err == nil {
				clean = filepath.Clean(abs)
			}
		}
		if clean == "" || seen[clean] {
			return
		}
		seen[clean] = true
		ceilings = append(ceilings, clean)
	}
	if slotPath != "" {
		if abs, err := filepath.Abs(slotPath); err == nil {
			addCeiling(filepath.Dir(filepath.Clean(abs)))
		}
		if canon := canonicalSlotPath(slotPath); canon != "" {
			addCeiling(filepath.Dir(canon))
		}
	}
	if repoRoot != "" {
		if abs, err := filepath.Abs(repoRoot); err == nil {
			clean := filepath.Clean(abs)
			addCeiling(clean)
			addCeiling(filepath.Dir(clean))
		}
		if canon := canonicalSlotPath(repoRoot); canon != "" {
			addCeiling(canon)
			addCeiling(filepath.Dir(canon))
		}
	}

	spec := subprocenv.Git(nil, "").WithMergeRaw(extraEnv...)
	for _, kv := range spec.Build() {
		if val, ok := strings.CutPrefix(kv, "GIT_CEILING_DIRECTORIES="); ok {
			for _, existing := range filepath.SplitList(val) {
				addCeiling(existing)
			}
		}
	}
	return spec.WithGitCeiling(strings.Join(ceilings, string(os.PathListSeparator)))
}

// verifyLinkedWorktree fails closed unless slotPath is a real linked git worktree:
//   - <slotPath>/.git must exist as a regular file (never missing, never a .git dir),
//   - `git -C <slotPath> rev-parse --path-format=absolute --show-toplevel --git-dir --git-common-dir`
//     (run with GIT_CEILING_DIRECTORIES set) must resolve --show-toplevel to slotPath itself,
//   - --git-dir must be distinct from --git-common-dir (and distinct from <repoRoot>/.git).
func verifyLinkedWorktree(ctx context.Context, slotPath, repoRoot string, gitEnv []string) (string, error) {
	if strings.TrimSpace(slotPath) == "" {
		return "", fmt.Errorf("empty warm lane slot path")
	}
	absSlot, err := filepath.Abs(slotPath)
	if err != nil {
		return "", fmt.Errorf("resolving warm lane slot path %s: %w", slotPath, err)
	}
	resolvedSlot, err := filepath.EvalSymlinks(absSlot)
	if err != nil {
		return "", fmt.Errorf("warm lane slot %s does not resolve: %w", slotPath, err)
	}
	resolvedSlot = filepath.Clean(resolvedSlot)

	canonRepo := ""
	if strings.TrimSpace(repoRoot) != "" {
		canonRepo = canonicalSlotPath(repoRoot)
		if resolvedSlot == canonRepo {
			return "", fmt.Errorf("refusing to treat primary repository %s as a warm lane slot", resolvedSlot)
		}
	}

	gitFile := filepath.Join(resolvedSlot, ".git")
	info, err := os.Lstat(gitFile)
	if err != nil {
		return "", fmt.Errorf("warm lane slot %s is missing linked worktree .git file: %w", resolvedSlot, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("warm lane slot %s .git is not a regular file (mode=%s)", resolvedSlot, info.Mode())
	}

	out, err := runSlotGit(ctx, resolvedSlot, repoRoot, gitEnv, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir", "--git-common-dir")
	if err != nil {
		return "", fmt.Errorf("verifying linked worktree %s: %w", resolvedSlot, err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		return "", fmt.Errorf("verifying linked worktree %s: unexpected rev-parse output %q", resolvedSlot, out)
	}
	resolvedTop, err := filepath.EvalSymlinks(strings.TrimSpace(lines[0]))
	if err != nil {
		return "", fmt.Errorf("verifying linked worktree %s toplevel %q: %w", resolvedSlot, lines[0], err)
	}
	resolvedTop = filepath.Clean(resolvedTop)
	if resolvedTop != resolvedSlot {
		return "", fmt.Errorf("warm lane slot %s resolved to foreign git toplevel %s", resolvedSlot, resolvedTop)
	}
	if canonRepo != "" && resolvedTop == canonRepo {
		return "", fmt.Errorf("warm lane slot %s resolved to primary repository %s", resolvedSlot, canonRepo)
	}

	canonGitDir := canonicalSlotPath(strings.TrimSpace(lines[1]))
	canonCommonDir := canonicalSlotPath(strings.TrimSpace(lines[2]))
	if canonGitDir == "" || canonCommonDir == "" {
		return "", fmt.Errorf("verifying linked worktree %s: empty git-dir or git-common-dir", resolvedSlot)
	}
	if canonGitDir == canonCommonDir {
		return "", fmt.Errorf("warm lane slot %s git-dir %s equals git-common-dir %s (not a linked worktree)", resolvedSlot, canonGitDir, canonCommonDir)
	}
	if canonRepo != "" && canonGitDir == canonicalSlotPath(filepath.Join(canonRepo, ".git")) {
		return "", fmt.Errorf("warm lane slot %s git-dir %s points to primary repository .git", resolvedSlot, canonGitDir)
	}
	return canonGitDir, nil
}

func runSlotGit(ctx context.Context, slotPath, repoRoot string, gitEnv []string, args ...string) (string, error) {
	return runGitCommandWithSpec(ctx, slotPath, slotGitSpec(slotPath, repoRoot, gitEnv), args...)
}

func runGitCommand(ctx context.Context, dir string, extraEnv []string, args ...string) (string, error) {
	return runGitCommandWithSpec(ctx, dir, subprocenv.Git(nil, "").WithMergeRaw(extraEnv...), args...)
}

// runGitCommandWithSpec runs git under spec, which must already be a Git
// profile. Its overrides are applied as built, so intentional entries survive.
func runGitCommandWithSpec(ctx context.Context, dir string, spec subprocenv.SubprocessEnvSpec, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	spec.Apply(cmd)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := procgroup.Signal(cmd.Process.Pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		if err != nil {
			return cmd.Process.Signal(syscall.SIGTERM)
		}
		return nil
	}
	cmd.WaitDelay = 10 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}
