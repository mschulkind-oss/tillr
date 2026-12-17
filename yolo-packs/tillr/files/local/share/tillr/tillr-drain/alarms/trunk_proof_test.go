package alarms

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestTrunkProofAlarmsLifecycle(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	appendEv := func(kind, objType, objID string, at time.Time, payload any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			id := objID
			_, err := tx.Append(event.Event{
				Kind:       kind,
				ObjectType: objType,
				ObjectID:   &id,
				At:         at,
				Payload:    raw,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Raise all event-based and table-based trunk proof alarms.
	appendEv(RevertMachineryFailedKind, "landing", "deadbeef", t0, map[string]any{"detail": "git commit failed"})
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, 'drain.heavy-fault', 'trunk', 'tip1', '{"tip_sha":"tip1","detail":"supervisor exited 1"}')`, t0.Add(time.Second).UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	appendEv(BumpLandingsFailedKind, "rolling", "rolling", t0.Add(2*time.Second), map[string]any{"detail": "database is locked"})
	appendEv(TrunkReplayUnknownKind, "replay", "replay", t0.Add(3*time.Second), map[string]any{"detail": "trunk replay could not judge: replay exited 2"})

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS rolling_runs (run_id TEXT PRIMARY KEY, base_sha TEXT NOT NULL, tip_sha TEXT NOT NULL, outcome TEXT NOT NULL, failing_checks TEXT NOT NULL, at INTEGER NOT NULL)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS rolling_state (id INTEGER PRIMARY KEY, watermark_sha TEXT NOT NULL DEFAULT '', landings_since INTEGER NOT NULL DEFAULT 0, last_run_at INTEGER NOT NULL DEFAULT 0, last_tip_sha TEXT NOT NULL DEFAULT '', last_outcome TEXT NOT NULL DEFAULT '')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO rolling_runs (run_id, base_sha, tip_sha, outcome, failing_checks, at) VALUES (?, ?, ?, ?, ?, ?)`,
			"rolling-1", "base123", "tip123", "unknown", "[]", t0.Add(4*time.Second).UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT OR REPLACE INTO rolling_state (id, watermark_sha, landings_since, last_run_at, last_tip_sha, last_outcome) VALUES (1, ?, ?, ?, ?, ?)`,
			"base123", 1, t0.Add(5*time.Second).UnixMilli(), "tip123", "red-unfiled")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var active []Alarm
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		active, err = Read(r, t0.Add(time.Minute), nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	wantKinds := map[string]string{
		RevertMachineryFailed: "git commit failed",
		RollingUnknown:        "rolling run rolling-1",
		RollingRedUnfiled:     "filing the trunk fixer failed",
		HeavyFault:            "supervisor exited 1",
		BumpLandingsFailed:    "database is locked",
		TrunkReplayUnknown:    "trunk replay could not judge: replay exited 2",
	}
	got := map[string]Alarm{}
	for _, a := range active {
		got[a.Kind] = a
	}
	for kind, wantSub := range wantKinds {
		a, ok := got[kind]
		if !ok {
			t.Fatalf("missing alarm %q in %+v", kind, active)
		}
		if !strings.Contains(a.Cause, wantSub) {
			t.Errorf("alarm %q cause = %q, want substring %q", kind, a.Cause, wantSub)
		}
	}

	// A progress transition is not the end of the heavy attempt, so the fault stays raised.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, 'drain.heavy-progress', 'trunk', 'tip1', '{"tip_sha":"tip1","phase":"progress","outcome":"green"}')`, t0.Add(9*time.Second).UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		active, err = Read(r, t0.Add(9*time.Second+time.Millisecond), nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := kindsOf(active); !got[HeavyFault] {
		t.Fatalf("heavy fault cleared by phase=progress; active = %+v", active)
	}

	// Clear each alarm and verify none remain.
	appendEv(RevertMachineryClearedKind, "landing", "deadbeef", t0.Add(10*time.Second), map[string]any{})
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, 'drain.heavy-progress', 'trunk', 'tip1', '{"tip_sha":"tip1","phase":"ended","outcome":"green"}')`, t0.Add(11*time.Second).UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	appendEv(BumpLandingsClearedKind, "rolling", "rolling", t0.Add(12*time.Second), map[string]any{})
	appendEv(TrunkReplayClearedKind, "replay", "replay", t0.Add(13*time.Second), map[string]any{})
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO rolling_runs (run_id, base_sha, tip_sha, outcome, failing_checks, at) VALUES (?, ?, ?, ?, ?, ?)`,
			"rolling-2", "base123", "tip456", "green", "[]", t0.Add(14*time.Second).UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT OR REPLACE INTO rolling_state (id, watermark_sha, landings_since, last_run_at, last_tip_sha, last_outcome) VALUES (1, ?, ?, ?, ?, ?)`,
			"tip456", 0, t0.Add(14*time.Second).UnixMilli(), "tip456", "green")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		active, err = Read(r, t0.Add(2*time.Minute), nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(active) != 0 {
		t.Fatalf("alarms after clear = %+v, want none", active)
	}
}
func TestTrunkReplayUnknownClearsOnAfterMergeGreenProof(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	t0 := time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC)

	record := func(kind, objType, objID string, at time.Time, payload string) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, ?, ?, ?)`, at.UnixMilli(), kind, objType, objID, payload)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	active := func(at time.Time) map[string]bool {
		t.Helper()
		var alarms []Alarm
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			alarms, err = Read(r, at, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return kindsOf(alarms)
	}

	// Legacy go-check replay metadata made the pre-dispatch verdict unjudgeable.
	record(TrunkReplayUnknownKind, "replay", "replay", t0, `{"detail":"pre-dispatch tip verification could not judge: go-check: legacy check go-check has no kind/label replay metadata"}`)
	if got := active(t0.Add(time.Second)); !got[TrunkReplayUnknown] {
		t.Fatalf("trunk-replay-unknown not raised; active = %v", got)
	}

	// A red after-merge heavy proof does not judge the replay, so the alarm stays.
	record("drain.heavy-progress", "trunk", "tip1", t0.Add(2*time.Second), `{"tip_sha":"tip1","phase":"ended","outcome":"red"}`)
	if got := active(t0.Add(3 * time.Second)); !got[TrunkReplayUnknown] {
		t.Fatalf("trunk-replay-unknown cleared by red heavy proof; active = %v", got)
	}

	// A green after-merge heavy proof clears the stale replay alarm.
	record("drain.heavy-progress", "trunk", "tip1", t0.Add(4*time.Second), `{"tip_sha":"tip1","phase":"ended","outcome":"green"}`)
	if got := active(t0.Add(5 * time.Second)); got[TrunkReplayUnknown] {
		t.Fatalf("trunk-replay-unknown stuck after green after-merge proof; active = %v", got)
	}
}

func kindsOf(alarms []Alarm) map[string]bool {
	kinds := map[string]bool{}
	for _, a := range alarms {
		kinds[a.Kind] = true
	}
	return kinds
}
