package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
)

// shippedBriefTemplates are the two brief templates a plan-seat brief can render from.
var shippedBriefTemplates = []string{
	filepath.Join("..", "..", "..", "tools", "tillr", "definition", "builtin", "git-lean", "brief-template.md"),
	filepath.Join("..", "..", "..", "config", "tillr", "brief-template.md"),
}

// plannedBuildStage loads one stage of the shipped planned-build@v1 workflow.
func plannedBuildStage(t *testing.T, id string) WorkflowStage {
	t.Helper()
	policy := &Policy{Seats: map[string]string{"plan": "fixture", "build": "fixture", "verify": "fixture", "review": "fixture"}}
	w, err := loadWorkflow(filepath.Join("..", "..", ".."), "planned-build@v1", policy)
	if err != nil {
		t.Fatalf("load planned-build@v1: %v", err)
	}
	for _, stage := range w.Stages {
		if stage.ID == id {
			return stage
		}
	}
	t.Fatalf("planned-build@v1 has no %q stage", id)
	return WorkflowStage{}
}

// briefSectionBody returns the text under a "## heading" line, up to the next "## " heading or
// the end of the brief.
func briefSectionBody(brief, heading string) string {
	_, after, ok := strings.Cut(brief, "\n## "+heading+"\n")
	if !ok {
		return ""
	}
	if body, _, found := strings.Cut(after, "\n## "); found {
		return body
	}
	return after
}

// stagePlanBrief stages node through LaneStager.Stage with the given template and returns the
// brief it wrote to the lane.
func stagePlanBrief(t *testing.T, template string, contextDAG bool, node WorkflowStage) string {
	t.Helper()
	f, _ := generatedFixture(t)
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	stager := &LaneStager{ContextDAG: contextDAG, Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: template}
	spec := StageSpec{
		LaneID: "lane-1", ItemID: "item-declared", RunID: "run-plan-brief", Backend: "fixture",
		BaseSHA: base, WorkingDir: WorktreeDir, Node: &node,
	}
	if err := stager.Stage(context.Background(), spec); err != nil {
		t.Fatalf("Stage(%s): %v", node.ID, err)
	}
	raw, err := os.ReadFile(filepath.Join(f.laneRoot, "lane-1", BriefFile))
	if err != nil {
		t.Fatalf("read staged brief: %v", err)
	}
	return string(raw)
}

// TestPlanSeatBriefStatesPlanContractOnShippedTemplates stages the shipped planned-build@v1 plan
// step under each template and checks that no section tells the plan step to make a commit.
func TestPlanSeatBriefStatesPlanContractOnShippedTemplates(t *testing.T) {
	t.Parallel()
	plan := plannedBuildStage(t, "plan")
	for _, template := range shippedBriefTemplates {
		t.Run(template, func(t *testing.T) {
			brief := stagePlanBrief(t, template, false, plan)
			scope := briefSectionBody(brief, "Scope and boundaries")
			report := briefSectionBody(brief, "Report shape")
			stop := briefSectionBody(brief, "Stop conditions")
			if report == "" || stop == "" || scope == "" {
				t.Fatalf("plan brief lacks Scope, Report shape or Stop conditions:\n%s", brief)
			}
			for _, section := range []struct{ name, body string }{{"Scope and boundaries", scope}, {"Report shape", report}, {"Stop conditions", stop}} {
				for _, bad := range []string{"one commit", "Make one commit", "Stop only when", "commit is made", "LEFT-UNDONE", "left_undone", "VERIFIED:", "RESULT: done."} {
					if strings.Contains(section.body, bad) {
						t.Fatalf("plan brief %s still says %q:\n%s", section.name, bad, section.body)
					}
				}
			}
			if !strings.Contains(scope, "create no commit") || !strings.Contains(report, "makes no commit") {
				t.Fatalf("plan brief does not state the read-only output contract:\nScope:\n%s\nReport:\n%s", scope, report)
			}
			if !strings.Contains(stop, "Workflow node section") {
				t.Fatalf("plan Stop conditions do not defer to the Workflow node section:\n%s", stop)
			}
			if !strings.Contains(brief, "OBSTACLE: definition") {
				t.Fatal("plan brief lost the shipped plan prompt's OBSTACLE: definition rule")
			}
			if !strings.Contains(brief, "Read only: do not change files in the target or commit.") {
				t.Fatal("plan brief lost the read-only node instruction")
			}
		})
	}
}

// TestPlanSeatBriefFiledRequestDropsWriterEndingRules renders the filed-request case directly, so
// the LEFT-UNDONE rule a filed request adds is present before the plan-seat rewrite runs.
func TestPlanSeatBriefFiledRequestDropsWriterEndingRules(t *testing.T) {
	t.Parallel()
	plan := plannedBuildStage(t, "plan")
	base := strings.Repeat("0", 40)
	for _, template := range shippedBriefTemplates {
		t.Run(template, func(t *testing.T) {
			recorded := refusalStagedItem("item-a")
			recorded.FiledRequest = true
			spec := refusalSpec(recorded.ItemID)
			spec.Node = &plan
			values, err := briefValuesFor(recorded, spec, "/workspace/target", "lane worktree", base, t.TempDir(), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			brief, err := renderBriefWithEnding(template, recorded.ItemID, values, run.EndingFooter)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(brief, "LEFT-UNDONE") || !strings.Contains(brief, "one commit in the target worktree") {
				t.Fatalf("fixture does not render the writer rules the test removes:\n%s", brief)
			}
			brief = planSeatReadOnlyBrief(brief, t.TempDir())
			for _, bad := range []string{"one commit in the target worktree", "Make one commit", "LEFT-UNDONE", "left_undone", "Stop only when"} {
				if strings.Contains(brief, bad) {
					t.Fatalf("filed-request plan brief still contains %q:\n%s", bad, brief)
				}
			}
		})
	}
}

// TestPlanSeatBriefWorkflowNodePrecedesPrecomputedContext checks that a read-only plan step's
// Workflow node section comes before the precomputed context, and that a write node keeps its
// original order and its commit contract.
func TestPlanSeatBriefWorkflowNodePrecedesPrecomputedContext(t *testing.T) {
	t.Parallel()
	plan := plannedBuildStage(t, "plan")
	build := plannedBuildStage(t, "work")
	for _, template := range shippedBriefTemplates {
		brief := stagePlanBrief(t, template, true, plan)
		if !strings.Contains(brief, "## Precomputed context\n") {
			t.Fatalf("fixture yields no precomputed context for the plan seat, so the ordering is untested:\n%s", brief)
		}
		if strings.Index(brief, "\n## Workflow node\n") < 0 || strings.Index(brief, "\n## Workflow node\n") > strings.Index(brief, "\n## Precomputed context\n") {
			t.Fatalf("%s: Workflow node must precede Precomputed context for a read-only plan step", template)
		}
		if strings.Count(brief, "\n## Workflow node\n") != 1 {
			t.Fatalf("%s: Workflow node section appears %d times, want once", template, strings.Count(brief, "\n## Workflow node\n"))
		}

		control := stagePlanBrief(t, template, true, build)
		if !strings.Contains(control, "one commit in the target worktree") {
			t.Fatalf("%s: write node lost its commit contract:\n%s", template, control)
		}
		if strings.Index(control, "\n## Workflow node\n") < strings.Index(control, "\n## Precomputed context\n") {
			t.Fatalf("%s: write node order changed; Workflow node moved above Precomputed context", template)
		}
	}
}
