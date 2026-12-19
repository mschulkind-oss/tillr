package triage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repoRootForTest is the repository root, four levels above this package.
func repoRootForTest(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "tools", "tillr-drain", "go.mod")); err != nil {
		t.Fatalf("repository root %s has no tools/tillr-drain/go.mod: %v", root, err)
	}
	return root
}

func TestNeedsShimCompatibleReproductionFlagsEveryRefusedForm(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		"go test ./...",
		"go test -short -race ./...",
		"go test ./drain/... -run TestX",
		"go test -count=1 ./a/.../b",
		"go test ./internal/... ./cmd/...",
		"go -C tools/tillr-drain test ./...",
		"go -C tools/tillr-drain test -short ./...",
		"go -C=tools/tillr-drain test ./...",
		"go -C tools/tillr-drain -race test ./internal/...",
		"(cd tools/statemap && go test ./...)",
		"cd tools/tillr-drain && go test ./drain/...",
		"CGO_ENABLED=0 go test ./...",
		"FOO=1 BAR=2 go -C tools/x test ./...",
		"just check-fast",
		"just check",
		"/usr/bin/just check-ci",
	} {
		if !NeedsShimCompatibleReproduction(command) {
			t.Fatalf("NeedsShimCompatibleReproduction(%q) = false, want true", command)
		}
	}
}

func TestNeedsShimCompatibleReproductionAcceptsTargetedForms(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		"go test ./internal/triage -run '^TestX$'",
		"go test ./internal/triage",
		"go -C tools/tillr-drain test ./internal/triage -run '^(TestX)$'",
		"go -C tools/tillr-drain test -run '^TestA$' ./internal/triage",
		"go -C tools/tillr-drain test -run ./... ./internal/triage",
		"CGO_ENABLED=0 go test ./internal/triage",
		"go build ./...",
		"go vet ./...",
		"tillr-gate check",
		"tools/gate/repo-gate tree-check --only go-build",
		"",
	} {
		if NeedsShimCompatibleReproduction(command) {
			t.Fatalf("NeedsShimCompatibleReproduction(%q) = true, want false", command)
		}
	}
}

func TestResolveGoTargetSelectsTheDeclaringModule(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)

	moduleDir, pkgDir, ok := ResolveGoTarget(root, "github.com/mschulkind-oss/tillr-drain/internal/triage")
	if !ok || moduleDir != "tools/tillr-drain" || pkgDir != "./internal/triage" {
		t.Fatalf("ResolveGoTarget = (%q, %q, %v), want (tools/tillr-drain, ./internal/triage, true)", moduleDir, pkgDir, ok)
	}
	if _, _, ok := ResolveGoTarget(root, "github.com/example/unknown/pkg"); ok {
		t.Fatal("an import path no go.mod declares resolved to a module")
	}
	if _, _, ok := ResolveGoTarget(root, "github.com/mschulkind-oss/tillr-drain/internal/nope"); ok {
		t.Fatal("a package directory that does not exist resolved")
	}
}

func TestShimCompatibleReproductionSelectsModuleAndRunsFromLaneRoot(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)
	evidence := "=== RUN TestA\n--- FAIL: TestA (0.01s)\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/internal/triage\t0.1s\n" +
		"--- FAIL: TestB/sub (0.00s)\n--- FAIL: TestC (0.00s)\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/drain\t0.2s\nFAIL\n"
	got := ShimCompatibleReproduction(root, evidence)
	want := "`go -C tools/tillr-drain test ./internal/triage -run '^(TestA)$'`, `go -C tools/tillr-drain test ./drain -run '^(TestB|TestC)$'`"
	if got != want {
		t.Fatalf("ShimCompatibleReproduction =\n  %q\nwant\n  %q", got, want)
	}
}

func TestShimCompatibleReproductionIsEmptyWithoutResolvableModule(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)
	if got := ShimCompatibleReproduction(root, "context deadline exceeded after 600s"); got != "" {
		t.Fatalf("no failing package named, got %q", got)
	}
	evidence := "--- FAIL: TestA (0.01s)\nFAIL\tgithub.com/example/unknown/pkg\t0.1s"
	if got := ShimCompatibleReproduction(root, evidence); got != "" {
		t.Fatalf("unresolvable package produced a command: %q", got)
	}
}

func TestDefectCriterionTextInNamesUsableTargetedCommand(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)
	evidence := "--- FAIL: TestA (0.01s)\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/internal/triage\t0.1s"
	text := DefectCriterionTextIn(root, "go test ./...", evidence, "item-a")
	want := "`go -C tools/tillr-drain test ./internal/triage -run '^(TestA)$'`"
	if !strings.Contains(text, want) {
		t.Fatalf("criterion lacks the module-selected reproduction %s: %q", want, text)
	}
	if strings.Contains(text, "tree-check") {
		t.Fatalf("criterion carries a placeholder gate command: %q", text)
	}
	command, got, ok := ExtractDefectCommandAndEvidence(text)
	if !ok || command != "go test ./..." || got != evidence {
		t.Fatalf("extract = (%q, %q, %v), want the command and evidence back", command, got, ok)
	}
}

func TestDefectCriterionTextInWithoutPackageNamesNoReproduction(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)
	evidence := "context deadline exceeded after 600s"
	got := DefectCriterionTextIn(root, "go test ./...", evidence, "item-a")
	if strings.Contains(got, "go test ./...` completes") || strings.Contains(got, "completes") {
		t.Fatalf("no-package criterion still commands the whole-suite run: %q", got)
	}
	if !strings.Contains(got, "No shim-compatible reproduction could be derived") {
		t.Fatalf("no-package criterion does not say so: %q", got)
	}
	if !strings.Contains(got, evidence) {
		t.Fatalf("no-package criterion lost its evidence: %q", got)
	}
	command, gotEvidence, ok := ExtractDefectCommandAndEvidence(got)
	if !ok || command != "go test ./..." || gotEvidence != evidence {
		t.Fatalf("extract = (%q, %q, %v), want the command and evidence back", command, gotEvidence, ok)
	}
}

func TestDefectCriterionTextUnchangedForTargetedCommands(t *testing.T) {
	t.Parallel()
	text := DefectCriterionText("tillr-gate check", "boom", "item-a")
	want := "`tillr-gate check` completes, and the failure below no longer reproduces. Evidence from the tooling obstacle on item item-a:\n\nboom"
	if text != want {
		t.Fatalf("criterion = %q, want %q", text, want)
	}
	if got := DefectCriterionTextIn(repoRootForTest(t), "tillr-gate check", "boom", "item-a"); got != want {
		t.Fatalf("targeted command criterion changed: %q", got)
	}
}
