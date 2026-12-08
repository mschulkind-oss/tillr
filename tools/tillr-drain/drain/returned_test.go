package drain

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestNormalizeEvidenceKeepsWhatTellsFailuresApart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, a, b string
		same       bool
	}{
		{"run id", "/w/.tillr/loop/run-x-a1/log: fail", "/w/.tillr/loop/run-x-a2/log: fail", true},
		{"duration", "check ran 3024 ms, over by 1024 ms", "check ran 2999 ms, over by 999 ms", true},
		{"timestamp", "at 2026-11-17T01:02:03.5Z failed", "at 2026-11-18T09:08:07Z failed", true},
		{"sha", "base 0123456789abcdef0123456789abcdef01234567", "base fedcba9876543210fedcba9876543210fedcba98", true},
		{"watchdog", "watchdog unavailable: x\nerror a", "error a", true},
		{"line number", "doc.md:199: dead anchor", "doc.md:244: dead anchor", false},
		{"message", "error: dead anchor", "error: missing file", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ra, rb := "run-x-a1", "run-x-a2"
			if got := evidenceDigest(tc.a, ra) == evidenceDigest(tc.b, rb); got != tc.same {
				t.Fatalf("same=%v, want %v:\n%q\n%q", got, tc.same, normalizeEvidence(tc.a, ra), normalizeEvidence(tc.b, rb))
			}
		})
	}
}

func TestReturnedEndingReturnsRefusalForEveryDefinition(t *testing.T) {
	t.Parallel()
	for _, landing := range []bool{true, false} {
		d := defaultDefinition()
		if !landing {
			d.Completes = "hook"
		}
		p := planner{
			Definition: &d,
			Latest:     map[string]string{"finding": "run-finding"},
			History:    runHistory{Refusals: map[string]string{"run-finding": RefusalNoOp}},
		}
		ending := p.ReturnedEnding("finding")
		// A refused run goes back to its worker uncounted whatever the definition
		// completes by (the owner's ruling of 2026-11-17): a held refusal with no
		// mover would leave the item queued with nothing to move it.
		if ending == nil || ending.Cause != RefusalNoOp {
			t.Fatalf("refusal was not returned (landing=%v): %+v", landing, ending)
		}
	}
}

func TestEndingKey(t *testing.T) {
	t.Parallel()
	a := []EndingCheck{{CheckID: "go", Digest: "1"}, {CheckID: "documents", Digest: "2"}}
	b := []EndingCheck{{CheckID: "documents", Digest: "2"}, {CheckID: "go", Digest: "1"}}
	if endingKey(RefusalGate, a, "", "r1") != endingKey(RefusalGate, b, "", "r2") {
		t.Fatal("the check order changed the key")
	}
	if endingKey(RefusalGate, a, "", "r1") == endingKey(RefusalGate, []EndingCheck{{CheckID: "go", Digest: "1"}}, "", "r1") {
		t.Fatal("a different failing set has the same key")
	}
	if endingKey(RefusalFence, nil, "escaped run-a-a1/x", "run-a-a1") != endingKey(RefusalFence, nil, "escaped run-a-a2/x", "run-a-a2") {
		t.Fatal("a detail differing only by its run id has another key")
	}
	if endingKey(RefusalFence, nil, "x", "r") == endingKey(RefusalLand, nil, "x", "r") {
		t.Fatal("two causes share a key")
	}
	if endingKey("", nil, "x", "r") != "" {
		t.Fatal("an ending with no cause has a key")
	}
}

