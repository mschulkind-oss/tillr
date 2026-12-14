package splitclosing

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSettleExtendRefusalPerCurrentRun(t *testing.T) {
	ctx := t.Context()
	for _, kind := range []string{StartedKind, RefusedKind, HeldKind} {
		if err := event.Register(kind, "tillr-drain"); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	env := Env{Store: filepath.Join(dir, "store.db"), Now: time.Now, CountSpend: func(run.Record) {}}
	s, err := store.InitFixture(ctx, env.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	exec := func(q string) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error { _, err := tx.Exec(q); return err }); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.SeedItems(tx,
			item.SeedItem{ItemID: "parent", Title: "Parent", State: "blocked", WaitingOn: &item.WaitingOn{Source: item.SplitWaitSource}},
			item.SeedItem{ItemID: item.SplitPartID("parent", "old"), Title: "Old", State: "landed"},
		)
	}); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO item_splits VALUES('parent','{"parts":[{"label":"old","title":"Old","share":"old","required":true}]}')`)
	read := func() State {
		t.Helper()
		var st State
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			st, err = ReadState(r, "parent")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return st
	}
	start := func(id, output string) State {
		t.Helper()
		p := StartedPayload{ItemID: "parent", RunID: id, Kind: RunKindExtend, StatementHash: read().StatementHash, OutputPath: filepath.Join(dir, id)}
		if err := os.WriteFile(p.OutputPath, []byte(output), 0600); err != nil {
			t.Fatal(err)
		}
		if err := appendStarted(ctx, env.Store, "parent", p, env.Now()); err != nil {
			t.Fatal(err)
		}
		return read()
	}
	settle := func(st State, want bool) {
		t.Helper()
		worked, err := settleExtend(ctx, env, s, "parent", st, *st.Started, RunResult{})
		if err != nil || worked != want {
			t.Errorf("settle %s: worked=%t want %t, err=%v", st.Started.RunID, worked, want, err)
		}
	}
	// A new run can submit existing parts. ExtendSplit accepts the replay,
	// but it cannot settle this run as a successful extension.
	noop := start("noop", `{"parts":[{"label":"old","title":"Old","share":"old","required":true}]}`)
	settle(noop, true)
	if st := read(); st.Started != nil || st.Refused == nil || st.Refused.Reason != "extension added no new split parts" {
		t.Errorf("no growth: started=%+v refused=%+v", st.Started, st.Refused)
	}
	first := start("first", `{"bad_one":1}`)
	env.CheckRun = func(context.Context, string) (RunResult, RunState, error) { return RunResult{}, RunStateRunning, nil }
	if got, err := Advance(ctx, env, ""); err != nil || got != (AdvanceResult{Pending: true}) {
		t.Fatalf("running poll: %+v, %v", got, err)
	}
	// A rejected witness must roll the append back, leaving this run active.
	rejected := first
	rejected.RefusalSeq = math.MaxInt64
	if worked, err := settleExtend(ctx, env, s, "parent", rejected, *first.Started, RunResult{}); err == nil || worked || read().Started == nil {
		t.Fatalf("invalid refusal sequence: worked=%v err=%v", worked, err)
	}
	settle(first, true)
	settle(first, false)
	env.CanStart = func(context.Context) bool { return false }
	if got, err := Advance(ctx, env, ""); err != nil || got != (AdvanceResult{}) {
		t.Fatalf("capacity poll: %+v, %v", got, err)
	}
	env.CanStart = nil
	env.SelectSeats = func(string) (SeatSelection, bool) { return SeatSelection{}, false }
	if got, err := Advance(ctx, env, ""); err != nil || got != (AdvanceResult{}) {
		t.Fatalf("seat poll: %+v, %v", got, err)
	}
	second := start("second", `{"bad_two":2}`)
	settle(second, true)
	if st := read(); st.Started != nil || st.Refused == nil || st.Refused.RunID != "second" || !strings.Contains(st.Refused.Reason, "bad_two") {
		t.Fatalf("second refusal: started=%+v refused=%+v", st.Started, st.Refused)
	}
	stale := start("stale", `{"bad_three":3}`)
	current := start("current", `{"bad_two":2}`)
	settle(stale, false)
	settle(current, true)
	if st := read(); st.Held == nil || st.Held.RunID != "current" || st.Held.Mover != "operator" {
		t.Fatalf("repeat: held=%+v", st.Held)
	}
	// A newer start can win between polling the old run and writing its hold.
	start("superseded", "")
	spent := 0
	var consumed []string
	env.CountSpend = func(run.Record) { spent++ }
	env.ConsumeRun = func(id string) { consumed = append(consumed, id) }
	env.CheckRun = func(_ context.Context, id string) (RunResult, RunState, error) {
		if id == "superseded" {
			start("replacement", "")
		}
		return RunResult{Err: ErrNoTerminalRecord}, RunStateFinished, nil
	}
	if got, err := Advance(ctx, env, ""); err != nil || got.Worked || spent != 0 || len(consumed) != 1 || consumed[0] != "superseded" {
		t.Fatalf("stale hold: %+v, err=%v spent=%d consumed=%v", got, err, spent, consumed)
	}
	if got, err := Advance(ctx, env, ""); err != nil || !got.Worked || spent != 1 || len(consumed) != 2 || consumed[1] != "replacement" {
		t.Fatalf("replacement hold: %+v, err=%v spent=%d consumed=%v", got, err, spent, consumed)
	}
	if st := read(); st.Started != nil || st.Held != nil {
		t.Fatalf("replacement should be ready for recovery: %+v", st)
	}
	// Simulate recovery after the extension committed but before the loop
	// consumed the result. It must not turn into a new no-growth refusal.
	replaced := start("replaced", `{"parts":[{"label":"new","title":"New","share":"new","required":true}]}`)
	exec(`UPDATE item_splits SET statement='{"parts":[{"label":"old","title":"Old","share":"old","required":true},{"label":"new","title":"New","share":"new","required":true}]}'`)
	settle(replaced, false)
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		events, err := r.EventsForObjects(0, []string{"parent"}, RefusedKind)
		if err == nil && (len(events) != 3 || events[1].Seq <= events[0].Seq || events[2].Seq <= events[1].Seq) {
			t.Errorf("refusal events: %+v", events)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
