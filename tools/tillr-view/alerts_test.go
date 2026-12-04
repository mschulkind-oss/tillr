package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func runAlertsCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	origOut, origErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	os.Stdout, os.Stderr = outW, errW
	code := run(append([]string{"alerts"}, args...))
	outW.Close()
	errW.Close()
	os.Stdout, os.Stderr = origOut, origErr
	var outBuf, errBuf bytes.Buffer
	_, _ = io.Copy(&outBuf, outR)
	_, _ = io.Copy(&errBuf, errR)
	outR.Close()
	errR.Close()
	return code, outBuf.String(), errBuf.String()
}

func startAlertsServer(t *testing.T, storePath string, now time.Time) (*server, *httptest.Server) {
	t.Helper()
	dir := filepath.Dir(storePath)
	srv := newServer(context.Background(), storePath, filepath.Join(dir, "loop"), filepath.Join(dir, "lanes"), "", dir, "", []string{"false"})
	srv.now = func() time.Time { return now }
	ts := httptest.NewServer(srv.routes())
	t.Cleanup(func() {
		ts.Close()
		srv.close()
	})
	return srv, ts
}

func TestAlertsEmptyStoreSafe(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")

	st, err := store.Open(context.Background(), dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.Close()

	schema, err := os.ReadFile(filepath.Join("testdata", "serve-fixture.sql"))
	if err != nil {
		t.Fatalf("read serve-fixture.sql: %v", err)
	}
	// Remove watch alert tables to simulate a store that has never run watch.
	rawDB, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := rawDB.Exec(string(schema)); err != nil {
		rawDB.Close()
		t.Fatalf("apply fixture schema: %v", err)
	}
	seedItems(t, rawDB, item.SeedItem{ItemID: "item-empty", Title: "Empty store item", State: "in-queue", AllowedPaths: []string{}, UpdatedAt: 1000})
	for _, stmt := range []string{
		`DROP TABLE IF EXISTS alert_item_links`,
		`DROP TABLE IF EXISTS watch_silences`,
		`DROP TABLE IF EXISTS alert_episodes`,
	} {
		if _, err := rawDB.Exec(stmt); err != nil {
			rawDB.Close()
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
	rawDB.Close()

	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

	// CLI --json on store without alert_episodes
	code, out, errOut := runAlertsCLI(t, "--store", dbPath, "--now", now.Format(time.RFC3339), "--json")
	if code != record.ExitOK {
		t.Fatalf("CLI --json exited %d, want 0 (stderr: %s)", code, errOut)
	}
	var cliData alertsData
	if err := json.Unmarshal([]byte(out), &cliData); err != nil {
		t.Fatalf("unmarshal CLI alerts: %v (out=%q)", err, out)
	}
	if !cliData.Absent {
		t.Fatalf("CLI Absent = false, want true")
	}
	if cliData.Episodes == nil || len(cliData.Episodes) != 0 {
		t.Fatalf("CLI Episodes = %#v, want non-nil empty slice", cliData.Episodes)
	}
	if cliData.ActiveSilences == nil || len(cliData.ActiveSilences) != 0 {
		t.Fatalf("CLI ActiveSilences = %#v, want non-nil empty slice", cliData.ActiveSilences)
	}

	// CLI text on store without alert_episodes
	code, textOut, errOut := runAlertsCLI(t, "--store", dbPath)
	if code != record.ExitOK {
		t.Fatalf("CLI text exited %d, want 0 (stderr: %s)", code, errOut)
	}
	if !strings.Contains(textOut, "no alert_episodes table") {
		t.Fatalf("CLI text = %q, want absent notice", textOut)
	}

	// CLI --alert on missing alert exits 1
	code, _, errOut = runAlertsCLI(t, "--store", dbPath, "--alert", "alert-missing")
	if code != record.ExitNegative {
		t.Fatalf("CLI --alert missing exited %d, want %d (stderr: %s)", code, record.ExitNegative, errOut)
	}

	// HTTP routes on store without alert_episodes
	_, ts := startAlertsServer(t, dbPath, now)

	resp, err := http.Get(ts.URL + "/api/v1/alerts")
	if err != nil {
		t.Fatalf("GET /api/v1/alerts: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/alerts status = %d, want 200", resp.StatusCode)
	}
	var httpLedger struct {
		Data alertsData `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&httpLedger); err != nil {
		t.Fatalf("decode /api/v1/alerts: %v", err)
	}
	if !reflect.DeepEqual(cliData, httpLedger.Data) {
		t.Fatalf("CLI and HTTP alertsData differ:\nCLI:  %+v\nHTTP: %+v", cliData, httpLedger.Data)
	}

	// GET /api/v1/alerts/{id} returns 404 alert-not-found
	resp404, err := http.Get(ts.URL + "/api/v1/alerts/alert-missing")
	if err != nil {
		t.Fatalf("GET /api/v1/alerts/alert-missing: %v", err)
	}
	defer resp404.Body.Close()
	if resp404.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /api/v1/alerts/alert-missing status = %d, want 404", resp404.StatusCode)
	}
	var errBody struct {
		Error apiErrorBody `json:"error"`
	}
	if err := json.NewDecoder(resp404.Body).Decode(&errBody); err != nil {
		t.Fatalf("decode 404 body: %v", err)
	}
	if errBody.Error.Code != codeAlertNotFound {
		t.Fatalf("error.code = %q, want %q", errBody.Error.Code, codeAlertNotFound)
	}

	// GET /api/v1/items/{id} is safe and returns empty linked_alerts
	respItem, err := http.Get(ts.URL + "/api/v1/items/item-empty")
	if err != nil {
		t.Fatalf("GET /api/v1/items/item-empty: %v", err)
	}
	defer respItem.Body.Close()
	if respItem.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/items/item-empty status = %d, want 200", respItem.StatusCode)
	}
	var itemResp struct {
		Data struct {
			LinkedAlerts []watch.LinkedAlert `json:"linked_alerts"`
		} `json:"data"`
	}
	if err := json.NewDecoder(respItem.Body).Decode(&itemResp); err != nil {
		t.Fatalf("decode /api/v1/items/item-empty: %v", err)
	}
	if itemResp.Data.LinkedAlerts == nil || len(itemResp.Data.LinkedAlerts) != 0 {
		t.Fatalf("linked_alerts = %#v, want non-nil empty slice", itemResp.Data.LinkedAlerts)
	}
}

func TestAlertsCLIAndHTTPParity(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")

	st, err := store.Open(context.Background(), dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.Close()

	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	baseMS := now.Add(-20 * time.Minute).UnixMilli()
	untilMS := now.Add(2 * time.Hour).UnixMilli()

	schema, err := os.ReadFile(filepath.Join("testdata", "serve-fixture.sql"))
	if err != nil {
		t.Fatalf("read serve-fixture.sql: %v", err)
	}
	rawDB, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer rawDB.Close()
	if _, err := rawDB.Exec(string(schema)); err != nil {
		t.Fatalf("apply fixture schema: %v", err)
	}

	seedItems(t, rawDB,
		item.SeedItem{ItemID: "item-fix-1", Title: "Fix flaky gate check", State: "in-queue", AllowedPaths: []string{}, UpdatedAt: baseMS},
		item.SeedItem{ItemID: "item-sil-2", Title: "Track silenced package", State: "landed", AllowedPaths: []string{}, UpdatedAt: baseMS},
	)
	stmts := []struct {
		q    string
		args []any
	}{
		// Episode 1: resolved, settled, with multiple transitions including unrecorded actors
		{
			`INSERT INTO alert_episodes (
				alert_id, rule_id, subject_key, episode_num, state, settlement_state, severity,
				condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at,
				observation_count, resolved_seq, resolved_at, resolved_reason,
				variables_json, outcome, item_link_kind, tracking_item_id,
				investigated_by, investigated_at, investigation_cause, investigation_evidence,
				settled_by, settled_at, settled_seq, bundle_json
			) VALUES (
				'alert-ep1', 'fast-gate-run-slow', 'go-build', 1, 'resolved', 'settled', 'high',
				'fp-1', 1, ?, 3, ?, 3, 7, ?, 'manual',
				'{"slowest_check":"go-build"}', 'fix-fault', 'filed', 'item-fix-1',
				'operator-session', ?, 'cold build cache', 'seq 1..3',
				'operator-session', ?, 6, '{"count":3}'
			)`,
			[]any{baseMS, baseMS + 60_000, baseMS + 180_000, baseMS + 120_000, baseMS + 150_000},
		},
		// Episode 2: same rule+subject (related episode), open and uninvestigated
		{
			`INSERT INTO alert_episodes (
				alert_id, rule_id, subject_key, episode_num, state, settlement_state, severity,
				condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at,
				observation_count, variables_json, bundle_json
			) VALUES (
				'alert-ep2', 'fast-gate-run-slow', 'go-build', 2, 'open', 'uninvestigated', 'high',
				'fp-2', 8, ?, 8, ?, 1, '{"slowest_check":"go-build"}', '{"count":1}'
			)`,
			[]any{baseMS + 300_000, baseMS + 300_000},
		},
		// Episode 3: silenced under active silence
		{
			`INSERT INTO alert_episodes (
				alert_id, rule_id, subject_key, episode_num, state, settlement_state, severity,
				condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at,
				observation_count, variables_json, outcome, tracking_item_id, silence_id,
				settled_by, settled_at, bundle_json
			) VALUES (
				'alert-ep3', 'pkg-red', 'tools/flaky', 1, 'silenced', 'settled', 'medium',
				'fp-3', 9, ?, 9, ?, 2, '{"package":"tools/flaky"}', 'silence', 'item-sil-2', 'sil-1',
				'operator-session', ?, '{}'
			)`,
			[]any{baseMS + 360_000, baseMS + 360_000, baseMS + 370_000},
		},
		// Active silence
		{
			`INSERT INTO watch_silences (
				silence_id, rule_id, vars_json, tracking_item_id, created_by, created_at,
				reason, investigation_cause, investigation_evidence, source_alert_id, silence_until_ms
			) VALUES (
				'sil-1', 'pkg-red', '{"package":"tools/flaky"}', 'item-sil-2', 'operator-session', ?,
				'known flake while fix lands', 'race in test', 'run-9 log', 'alert-ep3', ?
			)`,
			[]any{baseMS + 370_000, untilMS},
		},
		// Alert-item links
		{
			`INSERT INTO alert_item_links (alert_id, item_id, relation, linked_at, linked_by, note, event_seq)
			 VALUES ('alert-ep1', 'item-fix-1', 'fix-fault', ?, 'operator-session', 'filed from triage', 5)`,
			[]any{baseMS + 140_000},
		},
		{
			`INSERT INTO alert_item_links (alert_id, item_id, relation, linked_at, linked_by, note, event_seq)
			 VALUES ('alert-ep3', 'item-sil-2', 'silence', ?, 'operator-session', '', 10)`,
			[]any{baseMS + 370_000},
		},
		// Transition events for alert-ep1 (including legacy tracked without actor & manual resolved without actor)
		{
			`INSERT INTO events (seq, ts, kind, object_type, object_id, payload) VALUES (1, ?, 'watch.alert.opened', 'alert', 'alert-ep1', '{"cause":"threshold"}')`,
			[]any{baseMS},
		},
		{
			`INSERT INTO events (seq, ts, kind, object_type, object_id, payload) VALUES (2, ?, 'watch.alert.acknowledged', 'alert', 'alert-ep1', '{"by":"operator-session","note":"looking"}')`,
			[]any{baseMS + 30_000},
		},
		{
			`INSERT INTO events (seq, ts, kind, object_type, object_id, payload) VALUES (3, ?, 'watch.alert.tracked', 'alert', 'alert-ep1', '{"item_id":"item-fix-1"}')`,
			[]any{baseMS + 60_000},
		},
		{
			`INSERT INTO events (seq, ts, kind, object_type, object_id, payload) VALUES (4, ?, 'watch.alert.investigated', 'alert', 'alert-ep1', '{"by":"operator-session","cause":"cold build cache"}')`,
			[]any{baseMS + 120_000},
		},
		{
			`INSERT INTO events (seq, ts, kind, object_type, object_id, payload) VALUES (5, ?, 'watch.alert.item-linked', 'alert', 'alert-ep1', '{"by":"operator-session","item_id":"item-fix-1","relation":"filed"}')`,
			[]any{baseMS + 140_000},
		},
		{
			`INSERT INTO events (seq, ts, kind, object_type, object_id, payload) VALUES (6, ?, 'watch.alert.settled', 'alert', 'alert-ep1', '{"by":"operator-session","outcome":"fix-fault","item_id":"item-fix-1"}')`,
			[]any{baseMS + 150_000},
		},
		{
			`INSERT INTO events (seq, ts, kind, object_type, object_id, payload) VALUES (7, ?, 'watch.alert.resolved', 'alert', 'alert-ep1', '{"reason":"manual"}')`,
			[]any{baseMS + 180_000},
		},
		{
			`INSERT INTO events (seq, ts, kind, object_type, object_id, payload) VALUES (8, ?, 'watch.alert.opened', 'alert', 'alert-ep2', '{"cause":"threshold"}')`,
			[]any{baseMS + 300_000},
		},
	}
	for _, s := range stmts {
		if _, err := rawDB.Exec(s.q, s.args...); err != nil {
			t.Fatalf("seed exec failed: %v\nquery: %s", err, s.q)
		}
	}

	_, ts := startAlertsServer(t, dbPath, now)

	// 1. Full ledger parity between CLI and HTTP
	code, cliOut, errOut := runAlertsCLI(t, "--store", dbPath, "--now", now.Format(time.RFC3339), "--json")
	if code != record.ExitOK {
		t.Fatalf("CLI alerts --json exited %d: %s", code, errOut)
	}
	var cliLedger alertsData
	if err := json.Unmarshal([]byte(cliOut), &cliLedger); err != nil {
		t.Fatalf("unmarshal CLI ledger: %v", err)
	}
	resp, err := http.Get(ts.URL + "/api/v1/alerts")
	if err != nil {
		t.Fatalf("GET /api/v1/alerts: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/alerts status = %d, want 200", resp.StatusCode)
	}
	var httpLedger struct {
		Data alertsData `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&httpLedger); err != nil {
		t.Fatalf("decode HTTP ledger: %v", err)
	}
	if !reflect.DeepEqual(cliLedger, httpLedger.Data) {
		t.Fatalf("CLI and HTTP ledger differ:\nCLI:  %+v\nHTTP: %+v", cliLedger, httpLedger.Data)
	}
	if cliLedger.Counts.Total != 3 || cliLedger.Counts.Unsettled != 1 || cliLedger.Counts.Settled != 2 || cliLedger.Counts.ActiveSilences != 1 {
		t.Fatalf("unexpected counts: %+v", cliLedger.Counts)
	}
	// Active/unsettled episodes come first
	if cliLedger.Episodes[0].AlertID != "alert-ep2" {
		t.Fatalf("first episode = %q, want alert-ep2 (open+uninvestigated first)", cliLedger.Episodes[0].AlertID)
	}
	if cliLedger.ActiveSilences[0].TrackingItemTitle != "Track silenced package" || cliLedger.ActiveSilences[0].TrackingItemState != "landed" {
		t.Fatalf("silence item enrichment = (%q, %q), want ('Track silenced package', 'landed')",
			cliLedger.ActiveSilences[0].TrackingItemTitle, cliLedger.ActiveSilences[0].TrackingItemState)
	}

	// 2. Filter parity (state + rule + severity + settlement)
	code, filtCLIOut, errOut := runAlertsCLI(t, "--store", dbPath, "--now", now.Format(time.RFC3339),
		"--state", "open", "--rule", "fast-gate-run-slow", "--severity", "high", "--settlement", "uninvestigated", "--json")
	if code != record.ExitOK {
		t.Fatalf("CLI filtered exited %d: %s", code, errOut)
	}
	var filtCLI alertsData
	if err := json.Unmarshal([]byte(filtCLIOut), &filtCLI); err != nil {
		t.Fatalf("unmarshal filtered CLI: %v", err)
	}
	respFilt, err := http.Get(ts.URL + "/api/v1/alerts?state=open&rule=fast-gate-run-slow&severity=high&settlement=uninvestigated")
	if err != nil {
		t.Fatalf("GET filtered /api/v1/alerts: %v", err)
	}
	defer respFilt.Body.Close()
	var filtHTTP struct {
		Data alertsData `json:"data"`
	}
	if err := json.NewDecoder(respFilt.Body).Decode(&filtHTTP); err != nil {
		t.Fatalf("decode filtered HTTP: %v", err)
	}
	if !reflect.DeepEqual(filtCLI, filtHTTP.Data) {
		t.Fatalf("filtered CLI and HTTP differ:\nCLI:  %+v\nHTTP: %+v", filtCLI, filtHTTP.Data)
	}
	if len(filtCLI.Episodes) != 1 || filtCLI.Episodes[0].AlertID != "alert-ep2" {
		t.Fatalf("filtered episodes = %+v, want only alert-ep2", filtCLI.Episodes)
	}

	// 3. Single alert detail parity + transition actor truthfulness ("not recorded" for unrecorded actors)
	code, detCLIOut, errOut := runAlertsCLI(t, "--store", dbPath, "--alert", "alert-ep1", "--now", now.Format(time.RFC3339), "--json")
	if code != record.ExitOK {
		t.Fatalf("CLI detail exited %d: %s", code, errOut)
	}
	var detCLI alertDetailData
	if err := json.Unmarshal([]byte(detCLIOut), &detCLI); err != nil {
		t.Fatalf("unmarshal CLI detail: %v", err)
	}
	respDet, err := http.Get(ts.URL + "/api/v1/alerts/alert-ep1")
	if err != nil {
		t.Fatalf("GET /api/v1/alerts/alert-ep1: %v", err)
	}
	defer respDet.Body.Close()
	if respDet.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/alerts/alert-ep1 status = %d, want 200", respDet.StatusCode)
	}
	var detHTTP struct {
		Data alertDetailData `json:"data"`
	}
	if err := json.NewDecoder(respDet.Body).Decode(&detHTTP); err != nil {
		t.Fatalf("decode HTTP detail: %v", err)
	}
	if !reflect.DeepEqual(detCLI, detHTTP.Data) {
		t.Fatalf("CLI and HTTP detail differ:\nCLI:  %+v\nHTTP: %+v", detCLI, detHTTP.Data)
	}
	if len(detCLI.Transitions) != 7 {
		t.Fatalf("transitions count = %d, want 7", len(detCLI.Transitions))
	}
	wantActors := []string{
		"evaluator",        // seq 1: opened
		"operator-session", // seq 2: acknowledged
		"not recorded",     // seq 3: legacy tracked without by
		"operator-session", // seq 4: investigated
		"operator-session", // seq 5: item-linked
		"operator-session", // seq 6: settled
		"not recorded",     // seq 7: legacy manual resolved without by
	}
	for i, want := range wantActors {
		if detCLI.Transitions[i].Actor != want {
			t.Errorf("transition[%d] (%s) actor = %q, want %q", i, detCLI.Transitions[i].Kind, detCLI.Transitions[i].Actor, want)
		}
	}
	if len(detCLI.LinkedItems) != 1 || detCLI.LinkedItems[0].ItemTitle != "Fix flaky gate check" || detCLI.LinkedItems[0].ItemState != "in_queue" {
		t.Fatalf("detail linked_items = %+v, want item-fix-1 enriched with title and in_queue", detCLI.LinkedItems)
	}
	if len(detCLI.RelatedEpisodes) != 1 || detCLI.RelatedEpisodes[0].AlertID != "alert-ep2" {
		t.Fatalf("related_episodes = %+v, want [alert-ep2]", detCLI.RelatedEpisodes)
	}

	// 4. Text output renders "not recorded" actor and linked items
	code, detText, errOut := runAlertsCLI(t, "--store", dbPath, "--alert", "alert-ep1", "--now", now.Format(time.RFC3339))
	if code != record.ExitOK {
		t.Fatalf("CLI detail text exited %d: %s", code, errOut)
	}
	if !strings.Contains(detText, "not recorded") || !strings.Contains(detText, "Fix flaky gate check") {
		t.Fatalf("CLI detail text missing expected content:\n%s", detText)
	}

	// 5. Bidirectional link on GET /api/v1/items/{id}
	respItem, err := http.Get(ts.URL + "/api/v1/items/item-fix-1")
	if err != nil {
		t.Fatalf("GET /api/v1/items/item-fix-1: %v", err)
	}
	defer respItem.Body.Close()
	if respItem.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/items/item-fix-1 status = %d, want 200", respItem.StatusCode)
	}
	var itemResp struct {
		Data struct {
			LinkedAlerts []watch.LinkedAlert `json:"linked_alerts"`
		} `json:"data"`
	}
	if err := json.NewDecoder(respItem.Body).Decode(&itemResp); err != nil {
		t.Fatalf("decode item response: %v", err)
	}
	if len(itemResp.Data.LinkedAlerts) != 1 {
		t.Fatalf("item linked_alerts = %+v, want 1 entry", itemResp.Data.LinkedAlerts)
	}
	la := itemResp.Data.LinkedAlerts[0]
	if la.AlertID != "alert-ep1" || la.RuleID != "fast-gate-run-slow" || la.Relation != "fix-fault" || la.State != "resolved" || la.SettlementState != "settled" {
		t.Fatalf("unexpected linked alert on item: %+v", la)
	}

	// 6. Help surface names alerts and its flags
	code, helpOut, _ := runAlertsCLI(t, "--help")
	if code != record.ExitOK || !strings.Contains(helpOut, "Usage of tillr-view alerts") {
		t.Fatalf("alerts --help exited %d: %s", code, helpOut)
	}
}

func TestWSAlertInvalidation(t *testing.T) {
	idAlert1 := "alert-1"
	idSil1 := "sil-1"

	// Unit check of eventResources mapping
	cases := []struct {
		name  string
		event event.Event
		want  []string
	}{
		{
			name: "alert opened",
			event: event.Event{
				Kind:       "watch.alert.opened",
				ObjectType: "alert",
				ObjectID:   &idAlert1,
				Payload:    []byte(`{"alert_id":"alert-1"}`),
			},
			want: []string{"alerts", "alerts:alert-1"},
		},
		{
			name: "alert item-linked invalidates alert and item",
			event: event.Event{
				Kind:       "watch.alert.item-linked",
				ObjectType: "alert",
				ObjectID:   &idAlert1,
				Payload:    []byte(`{"alert_id":"alert-1","item_id":"item-42"}`),
			},
			want: []string{"alerts", "alerts:alert-1", "items:item-42"},
		},
		{
			name: "alert settled invalidates alert and item",
			event: event.Event{
				Kind:       "watch.alert.settled",
				ObjectType: "alert",
				ObjectID:   &idAlert1,
				Payload:    []byte(`{"outcome":"fix-rule","item_id":"item-99"}`),
			},
			want: []string{"alerts", "alerts:alert-1", "items:item-99"},
		},
		{
			name: "alert triaged invalidates alert and item",
			event: event.Event{
				Kind:       "watch.alert.triaged",
				ObjectType: "alert",
				ObjectID:   &idAlert1,
				Payload:    []byte(`{"alert_id":"alert-1","item_id":"item-55","outcome":"filed","run_id":"run-t1"}`),
			},
			want: []string{"alerts", "alerts:alert-1", "items:item-55"},
		},
		{
			name: "alert escalated invalidates alert and item",
			event: event.Event{
				Kind:       "watch.alert.escalated",
				ObjectType: "alert",
				ObjectID:   &idAlert1,
				Payload:    []byte(`{"alert_id":"alert-1","item_id":"item-55","escalate_to":"operator-session"}`),
			},
			want: []string{"alerts", "alerts:alert-1", "items:item-55"},
		},
		{
			name: "silence lifted invalidates alerts, source alert, and tracking item",
			event: event.Event{
				Kind:       "watch.silence.lifted",
				ObjectType: "silence",
				ObjectID:   &idSil1,
				Payload:    []byte(`{"source_alert_id":"alert-2","tracking_item_id":"item-77"}`),
			},
			want: []string{"alerts", "alerts:alert-2", "items:item-77"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sortedUnique(eventResources([]event.Event{tc.event}))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("eventResources = %v, want %v", got, tc.want)
			}
		})
	}

	// Integration check through changeDetector.poll against a real store
	h := newServeHarness(t)
	d := newChangeDetector(h.srv)
	if err := d.prime(context.Background()); err != nil {
		t.Fatalf("prime: %v", err)
	}
	h.exec(
		`INSERT INTO events (ts, kind, object_type, object_id, revision, payload)
		 VALUES (?, 'watch.alert.item-linked', 'alert', 'alert-ws-1', NULL, '{"alert_id":"alert-ws-1","item_id":"item-ws-1","relation":"filed"}')`,
		time.Now().UnixMilli(),
	)
	frame, ok, err := d.poll(context.Background())
	if err != nil {
		t.Fatalf("poll: %v", err)
	}
	if !ok {
		t.Fatalf("poll returned no frame after watch.alert.item-linked event")
	}
	wantChanged := []string{"alerts", "alerts:alert-ws-1", "items:item-ws-1", "snapshot"}
	if !reflect.DeepEqual(frame.Changed, wantChanged) {
		t.Fatalf("frame.Changed = %v, want %v", frame.Changed, wantChanged)
	}
}

