package item_test

import (
	"context"
	"path/filepath"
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

// triageWait holds one item on one condition with the given triage status and held run.
func triageWait(t *testing.T, s *store.Store, id, cond, status, held string) error {
	t.Helper()
	return s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.WaitCondition(context.Background(), tx, item.WaitConditionRequest{ItemID: id, Condition: cond, Reason: "needs it", Source: item.ConditionSourceWorkerObstacle, TriageStatus: status, HeldRunID: held, By: "owner", At: syncAt})
		return err
	})
}

func triageStatusOf(t *testing.T, s *store.Store, key string) string {
	t.Helper()
	return column(t, s, `SELECT triage_status FROM outside_conditions WHERE condition_key = ?`, key)
}

func eventCount(t *testing.T, s *store.Store, kind string, like string) int {
	t.Helper()
	return count(t, s, `SELECT count(*) FROM events WHERE kind = ? AND payload LIKE ?`, kind, "%"+like+"%")
}

func TestConditionTriageStatusTransitions(t *testing.T) {
	s := conditionItems(t, "a", "b", "c", "d")
	a, b, c, d := requestID("a"), requestID("b"), requestID("c"), requestID("d")

	if err := triageWait(t, s, a, "gpu weights", "bogus", ""); err == nil || item.ExitCode(err) != 2 {
		t.Fatalf("unknown triage status accepted or not exit 2: %v", err)
	}
	// A key with no active waiter takes the requested status.
	if err := triageWait(t, s, a, "gpu weights", item.ConditionTriagePending, ""); err != nil {
		t.Fatal(err)
	}
	if got := triageStatusOf(t, s, "gpu weights"); got != "pending" {
		t.Fatalf("first untriaged wait status = %q, want pending", got)
	}
	// The added event carries the resulting status.
	if n := eventCount(t, s, "item.condition-wait.added", `"triage_status":"pending"`); n != 1 {
		t.Fatalf("added events carrying pending = %d, want 1", n)
	}
	// Another untriaged wait keeps the status it already has.
	if err := triageWait(t, s, b, "gpu weights", item.ConditionTriageEscalatedWhale, ""); err != nil {
		t.Fatal(err)
	}
	if got := triageStatusOf(t, s, "gpu weights"); got != "pending" {
		t.Fatalf("second untriaged wait changed status to %q, want pending kept", got)
	}
	// A confirmed wait clears the untriaged key and appends one confirm event.
	if err := triageWait(t, s, c, "gpu weights", "", ""); err != nil {
		t.Fatal(err)
	}
	if got := triageStatusOf(t, s, "gpu weights"); got != "" {
		t.Fatalf("confirmed wait left status %q", got)
	}
	if n := eventCount(t, s, "condition.triaged", `"action":"confirm"`); n != 1 {
		t.Fatalf("confirm events = %d, want 1", n)
	}
	// The confirmed wait's added event carries the confirmed (empty) status.
	if n := eventCount(t, s, "item.condition-wait.added", `"triage_status":""`); n != 1 {
		t.Fatalf("added events carrying a confirmed status = %d, want 1", n)
	}
	// A confirmed key with an active waiter stays confirmed, even for an untriaged request.
	if err := triageWait(t, s, d, "gpu weights", item.ConditionTriagePending, ""); err != nil {
		t.Fatal(err)
	}
	if got := triageStatusOf(t, s, "gpu weights"); got != "" {
		t.Fatalf("untriaged wait on a confirmed key set status %q", got)
	}
	// The path where the item already waits on the key clears the status and still appends the confirm event.
	if err := triageWait(t, s, d, "rare thing", item.ConditionTriagePending, ""); err != nil {
		t.Fatal(err)
	}
	if err := triageWait(t, s, d, "rare thing", "", ""); err != nil {
		t.Fatal(err)
	}
	if got := triageStatusOf(t, s, "rare thing"); got != "" {
		t.Fatalf("re-wait on an existing row left status %q", got)
	}
	if n := eventCount(t, s, "condition.triaged", `"action":"confirm"`); n != 2 {
		t.Fatalf("confirm events after the existing-row confirm = %d, want 2", n)
	}
	// An escalated key keeps its status while it has waiters.
	if err := triageWait(t, s, a, "escalated thing", item.ConditionTriageEscalatedOwner, ""); err != nil {
		t.Fatal(err)
	}
	if got := triageStatusOf(t, s, "escalated thing"); got != "escalated-owner" {
		t.Fatalf("escalated status = %q", got)
	}
	// Dropping the last wait leaves the status behind; a waiterless key then takes the requested one.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.DropConditionWait(context.Background(), tx, item.DropConditionWaitRequest{ItemID: a, Condition: "escalated thing", By: "owner", Reason: "scope changed", At: syncAt})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := triageStatusOf(t, s, "escalated thing"); got != "escalated-owner" {
		t.Fatalf("drop of the last wait changed status to %q", got)
	}
	if err := triageWait(t, s, b, "escalated thing", item.ConditionTriagePending, ""); err != nil {
		t.Fatal(err)
	}
	if got := triageStatusOf(t, s, "escalated thing"); got != "pending" {
		t.Fatalf("waiterless key took status %q, want pending", got)
	}
	// AnswerCondition resets the status of the key it clears.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.AnswerCondition(context.Background(), tx, item.AnswerConditionRequest{Condition: "escalated thing", By: "owner", Why: "resolved", At: syncAt})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := triageStatusOf(t, s, "escalated thing"); got != "" {
		t.Fatalf("status = %q after AnswerCondition", got)
	}
}

