package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

type ciRuleFixture struct {
	t     *testing.T
	s     *store.Store
	path  string
	e     watch.Evaluator
	now   time.Time
	rules []watch.Rule
}

func newCIRuleFixture(t *testing.T) *ciRuleFixture {
	t.Helper()
	all, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	var rules []watch.Rule
	for _, r := range all {
		if r.ID == "ci-run-failed" || r.ID == "ci-watch-unavailable" {
			if reason := r.UnevaluatedReason(); reason != "" {
				t.Fatalf("%s must evaluate under the landed engine, got unevaluated=%q", r.ID, reason)
			}
			rules = append(rules, r)
		}
	}
	if len(rules) != 2 {
		t.Fatalf("want both hosted CI rules shipped, got %d", len(rules))
	}
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	f := &ciRuleFixture{t: t, s: s, path: path, now: time.Now().UTC(), rules: rules}
	f.e = watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return f.now }}
	// The first evaluation baselines the store; later events are the ones that open alerts.
	if _, err := f.e.EvaluateRules(context.Background()); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *ciRuleFixture) append(kind, target string, payload map[string]any) {
	f.t.Helper()
	payload["target"] = target
	body, err := json.Marshal(payload)
	if err != nil {
		f.t.Fatal(err)
	}
	f.now = f.now.Add(time.Minute)
	if err := f.s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: kind, ObjectType: "ci-target", ObjectID: &target, At: f.now, Payload: body})
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *ciRuleFixture) run(target, workflow, conclusion, sig string, extra map[string]any) {
	f.t.Helper()
	p := map[string]any{
		"workflow": workflow, "conclusion": conclusion, "failure_signature": sig,
		"commit_sha": "c0ffee", "run_id": "1", "url": "https://ci.example/run/1",
		"repeat_of_unfixed": false, "superseded_by_green": false, "supersedes_failure": false,
	}
	if sig == "" {
		delete(p, "failure_signature")
	}
	for k, v := range extra {
		p[k] = v
	}
	f.append("drain.ci-run", target, p)
}

// open returns the open alerts' subjects for one rule across the operator-session receiver.
func (f *ciRuleFixture) open(ruleID string) []string {
	f.t.Helper()
	ctx := context.Background()
	if _, err := f.e.EvaluateRules(ctx); err != nil {
		f.t.Fatal(err)
	}
	notices, err := f.e.Pending(ctx, "operator-session")
	if err != nil {
		f.t.Fatal(err)
	}
	var subjects []string
	for _, n := range notices {
		if n.Bundle.RuleID == ruleID {
			subjects = append(subjects, n.Bundle.Subject)
		}
	}
	slices.Sort(subjects)
	return subjects
}

// episodeSummary reads the episode count and latest (episode_num, state, settlement_state, occurrence_count) for ruleID.
func (f *ciRuleFixture) episodeSummary(ruleID string) (count int, latestNum int64, state, settlement string, occ int64) {
	f.t.Helper()
	ctx := context.Background()
	if err := f.s.ReadTx(ctx, func(rd *store.Reader) error {
		if err := rd.QueryRow(`SELECT COUNT(*) FROM alert_episodes WHERE rule_id = ?`, ruleID).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			return nil
		}
		return rd.QueryRow(
			`SELECT episode_num, state, COALESCE(NULLIF(settlement_state, ''), 'uninvestigated'), COALESCE(occurrence_count, 1)
			 FROM alert_episodes WHERE rule_id = ? ORDER BY episode_num DESC LIMIT 1`,
			ruleID,
		).Scan(&latestNum, &state, &settlement, &occ)
	}); err != nil {
		f.t.Fatal(err)
	}
	return count, latestNum, state, settlement, occ
}