func TestAlertsTriageOutcomesContract(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	ctx := context.Background()

	st, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	schema, err := os.ReadFile(filepath.Join("testdata", "serve-fixture.sql"))
	if err != nil {
		t.Fatalf("read serve-fixture.sql: %v", err)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(string(schema))
		return err
	}); err != nil {
		t.Fatalf("apply fixture schema: %v", err)
	}
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	now := t0.Add(20 * time.Minute)

	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		seedItems(t, tx,
			item.SeedItem{ItemID: "item-triage-filed", Title: "Fix go-build stall", State: "in-queue", AllowedPaths: []string{}, UpdatedAt: t0.UnixMilli()},
			item.SeedItem{ItemID: "item-triage-esc", Title: "Fix lane leftover", State: "in-queue", AllowedPaths: []string{}, UpdatedAt: t0.UnixMilli()},
			item.SeedItem{ItemID: "item-silence-1", Title: "Deflake test", State: "in-queue", AllowedPaths: []string{}, UpdatedAt: t0.UnixMilli()},
		)

		// 1. Triage-settled episode (newest opened_at, settled inside tillr).
		if _, err := tx.Exec(`INSERT INTO alert_episodes (
			alert_id, rule_id, subject_key, episode_num, state, settlement_state, severity, condition_fingerprint,
			opened_seq, opened_at, last_observed_seq, last_observed_at, observation_count,
			variables_json, outcome, item_link_kind, tracking_item_id, settled_by, settled_at,
			triage_state, triage_outcome, triage_outcome_kind, triage_run_id, triage_finding, triaged_at, bundle_json
		) VALUES (
			'alert-settled-triage', 'fast-gate-run-slow', 'go-build', 1, 'open', 'settled', 'warning', 'fp-set',
			30, ?, 31, ?, 2,
			'{"slowest_check":"go-build"}', 'fix-fault', 'filed', 'item-triage-filed', 'tillr-triage', ?,
			'settled', 'filed', 'fix-fault', 'run-triage-settled', 'go-build exceeded 30s on seq 30', ?, '{}'
		)`, t0.Add(5*time.Minute).UnixMilli(), t0.Add(6*time.Minute).UnixMilli(), t0.Add(7*time.Minute).UnixMilli(), t0.Add(7*time.Minute).UnixMilli()); err != nil {
			return err
		}

		// 2. Escalated episode (linked to item, escalated to operator-session).
		if _, err := tx.Exec(`INSERT INTO alert_episodes (
			alert_id, rule_id, subject_key, episode_num, state, settlement_state, severity, condition_fingerprint,
			opened_seq, opened_at, last_observed_seq, last_observed_at, observation_count,
			variables_json, outcome, item_link_kind, tracking_item_id, escalated_to,
			triage_state, triage_outcome, triage_outcome_kind, triage_run_id, triage_finding, triaged_at, bundle_json
		) VALUES (
			'alert-escalated', 'drain-lane-refused', 'lane-1', 1, 'open', 'settled', 'high', 'fp-esc',
			10, ?, 12, ?, 1,
			'{"lane_id":"lane-1"}', 'fix-fault', 'linked', 'item-triage-esc', 'operator-session',
			'escalated', 'escalated', 'fix-fault', 'run-triage-esc', 'leftover files need manual cleanup', ?, '{}'
		)`, t0.Add(1*time.Minute).UnixMilli(), t0.Add(2*time.Minute).UnixMilli(), t0.Add(3*time.Minute).UnixMilli()); err != nil {
			return err
		}

		// 3. Unsettled episode currently being triaged.
		if _, err := tx.Exec(`INSERT INTO alert_episodes (
			alert_id, rule_id, subject_key, episode_num, state, settlement_state, severity, condition_fingerprint,
			opened_seq, opened_at, last_observed_seq, last_observed_at, observation_count,
			variables_json, triage_state, active_triage_run_id, bundle_json
		) VALUES (
			'alert-triaging', 'drain-store-busy', 'state.db', 1, 'open', 'uninvestigated', 'warning', 'fp-tri',
			20, ?, 20, ?, 1,
			'{}', 'triaging', 'run-triage-live', '{}'
		)`, t0.Add(4*time.Minute).UnixMilli(), t0.Add(4*time.Minute).UnixMilli()); err != nil {
			return err
		}

		// Links for settled and escalated episodes.
		if _, err := tx.Exec(`INSERT INTO alert_item_links (alert_id, item_id, relation, linked_at, linked_by, note, event_seq)
			VALUES
			('alert-settled-triage', 'item-triage-filed', 'fix-fault', ?, 'tillr-triage', '', 32),
			('alert-escalated', 'item-triage-esc', 'fix-fault', ?, 'tillr-triage', '', 13)`,
			t0.Add(7*time.Minute).UnixMilli(), t0.Add(3*time.Minute).UnixMilli()); err != nil {
			return err
		}

		// Active silence.
		if _, err := tx.Exec(`INSERT INTO watch_silences (
			silence_id, rule_id, vars_json, tracking_item_id, created_by, created_at,
			reason, investigation_cause, investigation_evidence, source_alert_id, silence_until_ms
		) VALUES (
			'sil-active-1', 'package-frequent-red', '{"package":"tools/flaky"}', 'item-silence-1', 'operator-session', ?,
			'known flake while fix queues', 'race in test', 'run-99', 'alert-settled-triage', ?
		)`, t0.UnixMilli(), now.Add(2*time.Hour).UnixMilli()); err != nil {
			return err
		}

		// Triage transition events on alert-escalated.
		escID := "alert-escalated"
		for _, ev := range []struct {
			kind    string
			at      time.Time
			payload string
		}{
			{"watch.alert.triage-started", t0.Add(2 * time.Minute), `{"alert_id":"alert-escalated","run_id":"run-triage-esc"}`},
			{"watch.alert.triaged", t0.Add(3 * time.Minute), `{"alert_id":"alert-escalated","run_id":"run-triage-esc","outcome":"escalated","outcome_kind":"fix-fault","item_id":"item-triage-esc"}`},
			{"watch.alert.escalated", t0.Add(3*time.Minute + time.Second), `{"alert_id":"alert-escalated","run_id":"run-triage-esc","outcome":"escalated","escalate_to":"operator-session","item_id":"item-triage-esc"}`},
		} {
			if _, err := tx.Append(event.Event{Kind: ev.kind, At: ev.at, ObjectType: "alert", ObjectID: &escID, Payload: []byte(ev.payload)}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed store: %v", err)
	}
	st.Close()

	_, ts := startAlertsServer(t, dbPath, now)

	// 1. CLI --json vs HTTP /api/v1/alerts parity.
	code, cliOut, cliErr := runAlertsCLI(t, "--store", dbPath, "--now", now.Format(time.RFC3339), "--json")
	if code != record.ExitOK {
		t.Fatalf("CLI --json exited %d: %s", code, cliErr)
	}
	var cliData alertsData
	if err := json.Unmarshal([]byte(cliOut), &cliData); err != nil {
		t.Fatalf("unmarshal CLI alerts: %v", err)
	}

	resp, err := http.Get(ts.URL + "/api/v1/alerts")
	if err != nil {
		t.Fatalf("GET /api/v1/alerts: %v", err)
	}
	defer resp.Body.Close()
	var env struct {
		Data alertsData `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("decode HTTP alerts: %v", err)
	}
	if !reflect.DeepEqual(cliData, env.Data) {
		t.Fatalf("CLI and HTTP alertsData differ:\nCLI:  %+v\nHTTP: %+v", cliData, env.Data)
	}

	// 2. Unsettled and escalated lead ahead of triage-settled.
	if len(cliData.Episodes) != 3 {
		t.Fatalf("len(Episodes) = %d, want 3", len(cliData.Episodes))
	}
	if cliData.Episodes[0].AlertID != "alert-triaging" || cliData.Episodes[1].AlertID != "alert-escalated" || cliData.Episodes[2].AlertID != "alert-settled-triage" {
		t.Fatalf("episode order = [%s, %s, %s]", cliData.Episodes[0].AlertID, cliData.Episodes[1].AlertID, cliData.Episodes[2].AlertID)
	}
	if cliData.Counts.Unsettled != 1 || cliData.Counts.Escalated != 1 || cliData.Counts.Triage.Settled != 1 || cliData.Counts.Triage.Triaging != 1 || cliData.Counts.Triage.Escalated != 1 || cliData.Counts.ActiveSilences != 1 {
		t.Fatalf("counts = %+v", cliData.Counts)
	}
	if cliData.Episodes[2].Triage == nil || cliData.Episodes[2].Triage.RunID != "run-triage-settled" || cliData.Episodes[2].Triage.Outcome != "filed" || cliData.Episodes[2].Triage.ItemID != "item-triage-filed" {
		t.Fatalf("settled triage view = %+v", cliData.Episodes[2].Triage)
	}

	// 3. Triage filter parity (--triage settled vs ?triage=settled).
	code, cliFiltered, cliErr := runAlertsCLI(t, "--store", dbPath, "--now", now.Format(time.RFC3339), "--triage", "settled", "--json")
	if code != record.ExitOK {
		t.Fatalf("CLI --triage settled exited %d: %s", code, cliErr)
	}
	var cliFilteredData alertsData
	if err := json.Unmarshal([]byte(cliFiltered), &cliFilteredData); err != nil {
		t.Fatalf("unmarshal filtered CLI alerts: %v", err)
	}
	if len(cliFilteredData.Episodes) != 1 || cliFilteredData.Episodes[0].AlertID != "alert-settled-triage" {
		t.Fatalf("filtered episodes = %+v", cliFilteredData.Episodes)
	}

	// 4. Alert detail exposes triage metadata and transitions.
	detailResp, err := http.Get(ts.URL + "/api/v1/alerts/alert-escalated")
	if err != nil {
		t.Fatalf("GET /api/v1/alerts/alert-escalated: %v", err)
	}
	defer detailResp.Body.Close()
	var detailEnv struct {
		Data alertDetailData `json:"data"`
	}
	if err := json.NewDecoder(detailResp.Body).Decode(&detailEnv); err != nil {
		t.Fatalf("decode alert detail: %v", err)
	}
	if detailEnv.Data.Episode.Triage == nil || detailEnv.Data.Episode.Triage.RunID != "run-triage-esc" || detailEnv.Data.Episode.Triage.State != "escalated" {
		t.Fatalf("detail triage = %+v", detailEnv.Data.Episode.Triage)
	}
	if len(detailEnv.Data.Transitions) != 3 || detailEnv.Data.Transitions[0].StateChange != "triage-started" || detailEnv.Data.Transitions[1].StateChange != "triaged" || detailEnv.Data.Transitions[2].StateChange != "escalated" {
		t.Fatalf("detail transitions = %+v", detailEnv.Data.Transitions)
	}

	// 5. CLI text output includes triage counts and triage run id.
	code, textOut, cliErr := runAlertsCLI(t, "--store", dbPath, "--now", now.Format(time.RFC3339))
	if code != record.ExitOK {
		t.Fatalf("CLI text exited %d: %s", code, cliErr)
	}
	for _, want := range []string{"escalated=1", "triage_settled=1", "run-triage-settled", "sil-active-1"} {
		if !strings.Contains(textOut, want) {
			t.Fatalf("CLI text missing %q:\n%s", want, textOut)
		}
	}

	// 6. Item route exposes linked_alerts for triage-filed item.
	itemResp, err := http.Get(ts.URL + "/api/v1/items/item-triage-filed")
	if err != nil {
		t.Fatalf("GET /api/v1/items/item-triage-filed: %v", err)
	}
	defer itemResp.Body.Close()
	var itemEnv struct {
		Data struct {
			LinkedAlerts []watch.LinkedAlert `json:"linked_alerts"`
		} `json:"data"`
	}
	if err := json.NewDecoder(itemResp.Body).Decode(&itemEnv); err != nil {
		t.Fatalf("decode item: %v", err)
	}
	if len(itemEnv.Data.LinkedAlerts) != 1 || itemEnv.Data.LinkedAlerts[0].AlertID != "alert-settled-triage" {
		t.Fatalf("item linked_alerts = %+v", itemEnv.Data.LinkedAlerts)
	}
}

func TestAlertsOccurrenceCountSurfaced(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700000000, 0).UTC()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes (
			alert_id, rule_id, subject_key, episode_num, state, settlement_state, severity, condition_fingerprint,
			opened_seq, opened_at, last_observed_seq, last_observed_at, observation_count, occurrence_count, bundle_json
		) VALUES (
			'alrt-occ-1', 'r-occ', 'subj-occ', 1, 'open', 'uninvestigated', 'warning', 'fp-1',
			1, ?, 10, ?, 10, 7, '{}'
		)`, now.UnixMilli(), now.UnixMilli())
		return err
	}); err != nil {
		t.Fatalf("seed alert: %v", err)
	}
	st.Close()

	code, jsonOut, cliErr := runAlertsCLI(t, "--store", dbPath, "--now", now.Format(time.RFC3339), "--json")
	if code != record.ExitOK {
		t.Fatalf("CLI --json exited %d: %s", code, cliErr)
	}
	var data alertsData
	if err := json.Unmarshal([]byte(jsonOut), &data); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(data.Episodes) != 1 || data.Episodes[0].OccurrenceCount != 7 {
		t.Fatalf("episodes = %+v, want occurrence_count=7", data.Episodes)
	}

	code, textOut, cliErr := runAlertsCLI(t, "--store", dbPath, "--now", now.Format(time.RFC3339))
	if code != record.ExitOK {
		t.Fatalf("CLI text exited %d: %s", code, cliErr)
	}
	if !strings.Contains(textOut, "OCC") || !strings.Contains(textOut, "alrt-occ-1") {
		t.Fatalf("CLI text missing OCC:\n%s", textOut)
	}

	code, detailOut, cliErr := runAlertsCLI(t, "--store", dbPath, "--now", now.Format(time.RFC3339), "--alert", "alrt-occ-1")
	if code != record.ExitOK {
		t.Fatalf("CLI detail exited %d: %s", code, cliErr)
	}
	if !strings.Contains(detailOut, "occ 7") {
		t.Fatalf("CLI detail missing 'occ 7':\n%s", detailOut)
	}
}

