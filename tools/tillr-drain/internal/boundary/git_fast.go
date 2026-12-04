package boundary

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/heavy"
)

// GitLayoutFast delegates to heavy.GitLayoutFast.
func GitLayoutFast(dir string) (gitDir, commonDir string, ok bool) {
	return heavy.GitLayoutFast(dir)
}

// RevParseFast delegates to heavy.RevParseFast.
func RevParseFast(dir string, args ...string) (stdout string, err error, handled bool) {
	return heavy.RevParseFast(dir, args...)
}

// HasAnyTillrRunOrLifecycleRefsFast reports whether any of the run/preserved/landed/ended/sync-remote
// refs might exist in commonDir. If false, `for-each-ref` on those prefixes is guaranteed empty.
func HasAnyTillrRunOrLifecycleRefsFast(dir string) (maybeAny bool, ok bool) {
	_, commonDir, ok := GitLayoutFast(dir)
	if !ok {
		return true, false
	}
	packed, err := os.ReadFile(filepath.Join(commonDir, "packed-refs"))
	if err == nil {
		if bytes.Contains(packed, []byte("refs/tillr/")) {
			return true, true
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return true, false
	}
	for _, sub := range []string{
		"refs/tillr/runs",
		"refs/tillr/landed",
		"refs/tillr/preserved",
		"refs/tillr/ended",
		"refs/tillr/sync-remote",
	} {
		entries, err := os.ReadDir(filepath.Join(commonDir, filepath.FromSlash(sub)))
		if err == nil && len(entries) > 0 {
			return true, true
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return true, false
		}
	}
	return false, true
}

// RevParseLooseFast is an alias for tests.
func RevParseLooseFast(dir, rev string) (string, bool) {
	out, err, handled := RevParseFast(dir, "rev-parse", rev)
	if !handled || err != nil {
		return "", false
	}
	return strings.TrimSpace(out), true
}

// GitCommonDirFast returns commonDir if GitLayoutFast succeeds.
func GitCommonDirFast(dir string) (string, bool) {
	_, common, ok := GitLayoutFast(dir)
	return common, ok
}

// FormatFastError formats a fast-path error like BoundaryGit.
func FormatFastError(dir string, args []string, err error) error {
	return fmt.Errorf("git %s in %s: %w", strings.Join(args, " "), dir, err)
}

func isHexSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func resolveWorktreeHeadFast(headFile, commonDir string) (headSHA, branch string, ok bool) {
	raw, err := os.ReadFile(headFile)
	if err != nil {
		return "", "", false
	}
	head := strings.TrimSpace(string(raw))
	if sym, isSym := strings.CutPrefix(head, "ref: "); isSym {
		sha, revOK := RevParseLooseFast(filepath.Dir(commonDir), sym)
		if !revOK {
			// Could be packed-refs or unborn; fall back to git.
			return "", "", false
		}
		return sha, sym, true
	}
	if isHexSHA(head) {
		return head, "", true
	}
	return "", "", false
}

func listWorktreesFast(repo string) ([]Worktree, bool) {
	gitDir, commonDir, ok := GitLayoutFast(repo)
	if !ok || gitDir != commonDir {
		return nil, false
	}
	mainHead, mainBranch, ok := resolveWorktreeHeadFast(filepath.Join(commonDir, "HEAD"), commonDir)
	if !ok {
		return nil, false
	}
	worktrees := make([]Worktree, 0, 8)
	worktrees = append(worktrees, Worktree{
		Path:   filepath.Dir(commonDir),
		Head:   mainHead,
		Branch: mainBranch,
	})
	wtRoot := filepath.Join(commonDir, "worktrees")
	entries, err := os.ReadDir(wtRoot)
	if errors.Is(err, os.ErrNotExist) {
		return worktrees, true
	}
	if err != nil {
		return nil, false
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		wtDir := filepath.Join(wtRoot, entry.Name())
		rawGitdir, err := os.ReadFile(filepath.Join(wtDir, "gitdir"))
		if err != nil {
			return nil, false
		}
		gitFile := strings.TrimSpace(string(rawGitdir))
		if !filepath.IsAbs(gitFile) || filepath.Base(gitFile) != ".git" {
			return nil, false
		}
		if _, err := os.Stat(gitFile); err != nil {
			return nil, false
		}
		wtHead, wtBranch, ok := resolveWorktreeHeadFast(filepath.Join(wtDir, "HEAD"), commonDir)
		if !ok {
			return nil, false
		}
		worktrees = append(worktrees, Worktree{
			Path:   filepath.Dir(gitFile),
			Head:   wtHead,
			Branch: wtBranch,
		})
	}
	return worktrees, true
}

func listRefsFast(repo string) (map[string]string, bool) {
	_, commonDir, ok := GitLayoutFast(repo)
	if !ok {
		return nil, false
	}
	refs := make(map[string]string, 64)
	if f, err := os.Open(filepath.Join(commonDir, "packed-refs")); err == nil {
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			line := scanner.Text()
			if line == "" || line[0] == '#' || line[0] == '^' {
				continue
			}
			sha, name, hasSpace := strings.Cut(line, " ")
			if !hasSpace || !isHexSHA(sha) {
				f.Close()
				return nil, false
			}
			refs[name] = sha
		}
		scanErr := scanner.Err()
		f.Close()
		if scanErr != nil {
			return nil, false
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, false
	}
	refsRoot := filepath.Join(commonDir, "refs")
	walkErr := filepath.WalkDir(refsRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(refsRoot, path)
		if relErr != nil {
			return relErr
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		sha := strings.TrimSpace(string(raw))
		if !isHexSHA(sha) {
			return errors.New("non-sha loose ref")
		}
		refs["refs/"+filepath.ToSlash(rel)] = sha
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, os.ErrNotExist) {
		return nil, false
	}
	return refs, true
}
