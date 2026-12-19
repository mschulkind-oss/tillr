package triage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// gateFixture writes tools/gate/checks declarations under a fresh root and returns the root.
func gateFixture(t *testing.T, decls map[string]string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for id, body := range decls {
		if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func decl(id, scope, tier string) string {
	return `{"id": "` + id + `", "scope": "` + scope + `", "tier": "` + tier + `"}`
}

func TestGateCheckReproductionPicksTheFormByTier(t *testing.T) {
	t.Parallel()
	root := gateFixture(t, map[string]string{
		"fast-check":   decl("fast-check", "tree", "fast"),
		"heavy-check":  decl("heavy-check", "tree", "heavy"),
		"live-check":   decl("live-check", "tree", "live"),
		"change-check": decl("change-check", "change", "heavy"),
	})
	cases := map[string]string{
		"just run fast-check": "`tillr-gate tree-check --only fast-check`",
		"run heavy-check now": "`tillr-gate checks --heavy-tree --only heavy-check --base HEAD --head HEAD --worktree . --logs \"$TILLR_SCRATCH_DIR/heavy-logs\"`",
		"live-check":          "`tillr-gate checks --live --only live-check`",
	}
	for command, want := range cases {
		if got := GateCheckReproduction(root, command); got != want {
			t.Fatalf("GateCheckReproduction(%q) = %q, want %q", command, got, want)
		}
	}
}

func TestGateCheckReproductionNeverGivesFastFormToNonFastCheck(t *testing.T) {
	t.Parallel()
	root := gateFixture(t, map[string]string{
		"heavy-check": decl("heavy-check", "tree", "heavy"),
	})
	got := GateCheckReproduction(root, "heavy-check")
	if strings.Contains(got, "tree-check") {
		t.Fatalf("heavy check got the fast tree-check form: %q", got)
	}
}

func TestGateCheckReproductionIsEmptyWhenNotDerivable(t *testing.T) {
	t.Parallel()
	root := gateFixture(t, map[string]string{
		"fast-check":   decl("fast-check", "tree", "fast"),
		"change-check": decl("change-check", "change", "heavy"),
		"other-check":  decl("other-check", "tree", "fast"),
	})
	for _, command := range []string{
		"go test ./...",          // names no check
		"change-check",           // change scope, not a tree check
		"fast-check other-check", // several distinct checks
		"unknown-check",          // undeclared
		"",
	} {
		if got := GateCheckReproduction(root, command); got != "" {
			t.Fatalf("GateCheckReproduction(%q) = %q, want empty", command, got)
		}
	}
	if got := GateCheckReproduction("", "fast-check"); got != "" {
		t.Fatalf("empty root produced %q", got)
	}
}

func TestDefectCriterionTextInUsesGateCheckWhenNoPackage(t *testing.T) {
	t.Parallel()
	root := gateFixture(t, map[string]string{
		"fast-check": decl("fast-check", "tree", "fast"),
	})
	evidence := "context deadline exceeded"
	text := DefectCriterionTextIn(root, "go test ./... fast-check", evidence, "item-a")
	if !strings.Contains(text, "`tillr-gate tree-check --only fast-check`") {
		t.Fatalf("criterion lacks the single-check command: %q", text)
	}
	if strings.Contains(text, "`go test ./...`") || strings.Contains(text, "completes") {
		t.Fatalf("criterion commands the whole-suite run: %q", text)
	}
	gotCmd, gotEvidence, ok := ExtractDefectCommandAndEvidence(text)
	if !ok || gotCmd != "go test ./... fast-check" || gotEvidence != evidence {
		t.Fatalf("extract = (%q, %q, %v)", gotCmd, gotEvidence, ok)
	}
}

func TestDefectCriterionTextInNeverCommandsWholeSuiteWithPackage(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, "check-fast:\n\tgo test -short -race ./...\n")
	evidence := "--- FAIL: TestA (0.01s)\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/internal/triage\t0.1s"
	text := DefectCriterionTextIn(root, "just check-fast", evidence, "item-a")
	if strings.Contains(text, "`just check-fast` completes") {
		t.Fatalf("criterion commands the forbidden run: %q", text)
	}
	if strings.Contains(text, "./...") {
		t.Fatalf("criterion names a whole-suite pattern: %q", text)
	}
	if !strings.Contains(text, "`go -C tools/tillr-drain test ./internal/triage -run '^(TestA)$'`") {
		t.Fatalf("criterion lacks the per-package command: %q", text)
	}
}

func TestGateCheckReproductionMapsRecipeToItsCheck(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, justFixtureBody)
	fastDecl := `{"id": "recipe-fast", "scope": "tree", "tier": "fast", "command": ["sh", "-c", "just check-direct"]}`
	heavyDecl := `{"id": "recipe-heavy", "scope": "tree", "tier": "heavy", "command": ["just", "check-dep"]}`
	dir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "recipe-fast.json"), []byte(fastDecl), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "recipe-heavy.json"), []byte(heavyDecl), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := GateCheckReproduction(root, "just check-direct"); got != "`tillr-gate tree-check --only recipe-fast`" {
		t.Fatalf("fast recipe check = %q", got)
	}
	got := GateCheckReproduction(root, "just check-dep")
	if strings.Contains(got, "tree-check") || !strings.Contains(got, "checks --heavy-tree --only recipe-heavy") {
		t.Fatalf("heavy recipe check = %q", got)
	}
}

func TestGateCheckReproductionIsEmptyForAmbiguousRecipe(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, justFixtureBody)
	dir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"amb-a", "amb-b"} {
		body := `{"id": "` + id + `", "scope": "tree", "tier": "fast", "command": ["just", "check-direct"]}`
		if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := GateCheckReproduction(root, "just check-direct"); got != "" {
		t.Fatalf("ambiguous recipe gave %q", got)
	}
	evidence := "context deadline exceeded"
	text := DefectCriterionTextIn(root, "just check-direct", evidence, "item-a")
	if !strings.Contains(text, "No shim-compatible reproduction could be derived") {
		t.Fatalf("ambiguous recipe criterion lacks the no-reproduction text: %q", text)
	}
}
