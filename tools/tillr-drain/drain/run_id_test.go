package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// A node's run id carries one counter across restarts and historical failover ids.
// Repeated and mixed turns stay distinct, carry no repeated marker words, and remain
// strictly under 120 characters even on long item stems.
func TestARunIDDoesNotGrowPerFailoverOrRestart(t *testing.T) {
	t.Parallel()
	for _, kinds := range [][]string{{"failover"}, {"restart"}, {"failover", "restart"}, {"restart", "failover", "fresh", "interrupted"}} {
		id := "run-item-a-a1-n2"
		var second string
		for turn := 1; turn <= 30; turn++ {
			id = markRunID(id, kinds[turn%len(kinds)])
			if turn == 2 {
				second = id
			}
		}
		if len(id) > len(second) {
			t.Fatalf("%v: the 30th id %q is longer than the 2nd %q", kinds, id, second)
		}
	}
	if got := markRunID("run-x-n1", "restart"); got != "run-x-n1-restart" {
		t.Fatalf("the first restart is %q, want the unnumbered form", got)
	}
	if got := markRunID("run-x-n1-restart", "restart"); got != "run-x-n1-002-restart" {
		t.Fatalf("the second restart is %q", got)
	}
}

func TestARunRestartedOneHundredTimesStaysUnder120Characters(t *testing.T) {
	t.Parallel()
	seen := map[string]int{}
	id := attemptRunID("item-request-b983843cc9", 1) + "-n1"
	for turn := 1; turn <= 100; turn++ {
		id = markRunID(id, "restart")
		if len(id) >= 120 {
			t.Fatalf("turn %d id %q has length %d, want < 120", turn, id, len(id))
		}
		if strings.Count(id, "-restart") != 1 {
			t.Fatalf("turn %d id %q repeats -restart", turn, id)
		}
		if prev, dup := seen[id]; dup {
			t.Fatalf("turn %d collided with turn %d on %q", turn, prev, id)
		}
		seen[id] = turn
	}
	if id != "run-item-request-b983843cc9-a1-n1-100-restart" {
		t.Fatalf("100th restart id = %q", id)
	}

	// Historical mixed ids still read past 999 turns without clamping or colliding.
	kinds := []string{"failover", "restart", "fresh", "interrupted"}
	for turn := 101; turn <= 1050; turn++ {
		id = markRunID(id, kinds[turn%len(kinds)])
		if len(id) >= 120 {
			t.Fatalf("turn %d id %q has length %d, want < 120", turn, id, len(id))
		}
		if prev, dup := seen[id]; dup {
			t.Fatalf("turn %d collided with turn %d on %q", turn, prev, id)
		}
		seen[id] = turn
	}
	if !strings.HasSuffix(id, "-1050-fresh") {
		t.Fatalf("1050th turn id = %q, want -1050-fresh suffix", id)
	}
}

func TestLongStemsJudgeAndConflictFixSuffixesStayBoundedUnder120Characters(t *testing.T) {
	t.Parallel()
	longItem := "item-request-" + strings.Repeat("very-long-component-", 10)
	base := attemptRunID(longItem, 42)
	if len(base) >= 120 {
		t.Fatalf("attemptRunID(%d chars) = %q (%d chars), want < 120", len(longItem), base, len(base))
	}
	if got := attemptFromRunID(longItem, base+"-n1"); got != 42 {
		t.Fatalf("attemptFromRunID on bounded stem = %d, want 42", got)
	}
	if boundRunIDBase(base) != base {
		t.Fatalf("boundRunIDBase is not idempotent on %q", base)
	}

	id := base + "-n1"
	for i := 0; i < 100; i++ {
		id = markRunID(id, "restart")
	}
	if len(id) >= 120 {
		t.Fatalf("100 restarts on long item = %q (%d chars), want < 120", id, len(id))
	}

	jID := judgeRunID(id)
	if !strings.HasSuffix(jID, "-judge") || len(jID) >= 120 {
		t.Fatalf("judgeRunID = %q (%d chars), want -judge suffix and < 120 chars", jID, len(jID))
	}
	jrID := markRunID(jID, "restart")
	if !strings.HasSuffix(jrID, "-judge-restart") || len(jrID) >= 120 {
		t.Fatalf("restarted judge id = %q (%d chars), want -judge-restart suffix and < 120 chars", jrID, len(jrID))
	}

	// Legacy pre-fix id with 24 repeated -failover and 3 -restart words collapses below 120 chars.
	legacy := "run-item-request-add5da8454-a3-n1" + strings.Repeat("-failover", 24) + strings.Repeat("-restart", 3)
	collapsed := markRunID(legacy, "restart")
	if collapsed != "run-item-request-add5da8454-a3-n1-028-restart" || len(collapsed) >= 120 {
		t.Fatalf("collapsed legacy id = %q (%d chars)", collapsed, len(collapsed))
	}
}

