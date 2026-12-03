package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/liverun"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDrainDependentFlaggedOrHeldWhileLiveProofOwedAndReleasedWhenRecorded(t *testing.T) {
	f, l := passFixture(t, "live-a", "hold-dep", "flag-dep", "unrelated")
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "base")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "live-a landed")
	landed := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, landed)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`
			UPDATE items SET state='landed' WHERE item_id='live-a';
			INSERT INTO item_criteria(item_id, criterion_id, text, state, claim_class, live_check)
				VALUES ('live-a', 'live-run', 'live proof', 'open', 'live-run', 'product-live-smoke');
			INSERT INTO item_edges(item_id, blocked_by, kind) VALUES
				('hold-dep', 'live-a', 'blocked_by'),
				('flag-dep', 'live-a', 'after');
			INSERT INTO lanes(lane_id, state) VALUES ('lane-1', 'idle'), ('lane-2', 'idle'), ('lane-3', 'idle');
			INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq)
			VALUES ('land-a', 'live-a', 'run-a', 'verdict-a', 'landed', ?, ?, ?, ?, 1);
		`, base, landed, base, landed)
		return err
	})

	decisions := func() map[string]Decision {
		t.Helper()
		s := openFixture(t, f.storePath)
		defer s.Close()
		out := map[string]Decision{}
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			envs, err := Plan(r, Pass{}, l.cfg.Policy, nil)
			if err != nil {
				return err
			}
			for _, env := range envs {
				var d Decision
				if err := json.Unmarshal(env.Payload, &d); err != nil {
					return err
				}
				out[d.ItemID] = d
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}

	got := decisions()
	if d := got["hold-dep"]; d.Action != ActionHold || d.Reason != ReasonLiveProofOwed {
		t.Fatalf("hold-dep = %+v, want hold %s", d, ReasonLiveProofOwed)
	}
	for _, id := range []string{"flag-dep", "unrelated"} {
		if d := got[id]; d.Action != ActionDispatch {
			t.Fatalf("%s = %+v, want dispatch while the proof is owed", id, d)
		}
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		return storelog.AppendLiveRun(tx, storelog.LiveRunPayload{
			LiveRunID: "live-1", CheckID: "product-live-smoke", Environment: "staging",
			Result: "pass", EvaluatedCommit: landed, ItemID: "live-a", CoveredItems: []string{"live-a"},
		}, time.Now())
	})
	got = decisions()
	for _, id := range []string{"hold-dep", "flag-dep", "unrelated"} {
		if d := got[id]; d.Action != ActionDispatch {
			t.Fatalf("%s = %+v, want dispatch once the proof is recorded", id, d)
		}
	}
}

