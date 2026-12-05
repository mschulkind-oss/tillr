package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/loops"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func seedAuditTestStore(t *testing.T, now time.Time) string {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer s.Close()

	checkinCfg := loops.Config{
		Version:  1,
		ID:       "periodic-checkin",
		Kind:     loops.KindMetaLoop,
		Charters: []string{definition.GitLandingName},
		Trigger:  loops.TriggerConfig{Type: "schedule", Interval: "30m"},
		Prose:    loops.ProseConfig{Instructions: "run periodic check-in"},
		Mechanical: loops.MechanicalConfig{
			Preconditions: []loops.Precondition{{ID: "store-readable", Check: "store.accessible"}},
			EvidenceRequired: []loops.EvidenceSpec{
				{Kind: "subagent_run", Fields: []string{"run_id", "session_id", "distinct_from_coordinator"}},
				{Kind: "timer_rearmed", Fields: []string{"timer_name", "next_due_at"}},
			},
			Postconditions: []loops.Postcondition{
				{ID: "fresh-subagent", Predicate: "evidence.subagent_run.distinct_from_coordinator == true"},
				{ID: "next-timer-armed", Predicate: "evidence.timer_rearmed.next_due_at > cycle.started_at"},
			},
			OnViolation: "refuse-close",
		},
	}

	// Cycle 1: closed cleanly with all checkpoints passing.
	c1, err := loops.StartCycle(ctx, s, checkinCfg, nil, now.Add(-2*time.Hour))
	if err != nil {
		t.Fatalf("StartCycle(c1): %v", err)
	}
	if _, err := loops.RecordEvidence(ctx, s, c1.CycleID, "subagent_run",
		json.RawMessage(`{"run_id":"run-1","session_id":"sess-sub-1","distinct_from_coordinator":true}`),
		now.Add(-110*time.Minute)); err != nil {
		t.Fatalf("RecordEvidence(c1 subagent): %v", err)
	}
	nextDue := now.Add(-90 * time.Minute).UnixMilli()
	timerPayload, _ := json.Marshal(map[string]any{"timer_name": "attended-drain-checkin-30m", "next_due_at": nextDue})
	if _, err := loops.RecordEvidence(ctx, s, c1.CycleID, "timer_rearmed", timerPayload, now.Add(-105*time.Minute)); err != nil {
		t.Fatalf("RecordEvidence(c1 timer): %v", err)
	}
	if _, err := loops.CloseCycle(ctx, s, c1.CycleID, "whale", now.Add(-100*time.Minute)); err != nil {
		t.Fatalf("CloseCycle(c1): %v", err)
	}

	// Cycle 2: open with missing timer_rearmed checkpoint.
	c2, err := loops.StartCycle(ctx, s, checkinCfg, json.RawMessage(`{"pass":2}`), now.Add(-20*time.Minute))
	if err != nil {
		t.Fatalf("StartCycle(c2): %v", err)
	}
	if _, err := loops.RecordEvidence(ctx, s, c2.CycleID, "subagent_run",
		json.RawMessage(`{"run_id":"run-2","session_id":"sess-sub-2","distinct_from_coordinator":true}`),
		now.Add(-15*time.Minute)); err != nil {
		t.Fatalf("RecordEvidence(c2 subagent): %v", err)
	}

	// Bug-class audit brief pending owner decision.
	report := loops.ClusterReport{
		Clusters: []loops.Cluster{
			{
				Fingerprint:    "fp-routing-self-loop",
				FailureShape:   "routing-self-loop",
				ShapeName:      "Routing self-loops",
				Description:    "Scattered transition handlers without static self-loop witness.",
				IncidentCount:  4,
				SpendShare:     0.22,
				AttemptShare:   0.18,
				ThresholdMet:   true,
				TriggerReasons: []string{"4 incidents >= 3", "22% spend >= 15%"},
				Incidents: []loops.Incident{
					{ID: "item-1", Source: "item", Pointer: "item-1", Title: "sync-design loop"},
					{ID: "item-2", Source: "item", Pointer: "item-2", Title: "reopenedAfterRun"},
					{ID: "item-3", Source: "item", Pointer: "item-3", Title: "stale base replay"},
					{ID: "alert-1", Source: "alert", Pointer: "alert-1", Title: "triage-failed hijack"},
				},
			},
		},
	}
	if _, err := loops.EmitBrainstormBriefs(ctx, s, c1.CycleID, report, loops.BugClassAuditConfig{}, now.Add(-10*time.Minute)); err != nil {
		t.Fatalf("EmitBrainstormBriefs: %v", err)
	}

	return dbPath
}

