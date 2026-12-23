package earlycut

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/tillr/subprocenv"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr/definition"
)

// Outcome names how a cut step ended.
type Outcome string

const (
	OutcomeCut            Outcome = "cut"
	OutcomeEmpty          Outcome = "empty"
	OutcomeConflict       Outcome = "conflict"
	OutcomeNoDocuments    Outcome = "no-documents"
	OutcomeRefusedByCheck Outcome = "refused-by-check"
	OutcomeSelected       Outcome = "selected"
	OutcomeMerged         Outcome = "merged"
	OutcomeRestored       Outcome = "restored"
)

// Selection is the result of SelectPaths.
type Selection struct {
	Outcome Outcome
	Paths   []string
	// Refused lists explicitly named paths outside the document paths.
	Refused []string
}

// SelectPaths collects the changed paths in triggerBase..branchHead that match
// the definition's document paths, plus explicit paths named on the ending.
func SelectPaths(ctx context.Context, repo string, def definition.Definition, triggerBase, branchHead string, explicit []string) (Selection, error) {
	var refused []string
	set := map[string]bool{}
	for _, p := range explicit {
		clean := path.Clean(p)
		if p == "" || clean != p || !def.MatchesDocumentPath(p) {
			refused = append(refused, p)
			continue
		}
		set[p] = true
	}
	if len(refused) > 0 {
		sort.Strings(refused)
		return Selection{Outcome: OutcomeRefusedByCheck, Refused: refused}, nil
	}
	out, err := git(ctx, repo, nil, "diff-tree", "-r", "--name-only", "--no-renames", "-z", triggerBase, branchHead)
	if err != nil {
		return Selection{}, err
	}
	for _, p := range strings.Split(out, "\x00") {
		if p != "" && def.MatchesDocumentPath(p) {
			set[p] = true
		}
	}
	if len(set) == 0 {
		return Selection{Outcome: OutcomeNoDocuments}, nil
	}
	return Selection{Outcome: OutcomeSelected, Paths: sortedKeys(set)}, nil
}

// CutResult is the result of BuildCut.
type CutResult struct {
	Outcome       Outcome
	Commit        string
	ConflictPaths []string
}

// BuildCut three-way merges each path across (lastTakeIn, branchHead,
// trunkTip) in a private index and commits the result with trunkTip as its
// only parent. It never touches a worktree or the repository's own index.
func BuildCut(ctx context.Context, repo string, def definition.Definition, lastTakeIn, branchHead, trunkTip string, paths []string, message string) (CutResult, error) {
	dir, err := os.MkdirTemp("", "tillr-earlycut-*")
	if err != nil {
		return CutResult{}, err
	}
	defer os.RemoveAll(dir)
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(dir, "index")}
	if _, err := git(ctx, repo, env, "read-tree", trunkTip); err != nil {
		return CutResult{}, err
	}
	sel := append([]string(nil), paths...)
	sort.Strings(sel)
	var conflicts []string
	for i, p := range sel {
		base, err := blobAt(ctx, repo, lastTakeIn, p)
		if err != nil {
			return CutResult{}, err
		}
		head, err := blobAt(ctx, repo, branchHead, p)
		if err != nil {
			return CutResult{}, err
		}
		tip, err := blobAt(ctx, repo, trunkTip, p)
		if err != nil {
			return CutResult{}, err
		}
		result, conflict, err := merge3(ctx, repo, filepath.Join(dir, fmt.Sprintf("m%d", i)), base, head, tip)
		if err != nil {
			return CutResult{}, err
		}
		if conflict {
			conflicts = append(conflicts, p)
			continue
		}
		if result == tip {
			continue
		}
		if result == "" {
			_, err = git(ctx, repo, env, "update-index", "--force-remove", "--", p)
		} else {
			_, err = git(ctx, repo, env, "update-index", "--add", "--cacheinfo", "100644,"+result+","+p)
		}
		if err != nil {
			return CutResult{}, err
		}
	}
	if len(conflicts) > 0 {
		sort.Strings(conflicts)
		return CutResult{Outcome: OutcomeConflict, ConflictPaths: conflicts}, nil
	}
	tree, err := git(ctx, repo, env, "write-tree")
	if err != nil {
		return CutResult{}, err
	}
	tree = strings.TrimSpace(tree)
	tipTree, err := git(ctx, repo, nil, "rev-parse", trunkTip+"^{tree}")
	if err != nil {
		return CutResult{}, err
	}
	if tree == strings.TrimSpace(tipTree) {
		return CutResult{Outcome: OutcomeEmpty}, nil
	}
	commit, err := git(ctx, repo, nil, "commit-tree", tree, "-p", trunkTip, "-m", message)
	if err != nil {
		return CutResult{}, err
	}
	commit = strings.TrimSpace(commit)
	if err := VerifyCutCandidate(ctx, repo, def, commit, trunkTip, sel); err != nil {
		return CutResult{}, err
	}
	return CutResult{Outcome: OutcomeCut, Commit: commit}, nil
}