func TestRepeatedEnding(t *testing.T) {
	t.Parallel()
	e := func(run, producer, cause, key string) chainEnding {
		return chainEnding{RunID: run, Producer: producer, Cause: cause, Key: key}
	}
	for _, tc := range []struct {
		name   string
		chain  []chainEnding
		latest chainEnding
		want   string
	}{
		{"first ending", nil, e("a1", "build", "gate", "k"), ""},
		{"same as the last", []chainEnding{e("a1", "build", "gate", "k")}, e("a2", "build", "gate", "k"), "a1"},
		{"different evidence", []chainEnding{e("a1", "build", "gate", "k1")}, e("a2", "build", "gate", "k2"), ""},
		{"different cause", []chainEnding{e("a1", "build", "gate", "k")}, e("a2", "build", "no-op", "k"), ""},
		{"different producer", []chainEnding{e("a1", "design", "gate", "k")}, e("a2", "build", "gate", "k"), ""},
		{"alternating is caught on the third", []chainEnding{e("a1", "build", "gate", "x"), e("a2", "build", "gate", "y")}, e("a3", "build", "gate", "x"), "a1"},
		// The latest matching ending is the one named, so a repeat after the owner moved an
		// earlier repeat on names a new pair (and raises a new conflict), never the old one.
		{"the latest match is named", []chainEnding{e("a1", "build", "no-op", "k"), e("a2", "build", "no-op", "k"), e("a3", "build", "no-op", "k")}, e("a4", "build", "no-op", "k"), "a3"},
		{"five different failures repeat nothing", []chainEnding{e("a1", "build", "gate", "1"), e("a2", "build", "gate", "2"), e("a3", "build", "no-op", "3"), e("a4", "build", "fence", "4")}, e("a5", "build", "gate", "5"), ""},
		{"an unkeyed ending repeats nothing", []chainEnding{e("a1", "build", "gate", "")}, e("a2", "build", "gate", ""), ""},
		{"the run itself is not an earlier ending", []chainEnding{e("a2", "build", "gate", "k")}, e("a2", "build", "gate", "k"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := repeatedEnding(tc.chain, tc.latest)
			if got != tc.want || ok != (tc.want != "") {
				t.Fatalf("repeatedEnding = %q %v, want %q", got, ok, tc.want)
			}
		})
	}
}

// A landing conflict's key is its conflicting paths and the digest of its three-way hunks:
// the same conflict on another trunk sha or run is the same key, and a different hunk or
// path is another (the owner's ruling of 2026-11-17 replaced the one conflict-fix run with
// this comparison).
func TestConflictEndingKey(t *testing.T) {
	t.Parallel()
	sha1, sha2 := "0123456789abcdef0123456789abcdef01234567", "fedcba9876543210fedcba9876543210fedcba98"
	hunk := func(sha, body string) string {
		return "### base.txt\n<<<<<<< " + sha + "\n" + body + "\n=======\ncandidate\n>>>>>>> " + sha + "\n"
	}
	a := conflictEndingKey([]string{"CONFLICT (content): Merge conflict in base.txt", "CONFLICT (content): Merge conflict in a.txt"}, hunk(sha1, "trunk"), "run-x-a1")
	b := conflictEndingKey([]string{"CONFLICT (content): Merge conflict in a.txt", "CONFLICT (content): Merge conflict in base.txt"}, hunk(sha2, "trunk"), "run-x-a2")
	if a == "" || a != b {
		t.Fatalf("the same conflict on another sha, run or path order has another key:\n%s\n%s", a, b)
	}
	if a == conflictEndingKey([]string{"CONFLICT (content): Merge conflict in base.txt", "CONFLICT (content): Merge conflict in a.txt"}, hunk(sha1, "trunk moved again"), "run-x-a1") {
		t.Fatal("a different hunk has the same key")
	}
	if a == conflictEndingKey([]string{"CONFLICT (content): Merge conflict in base.txt"}, hunk(sha1, "trunk"), "run-x-a1") {
		t.Fatal("a different path set has the same key")
	}
	if conflictEndingKey(nil, "", "run-x-a1") != "" {
		t.Fatal("a conflict that names nothing has a key")
	}
}

