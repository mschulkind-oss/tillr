package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAddWaitRedeliversUntilSeenRetiresOnce(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "api.log")
	state := filepath.Join(dir, "watch.db")
	appendTo(t, log, "starting\n")
	out := mustCLI(t, "add", "--state", state, "--id", "api-ready", "--log", log,
		"--matches", `(?P<state>Listening on :8080|FATAL: .*)`, "--once", "--owner", "agent-main",
		"--severity", "high", "--note", "API startup finished or faulted.")
	if !strings.Contains(out, "added watch api-ready") {
		t.Fatalf("add = %q", out)
	}
	mustCLI(t, "eval", "--once", "--state", state)
	appendTo(t, log, "Listening on :8080\n")

	// First wait prints the notice but nobody confirms it.
	first := mustCLI(t, "wait", "--state", state, "--owner", "agent-main", "--timeout", "30s", "--no-notify")
	if !strings.HasPrefix(first, "WATCH_NOTICE 1 pending") || !strings.Contains(first, "API startup finished or faulted.") {
		t.Fatalf("first wait = %q, want the notice", first)
	}
	// A killed or compacted turn waits again and gets the same episode.
	second := mustCLI(t, "wait", "--state", state, "--owner", "agent-main", "--timeout", "30s", "--no-notify")
	if !strings.HasPrefix(second, "WATCH_NOTICE 1 pending") {
		t.Fatalf("second wait = %q, want the notice delivered again", second)
	}
	if list := mustCLI(t, "list", "--state", state); !strings.Contains(list, "api-ready owner=agent-main once=true source=log active") {
		t.Fatalf("list before seen = %q, want the watch still active", list)
	}
	mustCLI(t, "seen", "--state", state, "--owner", "agent-main", "--through", "1")
	if list := mustCLI(t, "list", "--state", state); strings.TrimSpace(list) != "" {
		t.Fatalf("list after seen = %q, want no active watch", list)
	}
	var all []struct {
		ID        string `json:"id"`
		RetiredAt string `json:"retired_at"`
	}
	if err := json.Unmarshal([]byte(mustCLI(t, "list", "--state", state, "--all", "--json")), &all); err != nil || len(all) != 1 || all[0].ID != "api-ready" || all[0].RetiredAt == "" {
		t.Fatalf("list --all --json = %+v (%v), want api-ready retired", all, err)
	}
	// A retired watch is not evaluated again: a new matching line does not fire.
	appendTo(t, log, "FATAL: later\n")
	code, out, errOut := cli(t, "wait", "--state", state, "--owner", "agent-main", "--timeout", "1s", "--no-notify")
	if strings.Contains(out, "FATAL") || strings.Contains(out, "WATCH_NOTICE") {
		t.Fatalf("wait after retirement code=%d out=%q err=%q, want no notice", code, out, errOut)
	}
}

func TestWaitSeenThroughRetiresOnceWatch(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "api.log")
	state := filepath.Join(dir, "watch.db")
	mustCLI(t, "add", "--state", state, "--id", "w", "--log", log, "--once")
	mustCLI(t, "eval", "--once", "--state", state)
	appendTo(t, log, "hello\n")
	if out := mustCLI(t, "wait", "--state", state, "--timeout", "30s", "--no-notify"); !strings.HasPrefix(out, "WATCH_NOTICE 1 pending") {
		t.Fatalf("wait = %q", out)
	}
	appendTo(t, log, "again\n")
	cli(t, "wait", "--state", state, "--seen-through", "1", "--timeout", "1s", "--no-notify")
	if list := mustCLI(t, "list", "--state", state); strings.TrimSpace(list) != "" {
		t.Fatalf("list = %q, want the watch retired by wait --seen-through", list)
	}
}

func TestOnceWatchSurvivesWaitTimeoutAndRestart(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "api.log")
	state := filepath.Join(dir, "watch.db")
	mustCLI(t, "add", "--state", state, "--id", "w", "--log", log, "--once")
	if _, out, _ := cli(t, "wait", "--state", state, "--timeout", "300ms", "--no-notify"); strings.Contains(out, "WATCH_NOTICE") {
		t.Fatalf("wait before any line = %q", out)
	}
	if list := mustCLI(t, "list", "--state", state); !strings.Contains(list, "active") {
		t.Fatalf("list after a wait timeout = %q, want active", list)
	}
}

