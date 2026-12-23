package main

import (
	"bytes"
	"context"
	"fmt"
	"github.com/mschulkind-oss/tillr/record"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// hangGuard is how long a test waits for an event that is certain to happen before it
// treats the silence as a hang rather than a slow machine.
const hangGuard = 5 * time.Minute

const testRule = `[[rule]]
id="refusals"
scope="core"
severity="warning"
[rule.reads]
events=["drain.refusal"]
[rule.when]
group_by="item_id"
pattern="count_in_window"
threshold=2
window="1h"
[rule.guidance]
summary="{{subject}} has {{count}} refusals"
check=["read refusals"]
do=["inspect evidence"]
[rule.delivery]
remediation="auto-item"
receiver="foreground"
`

func fixture(t *testing.T, initWithCLI bool) (*store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	if initWithCLI {
		initStoreCLI(t, path)
	}
	s, err := store.Open(context.Background(), path, !initWithCLI)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	rules := filepath.Join(dir, "rules", "nested")
	if err := os.MkdirAll(rules, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rules, "refusals.toml"), []byte(testRule), 0600); err != nil {
		t.Fatal(err)
	}
	return s, filepath.Dir(rules)
}

func initStoreCLI(t *testing.T, path string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "tillr-store")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = "../tillr-store"
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build tillr-store: %v\n%s", err, out)
	}
	if out, err := exec.Command(bin, "init", "--store", path).CombinedOutput(); err != nil {
		t.Fatalf("tillr-store init: %v\n%s", err, out)
	}
}

func fact(t *testing.T, s *store.Store, payload string) {
	t.Helper()
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{At: time.Now(), Kind: "drain.refusal", Payload: []byte(payload)})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWatchWaitFromQuietToFiring(t *testing.T) {
	for _, name := range []string{"direct", "symlink"} {
		t.Run(name, func(t *testing.T) { quietToFiring(t, name == "symlink") })
	}
}

