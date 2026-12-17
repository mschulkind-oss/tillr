package item_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestNormalizeConditionKeyCanonicalizesAndRefuses(t *testing.T) {
	for _, raw := range []string{"models present", "Models Present", "  models   present "} {
		key, label, err := item.NormalizeConditionKey(raw)
		if err != nil || key != "models present" {
			t.Fatalf("%q -> %q, %v", raw, key, err)
		}
		if strings.Contains(label, "  ") || strings.TrimSpace(label) != label {
			t.Fatalf("label %q is not collapsed", label)
		}
	}
	if _, label, _ := item.NormalizeConditionKey("Models  Present"); label != "Models Present" {
		t.Fatalf("label = %q, want the first spelling with collapsed spaces", label)
	}
	for _, bad := range []string{"", "   ", "a#b", "a*b", "a\nb", "a\tb", "item:x", "Item:x", "-start", "_x", "naïve", strings.Repeat("a", 65)} {
		if _, _, err := item.NormalizeConditionKey(bad); err == nil || item.ExitCode(err) != 2 {
			t.Fatalf("%q was accepted or not a usage error: %v", bad, err)
		}
	}
	if _, _, err := item.NormalizeConditionKey(strings.Repeat("a", 64)); err != nil {
		t.Fatalf("64 runes refused: %v", err)
	}
	if _, _, err := item.NormalizeConditionKey("gpu 1.2/x:y_z-w"); err != nil {
		t.Fatal(err)
	}
}