func TestAddRejectsInvalidWatches(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "watch.db")
	log := filepath.Join(dir, "a.log")
	for name, args := range map[string][]string{
		"remedy":      {"--log", log, "--remedy", "restart it"},
		"bad where":   {"--log", log, "--where", "event.x =="},
		"bad regex":   {"--log", log, "--matches", "(unclosed"},
		"two sources": {"--log", log, "--jsonl", log},
		"no source":   {"--id", "x"},
		"bad owner":   {"--log", log, "--owner", "bad owner"},
		"bad pattern": {"--log", log, "--pattern", "nope"},
		"matches":     {"--jsonl", log, "--matches", "x", "--where", `event.kind == "x"`},
		"jsonl kind":  {"--jsonl", log},
	} {
		code, _, errOut := cli(t, append([]string{"add", "--state", state}, args...)...)
		if code == 0 || errOut == "" {
			t.Fatalf("%s: code=%d err=%q, want a refusal", name, code, errOut)
		}
	}
	if _, err := os.Stat(state); err == nil {
		if list := mustCLI(t, "list", "--state", state); strings.TrimSpace(list) != "" {
			t.Fatalf("list = %q, want no watch after refusals", list)
		}
	}
	if code, _, _ := cli(t, "add", "--store", filepath.Join(dir, "s.db"), "--log", log); code == 0 {
		t.Fatal("add with --store succeeded, want a refusal")
	}
}

func TestAddCompilesEverySourceFlag(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "watch.db")
	for i, args := range [][]string{
		{"--jsonl", filepath.Join(dir, "e.jsonl"), "--where", `event.kind == "x"`, "--clear-where", `event.kind == "y"`},
		{"--jsonl", filepath.Join(dir, "e2.jsonl"), "--where", `event.kind in ["x", "z"]`, "--pattern", "count_in_window", "--threshold", "2", "--window", "5m", "--group-by", "pkg"},
		{"--git-repo", dir},
		{"--pid", "1"},
		{"--pid-file", filepath.Join(dir, "p.pid")},
		{"--lock-file", filepath.Join(dir, "l.lock")},
	} {
		state := state + string(rune(0x61+i))
		mustCLI(t, append([]string{"add", "--state", state}, args...)...)
		var ws []map[string]any
		if err := json.Unmarshal([]byte(mustCLI(t, "list", "--state", state, "--json")), &ws); err != nil || len(ws) != 1 {
			t.Fatalf("%v: list = %v (%v)", args, ws, err)
		}
	}
	// Dropping removes the watch; dropping again is refused.
	mustCLI(t, "drop", "--state", state+"d", "process-1")
	if code, _, _ := cli(t, "drop", "--state", state+"d", "process-1"); code == 0 {
		t.Fatal("second drop succeeded")
	}
	// One state file reads one source.
	mustCLI(t, "add", "--state", state, "--id", "a", "--jsonl", filepath.Join(dir, "1.jsonl"), "--where", `event.kind == "x"`)
	if code, _, _ := cli(t, "add", "--state", state, "--id", "b", "--jsonl", filepath.Join(dir, "2.jsonl"), "--where", `event.kind == "x"`); code == 0 {
		t.Fatal("a second source in one state file was accepted")
	}
	if code, _, _ := cli(t, "add", "--state", state, "--id", "a", "--jsonl", filepath.Join(dir, "1.jsonl"), "--where", `event.kind == "x"`); code == 0 {
		t.Fatal("a duplicate id was accepted")
	}
}

