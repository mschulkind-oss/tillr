package triage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// justDefaultFixtureFirstRunsGoTest is a justfile whose first recipe runs the whole suite.
const justDefaultFirstRunsGoTest = `check:
	go test ./...

format:
	gofmt -l .
`

// justDefaultFixtureLaterDefaultReaches marks a later recipe [default] that reaches go test
// through a dependency; the first recipe only runs gofmt.
const justDefaultFixtureLaterDefaultReaches = `format:
	gofmt -l .

[default]
all: deps
	echo all

deps: suite

suite:
	go test ./...
`

// justDefaultFixtureGofmtDefault marks a gofmt-only recipe [default] although the first recipe
// runs the whole suite.
const justDefaultFixtureGofmtDefault = `check:
	go test ./...

[private]
[default]
[group('fmt')]
fmt:
	gofmt -l .
`

// justDefaultFixtureNoPlainGoTest has a default recipe that only lists recipes, as this
// repository's .justfile does.
const justDefaultFixtureNoPlainGoTest = `default:
    @just --list

check:
    go test ./...
`

// writeJustfileNamed writes a justfile body under root with the given file name.
func writeJustfileNamed(t *testing.T, root, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPlainJustResolvesToDefaultRecipe(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		justfile string
		extra    map[string]string // other justfiles under root, by file name
		command  string
		want     bool
	}{
		{"plain just flagged by first recipe", justDefaultFirstRunsGoTest, nil, "just", true},
		{"plain just flagged by [default] reaching go test through a dependency", justDefaultFixtureLaterDefaultReaches, nil, "just", true},
		{"gofmt-only [default] not flagged though first recipe runs go test", justDefaultFixtureGofmtDefault, nil, "just", false},
		{"justfile flag resolves to default of that file", justDefaultFixtureNoPlainGoTest, map[string]string{"other.just": justDefaultFirstRunsGoTest}, "just --justfile other.just", true},
		{"justfile equals form resolves to default of that file", justDefaultFixtureNoPlainGoTest, map[string]string{"other.just": justDefaultFirstRunsGoTest}, "just --justfile=other.just", true},
		{"missing justfile leaves the command unclassified", justDefaultFirstRunsGoTest, nil, "just --justfile missing.just", false},
		{"set option with two values resolves to default", justDefaultFirstRunsGoTest, nil, "just --set GOFLAGS -count=1", true},
		{"NAME=value override resolves to default", justDefaultFirstRunsGoTest, nil, "just A=1", true},
		{"options with values are skipped", justDefaultFirstRunsGoTest, nil, "just --shell bash --color never -d . --dotenv-path .env --shell-arg -c --chooser fzf", true},
		{"short working directory value is skipped", justDefaultFirstRunsGoTest, nil, "just -d. -E=.env", true},
		{"--list is not flagged", justDefaultFirstRunsGoTest, nil, "just --list", false},
		{"--summary is not flagged", justDefaultFirstRunsGoTest, nil, "just --summary", false},
		{"--show is not flagged", justDefaultFirstRunsGoTest, nil, "just --show check", false},
		{"--variables is not flagged", justDefaultFirstRunsGoTest, nil, "just --variables", false},
		{"no recipes leaves plain just unclassified", "set shell := [\"bash\", \"-c\"]\nA := \"1\"\n", nil, "just", false},
		{"a named recipe is unchanged", justDefaultFixtureGofmtDefault, nil, "just check", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := justRootFixture(t, tc.justfile)
			for name, body := range tc.extra {
				writeJustfileNamed(t, root, name, body)
			}
			if got := NeedsShimCompatibleReproduction(root, tc.command); got != tc.want {
				t.Fatalf("NeedsShimCompatibleReproduction(%q) = %v, want %v", tc.command, got, tc.want)
			}
		})
	}
}

func TestPlainJustGateCheckMatchesDefaultRecipe(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, justDefaultFixtureLaterDefaultReaches)
	writeGateDecl(t, root, "plain-just-fast", `{"id": "plain-just-fast", "scope": "tree", "tier": "fast", "command": ["just"]}`)
	evidence := "context deadline exceeded"
	if got := GateCheckReproduction(root, "just"); got != "`tillr-gate tree-check --only plain-just-fast`" {
		t.Fatalf("GateCheckReproduction(just) = %q", got)
	}
	text := DefectCriterionTextIn(root, "just", evidence, "item-a")
	if !strings.Contains(text, "`tillr-gate tree-check --only plain-just-fast`") {
		t.Fatalf("criterion lacks the gate-check reproduction: %q", text)
	}
	if strings.Contains(text, "`just` completes") {
		t.Fatalf("criterion still commands the whole-suite run: %q", text)
	}
}

func TestPlainJustDefectCriterionNamesTargetedPackage(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, justDefaultFixtureLaterDefaultReaches)
	evidence := "--- FAIL: TestA (0.01s)\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/internal/triage\t0.1s"
	text := DefectCriterionTextIn(root, "just", evidence, "item-a")
	if strings.Contains(text, "`just` completes") {
		t.Fatalf("criterion commands the forbidden run: %q", text)
	}
	if !strings.Contains(text, "`go -C tools/tillr-drain test ./internal/triage -run '^(TestA)$'`") {
		t.Fatalf("criterion lacks the per-package command: %q", text)
	}
}

func TestPlainJustWithListOnlyDefaultKeepsPreChangeCriterion(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, justDefaultFixtureNoPlainGoTest)
	evidence := "--- FAIL: TestA (0.01s)\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/internal/triage\t0.1s"
	if got, want := DefectCriterionTextIn(root, "just", evidence, "item-a"), DefectCriterionText("just", evidence, "item-a"); got != want {
		t.Fatalf("list-only default criterion changed:\n%q\nwant\n%q", got, want)
	}
}

// writeGateDecl writes one tools/gate/checks declaration under root.
func writeGateDecl(t *testing.T, root, id, body string) {
	t.Helper()
	dir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
