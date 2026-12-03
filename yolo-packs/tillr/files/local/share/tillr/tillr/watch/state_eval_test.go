package watch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stateEvaluator opens a standalone state file at path and answers an
// evaluator that keeps its episodes there and reads src.
func stateEvaluator(t *testing.T, path string, src ObservationSource, clock func() time.Time, rules ...Rule) Evaluator {
	t.Helper()
	st, err := OpenSQLiteState(stateTestContext(t), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return Evaluator{State: st, Source: src, Rules: rules, Clock: clock}
}

func failClearRule(t *testing.T, id, receiver string) Rule {
	t.Helper()
	return Rule{
		ID:       id,
		Scope:    "*",
		Severity: "warning",
		Enabled:  true,
		Reads:    Reads{Events: []string{"test.failed", "test.passed"}},
		When: When{
			GroupBy:   "pkg",
			Pattern:   PredicateMatch,
			Threshold: 1,
			Window:    5 * time.Minute,
			Match:     mustExpr(t, `event.kind == "test.failed"`),
			ClearWhen: mustExpr(t, `event.kind == "test.passed"`),
		},
		Guidance: Guidance{Summary: "pkg={{subject}} line={{event.line}}", Check: []string{"check {{subject}}"}, Do: []string{"fix {{subject}}"}},
		Delivery: Delivery{Receiver: receiver},
	}
}

func stateCount(t *testing.T, st WatchState, query string, args ...any) int {
	t.Helper()
	var n int
	if err := st.ReadState(stateTestContext(t), func(r StateReader) error {
		return r.QueryRow(query, args...).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestStateEvaluatorOpensAndClearsAnEpisodeInTheStateFile(t *testing.T) {
	ctx := stateTestContext(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "watch.db")
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	src := &memoryObservationSource{}
	rule := failClearRule(t, "pred-clear", "*")
	e := stateEvaluator(t, path, src, clock, rule)

	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	src.append("test.failed", now.Add(-time.Minute), map[string]any{"pkg": "watch", "line": "boom-1"})
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err := e.Pending(ctx, "default")
	if err != nil || len(notices) != 1 || notices[0].Bundle.Subject != "watch" || notices[0].Bundle.Guidance.Summary != "pkg=watch line=boom-1" {
		t.Fatalf("Pending = %+v (%v), want one open notice", notices, err)
	}
	alertID := notices[0].AlertID

	// A second evaluator on the same file, as a second process would be, sees
	// the episode and its notice.
	other := stateEvaluator(t, path, src, clock, rule)
	again, err := other.Pending(ctx, "default")
	if err != nil || len(again) != 1 || again[0].AlertID != alertID || again[0].Seq != notices[0].Seq {
		t.Fatalf("second evaluator Pending = %+v (%v), want %s", again, err, alertID)
	}
	if got := stateCount(t, e.State, `SELECT COUNT(*) FROM source_cursors WHERE source_id = ? AND epoch = 1 AND seq = 1`, DefaultSourceID); got != 1 {
		t.Fatalf("source cursor rows = %d, want the default source at epoch 1, seq 1", got)
	}

	// A repeat failure keeps the episode without a new notice.
	src.append("test.failed", now.Add(-30*time.Second), map[string]any{"pkg": "watch", "line": "boom-2"})
	if _, err := other.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if got := stateCount(t, e.State, `SELECT COUNT(*) FROM watch_events WHERE kind = ?`, openedKind); got != 1 {
		t.Fatalf("opened notices = %d, want 1", got)
	}

	src.append("test.passed", now.Add(-10*time.Second), map[string]any{"pkg": "watch"})
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	status, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil })
	if err != nil || len(status.Alerts) != 0 {
		t.Fatalf("status after the clearing event = %+v (%v), want no active alert", status.Alerts, err)
	}
	if got := stateCount(t, e.State, `SELECT COUNT(*) FROM alert_episodes WHERE alert_id = ? AND state = 'resolved'`, alertID); got != 1 {
		t.Fatalf("episode %s not resolved in the state file", alertID)
	}
	if got := stateCount(t, e.State, `SELECT COUNT(*) FROM watch_events WHERE kind = ? AND object_id = ?`, resolvedKind, alertID); got != 1 {
		t.Fatalf("resolved notices = %d, want 1", got)
	}
	if pending, err := e.Pending(ctx, "default"); err != nil || len(pending) != 0 {
		t.Fatalf("Pending after clear = %+v (%v), want none", pending, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".tillr")); !os.IsNotExist(err) {
		t.Fatalf("a standalone state created .tillr: %v", err)
	}
}

func TestStateMultiOwnerCursorsStayIndependent(t *testing.T) {
	ctx := stateTestContext(t)
	path := filepath.Join(t.TempDir(), "watch.db")
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	src := &memoryObservationSource{}
	everyone := failClearRule(t, "everyone", "*")
	reviewerOnly := failClearRule(t, "reviewer-only", "reviewer")
	builder := stateEvaluator(t, path, src, clock, everyone, reviewerOnly)
	reviewer := stateEvaluator(t, path, src, clock, everyone, reviewerOnly)

	if _, err := builder.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	src.append("test.failed", now.Add(-time.Minute), map[string]any{"pkg": "watch", "line": "boom"})
	if _, err := reviewer.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	forBuilder, err := builder.Pending(ctx, "builder")
	if err != nil || len(forBuilder) != 1 || forBuilder[0].Bundle.RuleID != "everyone" {
		t.Fatalf("builder Pending = %+v (%v), want only the receiver=\"*\" alert", forBuilder, err)
	}
	forReviewer, err := reviewer.Pending(ctx, "reviewer")
	if err != nil || len(forReviewer) != 2 {
		t.Fatalf("reviewer Pending = %+v (%v), want both alerts", forReviewer, err)
	}

	if _, err := builder.BeginWait(ctx, "builder"); err != nil {
		t.Fatal(err)
	}
	if err := builder.Shown(ctx, "builder", forBuilder[0].Seq); err != nil {
		t.Fatal(err)
	}
	if err := builder.Seen(ctx, "builder", forBuilder[0].Seq); err != nil {
		t.Fatal(err)
	}
	if pending, err := builder.Pending(ctx, "builder"); err != nil || len(pending) != 0 {
		t.Fatalf("builder Pending after seen = %+v (%v), want none", pending, err)
	}
	if pending, err := reviewer.Pending(ctx, "reviewer"); err != nil || len(pending) != 2 {
		t.Fatalf("builder's seen cursor moved the reviewer's: %+v (%v)", pending, err)
	}
	if err := reviewer.Seen(ctx, "reviewer", forReviewer[0].Seq); err == nil {
		t.Fatal("reviewer confirmed a cursor it was never shown")
	}

	var builderShown, builderSeen, reviewerRows int
	if err := builder.State.ReadState(ctx, func(r StateReader) error {
		if err := r.QueryRow(`SELECT shown_seq, seen_seq FROM delivery_cursors WHERE owner_handle = 'builder'`).Scan(&builderShown, &builderSeen); err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM delivery_cursors WHERE owner_handle = 'reviewer'`).Scan(&reviewerRows)
	}); err != nil {
		t.Fatal(err)
	}
	if int64(builderShown) != forBuilder[0].Seq || int64(builderSeen) != forBuilder[0].Seq || reviewerRows != 0 {
		t.Fatalf("delivery_cursors builder=(%d,%d) reviewer rows=%d", builderShown, builderSeen, reviewerRows)
	}

	status, err := reviewer.ReadStatus(ctx, func(owner string) (bool, error) { return owner == "builder", nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Owners) != 1 || status.Owners[0].Owner != "builder" || !status.Owners[0].Attached || status.Owners[0].Pending != 0 {
		t.Fatalf("status owners = %+v", status.Owners)
	}
}

func TestStateSettleAndSilenceAcceptExternalItemReferences(t *testing.T) {
	ctx := stateTestContext(t)
	path := filepath.Join(t.TempDir(), "watch.db")
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	src := &memoryObservationSource{}
	e := stateEvaluator(t, path, src, clock, failClearRule(t, "pred", "*"))
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	src.append("test.failed", now.Add(-2*time.Minute), map[string]any{"pkg": "a", "line": "x"})
	src.append("test.failed", now.Add(-time.Minute), map[string]any{"pkg": "b", "line": "y"})
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err := e.Pending(ctx, "default")
	if err != nil || len(notices) != 2 {
		t.Fatalf("Pending = %+v (%v)", notices, err)
	}
	settled, silenced := notices[0].AlertID, notices[1].AlertID

	if err := e.Ack(ctx, settled, "builder", nil); err != nil {
		t.Fatal(err)
	}
	if err := e.Settle(ctx, settled, SettleOptions{By: "builder", Outcome: "fix-fault", ItemID: "JIRA-123", Cause: "flaky fixture", Evidence: "log line 4"}); err != nil {
		t.Fatalf("Settle with an external item reference: %v", err)
	}
	if got := stateCount(t, e.State, `SELECT COUNT(*) FROM alert_episodes WHERE alert_id = ? AND settlement_state = 'settled' AND tracking_item_id = 'JIRA-123'`, settled); got != 1 {
		t.Fatal("the settlement did not record the external item")
	}
	if got := stateCount(t, e.State, `SELECT COUNT(*) FROM alert_item_links WHERE alert_id = ? AND item_id = 'JIRA-123' AND relation = 'fix-fault'`, settled); got != 1 {
		t.Fatal("the settlement did not link the external item")
	}
	if got := stateCount(t, e.State, `SELECT COUNT(*) FROM watch_events WHERE object_id = ? AND kind IN (?, ?, ?)`, settled, acknowledgedKind, investigatedKind, settledKind); got != 3 {
		t.Fatalf("ack/investigate/settle notices = %d, want 3", got)
	}

	hour := "1h"
	rec, err := e.Silence(ctx, SilenceOptions{AlertID: silenced, By: "builder", ItemID: "https://example.test/issues/7", Reason: "known", Until: &hour, Cause: "upstream outage", Evidence: "status page"})
	if err != nil {
		t.Fatalf("Silence with an external item reference: %v", err)
	}
	if rec.TrackingItemID != "https://example.test/issues/7" {
		t.Fatalf("silence item = %q", rec.TrackingItemID)
	}
	silences, err := e.ListSilences(ctx, false)
	if err != nil || len(silences) != 1 || silences[0].SilenceID != rec.SilenceID {
		t.Fatalf("ListSilences = %+v (%v)", silences, err)
	}
	if err := e.Settle(ctx, settled, SettleOptions{By: "builder", Outcome: "fix-fault", ItemID: " "}); err == nil {
		t.Fatal("Settle accepted an empty item reference")
	}
}

func TestStateRuleOverridesApplyToTheStateFile(t *testing.T) {
	register(t, "test.failed")
	ctx := stateTestContext(t)
	path := filepath.Join(t.TempDir(), "watch.db")
	st, err := OpenSQLiteState(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	doc := []byte(`[[rule]]
id = "stored"
scope = "*"
severity = "warning"
enabled = true
[rule.reads]
events = ["test.failed"]
[rule.when]
group_by = "pkg"
pattern = "predicate_match"
match = 'event.kind == "test.failed"'
window = "10m"
[rule.guidance]
summary = "{{subject}}"
check = ["c"]
do = ["d"]
[rule.delivery]
remediation = "auto-item"
receiver = "*"
[rule.source]
type = "jsonl"
path = "events.jsonl"
`)
	rs := RuleStore{State: st}
	if err := rs.Add(ctx, "doc", doc, "builder"); err != nil {
		t.Fatal(err)
	}
	if got := stateCount(t, st, `SELECT COUNT(*) FROM watch_rule_overrides WHERE rule_id = 'stored'`); got != 1 {
		t.Fatal("rule add did not write the override")
	}
	if got := stateCount(t, st, `SELECT COUNT(*) FROM watch_events WHERE kind = ?`, ruleSetKind); got != 1 {
		t.Fatal("rule add did not append its notice")
	}
	src := &memoryObservationSource{}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	e := Evaluator{State: st, Source: src, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	src.append("test.failed", now, map[string]any{"pkg": "p"})
	if res, err := e.EvaluateRules(ctx); err != nil || len(res) != 1 || res[0].Diagnostic() != "" {
		t.Fatalf("EvaluateRules = %+v (%v)", res, err)
	}
	if notices, err := e.Pending(ctx, "default"); err != nil || len(notices) != 0 {
		// Reopenings follow effective rules; first openings follow file rules.
		t.Fatalf("Pending = %+v (%v), want none for a stored-only rule's first opening", notices, err)
	}
	if got := stateCount(t, st, `SELECT COUNT(*) FROM alert_episodes WHERE rule_id = 'stored' AND state = 'open'`); got != 1 {
		t.Fatal("the stored rule did not open an episode")
	}
	if err := rs.Reset(ctx, "stored", "builder"); err != nil {
		t.Fatal(err)
	}
	if got := stateCount(t, st, `SELECT COUNT(*) FROM watch_rule_overrides`); got != 0 {
		t.Fatal("rule reset left the override")
	}
}

// TestStoreBackendKeepsItsTablesAfterTheStatePort pins --store behavior: the
// evaluator still writes notices to the store's events table and cursors to
// foreground_delivery, and creates none of the standalone tables.
func TestStoreBackendKeepsItsTablesAfterTheStatePort(t *testing.T) {
	ctx := stateTestContext(t)
	s := watchStore(t)
	now := time.Now()
	r := Rule{ID: "fact", Scope: "core", Severity: "warning", Enabled: true,
		Reads:    Reads{Events: []string{"watch-test.fact"}},
		When:     When{Pattern: PredicateMatch, GroupBy: "item", Threshold: 1},
		Guidance: Guidance{Summary: "{{subject}}"}, Delivery: Delivery{Receiver: "foreground"}}
	e := Evaluator{Store: s, Rules: []Rule{r}, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	watchFact(t, s, now, `{"item":"x"}`)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err := e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 {
		t.Fatalf("Pending = %+v (%v)", notices, err)
	}
	if err := e.Shown(ctx, "foreground", notices[0].Seq); err != nil {
		t.Fatal(err)
	}
	if err := e.Seen(ctx, "foreground", notices[0].Seq); err != nil {
		t.Fatal(err)
	}
	if err := e.Ack(ctx, notices[0].AlertID, "builder", nil); err != nil {
		t.Fatal(err)
	}
	st := StoreState{Store: s}
	if got := stateCount(t, st, `SELECT COUNT(*) FROM events WHERE kind IN (?, ?) AND object_id = ?`, openedKind, acknowledgedKind, notices[0].AlertID); got != 2 {
		t.Fatalf("store notices = %d, want opened and acknowledged", got)
	}
	if got := stateCount(t, st, `SELECT COUNT(*) FROM foreground_delivery WHERE owner_handle = 'foreground' AND seen_seq = ?`, notices[0].Seq); got != 1 {
		t.Fatal("the seen cursor is not in foreground_delivery")
	}
	for _, table := range []string{"watch_events", "delivery_cursors", "source_cursors", "watch_meta"} {
		if got := stateCount(t, st, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table); got != 0 {
			t.Errorf("the store gained the standalone table %s", table)
		}
	}
}

func TestStateRuleAddRefusesARuleWithoutASource(t *testing.T) {
	st, err := OpenSQLiteState(stateTestContext(t), filepath.Join(t.TempDir(), "watch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	doc := []byte(`[[rule]]
id = "nosource"
severity = "warning"
[rule.reads]
events = ["test.failed"]
[rule.when]
group_by = "pkg"
pattern = "predicate_match"
match = 'event.kind == "test.failed"'
window = "10m"
[rule.guidance]
summary = "{{subject}}"
check = ["c"]
do = ["d"]
[rule.delivery]
remediation = "escalate"
`)
	err = RuleStore{State: st}.Add(stateTestContext(t), "doc", doc, "builder")
	if err == nil || !strings.Contains(err.Error(), "[rule.source]") {
		t.Fatalf("Add = %v, want a refusal naming [rule.source]", err)
	}
}