// VerifyCutCandidate checks that candidate's sole parent is trunkTip and that
// every path it changes is a selected path matching the document paths.
func VerifyCutCandidate(ctx context.Context, repo string, def definition.Definition, candidate, trunkTip string, paths []string) error {
	parents, err := git(ctx, repo, nil, "rev-list", "--parents", "-n1", candidate)
	if err != nil {
		return err
	}
	fields := strings.Fields(parents)
	if len(fields) != 2 {
		return fmt.Errorf("cut candidate %s must have exactly one parent, has %d", candidate, len(fields)-1)
	}
	want, err := git(ctx, repo, nil, "rev-parse", trunkTip+"^{commit}")
	if err != nil {
		return err
	}
	if fields[1] != strings.TrimSpace(want) {
		return fmt.Errorf("cut candidate %s parent %s is not trunk tip %s", candidate, fields[1], strings.TrimSpace(want))
	}
	selected := map[string]bool{}
	for _, p := range paths {
		selected[p] = true
	}
	out, err := git(ctx, repo, nil, "diff-tree", "-r", "--name-only", "--no-renames", "-z", trunkTip, candidate)
	if err != nil {
		return err
	}
	for _, p := range strings.Split(out, "\x00") {
		if p == "" {
			continue
		}
		if !selected[p] {
			return fmt.Errorf("cut candidate changes %s, which was not selected", p)
		}
		if !def.MatchesDocumentPath(p) {
			return fmt.Errorf("cut candidate changes %s, which is not a document path", p)
		}
	}
	return nil
}

// MergeResult is the result of TakeInMerge.
type MergeResult struct {
	Outcome Outcome
	// ConflictPaths are the sorted conflicted paths that are not generated
	// pack-mirror copies.
	ConflictPaths []string
	// MirrorPaths are conflicted pack-mirror paths, which are derived.
	MirrorPaths []string
}

