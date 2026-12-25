package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func setNonLandingDefinition(t *testing.T, storePath string) {
	t.Helper()
	raw := []byte(`{
		"definition": "findings",
		"version": 1,
		"states": ["not-started", "in-queue", "blocked", "closed", "landed", "confirmed", "rejected"],
		"ready": "in-queue",
		"blocked": "blocked",
		"closed": "closed",
		"finished": ["landed", "confirmed", "rejected"],
		"transitions": [
			{"from": "not-started", "to": "in-queue"},
			{"from": "in-queue", "to": "blocked"},
			{"from": "in-queue", "to": "closed"},
			{"from": "in-queue", "to": "confirmed"},
			{"from": "in-queue", "to": "rejected"},
			{"from": "blocked", "to": "in-queue"},
			{"from": "blocked", "to": "closed"},
			{"from": "closed", "to": "in-queue"}
		],
		"prerequisites": [],
		"completes": "hook",
		"retention": "keep",
		"brief_template": "",
		"hooks": {"argv": ["/bin/true"], "names": ["complete-item"]}
	}`)
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := definition.Set(context.Background(), s, raw); err != nil {
		t.Fatal(err)
	}
}

func TestCharterFinishedStateProjectsAsFinishedOnItemPage(t *testing.T) {
	h := newServeHarness(t)
	// The alternate definition's states are not edges in the stock item machine.
	h.exec(`DROP TRIGGER items_sm_update; UPDATE items SET state = 'confirmed' WHERE item_id = 'item-seed-02'`)
	h.exec(`UPDATE items SET state = 'rejected' WHERE item_id = 'item-seed-06'`)
	setNonLandingDefinition(t, h.store)

	for _, tc := range []struct {
		id, rawState string
	}{
		{"item-seed-06", "rejected"},
		{"item-seed-02", "confirmed"},
	} {
		status, body, raw := h.get("/api/v1/items/" + tc.id)
		if status != 200 {
			t.Fatalf("GET %s: %d %s", tc.id, status, raw)
		}
		proj := body["data"].(map[string]any)["item"].(map[string]any)["projected_state"].(map[string]any)
		if proj["state"] != "finished" || proj["raw_state"] != tc.rawState {
			t.Fatalf("%s projected_state = %v, want state=finished raw_state=%s", tc.id, proj, tc.rawState)
		}
	}

	status, snap, raw := h.get("/api/v1/snapshot")
	if status != 200 {
		t.Fatalf("GET snapshot: %d %s", status, raw)
	}
	for _, entry := range snap["data"].(map[string]any)["items"].([]any) {
		row := entry.(map[string]any)
		if row["item_id"] == "item-seed-02" {
			p := row["projected_state"].(map[string]any)
			if p["state"] != "finished" || p["raw_state"] != "confirmed" {
				t.Fatalf("snapshot projected_state = %v, want state=finished raw_state=confirmed", p)
			}
		}
	}
}

func TestCommandNotApplicableSpendNotCountedUnrecorded(t *testing.T) {
	h := newServeHarness(t)
	perfExec(t, h, `DELETE FROM runs`)
	perfExec(t, h, `INSERT INTO events(seq,ts,kind,object_type,object_id,payload) VALUES
		(50, 2000, 'run.finish', 'run', 'run-cmd-1', '{"run_id":"run-cmd-1","item_id":"item-seed-02","lane_id":"lane-a","backend":"command","state":"exited","exit_code":0,"spend_status":"not-applicable"}')`)
	perfExec(t, h, `INSERT INTO runs(run_id,item_id,lane_id,backend,state,exit_code,started_at,finished_at,artifact_refs,usage_tokens,usage_cost_usd,event_seq) VALUES
		('run-cmd-1','item-seed-02','lane-a','command','exited',0,1500,2000,'[]',NULL,NULL,50)`)

	status, body, raw := h.get("/api/v1/items/item-seed-02")
	if status != 200 {
		t.Fatalf("GET item: %d %s", status, raw)
	}
	usage := body["data"].(map[string]any)["usage"].(map[string]any)
	if usage["unrecorded_runs"] != float64(0) || usage["lower_bound"] != false {
		t.Fatalf("item usage = %v, want unrecorded_runs=0 lower_bound=false", usage)
	}

	status, snap, raw := h.get("/api/v1/snapshot")
	if status != 200 {
		t.Fatalf("GET snapshot: %d %s", status, raw)
	}
	drain := snap["data"].(map[string]any)["drain_summary"].(map[string]any)
	if drain["unreported_runs"] != float64(0) {
		t.Fatalf("snapshot drain_summary = %v, want unreported_runs=0", drain)
	}
}

