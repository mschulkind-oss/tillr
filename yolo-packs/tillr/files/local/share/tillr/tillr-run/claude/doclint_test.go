package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// docLintRepo commits baseFiles on main, then commits headFiles on a branch and
// returns the base and head SHAs. A nil value in headFiles deletes that path.
func docLintRepo(t *testing.T, baseFiles, headFiles map[string]string) (dir, base, head string) {
	t.Helper()
	dir = t.TempDir()
	movedBaseGit(t, dir, "init", "-q", "-b", "main")
	writeDocLintFiles(t, dir, baseFiles)
	movedBaseGit(t, dir, "add", "-A")
	movedBaseGit(t, dir, "commit", "-q", "-m", "base")
	base = movedBaseGit(t, dir, "rev-parse", "HEAD")
	movedBaseGit(t, dir, "checkout", "-q", "-b", "worker")
	writeDocLintFiles(t, dir, headFiles)
	movedBaseGit(t, dir, "add", "-A")
	movedBaseGit(t, dir, "commit", "-q", "-m", "head")
	head = movedBaseGit(t, dir, "rev-parse", "HEAD")
	return dir, base, head
}

func writeDocLintFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDocLintPassesCleanMarkdown(t *testing.T) {
	dir, base, head := docLintRepo(t,
		map[string]string{"docs/a.md": "# A\n"},
		map[string]string{"docs/a.md": "# A\n\nThe run passed; see the gate verdict above.\n"},
	)
	got, err := docLintRefusal(dir, base, head)
	if err != nil || got != "" {
		t.Fatalf("clean markdown: refusal=%q err=%v, want no refusal", got, err)
	}
}

func TestDocLintRefusesScratchCitationInModifiedMarkdown(t *testing.T) {
	dir, base, head := docLintRepo(t,
		map[string]string{"docs/a.md": "# A\n"},
		map[string]string{"docs/a.md": "# A\n\nSee .yolo/durable/runs/x.log for the result.\n"},
	)
	got, err := docLintRefusal(dir, base, head)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"docs/a.md:3:", "See .yolo/durable/runs/x.log for the result."} {
		if !strings.Contains(got, want) {
			t.Fatalf("refusal missing %q:\n%s", want, got)
		}
	}
}

func TestDocLintRefusesLetterSuffixSectionSign(t *testing.T) {
	dir, base, head := docLintRepo(t,
		map[string]string{"docs/a.md": "# A\n"},
		map[string]string{"docs/a.md": "# A\n\nSee §12a for the rule.\n"},
	)
	got, err := docLintRefusal(dir, base, head)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "docs/a.md:3:") || !strings.Contains(got, "§12a") {
		t.Fatalf("refusal does not name the section-sign line:\n%s", got)
	}
}

func TestDocLintAllowsFencedExamples(t *testing.T) {
	body := "# A\n\n```text\n$YOLO_DURABLE_DIR/runs/x.log\n§12a\n```\n\n~~~sh\nls .yolo/durable\n~~~\n"
	dir, base, head := docLintRepo(t,
		map[string]string{"docs/a.md": "# A\n"},
		map[string]string{"docs/a.md": body},
	)
	got, err := docLintRefusal(dir, base, head)
	if err != nil || got != "" {
		t.Fatalf("fenced examples: refusal=%q err=%v, want no refusal", got, err)
	}
}

func TestDocLintIgnoresPreexistingLines(t *testing.T) {
	dir, base, head := docLintRepo(t,
		map[string]string{"docs/a.md": "# A\n\nOld note at .yolo/durable/old.log.\n"},
		map[string]string{"docs/a.md": "# A\n\nOld note at .yolo/durable/old.log.\n\nNew clean prose.\n"},
	)
	got, err := docLintRefusal(dir, base, head)
	if err != nil || got != "" {
		t.Fatalf("pre-existing line: refusal=%q err=%v, want no refusal", got, err)
	}
}

func TestDocLintSkipsNonMarkdownChanges(t *testing.T) {
	dir, base, head := docLintRepo(t,
		map[string]string{"notes.txt": "x\n"},
		map[string]string{"notes.txt": "x\nSee .yolo/durable/runs/x.log and §12a.\n", "main.go": "// .yolo/durable\n"},
	)
	got, err := docLintRefusal(dir, base, head)
	if err != nil || got != "" {
		t.Fatalf("non-markdown: refusal=%q err=%v, want no refusal", got, err)
	}
}