func conditionItems(t *testing.T, ids ...string) *store.Store {
	t.Helper()
	root := requestRoot(t)
	s := syncStore(t)
	for _, id := range ids {
		if _, err := fileRequest(t, s, root, item.RequestFiling{Words: []byte(id), Title: id, By: "owner"}); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func execSQL(t *testing.T, s *store.Store, query string, args ...any) {
	t.Helper()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(query, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func waitOn(t *testing.T, s *store.Store, id, cond, source string) {
	t.Helper()
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.WaitCondition(context.Background(), tx, item.WaitConditionRequest{ItemID: id, Condition: cond, Reason: "needs it", Source: source, By: "owner", At: syncAt})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSingleAnswerReleasesEveryWaiterWithoutDepsOrRetries(t *testing.T) {
	a, b := requestID("a"), requestID("b")
	s := conditionItems(t, "a", "b")
	waitOn(t, s, a, "models present", "request")
	waitOn(t, s, b, " Models  Present ", "hand")
	if n := count(t, s, `SELECT count(*) FROM item_condition_waits WHERE condition_key='models present'`); n != 2 {
		t.Fatalf("waits = %d", n)
	}
	if got := column(t, s, `SELECT label FROM outside_conditions WHERE condition_key='models present'`); got != "models present" {
		t.Fatalf("label = %q, want the first spelling", got)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, a); got != "in-queue" {
		t.Fatalf("a is %q, a wait must leave it ready", got)
	}
	// A held run on b is acquitted by the answer.
	execSQL(t, s, `UPDATE item_condition_waits SET held_run_id='run-b' WHERE item_id=?`, b)
	depsBefore := count(t, s, `SELECT count(*) FROM item_edges`)
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		env, err := item.AnswerCondition(context.Background(), tx, item.AnswerConditionRequest{Condition: "models present", By: "owner", Why: "placed the files", At: syncAt.Add(time.Minute)})
		if err == nil && !strings.Contains(string(env.Payload), a) {
			t.Fatalf("answer record names no released item: %s", env.Payload)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT count(*) FROM item_condition_waits`); n != 0 {
		t.Fatalf("waits left = %d", n)
	}
	if n := count(t, s, `SELECT count(*) FROM item_edges`); n != depsBefore {
		t.Fatalf("item_edges changed from %d to %d", depsBefore, n)
	}
	if n := count(t, s, `SELECT count(*) FROM events WHERE kind='condition.cleared'`); n != 1 {
		t.Fatalf("condition.cleared events = %d", n)
	}
	if n := count(t, s, `SELECT count(*) FROM events WHERE kind='item.condition-wait.dropped'`); n != 2 {
		t.Fatalf("dropped events = %d", n)
	}
	if n := count(t, s, `SELECT count(*) FROM events WHERE kind='item.wait-released'`); n != 1 {
		t.Fatalf("wait-released events = %d, want only the item holding a run", n)
	}
	if got := column(t, s, `SELECT json_extract(payload,'$.blocker')||'/'||json_extract(payload,'$.run_id') FROM events WHERE kind='item.wait-released'`); got != "condition:models present/run-b" {
		t.Fatalf("wait-released = %q", got)
	}
	if got := column(t, s, `SELECT cleared_epoch FROM outside_conditions WHERE condition_key='models present'`); got != "1" {
		t.Fatalf("cleared_epoch = %q", got)
	}
	// Recurrence re-arms: a new wait holds again and a second answer advances the epoch.
	waitOn(t, s, a, "models present", "hand")
	if n := count(t, s, `SELECT count(*) FROM item_condition_waits`); n != 1 {
		t.Fatalf("re-armed waits = %d", n)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.AnswerCondition(context.Background(), tx, item.AnswerConditionRequest{Condition: "models present", By: "owner", Why: "again", At: syncAt.Add(time.Hour)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := column(t, s, `SELECT cleared_epoch FROM outside_conditions WHERE condition_key='models present'`); got != "2" {
		t.Fatalf("second cleared_epoch = %q", got)
	}
}

func TestAnswerConditionRefusesIdleKeysAndListsActiveOnes(t *testing.T) {
	a := requestID("a")
	s := conditionItems(t, "a")
	waitOn(t, s, a, "models present", "hand")
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.AnswerCondition(context.Background(), tx, item.AnswerConditionRequest{Condition: "model present", By: "owner", Why: "typo"})
		return err
	})
	if err == nil || item.ExitCode(err) != 2 || !strings.Contains(err.Error(), `"models present"`) {
		t.Fatalf("typo answer = %v", err)
	}
	if n := count(t, s, `SELECT count(*) FROM item_condition_waits`); n != 1 {
		t.Fatalf("a refused answer cleared waits: %d", n)
	}
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.AnswerCondition(context.Background(), tx, item.AnswerConditionRequest{Condition: "models present", By: "", Why: "x"})
		return err
	})
	if err == nil || item.ExitCode(err) != 2 {
		t.Fatalf("answer without --by = %v", err)
	}
}

func TestOneItemOnTwoConditionsReleasesOnlyOnTheLastAnswer(t *testing.T) {
	a := requestID("a")
	s := conditionItems(t, "a")
	waitOn(t, s, a, "models present", "hand")
	waitOn(t, s, a, "gpu driver loaded", "hand")
	execSQL(t, s, `UPDATE item_condition_waits SET held_run_id='run-a' WHERE item_id=? AND condition_key='models present'`, a)
	answer := func(c string) {
		t.Helper()
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := item.AnswerCondition(context.Background(), tx, item.AnswerConditionRequest{Condition: c, By: "owner", Why: "done"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	answer("models present")
	if n := count(t, s, `SELECT count(*) FROM events WHERE kind='item.wait-released'`); n != 0 {
		t.Fatalf("released while a second condition still holds: %d", n)
	}
	answer("gpu driver loaded")
	if got := column(t, s, `SELECT json_extract(payload,'$.run_id') FROM events WHERE kind='item.wait-released'`); got != "run-a" {
		t.Fatalf("held run carried to the last answer = %q", got)
	}
}

func TestWaitConditionRefusesTerminalItemsAndCloseCleansUp(t *testing.T) {
	a, b := requestID("a"), requestID("b")
	s := conditionItems(t, "a", "b")
	waitOn(t, s, a, "models present", "hand")
	ctx := context.Background()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, a, "not wanted", "owner", syncAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT count(*) FROM item_condition_waits`); n != 0 {
		t.Fatalf("a closed item keeps %d waits", n)
	}
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{ItemID: a, Condition: "models present", Source: "hand"})
		return err
	})
	if err == nil || item.ExitCode(err) != 2 {
		t.Fatalf("waiting a closed item = %v", err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{ItemID: "item-nope", Condition: "x", Source: "hand"})
		return err
	})
	if err == nil {
		t.Fatal("a missing item was accepted")
	}
	waitOn(t, s, b, "models present", "hand")
	// Drop one wait by hand; dropping a wait that is not there is refused.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.DropConditionWait(ctx, tx, item.DropConditionWaitRequest{ItemID: b, Condition: "Models Present", By: "owner", Reason: "scope changed"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.DropConditionWait(ctx, tx, item.DropConditionWaitRequest{ItemID: b, Condition: "models present", By: "owner", Reason: "again"})
		return err
	})
	if err == nil || item.ExitCode(err) != 2 {
		t.Fatalf("dropping an absent wait = %v", err)
	}
}

