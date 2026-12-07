package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/store"
)

func triageTemplate() graphpolicy.Template {
	return graphpolicy.Template{
		Nodes: []graphstore.Node{
			{ID: "build", Kind: graphstore.KindWork, Seat: "build", Write: true},
		},
	}
}

// TestTriageNodeLifecycle verifies rule row 3: an undeclared item starts with a triage
// node ahead of its template, triage records its declaration on the item branch, and
// the template becomes ready once triage submits.
func TestTriageNodeLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}

	if err := w.Seed(ctx, "item-u", graphpolicy.Facts{NoDocumentDeclares: true}, triageTemplate()); err != nil {
		t.Fatal(err)
	}
	if err := w.Seed(ctx, "item-u", graphpolicy.Facts{NoDocumentDeclares: true}, triageTemplate()); err != nil {
		t.Fatalf("second seed must be a no-op: %v", err)
	}

	g, err := w.ReadGraph(ctx, "item-u")
	if err != nil {
		t.Fatal(err)
	}
	trNode, ok := g.Nodes[graphpolicy.TriageNodeID]
	if !ok || trNode.Kind != graphstore.KindTriage || trNode.Seat != graphpolicy.TriageSeat || !trNode.Write || trNode.CurrentState() != graphstore.StateFog {
		t.Fatalf("triage node = %+v", trNode)
	}
	ready := func(id graphstore.NodeID) bool {
		for _, e := range g.Edges {
			if e.Type == graphstore.EdgeAfter && e.To == id && g.Nodes[e.From].CurrentState() != graphstore.StateDone {
				return false
			}
		}
		return true
	}
	if !ready(graphpolicy.TriageNodeID) || ready("build") {
		t.Fatalf("template must wait on triage: %+v", g.Edges)
	}

	if err := w.ReviseDefinition(ctx, "item-u", graphpolicy.TriageNodeID, graphstore.Definition{Title: "Triaged item", Body: "declared on branch"}); err != nil {
		t.Fatal(err)
	}
	if err := w.RecordTrunkDefinition(ctx, "item-u", graphstore.Definition{Title: "Triaged item", Body: "trunk sync"}); err != nil {
		t.Fatal(err)
	}
	def, err := w.DefinitionInForce(ctx, "item-u")
	if err != nil {
		t.Fatal(err)
	}
	if def.By != graphpolicy.TriageNodeID || def.Body != "declared on branch" || def.Trunk == nil || def.Trunk.Body != "trunk sync" {
		t.Fatalf("definition in force = %+v", def)
	}

	if err := w.Execute(ctx, "item-u", graphpolicy.TriageNodeID, graphwire.Execution{Run: "run-triage"}, graphstore.Ending{Cause: "submitted"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, "item-u", graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	g, err = w.ReadGraph(ctx, "item-u")
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Nodes) != 2 {
		t.Fatalf("triage ending added unexpected nodes: %v", g.NodeIDs())
	}
	if !ready("build") {
		t.Fatal("build did not become ready after triage submitted")
	}
}

