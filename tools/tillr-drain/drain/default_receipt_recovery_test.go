package drain

import (
	"context"
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// One item, one footer worker, a passing fixture gate and no other trunk writer.
// Unlike the controlled continuation prefix, keep the implicit workflow through
// examination and gate. Only the publisher exits before acknowledging its receipt.
func TestDefaultReceiptRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	tools := buildRecoveryLandingTools(t)
	const script = `set -eu; echo candidate > candidate.txt; git add candidate.txt; git commit -qm candidate; echo 'RESULT: done'`
	f, dispatch, _, d := continuationDispatchFixture(t, script, false)
	if d.Workflow == nil || d.WorkflowSource != "implicit" || d.SelectedWorkflow != singleWorkerWorkflow ||
		len(d.Workflow.Stages) != 1 || d.RunRequest.NodeID != "work" || d.Attempt != 1 {
		t.Fatalf("expected implicit single-worker dispatch: %+v", d)
	}
	id := d.RunRequest.RunID
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	head := dispatch.headOf(ctx, d.LaneID)
	tree := runGit(t, f.root, "rev-parse", head+"^{tree}")

	p := pendingTerminalFixture{f: f, runID: id}
	l := p.recoveryLandingLoop(t, tools)
	// Drive the two coordinators separately so only the child can publish.
	l.gateLand.Gate.Active = true
	l.gateLand.Land.Active = true
	var result LoopResult
	settleContinuation(t, l, &result)
	l.scanAndGate(ctx, &result)
	l.examinations.Wait()
	if stop, err := l.drainCompletions(ctx, &result); stop != "" || err != nil {
		t.Fatalf("gate: %s / %v", stop, err)
	}

	checkCandidate := func() {
		t.Helper()
		w := readContinuationWork(t, f)
		if w == nil || !w.Gated || w.Decision.Workflow == nil || !isCandidateLandEligible(w, id) {
			t.Fatalf("not pending for land: %+v", w)
		}
		c := w.Candidate
		if c.ItemID != d.ItemID || c.LaneID != d.LaneID || c.RunID != id ||
			c.BaseSHA != base || c.HeadSHA != head || c.Workflow != singleWorkerWorkflow ||
			c.Request == nil || c.Request.RunID != id || c.Request.Attempt != d.Attempt || c.Request.NodeID != "work" {
			t.Fatalf("wrong gated candidate: %+v", c)
		}
	}
	checkCandidate()

	publisherPID, err := publishReceipt(ctx, p, tools)
	if err != nil {
		t.Fatal(err)
	}
	// Workflow claims use Owner and Examining, not the non-workflow Examiner.
	if w := readContinuationWork(t, f); w == nil || w.Done || !w.Examining || w.Owner == nil || w.Owner.PID != publisherPID {
		t.Fatalf("expected unacknowledged claim by %d: %+v", publisherPID, w)
	}
	if state, owner, expiry := laneRow(t, f, d.LaneID); state != run.LaneStateLeased || owner != id || expiry != "" {
		t.Fatalf("publisher lease: %s/%s/%s", state, owner, expiry)
	}

	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	if runGit(t, f.root, "rev-parse", tip+"^") != base || runGit(t, f.root, "rev-parse", tip+"^{tree}") != tree {
		t.Fatalf("expected one squash of %s onto %s, got %s", head, base, tip)
	}
	checkReceipt := func(wantState string) {
		t.Helper()
		var state string
		var receipts, runs int
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT i.state, (SELECT COUNT(*) FROM landings), (SELECT COUNT(*) FROM runs)
				FROM landings l JOIN items i ON i.item_id=l.item_id
				WHERE l.item_id=? AND l.run_id=? AND l.result='landed'
				AND l.base_sha=? AND l.head_sha=? AND l.gated_tree=? AND l.landed_tree=? AND l.trunk_after=?`,
				d.ItemID, id, base, head, tree, tree, tip).Scan(&state, &receipts, &runs)
		})
		if state != wantState || receipts != 1 || runs != 1 || runGit(t, f.root, "rev-parse", TrunkRef) != tip {
			t.Fatalf("state=%s receipts=%d runs=%d, want %s/1/1 at %s", state, receipts, runs, wantState, tip)
		}
		var history []string
		for _, e := range eventsAfter(t, f.storePath, 0) {
			switch e.kind {
			case dispatchStartedKind, run.FinishKind, run.ResumeKind, candidateReadyKind, GateVerdictKind, candidateGatedKind, examinationDoneKind:
				if e.object != id {
					t.Fatalf("%s on unexpected run %s", e.kind, e.object)
				}
			case "land.landing", "item.verdict":
				if e.object != d.ItemID {
					t.Fatalf("%s on unexpected item %s", e.kind, e.object)
				}
			default:
				continue
			}
			history = append(history, e.kind)
		}
		want := []string{dispatchStartedKind, run.FinishKind, candidateReadyKind, GateVerdictKind, candidateGatedKind, "land.landing"}
		if wantState == StateLanded {
			want = append(want, "item.verdict", examinationDoneKind)
		}
		if !slices.Equal(history, want) {
			t.Fatalf("run %s: got %v, want %v", id, history, want)
		}
	}
	checkReceipt(StateInQueue)

	replacement := p.recoveryLandingLoop(t, tools)
	replacement.cfg.Steps = receiptRestartSteps{Steps: replacement.cfg.Steps, p: p, t: t}
	if reaped, err := replacement.reapDeadAndExpired(ctx, replacement.cfg.Now(), nil); err != nil || !reaped {
		t.Fatalf("reap: %v / %v", reaped, err)
	}
	checkCandidate()
	if causes := laneReleases(t, f, id); len(causes) == 0 || causes[len(causes)-1] != laneReleaseReap {
		t.Fatalf("lane releases: %v", causes)
	}
	for i := range 2 {
		if err := replacement.reconcileLandedItems(ctx, replacement.cfg.Now()); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			checkReceipt(StateInQueue)
		}
		replacement.scanAndLand(ctx, &result)
		if stop, err := replacement.drainCompletions(ctx, &result); stop != "" || err != nil || result.Landed != 1 {
			t.Fatalf("replacement: %s / %v / %+v", stop, err, result)
		}
		checkReceipt(StateLanded)
		if state, owner := readLaneLease(t, f, d.LaneID); state != run.LaneStateIdle || owner != "" {
			t.Fatalf("lane: %s/%s", state, owner)
		}
	}
}
