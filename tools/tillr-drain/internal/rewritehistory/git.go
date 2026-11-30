package rewritehistory

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// Repo is a Git repository, named by any directory inside it.
type Repo struct{ Dir string }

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