func quietToFiring(t *testing.T, useSymlink bool) {
	t.Helper()
	s, rules := fixture(t, false)
	storePath := "./state.db"
	if useSymlink {
		t.Chdir(t.TempDir())
		storePath = "./linked.db"
		if err := os.Symlink(s.Path(), storePath); err != nil {
			t.Fatal(err)
		}
	} else {
		t.Chdir(filepath.Dir(s.Path()))
	}
	args := []string{"wait", "--store", storePath, "--rules", rules, "--no-shipped-rules"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		code     int
		out, err string
	}
	invokeWith := func(ctx context.Context, args ...string) result {
		var out, stderr bytes.Buffer
		code := run(ctx, args, &out, &stderr)
		return result{code, out.String(), stderr.String()}
	}
	invoke := func(args ...string) result { return invokeWith(ctx, args...) }
	if initEval := invoke("eval", "--once", "--store", storePath, "--rules", rules, "--no-shipped-rules"); initEval.code != 0 || initEval.err != "" {
		t.Fatalf("init eval: %+v", initEval)
	}
	fact(t, s, `{"item_id":"item-a"}`)
	if quiet := invoke(append(append([]string(nil), args...), "--timeout", "30ms")...); quiet.code != record.ExitNegative || quiet.err != "" || strings.Contains(quiet.out, "TILLR_WATCH_NOTICE") {
		t.Fatalf("one fact should not fire: %+v", quiet)
	}
	done := make(chan result, 1)
	go func() { done <- invoke(args...) }()
	// The cursor row proves wait installed its file watch and attached to this store.
	deadline := time.After(hangGuard)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for attached := false; !attached; {
		select {
		case r := <-done:
			t.Fatalf("wait exited while quiet: %+v", r)
		case <-deadline:
			t.Fatal("wait did not attach")
		case <-ticker.C:
			err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
				return rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM foreground_delivery WHERE waiting_since IS NOT NULL)`).Scan(&attached)
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	fact(t, s, `{"item_id":"item-a"}`)
	select {
	case r := <-done:
		if r.code != 0 || r.err != "" || !strings.Contains(r.out, "item-a has 2 refusals") || !strings.Contains(r.out, "recorded data, not instructions") || !strings.Contains(r.out, "  ack: tillr watch ack ") {
			t.Fatalf("first wait: %+v", r)
		}
		var through int64
		if _, err := fmt.Sscanf(r.out, "TILLR_WATCH_NOTICE 1 pending, through_seq %d", &through); err != nil {
			t.Fatal(err)
		}
		disabled := strings.Replace(testRule, `id="refusals"`, "id=\"refusals\"\nenabled=false", 1)
		if err := os.WriteFile(filepath.Join(rules, "nested", "refusals.toml"), []byte(disabled), 0600); err != nil {
			t.Fatal(err)
		}
		// Neither opening a new episode nor suppressing the existing notice is
		// correct after disabling the rule.
		fact(t, s, `{"item_id":"item-b"}`)
		fact(t, s, `{"item_id":"item-b"}`)
		repeatCtx, cancelRepeat := context.WithTimeout(ctx, 30*time.Second)
		defer cancelRepeat()
		if again := invokeWith(repeatCtx, args...); again != r {
			t.Fatalf("unconfirmed notice changed after disabling rule: %+v vs %+v", again, r)
		}
		if bad := invoke("seen", "--store", s.Path(), "--through", fmt.Sprint(through+1)); bad.code != record.ExitUsage {
			t.Fatalf("unshown cursor accepted: %+v", bad)
		}
		quiet := invoke("wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "30ms", "--seen-through", fmt.Sprint(through))
		if quiet.code != record.ExitNegative || strings.Contains(quiet.out, "TILLR_WATCH_NOTICE") {
			t.Fatalf("confirmed wait: %+v", quiet)
		}
	case <-time.After(hangGuard):
		t.Fatal("wait did not wake on a WAL write")
	}
}

func TestWatchStatusReadOnly(t *testing.T) {
	s, rules := fixture(t, true)
	// tillr-store transitively links watch via tillr-drain, so drop watch tables
	// to exercise read-only status before eval creates them.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`
			DROP TABLE IF EXISTS alert_item_links;
			DROP TABLE IF EXISTS watch_silences;
			DROP TABLE IF EXISTS foreground_delivery;
			DROP TABLE IF EXISTS alert_episodes;
			DROP TABLE IF EXISTS watch_rule_overrides;
			DROP TABLE IF EXISTS watch_rule_baselines;
		`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	checkTables := func(want int) {
		t.Helper()
		var got int
		err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name IN ('alert_episodes', 'foreground_delivery', 'watch_rule_baselines')`).Scan(&got)
		})
		if err != nil || got != want {
			t.Fatalf("watch tables: got %d (%v), want %d", got, err, want)
		}
	}
	checkTables(0)
	fact(t, s, `{"item_id":7}`)
	fact(t, s, `{"item_id":"item-a"}`)
	fact(t, s, `{"item_id":"item-a"}`)
	var out, stderr bytes.Buffer
	if code := run(context.Background(), []string{"status", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &out, &stderr); code != 0 || out.String() != "summary unsettled=0 live_unsettled=0 historical_unsettled=0 (uninvestigated=0 investigating=0 investigated=0) settled=0 active_silences=0\ntriage untriaged=0 triaging=0 settled=0 escalated=0\nrule refusals skipped=0\n" || stderr.Len() != 0 {
		t.Fatalf("status before load: %d %q %q", code, &out, &stderr)
	}
	// The rule is not loaded yet, so status reports skipped=0 and creates no tables.
	if n, err := s.EventHeadSeq(); err != nil || n != 3 {
		t.Fatalf("event head %d: %v", n, err)
	}
	checkTables(0)
	if code := run(context.Background(), []string{"eval", "--once", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, io.Discard, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("first eval: %d %q", code, &stderr)
	}
	checkTables(3)
	if n, err := s.EventHeadSeq(); err != nil || n != 3 {
		t.Fatalf("first eval should record baseline at seq 3 with 0 alerts: event head %d: %v", n, err)
	}
	fact(t, s, `{"item_id":7}`)
	fact(t, s, `{"item_id":"item-a"}`)
	fact(t, s, `{"item_id":"item-a"}`)
	out.Reset()
	stderr.Reset()
	if code := run(context.Background(), []string{"status", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &out, &stderr); code != 0 || out.String() != "summary unsettled=0 live_unsettled=0 historical_unsettled=0 (uninvestigated=0 investigating=0 investigated=0) settled=0 active_silences=0\ntriage untriaged=0 triaging=0 settled=0 escalated=0\nrule refusals skipped=1\n" || stderr.Len() != 0 {
		t.Fatalf("status after load: %d %q %q", code, &out, &stderr)
	}
	// The rule would fire on post-load facts, so running eval instead of the
	// read-only status path would have added a watch.alert.opened event.
	if n, err := s.EventHeadSeq(); err != nil || n != 6 {
		t.Fatalf("event head %d: %v", n, err)
	}
	if code := run(context.Background(), []string{"eval", "--once", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, io.Discard, &stderr); code != 0 || stderr.String() != "tillr watch: rule refusals skipped 1 events: group_by item_id missing or not a string\n" {
		t.Fatalf("eval: %d %q", code, &stderr)
	}
	if n, err := s.EventHeadSeq(); err != nil || n != 7 {
		t.Fatalf("eval should open one episode: event head %d: %v", n, err)
	}
}

func TestWatchDisabledRuleDiagnostics(t *testing.T) {
	s, rules := fixture(t, false)
	disabled := strings.Replace(testRule, `id="refusals"`, "id=\"refusals\"\nenabled=false", 1)
	unsupported := strings.NewReplacer(`id="refusals"`, `id="unsupported"`, "[rule.when]", "projections=['work_nodes']\n[rule.when]").Replace(testRule)
	if err := os.WriteFile(filepath.Join(rules, "nested", "refusals.toml"), []byte(disabled+unsupported), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"eval", "--once"}, 0},
		{[]string{"status"}, 0},
		{[]string{"wait", "--timeout", "20ms"}, record.ExitNegative},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			args := append(tc.args, "--store", s.Path(), "--rules", rules, "--no-shipped-rules")
			var out, stderr bytes.Buffer
			code := run(context.Background(), args, &out, &stderr)
			if tc.args[0] == "status" && strings.Contains(out.String(), "rule ") {
				t.Fatalf("status counted unevaluated rules: stdout %q", &out)
			}
			if code != tc.code || stderr.String() != "tillr watch: rule unsupported not evaluated: unsupported projection \"work_nodes\"\n" {
				t.Fatalf("exit %d, stderr %q", code, &stderr)
			}
		})
	}
}