func (f *ciRuleFixture) settleAll(ruleID string) {
	f.t.Helper()
	if err := f.s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE alert_episodes SET settlement_state = 'settled' WHERE rule_id = ?`, ruleID)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

func TestCIRunFailedRuleShape(t *testing.T) {
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rules {
		switch r.ID {
		case "ci-run-failed":
			if !slices.Equal(r.When.GroupByList, []string{"target", "workflow", "failure_signature"}) || r.Variables["signature"] != "failure_signature" {
				t.Fatalf("ci-run-failed grouping: %+v variables=%+v", r.When.GroupByList, r.Variables)
			}
		case "ci-watch-unavailable":
			if r.When.GroupBy != "target" {
				t.Fatalf("ci-watch-unavailable group_by = %q", r.When.GroupBy)
			}
		}
	}
}

func TestCIRunFailedOpensOneEpisodePerSignature(t *testing.T) {
	f := newCIRuleFixture(t)
	if got := f.open("ci-run-failed"); len(got) != 0 {
		t.Fatalf("empty store opened %v", got)
	}
	f.run("trunk", "ci", "failure", "TestA", nil)
	f.run("trunk", "ci", "failure", "TestB", nil)
	if got := f.open("ci-run-failed"); len(got) != 2 {
		t.Fatalf("two signatures must open two composite episodes, got %v", got)
	}
}

func TestCIRunFailedStreakDoesNotReopen(t *testing.T) {
	f := newCIRuleFixture(t)

	// No open episode: repeat_of_unfixed, superseded_by_green, and cancelled runs must not open one.
	for range 5 {
		f.run("trunk", "ci", "failure", "TestA", map[string]any{"repeat_of_unfixed": true})
	}
	f.run("trunk", "ci", "failure", "TestOld", map[string]any{"superseded_by_green": true})
	f.run("trunk", "ci", "cancelled", "", nil)
	if got := f.open("ci-run-failed"); len(got) != 0 {
		t.Fatalf("no-open-episode streak/superseded/cancelled must not open alerts, got %v", got)
	}
	if count, _, _, _, _ := f.episodeSummary("ci-run-failed"); count != 0 {
		t.Fatalf("no-open-episode streak/superseded/cancelled must not create alert_episodes rows, got %d", count)
	}

	// Open an episode for (trunk, ci, TestA), then clear it via a superseding success.
	f.run("trunk", "ci", "failure", "TestA", nil)
	if got := f.open("ci-run-failed"); len(got) != 1 {
		t.Fatalf("want one open episode, got %v", got)
	}
	f.run("trunk", "ci", "success", "", map[string]any{"supersedes_failure": true})
	if got := f.open("ci-run-failed"); len(got) != 0 {
		t.Fatalf("expected episode to clear on superseding success, got %v", got)
	}
	count, epNum, state, _, _ := f.episodeSummary("ci-run-failed")
	if count != 1 || epNum != 1 || state != "resolved" {
		t.Fatalf("want 1 resolved episode (episode_num=1), got count=%d epNum=%d state=%q", count, epNum, state)
	}

	// Twenty later commits fail the same way; the drain marks them repeat_of_unfixed.
	// Neither those, nor superseded_by_green, nor cancelled runs may reopen the cleared episode.
	for range 20 {
		f.run("trunk", "ci", "failure", "TestA", map[string]any{"repeat_of_unfixed": true})
	}
	f.run("trunk", "ci", "failure", "TestOld", map[string]any{"superseded_by_green": true})
	f.run("trunk", "ci", "cancelled", "", nil)
	if got := f.open("ci-run-failed"); len(got) != 0 {
		t.Fatalf("streak, superseded and cancelled runs must not reopen cleared episode, got %v", got)
	}
	count, epNum, state, _, _ = f.episodeSummary("ci-run-failed")
	if count != 1 || epNum != 1 || state != "resolved" {
		t.Fatalf("cleared episode must remain resolved at episode_num=1, got count=%d epNum=%d state=%q", count, epNum, state)
	}

	// Settle the resolved episode and verify follow-up streak/superseded/cancelled events do not open episode_num=2.
	f.settleAll("ci-run-failed")
	for range 5 {
		f.run("trunk", "ci", "failure", "TestA", map[string]any{"repeat_of_unfixed": true})
	}
	f.run("trunk", "ci", "failure", "TestOld", map[string]any{"superseded_by_green": true})
	f.run("trunk", "ci", "cancelled", "", nil)
	if got := f.open("ci-run-failed"); len(got) != 0 {
		t.Fatalf("streak, superseded and cancelled runs must not reopen settled episode, got %v", got)
	}
	count, epNum, state, settlement, _ := f.episodeSummary("ci-run-failed")
	if count != 1 || epNum != 1 || state != "resolved" || settlement != "settled" {
		t.Fatalf("settled episode must remain settled at episode_num=1, got count=%d epNum=%d state=%q settlement=%q", count, epNum, state, settlement)
	}
}

func TestCIRunFailedRecurredAfterItemMatches(t *testing.T) {
	f := newCIRuleFixture(t)
	f.run("trunk", "ci", "failure", "TestA", nil)
	if got := f.open("ci-run-failed"); len(got) != 1 {
		t.Fatalf("want one episode, got %v", got)
	}

	// Clear the initial episode and confirm it is resolved (no longer open).
	f.run("trunk", "ci", "success", "", map[string]any{"supersedes_failure": true})
	if got := f.open("ci-run-failed"); len(got) != 0 {
		t.Fatalf("expected episode to clear before testing recurrence, got %v", got)
	}
	count, epNum, state, _, occ := f.episodeSummary("ci-run-failed")
	if count != 1 || epNum != 1 || state != "resolved" {
		t.Fatalf("want 1 resolved episode before recurrence, got count=%d epNum=%d state=%q", count, epNum, state)
	}

	// A commit containing the landed fix still fails: repeat_of_unfixed is false and
	// recurred_after_item is set, so the rule matches and reopens the cleared episode.
	f.run("trunk", "ci", "failure", "TestA", map[string]any{"repeat_of_unfixed": false, "recurred_after_item": "item-fix"})
	if got := f.open("ci-run-failed"); len(got) != 1 {
		t.Fatalf("recurrence must reopen the cleared episode, got %v", got)
	}
	count, epNum, state, _, occ = f.episodeSummary("ci-run-failed")
	if count != 1 || epNum != 1 || state != "open" || occ != 2 {
		t.Fatalf("want reopened episode_num=1 state=open occ=2, got count=%d epNum=%d state=%q occ=%d", count, epNum, state, occ)
	}

	// Clear and settle the episode, confirming it is resolved and settled (not open/uninvestigated).
	f.run("trunk", "ci", "success", "", map[string]any{"supersedes_failure": true})
	if got := f.open("ci-run-failed"); len(got) != 0 {
		t.Fatalf("expected episode to clear before settling, got %v", got)
	}
	f.settleAll("ci-run-failed")
	count, epNum, state, settlement, _ := f.episodeSummary("ci-run-failed")
	if count != 1 || epNum != 1 || state != "resolved" || settlement != "settled" {
		t.Fatalf("want resolved+settled episode before recurrence, got count=%d epNum=%d state=%q settlement=%q", count, epNum, state, settlement)
	}

	// A recurrence after settlement opens a new episode with incremented episode_num.
	f.run("trunk", "ci", "failure", "TestA", map[string]any{"repeat_of_unfixed": false, "recurred_after_item": "item-fix-2"})
	if got := f.open("ci-run-failed"); len(got) != 1 {
		t.Fatalf("recurrence must open a new episode after settlement, got %v", got)
	}
	count, epNum, state, _, occ = f.episodeSummary("ci-run-failed")
	if count != 2 || epNum != 2 || state != "open" || occ != 1 {
		t.Fatalf("want new episode_num=2 state=open occ=1, got count=%d epNum=%d state=%q occ=%d", count, epNum, state, occ)
	}
}

func TestCIRunFailedClearsByPrefixOnSuccess(t *testing.T) {
	f := newCIRuleFixture(t)
	f.run("trunk", "ci", "failure", "TestA", nil)
	f.run("trunk", "ci", "failure", "TestB", nil)
	f.run("trunk", "lint", "failure", "TestC", nil)
	if got := f.open("ci-run-failed"); len(got) != 3 {
		t.Fatalf("want three episodes, got %v", got)
	}
	// An older success that a newer failure outranks does not clear.
	f.run("trunk", "ci", "success", "", map[string]any{"supersedes_failure": false})
	if got := f.open("ci-run-failed"); len(got) != 3 {
		t.Fatalf("a success with supersedes_failure=false must not clear, got %v", got)
	}
	// A superseding success carries no failure_signature: the (target, workflow) prefix
	// clears every signature under it and leaves other workflows open.
	f.run("trunk", "ci", "success", "", map[string]any{"supersedes_failure": true})
	got := f.open("ci-run-failed")
	if len(got) != 1 || !strings.Contains(got[0], "lint") {
		t.Fatalf("prefix clear must leave only the lint episode, got %v", got)
	}
}

func TestCIRunFailedSilenceIsScopedToTarget(t *testing.T) {
	f := newCIRuleFixture(t)
	ctx := context.Background()
	if err := f.s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, event_seq) VALUES ('item-open', 'open item', 'in-queue', ?, 1)`, f.now.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rulesDir := t.TempDir()
	raw, err := os.ReadFile(filepath.Join("rules", "ci-run-failed.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rulesDir, "ci-run-failed.toml"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	args := []string{"silence", "--rule", "ci-run-failed", "--var", "target=pi-fork", "--var", "workflow=ci", "--var", "signature=TestA",
		"--store", f.path, "--rules", rulesDir, "--no-shipped-rules", "--by", "operator-session", "--item", "item-open",
		"--reason", "fork runner outage", "--until", "1h", "--cause", "known", "--evidence", "seq 1"}
	if code := run(ctx, args, &out, &errBuf); code != 0 {
		t.Fatalf("silence: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	// The same failure now opens on both targets; only the pi-fork episode is silenced.
	f.run("pi-fork", "ci", "failure", "TestA", nil)
	f.run("trunk", "ci", "failure", "TestA", nil)
	f.open("ci-run-failed")
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	states := map[string]string{}
	rows, err := db.Query(`SELECT subject_key, COALESCE(silence_id, '') FROM alert_episodes WHERE rule_id = 'ci-run-failed'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var subject, state string
		if err := rows.Scan(&subject, &state); err != nil {
			t.Fatal(err)
		}
		states[subject] = state
	}
	if len(states) != 2 {
		t.Fatalf("want two episodes, got %v", states)
	}
	for subject, state := range states {
		silenced := state != ""
		if strings.Contains(subject, "pi-fork") != silenced {
			t.Fatalf("a pi-fork silence must bind only pi-fork: %s has silence_id %q (all: %v)", subject, state, states)
		}
	}
}

func TestCIWatchUnavailableOpensAndClearsPerTarget(t *testing.T) {
	f := newCIRuleFixture(t)
	f.append("drain.ci-probe-error", "trunk", map[string]any{"reason": "exit 1", "exit_code": 1})
	f.append("drain.ci-probe-error", "pi-fork", map[string]any{"reason": "exit 1", "exit_code": 1})
	if got := f.open("ci-watch-unavailable"); !slices.Equal(got, []string{"pi-fork", "trunk"}) {
		t.Fatalf("want one episode per target, got %v", got)
	}
	f.append("drain.ci-probe-ok", "trunk", map[string]any{})
	if got := f.open("ci-watch-unavailable"); !slices.Equal(got, []string{"pi-fork"}) {
		t.Fatalf("probe-ok must clear only trunk, got %v", got)
	}
}

func TestHostedCIRulesRouteToTriage(t *testing.T) {
	f := newCIRuleFixture(t)
	holdTriageReceiver(t, f.s)
	f.run("trunk", "ci", "failure", "TestA", nil)
	f.append("drain.ci-probe-error", "pi-fork", map[string]any{"reason": "exit 1", "exit_code": 1})
	if _, err := f.e.EvaluateRules(context.Background()); err != nil {
		t.Fatal(err)
	}

	triageNotices, err := f.e.Pending(context.Background(), "tillr-triage")
	if err != nil {
		t.Fatal(err)
	}
	if len(triageNotices) != 2 {
		t.Fatalf("want 2 triage notices (ci-run-failed + ci-watch-unavailable), got %+v", triageNotices)
	}
	var gotRules []string
	for _, n := range triageNotices {
		gotRules = append(gotRules, n.Bundle.RuleID)
	}
	slices.Sort(gotRules)
	if !slices.Equal(gotRules, []string{"ci-run-failed", "ci-watch-unavailable"}) {
		t.Fatalf("triage notice rules = %v, want [ci-run-failed ci-watch-unavailable]", gotRules)
	}
	if opNotices, err := f.e.Pending(context.Background(), "operator-session"); err != nil || len(opNotices) != 0 {
		t.Fatalf("triage-routed hosted CI alerts must not wake operator-session: %+v (err=%v)", opNotices, err)
	}
}
