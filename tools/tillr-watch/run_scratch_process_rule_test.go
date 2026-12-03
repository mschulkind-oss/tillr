package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-watch/internal/wire"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestRunScratchProcessLiveRule(t *testing.T) {
	const ruleID = "drain-run-scratch-process-live"
	const runID = "run-leak-1"

	allRules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(allRules, func(r watch.Rule) bool { return r.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule in rules/", ruleID)
	}
	rule := allRules[idx]
	if reason := rule.UnevaluatedReason(); reason != "" {
		t.Fatalf("rule %s is unevaluated: %s", ruleID, reason)
	}
	if rule.Scope != "core" || rule.Severity != "warning" || !rule.Enabled ||
		rule.Delivery.Remediation != watch.RemediationEscalate ||
		rule.Delivery.Receiver != "operator-session" ||
		!slices.Equal(rule.Reads.Events, []string{wire.RunScratchProcessKind}) ||
		len(rule.Reads.Projections) != 0 ||
		rule.When.GroupBy != "run_id" ||
		rule.When.Pattern != watch.PredicateMatch ||
		rule.When.Window != 0 ||
		rule.When.Match == nil ||
		rule.When.ClearWhen == nil ||
		!slices.Equal(rule.When.Fingerprint, []string{"process_keys"}) {
		t.Fatalf("unexpected %s configuration: %+v", ruleID, rule)
	}
	for _, name := range []string{"item_id", "lane_id", "scratch_dir", "process_keys"} {
		if rule.Variables[name] != name {
			t.Fatalf("variable %s = %q, want %q", name, rule.Variables[name], name)
		}
	}

	var lintOut, lintErr bytes.Buffer
	if code := run(t.Context(), []string{"lint", "../.."}, &lintOut, &lintErr); code != 0 {
		t.Fatalf("tillr watch lint failed (%d): stdout=%q stderr=%q", code, lintOut.String(), lintErr.String())
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, event_seq) VALUES ('item-1', 'open item', 'in-queue', 0, 0), ('item-fix', 'tracking item', 'in-queue', 0, 0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: []watch.Rule{rule}, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	appendFact := func(liveCount int, keys, summary string) {
		t.Helper()
		now = now.Add(time.Minute)
		body, err := json.Marshal(map[string]any{
			"session_id":      "s1",
			"run_id":          runID,
			"item_id":         "item-1",
			"lane_id":         "lane-7",
			"scratch_dir":     "/lanes/lane-7/durable/" + runID,
			"live_count":      liveCount,
			"process_keys":    keys,
			"process_summary": summary,
		})
		if err != nil {
			t.Fatal(err)
		}
		id := runID
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: wire.RunScratchProcessKind, ObjectType: "run", ObjectID: &id, At: now, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	pending := func() []watch.Notice {
		t.Helper()
		results, err := e.EvaluateRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, res := range results {
			if res.ID == ruleID && (res.Diagnostic() != "" || res.Skipped != 0) {
				t.Fatalf("unexpected %s evaluation result: %+v", ruleID, res)
			}
		}
		notices, err := e.Pending(ctx, "operator-session")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}
	episode := func() (state, fingerprint string) {
		t.Helper()
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT state, condition_fingerprint FROM alert_episodes WHERE rule_id = ? AND subject_key = ?`, ruleID, runID).Scan(&state, &fingerprint)
		}); err != nil {
			t.Fatal(err)
		}
		return state, fingerprint
	}

	// A cleared event before any live one opens nothing.
	appendFact(0, "", "")
	if got := pending(); len(got) != 0 {
		t.Fatalf("expected no notice for live_count == 0, got %+v", got)
	}

	// live_count > 0 opens one episode grouped by run_id.
	appendFact(1, "101:5000", "101 (sleep 900)")
	got := pending()
	if len(got) != 1 || got[0].Bundle.RuleID != ruleID || got[0].Bundle.Subject != runID {
		t.Fatalf("expected 1 %s notice for %s, got %+v", ruleID, runID, got)
	}
	g := got[0].Bundle.Guidance
	if !strings.Contains(g.Summary, "lane-7") || !strings.Contains(g.Summary, "101 (sleep 900)") ||
		!strings.Contains(strings.Join(g.Check, " "), "101:5000") ||
		!strings.Contains(strings.Join(g.Check, " "), "item-1") {
		t.Fatalf("unexpected guidance: %+v", g)
	}
	alertID := got[0].AlertID
	state, fp1 := episode()
	if state != "open" || fp1 == "" {
		t.Fatalf("episode state=%q fingerprint=%q, want open with fingerprint", state, fp1)
	}

	// The episode stays open when the item reaches a terminal state.
	for _, terminal := range []string{"landed", "closed"} {
		now = now.Add(time.Minute)
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'item-1'`, terminal)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if got := pending(); len(got) != 1 || got[0].AlertID != alertID {
			t.Fatalf("episode must stay open with item %s, got %+v", terminal, got)
		}
		if state, _ := episode(); state != "open" {
			t.Fatalf("episode state with item %s = %q, want open", terminal, state)
		}
	}

	// silence --until-change holds while process_keys is unchanged and reopens when it changes.
	if _, err := e.Silence(ctx, watch.SilenceOptions{
		AlertID: alertID, By: "operator", ItemID: "item-fix", Reason: "known leak",
		UntilChange: true, Cause: "detached test binary", Evidence: "process_keys 101:5000",
	}); err != nil {
		t.Fatal(err)
	}
	appendFact(1, "101:5000", "101 (sleep 900)")
	_ = pending()
	if state, _ := episode(); state != "silenced" {
		t.Fatalf("episode state after unchanged process_keys = %q, want silenced", state)
	}
	appendFact(2, "101:5000,102:5001", "101 (sleep 900), 102 (sleep 901)")
	got = pending()
	state, fp2 := episode()
	if state != "open" || fp2 == fp1 {
		t.Fatalf("after process_keys change: state=%q fingerprint %q -> %q, want open with new fingerprint", state, fp1, fp2)
	}
	if len(got) != 1 || got[0].AlertID != alertID {
		t.Fatalf("expected reopened alert %s in pending, got %+v", alertID, got)
	}
	var cause string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT json_extract(payload,'$.cause') FROM events WHERE kind='watch.alert.reopened'`).Scan(&cause)
	}); err != nil || cause != "fingerprint-changed" {
		t.Fatalf("reopen cause = %q (err=%v), want fingerprint-changed", cause, err)
	}

	// live_count == 0 resolves the episode as condition-cleared.
	appendFact(0, "", "")
	_ = pending()
	var resolvedState, reason string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state, COALESCE(resolved_reason, '') FROM alert_episodes WHERE rule_id = ? AND subject_key = ?`, ruleID, runID).Scan(&resolvedState, &reason)
	}); err != nil {
		t.Fatal(err)
	}
	if resolvedState != "resolved" || reason != "condition-cleared" {
		t.Fatalf("state=%q reason=%q, want resolved/condition-cleared", resolvedState, reason)
	}
}
