package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
)

// A rendered brief is read by a worker that nobody answers, so everything in it is
// addressed to that worker. Measured on 2026-11-18 by replaying a captured request: the template's
// author notes, an HTML comment describing the template itself, were the first thing in
// every brief, and removing them alone turned a Sol 6.2 stop-point replay from 0 of 8
// continuing to 8 of 8. The brief also has to say that the run is unattended and what
// its goal is, because a run that reports instead of working is read as finished.
func TestARenderedBriefIsAddressedToAnUnattendedWorker(t *testing.T) {
	t.Parallel()
	recorded := refusalStagedItem("item-a")
	spec := refusalSpec(recorded.ItemID)
	values, err := briefValuesFor(recorded, spec, "/wt", "lane worktree", strings.Repeat("0", 40), "/lane/durable", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	template, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"))
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := renderBrief(template, recorded.ItemID, values)
	if err != nil {
		t.Fatalf("rendering the tracked template: %v", err)
	}
	if strings.Contains(rendered, "<!--") || strings.Contains(rendered, "-->") {
		t.Fatalf("the rendered brief still carries the template's own comments:\n%s", rendered)
	}
	lines := strings.Split(rendered, "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[2], "You are running unattended: nobody reads or answers your messages") {
		t.Fatalf("the brief does not open by saying the run is unattended:\n%s", strings.Join(lines[:min(len(lines), 6)], "\n"))
	}
	if strings.Contains(rendered, "paste its output in your report") || strings.Contains(rendered, "each verification command with its output") {
		t.Fatalf("worker brief requests a verification inventory:\n%s", rendered)
	}
	shape := rendered[strings.Index(rendered, "## Report shape"):]
	for _, want := range []string{
		"The goal of this run is one commit in the target",
		"Your final message on success ends with one concise `VERIFIED: <the verification you ran and its result>` line, then `RESULT: done`",
		"The `VERIFIED:` line is optional; a report without it is not refused",
		"The only other ending is an **obstacle**",
		"`OBSTACLE:`",
		"are not obstacles, and are work to continue",
	} {
		if !strings.Contains(shape, want) {
			t.Fatalf("Report shape does not state %q:\n%s", want, shape)
		}
	}
}

func TestConflictCheckBriefNamesWritableVerdictOutput(t *testing.T) {
	stager := &LaneStager{Root: t.TempDir()}
	node := WorkflowStage{ID: "check", Seat: "review", Access: "read_only", Outputs: map[string]string{"verdict": "json"}}
	brief, err := stager.workflowNodeBrief(StageSpec{RunID: "run-check", Node: &node}, "", false, "")
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(nodeOutputsDir(stager.Root, "run-check"), "verdict")
	if !strings.Contains(brief, "Output verdict (json): "+wantPath) {
		t.Fatalf("brief does not name writable absolute verdict output %q:\n%s", wantPath, brief)
	}
	configPath := filepath.Join("..", "..", "..", "config", "tillr", "workflows", "conflict-answer@v1.json")
	config, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, instruction := range []string{"absolute output path for `verdict`", "do not write to a relative `artifacts/verdict` path", "target worktree is read-only"} {
		if !strings.Contains(string(config), instruction) {
			t.Errorf("conflict-answer review prompt missing %q", instruction)
		}
	}
}

func TestConflictCheckBriefIncludesExactVerdictJSONFields(t *testing.T) {
	stager := &LaneStager{Root: t.TempDir()}
	node := WorkflowStage{
		ID: "check", Seat: "review", Access: "read_only", Ending: "verdict",
		Outputs: map[string]string{"verdict": "json"},
	}
	brief, err := stager.workflowNodeBrief(StageSpec{
		RunID: "run-check", Node: &node,
		BlockConflict: &item.Conflict{ConflictID: "conflict-a"},
	}, "", false, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		"verdict", "read_paths", "contradictions", "corrections",
		"category", "path", "claim", "checked", "symbol_or_key", "actual", "old", "new",
	} {
		if !strings.Contains(brief, field) {
			t.Errorf("conflict check brief does not name exact JSON field %q:\n%s", field, brief)
		}
	}
	for _, instruction := range []string{"Required top-level JSON fields", "Optional top-level field", "no other field is accepted"} {
		if !strings.Contains(brief, instruction) {
			t.Errorf("conflict check brief does not state %q:\n%s", instruction, brief)
		}
	}
}

func TestStagedWorkerBriefForbidsPollingForMachineOrOutsideCondition(t *testing.T) {
	backends := filepath.Join("..", "..", "tillr-run", "backends")
	wantPhrases := []string{
		"cannot change what other lanes, gates, and proofs are doing",
		"Do not wait or poll for",
		"machine to become idle, for another run to end, or for an outside resource to appear",
		"end at once with the obstacle",
		"`owner`",
		"`definition`",
	}
	for _, capability := range []string{run.EndingFooter, run.EndingCallSuspends} {
		t.Run(capability, func(t *testing.T) {
			ctx := context.Background()
			f := newRefusalLoopFixture(t, "item-a")
			stager := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join(backends, "brief-template.md")}
			l := f.loop(t, &continuationSteps{}, stager)
			d := f.decisions()[0]
			adapter := filepath.Join(backends, "pi", "run-pi")
			d.RunRequest.Command = []string{adapter}
			l.endingCapabilities = map[string]string{adapter: capability}
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			staged, err := l.stageDispatches(ctx, []Decision{d}, base, &LoopResult{})
			if err != nil || len(staged) != 1 {
				t.Fatalf("stage: %v %v", staged, err)
			}
			raw, err := os.ReadFile(filepath.Join(l.laneDirPath(d.LaneID), BriefFile))
			if err != nil {
				t.Fatal(err)
			}
			brief := string(raw)
			for _, want := range wantPhrases {
				if !strings.Contains(brief, want) {
					t.Fatalf("staged %s brief missing %q:\n%s", capability, want, brief)
				}
			}
		})
	}
	t.Run("non-landing", func(t *testing.T) {
		recorded := refusalStagedItem("item-a")
		spec := refusalSpec(recorded.ItemID)
		values, err := briefValuesFor(recorded, spec, "/wt", "plain", strings.Repeat("0", 40), "/lane/durable", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		values = append(values, briefValue{Placeholder: "DURABLE_DIR", Text: "/lane/durable"})
		template, err := filepath.Abs(filepath.Join(backends, "brief-template-non-landing.md"))
		if err != nil {
			t.Fatal(err)
		}
		rendered, err := renderBrief(template, recorded.ItemID, values)
		if err != nil {
			t.Fatalf("rendering non-landing template: %v", err)
		}
		for _, want := range wantPhrases {
			if !strings.Contains(rendered, want) {
				t.Fatalf("rendered non-landing brief missing %q:\n%s", want, rendered)
			}
		}
	})
}

func TestStagedWorkerBriefTrunkChecksGuidance(t *testing.T) {
	backends := filepath.Join("..", "..", "tillr-run", "backends")
	wantPhrases := []string{
		"exact trunk proof check IDs",
		"Facts carried",
		"exact reproducing commands",
		"change-scoped gate checks cannot be waited on as trunk checks",
	}
	forbiddenPhrases := []string{
		"the failing gate check ids",
		"the failing check ids",
	}
	templates := []struct {
		name string
		path string
	}{
		{name: "backends", path: filepath.Join(backends, "brief-template.md")},
		{name: "repo-config", path: filepath.Join("..", "..", "..", "config", "tillr", "brief-template.md")},
	}
	for _, tpl := range templates {
		for _, capability := range []string{run.EndingFooter, run.EndingCallSuspends} {
			t.Run(tpl.name+"/"+capability, func(t *testing.T) {
				ctx := context.Background()
				f := newRefusalLoopFixture(t, "item-a")
				stager := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: tpl.path}
				l := f.loop(t, &continuationSteps{}, stager)
				d := f.decisions()[0]
				adapter := filepath.Join(backends, "pi", "run-pi")
				d.RunRequest.Command = []string{adapter}
				l.endingCapabilities = map[string]string{adapter: capability}
				base := runGit(t, f.root, "rev-parse", TrunkRef)
				staged, err := l.stageDispatches(ctx, []Decision{d}, base, &LoopResult{})
				if err != nil || len(staged) != 1 {
					t.Fatalf("stage: %v %v", staged, err)
				}
				raw, err := os.ReadFile(filepath.Join(l.laneDirPath(d.LaneID), BriefFile))
				if err != nil {
					t.Fatal(err)
				}
				brief := string(raw)
				for _, forbidden := range forbiddenPhrases {
					if strings.Contains(brief, forbidden) {
						t.Fatalf("staged %s (%s) brief still contains %q:\n%s", tpl.name, capability, forbidden, brief)
					}
				}
				for _, want := range wantPhrases {
					if !strings.Contains(brief, want) {
						t.Fatalf("staged %s (%s) brief missing %q:\n%s", tpl.name, capability, want, brief)
					}
				}
			})
		}
	}
	t.Run("non-landing", func(t *testing.T) {
		recorded := refusalStagedItem("item-a")
		spec := refusalSpec(recorded.ItemID)
		values, err := briefValuesFor(recorded, spec, "/wt", "plain", strings.Repeat("0", 40), "/lane/durable", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		values = append(values, briefValue{Placeholder: "DURABLE_DIR", Text: "/lane/durable"})
		template, err := filepath.Abs(filepath.Join(backends, "brief-template-non-landing.md"))
		if err != nil {
			t.Fatal(err)
		}
		rendered, err := renderBrief(template, recorded.ItemID, values)
		if err != nil {
			t.Fatalf("rendering non-landing template: %v", err)
		}
		for _, forbidden := range forbiddenPhrases {
			if strings.Contains(rendered, forbidden) {
				t.Fatalf("rendered non-landing brief still contains %q:\n%s", forbidden, rendered)
			}
		}
		for _, want := range wantPhrases {
			if !strings.Contains(rendered, want) {
				t.Fatalf("rendered non-landing brief missing %q:\n%s", want, rendered)
			}
		}
	})
	t.Run("classify-matches-guidance", func(t *testing.T) {
		proof := map[string]bool{"go-test-tillr-drain": true}
		other := map[string]string{
			"go-affected": "diff",
			"go-build":    "changed",
			"go-vet":      "changed",
		}
		if got := triage.ClassifyTrunkObstacle(parseObstacle("OBSTACLE: trunk\nCHECKS: go-test-tillr-drain\nBASE: 0123456\nRESULT: blocked"), proof, other); got.Kind != triage.TrunkObstacleProofChecks {
			t.Fatalf("proof check kind = %v, want TrunkObstacleProofChecks (rejected=%+v)", got.Kind, got.Rejected)
		}
		if got := triage.ClassifyTrunkObstacle(parseObstacle("OBSTACLE: trunk\nCHECKS: go -C tools/tillr-drain test ./drain -run '^TestFoo$'\nBASE: 0123456\nRESULT: blocked"), proof, other); got.Kind != triage.TrunkObstaclePlainCommand {
			t.Fatalf("reproducing command kind = %v, want TrunkObstaclePlainCommand (rejected=%+v)", got.Kind, got.Rejected)
		}
		for _, gateCheck := range []string{"go-affected", "go-build", "go-vet"} {
			if got := triage.ClassifyTrunkObstacle(parseObstacle("OBSTACLE: trunk\nCHECKS: "+gateCheck+"\nBASE: 0123456\nRESULT: blocked"), proof, other); got.Kind != triage.TrunkObstacleInvalid {
				t.Fatalf("change-scoped gate check %q kind = %v, want TrunkObstacleInvalid", gateCheck, got.Kind)
			}
		}
	})
}

func TestConfigBriefTemplateSlimmedAndPreflightValid(t *testing.T) {
	t.Parallel()
	tplPath := filepath.Join("..", "..", "..", "config", "tillr", "brief-template.md")
	raw, err := os.ReadFile(tplPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if len(raw) >= 9000 {
		t.Fatalf("config/tillr/brief-template.md static boilerplate is %d bytes, want < 9000 bytes", len(raw))
	}
	requiredHeadings := []string{
		"Header",
		"Task",
		"Scope and boundaries",
		"Seats",
		"Settled decisions",
		"Facts carried",
		"Method",
		"Verification commands",
		"Report shape",
		"Stop conditions",
	}
	lines := strings.Split(text, "\n")
	for _, heading := range requiredHeadings {
		found := false
		for _, line := range lines {
			if strings.HasPrefix(line, "## "+heading) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("config/tillr/brief-template.md missing required preflight heading %q", heading)
		}
	}
	requiredPlaceholders := []string{
		"{{ITEM_ID}}",
		"{{TITLE}}",
		"{{RUN_ID}}",
		"{{BACKEND}}",
		"{{BASE_SHA}}",
		"{{TARGET}}",
		"{{TARGET_KIND}}",
		"{{DATE}}",
		"{{TIMEOUT_SECONDS}}",
		"{{TASK}}",
		"{{CRITERION_1}}",
		"{{OUT_OF_FENCE_PATHS}}",
		"{{SEAT_LINES}}",
		"{{SETTLED}}",
		"{{FACTS}}",
		"{{METHOD}}",
		"{{VERIFICATION}}",
		"{{LEFT_UNDONE_RULE}}",
	}
	for _, ph := range requiredPlaceholders {
		if !strings.Contains(text, ph) {
			t.Errorf("config/tillr/brief-template.md missing placeholder %s", ph)
		}
	}
	recorded := refusalStagedItem("item-a")
	spec := refusalSpec(recorded.ItemID)
	values, err := briefValuesFor(recorded, spec, "/wt", "lane worktree", strings.Repeat("0", 40), "/lane/durable", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, capability := range []string{run.EndingFooter, run.EndingCallSuspends} {
		rendered, err := renderBriefWithEnding(tplPath, recorded.ItemID, values, capability)
		if err != nil {
			t.Fatalf("renderBriefWithEnding(%s): %v", capability, err)
		}
		if strings.Contains(rendered, "<!--") || strings.Contains(rendered, "-->") {
			t.Errorf("rendered brief (%s) still contains HTML comments", capability)
		}
	}
}
