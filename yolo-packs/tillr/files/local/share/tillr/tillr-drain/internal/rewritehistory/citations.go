package rewritehistory

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr/subprocenv"
)

// Citation is a tracked Markdown line that names a commit the rewrite orphaned.
type Citation struct {
	Path string
	Line int
	// Cited is the text as written; Old is the full commit it names.
	Cited string
	Old   string
}

var shaWord = regexp.MustCompile(`[0-9a-f]{7,64}`)

// ScanOrphanedDocCitations reads every tracked Markdown file at tree (a commit or tree
// name) and reports each citation of a commit in rewritten that tree's history no longer
// contains. A citation is a hex word of seven or more digits that begins a rewritten
// commit's name. The result is ordered by path, line and citation.
func (r Repo) ScanOrphanedDocCitations(ctx context.Context, tree string, rewritten []string) ([]Citation, error) {
	var orphans []string
	for _, old := range rewritten {
		if !r.IsAncestor(ctx, old, tree) {
			orphans = append(orphans, old)
		}
	}
	if len(orphans) == 0 {
		return nil, nil
	}
	lsRes, err := r.git(ctx, nil, "", "ls-tree", "-r", "-z", tree)
	if err != nil {
		return nil, err
	}
	type mdEntry struct {
		path string
		oid  string
	}
	var entries []mdEntry
	for _, rec := range strings.Split(lsRes.out, "\x00") {
		if rec == "" {
			continue
		}
		meta, path, ok := strings.Cut(rec, "\t")
		if !ok || !strings.HasSuffix(strings.ToLower(path), ".md") {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 || fields[1] != "blob" {
			continue
		}
		entries = append(entries, mdEntry{path: path, oid: fields[2]})
	}
	if len(entries) == 0 {
		return nil, nil
	}

	var stdin strings.Builder
	for _, e := range entries {
		stdin.WriteString(e.oid)
		stdin.WriteByte('\n')
	}

	catCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(catCtx, "git", "-C", r.Dir, "cat-file", "--batch")
	subprocenv.Git(nil, "").Apply(cmd)
	cmd.Stdin = strings.NewReader(stdin.String())
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	waited := false
	defer func() {
		if !waited {
			cancel()
			_ = cmd.Wait()
		}
	}()

	br := bufio.NewReader(stdout)
	var out []Citation
	for _, e := range entries {
		header, err := br.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("git cat-file --batch: read header for %s: %w", e.path, err)
		}
		header = strings.TrimSuffix(header, "\n")
		fields := strings.Fields(header)
		if len(fields) != 3 {
			return nil, fmt.Errorf("git cat-file --batch: unexpected header %q for %s", header, e.path)
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 {
			return nil, fmt.Errorf("git cat-file --batch: invalid size in %q for %s", header, e.path)
		}
		body := make([]byte, size)
		if _, err := io.ReadFull(br, body); err != nil {
			return nil, fmt.Errorf("git cat-file --batch: read body for %s: %w", e.path, err)
		}
		lf, err := br.ReadByte()
		if err != nil {
			return nil, fmt.Errorf("git cat-file --batch: read trailing newline for %s: %w", e.path, err)
		}
		if lf != '\n' {
			return nil, fmt.Errorf("git cat-file --batch: expected trailing newline for %s, got %q", e.path, lf)
		}
		for i, line := range strings.Split(string(body), "\n") {
			for _, word := range shaWord.FindAllString(line, -1) {
				for _, old := range orphans {
					if strings.HasPrefix(old, word) {
						out = append(out, Citation{Path: e.path, Line: i + 1, Cited: word, Old: old})
						break
					}
				}
			}
		}
	}
	waited = true
	if err := cmd.Wait(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("git cat-file --batch: exit %d: %s", ee.ExitCode(), strings.TrimSpace(errb.String()))
		}
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Cited < b.Cited
	})
	return out, nil
}
