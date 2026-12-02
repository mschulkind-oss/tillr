package boundary

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestNormalizeWritePaths(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := NormalizeWritePaths(root, []string{"a/./b.go", "c.go", "a//b.go", "dir/x.go"})
	if err != nil || !slices.Equal(got, []string{"a/b.go", "c.go", "dir/x.go"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, bad := range []string{"", ".", "..", "/a", "a/", "../a", "a/../../b", "a/*.go", "a?", "a[1]", "dir"} {
		if got, err := NormalizeWritePaths(root, []string{"ok.go", bad}); err == nil {
			t.Errorf("%q accepted: %v", bad, got)
		}
	}
}

func TestClaimCompanionPaths(t *testing.T) {
	t.Parallel()
	const m = "yolo-packs/tillr/files/local/share/tillr/"
	cases := map[string][]string{
		"tools/tillr-drain/a.go":                  {"tools/tillr-drain/a.go", m + "tillr-drain/a.go"},
		m + "tillr-drain/a.go":                    {m + "tillr-drain/a.go", "tools/tillr-drain/a.go"},
		"tools/tillr-loop/x.sh":                   {"tools/tillr-loop/x.sh", m + "tillr-loop/x.sh"},
		"config/tillr/workflows/w.json":           {"config/tillr/workflows/w.json", m + "workflows/w.json"},
		m + "workflows/w.json":                    {m + "workflows/w.json", "config/tillr/workflows/w.json"},
		"tools/tillr-loop/README.md":              {"tools/tillr-loop/README.md"},
		"tools/tillr-drain/README.md":             {"tools/tillr-drain/README.md"},
		"tools/tillr/buildstamp/support-revision": {"tools/tillr/buildstamp/support-revision"},
		"tools/tillr-view/web/dist/index.html":    {"tools/tillr-view/web/dist/index.html"},
		"tools/tillr-view/web/dist-source-digest": {"tools/tillr-view/web/dist-source-digest"},
		"tools/tillr-drain/SKILL.md":              {"tools/tillr-drain/SKILL.md"},
		"tools/tillr-drain/tillrdocs/a.md":        {"tools/tillr-drain/tillrdocs/a.md"},
		"docs/x.md":                               {"docs/x.md"},
	}
	for in, want := range cases {
		got := ClaimCompanionPaths([]string{in})
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %v want %v", in, got, want)
		}
		if again := ClaimCompanionPaths(got); !slices.Equal(again, got) {
			t.Errorf("%s: not idempotent: %v", in, again)
		}
	}
}