func TestFailedLiveRunReopensLandedItemAndReconcilesDependents(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "live-a", "queued-dep", "after-dep", "landed-dep", "unrelated")
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "base")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "L1 landed")
	l1 := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, l1)

	checks := filepath.Join(f.root, "tools", "gate", "checks")
	if err := os.MkdirAll(checks, 0o755); err != nil {
		t.Fatal(err)
	}
	decl, _ := json.Marshal(map[string]any{"id": "product-live-smoke", "label": "smoke", "scope": "tree", "tier": "live",
		"environment": "staging", "timeout_ms": 60000, "command": []string{"true"}})
	if err := os.WriteFile(filepath.Join(checks, "product-live-smoke.json"), decl, 0o644); err != nil {
		t.Fatal(err)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`
			UPDATE items SET state='landed' WHERE item_id IN ('live-a', 'landed-dep');
			INSERT INTO item_criteria(item_id, criterion_id, text, state, claim_class, live_check)
				VALUES ('live-a', 'live-run', 'live proof', 'open', 'live-run', 'product-live-smoke');
			INSERT INTO item_edges(item_id, blocked_by, kind) VALUES
				('queued-dep', 'live-a', 'blocked_by'),
				('after-dep', 'live-a', 'after'),
				('landed-dep', 'live-a', 'blocked_by');
			INSERT INTO lanes(lane_id, state) VALUES ('lane-1', 'idle'), ('lane-2', 'idle'), ('lane-3', 'idle');
			INSERT INTO runs(run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at)
				VALUES ('run-a', 'live-a', 'lane-1', 'fixture', 'exited', 0, 1, 2);
			INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq)
				VALUES ('land-a', 'live-a', 'run-a', 'verdict-a', 'landed', ?, ?, ?, ?, 1);
		`, base, l1, base, l1)
		return err
	})

	plan := func() (map[string]Decision, map[string]bool) {
		t.Helper()
		s := openFixture(t, f.storePath)
		defer s.Close()
		out := map[string]Decision{}
		failed := map[string]bool{}
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			envs, err := Plan(r, Pass{}, l.cfg.Policy, nil)
			if err != nil {
				return err
			}
			for _, env := range envs {
				var d Decision
				if err := json.Unmarshal(env.Payload, &d); err != nil {
					return err
				}
				out[d.ItemID] = d
			}
			failed, err = liveFailedItems(r, map[string]string{"live-a": itemState(t, r, "live-a")})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out, failed
	}
	coordinator := func(outcome liverun.Outcome, output string) {
		t.Helper()
		_, err := liverun.NewCoordinator(liverun.Config{
			Root: f.root, Store: f.storePath, SkipWorktree: true,
			Runner: func(context.Context, liverun.RunRequest) liverun.RunResult {
				return liverun.RunResult{Outcome: outcome, RawOutput: output}
			},
		}).Step(ctx)
		if err != nil {
			t.Fatal(err)
		}
	}

	// L1 lands and its live check fails.
	coordinator(liverun.OutcomeFail, "smoke: request refused at "+l1+" after 3024 ms")

	s := openFixture(t, f.storePath)
	var state, criterion, step string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id = 'live-a'`).Scan(&state); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT state FROM item_criteria WHERE item_id = 'live-a' AND criterion_id = 'live-run'`).Scan(&criterion); err != nil {
			return err
		}
		return r.QueryRow(`SELECT json_extract(payload, '$.step') FROM events WHERE kind = ? AND object_type = 'run' AND object_id = 'run-a'`, RefusalKind).Scan(&step)
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if state != StateInQueue || criterion != "not-done" || step != RefusalLiveRun {
		t.Fatalf("after the failure: item %q, criterion %q, refusal %q; want the same item in-queue, not-done, live-run", state, criterion, step)
	}

	got, failed := plan()
	d := got["live-a"]
	if d.Action != ActionDispatch || d.Returned == nil || d.Returned.Cause != RefusalLiveRun || d.Returned.RunID != "run-a" || len(d.Returned.Checks) != 1 {
		t.Fatalf("reopened item = %+v (returned %+v), want a dispatch returning the live-run ending", d, d.Returned)
	}
	if !failed["live-a"] {
		t.Fatal("the reopened item is not in the failed set while it awaits its forward fix")
	}
	// Queued dependents (both edge kinds) block at once; unrelated work and the landed
	// dependent, which is flagged by the view and never reopened, are untouched.
	for _, id := range []string{"queued-dep", "after-dep"} {
		if got[id].Action != ActionHold || got[id].Reason != ReasonBlocked {
			t.Fatalf("%s = %+v, want hold %s", id, got[id], ReasonBlocked)
		}
	}
	if got["unrelated"].Action != ActionDispatch {
		t.Fatalf("unrelated = %+v, want dispatch", got["unrelated"])
	}
	if dep := got["landed-dep"]; dep.Action != ActionHold || dep.Reason != ReasonNotReady || dep.From != StateLanded {
		t.Fatalf("landed-dep = %+v, want it left landed, never reverted or reopened", dep)
	}

	// The reopened item's worker is briefed from the scrubbed log, staged under the run's
	// scratch directory as <L1>-<check>.log.
	scratch := t.TempDir()
	staged, err := liverun.StageFailureLogs(scratch, d.Returned.Checks)
	if err != nil || len(staged) != 1 || staged[0] != filepath.Join(scratch, "live.logs", l1+"-product-live-smoke.log") {
		t.Fatalf("staged = %v, %v", staged, err)
	}
	if body, err := os.ReadFile(staged[0]); err != nil || !strings.Contains(string(body), "request refused") {
		t.Fatalf("staged log = %q, %v", body, err)
	}
	if brief := returnedBrief(*d.Returned) + liveLogsBrief(staged); !strings.Contains(brief, "forward fix") || !strings.Contains(brief, "live.logs") {
		t.Fatalf("brief lacks the forward-fix instruction and the log:\n%s", brief)
	}

	// The forward fix L2 lands: the item is landed again and owes the proof on L2. A
	// dependent waits under upstream-live-failed until that proof passes.
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "L2 forward fix")
	l2 := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, l2)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`
			UPDATE items SET state='landed' WHERE item_id = 'live-a';
			INSERT INTO runs(run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at)
				VALUES ('run-a2', 'live-a', 'lane-1', 'fixture', 'exited', 0, 3, 4);
			INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq)
				VALUES ('land-a2', 'live-a', 'run-a2', 'verdict-a2', 'landed', ?, ?, ?, ?, (SELECT COALESCE(MAX(seq), 0) FROM events));
		`, l1, l2, l1, l2)
		return err
	})
	got, failed = plan()
	if !failed["live-a"] {
		t.Fatal("the failure cleared before the forward fix passed live proof")
	}
	// A queued blocked_by dependent waits on the owed proof, and an after dependent only
	// carries the view's flag (OQ-LP2): the in-flight hold is pinned apart below.
	if got["queued-dep"].Action != ActionHold || got["queued-dep"].Reason != ReasonLiveProofOwed || got["after-dep"].Action != ActionDispatch {
		t.Fatalf("while the fix's proof is owed: queued-dep = %s %s, after-dep = %s", got["queued-dep"].Action, got["queued-dep"].Reason, got["after-dep"].Action)
	}

	// The live check passes on the combined tip: every dependent releases.
	coordinator(liverun.OutcomePass, "ok")
	got, failed = plan()
	if failed["live-a"] {
		t.Fatal("the failure did not clear once the forward fix passed live proof")
	}
	for _, id := range []string{"queued-dep", "after-dep", "unrelated"} {
		if got[id].Action != ActionDispatch {
			t.Fatalf("%s = %+v, want dispatch once the forward fix passed live proof", id, got[id])
		}
	}
}

