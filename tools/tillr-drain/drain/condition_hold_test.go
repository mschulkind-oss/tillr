package drain_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func conditionWrite(t *testing.T, storePath string, fn func(ctx context.Context, tx *store.Tx) error) {
	t.Helper()
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error { return fn(context.Background(), tx) }); err != nil {
		t.Fatal(err)
	}
}

func conditionCount(t *testing.T, storePath, query string) int {
	t.Helper()
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error { return r.QueryRow(query).Scan(&n) }); err != nil {
		t.Fatal(err)
	}
	return n
}

func planDecisions(t *testing.T, storePath string, lanes []string) map[string]decision {
	t.Helper()
	tickPath := tick(t, "2026-11-28T00:00:00Z", lanes, len(lanes), policy(t, "/bin/true"))
	out := map[string]decision{}
	for _, r := range planFrom(t, storePath, tickPath, fixtureRepo(t), indexStub(t)) {
		out[r.Payload.ItemID] = r.Payload
	}
	return out
}

// Two independent items hold on one outside condition under one canonical key and leave it
// on one answer: no item_edges, no retry rows, no per-item command, and they re-enter the
// ordinary queue order (rank a before rank b), so one lane starts only the first. A second
// outage holds them again.
func TestOutsideConditionHoldAndSingleAnswerReleasesBothItems(t *testing.T) {
	t.Parallel()
	storePath := fixture(t, itemRecordRanked("a", "in-queue", "a"), itemRecordRanked("b", "in-queue", "b"))
	conditionWrite(t, storePath, func(ctx context.Context, tx *store.Tx) error {
		at := time.Date(2026, 11, 27, 6, 36, 0, 0, time.UTC)
		if _, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{ItemID: "a", Condition: "models present", Reason: "needs weights", Source: item.ConditionSourceRequest, By: "owner", At: at}); err != nil {
			return err
		}
		_, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{ItemID: "b", Condition: "  Models  Present ", Reason: "weights absent", Source: item.ConditionSourceWorkerObstacle, HeldRunID: "run-b", By: "worker", At: at})
		return err
	})
	two := []string{"lane-1", "lane-2"}
	held := planDecisions(t, storePath, two)
	for _, id := range []string{"a", "b"} {
		d := held[id]
		if d.Action != "hold" || d.Reason != "condition-wait" || !reflect.DeepEqual(d.ConditionKeys, []string{"models present"}) {
			t.Fatalf("%s while held = %+v", id, d)
		}
		if d.LaneID != "" || d.RunRequest != nil {
			t.Fatalf("%s was offered a lane while held: %+v", id, d)
		}
	}
	edgesBefore := conditionCount(t, storePath, `SELECT COUNT(*) FROM item_edges`)
	conditionWrite(t, storePath, func(ctx context.Context, tx *store.Tx) error {
		_, err := item.AnswerCondition(ctx, tx, item.AnswerConditionRequest{Condition: "models present", By: "owner", Why: "placed /opt/models/qwen-7b.gguf"})
		return err
	})
	if n := conditionCount(t, storePath, `SELECT COUNT(*) FROM item_edges`); n != edgesBefore || edgesBefore != 0 {
		t.Fatalf("item_edges before/after the answer = %d/%d, want 0/0", edgesBefore, n)
	}
	if n := conditionCount(t, storePath, `SELECT COUNT(*) FROM sqlite_master WHERE name='retries'`); n == 1 {
		if r := conditionCount(t, storePath, `SELECT COUNT(*) FROM retries`); r != 0 {
			t.Fatalf("retries after the answer = %d, want 0", r)
		}
	}
	released := planDecisions(t, storePath, two)
	for _, id := range []string{"a", "b"} {
		if d := released[id]; d.Action != "dispatch" {
			t.Fatalf("%s after the answer = %+v, want dispatch", id, d)
		}
	}
	one := planDecisions(t, storePath, []string{"lane-1"})
	if one["a"].Action != "dispatch" || one["b"].Action != "hold" || one["b"].Reason == "condition-wait" {
		t.Fatalf("one lane: a=%+v b=%+v, want a dispatch and b held on capacity", one["a"], one["b"])
	}
	// The condition recurs: a new wait holds the item again until a newer answer.
	conditionWrite(t, storePath, func(ctx context.Context, tx *store.Tx) error {
		_, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{ItemID: "a", Condition: "Models Present", Source: item.ConditionSourceHand, By: "owner"})
		return err
	})
	again := planDecisions(t, storePath, two)
	if again["a"].Reason != "condition-wait" || again["b"].Action != "dispatch" {
		t.Fatalf("after recurrence a=%+v b=%+v", again["a"], again["b"])
	}
}

// A blocked_by edge outranks a condition wait: the primary reason stays blocked until the
// edge clears, and only then does the condition show.
func TestConditionWaitYieldsToBlockedBy(t *testing.T) {
	t.Parallel()
	storePath := fixture(t, itemRecordRanked("up", "in-queue", "a"), itemRecordRanked("down", "in-queue", "b", "up"))
	conditionWrite(t, storePath, func(ctx context.Context, tx *store.Tx) error {
		_, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{ItemID: "down", Condition: "models present", Source: item.ConditionSourceHand, By: "owner"})
		return err
	})
	got := planDecisions(t, storePath, []string{"lane-1", "lane-2"})
	if got["down"].Reason != "blocked" {
		t.Fatalf("down = %+v, want the blocked_by hold to win", got["down"])
	}
	if got["up"].Action != "dispatch" {
		t.Fatalf("up = %+v", got["up"])
	}
}