func TestReopenedItemClearsReopenedAfterRunAndReturnsRefusalBrief(t *testing.T) {
	t.Parallel()
	const itemID = "item-a"
	f, l := passFixture(t, itemID)
	at := l.cfg.Now()

	// Seed an initial landed run and a subsequent verdicts-withdrawn reopen,
	// with zero retired StateInProgress item-state events.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, run.Record{
			RunID:        "run-landed-1",
			ItemID:       itemID,
			LaneID:       "lane-1",
			Backend:      "fixture",
			State:        run.StateExited,
			ExitCode:     countPtr(0),
			EndCause:     run.EndNormalExit,
			StartedAt:    at.Add(-2 * time.Hour).Format(time.RFC3339),
			FinishedAt:   at.Add(-2*time.Hour + time.Minute).Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{},
		}); err != nil {
			return err
		}
		id := itemID
		_, err := tx.Append(event.Event{
			Kind:       item.VerdictsWithdrawnKind,
			ObjectType: "item",
			ObjectID:   &id,
			Payload:    []byte(`{"reason":"sync-design","by":"tillr-item"}`),
			At:         at.Add(-time.Hour),
		})
		return err
	})

	// Before any post-reopen run, reopenedAfterRun is true in both readers and the item
	// dispatches cold (reason: ready, Returned: nil).
	s, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		full, err := readRunHistory(r)
		if err != nil {
			return err
		}
		if !full.ReopenedAfterRun[itemID] {
			t.Fatalf("readRunHistory: reopenedAfterRun[%q] = false, want true", itemID)
		}
		scoped, err := readRunHistoryForItems(r, []string{itemID}, []string{"run-landed-1"})
		if err != nil {
			return err
		}
		if !scoped.ReopenedAfterRun[itemID] {
			t.Fatalf("readRunHistoryForItems: reopenedAfterRun[%q] = false, want true", itemID)
		}
		return nil
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	first := mustPlan(t, l)[0].decision
	if first.Action != ActionDispatch || first.Reason != ReasonReady || first.Returned != nil {
		t.Fatalf("first post-reopen dispatch = %+v, want ready dispatch with nil Returned", first)
	}

	// Simulate the post-reopen run executing and failing a pre-gate refusal (RefusalFence).
	const refusalDetail = "fence escape: touched outside allowed_paths"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		runID := first.RunRequest.RunID
		if err := applyTerminal(tx, run.Record{
			RunID:        runID,
			ItemID:       itemID,
			LaneID:       first.LaneID,
			Backend:      first.RunRequest.Backend,
			State:        run.StateExited,
			ExitCode:     countPtr(0),
			EndCause:     run.EndNormalExit,
			StartedAt:    at.Format(time.RFC3339),
			FinishedAt:   at.Add(time.Minute).Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{},
		}); err != nil {
			return err
		}
		return appendEffect(tx, RefusalKind, runID, refusalPayload{
			ItemID: itemID,
			Step:   RefusalFence,
			Detail: refusalDetail,
		}, at.Add(time.Minute))
	})

	// After the post-reopen run finishes, reopenedAfterRun clears in both readers.
	s, err = store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		full, err := readRunHistory(r)
		if err != nil {
			return err
		}
		if full.ReopenedAfterRun[itemID] {
			t.Fatalf("readRunHistory: reopenedAfterRun[%q] = true after run, want false", itemID)
		}
		scoped, err := readRunHistoryForItems(r, []string{itemID}, []string{"run-landed-1", first.RunRequest.RunID})
		if err != nil {
			return err
		}
		if scoped.ReopenedAfterRun[itemID] {
			t.Fatalf("readRunHistoryForItems: reopenedAfterRun[%q] = true after run, want false", itemID)
		}
		return nil
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	// The subsequent dispatch receives returnedEnding and "## Your previous attempt" refusal detail.
	second := mustPlan(t, l)[0].decision
	if second.Action != ActionDispatch || second.Returned == nil {
		t.Fatalf("second post-reopen dispatch = %+v, want dispatch with Returned ending", second)
	}
	if second.Returned.Cause != RefusalFence || !strings.Contains(second.Returned.Detail, refusalDetail) {
		t.Fatalf("Returned = %+v, want Cause=%q and Detail containing %q", second.Returned, RefusalFence, refusalDetail)
	}
	brief := returnedBrief(*second.Returned)
	if !strings.Contains(brief, "## Your previous attempt") || !strings.Contains(brief, refusalDetail) {
		t.Fatalf("returnedBrief missing '## Your previous attempt' or refusal detail:\n%s", brief)
	}
}

