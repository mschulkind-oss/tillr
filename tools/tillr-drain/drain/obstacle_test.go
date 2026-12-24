package drain

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
)

// The worker's endings are judged by two readers: this package, and the pi adapter's
// keep-going extension, which answers a missing output inside the session. Both are tested
// against the one case file, so the two cannot disagree about what an obstacle is.
func TestAWorkerEndsWithItsCommitOrACompleteObstacle(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "tillr-run", "backends", "pi", "testdata", "obstacle-cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name   string `json:"name"`
		Report string `json:"report"`
		Ending bool   `json:"ending"`
		Kind   string `json:"kind"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 10 {
		t.Fatalf("the case file holds %d cases", len(cases))
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			problem := workerEndingProblem(c.Report)
			if (problem == "") != c.Ending {
				t.Fatalf("ending=%v, problem %q", problem == "", problem)
			}
			if c.Kind != "" {
				if got := parseObstacle(c.Report).Kind; got != c.Kind {
					t.Fatalf("kind %q, want %q", got, c.Kind)
				}
			}
			if !c.Ending && !strings.Contains(missingOutputDetail(problem), "OBSTACLE: <kind>") {
				t.Fatal("a missing output is returned without the contract")
			}
		})
	}
}

func TestParseObstacleRecoversMissingNewlineBeforeObstacle(t *testing.T) {
	t.Parallel()
	report := "RESULT: blockedOBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: collided with the current design\n"
	o := parseObstacle(report)
	if o.Kind != ObstacleDefinition || o.Problem != "" {
		t.Fatalf("parsed obstacle = %+v, problem %q", o, o.Problem)
	}
	if got := o.Field("EVIDENCE"); got != "collided with the current design" {
		t.Fatalf("evidence = %q", got)
	}
}

func TestAnObstacleFieldRunsToTheNextField(t *testing.T) {
	t.Parallel()
	o := parseObstacle("OBSTACLE: tooling\nCOMMAND: go test ./...\nEVIDENCE:\npanic: timed out\nTestX (10m0s)\nPATHS: a.go, b.go\nRESULT: blocked")
	if o.Field("EVIDENCE") != "panic: timed out\nTestX (10m0s)" {
		t.Fatalf("evidence %q", o.Field("EVIDENCE"))
	}
	if got := strings.Join(o.List("PATHS"), "|"); got != "a.go|b.go" {
		t.Fatalf("paths %q", got)
	}
}

// Each kind the design seat takes is handed over with its own instruction, and the kinds
// the loop acts on itself need none.
func TestEachDesignKindCarriesItsOwnInstruction(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, kind := range []string{ObstacleDefinition, ObstacleOwner, ObstacleSeat} {
		text := obstacleDesignInstruction(Obstacle{Kind: kind, Fields: map[string]string{"QUESTION": "q?", "TRIED": "t", "MISSING": "m"}})
		if text == "" || seen[text] {
			t.Fatalf("%s: instruction %q", kind, text)
		}
		seen[text] = true
	}
	for _, kind := range []string{ObstacleTrunk, ObstacleTooling, ObstacleAccess} {
		if obstacleDesignInstruction(Obstacle{Kind: kind}) != "" {
			t.Fatalf("%s is the loop's to act on, not the design seat's", kind)
		}
	}
}

func TestRequestObstacleDesignInstructionCarriesProvenanceRule(t *testing.T) {
	t.Parallel()
	const wantSentence = "A decision the designer or operator made (including a filed request and any mechanism, format, field names, or rejected alternatives the design seat writes) is recorded as theirs — never presented as the owner's ruling, and marked in prose and Decision Ledger rows as the designer's (or from an operator request) that the owner may overturn — and only a quoted owner statement is recorded as an owner ruling (quoting the owner's dated words verbatim)."
	seen := map[string]bool{}
	for _, kind := range []string{ObstacleDefinition, ObstacleOwner, ObstacleSeat} {
		text := requestObstacleDesignInstruction(Obstacle{Kind: kind, Fields: map[string]string{"PATHS": "x.go", "QUESTION": "q?", "TRIED": "t", "MISSING": "m"}})
		if text == "" || seen[text] {
			t.Fatalf("%s: instruction %q", kind, text)
		}
		if !strings.Contains(text, wantSentence) {
			t.Fatalf("%s: request obstacle instruction omits provenance rule:\n%s", kind, text)
		}
		if !strings.Contains(text, "has no item block") {
			t.Fatalf("%s: request obstacle instruction omits no-item-block rule:\n%s", kind, text)
		}
		seen[text] = true
	}
	for _, kind := range []string{ObstacleTrunk, ObstacleTooling, ObstacleAccess} {
		if requestObstacleDesignInstruction(Obstacle{Kind: kind}) != "" {
			t.Fatalf("%s is the loop's to act on, not the design seat's", kind)
		}
	}
}

// A generated repair has no block to amend, so its obstacles that need a ruling reach the
// owner with a question written from them, and its other reports go back to its worker.
func TestAGeneratedRepairsObstacleIsAnOwnerQuestion(t *testing.T) {
	t.Parallel()
	def := parseObstacle("OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: the criterion contradicts the tree\nRESULT: blocked")
	q := generatedQuestion("fixer-main-abc", def)
	if !strings.Contains(q, "c1") || !strings.Contains(q, "contradicts the tree") {
		t.Fatalf("question %q", q)
	}
	// A report naming the retired fence obstacle is a missing output, not an ending.
	retiredFence := parseObstacle("OBSTACLE: fence\nPATHS: tools/a.go\nEVIDENCE: the test lives there\nRESULT: blocked")
	if retiredFence.Problem == "" {
		t.Fatalf("retired fence obstacle was accepted as valid: %+v", retiredFence)
	}
	if generatedQuestion("fixer-main-abc", parseObstacle("OBSTACLE: trunk\nCHECKS: x\nBASE: y\nRESULT: blocked")) != "" {
		t.Fatal("a trunk obstacle is not a question for the owner")
	}
	if !IsGeneratedRepair("fixer-main-abc") || !IsGeneratedRepair(DefectItemID("go test")) || IsGeneratedRepair("item_041") {
		t.Fatal("generated repair ids")
	}
}

// The defect item is named by its command alone, so two reports of the same defect from
// two items attach to one item.
func TestADefectItemIsNamedByItsCommand(t *testing.T) {
	t.Parallel()
	a := DefectItemID("go test  ./tools/tillr-drain/...")
	b := DefectItemID("go test ./tools/tillr-drain/...\n")
	if a != b || !IsDefectItem(a) || len(a) != len(DefectItemPrefix)+12 {
		t.Fatalf("ids %q %q", a, b)
	}
	if DefectItemID("go test ./tools/tillr-run/...") == a {
		t.Fatal("two commands share a defect item")
	}
}

// Non-empty escalate policy entries are refused by CheckEscalate.
func TestPolicyRejectsNonEmptyEscalate(t *testing.T) {
	t.Parallel()
	bad := Policy{Seats: map[string]string{"build": "pi"}, Backends: map[string]Backend{"pi": {}}, Escalate: map[string][]string{"build": {"nope"}}}
	if bad.CheckEscalate() == nil {
		t.Fatal("a non-empty escalation list was accepted")
	}
	unknownSeat := Policy{Seats: map[string]string{"build": "pi"}, Backends: map[string]Backend{"pi": {}}, Escalate: map[string][]string{"desk": {"pi"}}}
	if unknownSeat.CheckEscalate() == nil {
		t.Fatal("a non-empty escalation list for an unmapped seat was accepted")
	}
	empty := Policy{Seats: map[string]string{"build": "pi"}, Backends: map[string]Backend{"pi": {}}, Escalate: map[string][]string{"build": {}}}
	if err := empty.CheckEscalate(); err != nil {
		t.Fatalf("empty escalation list refused: %v", err)
	}
}

// Every shipped policy passes Check without non-empty escalation lists.
func TestTheShippedPoliciesPassCheckWithoutEscalation(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob(filepath.Join("..", "..", "..", "config", "tillr", "backend-policy*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("policies %v: %v", paths, err)
	}
	for _, path := range paths {
		p, err := LoadPolicyAt("../../..", path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for seat, list := range p.Escalate {
			if len(list) > 0 {
				t.Fatalf("%s: escalate.%s is non-empty: %v", path, seat, list)
			}
		}
	}
}

func TestDefinitionObstacleCarriesOptionalDecisions(t *testing.T) {
	t.Parallel()
	if got := obstacleRequired[ObstacleDefinition]; !slices.Equal(got, []string{"CRITERIA", "EVIDENCE"}) {
		t.Fatalf("definition requires %v", got)
	}
	with := parseObstacle("OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks D-X1\nDECISIONS: D-X1, docs/a.md#R-2\nRESULT: blocked")
	if with.Problem != "" || with.Field("DECISIONS") != "D-X1, docs/a.md#R-2" || with.Field("EVIDENCE") != "breaks D-X1" {
		t.Fatalf("with decisions: %+v", with)
	}
	if got := formatObstacleReport(with); !strings.Contains(got, "DECISIONS: D-X1, docs/a.md#R-2\n") {
		t.Fatalf("report drops decisions:\n%s", got)
	}
	without := parseObstacle("OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks D-X1\nRESULT: blocked")
	if without.Problem != "" {
		t.Fatalf("omitting decisions is a problem: %+v", without)
	}
	if got := formatObstacleReport(without); strings.Contains(got, "DECISIONS") {
		t.Fatalf("report invents decisions:\n%s", got)
	}
	if !strings.Contains(ObstacleContract, "DECISIONS") {
		t.Fatal("ObstacleContract does not name DECISIONS")
	}
}

func TestRequestObstacleDesignInstructionRespectsSettledDecisions(t *testing.T) {
	t.Parallel()
	text := requestObstacleDesignInstruction(Obstacle{Kind: ObstacleDefinition})
	if strings.Contains(text, "decision ledger under docs/ so the recorded decision matches the request") {
		t.Fatalf("instruction still overwrites the ledger:\n%s", text)
	}
	for _, want := range []string{"owner ruling", "NEXT-ACTOR: build", "NEXT-ACTOR: owner", "has no item block"} {
		if !strings.Contains(text, want) {
			t.Fatalf("instruction omits %q:\n%s", want, text)
		}
	}
}

func TestNoResetRuleInObstacleContractAndStagedBriefs(t *testing.T) {
	t.Parallel()
	wants := []string{
		"git checkout -- .",
		"git restore .",
		"git reset --hard",
		"git clean",
		"before raising an obstacle or parking",
		"working tree",
	}
	for _, want := range wants {
		if !strings.Contains(ObstacleContract, want) {
			t.Errorf("ObstacleContract omits %q", want)
		}
	}
	recorded := stagedItem{
		ItemID: "item-test",
		Title:  "Test item",
		Task:   "Fix test.",
		Criteria: []struct {
			CriterionID string `json:"criterion_id"`
			Text        string `json:"text"`
		}{{CriterionID: "c1", Text: "Criterion one."}},
	}
	spec := StageSpec{
		ItemID:     "item-test",
		RunID:      "run-test",
		Backend:    "fixture",
		BaseSHA:    "0123456789abcdef0123456789abcdef01234567",
		WorkingDir: WorktreeDir,
	}
	values, err := briefValuesFor(recorded, spec, "/tmp/lane/worktree", "lane worktree", "", "/tmp/durable", time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		filepath.Join("..", "..", "..", "config", "tillr", "brief-template.md"),
	} {
		for _, capability := range []string{run.EndingFooter, run.EndingCallSuspends} {
			brief, err := renderBriefWithEnding(rel, "item-test", values, capability)
			if err != nil {
				t.Fatalf("renderBriefWithEnding(%s, %s): %v", rel, capability, err)
			}
			normalized := strings.Join(strings.Fields(brief), " ")
			for _, want := range wants {
				if !strings.Contains(normalized, want) {
					t.Errorf("%s (%s) omits %q", rel, capability, want)
				}
			}
		}
	}
}