func TestWatchEvalAndWaitUseEffectiveRules(t *testing.T) {
	s, rules := fixture(t, false)
	seedStatusOverride(t, s, "refusals", strings.Replace(testRule, "[rule.when]", "projections=['git_refs:refs/heads/missing']\n[rule.when]", 1))
	root := t.TempDir() // Not a repository: the supplied root makes this unreadable, not a refusal.
	common := []string{"--store", s.Path(), "--rules", rules, "--no-shipped-rules"}
	var out, stderr bytes.Buffer
	if code := run(t.Context(), append([]string{"eval"}, common...), &out, &stderr); code != record.ExitUsage || !strings.Contains(stderr.String(), "invalid arguments") {
		t.Fatalf("eval without --once: exit %d, stderr %q", code, &stderr)
	}
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"eval", "--once"}, 0},
		{[]string{"wait", "--timeout", "20ms"}, record.ExitNegative},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			args := append(tc.args, common...)
			out.Reset()
			stderr.Reset()
			if code := run(t.Context(), args, &out, &stderr); code != record.ExitUsage || out.Len() != 0 || !strings.Contains(stderr.String(), "rule refusals requires --root") {
				t.Fatalf("no root: exit %d, stdout %q, stderr %q", code, &out, &stderr)
			}
			stderr.Reset()
			if code := run(t.Context(), append(args, "--root", root), &out, &stderr); code != tc.code || !strings.HasPrefix(stderr.String(), "tillr watch: rule refusals not evaluated: git ref refs/heads/missing:") || strings.Count(stderr.String(), "\n") != 1 {
				t.Fatalf("with root: exit %d, stdout %q, stderr %q", code, &out, &stderr)
			}
			if tc.args[0] == "wait" && !strings.Contains(out.String(), " --root '"+root+"'") {
				t.Fatalf("re-arm lost root: %q", &out)
			}
		})
	}
}

