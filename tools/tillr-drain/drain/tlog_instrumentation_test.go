package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr/tlog"
)

func TestTLogStructuredDrainSpans(t *testing.T) {
	var records []map[string]any
	flush, err := tlog.Init(tlog.Config{Levels: "drain=debug", Root: t.TempDir(), Binary: "tillr-drain", Sink: func(b []byte) error {
		var record map[string]any
		if err := json.Unmarshal(b, &record); err != nil {
			return err
		}
		records = append(records, record)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, module := range []tlog.Module{tlog.DrainPass, tlog.DrainWake, tlog.DrainPlan} {
		next, span := tlog.Start(ctx, module, tlog.Debug, "test_boundary")
		ctx = next
		span.End("ok", tlog.Str("wake_reason", "notification"))
	}
	flush()
	if len(records) != 6 {
		t.Fatalf("got %d structured records, want start/end for pass, wake, plan", len(records))
	}
	ends := 0
	for _, record := range records {
		if record["msg"] != "span.end" {
			continue
		}
		ends++
		if _, ok := record["dur_ms"]; !ok {
			t.Fatalf("span end lacks dur_ms: %#v", record)
		}
		if _, ok := record["module"]; !ok {
			t.Fatalf("span end lacks module: %#v", record)
		}
	}
	if ends != 3 {
		t.Fatalf("got %d span ends, want 3", ends)
	}
}

func TestTLogDisabledHasNoOutputOrFilesystemEffects(t *testing.T) {
	root := t.TempDir()
	flush, err := tlog.Init(tlog.Config{Levels: "all=off", Root: root, Binary: "tillr-drain"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, span := tlog.Start(context.Background(), tlog.DrainPass, tlog.Debug, "disabled")
	span.End("ok")
	tlog.Event(ctx, tlog.DrainWake, tlog.Info, "disabled")
	flush()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("disabled logging created filesystem entries: %v", entries)
	}
	if strings.Contains(strings.Join(entriesNames(entries), " "), "tillr-drain") {
		t.Fatal("disabled logging created a log file")
	}
}

func entriesNames(entries []os.DirEntry) []string {
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = filepath.Base(entry.Name())
	}
	return names
}

func TestTLogEnvForChildCarriesLogConfigAndSpanIDs(t *testing.T) {
	for _, key := range []string{"TILLR_LOG", "TILLR_LOG_ROOT", "TILLR_TRACE_ID", "TILLR_PARENT_SPAN_ID"} {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
	root := t.TempDir()
	var records []map[string]any
	flush, err := tlog.Init(tlog.Config{Levels: "drain=debug", Root: root, Binary: "tillr-drain", Sink: func(b []byte) error {
		var record map[string]any
		if err := json.Unmarshal(b, &record); err != nil {
			return err
		}
		records = append(records, record)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, span := tlog.Start(context.Background(), tlog.DrainPass, tlog.Debug, "env_for_child")
	env := tlog.EnvForChild(ctx)
	span.End("ok")
	flush()
	start := spanRecord(t, records, "span.start", "env_for_child")
	want := map[string]string{
		"TILLR_LOG":            "drain=debug",
		"TILLR_LOG_ROOT":       root,
		"TILLR_TRACE_ID":       start["trace_id"].(string),
		"TILLR_PARENT_SPAN_ID": start["span_id"].(string),
	}
	for key, value := range want {
		if got := envValue(env, key); got != value {
			t.Fatalf("EnvForChild %s = %q, want %q (env %v)", key, got, value, env)
		}
	}
}

func TestTLogStandardLoopChildInheritsSpanEnv(t *testing.T) {
	for _, key := range []string{"TILLR_LOG", "TILLR_LOG_ROOT", "TILLR_TRACE_ID", "TILLR_PARENT_SPAN_ID"} {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
	var records []map[string]any
	flush, err := tlog.Init(tlog.Config{Levels: "drain=debug", Root: t.TempDir(), Binary: "tillr-drain", Sink: func(b []byte) error {
		var record map[string]any
		if err := json.Unmarshal(b, &record); err != nil {
			return err
		}
		records = append(records, record)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, span := tlog.Start(context.Background(), tlog.DrainPass, tlog.Debug, "loop_child")
	cmd := (&ProcessSteps{}).stepCommand(ctx, []string{loopAdapterProgram}, nil)
	span.End("ok")
	flush()
	start := spanRecord(t, records, "span.start", "loop_child")
	if got := envValue(cmd.Env, "TILLR_PARENT_SPAN_ID"); got != start["span_id"].(string) {
		t.Fatalf("tillr-loop child TILLR_PARENT_SPAN_ID = %q, want %q", got, start["span_id"])
	}
	if got := envValue(cmd.Env, "TILLR_TRACE_ID"); got != start["trace_id"].(string) {
		t.Fatalf("tillr-loop child TILLR_TRACE_ID = %q, want %q", got, start["trace_id"])
	}
	if got := envValue(cmd.Env, "TILLR_LOG"); got != "drain=debug" {
		t.Fatalf("tillr-loop child TILLR_LOG = %q, want drain=debug", got)
	}
}

func TestTLogDrainSeamsEmitModuleSpans(t *testing.T) {
	var records []map[string]any
	flush, err := tlog.Init(tlog.Config{Levels: "drain=debug", Root: t.TempDir(), Binary: "tillr-drain", Sink: func(b []byte) error {
		var record map[string]any
		if err := json.Unmarshal(b, &record); err != nil {
			return err
		}
		records = append(records, record)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	loop := &Loop{}
	_ = loop.resolveProvedFixers(ctx)
	_ = loop.cancelStaleQueuedFixers(ctx)
	_ = loop.cancelStaleQueuedHeavyRepairs(ctx)
	_ = loop.reconcileRedSelectors(ctx, "tip", "tree", []string{"selector"})
	_ = loop.settleDetachedHeavyProof(ctx, t.TempDir(), heavyrun.HeavyProofDone{Interrupted: true})
	flush()
	for _, want := range []struct{ module, op string }{
		{"drain.fixer", "resolve_proved_fixers"},
		{"drain.fixer", "cancel_stale_queued_fixers"},
		{"drain.fixer", "cancel_stale_queued_heavy_repairs"},
		{"drain.heavy", "reconcile_red_selectors"},
		{"drain.heavy", "settle_detached_proof"},
	} {
		spanRecord(t, records, "span.end", want.op)
		if got := moduleOf(t, records, "span.end", want.op); got != want.module {
			t.Fatalf("span %s module = %q, want %q", want.op, got, want.module)
		}
	}
}

func spanRecord(t *testing.T, records []map[string]any, msg, op string) map[string]any {
	t.Helper()
	for _, record := range records {
		if record["msg"] == msg && record["op"] == op {
			return record
		}
	}
	t.Fatalf("no %s record for op %q in %v", msg, op, records)
	return nil
}

func moduleOf(t *testing.T, records []map[string]any, msg, op string) string {
	t.Helper()
	return spanRecord(t, records, msg, op)["module"].(string)
}

func envValue(env []string, key string) string {
	value := ""
	for _, pair := range env {
		if v, ok := strings.CutPrefix(pair, key+"="); ok {
			value = v
		}
	}
	return value
}
