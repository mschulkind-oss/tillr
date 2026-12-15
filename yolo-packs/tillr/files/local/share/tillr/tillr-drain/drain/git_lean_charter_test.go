package drain

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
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

	judgePath := filepath.Join(charterDir, "workflows", "work-then-judge@v1.json")
	out.Reset()
	if !CheckWorkflows(root, judgePath, &out) {
		t.Fatalf("CheckWorkflows(%s) failed:\n%s", judgePath, out.String())
	}
	if !strings.Contains(out.String(), "nodes=2 depth=2 fan-out=1 expansion-depth=0") {
		t.Fatalf("unexpected CheckWorkflows summary: %s", out.String())
	}
	rawJudge, err := os.ReadFile(judgePath)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", judgePath, err)
	}
	judgeWF, err := workflow.DecodeWorkflow(rawJudge, "work-then-judge@v1")
	if err != nil {
		t.Fatalf("DecodeWorkflow(%s): %v", judgePath, err)
	}
	if judgeWF.Name != "work-then-judge" || judgeWF.Version != 1 || len(judgeWF.Stages) != 2 || len(judgeWF.Edges) != 1 {
		t.Fatalf("decoded workflow = %+v, want work and judge stages with 1 edge", judgeWF)
	}
	if judgeWF.Stages[0].ID != "work" || judgeWF.Stages[0].Seat != "build" || judgeWF.Stages[0].Access != "write" {
		t.Fatalf("stage[0] = %+v, want work/build/write", judgeWF.Stages[0])
	}
	if judgeWF.Stages[1].ID != "judge" || judgeWF.Stages[1].Seat != "review" || judgeWF.Stages[1].Access != "read_only" {
		t.Fatalf("stage[1] = %+v, want judge/review/read_only", judgeWF.Stages[1])
	}
	if judgeWF.Edges[0].From != "work" || judgeWF.Edges[0].To != "judge" {
		t.Fatalf("edge[0] = %+v, want work -> judge", judgeWF.Edges[0])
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

// gitLeanSteps validates each item state move against the stored definition, the way the
// store's own item transitions do, instead of writing the state column unconditionally.
type gitLeanSteps struct {
	*defaultWorkflowSteps
}

func (s *gitLeanSteps) ItemState(ctx context.Context, id, runID, state string, waiting ...item.WaitingOn) error {
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.WriteTx(ctx, func(tx *store.Tx) error {
		rd := tx.Reader()
		def, err := definition.ForReader(rd)
		if err != nil {
			return err
		}
		var from string
		if err := rd.QueryRow(`SELECT state FROM items WHERE item_id=?`, id).Scan(&from); err != nil {
			return err
		}
		if !def.Parsed.Allows(from, state) {
			return fmt.Errorf("git-lean definition forbids %s -> %s for %s", from, state, id)
		}
		_, err = tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, state, id)
		return err
	})
}

// gitLeanCharterFixture is the refusal-loop repository with the git-lean definition recorded in
// the store, its brief template staged, the git-lean single-worker workflow committed in the
// repository, and item-a queued on the build seat.
func gitLeanCharterFixture(t *testing.T) (refusalLoopFixture, *Loop, *gitLeanSteps) {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	charterDir := filepath.Join(root, "config", "tillr", "charters", "git-lean")
	defContent, err := os.ReadFile(filepath.Join(charterDir, "definition.json"))
	if err != nil {
		t.Fatal(err)
	}

	f := newRefusalLoopFixtureWithLanes(t, 2, "item-a")
	ctx := context.Background()
	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(ctx, s, defContent); err != nil {
		_ = s.Close()
		t.Fatalf("definition.Set(git-lean): %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET seat='build', workflow='' WHERE item_id='item-a'`)
		return err
	})
	workflowDir := filepath.Join(f.root, "config", "tillr", "workflows")
	if err := os.MkdirAll(workflowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	workflowBytes, err := os.ReadFile(filepath.Join(charterDir, "workflows", "single-worker@v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workflowDir, "single-worker@v1.json"), workflowBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "add", "config/tillr/workflows/single-worker@v1.json")
	runGit(t, f.root, "commit", "-qm", "load git-lean single-worker workflow")

	stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join(charterDir, "brief-template.md")}
	steps := &gitLeanSteps{&defaultWorkflowSteps{&workflowSteps{t: t, f: f}}}
	l := f.loop(t, steps, stage)
	holdWALKeeper(t, f.storePath)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Policy.Seats = map[string]string{"build": "fixture", "scout": "fixture", "design": "fixture", "plan": "fixture", "review": "fixture"}
	return f, l, steps
}

// TestGitLeanCharterEndToEndSingleWorker runs one item through the git-lean charter from
// in-queue to landed: one work node, the gate as the judge, then the landing. No classify,
// design, plan, scout or compliance run may be created.
// Run, Gate, Land and ItemState are in-process stubs; the Loop.pass state machine that calls
// them is the real one, so the sequencing and the stored definition are exercised for real.
func TestGitLeanCharterEndToEndSingleWorker(t *testing.T) {
	f, l, steps := gitLeanCharterFixture(t)
	result := &LoopResult{}
	for i := 0; i < 8; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if len(steps.runs) != 1 {
		t.Fatalf("runs = %+v, want exactly one work node run", steps.runs)
	}
	req := steps.runs[0]
	if req.NodeID != "work" || req.Workflow != singleWorkerWorkflow || req.Seat != "build" {
		t.Fatalf("run = %+v, want work node on %s with seat build", req, singleWorkerWorkflow)
	}
	if steps.gates != 1 {
		t.Fatalf("gates = %d, want 1 (judge before landing)", steps.gates)
	}
	if result.Landed != 1 {
		t.Fatalf("result.Landed = %d, want 1 (result=%+v)", result.Landed, result)
	}
	briefPath := filepath.Join(f.laneRoot, "lane-1", BriefFile)
	brief, err := os.ReadFile(briefPath)
	if err != nil {
		t.Fatalf("brief not rendered at %s: %v", briefPath, err)
	}
	if strings.Contains(string(brief), "{{") {
		t.Fatalf("brief %s still contains unexpanded placeholder:\n%s", briefPath, brief)
	}
	runGit(t, f.root, "cat-file", "-e", TrunkRef+":tools/item-a/result.txt")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var state string
		if err := tx.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&state); err != nil {
			return err
		}
		if state != "landed" {
			t.Fatalf("item-a state = %q, want landed", state)
		}
		rows, err := tx.Query(`SELECT node_id, outcome FROM node_runs WHERE item_id='item-a'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var nodes []string
		for rows.Next() {
			var nodeID, outcome string
			if err := rows.Scan(&nodeID, &outcome); err != nil {
				return err
			}
			if outcome != "passed" {
				t.Fatalf("node %s outcome = %q, want passed", nodeID, outcome)
			}
			nodes = append(nodes, nodeID)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(nodes) != 1 || nodes[0] != "work" {
			t.Fatalf("node_runs = %v, want [work] only", nodes)
		}
		return nil
	})
}
