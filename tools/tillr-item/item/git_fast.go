package item

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type commitPathKey struct {
	commonDir string
	commitSHA string
	rel       string
}

var (
	commitPathMu    sync.RWMutex
	commitPathCache = map[commitPathKey]bool{}
)

func cachedCommitHasPath(commonDir, commitSHA, rel string) (has bool, ok bool) {
	commitPathMu.RLock()
	has, ok = commitPathCache[commitPathKey{commonDir: commonDir, commitSHA: commitSHA, rel: rel}]
	commitPathMu.RUnlock()
	return has, ok
}

func storeCommitHasPath(commonDir, commitSHA, rel string, has bool) {
	commitPathMu.Lock()
	if len(commitPathCache) > 4096 {
		clear(commitPathCache)
	}
	commitPathCache[commitPathKey{commonDir: commonDir, commitSHA: commitSHA, rel: rel}] = has
	commitPathMu.Unlock()
}

func itemGitLayoutFast(dir string) (gitDir, commonDir string, ok bool) {
	if dir == "" {
		return "", "", false
	}
	dotGit := filepath.Join(dir, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		return "", "", false
	}
	if info.IsDir() {
		real, err := filepath.EvalSymlinks(dotGit)
		if err != nil {
			return "", "", false
		}
		return real, real, true
	}
	raw, err := os.ReadFile(dotGit)
	if err != nil {
		return "", "", false
	}
	target, found := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir: ")
	if !found || target == "" {
		return "", "", false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	gitDir, err = filepath.EvalSymlinks(target)
	if err != nil {
		return "", "", false
	}
	rawCommon, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return "", "", false
	}
	commonDir = strings.TrimSpace(string(rawCommon))
	if commonDir == "" {
		return "", "", false
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(gitDir, commonDir)
	}
	commonDir, err = filepath.EvalSymlinks(commonDir)
	if err != nil {
		return "", "", false
	}
	return gitDir, commonDir, true
}

func itemResolveLooseRefFast(dir, rev string) (commonDir, sha string, ok bool) {
	gitDir, commonDir, ok := itemGitLayoutFast(dir)
	if !ok {
		return "", "", false
	}
	var ref string
	switch {
	case rev == "HEAD":
		rawHead, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
		if err != nil {
			return "", "", false
		}
		head := strings.TrimSpace(string(rawHead))
		if sym, ok := strings.CutPrefix(head, "ref: "); ok {
			ref = sym
		} else if len(head) == 40 || len(head) == 64 {
			return commonDir, head, true
		} else {
			return "", "", false
		}
	case strings.HasPrefix(rev, "refs/") && !strings.ContainsAny(rev, "^~:@{} "):
		ref = rev
	case !strings.ContainsAny(rev, "/^~:@{} "):
		ref = "refs/heads/" + rev
	default:
		return "", "", false
	}
	raw, err := os.ReadFile(filepath.Join(commonDir, filepath.FromSlash(ref)))
	if err != nil {
		return "", "", false
	}
	sha = strings.TrimSpace(string(raw))
	if len(sha) != 40 && len(sha) != 64 {
		return "", "", false
	}
	return commonDir, sha, true
}
