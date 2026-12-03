package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/mschulkind-oss/tillr/record"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/watch"
)

// stateTestSource is the observation source the standalone tests register for
// the jsonl source type; every command in a test reads the same records.
type stateTestSource struct {
	mu      sync.Mutex
	records []watch.Observation
}

func (s *stateTestSource) add(kind, pkg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, watch.Observation{
		Seq: int64(len(s.records) + 1), TS: time.Now().UnixMilli(), Kind: kind, Fields: map[string]any{"pkg": pkg},
	})
}

func (s *stateTestSource) ReadWindow(_ context.Context, since int64, kinds []string) ([]watch.Observation, watch.SourceCursor, watch.SkippedLines, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var head int64
	if n := len(s.records); n > 0 {
		head = s.records[n-1].Seq
	}
	var out []watch.Observation
	for _, r := range s.records {
		if r.TS >= since && (len(kinds) == 0 || slices.Contains(kinds, r.Kind)) {
			out = append(out, r)
		}
	}
	return out, watch.SourceCursor{Epoch: 1, Seq: head}, 0, nil
}

func (s *stateTestSource) Project(context.Context, []string) (map[string]any, error) {
	return nil, nil
}

func (s *stateTestSource) WatchTargets() ([]string, time.Duration) { return nil, 0 }

const stateRuleHead = `[[rule]]
id="%s"
severity="warning"
[rule.reads]
events=["test.failed"]
[rule.when]
group_by="pkg"
pattern="count_in_window"
threshold=1
window="1h"
[rule.guidance]
summary="{{subject}} failed"
check=["read the log"]
do=["fix it"]
`

const stateRuleTail = `[rule.source]
type="jsonl"
path="events.jsonl"
`