func TestRepointingABlockedItemReturnsItToQueueWithItsHeldRun(t *testing.T) {
	a := requestID("a")
	s := conditionItems(t, "a")
	ctx := context.Background()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, a, "blocked", syncAt, item.WaitingOn{Waiter: "owner", Reason: "needs files"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, a); got != "blocked" {
		t.Fatalf("state = %q", got)
	}
	waitOn(t, s, a, "models present", "hand")
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, a); got != "in-queue" {
		t.Fatalf("a re-pointed item is %q, want in-queue", got)
	}
	if got := column(t, s, `SELECT waiting_on FROM items WHERE item_id=?`, a); got != "" {
		t.Fatalf("waiting_on = %q", got)
	}
}

func TestRequestFilingWaitsOnConditionsFromTheFirstMoment(t *testing.T) {
	root := requestRoot(t)
	s := syncStore(t)
	f := item.RequestFiling{Words: []byte("needs models"), Title: "needs models", By: "owner", WaitConditions: []string{"Models Present", "models  present", "gpu ready"}, ConditionReason: "weights on disk"}
	if _, err := fileRequest(t, s, root, f); err != nil {
		t.Fatal(err)
	}
	id := requestID("needs models")
	if n := count(t, s, `SELECT count(*) FROM item_condition_waits WHERE item_id=? AND source='request' AND held_run_id=''`, id); n != 2 {
		t.Fatalf("request waits = %d", n)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, id); got != "in-queue" {
		t.Fatalf("state = %q", got)
	}
	bad := f
	bad.Words, bad.WaitConditions = []byte("bad"), []string{"item:x"}
	if _, err := fileRequest(t, s, root, bad); err == nil {
		t.Fatal("a reserved condition name was accepted at filing")
	}
	// Refiling the same words with a different condition set is a different request.
	diff := f
	diff.WaitConditions = []string{"gpu ready"}
	if _, err := fileRequest(t, s, root, diff); err == nil {
		t.Fatal("same words with different conditions were accepted")
	}
}

func TestCompanionPlanConditionsSyncOnlyPlanRows(t *testing.T) {
	s := syncStore(t)
	idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
	withCond := strings.Replace(companionTasks, "- **After:** none\n", "- **After:** none\n- **Conditions:** `Models Present`, gpu ready — needs the driver\n", 1)
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", companionRoadmap),
		doc("docs/design/foo.md", companionDesign),
		doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", withCond)),
	}
	syncWithIndex(t, s, idx, syncAt, docs...)
	if n := count(t, s, `SELECT count(*) FROM item_condition_waits WHERE item_id='item-foo-t1' AND source='plan'`); n != 2 {
		t.Fatalf("plan condition waits = %d", n)
	}
	if got := column(t, s, `SELECT reason FROM item_condition_waits WHERE item_id='item-foo-t1' AND condition_key='gpu ready'`); got != "needs the driver" {
		t.Fatalf("reason = %q", got)
	}
	// A hand wait on the same item is not the plan's to remove.
	waitOn(t, s, "item-foo-t1", "disk mounted", "hand")
	syncWithIndex(t, s, idx, syncAt.Add(time.Minute), docs...)
	if n := count(t, s, `SELECT count(*) FROM events WHERE kind='item.condition-wait.added'`); n != 3 {
		t.Fatalf("an unchanged plan re-wrote waits: %d added events", n)
	}
	docs[2] = doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", strings.Replace(withCond, "Models Present`, gpu ready — needs the driver", "Models Present`", 1)))
	syncWithIndex(t, s, idx, syncAt.Add(2*time.Minute), docs...)
	if got := column(t, s, `SELECT group_concat(condition_key||':'||source) FROM (SELECT * FROM item_condition_waits WHERE item_id='item-foo-t1' ORDER BY condition_key)`); got != "disk mounted:hand,models present:plan" {
		t.Fatalf("waits after the plan dropped one = %q", got)
	}
}

