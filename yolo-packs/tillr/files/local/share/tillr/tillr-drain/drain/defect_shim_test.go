package drain

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr/store"
)

// A failing check whose recipe runs `go test ./...` files a tooling-repair defect whose
// criterion names a targeted reproduction the lane can run: it selects the module that
// declares the failing package, and it is not a whole-suite run the shim refuses.
func TestFileDefectItemWholeSuiteGoTestCriterionIsRunnableAndShimCompatible(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")

	// The failing package is real in this repository, so the reproduction resolves against it.
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	l.cfg.Root = repoRoot

	obs := Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "go test -short ./...",
			"PATHS":    "tools/tillr-drain/internal/triage/defect.go",
			"EVIDENCE": "--- FAIL: TestSomething (0.01s)\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/internal/triage\t0.12s\nFAIL",
		},
	}
	id, err := l.fileDefectItem(ctx, "item-lane-1", obs)
	if err != nil {
		t.Fatalf("fileDefectItem: %v", err)
	}

	var criterion string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT text FROM item_criteria WHERE item_id=? AND criterion_id=?`, id, DefectCriterion).Scan(&criterion)
	})

	if !strings.Contains(criterion, "is refused by the lane shim as a whole-suite run") {
		t.Fatalf("criterion does not say the whole-suite run is refused:\n%s", criterion)
	}
	const want = "`go -C tools/tillr-drain test ./internal/triage -run '^(TestSomething)$'`"
	if !strings.Contains(criterion, want) {
		t.Fatalf("criterion does not name the module-selected reproduction %s:\n%s", want, criterion)
	}
	if strings.Contains(criterion, "tree-check") {
		t.Fatalf("criterion names a placeholder gate command:\n%s", criterion)
	}

	// The generated command must be usable from the lane root: its -C directory exists and
	// holds a go.mod whose module path prefixes the failing package, the relative package
	// directory exists, and the command carries no whole-suite pattern.
	cmdRe := regexp.MustCompile("`(go -C (\\S+) test (\\./\\S+)[^`]*)`")
	matches := cmdRe.FindAllStringSubmatch(criterion, -1)
	if len(matches) != 1 {
		t.Fatalf("want one generated go test command, got %d:\n%s", len(matches), criterion)
	}
	command, moduleDir, pkgRel := matches[0][1], matches[0][2], matches[0][3]
	modFile := filepath.Join(repoRoot, filepath.FromSlash(moduleDir), "go.mod")
	modData, err := os.ReadFile(modFile)
	if err != nil {
		t.Fatalf("-C directory %s has no go.mod: %v", moduleDir, err)
	}
	modPath := ""
	for _, line := range strings.Split(string(modData), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "module" {
			modPath = fields[1]
			break
		}
	}
	const failingPkg = "github.com/mschulkind-oss/tillr-drain/internal/triage"
	if modPath == "" || !(failingPkg == modPath || strings.HasPrefix(failingPkg, modPath+"/")) {
		t.Fatalf("module path %q does not prefix the failing package %s", modPath, failingPkg)
	}
	if info, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(moduleDir), filepath.FromSlash(pkgRel))); err != nil || !info.IsDir() {
		t.Fatalf("relative package directory %s/%s does not exist", moduleDir, pkgRel)
	}
	if triage.NeedsShimCompatibleReproduction(repoRoot, command) {
		t.Fatalf("generated command %q is a whole-suite run the shim refuses", command)
	}
	if got, _, ok := triage.ExtractDefectCommandAndEvidence(criterion); !ok || got != "go test -short ./..." {
		t.Fatalf("criterion no longer yields its command: %q, %v", got, ok)
	}
}
