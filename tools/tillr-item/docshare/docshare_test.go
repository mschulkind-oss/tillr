package docshare_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr-item/docshare"
)

func TestDeclarationComparisonSharesDirectiveGrammar(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		declared   bool
	}{
		{"plain", `<!-- tillr: item id="item-a" paths="docs/" -->`, true},
		{"single quotes", `<!-- tillr: item id='item-a' paths='docs/' -->`, true},
		{"multiline", "<!-- tillr: item\n id=\"item-a\"\n paths=\"docs/\" -->", true},
		{"unknown attribute", `<!-- tillr: item unknown="value" id="item-a" -->`, true},
		{"partial malformed", `<!-- tillr: item id="item-a" not-an-attribute -->`, true},
		{"malformed before id", `<!-- tillr: item not-an-attribute id="item-a" -->`, false},
		{"duplicate first wins", `<!-- tillr: item id="item-other" id="item-a" -->`, false},
		{"unclosed", `<!-- tillr: item id="item-a"`, false},
		{"inline", `Text <!-- tillr: item id="item-a" -->`, false},
		{"fenced", "```md\n<!-- tillr: item id=\"item-a\" -->\n```", false},
		{"longer fence", "~~~~\n~~~\n<!-- tillr: item id=\"item-a\" -->\n~~~~", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fed, missing := docshare.Sharing([]docshare.Document{{Path: "docs/request.md", Content: []byte(tc.body)}}, map[string]string{"item-a": "in-queue"})
			if fed != tc.declared || (len(missing) == 0) != tc.declared {
				t.Fatalf("fed=%v missing=%v", fed, missing)
			}
		})
	}
}

func TestSharingIncludesTerminalDeclarationsButExcludesTerminalResidue(t *testing.T) {
	docs := []docshare.Document{{Path: "docs/request.md", Content: []byte(`<!-- tillr: item id="item-done" -->`)}}
	states := map[string]string{"item-done": "closed", "item-missing": "in-queue", "item-landed": "landed", "item-abandoned": "abandoned", "item-deleted": "deleted", "item-resolved": "resolved-elsewhere", "item-comments-doc-1": "in-queue"}
	fed, missing := docshare.Sharing(docs, states)
	if !fed || !reflect.DeepEqual(missing, []string{"item-missing"}) {
		t.Fatalf("fed=%v missing=%v", fed, missing)
	}
	fed, missing = docshare.Sharing(nil, states)
	if fed || !reflect.DeepEqual(missing, []string{"item-missing"}) {
		t.Fatalf("document-free fed=%v missing=%v", fed, missing)
	}
}

func TestInDesignDir(t *testing.T) {
	cases := []struct {
		target string
		dirs   []string
		want   bool
	}{
		{"docs/design/a.md", []string{"docs/design/"}, true},
		{"docs/design/sub/a.md", []string{"docs/design"}, true},
		{"docs/design-other/a.md", []string{"docs/design"}, false},
		{"tools/alpha/docs/design/a.md", []string{"tools/*/docs/design"}, true},
		{"tools/alpha/docs/design/nested/a.md", []string{"tools/*/docs/design/"}, true},
		{"tools/a/b/docs/design/c.md", []string{"tools/*/docs/design"}, false},
		{"tools/a/b/docs/design/c.md", []string{"tools/**/docs/design"}, true},
		{"tools/docs/design/c.md", []string{"tools/**/docs/design"}, true},
		{"tools/alpha/docs/other/a.md", []string{"tools/*/docs/design"}, false},
		{"tools/alpha/docs/design.md", []string{"tools/*/docs/design"}, false},
		{"tools/alpha/docs/design/a.md", []string{"docs/design", "tools/alpha/docs/design"}, true},
		{"tools/beta/docs/design/a.md", []string{"docs/design", "tools/alpha/docs/design"}, false},
	}
	for _, tc := range cases {
		if got := docshare.InDesignDir(tc.target, tc.dirs); got != tc.want {
			t.Errorf("InDesignDir(%q, %v) = %v, want %v", tc.target, tc.dirs, got, tc.want)
		}
	}
}

func TestReadTrackedForDirs(t *testing.T) {
	initRepo := func(t *testing.T, files map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		run := func(args ...string) {
			cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		run("init", "-q")
		run("config", "user.name", "Test")
		run("config", "user.email", "test@example.com")
		for rel, content := range files {
			full := filepath.Join(dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		run("add", ".")
		run("commit", "-qm", "init")
		return dir
	}

	// Monorepo with both root docs/ and tools/*/docs/design/.
	repo := initRepo(t, map[string]string{
		"docs/design/root.md":               "# Root\n",
		"tools/alpha/docs/design/a.md":      "# Alpha\n",
		"tools/beta/docs/design/sub/b.md":   "# Beta\n",
		"tools/alpha/notes.md":              "# Notes\n",
		"tools/alpha/docs/other/ignored.md": "# Ignored\n",
	})

	// Default (nil extraDirs) only scans docs/.
	defDocs, err := docshare.ReadTrackedForDirs(repo, nil)
	if err != nil {
		t.Fatal(err)
	}
	var defPaths []string
	for _, d := range defDocs {
		defPaths = append(defPaths, d.Path)
	}
	if !reflect.DeepEqual(defPaths, []string{"docs/design/root.md"}) {
		t.Fatalf("default paths = %v, want [docs/design/root.md]", defPaths)
	}

	// Glob extraDirs scans matching monorepo design dirs in addition to docs/.
	globDocs, err := docshare.ReadTrackedForDirs(repo, []string{"docs/design", "tools/*/docs/design"})
	if err != nil {
		t.Fatal(err)
	}
	var globPaths []string
	for _, d := range globDocs {
		globPaths = append(globPaths, d.Path)
	}
	wantGlob := []string{
		"docs/design/root.md",
		"tools/alpha/docs/design/a.md",
		"tools/beta/docs/design/sub/b.md",
	}
	if !reflect.DeepEqual(globPaths, wantGlob) {
		t.Fatalf("glob paths = %v, want %v", globPaths, wantGlob)
	}

	// Monorepo without a root docs/ directory still scans configured design_dirs.
	noRootDocs := initRepo(t, map[string]string{
		"tools/alpha/docs/design/only.md": "# Only\n",
		"README.md":                       "# Readme\n",
	})
	docs, err := docshare.ReadTrackedForDirs(noRootDocs, []string{"tools/*/docs/design"})
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0].Path != "tools/alpha/docs/design/only.md" {
		t.Fatalf("no-root-docs paths = %+v, want [tools/alpha/docs/design/only.md]", docs)
	}
}
