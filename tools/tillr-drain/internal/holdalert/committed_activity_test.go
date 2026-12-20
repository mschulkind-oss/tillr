package holdalert

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// A committed run that keeps showing activity is re-armed to that activity time,
// so drain.run-committed-not-ended measures idle time from the newest activity.
func TestPlanCommittedRearmsOnRecordedActivity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, stmt := range []string{
			`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, title TEXT)`,
			`CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, state TEXT, started_at INTEGER, seat TEXT)`,
			`INSERT INTO items (item_id, title) VALUES ('item-1', 'Title')`,
			`INSERT INTO runs (run_id, item_id, lane_id, state) VALUES ('run-1', 'item-1', 'lane-1', 'running')`,
		} {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// The run face registers run.activity; the drain only reads it.
	_ = event.Register("run.activity", "run")
	_ = event.Register("run.progress", "run")
	commitAt := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	state := LaneCommitState{BaseSHA: "base111", HeadSHA: "head222", Clean: true, CommitAt: commitAt}
	inspect := func(string) (LaneCommitState, error) { return state, nil }
	now := commitAt.Add(2 * time.Minute)
	plan := func() []CommittedChange {
		t.Helper()
		var out []CommittedChange
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			out, err = PlanCommitted(r, inspect, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	apply := func(changes []CommittedChange) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error { return ApplyCommitted(tx, changes, now) }); err != nil {
			t.Fatal(err)
		}
	}
	recordActivity := func(kind string, at time.Time) {
		t.Helper()
		id := "run-1"
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(eventFor(kind, &id, at))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	got := plan()
	if len(got) != 1 || got[0].Clear {
		t.Fatalf("commit: got %+v", got)
	}
	apply(got)

	// Activity recorded after the open event re-arms the same commit to that time.
	recordActivity("run.activity", commitAt.Add(10*time.Minute))
	now = commitAt.Add(10*time.Minute + 30*time.Second)
	got = plan()
	if len(got) != 1 || got[0].Clear || got[0].CommitSHA != "head222" || !got[0].Since.Equal(commitAt.Add(10*time.Minute)) {
		t.Fatalf("re-arm: got %+v, want since at activity time", got)
	}
	apply(got)

	// Re-planning with the same activity: idempotent.
	if got := plan(); len(got) != 0 {
		t.Fatalf("idempotent after re-arm: got %+v", got)
	}

	// Activity later than the planning time is ignored.
	recordActivity("run.progress", commitAt.Add(20*time.Minute))
	now = commitAt.Add(15 * time.Minute)
	if got := plan(); len(got) != 0 {
		t.Fatalf("future activity: got %+v, want empty", got)
	}

	// Activity not later than the commit is ignored, and so is one already covered.
	recordActivity("run.activity", commitAt.Add(-time.Minute))
	now = commitAt.Add(21 * time.Minute)
	if got := plan(); len(got) != 1 || !got[0].Since.Equal(commitAt.Add(20*time.Minute)) {
		t.Fatalf("activity after 20m: got %+v", got)
	}
}

func eventFor(kind string, id *string, at time.Time) event.Event {
	return event.Event{Kind: kind, ObjectType: "run", ObjectID: id, At: at, Payload: []byte(`{}`)}
}
