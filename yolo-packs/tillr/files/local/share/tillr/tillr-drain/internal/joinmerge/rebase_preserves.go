package joinmerge

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
)

// RebasePreservesTree verifies purely on Git objects in repo (without mutating
// any worktree or index) that candidateHead's tree is equivalent to a clean
// three-way re-application of judgedBase..judgedHead onto targetBase, allowing
// differences only on boundary.PackMirrorModule paths whose entries in
// candidateHead match targetBase.
func RebasePreservesTree(ctx context.Context, repo, judgedBase, judgedHead, targetBase, candidateHead string) (bool, error) {
	judgedBase = strings.TrimSpace(judgedBase)
	judgedHead = strings.TrimSpace(judgedHead)
	targetBase = strings.TrimSpace(targetBase)
	candidateHead = strings.TrimSpace(candidateHead)
	if repo == "" || judgedBase == "" || judgedHead == "" || targetBase == "" || candidateHead == "" {
		return false, nil
	}

	b0, _, ok, err := resolveCommitAndTree(ctx, repo, judgedBase)
	if err != nil || !ok {
		return false, err
	}
	h0, _, ok, err := resolveCommitAndTree(ctx, repo, judgedHead)
	if err != nil || !ok {
		return false, err
	}
	bk, bkTree, ok, err := resolveCommitAndTree(ctx, repo, targetBase)
	if err != nil || !ok {
		return false, err
	}
	hk, hkTree, ok, err := resolveCommitAndTree(ctx, repo, candidateHead)
	if err != nil || !ok {
		return false, err
	}

	ok, err = isAncestorCommit(ctx, repo, b0, h0)
	if err != nil || !ok {
		return false, err
	}
	if b0 == bk && h0 == hk {
		return true, nil
	}
	ok, err = isAncestorCommit(ctx, repo, b0, bk)
	if err != nil || !ok {
		return false, err
	}
	ok, err = isAncestorCommit(ctx, repo, bk, hk)
	if err != nil || !ok {
		return false, err
	}

	out, code, err := runGitAllowConflict(ctx, repo, "merge-tree", "--write-tree", "--name-only", "-z", "--merge-base="+b0, bk, h0)
	if err != nil {
		return false, err
	}
	mergedTree, conflictPaths, hasConflict, err := parseMergeTreeZ(out, code)
	if err != nil {
		return false, err
	}

	matched, err := treesMatchModuloPackMirror(ctx, repo, mergedTree, hkTree, bkTree, conflictPaths, hasConflict)
	if err != nil {
		return false, err
	}
	if matched {
		return true, nil
	}

	return multiCommitRebasePreservesTree(ctx, repo, b0, h0, bkTree, hkTree)
}

// InferPreUpgradeJudgedBase resolves the pre-rebase base for a pre-upgrade
// JudgeReceipt that lacks JudgedBase via git merge-base <judgedHead> <targetBase>.
// It returns ("", false, nil) when judgedHead is missing or does not branch off
// an ancestor of targetBase.
func InferPreUpgradeJudgedBase(ctx context.Context, repo, judgedHead, targetBase string) (string, bool, error) {
	judgedHead = strings.TrimSpace(judgedHead)
	targetBase = strings.TrimSpace(targetBase)
	if repo == "" || judgedHead == "" || targetBase == "" {
		return "", false, nil
	}

	h0, _, ok, err := resolveCommitAndTree(ctx, repo, judgedHead)
	if err != nil || !ok {
		return "", false, err
	}
	bk, _, ok, err := resolveCommitAndTree(ctx, repo, targetBase)
	if err != nil || !ok {
		return "", false, err
	}

	out, code, err := runGitAllowConflict(ctx, repo, "merge-base", h0, bk)
	if err != nil {
		return "", false, err
	}
	if code != 0 {
		return "", false, nil
	}
	mergeBase := strings.TrimSpace(out)
	if mergeBase == "" || mergeBase == h0 {
		return "", false, nil
	}
	ok, err = isAncestorCommit(ctx, repo, mergeBase, bk)
	if err != nil || !ok {
		return "", false, err
	}
	return mergeBase, true, nil
}