// TestJudgeNodeLifecycle verifies rule rows 4 and 7: when an item asks for a judge,
// submitted work schedules a read-only judge node; fail resumes the producer, and pass
// schedules a gate run.
func TestJudgeNodeLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}

	if err := w.Seed(ctx, "item-j", graphpolicy.Facts{}, triageTemplate()); err != nil {
		t.Fatal(err)
	}
	if err := w.Execute(ctx, "item-j", "build", graphwire.Execution{Run: "run-w1"}, graphstore.Ending{Cause: "submitted"}); err != nil {
		t.Fatal(err)
	}
	f := graphpolicy.Facts{JudgeRequested: true}
	if _, err := w.Apply(ctx, "item-j", f); err != nil {
		t.Fatal(err)
	}
	g, err := w.ReadGraph(ctx, "item-j")
	if err != nil {
		t.Fatal(err)
	}
	j1, ok := g.Nodes["judge-after-build"]
	if !ok || j1.Kind != graphstore.KindJudge || j1.Seat != graphpolicy.JudgeSeat || j1.Write {
		t.Fatalf("judge node = %+v", j1)
	}

	if err := w.Execute(ctx, "item-j", j1.ID, graphwire.Execution{Run: "run-j1"}, graphstore.Ending{Cause: "fail", Evidence: "missing edge test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, "item-j", f); err != nil {
		t.Fatal(err)
	}
	g, _ = w.ReadGraph(ctx, "item-j")
	res, ok := g.Nodes["resume-of-judge-after-build"]
	if !ok || res.Kind != graphstore.KindResume || res.Seat != "build" || !res.Write || res.Brief != "missing edge test" {
		t.Fatalf("resume node = %+v", res)
	}

	if err := w.Execute(ctx, "item-j", res.ID, graphwire.Execution{Run: "run-w2"}, graphstore.Ending{Cause: "submitted"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, "item-j", f); err != nil {
		t.Fatal(err)
	}
	g, _ = w.ReadGraph(ctx, "item-j")
	j2, ok := g.Nodes["judge-after-"+res.ID]
	if !ok || j2.Kind != graphstore.KindJudge || j2.Seat != graphpolicy.JudgeSeat || j2.Write {
		t.Fatalf("second judge node = %+v", j2)
	}

	if err := w.Execute(ctx, "item-j", j2.ID, graphwire.Execution{Run: "run-j2"}, graphstore.Ending{Cause: "pass"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, "item-j", f); err != nil {
		t.Fatal(err)
	}
	g, _ = w.ReadGraph(ctx, "item-j")
	gate, ok := g.Nodes["gate-after-"+j2.ID]
	if !ok || gate.Kind != graphstore.KindGateRun || gate.CurrentState() != graphstore.StateFog {
		t.Fatalf("gate node = %+v", gate)
	}
}

// TestJudgeNodeUsesOwnBriefAndSessionWithoutSwappingLane verifies that staging a judge
// run writes its own brief and session in the judge run's node directory and passes
// --brief without overwriting the worker's lane brief or session.
func TestJudgeNodeUsesOwnBriefAndSessionWithoutSwappingLane(t *testing.T) {
	_, l, c := heldCandidateFixture(t)
	lane := l.laneDirPath(c.LaneID)
	writeForkFile(t, filepath.Join(lane, BriefFile), "worker brief\n")
	writeForkFile(t, filepath.Join(lane, SessionIDFile), "worker-session\n")

	receipt := JudgeReceipt{
		Request: run.Request{RunID: "run-judge-own", ReadOnlyGroup: "run-judge-own", Backend: "reviewer", Command: []string{"run-pi"}},
		Options: item.JudgeOptions{Head: c.HeadSHA},
	}
	if err := l.stageJudge(context.Background(), c, &receipt, "judge-session-own"); err != nil {
		t.Fatal(err)
	}

	dir := run.NodeDir(lane, receipt.Request.RunID)
	wantBriefPath := filepath.Join(dir, BriefFile)
	gotBriefFlag := ""
	for i := 0; i+1 < len(receipt.Request.Command); i++ {
		if receipt.Request.Command[i] == "--brief" {
			gotBriefFlag = receipt.Request.Command[i+1]
		}
	}
	if gotBriefFlag != wantBriefPath {
		t.Fatalf("judge --brief = %q, want %q (cmd=%v)", gotBriefFlag, wantBriefPath, receipt.Request.Command)
	}
	if raw, err := os.ReadFile(wantBriefPath); err != nil || !strings.HasPrefix(string(raw), "# Judge candidate") {
		t.Fatalf("judge brief = %q, err=%v", raw, err)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, SessionIDFile)); err != nil || strings.TrimSpace(string(raw)) != "judge-session-own" {
		t.Fatalf("judge session = %q, err=%v", raw, err)
	}
	if raw, err := os.ReadFile(filepath.Join(lane, BriefFile)); err != nil || string(raw) != "worker brief\n" {
		t.Fatalf("lane brief was overwritten: %q, err=%v", raw, err)
	}
	if raw, err := os.ReadFile(filepath.Join(lane, SessionIDFile)); err != nil || string(raw) != "worker-session\n" {
		t.Fatalf("lane session was overwritten: %q, err=%v", raw, err)
	}
}

// TestJudgeNodeFreshImplicitJudgeKeepsReadOnlyGroupAndBrief verifies that a fresh
// implicit judge run (going through selectReviewDispatch) keeps Access=read_only,
// ReadOnlyGroup, and --brief pointing to NodeDir without touching the lane's brief or
// session.
func TestJudgeNodeFreshImplicitJudgeKeepsReadOnlyGroupAndBrief(t *testing.T) {
	f, l, s := judgeRouteFixture(t, "pass")
	persistFixtureJudgeSelection(t, f)
	lane := l.laneDirPath("lane-1")
	workerSession, err := NewSessionID()
	if err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, BriefFile), "worker brief\n")
	writeForkFile(t, filepath.Join(lane, SessionIDFile), workerSession+"\n")

	base := runGit(t, l.lanePath("lane-1"), "rev-parse", "HEAD")
	worker := run.Request{RunID: "run-item-a-a1", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture"}
	if _, _, err := s.Run(context.Background(), worker); err != nil {
		t.Fatal(err)
	}
	candidate := Candidate{ItemID: worker.ItemID, LaneID: worker.LaneID, RunID: worker.RunID, Worktree: l.lanePath(worker.LaneID), BaseSHA: base, HeadSHA: s.workerHead}

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	var res LoopResult
	if _, ok, err := l.judgeCandidate(ctx, candidate, &res); err != nil || !ok {
		t.Fatalf("judgeCandidate = ok=%v err=%v res=%+v", ok, err, res)
	}

	var judgeReq run.Request
	for _, r := range s.runs {
		if strings.HasSuffix(r.RunID, "-judge") {
			judgeReq = r
		}
	}
	if judgeReq.Access != run.AccessReadOnly || judgeReq.ReadOnlyGroup == "" {
		t.Fatalf("judge request = %+v, want Access=read_only and ReadOnlyGroup!=empty", judgeReq)
	}
	wantBrief := filepath.Join(run.NodeDir(lane, judgeReq.RunID), BriefFile)
	if got := requestBriefPath(f.laneRoot, judgeReq); got != wantBrief {
		t.Fatalf("judge --brief = %q, want %q (cmd=%v)", got, wantBrief, judgeReq.Command)
	}
	if raw, err := os.ReadFile(filepath.Join(lane, BriefFile)); err != nil || string(raw) != "worker brief\n" {
		t.Fatalf("lane brief was overwritten: %q, err=%v", raw, err)
	}
	if raw, err := os.ReadFile(filepath.Join(lane, SessionIDFile)); err != nil || string(raw) != workerSession+"\n" {
		t.Fatalf("lane session was overwritten: %q, err=%v", raw, err)
	}
}

