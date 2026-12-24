package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/mschulkind-oss/tillr-watch/internal/wire"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestDrainItemFifthAttemptRule(t *testing.T) {
	const (
		ruleID       = "drain-item-fifth-attempt"
		stepRuleID   = "drain-repeated-step-dispatches"
		allocateKind = "run.allocate"
		landingKind  = "land.landing"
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
	for _, text := range append([]string{rule.Guidance.Summary}, append(slices.Clone(rule.Guidance.Check), rule.Guidance.Do...)...) {
		if strings.Contains(strings.ToLower(text), "expected") {
			t.Fatalf("%s guidance contains 'expected': %q", ruleID, text)
		}
	}

	scratchDir := t.TempDir()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(scratchDir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	now := time.Date(2026, 11, 23, 2, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: []watch.Rule{rule}, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	appendAllocateTo := func(st *store.Store, runID, itemID, node, laneID string, attempt int, at time.Time) {
		t.Helper()
		payload := map[string]any{
			"run_id":     runID,
			"item_id":    itemID,
			"backend":    "pi-plan",
			"lane_id":    laneID,
			"started_at": at.UTC().Format(time.RFC3339),
		}
		if attempt > 0 {
			payload["attempt"] = attempt
			payload["post_landing_attempt"] = attempt
		}
		if node != "" {
			payload["seat"] = "plan"
			payload["workflow"] = "planned-build@v1"
			payload["node"] = node
		}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		lane := laneID
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				Kind:       allocateKind,
				ObjectType: "lane",
				ObjectID:   &lane,
				At:         at,
				Payload:    body,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	appendAllocate := func(runID, itemID, node, laneID string, attempt int, at time.Time) {
		t.Helper()
		appendAllocateTo(s, runID, itemID, node, laneID, attempt, at)
	}
	appendRefusalTo := func(st *store.Store, runID, itemID, step string, attempt, streak int, at time.Time) {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"run_id": runID, "item_id": itemID, "step": step, "detail": "same " + step,
			"attempt": attempt, "post_landing_attempt": attempt,
			"consecutive_refusal_attempts": streak,
		})
		if err != nil {
			t.Fatal(err)
		}
		obj := runID
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: "drain.refusal", ObjectType: "run", ObjectID: &obj, At: at, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	appendRefusal := func(runID, itemID, step string, attempt, streak int, at time.Time) {
		t.Helper()
		appendRefusalTo(s, runID, itemID, step, attempt, streak, at)
	}
	appendLandedTo := func(st *store.Store, itemID, runID string, at time.Time) {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"landing_id":   "landing_" + itemID + "_1",
			"item_id":      itemID,
			"run_id":       runID,
			"verdict_id":   "verdict_" + runID,
			"result":       wire.ResultLanded,
			"base_sha":     "1111111111111111111111111111111111111111",
			"head_sha":     "2222222222222222222222222222222222222222",
			"trunk_before": "1111111111111111111111111111111111111111",
			"trunk_after":  "3333333333333333333333333333333333333333",
		})
		if err != nil {
			t.Fatal(err)
		}
		objID := "landing_" + itemID + "_1"
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				Kind:       landingKind,
				ObjectType: "landing",
				ObjectID:   &objID,
				At:         at,
				Payload:    body,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	setItemState := func(st *store.Store, itemID, state string) {
		t.Helper()
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(
				`INSERT INTO items (item_id, title, state, updated_at) VALUES (?, ?, ?, ?)
				 ON CONFLICT(item_id) DO UPDATE SET state = excluded.state, updated_at = excluded.updated_at`,
				itemID, itemID, state, now.UnixMilli(),
			)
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
		if len(results) != 1 || results[0].ID != ruleID || results[0].Diagnostic() != "" || results[0].Skipped != 0 {
			t.Fatalf("unexpected evaluation results: %+v", results)
		}
		notices, err := e.Pending(ctx, "foreground")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}

	if notices := pending(); len(notices) != 0 {
		t.Fatalf("empty store opened notices: %+v", notices)
	}

	// 1. Attempts 1..4 stay quiet across workflow nodes, graph revisions, restarts,
	// judge/cfix suffixes, non-workflow runs, and item IDs that themselves contain -a5.
	const incidentItem = "item-request-f47a9d41f7"
	for attempt := 1; attempt <= 4; attempt++ {
		if attempt > 1 {
			now = now.Add(4 * time.Hour)
		}
		appendAllocate(fmt.Sprintf("run-%s-a%d-n1", incidentItem, attempt), incidentItem, "plan", "lane-3", attempt, now)
		appendAllocate(fmt.Sprintf("run-%s-a%d-n2-g1-0123abcd", incidentItem, attempt), incidentItem, "work/piece-1", "lane-3", attempt, now.Add(5*time.Minute))
		appendAllocate(fmt.Sprintf("run-%s-a%d-n2-g1-0123abcd-restart", incidentItem, attempt), incidentItem, "work/piece-1", "lane-3", attempt, now.Add(10*time.Minute))
		appendAllocate(fmt.Sprintf("run-%s-a%d-n2-g1-0123abcd-002-failover", incidentItem, attempt), incidentItem, "work/piece-1", "lane-3", attempt, now.Add(11*time.Minute))
		appendAllocate(fmt.Sprintf("run-%s-a%d-n3-judge", incidentItem, attempt), incidentItem, "verify", "lane-3", attempt, now.Add(15*time.Minute))
		appendAllocate(fmt.Sprintf("run-%s-a%d-n3-cfix", incidentItem, attempt), incidentItem, "verify", "lane-3", attempt, now.Add(20*time.Minute))
		appendAllocate(fmt.Sprintf("run-item-plain-a%d", attempt), "item-plain", "", "lane-2", attempt, now.Add(25*time.Minute))
		appendAllocate(fmt.Sprintf("run-item-a5-a%d-n1", attempt), "item-a5", "plan", "lane-4", attempt, now.Add(30*time.Minute))
		appendAllocate(fmt.Sprintf("run-item-a5-fix-a%d-n1", attempt), "item-a5-fix", "plan", "lane-4", attempt, now.Add(35*time.Minute))
		now = now.Add(40 * time.Minute)
		if notices := pending(); len(notices) != 0 {
			t.Fatalf("attempt %d (< 5) should stay quiet, got %+v", attempt, notices)
		}
	}

	// 2. Starting the 5th attempt hours/days after earlier attempts opens one warning
	// alert naming the item, run ID, lane, and guidance to read why each previous attempt ended.
	now = now.Add(18 * time.Hour)
	fifthRun := fmt.Sprintf("run-%s-a5-n1", incidentItem)
	appendAllocate(fifthRun, incidentItem, "plan", "lane-5", 5, now)
	// The refusal carries the seat and dispatch reason, so the alert tells a repeated
	// split-call assessment from a repeated build.
	fifthBody, err := json.Marshal(map[string]any{
		"run_id": fifthRun, "item_id": incidentItem, "step": "gate", "detail": "same gate",
		"attempt": 5, "post_landing_attempt": 5, "consecutive_refusal_attempts": 5,
		"seat": "designer", "dispatch_reason": "split-call assessment",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: "drain.refusal", ObjectType: "run", ObjectID: &fifthRun, At: now, Payload: fifthBody})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	first := pending()
	if len(first) != 1 || first[0].Bundle.RuleID != ruleID || first[0].Bundle.Subject != incidentItem || first[0].Bundle.Severity != "warning" {
		t.Fatalf("want one warning notice for %s on 5th attempt, got %+v", incidentItem, first)
	}
	guidance := first[0].Bundle.Guidance
	checkText := strings.Join(guidance.Check, " ")
	doText := strings.Join(guidance.Do, " ")
	allGuidanceLower := strings.ToLower(guidance.Summary + "\n" + checkText + "\n" + doText)
	for _, want := range []string{incidentItem, "attempt 5", fifthRun, "seat designer", "dispatch split-call assessment"} {
		if !strings.Contains(guidance.Summary, want) {
			t.Fatalf("summary %q does not name %q", guidance.Summary, want)
		}
	}
	if !strings.Contains(checkText, "tillr drain why "+incidentItem) ||
		!strings.Contains(allGuidanceLower, "historical tooling obstacles") ||
		!strings.Contains(allGuidanceLower, "changed spec-correction continuations") ||
		!strings.Contains(allGuidanceLower, "consecutive identical") {
		t.Fatalf("guidance does not distinguish the repeated ending from unrelated attempt history: %+v", guidance)
	}

	// 3. Later nodes within attempt 5 and further attempts up to attempt 26 (even >24h later)
	// keep the single open episode without opening duplicate notices.
	now = now.Add(10 * time.Minute)
	appendAllocate(fmt.Sprintf("run-%s-a5-n2", incidentItem), incidentItem, "work", "lane-5", 5, now)
	for attempt := 6; attempt <= 26; attempt++ {
		now = now.Add(2 * time.Hour)
		appendAllocate(fmt.Sprintf("run-%s-a%d-n1", incidentItem, attempt), incidentItem, "plan", "lane-5", attempt, now)
	}
	continued := pending()
	if len(continued) != 1 || continued[0].AlertID != first[0].AlertID {
		t.Fatalf("attempts 6..26 should keep one episode open: first=%+v continued=%+v", first, continued)
	}

	// 4. Non-workflow a5, node-reusing a5-n2, and long truncated-slug item IDs also fire,
	// and land.landing == "landed" or terminal item state resolves their episodes.
	longItem := "item-doc-" + strings.Repeat("very-long-slug-segment-", 3) + "tail"
	sum := sha256.Sum256([]byte(longItem))
	digest := hex.EncodeToString(sum[:8])
	keep := 56 - 1 - len(digest)
	longSlug := strings.TrimRight(longItem[:keep], "-") + "-" + digest

	setItemState(s, "item-reused", "in-queue")
	setItemState(s, longItem, "in-queue")
	setItemState(s, "item-already-closed", "closed")

	now = now.Add(time.Minute)
	appendAllocate("run-item-plain-a5", "item-plain", "", "lane-2", 5, now)
	appendAllocate("run-item-reused-a5-n2", "item-reused", "work", "lane-6", 5, now)
	appendAllocate("run-"+longSlug+"-a5-n1", longItem, "plan", "lane-7", 5, now)
	appendAllocate("run-item-already-closed-a5-n1", "item-already-closed", "plan", "lane-8", 5, now)
	appendRefusal("run-item-plain-a5", "item-plain", "gate", 5, 5, now)
	appendRefusal("run-item-reused-a5-n2", "item-reused", "gate", 5, 5, now)
	appendRefusal("run-"+longSlug+"-a5-n1", longItem, "gate", 5, 5, now)
	appendRefusal("run-item-already-closed-a5-n1", "item-already-closed", "gate", 5, 5, now)

	multi := pending()
	gotSubjects := make([]string, 0, len(multi))
	for _, n := range multi {
		gotSubjects = append(gotSubjects, n.Bundle.Subject)
	}
	slices.Sort(gotSubjects)
	wantSubjects := []string{incidentItem, longItem, "item-plain", "item-reused"}
	slices.Sort(wantSubjects)
	if !slices.Equal(gotSubjects, wantSubjects) {
		t.Fatalf("open subjects = %v, want %v (closed item must stay suppressed)", gotSubjects, wantSubjects)
	}

	// Landing incidentItem via land.landing clears its episode; closing item-reused and
	// landing longItem in items resolve their episodes with item-closed / item-landed.
	now = now.Add(time.Minute)
	appendLandedTo(s, incidentItem, fmt.Sprintf("run-%s-a26-n1", incidentItem), now)
	setItemState(s, "item-reused", "closed")
	setItemState(s, longItem, "landed")

	afterResolve := pending()
	if len(afterResolve) != 1 || afterResolve[0].Bundle.Subject != "item-plain" {
		t.Fatalf("want only item-plain still open after landing/closing others, got %+v", afterResolve)
	}

	// 5. All-rules evaluation across config/tillr/watch:
	// (a) Five rapid node restarts inside attempt 1 open only drain-repeated-step-dispatches.
	// (b) Five attempts spread 3 hours apart open only drain-item-fifth-attempt.
	allStore, err := store.Open(ctx, filepath.Join(scratchDir, "all-rules.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { allStore.Close() })
	allNow := time.Date(2026, 11, 23, 8, 0, 0, 0, time.UTC)
	allEval := watch.Evaluator{Store: allStore, Rules: rules, Clock: func() time.Time { return allNow }}
	if _, err := allEval.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}

	rapidIDs := []string{
		"run-item-rapid-a1-n3",
		"run-item-rapid-a1-n3-failover",
		"run-item-rapid-a1-n3-002-failover",
		"run-item-rapid-a1-n3-003-failover",
		"run-item-rapid-a1-n3-004-failover",
	}
	for i, rid := range rapidIDs {
		appendAllocateTo(allStore, rid, "item-rapid", "verify", "express-1", 1, allNow.Add(-time.Duration(5-i)*time.Minute))
	}
	for attempt := 1; attempt <= 5; attempt++ {
		if attempt > 1 {
			allNow = allNow.Add(3 * time.Hour)
		}
		appendAllocateTo(allStore, fmt.Sprintf("run-item-spread-a%d-n1", attempt), "item-spread", "plan", "lane-1", attempt, allNow)
		if attempt == 5 {
			appendRefusalTo(allStore, fmt.Sprintf("run-item-spread-a%d-n1", attempt), "item-spread", "gate", attempt, 5, allNow)
		}
	}
	// At allNow (+12h), item-rapid's 10m window has aged out while item-spread's 5th attempt just started.
	skipped, err := allEval.Evaluate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if skipped[ruleID] != 0 || skipped[stepRuleID] != 0 {
		t.Fatalf("expected 0 skipped events, got %+v", skipped)
	}
	spreadNotices, err := allEval.Pending(ctx, "foreground")
	if err != nil {
		t.Fatal(err)
	}
	if len(spreadNotices) != 1 || spreadNotices[0].Bundle.RuleID != ruleID || spreadNotices[0].Bundle.Subject != "item-spread" {
		t.Fatalf("want only %s for item-spread across config/tillr/watch, got %+v", ruleID, spreadNotices)
	}

	// 6. tillr watch lint passes on the repository with all backend policies.
	root := filepath.Clean(filepath.Join("..", ".."))
	policies, err := filepath.Glob(filepath.Join(root, "config", "tillr", "backend-policy*.json"))
	if err != nil || len(policies) == 0 {
		t.Fatalf("glob policies: %v (len=%d)", err, len(policies))
	}
	slices.Sort(policies)
	lintArgs := []string{"lint", root}
	for _, p := range policies {
		lintArgs = append(lintArgs, "--policy", p)
	}
	var lintOut, lintErr bytes.Buffer
	if code := run(t.Context(), lintArgs, &lintOut, &lintErr); code != 0 || lintErr.Len() != 0 {
		t.Fatalf("tillr watch lint failed: code=%d stdout=%q stderr=%q", code, lintOut.String(), lintErr.String())
	}
}

func TestDrainItemFifthAttemptRuleSettleSuppressesUntilNextMilestone(t *testing.T) {
	const (
		ruleID       = "drain-item-fifth-attempt"
		allocateKind = "run.allocate"
		itemID       = "item-planned-build"
		trackItemID  = "item-track-cause"
	)

	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(rule watch.Rule) bool { return rule.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule in rules/", ruleID)
	}
	rule := rules[idx]

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	now := time.Date(2026, 11, 27, 15, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: []watch.Rule{rule}, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, id := range []string{itemID, trackItemID} {
			if _, err := tx.Exec(
				`INSERT INTO items (item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', ?)`,
				id, id, now.UnixMilli(),
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	appendAllocate := func(runID, seat, node, laneID string, attempt int, at time.Time) {
		t.Helper()
		payload := map[string]any{
			"run_id":               runID,
			"item_id":              itemID,
			"attempt":              attempt,
			"post_landing_attempt": attempt,
			"backend":              "pi-" + seat,
			"lane_id":              laneID,
			"seat":                 seat,
			"workflow":             "planned-build@v1",
			"node":                 node,
			"started_at":           at.UTC().Format(time.RFC3339),
		}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		lane := laneID
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				Kind:       allocateKind,
				ObjectType: "lane",
				ObjectID:   &lane,
				At:         at,
				Payload:    body,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	evalAndPending := func() []watch.Notice {
		t.Helper()
		results, err := e.EvaluateRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(results) != 1 || results[0].ID != ruleID || results[0].Diagnostic() != "" || results[0].Skipped != 0 {
			t.Fatalf("unexpected evaluation results: %+v", results)
		}
		notices, err := e.Pending(ctx, "foreground")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}

	episodeCounts := func() (episodes, reopened int) {
		t.Helper()
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			if err := r.QueryRow(`SELECT COUNT(*) FROM alert_episodes WHERE rule_id = ? AND subject_key = ?`, ruleID, itemID).Scan(&episodes); err != nil {
				return err
			}
			return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'watch.alert.reopened'`).Scan(&reopened)
		}); err != nil {
			t.Fatal(err)
		}
		return episodes, reopened
	}

	// Attempt 5 opens one warning alert (even when starting on -n2 or a hashed run ID).
	now = now.Add(5 * time.Minute)
	appendAllocate(fmt.Sprintf("run-%s-a5-n2", itemID), "plan", "plan", "lane-1", 5, now)
	body, err := json.Marshal(map[string]any{"item_id": itemID, "post_landing_attempt": 5, "consecutive_refusal_attempts": 5, "step": "gate", "detail": "same gate"})
	if err != nil {
		t.Fatal(err)
	}
	obj := fmt.Sprintf("run-%s-a5-n2", itemID)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: "drain.refusal", ObjectType: "run", ObjectID: &obj, At: now, Payload: body})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	first := evalAndPending()
	if len(first) != 1 || first[0].Bundle.RuleID != ruleID || first[0].Bundle.Subject != itemID {
		t.Fatalf("attempt 5: want 1 notice for %s, got %+v", itemID, first)
	}
	alertID := first[0].AlertID

	// Settle the alert after attempt 5.
	now = now.Add(5 * time.Minute)
	if err := e.Settle(ctx, alertID, watch.SettleOptions{
		By:       "operator",
		Outcome:  "fix-fault",
		ItemID:   trackItemID,
		Cause:    "planned build went to design seat before retrying",
		Evidence: "inspected run logs for attempts 1-5",
	}); err != nil {
		t.Fatal(err)
	}

	// Same-attempt nodes (-n2, -n3, -n4), retries/judge/cfix, and attempts 6 through 9
	// must neither open a new alert nor reopen the settled episode.
	quietRuns := []struct {
		runID   string
		seat    string
		node    string
		attempt int
	}{
		{fmt.Sprintf("run-%s-a5-n3", itemID), "build", "work", 5},
		{fmt.Sprintf("run-%s-a5-n4", itemID), "verify", "verify", 5},
		{fmt.Sprintf("run-%s-a5-n1-restart", itemID), "plan", "plan", 5},
		{fmt.Sprintf("run-%s-a5-n1-002-failover", itemID), "plan", "plan", 5},
		{fmt.Sprintf("run-%s-a5-n3-judge", itemID), "verify", "verify", 5},
		{fmt.Sprintf("run-%s-a5-n3-cfix", itemID), "verify", "verify", 5},
		{fmt.Sprintf("run-%s-a6-n1", itemID), "design", "design", 6},
		{fmt.Sprintf("run-%s-a6-n2", itemID), "build", "work", 6},
		{fmt.Sprintf("run-%s-a7-n1", itemID), "plan", "plan", 7},
		{fmt.Sprintf("run-%s-a7-n2", itemID), "build", "work", 7},
		{fmt.Sprintf("run-%s-a8-n1", itemID), "plan", "plan", 8},
		{fmt.Sprintf("run-%s-a8-n2", itemID), "build", "work", 8},
		{fmt.Sprintf("run-%s-a9-n1", itemID), "plan", "plan", 9},
	}
	for _, qr := range quietRuns {
		now = now.Add(4 * time.Minute)
		appendAllocate(qr.runID, qr.seat, qr.node, "lane-1", qr.attempt, now)
		if notices := evalAndPending(); len(notices) != 0 {
			t.Fatalf("after settlement on attempt 5, %s unexpectedly opened/reopened notice: %+v", qr.runID, notices)
		}
	}
	if episodes, reopened := episodeCounts(); episodes != 1 || reopened != 0 {
		t.Fatalf("attempts 6..9 after settlement: episodes=%d reopened=%d, want 1 and 0", episodes, reopened)
	}

	// Reaching attempt 10 (five more attempts since the settled milestone) is
	// materially new and reopens the episode with a foreground notice.
	now = now.Add(4 * time.Minute)
	tenthRun := fmt.Sprintf("run-%s-a10-n1", itemID)
	appendAllocate(tenthRun, "plan", "plan", "lane-1", 10, now)
	body, err = json.Marshal(map[string]any{"item_id": itemID, "post_landing_attempt": 10, "consecutive_refusal_attempts": 10, "step": "gate", "detail": "same gate"})
	if err != nil {
		t.Fatal(err)
	}
	obj = tenthRun
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: "drain.refusal", ObjectType: "run", ObjectID: &obj, At: now, Payload: body})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reopenedNotices := evalAndPending()
	if len(reopenedNotices) != 1 || reopenedNotices[0].AlertID != alertID {
		t.Fatalf("attempt 10 should reopen settled alert %s, got %+v", alertID, reopenedNotices)
	}
	if !strings.Contains(reopenedNotices[0].Bundle.Guidance.Summary, tenthRun) {
		t.Fatalf("reopened summary %q does not name %q", reopenedNotices[0].Bundle.Guidance.Summary, tenthRun)
	}
	if episodes, reopened := episodeCounts(); episodes != 1 || reopened != 1 {
		t.Fatalf("after attempt 10: episodes=%d reopened=%d, want 1 and 1", episodes, reopened)
	}
}

func TestDrainItemFifthAttemptRulePostLandingAttempts(t *testing.T) {
	const (
		ruleID       = "drain-item-fifth-attempt"
		allocateKind = "run.allocate"
		landingKind  = "land.landing"
		itemID       = "item-design-multi-stage"
	)

	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(rule watch.Rule) bool { return rule.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule in rules/", ruleID)
	}
	rule := rules[idx]

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: []watch.Rule{rule}, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO items (item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', ?)`,
			itemID, itemID, now.UnixMilli(),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	appendAllocate := func(runID string, attempt, postLandingAttempt int, at time.Time) {
		t.Helper()
		payload := map[string]any{
			"run_id":               runID,
			"item_id":              itemID,
			"attempt":              attempt,
			"post_landing_attempt": postLandingAttempt,
			"backend":              "pi-build",
			"lane_id":              "lane-1",
			"seat":                 "build",
			"workflow":             "planned-build@v1",
			"node":                 "work",
			"started_at":           at.UTC().Format(time.RFC3339),
		}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		lane := "lane-1"
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				Kind:       allocateKind,
				ObjectType: "lane",
				ObjectID:   &lane,
				At:         at,
				Payload:    body,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	appendLanding := func(runID, result string, at time.Time) {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"landing_id":   "landing_" + runID,
			"item_id":      itemID,
			"run_id":       runID,
			"verdict_id":   "verdict_" + runID,
			"result":       result,
			"base_sha":     "1111111111111111111111111111111111111111",
			"head_sha":     "2222222222222222222222222222222222222222",
			"trunk_before": "1111111111111111111111111111111111111111",
			"trunk_after":  "3333333333333333333333333333333333333333",
		})
		if err != nil {
			t.Fatal(err)
		}
		objID := "landing_" + runID
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				Kind:       landingKind,
				ObjectType: "landing",
				ObjectID:   &objID,
				At:         at,
				Payload:    body,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	evalAndPending := func() []watch.Notice {
		t.Helper()
		results, err := e.EvaluateRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(results) != 1 || results[0].ID != ruleID || results[0].Diagnostic() != "" || results[0].Skipped != 0 {
			t.Fatalf("unexpected evaluation results: %+v", results)
		}
		notices, err := e.Pending(ctx, "foreground")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}

	// Stage 1: attempts 1..3, landing cleanly on attempt 3.
	for attempt := 1; attempt <= 3; attempt++ {
		now = now.Add(time.Hour)
		appendAllocate(fmt.Sprintf("run-%s-a%d-n1", itemID, attempt), attempt, attempt, now)
		if notices := evalAndPending(); len(notices) != 0 {
			t.Fatalf("stage 1 attempt %d should stay quiet, got %+v", attempt, notices)
		}
	}
	now = now.Add(10 * time.Minute)
	appendLanding(fmt.Sprintf("run-%s-a3-n1", itemID), wire.ResultLanded, now)
	if notices := evalAndPending(); len(notices) != 0 {
		t.Fatalf("after clean landing, expected 0 notices, got %+v", notices)
	}

	// Stage 2 (reopened / next stage): cumulative attempts 4..7 have post_landing_attempt 1..4.
	// Cumulative attempt 5 (post_landing_attempt 2) must NOT false-alert 'without landing'.
	for postAttempt := 1; postAttempt <= 4; postAttempt++ {
		now = now.Add(time.Hour)
		cumAttempt := 3 + postAttempt
		appendAllocate(fmt.Sprintf("run-%s-a%d-n1", itemID, cumAttempt), cumAttempt, postAttempt, now)
		if notices := evalAndPending(); len(notices) != 0 {
			t.Fatalf("post-landing attempt %d (cumulative %d) should stay quiet, got %+v", postAttempt, cumAttempt, notices)
		}
	}

	// Post-landing attempt 5 (cumulative attempt 8) DOES fire the warning alert.
	now = now.Add(time.Hour)
	eighthRun := fmt.Sprintf("run-%s-a8-n1", itemID)
	appendAllocate(eighthRun, 8, 5, now)
	body, err := json.Marshal(map[string]any{"item_id": itemID, "post_landing_attempt": 5, "consecutive_refusal_attempts": 5, "step": "gate", "detail": "same gate"})
	if err != nil {
		t.Fatal(err)
	}
	obj := eighthRun
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: "drain.refusal", ObjectType: "run", ObjectID: &obj, At: now, Payload: body})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	notices := evalAndPending()
	if len(notices) != 1 || notices[0].Bundle.RuleID != ruleID || notices[0].Bundle.Subject != itemID {
		t.Fatalf("post-landing attempt 5 (cumulative 8): want 1 notice for %s, got %+v", itemID, notices)
	}
	if !strings.Contains(notices[0].Bundle.Guidance.Summary, "attempt 5") || !strings.Contains(notices[0].Bundle.Guidance.Summary, eighthRun) {
		t.Fatalf("summary %q does not name attempt 5 and %q", notices[0].Bundle.Guidance.Summary, eighthRun)
	}
}

func TestDrainItemFifthAttemptRuleResolvesOnHoldAndReopensAtNextMilestone(t *testing.T) {
	const (
		ruleID     = "drain-item-fifth-attempt"
		itemID     = "item-request-held-a5"
		firstRun   = "run-item-request-held-a5-a5-n1"
		retryRun   = "run-item-request-held-a5-a10-n1"
		holdKind   = "drain.operator-hold"
		holdClear  = "drain.operator-hold-cleared"
		allocKind  = "run.allocate"
		holdReason = "retry-circuit-breaker"
	)

	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(rule watch.Rule) bool { return rule.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule in config/tillr/watch", ruleID)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: []watch.Rule{rules[idx]}, Clock: func() time.Time { return now }}
	pending := func() []watch.Notice {
		t.Helper()
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		notices, err := e.Pending(ctx, "foreground")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}
	appendEvent := func(kind, objectType, objectID string, payload map[string]any) {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: objectType, ObjectID: &objectID, At: now, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	allocate := func(runID string, attempt int) {
		t.Helper()
		appendEvent(allocKind, "lane", "lane-5", map[string]any{
			"run_id": runID, "item_id": itemID, "backend": "pi-plan", "lane_id": "lane-5",
			"started_at": now.UTC().Format(time.RFC3339), "attempt": attempt, "post_landing_attempt": attempt,
			"seat": "plan", "workflow": "planned-build@v1", "node": "plan",
		})
	}

	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= 4; attempt++ {
		allocate(fmt.Sprintf("run-item-request-held-a5-a%d-n1", attempt), attempt)
		now = now.Add(time.Hour)
	}
	allocate(firstRun, 5)
	body, err := json.Marshal(map[string]any{"item_id": itemID, "post_landing_attempt": 5, "consecutive_refusal_attempts": 5, "step": "gate", "detail": "same gate"})
	if err != nil {
		t.Fatal(err)
	}
	obj := firstRun
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: "drain.refusal", ObjectType: "run", ObjectID: &obj, At: now, Payload: body})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	open := pending()
	if len(open) != 1 || open[0].Bundle.Subject != itemID {
		t.Fatalf("want one fifth-attempt notice for %s, got %+v", itemID, open)
	}

	now = now.Add(time.Hour)
	appendEvent(holdKind, "item", itemID, map[string]any{"item_id": itemID, "reason": holdReason, "mover": "operator"})
	if held := pending(); len(held) != 0 {
		t.Fatalf("held subject must resolve its fifth-attempt episode, got %+v", held)
	}

	now = now.Add(time.Hour)
	appendEvent(holdClear, "item", itemID, map[string]any{"item_id": itemID})
	for attempt := 6; attempt <= 9; attempt++ {
		now = now.Add(time.Hour)
		allocate(fmt.Sprintf("run-item-request-held-a5-a%d-n1", attempt), attempt)
	}
	if quiet := pending(); len(quiet) != 0 {
		t.Fatalf("attempts 6..9 after a hold must stay quiet, got %+v", quiet)
	}

	now = now.Add(time.Hour)
	allocate(retryRun, 10)
	body, err = json.Marshal(map[string]any{"item_id": itemID, "post_landing_attempt": 10, "consecutive_refusal_attempts": 10, "step": "gate", "detail": "same gate"})
	if err != nil {
		t.Fatal(err)
	}
	obj = retryRun
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: "drain.refusal", ObjectType: "run", ObjectID: &obj, At: now, Payload: body})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reopened := pending()
	if len(reopened) != 1 || reopened[0].Bundle.Subject != itemID || !strings.Contains(reopened[0].Bundle.Guidance.Summary, "attempt 10") {
		t.Fatalf("want reopened attempt-10 notice for %s, got %+v", itemID, reopened)
	}
}

func TestDrainItemFifthAttemptWaitsForRepeatedFailedEnding(t *testing.T) {
	const itemID = "item-request-live-rework"
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(rule watch.Rule) bool { return rule.ID == "drain-item-fifth-attempt" })
	if idx < 0 {
		t.Fatal("missing fifth-attempt rule")
	}
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: []watch.Rule{rules[idx]}, Clock: func() time.Time { return now }}
	appendEvent := func(kind string, payload map[string]any) {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		obj := itemID
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: "run", ObjectID: &obj, At: now, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	pending := func() []watch.Notice {
		t.Helper()
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		n, err := e.Pending(ctx, "foreground")
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	appendEvent("run.allocate", map[string]any{
		"run_id": "run-item-request-live-rework-a5-n3", "item_id": itemID,
		"attempt": 5, "post_landing_attempt": 5, "node": "review",
	})
	if got := pending(); len(got) != 0 {
		t.Fatalf("live healthy rework opened fifth-attempt alert: %+v", got)
	}
	appendEvent("drain.refusal", map[string]any{
		"item_id": itemID, "step": "verify-not-done", "detail": "a new finding",
		"post_landing_attempt": 5, "consecutive_refusal_attempts": 1,
	})
	if got := pending(); len(got) != 0 {
		t.Fatalf("a non-repeating refusal opened fifth-attempt alert: %+v", got)
	}
	appendEvent("drain.refusal", map[string]any{
		"item_id": itemID, "step": "verify-not-done", "detail": "same finding",
		"post_landing_attempt": 5, "consecutive_refusal_attempts": 5,
	})
	if got := pending(); len(got) != 1 || got[0].Bundle.Subject != itemID {
		t.Fatalf("fifth repeated refusal: %+v", got)
	}
}
