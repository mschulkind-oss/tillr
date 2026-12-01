package main

import (
	"net/http"
	"testing"
)

func TestItemRouteCarriesAmendmentsNewestFirstAndNoChangeCalls(t *testing.T) {
	h := newServeHarness(t)
	h.exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES ('item-am-1','Amend test','in-queue',0)`)
	h.exec(`CREATE TABLE request_rewrite_calls (
		call_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, caller TEXT NOT NULL, flaws_json TEXT NOT NULL,
		evidence TEXT NOT NULL, status TEXT NOT NULL, design_run_id TEXT NOT NULL DEFAULT '',
		amendment_id TEXT NOT NULL DEFAULT '', no_change_reason TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL, answered_at TEXT NOT NULL DEFAULT ''
	)`)
	h.exec(`CREATE TABLE request_amendments (
		amendment_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, seq INTEGER NOT NULL, design_run_id TEXT NOT NULL,
		call_ids_json TEXT NOT NULL, statement_json TEXT NOT NULL, content_hash TEXT NOT NULL, created_at TEXT NOT NULL
	)`)
	h.exec(`CREATE TABLE request_criterion_replacements (
		amendment_id TEXT NOT NULL, item_id TEXT NOT NULL, criterion_id TEXT NOT NULL, action TEXT NOT NULL,
		old_text TEXT NOT NULL, new_text TEXT NOT NULL DEFAULT '', followup_id TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL,
		PRIMARY KEY(amendment_id, criterion_id)
	)`)

	h.exec(`INSERT INTO request_rewrite_calls(call_id, item_id, caller, flaws_json, evidence, status, design_run_id, amendment_id, created_at, answered_at)
		VALUES ('call-1','item-am-1','worker','["F2"]','ev1','amended','run-design-1','amend-1','2026-12-01T10:00:00Z','2026-12-01T10:01:00Z')`)
	h.exec(`INSERT INTO request_rewrite_calls(call_id, item_id, caller, flaws_json, evidence, status, design_run_id, amendment_id, created_at, answered_at)
		VALUES ('call-2','item-am-1','operator','["F3"]','ev2','amended','run-design-2','amend-2','2026-12-01T10:02:00Z','2026-12-01T10:03:00Z')`)
	h.exec(`INSERT INTO request_rewrite_calls(call_id, item_id, caller, flaws_json, evidence, status, design_run_id, no_change_reason, created_at, answered_at)
		VALUES ('call-3','item-am-1','verifier','["F2"]','ev3','no-change','run-design-3','request is clear as written','2026-12-01T10:04:00Z','2026-12-01T10:05:00Z')`)

	h.exec(`INSERT INTO request_amendments(amendment_id, item_id, seq, design_run_id, call_ids_json, statement_json, content_hash, created_at)
		VALUES ('amend-1','item-am-1',1,'run-design-1','["call-1"]','{"reasons":[{"flaw":"F2","evidence":"ev1"}],"readings":[{"quote":"q1","reading":"r1"}],"scope":["s1"]}','h1','2026-12-01T10:01:00Z')`)
	h.exec(`INSERT INTO request_amendments(amendment_id, item_id, seq, design_run_id, call_ids_json, statement_json, content_hash, created_at)
		VALUES ('amend-2','item-am-1',2,'run-design-2','["call-2"]','{"reasons":[{"flaw":"F3","evidence":"ev2"}],"readings":[{"quote":"q2","reading":"r2"}],"scope":["s2"]}','h2','2026-12-01T10:03:00Z')`)
	h.exec(`INSERT INTO request_criterion_replacements(amendment_id, item_id, criterion_id, action, old_text, new_text, reason)
		VALUES ('amend-2','item-am-1','c5','replace','old c5','new c5','F3: tree differs')`)

	status, body, raw := h.get("/api/v1/items/item-am-1")
	if status != http.StatusOK {
		t.Fatalf("status=%d raw=%s", status, raw)
	}
	data := body["data"].(map[string]any)
	ams := data["amendments"].([]any)
	if len(ams) != 2 {
		t.Fatalf("expected 2 amendments, got %d: %s", len(ams), raw)
	}
	first := ams[0].(map[string]any)
	second := ams[1].(map[string]any)
	if first["amendment_id"] != "amend-2" || second["amendment_id"] != "amend-1" {
		t.Fatalf("expected newest-first order [amend-2, amend-1], got [%v, %v]", first["amendment_id"], second["amendment_id"])
	}
	if first["design_run_id"] != "run-design-2" || first["created_at"] != "2026-12-01T10:03:00Z" {
		t.Fatalf("unexpected first amendment metadata: %v", first)
	}
	callers := first["callers"].([]any)
	if len(callers) != 1 || callers[0] != "operator" {
		t.Fatalf("expected caller [operator], got %v", callers)
	}
	reps := first["replaced_criteria"].([]any)
	if len(reps) != 1 {
		t.Fatalf("expected 1 replaced criterion, got %v", reps)
	}
	rep := reps[0].(map[string]any)
	if rep["old_text"] != "old c5" || rep["new_text"] != "new c5" || rep["reason"] != "F3: tree differs" {
		t.Fatalf("unexpected replaced criterion: %v", rep)
	}
	calls := data["rewrite_calls"].([]any)
	if len(calls) != 3 {
		t.Fatalf("expected 3 rewrite_calls, got %d", len(calls))
	}
	nc := calls[2].(map[string]any)
	if nc["status"] != "no-change" || nc["no_change_reason"] != "request is clear as written" {
		t.Fatalf("unexpected no-change call: %v", nc)
	}
}
