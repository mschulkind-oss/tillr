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
	astro := filepath.Join("site", "src", "pages", "house", "rooms", "[slug].astro")
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(astro)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, astro), []byte("---\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := NormalizeWritePaths(root, []string{"a/./b.go", "c.go", "a//b.go", "dir/x.go", astro})
	if err != nil || !slices.Equal(got, []string{"a/b.go", "c.go", "dir/x.go", "site/src/pages/house/rooms/[slug].astro"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, bad := range []string{"", ".", "..", "/a", "a/", "../a", "a/../../b", "a/*.go", "a?", "a[1]", "dir"} {
		if got, err := NormalizeWritePaths(root, []string{"ok.go", bad}); err == nil {
			t.Errorf("%q accepted: %v", bad, got)
		}
	}
}

func TestPrincipleZeroRoadmaps(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[sync]\nroadmaps = [\"docs/alpha/roadmap.md\", \"docs/beta/roadmap.md\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := PrincipleZeroRoadmaps(root)
	want := []string{"docs/alpha/roadmap.md", "docs/beta/roadmap.md"}
	if !slices.Equal(got, want) {
		t.Fatalf("configured roadmaps = %v, want %v", got, want)
	}
	if gotDefault := PrincipleZeroRoadmaps(t.TempDir()); gotDefault != nil {
		t.Fatalf("unconfigured roadmaps = %v, want nil", gotDefault)
	}
	if gotEmpty := PrincipleZeroRoadmaps(""); gotEmpty != nil {
		t.Fatalf("empty root roadmaps = %v, want nil", gotEmpty)
	}
	empty := t.TempDir()
	if err := os.WriteFile(filepath.Join(empty, ".tillr.toml"), []byte("[sync]\nroadmaps = []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if gotEmpty := PrincipleZeroRoadmaps(empty); gotEmpty != nil {
		t.Fatalf("empty configured roadmaps = %v, want nil", gotEmpty)
	}
	got[0] = "mutated"
	if again := PrincipleZeroRoadmaps(root); !slices.Equal(again, want) {
		t.Fatalf("configured roadmaps shared storage: %v, want %v", again, want)
	}
}

func TestPrincipleZeroWritePaths(t *testing.T) {
	t.Parallel()
	got := PrincipleZeroWritePaths([]string{"tools/x.go"}, []string{"docs/alpha/roadmap.md", "docs/beta/roadmap.md"})
	want := []string{"tools/x.go", "docs/design/", "docs/alpha/roadmap.md", "docs/beta/roadmap.md"}
	if !slices.Equal(got, want) {
		t.Fatalf("promoted write paths = %v, want %v", got, want)
	}

	gotDefault := PrincipleZeroWritePaths(nil, nil)
	wantDefault := []string{"docs/design/"}
	if !slices.Equal(gotDefault, wantDefault) {
		t.Fatalf("default promoted write paths = %v, want %v", gotDefault, wantDefault)
	}

	gotTrimmed := PrincipleZeroWritePaths([]string{" ", " .. ", " /tmp/x.go ", " tools/x.go "}, []string{"", " .. ", " /tmp/roadmap.md", " docs/custom/roadmap.md "})
	wantTrimmed := []string{"tools/x.go", "docs/design/", "docs/custom/roadmap.md"}
	if !slices.Equal(gotTrimmed, wantTrimmed) {
		t.Fatalf("trimmed/rejected promoted write paths = %v, want %v", gotTrimmed, wantTrimmed)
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