func TestLintStandaloneRulesInCleanDirectory(t *testing.T) {
	dir := t.TempDir()
	rules := writeRule(t, dir, "all.toml", strings.Join([]string{
		stateRuleHead[:0] + strings.Replace(stateRuleHead, "%s", "j", 1) + "[rule.delivery]\nremediation=\"escalate\"\n" + stateRuleTail,
		strings.Replace(gitLagRule, "%s", dir, 1),
		strings.Replace(refUpdatedRule, "%s", dir, 1),
		strings.Replace(strings.Replace(processRule, "%s", "pid=1", 1), "proc-exited", "p", 1),
		"[[rule]]\nid=\"l\"\nseverity=\"info\"\n[rule.source]\ntype=\"log\"\npath=\"a.log\"\nmatch=\"(?P<state>x)\"\n[rule.reads]\nevents=[\"line\"]\n[rule.when]\ngroup_by=\"global\"\npattern=\"predicate_match\"\nmatch='event.state == \"x\"'\nwindow=\"1h\"\n[rule.guidance]\nsummary=\"s\"\ncheck=[\"c\"]\ndo=[\"d\"]\n[rule.delivery]\nremediation=\"escalate\"\n",
	}, "\n"))
	t.Chdir(dir)
	code, out, errOut := cli(t, "lint", "--rules", rules, "--no-shipped-rules")
	if code != 0 || !strings.Contains(out, "rule l ") || !strings.Contains(out, "rule p ") {
		t.Fatalf("lint code=%d out=%q err=%q, want clean", code, out, errOut)
	}
	bad := writeRule(t, dir, "bad.toml", strings.Replace(`[[rule]]
id="b"
severity="info"
[rule.source]
type="log"
path="a.log"
match="(unclosed"
[rule.reads]
events=["line"]
[rule.when]
group_by="global"
pattern="predicate_match"
window="1h"
[rule.guidance]
summary="s"
check=["c"]
do=["d"]
`, "x", "x", 1))
	if code, out, _ := cli(t, "lint", "--rules", filepath.Join(bad, "bad.toml"), "--no-shipped-rules"); code == 0 || !strings.Contains(out, "source.match") {
		t.Fatalf("lint of a bad regex code=%d out=%q, want a refusal", code, out)
	}
}