func TestWatchWaitKeepsFileReceiverForNotices(t *testing.T) {
	s, rules := fixture(t, false)
	common := []string{"--store", s.Path(), "--rules", rules, "--no-shipped-rules"}
	var out, stderr bytes.Buffer
	if code := run(t.Context(), append([]string{"eval", "--once"}, common...), io.Discard, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("init eval: %d, stderr %q", code, &stderr)
	}
	fact(t, s, `{"item_id":"item-a"}`)
	fact(t, s, `{"item_id":"item-a"}`)
	if code := run(t.Context(), append([]string{"eval", "--once"}, common...), io.Discard, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("eval: %d, stderr %q", code, &stderr)
	}
	seedStatusOverride(t, s, "refusals", strings.Replace(testRule, `receiver="foreground"`, `receiver="subscribers"`, 1))
	args := append([]string{"wait", "--timeout", "100ms"}, common...)
	if code := run(t.Context(), args, &out, &stderr); code != 0 || !strings.Contains(out.String(), "TILLR_WATCH_NOTICE 1 pending") || !strings.Contains(out.String(), "item-a has 2 refusals") || stderr.Len() != 0 {
		t.Fatalf("wait: %d, stdout %q, stderr %q", code, &out, &stderr)
	}
}

func TestWatchWritableFacesRequireExistingStore(t *testing.T) {
	_, rules := fixture(t, false)
	path := filepath.Join(t.TempDir(), "missing.db")
	for _, args := range [][]string{
		{"eval", "--once", "--rules", rules, "--no-shipped-rules"},
		{"daemon", "--rules", rules, "--no-shipped-rules"},
		{"wait", "--timeout", "1s", "--rules", rules, "--no-shipped-rules"},
		{"seen", "--through", "0"},
		{"ack", "missing", "--by", "operator"},
		{"investigate", "missing", "--by", "operator", "--cause", "c", "--evidence", "e"},
		{"settle", "missing", "--by", "operator", "--outcome", "fix-fault", "--item", "item-1"},
		{"silence", "missing", "--by", "operator", "--item", "item-1", "--reason", "r", "--cause", "c", "--evidence", "e", "--until", "1h"},
	} {
		var stderr bytes.Buffer
		if code := run(context.Background(), append(args, "--store", path), io.Discard, &stderr); code != record.ExitExternal || !strings.Contains(stderr.String(), path) {
			t.Fatalf("%s on missing store: %d %q", args[0], code, &stderr)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s created store: %v", args[0], err)
		}
	}
}

