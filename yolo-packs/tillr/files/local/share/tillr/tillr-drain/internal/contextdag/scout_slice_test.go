package contextdag

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestScoutSlicePersistAndLoad(t *testing.T) {
	repoRoot, baseSHA, headSHA := initFactCheckGitRepo(t)
	st := NewStore(repoRoot)

	scoutReport := `## Findings
- Verified ` + "`tools/tillr-drain/main.go:1-2`" + ` defining ` + "`main`" + `.
- Checked ` + "`docs/reference/operating-rulings.md#L3`" + ` for ` + "`RulingA`" + `.
`
	slice := ExtractScoutSlice("item-pc6-test", "run-scout-1", baseSHA, scoutReport)
	if len(slice.Files) != 2 {
		t.Fatalf("extracted files = %+v, want 2", slice.Files)
	}
	if _, err := SaveScoutSlice(st, slice); err != nil {
		t.Fatalf("SaveScoutSlice: %v", err)
	}

	// Same base_sha -> fresh
	rendered, fresh, err := LoadScoutSliceForBrief(context.Background(), st, "item-pc6-test", baseSHA)
	if err != nil {
		t.Fatalf("LoadScoutSliceForBrief(baseSHA): %v", err)
	}
	if !fresh {
		t.Fatalf("expected fresh=true at baseSHA")
	}
	for _, want := range []string{"tools/tillr-drain/main.go", "L1-2", "`main`", "docs/reference/operating-rulings.md"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered missing %q:\n%s", want, rendered)
		}
	}

	// HeadSHA changed tools/tillr-drain/main.go -> stale with note
	renderedStale, freshStale, err := LoadScoutSliceForBrief(context.Background(), st, "item-pc6-test", headSHA)
	if err != nil {
		t.Fatalf("LoadScoutSliceForBrief(headSHA): %v", err)
	}
	if freshStale {
		t.Fatalf("expected fresh=false when scouted file changed between %s and %s", baseSHA, headSHA)
	}
	if !strings.Contains(renderedStale, "scouted files changed since") || !strings.Contains(renderedStale, "tools/tillr-drain/main.go") {
		t.Fatalf("expected staleness note for changed file:\n%s", renderedStale)
	}

	// Unrelated commit on another file -> fresh
	if err := os.WriteFile(filepath.Join(repoRoot, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "README.md"}, {"commit", "-m", "readme"}} {
		c := exec.Command("git", append([]string{"-C", repoRoot}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
}
