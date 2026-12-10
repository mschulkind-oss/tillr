package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWatchWaitSkipsEvalWhenEventSeqUnchanged(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	s, rules := fixture(t, false)
	startExternalRelay(t, s.Path())
	ctx := t.Context()

	var initOut, initErr bytes.Buffer
	if code := run(ctx, []string{"eval", "--once", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &initOut, &initErr); code != 0 || initErr.Len() != 0 {
		t.Fatalf("init eval: code=%d out=%q err=%q", code, &initOut, &initErr)
	}

	var passCount atomic.Int64
	var evalCount atomic.Int64
	idle := make(chan struct{}, 8)
	waitCtx, cancelWait := context.WithCancel(ctx)
	defer cancelWait()

	hooks := &waitTestHooks{
		onPass: func() {
			passCount.Add(1)
		},
		onEvaluate: func() error {
			evalCount.Add(1)
			return nil
		},
		onIdle: func(bool) {
			select {
			case idle <- struct{}{}:
			default:
			}
		},
	}

	var waitCode int
	var waitOut, waitErr bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		waitCode = runWithWaitHooks(waitCtx, []string{
			"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules",
		}, &waitOut, &waitErr, make(chan time.Time), hooks)
	}()

	select {
	case <-idle:
	case <-done:
		t.Fatalf("wait exited before idle: code=%d out=%q err=%q", waitCode, waitOut.String(), waitErr.String())
	case <-time.After(hangGuard):
		t.Fatal("wait did not reach idle")
	}

	passesBefore := passCount.Load()
	evalsBefore := evalCount.Load()

	// Mutate a non-event table so PRAGMA data_version advances while MAX(seq)
	// in events remains unchanged, then send a wake frame to force a pass.
	for i := 0; i < 3; i++ {
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES ('watch_idle_test', ?)`, fmt.Sprintf("v-%d", i))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := notify.PublishContext(ctx, s.Path(), notify.Frame{Topic: notify.TopicQueueChanged}); err != nil {
			t.Fatal(err)
		}
	}

	eventually(t, func() bool {
		return passCount.Load() > passesBefore
	})
	select {
	case <-idle:
	case <-time.After(hangGuard):
		t.Fatal("wait did not return to idle after non-event wake")
	}

	if got := evalCount.Load() - evalsBefore; got != 0 {
		t.Fatalf("evalCount increased by %d on non-event writes (MAX(seq) unchanged), want 0", got)
	}

	// Now advance MAX(seq) with matching events and verify prompt wakeup.
	wakeStart := time.Now()
	for i := 0; i < 2; i++ {
		fact(t, s, `{"item_id":"item-unchanged-seq"}`)
	}
	if err := notify.PublishContext(ctx, s.Path(), notify.Frame{Topic: notify.TopicQueueChanged}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-done:
	case <-time.After(hangGuard):
		t.Fatal("wait did not wake promptly after new matching events arrived")
	}
	if wakeDur := time.Since(wakeStart); wakeDur > 2*time.Second {
		t.Fatalf("wakeup latency = %v, want <= 2s", wakeDur)
	}
	if waitCode != 0 || waitErr.Len() != 0 || !strings.Contains(waitOut.String(), "item-unchanged-seq has 2 refusals") {
		t.Fatalf("wait output after matching events: code=%d out=%q err=%q", waitCode, waitOut.String(), waitErr.String())
	}
}

func TestWatchWaitSkipsEvalOnUnrelatedEventsAndWakesPromptly(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	if err := event.Register("watch-bench.unrelated-skip", "watch-test"); err != nil && !strings.Contains(err.Error(), "already") {
		t.Fatal(err)
	}
	s, rules := fixture(t, false)
	startExternalRelay(t, s.Path())
	ctx := t.Context()

	var initOut, initErr bytes.Buffer
	if code := run(ctx, []string{"eval", "--once", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &initOut, &initErr); code != 0 || initErr.Len() != 0 {
		t.Fatalf("init eval: code=%d out=%q err=%q", code, &initOut, &initErr)
	}

	var passCount atomic.Int64
	var evalCount atomic.Int64
	idle := make(chan struct{}, 8)
	waitCtx, cancelWait := context.WithCancel(ctx)
	defer cancelWait()

	hooks := &waitTestHooks{
		onPass: func() {
			passCount.Add(1)
		},
		onEvaluate: func() error {
			evalCount.Add(1)
			return nil
		},
		onIdle: func(bool) {
			select {
			case idle <- struct{}{}:
			default:
			}
		},
	}

	var waitCode int
	var waitOut, waitErr bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		waitCode = runWithWaitHooks(waitCtx, []string{
			"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules",
		}, &waitOut, &waitErr, make(chan time.Time), hooks)
	}()

	select {
	case <-idle:
	case <-done:
		t.Fatalf("wait exited before idle: code=%d out=%q err=%q", waitCode, waitOut.String(), waitErr.String())
	case <-time.After(hangGuard):
		t.Fatal("wait did not reach idle")
	}

	passesBefore := passCount.Load()
	evalsBefore := evalCount.Load()

	for i := 0; i < 5; i++ {
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				Kind:       "watch-bench.unrelated-skip",
				ObjectType: "run",
				At:         time.Now().UTC(),
				Payload:    []byte(`{}`),
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := notify.PublishContext(ctx, s.Path(), notify.Frame{Topic: notify.TopicQueueChanged}); err != nil {
			t.Fatal(err)
		}
	}

	eventually(t, func() bool {
		return passCount.Load() > passesBefore
	})
	select {
	case <-idle:
	case <-time.After(hangGuard):
		t.Fatal("wait did not return to idle after unrelated events")
	}

	if got := evalCount.Load() - evalsBefore; got != 0 {
		t.Fatalf("evalCount increased by %d on unrelated events, want 0", got)
	}

	for i := 0; i < 2; i++ {
		fact(t, s, `{"item_id":"item-relevant-wake"}`)
	}
	if err := notify.PublishContext(ctx, s.Path(), notify.Frame{Topic: notify.TopicQueueChanged}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-done:
	case <-time.After(hangGuard):
		t.Fatal("wait did not wake on relevant event")
	}
	if waitCode != 0 || waitErr.Len() != 0 || !strings.Contains(waitOut.String(), "item-relevant-wake has 2 refusals") {
		t.Fatalf("wait output after relevant events: code=%d out=%q err=%q", waitCode, waitOut.String(), waitErr.String())
	}
}

func TestWatchWaitIdleCPUBelowOnePercent(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	f := newTrunkProofFixture(t)
	ctx := t.Context()

	var initOut, initErr bytes.Buffer
	if code := run(ctx, []string{"eval", "--once", "--store", f.s.Path(), "--rules", "rules", "--no-shipped-rules", "--root", f.root}, &initOut, &initErr); code != 0 || initErr.Len() != 0 {
		t.Fatalf("init eval: code=%d out=%q err=%q", code, &initOut, &initErr)
	}

	var seenHead int64
	if err := f.s.ReadTx(ctx, func(rd *store.Reader) error {
		var err error
		seenHead, err = rd.EventHeadSeq()
		return err
	}); err != nil {
		t.Fatal(err)
	}

	storePath := f.s.Path()
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	f.s = reopened
	t.Cleanup(func() { f.s.Close() })
	startExternalRelay(t, f.s.Path())

	child := startCLIChild(t, "wait", "--store", f.s.Path(), "--rules", "rules", "--no-shipped-rules", "--root", f.root, "--owner", "operator-session", "--seen-through", fmt.Sprint(seenHead))
	eventually(t, func() bool {
		var attached bool
		if err := f.s.ReadTx(ctx, func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM foreground_delivery WHERE owner_handle='operator-session' AND waiting_since IS NOT NULL)`).Scan(&attached)
		}); err != nil {
			t.Fatal(err)
		}
		return attached
	})
	time.Sleep(100 * time.Millisecond)

	startTicks := readProcCPUTicks(t, child.cmd.Process.Pid)
	startWall := time.Now()
	const commits = 30
	const window = 3 * time.Second
	for i := 0; i < commits; i++ {
		if err := f.s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES ('heartbeat', ?)`, fmt.Sprintf("%d", i))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		_ = notify.PublishContext(ctx, f.s.Path(), notify.Frame{Topic: notify.TopicQueueChanged})
		if sleep := time.Until(startWall.Add(time.Duration(i+1) * window / commits)); sleep > 0 {
			time.Sleep(sleep)
		}
	}
	wall := time.Since(startWall)
	endTicks := readProcCPUTicks(t, child.cmd.Process.Pid)
	select {
	case err := <-child.done:
		t.Fatalf("idle wait exited early: err=%v out=%q stderr=%q", err, &child.out, &child.stderr)
	default:
	}

	const clkTck = 100.0
	cpuSeconds := float64(endTicks-startTicks) / clkTck
	coreFraction := cpuSeconds / wall.Seconds()
	t.Logf("steady-state idle wait CPU: %.2f%% of one core (%.3fs CPU over %.2fs across %d non-event commits)",
		coreFraction*100, cpuSeconds, wall.Seconds(), commits)
	if coreFraction >= 0.01 {
		t.Fatalf("steady-state idle wait used %.2f%% of one core (%.3fs CPU over %.2fs), want < 1%%",
			coreFraction*100, cpuSeconds, wall.Seconds())
	}

	// Verify it still wakes promptly when a firing event arrives.
	sessAlert := "sess-idle-cpu-alert"
	if err := f.s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind:       "drain.loop-ended",
			ObjectType: "session",
			ObjectID:   &sessAlert,
			At:         time.Now().UTC(),
			Payload:    []byte(`{"session_id":"sess-idle-cpu-alert","stop":"fault","detail":"loop fault","exit_code":1}`),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := child.wait(t); err != nil {
		t.Fatalf("wait did not exit 0 on firing alert: err=%v out=%q stderr=%q", err, &child.out, &child.stderr)
	}
	if !strings.Contains(child.out.String(), "drain-loop-fault") {
		t.Fatalf("wait did not deliver firing alert: out=%q stderr=%q", &child.out, &child.stderr)
	}
}

func TestCompiledRuleCacheSkipsReparseUntilFileChanges(t *testing.T) {
	dir := t.TempDir()
	rulePath := filepath.Join(dir, "sample.toml")
	ruleV1 := `[[rule]]
id = "cache-test-rule"
scope = "core"
severity = "warning"
[rule.reads]
events = ["drain.refusal"]
[rule.when]
group_by = "item_id"
pattern = "count_in_window"
threshold = 2
window = "1h"
[rule.guidance]
summary = "cache v1 {{subject}}"
check = ["read"]
do = ["inspect"]
[rule.delivery]
remediation = "auto-item"
receiver = "foreground"
`
	if err := os.WriteFile(rulePath, []byte(ruleV1), 0600); err != nil {
		t.Fatal(err)
	}

	loadsBefore := ruleLayerCache.loads.Load()
	r1, err := loadRuntimeCLIRules(dir, "", "", true)
	if err != nil {
		t.Fatalf("first loadRuntimeCLIRules: %v", err)
	}
	if got := ruleLayerCache.loads.Load() - loadsBefore; got != 1 {
		t.Fatalf("first load incremented parse count by %d, want 1", got)
	}
	if len(r1) != 1 || r1[0].When.Threshold != 2 {
		t.Fatalf("first load rules = %+v, want 1 rule with threshold 2", r1)
	}

	// Second load with unchanged files must hit the in-memory cache.
	r2, err := loadRuntimeCLIRules(dir, "", "", true)
	if err != nil {
		t.Fatalf("second loadRuntimeCLIRules: %v", err)
	}
	if got := ruleLayerCache.loads.Load() - loadsBefore; got != 1 {
		t.Fatalf("second load incremented parse count to %d, want cache hit (1)", got)
	}
	if len(r2) != 1 || r2[0].When.Threshold != 2 {
		t.Fatalf("second load rules = %+v, want 1 rule with threshold 2", r2)
	}

	// Modify the rule file (different size + mtime) and verify reload.
	ruleV2 := strings.Replace(ruleV1, "threshold = 2", "threshold = 12", 1)
	if err := os.WriteFile(rulePath, []byte(ruleV2), 0600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(rulePath, future, future); err != nil {
		t.Fatal(err)
	}

	r3, err := loadRuntimeCLIRules(dir, "", "", true)
	if err != nil {
		t.Fatalf("third loadRuntimeCLIRules: %v", err)
	}
	if got := ruleLayerCache.loads.Load() - loadsBefore; got != 2 {
		t.Fatalf("modified file load count = %d, want 2", got)
	}
	if len(r3) != 1 || r3[0].When.Threshold != 12 {
		t.Fatalf("third load rules = %+v, want 1 rule with threshold 12", r3)
	}
}

func BenchmarkDetectStoreChangeIdle(b *testing.B) {
	ctx := b.Context()
	path := filepath.Join(b.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true, store.WithPrivateConnections())
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	rules, err := loadRuntimeCLIRules("", "", s.Path(), false)
	if err != nil {
		b.Fatal(err)
	}
	stamp, watchedKinds, _, err := initStoreWatchState(ctx, s, "foreground", rules)
	if err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for b.Loop() {
		next, changed, _, err := detectStoreChange(ctx, s, "foreground", stamp, watchedKinds)
		if err != nil {
			b.Fatal(err)
		}
		if changed {
			b.Fatal("expected unchanged idle store")
		}
		stamp = next
	}
}
