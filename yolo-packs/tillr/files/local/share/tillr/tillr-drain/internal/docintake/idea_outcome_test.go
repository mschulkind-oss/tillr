package docintake

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestIdeaOutcomeDocLocations(t *testing.T) {
	loc := ideaLocations{dirs: []string{"docs/design/"}, roadmaps: []string{"winnow/roadmap.md", "roadmap.md"}}
	for name, want := range map[string]bool{
		"docs/outcome.md":                  true,
		"docs/design/item.md":              true,
		"docs/roadmap.md":                  true,
		"roadmap.md":                       true,
		"winnow/roadmap.md":                true,
		"winnow/docs/design/item.md":       true,
		"winnow/docs/design/nested/one.md": true,
		"winnow/planning.md":               false,
		"winnow/notes/outcome.md":          false,
		"winnow/outcome.md":                false,
		"other/roadmap.md":                 false,
		"other/docs/design/item.md":        false,
		"tools/readme.md":                  false,
		"design/item.md":                   false,
	} {
		if got := loc.outcomeDoc(name); got != want {
			t.Errorf("outcomeDoc(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestIdeaOutcomeDocIgnoresUnconfiguredRoadmaps(t *testing.T) {
	loc := ideaLocations{dirs: []string{"docs/design/"}}
	for _, name := range []string{"winnow/roadmap.md", "roadmap.md", "winnow/docs/design/item.md"} {
		if loc.outcomeDoc(name) {
			t.Errorf("outcomeDoc(%q) accepted without a configured roadmap", name)
		}
	}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

const ideaOutcomeBlockText = "### Outcome\n\nDone.\n\n<!-- tillr: item id=\"item-result\" paths=\"docs/\" prose=\"2\" from=\"item-request\" -->\n\n- **c1:** Done.\n"

func TestIdeaBlocksAtPinsCommittedNestedOutcomes(t *testing.T) {
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q")
	gitIn(t, dir, "config", "user.email", "t@example.com")
	gitIn(t, dir, "config", "user.name", "t")
	for _, rel := range []string{"winnow/roadmap.md", "docs/base.md"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, rel), []byte("# base\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-qm", "base")
	base := gitIn(t, dir, "rev-parse", "HEAD")
	if err := os.MkdirAll(filepath.Join(dir, "winnow/docs/design"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "winnow/docs/design/outcome.md"), []byte(ideaOutcomeBlockText), 0644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-qm", "outcome")
	head := gitIn(t, dir, "rev-parse", "HEAD")
	// An uncommitted outcome is not pinned by HEAD and must stay invisible.
	if err := os.WriteFile(filepath.Join(dir, "docs/uncommitted.md"), []byte(ideaOutcomeBlockText), 0644); err != nil {
		t.Fatal(err)
	}
	git := func(ctx context.Context, d string, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", d}, args...)...).Output()
		return string(out), err
	}
	ctx := context.Background()
	with := ideaLocations{dirs: []string{"docs/design/"}, roadmaps: []string{"winnow/roadmap.md"}}
	got, err := IdeaBlocksAt(ctx, git, dir, head, "item-request", with)
	if err != nil || !got["item-result"] || len(got) != 1 {
		t.Fatalf("configured nested outcome: got %v err=%v", got, err)
	}
	got, err = IdeaBlocksAt(ctx, git, dir, base, "item-request", with)
	if err != nil || len(got) != 0 {
		t.Fatalf("base carries outcomes: %v err=%v", got, err)
	}
	unconfigured := ideaLocations{dirs: []string{"docs/design/"}}
	got, err = IdeaBlocksAt(ctx, git, dir, head, "item-request", unconfigured)
	if err != nil || len(got) != 0 {
		t.Fatalf("unconfigured subproject accepted: %v err=%v", got, err)
	}
	outside, err := ideaBlocksOutsideAt(ctx, git, dir, head, "item-request", unconfigured)
	if err != nil || len(outside) != 1 || outside[0] != "winnow/docs/design/outcome.md" {
		t.Fatalf("diagnostic did not name the excluded path: %v err=%v", outside, err)
	}
}
