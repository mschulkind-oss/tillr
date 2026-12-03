package watch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentWatchSpecCompilesToValidatedRule(t *testing.T) {
	r, err := AgentWatchSpec{Log: "/x/api.log", Matches: `(?P<state>up|FATAL)`, Where: `event.state == "up"`, ClearWhere: `event.state == "FATAL"`, Severity: "high", Note: "api {{x}}"}.Rule("api", "agent-main")
	if err != nil {
		t.Fatal(err)
	}
	if r.Source.Type != RuleSourceTypeLog || r.Delivery.Receiver != "agent-main" || r.Severity != "high" || r.When.Match == nil || r.When.ClearWhen == nil || r.Origin() != RuleSourceAgentWatch {
		t.Fatalf("rule = %+v", r)
	}
	for name, spec := range map[string]AgentWatchSpec{
		"remedy-free bad where": {Log: "/x", Where: "event.x =="},
		"bad regex":             {Log: "/x", Matches: "("},
		"no source":             {},
		"two sources":           {Log: "/x", Pid: 2},
		"unknown pattern":       {Log: "/x", Pattern: "nope"},
		"bad severity":          {Log: "/x", Severity: "loud"},
		"matches on jsonl":      {Jsonl: "/x", Matches: "x", Where: `event.kind == "k"`},
		"jsonl without a kind":  {Jsonl: "/x"},
		"slow process poll":     {Pid: -1},
	} {
		if _, err := spec.Rule("w", "default"); err == nil {
			t.Errorf("%s: compiled, want a refusal", name)
		}
	}
}

