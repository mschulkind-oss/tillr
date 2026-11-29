package settings

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeReviewSettings(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestReviewSettingsDefaultsWhenAbsent(t *testing.T) {
	s, err := Read(writeReviewSettings(t, "[prose]\nrewrite = true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Review.InScope) != 0 || len(s.Review.OutOfScope) != 0 {
		t.Fatalf("review = %+v, want empty scope", s.Review)
	}
	if got := s.ComplianceRulebookDir(); got != "config/tillr/compliance" {
		t.Fatalf("compliance dir = %q", got)
	}
	if !s.Review.InLandingScope("anything/at/all.go") {
		t.Fatal("omitted in_scope must default to in-scope")
	}
}

func TestReviewSettingsReadsTable(t *testing.T) {
	s, err := Read(writeReviewSettings(t, `[review]
in_scope = ["tools/tillr/", "forks/pi/**/*.ts"]
out_of_scope = ["tools/tillr/testdata"]
compliance_dir = "policy/compliance/"
`))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"tools/tillr/", "forks/pi/**/*.ts"}; !reflect.DeepEqual(s.Review.InScope, want) {
		t.Fatalf("in_scope = %v", s.Review.InScope)
	}
	if got := s.ComplianceRulebookDir(); got != "policy/compliance" {
		t.Fatalf("compliance dir = %q", got)
	}
	for p, want := range map[string]bool{
		"tools/tillr/settings/settings.go": true,
		"tools/tillr/testdata/x.go":        false,
		"forks/pi/ext/a/index.ts":          true,
		"forks/pi/ext/a/index.js":          false,
		"personal/dotfiles/zshrc":          false,
	} {
		if got := s.Review.InLandingScope(p); got != want {
			t.Errorf("InLandingScope(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestReviewSettingsRefusesInvalid(t *testing.T) {
	for name, body := range map[string]string{
		"dotdot":       "[review]\nin_scope = [\"../x\"]\n",
		"inner dotdot": "[review]\nout_of_scope = [\"a/../b\"]\n",
		"git":          "[review]\nin_scope = [\".git/hooks\"]\n",
		"absolute":     "[review]\nin_scope = [\"/etc\"]\n",
		"bad glob":     "[review]\nin_scope = [\"tools/[a\"]\n",
		"empty":        "[review]\nin_scope = [\"\"]\n",
		"not array":    "[review]\nin_scope = \"tools/\"\n",
		"not strings":  "[review]\nin_scope = [1]\n",
		"dir escape":   "[review]\ncompliance_dir = \"../x\"\n",
		"dir git":      "[review]\ncompliance_dir = \".git/x\"\n",
		"dir absolute": "[review]\ncompliance_dir = \"/x\"\n",
		"dir not str":  "[review]\ncompliance_dir = 3\n",
		"unknown key":  "[review]\nwhat = 1\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Read(writeReviewSettings(t, body))
			if err == nil || !strings.Contains(err.Error(), "review") {
				t.Fatalf("err = %v, want a refusal naming review", err)
			}
		})
	}
}

func TestReviewMatchPath(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          bool
	}{
		{"docs/design/*-plan.md", "docs/design/x-plan.md", true},
		{"docs/design/*-plan.md", "docs/design/sub/x-plan.md", false},
		{"**/roadmap.md", "roadmap.md", true},
		{"**/roadmap.md", "docs/tillr/roadmap.md", true},
		{"docs/**/*.md", "docs/a/b/c.md", true},
		{"docs/**/*.md", "docs/c.md", true},
		{"docs/**/*.md", "other/c.md", false},
		{"AGENTS.md", "AGENTS.md", true},
		{"config/tillr", "config/tillr/x/y.json", true},
		{"config/tillr", "config/tillr2/y.json", false},
	}
	for _, c := range cases {
		if got := MatchPath([]string{c.pattern}, c.path); got != c.want {
			t.Errorf("MatchPath(%q, %q) = %v, want %v", c.pattern, c.path, got, c.want)
		}
	}
}
