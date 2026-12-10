//go:build test_env_lint_standalone

package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/printer"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

var deliveredPackTreesRe = regexp.MustCompile(`^yolo-packs/[^/]+/files/`)

var (
	realGitOnce sync.Once
	realGitPath string
)

func main() {
	os.Exit(cmdTestEnvLint(os.Args[1:]))
}

func gitExecutable() string {
	realGitOnce.Do(func() {
		realGitPath = "git"
		pathEnv := os.Getenv("PATH")
		for _, dir := range filepath.SplitList(pathEnv) {
			if dir == "" {
				continue
			}
			cand := filepath.Join(dir, "git")
			info, err := os.Stat(cand)
			if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
				continue
			}
			f, err := os.Open(cand)
			if err != nil {
				continue
			}
			buf := make([]byte, 512)
			n, _ := f.Read(buf)
			_ = f.Close()
			head := string(buf[:n])
			if strings.HasPrefix(head, "#!") && (strings.Contains(head, "_yg_tool=git") || strings.Contains(head, "YOLO_BLOCK_CONFIG") || strings.Contains(head, "tillr-git-guard")) {
				continue
			}
			realGitPath = cand
			return
		}
	})
	return realGitPath
}

func gitRun(root string, check bool, args ...string) (string, error) {
	cmdArgs := append([]string{"-C", root}, args...)
	cmd := exec.Command(gitExecutable(), cmdArgs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if check && err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = "git could not read the change"
		}
		return "", errors.New(msg)
	}
	return stdout.String(), nil
}

func validateBaseHeadSHAs(root, base, head string) (string, string, error) {
	if base == "" {
		return "", "", errors.New("missing base argument")
	}
	if head == "" {
		return "", "", errors.New("missing head argument")
	}
	if strings.HasPrefix(base, "-") || strings.HasPrefix(head, "-") {
		return "", "", errors.New("invalid base or head revision")
	}
	out, err := gitRun(root, true, "rev-parse", base+"^{commit}", head+"^{commit}")
	if err != nil {
		return "", "", err
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		return "", "", errors.New("git could not read the change")
	}
	cmd := exec.Command(gitExecutable(), "-C", root, "merge-base", "--is-ancestor", base, head)
	if err := cmd.Run(); err != nil {
		return "", "", errors.New("base is not an ancestor of head")
	}
	return strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1]), nil
}

func readBlobsBatch(root string, revPaths map[string][]string) (map[[2]string][]byte, error) {
	keyToObj := make(map[[2]string]string)
	seenObj := make(map[string]bool)
	var uniqueObjs []string

	revs := make([]string, 0, len(revPaths))
	for rev := range revPaths {
		revs = append(revs, rev)
	}
	sort.Strings(revs)

	const chunkSize = 500
	for _, rev := range revs {
		paths := revPaths[rev]
		if len(paths) == 0 {
			continue
		}
		seenPath := make(map[string]bool, len(paths))
		dedup := make([]string, 0, len(paths))
		for _, p := range paths {
			if p != "" && !seenPath[p] {
				seenPath[p] = true
				dedup = append(dedup, p)
			}
		}
		for start := 0; start < len(dedup); start += chunkSize {
			end := start + chunkSize
			if end > len(dedup) {
				end = len(dedup)
			}
			args := append([]string{"ls-tree", "-z", rev, "--"}, dedup[start:end]...)
			listing, err := gitRun(root, true, args...)
			if err != nil {
				return nil, err
			}
			for _, entry := range strings.Split(listing, "\x00") {
				if entry == "" {
					continue
				}
				meta, found, ok := strings.Cut(entry, "\t")
				if !ok || !seenPath[found] {
					continue
				}
				fields := strings.Fields(meta)
				if len(fields) != 3 {
					continue
				}
				mode, kind, obj := fields[0], fields[1], fields[2]
				if kind != "blob" || (mode != "100644" && mode != "100755") {
					continue
				}
				keyToObj[[2]string{rev, found}] = obj
				if !seenObj[obj] {
					seenObj[obj] = true
					uniqueObjs = append(uniqueObjs, obj)
				}
			}
		}
	}

	out := make(map[[2]string][]byte, len(keyToObj))
	if len(uniqueObjs) == 0 {
		return out, nil
	}

	var stdinBuf bytes.Buffer
	for _, obj := range uniqueObjs {
		stdinBuf.WriteString(obj)
		stdinBuf.WriteByte('\n')
	}
	cmd := exec.Command(gitExecutable(), "-C", root, "cat-file", "--batch")
	cmd.Stdin = &stdinBuf
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = "git cat-file --batch failed"
		}
		return nil, errors.New(msg)
	}

	objContent := make(map[string][]byte, len(uniqueObjs))
	r := bufio.NewReader(&stdout)
	for _, obj := range uniqueObjs {
		header, err := r.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("read cat-file header for %s: %w", obj, err)
		}
		header = strings.TrimSuffix(header, "\n")
		fields := strings.Fields(header)
		if len(fields) == 2 && fields[1] == "missing" {
			return nil, fmt.Errorf("cannot read blob %s", obj)
		}
		if len(fields) != 3 {
			return nil, fmt.Errorf("unexpected cat-file header %q", header)
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid cat-file size %q: %w", fields[2], err)
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(r, data); err != nil {
			return nil, fmt.Errorf("read blob %s: %w", obj, err)
		}
		if nl, err := r.ReadByte(); err != nil || nl != '\n' {
			return nil, fmt.Errorf("read blob %s trailing newline: %v", obj, err)
		}
		objContent[obj] = data
	}

	for key, obj := range keyToObj {
		out[key] = objContent[obj]
	}
	return out, nil
}

func renderASTNode(fset *token.FileSet, node any) string {
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, fset, node); err != nil {
		return ""
	}
	return buf.String()
}

func renderASTSingleLine(fset *token.FileSet, node any) string {
	return strings.Join(strings.Fields(renderASTNode(fset, node)), " ")
}

func funcDeclKey(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	return fn.Name.Name + "#" + strings.TrimSpace(fmt.Sprintf("%T", fn.Recv.List[0].Type))
}
