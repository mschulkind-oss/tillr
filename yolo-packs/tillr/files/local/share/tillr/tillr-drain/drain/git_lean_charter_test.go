package drain

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
)

func TestGitLeanCharterLoadsAndValidates(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	charterDir := filepath.Join(root, "config", "tillr", "charters", "git-lean")

	defPath := filepath.Join(charterDir, "definition.json")
	def, err := definition.Load(defPath)
	if err != nil {
		t.Fatalf("definition.Load(%s): %v", defPath, err)
	}
	if def.Name != "git-lean" {
		t.Fatalf("definition.Name = %q, want %q", def.Name, "git-lean")
	}
	if def.Completes != "landing" {
		t.Fatalf("definition.Completes = %q, want %q", def.Completes, "landing")
	}
	if len(def.Prerequisites) != 0 {
		t.Fatalf("definition.Prerequisites = %v, want empty", def.Prerequisites)
	}
	if def.Hooks != nil {
		t.Fatalf("definition.Hooks = %+v, want nil", def.Hooks)
	}
	if def.BriefTemplate != "config/tillr/charters/git-lean/brief-template.md" {
		t.Fatalf("definition.BriefTemplate = %q, want config/tillr/charters/git-lean/brief-template.md", def.BriefTemplate)
	}

	wfPath := filepath.Join(charterDir, "workflows", "single-worker@v1.json")
	var out bytes.Buffer
	if !CheckWorkflows(root, wfPath, &out) {
		t.Fatalf("CheckWorkflows(%s) failed:\n%s", wfPath, out.String())
	}
	if !strings.Contains(out.String(), "nodes=1 depth=1 fan-out=0") {
		t.Fatalf("unexpected CheckWorkflows summary: %s", out.String())
	}

	rawWF, err := os.ReadFile(wfPath)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", wfPath, err)
	}
	wf, err := workflow.DecodeWorkflow(rawWF, "single-worker@v1")
	if err != nil {
		t.Fatalf("DecodeWorkflow(%s): %v", wfPath, err)
	}
	if wf.Name != "single-worker" || wf.Version != 1 || len(wf.Stages) != 1 || len(wf.Edges) != 0 {
		t.Fatalf("decoded workflow = %+v, want single work stage and 0 edges", wf)
	}
	if wf.Stages[0].ID != "work" || wf.Stages[0].Kind != "agent" || wf.Stages[0].Seat != "build" || wf.Stages[0].Access != "write" {
		t.Fatalf("stage[0] = %+v, want work/agent/build/write", wf.Stages[0])
	}

	for _, capability := range []string{run.EndingFooter, run.EndingCallSuspends} {
		t.Run(capability, func(t *testing.T) {
			tplPath := filepath.Join(root, filepath.FromSlash(def.BriefTemplate))
			recorded := refusalStagedItem("item-a")
			spec := refusalSpec(recorded.ItemID)
			values, err := briefValuesFor(recorded, spec, "/wt", "lane worktree", strings.Repeat("0", 40), "/lane/durable", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			rendered, err := renderBriefWithEnding(tplPath, recorded.ItemID, values, capability)
			if err != nil {
				t.Fatalf("renderBriefWithEnding(%s, %s): %v", tplPath, capability, err)
			}
			if strings.Contains(rendered, "{{") {
				t.Fatalf("rendered brief still contains unfilled placeholder:\n%s", rendered)
			}
			// CallEndingBrief replaces Report shape with Finishing and drops everything after it.
			headings := []string{
				"## Header",
				"## Task",
				"## Scope and boundaries",
				"## Seats",
				"## Settled decisions",
				"## Facts carried",
				"## Method",
				"## Verification commands",
			}
			if capability == run.EndingCallSuspends {
				headings = append(headings, "## Finishing")
			} else {
				headings = append(headings, "## Report shape", "## Stop conditions")
			}
			for _, heading := range headings {
				if !strings.Contains(rendered, heading) {
					t.Fatalf("rendered brief missing required heading %q", heading)
				}
			}
		})
	}
}