// A store created before the triage_status column existed migrates on its next write open,
// and the transitions work on it.
func TestConditionTriageColumnMigratesOnOldStore(t *testing.T) {
	path := filepath.Join(scratch(t), "state.db")
	s := openTemplateStore(t, path)
	root := requestRoot(t)
	if _, err := fileRequest(t, s, root, item.RequestFiling{Words: []byte("a"), Title: "a", By: "owner"}); err != nil {
		t.Fatal(err)
	}
	execSQL(t, s, `ALTER TABLE outside_conditions DROP COLUMN triage_status`)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	old, err := store.OpenMigrated(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { old.Close() })
	if err := triageWait(t, old, requestID("a"), "gpu weights", item.ConditionTriagePending, ""); err != nil {
		t.Fatal(err)
	}
	if got := triageStatusOf(t, old, "gpu weights"); got != "pending" {
		t.Fatalf("status on migrated store = %q", got)
	}
}

func TestTriageConditionConfirmAndRenameKeepHeldRun(t *testing.T) {
	s := conditionItems(t, "a", "b", "c", "d", "e")
	a, b, c, d, e := requestID("a"), requestID("b"), requestID("c"), requestID("d"), requestID("e")
	ctx := context.Background()
	triage := func(req item.TriageConditionRequest) error {
		return s.WriteTx(ctx, func(tx *store.Tx) error {
			req.At = syncAt
			_, err := item.TriageCondition(ctx, tx, req)
			return err
		})
	}

	// Confirm: the untriaged key becomes a shared condition and keeps its held run.
	if err := triageWait(t, s, a, "gpu weights missing", item.ConditionTriagePending, "run-a"); err != nil {
		t.Fatal(err)
	}
	if err := triage(item.TriageConditionRequest{Condition: "gpu weights missing", By: "tillr-triage", Why: "distinct host precondition"}); err != nil {
		t.Fatal(err)
	}
	if got := triageStatusOf(t, s, "gpu weights missing"); got != "" {
		t.Fatalf("confirm left status %q", got)
	}
	if got := column(t, s, `SELECT held_run_id FROM item_condition_waits WHERE item_id = ? AND condition_key = 'gpu weights missing'`, a); got != "run-a" {
		t.Fatalf("confirm lost held run: %q", got)
	}
	if err := triage(item.TriageConditionRequest{Condition: "gpu weights missing", By: "tillr-triage", Why: "again"}); item.ExitCode(err) != 2 {
		t.Fatalf("confirming a confirmed key: exit %d, want 2 (%v)", item.ExitCode(err), err)
	}

	// Rename: a and c are untriaged on one key and move onto the confirmed "models present".
	if err := triageWait(t, s, b, "models present", "", "run-b"); err != nil {
		t.Fatal(err)
	}
	if err := triageWait(t, s, a, "gpu weights", item.ConditionTriagePending, "run-a2"); err != nil {
		t.Fatal(err)
	}
	if err := triageWait(t, s, c, "gpu weights", item.ConditionTriagePending, "run-c"); err != nil {
		t.Fatal(err)
	}
	if err := triage(item.TriageConditionRequest{Condition: "gpu weights", RenameTo: "models present", By: "tillr-triage", Why: "same files"}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT count(*) FROM item_condition_waits WHERE condition_key = 'gpu weights'`); n != 0 {
		t.Fatalf("waits left on the renamed key = %d", n)
	}
	for id, want := range map[string]string{b: "run-b", c: "run-c"} {
		if got := column(t, s, `SELECT held_run_id FROM item_condition_waits WHERE item_id = ? AND condition_key = 'models present'`, id); got != want {
			t.Fatalf("moved wait of %s held %q, want %q", id, got, want)
		}
	}
	if got := column(t, s, `SELECT held_run_id FROM item_condition_waits WHERE item_id = ? AND condition_key = 'models present'`, a); got != "run-a2" {
		t.Fatalf("merged wait of a held %q, want run-a2", got)
	}
	if n := count(t, s, `SELECT count(*) FROM outside_conditions WHERE condition_key = 'gpu weights'`); n != 0 {
		t.Fatalf("uncleared source row survived the rename")
	}
	if n := count(t, s, `SELECT count(*) FROM events WHERE kind = 'item.wait-released'`); n != 0 {
		t.Fatalf("rename wrote %d item.wait-released events", n)
	}
	if n := eventCount(t, s, "condition.triaged", `"action":"rename"`); n != 1 {
		t.Fatalf("rename events = %d", n)
	}
	if n := eventCount(t, s, "item.condition-wait.dropped", `"via":"triage-rename"`); n != 2 {
		t.Fatalf("triage-rename drops = %d, want 2", n)
	}

	// Rename onto an untriaged target also confirms that target, in the same write.
	if err := triageWait(t, s, d, "thing alpha", item.ConditionTriagePending, "run-d"); err != nil {
		t.Fatal(err)
	}
	if err := triageWait(t, s, e, "thing beta", item.ConditionTriagePending, "run-e"); err != nil {
		t.Fatal(err)
	}
	before := count(t, s, `SELECT count(*) FROM events WHERE kind = 'condition.triaged'`)
	if err := triage(item.TriageConditionRequest{Condition: "thing beta", RenameTo: "thing alpha", By: "tillr-triage", Why: "same"}); err != nil {
		t.Fatal(err)
	}
	if got := count(t, s, `SELECT count(*) FROM events WHERE kind = 'condition.triaged'`) - before; got != 2 {
		t.Fatalf("rename onto an untriaged target appended %d condition.triaged, want 2", got)
	}
	if got := triageStatusOf(t, s, "thing alpha"); got != "" {
		t.Fatalf("untriaged target still %q", got)
	}
	if got := column(t, s, `SELECT held_run_id FROM item_condition_waits WHERE item_id = ? AND condition_key = 'thing alpha'`, e); got != "run-e" {
		t.Fatalf("moved wait of e held %q", got)
	}

	// Refusals: an unknown or already confirmed key exits 2 and lists the untriaged keys.
	err := triage(item.TriageConditionRequest{Condition: "models present", By: "tillr-triage", Why: "x"})
	if item.ExitCode(err) != 2 || !strings.Contains(err.Error(), "untriaged") {
		t.Fatalf("confirmed key refusal = %v", err)
	}
	if err := triage(item.TriageConditionRequest{Condition: "nope", By: "tillr-triage", Why: "x"}); item.ExitCode(err) != 2 {
		t.Fatalf("unknown key exit = %d", item.ExitCode(err))
	}
}

// A rename merges onto a target that the moved item already waits on, carries the held run
// onto that merged row, writes one added event per moved wait, settles escalated keys, and
// names every untriaged key in its refusal.
func TestTriageConditionMergeEscalatedAndRefusalDetail(t *testing.T) {
	s := conditionItems(t, "p", "q", "r", "w")
	p, q, r, w := requestID("p"), requestID("q"), requestID("r"), requestID("w")
	ctx := context.Background()
	triage := func(req item.TriageConditionRequest) error {
		return s.WriteTx(ctx, func(tx *store.Tx) error {
			req.At = syncAt
			_, err := item.TriageCondition(ctx, tx, req)
			return err
		})
	}

	// p already waits on the confirmed target with no held run; it also waits on an escalated
	// source key while holding run-p. q and w are the other moved and target waiters.
	if err := triageWait(t, s, p, "models present", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := triageWait(t, s, w, "models present", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := triageWait(t, s, p, "esc source", item.ConditionTriageEscalatedWhale, "run-p"); err != nil {
		t.Fatal(err)
	}
	if err := triageWait(t, s, q, "esc source", item.ConditionTriageEscalatedWhale, ""); err != nil {
		t.Fatal(err)
	}
	if got := triageStatusOf(t, s, "esc source"); got != item.ConditionTriageEscalatedWhale {
		t.Fatalf("escalated-whale status = %q", got)
	}
	addedBefore := eventCount(t, s, "item.condition-wait.added", `"condition_key":"models present"`)
	if err := triage(item.TriageConditionRequest{Condition: "esc source", RenameTo: "models present", By: "tillr-triage", Why: "same"}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT count(*) FROM item_condition_waits WHERE item_id = ? AND condition_key = 'models present'`, p); n != 1 {
		t.Fatalf("merged rows for p = %d, want 1", n)
	}
	if got := column(t, s, `SELECT held_run_id FROM item_condition_waits WHERE item_id = ? AND condition_key = 'models present'`, p); got != "run-p" {
		t.Fatalf("merged wait of p held %q, want run-p carried onto the existing row", got)
	}
	if got := column(t, s, `SELECT held_run_id FROM item_condition_waits WHERE item_id = ? AND condition_key = 'models present'`, q); got != "" {
		t.Fatalf("moved wait of q held %q, want none", got)
	}
	if got := count(t, s, `SELECT count(*) FROM item_condition_waits WHERE condition_key = 'esc source'`); got != 0 {
		t.Fatalf("waits left on the renamed escalated key = %d", got)
	}
	if got := eventCount(t, s, "item.condition-wait.added", `"condition_key":"models present"`) - addedBefore; got != 2 {
		t.Fatalf("rename appended %d added events on the target, want one per moved wait (2)", got)
	}

	// An escalated-owner key is settled by confirming it.
	if err := triageWait(t, s, r, "owner key", item.ConditionTriageEscalatedOwner, ""); err != nil {
		t.Fatal(err)
	}
	if err := triage(item.TriageConditionRequest{Condition: "owner key", By: "tillr-triage", Why: "distinct"}); err != nil {
		t.Fatal(err)
	}
	if got := triageStatusOf(t, s, "owner key"); got != "" {
		t.Fatalf("confirmed escalated-owner key left status %q", got)
	}

	// A key still pending is named in the refusal for a confirmed key.
	if err := triageWait(t, s, r, "leftover key", item.ConditionTriagePending, ""); err != nil {
		t.Fatal(err)
	}
	err := triage(item.TriageConditionRequest{Condition: "models present", By: "tillr-triage", Why: "x"})
	if item.ExitCode(err) != 2 || !strings.Contains(err.Error(), `"leftover key"`) {
		t.Fatalf("refusal = %v, want exit 2 naming \"leftover key\"", err)
	}
}
