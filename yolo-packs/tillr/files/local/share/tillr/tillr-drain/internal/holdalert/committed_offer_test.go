package holdalert

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// A worker that keeps retrying a refused land call is alive and in-session: its committed
// commit must not raise or keep a drain.run-committed alert. A passing offer check after the
// refusals re-arms the watchdog, and an exited run still clears it.
func TestPlanCommittedOfferCheckRetryBoundary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// The run face registers its offer-check and ending-call kinds; the drain only reads them.
	_ = event.Register("run.offer-check", "run")
	_ = event.Register("run.ending-call-failed", "run")
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, stmt := range []string{
			`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, title TEXT)`,
			`CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, state TEXT, started_at INTEGER, seat TEXT)`,
			`INSERT INTO items (item_id, title) VALUES ('item-1', 'Retry Item')`,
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

	commitAt := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	now := commitAt.Add(time.Hour)
	state := LaneCommitState{BaseSHA: "base111", HeadSHA: "head222", Clean: true, CommitAt: commitAt}
	inspect := func(string) (LaneCommitState, error) { return state, nil }
	appendRunEvent := func(kind string, payload map[string]any, at time.Time) {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		id := "run-1"
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: "run", ObjectID: &id, Payload: body, At: at})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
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
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			return ApplyCommitted(tx, changes, now)
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Control: a clean commit with no refusals raises the alert.
	got := plan()
	if len(got) != 1 || got[0].Clear || got[0].RunID != "run-1" {
		t.Fatalf("baseline clean commit: got %+v, want one open change", got)
	}
	apply(got)

	// A failed offer check while the worker is live retries: the open alert clears.
	appendRunEvent("run.offer-check", map[string]any{"result": "fail"}, commitAt.Add(10*time.Minute))
	got = plan()
	if len(got) != 1 || !got[0].Clear {
		t.Fatalf("failed offer check while live: got %+v, want clear", got)
	}
	apply(got)
	if got := plan(); len(got) != 0 {
		t.Fatalf("retrying worker re-armed before a passing check: got %+v", got)
	}

	// A run.ending-call-failed while live is also a retry, not idle time.
	appendRunEvent("run.ending-call-failed", map[string]any{"tool": "land"}, commitAt.Add(11*time.Minute))
	if got := plan(); len(got) != 0 {
		t.Fatalf("ending-call-failed while live: got %+v, want empty", got)
	}

	// A passing offer check alone must re-arm the committed watchdog: it is not a permanent disarm.
	appendRunEvent("run.offer-check", map[string]any{"result": "pass"}, commitAt.Add(12*time.Minute))
	got = plan()
	if len(got) != 1 || got[0].Clear || got[0].CommitSHA != "head222" {
		t.Fatalf("passing offer check after refusals: got %+v, want re-armed open change", got)
	}
	apply(got)

	// An exited run clears the alert regardless of its offer-check history.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE runs SET state = 'exited' WHERE run_id = 'run-1'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got = plan()
	if len(got) != 1 || !got[0].Clear {
		t.Fatalf("exited run: got %+v, want clear", got)
	}
}