func TestAlertsSurfacesQuietAndLinkedItemMetadata(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.Close()
	schema, err := os.ReadFile(filepath.Join("testdata", "serve-fixture.sql"))
	if err != nil {
		t.Fatalf("read serve-fixture.sql: %v", err)
	}
	rawDB, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := rawDB.Exec(string(schema)); err != nil {
		rawDB.Close()
		t.Fatalf("exec serve-fixture.sql: %v", err)
	}
	now := time.Now().UTC()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO items(item_id, title, body_ref, design_doc, state, updated_at, event_seq) VALUES ('item-q', 'Active Fix', 'ref', '', 'in-queue', ?, 1)`, []any{now.UnixMilli()}},
		{`INSERT INTO alert_episodes (alert_id, rule_id, subject_key, episode_num, state, settlement_state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, observation_count, occurrence_count, bundle_json, quiet_wake_cause) VALUES ('alrt-quiet-1', 'r-quiet', 'subj-quiet', 1, 'open', 'uninvestigated', 'warning', 'fp-1', 1, ?, 1, ?, 1, 1, '{}', '')`, []any{now.UnixMilli(), now.UnixMilli()}},
		{`INSERT INTO alert_item_links(alert_id, item_id, relation, linked_at, event_seq) VALUES ('alrt-quiet-1', 'item-q', 'filed', ?, 1)`, []any{now.UnixMilli()}},
	} {
		if _, err := rawDB.Exec(q.sql, q.args...); err != nil {
			rawDB.Close()
			t.Fatalf("seed exec failed: %v", err)
		}
	}
	rawDB.Close()

	code, jsonOut, cliErr := runAlertsCLI(t, "--store", dbPath, "--now", now.Format(time.RFC3339), "--json")
	if code != record.ExitOK {
		t.Fatalf("CLI --json exited %d: %s", code, cliErr)
	}
	var data alertsData
	if err := json.Unmarshal([]byte(jsonOut), &data); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(data.Episodes) != 1 {
		t.Fatalf("episodes = %+v, want 1", data.Episodes)
	}
	ep := data.Episodes[0]
	if ep.LinkedItemID != "item-q" || ep.LinkedItemState != "in-queue" || !ep.QuietActive || ep.QuietReason != "active-fix-item" {
		t.Fatalf("unexpected episode quiet metadata: %+v", ep)
	}
}

// Resolved unsettled episodes stay in the audit history but are counted and
// labelled as historical, apart from the live alert.
func TestAlertsDistinguishHistoricalUnsettledFromLive(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700000000, 0).UTC()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		for i := 0; i < 51; i++ {
			state, id := "resolved", fmt.Sprintf("alrt-res-%02d", i)
			if i == 50 {
				state, id = "open", "alrt-live"
			}
			if _, err := tx.Exec(`INSERT INTO alert_episodes (
				alert_id, rule_id, subject_key, episode_num, state, settlement_state, severity, condition_fingerprint,
				opened_seq, opened_at, last_observed_seq, last_observed_at, observation_count, bundle_json
			) VALUES (?, 'r', ?, 1, ?, 'uninvestigated', 'warning', 'fp', 1, ?, 1, ?, 1, '{}')`,
				id, id, state, now.UnixMilli(), now.UnixMilli()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	st.Close()

	ro, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer ro.Close()
	var data alertsData
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		data, err = readAlertsData(r, watch.AlertFilter{}, now)
		return err
	}); err != nil {
		t.Fatalf("readAlertsData: %v", err)
	}
	if len(data.Episodes) != 51 || data.Counts.Unsettled != 51 || data.Counts.LiveUnsettled != 1 || data.Counts.HistoricalUnsettled != 50 {
		t.Fatalf("episodes=%d counts=%+v, want 51 listed, live 1, historical 50", len(data.Episodes), data.Counts)
	}
	historical := 0
	for _, ep := range data.Episodes {
		if ep.Historical {
			historical++
		} else if ep.AlertID != "alrt-live" {
			t.Fatalf("episode %s not marked historical", ep.AlertID)
		}
	}
	if historical != 50 {
		t.Fatalf("historical episodes = %d, want 50", historical)
	}
	var text bytes.Buffer
	if err := printAlertsLedger(&text, data); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "live_unsettled=1 historical_unsettled=50") || !strings.Contains(text.String(), "resolved (historical)") {
		t.Fatalf("text ledger:\n%s", text.String())
	}
}
