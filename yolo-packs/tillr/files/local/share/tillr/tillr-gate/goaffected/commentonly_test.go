package goaffected_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
)

func TestCommentOnlyGoSource(t *testing.T) {
	base := `package p

import "strings"

// Doc links to [strings.Builder].
func F(s string) string {
	return strings.ToUpper(s) // trailing note
}
`
	cases := []struct {
		name string
		tip  string
		want bool
	}{
		{
			name: "doc link edit keeps lines",
			tip: `package p

import "strings"

// Doc links to [strings.Reader] instead.
func F(s string) string {
	return strings.ToUpper(s) // trailing note, reworded
}
`,
			want: true,
		},
		{
			name: "comment line added shifts lines",
			tip: `package p

import "strings"

// Doc links to [strings.Builder].
// Second line.
func F(s string) string {
	return strings.ToUpper(s) // trailing note
}
`,
			want: false,
		},
		{
			name: "string literal changed",
			tip: `package p

import "strings"

// Doc links to [strings.Builder].
func F(s string) string {
	return strings.ToUpper(s + "x") // trailing note
}
`,
			want: false,
		},
		{
			name: "build constraint added",
			tip: `//go:build linux

package p

import "strings"

// Doc links to [strings.Builder].
func F(s string) string {
	return strings.ToUpper(s) // trailing note
}
`,
			want: false,
		},
		{
			name: "go directive comment edited",
			tip: `package p

import "strings"

//go:noinline
func F(s string) string {
	return strings.ToUpper(s) // trailing note
}
`,
			want: false,
		},
		{
			name: "plus build constraint comment",
			tip: `package p

import "strings"

// +build linux

func F(s string) string {
	return strings.ToUpper(s) // trailing note
}
`,
			want: false,
		},
		{
			name: "block comment gains newline",
			tip: `package p

import "strings"

// Doc links to [strings.Builder].
func F(s string) string {
	return strings.ToUpper(s) /* trailing
	note */
}
`,
			want: false,
		},
		{
			name: "whitespace outside comments changed",
			tip: `package p

import "strings"

// Doc links to [strings.Builder].
func F(s string) string {
	return strings.ToUpper(s)  // trailing note
}
`,
			want: false,
		},
		{
			name: "unparseable tip",
			tip: `package p

// Doc links to [strings.Builder].
func F(s string) string {
	return strings.ToUpper(s // trailing note
}
`,
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := goaffected.CommentOnlyGoSource([]byte(base), []byte(tc.tip)); got != tc.want {
				t.Fatalf("CommentOnlyGoSource = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCommentOnlyGoSourceCgoPreambleIsNotInert(t *testing.T) {
	base := "package p\n\n// #include <stdio.h>\nimport \"C\"\n\nfunc F() {}\n"
	tip := "package p\n\n// #include <stdlib.h>\nimport \"C\"\n\nfunc F() {}\n"
	if goaffected.CommentOnlyGoSource([]byte(base), []byte(tip)) {
		t.Fatal("cgo preamble edit must not be treated as comment-only")
	}
}

func TestCommentOnlyGoSourceRawStringCgoImportIsNotInert(t *testing.T) {
	base := "package p\n\n// #include <stdio.h>\nimport `C`\n\nfunc F() {}\n"
	tip := "package p\n\n// #include <stdlib.h>\nimport `C`\n\nfunc F() {}\n"
	if goaffected.CommentOnlyGoSource([]byte(base), []byte(tip)) {
		t.Fatal("cgo preamble edit under a raw-string cgo import must not be treated as comment-only")
	}
}

func TestCommentOnlyGoChangesUsesGitRevisions(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	write := func(name, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.go", "package a\n\n// old note\nfunc A() int { return 1 }\n")
	write("b.go", "package b\n\nfunc B() int { return 2 }\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-q", "-m", "base")
	write("a.go", "package a\n\n// new note\nfunc A() int { return 1 }\n")
	write("b.go", "package b\n\n// added note\nfunc B() int { return 2 }\n")
	write("c.md", "docs\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-q", "-m", "tip")

	got := goaffected.CommentOnlyGoChanges(dir, "HEAD~1", "HEAD", []string{"a.go", "b.go", "c.md", "missing.go"})
	if !got["a.go"] {
		t.Fatalf("a.go comment-only edit not recognized: %v", got)
	}
	if got["b.go"] {
		t.Fatalf("b.go shifts lines and must not be comment-only: %v", got)
	}
	if got["c.md"] || got["missing.go"] {
		t.Fatalf("non-Go or unreadable paths must not be comment-only: %v", got)
	}
}

func TestCommentOnlyEditSkipsPackageFanout(t *testing.T) {
	root := repoRoot(t)
	graph := getRootGraph(t)
	const changed = "tools/tillr-store/main.go"
	selected := func(opts goaffected.SelectOptions) map[string]bool {
		t.Helper()
		opts.Graph = graph
		opts.Edges = map[string]goaffected.EdgeSpec{}
		sel, err := goaffected.SelectAffectedPackagesWithOptions(root, []string{changed}, opts)
		if err != nil {
			t.Fatalf("SelectAffectedPackagesWithOptions: %v", err)
		}
		m := make(map[string]bool, len(sel.Selected))
		for _, p := range sel.Selected {
			m[p.ImportPath] = true
		}
		return m
	}
	const owner = "github.com/mschulkind-oss/tillr-store"
	if got := selected(goaffected.SelectOptions{}); !got[owner] {
		t.Fatalf("a code change to %s must select %s, got %v", changed, owner, got)
	}
	if got := selected(goaffected.SelectOptions{CommentOnly: map[string]bool{changed: true}}); got[owner] {
		t.Fatalf("a comment-only change to %s must not select %s, got %v", changed, owner, got)
	}
}
