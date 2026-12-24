package splitclosing

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// heldCheckFixture seeds a split parent blocked on its parts, with one blocked_by item
// "dep", and a closing check started at trunk "old-trunk" that held on mover item:dep.
func heldCheckFixture(t *testing.T) (context.Context, Env, *store.Store, string) {
	t.Helper()
	return heldCheckWith(t, []string{"dep"}, "item:dep")
}

// heldCheckWith seeds the same split parent with the given blocked_by items, and a closing
// check held on the given mover. Items "dep", "gate" and "other" exist for the tests to land.
func heldCheckWith(t *testing.T, edges []string, mover string) (context.Context, Env, *store.Store, string) {
	t.Helper()
	ctx := t.Context()
	for _, kind := range []string{StartedKind, HeldKind, FindingKind, RefusedKind} {
		if err := event.Register(kind, "tillr-drain"); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	env := Env{Store: filepath.Join(dir, "store.db"), Root: dir, LaneRoot: dir, Now: time.Now, CountSpend: func(run.Record) {}}
	s, err := store.InitFixture(ctx, env.Store)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.SeedItems(tx,
			item.SeedItem{ItemID: "parent", Title: "Parent", State: "blocked", WaitingOn: &item.WaitingOn{Source: item.SplitWaitSource}},
			item.SeedItem{ItemID: item.SplitPartID("parent", "old"), Title: "Old", State: "landed"},
			item.SeedItem{ItemID: "dep", Title: "Dep", State: "not-started"},
			item.SeedItem{ItemID: "gate", Title: "Gate", State: "not-started"},
			item.SeedItem{ItemID: "other", Title: "Other", State: "not-started"},
		)
	}); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error { _, err := tx.Exec(q, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO item_splits VALUES('parent','{"parts":[{"label":"old","title":"Old","share":"old","required":true}]}')`)
	for _, dep := range edges {
		exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES('parent',?,'blocked_by')`, dep)
	}
	var stmtHash string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		st, err := ReadState(r, "parent")
		stmtHash = st.StatementHash
		return err
	}); err != nil {
		t.Fatal(err)
	}
	started := StartedPayload{ItemID: "parent", RunID: "closing-1", Kind: RunKindCheck, StatementHash: stmtHash, TrunkSHA: "old-trunk", TrunkTree: "tree", LaneID: "lane_closing-1", OutputPath: filepath.Join(dir, "eval.output")}
	if err := appendStarted(ctx, env.Store, "parent", started, env.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return appendHeldTx(tx, HeldPayload{ItemID: "parent", RunID: "closing-1", StatementHash: stmtHash, Reason: "closing check blocked: c1: waiting", Mover: mover})
	}); err != nil {
		t.Fatal(err)
	}
	return ctx, env, s, stmtHash
}

func appendHeldTx(tx *store.Tx, p HeldPayload) error {
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = tx.Append(event.Event{Kind: HeldKind, ObjectType: "item", ObjectID: &p.ItemID, Payload: body, At: time.Now()})
	return err
}