// Primary precedence is blocked_by -> question-open -> condition-wait* -> obstacle-*,
// including when an in-queue item carries an active obstacle hold alongside a condition wait.
func TestConditionWaitPrimaryPrecedence(t *testing.T) {
	t.Parallel()
	storePath := fixture(t,
		itemRecordRanked("up", "in-queue", "a"),
		envelope("item.record", "item-item-blocked", map[string]any{
			"item_id":       "item-blocked",
			"title":         "blocked item",
			"state":         "in-queue",
			"blocked_by":    []string{"up"},
			"rank":          "b",
			"allowed_paths": []string{"items/item-blocked/"},
			"design_doc":    "docs/d.md",
			"criteria":      []any{},
		}),
		itemRecordWithDoc("item-question", "in-queue", "docs/d.md"),
		itemRecordRanked("item-cond", "in-queue", "d"),
		itemRecordRanked("item-obs", "in-queue", "e"),
	)
	selectDesignPrerequisites(t, storePath)
	conditionWrite(t, storePath, func(ctx context.Context, tx *store.Tx) error {
		for _, id := range []string{"item-blocked", "item-question", "item-cond"} {
			if _, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{ItemID: id, Condition: "models present", Source: item.ConditionSourceHand, By: "owner"}); err != nil {
				return err
			}
		}
		for _, id := range []string{"item-blocked", "item-question", "item-cond", "item-obs"} {
			raw, err := json.Marshal(map[string]any{
				"item_id": id,
				"run_id":  "run-" + id,
				"kind":    "tooling",
				"fields":  map[string]string{"COMMAND": "go test", "EVIDENCE": "failed", "PATHS": "tools/x"},
			})
			if err != nil {
				return err
			}
			objID := id
			if _, err := tx.Append(event.Event{Kind: "drain.obstacle-hold", ObjectType: "item", ObjectID: &objID, Payload: raw}); err != nil {
				return err
			}
		}
		return nil
	})
	root := fixtureRepo(t, "docs/d.md")
	idx := indexStub(t, map[string]any{
		"path":      "docs/d.md",
		"questions": []map[string]any{{"id": "OQ-1", "state": "open", "title": "Need decision"}},
	})
	tickPath := tick(t, "2026-11-28T00:00:00Z", []string{"lane-1", "lane-2"}, 2, policy(t, "/bin/true"))
	got := map[string]decision{}
	for _, r := range planFrom(t, storePath, tickPath, root, idx) {
		got[r.Payload.ItemID] = r.Payload
	}
	if got["item-blocked"].Action != "hold" || got["item-blocked"].Reason != "blocked" {
		t.Fatalf("item-blocked = %+v, want hold/blocked", got["item-blocked"])
	}
	if got["item-question"].Action != "hold" || got["item-question"].Reason != "question-open" {
		t.Fatalf("item-question = %+v, want hold/question-open", got["item-question"])
	}
	if got["item-cond"].Action != "hold" || got["item-cond"].Reason != "condition-wait" || !reflect.DeepEqual(got["item-cond"].ConditionKeys, []string{"models present"}) {
		t.Fatalf("item-cond = %+v, want hold/condition-wait", got["item-cond"])
	}
	if got["item-obs"].Action != "hold" || got["item-obs"].Reason != "obstacle-tooling" {
		t.Fatalf("item-obs = %+v, want hold/obstacle-tooling", got["item-obs"])
	}
}

func TestPlannerProbedAndProbeFailedConditionReasons(t *testing.T) {
	t.Parallel()
	storePath := fixture(t, itemRecordRanked("a", "in-queue", "a"))
	conditionWrite(t, storePath, func(ctx context.Context, tx *store.Tx) error {
		at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
		_, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{
			ItemID:    "a",
			Condition: "models present",
			Reason:    "needs weights",
			Source:    item.ConditionSourceHand,
			By:        "owner",
			At:        at,
		})
		return err
	})

	root := fixtureRepo(t)
	tomlCfg := `
[conditions."models present"]
label = "Models Present"
probe = ["/bin/true"]
interval = "30s"
timeout = "5s"
`
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(tomlCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	tickPath := tick(t, "2026-12-08T12:00:00Z", []string{"lane-1"}, 1, policy(t, "/bin/true"))
	got := map[string]decision{}
	for _, r := range planFrom(t, storePath, tickPath, root, indexStub(t)) {
		got[r.Payload.ItemID] = r.Payload
	}
	if got["a"].Action != "hold" || got["a"].Reason != "condition-wait-probed" || !reflect.DeepEqual(got["a"].ConditionKeys, []string{"models present"}) {
		t.Fatalf("probed plan = %+v, want hold/condition-wait-probed", got["a"])
	}

	conditionWrite(t, storePath, func(ctx context.Context, tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE outside_conditions SET last_probe_status = 'error', last_probe_detail = 'exit 2' WHERE condition_key = 'models present'`)
		return err
	})
	gotFailed := map[string]decision{}
	for _, r := range planFrom(t, storePath, tickPath, root, indexStub(t)) {
		gotFailed[r.Payload.ItemID] = r.Payload
	}
	if gotFailed["a"].Action != "hold" || gotFailed["a"].Reason != "condition-probe-failed" || !reflect.DeepEqual(gotFailed["a"].ConditionKeys, []string{"models present"}) {
		t.Fatalf("probe-failed plan = %+v, want hold/condition-probe-failed", gotFailed["a"])
	}
}