func TestARunIDKeepsItsKindSuffixAndWalksBackToTheNodesFirstRun(t *testing.T) {
	t.Parallel()
	id := markRunID(markRunID(markRunID("run-x-n1", "restart"), "restart"), "restart")
	if id != "run-x-n1-003-restart" {
		t.Fatalf("the third restart is %q", id)
	}
	want := []string{"run-x-n1-002-restart", "run-x-n1-restart", "run-x-n1"}
	got := runIDAncestors(id)
	if len(got) != len(want) {
		t.Fatalf("ancestors = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ancestors = %v, want %v", got, want)
		}
	}
	if runIDAncestors("run-x-n1") != nil {
		t.Fatal("a node's own id has no ancestors")
	}
}

func TestStagedNodeRunFindsArchiveAcrossMixedContinuationsAndBoundedStems(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	l := &Loop{cfg: LoopConfig{Root: root}}
	longItem := "item-request-" + strings.Repeat("segment-", 12)
	wf := &Workflow{Stages: []WorkflowStage{{ID: "plan"}}}

	// Read a historical turn-1 -failover archive from turn 105 as -restart.
	stem := attemptRunID(longItem, 1) + "-n1"
	turn1 := markRunID(stem, "failover")
	if err := os.MkdirAll(RunDir(root, turn1), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RunDir(root, turn1), BaseSHAFile), []byte("deadbeef\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cur := turn1
	for i := 2; i <= 105; i++ {
		if i%2 == 0 {
			cur = markRunID(cur, "interrupted")
		} else {
			cur = markRunID(cur, "restart")
		}
	}
	d := Decision{
		ItemID:     longItem,
		Attempt:    1,
		NodeIndex:  0,
		Workflow:   wf,
		RunRequest: &run.Request{RunID: cur},
	}
	got, err := l.stagedNodeRun(d)
	if err != nil {
		t.Fatalf("stagedNodeRun failed: %v", err)
	}
	if got != turn1 {
		t.Fatalf("stagedNodeRun = %q, want %q", got, turn1)
	}
}

func TestAdapterRefusalWordsClassifyAnExit2AsRefusedNotInfrastructure(t *testing.T) {
	t.Parallel()
	code := 2
	rec := run.Record{State: run.StateExited, ExitCode: &code}
	log := "noise\nrun-pi: refused: the brief 'b' has no '## Fence' section\n"
	if got := ClassifyAttempt(rec, log); got != AttemptRefused {
		t.Fatalf("an adapter refusal classified %q, want %q", got, AttemptRefused)
	}
	if words, _ := AdapterRefusal(log); words != "the brief 'b' has no '## Fence' section" {
		t.Fatalf("words = %q", words)
	}
	if got := ClassifyAttempt(rec, "usage: x\n"); got != AttemptInfrastructure {
		t.Fatalf("an exit 2 with no refusal words classified %q, want infrastructure", got)
	}
	if got := ClassifyAttempt(rec, "see: refused: in prose\n"); got != AttemptInfrastructure {
		t.Fatalf("prose containing the marker classified %q", got)
	}
}

func TestAdapterRefusalInRawLogOverridesEmptyExtractedReport(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rawLogPath := filepath.Join(dir, "run.log")
	reportPath := filepath.Join(dir, "report.md")
	const want = "the brief carries a literal '{{' that is not a template placeholder"
	if err := os.WriteFile(rawLogPath, []byte("run-pi: refused: "+want+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	headerOnly := "backend: pi-verify\nexit code: 2\nevents: 0\nunparseable lines: 1\ncomplete: no\nresult: incomplete\n"
	if err := os.WriteFile(reportPath, []byte(headerOnly), 0o644); err != nil {
		t.Fatal(err)
	}
	code := 2
	rec := run.Record{
		State:    run.StateExited,
		ExitCode: &code,
		ArtifactRefs: []run.ArtifactRef{
			{Kind: "log", Ref: rawLogPath},
			{Kind: "report", Ref: reportPath},
		},
	}
	if got := ClassifyAttempt(rec, logTail(rec.ArtifactRefs)); got != AttemptRefused {
		t.Fatalf("ClassifyAttempt = %q, want %q", got, AttemptRefused)
	}
	if words, ok := RecordAdapterRefusal(rec, logTail(rec.ArtifactRefs)); !ok || words != want {
		t.Fatalf("RecordAdapterRefusal = (%q, %v), want (%q, true)", words, ok, want)
	}
}

func TestStampDecisionRequestCarriesAttemptAndOmitsZero(t *testing.T) {
	t.Parallel()
	wf := &Workflow{
		Name:    "planned-build",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "plan", Seat: "plan"},
			{ID: "build", Seat: "build"},
		},
	}
	reqWF := &run.Request{RunID: "run-item-a-a5-n2", ItemID: "item-a"}
	stampDecisionRequest(Decision{ItemID: "item-a", Attempt: 5, PostLandingAttempt: 2, Workflow: wf, NodeIndex: 1}, reqWF)
	if reqWF.Attempt != 5 || reqWF.PostLandingAttempt != 2 {
		t.Fatalf("workflow req = (Attempt=%d, PostLandingAttempt=%d), want (5, 2)", reqWF.Attempt, reqWF.PostLandingAttempt)
	}

	reqSingle := &run.Request{RunID: "run-item-a-a7", ItemID: "item-a"}
	stampDecisionRequest(Decision{ItemID: "item-a", Attempt: 7, PostLandingAttempt: 7}, reqSingle)
	if reqSingle.Attempt != 7 || reqSingle.PostLandingAttempt != 7 {
		t.Fatalf("single-worker req = (Attempt=%d, PostLandingAttempt=%d), want (7, 7)", reqSingle.Attempt, reqSingle.PostLandingAttempt)
	}

	reqTriage := &run.Request{RunID: "run-triage-1"}
	stampDecisionRequest(Decision{Attempt: 0, PostLandingAttempt: 0}, reqTriage)
	if reqTriage.Attempt != 0 || reqTriage.PostLandingAttempt != 0 {
		t.Fatalf("triage req = (Attempt=%d, PostLandingAttempt=%d), want (0, 0)", reqTriage.Attempt, reqTriage.PostLandingAttempt)
	}
}

func TestReadLandedAttemptsAndPostLandingAttemptFor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		// item-a landed at attempt 2, then had a conflict landing at attempt 3 (ignored).
		if err := appendEffect(tx, "land.landing", "item-a", map[string]any{
			"item_id": "item-a",
			"run_id":  "run-item-a-a2-n2",
			"result":  "landed",
		}, now); err != nil {
			return err
		}
		if err := appendEffect(tx, "land.landing", "item-a", map[string]any{
			"item_id": "item-a",
			"run_id":  "run-item-a-a3-n1",
			"result":  "conflict",
		}, now.Add(time.Minute)); err != nil {
			return err
		}
		// item-b has a custom run_id on land.landing, backed by run.allocate attempt 4.
		if err := appendEffect(tx, run.AllocateKind, "lane-1", map[string]any{
			"item_id": "item-b",
			"run_id":  "custom-b",
			"attempt": 4,
		}, now.Add(2*time.Minute)); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES ('item-a', 'item a', 'in-queue', 1000)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO split_calls
			(item_id, caller, run_id, signals, status, design_run_id, created_at)
			VALUES ('item-a', 'verifier', 'run-item-a-a3-n1', '[]', 'no-split', 'run-item-a-a4-n1', ?)`, now.Format(time.RFC3339Nano)); err != nil {
			return err
		}
		if err := appendEffect(tx, AuxiliaryAttemptKind, "item-c", map[string]any{
			"family": "split-call", "run_id": "run-item-c-a3-n1", "outcome": "failure",
		}, now); err != nil {
			return err
		}
		objB := "item-b"
		if _, err := tx.Append(event.Event{
			Kind:       "land.landing",
			ObjectType: "item",
			ObjectID:   &objB,
			At:         now.Add(3 * time.Minute),
			Payload:    []byte(`{"run_id":"custom-b","result":"landed"}`),
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var landed map[string]int
	var splitCallAttempts map[string]map[int]bool
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		landed, err = readLandedAttemptsForItems(r, []string{"item-a", "item-b", "item-c"})
		if err != nil {
			return err
		}
		splitCallAttempts, err = readSplitCallDesignAttempts(r, []string{"item-a", "item-b", "item-c"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if landed["item-a"] != 2 || landed["item-b"] != 4 || landed["item-c"] != 0 {
		t.Fatalf("landed = %+v, want item-a=2 item-b=4 item-c=0", landed)
	}

	if !splitCallAttempts["item-a"][4] || !splitCallAttempts["item-c"][3] {
		t.Fatalf("split-call attempts = %+v, want item-a:4 and item-c:3", splitCallAttempts)
	}
	p := &planner{LandedAttempts: landed, SplitCallAttempts: splitCallAttempts}
	if got := p.PostLandingAttemptFor("item-a", 3); got != 1 {
		t.Fatalf("item-a attempt 3 post-landing = %d, want 1", got)
	}
	if got := p.PostLandingAttemptFor("item-a", 7); got != 4 {
		t.Fatalf("item-a attempt 7 post-landing = %d, want 4", got)
	}
	if got := p.PostLandingAttemptFor("item-b", 5); got != 1 {
		t.Fatalf("item-b attempt 5 post-landing = %d, want 1", got)
	}
	if got := p.PostLandingAttemptFor("item-c", 5); got != 4 {
		t.Fatalf("item-c attempt 5 post-landing = %d, want 4", got)
	}
}
