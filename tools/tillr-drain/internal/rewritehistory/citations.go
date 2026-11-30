package rewritehistory

import (
	"context"
	"regexp"
	"sort"
	"strings"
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
	names, err := r.must(ctx, "ls-tree", "-r", "--name-only", tree)
	if err != nil {
		return nil, err
	}
	var out []Citation
	for _, path := range strings.Split(names, "\n") {
		if !strings.HasSuffix(strings.ToLower(path), ".md") {
			continue
		}
		body, err := r.git(ctx, nil, "", "show", tree+":"+path)
		if err != nil {
			return nil, err
		}
		for i, line := range strings.Split(body.out, "\n") {
			for _, word := range shaWord.FindAllString(line, -1) {
				for _, old := range orphans {
					if strings.HasPrefix(old, word) {
						out = append(out, Citation{Path: path, Line: i + 1, Cited: word, Old: old})
						break
					}
				}
			}
		}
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