func TestLintShippedRulesStayGreen(t *testing.T) {
	if code, out, errOut := cli(t, "lint", "--rules", "rules", "--no-shipped-rules"); code != 0 {
		t.Fatalf("lint over rules/ code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestAgentWatchEditUpdatesAndListReflects(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "api.log")
	state := filepath.Join(dir, "watch.db")
	appendTo(t, log, "starting\n")

	mustCLI(t, "add", "--state", state, "--id", "api-ready", "--log", log,
		"--matches", `(?P<state>Listening|FATAL)`, "--where", `event.state == "Listening"`,
		"--once", "--owner", "agent-main", "--severity", "warning", "--note", "initial note")

	out := mustCLI(t, "edit", "api-ready", "--state", state,
		"--matches", `(?P<state>Listening|ERROR)`, "--where", `event.state == "ERROR"`,
		"--once=false", "--owner", "agent-ops", "--severity", "high", "--note", "updated note")
	if !strings.Contains(out, "edited watch api-ready owner=agent-ops once=false source=log") {
		t.Fatalf("edit = %q", out)
	}

	listText := mustCLI(t, "list", "--state", state)
	if !strings.Contains(listText, "api-ready owner=agent-ops once=false source=log active") {
		t.Fatalf("list = %q, want updated owner and once", listText)
	}

	var listed []struct {
		ID    string `json:"id"`
		Owner string `json:"owner"`
		Once  bool   `json:"once"`
		Spec  struct {
			Log      string `json:"log"`
			Matches  string `json:"matches"`
			Where    string `json:"where"`
			Severity string `json:"severity"`
			Note     string `json:"note"`
		} `json:"spec"`
	}
	if err := json.Unmarshal([]byte(mustCLI(t, "list", "--state", state, "--json")), &listed); err != nil {
		t.Fatalf("list --json: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("listed len = %d, want 1", len(listed))
	}
	got := listed[0]
	if got.ID != "api-ready" || got.Owner != "agent-ops" || got.Once || got.Spec.Log != log ||
		got.Spec.Matches != `(?P<state>Listening|ERROR)` || got.Spec.Where != `event.state == "ERROR"` ||
		got.Spec.Severity != "high" || got.Spec.Note != "updated note" {
		t.Fatalf("listed = %+v", got)
	}

	// Subsequent evaluation uses the updated definition.
	mustCLI(t, "eval", "--once", "--state", state)
	appendTo(t, log, "ERROR\n")
	notice := mustCLI(t, "wait", "--state", state, "--owner", "agent-ops", "--timeout", "30s", "--no-notify")
	if !strings.HasPrefix(notice, "WATCH_NOTICE 1 pending") || !strings.Contains(notice, "updated note") {
		t.Fatalf("wait after edit = %q", notice)
	}
}

func TestAgentWatchEditPreservesEpisodeAndCursor(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "api.log")
	state := filepath.Join(dir, "watch.db")
	appendTo(t, log, "starting\n")

	mustCLI(t, "add", "--state", state, "--id", "api-ready", "--log", log,
		"--matches", `(?P<state>FATAL)`, "--where", `event.state == "FATAL"`,
		"--owner", "agent-main", "--severity", "warning", "--note", "first note")
	mustCLI(t, "eval", "--once", "--state", state)
	appendTo(t, log, "FATAL\n")

	first := mustCLI(t, "wait", "--state", state, "--owner", "agent-main", "--timeout", "30s", "--no-notify")
	if !strings.HasPrefix(first, "WATCH_NOTICE 1 pending") {
		t.Fatalf("first wait = %q", first)
	}
	mustCLI(t, "seen", "--state", state, "--owner", "agent-main", "--through", "1")

	// Edit the active watch's note/severity; existing episode and seen cursor remain intact.
	mustCLI(t, "edit", "api-ready", "--state", state, "--severity", "high", "--note", "second note")

	statusOut := mustCLI(t, "status", "--state", state)
	if !strings.Contains(statusOut, "unsettled=1") || !strings.Contains(statusOut, "rule=api-ready") || !strings.Contains(statusOut, "state=open") {
		t.Fatalf("status after edit = %q, want open episode preserved", statusOut)
	}
	// Cursor through seq=1 is preserved, so wait does not re-emit seq=1.
	code, out, _ := cli(t, "wait", "--state", state, "--owner", "agent-main", "--timeout", "200ms", "--no-notify")
	if strings.Contains(out, "WATCH_NOTICE") {
		t.Fatalf("wait after edit re-emitted seen episode: code=%d out=%q", code, out)
	}
}

func TestAgentWatchEditRejectsInvalidAndRemedy(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "a.log")
	otherLog := filepath.Join(dir, "b.log")
	state := filepath.Join(dir, "watch.db")
	appendTo(t, log, "init\n")

	// Missing state file is refused.
	if code, _, errOut := cli(t, "edit", "w", "--state", state, "--note", "x"); code == 0 || errOut == "" {
		t.Fatalf("edit missing state: code=%d err=%q, want non-zero", code, errOut)
	}

	mustCLI(t, "add", "--state", state, "--id", "w1", "--log", log, "--once", "--note", "orig")
	mustCLI(t, "add", "--state", state, "--id", "w2", "--log", log)

	for name, args := range map[string][]string{
		"unknown id":         {"missing", "--state", state, "--note", "x"},
		"missing id":         {"--state", state, "--note", "x"},
		"remedy":             {"w1", "--state", state, "--remedy", "restart it"},
		"remedy with note":   {"w1", "--state", state, "--note", "x", "--remedy", "restart"},
		"store target":       {"w1", "--store", filepath.Join(dir, "s.db"), "--note", "x"},
		"no edit flags":      {"w1", "--state", state},
		"empty severity":     {"w1", "--state", state, "--severity", ""},
		"bad severity":       {"w1", "--state", state, "--severity", "loud"},
		"bad owner":          {"w1", "--state", state, "--owner", "bad owner"},
		"bad where":          {"w1", "--state", state, "--where", "event.x =="},
		"bad regex":          {"w1", "--state", state, "--matches", "(unclosed"},
		"two sources":        {"w1", "--state", state, "--log", log, "--jsonl", log},
		"conflicting source": {"w1", "--state", state, "--log", otherLog},
	} {
		code, _, errOut := cli(t, append([]string{"edit"}, args...)...)
		if code == 0 || errOut == "" {
			t.Fatalf("%s: code=%d err=%q, want non-zero with diagnostic", name, code, errOut)
		}
	}

	// Retired watch cannot be edited; dropped watch cannot be edited.
	mustCLI(t, "eval", "--once", "--state", state)
	appendTo(t, log, "fire\n")
	mustCLI(t, "wait", "--state", state, "--timeout", "30s", "--no-notify")
	mustCLI(t, "seen", "--state", state, "--through", "1")
	if code, _, errOut := cli(t, "edit", "w1", "--state", state, "--note", "after-retire"); code == 0 || !strings.Contains(errOut, "retired") {
		t.Fatalf("edit retired: code=%d err=%q, want retired diagnostic", code, errOut)
	}

	mustCLI(t, "drop", "--state", state, "w2")
	if code, _, errOut := cli(t, "edit", "w2", "--state", state, "--note", "after-drop"); code == 0 || !strings.Contains(errOut, "no watch") {
		t.Fatalf("edit dropped: code=%d err=%q, want no watch diagnostic", code, errOut)
	}
}
