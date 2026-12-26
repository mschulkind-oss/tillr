package loops

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// designShelfKnown lists docs/design files that already fail the Docs Wave 2
// audit (design section 5, D-TAM6). It is empty because no file on the shelf
// offends today. The list may only shrink: an entry that stops offending fails
// TestDesignShelfAuditOnRepository, so cleanup ends with this list empty.
var designShelfKnown = []string{}

// designShelfStaleStages are the design stages that make a file stale: the
// design is finished and its file should have been deleted, not kept.
var designShelfStaleStages = map[string]bool{
	"GRADUATED":  true,
	"SUPERSEDED": true,
}

// designShelfEntry is one file on the design shelf, with the two front-matter
// fields the audit reads. Path is slash-separated and relative to the repo root.
type designShelfEntry struct {
	Path  string
	Title string
	Stage string
}

// parseDesignShelfEntry reads the top-level title and stage keys from the YAML
// front matter at the top of one design file. A file without front matter
// yields an entry with empty Title and Stage, which never offends.
func parseDesignShelfEntry(path string, data []byte) designShelfEntry {
	entry := designShelfEntry{Path: path}
	lines := strings.Split(string(data), "\n")
	if len(lines) == 0 || strings.TrimRight(lines[0], "\r") != "---" {
		return entry
	}
	for _, line := range lines[1:] {
		line = strings.TrimRight(line, "\r")
		if line == "---" {
			break
		}
		if line == "" || line[0] == ' ' || line[0] == '\t' {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		switch strings.TrimSpace(key) {
		case "title":
			entry.Title = value
		case "stage":
			entry.Stage = value
		}
	}
	return entry
}

// readDesignShelf parses every Markdown file directly under docs/design/ in the
// repository at root.
func readDesignShelf(root string) ([]designShelfEntry, error) {
	matches, err := filepath.Glob(filepath.Join(root, "docs", "design", "*.md"))
	if err != nil {
		return nil, err
	}
	sort.Strings(matches)
	entries := make([]designShelfEntry, 0, len(matches))
	for _, m := range matches {
		data, err := os.ReadFile(m)
		if err != nil {
			return nil, err
		}
		rel := "docs/design/" + filepath.Base(m)
		entries = append(entries, parseDesignShelfEntry(rel, data))
	}
	return entries, nil
}

// auditDesignShelf returns one problem per file that offends and is not on the
// known list, plus one problem per known entry that no longer offends. It
// returns nil when the shelf passes. Problems are sorted by path.
func auditDesignShelf(entries []designShelfEntry, known []string) []string {
	reasons := map[string][]string{}
	titles := map[string][]string{}
	for _, e := range entries {
		if designShelfStaleStages[e.Stage] {
			reasons[e.Path] = append(reasons[e.Path], fmt.Sprintf("is at stage %s (stale)", e.Stage))
		}
		if e.Title != "" {
			titles[e.Title] = append(titles[e.Title], e.Path)
		}
	}
	for title, paths := range titles {
		if len(paths) < 2 {
			continue
		}
		sort.Strings(paths)
		for _, p := range paths {
			for _, other := range paths {
				if other == p {
					continue
				}
				reasons[p] = append(reasons[p], fmt.Sprintf("has the same title %q as %s", title, other))
			}
		}
	}

	knownSet := make(map[string]bool, len(known))
	for _, k := range known {
		knownSet[k] = true
	}

	var offenders []string
	for p := range reasons {
		offenders = append(offenders, p)
	}
	sort.Strings(offenders)

	var problems []string
	for _, p := range offenders {
		if knownSet[p] {
			continue
		}
		problems = append(problems, fmt.Sprintf("%s fails the design shelf audit: %s", p, strings.Join(reasons[p], "; ")))
	}

	sortedKnown := append([]string(nil), known...)
	sort.Strings(sortedKnown)
	for _, k := range sortedKnown {
		if _, offends := reasons[k]; !offends {
			problems = append(problems, fmt.Sprintf("%s is on the design shelf known list but no longer offends; remove it from designShelfKnown", k))
		}
	}
	return problems
}

func TestDesignShelfAuditOnRepository(t *testing.T) {
	t.Parallel()
	entries, err := readDesignShelf(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatalf("readDesignShelf: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("found no design files under docs/design/")
	}
	for _, p := range auditDesignShelf(entries, designShelfKnown) {
		t.Error(p)
	}
}

func TestDesignShelfAuditFlagsStaleAndDuplicateEntries(t *testing.T) {
	t.Parallel()
	entry := func(path, stage, title string) designShelfEntry {
		return designShelfEntry{Path: path, Stage: stage, Title: title}
	}
	cases := []struct {
		name    string
		entries []designShelfEntry
		known   []string
		want    []string
	}{
		{
			name:    "unlisted GRADUATED file is named",
			entries: []designShelfEntry{entry("docs/design/old.md", "GRADUATED", "Old")},
			want:    []string{"docs/design/old.md fails the design shelf audit: is at stage GRADUATED (stale)"},
		},
		{
			name:    "unlisted SUPERSEDED file is named",
			entries: []designShelfEntry{entry("docs/design/replaced.md", "SUPERSEDED", "Replaced")},
			want:    []string{"docs/design/replaced.md fails the design shelf audit: is at stage SUPERSEDED (stale)"},
		},
		{
			name:    "listed GRADUATED file passes",
			entries: []designShelfEntry{entry("docs/design/old.md", "GRADUATED", "Old")},
			known:   []string{"docs/design/old.md"},
		},
		{
			name: "BUILT design waiting to graduate is not stale",
			entries: []designShelfEntry{
				entry("docs/design/built.md", "BUILT", "Built"),
				entry("docs/design/current.md", "CURRENT", "Current"),
				entry("docs/design/decided.md", "DECIDED", "Decided"),
			},
		},
		{
			name: "two files with the same title are both named",
			entries: []designShelfEntry{
				entry("docs/design/a.md", "BUILT", "Same Title"),
				entry("docs/design/b.md", "DECIDED", "Same Title"),
			},
			want: []string{
				`docs/design/a.md fails the design shelf audit: has the same title "Same Title" as docs/design/b.md`,
				`docs/design/b.md fails the design shelf audit: has the same title "Same Title" as docs/design/a.md`,
			},
		},
		{
			name: "design and companion plan with different titles are not duplicates",
			entries: []designShelfEntry{
				entry("docs/design/thing.md", "BUILT", "Thing"),
				entry("docs/design/thing-plan.md", "BUILT", "Thing plan"),
			},
		},
		{
			name: "stale file that also shares a title reports both reasons",
			entries: []designShelfEntry{
				entry("docs/design/a.md", "SUPERSEDED", "Shared"),
				entry("docs/design/b.md", "DECIDED", "Shared"),
			},
			want: []string{
				`docs/design/a.md fails the design shelf audit: is at stage SUPERSEDED (stale); has the same title "Shared" as docs/design/b.md`,
				`docs/design/b.md fails the design shelf audit: has the same title "Shared" as docs/design/a.md`,
			},
		},
		{
			name:  "known entry that no longer offends fails the audit",
			known: []string{"docs/design/gone.md"},
			entries: []designShelfEntry{
				entry("docs/design/gone.md", "BUILT", "Gone"),
			},
			want: []string{"docs/design/gone.md is on the design shelf known list but no longer offends; remove it from designShelfKnown"},
		},
		{
			name:  "known entry whose file is missing no longer offends",
			known: []string{"docs/design/deleted.md"},
			want:  []string{"docs/design/deleted.md is on the design shelf known list but no longer offends; remove it from designShelfKnown"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := auditDesignShelf(tc.entries, tc.known)
			if strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Fatalf("problems =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

func TestParseDesignShelfEntry(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		data string
		want designShelfEntry
	}{
		{
			name: "quoted title and stage",
			data: "---\ntitle: \"Scope: a design\"\nstage: GRADUATED\n---\n# body\n",
			want: designShelfEntry{Path: "p.md", Title: "Scope: a design", Stage: "GRADUATED"},
		},
		{
			name: "nested keys do not overwrite top-level title or stage",
			data: "---\ntitle: Top\ntags:\n  - stage: SUPERSEDED\n  - title: Nested\nstage: BUILT\n---\n",
			want: designShelfEntry{Path: "p.md", Title: "Top", Stage: "BUILT"},
		},
		{
			name: "CRLF line endings",
			data: "---\r\ntitle: Crlf\r\nstage: DECIDED\r\n---\r\n",
			want: designShelfEntry{Path: "p.md", Title: "Crlf", Stage: "DECIDED"},
		},
		{
			name: "no front matter yields an empty entry",
			data: "# Just a heading\nstage: GRADUATED\n",
			want: designShelfEntry{Path: "p.md"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := parseDesignShelfEntry("p.md", []byte(tc.data))
			if got != tc.want {
				t.Fatalf("parseDesignShelfEntry = %+v, want %+v", got, tc.want)
			}
		})
	}
}