func multiCommitRebasePreservesTree(ctx context.Context, repo, judgedBase, judgedHead, targetBaseTree, candidateTree string) (bool, error) {
	listed, err := gitOut(ctx, repo, "rev-list", "--reverse", "--first-parent", judgedBase+".."+judgedHead)
	if err != nil {
		return false, err
	}
	commits := strings.Fields(listed)
	if len(commits) < 2 {
		return false, nil
	}

	tipTree := targetBaseTree
	hadMirrorConflict := false
	var allConflictPaths []string

	for _, commit := range commits {
		parent, err := gitOut(ctx, repo, "rev-parse", "--verify", commit+"^1")
		if err != nil {
			return false, err
		}
		parent = strings.TrimSpace(parent)

		out, code, err := runGitAllowConflict(ctx, repo, "merge-tree", "--write-tree", "--name-only", "-z", "--merge-base="+parent, tipTree, commit)
		if err != nil {
			return false, err
		}
		mergedTree, conflictPaths, hasConflict, err := parseMergeTreeZ(out, code)
		if err != nil {
			return false, err
		}
		if hasConflict {
			if len(conflictPaths) == 0 {
				return false, nil
			}
			for _, p := range conflictPaths {
				if _, ok := boundary.PackMirrorModule(p); !ok {
					return false, nil
				}
			}
			hadMirrorConflict = true
			allConflictPaths = append(allConflictPaths, conflictPaths...)
			resolvedTree, err := restoreMirrorPathsInTree(ctx, repo, mergedTree, targetBaseTree)
			if err != nil {
				return false, err
			}
			tipTree = resolvedTree
		} else {
			tipTree = mergedTree
		}
	}

	return treesMatchModuloPackMirror(ctx, repo, tipTree, candidateTree, targetBaseTree, allConflictPaths, hadMirrorConflict)
}

func treesMatchModuloPackMirror(ctx context.Context, repo, mergedTree, candidateTree, targetBaseTree string, conflictPaths []string, hasConflict bool) (bool, error) {
	if !hasConflict && mergedTree == candidateTree {
		return true, nil
	}

	diffMerged, err := diffTreeNames(ctx, repo, mergedTree, candidateTree)
	if err != nil {
		return false, err
	}
	diffBase, err := diffTreeNames(ctx, repo, targetBaseTree, candidateTree)
	if err != nil {
		return false, err
	}
	diffFromBase := make(map[string]bool, len(diffBase))
	for _, p := range diffBase {
		diffFromBase[p] = true
	}

	for _, p := range diffMerged {
		if _, ok := boundary.PackMirrorModule(p); !ok {
			return false, nil
		}
		if diffFromBase[p] {
			return false, nil
		}
	}
	if hasConflict {
		if len(conflictPaths) == 0 {
			return false, nil
		}
		for _, p := range conflictPaths {
			if _, ok := boundary.PackMirrorModule(p); !ok {
				return false, nil
			}
			if diffFromBase[p] {
				return false, nil
			}
		}
	}
	return true, nil
}

func parseMergeTreeZ(out string, exitCode int) (string, []string, bool, error) {
	fields := strings.Split(out, "\x00")
	if len(fields) == 0 || strings.TrimSpace(fields[0]) == "" {
		return "", nil, false, fmt.Errorf("git merge-tree returned empty tree")
	}
	treeSHA := strings.TrimSpace(fields[0])
	if exitCode == 0 {
		return treeSHA, nil, false, nil
	}
	seen := map[string]bool{}
	var conflictPaths []string
	for _, f := range fields[1:] {
		if f == "" {
			break
		}
		if !seen[f] {
			seen[f] = true
			conflictPaths = append(conflictPaths, f)
		}
	}
	return treeSHA, conflictPaths, true, nil
}

func diffTreeNames(ctx context.Context, repo, treeA, treeB string) ([]string, error) {
	if treeA == treeB {
		return nil, nil
	}
	out, err := gitOut(ctx, repo, "diff-tree", "-r", "--no-renames", "--name-only", "-z", treeA, treeB)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

func resolveCommitAndTree(ctx context.Context, repo, rev string) (string, string, bool, error) {
	commitOut, code, err := runGitAllowConflict(ctx, repo, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil {
		return "", "", false, err
	}
	if code != 0 {
		return "", "", false, nil
	}
	treeOut, code, err := runGitAllowConflict(ctx, repo, "rev-parse", "--verify", "--quiet", rev+"^{tree}")
	if err != nil {
		return "", "", false, err
	}
	if code != 0 {
		return "", "", false, nil
	}
	return strings.TrimSpace(commitOut), strings.TrimSpace(treeOut), true, nil
}

func isAncestorCommit(ctx context.Context, repo, ancestorSHA, descendantSHA string) (bool, error) {
	if ancestorSHA == descendantSHA {
		return true, nil
	}
	if _, err, handled := boundary.RevParseFast(repo, "merge-base", "--is-ancestor", ancestorSHA, descendantSHA); handled {
		return err == nil, nil
	}
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "merge-base", "--is-ancestor", ancestorSHA, descendantSHA)
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && (exitErr.ExitCode() == 1 || exitErr.ExitCode() == 128) {
		return false, nil
	}
	return false, fmt.Errorf("git merge-base --is-ancestor %s %s: %w", ancestorSHA, descendantSHA, err)
}
