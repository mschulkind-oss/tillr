package splitclosing

import (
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
		_ = event.Register(kind, "tillr-drain")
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
		return item.SeedItems(tx, item.SeedItem{ItemID: "parent", Title: "Parent", State: "blocked", WaitingOn: &item.WaitingOn{Source: item.SplitWaitSource}})
	}); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO item_splits VALUES('parent','{"parts":[{"label":"old","title":"Old","share":"old","required":true}]}')`)
	read := func() State {
		t.Helper()
		var st State
		if err := s.ReadTx(ctx, func(r *store.Reader) error { var err error; st, err = ReadState(r, "parent"); return err }); err != nil {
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
	first := start("first", `{"bad_one":1}`)
	settle(first, true)
	settle(first, false)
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
	replaced := start("replaced", `{"bad_four":4}`)
	exec(`UPDATE item_splits SET statement='{"parts":[]}'`)
	settle(replaced, false)
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		events, err := r.EventsForObjects(0, []string{"parent"}, RefusedKind)
		if err == nil && (len(events) != 2 || events[1].Seq <= events[0].Seq) {
			t.Errorf("refusal events: %+v", events)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
