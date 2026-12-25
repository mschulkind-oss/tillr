package waveshaper

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// recordAttempt appends one attempt in its own transaction and returns its sequence number.
func recordAttempt(t *testing.T, st *store.Store, a Attempt) int64 {
	t.Helper()
	var seq int64
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		seq, err = Record(tx, a)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return seq
}

func latest(t *testing.T, st *store.Store) (LatestState, error) {
	t.Helper()
	var out LatestState
	var err error
	if rerr := st.ReadTx(context.Background(), func(r *store.Reader) error {
		out, err = Latest(r)
		return nil
	}); rerr != nil {
		t.Fatal(rerr)
	}
	return out, err
}

func TestWaveShaperLiveHints(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	ttl := 2 * time.Hour
	ready := map[string]ItemFact{
		"item-a": {Ready: true, Fingerprint: "fp-a"},
		"item-b": {Ready: true, Fingerprint: "fp-b"},
		"item-c": {Ready: true, Fingerprint: "fp-c"},
	}
	attempt := func(outcome string, at time.Time, hints ...Hint) Attempt {
		return Attempt{
			SnapshotID:   "ws-" + at.Format("150405"),
			Outcome:      outcome,
			StartedAt:    at,
			EndedAt:      at.Add(time.Minute),
			SnapshotAt:   at,
			ExpiresAt:    at.Add(ttl),
			Hints:        hints,
			Dropped:      map[string]int{},
			Fingerprints: map[string]string{"item-a": "fp-a", "item-b": "fp-b", "item-c": "fp-c"},
		}
	}
	live := func(t *testing.T, st *store.Store, now time.Time, facts map[string]ItemFact) []Hint {
		t.Helper()
		l, err := latest(t, st)
		if err != nil {
			t.Fatal(err)
		}
		if l.Accepted == nil {
			return nil
		}
		return LiveHints(*l.Accepted, now, facts)
	}
	st := openTestStore(t)
	first := attempt(OutcomeAccepted, t0, Hint{ItemID: "item-a", Kind: KindRiskTier, Tier: "fast", Reason: "one"})
	firstSeq := recordAttempt(t, st, first)

	if got := live(t, st, t0.Add(time.Minute), ready); len(got) != 1 || got[0].ItemID != "item-a" {
		t.Fatalf("after one success the live hints are %+v, want item-a", got)
	}

	// A failed event leaves the last accepted hints in force.
	recordAttempt(t, st, attempt(OutcomeFailed, t0.Add(time.Hour)))
	if got := live(t, st, t0.Add(time.Hour+time.Minute), ready); len(got) != 1 || got[0].ItemID != "item-a" {
		t.Fatalf("after a failure the live hints are %+v, want the earlier item-a hint", got)
	}
	l, err := latest(t, st)
	if err != nil || l.Newest.Failures != 1 || l.Newest.LastSuccessSeq != firstSeq {
		t.Fatalf("the failed event carries failures=%d last_success_seq=%d (err %v), want 1 and %d", l.Newest.Failures, l.Newest.LastSuccessSeq, err, firstSeq)
	}

	// A new success replaces the whole set, with no merging.
	second := attempt(OutcomeAccepted, t0.Add(2*time.Hour), Hint{ItemID: "item-b", Kind: KindRiskTier, Tier: "design", Reason: "two"})
	recordAttempt(t, st, second)
	if got := live(t, st, t0.Add(2*time.Hour+time.Minute), ready); len(got) != 1 || got[0].ItemID != "item-b" {
		t.Fatalf("after a new success the live hints are %+v, want only item-b", got)
	}

	// An expired hint is ignored, counted from the snapshot and not from the session's end.
	if got := live(t, st, second.ExpiresAt, ready); len(got) != 0 {
		t.Fatalf("at expiry the live hints are %+v, want none", got)
	}

	// An edited item's hint is ignored, and so is one whose item left the ready state.
	edited := map[string]ItemFact{"item-b": {Ready: true, Fingerprint: "fp-b2"}}
	if got := live(t, st, t0.Add(2*time.Hour+time.Minute), edited); len(got) != 0 {
		t.Fatalf("an edited item keeps hints %+v, want none", got)
	}
	started := map[string]ItemFact{"item-b": {Ready: false, Fingerprint: "fp-b"}}
	if got := live(t, st, t0.Add(2*time.Hour+time.Minute), started); len(got) != 0 {
		t.Fatalf("a started item keeps hints %+v, want none", got)
	}

	// A sequence hint is dropped when the item it names has finished or changed.
	seqAttempt := attempt(OutcomeAccepted, t0.Add(3*time.Hour), Hint{ItemID: "item-c", Kind: KindSequenceOrBundle, Relation: RelationAfter, Items: []string{"item-b"}, Reason: "after"})
	recordAttempt(t, st, seqAttempt)
	if got := live(t, st, t0.Add(3*time.Hour+time.Minute), ready); len(got) != 1 {
		t.Fatalf("the sequence hint is %+v, want it live while item-b is unchanged", got)
	}
	done := map[string]ItemFact{"item-c": ready["item-c"], "item-b": {Finished: true, Fingerprint: "fp-b"}}
	if got := live(t, st, t0.Add(3*time.Hour+time.Minute), done); len(got) != 0 {
		t.Fatalf("a sequence hint kept after its predecessor finished: %+v", got)
	}

	// A newest event whose payload is valid JSON but not an attempt leaves Latest unable to answer,
	// so the planner plans with no hints. The store is append-only, so the bad event is appended.
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: EventKind, Payload: json.RawMessage(`"not an attempt"`), At: t0.Add(4 * time.Hour)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := latest(t, st); err == nil {
		t.Fatal("a corrupt event decoded without error")
	}
}

func TestWaveShaperReadItemText(t *testing.T) {
	st := openTestStore(t)
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		got, err := ReadItemText(r, []string{"item-missing"})
		if err != nil || len(got) != 0 {
			t.Fatalf("ReadItemText = (%v, %v), want no items and no error", got, err)
		}
		got, err = ReadItemText(r, nil)
		if err != nil || len(got) != 0 {
			t.Fatalf("ReadItemText with no IDs = (%v, %v)", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
