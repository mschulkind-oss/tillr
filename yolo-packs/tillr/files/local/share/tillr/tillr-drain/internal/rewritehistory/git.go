package rewritehistory

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/preserved"
)

// Repo is a Git repository, named by any directory inside it.
type Repo struct{ Dir string }

// Ref is one Git ref and its target object ID.
type Ref struct {
	Name string
	OID  string
}

// Worktree is one registered Git worktree from `git worktree list --porcelain`.
type Worktree struct {
	Path   string
	HEAD   string
	Branch string
}

type gitResult struct {
	out  string
	code int
}

func (r Repo) git(ctx context.Context, env []string, stdin string, args ...string) (gitResult, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", r.Dir}, args...)...)
	cmd.Env = append(cmd.Environ(), env...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		return gitResult{out: out.String(), code: ee.ExitCode()}, fmt.Errorf("git %s: exit %d: %s", strings.Join(args, " "), ee.ExitCode(), strings.TrimSpace(errb.String()))
	}
	if err != nil {
		return gitResult{}, err
	}
	return gitResult{out: out.String()}, nil
}

func (r Repo) must(ctx context.Context, args ...string) (string, error) {
	res, err := r.git(ctx, nil, "", args...)
	return strings.TrimSpace(res.out), err
}

// FirstParent returns the first parent of commit, or "" for a root. The commit must exist.
func (r Repo) FirstParent(ctx context.Context, commit string) (string, error) {
	out, err := r.must(ctx, "rev-list", "--parents", "-n1", commit)
	if err != nil {
		return "", err
	}
	f := strings.Fields(out)
	if len(f) < 2 {
		return "", nil
	}
	return f[1], nil
}

// Exists reports whether the commit object is present.
func (r Repo) Exists(ctx context.Context, commit string) bool {
	_, err := r.git(ctx, nil, "", "cat-file", "-e", commit+"^{commit}")
	return err == nil
}

// IsAncestor reports whether ancestor is reachable from descendant; an absent object is not.
func (r Repo) IsAncestor(ctx context.Context, ancestor, descendant string) bool {
	if !r.Exists(ctx, ancestor) {
		return false
	}
	_, err := r.git(ctx, nil, "", "merge-base", "--is-ancestor", ancestor, descendant)
	return err == nil
}