// stateRules writes a builder-only rule and an everyone rule, neither naming a
// scope, and answers the rules directory.
func stateRules(t *testing.T, dir string) string {
	t.Helper()
	rules := filepath.Join(dir, "rules")
	if err := os.MkdirAll(rules, 0o700); err != nil {
		t.Fatal(err)
	}
	doc := strings.Replace(stateRuleHead, "%s", "builder-only", 1) + "[rule.delivery]\nremediation=\"escalate\"\nreceiver=\"builder\"\n" + stateRuleTail +
		"\n" + strings.Replace(stateRuleHead, "%s", "for-all", 1) + "[rule.delivery]\nremediation=\"escalate\"\nreceiver=\"*\"\n" + stateRuleTail
	if err := os.WriteFile(filepath.Join(rules, "state.toml"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	return rules
}

func useStateSource(t *testing.T) *stateTestSource {
	t.Helper()
	src := &stateTestSource{}
	previous, had := sourceFactories["jsonl"]
	sourceFactories["jsonl"] = func(string, map[string]any) (watch.ObservationSource, error) { return src, nil }
	t.Cleanup(func() {
		if had {
			sourceFactories["jsonl"] = previous
		} else {
			delete(sourceFactories, "jsonl")
		}
	})
	return src
}

func cli(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(t.Context(), args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func mustCLI(t *testing.T, args ...string) string {
	t.Helper()
	code, out, errOut := cli(t, args...)
	if code != 0 {
		t.Fatalf("%v: code=%d stdout=%q stderr=%q", args, code, out, errOut)
	}
	return out
}

type stateAlerts struct {
	Alerts []struct {
		ID     string `json:"alert_id"`
		RuleID string `json:"rule_id"`
	} `json:"alerts"`
}

func alertID(t *testing.T, state, rules, ruleID string) string {
	t.Helper()
	var s stateAlerts
	if err := json.Unmarshal([]byte(mustCLI(t, "status", "--state", state, "--rules", rules, "--json")), &s); err != nil {
		t.Fatal(err)
	}
	for _, a := range s.Alerts {
		if a.RuleID == ruleID {
			return a.ID
		}
	}
	t.Fatalf("no alert for rule %s in %+v", ruleID, s)
	return ""
}

func TestStateFacesRunEndToEndWithoutATillrDirectory(t *testing.T) {
	src := useStateSource(t)
	dir := t.TempDir()
	rules := stateRules(t, dir)
	state := filepath.Join(dir, "watch.db")
	common := []string{"--state", state, "--rules", rules}

	mustCLI(t, append([]string{"eval", "--once"}, common...)...)
	src.add("test.failed", "pkg-a")
	mustCLI(t, append([]string{"eval", "--once"}, common...)...)

	status := mustCLI(t, append([]string{"status"}, common...)...)
	if !strings.Contains(status, "alert ") || !strings.Contains(status, "rule=builder-only") || !strings.Contains(status, "rule=for-all") {
		t.Fatalf("status = %q, want one alert per rule", status)
	}
	forAll := alertID(t, state, rules, "for-all")
	builderOnly := alertID(t, state, rules, "builder-only")

	// ack, investigate and settle accept an external --item with no items table.
	mustCLI(t, "ack", forAll, "--state", state, "--by", "builder")
	mustCLI(t, "investigate", builderOnly, "--state", state, "--by", "builder", "--cause", "flaky", "--evidence", "log line 3")
	if out := mustCLI(t, "settle", builderOnly, "--state", state, "--by", "builder", "--outcome", "fix-fault", "--item", "EXT-123"); !strings.Contains(out, "EXT-123") {
		t.Fatalf("settle = %q, want the external reference", out)
	}
	if out := mustCLI(t, append([]string{"status", "--unsettled"}, common...)...); strings.Contains(out, "rule=builder-only") && !strings.Contains(out, `item="EXT-123"`) {
		t.Fatalf("status after settle = %q, want item EXT-123", out)
	}
	if code, _, errOut := cli(t, "settle", forAll, "--state", state, "--by", "builder", "--outcome", "fix-fault", "--item", ""); code == 0 {
		t.Fatalf("settle with an empty --item succeeded; stderr=%q", errOut)
	}

	// silence by rule, list and lift.
	created := mustCLI(t, append([]string{"silence", "--rule", "for-all", "--var", "pkg=pkg-a", "--by", "builder", "--item", "EXT-9", "--reason", "known", "--until", "1h", "--cause", "c", "--evidence", "e"}, common...)...)
	var silenceID string
	for _, w := range strings.Fields(created) {
		if strings.HasPrefix(w, "sil") || strings.HasPrefix(w, "silence-") {
			silenceID = w
		}
	}
	list := mustCLI(t, "silence", "list", "--state", state)
	if !strings.Contains(list, "rule=for-all") {
		t.Fatalf("silence list = %q", list)
	}
	if silenceID == "" {
		silenceID = strings.Fields(list)[1]
	}
	mustCLI(t, "silence", "lift", silenceID, "--state", state, "--by", "builder", "--reason", "done")
	if all := mustCLI(t, "silence", "list", "--all", "--state", state); !strings.Contains(all, "lifted_by") {
		t.Fatalf("silence list --all = %q, want the lifted silence", all)
	}

	// rule list, show, tune, export and reset.
	if list := mustCLI(t, append([]string{"rule", "list"}, common...)...); !strings.Contains(list, "rule for-all ") || strings.Contains(list, "drain-") {
		t.Fatalf("rule list = %q, want only the file rules", list)
	}
	mustCLI(t, append([]string{"rule", "show", "for-all"}, common...)...)
	mustCLI(t, append([]string{"rule", "tune", "for-all", "--by", "builder", "--set", "when.threshold=3"}, common...)...)
	if out := mustCLI(t, append([]string{"rule", "export"}, common...)...); !strings.Contains(out, "for-all") {
		t.Fatalf("rule export = %q", out)
	}
	mustCLI(t, append([]string{"rule", "reset", "for-all", "--by", "builder"}, common...)...)
	added := filepath.Join(dir, "added.toml")
	if err := os.WriteFile(added, []byte(strings.Replace(stateRuleHead, "%s", "added-rule", 1)+"[rule.delivery]\nremediation=\"escalate\"\n"+stateRuleTail), 0o600); err != nil {
		t.Fatal(err)
	}
	mustCLI(t, append([]string{"rule", "add", added, "--by", "builder"}, common...)...)

	if _, err := os.Stat(filepath.Join(dir, ".tillr")); !os.IsNotExist(err) {
		t.Fatalf(".tillr exists beside the state file: %v", err)
	}
}

func TestStateOwnersKeepIndependentCursorsLocksAndReceivers(t *testing.T) {
	src := useStateSource(t)
	dir := t.TempDir()
	rules := stateRules(t, dir)
	state := filepath.Join(dir, "watch.db")
	common := []string{"--state", state, "--rules", rules}
	mustCLI(t, append([]string{"eval", "--once"}, common...)...)
	src.add("test.failed", "pkg-a")

	wait := func(owner string, extra ...string) (int, string, string) {
		args := append([]string{"wait", "--owner", owner, "--timeout", "5s"}, common...)
		return cli(t, append(args, extra...)...)
	}
	// builder reads both rules; reviewer only the "*" rule.
	code, out, errOut := wait("builder")
	if code != 0 || !strings.HasPrefix(out, "WATCH_NOTICE 2 pending, through_seq ") || errOut != "" {
		t.Fatalf("builder wait: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if strings.Contains(out, "TILLR_WATCH_NOTICE") || !strings.Contains(out, "--state ") || strings.Contains(out, "--store ") {
		t.Fatalf("builder wait = %q, want WATCH_NOTICE and --state hints only", out)
	}
	if !strings.Contains(out, "rule for-all") && !strings.Contains(out, " for-all ") || !strings.Contains(out, " builder-only ") {
		t.Fatalf("builder wait = %q, want both rules", out)
	}
	code, out, errOut = wait("reviewer")
	if code != 0 || !strings.HasPrefix(out, "WATCH_NOTICE 1 pending, through_seq ") || strings.Contains(out, "builder-only") || errOut != "" {
		t.Fatalf("reviewer wait: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	// The re-arm line omits --owner only for the default owner.
	if !strings.Contains(out, "re-arm: tillr watch wait --state ") || !strings.Contains(out, "--owner 'reviewer'") {
		t.Fatalf("reviewer re-arm = %q", out)
	}

	// Confirming builder's cursor leaves reviewer's pending notice alone.
	var through int
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "WATCH_NOTICE") {
			if _, err := fmtSscan(line, &through); err != nil {
				t.Fatal(err)
			}
		}
	}
	mustCLI(t, "seen", "--state", state, "--owner", "builder", "--through", itoa(through))
	if code, out, _ := wait("builder", "--timeout", "30ms"); code != record.ExitNegative {
		t.Fatalf("builder wait after seen: code=%d stdout=%q, want quiet", code, out)
	}
	if code, out, _ := wait("reviewer", "--timeout", "30ms"); code != 0 || !strings.HasPrefix(out, "WATCH_NOTICE 1 pending") {
		t.Fatalf("reviewer wait after builder seen: code=%d stdout=%q, want still pending", code, out)
	}

	// Each owner attached under its own lock file beside the state file.
	locks, err := os.ReadDir(state + ".watch-attached")
	if err != nil || len(locks) != 2 {
		t.Fatalf("attachment locks = %v (%v), want two", locks, err)
	}
	for _, owner := range []string{"builder", "reviewer"} {
		if _, err := os.Stat(attachmentPath(state, owner)); err != nil {
			t.Fatalf("no lock for %s: %v", owner, err)
		}
	}
	if attachmentPath(state, "builder") == attachmentPath(state, "reviewer") {
		t.Fatal("owners share one lock file")
	}
}

func TestStateDefaultOwnerIsDefault(t *testing.T) {
	src := useStateSource(t)
	dir := t.TempDir()
	rules := stateRules(t, dir)
	state := filepath.Join(dir, "watch.db")
	common := []string{"--state", state, "--rules", rules}
	mustCLI(t, append([]string{"eval", "--once"}, common...)...)
	src.add("test.failed", "pkg-a")
	out := mustCLI(t, append([]string{"wait", "--timeout", "5s"}, common...)...)
	if !strings.HasPrefix(out, "WATCH_NOTICE 1 pending") || strings.Contains(out, "--owner") {
		t.Fatalf("wait = %q, want the default owner's notice and no --owner in re-arm", out)
	}
	if _, err := os.Stat(attachmentPath(state, "default")); err != nil {
		t.Fatalf("no attachment for the default owner: %v", err)
	}
}

func TestStateStatusOnAMissingPathCreatesNothing(t *testing.T) {
	useStateSource(t)
	dir := t.TempDir()
	rules := stateRules(t, dir)
	state := filepath.Join(dir, "state", "watch.db")
	out := mustCLI(t, "status", "--state", state, "--rules", rules)
	if !strings.Contains(out, "summary unsettled=0") {
		t.Fatalf("status = %q, want an empty summary", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "state")); !os.IsNotExist(err) {
		t.Fatalf("status created %s: %v", filepath.Join(dir, "state"), err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "rules" {
		t.Fatalf("directory after status = %v (%v), want only rules", entries, err)
	}
}

func TestStateWritesRefuseAMissingStateFile(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "missing.db")
	for _, args := range [][]string{
		{"ack", "alert-1", "--state", state, "--by", "me"},
		{"silence", "lift", "sil-1", "--state", state, "--by", "me", "--reason", "x"},
	} {
		if code, _, _ := cli(t, args...); code == 0 {
			t.Fatalf("%v succeeded on a missing state file", args)
		}
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatalf("a write command created the state file: %v", err)
	}
}

func TestStateBackendFlagsAreMutuallyExclusive(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "watch.db")
	store := filepath.Join(dir, "state.db")
	for _, args := range [][]string{
		{"eval", "--once", "--state", state, "--store", store},
		{"status", "--state", state, "--store", store},
		{"wait", "--state", state, "--store", store},
		{"ack", "a", "--state", state, "--store", store, "--by", "x"},
		{"silence", "list", "--state", state, "--store", store},
		{"rule", "list", "--state", state, "--store", store},
	} {
		code, _, errOut := cli(t, args...)
		if code == 0 || !strings.Contains(errOut, "mutually exclusive") {
			t.Fatalf("%v: code=%d stderr=%q, want a mutual-exclusion refusal", args, code, errOut)
		}
	}
	for _, args := range [][]string{{"eval", "--once"}, {"status"}, {"wait"}, {"seen", "--through", "1"}, {"rule", "list"}, {"silence", "list"}} {
		if code, _, _ := cli(t, args...); code == 0 {
			t.Fatalf("%v succeeded with no backend", args)
		}
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatalf("a refused command created the state file: %v", err)
	}
}

func TestStateRefusesARuleWithoutASourceAndSkipsShippedRules(t *testing.T) {
	dir := t.TempDir()
	rules := filepath.Join(dir, "rules")
	if err := os.MkdirAll(rules, 0o700); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "watch.db")
	// No rules directory: shipped tillr rules are skipped, not loaded.
	if out := mustCLI(t, "rule", "list", "--state", state); out != "" {
		t.Fatalf("rule list with no rules = %q, want none", out)
	}
	if err := os.WriteFile(filepath.Join(rules, "nosource.toml"), []byte(strings.Replace(stateRuleHead, "%s", "no-source", 1)+"[rule.delivery]\nremediation=\"escalate\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, face := range [][]string{{"eval", "--once"}, {"status"}, {"wait", "--timeout", "30ms"}, {"rule", "list"}} {
		code, _, errOut := cli(t, append(face, "--state", state, "--rules", rules)...)
		if code == 0 || !strings.Contains(errOut, "[rule.source]") {
			t.Fatalf("%v: code=%d stderr=%q, want a refusal naming [rule.source]", face, code, errOut)
		}
	}
}

func TestStateRuleWithAnUnavailableSourceTypeIsRefusedByName(t *testing.T) {
	dir := t.TempDir()
	rules := stateRules(t, dir)
	state := filepath.Join(dir, "watch.db")
	previous := sourceFactories["jsonl"]
	t.Cleanup(func() { sourceFactories["jsonl"] = previous })
	delete(sourceFactories, "jsonl")
	code, _, errOut := cli(t, "eval", "--once", "--state", state, "--rules", rules)
	if code == 0 || !strings.Contains(errOut, `type "jsonl"`) {
		t.Fatalf("code=%d stderr=%q, want the unavailable source type named", code, errOut)
	}
}

func TestStateDaemonEvaluatesOnAStateFileWrite(t *testing.T) {
	src := useStateSource(t)
	dir := t.TempDir()
	rules := stateRules(t, dir)
	state := filepath.Join(dir, "watch.db")
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)

	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	done := make(chan int, 1)
	go func() {
		var out, errOut bytes.Buffer
		done <- run(ctx, []string{"daemon", "--state", state, "--rules", rules}, &out, &errOut)
	}()
	// The source has a new record and any write to the state file, here a
	// rule tune from another process, wakes the daemon to read it.
	src.add("test.failed", "pkg-a")
	mustCLI(t, "rule", "tune", "for-all", "--by", "builder", "--set", "when.threshold=1", "--state", state, "--rules", rules)
	eventually(t, func() bool {
		st, err := watch.OpenSQLiteStateReadOnly(ctx, state)
		if err != nil {
			return false
		}
		defer st.Close()
		var n int
		err = st.ReadState(ctx, func(r watch.StateReader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM alert_episodes WHERE state = 'open'`).Scan(&n)
		})
		return err == nil && n == 2
	})
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("daemon exit = %d, want 0 on cancellation", code)
		}
	case <-time.After(hangGuard):
		t.Fatal("daemon did not stop")
	}
}

func TestStoreModeKeepsTheTillrNoticeHeaderAndForegroundOwner(t *testing.T) {
	s, rules := fixture(t, false)
	args := []string{"--store", s.Path(), "--rules", rules, "--no-shipped-rules"}
	mustCLI(t, append([]string{"eval", "--once"}, args...)...)
	fact(t, s, `{"item_id":"a"}`)
	fact(t, s, `{"item_id":"a"}`)
	out := mustCLI(t, append([]string{"wait", "--timeout", "5s"}, args...)...)
	if !strings.HasPrefix(out, "TILLR_WATCH_NOTICE 1 pending, through_seq ") || strings.Contains(out, "\nWATCH_NOTICE") || !strings.Contains(out, "--store ") {
		t.Fatalf("store-mode wait = %q, want TILLR_WATCH_NOTICE and --store hints", out)
	}
	if strings.Contains(out, "--owner") {
		t.Fatalf("store-mode re-arm = %q, want the foreground owner omitted", out)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// fmtSscan reads the through_seq out of a WATCH_NOTICE header line.
func fmtSscan(line string, through *int) (int, error) {
	return fmt.Sscanf(line, "WATCH_NOTICE 1 pending, through_seq %d", through)
}
