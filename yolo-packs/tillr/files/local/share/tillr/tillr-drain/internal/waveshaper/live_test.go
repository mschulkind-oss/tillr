package waveshaper

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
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

func TestLatestReadsWithoutEventsByKindIndex(t *testing.T) {
	st := openTestStore(t)
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`DROP INDEX events_by_kind`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	recordAttempt(t, st, Attempt{Outcome: OutcomeAccepted, EndedAt: now})
	recordAttempt(t, st, Attempt{Outcome: OutcomeFailed, EndedAt: now.Add(time.Second)})
	got, err := latest(t, st)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Found || got.Newest.Outcome != OutcomeFailed || got.Accepted == nil || got.Accepted.Outcome != OutcomeAccepted {
		t.Fatalf("did not load both attempts: %+v", got)
	}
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

	// A non-accepted attempt never yields live hints, even when it carries a valid one.
	failedWithHint := attempt(OutcomeFailed, t0.Add(3*time.Hour+2*time.Minute), Hint{ItemID: "item-a", Kind: KindRiskTier, Tier: "fast", Reason: "failed"})
	if got := LiveHints(failedWithHint, t0.Add(3*time.Hour+3*time.Minute), ready); len(got) != 0 {
		t.Fatalf("a failed attempt yields live hints %+v, want none", got)
	}

	// Corrupt hints inside an accepted attempt are dropped, and their valid sibling is kept.
	corrupt := []Hint{
		{ItemID: "item-a", Kind: "bogus", Reason: "unknown kind"},
		{ItemID: "item-a", Kind: KindRiskTier, Tier: "fast", Reason: ""},
		{ItemID: "item-a", Kind: KindRiskTier, Tier: "fast", Reason: strings.Repeat("r", maxReasonRunes+1)},
		{ItemID: "item-a", Kind: KindRiskTier, Tier: "urgent", Reason: "bad tier"},
		{ItemID: "item-a", Kind: KindRiskTier, Tier: "fast", Paths: []string{"a.go"}, Reason: "cross-kind field"},
		{ItemID: "item-a", Kind: KindPathHints, Paths: []string{"../escape.go"}, Reason: "bad path"},
		{ItemID: "item-a", Kind: KindPathHints, Reason: "no paths"},
		{ItemID: "item-a", Kind: KindAlreadySatisfied, Commits: []string{" "}, Reason: "blank sha"},
		{ItemID: "item-a", Kind: KindAlreadySatisfied, Commits: []string{"a", "b", "c", "d"}, Reason: "too many commits"},
		{ItemID: "item-a", Kind: KindSequenceOrBundle, Relation: RelationAfter, Items: []string{"item-a"}, Reason: "self reference"},
		{ItemID: "item-a", Kind: KindSequenceOrBundle, Relation: "before", Items: []string{"item-b"}, Reason: "bad relation"},
		{ItemID: "item-a", Kind: KindSequenceOrBundle, Relation: RelationAfter, Items: []string{"item-b", "item-c"}, Reason: "after two items"},
	}
	mixed := attempt(OutcomeAccepted, t0.Add(4*time.Hour), append(corrupt, Hint{ItemID: "item-c", Kind: KindRiskTier, Tier: "fast", Reason: "valid"})...)
	recordAttempt(t, st, mixed)
	if got := live(t, st, t0.Add(4*time.Hour+time.Minute), ready); len(got) != 1 || got[0].ItemID != "item-c" || got[0].Reason != "valid" {
		t.Fatalf("an accepted attempt with corrupt hints yields %+v, want only the valid item-c hint", got)
	}

	// An accepted attempt whose hints are all corrupt yields none.
	allCorrupt := attempt(OutcomeAccepted, t0.Add(5*time.Hour), corrupt...)
	recordAttempt(t, st, allCorrupt)
	if got := live(t, st, t0.Add(5*time.Hour+time.Minute), ready); len(got) != 0 {
		t.Fatalf("an accepted attempt with only corrupt hints yields %+v, want none", got)
	}

	// A corrupt stored event is not an attempt: Latest fails, so readers see no hints. Each case is
	// appended to its own store, because a corrupt newest event hides every event before it.
	corruptEvents := map[string]string{
		"a JSON string":      `"not an attempt"`,
		"an unknown outcome": `{"outcome":"bogus","snapshot_id":"ws-x"}`,
		"a missing outcome":  `{"snapshot_id":"ws-x"}`,
		"a JSON null":        `null`,
	}
	for name, payload := range corruptEvents {
		cs := openTestStore(t)
		recordAttempt(t, cs, first)
		appendRaw(t, cs, payload, t0.Add(6*time.Hour))
		l, err := latest(t, cs)
		if err == nil || l.Found || l.Accepted != nil {
			t.Fatalf("%s: Latest = (%+v, %v), want an error with Found false and no accepted attempt", name, l, err)
		}
		if got := failOpenLive(t, cs, t0.Add(time.Hour), ready); len(got) != 0 {
			t.Fatalf("%s: live hints %+v, want none", name, got)
		}
		if got := LiveHints(l.Newest, t0.Add(time.Hour), ready); len(got) != 0 {
			t.Fatalf("%s: the empty LatestState yields live hints %+v", name, got)
		}
	}

	// A failed event whose last_success_seq names a corrupt event also fails open.
	cs := openTestStore(t)
	corruptSeq := appendRaw(t, cs, `{"snapshot_id":"ws-x","outcome":"bogus"}`, t0)
	appendRaw(t, cs, fmt.Sprintf(`{"snapshot_id":"ws-y","outcome":"failed","failures":1,"last_success_seq":%d}`, corruptSeq), t0.Add(time.Minute))
	if l, err := latest(t, cs); err == nil || l.Found || l.Accepted != nil {
		t.Fatalf("a failed event pointing at a corrupt accepted event: Latest = (%+v, %v), want an error", l, err)
	}
	if got := failOpenLive(t, cs, t0.Add(time.Hour), ready); len(got) != 0 {
		t.Fatalf("a failed event pointing at a corrupt accepted event: live hints %+v, want none", got)
	}
}

// appendRaw appends an event with a payload written by hand, bypassing Record, and returns its
// sequence number.
func appendRaw(t *testing.T, st *store.Store, payload string, at time.Time) int64 {
	t.Helper()
	var seq int64
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		seq, err = tx.Append(event.Event{Kind: EventKind, Payload: json.RawMessage(payload), At: at})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return seq
}

// failOpenLive reads live hints the way a planner does: a Latest error means no hints.
func failOpenLive(t *testing.T, st *store.Store, now time.Time, facts map[string]ItemFact) []Hint {
	t.Helper()
	l, err := latest(t, st)
	if err != nil || l.Accepted == nil {
		return nil
	}
	return LiveHints(*l.Accepted, now, facts)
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
