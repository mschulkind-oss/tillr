package triage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNeedsShimCompatibleReproductionReadsQuotedWords flags whole-suite commands whose executable,
// wrapper, shell and go test words are quoted: the shell removes the quotes, so they still run
// go test ./....
func TestNeedsShimCompatibleReproductionReadsQuotedWords(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, "check-quoted:\n\t\"go\" test ./...\n\ncheck-targeted:\n\t\"go\" test ./internal/triage\n\ncheck-make:\n\t\"make\" test\n")
	for _, command := range []string{
		`"go" test ./...`,
		`'go' test ./...`,
		`g"o" test ./...`,
		`\go test ./...`,
		`go "test" "./..."`,
		`go '-C' tools/tillr-drain test './...'`,
		`"env" CGO_ENABLED=0 go test ./...`,
		`'/usr/bin/env' -u GOFLAGS "go" test ./...`,
		`'sh' -eu -c '"go" test ./...'`,
		`if true; then "go" test ./...; fi`,
		`"just" check-quoted`,
		`"/usr/bin/go" test ./...`,
		`sh -c 'go test ./...; echo ok'`,
		`echo ok; "go" test ./...`,
		`echo "$(go test ./...)"`,
		"echo `go test ./...`",
		`$(go test ./...)`,
	} {
		if !NeedsShimCompatibleReproduction(root, command) {
			t.Errorf("NeedsShimCompatibleReproduction(%q) = false, want true", command)
		}
	}
}

// TestNeedsShimCompatibleReproductionIgnoresQuotedNonWholeSuite keeps the forms the shim accepts
// and the quoted text that is not a go test command.
func TestNeedsShimCompatibleReproductionIgnoresQuotedNonWholeSuite(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, "check-targeted:\n\t\"go\" test ./internal/triage\n\ncheck-make:\n\t\"make\" test\n")
	for _, command := range []string{
		`"go" test ./internal/triage -run '^(TestX)$'`,
		`'go' test ./internal/triage -run '^TestX$'`,
		`"make" test`,
		`"just" check-targeted`,
		`echo 'go test ./...; done'`,
		`echo "go test ./..."`,
		`sh -c 'echo go test ./...'`,
		`sh -c 'go test ./internal/x; echo ok'`,
		`go test ./internal/x 2>&1`,
		`go test ./internal/x >&2`,
		`go test ./internal/x &> /dev/null`,
		`echo "a\"b" && "make" test`,
	} {
		if NeedsShimCompatibleReproduction(root, command) {
			t.Errorf("NeedsShimCompatibleReproduction(%q) = true, want false", command)
		}
	}
}

// TestShimSimpleCommandsReadsShellWords checks the words the scanner hands to classification.
func TestShimSimpleCommandsReadsShellWords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		command string
		want    string
	}{
		{`"go" test ./...`, `go test ./...`},
		{`g"o" test`, `go test`},
		{`\go test`, `go test`},
		{`"/usr/bin/go" test`, `/usr/bin/go test`},
		{`go "a b" 'c;d'`, `go a b c;d`},
		{`go "" x`, `go  x`},
		{`go a&&b`, "go a\nb"},
		{`go 2>&1 | tee x`, "go 2>&1\ntee x"},
		{`go &>/dev/null; x`, "go &>/dev/null\nx"},
		{`go $(x)`, "go\nx"},
		{"go `x`", "go\nx"},
		{`go '$(x)'`, `go $(x)`},
	} {
		var got []string
		shimSimpleCommands(tc.command, func(toks []string) {
			got = append(got, strings.Join(toks, " "))
		})
		if joined := strings.Join(got, "\n"); joined != tc.want {
			t.Errorf("shimSimpleCommands(%q) = %q, want %q", tc.command, joined, tc.want)
		}
	}
}

// TestDefectCriterionTextInNamesReproductionForQuotedGo gives a quoted go test ./... the same
// module-selected reproduction as the plain form, and keeps the original command.
func TestDefectCriterionTextInNamesReproductionForQuotedGo(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)
	evidence := "--- FAIL: TestA (0.01s)\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/internal/triage\t0.1s"
	plain := DefectCriterionTextIn(root, "go test ./...", evidence, "item-a")
	quoted := DefectCriterionTextIn(root, `"go" test ./...`, evidence, "item-a")
	want := "`go -C tools/tillr-drain test ./internal/triage -run '^(TestA)$'`"
	if !strings.Contains(quoted, want) {
		t.Fatalf("quoted criterion lacks the module-selected reproduction %s: %q", want, quoted)
	}
	if !strings.Contains(quoted, "The obstacle's command `\"go\" test ./...` is refused") {
		t.Fatalf("quoted criterion does not name the original command: %q", quoted)
	}
	if strings.Replace(quoted, `"go" test ./...`, "go test ./...", 1) != plain {
		t.Fatalf("quoted criterion differs from the plain one:\nquoted: %q\nplain:  %q", quoted, plain)
	}
	command, got, ok := ExtractDefectCommandAndEvidence(quoted)
	if !ok || command != `"go" test ./...` || got != evidence {
		t.Fatalf("extract = (%q, %q, %v), want the quoted command and evidence back", command, got, ok)
	}
}

// TestGateCheckReproductionMatchesQuotedJustRecipeCheck matches a declared tree check whose
// command is `"just" <recipe>` when the evidence names no failing package.
func TestGateCheckReproductionMatchesQuotedJustRecipeCheck(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, "check-fast:\n\tgo test -short -race ./...\n")
	dir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"id": "quoted-fast", "scope": "tree", "tier": "fast", "command": "\"just\" check-fast"}`
	if err := os.WriteFile(filepath.Join(dir, "quoted-fast.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	evidence := "context deadline exceeded"
	if got := GateCheckReproduction(root, `"just" check-fast`); got != "`tillr-gate tree-check --only quoted-fast`" {
		t.Fatalf("quoted just recipe check = %q", got)
	}
	text := DefectCriterionTextIn(root, `"just" check-fast`, evidence, "item-a")
	if !strings.Contains(text, "tillr-gate tree-check --only quoted-fast") {
		t.Fatalf("criterion lacks the matched gate check: %q", text)
	}
}
