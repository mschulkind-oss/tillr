package trunkgreen

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
)

// OverlapFileName is the monotonic path-overlap notice file written outside <lane>/worktree.
const OverlapFileName = "trunk-overlap.json"

// OverlapStatus is the JSON payload stored in <lane>/trunk-overlap.json.
type OverlapStatus struct {
	Seq              int      `json:"seq"`
	TargetSHA        string   `json:"target_sha"`
	OverlappingPaths []string `json:"overlapping_paths"`
	UpdatedAt        string   `json:"updated_at"`
}

// ReadOverlap reads <lane>/trunk-overlap.json. Returns (OverlapStatus{}, false, nil) when absent.
func ReadOverlap(laneDir string) (OverlapStatus, bool, error) {
	if laneDir == "" {
		return OverlapStatus{}, false, nil
	}
	raw, err := os.ReadFile(filepath.Join(laneDir, OverlapFileName))
	if err != nil {
		if os.IsNotExist(err) {
			return OverlapStatus{}, false, nil
		}
		return OverlapStatus{}, false, err
	}
	var st OverlapStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return OverlapStatus{}, false, err
	}
	return st, true, nil
}

// ResetOverlap removes <lane>/trunk-overlap.json on fresh item staging.
func ResetOverlap(laneDir string) error {
	if laneDir == "" {
		return nil
	}
	if err := os.Remove(filepath.Join(laneDir, OverlapFileName)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// PruneOrphanedOverlap removes <lane>/trunk-overlap.json when its target_sha is
// no longer an ancestor of trunkTip (for example, an orphaned pre-replay commit
// after trunk was rewritten).
func PruneOrphanedOverlap(ctx context.Context, root, laneDir, trunkTip string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	trunkTip = strings.TrimSpace(trunkTip)
	if root == "" || laneDir == "" || trunkTip == "" {
		return false, nil
	}
	st, ok, err := ReadOverlap(laneDir)
	if err != nil || !ok {
		return false, err
	}
	target := strings.TrimSpace(st.TargetSHA)
	if target == "" {
		return false, nil
	}
	if !gitObjectExists(ctx, root, trunkTip+"^{commit}") {
		return false, nil
	}
	if isAncestor(ctx, root, target, trunkTip) {
		return false, nil
	}
	if err := ResetOverlap(laneDir); err != nil {
		return false, err
	}
	return true, nil
}

// CanonicalizePaths cleans, deduplicates, and sorts repository-relative paths.
func CanonicalizePaths(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(paths))
	out := make([]string, 0, len(paths))
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		p = path.Clean(filepath.ToSlash(p))
		p = strings.TrimPrefix(p, "./")
		if p == "" || p == "." || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// IntersectPaths returns the canonicalized sorted intersection of a and b.
func IntersectPaths(a, b []string) []string {
	ca := CanonicalizePaths(a)
	cb := CanonicalizePaths(b)
	if len(ca) == 0 || len(cb) == 0 {
		return nil
	}
	set := make(map[string]bool, len(cb))
	for _, p := range cb {
		set[p] = true
	}
	var out []string
	for _, p := range ca {
		if set[p] {
			out = append(out, p)
		}
	}
	return out
}

// CommitChangedPaths computes canonicalized changed paths between baseSHA and headSHA.
func CommitChangedPaths(ctx context.Context, root, baseSHA, headSHA string) ([]string, error) {
	headSHA = strings.TrimSpace(headSHA)
	baseSHA = strings.TrimSpace(baseSHA)
	if root == "" || headSHA == "" {
		return nil, nil
	}
	var args []string
	if baseSHA != "" {
		args = []string{"--no-optional-locks", "-C", root, "diff-tree", "--no-commit-id", "--name-only", "-r", baseSHA, headSHA}
	} else {
		args = []string{"--no-optional-locks", "-C", root, "diff-tree", "--root", "--no-commit-id", "--name-only", "-r", headSHA}
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return CanonicalizePaths(strings.Split(string(out), "\n")), nil
}

// WorktreeTouchedPaths returns canonicalized modified, untracked, and (when baseSHA is set)
// committed-since-baseSHA paths in worktree.
func WorktreeTouchedPaths(ctx context.Context, worktree, baseSHA string) ([]string, error) {
	if worktree == "" {
		return nil, nil
	}
	cmd := exec.CommandContext(ctx, "git", "--no-optional-locks", "-C", worktree, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var paths []string
	tokens := bytes.Split(out, []byte{0})
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if len(tok) < 4 {
			continue
		}
		status := string(tok[:2])
		filePath := string(tok[3:])
		if filePath != "" {
			paths = append(paths, filePath)
		}
		if (status[0] == 'R' || status[0] == 'C' || status[1] == 'R' || status[1] == 'C') && i+1 < len(tokens) {
			i++
			if orig := string(tokens[i]); orig != "" {
				paths = append(paths, orig)
			}
		}
	}
	baseSHA = strings.TrimSpace(baseSHA)
	if baseSHA != "" {
		diffCmd := exec.CommandContext(ctx, "git", "--no-optional-locks", "-C", worktree, "diff", "--name-only", baseSHA, "HEAD")
		if diffOut, diffErr := diffCmd.Output(); diffErr == nil {
			paths = append(paths, strings.Split(string(diffOut), "\n")...)
		} else if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return CanonicalizePaths(paths), nil
}

// WriteOverlapMonotonic atomically writes next to <lane>/trunk-overlap.json only when
// target_sha advances monotonically along trunk ancestry (or adds new overlapping paths
// at the same target_sha).
func WriteOverlapMonotonic(ctx context.Context, root, laneDir string, next OverlapStatus) (OverlapStatus, bool, error) {
	next.OverlappingPaths = CanonicalizePaths(next.OverlappingPaths)
	if laneDir == "" || strings.TrimSpace(next.TargetSHA) == "" || len(next.OverlappingPaths) == 0 {
		return OverlapStatus{}, false, nil
	}
	next.TargetSHA = strings.TrimSpace(next.TargetSHA)
	existing, hasExisting, readErr := ReadOverlap(laneDir)
	if readErr != nil {
		hasExisting = false
	}
	if hasExisting && strings.TrimSpace(existing.TargetSHA) != "" {
		if next.TargetSHA != existing.TargetSHA {
			trunkRef := "refs/heads/" + lanepool.TrunkBranchFor(root)
			existingOrphaned := gitObjectExists(ctx, root, trunkRef+"^{commit}") &&
				!isAncestor(ctx, root, existing.TargetSHA, trunkRef) &&
				isAncestor(ctx, root, next.TargetSHA, trunkRef)
			if !existingOrphaned {
				ahead, err := lanepool.ContainsCommit(ctx, root, existing.TargetSHA, next.TargetSHA)
				if err != nil {
					return existing, false, err
				}
				if !ahead {
					return existing, false, nil
				}
			}
		} else {
			merged := CanonicalizePaths(append(append([]string(nil), existing.OverlappingPaths...), next.OverlappingPaths...))
			if slices.Equal(merged, CanonicalizePaths(existing.OverlappingPaths)) {
				return existing, false, nil
			}
			next.OverlappingPaths = merged
		}
		next.Seq = existing.Seq + 1
	} else {
		next.Seq = 1
	}
	if next.UpdatedAt == "" {
		next.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	body, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return OverlapStatus{}, false, err
	}
	body = append(body, '\n')
	if err := writeAtomic(laneDir, OverlapFileName, body); err != nil {
		return OverlapStatus{}, false, err
	}
	return next, true, nil
}
