package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestWaitingConditionGroupsAndRowRefs(t *testing.T) {
	raw := `{
		"rows": [
			{
				"place": 1,
				"item_id": "item-a",
				"reason": "condition-wait",
				"why": "condition-wait: models present",
				"class": "needs you",
				"where": "condition",
				"mover": "owner",
				"condition_waits": [
					{"condition_key": "models present", "label": "models present", "source": "request", "reason": "needs qwen"}
				]
			}
		],
		"conditions": [
			{
				"condition_key": "models present",
				"label": "models present",
				"hold_reason": "condition-wait: models present",
				"class": "needs you",
				"mover": "owner",
				"clear_command": "tillr drain answer-condition --store .tillr/state.db --condition \"models present\" --by <who> --why <fact>",
				"items": [
					{"place": 1, "item_id": "item-a", "source": "request", "reason": "needs qwen"}
				]
			}
		]
	}`
	var ans struct {
		Rows       []waitingRow         `json:"rows"`
		Conditions []conditionHoldGroup `json:"conditions"`
	}
	if err := json.Unmarshal([]byte(raw), &ans); err != nil {
		t.Fatal(err)
	}
	if len(ans.Rows) != 1 || len(ans.Rows[0].ConditionWaits) != 1 || ans.Rows[0].ConditionWaits[0].ConditionKey != "models present" {
		t.Fatalf("unexpected rows: %+v", ans.Rows)
	}
	var buf bytes.Buffer
	if err := printWaitingConditions(&buf, ans.Conditions); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"conditions:",
		"models present (1 waiting; mover: owner; clear: tillr drain answer-condition",
		"1\titem-a\trequest\tneeds qwen",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("waiting conditions output missing %q:\n%s", want, out)
		}
	}
}
