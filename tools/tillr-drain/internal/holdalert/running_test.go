package holdalert

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func init() {
	for _, kind := range []string{laneKeptKind, laneFreedKind} {
		_ = event.Register(kind, "holdalert-test")
	}
}

func TestSweepRunningWithoutRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	exec := func(q string, args ...any) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error { _, err := tx.Exec(q, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE IF NOT EXISTS dispatches (decision_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, lane_id TEXT, run_id TEXT,
action TEXT NOT NULL, reason TEXT NOT NULL, dispatched_at INTEGER NOT NULL)`)
	exec(`CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, backend TEXT, state TEXT, started_at INTEGER, finished_at INTEGER)`)
	seq := 0
	decide := func(item, action, reason, run string, at time.Time) {
		t.Helper()
		seq++
		var runID any
		if run != "" {
			runID = run
		}
		exec(`INSERT INTO dispatches(decision_id,item_id,run_id,action,reason,dispatched_at) VALUES(?,?,?,?,?,?)`,
			item+"-"+string(rune('a'+seq)), item, runID, action, reason, at.UnixMilli())
	}
	ran := func(run, state string, started, finished time.Time) {
		t.Helper()
		exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES(?,?,?,?,?,?,?)`, run, "x", "lane", "b", state, started.UnixMilli(), finished.UnixMilli())
	}
	ago := func(d time.Duration) time.Time { return now.Add(-d) }

	// item-a: its judge run was reclaimed 100 minutes ago and the drain still says run-live.
	decide("item-a", "judge", "ready", "run-a", ago(3*time.Hour))
	ran("run-a", "exited", ago(3*time.Hour), ago(100*time.Minute))
	decide("item-a", "hold", "run-live", "", ago(time.Minute))
	// item-g: the run ended one minute ago, inside the grace.
	decide("item-g", "dispatch", "ready", "run-g", ago(time.Hour))
	ran("run-g", "exited", ago(time.Hour), ago(time.Minute))
	decide("item-g", "hold", "run-live", "", ago(time.Second))
	// item-l: a marked process is live, so the run is live.
	decide("item-l", "dispatch", "ready", "run-l", ago(time.Hour))
	ran("run-l", "exited", ago(time.Hour), ago(time.Hour))
	decide("item-l", "hold", "run-live", "", ago(time.Second))
	// item-o: a run row still open belongs to the orphan reaper.
	decide("item-o", "dispatch", "ready", "run-o", ago(time.Hour))
	ran("run-o", "running", ago(time.Hour), ago(time.Hour))
	decide("item-o", "hold", "run-live", "", ago(time.Second))
	// item-n: claimed 30 minutes ago and no run row ever appeared.
	decide("item-n", "dispatch", "ready", "run-n", ago(30*time.Minute))
	decide("item-n", "hold", "run-live", "", ago(time.Second))
	// item-h: not counted as running (latest decision is another hold).
	decide("item-h", "dispatch", "ready", "run-h", ago(time.Hour))
	ran("run-h", "exited", ago(time.Hour), ago(time.Hour))
	decide("item-h", "hold", "run-lost", "", ago(time.Second))
	// item-f, item-k: covered by drain-item-fault and drain-lane-kept.
	for _, id := range []string{"item-f", "item-k"} {
		decide(id, "dispatch", "ready", "run-"+id, ago(time.Hour))
		ran("run-"+id, "exited", ago(time.Hour), ago(time.Hour))
		decide(id, "hold", "run-live", "", ago(time.Second))
	}
	appendTo := func(kind, item, payload string) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: "item", ObjectID: &item, At: now, Payload: []byte(payload)})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	appendTo(itemFaultHeld, "item-f", `{"item_id":"item-f"}`)
	appendTo(laneKeptKind, "item-k", `{"lane_id":"lane-k","item_id":"item-k"}`)
	// item-d: ended items are never alerted.
	decide("item-d", "dispatch", "ready", "run-d", ago(time.Hour))
	ran("run-d", "exited", ago(time.Hour), ago(time.Hour))
	decide("item-d", "hold", "run-live", "", ago(time.Second))

	live := func() (map[string]bool, error) { return map[string]bool{"run-l": true}, nil }
	ended := func(_ *store.Reader, id string) (bool, error) { return id == "item-d", nil }
	plan := func(at time.Time) []Change {
		t.Helper()
		var out []Change
		if err := s.ReadTx(ctx, func(r *store.Reader) (err error) {
			out, err = Plan(r, live, ended, at, RunningGrace)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	apply := func(cs []Change, at time.Time) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error { return Apply(tx, cs, at) }); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]Change{}
	for _, c := range plan(now) {
		got[c.ItemID] = c
	}
	if len(got) != 2 || got["item-a"].State != runStateEnded || got["item-n"].State != runStateNone {
		t.Fatalf("want item-a (ended run) and item-n (no run record) only, got %+v", got)
	}
	cs := plan(now)
	apply(cs, now)
	// An unchanged condition records nothing more, however many passes see it.
	if again := plan(now.Add(time.Minute)); len(again) != 0 {
		t.Fatalf("an unchanged condition planned %+v", again)
	}
	apply(cs, now.Add(time.Minute)) // a stale plan applied twice is still one event
	count := func(kind string) (n int) {
		t.Helper()
		_ = s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, kind).Scan(&n)
		})
		return n
	}
	if n := count(RunningWithoutRunKind); n != 2 {
		t.Fatalf("want 2 events, got %d", n)
	}
	// A new decision for item-a clears it; item-n stays open.
	decide("item-a", "judge", "ready", "run-a2", now)
	clear := plan(now.Add(2 * time.Minute))
	if len(clear) != 1 || !clear[0].Clear || clear[0].ItemID != "item-a" {
		t.Fatalf("want a clear for item-a, got %+v", clear)
	}
	apply(clear, now.Add(2*time.Minute))
	if n := count(RunningClearedKind); n != 1 {
		t.Fatalf("want 1 clear, got %d", n)
	}
	// The lane is released: item-k's lane-kept no longer covers it.
	appendTo(laneFreedKind, "item-k", `{"lane_id":"lane-k"}`)
	opened := plan(now.Add(3 * time.Minute))
	if len(opened) != 1 || opened[0].ItemID != "item-k" {
		t.Fatalf("want item-k opened once its lane is released, got %+v", opened)
	}
}
