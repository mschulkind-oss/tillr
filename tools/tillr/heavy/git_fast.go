package heavy

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// GitLayoutFast answers a checkout's own git directory and the common directory its
// shared refs live in, read from the files git itself wrote, for a plain repository
// (.git is a directory) or a linked worktree (.git is a "gitdir:" file). It declines
// when anything is unfamiliar, and the caller then asks git.
func GitLayoutFast(dir string) (gitDir, commonDir string, ok bool) {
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

// RevParseFast answers common read-only `git rev-parse` invocations in-process from
// the files git wrote, returning handled=false for any form it cannot answer with
// certainty so the caller falls back to `git`.
func RevParseFast(dir string, args ...string) (stdout string, err error, handled bool) {
	if len(args) == 3 && args[0] == "cat-file" && args[1] == "-e" {
		if base, ok := strings.CutSuffix(args[2], "^{commit}"); ok && isHexSHA(base) {
			if _, commonDir, ok := GitLayoutFast(dir); ok && isLooseCommit(commonDir, base) {
				return "", nil, true
			}
		}
		return "", nil, false
	}
	if len(args) >= 3 && args[0] == "for-each-ref" {
		if out, ok := forEachRefFast(dir, args[1:]); ok {
			return out, nil, true
		}
		return "", nil, false
	}
	if len(args) < 2 || args[0] != "rev-parse" {
		return "", nil, false
	}
	rest := args[1:]
	if len(rest) == 2 && rest[0] == "--path-format=absolute" {
		gitDir, commonDir, ok := GitLayoutFast(dir)
		if !ok {
			return "", nil, false
		}
		switch rest[1] {
		case "--git-common-dir":
			return commonDir + "\n", nil, true
		case "--git-dir":
			return gitDir + "\n", nil, true
		}
		return "", nil, false
	}
	if len(rest) == 1 {
		switch rest[0] {
		case "--git-dir":
			gitDir, commonDir, ok := GitLayoutFast(dir)
			if !ok {
				return "", nil, false
			}
			if gitDir == commonDir {
				return ".git\n", nil, true
			}
			return gitDir + "\n", nil, true
		case "--show-prefix":
			if _, _, ok := GitLayoutFast(dir); ok {
				return "\n", nil, true
			}
			return "", nil, false
		case "--show-toplevel":
			if _, _, ok := GitLayoutFast(dir); ok {
				top, err := filepath.EvalSymlinks(dir)
				if err == nil {
					return top + "\n", nil, true
				}
			}
			return "", nil, false
		}
	}

	verify := false
	quiet := false
	rev := ""
	switch len(rest) {
	case 1:
		rev = rest[0]
	case 3:
		if (rest[0] == "--verify" && (rest[1] == "-q" || rest[1] == "--quiet")) ||
			((rest[0] == "-q" || rest[0] == "--quiet") && rest[1] == "--verify") {
			verify = true
			quiet = true
			rev = rest[2]
		} else {
			return "", nil, false
		}
	default:
		return "", nil, false
	}
	if rev == "" || strings.HasPrefix(rev, "-") {
		return "", nil, false
	}

	gitDir, commonDir, ok := GitLayoutFast(dir)
	if !ok {
		return "", nil, false
	}

	if base, isTree := strings.CutSuffix(rev, "^{tree}"); isTree {
		if !isHexSHA(base) {
			return "", nil, false
		}
		treeSHA, ok := readLooseCommitTree(commonDir, base)
		if !ok {
			return "", nil, false
		}
		return treeSHA + "\n", nil, true
	}

	wantCommit := false
	refQuery := rev
	if base, ok := strings.CutSuffix(rev, "^{commit}"); ok {
		wantCommit = true
		refQuery = base
	}

	sha, found, certain := resolveRefFast(gitDir, commonDir, refQuery)
	if !certain {
		return "", nil, false
	}
	if !found {
		if verify && quiet {
			return "", errors.New("exit status 1"), true
		}
		return "", nil, false
	}
	if wantCommit {
		if !isLooseCommit(commonDir, sha) {
			return "", nil, false
		}
	}
	return sha + "\n", nil, true
}

func resolveRefFast(gitDir, commonDir, rev string) (sha string, found bool, certain bool) {
	var ref string
	var bareBranch bool
	switch {
	case strings.HasPrefix(rev, "refs/") && !strings.ContainsAny(rev, "^~:@{} "):
		ref = rev
	case rev == "HEAD":
		rawHead, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
		if err != nil {
			return "", false, false
		}
		head := strings.TrimSpace(string(rawHead))
		if sym, ok := strings.CutPrefix(head, "ref: "); ok {
			ref = sym
		} else if isHexSHA(head) {
			return head, true, true
		} else {
			return "", false, false
		}
	case !strings.ContainsAny(rev, "/^~:@{} "):
		ref = "refs/heads/" + rev
		bareBranch = true
	default:
		return "", false, false
	}

	if sha, ok := readLooseRef(commonDir, ref); ok {
		return sha, true, true
	}
	packed, packedOK := readPackedRef(commonDir, ref)
	if !packedOK {
		return "", false, false
	}
	if packed != "" {
		return packed, true, true
	}
	if bareBranch {
		return "", false, false
	}
	return "", false, true
}

func readLooseRef(commonDir, ref string) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(commonDir, filepath.FromSlash(ref)))
	if err != nil {
		return "", false
	}
	sha := strings.TrimSpace(string(raw))
	if !isHexSHA(sha) {
		return "", false
	}
	return sha, true
}

