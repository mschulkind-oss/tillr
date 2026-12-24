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
	} {
		if !NeedsShimCompatibleReproduction(repoRootForTest(t), command) {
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
		if NeedsShimCompatibleReproduction(repoRootForTest(t), command) {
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

func TestDefectCriterionTextAllowsFocusedVerificationWithoutSourceCandidate(t *testing.T) {
	text := DefectCriterionTextIn(repoRootForTest(t), "scripts/check-fast.sh", "missing docs/design/unlanded.md", "item-source")
	for _, want := range []string{
		"focused reproduction or regression test shows the failure below no longer reproduces",
		"unlanded candidate in another lane",
		"Do not emit cannot-judge solely because those source-item changes are absent",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("criterion %q missing %q", text, want)
		}
	}
	command, evidence, ok := ExtractDefectCommandAndEvidence(text)
	if !ok || command != "scripts/check-fast.sh" || evidence != "missing docs/design/unlanded.md" {
		t.Fatalf("extract = (%q, %q, %v), want command, evidence, true", command, evidence, ok)
	}
}

func TestDefectCriterionTextUnchangedForTargetedCommands(t *testing.T) {
	t.Parallel()
	text := DefectCriterionText("tillr-gate check", "boom", "item-a")
	want := "`tillr-gate check` completes, or a focused regression test verifies the tooling fix and the failure below no longer reproduces. " + defectIsolationGuidance("item-a") + " Evidence from the tooling obstacle on item item-a:\n\nboom"
	if text != want {
		t.Fatalf("criterion = %q, want %q", text, want)
	}
	if got := DefectCriterionTextIn(repoRootForTest(t), "tillr-gate check", "boom", "item-a"); got != want {
		t.Fatalf("targeted command criterion changed: %q", got)
	}
}

func TestNeedsShimCompatibleReproductionSeesThroughWrappers(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		"env CGO_ENABLED=0 go test ./...",
		"/usr/bin/env -u GOFLAGS go -C tools/tillr-drain test ./...",
		"env -i -C tools/tillr-drain go test ./...",
		"env - A=1 go test ./...",
		"command go test ./...",
		"exec go test ./...",
		"nohup go test ./...",
		"time -p go test ./...",
		"/usr/bin/time go test ./...",
		"timeout 600 go test ./...",
		"timeout -s KILL -k 5 600 go test ./...",
		"timeout --foreground 600 /usr/bin/go test ./...",
		"nice -n 5 env A=1 go test ./...",
		"nice -n5 nohup env A=1 time -p go test ./...",
		"env A=1 timeout 60 command go test ./...",
		"sh -c 'go test ./...'",
		"bash -c 'CGO_ENABLED=0 go test ./...'",
		"sh -c 'env A=1 go test ./internal/... '",
		"env X=1 sh -c 'go -C tools/tillr-drain test ./...'",
	} {
		if !NeedsShimCompatibleReproduction(repoRootForTest(t), command) {
			t.Fatalf("NeedsShimCompatibleReproduction(%q) = false, want true", command)
		}
	}
	for _, command := range []string{
		"env A=1 go test ./internal/triage -run '^(TestX)$'",
		"env -u GOFLAGS go -C tools/tillr-drain test ./internal/depnotice",
		"timeout 600 go test ./internal/triage",
		"nice -n 5 env A=1 go test ./internal/triage -run '^TestX$'",
		"sh -c 'go test ./internal/triage -run ^TestX$'",
		"env A=1 make",
		"time ls",
		"env A=1 make test ./...",
		"sh -c 'make ./...'",
		"env",
		"timeout 600",
	} {
		if NeedsShimCompatibleReproduction(repoRootForTest(t), command) {
			t.Fatalf("NeedsShimCompatibleReproduction(%q) = true, want false", command)
		}
	}
}

func TestDefectCriterionTextInNamesReproductionForWrappedWholeSuite(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)
	evidence := "--- FAIL: TestA (0.01s)\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/internal/triage\t0.1s"
	command := "env CGO_ENABLED=0 go test ./..."
	text := DefectCriterionTextIn(root, command, evidence, "item-a")
	want := "`go -C tools/tillr-drain test ./internal/triage -run '^(TestA)$'`"
	if !strings.Contains(text, "refused by the lane shim") || !strings.Contains(text, want) {
		t.Fatalf("criterion lacks the refused-command wording or the module-selected reproduction %s: %q", want, text)
	}
	if strings.Contains(text, "`"+command+"` completes") {
		t.Fatalf("criterion still commands the wrapped whole-suite run: %q", text)
	}
	gotCommand, gotEvidence, ok := ExtractDefectCommandAndEvidence(text)
	if !ok || gotCommand != command || gotEvidence != evidence {
		t.Fatalf("extract = (%q, %q, %v), want the wrapped command and evidence back", gotCommand, gotEvidence, ok)
	}
}
