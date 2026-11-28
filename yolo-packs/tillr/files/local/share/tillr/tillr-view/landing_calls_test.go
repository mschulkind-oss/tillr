package main

import (
	"net/http"
	"testing"
)

type callEvent struct {
	ts      int64
	kind    string
	id      string
	payload string
}

func offered(ts int64, id, item string) callEvent {
	return callEvent{ts, "call.offered", id, `{"item_id":"` + item + `","tool":"land","run_id":"run-` + id + `","session_id":"s-` + id + `","commit":"c-` + id + `"}`}
}

// One call per state transition, for item-seed-06, plus a call on another item and a
// call whose offer the store lacks.
func landingCallEvents() []callEvent {
	return []callEvent{
		offered(100, "open", "item-seed-06"),
		offered(110, "landed", "item-seed-06"),
		{120, "call.landed", "landed", `{"commit":"m-landed"}`},
		offered(130, "answered", "item-seed-06"),
		{140, "call.answered", "answered", `{"call_id":"answered","kind":"refused","stage":"gate"}`},
		offered(150, "delivered", "item-seed-06"),
		{160, "call.answered", "delivered", `{"call_id":"delivered","kind":"reverted"}`},
		{170, "call.delivered", "delivered", `{"form":"tool-result","run_id":"r2"}`},
		offered(180, "proven", "item-seed-06"),
		{190, "call.landed", "proven", `{"commit":"m-proven"}`},
		{200, "call.closed", "proven", `{"reason":"proven"}`},
		offered(210, "elsewhere", "item-seed-02"),
		{220, "call.closed", "ghost", `{"reason":"withdrawn"}`},
	}
}

func seedCalls(t *testing.T, exec func(string, ...any), events []callEvent) {
	t.Helper()
	for _, e := range events {
		exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, 'call', ?, ?)`, e.ts, e.kind, e.id, e.payload)
	}
}

func TestLandingCallStatesOnItemPageAndQueueCount(t *testing.T) {
	h := newServeHarness(t)
	seedCalls(t, func(q string, a ...any) { h.execRaw(q, a...) }, landingCallEvents())

	status, body, raw := h.get("/api/v1/items/item-seed-06")
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, raw)
	}
	data := body["data"].(map[string]any)
	calls := data["landing_calls"].([]any)
	want := []struct {
		id, state string
		parked    bool
	}{{"open", "open", true}, {"landed", "landed, proof pending", true}, {"answered", "answered", false}, {"delivered", "delivered", false}, {"proven", "closed", false}}
	if len(calls) != len(want) {
		t.Fatalf("want %d calls: %s", len(want), raw)
	}
	for i, w := range want {
		c := calls[i].(map[string]any)
		if c["call_id"] != w.id || c["state"] != w.state || c["parked"] != w.parked {
			t.Errorf("call %d = %v; want %+v", i, c, w)
		}
	}
	if c := calls[4].(map[string]any); c["close_reason"] != "proven" || c["landed_commit"] != "m-proven" {
		t.Errorf("closed call lost its detail: %v", c)
	}
	if c := calls[3].(map[string]any); c["delivery_form"] != "tool-result" || c["answer_kind"] != "reverted" {
		t.Errorf("delivered call lost its detail: %v", c)
	}
	if data["parked_on_call"] != true {
		t.Errorf("session with an open call is not marked parked: %s", raw)
	}

	// Only the open and the landed-pending calls count; an unrelated item's call does too.
	_, snap, snapRaw := h.get("/api/v1/snapshot")
	counts := snap["data"].(map[string]any)["counts"].(map[string]any)
	if counts["open_landing_calls"] != float64(3) {
		t.Errorf("open_landing_calls = %v; want 3: %s", counts["open_landing_calls"], snapRaw)
	}

	// Negative control: an item with no calls is not parked.
	_, other, otherRaw := h.get("/api/v1/items/item-seed-04")
	od := other["data"].(map[string]any)
	if list, ok := od["landing_calls"].([]any); !ok || len(list) != 0 || od["parked_on_call"] != false {
		t.Errorf("callless item: %s", otherRaw)
	}
}
