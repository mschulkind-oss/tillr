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

// writeGateDecls writes the declarations under root in the given order of IDs.
func writeGateDecls(t *testing.T, root string, order []string, bodies map[string]string) {
	t.Helper()
	dir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range order {
		if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(bodies[id]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// checkBody is a declaration running `just <recipe>` at the given scope and tier.
func checkBody(id, scope, tier, recipe string) string {
	return `{"id": "` + id + `", "scope": "` + scope + `", "tier": "` + tier + `", "command": ["just", "` + recipe + `"]}`
}

func TestGateCheckReproductionChoosesAmongSeveralRecipeChecks(t *testing.T) {
	t.Parallel()
	const heavyForm = "`tillr-gate checks --heavy-tree --only %s --base HEAD --head HEAD --worktree . --logs \"$TILLR_SCRATCH_DIR/heavy-logs\"`"
	cases := []struct {
		name     string
		bodies   map[string]string
		command  string
		evidence string
		want     string
	}{
		{
			name: "two fast tree checks pick the smallest ID",
			bodies: map[string]string{
				"amb-a": checkBody("amb-a", "tree", "fast", "check-direct"),
				"amb-b": checkBody("amb-b", "tree", "fast", "check-direct"),
			},
			command: "just check-direct",
			want:    "`tillr-gate tree-check --only amb-a`",
		},
		{
			name: "evidence naming the other check picks it",
			bodies: map[string]string{
				"amb-a": checkBody("amb-a", "tree", "fast", "check-direct"),
				"amb-b": checkBody("amb-b", "tree", "fast", "check-direct"),
			},
			command:  "just check-direct",
			evidence: "FAIL in amb-b",
			want:     "`tillr-gate tree-check --only amb-b`",
		},
		{
			name: "a fast check beats a heavy one whatever the ID",
			bodies: map[string]string{
				"amb-a": checkBody("amb-a", "tree", "heavy", "check-direct"),
				"amb-b": checkBody("amb-b", "tree", "fast", "check-direct"),
			},
			command: "just check-direct",
			want:    "`tillr-gate tree-check --only amb-b`",
		},
		{
			name: "a change check does not count, the heavy tree check does",
			bodies: map[string]string{
				"amb-c": checkBody("amb-c", "change", "heavy", "check-direct"),
				"amb-d": checkBody("amb-d", "tree", "heavy", "check-direct"),
			},
			command: "just check-direct",
			want:    strings.ReplaceAll(heavyForm, "%s", "amb-d"),
		},
		{
			name: "only change checks give no command",
			bodies: map[string]string{
				"amb-c": checkBody("amb-c", "change", "heavy", "check-direct"),
				"amb-e": checkBody("amb-e", "change", "fast", "check-direct"),
			},
			command:  "just check-direct",
			evidence: "context deadline exceeded",
			want:     "",
		},
	}
	orders := [][]string{{"amb-a", "amb-b", "amb-c", "amb-d", "amb-e"}, {"amb-e", "amb-d", "amb-c", "amb-b", "amb-a"}}
	for _, tc := range cases {
		for _, order := range orders {
			root := justRootFixture(t, justFixtureBody)
			writeGateDecls(t, root, order, tc.bodies)
			cmds, _ := GateCheckReproductions(root, tc.command, tc.evidence)
			got := ""
			if len(cmds) == 1 {
				got = cmds[0]
			}
			if got != tc.want {
				t.Fatalf("%s (order %v): command = %q, want %q", tc.name, order, got, tc.want)
			}
			evidence := tc.evidence
			if evidence == "" {
				evidence = "context deadline exceeded"
			}
			text := DefectCriterionTextIn(root, tc.command, evidence, "item-a")
			if tc.want == "" {
				if !strings.Contains(text, "No shim-compatible reproduction could be derived") {
					t.Fatalf("%s: criterion lacks the no-reproduction text: %q", tc.name, text)
				}
				continue
			}
			if !strings.Contains(text, tc.want) || strings.Contains(text, "`just check-direct` completes") {
				t.Fatalf("%s: criterion = %q", tc.name, text)
			}
		}
	}
}

func TestGateCheckReproductionTwoFastChecksNeedNoWholeSuiteRun(t *testing.T) {
	t.Parallel()
	for _, order := range [][]string{{"amb-a", "amb-b"}, {"amb-b", "amb-a"}} {
		root := justRootFixture(t, justFixtureBody)
		writeGateDecls(t, root, order, map[string]string{
			"amb-a": checkBody("amb-a", "tree", "fast", "check-direct"),
			"amb-b": checkBody("amb-b", "tree", "fast", "check-direct"),
		})
		text := DefectCriterionTextIn(root, "just check-direct", "context deadline exceeded", "item-a")
		if !strings.Contains(text, "`tillr-gate tree-check --only amb-a`") {
			t.Fatalf("criterion lacks amb-a: %q", text)
		}
		if strings.Contains(text, "completes") {
			t.Fatalf("criterion names the whole-suite run: %q", text)
		}
	}
}

func TestGateCheckReproductionMultiRecipeCommand(t *testing.T) {
	t.Parallel()
	const command = "just format check-direct check-dep"
	both := map[string]string{
		"direct-fast": checkBody("direct-fast", "tree", "fast", "check-direct"),
		"dep-heavy":   checkBody("dep-heavy", "tree", "heavy", "check-dep"),
	}
	for _, order := range [][]string{{"direct-fast", "dep-heavy"}, {"dep-heavy", "direct-fast"}} {
		root := justRootFixture(t, justFixtureBody)
		writeGateDecls(t, root, order, both)
		text := DefectCriterionTextIn(root, command, "context deadline exceeded", "item-a")
		if !strings.Contains(text, "`tillr-gate tree-check --only direct-fast`") ||
			!strings.Contains(text, "--heavy-tree --only dep-heavy") {
			t.Fatalf("multi-recipe criterion lacks a check: %q", text)
		}
		if strings.Contains(text, "--only format") || strings.Contains(text, "recipe format") || strings.Contains(text, "completes") {
			t.Fatalf("multi-recipe criterion names format or the whole-suite run: %q", text)
		}
	}
	// Without the check-dep declaration, check-dep has no check and is named as such.
	root := justRootFixture(t, justFixtureBody)
	writeGateDecls(t, root, []string{"direct-fast", "dep-heavy"}, both)
	if err := os.Remove(filepath.Join(root, "tools", "gate", "checks", "dep-heavy.json")); err != nil {
		t.Fatal(err)
	}
	text := DefectCriterionTextIn(root, command, "context deadline exceeded", "item-a")
	if !strings.Contains(text, "`tillr-gate tree-check --only direct-fast`") {
		t.Fatalf("criterion lacks direct-fast: %q", text)
	}
	if !strings.Contains(text, "No shim-compatible reproduction could be derived for recipe check-dep.") {
		t.Fatalf("criterion lacks the check-dep sentence: %q", text)
	}
	if strings.Contains(text, "recipe format") || strings.Contains(text, "--only format") {
		t.Fatalf("criterion names format: %q", text)
	}
}