func TestAuditsCLIFaceJSONAndText(t *testing.T) {
	now := time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC)
	dbPath := seedAuditTestStore(t, now)

	var jsonOut bytes.Buffer
	code := auditsFaceTo([]string{"--store", dbPath, "--now", now.Format(time.RFC3339), "--json"}, &jsonOut)
	if code != record.ExitOK {
		t.Fatalf("audits --json exit code = %d, want 0", code)
	}
	var summary loops.AuditSummary
	if err := json.Unmarshal(jsonOut.Bytes(), &summary); err != nil {
		t.Fatalf("decoding audits --json: %v\noutput:\n%s", err, jsonOut.String())
	}
	if summary.Counts.TotalCycles != 2 || summary.Counts.ClosedCycles != 1 || summary.Counts.OpenCycles != 1 || summary.Counts.UnverifiedCycles != 1 {
		t.Fatalf("unexpected cycle counts: %+v", summary.Counts)
	}
	if summary.Counts.OpenBriefs != 1 || len(summary.Briefs) != 1 {
		t.Fatalf("unexpected briefs: counts=%+v briefs=%+v", summary.Counts, summary.Briefs)
	}
	if len(summary.Briefs[0].Options) < 2 {
		t.Fatalf("expected >= 2 structural options on brief, got %+v", summary.Briefs[0].Options)
	}
	if len(summary.LoopSummaries) != 1 || summary.LoopSummaries[0].LoopID != "periodic-checkin" {
		t.Fatalf("unexpected loop summaries: %+v", summary.LoopSummaries)
	}
	// Newest cycle is open and should report missing timer_rearmed / next-timer-armed.
	if summary.Cycles[0].OK || len(summary.Cycles[0].FailedCheckpoints) == 0 {
		t.Fatalf("expected newest open cycle to report missing checkpoints, got %+v", summary.Cycles[0])
	}
	if !summary.Cycles[1].OK || len(summary.Cycles[1].PassedCheckpoints) < 2 {
		t.Fatalf("expected closed cycle to report passed checkpoints, got %+v", summary.Cycles[1])
	}

	// Text mode includes loop health, missing checkpoints, and brief option summary.
	var textOut bytes.Buffer
	code = auditsFaceTo([]string{"--store", dbPath, "--now", now.Format(time.RFC3339)}, &textOut)
	if code != record.ExitOK {
		t.Fatalf("audits text exit code = %d, want 0", code)
	}
	text := textOut.String()
	for _, want := range []string{"LOOP HEALTH", "periodic-checkin", "RECENT CYCLES", "next-timer-armed", "OWNER BRAINSTORM BRIEFS", "Option A", "Option B"} {
		if !strings.Contains(text, want) {
			t.Errorf("audits text output missing %q:\n%s", want, text)
		}
	}
}

func TestAuditsHTTPAPI(t *testing.T) {
	now := time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC)
	dbPath := seedAuditTestStore(t, now)
	_, ts := startAlertsServer(t, dbPath, now)

	resp, err := http.Get(ts.URL + "/api/v1/audits?loop=periodic-checkin")
	if err != nil {
		t.Fatalf("GET /api/v1/audits: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var env struct {
		Data loops.AuditSummary `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("decoding /api/v1/audits: %v", err)
	}
	if env.Data.Counts.TotalCycles != 2 || env.Data.Counts.OpenBriefs != 1 {
		t.Fatalf("unexpected HTTP counts: %+v", env.Data.Counts)
	}
	if len(env.Data.ClusterTrends) != 1 || env.Data.ClusterTrends[0].FailureShape != "routing-self-loop" {
		t.Fatalf("unexpected cluster trends: %+v", env.Data.ClusterTrends)
	}
	if len(env.Data.Briefs) != 1 || len(env.Data.Briefs[0].Options) < 2 {
		t.Fatalf("expected brief options in HTTP response, got %+v", env.Data.Briefs)
	}
}

func TestAuditsEmptyStoreSafe(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	s.Close()

	var out bytes.Buffer
	code := auditsFaceTo([]string{"--store", dbPath, "--json"}, &out)
	if code != record.ExitOK {
		t.Fatalf("audits --json on empty store exit = %d, want 0", code)
	}
	var summary loops.AuditSummary
	if err := json.Unmarshal(out.Bytes(), &summary); err != nil {
		t.Fatalf("decoding empty store JSON: %v", err)
	}
	if summary.Counts.TotalCycles != 0 || summary.Counts.TotalBriefs != 0 {
		t.Fatalf("expected zero counts on empty store, got %+v", summary.Counts)
	}
}