func TestViewStatusOnNonLandingStoreReportsNoGitFault(t *testing.T) {
	h := newServeHarness(t)
	setNonLandingDefinition(t, h.store)
	plainDir := t.TempDir()

	env, code := statusFace([]string{"--store", h.store, "--root", plainDir})
	if code != record.ExitOK {
		t.Fatalf("statusFace exit = %d, want %d", code, record.ExitOK)
	}
	var payload statusPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.HeavyFault != "" {
		t.Fatalf("heavy_fault = %q, want empty on non-landing store", payload.HeavyFault)
	}
	if payload.Heavy != nil {
		t.Fatalf("heavy = %+v, want nil on non-landing store", payload.Heavy)
	}
}

func TestCommandRunWithoutWorkflowNotDrawnAsAgentNode(t *testing.T) {
	h := newServeHarness(t)
	h.exec(`DELETE FROM runs WHERE item_id = 'item-seed-02'`)
	h.exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,exit_code,started_at,finished_at,artifact_refs,event_seq) VALUES
		('run-item-seed-02-a1','item-seed-02','lane-a','command','exited',0,1500,2000,'[]',0)`)

	status, _, raw := h.get("/api/v1/items/item-seed-02")
	if status != 200 {
		t.Fatalf("GET item: %d %s", status, raw)
	}
	var body struct {
		Data struct {
			GraphAttempts []itemGraphAttempt `json:"graph_attempts"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data.GraphAttempts) != 1 || len(body.Data.GraphAttempts[0].Nodes) != 1 {
		t.Fatalf("graph_attempts = %+v, want 1 attempt with 1 node", body.Data.GraphAttempts)
	}
	node := body.Data.GraphAttempts[0].Nodes[0]
	if node.Kind == "agent" || node.Kind != "command" {
		t.Fatalf("node.Kind = %q, want %q", node.Kind, "command")
	}
}

func TestNonLandingCompletesAndFinishedByState(t *testing.T) {
	h := newServeHarness(t)
	// The alternate definition's states are not edges in the stock item machine.
	h.exec(`DROP TRIGGER items_sm_update; UPDATE items SET state = 'confirmed' WHERE item_id = 'item-seed-02'`)
	h.exec(`UPDATE items SET state = 'rejected' WHERE item_id = 'item-seed-06'`)
	// Ensure no items are in 'landed' so its finished_by_state count must be zero-seeded.
	h.exec(`UPDATE items SET state = 'in-queue' WHERE state = 'landed'`)
	setNonLandingDefinition(t, h.store)
	plainDir := t.TempDir()

	// 1. view.status includes completes="hook" and zero-seeded finished_by_state.
	env, code := statusFace([]string{"--store", h.store, "--root", plainDir})
	if code != record.ExitOK {
		t.Fatalf("statusFace exit = %d, want %d", code, record.ExitOK)
	}
	var payload statusPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatalf("unmarshal status payload: %v", err)
	}
	if payload.Completes != "hook" {
		t.Fatalf("view.status completes = %q, want %q", payload.Completes, "hook")
	}
	wantCounts := map[string]int{"landed": 0, "confirmed": 1, "rejected": 1}
	for state, want := range wantCounts {
		got, ok := payload.FinishedByState[state]
		if !ok || got != want {
			t.Fatalf("view.status finished_by_state[%q] = %d (present=%v), want %d; full=%v", state, got, ok, want, payload.FinishedByState)
		}
	}
	if len(payload.FinishedByState) != len(wantCounts) {
		t.Fatalf("view.status finished_by_state = %v, want %v", payload.FinishedByState, wantCounts)
	}

	// 2. GET /api/v1/snapshot includes completes="hook" and zero-seeded finished_by_state.
	status, _, raw := h.get("/api/v1/snapshot")
	if status != 200 {
		t.Fatalf("GET /api/v1/snapshot: %d %s", status, raw)
	}
	var snapResp struct {
		Data struct {
			Completes       string         `json:"completes"`
			FinishedByState map[string]int `json:"finished_by_state"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &snapResp); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if snapResp.Data.Completes != "hook" {
		t.Fatalf("snapshot completes = %q, want %q", snapResp.Data.Completes, "hook")
	}
	for state, want := range wantCounts {
		got, ok := snapResp.Data.FinishedByState[state]
		if !ok || got != want {
			t.Fatalf("snapshot finished_by_state[%q] = %d (present=%v), want %d; full=%v", state, got, ok, want, snapResp.Data.FinishedByState)
		}
	}
	if len(snapResp.Data.FinishedByState) != len(wantCounts) {
		t.Fatalf("snapshot finished_by_state = %v, want %v", snapResp.Data.FinishedByState, wantCounts)
	}

	// 3. GET /api/v1/landings returns 200 with an empty list on non-landing stores.
	status, _, raw = h.get("/api/v1/landings")
	if status != 200 {
		t.Fatalf("GET /api/v1/landings: %d %s", status, raw)
	}
	var landingsResp struct {
		Data struct {
			Rows []any `json:"rows"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &landingsResp); err != nil {
		t.Fatalf("unmarshal landings: %v", err)
	}
	if landingsResp.Data.Rows == nil || len(landingsResp.Data.Rows) != 0 {
		t.Fatalf("landings rows = %#v, want empty non-nil slice", landingsResp.Data.Rows)
	}
}

