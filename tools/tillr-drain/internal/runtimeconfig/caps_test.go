package runtimeconfig

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// newCapsStore makes an empty store and returns its path.
func newCapsStore(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	_ = event.Register(ChangedKind, "tillr-drain")
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	return storePath
}

// capEvents returns the payloads of every drain.config-changed event, oldest first.
func capEvents(t *testing.T, storePath string) []map[string]any {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var out []map[string]any
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind=? ORDER BY seq`, ChangedKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func resolveCaps(t *testing.T, storePath string, base CapBaselines) ResolvedCaps {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var got ResolvedCaps
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var rErr error
		got, rErr = ResolveCapsFromReader(r, base)
		return rErr
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func mergeAt(t *testing.T, storePath string, at time.Time, ops ...CapOp) []string {
	t.Helper()
	changed, err := MergeCaps(context.Background(), storePath, ops, "whale", at, false)
	if err != nil {
		t.Fatalf("MergeCaps(%v): %v", ops, err)
	}
	return changed
}

func storedMap(t *testing.T, storePath, key string) (map[string]any, bool) {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var raw string
	var found bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		e := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, key).Scan(&raw)
		found = e == nil
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		return nil, false
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m, true
}

func TestMergeCapsSetReplaceNoneReset(t *testing.T) {
	storePath := newCapsStore(t)
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)

	if got := mergeAt(t, storePath, at, CapOp{Map: BackendCaps, Name: "agy-build", Kind: CapSetNumber, Cap: 2}); !reflect.DeepEqual(got, []string{BackendCaps}) {
		t.Fatalf("set changed = %v, want [backend_caps]", got)
	}
	if m, _ := storedMap(t, storePath, BackendCaps); !reflect.DeepEqual(m, map[string]any{"agy-build": 2.0}) {
		t.Fatalf("after set = %v", m)
	}

	mergeAt(t, storePath, at.Add(time.Second), CapOp{Map: BackendCaps, Name: "agy-build", Kind: CapSetNumber, Cap: 0})
	if m, _ := storedMap(t, storePath, BackendCaps); !reflect.DeepEqual(m, map[string]any{"agy-build": 0.0}) {
		t.Fatalf("after replace with zero = %v, want agy-build=0 stored", m)
	}

	mergeAt(t, storePath, at.Add(2*time.Second), CapOp{Map: BackendCaps, Name: "agy-build", Kind: CapNone})
	if m, _ := storedMap(t, storePath, BackendCaps); !reflect.DeepEqual(m, map[string]any{"agy-build": nil}) {
		t.Fatalf("after none = %v, want agy-build=null", m)
	}

	if got := mergeAt(t, storePath, at.Add(3*time.Second), CapOp{Map: BackendCaps, Name: "agy-build", Kind: CapReset}); !reflect.DeepEqual(got, []string{BackendCaps}) {
		t.Fatalf("reset changed = %v", got)
	}
	if _, found := storedMap(t, storePath, BackendCaps); found {
		t.Fatal("reset of the only key left a backend_caps row; an empty map must lose its row")
	}
	if n := len(capEvents(t, storePath)); n != 4 {
		t.Fatalf("events = %d, want one per changed map (4)", n)
	}
}

func TestMergeCapsTwoCommandsKeepEachKey(t *testing.T) {
	storePath := newCapsStore(t)
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)

	mergeAt(t, storePath, at, CapOp{Map: SeatCaps, Name: "design", Kind: CapSetNumber, Cap: 3})
	mergeAt(t, storePath, at.Add(time.Second), CapOp{Map: SeatCaps, Name: "build", Kind: CapSetNumber, Cap: 14})
	if m, _ := storedMap(t, storePath, SeatCaps); !reflect.DeepEqual(m, map[string]any{"design": 3.0, "build": 14.0}) {
		t.Fatalf("seat_caps = %v, want both keys", m)
	}

	// A command that changes nothing writes no row and no event.
	before := len(capEvents(t, storePath))
	if got := mergeAt(t, storePath, at.Add(2*time.Second), CapOp{Map: SeatCaps, Name: "design", Kind: CapSetNumber, Cap: 3}); len(got) != 0 {
		t.Fatalf("unchanged merge reported %v", got)
	}
	if after := len(capEvents(t, storePath)); after != before {
		t.Fatalf("unchanged merge wrote %d events", after-before)
	}

	// Resetting one key of a two-key map keeps the other.
	mergeAt(t, storePath, at.Add(3*time.Second), CapOp{Map: SeatCaps, Name: "design", Kind: CapReset})
	if m, _ := storedMap(t, storePath, SeatCaps); !reflect.DeepEqual(m, map[string]any{"build": 14.0}) {
		t.Fatalf("seat_caps after resetting design = %v, want build only", m)
	}
}

func TestMergeCapsEventCarriesPreviousAndNewMap(t *testing.T) {
	storePath := newCapsStore(t)
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	mergeAt(t, storePath, at, CapOp{Map: WorkCaps, Name: "fixer", Kind: CapSetNumber, Cap: 1})
	mergeAt(t, storePath, at.Add(time.Second), CapOp{Map: WorkCaps, Name: "mechanic", Kind: CapSetNumber, Cap: 2})
	events := capEvents(t, storePath)
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	last := events[1]
	if last["key"] != WorkCaps {
		t.Fatalf("event key = %v, want work_caps", last["key"])
	}
	if !reflect.DeepEqual(last["previous"], map[string]any{"fixer": 1.0}) {
		t.Fatalf("previous = %v, want the map before the second command", last["previous"])
	}
	if !reflect.DeepEqual(last["value"], map[string]any{"fixer": 1.0, "mechanic": 2.0}) {
		t.Fatalf("value = %v, want the map after the second command", last["value"])
	}
}

func TestMergeCapsRefusesNegativeValue(t *testing.T) {
	storePath := newCapsStore(t)
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	if _, err := MergeCaps(context.Background(), storePath, []CapOp{{Map: SeatCaps, Name: "build", Kind: CapSetNumber, Cap: -1}}, "whale", at, false); err == nil {
		t.Fatal("negative cap accepted")
	}
	if _, found := storedMap(t, storePath, SeatCaps); found {
		t.Fatal("refused merge wrote a row")
	}
}

func TestResolveCapsBaselineOverlay(t *testing.T) {
	storePath := newCapsStore(t)
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	base := CapBaselines{
		Backend: map[string]int{"agy-build": 2, "agy-design": 1},
		Seat:    map[string]int{"build": 4},
		Work:    map[string]int{"fixer": 1},
	}

	// No table at all: baseline only, every entry from the policy file.
	got := resolveCaps(t, storePath, base)
	if !reflect.DeepEqual(got.Backend.Caps, map[string]int{"agy-build": 2, "agy-design": 1}) {
		t.Fatalf("baseline backend caps = %v", got.Backend.Caps)
	}
	if e := got.Seat.Entries; len(e) != 1 || e[0].Key != "build" || e[0].Cap == nil || *e[0].Cap != 4 || e[0].Source != CapSourcePolicy {
		t.Fatalf("baseline seat entries = %+v", e)
	}

	// Override: zero on one baseline key, none on another, a new work key set to zero.
	mergeAt(t, storePath, at, CapOp{Map: BackendCaps, Name: "agy-build", Kind: CapSetNumber, Cap: 0})
	mergeAt(t, storePath, at.Add(time.Second), CapOp{Map: BackendCaps, Name: "agy-design", Kind: CapNone})
	mergeAt(t, storePath, at.Add(2*time.Second), CapOp{Map: WorkCaps, Name: "mechanic", Kind: CapSetNumber, Cap: 0})
	got = resolveCaps(t, storePath, base)
	if !reflect.DeepEqual(got.Backend.Caps, map[string]int{"agy-build": 0}) {
		t.Fatalf("overlaid backend caps = %v, want agy-build=0 only (none is absent, zero is present)", got.Backend.Caps)
	}
	wantBackend := []CapEntry{
		{Key: "agy-build", Cap: intPtr(0), Source: CapSourceOperator},
		{Key: "agy-design", Cap: nil, Source: CapSourceOperator},
	}
	if !reflect.DeepEqual(got.Backend.Entries, wantBackend) {
		t.Fatalf("backend entries = %+v, want %+v", got.Backend.Entries, wantBackend)
	}
	if !reflect.DeepEqual(got.Work.Caps, map[string]int{"fixer": 1, "mechanic": 0}) {
		t.Fatalf("work caps = %v", got.Work.Caps)
	}
	if e := got.Work.Entries; len(e) != 2 || e[0].Key != "fixer" || e[0].Source != CapSourcePolicy || e[1].Key != "mechanic" || e[1].Source != CapSourceOperator {
		t.Fatalf("work entries = %+v", e)
	}

	// Reset restores the baseline for its key.
	mergeAt(t, storePath, at.Add(3*time.Second), CapOp{Map: BackendCaps, Name: "agy-build", Kind: CapReset})
	mergeAt(t, storePath, at.Add(4*time.Second), CapOp{Map: BackendCaps, Name: "agy-design", Kind: CapReset})
	got = resolveCaps(t, storePath, base)
	if !reflect.DeepEqual(got.Backend.Caps, map[string]int{"agy-build": 2, "agy-design": 1}) {
		t.Fatalf("after reset backend caps = %v, want the baseline", got.Backend.Caps)
	}
	if got.Backend.Entries[0].Source != CapSourcePolicy {
		t.Fatalf("after reset source = %q, want policy", got.Backend.Entries[0].Source)
	}
}

func TestResetRemovesUndeclaredOverride(t *testing.T) {
	storePath := newCapsStore(t)
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	mergeAt(t, storePath, at, CapOp{Map: SeatCaps, Name: "retired-seat", Kind: CapSetNumber, Cap: 1})
	// The resolver still reports the stored key, so a stale override can be seen and reset.
	if got := resolveCaps(t, storePath, CapBaselines{}); !reflect.DeepEqual(got.Seat.Caps, map[string]int{"retired-seat": 1}) {
		t.Fatalf("stored undeclared override = %v", got.Seat.Caps)
	}
	mergeAt(t, storePath, at.Add(time.Second), CapOp{Map: SeatCaps, Name: "retired-seat", Kind: CapReset})
	if _, found := storedMap(t, storePath, SeatCaps); found {
		t.Fatal("reset of an undeclared key left the row")
	}
}

func intPtr(n int) *int { return &n }