// RevParse resolves ref to an object ID, returning "" when the ref does not exist.
func (r Repo) RevParse(ctx context.Context, ref string) (string, error) {
	res, err := r.git(ctx, nil, "", "rev-parse", "--verify", "--quiet", ref)
	if err != nil {
		if res.code == 1 {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(res.out), nil
}

// TreeOf returns <commit>^{tree}.
func (r Repo) TreeOf(ctx context.Context, commit string) (string, error) {
	return r.must(ctx, "rev-parse", commit+"^{tree}")
}

// CommonDir returns the absolute path to the repository's git-common-dir.
func (r Repo) CommonDir(ctx context.Context) (string, error) {
	return r.must(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
}

// ListRefs returns all refs matching prefixes.
func (r Repo) ListRefs(ctx context.Context, prefixes ...string) ([]Ref, error) {
	args := append([]string{"for-each-ref", "--format=%(refname) %(objectname)"}, prefixes...)
	out, err := r.must(ctx, args...)
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	var refs []Ref
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		refs = append(refs, Ref{Name: f[0], OID: f[1]})
	}
	return refs, nil
}

// UpdateRef updates ref to oid.
func (r Repo) UpdateRef(ctx context.Context, ref, oid string) error {
	_, err := r.git(ctx, nil, "", "update-ref", ref, oid)
	return err
}

// DeleteRef deletes ref.
func (r Repo) DeleteRef(ctx context.Context, ref string) error {
	_, err := r.git(ctx, nil, "", "update-ref", "-d", ref)
	return err
}

// Worktrees lists registered Git worktrees.
func (r Repo) Worktrees(ctx context.Context) ([]Worktree, error) {
	out, err := r.must(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var list []Worktree
	var cur *Worktree
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			if cur != nil {
				list = append(list, *cur)
				cur = nil
			}
			continue
		}
		if strings.HasPrefix(line, "worktree ") {
			if cur != nil {
				list = append(list, *cur)
			}
			cur = &Worktree{Path: strings.TrimPrefix(line, "worktree ")}
			continue
		}
		if cur == nil {
			continue
		}
		switch {
		case strings.HasPrefix(line, "HEAD "):
			cur.HEAD = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			cur.Branch = strings.TrimPrefix(line, "branch ")
		}
	}
	if cur != nil {
		list = append(list, *cur)
	}
	return list, nil
}

// ResetWorktree resets dir cleanly to target on branch (creating or resetting branch).
func (r Repo) ResetWorktree(ctx context.Context, dir, branch, target string) error {
	wt := Repo{Dir: dir}
	if branch != "" {
		if _, err := wt.git(ctx, nil, "", "checkout", "--force", "-B", strings.TrimPrefix(branch, "refs/heads/"), target); err != nil {
			return err
		}
	} else {
		if _, err := wt.git(ctx, nil, "", "checkout", "--force", "--detach", target); err != nil {
			return err
		}
	}
	if _, err := wt.git(ctx, nil, "", "reset", "--hard", target); err != nil {
		return err
	}
	if _, err := wt.git(ctx, nil, "", "clean", "-fd"); err != nil {
		return err
	}
	return nil
}

// HasDirtyWorktree reports whether dir has uncommitted tracked or untracked changes.
func (r Repo) HasDirtyWorktree(ctx context.Context, dir string) (bool, error) {
	wt := Repo{Dir: dir}
	out, err := wt.must(ctx, "status", "--porcelain")
	if err != nil {
		return false, err
	}
	return out != "", nil
}

// SnapshotWorktreeOnto captures any committed delta above baseOld and any uncommitted tracked
// or untracked changes in dir, replays them onto baseNew using a temporary index, and
// returns a commit parented on baseNew without mutating dir or any ref.
func (r Repo) SnapshotWorktreeOnto(ctx context.Context, dir, baseOld, baseNew, runID, itemID string) (string, preserved.UntrackedInventory, error) {
	wt := Repo{Dir: dir}
	var inv preserved.UntrackedInventory
	head, err := wt.must(ctx, "rev-parse", "HEAD")
	if err != nil {
		return "", inv, err
	}
	untrackedOut, err := wt.git(ctx, nil, "", "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return "", inv, err
	}
	var untracked []string
	for _, p := range strings.Split(untrackedOut.out, "\x00") {
		if p != "" {
			untracked = append(untracked, p)
		}
	}
	inv = preserved.InventoryUntracked(dir, untracked)

	tmpIdx, err := os.CreateTemp("", "tillr-rw-idx-*")
	if err != nil {
		return "", inv, err
	}
	tmpIdxPath := tmpIdx.Name()
	tmpIdx.Close()
	_ = os.Remove(tmpIdxPath)
	defer os.Remove(tmpIdxPath)

	idxEnv := []string{"GIT_INDEX_FILE=" + tmpIdxPath}
	if _, err := wt.git(ctx, idxEnv, "", "read-tree", head); err != nil {
		return "", inv, err
	}
	if _, err := wt.git(ctx, idxEnv, "", "add", "-u"); err != nil {
		return "", inv, err
	}
	skip := map[string]bool{}
	for _, s := range inv.Skipped {
		skip[s] = true
	}
	for _, p := range untracked {
		if skip[p] {
			continue
		}
		if _, err := wt.git(ctx, idxEnv, "", "add", "--", p); err != nil {
			return "", inv, err
		}
	}
	snapTree, err := wt.git(ctx, idxEnv, "", "write-tree")
	if err != nil {
		return "", inv, err
	}
	snapTreeOID := strings.TrimSpace(snapTree.out)
	headTree, err := wt.TreeOf(ctx, head)
	if err != nil {
		return "", inv, err
	}
	if head == baseOld && snapTreeOID == headTree {
		return "", inv, nil
	}
	snapCommitRes, err := wt.git(ctx, nil, fmt.Sprintf("preserved snapshot for %s (%s)\n", runID, itemID), "commit-tree", snapTreeOID, "-p", head, "-F", "-")
	if err != nil {
		return "", inv, err
	}
	snapCommit := strings.TrimSpace(snapCommitRes.out)

	mergeBase := baseOld
	if mergeBase == "" || !r.Exists(ctx, mergeBase) {
		mergeBase = head
	}
	res, err := r.git(ctx, nil, "", "merge-tree", "--write-tree", "--name-only", "--no-messages", "--merge-base="+mergeBase, baseNew, snapCommit)
	if err != nil {
		if res.code == 1 {
			// Replay onto baseNew conflicted; keep the raw snapshot parented on baseNew only if needed,
			// or return the raw snapshot commit so work is not lost.
			return snapCommit, inv, nil
		}
		return "", inv, err
	}
	replayedTree := strings.TrimSpace(strings.Split(res.out, "\n")[0])
	msg := fmt.Sprintf("preserved work for %s (%s) carried across trunk rewrite\n", runID, itemID)
	created, err := r.git(ctx, nil, msg, "commit-tree", replayedTree, "-p", baseNew, "-F", "-")
	if err != nil {
		return "", inv, err
	}
	return strings.TrimSpace(created.out), inv, nil
}

// ResolveDir resolves a possibly relative path against base if not already absolute.
func ResolveDir(base, p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(base, p)
}
