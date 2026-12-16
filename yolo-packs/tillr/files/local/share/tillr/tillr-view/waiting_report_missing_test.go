package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/readiness"
	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

func TestWaitingReportMissingClassifyNoDecisionAndOrdinaryHold(t *testing.T) {
	h := newServeHarness(t)
	h.seed(
		item.SeedItem{ItemID: "item-report-missing", Title: "report missing", State: "in-queue"},
		item.SeedItem{ItemID: "item-classify-hold", Title: "classify hold", State: "in-queue"},
		item.SeedItem{ItemID: "item-classify-refusal", Title: "classify refusal", State: "in-queue"},
		item.SeedItem{ItemID: "item-ordinary", Title: "ordinary hold", State: "in-queue"},
	)
	h.exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq,end_cause) VALUES
		('run-rm-1','item-report-missing','lane-a','pi','exited',1000,2000,'[]',10,'normal-exit')`)
	h.exec(`INSERT INTO dispatches(decision_id,item_id,action,reason,dispatched_at) VALUES
		('d-rm','item-report-missing','hold','report-missing',2100),
		('d-cnd','item-classify-hold','hold','classify-no-decision',2200),
		('d-ord','item-ordinary','hold','backend-window',2300)`)
	h.exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES
		(2050,'drain.refusal','run','run-rm-1','{"item_id":"item-report-missing","step":"report-missing","detail":"missing report.md"}'),
		(2060,'drain.refusal','run','run-cnd-1','{"item_id":"item-classify-refusal","step":"classify-no-decision","detail":"cross-package ambiguity"}')`)

	rows, err := readWaiting(context.Background(), h.store, nil)
	if err != nil {
		t.Fatalf("readWaiting: %v", err)
	}
	byID := map[string]waitingRow{}
	for _, r := range rows {
		byID[r.ItemID] = r
	}

	var rendered bytes.Buffer
	if err := printWaiting(&rendered, rows); err != nil {
		t.Fatalf("printWaiting: %v", err)
	}
	table := rendered.String()

	// 1. Positive + negative checks for report-missing hold.
	rm := byID["item-report-missing"]
	if rm.Class != "needs a cause" || rm.Where != "lane" {
		t.Fatalf("report-missing class/where = (%q, %q), want (needs a cause, lane)", rm.Class, rm.Where)
	}
	if rm.HumanPhrase != "Worker finished without writing its summary report" {
		t.Fatalf("report-missing human_phrase = %q", rm.HumanPhrase)
	}
	wantRMWhy := "worker exited without writing its summary report: missing report.md"
	if rm.Why != wantRMWhy {
		t.Fatalf("report-missing why = %q, want %q", rm.Why, wantRMWhy)
	}
	wantRMMover := "drain; authorize a retry: tillr drain retry --item item-report-missing --run run-rm-1; normal exit"
	if rm.Mover != wantRMMover {
		t.Fatalf("report-missing mover = %q, want %q", rm.Mover, wantRMMover)
	}
	for _, forbidden := range []string{"report-missing", "Held for an unrecognized reason", "reason not recorded", "<its latest finished run>"} {
		if strings.Contains(rm.Why, forbidden) {
			t.Errorf("report-missing why %q must not contain %q", rm.Why, forbidden)
		}
	}
	if !strings.Contains(table, wantRMWhy) || !strings.Contains(table, "tillr drain retry --item item-report-missing --run run-rm-1") {
		t.Fatalf("rendered table missing plain-English report-missing explanation or retry command:\n%s", table)
	}

	// 2. Positive + negative checks for classify-no-decision (both hold and refusal-only).
	cndHold := byID["item-classify-hold"]
	if cndHold.Class != "waits on work" || cndHold.Where != "queue" {
		t.Fatalf("classify-no-decision hold class/where = (%q, %q), want (waits on work, queue)", cndHold.Class, cndHold.Where)
	}
	wantCNDWhy := "classification declined to decide; retrying with expanded context"
	if cndHold.Why != wantCNDWhy {
		t.Fatalf("classify-no-decision hold why = %q, want %q", cndHold.Why, wantCNDWhy)
	}
	if cndHold.Mover != "drain; retry classification with expanded context" {
		t.Fatalf("classify-no-decision hold mover = %q", cndHold.Mover)
	}

	cndRefusal := byID["item-classify-refusal"]
	if cndRefusal.Class != "waits on the loop" || cndRefusal.Why != "not yet planned" {
		t.Fatalf("classify-no-decision refusal-only row = %+v, want waits on the loop / not yet planned", cndRefusal)
	}
	for _, row := range []waitingRow{cndHold, cndRefusal} {
		if row.Class == "needs you" {
			t.Errorf("classify-no-decision %s must not be labelled as operator-blocked (needs you)", row.ItemID)
		}
		for _, bad := range []string{"unparseable", "plan-output-unparseable", "operator;", "owner;", "Held for an unrecognized reason"} {
			if strings.Contains(row.Why, bad) || strings.Contains(row.Mover, bad) {
				t.Errorf("classify-no-decision %s leaked %q in row %+v", row.ItemID, bad, row)
			}
		}
	}

	// 3. Ordinary unrelated hold stays intact and unaffected.
	ord := byID["item-ordinary"]
	if ord.Class != "alarm" || ord.Where != "queue" || ord.Why != "backend-window" {
		t.Fatalf("ordinary hold = %+v, want alarm/queue/backend-window", ord)
	}
	for _, unexpected := range []string{"summary report", "classification declined"} {
		if strings.Contains(ord.Why, unexpected) || strings.Contains(ord.Mover, unexpected) {
			t.Errorf("ordinary hold contaminated with %q: %+v", unexpected, ord)
		}
	}

	// Verify HTTP /api/v1/waiting matches.
	status, body, raw := h.get("/api/v1/waiting")
	if status != 200 {
		t.Fatalf("GET /api/v1/waiting %d: %s", status, raw)
	}
	encoded, _ := json.Marshal(body["data"])
	var apiRows []waitingRow
	if err := json.Unmarshal(encoded, &apiRows); err != nil {
		t.Fatalf("unmarshal /api/v1/waiting: %v", err)
	}
	apiByID := map[string]waitingRow{}
	for _, r := range apiRows {
		apiByID[r.ItemID] = r
	}
	if apiByID["item-report-missing"].Why != wantRMWhy || apiByID["item-report-missing"].Mover != wantRMMover {
		t.Fatalf("API report-missing row = %+v", apiByID["item-report-missing"])
	}
	if apiByID["item-classify-hold"].Why != wantCNDWhy || apiByID["item-classify-hold"].Class != "waits on work" {
		t.Fatalf("API classify-no-decision row = %+v", apiByID["item-classify-hold"])
	}
}

