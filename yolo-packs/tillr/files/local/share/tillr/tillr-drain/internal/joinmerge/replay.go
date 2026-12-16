package joinmerge

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/mschulkind-oss/tillr/subprocenv"
)

// ReplayRange re-applies each commit of from..to, in first-parent order, onto onto without
// a worktree: a three-way merge of the commit against its first parent, committed with the
// commit's own author, committer, dates and message. The same inputs therefore give the
// same commits. It answers the replayed head, or the paths of the first commit whose change
// does not apply cleanly (and no head).
func ReplayRange(ctx context.Context, repo, from, to, onto string) (string, []string, error) {
	listed, err := gitOut(ctx, repo, "rev-list", "--reverse", "--first-parent", from+".."+to)
	if err != nil {
		return "", nil, err
	}
	tip := onto
	for _, commit := range strings.Fields(listed) {
		parent, err := gitOut(ctx, repo, "rev-parse", "--verify", commit+"^1")
		if err != nil {
			return "", nil, err
		}
		out, code, err := runGitAllowConflict(ctx, repo, "merge-tree", "--write-tree", "--name-only", "--no-messages", "--merge-base="+strings.TrimSpace(parent), tip, commit)
		if err != nil {
			return "", nil, err
		}
		lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
		if code != 0 {
			seen := map[string]bool{}
			var paths []string
			for _, line := range lines[1:] {
				if line == "" {
					break
				}
				if !seen[line] {
					seen[line] = true
					paths = append(paths, line)
				}
			}
			if len(paths) == 0 {
				paths = []string{"(commit " + commit + ")"}
			}
			return "", paths, nil
		}
		tree := strings.TrimSpace(lines[0])
		if tree == "" {
			return "", nil, fmt.Errorf("git merge-tree returned no tree replaying %s", commit)
		}
		tip, err = recommit(ctx, repo, commit, tree, tip)
		if err != nil {
			return "", nil, err
		}
	}
	return tip, nil, nil
}

// recommit writes tree as a child of parent carrying commit's identities, dates and message.
func recommit(ctx context.Context, repo, commit, tree, parent string) (string, error) {
	meta, err := gitOut(ctx, repo, "show", "-s", "--format=%an%x00%ae%x00%at %az%x00%cn%x00%ce%x00%ct %cz", commit)
	if err != nil {
		return "", err
	}
	f := strings.Split(strings.TrimRight(meta, "\n"), "\x00")
	if len(f) != 6 {
		return "", fmt.Errorf("reading the identities of %s: %q", commit, meta)
	}
	raw, err := gitOut(ctx, repo, "cat-file", "commit", commit)
	if err != nil {
		return "", err
	}
	_, message, _ := strings.Cut(raw, "\n\n")
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "commit-tree", tree, "-p", parent)
	subprocenv.Git(nil, "").WithMergeRaw(
		"GIT_AUTHOR_NAME="+f[0], "GIT_AUTHOR_EMAIL="+f[1], "GIT_AUTHOR_DATE=@"+f[2],
		"GIT_COMMITTER_NAME="+f[3], "GIT_COMMITTER_EMAIL="+f[4], "GIT_COMMITTER_DATE=@"+f[5]).Apply(cmd)
	cmd.Stdin = strings.NewReader(message)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git commit-tree replaying %s: %w (%s)", commit, err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

func gitOut(ctx context.Context, repo string, args ...string) (string, error) {
	out, code, err := runGitAllowConflict(ctx, repo, args...)
	if err == nil && code != 0 {
		err = fmt.Errorf("git %s exited %d", strings.Join(args, " "), code)
	}
	return out, err
}