func TestLandingCompletesAndFinishedByState(t *testing.T) {
	h := newServeHarness(t)
	// Default harness uses the default landing charter (completes: "landing", finished: ["landed"]).
	h.exec(`UPDATE items SET state = 'in-queue' WHERE state = 'landed'`)

	env, code := statusFace([]string{"--store", h.store, "--root", t.TempDir()})
	if code != record.ExitOK {
		t.Fatalf("statusFace exit = %d, want %d", code, record.ExitOK)
	}
	var payload statusPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatalf("unmarshal status payload: %v", err)
	}
	if payload.Completes != "landing" {
		t.Fatalf("view.status completes = %q, want %q", payload.Completes, "landing")
	}
	if got, ok := payload.FinishedByState["landed"]; !ok || got != 0 {
		t.Fatalf("view.status finished_by_state = %v, want landed=0", payload.FinishedByState)
	}

	status, _, raw := h.get("/api/v1/snapshot")
	if status != 200 {
		t.Fatalf("GET /api/v1/snapshot: %d %s", status, raw)
	}
	var snapResp struct {
		Data struct {
			Completes       string         `json:"completes"`
			FinishedByState map[string]int `json:"finished_by_state"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &snapResp); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if snapResp.Data.Completes != "landing" {
		t.Fatalf("snapshot completes = %q, want %q", snapResp.Data.Completes, "landing")
	}
	if got, ok := snapResp.Data.FinishedByState["landed"]; !ok || got != 0 {
		t.Fatalf("snapshot finished_by_state = %v, want landed=0", snapResp.Data.FinishedByState)
	}
}

func TestStatusCharterGitLeanAndDefault(t *testing.T) {
	// 1. Default-charter store emits its default charter name in JSON and omits charter from human header.
	hDefault := newServeHarness(t)
	var asText bool
	envDefault, code := statusFaceFormat([]string{"--store", hDefault.store, "--root", t.TempDir(), "--json"}, &asText)
	if code != record.ExitOK || asText {
		t.Fatalf("default statusFaceFormat(--json) = (%d, asText=%v), want (0, false)", code, asText)
	}
	var rawDefault map[string]any
	if err := json.Unmarshal(envDefault.Payload, &rawDefault); err != nil {
		t.Fatalf("unmarshal default payload: %v", err)
	}
	if rawDefault["charter"] != definition.GitLeanName {
		t.Fatalf("default status --json charter = %v, want %q", rawDefault["charter"], definition.GitLeanName)
	}
	var pDefault statusPayload
	if err := json.Unmarshal(envDefault.Payload, &pDefault); err != nil {
		t.Fatalf("unmarshal default statusPayload: %v", err)
	}
	if text := statusText(pDefault); strings.Contains(text, "charter:") {
		t.Fatalf("default statusText unexpectedly contains charter header:\n%s", text)
	}

	// 2. git-lean store emits "charter": "git-lean" in --json and shows "charter: git-lean" in human output.
	hLean := newServeHarness(t)
	s, err := store.Open(context.Background(), hLean.store, true)
	if err != nil {
		t.Fatal(err)
	}
	gitLeanRaw := []byte(`{
		"definition": "git-lean",
		"version": 1,
		"states": ["not-started", "blocked", "in-queue", "landed", "resolved-elsewhere", "closed"],
		"ready": "in-queue",
		"blocked": "blocked",
		"closed": "closed",
		"finished": ["landed", "resolved-elsewhere", "closed"],
		"transitions": [
			{"from": "not-started", "to": "in-queue"},
			{"from": "in-queue", "to": "landed"},
			{"from": "in-queue", "to": "blocked"},
			{"from": "in-queue", "to": "closed"},
			{"from": "blocked", "to": "in-queue"}
		],
		"prerequisites": [],
		"completes": "landing",
		"retention": "keep",
		"brief_template": "",
		"hooks": null
	}`)
	if _, err := definition.Set(context.Background(), s, gitLeanRaw); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	plainDir := t.TempDir()
	envJSON, code := statusFaceFormat([]string{"--store", hLean.store, "--root", plainDir, "--json"}, &asText)
	if code != record.ExitOK || asText {
		t.Fatalf("git-lean statusFaceFormat(--json) = (%d, asText=%v), want (0, false)", code, asText)
	}
	var rawLean map[string]any
	if err := json.Unmarshal(envJSON.Payload, &rawLean); err != nil {
		t.Fatalf("unmarshal git-lean payload: %v", err)
	}
	if rawLean["charter"] != "git-lean" {
		t.Fatalf("git-lean status --json charter = %v, want %q", rawLean["charter"], "git-lean")
	}

	envText, code := statusFaceFormat([]string{"--store", hLean.store, "--root", plainDir, "--text"}, &asText)
	if code != record.ExitOK || !asText {
		t.Fatalf("git-lean statusFaceFormat(--text) = (%d, asText=%v), want (0, true)", code, asText)
	}
	var pLean statusPayload
	if err := json.Unmarshal(envText.Payload, &pLean); err != nil {
		t.Fatalf("unmarshal git-lean statusPayload: %v", err)
	}
	if text := statusText(pLean); !strings.Contains(text, "charter: git-lean\n") {
		t.Fatalf("git-lean human status output missing %q:\n%s", "charter: git-lean", text)
	}
}

func TestSnapshotCharterGitLeanAndDefault(t *testing.T) {
	// 1. Default-charter store returns HTTP 200 with the default charter name.
	hDefault := newServeHarness(t)
	status, _, rawDefault := hDefault.get("/api/v1/snapshot")
	if status != http.StatusOK {
		t.Fatalf("default GET /api/v1/snapshot = %d: %s", status, rawDefault)
	}
	var respDefault struct {
		Data struct {
			Charter string `json:"charter"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawDefault, &respDefault); err != nil {
		t.Fatalf("unmarshal default snapshot: %v", err)
	}
	if respDefault.Data.Charter != definition.GitLeanName {
		t.Fatalf("default snapshot charter = %q, want %q", respDefault.Data.Charter, definition.GitLeanName)
	}

	// 2. git-lean store initialized with config/tillr/charters/git-lean/definition.json returns HTTP 200 with "charter": "git-lean".
	hLean := newServeHarness(t)
	gitLeanRaw, err := os.ReadFile(filepath.Join("..", "..", "config", "tillr", "charters", "git-lean", "definition.json"))
	if err != nil {
		t.Fatalf("read git-lean definition.json: %v", err)
	}
	s, err := store.Open(context.Background(), hLean.store, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), s, gitLeanRaw); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	status, _, rawLean := hLean.get("/api/v1/snapshot")
	if status != http.StatusOK {
		t.Fatalf("git-lean GET /api/v1/snapshot = %d: %s", status, rawLean)
	}
	var respLean struct {
		Data struct {
			Charter string `json:"charter"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawLean, &respLean); err != nil {
		t.Fatalf("unmarshal git-lean snapshot: %v", err)
	}
	if respLean.Data.Charter != "git-lean" {
		t.Fatalf("git-lean snapshot charter = %q, want %q", respLean.Data.Charter, "git-lean")
	}
}