func TestSyncPlanConditionsAndStoreReaders(t *testing.T) {
	a, b := requestID("a"), requestID("b")
	s := conditionItems(t, "a", "b")
	ctx := context.Background()

	// WaitConditions and DropConditionWaits batch operations.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.WaitConditions(ctx, tx, []string{a, b}, item.WaitConditionRequest{Condition: "Models Present", Reason: "batch", Source: "hand", By: "owner", At: syncAt})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var keys []string
	var waits map[string][]item.ConditionWait
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		keys, err = item.ActiveConditionKeys(tx.Reader())
		if err != nil {
			return err
		}
		waits, err = item.ReadConditionWaits(tx.Reader())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0] != "models present" {
		t.Fatalf("ActiveConditionKeys = %v", keys)
	}
	if len(waits[a]) != 1 || len(waits[b]) != 1 {
		t.Fatalf("ReadConditionWaits = %v", waits)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.DropConditionWaits(ctx, tx, []string{a, b}, item.DropConditionWaitRequest{Condition: "models present", By: "owner", Reason: "done", At: syncAt})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// SyncPlanConditions adds plan waits, preserves hand waits, is idempotent, and removes stale plan waits.
	waitOn(t, s, a, "disk mounted", "hand")
	declared := map[string][]item.ConditionRef{
		a: {
			{Key: "models present", Label: "Models Present", Reason: "needs weights"},
			{Key: "gpu ready", Label: "gpu ready", Reason: "needs driver"},
		},
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.SyncPlanConditions(ctx, tx, declared, syncAt)
	}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT count(*) FROM item_condition_waits WHERE item_id=? AND source='plan'`, a); n != 2 {
		t.Fatalf("plan waits = %d", n)
	}
	// Idempotent re-sync writes no new added events.
	before := count(t, s, `SELECT count(*) FROM events WHERE kind='item.condition-wait.added'`)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.SyncPlanConditions(ctx, tx, declared, syncAt.Add(time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	if after := count(t, s, `SELECT count(*) FROM events WHERE kind='item.condition-wait.added'`); after != before {
		t.Fatalf("idempotent sync added %d events", after-before)
	}
	// Removing one plan condition leaves the other plan condition and the hand wait.
	declared[a] = []item.ConditionRef{{Key: "models present", Label: "Models Present", Reason: "needs weights"}}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.SyncPlanConditions(ctx, tx, declared, syncAt.Add(2*time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	if got := column(t, s, `SELECT group_concat(condition_key||':'||source) FROM (SELECT * FROM item_condition_waits WHERE item_id=? ORDER BY condition_key)`, a); got != "disk mounted:hand,models present:plan" {
		t.Fatalf("waits after plan sync = %q", got)
	}

	// Moving an item to a terminal state via SetStateWithReceipt cleans up its condition waits via state.go.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetStateWithReceipt(ctx, tx, a, "resolved-elsewhere", syncAt.Add(3*time.Minute), item.MoveReceipt{Reason: "finished", By: "owner", ResolvesVia: "commit:abc"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT count(*) FROM item_condition_waits WHERE item_id=?`, a); n != 0 {
		t.Fatalf("resolved-elsewhere item still has %d waits", n)
	}
}

