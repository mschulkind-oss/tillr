// tillr-arch: layer=0

// Package effectivebase computes the effective merge base for a candidate commit
// so worker-rebased commits do not replay intermediate trunk commits against themselves.
package effectivebase

import (
	"context"
	"os/exec"
	"strings"
)

// EffectiveBase returns the merge-base of reapplyHead and trunkSHA when
// reapplyHead has a single parent, that merge-base differs from baseSHA, and
// baseSHA is an ancestor of it. Otherwise it returns baseSHA, keeping
// single-parent checks safe on root and merge commits.
func EffectiveBase(ctx context.Context, repo, baseSHA, reapplyHead, trunkSHA string) (string, error) {
	if repo == "" || baseSHA == "" || reapplyHead == "" || trunkSHA == "" {
		return baseSHA, nil
	}
	parentsOut, err := gitOutput(ctx, repo, "show", "-s", "--format=%P", reapplyHead)
	if err != nil {
		if ctx.Err() != nil {
			return baseSHA, ctx.Err()
		}
		return baseSHA, nil
	}
	parents := strings.Fields(parentsOut)
	if len(parents) != 1 || parents[0] == baseSHA {
		return baseSHA, nil
	}
	mb, err := gitOutput(ctx, repo, "merge-base", reapplyHead, trunkSHA)
	if err != nil {
		if ctx.Err() != nil {
			return baseSHA, ctx.Err()
		}
		return baseSHA, nil
	}
	if mb == "" || mb == baseSHA {
		return baseSHA, nil
	}
	ok, err := isAncestor(ctx, repo, baseSHA, mb)
	if err != nil || !ok {
		return baseSHA, err
	}
	return mb, nil
}

func isAncestor(ctx context.Context, repo, ancestor, descendant string) (bool, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "merge-base", "--is-ancestor", ancestor, descendant)
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return false, nil
}

func gitOutput(ctx context.Context, repo string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
