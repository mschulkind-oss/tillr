// tillr-arch: layer=0

// Package effectivebase computes the effective merge base for a candidate commit
// so worker-rebased commits do not replay intermediate trunk commits against themselves.
package effectivebase

import (
	"context"
	"github.com/mschulkind-oss/tillr/subprocenv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// EffectiveBase returns the merge-base of reapplyHead and trunkSHA when
// reapplyHead has a single parent, that merge-base differs from baseSHA, and
// baseSHA is an ancestor of it. Otherwise it returns baseSHA, keeping
// single-parent checks safe on root and merge commits.
func EffectiveBase(ctx context.Context, repo, baseSHA, reapplyHead, trunkSHA string) (string, error) {
	return EffectiveBaseEnv(ctx, repo, baseSHA, reapplyHead, trunkSHA, nil)
}

// EffectiveBaseEnv is EffectiveBase with extra NAME=value entries for git subprocesses.
func EffectiveBaseEnv(ctx context.Context, repo, baseSHA, reapplyHead, trunkSHA string, env []string) (string, error) {
	if repo == "" || baseSHA == "" || reapplyHead == "" || trunkSHA == "" {
		return baseSHA, nil
	}
	parentsOut, err := gitOutput(ctx, repo, env, "show", "-s", "--format=%P", reapplyHead)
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
	mb, err := gitOutput(ctx, repo, env, "merge-base", reapplyHead, trunkSHA)
	if err != nil {
		if ctx.Err() != nil {
			return baseSHA, ctx.Err()
		}
		return baseSHA, nil
	}
	if mb == "" || mb == baseSHA {
		return baseSHA, nil
	}
	ok, err := isAncestor(ctx, repo, env, baseSHA, mb)
	if err != nil || !ok {
		return baseSHA, err
	}
	return mb, nil
}

func lookPathGit(env []string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if pathVal, ok := strings.CutPrefix(env[i], "PATH="); ok {
			for _, dir := range filepath.SplitList(pathVal) {
				if dir == "" {
					dir = "."
				}
				candidate := filepath.Join(dir, "git")
				if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
					return candidate
				}
			}
		}
	}
	return "git"
}

func isAncestor(ctx context.Context, repo string, env []string, ancestor, descendant string) (bool, error) {
	cmd := exec.CommandContext(ctx, lookPathGit(env), "-C", repo, "merge-base", "--is-ancestor", ancestor, descendant)
	subprocenv.Git(nil, "").WithMergeRaw(env...).Apply(cmd)
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return false, nil
}

func gitOutput(ctx context.Context, repo string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, lookPathGit(env), append([]string{"-C", repo}, args...)...)
	subprocenv.Git(nil, "").WithMergeRaw(env...).Apply(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
