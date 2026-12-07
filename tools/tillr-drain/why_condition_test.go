package main_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestCLIOutsideConditionWhyAndSingleAnswer(t *testing.T) {
	ctx := context.Background()
	path := fixture(t,
		itemRecord("item-cond-a", "in-queue"),
		itemRecord("item-cond-b", "in-queue"),
	)
	s, err := store.Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{
			ItemID:    "item-cond-a",
			Condition: "models present",
			Reason:    "needs /opt/models/qwen-7b.gguf",
			Source:    item.ConditionSourceRequest,
			By:        "owner",
			At:        now,
		}); err != nil {
			return err
		}
		if _, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{
			ItemID:    "item-cond-b",
			Condition: "  Models  Present ",
			Reason:    "/opt/models/qwen-7b.gguf is absent",
			Source:    item.ConditionSourceHand,
			By:        "owner",
			At:        now.Add(time.Second),
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	code, textOut := invoke(t, "why", "--store", path, "--lanes", "lane-1")
	if code != 0 {
		t.Fatalf("why text: code=%d out=%s", code, textOut)
	}
	text := string(textOut)
	for _, want := range []string{
		"item-cond-a",
		"item-cond-b",
		"condition-wait: models present",
		"conditions:",
		"models present (2 waiting; mover: owner; clear: tillr drain answer-condition",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("why text missing %q:\n%s", want, text)
		}
	}

	code, jsonOut := invoke(t, "why", "--store", path, "--lanes", "lane-1", "--json")
	if code != 0 {
		t.Fatalf("why --json: code=%d out=%s", code, jsonOut)
	}
	var ans drain.WhyAnswer
	if err := json.Unmarshal(jsonOut, &ans); err != nil {
		t.Fatalf("unmarshal why --json: %v\n%s", err, jsonOut)
	}
	if len(ans.Conditions) != 1 {
		t.Fatalf("Conditions len = %d, want 1: %+v", len(ans.Conditions), ans.Conditions)
	}
	g := ans.Conditions[0]
	if g.ConditionKey != "models present" || g.Mover != "owner" || g.Class != "needs you" {
		t.Fatalf("unexpected group: %+v", g)
	}
	if len(g.Items) != 2 || g.Items[0].ItemID != "item-cond-a" || g.Items[1].ItemID != "item-cond-b" {
		t.Fatalf("unexpected group items: %+v", g.Items)
	}
	for _, row := range ans.Rows {
		if len(row.ConditionWaits) != 1 || row.ConditionWaits[0].ConditionKey != "models present" {
			t.Fatalf("row %s missing condition_waits: %+v", row.ItemID, row.ConditionWaits)
		}
	}

	code, singleOut := invoke(t, "why", "item-cond-a", "--store", path, "--lanes", "lane-1")
	if code != 0 {
		t.Fatalf("why item-cond-a: code=%d out=%s", code, singleOut)
	}
	single := string(singleOut)
	if !strings.Contains(single, `also waiting on "models present": item-cond-b`) {
		t.Fatalf("single-item why missing sibling hint:\n%s", single)
	}
	if !strings.Contains(single, "clear: tillr drain answer-condition") {
		t.Fatalf("single-item why missing clear command:\n%s", single)
	}

	code, ansOut := invoke(t, "answer-condition", "--store", path, "--condition", "models present", "--by", "owner", "--why", "weights present")
	if code != 0 {
		t.Fatalf("answer-condition: code=%d out=%s", code, ansOut)
	}

	code, afterOut := invoke(t, "why", "--store", path, "--lanes", "lane-1", "--json")
	if code != 0 {
		t.Fatalf("why after answer: code=%d out=%s", code, afterOut)
	}
	var after drain.WhyAnswer
	if err := json.Unmarshal(afterOut, &after); err != nil {
		t.Fatalf("unmarshal why after answer: %v", err)
	}
	if len(after.Conditions) != 0 {
		t.Fatalf("Conditions after answer = %+v, want empty", after.Conditions)
	}
	for _, row := range after.Rows {
		if strings.HasPrefix(row.Reason, drain.ReasonConditionWait) {
			t.Fatalf("row %s still held on condition-wait: %+v", row.ItemID, row)
		}
	}
}