func TestWhyPassRecordedRowReportMissingAndClassifyNoDecision(t *testing.T) {
	itRM := storeItem{ItemID: "item-rm", Kind: "task", State: "in-queue"}
	rowRM := whyPassRecordedRow(itRM, 1, readiness.ItemDecision{
		DecisionID: "d-rm",
		Action:     "hold",
		Reason:     "report-missing: missing report.md",
		RunID:      "run-rm-99",
		LaneID:     "lane-a",
		SinceMS:    1700000000000,
	})
	if rowRM.Why != "worker exited without writing its summary report: missing report.md" {
		t.Fatalf("report-missing why = %q", rowRM.Why)
	}
	if rowRM.Mover != "drain; authorize a retry: tillr drain retry --item item-rm --run run-rm-99" {
		t.Fatalf("report-missing mover = %q", rowRM.Mover)
	}
	if rowRM.HumanPhrase != "Worker finished without writing its summary report" {
		t.Fatalf("report-missing human_phrase = %q", rowRM.HumanPhrase)
	}

	rowRMNoRun := whyPassRecordedRow(itRM, 2, readiness.ItemDecision{
		DecisionID: "d-rm-norun",
		Action:     "hold",
		Reason:     "report-missing",
		SinceMS:    1700000000000,
	})
	if rowRMNoRun.Why != "worker exited without writing its summary report" {
		t.Fatalf("report-missing (no detail) why = %q", rowRMNoRun.Why)
	}
	if rowRMNoRun.Mover != "drain; authorize a retry: tillr drain retry --item item-rm --run <its latest finished run>" {
		t.Fatalf("report-missing (no run) mover = %q", rowRMNoRun.Mover)
	}

	itCND := storeItem{ItemID: "item-cnd", Kind: "task", State: "in-queue"}
	rowCND := whyPassRecordedRow(itCND, 3, readiness.ItemDecision{
		DecisionID: "d-cnd",
		Action:     "hold",
		Reason:     "classify-no-decision: cross-package ambiguity",
		SinceMS:    1700000000000,
	})
	if rowCND.Class != "waits on work" || rowCND.Where != "queue" {
		t.Fatalf("classify-no-decision class/where = (%q, %q), want (waits on work, queue)", rowCND.Class, rowCND.Where)
	}
	if rowCND.HumanPhrase != "Classification declined to decide; retrying with expanded context" {
		t.Fatalf("classify-no-decision human_phrase = %q", rowCND.HumanPhrase)
	}
	if rowCND.Why != "classification declined to decide; retrying with expanded context: cross-package ambiguity" {
		t.Fatalf("classify-no-decision why = %q", rowCND.Why)
	}
	if rowCND.Mover != "drain; retry classification with expanded context" {
		t.Fatalf("classify-no-decision mover = %q", rowCND.Mover)
	}
	if rowCND.Class == "needs you" || strings.Contains(rowCND.Why, "unparseable") {
		t.Fatalf("classify-no-decision leaked operator/unparseable framing: %+v", rowCND)
	}
}
