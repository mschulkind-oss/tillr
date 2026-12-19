package triage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNeedsShimCompatibleReproductionSeesPastReservedWordsAndBackground covers whole-suite go
// tests inside compound commands: reserved words that lead a simple command and the lone `&`
// background operator.
func TestNeedsShimCompatibleReproductionSeesPastReservedWordsAndBackground(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)
	flagged := []string{
		"if true; then go test ./...; fi",
		"if false; then :; else go test ./...; fi",
		"if false; then :; elif true; then go test ./...; fi",
		"while true; do go test ./...; break; done",
		"until false; do go test ./...; done",
		"for i in 1; do go test ./...; done",
		"! go test ./...",
		"sleep 1 & go test ./...",
		"if true; then env CGO_ENABLED=0 go -C tools/tillr-drain test ./...; fi",
		"then env A=1 go test ./...",
		"sleep 1 & go -C tools/tillr-drain test ./...",
		"go test ./internal/triage 2>&1 & go test ./...",
	}
	for _, command := range flagged {
		if !NeedsShimCompatibleReproduction(root, command) {
			t.Fatalf("NeedsShimCompatibleReproduction(%q) = false, want true", command)
		}
	}
	targeted := []string{
		"if true; then go test ./internal/triage; fi",
		"if false; then :; else go test ./internal/triage -run '^TestX$'; fi",
		"while true; do go test ./internal/triage; break; done",
		"if true; then make; fi",
		"if true; then ls ./...; fi",
		"fi",
		"done",
		"esac",
		"for i in 1",
		"case $x in",
		"sleep 1 && go test ./internal/triage",
		"go test ./internal/triage 2>&1",
		"go test ./internal/triage >&2",
		"go test ./internal/triage &> /dev/null",
		"sleep 1 & make ./...",
	}
	for _, command := range targeted {
		if NeedsShimCompatibleReproduction(root, command) {
			t.Fatalf("NeedsShimCompatibleReproduction(%q) = true, want false", command)
		}
	}
}

func TestNeedsShimCompatibleReproductionSeesWholeSuiteInJustRecipeBody(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, "check-if:\n\tif true; then go test ./...; fi\n\ncheck-targeted:\n\tif true; then go test ./internal/triage; fi\n")
	if !NeedsShimCompatibleReproduction(root, "just check-if") {
		t.Fatal("just recipe with a compound whole-suite body not flagged")
	}
	if NeedsShimCompatibleReproduction(root, "just check-targeted") {
		t.Fatal("just recipe with a compound targeted body flagged")
	}
}

func TestDefectCriterionTextInNamesReproductionForCompoundWholeSuite(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)
	evidence := "--- FAIL: TestA (0.01s)\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/internal/triage\t0.1s"
	command := "if true; then go test ./...; fi"
	text := DefectCriterionTextIn(root, command, evidence, "item-a")
	want := "`go -C tools/tillr-drain test ./internal/triage -run '^(TestA)$'`"
	if !strings.Contains(text, "refused by the lane shim") || !strings.Contains(text, want) {
		t.Fatalf("criterion lacks the refused-command wording or the reproduction %s: %q", want, text)
	}
	if strings.Contains(text, "`"+command+"` completes") {
		t.Fatalf("criterion still commands the compound whole-suite run: %q", text)
	}
	gotCommand, gotEvidence, ok := ExtractDefectCommandAndEvidence(text)
	if !ok || gotCommand != command || gotEvidence != evidence {
		t.Fatalf("extract = (%q, %q, %v), want the command and evidence back", gotCommand, gotEvidence, ok)
	}
}

func TestGateCheckReproductionMatchesCompoundRecipeCheck(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, "check-fast:\n\tgo test -short -race ./...\n")
	dir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"id": "compound-fast", "scope": "tree", "tier": "fast", "command": "if true; then just check-fast; fi"}`
	if err := os.WriteFile(filepath.Join(dir, "compound-fast.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	evidence := "context deadline exceeded"
	if got := GateCheckReproduction(root, "just check-fast"); got != "`tillr-gate tree-check --only compound-fast`" {
		t.Fatalf("GateCheckReproduction = %q, want the compound check", got)
	}
	text := DefectCriterionTextIn(root, "just check-fast", evidence, "item-a")
	if !strings.Contains(text, "`tillr-gate tree-check --only compound-fast`") {
		t.Fatalf("criterion lacks the compound check command: %q", text)
	}
}
