package pathclaims

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestStaticDocClaimDesignAndDocsSeats(t *testing.T) {
	t.Parallel()
	got := StaticDocPaths(StaticDoc{Seat: "design", DesignDoc: "docs/design/a.md", BodyRef: "docs/design/a-plan.md#task-s1", Allowed: []string{"docs/design/b.md", "docs/design/", "tools/*.md", "main.go"}})
	want := []string{"docs/design/a.md", "docs/design/a-plan.md", "docs/design/b.md"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestStaticDocClaimBuildClaimsNoCompanionDocument(t *testing.T) {
	t.Parallel()
	for _, seat := range []string{"", "build", "tricky"} {
		got := StaticDocPaths(StaticDoc{Seat: seat, DesignDoc: "docs/design/a.md", BodyRef: "docs/design/a-plan.md#task-s1", Allowed: []string{"docs/design/a-plan.md"}})
		if len(got) != 0 {
			t.Fatalf("seat %q claimed %v", seat, got)
		}
	}
}

func TestStaticDocClaimMirroredDesignWithoutComments(t *testing.T) {
	t.Parallel()
	got := StaticDocPaths(StaticDoc{Seat: "plan", DocumentIntake: true, MirroredDesign: true, DesignDoc: "docs/design/a.md", BodyRef: "docs/design/a.md#x"})
	if want := []string{"docs/design/a.md", "docs/design/a-plan.md"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestConflictDesignClaimJoinsBodyDesignDocAndTrackedMatches(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "docs"), 0o755)
	os.WriteFile(filepath.Join(root, "docs/real.md"), []byte("x"), 0o644)
	got := ConflictDocPaths(root, "docs/a.md#blk", "docs/b.md", []string{"docs/real.md", "docs/missing.md", "docs/a.md"})
	if want := []string{"docs/a.md", "docs/b.md", "docs/real.md"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestTrunkOverlapsExactPath(t *testing.T) {
	t.Parallel()
	if TrunkOverlaps("", "", "x", []string{"a"}) || TrunkOverlaps("", "a", "b", nil) {
		t.Fatal("empty input reported an overlap")
	}
}
