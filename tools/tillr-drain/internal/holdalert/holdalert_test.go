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

func init() {
	// The fault kinds belong to other packages; the test registers them so it can write them.
	for _, kind := range []string{itemFaultHeld, itemFaultCleared, obstacleHeld, obstacleCleared} {
		_ = event.Register(kind, "holdalert-test")
	}
}

func TestClassify(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		reason string
		want   bool
	}{
		{"boundary-scope-escape: node build wrote x", false}, // waits on work (builder)
		{"candidate-no-op", true},                            // needs a cause
		{"judge-backend-unavailable", false},                 // alarm class, mover names drain
		{"no-policy", true},
		{"capacity", false},       // waits on work
		{"ready", false},          // ready
		{"gate-replay", false},    // waits on the loop
		{"obstacle-owner", false}, // drain-obstacle-hold
		{"judge-unreadable", false},
		{"judge-unreadable: saved judgment belongs to another candidate", false},
		{"gate-stalled", false},
		{"adapter-refused", false},
		{"backend-closed", false},
		{"backend-window", false},
		{"condition-wait", false},
		{"condition-wait: models present", false},
		{"condition-wait-probed: models present", false},
		{"condition-probe-failed", false},
		{"condition-probe-failed: models present", false},
	} {
		if _, got := Classify(tc.reason); got != tc.want {
			t.Errorf("Classify(%q) = %v, want %v", tc.reason, got, tc.want)
		}
	}
	h, _ := Classify("no-policy")
	if h.Mover != "the owner" {
		t.Fatalf("mover is not holdrules' own: %q", h.Mover)
	}
}

func TestObserveRecordsOnceAndClears(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	observe := func(item, action, reason string) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error { return Observe(tx, item, action, reason, now) }); err != nil {
			t.Fatal(err)
		}
	}
	kinds := func(item string) []string {
		t.Helper()
		var out []string
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT kind FROM events WHERE object_id = ? AND kind IN (?, ?) ORDER BY seq`, item, HeldKind, ClearedKind)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var k string
				if err := rows.Scan(&k); err != nil {
					return err
				}
				out = append(out, k)
			}
			return rows.Err()
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	want := func(item string, w ...string) {
		t.Helper()
		got := kinds(item)
		if len(got) != len(w) {
			t.Fatalf("%s: events %v, want %v", item, got, w)
		}
		for i := range w {
			if got[i] != w[i] {
				t.Fatalf("%s: events %v, want %v", item, got, w)
			}
		}
	}

	observe("a", "dispatch", "ready") // never held: no clear
	want("a")
	observe("a", "hold", "candidate-no-op")
	want("a", HeldKind)
	observe("a", "hold", "candidate-no-op") // unchanged: no second event
	observe("a", "hold", "candidate-no-op")
	want("a", HeldKind)
	observe("a", "hold", "capacity") // left the hold
	want("a", HeldKind, ClearedKind)
	observe("a", "hold", "capacity")
	want("a", HeldKind, ClearedKind)
	observe("a", "hold", "candidate-no-op") // held again: a new event
	want("a", HeldKind, ClearedKind, HeldKind)
	observe("a", "hold", "no-policy") // reason changed: a new event, no clear between
	want("a", HeldKind, ClearedKind, HeldKind, HeldKind)

	var p payload
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var raw string
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? ORDER BY seq LIMIT 1`, HeldKind).Scan(&raw); err != nil {
			return err
		}
		return json.Unmarshal([]byte(raw), &p)
	}); err != nil {
		t.Fatal(err)
	}
	if p.ItemID != "a" || p.Reason != "candidate-no-op" || p.Mover == "" {
		t.Fatalf("payload lacks item_id, reason or mover: %+v", p)
	}

	// An item with an active item fault is covered by drain-item-fault: no second alert.
	fault := func(item, kind string) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: "item", ObjectID: &item, At: now, Payload: json.RawMessage(`{"item_id":"` + item + `"}`)})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	fault("b", itemFaultHeld)
	observe("b", "hold", "candidate-no-op")
	want("b")
	fault("b", itemFaultCleared)
	observe("b", "hold", "candidate-no-op")
	want("b", HeldKind)
	fault("c", obstacleHeld)
	observe("c", "hold", "candidate-no-op")
	want("c")
}