func TestAgentWatchesPersistInStateAndListActiveOnly(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "watch.db")
	st, err := OpenSQLiteState(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	w := AgentWatch{ID: "w", Owner: "default", Once: true, Spec: AgentWatchSpec{Pid: 42}}
	if err := AddAgentWatch(ctx, st, w); err != nil {
		t.Fatal(err)
	}
	if err := AddAgentWatch(ctx, st, w); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate add = %v", err)
	}
	if err := AddAgentWatch(ctx, st, AgentWatch{ID: "other", Owner: "default", Spec: AgentWatchSpec{Pid: 43}}); err == nil || !strings.Contains(err.Error(), "one source") {
		t.Fatalf("second source add = %v", err)
	}
	var rules []Rule
	if err := st.ReadState(ctx, func(rd StateReader) error {
		var err error
		rules, err = ActiveAgentWatchRules(rd)
		return err
	}); err != nil || len(rules) != 1 || rules[0].ID != "w" {
		t.Fatalf("rules = %v (%v)", rules, err)
	}
	// Retirement is a row update that excludes the watch from evaluation.
	if err := st.WriteState(ctx, func(tx StateWriter) error {
		_, err := tx.Exec(`UPDATE agent_watches SET retired_at = 1 WHERE watch_id = 'w'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReadState(ctx, func(rd StateReader) error {
		active, _ := ActiveAgentWatchRules(rd)
		all, _ := ReadAgentWatches(rd, true)
		if len(active) != 0 || len(all) != 1 || all[0].Active() {
			t.Fatalf("active=%d all=%+v", len(active), all)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := DropAgentWatch(ctx, st, "w"); err != nil {
		t.Fatal(err)
	}
	if err := DropAgentWatch(ctx, st, "w"); err == nil {
		t.Fatal("dropping a missing watch succeeded")
	}
}

func TestAgentWatchEditPreservesStateAndRefusesInvalid(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "watch.db")
	st, err := OpenSQLiteState(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Unknown watch is refused.
	if err := EditAgentWatch(ctx, st, AgentWatch{ID: "missing", Owner: "default", Spec: AgentWatchSpec{Pid: 42}}); err == nil || !strings.Contains(err.Error(), "no watch") {
		t.Fatalf("edit missing = %v, want no watch error", err)
	}

	w := AgentWatch{ID: "w1", Owner: "default", Once: true, Spec: AgentWatchSpec{Log: "/tmp/app.log", Matches: `(?P<state>ERR)`, Where: `event.state == "ERR"`, Severity: "warning", Note: "initial"}}
	if err := AddAgentWatch(ctx, st, w); err != nil {
		t.Fatal(err)
	}
	if err := AddAgentWatch(ctx, st, AgentWatch{ID: "w2", Owner: "default", Spec: AgentWatchSpec{Log: "/tmp/app.log", Matches: `(?P<state>ERR)`}}); err != nil {
		t.Fatal(err)
	}

	// Seed an episode and a delivery cursor to verify EditAgentWatch preserves them.
	if err := st.WriteState(ctx, func(tx StateWriter) error {
		if _, err := tx.Exec(`INSERT INTO alert_episodes (alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json) VALUES ('ep-1', 'w1', 'global', 1, 'open', 'warning', '', 1, 100, 1, 100, '{}')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO delivery_cursors (owner_handle, seen_seq, shown_seq) VALUES ('default', 1, 2)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var beforeCreated int64
	if err := st.ReadState(ctx, func(rd StateReader) error {
		all, err := ReadAgentWatches(rd, false)
		if err != nil {
			return err
		}
		for _, item := range all {
			if item.ID == "w1" {
				beforeCreated = item.CreatedAt.UnixMilli()
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Conflicting source against w2 is refused.
	if err := EditAgentWatch(ctx, st, AgentWatch{ID: "w1", Owner: "default", Spec: AgentWatchSpec{Log: "/tmp/other.log"}}); err == nil || !strings.Contains(err.Error(), "one state file reads one source") {
		t.Fatalf("edit conflicting source = %v", err)
	}
	if err := DropAgentWatch(ctx, st, "w2"); err != nil {
		t.Fatal(err)
	}

	// Valid edit updates spec, owner, once, and preserves created_at, alert_episodes, and delivery_cursors.
	edited := AgentWatch{
		ID:    "w1",
		Owner: "agent-main",
		Once:  false,
		Spec:  AgentWatchSpec{Log: "/tmp/app.log", Matches: `(?P<state>FATAL)`, Where: `event.state == "FATAL"`, Severity: "high", Note: "updated"},
	}
	if err := EditAgentWatch(ctx, st, edited); err != nil {
		t.Fatalf("edit = %v", err)
	}
	if err := st.ReadState(ctx, func(rd StateReader) error {
		all, err := ReadAgentWatches(rd, false)
		if err != nil {
			return err
		}
		var found *AgentWatch
		for i := range all {
			if all[i].ID == "w1" {
				found = &all[i]
				break
			}
		}
		if found == nil || found.Owner != "agent-main" || found.Once || found.Spec.Severity != "high" || found.Spec.Note != "updated" || found.Spec.Matches != `(?P<state>FATAL)` || found.CreatedAt.UnixMilli() != beforeCreated {
			t.Fatalf("edited watch = %+v (want created_at=%d)", found, beforeCreated)
		}
		var epState string
		if err := rd.QueryRow(`SELECT state FROM alert_episodes WHERE alert_id = 'ep-1'`).Scan(&epState); err != nil || epState != "open" {
			t.Fatalf("episode state = %q (%v), want open", epState, err)
		}
		var seen, shown int64
		if err := rd.QueryRow(`SELECT seen_seq, shown_seq FROM delivery_cursors WHERE owner_handle = 'default'`).Scan(&seen, &shown); err != nil || seen != 1 || shown != 2 {
			t.Fatalf("delivery cursor = (%d, %d) (%v), want (1, 2)", seen, shown, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Retired watch cannot be edited.
	if err := st.WriteState(ctx, func(tx StateWriter) error {
		_, err := tx.Exec(`UPDATE agent_watches SET retired_at = 1 WHERE watch_id = 'w1'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := EditAgentWatch(ctx, st, edited); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("edit retired = %v, want retired error", err)
	}
}

func TestLintStandaloneSourceRulesAcceptTheirOwnEventKinds(t *testing.T) {
	dir := t.TempDir()
	doc := `[[rule]]
id="r"
severity="info"
[rule.source]
type="jsonl"
path="e.jsonl"
[rule.reads]
events=["custom.kind"]
[rule.when]
group_by="global"
pattern="predicate_match"
match='event.kind == "custom.kind"'
window="1h"
[rule.guidance]
summary="s"
check=["c"]
do=["d"]
[rule.delivery]
remediation="escalate"
`
	path := filepath.Join(dir, "r.toml")
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := LintWithReport(context.Background(), LintOptions{Root: dir, RulesPath: dir, NoShippedRules: true})
	if err != nil || len(report.Findings) != 0 {
		t.Fatalf("findings = %v (%v)", report.Findings, err)
	}
	// The same kinds on the tillr store source stay refused.
	if err := os.WriteFile(path, []byte(strings.Replace(doc, "[rule.source]\ntype=\"jsonl\"\npath=\"e.jsonl\"\n", "", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err = LintWithReport(context.Background(), LintOptions{Root: dir, RulesPath: dir, NoShippedRules: true})
	if err != nil || len(report.Findings) == 0 {
		t.Fatalf("findings = %v (%v), want unregistered kinds refused", report.Findings, err)
	}
}
