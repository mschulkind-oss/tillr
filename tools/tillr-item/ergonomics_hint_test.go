package main_test

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// sync --help must describe roadmap/design-doc mirroring in plain Markdown and never
// advertise the retired <!-- tillr: item ... --> HTML-comment directive.
func TestSyncHelpOmitsRetiredItemCommentDirective(t *testing.T) {
	code, out := run(t, "sync", "--help")
	if code != 0 {
		t.Fatalf("sync --help exited %d: %s", code, out)
	}
	if regexp.MustCompile(`<!--\s*tillr:\s*item`).Match(out) || bytes.Contains(out, []byte("<!--")) {
		t.Fatalf("sync --help must not show HTML item comments:\n%s", out)
	}
	for _, want := range []string{"[sync]", "roadmaps", "--roadmap"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("sync --help missing %q:\n%s", want, out)
		}
	}
}

func TestSyncHelpOmitsItemBlockOutsideSync(t *testing.T) {
	code, out := run(t, "idea", "--help")
	if code != 0 {
		t.Fatalf("idea --help exited %d: %s", code, out)
	}
	if regexp.MustCompile(`<!--\s*tillr:\s*item`).Match(out) {
		t.Fatalf("idea --help shows an item directive it does not read:\n%s", out)
	}
}

func TestIdeaHelpNamesTheIntakeTable(t *testing.T) {
	code, out := run(t, "idea", "--help")
	if code != 0 {
		t.Fatalf("idea --help exited %d: %s", code, out)
	}
	for _, want := range []string{"[intake]", `dir = "docs/ideas"`, `paths = ["docs/design/"`, "[sync] roadmaps", "queue short"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("idea --help missing %q:\n%s", want, out)
		}
	}
}

func TestIdeaRefusalNamesTheIntakeTable(t *testing.T) {
	root, path, _ := ideaFixture(t)
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	code, out := ideaRun(t, []byte("An unconfigured idea"), "--root", root, "--store", path, "--to", "first")
	if code == 0 || !bytes.Contains(out, []byte("intake-not-configured")) || !bytes.Contains(out, []byte(`dir = \"docs/ideas\"`)) {
		t.Fatalf("%d %s", code, out)
	}
}

func TestIdeaConfiguredSaveAsksForNoIntakeTable(t *testing.T) {
	root, path, _ := ideaFixture(t)
	code, out := ideaRun(t, []byte("A configured idea"), "--root", root, "--store", path, "--to", "first")
	if code != 0 || bytes.Contains(out, []byte("[intake]")) {
		t.Fatalf("%d %s", code, out)
	}
}