func TestWaitConditionRecordsLatestCanonicalFinishedRun(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, termState := range []string{"succeeded", "failed", "interrupted", "cancelled"} {
		t.Run(termState, func(t *testing.T) {
			a := requestID("a")
			s := conditionItems(t, "a")
			defer s.Close()
			execSQL(t, s, `CREATE TABLE runs (
				run_id TEXT PRIMARY KEY,
				item_id TEXT,
				lane_id TEXT,
				backend TEXT,
				state TEXT NOT NULL,
				exit_code INTEGER,
				started_at INTEGER NOT NULL,
				finished_at INTEGER NOT NULL,
				event_seq INTEGER NOT NULL DEFAULT 0
			)`)
			runID := "run-" + termState
			execSQL(t, s, `INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES (?, ?, 'lane-1', 'pi', ?, 1000, 2000)`, runID, a, termState)
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := item.SetState(ctx, tx, a, "blocked", now, item.WaitingOn{Waiter: "owner", Reason: "needs condition"})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{
					ItemID:    a,
					Condition: "models present",
					Reason:    "waiting",
					Source:    item.ConditionSourceHand,
					By:        "owner",
					At:        now.Add(time.Minute),
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if got := column(t, s, `SELECT held_run_id FROM item_condition_waits WHERE item_id=? AND condition_key='models present'`, a); got != runID {
				t.Fatalf("held_run_id = %q, want %q", got, runID)
			}
		})
	}
}

func TestCloseAndResolveClearActiveHolds(t *testing.T) {
	a, b, c := requestID("a"), requestID("b"), requestID("c")
	s := conditionItems(t, "a", "b", "c")
	ctx := context.Background()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := item.RecordHold(tx, item.HoldRecord{
			HoldID:          "hold-a-fault",
			ItemID:          a,
			Cause:           item.HoldCauseItemFault,
			AuthorizedMover: "operator",
		}, syncAt); err != nil {
			return err
		}
		if _, err := item.RecordHold(tx, item.HoldRecord{
			HoldID:          "hold-a-design",
			ItemID:          a,
			Cause:           item.HoldCauseConflictDesign,
			AuthorizedMover: "design",
			InputDigest:     "digest-a",
		}, syncAt); err != nil {
			return err
		}
		if _, err := item.RecordHold(tx, item.HoldRecord{
			HoldID:          "hold-b-fault",
			ItemID:          b,
			Cause:           item.HoldCauseItemFault,
			AuthorizedMover: "operator",
		}, syncAt); err != nil {
			return err
		}
		if _, err := item.RecordHold(tx, item.HoldRecord{
			HoldID:          "hold-c-owner",
			ItemID:          c,
			Cause:           item.HoldCauseConflictOwner,
			AuthorizedMover: "owner",
		}, syncAt); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, a, "not wanted", "owner", syncAt.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT count(*) FROM holds WHERE item_id = ? AND state = 'active'`, a); n != 0 {
		t.Fatalf("closed item %s still has %d active holds, want 0", a, n)
	}
	if n := count(t, s, `SELECT count(*) FROM holds WHERE item_id = ? AND state = 'cleared'`, a); n != 2 {
		t.Fatalf("closed item %s has %d cleared holds, want 2", a, n)
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetStateWithReceipt(ctx, tx, b, "resolved-elsewhere", syncAt.Add(2*time.Minute), item.MoveReceipt{
			Reason:      "fixed elsewhere",
			By:          "owner",
			ResolvesVia: "commit:0123456789abcdef0123456789abcdef01234567",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT count(*) FROM holds WHERE item_id = ? AND state = 'active'`, b); n != 0 {
		t.Fatalf("resolved item %s still has %d active holds, want 0", b, n)
	}

	if n := count(t, s, `SELECT count(*) FROM holds WHERE item_id = ? AND state = 'active'`, c); n != 1 {
		t.Fatalf("open item %s has %d active holds, want 1", c, n)
	}
}
