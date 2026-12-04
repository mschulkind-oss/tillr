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
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestDrainBackendClosedRule(t *testing.T) {
	const (
		ruleID       = "drain-backend-closed"
		outcomeKind  = "drain.backend-outcome"
		probeKind    = "drain.backend-probe"
		finishKind   = "run.finish"
		primaryBack  = "pi"
		secondaryBck = "claude"
	)

	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(rule watch.Rule) bool { return rule.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule in config/tillr/watch", ruleID)
	}
	rule := rules[idx]
	if reason := rule.UnevaluatedReason(); reason != "" {
		t.Fatalf("rule %s is unevaluated: %s", ruleID, reason)
	}
	if rule.Scope != "core" || rule.Severity != "high" || rule.Delivery.Remediation != watch.RemediationAutoItem ||
		rule.Delivery.Receiver != "triage" || !slices.Equal(rule.Delivery.AlsoNotify, []string{"subscribers"}) {
		t.Fatalf("unexpected %s metadata: scope=%q severity=%q remediation=%q receiver=%q also_notify=%v",
			ruleID, rule.Scope, rule.Severity, rule.Delivery.Remediation, rule.Delivery.Receiver, rule.Delivery.AlsoNotify)
	}

	ctx := context.Background()
	scratchDir := t.TempDir()
	s, err := store.Open(ctx, filepath.Join(scratchDir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	now := time.Date(2026, 11, 22, 16, 30, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: []watch.Rule{rule}, Clock: func() time.Time { return now }}

	var terminalSeq int64
	appendOutcome := func(backend, class string, closes bool, cause string, includeCause bool, at time.Time) {
		t.Helper()
		terminalSeq++
		payload := map[string]any{
			"terminal_seq": terminalSeq,
			"class":        class,
			"closes":       closes,
		}
		if includeCause {
			payload["cause"] = cause
		}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		b := backend
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				Kind:       outcomeKind,
				ObjectType: "run",
				ObjectID:   &b,
				At:         at,
				Payload:    body,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	appendProbe := func(backend string, success bool, runID, summary string, at time.Time) {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"success":        success,
			"closing_run_id": runID,
			"summary":        summary,
			"evidence_path":  "evidence/" + backend + ".log",
		})
		if err != nil {
			t.Fatal(err)
		}
		b := backend
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				Kind:       probeKind,
				ObjectType: "run",
				ObjectID:   &b,
				At:         at,
				Payload:    body,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	evaluatePending := func() []watch.Notice {
		t.Helper()
		results, err := e.EvaluateRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(results) != 1 || results[0].ID != ruleID || results[0].Diagnostic() != "" || results[0].Skipped != 0 {
			t.Fatalf("unexpected evaluation results: %+v", results)
		}
		notices, err := e.Pending(ctx, "operator-session")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}

	findNotice := func(notices []watch.Notice, subject string) (watch.Notice, bool) {
		for _, n := range notices {
			if n.Bundle.RuleID == ruleID && n.Bundle.Subject == subject {
				return n, true
			}
		}
		return watch.Notice{}, false
	}

	// 1. Empty store, non-closing outcomes and passing probes stay quiet.
	if notices := evaluatePending(); len(notices) != 0 {
		t.Fatalf("empty store opened notices: %+v", notices)
	}
	appendOutcome(primaryBack, "answered", false, "", false, now)
	appendProbe(primaryBack, true, "", "", now)
	if notices := evaluatePending(); len(notices) != 0 {
		t.Fatalf("non-closing outcome or passing probe opened notices: %+v", notices)
	}

	// 2. A closing outcome followed by a passing probe wakes nobody.
	appendOutcome(primaryBack, "infrastructure", true, "run run-item-0-a1 on pi (exited): transient reset", true, now)
	appendOutcome(secondaryBck, "infrastructure", true, "", false, now)
	appendProbe(primaryBack, true, "run-item-0-a1", "ok", now)
	appendProbe(secondaryBck, true, "", "ok", now)
	if notices := evaluatePending(); len(notices) != 0 {
		t.Fatalf("closing outcomes reopened by passing probes woke someone: %+v", notices)
	}

	// 3. A failed probe opens one high-severity episode per backend naming the
	// closing run and the probe summary; omitting both renders "unknown".
	firstSummary := "probe exit 1: auth token expired"
	appendOutcome(primaryBack, "infrastructure", true, "closed again", true, now)
	appendProbe(primaryBack, false, "run-item-1-a1", firstSummary, now)
	appendProbe(secondaryBck, false, "", "", now)

	first := evaluatePending()
	if len(first) != 2 {
		t.Fatalf("want 2 fallback operator-session notices for pi and claude when no triage lease is held, got %d: %+v", len(first), first)
	}
	var eligible []watch.EligibleTriageEpisode
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		var rErr error
		eligible, rErr = watch.ReadEligibleTriageEpisodes(rd, map[string]bool{ruleID: true})
		return rErr
	}); err != nil {
		t.Fatal(err)
	}
	if len(eligible) != 2 {
		t.Fatalf("want 2 eligible triage episodes for pi and claude, got %d: %+v", len(eligible), eligible)
	}

	piFirst, ok := findNotice(first, primaryBack)
	if !ok || piFirst.Bundle.Severity != "high" {
		t.Fatalf("missing high-severity notice for %s in %+v", primaryBack, first)
	}
	g := piFirst.Bundle.Guidance
	checkText := strings.Join(g.Check, " ")
	doText := strings.Join(g.Do, " ")
	if !strings.Contains(g.Summary, primaryBack) ||
		!strings.Contains(g.Summary, "run-item-1-a1") ||
		!strings.Contains(g.Summary, "auth token expired") {
		t.Fatalf("summary missing backend, run, or probe summary: %q", g.Summary)
	}
	if !strings.Contains(checkText, primaryBack) ||
		!strings.Contains(checkText, "run-item-1-a1") {
		t.Fatalf("check guidance missing backend or run: %v", g.Check)
	}
	if !strings.Contains(doText, "tillr drain probe-backend") || !strings.Contains(doText, "--backend "+primaryBack) {
		t.Fatalf("do guidance missing probe-backend command for %s: %v", primaryBack, g.Do)
	}

	claudeFirst, ok := findNotice(first, secondaryBck)
	if !ok || claudeFirst.AlertID == piFirst.AlertID {
		t.Fatalf("expected distinct notice for %s, got %+v", secondaryBck, first)
	}

	// 4. Repeat failed probes, closing outcomes, interrupted sibling outcomes, and >24h
	// elapsed wall time keep the single episode open with the same AlertID.
	now = now.Add(5 * time.Minute)
	appendProbe(primaryBack, false, "run-item-1-a1", firstSummary, now)
	appendOutcome(primaryBack, "infrastructure", true, "again", true, now)
	appendProbe(primaryBack, false, "run-item-1-a1", firstSummary, now)
	appendOutcome(primaryBack, "interrupted", false, "", false, now)
	now = now.Add(26 * time.Hour)

	_ = evaluatePending()
	st, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Alerts) != 2 {
		t.Fatalf("episodes should remain open across repeat failed probes, interrupted run, and >24h, got %+v", st.Alerts)
	}
	var gotPi, gotClaude *watch.AlertStatus
	for i := range st.Alerts {
		switch st.Alerts[i].Subject {
		case primaryBack:
			gotPi = &st.Alerts[i]
		case secondaryBck:
			gotClaude = &st.Alerts[i]
		}
	}
	if gotPi == nil || gotPi.ID != piFirst.AlertID || gotPi.State != "open" {
		t.Fatalf("pi AlertID/state changed while still failing: got %+v, want %q", gotPi, piFirst.AlertID)
	}
	if gotClaude == nil || gotClaude.ID != claudeFirst.AlertID || gotClaude.State != "open" {
		t.Fatalf("claude AlertID/state changed while still failing: got %+v, want %q", gotClaude, claudeFirst.AlertID)
	}

	// 4. Reopening pi via drain.backend-probe (success == true) resolves pi's episode as
	// condition-cleared while leaving claude open.
	now = now.Add(5 * time.Minute)
	appendProbe(primaryBack, true, "run-item-1-a1", "ok", now)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	stAfterProbe, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(stAfterProbe.Alerts) != 1 || stAfterProbe.Alerts[0].Subject != secondaryBck || stAfterProbe.Alerts[0].ID != claudeFirst.AlertID {
		t.Fatalf("want only %s (%s) remaining open after %s probe succeeded, got %+v", secondaryBck, claudeFirst.AlertID, primaryBack, stAfterProbe.Alerts)
	}
	var state, resolvedReason string
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(
			`SELECT state, COALESCE(resolved_reason, '') FROM alert_episodes WHERE alert_id = ?`,
			piFirst.AlertID,
		).Scan(&state, &resolvedReason)
	}); err != nil {
		t.Fatal(err)
	}
	if state != "resolved" || resolvedReason != "condition-cleared" {
		t.Fatalf("first pi episode state=%q resolved_reason=%q, want resolved/condition-cleared", state, resolvedReason)
	}

	// 5. A later failed probe reuses the unsettled episode, now naming the
	// second closing run and probe summary, and a non-interrupted non-closing
	// drain.backend-outcome clears it.
	now = now.Add(75 * time.Minute)
	secondSummary := "probe exit 1: upstream gateway timeout"
	appendOutcome(primaryBack, "infrastructure", true, "closed a third time", true, now)
	appendProbe(primaryBack, false, "run-item-2-a1", secondSummary, now)
	afterSecondClose := evaluatePending()
	stSecondClose, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(stSecondClose.Alerts) != 2 {
		t.Fatalf("want 2 open episodes after second %s failed probe, got %+v", primaryBack, stSecondClose.Alerts)
	}
	var piSecond watch.Notice
	for _, n := range afterSecondClose {
		if n.Bundle.Subject == primaryBack {
			piSecond = n
			break
		}
	}
	if piSecond.AlertID != piFirst.AlertID {
		t.Fatalf("second %s failed probe did not reuse the unsettled episode: first=%q notices=%+v", primaryBack, piFirst.AlertID, afterSecondClose)
	}
	if !strings.Contains(piSecond.Bundle.Guidance.Summary, "run-item-2-a1") ||
		!strings.Contains(piSecond.Bundle.Guidance.Summary, "upstream gateway timeout") {
		t.Fatalf("second episode summary missing run or probe summary: %q", piSecond.Bundle.Guidance.Summary)
	}

	now = now.Add(10 * time.Minute)
	appendOutcome(primaryBack, "answered", false, "", false, now)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if stAfterOutcome, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil }); err != nil || len(stAfterOutcome.Alerts) != 1 {
		t.Fatalf("want %s resolved after non-interrupted non-closing outcome, got %+v (err=%v)", primaryBack, stAfterOutcome.Alerts, err)
	}
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(
			`SELECT state, COALESCE(resolved_reason, '') FROM alert_episodes WHERE alert_id = ?`,
			piSecond.AlertID,
		).Scan(&state, &resolvedReason)
	}); err != nil {
		t.Fatal(err)
	}
	if state != "resolved" || resolvedReason != "condition-cleared" {
		t.Fatalf("second pi episode state=%q resolved_reason=%q, want resolved/condition-cleared", state, resolvedReason)
	}
}