// TestJudgeNodePausedResumeKeepsBriefAndReadOnlyGroup verifies that resuming a paused
// judge preserves ReadOnlyGroup, AccessReadOnly, and the --brief flag pointing to the
// judge's node directory without overwriting the worker's lane brief or session.
func TestJudgeNodePausedResumeKeepsBriefAndReadOnlyGroup(t *testing.T) {
	f, l, s := judgeRouteFixture(t, "pass")
	persistFixtureJudgeSelection(t, f)
	l.cfg.Restart = &RestartConfig{Check: func(context.Context, string) error { return nil }}
	lane := l.laneDirPath("lane-1")
	workerSession, err := NewSessionID()
	if err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, BriefFile), "worker brief\n")
	writeForkFile(t, filepath.Join(lane, SessionIDFile), workerSession+"\n")

	base := runGit(t, l.lanePath("lane-1"), "rev-parse", "HEAD")
	worker := run.Request{RunID: "run-item-a-a1", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture"}
	if _, _, err := s.Run(context.Background(), worker); err != nil {
		t.Fatal(err)
	}
	candidate := Candidate{ItemID: worker.ItemID, LaneID: worker.LaneID, RunID: worker.RunID, Worktree: l.lanePath(worker.LaneID), BaseSHA: base, HeadSHA: s.workerHead}
	req := l.cfg.Policy.Request(worker.ItemID, worker.LaneID, worker.RunID+"-judge", "reviewer")
	req.Seat, req.Workflow, req.NodeID, req.Node = "review", "default", "judge", "judge"
	prepareJudgeRequestAccessAndGroup(req)
	build, _ := l.build.Hash()
	receipt := &JudgeReceipt{Build: build, Request: *req}
	receipt.Options.Head = candidate.HeadSHA
	receipt.Options.Tree = runGit(t, candidate.Worktree, "rev-parse", candidate.HeadSHA+"^{tree}")
	receipt.Options.ItemID = candidate.ItemID
	judgeSession, err := NewSessionID()
	if err != nil {
		t.Fatal(err)
	}
	receipt.JudgeSession = judgeSession
	receipt.Options.Actor = "run=" + req.RunID + ";session=" + judgeSession + ";route=" + req.Route()
	receipt.Options.JudgedActor = "run=" + candidate.RunID + ";session=" + workerSession
	receipt.Options.At = l.cfg.Now()
	db, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ReadTx(context.Background(), func(r *store.Reader) error {
		var rerr error
		receipt.Options.EvaluatorBinding, rerr = item.ReadEvaluatorBinding(r, candidate.ItemID)
		return rerr
	}); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
	if err := writeJudgeReceipt(filepath.Join(RunDir(f.root, worker.RunID), judgeReceiptFile), receipt); err != nil {
		t.Fatal(err)
	}
	if err := l.stageJudge(context.Background(), candidate, receipt, judgeSession); err != nil {
		t.Fatal(err)
	}

	at := l.cfg.Now().UTC()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffectOn(tx, judgeRequestKind, "run", req.RunID, map[string]any{
			"item_id":       candidate.ItemID,
			"writer_run_id": worker.RunID,
			"seat":          "review",
			"request":       *req,
		}, at); err != nil {
			return err
		}
		return applyTerminal(tx, run.Record{
			RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID,
			Backend: req.Backend, State: run.StatePaused, EndCause: run.EndRestart,
			StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
		})
	})

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	var res LoopResult
	if _, ok, err := l.judgeCandidate(ctx, candidate, &res); err != nil || !ok {
		t.Fatalf("judgeCandidate = ok=%v err=%v res=%+v", ok, err, res)
	}

	var resumed run.Request
	for _, r := range s.runs {
		if r.RunID == req.RunID {
			resumed = r
		}
	}
	wantBrief := filepath.Join(run.NodeDir(lane, req.RunID), BriefFile)
	if !resumed.Resume || resumed.Access != run.AccessReadOnly || resumed.ReadOnlyGroup == "" {
		t.Fatalf("resumed request = %+v, want Resume=true Access=read_only ReadOnlyGroup!=empty", resumed)
	}
	if got := requestBriefPath(f.laneRoot, resumed); got != wantBrief {
		t.Fatalf("resumed --brief = %q, want %q (cmd=%v)", got, wantBrief, resumed.Command)
	}
	if raw, err := os.ReadFile(filepath.Join(lane, BriefFile)); err != nil || string(raw) != "worker brief\n" {
		t.Fatalf("lane brief was overwritten: %q, err=%v", raw, err)
	}
	if raw, err := os.ReadFile(filepath.Join(lane, SessionIDFile)); err != nil || string(raw) != workerSession+"\n" {
		t.Fatalf("lane session was overwritten: %q, err=%v", raw, err)
	}
}