func TestNoOpEndingEvidenceHashesRefusalDetailWithWorktree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := &Loop{}

	_, k1 := l.endingEvidence(ctx, Candidate{RunID: "run-x-a1", RefusalDetail: "worker ran run-x-a1 and made no commit: missing file"}, RefusalNoOp)
	_, k2 := l.endingEvidence(ctx, Candidate{RunID: "run-x-a2", RefusalDetail: "worker ran run-x-a2 and made no commit: missing file"}, RefusalNoOp)
	_, k3 := l.endingEvidence(ctx, Candidate{RunID: "run-x-a3", RefusalDetail: "worker ran run-x-a3 and made no commit: permission denied"}, RefusalNoOp)
	if k1 == "" || k1 != k2 {
		t.Fatalf("same RefusalNoOp detail differing only by run id produced different keys: %q vs %q", k1, k2)
	}
	if k1 == k3 {
		t.Fatalf("different RefusalNoOp details on same empty worktree produced identical key %q", k1)
	}
	if prev, repeated := repeatedEnding([]chainEnding{{RunID: "run-x-a1", Producer: "build", Cause: RefusalNoOp, Key: k1}}, chainEnding{RunID: "run-x-a2", Producer: "build", Cause: RefusalNoOp, Key: k2}); !repeated || prev != "run-x-a1" {
		t.Fatalf("repeatedEnding for identical RefusalNoOp = (%q, %v), want (run-x-a1, true)", prev, repeated)
	}
	if prev, repeated := repeatedEnding([]chainEnding{{RunID: "run-x-a1", Producer: "build", Cause: RefusalNoOp, Key: k1}}, chainEnding{RunID: "run-x-a3", Producer: "build", Cause: RefusalNoOp, Key: k3}); repeated {
		t.Fatalf("repeatedEnding for distinct RefusalNoOp detail = (%q, true), want false", prev)
	}
}

func TestNoOpReturnRetainsWorkflowNodeWithoutResettingToClassify(t *testing.T) {
	t.Parallel()
	const itemID = "item-noop-wf"
	f, l := passFixture(t, itemID)
	if l.cfg.Policy.Seats == nil {
		l.cfg.Policy.Seats = map[string]string{}
	}
	l.cfg.Policy.Seats["classify"] = "fixture"
	at := l.cfg.Now()
	wf := &Workflow{
		Name:    "single-worker",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "classify", Kind: "agent", Seat: "classify", Access: "read_only"},
			{ID: "work", Kind: "agent", Seat: "build", Access: "write"},
		},
		Edges: []WorkflowEdge{{From: "classify", To: "work"}},
	}

	// Record a completed work-node run (NodeIndex=1) that ended with RefusalNoOp on a
	// non-resumable session (empty SessionID -> cannot-resume).
	fixtureWrite(t, f, func(tx *store.Tx) error {
		runID := "run-item-noop-wf-a1-n2"
		if err := applyTerminal(tx, run.Record{
			RunID:        runID,
			ItemID:       itemID,
			LaneID:       "lane-1",
			Backend:      "fixture",
			State:        run.StateExited,
			ExitCode:     countPtr(0),
			EndCause:     run.EndNormalExit,
			StartedAt:    at.Format(time.RFC3339),
			FinishedAt:   at.Add(time.Minute).Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{},
		}); err != nil {
			return err
		}
		return appendEffect(tx, RefusalKind, runID, refusalPayload{
			ItemID:   itemID,
			Step:     RefusalNoOp,
			Detail:   "no commit produced",
			Evidence: endingKey(RefusalNoOp, nil, "no commit produced\nno checkout", runID),
			WorkerSession: &WorkerSession{
				LaneID:    "lane-1",
				Workflow:  wf,
				NodeIndex: 1,
			},
		}, at.Add(time.Minute))
	})

	next := mustPlan(t, l)[0].decision
	if next.Action != ActionDispatch || next.Returned == nil || next.Returned.Cause != RefusalNoOp {
		t.Fatalf("next decision = %+v, want dispatch with RefusalNoOp return", next)
	}
	if next.Workflow == nil || next.NodeIndex != 1 || next.Workflow.Stages[next.NodeIndex].ID != "work" {
		t.Fatalf("RefusalNoOp reset workflow to node %d (%v), want node 1 (work) without resetting to classify", next.NodeIndex, next.Workflow)
	}
}