func readPackedRef(commonDir, ref string) (string, bool) {
	f, err := os.Open(filepath.Join(commonDir, "packed-refs"))
	if errors.Is(err, os.ErrNotExist) {
		return "", true
	}
	if err != nil {
		return "", false
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" || line[0] == '#' || line[0] == '^' {
			continue
		}
		sha, name, ok := strings.Cut(line, " ")
		if ok && name == ref && isHexSHA(sha) {
			return sha, true
		}
	}
	if scanner.Err() != nil {
		return "", false
	}
	return "", true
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

func readLooseObjectHeader(commonDir, sha string, buf []byte) ([]byte, bool) {
	if !isHexSHA(sha) {
		return nil, false
	}
	p := filepath.Join(commonDir, "objects", sha[:2], sha[2:])
	f, err := os.Open(p)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	zr, err := zlib.NewReader(f)
	if err != nil {
		return nil, false
	}
	defer zr.Close()
	n, err := io.ReadFull(zr, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, false
	}
	return buf[:n], true
}

func isLooseCommit(commonDir, sha string) bool {
	var buf [16]byte
	hdr, ok := readLooseObjectHeader(commonDir, sha, buf[:])
	return ok && bytes.HasPrefix(hdr, []byte("commit "))
}

func readLooseCommitTree(commonDir, sha string) (string, bool) {
	var buf [128]byte
	hdr, ok := readLooseObjectHeader(commonDir, sha, buf[:])
	if !ok || !bytes.HasPrefix(hdr, []byte("commit ")) {
		return "", false
	}
	nul := bytes.IndexByte(hdr, 0)
	if nul < 0 {
		return "", false
	}
	rest := hdr[nul+1:]
	afterTree, ok := bytes.CutPrefix(rest, []byte("tree "))
	if !ok {
		return "", false
	}
	nl := bytes.IndexByte(afterTree, '\n')
	if nl < 0 {
		return "", false
	}
	treeSHA := string(afterTree[:nl])
	if !isHexSHA(treeSHA) {
		return "", false
	}
	return treeSHA, true
}

func forEachRefFast(dir string, rest []string) (string, bool) {
	gitDir, commonDir, ok := GitLayoutFast(dir)
	if !ok {
		return "", false
	}
	// Case 1: for-each-ref --format=%(objectname) <refs/...>
	if len(rest) == 2 && rest[0] == "--format=%(objectname)" && strings.HasPrefix(rest[1], "refs/") && !strings.ContainsAny(rest[1], "*?[") {
		sha, found, certain := resolveRefFast(gitDir, commonDir, rest[1])
		if !certain {
			return "", false
		}
		if !found {
			return "", true
		}
		return sha + "\n", true
	}
	// Case 2: empty prefix checks or loose-only refs/tillr walks.
	var prefixes []string
	var format string
	hasMerged := false
	count1 := false
	for _, a := range rest {
		if strings.HasPrefix(a, "--format=") {
			format = strings.TrimPrefix(a, "--format=")
			continue
		}
		if strings.HasPrefix(a, "--merged=") {
			hasMerged = true
			continue
		}
		if a == "--count=1" {
			count1 = true
			continue
		}
		if strings.HasPrefix(a, "-") || !strings.HasPrefix(a, "refs/") || strings.ContainsAny(a, "*?[") {
			return "", false
		}
		prefixes = append(prefixes, a)
	}
	if len(prefixes) == 0 {
		return "", false
	}
	packed, err := os.ReadFile(filepath.Join(commonDir, "packed-refs"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	allEmpty := true
	for _, p := range prefixes {
		clean := strings.TrimSuffix(p, "/")
		if len(packed) > 0 && bytes.Contains(packed, []byte(clean)) {
			return "", false
		}
		entries, rerr := os.ReadDir(filepath.Join(commonDir, filepath.FromSlash(clean)))
		if rerr == nil && len(entries) > 0 {
			allEmpty = false
		} else if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			return "", false
		}
	}
	if allEmpty {
		return "", true
	}
	if hasMerged || (format != "%(refname) %(objectname)" && format != "%(refname) %(objectname) %(symref)" && format != "%(refname)") {
		return "", false
	}
	type refEntry struct {
		name string
		sha  string
	}
	seen := map[string]bool{}
	var refs []refEntry
	for _, p := range prefixes {
		clean := strings.TrimSuffix(p, "/")
		base := filepath.Join(commonDir, filepath.FromSlash(clean))
		if _, serr := os.Stat(base); errors.Is(serr, os.ErrNotExist) {
			continue
		}
		werr := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if d.Type()&fs.ModeSymlink != 0 || strings.HasSuffix(d.Name(), ".lock") {
				return fs.ErrInvalid
			}
			raw, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			sha := strings.TrimSpace(string(raw))
			if !isHexSHA(sha) {
				return fs.ErrInvalid
			}
			rel, rerr := filepath.Rel(commonDir, path)
			if rerr != nil {
				return rerr
			}
			name := filepath.ToSlash(rel)
			if !seen[name] {
				seen[name] = true
				refs = append(refs, refEntry{name: name, sha: sha})
			}
			return nil
		})
		if werr != nil {
			return "", false
		}
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].name < refs[j].name })
	if count1 && len(refs) > 1 {
		refs = refs[:1]
	}
	var out strings.Builder
	for _, r := range refs {
		switch format {
		case "%(refname)":
			out.WriteString(r.name)
		case "%(refname) %(objectname) %(symref)":
			out.WriteString(r.name)
			out.WriteByte(' ')
			out.WriteString(r.sha)
			out.WriteByte(' ')
		default:
			out.WriteString(r.name)
			out.WriteByte(' ')
			out.WriteString(r.sha)
		}
		out.WriteByte('\n')
	}
	return out.String(), true
}
