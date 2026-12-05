package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/loops"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func loadShippedRuleByID(t *testing.T, id string) watch.Rule {
	t.Helper()
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatalf("LoadRules(rules): %v", err)
	}
	idx := slices.IndexFunc(rules, func(r watch.Rule) bool { return r.ID == id })
	if idx < 0 {
		t.Fatalf("missing shipped rule %q", id)
	}
	rule := rules[idx]
	if reason := rule.UnevaluatedReason(); reason != "" {
		t.Fatalf("rule %q is unevaluated: %s", id, reason)
	}
	return rule
}

func openAuditWatchTestStore(t *testing.T, ctx context.Context) *store.Store {
	t.Helper()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestLoopCycleUnverifiedRule(t *testing.T) {
	const ruleID = "loop-cycle-unverified"
	rule := loadShippedRuleByID(t, ruleID)

	ctx := context.Background()
	s := openAuditWatchTestStore(t, ctx)
	now := time.Date(2026, 12, 5, 14, 0, 0, 0, time.UTC)
	eval := watch.Evaluator{
		Store: s,
		Rules: []watch.Rule{rule},
		Clock: func() time.Time { return now },
	}
	pending := func() []watch.Notice {
		t.Helper()
		results, err := eval.EvaluateRules(ctx)
		if err != nil {
			t.Fatalf("EvaluateRules: %v", err)
		}
		if len(results) != 1 || results[0].ID != ruleID || results[0].Diagnostic() != "" || results[0].Skipped != 0 {
			t.Fatalf("unexpected evaluation results: %+v", results)
		}
		notices, err := eval.Pending(ctx, "operator-session")
		if err != nil {
			t.Fatalf("Pending: %v", err)
		}
		return notices
	}

	if got := pending(); len(got) != 0 {
		t.Fatalf("empty store opened notices: %+v", got)
	}

	cfg := loops.Config{
		Version:  1,
		ID:       "test-audit-loop",
		Kind:     "meta-loop",
		Charters: []string{"*"},
		Trigger:  loops.TriggerConfig{Type: "manual"},
		Prose:    loops.ProseConfig{Summary: "test", Instructions: "run check"},
		Mechanical: loops.MechanicalConfig{
			Preconditions: []loops.Precondition{{ID: "store", Check: "store.accessible"}},
			EvidenceRequired: []loops.EvidenceSpec{
				{Kind: "check_report", Fields: []string{"ok"}},
			},
			Postconditions: []loops.Postcondition{
				{ID: "report-ok", Predicate: "evidence.check_report.ok == true"},
			},
			OnViolation: "refuse-close",
		},
	}

	cycle1, err := loops.StartCycle(ctx, s, cfg, nil, now)
	if err != nil {
		t.Fatalf("StartCycle(1): %v", err)
	}
	// Refused close emits loop.cycle-unverified.
	now = now.Add(time.Minute)
	if _, err := loops.CloseCycle(ctx, s, cycle1.CycleID, "tester", now); err == nil {
		t.Fatal("expected CloseCycle to refuse closing unverified cycle")
	}
	first := pending()
	if len(first) != 1 || first[0].Bundle.RuleID != ruleID || first[0].Bundle.Subject != cycle1.CycleID {
		t.Fatalf("want one notice for cycle1, got %+v", first)
	}
	if !strings.Contains(first[0].Bundle.Guidance.Summary, "test-audit-loop") {
		t.Fatalf("summary missing loop_id: %q", first[0].Bundle.Guidance.Summary)
	}

	// Second refusal on the same cycle deduplicates to the same alert episode.
	now = now.Add(5 * time.Minute)
	if _, err := loops.CloseCycle(ctx, s, cycle1.CycleID, "tester", now); err == nil {
		t.Fatal("expected second CloseCycle to refuse")
	}
	dedup := pending()
	if len(dedup) != 1 || dedup[0].AlertID != first[0].AlertID {
		t.Fatalf("repeated refusal should deduplicate to alert %s, got %+v", first[0].AlertID, dedup)
	}

	// Recording evidence and closing cycle1 clears the alert via clear_when.
	now = now.Add(time.Minute)
	if _, err := loops.RecordEvidence(ctx, s, cycle1.CycleID, "check_report", json.RawMessage(`{"ok":true}`), now); err != nil {
		t.Fatalf("RecordEvidence: %v", err)
	}
	now = now.Add(time.Second)
	if _, err := loops.CloseCycle(ctx, s, cycle1.CycleID, "tester", now); err != nil {
		t.Fatalf("CloseCycle after evidence: %v", err)
	}
	if cleared := pending(); len(cleared) != 0 {
		t.Fatalf("closing cycle should clear alert, got %+v", cleared)
	}

	// Abandoned open cycle emits loop.cycle-unverified and escalating clears it.
	now = now.Add(10 * time.Minute)
	cycle2, err := loops.StartCycle(ctx, s, cfg, json.RawMessage(`{"run":2}`), now)
	if err != nil {
		t.Fatalf("StartCycle(2): %v", err)
	}
	now = now.Add(time.Minute)
	if _, err := loops.EmitCycleUnverified(ctx, s, cycle2.CycleID, "timeout", now); err != nil {
		t.Fatalf("EmitCycleUnverified: %v", err)
	}
	abandoned := pending()
	if len(abandoned) != 1 || abandoned[0].Bundle.Subject != cycle2.CycleID {
		t.Fatalf("want one notice for abandoned cycle2, got %+v", abandoned)
	}
	now = now.Add(time.Minute)
	if err := loops.EscalateCycle(ctx, s, cycle2.CycleID, "whale", "timed out", now); err != nil {
		t.Fatalf("EscalateCycle: %v", err)
	}
	if cleared := pending(); len(cleared) != 0 {
		t.Fatalf("escalating cycle should clear alert, got %+v", cleared)
	}
}

func TestLoopBriefReadyRule(t *testing.T) {
	const ruleID = "loop-brief-ready"
	rule := loadShippedRuleByID(t, ruleID)

	ctx := context.Background()
	s := openAuditWatchTestStore(t, ctx)
	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)
	eval := watch.Evaluator{
		Store: s,
		Rules: []watch.Rule{rule},
		Clock: func() time.Time { return now },
	}
	pending := func() []watch.Notice {
		t.Helper()
		results, err := eval.EvaluateRules(ctx)
		if err != nil {
			t.Fatalf("EvaluateRules: %v", err)
		}
		if len(results) != 1 || results[0].ID != ruleID || results[0].Diagnostic() != "" || results[0].Skipped != 0 {
			t.Fatalf("unexpected evaluation results: %+v", results)
		}
		notices, err := eval.Pending(ctx, "operator-session")
		if err != nil {
			t.Fatalf("Pending: %v", err)
		}
		return notices
	}

	if got := pending(); len(got) != 0 {
		t.Fatalf("empty store opened notices: %+v", got)
	}

	report := loops.ClusterReport{
		Clusters: []loops.Cluster{
			{
				Fingerprint:    "fp-routing-self-loop",
				FailureShape:   "routing-self-loop",
				ShapeName:      "Routing self-loops",
				Description:    "Scattered transition handlers without static self-loop witness.",
				IncidentCount:  4,
				SpendShare:     0.25,
				ThresholdMet:   true,
				TriggerReasons: []string{"4 incidents >= 3"},
				Incidents: []loops.Incident{
					{ID: "item-1", Source: "item", Pointer: "item-1", Title: "sync-design loop"},
					{ID: "item-2", Source: "item", Pointer: "item-2", Title: "reopenedAfterRun"},
					{ID: "item-3", Source: "item", Pointer: "item-3", Title: "stale base replay"},
					{ID: "alert-1", Source: "alert", Pointer: "alert-1", Title: "triage-failed hijack"},
				},
			},
		},
	}

	emitRes, err := loops.EmitBrainstormBriefs(ctx, s, "cycle-bug-1", report, loops.BugClassAuditConfig{}, now)
	if err != nil {
		t.Fatalf("EmitBrainstormBriefs: %v", err)
	}
	if len(emitRes.Emitted) != 1 {
		t.Fatalf("expected 1 emitted brief, got %d", len(emitRes.Emitted))
	}

	first := pending()
	if len(first) != 1 || first[0].Bundle.RuleID != ruleID || first[0].Bundle.Subject != "fp-routing-self-loop" {
		t.Fatalf("want one notice grouped by fingerprint, got %+v", first)
	}
	if !strings.Contains(first[0].Bundle.Guidance.Summary, "routing-self-loop") {
		t.Fatalf("summary missing failure_shape: %q", first[0].Bundle.Guidance.Summary)
	}
	if !strings.Contains(strings.Join(first[0].Bundle.Guidance.Check, " "), emitRes.Emitted[0].BriefID) {
		t.Fatalf("check guidance missing brief_id %q: %+v", emitRes.Emitted[0].BriefID, first[0].Bundle.Guidance.Check)
	}

	// Emitting another loop.brief-ready event for the same fingerprint deduplicates
	// into the existing alert episode instead of opening a duplicate bell.
	now = now.Add(15 * time.Minute)
	dupID := "brief-dup-2"
	dupPayload, _ := json.Marshal(map[string]any{
		"brief_id":          dupID,
		"cycle_id":          "cycle-bug-2",
		"fingerprint":       "fp-routing-self-loop",
		"failure_shape":     "routing-self-loop",
		"title":             "Owner Brainstorm Brief: Routing self-loops (5 incidents)",
		"incident_count":    5,
		"decision_question": "Which structural option should we adopt?",
	})
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			At:         now,
			Kind:       loops.EventBriefReady,
			ObjectType: "brainstorm_brief",
			ObjectID:   &dupID,
			Payload:    dupPayload,
		})
		return err
	}); err != nil {
		t.Fatalf("appending duplicate brief-ready: %v", err)
	}
	dedup := pending()
	if len(dedup) != 1 || dedup[0].AlertID != first[0].AlertID {
		t.Fatalf("repeat brief-ready for same fingerprint should reuse alert %s, got %+v", first[0].AlertID, dedup)
	}

	// A distinct fingerprint opens a separate alert episode.
	now = now.Add(5 * time.Minute)
	otherReport := loops.ClusterReport{
		Clusters: []loops.Cluster{
			{
				Fingerprint:    "fp-pi-env-leak",
				FailureShape:   "pi-subprocess-env-leak",
				ShapeName:      "pi-* subprocess env leaks",
				Description:    "Ad-hoc cmd.Env assembly.",
				IncidentCount:  3,
				ThresholdMet:   true,
				TriggerReasons: []string{"3 incidents >= 3"},
				Incidents: []loops.Incident{
					{ID: "c1", Source: "item", Pointer: "bdb35617", Title: "pi-compact env"},
					{ID: "c2", Source: "item", Pointer: "73bb1c64", Title: "triage --no-session"},
					{ID: "c3", Source: "item", Pointer: "ca3577fd", Title: "shim PATH leak"},
				},
			},
		},
	}
	if _, err := loops.EmitBrainstormBriefs(ctx, s, "cycle-bug-3", otherReport, loops.BugClassAuditConfig{}, now); err != nil {
		t.Fatalf("EmitBrainstormBriefs(other): %v", err)
	}
	two := pending()
	if len(two) != 2 {
		t.Fatalf("distinct fingerprint should open second alert, got %d: %+v", len(two), two)
	}
}