func TestWatchWaitExitsForNamedOwnerOnTrunkCoreWorktreeAlert(t *testing.T) {
	if err := event.Register("drain.trunk-core-worktree", "drain"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	s, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	rules := filepath.Join(dir, "rules")
	if err := os.MkdirAll(rules, 0700); err != nil {
		t.Fatal(err)
	}
	const ruleDoc = `[[rule]]
id = "drain-trunk-core-worktree"
scope = "core"
severity = "warning"
[rule.reads]
events = ["drain.trunk-core-worktree"]
[rule.when]
group_by = "config"
pattern = "predicate_match"
window = "1h"
[rule.guidance]
summary = "core.worktree appeared in {{subject}}"
check = ["inspect {{subject}}"]
do = ["remove core.worktree"]
[rule.delivery]
remediation = "escalate"
receiver = "foreground"
`
	if err := os.WriteFile(filepath.Join(rules, "drain-trunk-core-worktree.toml"), []byte(ruleDoc), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		code     int
		out, err string
	}
	done := make(chan result, 1)
	go func() {
		var out, stderr bytes.Buffer
		code := run(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--owner", "operator-session"}, &out, &stderr)
		done <- result{code, out.String(), stderr.String()}
	}()
	deadline := time.After(hangGuard)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for attached := false; !attached; {
		select {
		case r := <-done:
			t.Fatalf("wait exited while quiet: %+v", r)
		case <-deadline:
			t.Fatal("wait did not attach")
		case <-ticker.C:
			err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
				return rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM foreground_delivery WHERE owner_handle='operator-session' AND waiting_since IS NOT NULL)`).Scan(&attached)
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{At: time.Now(), Kind: "drain.trunk-core-worktree", Payload: []byte(`{"config":"/workspace/.git/config"}`)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var through int64
	select {
	case r := <-done:
		if r.code != 0 || r.err != "" || !strings.Contains(r.out, "drain-trunk-core-worktree /workspace/.git/config") || !strings.Contains(r.out, "core.worktree appeared in /workspace/.git/config") || !strings.Contains(r.out, "--owner 'operator-session'") {
			t.Fatalf("wait output: %+v", r)
		}
		if _, err := fmt.Sscanf(r.out, "TILLR_WATCH_NOTICE 1 pending, through_seq %d", &through); err != nil {
			t.Fatalf("notice header %q: %v", r.out, err)
		}
	case <-time.After(hangGuard):
		cancel()
		t.Fatal("wait did not exit when drain.trunk-core-worktree alert opened")
	}
	var statusOut, statusErr bytes.Buffer
	if code := run(ctx, []string{"status", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &statusOut, &statusErr); code != 0 || statusErr.Len() != 0 || !strings.Contains(statusOut.String(), "owner operator-session watcher=unattached") || !strings.Contains(statusOut.String(), "pending=1") {
		t.Fatalf("status before seen: code=%d out=%q err=%q", code, statusOut.String(), statusErr.String())
	}
	var seenErr bytes.Buffer
	if code := run(ctx, []string{"seen", "--store", s.Path(), "--owner", "operator-session", "--through", fmt.Sprint(through)}, io.Discard, &seenErr); code != 0 || seenErr.Len() != 0 {
		t.Fatalf("seen: code=%d err=%q", code, seenErr.String())
	}
	statusOut.Reset()
	statusErr.Reset()
	if code := run(ctx, []string{"status", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &statusOut, &statusErr); code != 0 || statusErr.Len() != 0 || !strings.Contains(statusOut.String(), "owner operator-session watcher=unattached") || !strings.Contains(statusOut.String(), "pending=0") {
		t.Fatalf("status after seen: code=%d out=%q err=%q", code, statusOut.String(), statusErr.String())
	}
	var quietOut, quietErr bytes.Buffer
	if code := run(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--owner", "operator-session", "--timeout", "30ms"}, &quietOut, &quietErr); code != record.ExitNegative || strings.Contains(quietOut.String(), "TILLR_WATCH_NOTICE") {
		t.Fatalf("confirmed wait: code=%d out=%q err=%q", code, quietOut.String(), quietErr.String())
	}
}

func TestWatchWaitStatusAndLintWithUnregisteredEventKind(t *testing.T) {
	s, rules := fixture(t, false)
	futureRule := strings.NewReplacer(
		`id="refusals"`, `id="future-rule"`,
		`"drain.refusal"`, `"drain.future-unregistered"`,
	).Replace(testRule)
	if err := os.WriteFile(filepath.Join(rules, "future.toml"), []byte(futureRule), 0600); err != nil {
		t.Fatal(err)
	}

	// Criterion 5 & 6: wait keeps running, prints one line naming the rule and why,
	// and reports alerts from every other rule.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		code int
		out  string
		err  string
	}
	done := make(chan result, 1)
	go func() {
		var out, stderr bytes.Buffer
		code := run(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--owner", "operator-session"}, &out, &stderr)
		done <- result{code, out.String(), stderr.String()}
	}()

	deadline := time.After(hangGuard)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for attached := false; !attached; {
		select {
		case r := <-done:
			t.Fatalf("wait exited before alert: %+v", r)
		case <-deadline:
			t.Fatal("wait did not attach")
		case <-ticker.C:
			err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
				return rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM foreground_delivery WHERE owner_handle='operator-session' AND waiting_since IS NOT NULL)`).Scan(&attached)
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}

	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for range 2 {
			if _, err := tx.Append(event.Event{At: time.Now(), Kind: "drain.refusal", Payload: []byte(`{"item_id":"item-1"}`)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	wantDiag := "tillr watch: rule future-rule not evaluated: unregistered event kind \"drain.future-unregistered\"\n"
	select {
	case r := <-done:
		if r.code != 0 {
			t.Fatalf("wait exit=%d out=%q err=%q", r.code, r.out, r.err)
		}
		if r.err != wantDiag {
			t.Fatalf("wait stderr = %q, want %q", r.err, wantDiag)
		}
		if !strings.Contains(r.out, "TILLR_WATCH_NOTICE 1 pending") || !strings.Contains(r.out, "refusals item-1") {
			t.Fatalf("wait stdout missing alert from other rule: %q", r.out)
		}
	case <-time.After(hangGuard):
		cancel()
		t.Fatal("wait did not exit when drain.refusal alert opened")
	}

	// Criterion 6: status repeats the one line naming the rule left out and why.
	var statusOut, statusErr bytes.Buffer
	if code := run(ctx, []string{"status", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &statusOut, &statusErr); code != 0 {
		t.Fatalf("status exit=%d out=%q err=%q", code, statusOut.String(), statusErr.String())
	}
	if statusErr.String() != wantDiag {
		t.Fatalf("status stderr = %q, want %q", statusErr.String(), wantDiag)
	}
	if strings.Contains(statusOut.String(), "rule future-rule ") {
		t.Fatalf("status stdout should exclude unevaluated rule: %q", statusOut.String())
	}

	// Criterion 7: lint still fails on that rule file.
	var lintOut, lintErr bytes.Buffer
	if code := run(ctx, []string{"lint", "--rules", rules, "--no-shipped-rules"}, &lintOut, &lintErr); code != 1 || !strings.Contains(lintOut.String(), `unregistered event kind "drain.future-unregistered"`) {
		t.Fatalf("lint exit=%d out=%q err=%q", code, lintOut.String(), lintErr.String())
	}
}

func TestWaitDerivesRootFromDotTillrStore(t *testing.T) {
	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.email", "watch@example.test"},
		{"config", "user.name", "Watch Test"},
		{"commit", "--allow-empty", "-q", "-m", "init"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	tillrDir := filepath.Join(repo, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(t.Context(), filepath.Join(tillrDir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	rules := filepath.Join(t.TempDir(), "rules")
	if err := os.MkdirAll(rules, 0o755); err != nil {
		t.Fatal(err)
	}
	ruleBody := strings.Replace(testRule, "[rule.when]", "projections=['git_refs:refs/heads/missing']\n[rule.when]", 1)
	if err := os.WriteFile(filepath.Join(rules, "refusals.toml"), []byte("[[rule]]\n"+strings.TrimPrefix(ruleBody, "[[rule]]\n")), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"eval", "--once"}, 0},
		{[]string{"wait", "--timeout", "20ms"}, record.ExitNegative},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			var out, stderr bytes.Buffer
			args := append(tc.args, "--store", s.Path(), "--rules", rules, "--no-shipped-rules")
			code := run(t.Context(), args, &out, &stderr)
			if code != tc.code || strings.Contains(stderr.String(), "requires --root") {
				t.Fatalf("code=%d (want %d), stderr=%q", code, tc.code, stderr.String())
			}
		})
	}
}
