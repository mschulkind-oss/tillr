package pathclaims

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestPieceWriteScopeClaim(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	piece := Declared{Kind: "repo", WritePaths: []string{"tools/other.go"}, NodeScope: []string{"tools/tillr/a.go", "docs/", "tools/*.go", "docs"}}
	if got, want := DeclaredPaths(root, piece), []string{"tools/tillr/a.go", "yolo-packs/tillr/files/local/share/tillr/tillr/a.go"}; !slices.Equal(got, want) {
		t.Fatalf("a piece claims its exact write_scope files only: %v, want %v", got, want)
	}
	if got := DeclaredPaths(root, Declared{Kind: "repo", WritePaths: []string{"x.go", "../bad"}}); got != nil {
		t.Fatalf("a bad declaration claims nothing, not a refusal: %v", got)
	}
	if got := DeclaredPaths(root, Declared{Kind: "repo", WritePaths: []string{"x.go"}}); !slices.Equal(got, []string{"x.go"}) {
		t.Fatalf("repo write_paths claim = %v", got)
	}
	if got := DeclaredPaths(root, Declared{Kind: "both", ForkActive: true, WritePaths: []string{"x.go"}}); got != nil {
		t.Fatalf("the fork half claims no repository file: %v", got)
	}
	if got := DeclaredPaths(root, Declared{Kind: "both", WritePaths: []string{"x.go"}}); !slices.Equal(got, []string{"x.go"}) {
		t.Fatalf("the repository half of a both delivery claims write_paths: %v", got)
	}
}