func readHeldState(t *testing.T, ctx context.Context, s *store.Store) State {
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

func landDep(t *testing.T, ctx context.Context, s *store.Store, seq int64) {
	t.Helper()
	landItem(t, ctx, s, "dep", seq)
}

// landItem records an unreverted landing of itemID at event sequence seq.
func landItem(t *testing.T, ctx context.Context, s *store.Store, itemID string, seq int64) {
	t.Helper()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO landings (landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, gated_tree, event_seq)
			VALUES ('l-'||?, ?, 'run-'||?, 'v-'||?, 'landed', 'b', 'h', 'old-trunk', 'new-trunk', 't', ?)`, itemID, itemID, itemID, itemID, seq)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// releasedAt reports blockerReleased for the held state at mainSHA.
func releasedAt(t *testing.T, ctx context.Context, s *store.Store, st State, mainSHA string) bool {
	t.Helper()
	var ok bool
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		ok, err = blockerReleased(r, "parent", st, mainSHA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return ok
}

// TestHeldCheckEdgeOnlyReleasesWithoutMoverItem covers a blocked_by hold whose mover is not an
// item: the blocked_by item landing after the hold, with trunk advanced, releases it.
func TestHeldCheckEdgeOnlyReleasesWithoutMoverItem(t *testing.T) {
	ctx, _, s, _ := heldCheckWith(t, []string{"dep"}, MoverLoop)
	st := readHeldState(t, ctx, s)
	if releasedAt(t, ctx, s, st, "new-trunk") {
		t.Fatal("released before the blocked_by item landed")
	}
	landDep(t, ctx, s, st.HeldSeq+1)
	if !releasedAt(t, ctx, s, st, "new-trunk") {
		t.Fatal("not released after the blocked_by item landed after the hold")
	}
}

// TestHeldCheckMoverOnlyReleasesWhenMoverLands covers a parent with no blocked_by items whose
// hold names an item mover: the mover landing after the hold releases it.
func TestHeldCheckMoverOnlyReleasesWhenMoverLands(t *testing.T) {
	ctx, _, s, _ := heldCheckWith(t, nil, "item:dep")
	st := readHeldState(t, ctx, s)
	if releasedAt(t, ctx, s, st, "new-trunk") {
		t.Fatal("released before the mover landed")
	}
	landDep(t, ctx, s, st.HeldSeq+1)
	if !releasedAt(t, ctx, s, st, "new-trunk") {
		t.Fatal("not released after the mover landed after the hold")
	}
}

// TestHeldCheckEdgeReleaseNotBlockedByUnlandedMover: all blocked_by items landed after the hold
// releases the hold even though a different, non-edge mover has not landed.
func TestHeldCheckEdgeReleaseNotBlockedByUnlandedMover(t *testing.T) {
	ctx, _, s, _ := heldCheckWith(t, []string{"dep"}, "item:gate")
	st := readHeldState(t, ctx, s)
	landDep(t, ctx, s, st.HeldSeq+1)
	if !releasedAt(t, ctx, s, st, "new-trunk") {
		t.Fatal("unlanded non-edge mover kept a hold whose blocked_by items all landed")
	}
}

// TestHeldCheckNotReleasedWhileAnyBlockedByUnlanded: one blocked_by item landing after the hold
// does not release it while another blocked_by item is still unlanded, even with a mover landed.
func TestHeldCheckNotReleasedWhileAnyBlockedByUnlanded(t *testing.T) {
	ctx, _, s, _ := heldCheckWith(t, []string{"dep", "other"}, "item:gate")
	st := readHeldState(t, ctx, s)
	landDep(t, ctx, s, st.HeldSeq+1)
	landItem(t, ctx, s, "gate", st.HeldSeq+2)
	if releasedAt(t, ctx, s, st, "new-trunk") {
		t.Fatal("released while a blocked_by item had not landed")
	}
	landItem(t, ctx, s, "other", st.HeldSeq+3)
	if !releasedAt(t, ctx, s, st, "new-trunk") {
		t.Fatal("not released once every blocked_by item had landed")
	}
}

func TestHeldCheckReleasesOnlyWhenBlockerLandsAfterHoldAndTrunkAdvances(t *testing.T) {
	ctx, _, s, _ := heldCheckFixture(t)
	st := readHeldState(t, ctx, s)
	if st.Held == nil || st.HeldTrunkSHA != "old-trunk" || st.HeldSeq == 0 {
		t.Fatalf("held state = %+v, want held check at old-trunk with a sequence", st)
	}
	check := func(mainSHA string) bool {
		t.Helper()
		var ok bool
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			ok, err = blockerReleased(r, "parent", st, mainSHA)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if check("new-trunk") {
		t.Fatal("released while the blocked_by item has not landed")
	}
	landDep(t, ctx, s, st.HeldSeq+1)
	if check("old-trunk") {
		t.Fatal("released without trunk advancing past the held check SHA")
	}
	if !check("new-trunk") {
		t.Fatal("not released after the blocked_by item landed after the hold and trunk advanced")
	}
}

func TestHeldCheckNotReleasedByLandingBeforeHold(t *testing.T) {
	ctx, _, s, _ := heldCheckFixture(t)
	st := readHeldState(t, ctx, s)
	landDep(t, ctx, s, st.HeldSeq-1)
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		ok, err := blockerReleased(r, "parent", st, "new-trunk")
		if ok {
			t.Error("a landing recorded before the hold released it")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOperatorRetryOfHeldCheckClearsHoldAndKeepsSplitWait(t *testing.T) {
	ctx, env, s, _ := heldCheckFixture(t)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO retries (retry_id, item_id, supersedes_run_id, requested_by, reason, requested_at) VALUES ('r1', 'parent', 'closing-1', 'whale', 'retry', 1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if st := readHeldState(t, ctx, s); st.Held != nil {
		t.Fatalf("retry superseding the held run left hold %+v", st.Held)
	}
	var state, source string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state, json_extract(waiting_on, '$.source') FROM items WHERE item_id='parent'`).Scan(&state, &source)
	}); err != nil {
		t.Fatal(err)
	}
	if state != "blocked" || source != item.SplitWaitSource {
		t.Fatalf("parent = %s waiting on %q, want blocked on split", state, source)
	}
	// Advance now sees no hold and starts the closing check again.
	var started []string
	env.SelectSeats = func(string) (SeatSelection, bool) {
		return SeatSelection{Backends: []string{"b"}, Request: func(itemID, laneID, runID, backend string) run.Request {
			return run.Request{}
		}}, true
	}
	env.StartRun = func(_ context.Context, req run.Request) error { started = append(started, req.Seat); return nil }
	env.TrunkRef = "refs/heads/main"
	env.RevParse = func(_ context.Context, _, ref string) (string, error) {
		if ref == env.TrunkRef {
			return "new-trunk", nil
		}
		return "tree", nil
	}
	env.ContainsCommit = func(context.Context, string, string, string) (bool, error) { return true, nil }
	env.BraceLiteralCount = func(string) int { return 0 }
	env.RequestWordsSuffix = func([]byte) string { return "" }
	env.Root = t.TempDir()
	env.LaneRoot = env.Root
	env.LaneDir = func(id string) string { return filepath.Join(env.Root, id) }
	if _, err := Advance(ctx, env, "new-trunk"); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if len(started) != 1 {
		t.Fatalf("Advance started %v, want one closing check", started)
	}
	if st := readHeldState(t, ctx, s); st.Started == nil || st.Started.Kind != RunKindCheck || st.Started.TrunkSHA != "new-trunk" {
		t.Fatalf("started = %+v, want a fresh closing check at new-trunk", st.Started)
	}
}

