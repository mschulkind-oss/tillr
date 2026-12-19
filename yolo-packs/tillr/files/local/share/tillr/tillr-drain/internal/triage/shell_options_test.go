package triage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNeedsShimCompatibleReproductionLooksThroughShellOptions(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)
	for _, command := range []string{
		"sh -eu -c 'go test ./...'",
		"sh -e -c 'go test ./...'",
		"bash -e -o pipefail -c 'go test ./...'",
		"bash +e -c 'go test ./...'",
		"bash --noprofile --norc -c 'go test ./...'",
		"bash -euo pipefail -c 'go test ./...'",
		"/bin/dash -ec 'go test ./...'",
		"zsh -c 'go test ./...'",
		"env A=1 sh -eu -c 'go -C tools/tillr-drain test ./...'",
		"ksh -lc 'go test ./...'",
		"bash -O extglob -c 'go test ./...'",
		"bash --rcfile /dev/null -c 'go test ./...'",
		"bash --init-file x -e -c 'go test ./...'",
	} {
		if !NeedsShimCompatibleReproduction(root, command) {
			t.Fatalf("NeedsShimCompatibleReproduction(%q) = false, want true", command)
		}
	}
	for _, command := range []string{
		"sh -eu -c 'go test ./internal/triage'",
		"sh -e -c 'go test ./internal/triage -run ^TestX$'",
		"bash -e -o pipefail -c 'make'",
		"sh -e ./run.sh",
		"sh -e ./run.sh -c 'go test ./...'",
		"bash -- -c 'go test ./...'",
		"sh -- go test ./...",
		"sh -x",
		"sh -c 'go test ./internal/triage' x './...'", // positional arguments are not the script
	} {
		if NeedsShimCompatibleReproduction(root, command) {
			t.Fatalf("NeedsShimCompatibleReproduction(%q) = true, want false", command)
		}
	}
}

func TestNeedsShimCompatibleReproductionSeesShellOptionsInJustRecipes(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, "check-sh:\n\tsh -eu -c 'go test ./...'\n\ntargeted:\n\tbash -e -o pipefail -c 'go test ./internal/triage'\n")
	if !NeedsShimCompatibleReproduction(root, "just check-sh") {
		t.Fatal("just recipe whose body is a shell whole-suite go test not flagged")
	}
	if NeedsShimCompatibleReproduction(root, "just targeted") {
		t.Fatal("just recipe whose body is a targeted shell go test flagged")
	}
}

func TestDefectCriterionTextInNamesReproductionForShellOptionsCommand(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)
	evidence := "--- FAIL: TestA (0.01s)\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/internal/triage\t0.1s"
	command := "sh -eu -c 'go test ./...'"
	text := DefectCriterionTextIn(root, command, evidence, "item-a")
	want := "`go -C tools/tillr-drain test ./internal/triage -run '^(TestA)$'`"
	if !strings.Contains(text, "refused by the lane shim") || !strings.Contains(text, want) {
		t.Fatalf("criterion lacks the refused-command wording or the reproduction %s: %q", want, text)
	}
	if strings.Contains(text, "`"+command+"` completes") {
		t.Fatalf("criterion still commands the shell whole-suite run: %q", text)
	}
	gotCommand, gotEvidence, ok := ExtractDefectCommandAndEvidence(text)
	if !ok || gotCommand != command || gotEvidence != evidence {
		t.Fatalf("extract = (%q, %q, %v), want the command and evidence back", gotCommand, gotEvidence, ok)
	}
}

func TestGateCheckReproductionMatchesShellWrappedRecipeCheck(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, justFixtureBody)
	dir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"id": "wrapped-fast", "scope": "tree", "tier": "fast", "command": "sh -eu -c 'just check-direct'"}`
	if err := os.WriteFile(filepath.Join(dir, "wrapped-fast.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	argvBody := `{"id": "argv-fast", "scope": "tree", "tier": "fast", "command": ["sh", "-eu", "-c", "just check-nested"]}`
	if err := os.WriteFile(filepath.Join(dir, "argv-fast.json"), []byte(argvBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := GateCheckReproduction(root, "sh -eu -c 'just check-direct'"); got != "`tillr-gate tree-check --only wrapped-fast`" {
		t.Fatalf("shell-wrapped recipe check = %q", got)
	}
	evidence := "context deadline exceeded"
	text := DefectCriterionTextIn(root, "sh -eu -c 'just check-direct'", evidence, "item-a")
	if !strings.Contains(text, "tillr-gate tree-check --only wrapped-fast") {
		t.Fatalf("criterion lacks the matched gate check: %q", text)
	}
	if got := GateCheckReproduction(root, "just check-nested"); got != "`tillr-gate tree-check --only argv-fast`" {
		t.Fatalf("argv shell-wrapped recipe check = %q", got)
	}
}
