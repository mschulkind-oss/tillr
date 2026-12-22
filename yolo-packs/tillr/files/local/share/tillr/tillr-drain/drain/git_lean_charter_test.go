package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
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
	if len(def.Prerequisites) != 1 || def.Prerequisites[0] != "owner-clean" {
		t.Fatalf("definition.Prerequisites = %v, want [owner-clean]", def.Prerequisites)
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

// TestGitLeanShippedWorkflowsLoadAndSelect verifies that the git-lean charter's shipped
// workflows work through the store-backed workflow selection path, not only as standalone JSON.
func TestGitLeanShippedWorkflowsLoadAndSelect(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	charterDir := filepath.Join(root, "config", "tillr", "charters", "git-lean")
	workflowDir := filepath.Join(charterDir, "workflows")

	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "git-lean.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("store.Open(%s): %v", storePath, err)
	}
	defer st.Close()
	defBytes, err := os.ReadFile(filepath.Join(charterDir, "definition.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(ctx, st, defBytes); err != nil {
		t.Fatalf("definition.Set(git-lean): %v", err)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		recorded, err := definition.ForReader(tx.Reader())
		if err != nil {
			return err
		}
		if recorded.Name != "git-lean" {
			return fmt.Errorf("stored definition name = %q, want git-lean", recorded.Name)
		}
		return nil
	}); err != nil {
		t.Fatalf("load stored git-lean definition: %v", err)
	}

	repoRoot := t.TempDir()
	repoWorkflowDir := filepath.Join(repoRoot, "config", "tillr", "workflows")
	if err := os.MkdirAll(repoWorkflowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(workflowDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(workflowDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repoWorkflowDir, entry.Name()), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	policy := &Policy{Seats: map[string]string{"build": "fixture", "review": "fixture"}}
	tests := []struct {
		ref       string
		seat      string
		wantNodes int
		wantSeat  []string
	}{
		{ref: "single-worker@v1", seat: "build", wantNodes: 1, wantSeat: []string{"build"}},
		{ref: "work-then-judge@v1", seat: "build", wantNodes: 2, wantSeat: []string{"build", "review"}},
	}
	for _, tc := range tests {
		t.Run(tc.ref, func(t *testing.T) {
			itemID := "item-git-lean-" + strings.ReplaceAll(tc.ref, "@", "-")
			if err := st.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,seat,workflow) VALUES(?,?,?,?,?,?)`, itemID, itemID, "in-queue", 1, tc.seat, tc.ref); err != nil {
					return err
				}

				rows, err := readItems(tx.Reader())
				if err != nil {
					return err
				}
				var row itemRow
				for _, candidate := range rows {
					if candidate.ItemID == itemID {
						row = candidate
						break
					}
				}
				if row.ItemID == "" {
					return fmt.Errorf("readItems did not return %s", itemID)
				}

				wf, selected, source, err := selectWorkflow(tx.Reader(), repoRoot, row, nil, policy)
				if err != nil {
					return fmt.Errorf("selectWorkflow(%s): %w", tc.ref, err)
				}
				if wf == nil {
					return fmt.Errorf("selectWorkflow(%s) returned nil workflow", tc.ref)
				}
				if selected != tc.ref || source != "block" {
					return fmt.Errorf("selection = %q from %q, want %q from block", selected, source, tc.ref)
				}
				if err := recordWorkflowSelection(tx, Decision{ItemID: itemID, SelectedWorkflow: selected, Workflow: wf, WorkflowSource: source}); err != nil {
					return err
				}

				roundTrip, roundTripSelected, roundTripSource, err := selectWorkflow(tx.Reader(), repoRoot, row, nil, policy)
				if err != nil {
					return fmt.Errorf("round-trip selectWorkflow(%s): %w", tc.ref, err)
				}
				if roundTrip == nil {
					return fmt.Errorf("round-trip selectWorkflow(%s) returned nil workflow", tc.ref)
				}
				if roundTripSelected != tc.ref || roundTripSource != "block" {
					return fmt.Errorf("round-trip selection = %q from %q, want %q from block", roundTripSelected, roundTripSource, tc.ref)
				}
				wf = roundTrip
				if len(wf.Stages) != tc.wantNodes {
					return fmt.Errorf("selected %s node count = %d, want %d", tc.ref, len(wf.Stages), tc.wantNodes)
				}
				for i, want := range tc.wantSeat {
					if wf.Stages[i].Seat != want {
						return fmt.Errorf("selected %s stage[%d].seat = %q, want %q", tc.ref, i, wf.Stages[i].Seat, want)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestGitLeanMalformedWorkflowDirectoryCopy verifies that a temporary copy of the shipped
// git-lean workflow directory is rejected when one of its workflow documents is malformed.
func TestGitLeanMalformedWorkflowDirectoryCopy(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	sourceDir := filepath.Join(root, "config", "tillr", "charters", "git-lean", "workflows")
	tmpRoot := t.TempDir()
	copiedDir := filepath.Join(tmpRoot, "git-lean", "workflows")
	if err := os.MkdirAll(copiedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(sourceDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(sourceDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(copiedDir, entry.Name()), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	malformed := filepath.Join(copiedDir, "single-worker@v1.json")
	if err := os.WriteFile(malformed, []byte(`{"name":"single-worker","version":`), 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if CheckWorkflows(tmpRoot, copiedDir, &out) {
		t.Fatalf("CheckWorkflows passed malformed git-lean workflow directory:\n%s", out.String())
	}
	if out.Len() == 0 || !strings.Contains(out.String(), "single-worker@v1.json") {
		t.Fatalf("malformed workflow rejection lacked actionable output: %q", out.String())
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
// the store, its brief template staged, the named git-lean workflow committed in the repository,
// and item-a queued on the build seat.
func gitLeanCharterFixture(t *testing.T, workflowFile string) (refusalLoopFixture, *Loop, *gitLeanSteps) {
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
	workflowBytes, err := os.ReadFile(filepath.Join(charterDir, "workflows", workflowFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workflowDir, workflowFile), workflowBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	// The fixture template already tracks the default workflow with these bytes; commit only a real change.
	workflowRel := filepath.ToSlash(filepath.Join("config/tillr/workflows", workflowFile))
	runGit(t, f.root, "add", workflowRel)
	if pending := runGit(t, f.root, "diff", "--cached", "--name-only", "--", workflowRel); pending != "" {
		runGit(t, f.root, "commit", "-qm", "load git-lean "+workflowFile+" workflow")
	}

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
	f, l, steps := gitLeanCharterFixture(t, "single-worker@v1.json")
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

// gitLeanWorkJudgeSteps runs the two work-then-judge nodes in-process: work commits the item's
// result, and judge reads it back and either approves (RESULT: done) or objects (RESULT: failed).
// Gate, Land and ItemState are the inherited stubs, so Loop.pass sequences the real stages.
type gitLeanWorkJudgeSteps struct {
	*gitLeanSteps
	judgeObjects bool
	parkWorkCall bool
}

func (s *gitLeanWorkJudgeSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	out, err := s.gitLeanSteps.Land(ctx, c)
	if s.parkWorkCall && err == nil && out.Result == LandLanded && out.TrunkAfter == "" {
		out.TrunkAfter = runGit(s.t, s.f.root, "rev-parse", TrunkRef)
	}
	return out, err
}

func (s *gitLeanWorkJudgeSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.mu.Lock()
	s.runs = append(s.runs, req)
	s.mu.Unlock()
	target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
	report := "RESULT: done\n"
	code := 0
	switch req.NodeID {
	case "work":
		s.mu.Lock()
		s.firstHead = runGit(s.t, target, "rev-parse", "HEAD")
		s.mu.Unlock()
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/result.txt"), "built\n")
		runGit(s.t, target, "add", ".")
		runGit(s.t, target, "commit", "-qm", "build")
		if s.parkWorkCall {
			head := runGit(s.t, target, "rev-parse", "HEAD")
			runDir := RunDir(s.f.root, req.RunID)
			if err := os.MkdirAll(runDir, 0o755); err != nil {
				return run.Record{}, "", err
			}
			if err := os.WriteFile(filepath.Join(runDir, "ending-capability"), []byte(run.EndingCallBlocks), 0o644); err != nil {
				return run.Record{}, "", err
			}
			if err := writeLandingArtifact(run.DurableDir(filepath.Join(s.f.laneRoot, req.LaneID), req.RunID), landingOfferFile, landingOffer{
				CallID: "call-" + req.RunID,
				Tool:   "land",
				Base:   s.firstHead,
				Commit: head,
			}); err != nil {
				return run.Record{}, "", err
			}
		}
	case "judge":
		result, err := os.ReadFile(filepath.Join(target, "tools/item-a/result.txt"))
		if err != nil {
			return run.Record{}, "", fmt.Errorf("judge read tools/item-a/result.txt: %w", err)
		}
		if string(result) != "built\n" {
			return run.Record{}, "", fmt.Errorf("judge read tools/item-a/result.txt = %q, want %q", result, "built\n")
		}
		if s.judgeObjects {
			report = "Object: tools/item-a/result.txt does not meet the criteria.\nRESULT: failed\n"
			code = 1
		} else if s.parkWorkCall {
			report = "Verdict: APPROVE\nRESULT: done\n"
		}
	default:
		return run.Record{}, "", fmt.Errorf("unexpected node %q in work-then-judge", req.NodeID)
	}
	path := filepath.Join(s.f.laneRoot, req.LaneID, "report-"+req.RunID+".md")
	if err := os.WriteFile(path, []byte(report), 0644); err != nil {
		return run.Record{}, "", err
	}
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: countPtr(code), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}}}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, report, err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, err
}

// gitLeanWorkThenJudgeFixture loads the git-lean work-then-judge workflow for item-a and wires
// the work-then-judge steps into the loop. DisableFilingRead stays at its default.
func TestGitLeanParkedWorkCallApprovedJudgeLandsWithoutNewWork(t *testing.T) {
	f, l, steps := gitLeanWorkThenJudgeFixture(t, false)
	steps.parkWorkCall = true
	result := &LoopResult{}
	for i := 0; i < 12 && result.Landed == 0; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if result.Landed != 1 {
		t.Fatalf("landed = %d, want 1 (runs=%v, result=%+v)", result.Landed, steps.runs, result)
	}
	if len(steps.runs) != 2 || steps.runs[0].NodeID != "work" || steps.runs[1].NodeID != "judge" {
		t.Fatalf("runs = %+v, want one work run and one judge run", steps.runs)
	}
	judgeReport, err := os.ReadFile(filepath.Join(f.laneRoot, "lane-1", "report-"+steps.runs[1].RunID+".md"))
	if err != nil || !strings.Contains(string(judgeReport), "Verdict: APPROVE") {
		t.Fatalf("original judge report was not preserved: err=%v report=%q", err, judgeReport)
	}
	callID := "call-" + steps.runs[0].RunID
	settlementPath := filepath.Join(run.DurableDir(filepath.Join(f.laneRoot, "lane-1"), steps.runs[0].RunID), landingSettledFile)
	var settlement landingSettlement
	rawSettlement, err := os.ReadFile(settlementPath)
	if err != nil {
		t.Fatalf("parked call answer missing at %s: %v", settlementPath, err)
	}
	if err := json.Unmarshal(rawSettlement, &settlement); err != nil {
		t.Fatalf("decode parked call answer: %v", err)
	}
	if settlement.CallID != callID {
		t.Fatalf("settlement call = %q, want %q", settlement.CallID, callID)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var offered, answered, landed int
		if err := r.QueryRow(`SELECT
			COUNT(*) FILTER (WHERE kind=?),
			COUNT(*) FILTER (WHERE kind=?),
			COUNT(*) FILTER (WHERE kind=? AND json_extract(payload,'$.commit') IS NOT NULL)
			FROM events WHERE object_type='call' AND object_id=?`, callOffered, callAnswered, callLanded, callID).Scan(&offered, &answered, &landed); err != nil {
			return err
		}
		if offered != 1 || answered != 0 || landed != 1 {
			t.Fatalf("call events offered=%d answered=%d landed=%d, want 1/0/1", offered, answered, landed)
		}
		return nil
	})
	for i := 0; i < 3; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if result.Landed != 1 || len(steps.runs) != 2 {
		t.Fatalf("repeated passes relanded or reran work: landed=%d runs=%v", result.Landed, steps.runs)
	}
}

func gitLeanWorkThenJudgeFixture(t *testing.T, judgeObjects bool) (refusalLoopFixture, *Loop, *gitLeanWorkJudgeSteps) {
	t.Helper()
	f, l, base := gitLeanCharterFixture(t, "work-then-judge@v1.json")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='work-then-judge@v1' WHERE item_id='item-a'`)
		return err
	})
	steps := &gitLeanWorkJudgeSteps{gitLeanSteps: base, judgeObjects: judgeObjects}
	l.cfg.Steps = steps
	return f, l, steps
}

// TestGitLeanCharterEndToEndWorkThenJudge runs item-a through the git-lean work-then-judge
// workflow. Approve: work commits, judge approves, and the item lands with zero classify,
// design, plan, scout or compliance runs. Object: judge objects on pass 1, so nothing lands
// on that pass and the unapproved work is not on trunk.
func TestGitLeanCharterEndToEndWorkThenJudge(t *testing.T) {
	t.Run("approve", func(t *testing.T) {
		f, l, steps := gitLeanWorkThenJudgeFixture(t, false)
		result := &LoopResult{}
		for i := 0; i < 12; i++ {
			if _, err := l.pass(context.Background(), result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)
		}
		var nodes []string
		for _, req := range steps.runs {
			nodes = append(nodes, req.NodeID)
			if req.Seat == "classify" || req.Seat == "design" || req.Seat == "plan" || req.Seat == "scout" || req.Seat == "compliance" {
				t.Fatalf("run %+v used a seat the work-then-judge charter does not dispatch", req)
			}
		}
		if len(nodes) != 2 || nodes[0] != "work" || nodes[1] != "judge" {
			t.Fatalf("run node order = %v, want [work judge]", nodes)
		}
		if steps.runs[0].Seat != "build" || steps.runs[1].Seat != "review" {
			t.Fatalf("runs = %+v, want work on build then judge on review", steps.runs)
		}
		if steps.runs[0].Workflow != "work-then-judge@v1" {
			t.Fatalf("work workflow = %q, want work-then-judge@v1", steps.runs[0].Workflow)
		}
		if steps.gates != 1 {
			t.Fatalf("gates = %d, want 1 (before landing)", steps.gates)
		}
		if result.Landed != 1 {
			t.Fatalf("result.Landed = %d, want 1 (result=%+v)", result.Landed, result)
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
			return nil
		})
	})
	t.Run("object", func(t *testing.T) {
		f, l, steps := gitLeanWorkThenJudgeFixture(t, true)
		result := &LoopResult{}
		for i := 0; i < 12; i++ {
			if _, err := l.pass(context.Background(), result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)
		}
		if result.Landed != 0 {
			t.Fatalf("result.Landed = %d after objecting judge, want 0 (result=%+v)", result.Landed, result)
		}
		if len(steps.runs) != 2 || steps.runs[0].NodeID != "work" || steps.runs[1].NodeID != "judge" {
			t.Fatalf("runs = %+v, want [work judge]", steps.runs)
		}
		if steps.runs[0].Seat != "build" || steps.runs[1].Seat != "review" {
			t.Fatalf("runs = %+v, want work on build then judge on review", steps.runs)
		}
		for _, req := range steps.runs {
			if req.Workflow != "work-then-judge@v1" {
				t.Fatalf("run %+v workflow = %q, want work-then-judge@v1", req, req.Workflow)
			}
			if req.Seat == "classify" || req.Seat == "design" || req.Seat == "plan" || req.Seat == "scout" || req.Seat == "compliance" {
				t.Fatalf("run %+v used a seat the work-then-judge charter does not dispatch", req)
			}
		}
		if !strings.Contains(result.Detail, "node-failed: judge") {
			t.Fatalf("result.Detail = %q, want node-failed: judge", result.Detail)
		}
		if steps.gates != 0 {
			t.Fatalf("gates = %d after objecting judge, want 0", steps.gates)
		}
		if err := exec.Command("git", "-C", f.root, "cat-file", "-e", TrunkRef+":tools/item-a/result.txt").Run(); err == nil {
			t.Fatalf("unapproved result.txt reached trunk after objection")
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			var state string
			if err := tx.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&state); err != nil {
				return err
			}
			if state == "landed" {
				t.Fatalf("item-a state = %q after objection, want not landed", state)
			}
			if state != "in-queue" {
				t.Fatalf("item-a state = %q after objection, want in-queue", state)
			}
			rows, err := tx.Query(`SELECT node_id, outcome FROM node_runs WHERE item_id='item-a'`)
			if err != nil {
				return err
			}
			defer rows.Close()
			outcomes := map[string]string{}
			for rows.Next() {
				var nodeID, outcome string
				if err := rows.Scan(&nodeID, &outcome); err != nil {
					return err
				}
				outcomes[nodeID] = outcome
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if outcomes["work"] != "passed" || outcomes["judge"] != "failed" {
				t.Fatalf("node_runs outcomes = %v, want work=passed judge=failed", outcomes)
			}
			return nil
		})
	})
}

