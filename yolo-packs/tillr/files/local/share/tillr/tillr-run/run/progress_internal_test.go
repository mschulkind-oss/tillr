package run

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestProgressPartialResumeAndNestedChildren(t *testing.T) {
	dir, err := os.MkdirTemp(os.Getenv("YOLO_DURABLE_DIR"), "worker-records-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := filepath.Join(dir, "stream.log")
	if err = os.WriteFile(log, nil, 0644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	req := Request{RunID: "parent", ItemID: "item", LaneID: "lane"}
	w, err := newWorkerRecords(ctx, st, req, dir, log)
	if err != nil {
		t.Fatal(err)
	}
	progress := filepath.Join(dir, "progress")
	if err = os.WriteFile(progress, []byte("c1\nc"), 0644); err != nil {
		t.Fatal(err)
	}
	if err = w.observe(ctx, false); err != nil {
		t.Fatal(err)
	}
	if w.line != 1 {
		t.Fatalf("partial claim recorded: %d", w.line)
	}
	w, err = newWorkerRecords(ctx, st, req, dir, log)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(progress, []byte("c1\nc2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err = w.observe(ctx, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "child.jsonl")
	if err = os.WriteFile(path, []byte(`{"type":"session","timestamp":"2026-11-18T00:00:00Z"}`+"\n"+`{"type":"message","timestamp":"2026-11-18T00:00:00.001Z","message":{"role":"assistant","timestamp":1794960000001}}`+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	metadata := map[string]any{"updatedAt": float64(time.Now().UnixMilli()), "children": []any{map[string]any{"agent": "reviewer", "sessionFile": path, "status": "completed"}}}
	if err = w.discover(ctx, metadata); err != nil {
		t.Fatal(err)
	}
	var c childSession
	if err = json.Unmarshal([]byte(w.children[path]), &c); err != nil {
		t.Fatal(err)
	}
	if c.Role != "reviewer" || c.StartedAt == nil || c.EndedAt == nil || c.Turns == nil || *c.Turns != 1 {
		t.Fatalf("missing child facts: %+v", c)
	}
	if err = st.ReadTx(ctx, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='run.progress'`).Scan(&count); err != nil {
			return err
		}
		if count != 2 {
			t.Errorf("resume duplicated claims: %d", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUnreadableProgressStillReleasesRun(t *testing.T) {
	dir, err := os.MkdirTemp(os.Getenv("YOLO_DURABLE_DIR"), "worker-error-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	req := Request{RunID: "broken-progress", Backend: "command", WorkingDir: WorktreeDir, Command: []string{"sh", "-c", `set -eu; mkdir "$TILLR_PROGRESS_FILE"; sleep 0.3; printf finished > "$YOLO_DURABLE_DIR/worker-finished"`}}
	_, err = Exec(context.Background(), st, req, ExecOptions{LaneRoot: filepath.Join(dir, "lanes"), Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "lanes", "lane_broken-progress", "scratch", "broken-progress", "worker-finished")); err != nil {
		t.Fatalf("observation error killed worker: %v", err)
	}
	if err = st.ReadTx(context.Background(), func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT count(*) FROM lanes WHERE state='leased'`).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			t.Errorf("recording failure orphaned lease")
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='run.observation-error'`).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Errorf("observation failure was not recorded once: %d", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// On 2026-11-18 a lane's Pi records named one child transcript twice, with different end
// clocks and turn counts (a status file and a foreground-history entry). Each sample
// compared a record only with the last one written, so the two took turns and every
// sample appended both again: 24,163 of 24,240 events in one stretch, about 36 a second,
// for six sessions. Observations of one transcript now merge into one record that does
// not depend on the order they are read in, so a re-read of the same sources writes
// nothing.
func TestDisagreeingRecordsOfOneChildAreWrittenOnlyWhenTheMergeChanges(t *testing.T) {
	dir, err := os.MkdirTemp(os.Getenv("YOLO_DURABLE_DIR"), "worker-children-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	path := filepath.Join(dir, "child.jsonl")
	if err = os.WriteFile(path, []byte(`{"type":"session","timestamp":"2026-11-18T00:00:00Z"}`+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	status := map[string]any{"agent": "reviewer", "sessionFile": path, "status": "completed", "endedAt": float64(1794979177691), "turnCount": float64(10)}
	history := map[string]any{"agent": "reviewer", "sessionFile": path, "status": "completed", "endedAt": float64(1794979988384), "turnCount": float64(7)}
	count := func() int {
		var n int
		if err := st.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT count(*) FROM events WHERE kind='run.child-session'`).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	w, err := newWorkerRecords(ctx, st, Request{RunID: "forward", ItemID: "item", LaneID: "lane"}, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	for sample := 0; sample < 5; sample++ {
		for _, record := range []map[string]any{status, history} {
			if err = w.discover(ctx, record); err != nil {
				t.Fatal(err)
			}
		}
	}
	if n := count(); n > 2 {
		t.Fatalf("five samples of the same two records appended %d child-session events, not at most 2", n)
	}
	var forward childSession
	if err = json.Unmarshal([]byte(w.children[path]), &forward); err != nil {
		t.Fatal(err)
	}

	backward, err := newWorkerRecords(ctx, st, Request{RunID: "backward", ItemID: "item", LaneID: "lane"}, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range []map[string]any{history, status} {
		if err = backward.discover(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	var reverse childSession
	if err = json.Unmarshal([]byte(backward.children[path]), &reverse); err != nil {
		t.Fatal(err)
	}
	forward.RunID, forward.SessionID, reverse.RunID, reverse.SessionID = "", "", "", ""
	a, _ := json.Marshal(forward)
	b, _ := json.Marshal(reverse)
	if string(a) != string(b) {
		t.Fatalf("the merged record depends on read order:\n  %s\n  %s", a, b)
	}

	// A restarted recorder reloads the merged record and writes nothing for the same sources.
	before := count()
	again, err := newWorkerRecords(ctx, st, Request{RunID: "forward", ItemID: "item", LaneID: "lane"}, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range []map[string]any{history, status} {
		if err = again.discover(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(); n != before {
		t.Fatalf("a restarted recorder appended %d events for sources already merged", n-before)
	}
}

func TestChildSessionWrittenOnlyWhenReaderFieldsChange(t *testing.T) {
	dir, err := os.MkdirTemp(os.Getenv("YOLO_DURABLE_DIR"), "worker-child-lifecycle-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	logPath := filepath.Join(dir, "stream.log")
	if err = os.WriteFile(logPath, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "child-sessions-recorded"), []byte("pi-subagents-v1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	statusDir := filepath.Join(dir, "pi-subagents", "async-subagent-runs", "r1")
	fgDir := filepath.Join(dir, "pi-subagents", "async-subagent-results", "foreground-history")
	if err = os.MkdirAll(statusDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(fgDir, 0755); err != nil {
		t.Fatal(err)
	}
	statusPath := filepath.Join(statusDir, "status.json")
	fgPath := filepath.Join(fgDir, "r1.json")
	childPath := filepath.Join(dir, "child.jsonl")

	writeJSON := func(path string, v any) {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0644); err != nil {
			t.Fatal(err)
		}
	}
	appendFile := func(path, line string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
		if err != nil {
			t.Fatal(err)
		}
		_, werr := f.WriteString(line)
		cerr := f.Close()
		if werr != nil {
			t.Fatal(werr)
		}
		if cerr != nil {
			t.Fatal(cerr)
		}
	}
	events := func() []childSession {
		t.Helper()
		var out []childSession
		if err := st.ReadTx(ctx, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT payload FROM events WHERE kind='run.child-session' ORDER BY seq`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var raw string
				if err := rows.Scan(&raw); err != nil {
					return err
				}
				var c childSession
				if err := json.Unmarshal([]byte(raw), &c); err != nil {
					return err
				}
				out = append(out, c)
			}
			return rows.Err()
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}

	req := Request{RunID: "parent-lifecycle", ItemID: "item", LaneID: "lane"}
	w, err := newWorkerRecords(ctx, st, req, dir, logPath)
	if err != nil {
		t.Fatal(err)
	}

	// Unstarted pending steps with no transcript on disk write no child-session event.
	writeJSON(statusPath, map[string]any{
		"status": "pending",
		"steps":  []any{map[string]any{"agent": "scout", "status": "pending", "sessionFile": childPath}},
	})
	if err = w.observe(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := events(); len(got) != 0 {
		t.Fatalf("pending unstarted step wrote %d child-session events: %+v", len(got), got)
	}

	// Launching the child writes exactly one start record.
	appendFile(childPath, `{"type":"session","timestamp":"2026-11-18T00:00:01Z"}`+"\n")
	writeJSON(statusPath, map[string]any{
		"status":    "running",
		"updatedAt": float64(1794960001050),
		"steps":     []any{map[string]any{"agent": "scout", "status": "running", "startedAt": float64(1794960001000), "sessionFile": childPath}},
	})
	if err = w.observe(ctx, false); err != nil {
		t.Fatal(err)
	}
	got := events()
	if len(got) != 1 || got[0].Role != "scout" || got[0].StartedAt == nil || *got[0].StartedAt != 1794960001000 || got[0].EndedAt != nil || got[0].Turns != nil {
		t.Fatalf("start event = %+v, want 1 open child event without live turn_count", got)
	}

	// Live assistant turns, status heartbeats, and stream updates while running write nothing.
	for turn := 1; turn <= 4; turn++ {
		appendFile(childPath, fmt.Sprintf(`{"type":"message","timestamp":"2026-11-18T00:00:0%dZ","message":{"role":"assistant","timestamp":%d}}`+"\n", turn+1, 1794960001000+int64(turn)*1000))
		writeJSON(statusPath, map[string]any{
			"status":    "running",
			"updatedAt": float64(1794960001000 + turn*1000),
			"usage":     map[string]any{"turns": float64(turn), "input": float64(turn * 100)},
			"steps":     []any{map[string]any{"agent": "scout", "status": "running", "startedAt": float64(1794960001000), "updatedAt": float64(1794960001000 + turn*1000), "sessionFile": childPath, "turnCount": float64(turn)}},
		})
		appendFile(logPath, fmt.Sprintf(`{"type":"tool_execution_update","partialResult":{"details":{"results":[{"agent":"scout","status":"running","sessionFile":%q,"turnCount":%d}]}}}`+"\n", childPath, turn))
		if err = w.observe(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	if got = events(); len(got) != 1 {
		t.Fatalf("running child churn appended %d events, want still 1: %+v", len(got), got)
	}

	// Completion across status, foreground-history, and stream.log in one sample writes once
	// and preserves the child's closeObservedAt over later wrapper endedAt timestamps.
	writeJSON(statusPath, map[string]any{
		"status": "completed",
		"steps": []any{map[string]any{
			"agent":       "scout",
			"status":      "completed",
			"startedAt":   float64(1794960001000),
			"endedAt":     float64(1794960005080),
			"sessionFile": childPath,
			"processTerminal": map[string]any{
				"instances": []any{map[string]any{"kind": "pi-writer", "closeObservedAt": float64(1794960005030)}},
			},
		}},
	})
	writeJSON(fgPath, map[string]any{
		"agent":       "scout",
		"status":      "completed",
		"sessionFile": childPath,
		"endedAt":     float64(1794960005095),
		"turnCount":   float64(2),
	})
	appendFile(logPath, fmt.Sprintf(`{"type":"tool_execution_end","result":{"details":{"results":[{"agent":"scout","status":"completed","sessionFile":%q,"endedAt":1794960005110}]}}}`+"\n", childPath))
	if err = w.observe(ctx, false); err != nil {
		t.Fatal(err)
	}
	got = events()
	if len(got) != 2 {
		t.Fatalf("completion wrote %d total events, want 2: %+v", len(got), got)
	}
	if got[1].EndedAt == nil || *got[1].EndedAt != 1794960005030 || got[1].EndClock != "observed" || got[1].Turns == nil || *got[1].Turns != 4 {
		t.Fatalf("terminal event = %+v, want closeObservedAt 1794960005030 and 4 turns", got[1])
	}

	// Further samples, a restarted recorder (even if only foreground-history's later wrapper
	// endedAt remains on disk), and final flush write no duplicate events.
	for i := 0; i < 3; i++ {
		if err = w.observe(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.Remove(statusPath); err != nil {
		t.Fatal(err)
	}
	again, err := newWorkerRecords(ctx, st, req, dir, logPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = again.observe(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err = again.observe(ctx, true); err != nil {
		t.Fatal(err)
	}
	if got = events(); len(got) != 2 {
		t.Fatalf("post-completion or restarted samples wrote extra events (%d != 2): %+v", len(got), got)
	}

	// A child already completed when first observed across disagreeing files writes once.
	fastPath := filepath.Join(dir, "fast-child.jsonl")
	appendFile(fastPath, `{"type":"session","timestamp":"2026-11-18T00:00:10Z"}`+"\n"+`{"type":"message","timestamp":"2026-11-18T00:00:11Z","message":{"role":"assistant","timestamp":1794960011000}}`+"\n")
	r2Dir := filepath.Join(dir, "pi-subagents", "async-subagent-runs", "r2")
	if err = os.MkdirAll(r2Dir, 0755); err != nil {
		t.Fatal(err)
	}
	writeJSON(filepath.Join(r2Dir, "status.json"), map[string]any{"agent": "reviewer", "status": "completed", "sessionFile": fastPath, "endedAt": float64(1794960011500), "turnCount": float64(1)})
	writeJSON(filepath.Join(fgDir, "r2.json"), map[string]any{"agent": "reviewer", "status": "completed", "sessionFile": fastPath, "endedAt": float64(1794960011600), "turnCount": float64(0)})
	if err = again.observe(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got = events(); len(got) != 3 {
		t.Fatalf("already-completed child wrote %d events, want 1 (total 3): %+v", len(got)-2, got)
	}
}

func childTelemetry(t *testing.T, transcript string, metadata map[string]any) (childSession, *workerRecords, context.Context, string) {
	t.Helper()
	dir, err := os.MkdirTemp(os.Getenv("YOLO_DURABLE_DIR"), "worker-telemetry-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	path := filepath.Join(dir, "child.jsonl")
	if err = os.WriteFile(path, []byte(transcript), 0644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	w, err := newWorkerRecords(ctx, st, Request{RunID: "parent", ItemID: "item", LaneID: "lane"}, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	child := map[string]any{"agent": "worker", "sessionFile": path, "status": "completed"}
	for k, v := range metadata {
		child[k] = v
	}
	if err = w.discover(ctx, map[string]any{"children": []any{child}}); err != nil {
		t.Fatal(err)
	}
	var c childSession
	if err = json.Unmarshal([]byte(w.children[path]), &c); err != nil {
		t.Fatal(err)
	}
	return c, w, ctx, path
}

const telemetrySession = `{"type":"session","timestamp":"2026-11-18T00:00:00Z"}` + "\n"

func assistantLine(provider, model string, cost string) string {
	usage := ""
	if cost != "" {
		usage = `,"usage":{"cost":{"total":` + cost + `}}`
	}
	return `{"type":"message","timestamp":"2026-11-18T00:00:01Z","message":{"role":"assistant","timestamp":1794960001000,"provider":"` + provider + `","model":"` + model + `"` + usage + `}}` + "\n"
}

func TestChildTelemetrySingleModelAndCost(t *testing.T) {
	c, _, _, _ := childTelemetry(t, telemetrySession+assistantLine("anthropic", "mini", "0.25")+assistantLine("anthropic", "mini", "0.5"), nil)
	if c.Model != "anthropic/mini" || len(c.Models) != 0 || c.CostUSD == nil || *c.CostUSD != 0.75 {
		t.Fatalf("telemetry: %+v", c)
	}
}

func TestChildTelemetryBareModelAndEscalation(t *testing.T) {
	c, _, _, _ := childTelemetry(t, telemetrySession+assistantLine("", "mini", "0.25")+assistantLine("", "parent", "1"), nil)
	if c.Model != "parent" || len(c.Models) != 2 || c.Models[0] != "mini" || c.Models[1] != "parent" {
		t.Fatalf("escalation: %+v", c)
	}
}

func TestChildTelemetryMissingCostIsOmitted(t *testing.T) {
	c, _, _, _ := childTelemetry(t, telemetrySession+assistantLine("p", "m", ""), nil)
	body, _ := json.Marshal(c)
	if c.CostUSD != nil || strings.Contains(string(body), "cost_usd") {
		t.Fatalf("fabricated cost: %s", body)
	}
}

func TestChildTelemetryFallsBackToToolResultModel(t *testing.T) {
	c, _, _, _ := childTelemetry(t, telemetrySession, map[string]any{"model": "meta/model"})
	if c.Model != "meta/model" {
		t.Fatalf("fallback: %+v", c)
	}
}

func TestChildTelemetryNotRecordedWhileActive(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "c.jsonl")
	if err := os.WriteFile(path, []byte(telemetrySession+assistantLine("p", "m", "1")), 0644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	w, err := newWorkerRecords(context.Background(), st, Request{RunID: "parent"}, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = w.discover(context.Background(), map[string]any{"children": []any{map[string]any{"agent": "worker", "sessionFile": path, "status": "running", "startedAt": float64(1)}}}); err != nil {
		t.Fatal(err)
	}
	if body := w.children[path]; strings.Contains(body, "model") || strings.Contains(body, "cost_usd") {
		t.Fatalf("active child carried telemetry: %s", body)
	}
}

func TestChildTelemetryMalformedTranscriptIsIsolated(t *testing.T) {
	_, w, ctx, path := childTelemetry(t, telemetrySession, nil)
	if err := os.WriteFile(path, []byte("not json\n"), 0644); err != nil {
		t.Fatal(err)
	}
	w.sessions = map[string]*sessionObservation{}
	w.merged = map[string]childSession{}
	if err := w.discover(ctx, map[string]any{"children": []any{map[string]any{"agent": "worker", "sessionFile": path, "status": "completed"}}}); err == nil {
		t.Fatal("malformed transcript read without error")
	}
	if err := w.sample(ctx, false); err != nil {
		t.Fatalf("sample must absorb observation errors: %v", err)
	}
}

func usageLine(role, id, model string, usage string, content string) string {
	if role == "assistant-claude" {
		return `{"type":"assistant","timestamp":"2026-11-18T00:00:02Z","message":{"id":"` + id + `","role":"assistant","model":"` + model + `","usage":` + usage + `,"content":` + content + `}}` + "\n"
	}
	return `{"type":"message","timestamp":"2026-11-18T00:00:01Z","message":{"role":"assistant","timestamp":1794960001000,"provider":"p","model":"` + model + `","usage":` + usage + `,"content":` + content + `}}` + "\n"
}

func TestChildTelemetryPiTokensToolCallsAndCost(t *testing.T) {
	transcript := telemetrySession +
		usageLine("pi", "", "m", `{"input":10,"output":5,"cacheRead":100,"cacheWrite":2,"totalTokens":117,"cost":{"total":0.25}}`, `[{"type":"toolCall","id":"a","name":"read"},{"type":"text"}]`) +
		usageLine("pi", "", "m", `{"input":1,"output":2,"cacheRead":0,"cacheWrite":0,"totalTokens":3,"cost":{"total":0.5}}`, `[{"type":"toolCall","id":"b","name":"bash"},{"type":"toolCall","id":"a","name":"read"}]`)
	c, _, _, _ := childTelemetry(t, transcript, nil)
	if c.Input == nil || *c.Input != 11 || *c.Output != 7 || *c.CacheRead != 100 || *c.CacheWrite != 2 || *c.Tokens != 120 {
		t.Fatalf("tokens: %+v", c)
	}
	if c.ToolCalls == nil || *c.ToolCalls != 2 || c.CostUSD == nil || *c.CostUSD != 0.75 {
		t.Fatalf("tool calls or cost: %+v", c)
	}
}

func TestChildTelemetryClaudeRepeatedMessageIDReplacesUsage(t *testing.T) {
	transcript := usageLine("assistant-claude", "msg_1", "haiku", `{"input_tokens":4,"output_tokens":1,"cache_read_input_tokens":10,"cache_creation_input_tokens":0}`, `[{"type":"text"}]`) +
		usageLine("assistant-claude", "msg_1", "haiku", `{"input_tokens":4,"output_tokens":9,"cache_read_input_tokens":10,"cache_creation_input_tokens":0}`, `[{"type":"tool_use","id":"t1","name":"Read"}]`)
	c, _, _, _ := childTelemetry(t, transcript, nil)
	if c.Tokens == nil || *c.Tokens != 23 || *c.Output != 9 || c.ToolCalls == nil || *c.ToolCalls != 1 || c.Turns == nil || *c.Turns != 1 {
		t.Fatalf("claude child: %+v", c)
	}
	if c.CostUSD != nil {
		t.Fatalf("an unpriced model must leave cost null: %+v", c)
	}
}

func TestChildTelemetryEstimatesCostFromHook(t *testing.T) {
	old := ChildCostEstimator
	t.Cleanup(func() { ChildCostEstimator = old })
	ChildCostEstimator = func(model string, u ModelUsage) (float64, bool) { return 1.5, model == "priced" }
	c, _, _, _ := childTelemetry(t, usageLine("assistant-claude", "m1", "priced", `{"input_tokens":1}`, `[]`), nil)
	if c.CostUSD == nil || *c.CostUSD != 1.5 {
		t.Fatalf("estimate: %+v", c)
	}
	c, _, _, _ = childTelemetry(t, usageLine("assistant-claude", "m1", "priced", `{"input_tokens":1}`, `[]`)+usageLine("assistant-claude", "m2", "other", `{"input_tokens":1}`, `[]`), nil)
	if c.CostUSD != nil {
		t.Fatalf("one unpriced message must null the child's cost: %+v", c)
	}
}

func TestMergeChildKeepsLargerUsageIdempotently(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	small := childSession{Tokens: n(5), Input: n(5)}
	big := childSession{Tokens: n(9), Input: n(9), CostUSD: func() *float64 { v := 1.0; return &v }()}
	a, b := mergeChild(small, big), mergeChild(big, small)
	if *a.Tokens != 9 || *b.Tokens != 9 || a.CostUSD == nil || b.CostUSD == nil {
		t.Fatalf("merge not commutative: %+v %+v", a, b)
	}
	if again := mergeChild(a, a); *again.Tokens != 9 {
		t.Fatalf("merge not idempotent: %+v", again)
	}
}

func TestRollChildrenKeepsParentAndChildApart(t *testing.T) {
	tokens, cost := int64(100), 1.0
	childTokens, childCost := int64(40), 0.25
	got := RollChildren(&Usage{Tokens: &tokens, CostUSD: &cost}, ChildRollup{Runs: 2, Tokens: &childTokens, Cost: &childCost}, true)
	if *got.Tokens != 140 || *got.CostUSD != 1.25 || *got.ParentTokens != 100 || *got.ParentCostUSD != 1.0 || *got.ChildRuns != 2 || *got.ChildTokens != 40 || *got.ChildCostUSD != 0.25 {
		t.Fatalf("rollup: %+v", got)
	}
	// An unreported parent total stays nil; a child's figure is never the whole run's.
	got = RollChildren(&Usage{}, ChildRollup{Runs: 1, Tokens: &childTokens}, true)
	if got.Tokens != nil || got.CostUSD != nil || *got.ChildTokens != 40 {
		t.Fatalf("unreported parent: %+v", got)
	}
	// No children and no marker leaves the usage alone; a marker with none is a measured zero.
	if RollChildren(nil, ChildRollup{}, false) != nil {
		t.Fatal("rolled nothing into nil usage")
	}
	if zero := RollChildren(nil, ChildRollup{}, true); zero == nil || *zero.ChildRuns != 0 || zero.ChildTokens != nil {
		t.Fatalf("recorded zero children: %+v", zero)
	}
}

func TestObserveClaudeSubagentTranscripts(t *testing.T) {
	dir := t.TempDir()
	projects := filepath.Join(dir, "claude", "projects")
	session := "sess-1"
	subdir := filepath.Join(projects, "-proj", session, "subagents")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	good := usageLine("assistant-claude", "m1", "haiku", `{"input_tokens":3,"output_tokens":4}`, `[{"type":"tool_use","id":"t","name":"Grep"}]`)
	if err := os.WriteFile(filepath.Join(subdir, "agent-a1.jsonl"), []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subdir, "agent-a1.meta.json"), []byte(`{"agentType":"scout"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, childRootName), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, childRootName, ClaudeSessionFile), []byte(projects+"\n"+session+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "child-sessions-recorded"), []byte(ClaudeChildDiscovery+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	w, err := newWorkerRecords(ctx, st, Request{RunID: "parent", ItemID: "item", LaneID: "lane"}, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = w.sample(ctx, true); err != nil {
		t.Fatal(err)
	}
	roll := w.childRollup()
	if roll.Runs != 1 || roll.Tokens == nil || *roll.Tokens != 7 || !w.recorded {
		t.Fatalf("rollup: %+v recorded=%v", roll, w.recorded)
	}
	var c childSession
	for _, body := range w.children {
		if err = json.Unmarshal([]byte(body), &c); err != nil {
			t.Fatal(err)
		}
	}
	if c.Role != "scout" || c.Model != "haiku" || c.ToolCalls == nil || *c.ToolCalls != 1 {
		t.Fatalf("child: %+v", c)
	}
	// Sampling again is idempotent: no second event for an unchanged child.
	before := len(w.children)
	if err = w.sample(ctx, true); err != nil || len(w.children) != before {
		t.Fatalf("resample: %v %d", err, len(w.children))
	}
}
