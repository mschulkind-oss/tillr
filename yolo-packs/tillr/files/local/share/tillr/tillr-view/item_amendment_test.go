package main

import (
	"net/http"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

func TestItemRouteCarriesAmendmentsNewestFirstAndNoChangeCalls(t *testing.T) {
	h := newServeHarness(t)
	h.seed(item.SeedItem{ItemID: "item-am-1", Title: "Amend test", State: "in-queue"})
	h.exec(`CREATE TABLE IF NOT EXISTS request_rewrite_calls (
		call_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, caller TEXT NOT NULL, flaws_json TEXT NOT NULL,
		evidence TEXT NOT NULL, status TEXT NOT NULL, design_run_id TEXT NOT NULL DEFAULT '',
		amendment_id TEXT NOT NULL DEFAULT '', no_change_reason TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL, answered_at TEXT NOT NULL DEFAULT ''
	)`)
	h.exec(`CREATE TABLE IF NOT EXISTS request_amendments (
		amendment_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, seq INTEGER NOT NULL, design_run_id TEXT NOT NULL,
		call_ids_json TEXT NOT NULL, statement_json TEXT NOT NULL, content_hash TEXT NOT NULL, created_at TEXT NOT NULL
	)`)
	h.exec(`CREATE TABLE IF NOT EXISTS request_criterion_replacements (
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

func TestItemRouteCarriesDeferralsOriginNeedsOwnerAndGaps(t *testing.T) {
	h := newServeHarness(t)
	h.seed(
		item.SeedItem{ItemID: "item-orig", Title: "Origin", State: "landed"},
		item.SeedItem{ItemID: "item-f1", Title: "Followup 1", State: "landed"},
		item.SeedItem{ItemID: "item-f2", Title: "Followup 2", State: "closed"},
	)
	h.exec(`CREATE TABLE IF NOT EXISTS request_amendments (
		amendment_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, seq INTEGER NOT NULL, design_run_id TEXT NOT NULL,
		call_ids_json TEXT NOT NULL, statement_json TEXT NOT NULL, content_hash TEXT NOT NULL, created_at TEXT NOT NULL
	)`)
	h.exec(`CREATE TABLE IF NOT EXISTS request_amendment_deferrals (
		amendment_id TEXT NOT NULL, item_id TEXT NOT NULL, label TEXT NOT NULL,
		is_remaining INTEGER NOT NULL DEFAULT 0, case_text TEXT NOT NULL, followup_id TEXT NOT NULL,
		existing INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (amendment_id, label)
	)`)
	h.exec(`CREATE TABLE IF NOT EXISTS request_deferred_releases (
		followup_id TEXT PRIMARY KEY, owner_words TEXT NOT NULL, released_by TEXT NOT NULL, released_at TEXT NOT NULL
	)`)
	h.exec(`CREATE TABLE IF NOT EXISTS request_amendment_gaps (
		gap_id TEXT PRIMARY KEY, amendment_id TEXT NOT NULL, item_id TEXT NOT NULL,
		followup_id TEXT NOT NULL, followup_label TEXT NOT NULL, case_text TEXT NOT NULL,
		evidence TEXT NOT NULL, evaluated_head TEXT NOT NULL, actor TEXT NOT NULL, recorded_at INTEGER NOT NULL
	)`)
	h.exec(`INSERT INTO request_amendments(amendment_id, item_id, seq, design_run_id, call_ids_json, statement_json, content_hash, created_at)
		VALUES ('amend-1','item-orig',1,'run-1','[]','{"reasons":[{"flaw":"F4","evidence":"ev"}]}','h1','2026-12-01T10:00:00Z')`)
	h.exec(`INSERT INTO request_amendment_deferrals(amendment_id, item_id, label, is_remaining, case_text, followup_id, existing)
		VALUES ('amend-1','item-orig','edge-a',0,'Handle edge A','item-f1',0),('amend-1','item-orig','remaining',1,'Handle remaining','item-f2',0)`)
	h.exec(`INSERT INTO request_amendment_gaps(gap_id, amendment_id, item_id, followup_id, followup_label, case_text, evidence, evaluated_head, actor, recorded_at)
		VALUES ('agap-1','amend-1','item-orig','item-f2','remaining','Remaining gap','["diff:candidate.diff"]','deadbeef','eval-1',100)`)

	status, body, raw := h.get("/api/v1/items/item-orig")
	if status != http.StatusOK {
		t.Fatalf("status=%d raw=%s", status, raw)
	}
	data := body["data"].(map[string]any)
	sum := data["deferral_summary"].(map[string]any)
	if sum["summary"] != "landed; 1 of 2 deferred cases landed" || sum["needs_owner"] != true {
		t.Fatalf("deferral_summary = %v", sum)
	}

	status, body, raw = h.get("/api/v1/items/item-f2")
	if status != http.StatusOK {
		t.Fatalf("status=%d raw=%s", status, raw)
	}
	f2 := body["data"].(map[string]any)
	orig := f2["deferred_from"].(map[string]any)
	if orig["origin_item_id"] != "item-orig" || orig["case_text"] != "Handle remaining" || orig["needs_owner"] != true {
		t.Fatalf("deferred_from = %v", orig)
	}
	gaps := f2["amendment_gaps"].([]any)
	if len(gaps) != 1 {
		t.Fatalf("amendment_gaps = %v", gaps)
	}
}

func TestItemRouteCarriesLeftUndoneListsAndAnswers(t *testing.T) {
	h := newServeHarness(t)
	h.seed(item.SeedItem{ItemID: "item-lu-1", Title: "Left undone test", State: "in-queue"})
	h.exec(`CREATE TABLE IF NOT EXISTS request_left_undone (
		entry_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL, head_sha TEXT NOT NULL,
		seq INTEGER NOT NULL, quote TEXT NOT NULL DEFAULT '', criterion_id TEXT NOT NULL DEFAULT '',
		reason TEXT NOT NULL, evidence TEXT NOT NULL, status TEXT NOT NULL,
		design_run_id TEXT NOT NULL DEFAULT '', amendment_id TEXT NOT NULL DEFAULT '',
		answer_note TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, answered_at TEXT NOT NULL DEFAULT ''
	)`)
	h.exec(`INSERT INTO request_left_undone(entry_id, item_id, run_id, head_sha, seq, quote, criterion_id, reason, evidence, status, design_run_id, amendment_id, answer_note, created_at, answered_at)
		VALUES ('lu-1','item-lu-1','run-w1','abc123',1,'Mark slice built.','','other-seat','only design marks slices built','stands','run-d1','amend-1','F1 accepted','2026-12-01T10:00:00Z','2026-12-01T10:01:00Z')`)

	status, body, raw := h.get("/api/v1/items/item-lu-1")
	if status != http.StatusOK {
		t.Fatalf("status=%d raw=%s", status, raw)
	}
	data := body["data"].(map[string]any)
	lus := data["left_undone"].([]any)
	if len(lus) != 1 {
		t.Fatalf("expected 1 left_undone entry, got %d: %s", len(lus), raw)
	}
	lu := lus[0].(map[string]any)
	if lu["entry_id"] != "lu-1" || lu["status"] != "stands" || lu["amendment_id"] != "amend-1" || lu["answer_note"] != "F1 accepted" {
		t.Fatalf("unexpected left_undone entry: %v", lu)
	}
}

func TestItemRouteCarriesFilingRead(t *testing.T) {
	h := newServeHarness(t)
	h.seed(item.SeedItem{ItemID: "item-fr-1", Title: "Filing read test", State: "in-queue"})
	h.exec(`CREATE TABLE IF NOT EXISTS request_filing_reads (
		item_id TEXT PRIMARY KEY, run_id TEXT NOT NULL, clean INTEGER NOT NULL,
		call_id TEXT NOT NULL DEFAULT '', read_at TEXT NOT NULL
	)`)
	h.exec(`INSERT INTO request_filing_reads(item_id, run_id, clean, call_id, read_at)
		VALUES ('item-fr-1','run-fr-1',1,'','2026-12-03T00:00:00Z')`)

	status, body, raw := h.get("/api/v1/items/item-fr-1")
	if status != http.StatusOK {
		t.Fatalf("status=%d raw=%s", status, raw)
	}
	data := body["data"].(map[string]any)
	fr, ok := data["filing_read"].(map[string]any)
	if !ok || fr["run_id"] != "run-fr-1" || fr["clean"] != true {
		t.Fatalf("unexpected filing_read: %v (%s)", data["filing_read"], raw)
	}
}