func itemState(t *testing.T, r *store.Reader, id string) string {
	t.Helper()
	var state string
	if err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, id).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestInFlightDependentHoldsBeforeLandingUnderUpstreamLiveFailed(t *testing.T) {
	ctx := context.Background()
	f, l, c := heldCandidateFixtureInLane(t, "lane-1")
	decisionOf := func() Decision {
		t.Helper()
		for _, p := range mustPlan(t, l) {
			if p.decision.ItemID == c.ItemID {
				return p.decision
			}
		}
		t.Fatalf("no decision for %s", c.ItemID)
		return Decision{}
	}
	if d := decisionOf(); d.Action != ActionJudge {
		t.Fatalf("before the upstream failure, %s = %s %s, want judge", c.ItemID, d.Action, d.Reason)
	}
	// item-a holds a finished candidate waiting to be judged and landed; item-b, which it
	// depends on, is back in the queue after its live check failed.
	run := "run-b"
	body, _ := json.Marshal(map[string]any{"step": RefusalLiveRun, "item_id": "item-b", "red_sha": "l1", "evidence": "live-run:x"})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by, kind) VALUES ('item-a', 'item-b', 'blocked_by')`); err != nil {
			return err
		}
		_, err := tx.Append(event.Event{Kind: RefusalKind, ObjectType: "run", ObjectID: &run, Payload: body, At: time.Now().UTC()})
		return err
	})
	if d := decisionOf(); d.Action != ActionHold || d.Reason != ReasonUpstreamLiveFailed {
		t.Fatalf("with its dependency reopened, %s = %s %s, want hold %s (lane work retained)", c.ItemID, d.Action, d.Reason, ReasonUpstreamLiveFailed)
	}
	if err := l.checkItemTerminal(ctx, c.ItemID, "land"); err != nil {
		t.Fatalf("the held dependent's candidate was discarded: %v", err)
	}
}

func TestRepeatedIdenticalLiveFailureRoutesToDesignNotTheWorker(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "live-a")
	refusal := func(runID, key string) {
		body, _ := json.Marshal(map[string]any{"step": RefusalLiveRun, "item_id": "live-a", "evidence": key, "detail": "smoke refused"})
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at) VALUES (?, 'live-a', 'lane-1', 'fixture', 'exited', 0, 1, 2)`, runID); err != nil {
				return err
			}
			_, err := tx.Append(event.Event{Kind: RefusalKind, ObjectType: "run", ObjectID: &runID, Payload: body, At: time.Now().UTC()})
			return err
		})
	}
	routed := func(runID string) *secondFailure {
		t.Helper()
		s := openFixture(t, f.storePath)
		defer s.Close()
		var sf *secondFailure
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			sf, err = l.readRepeatedLiveEnding(r, Decision{ItemID: "live-a", Returned: &ReturnedEnding{RunID: runID, Cause: RefusalLiveRun}})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return sf
	}
	refusal("run-a1", "live-run:product-live-smoke=digest-1")
	if sf := routed("run-a1"); sf != nil {
		t.Fatalf("the first live failure was routed: %+v", sf)
	}
	refusal("run-a2", "live-run:product-live-smoke=digest-2")
	if sf := routed("run-a2"); sf != nil {
		t.Fatalf("a different live failure was routed: %+v", sf)
	}
	refusal("run-a3", "live-run:product-live-smoke=digest-2")
	sf := routed("run-a3")
	if sf == nil || sf.current != "run-a3" || !strings.HasPrefix(sf.text, IdenticalRepeatPrefix) || !strings.Contains(sf.text, "run-a2") {
		t.Fatalf("an identical live failure was not routed to design: %+v", sf)
	}
}
