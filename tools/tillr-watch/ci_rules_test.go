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
	f.run("trunk", "ci", "failure", "TestA", nil)
	before := f.open("ci-run-failed")
	if len(before) != 1 {
		t.Fatalf("want one episode, got %v", before)
	}
	// Twenty later commits fail the same way; the drain marks them repeat_of_unfixed.
	for range 20 {
		f.run("trunk", "ci", "failure", "TestA", map[string]any{"repeat_of_unfixed": true})
	}
	// An older commit finishing red after a newer green is superseded.
	f.run("trunk", "ci", "failure", "TestOld", map[string]any{"superseded_by_green": true})
	// A cancelled tip run is not a failure.
	f.run("trunk", "ci", "cancelled", "", nil)
	if after := f.open("ci-run-failed"); !slices.Equal(before, after) {
		t.Fatalf("streak, superseded and cancelled runs must not add episodes: before=%v after=%v", before, after)
	}
}

func TestCIRunFailedRecurredAfterItemMatches(t *testing.T) {
	f := newCIRuleFixture(t)
	f.run("trunk", "ci", "failure", "TestA", nil)
	if got := f.open("ci-run-failed"); len(got) != 1 {
		t.Fatalf("want one episode, got %v", got)
	}
	// A commit containing the landed fix still fails: repeat_of_unfixed is false and
	// recurred_after_item is set, so the rule matches and the episode stays open.
	f.run("trunk", "ci", "failure", "TestA", map[string]any{"recurred_after_item": "item-fix"})
	if got := f.open("ci-run-failed"); len(got) != 1 {
		t.Fatalf("recurrence must keep the episode open, got %v", got)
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
