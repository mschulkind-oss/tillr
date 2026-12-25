package main

import (
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTraceRateCalculator(t *testing.T) {
	t.Run("strips provider prefix", func(t *testing.T) {
		if got := normalizeModelID("github-copilot/gemini-4-neon"); got != "gemini-4-neon" {
			t.Fatalf("normalizeModelID = %q, want gemini-4-neon", got)
		}
		if got := normalizeModelID("  Anthropic/Claude-Haiku-5.5 "); got != "claude-haiku-5.5" {
			t.Fatalf("normalizeModelID = %q, want claude-haiku-5.5", got)
		}
	})

	t.Run("exact rates and expensive classification", func(t *testing.T) {
		cases := []struct {
			model     string
			in, out   int64
			cr, cw    int64
			wantUSD   float64
			expensive bool
		}{
			{"github-copilot/gemini-4-neon", 1_000_000, 100_000, 1_000_000, 0, 3.0 + 1.5 + 0.15, true},
			{"gemini-4-hydrogen", 1_000_000, 1_000_000, 1_000_000, 0, 1.5 + 7.5 + 0.075, true},
			{"gemini-4-carbon", 1_000_000, 1_000_000, 1_000_000, 0, 4.0 + 20.0 + 0.20, true},
			{"claude-haiku-5.5", 50_000, 10_000, 40_000, 10_000, 0.005 + 0.005 + 0.0004 + 0.00125, false},
			{"claude-haiku-5.5", 60_000, 10_000, 60_000, 10_000, 0.03 + 0.025 + 0.003 + 0.00625, false}, // >100k input+cacheRead -> high tier
			{"claude-sonnet-5.5", 1_000_000, 100_000, 1_000_000, 100_000, 2.0 + 1.0 + 0.10 + 0.25, true},
			{"claude-opus-5.5", 1_000_000, 100_000, 1_000_000, 100_000, 4.0 + 2.0 + 0.20 + 0.50, true},
			{"mai-code-2", 1_000_000, 1_000_000, 1_000_000, 0, 0.50 + 2.50 + 0.025, false},
			{"mai-code-2-flash", 1_000_000, 1_000_000, 1_000_000, 0, 0.05 + 0.25 + 0.005, false},
			{"gpt-6-luna", 100_000, 10_000, 100_000, 10_000, 0.01 + 0.005 + 0.001 + 0.00125, false},
			{"gpt-6-luna", 150_000, 10_000, 150_000, 10_000, 0.03 + 0.0075 + 0.003 + 0.0025, false}, // >272k -> high tier
			{"gemini-3.8-flash", 1_000_000, 1_000_000, 1_000_000, 0, 0.75 + 3.75 + 0.075, false},
		}
		for _, tc := range cases {
			got, ok := estimateModelCostUSD(tc.model, tc.in, tc.out, tc.cr, tc.cw)
			if !ok {
				t.Fatalf("estimateModelCostUSD(%q) returned ok=false", tc.model)
			}
			if math.Abs(got-tc.wantUSD) > 1e-9 {
				t.Errorf("estimateModelCostUSD(%q) = %.9f, want %.9f", tc.model, got, tc.wantUSD)
			}
			if exp := isExpensiveModel(tc.model); exp != tc.expensive {
				t.Errorf("isExpensiveModel(%q) = %v, want %v", tc.model, exp, tc.expensive)
			}
		}
		if _, ok := estimateModelCostUSD("unknown-model-x", 100, 100, 0, 0); ok {
			t.Fatal("expected unknown model to return ok=false")
		}
	})
}

func TestTraceRunLogParser(t *testing.T) {
	tmp := t.TempDir()
	// Create a real file on disk to test % of current file size calculation.
	samplePath := filepath.Join(tmp, "src", "app.go")
	if err := os.MkdirAll(filepath.Dir(samplePath), 0o755); err != nil {
		t.Fatal(err)
	}
	sampleContent := strings.Repeat("package main\n", 40) // 520 bytes
	if err := os.WriteFile(samplePath, []byte(sampleContent), 0o644); err != nil {
		t.Fatal(err)
	}

	logPath := filepath.Join(tmp, "run-1.log")
	readOut := strings.Repeat("package main\n", 20) // 260 bytes = 50% of file
	lines := []string{
		`{"type":"session","cwd":` + traceJSONString(tmp) + `}`,
		`{"type":"turn_end","message":{"role":"assistant","model":"github-copilot/gemini-4-neon","timestamp":10000,"requestStartedAt":7000,"durationMs":3000,"usage":{"input":10000,"output":2000,"cacheRead":50000,"cacheWrite":0,"totalTokens":62000},"content":[{"type":"thinking","thinking":"inspecting app.go"},{"type":"text","text":"Reading app.go"},{"type":"toolCall","id":"tc-1","name":"read","arguments":{"path":"src/app.go","limit":20}}]},"toolResults":[{"role":"toolResult","toolCallId":"tc-1","toolName":"read","timestamp":11500,"durationMs":1500,"content":[{"type":"text","text":` + traceJSONString(readOut) + `}]}]}`,
		`{"type":"turn_end","message":{"role":"assistant","model":"github-copilot/gemini-4-neon","timestamp":14000,"requestStartedAt":12000,"durationMs":2000,"usage":{"input":5000,"output":1000,"cacheRead":60000,"cacheWrite":0,"totalTokens":66000},"content":[{"type":"toolCall","id":"tc-2","name":"read","arguments":{"path":"src/app.go"}},{"type":"toolCall","id":"tc-3","name":"bash","arguments":{"command":"cat src/app.go | head -n 5"}}]},"toolResults":[{"role":"toolResult","toolCallId":"tc-2","toolName":"read","timestamp":14500,"durationMs":500,"content":[{"type":"text","text":` + traceJSONString(readOut) + `}]},{"role":"toolResult","toolCallId":"tc-3","toolName":"bash","timestamp":15000,"durationMs":1000,"content":[{"type":"text","text":"package main\n"}]}]}`,
	}
	if err := os.WriteFile(logPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	run := storeRun{
		RunID:        "run-1",
		ItemID:       "item-1",
		LaneID:       "lane-1",
		Backend:      "pi",
		Seat:         "build",
		Node:         "work",
		State:        "exited",
		StartedAtMS:  6000,
		FinishedAtMS: 16000,
	}
	resp := parseTraceRunLog(run, runUsage{}, logPath, tmp, 16000)

	if resp.LogStatus != statePresent {
		t.Fatalf("LogStatus = %q, want %q", resp.LogStatus, statePresent)
	}
	if resp.TimeBreakdown.TotalWallMS != 10000 {
		t.Fatalf("TotalWallMS = %d, want 10000", resp.TimeBreakdown.TotalWallMS)
	}
	if resp.TimeBreakdown.ModelThinkMS != 5000 {
		t.Fatalf("ModelThinkMS = %d, want 5000", resp.TimeBreakdown.ModelThinkMS)
	}
	if resp.TimeBreakdown.ToolWaitMS != 2500 {
		t.Fatalf("ToolWaitMS = %d, want 2500 (1500 + union(500,1000))", resp.TimeBreakdown.ToolWaitMS)
	}
	if len(resp.Turns) != 2 {
		t.Fatalf("len(Turns) = %d, want 2", len(resp.Turns))
	}
	if len(resp.Series) != 2 {
		t.Fatalf("len(Series) = %d, want 2", len(resp.Series))
	}
	if resp.Series[1].CumulativeCostUSD <= resp.Series[0].CumulativeCostUSD {
		t.Fatalf("cumulative cost did not grow: %+v", resp.Series)
	}
	if len(resp.Spans) != 5 { // 2 llm_turn + 3 tool_call
		t.Fatalf("len(Spans) = %d, want 5", len(resp.Spans))
	}
	if len(resp.ContextReads) != 1 {
		t.Fatalf("len(ContextReads) = %d, want 1 (%+v)", len(resp.ContextReads), resp.ContextReads)
	}
	cr := resp.ContextReads[0]
	if cr.Path != "src/app.go" || cr.ReadCount != 3 || !cr.FileExists || cr.FileSizeBytes == nil || *cr.FileSizeBytes != 520 {
		t.Fatalf("unexpected context read: %+v", cr)
	}
	if cr.PctOfFile == nil || *cr.PctOfFile < 100.0 {
		t.Fatalf("expected PctOfFile >= 100%% for repeat reads, got %+v", cr.PctOfFile)
	}

	// Missing log should degrade gracefully with fallback series and honest status.
	inTok := int64(1000)
	outTok := int64(500)
	mName := "gemini-4-neon"
	missing := parseTraceRunLog(run, runUsage{
		Turns: []turnUsage{{ID: "t1", modelUsage: modelUsage{Model: &mName, Input: &inTok, Output: &outTok}}},
	}, filepath.Join(tmp, "does-not-exist.log"), tmp, 16000)
	if missing.LogStatus != stateAbsent || missing.LogNote == "" {
		t.Fatalf("expected absent log status with note, got %+v", missing)
	}
	if len(missing.Series) != 1 {
		t.Fatalf("expected 1 fallback series point, got %d", len(missing.Series))
	}
}

func TestTraceModelThinkFromPreviousEvent(t *testing.T) {
	// Pi stamps each assistant message once, at its end, with no request start or duration.
	// Each LLM turn therefore runs from the previous event's end: the user message, then the
	// tool result that handed control back to the model.
	tmp := t.TempDir()
	logPath := filepath.Join(tmp, "run-untimed.log")
	lines := []string{
		`{"type":"session","cwd":` + traceJSONString(tmp) + `}`,
		`{"type":"message","message":{"role":"user","timestamp":2000,"content":[{"type":"text","text":"fix it"}]}}`,
		`{"type":"turn_end","message":{"role":"assistant","model":"claude-haiku-5.5","timestamp":9000,"usage":{"input":1000,"output":100,"cacheRead":0,"cacheWrite":0,"totalTokens":1100},"content":[{"type":"toolCall","id":"tc-1","name":"bash","arguments":{"command":"go test ./..."}}]},"toolResults":[{"role":"toolResult","toolCallId":"tc-1","toolName":"bash","timestamp":10000,"durationMs":1000,"content":[{"type":"text","text":"ok"}]}]}`,
		`{"type":"turn_end","message":{"role":"assistant","model":"claude-haiku-5.5","timestamp":13000,"usage":{"input":1200,"output":50,"cacheRead":0,"cacheWrite":0,"totalTokens":1250},"content":[{"type":"text","text":"done"}]},"toolResults":[]}`,
	}
	if err := os.WriteFile(logPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := storeRun{
		RunID:        "run-untimed",
		ItemID:       "item-1",
		Backend:      "pi",
		Seat:         "build",
		Node:         "work",
		State:        "exited",
		StartedAtMS:  1000,
		FinishedAtMS: 13000,
	}
	resp := parseTraceRunLog(run, runUsage{}, logPath, tmp, 13000)

	// Turn 1 thinks from the user message (2000) to its end (9000); turn 2 from the tool
	// result (10000) to its end (13000). The gap 1000..2000 is run setup, the only overhead.
	if got := resp.TimeBreakdown.ModelThinkMS; got != 10000 {
		t.Fatalf("ModelThinkMS = %d, want 10000 (7000 + 3000)", got)
	}
	if got := resp.TimeBreakdown.ToolWaitMS; got != 1000 {
		t.Fatalf("ToolWaitMS = %d, want 1000", got)
	}
	if got := resp.TimeBreakdown.OverheadMS; got != 1000 {
		t.Fatalf("OverheadMS = %d, want 1000 (run start to first user message)", got)
	}
	if resp.TimeBreakdown.ModelThinkMS <= resp.TimeBreakdown.ToolWaitMS {
		t.Fatalf("model think %d should dominate tool wait %d for an untimed log", resp.TimeBreakdown.ModelThinkMS, resp.TimeBreakdown.ToolWaitMS)
	}
	if len(resp.Spans) == 0 || resp.Spans[0].Kind != "llm_turn" || resp.Spans[0].DurationMS != 7000 {
		t.Fatalf("first LLM span = %+v, want llm_turn with duration 7000", resp.Spans[0])
	}
}

func TestTraceModelThinkFromPiMessageStartTimestamp(t *testing.T) {
	// Real Pi JSONL logs stamp assistant message.timestamp at message_start (~4ms after
	// requestStartedAt) while recording the actual LLM thinking time in durationMs.
	// ModelThinkMS must use requestStartedAt + durationMs rather than timestamp - requestStartedAt.
	tmp := t.TempDir()
	logPath := filepath.Join(tmp, "run-pi-real.log")
	lines := []string{
		`{"type":"session","cwd":` + traceJSONString(tmp) + `}`,
		`{"type":"message_end","message":{"role":"user","timestamp":10000,"content":[{"type":"text","text":"verify"}]}}`,
		`{"type":"request_start","timestamp":10085}`,
		`{"type":"message_start","message":{"role":"assistant","model":"github-copilot/gemini-4-neon","timestamp":10089,"requestStartedAt":10085,"content":[]}}`,
		`{"type":"message_end","message":{"role":"assistant","model":"github-copilot/gemini-4-neon","timestamp":10089,"requestStartedAt":10085,"durationMs":8075,"usage":{"input":1000,"output":200,"cacheRead":5000,"cacheWrite":0,"totalTokens":6200},"content":[{"type":"toolCall","id":"tc-1","name":"read","arguments":{"path":"a.go"}}]}}`,
		`{"type":"message_end","message":{"role":"toolResult","toolCallId":"tc-1","toolName":"read","timestamp":18191,"durationMs":4,"content":[{"type":"text","text":"package a"}]}}`,
		`{"type":"turn_end","message":{"role":"assistant","model":"github-copilot/gemini-4-neon","timestamp":10089,"requestStartedAt":10085,"durationMs":8075,"usage":{"input":1000,"output":200,"cacheRead":5000,"cacheWrite":0,"totalTokens":6200},"content":[{"type":"toolCall","id":"tc-1","name":"read","arguments":{"path":"a.go"}}]},"toolResults":[{"role":"toolResult","toolCallId":"tc-1","toolName":"read","timestamp":18191,"durationMs":4,"content":[{"type":"text","text":"package a"}]}]}`,
		`{"type":"turn_end","message":{"role":"assistant","model":"github-copilot/gemini-4-neon","timestamp":18200,"requestStartedAt":18199,"durationMs":4384,"usage":{"input":1200,"output":150,"cacheRead":5200,"cacheWrite":0,"totalTokens":6550},"content":[{"type":"toolCall","id":"tc-2","name":"bash","arguments":{"command":"go test"}}]},"toolResults":[{"role":"toolResult","toolCallId":"tc-2","toolName":"bash","timestamp":23072,"durationMs":479,"content":[{"type":"text","text":"PASS"}]}]}`,
	}
	if err := os.WriteFile(logPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	run := storeRun{
		RunID:        "run-pi-real",
		ItemID:       "item-1",
		Backend:      "pi-high",
		Seat:         "verify",
		Node:         "verify",
		State:        "exited",
		StartedAtMS:  10000,
		FinishedAtMS: 23500,
	}
	resp := parseTraceRunLog(run, runUsage{}, logPath, tmp, 23500)

	const wantModelMS = 8075 + 4384 // 12459ms, NOT 4 + 1 = 5ms
	if got := resp.TimeBreakdown.ModelThinkMS; got != wantModelMS {
		t.Fatalf("ModelThinkMS = %d, want %d", got, wantModelMS)
	}
	const wantToolMS = 4 + 479 // 483ms
	if got := resp.TimeBreakdown.ToolWaitMS; got != wantToolMS {
		t.Fatalf("ToolWaitMS = %d, want %d", got, wantToolMS)
	}
	if got := resp.TimeBreakdown.OverheadMS; got != 13500-wantModelMS-wantToolMS {
		t.Fatalf("OverheadMS = %d, want %d", got, 13500-wantModelMS-wantToolMS)
	}
	if len(resp.Turns) != 2 {
		t.Fatalf("len(Turns) = %d, want 2", len(resp.Turns))
	}
	if resp.Turns[0].FinishedAtMS != 10085+8075 {
		t.Fatalf("Turn[0].FinishedAtMS = %d, want %d", resp.Turns[0].FinishedAtMS, 10085+8075)
	}
	if resp.Turns[0].DurationMS != 8075 {
		t.Fatalf("Turn[0].DurationMS = %d, want 8075", resp.Turns[0].DurationMS)
	}
}

func TestTraceHTTPEndpoints(t *testing.T) {
	h := newServeHarness(t)
	perfExec(t, h, `DELETE FROM runs`)
	perfExec(t, h, `DELETE FROM item_edges`)

	// Seed two items + a split parent/child + a blocked_by edge.
	childID := splitPartID("item-seed-02", "part-a")
	perfExec(t, h, `INSERT OR REPLACE INTO items(item_id,title,state,updated_at) VALUES
		('item-seed-02','Expensive neon item','in-queue',2000),
		('item-seed-03','Cheap flash item','in-queue',3000),
		(?, 'Split child A', 'in-queue', 2500)`, childID)
	perfExec(t, h, `UPDATE items SET state = 'landed' WHERE item_id = 'item-seed-03'`)
	perfExec(t, h, `INSERT OR REPLACE INTO item_splits(parent_id, statement) VALUES
		('item-seed-02', '{"parts":[{"label":"part-a","title":"Split child A","share":"half"}]}')`)
	perfExec(t, h, `INSERT INTO item_edges(item_id, blocked_by) VALUES ('item-seed-02', 'item-seed-03')`)

	// Seed run.finish events with per-turn usage details.
	neonFinish := `{"usage":{"details":{"models":[{"model":"github-copilot/gemini-4-neon","input":500000,"output":100000,"cache_read":1000000}],"turns":[{"id":"t1","model":"github-copilot/gemini-4-neon","input":500000,"output":100000,"cache_read":1000000}]}}}`
	flashFinish := `{"usage":{"details":{"models":[{"model":"mai-code-2-flash","input":500000,"output":100000,"cache_read":1000000}],"turns":[{"id":"t1","model":"mai-code-2-flash","input":500000,"output":100000,"cache_read":1000000}]}}}`
	perfExec(t, h, `INSERT INTO events(seq,ts,kind,object_type,object_id,payload) VALUES
		(9001, 2000, 'run.finish', 'run', 'run-neon-1', ?),
		(9002, 3000, 'run.finish', 'run', 'run-flash-1', ?)`, neonFinish, flashFinish)
	perfExec(t, h, `INSERT INTO runs(run_id,item_id,lane_id,backend,seat,node,state,started_at,finished_at,event_seq,usage_tokens) VALUES
		('run-neon-1','item-seed-02','lane-a','pi','judge','judge','exited',1000,11000,9001,1600000),
		('run-flash-1','item-seed-03','lane-a','pi','build','work','exited',2000,32000,9002,1600000)`)

	// 1. GET /api/v1/trace/items sorted by cost desc (default)
	code, body, raw := h.get("/api/v1/trace/items")
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/trace/items status=%d body=%s", code, raw)
	}
	data := body["data"].(map[string]any)
	items := data["items"].([]any)
	if len(items) < 2 {
		t.Fatalf("expected >= 2 items, got %v", items)
	}
	first := items[0].(map[string]any)
	if first["item_id"] != "item-seed-02" {
		t.Fatalf("expected highest-cost item-seed-02 first, got %v", first["item_id"])
	}
	if _, priced := first["expensive_cost_share"]; priced {
		t.Fatalf("trace item exposes a price field expensive_cost_share (OQ-OR1): %v", first)
	}
	if first["is_split_parent"] != true || first["split_child_count"] != float64(1) {
		t.Fatalf("expected split parent metadata, got %v", first)
	}

	// Sort by slowest -> item-seed-03 (30s) should come before item-seed-02 (10s)
	code, body, raw = h.get("/api/v1/trace/items?sort=slowest")
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/trace/items?sort=slowest status=%d body=%s", code, raw)
	}
	slowItems := body["data"].(map[string]any)["items"].([]any)
	if slowItems[0].(map[string]any)["item_id"] != "item-seed-03" {
		t.Fatalf("expected slowest item-seed-03 first, got %v", slowItems[0])
	}

	// 2. GET /api/v1/trace/items/{id}
	code, body, raw = h.get("/api/v1/trace/items/item-seed-02")
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/trace/items/item-seed-02 status=%d body=%s", code, raw)
	}
	detail := body["data"].(map[string]any)
	splitInfo := detail["split_info"].(map[string]any)
	if splitInfo["is_parent"] != true || len(splitInfo["children"].([]any)) != 1 || len(splitInfo["blocked_by"].([]any)) != 1 {
		t.Fatalf("unexpected split_info: %v", splitInfo)
	}
	dag := detail["dag"].(map[string]any)
	if len(dag["nodes"].([]any)) != 1 {
		t.Fatalf("expected 1 DAG node, got %v", dag["nodes"])
	}

	// Spend rows: the single model and single seat-model pair carry the whole item.
	modelSummary := detail["model_summary"].([]any)
	if len(modelSummary) != 1 {
		t.Fatalf("expected 1 model_summary row, got %v", modelSummary)
	}
	modelRow := modelSummary[0].(map[string]any)
	if modelRow["price_pct"] != float64(100) || modelRow["tokens_pct"] != float64(100) || modelRow["work_pct"] != float64(100) {
		t.Fatalf("expected 100%% shares on the only model row, got %v", modelRow)
	}
	seatModelSummary := detail["seat_model_summary"].([]any)
	if len(seatModelSummary) != 1 || seatModelSummary[0].(map[string]any)["seat"] != "judge" {
		t.Fatalf("expected one judge seat-model row, got %v", seatModelSummary)
	}

	// 404 on unknown item
	code, _, _ = h.get("/api/v1/trace/items/no-such-item")
	if code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown item, got %d", code)
	}

	// 3. GET /api/v1/trace/runs/{runId} with missing log returns 200 + log_status=absent
	code, body, raw = h.get("/api/v1/trace/runs/run-neon-1")
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/trace/runs/run-neon-1 status=%d body=%s", code, raw)
	}
	runDetail := body["data"].(map[string]any)
	if runDetail["log_status"] != stateAbsent {
		t.Fatalf("expected log_status=absent, got %v", runDetail["log_status"])
	}
	if len(runDetail["series"].([]any)) != 1 {
		t.Fatalf("expected fallback series from store turns, got %v", runDetail["series"])
	}

	// 404 on unknown run
	code, _, _ = h.get("/api/v1/trace/runs/no-such-run")
	if code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown run, got %d", code)
	}
}

func traceJSONString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