// TakeInMerge merges trunkTip into the item worktree with git merge (never
// rebase). On conflict it aborts the merge, leaving every commit as it was.
// On success every recordedHeads entry that was an ancestor of HEAD before the
// merge must remain an ancestor of HEAD. A recorded head that was already off
// the item's history cannot be brought onto it by a merge, so it is not checked.
func TakeInMerge(ctx context.Context, worktree, trunkTip string, recordedHeads []string) (MergeResult, error) {
	var onHistory []string
	for _, h := range recordedHeads {
		if _, err := git(ctx, worktree, nil, "merge-base", "--is-ancestor", h, "HEAD"); err == nil {
			onHistory = append(onHistory, h)
		}
	}
	_, mergeErr := git(ctx, worktree, nil, "merge", "--no-edit", trunkTip)
	if mergeErr != nil {
		out, err := git(ctx, worktree, nil, "diff", "--name-only", "--diff-filter=U", "-z")
		if err != nil {
			return MergeResult{}, err
		}
		var res MergeResult
		for _, p := range strings.Split(out, "\x00") {
			if p == "" {
				continue
			}
			if _, mirror := boundary.PackMirrorModule(p); mirror {
				res.MirrorPaths = append(res.MirrorPaths, p)
			} else {
				res.ConflictPaths = append(res.ConflictPaths, p)
			}
		}
		if _, err := git(ctx, worktree, nil, "merge", "--abort"); err != nil {
			return MergeResult{}, err
		}
		if len(res.ConflictPaths) == 0 && len(res.MirrorPaths) == 0 {
			return MergeResult{}, mergeErr
		}
		sort.Strings(res.ConflictPaths)
		sort.Strings(res.MirrorPaths)
		res.Outcome = OutcomeConflict
		return res, nil
	}
	for _, h := range onHistory {
		if _, err := git(ctx, worktree, nil, "merge-base", "--is-ancestor", h, "HEAD"); err != nil {
			return MergeResult{}, fmt.Errorf("recorded head %s is not an ancestor after take-in: %w", h, err)
		}
	}
	return MergeResult{Outcome: OutcomeMerged}, nil
}

// RestoreRevertedDocuments restores paths in the worktree (and its index) to
// their content at preRevertHead; a path absent there is removed. The caller
// commits the result.
func RestoreRevertedDocuments(ctx context.Context, worktree, preRevertHead string, paths []string) error {
	for _, p := range paths {
		blob, err := blobAt(ctx, worktree, preRevertHead, p)
		if err != nil {
			return err
		}
		if blob == "" {
			_, err = git(ctx, worktree, nil, "rm", "-q", "-f", "--ignore-unmatch", "--", p)
		} else {
			_, err = git(ctx, worktree, nil, "checkout", preRevertHead, "--", p)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// merge3 returns the merged blob id ("" for deleted) and whether it conflicts.
func merge3(ctx context.Context, repo, prefix, base, head, tip string) (string, bool, error) {
	switch {
	case head == base || head == tip:
		return tip, false, nil
	case tip == base:
		return head, false, nil
	case head == "" || tip == "":
		return "", true, nil // one side deleted, the other changed
	}
	files := make([]string, 3)
	for i, id := range []string{tip, base, head} {
		files[i] = prefix + [3]string{".ours", ".base", ".theirs"}[i]
		content := ""
		if id != "" {
			c, err := git(ctx, repo, nil, "cat-file", "blob", id)
			if err != nil {
				return "", false, err
			}
			content = c
		}
		if err := os.WriteFile(files[i], []byte(content), 0o600); err != nil {
			return "", false, err
		}
	}
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "merge-file", "-p", files[0], files[1], files[2])
	subprocenv.Git(nil, "").Apply(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() > 0 && exitErr.ExitCode() < 128 {
		return "", true, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("git merge-file: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	id, err := gitStdin(ctx, repo, stdout.Bytes(), "hash-object", "-w", "--stdin")
	if err != nil {
		return "", false, err
	}
	return strings.TrimSpace(id), false, nil
}

// blobAt returns the blob id of p at rev, or "" when absent.
func blobAt(ctx context.Context, repo, rev, p string) (string, error) {
	out, err := git(ctx, repo, nil, "ls-tree", "-z", rev, "--", p)
	if err != nil {
		return "", err
	}
	if out == "" {
		return "", nil
	}
	meta, _, _ := strings.Cut(out, "\t")
	f := strings.Fields(meta)
	if len(f) != 3 || f[1] != "blob" {
		return "", fmt.Errorf("%s at %s is not a file", p, rev)
	}
	return f[2], nil
}

func git(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	return run(ctx, dir, env, nil, args...)
}

func gitStdin(ctx context.Context, dir string, stdin []byte, args ...string) (string, error) {
	return run(ctx, dir, nil, stdin, args...)
}

func run(ctx context.Context, dir string, env []string, stdin []byte, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	subprocenv.Git(nil, "").WithMergeRaw(env...).Apply(cmd)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
