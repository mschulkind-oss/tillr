package drain

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// A closed item whose dead worker left an ended runs row and an unbounded
// (leased_until IS NULL) lane lease, with its pending claim still open, must have
// that lease released by reap: the item is terminal, so nothing can finish the claim.
func TestReapReleasesDeadPIDUnboundedLeaseOnClosedItemWithEndedRun(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Steps = streamSteps{&recordingSteps{}, f.root}

	plans := mustPlan(t, l)
	if len(plans) == 0 || plans[0].decision.Action != ActionDispatch {
		t.Fatalf("initial plan = %+v, want dispatch for item-a", plans)
	}
	p := plans[0]
	runID := p.decision.RunRequest.RunID
	laneID := p.decision.LaneID

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}
	runStreams(t, f, runID)

	exitZero := 0
	rec := run.Record{
		RunID:        runID,
		ItemID:       p.decision.ItemID,
		LaneID:       laneID,
		Backend:      "codex",
		State:        run.StateExited,
		ExitCode:     &exitZero,
		EndCause:     run.EndNormalExit,
		StartedAt:    l.cfg.Now().UTC().Format(time.RFC3339),
		FinishedAt:   l.cfg.Now().UTC().Format(time.RFC3339),
		ArtifactRefs: []run.ArtifactRef{},
	}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal run.Record: %v", err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.Apply(ctx, tx, record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          run.RecordKind,
			ID:            "run-record-" + runID,
			Producer:      record.Producer{System: record.System, Utility: "test", Version: "1"},
			CreatedAt:     l.cfg.Now().UTC(),
			Subject:       &record.Subject{Kind: "run", ID: runID},
			Payload:       body,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE lanes SET state = ?, retention_state = ?, run_id = ?, leased_until = NULL WHERE lane_id = ?`,
			run.LaneStateLeased, run.LaneRetentionLeased, runID, laneID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE runs SET runner_pid = ?, runner_start = ? WHERE run_id = ?`,
			os.Getpid(), "999999999-recycled", runID,
		); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = ?`, p.decision.ItemID)
		return err
	})

	if _, err := l.reapDeadAndExpired(ctx, l.cfg.Now(), nil); err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}
	if holder := laneHolder(t, f, laneID); holder != "" {
		t.Fatalf("lane %s still leased to %q after reap of closed item, want free", laneID, holder)
	}
	var runState string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM runs WHERE run_id = ?`, runID).Scan(&runState)
	})
	if runState != run.StateExited {
		t.Fatalf("runs.state = %q, want %q (ended run must keep its state)", runState, run.StateExited)
	}
}

// A closed item's unbounded lease whose runner process is still alive must not be
// released by reap, even though its run row is ended.
func TestReapKeepsUnboundedLeaseOnClosedItemWhenRunnerPIDIsLive(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Steps = streamSteps{&recordingSteps{}, f.root}

	plans := mustPlan(t, l)
	if len(plans) == 0 || plans[0].decision.Action != ActionDispatch {
		t.Fatalf("initial plan = %+v, want dispatch for item-a", plans)
	}
	p := plans[0]
	runID := p.decision.RunRequest.RunID
	laneID := p.decision.LaneID

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}
	runStreams(t, f, runID)

	selfPID := os.Getpid()
	selfStart, err := run.ProcessStart(selfPID)
	if err != nil || selfStart == "" {
		t.Fatalf("ProcessStart(%d) = %q, %v", selfPID, selfStart, err)
	}
	exitZero := 0
	rec := run.Record{
		RunID:        runID,
		ItemID:       p.decision.ItemID,
		LaneID:       laneID,
		Backend:      "codex",
		State:        run.StateExited,
		ExitCode:     &exitZero,
		EndCause:     run.EndNormalExit,
		StartedAt:    l.cfg.Now().UTC().Format(time.RFC3339),
		FinishedAt:   l.cfg.Now().UTC().Format(time.RFC3339),
		ArtifactRefs: []run.ArtifactRef{},
	}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal run.Record: %v", err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.Apply(ctx, tx, record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          run.RecordKind,
			ID:            "run-record-" + runID,
			Producer:      record.Producer{System: record.System, Utility: "test", Version: "1"},
			CreatedAt:     l.cfg.Now().UTC(),
			Subject:       &record.Subject{Kind: "run", ID: runID},
			Payload:       body,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE lanes SET state = ?, retention_state = ?, run_id = ?, leased_until = NULL WHERE lane_id = ?`,
			run.LaneStateLeased, run.LaneRetentionLeased, runID, laneID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE runs SET runner_pid = ?, runner_start = ? WHERE run_id = ?`,
			selfPID, selfStart, runID,
		); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = ?`, p.decision.ItemID)
		return err
	})

	if _, err := l.reapDeadAndExpired(ctx, l.cfg.Now(), nil); err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}
	if holder := laneHolder(t, f, laneID); holder != runID {
		t.Fatalf("lane %s holder = %q, want %q: live runner PID must keep its lease", laneID, holder, runID)
	}
}