// advanceStartsCheck wires env so Advance can start a closing check, and returns the seats
// it started.
func advanceStartsCheck(t *testing.T, env *Env) *[]string {
	t.Helper()
	var started []string
	env.SelectSeats = func(string) (SeatSelection, bool) {
		return SeatSelection{Backends: []string{"b"}, Request: func(itemID, laneID, runID, backend string) run.Request {
			return run.Request{}
		}}, true
	}
	env.StartRun = func(_ context.Context, req run.Request) error { started = append(started, req.Seat); return nil }
	env.TrunkRef = "refs/heads/main"
	env.RevParse = func(_ context.Context, _, ref string) (string, error) {
		if ref == env.TrunkRef {
			return "new-trunk", nil
		}
		return "tree", nil
	}
	env.ContainsCommit = func(context.Context, string, string, string) (bool, error) { return true, nil }
	env.BraceLiteralCount = func(string) int { return 0 }
	env.RequestWordsSuffix = func([]byte) string { return "" }
	env.Root = t.TempDir()
	env.LaneRoot = env.Root
	env.LaneDir = func(id string) string { return filepath.Join(env.Root, id) }
	return &started
}

func TestHeldCheckAutoRerunsThroughAdvanceWhenBlockerLands(t *testing.T) {
	ctx, env, s, _ := heldCheckFixture(t)
	started := advanceStartsCheck(t, &env)
	st := readHeldState(t, ctx, s)
	// The blocker has not landed: Advance keeps the hold and starts nothing.
	if _, err := Advance(ctx, env, "new-trunk"); err != nil {
		t.Fatalf("Advance before the blocker landed: %v", err)
	}
	if len(*started) != 0 {
		t.Fatalf("Advance started %v before the blocker landed", *started)
	}
	// The blocker lands after the hold, but trunk has not moved past the held check SHA.
	landDep(t, ctx, s, st.HeldSeq+1)
	if _, err := Advance(ctx, env, "old-trunk"); err != nil {
		t.Fatalf("Advance at the held trunk: %v", err)
	}
	if len(*started) != 0 {
		t.Fatalf("Advance started %v without trunk advancing", *started)
	}
	// Trunk advances past the held check SHA: Advance releases the hold and re-runs the check.
	if _, err := Advance(ctx, env, "new-trunk"); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if len(*started) != 1 {
		t.Fatalf("Advance started %v, want one closing check re-run", *started)
	}
	if st := readHeldState(t, ctx, s); st.Started == nil || st.Started.TrunkSHA != "new-trunk" {
		t.Fatalf("started = %+v, want a fresh closing check at new-trunk", st.Started)
	}
}