// TestGitLeanCharterRejectsBrokenCopies copies the shipped git-lean definition and workflow into
// a temporary tree, breaks one thing at a time, and requires each load or check to fail with a
// message that names the problem. A broken copy must neither panic nor load partially.
func TestGitLeanCharterRejectsBrokenCopies(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	charterDir := filepath.Join(root, "config", "tillr", "charters", "git-lean")
	defBytes, err := os.ReadFile(filepath.Join(charterDir, "definition.json"))
	if err != nil {
		t.Fatal(err)
	}
	wfBytes, err := os.ReadFile(filepath.Join(charterDir, "workflows", "single-worker@v1.json"))
	if err != nil {
		t.Fatal(err)
	}

	defCases := []struct {
		name    string
		content []byte
		wantErr string
	}{
		{
			name:    "truncated",
			content: defBytes[:len(defBytes)/2],
			wantErr: "definition",
		},
		{
			name:    "unknown key",
			content: bytes.Replace(defBytes, []byte(`"retention": "keep"`), []byte(`"retention": "keep", "bogus_hook": true`), 1),
			wantErr: `unknown key "bogus_hook"`,
		},
		{
			name:    "bad completes",
			content: bytes.Replace(defBytes, []byte(`"completes": "landing"`), []byte(`"completes": "teleport"`), 1),
			wantErr: `completes: must be landing or hook, got "teleport"`,
		},
	}
	for _, tc := range defCases {
		t.Run("definition/"+tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "definition.json")
			if err := os.WriteFile(path, tc.content, 0o644); err != nil {
				t.Fatal(err)
			}
			def, err := definition.Load(path)
			if err == nil {
				t.Fatalf("definition.Load(%s) succeeded with %q, want error", path, def.Name)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("definition.Load error = %q, want it to contain %q", err, tc.wantErr)
			}
		})
	}

	t.Run("definition/missing file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "absent.json")
		if _, err := definition.Load(path); err == nil {
			t.Fatalf("definition.Load(%s) succeeded for a missing file, want error", path)
		}
	})

	wfCases := []struct {
		name    string
		content []byte
	}{
		{
			name:    "truncated",
			content: wfBytes[:len(wfBytes)/2],
		},
		{
			name:    "edge to unknown stage",
			content: bytes.Replace(wfBytes, []byte(`"edges": []`), []byte(`"edges": [{"from": "work", "to": "ghost"}]`), 1),
		},
	}
	for _, tc := range wfCases {
		t.Run("workflow/"+tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			wfPath := filepath.Join(tmp, "workflows", "single-worker@v1.json")
			if err := os.MkdirAll(filepath.Dir(wfPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(wfPath, tc.content, 0o644); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			if CheckWorkflows(tmp, wfPath, &out) {
				t.Fatalf("CheckWorkflows(%s) passed a broken copy:\n%s", wfPath, out.String())
			}
			if out.Len() == 0 {
				t.Fatalf("CheckWorkflows(%s) failed without an actionable message", wfPath)
			}
		})
	}
}

func TestGitLeanCharterFiledRequestSkipsFilingRead(t *testing.T) {
	f, l, steps := gitLeanWorkThenJudgeFixture(t, false)
	l.cfg.Policy.Seats["scout"] = "fixture"
	id := fileFixtureRequestWith(t, f, "Improve error handling across the queue.\n", "build", "work-then-judge@v1", nil, false)
	d := planFor(t, l, id)
	if d.Action != ActionDispatch || d.Seat != "build" || d.FilingRead || d.Reason == ReasonFilingRead {
		t.Fatalf("git-lean filed request must skip filing-read and dispatch build directly, got %+v", d)
	}
	if len(steps.runs) != 0 {
		t.Fatalf("unexpected runs during planFor: %+v", steps.runs)
	}
}
