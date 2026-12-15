package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeScopeFixture(t *testing.T, tracked, local string) string {
	t.Helper()
	root := t.TempDir()
	if tracked != "" {
		if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(tracked), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if local != "" {
		dir := filepath.Join(root, ".tillr")
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "local.toml"), []byte(local), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestScopeOwnsParsingAndValidation(t *testing.T) {
	root := writeScopeFixture(t, `[scope]
owns = ["tools/alpha/**", "docs/shared.md"]
`, "")
	s, err := Read(root)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Scope.OwnsSet || len(s.Scope.Owns) != 2 {
		t.Fatalf("Scope = %+v", s.Scope)
	}

	for name, tomlText := range map[string]string{
		"empty": `[scope]
owns = [""]
`,
		"absolute": `[scope]
owns = ["/tools"]
`,
		"dotdot": `[scope]
owns = ["tools/../x"]
`,
		"dot-prefix": `[scope]
owns = ["./tools"]
`,
		"unknown-key": `[scope]
other = ["tools"]
`,
	} {
		t.Run(name, func(t *testing.T) {
			root := writeScopeFixture(t, tomlText, "")
			if _, err := Read(root); err == nil {
				t.Fatal("expected parse refusal")
			}
		})
	}
}

func TestToolProfilesAndResolution(t *testing.T) {
	root := writeScopeFixture(t, `[sync]
roadmaps = ["top.md"]
design_dirs = ["top-design/"]

[scope]
owns = ["top/**"]

[tools.alpha]
roadmaps = ["alpha.md"]
owns = ["tools/alpha/**"]

[tools.beta]
design_dirs = ["docs/beta/"]
owns = []
`, `[sync]
roadmaps = ["local.md"]

[scope]
owns = ["local/**"]
`)
	s, err := Read(root)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := s.ResolveTool("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(resolved.Sync.Roadmaps, ","); got != "local.md" {
		t.Fatalf("roadmaps = %q", got)
	}
	if got := strings.Join(resolved.Scope.Owns, ","); got != "local/**" {
		t.Fatalf("owns = %q", got)
	}

	beta, err := s.ResolveTool("beta")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(beta.Scope.Owns, ","); got != "local/**" {
		t.Fatalf("beta owns = %q", got)
	}
	if _, err := s.ResolveTool("missing"); err == nil || !strings.Contains(err.Error(), "alpha") {
		t.Fatalf("unknown tool error = %v", err)
	}
	if got, err := s.ResolveTool(""); err != nil || strings.Join(got.Sync.Roadmaps, ",") != "local.md" {
		t.Fatalf("empty tool resolution = %+v, %v", got.Sync, err)
	}
}

func TestReadWithoutLandingResolveToolPreservesDefinition(t *testing.T) {
	root := writeScopeFixture(t, "[tools.alpha]\nowns = [\"tools/alpha/**\"]\n", "")
	s, err := ReadWithoutLanding(root, "verify")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := s.ResolveTool("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(resolved.Scope.Owns, ",") != "tools/alpha/**" {
		t.Fatalf("resolved scope = %+v", resolved.Scope)
	}
	root = writeScopeFixture(t, "[trunk]\nbranch = \"other\"\n[tools.alpha]\nowns = []\n", "")
	if _, err := ReadWithoutLanding(root, "verify"); err == nil {
		t.Fatal("expected non-landing restriction")
	}
}

func TestToolProfileOwnsInheritanceOverrideAndClear(t *testing.T) {
	root := writeScopeFixture(t, `[scope]
owns = ["top/**"]
[tools.inherit]
[tools.override]
owns = ["special/**"]
[tools.clear]
owns = []
`, "")
	s, err := Read(root)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"inherit": "top/**", "override": "special/**", "clear": ""} {
		got, err := s.ResolveTool(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(got.Scope.Owns, ",") != want || !got.Scope.OwnsSet {
			t.Errorf("%s scope = %+v, want owns %q and set", name, got.Scope, want)
		}
	}
}

func TestToolProfileRejectsInvalidNamesAndKeys(t *testing.T) {
	for name, input := range map[string]string{
		"invalid-name": "[tools.\"bad name\"]\nowns = []\n",
		"unknown-key":  "[tools.alpha]\nunknown = []\n",
	} {
		t.Run(name, func(t *testing.T) {
			root := writeScopeFixture(t, input, "")
			if _, err := Read(root); err == nil {
				t.Fatal("expected invalid tool profile refusal")
			}
		})
	}
}

func TestScopeMatcherAndOverlap(t *testing.T) {
	cases := map[string]bool{
		"exact":                   MatchScopePath("tools/alpha/README.md", "tools/alpha/README.md"),
		"exact-miss":              !MatchScopePath("tools/alpha/README.md", "tools/alpha/x/README.md"),
		"prefix":                  MatchScopePath("tools/alpha/", "tools/alpha/x/y.go"),
		"star":                    MatchScopePath("tools/*/*.go", "tools/alpha/main.go"),
		"question":                MatchScopePath("tools/alpha/file?.go", "tools/alpha/file1.go"),
		"double-star":             MatchScopePath("docs/alpha/**/*.md", "docs/alpha/x/y.md"),
		"double-star-zero":        MatchScopePath("docs/alpha/**/*.md", "docs/alpha/a.md"),
		"traversal-dotdot":        !MatchScopePath("**", "tools/../secret"),
		"traversal-dot":           !MatchScopePath("**", "tools/./secret"),
		"traversal-empty":         !MatchScopePath("**", "tools//secret"),
		"traversal-git":           !MatchScopePath("**", ".git/config"),
		"trailing-slash-file":     MatchScopePath("dir/", "dir/a"),
		"trailing-slash-nested":   MatchScopePath("dir/", "dir/a/b"),
		"trailing-slash-not-bare": !MatchScopePath("tools/*/", "tools/alpha"),
		"trailing-slash-wildcard": MatchScopePath("tools/*/", "tools/alpha/main.go"),
		"trailing-path":           !MatchScopePath("**", "tools/a/"),
	}
	for name, ok := range cases {
		if !ok {
			t.Errorf("matcher case %s failed", name)
		}
	}

	if _, _, ok := ScopeSetsOverlap([]string{"tools/alpha/**"}, []string{"tools/beta/**"}); ok {
		t.Error("disjoint siblings overlap")
	}
	if _, _, ok := ScopeSetsOverlap([]string{"tools/alpha/"}, []string{"tools/alpha/**"}); !ok {
		t.Error("nested prefixes should overlap")
	}
	if _, _, ok := ScopeSetsOverlap([]string{"tools/*/*.go"}, []string{"tools/alpha/**"}); !ok {
		t.Error("wildcards should overlap")
	}
	if _, _, ok := ScopeSetsOverlap([]string{"tools/a*/*.go"}, []string{"tools/b*/*.go"}); ok {
		t.Error("disjoint wildcard prefixes should not overlap")
	}
	for _, pair := range [][2]string{
		{"foo_*.go", "*_bar.go"}, {"?z.go", "y?.go"}, {"v[3-5]*", "*4.go"},
	} {
		if !ScopePatternsOverlap(pair[0], pair[1]) || !ScopePatternsOverlap(pair[1], pair[0]) {
			t.Errorf("expected symmetric overlap: %q / %q", pair[0], pair[1])
		}
	}
	if ScopePatternsOverlap("?????", "[a-z]") {
		t.Error("different segment lengths should not overlap")
	}
	if ScopePatternsOverlap("[a-c]", "[d-f]") {
		t.Error("disjoint character classes should not overlap")
	}
	if !ScopePatternsOverlap("v[3-5]*", "*4.go") {
		t.Error("overlapping character class and wildcard should overlap")
	}
	if ScopePatternsOverlap("**/left", "**/right") {
		t.Error("disjoint ** patterns should not overlap")
	}
	if ScopePatternsOverlap("**/a", "**/b") {
		t.Error("disjoint ** tails should not overlap")
	}
	if !ScopePatternsOverlap("**/same", "**/same") {
		t.Error("equal ** patterns should overlap")
	}
	if !ScopePatternsOverlap("*a*a*a*a*a*a*a*a*", "*a*a*a*a*a*a*a*a*") {
		t.Error("many stars should overlap without expansion")
	}
}

func TestEmptyLocalScopePreservesInheritedOwns(t *testing.T) {
	root := writeScopeFixture(t, "[scope]\nowns = [\"tracked/**\"]\n", "[scope]\n")
	s, err := ReadWithOverlay(root)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(s.Scope.Owns, ",") != "tracked/**" {
		t.Fatalf("scope = %+v", s.Scope)
	}
}

func TestScopeLocalOverlayRejectsTrunkTables(t *testing.T) {
	root := writeScopeFixture(t, `[scope]
owns = ["tools/alpha/**"]
`, `[gate]
checks_dir = "tools/gate/checks"
`)
	if _, err := ReadWithOverlay(root); err == nil {
		t.Fatal("expected local gate refusal")
	}
}
