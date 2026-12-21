package run

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestNormalizeEndingToolNameCoversOfferedEndingCalls(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"land", "land"},
		{"mcp__tillr__land", "land"},
		{"obstacle", "obstacle"},
		{"mcp__tillr__obstacle", "obstacle"},
		{"no_change", "no_change"},
		{"mcp__tillr__no_change", "no_change"},
		{"surface_work", "surface_work"},
		{"mcp__tillr__surface_work", "surface_work"},
	} {
		if got := normalizeEndingToolName(tc.input); got != tc.want {
			t.Errorf("normalizeEndingToolName(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestRunStuckEventsRegistered(t *testing.T) {
	for _, kind := range []string{RepromptKind, EndingCallFailedKind} {
		reg, err := event.Lookup(kind)
		if err != nil {
			t.Fatalf("%s is not registered: %v", kind, err)
		}
		if reg.Owner != "run" {
			t.Fatalf("%s owner = %q, want run", kind, reg.Owner)
		}
	}
}

func TestWorkerRunStuckEventsObservation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, title TEXT)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO items (item_id, title) VALUES ('item-stuck', 'Fix stuck run alert')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	logPath := filepath.Join(dir, "worker.log")
	req := Request{
		RunID:   "run-stuck-1",
		ItemID:  "item-stuck",
		LaneID:  "lane-3",
		Backend: "pi-build",
		Node:    "work",
	}

	lines := []string{
		// Assistant quoting the phrase must not count as a reprompt.
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"You ended without calling land or obstacle"}]}}`,
		// Normal non-error tool call must not count as a failed ending call.
		`{"type":"tool_execution_end","toolCallId":"c0","toolName":"land","isError":false}`,
		// Pi/native keep-going reprompt.
		`{"type":"message_end","message":{"role":"custom","customType":"tillr-goal","content":"You ended without calling ` + "`land`" + ` or ` + "`obstacle`" + `. Call land when your commit is ready."}}`,
		// A gate answer (refused, conflict, reverted) is how land settles, not a failed call,
		// even though the harness marks the result as an error.
		`{"type":"tool_execution_end","toolCallId":"c1a","toolName":"land","isError":true,"result":{"content":[{"type":"text","text":"ANSWER: refused\nStage: judge\nc2: detail"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_0","name":"mcp__tillr__land","input":{}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_0","is_error":true,"content":"ANSWER: conflict\npaths"}]}}`,
		// A pre-call hook refusal (here: the branch lacks the staged base) is an instruction the
		// worker can act on, like a gate answer, so it is not a failed call.
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_h","name":"mcp__tillr__land","input":{}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_h","is_error":true,"content":"PreToolUse:mcp__tillr__land hook error: This branch does not contain the staged base abc, which moved ahead of where the branch started."}]}}`,
		// A hook that itself failed is a fault and still counts.
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_f","name":"mcp__tillr__land","input":{}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_f","is_error":true,"content":"PreToolUse:mcp__tillr__land hook error: landing: the adapter's hook failed, and this call is blocked: boom"}]}}`,
		// Pi/native failed land call with multiline error.
		`{"type":"tool_execution_end","toolCallId":"c1","toolName":"land","isError":true,"result":{"content":[{"type":"text","text":"land refused: dirty tree\nsecond line detail"}]}}`,
		// Claude tool_use + failed tool_result for obstacle.
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"mcp__tillr__obstacle","input":{}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","is_error":true,"content":"obstacle missing fields\nmore detail"}]}}`,
		// Claude stop-hook reprompt.
		`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"You ended without calling ` + "`mcp__tillr__land`" + ` or ` + "`mcp__tillr__obstacle`" + `."}]}}`,
	}
	content := ""
	for _, l := range lines {
		content += l + "\n"
	}
	if err := os.WriteFile(logPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	w, err := newWorkerRecords(ctx, st, req, dir, logPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.observe(ctx, false); err != nil {
		t.Fatal(err)
	}
	// Observing again with no new lines must not duplicate events.
	if err := w.observe(ctx, false); err != nil {
		t.Fatal(err)
	}

	// Simulate resume: newWorkerRecords restores prior counts, scan starts from previous EOF.
	resumedOffset := int64(len(content))
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"message_end","message":{"role":"custom","customType":"tillr-goal","content":"You ended without calling land or obstacle."}}` + "\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	resumed, err := newWorkerRecords(ctx, st, req, dir, logPath)
	if err != nil {
		t.Fatal(err)
	}
	resumed.stuckOffset = resumedOffset
	if err := resumed.observe(ctx, true); err != nil {
		t.Fatal(err)
	}

	type repromptPayload struct {
		RunID     string `json:"run_id"`
		ItemID    string `json:"item_id"`
		ItemTitle string `json:"item_title"`
		LaneID    string `json:"lane_id"`
		Count     int    `json:"count"`
	}
	type failedPayload struct {
		RunID     string `json:"run_id"`
		ItemID    string `json:"item_id"`
		ItemTitle string `json:"item_title"`
		Tool      string `json:"tool"`
		Error     string `json:"error"`
		Count     int    `json:"count"`
	}
	var reprompts []repromptPayload
	var failures []failedPayload
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT kind, payload FROM events WHERE object_type = 'run' AND object_id = ? AND kind IN (?, ?) ORDER BY seq`, req.RunID, RepromptKind, EndingCallFailedKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var kind string
			var raw []byte
			if err := rows.Scan(&kind, &raw); err != nil {
				return err
			}
			switch kind {
			case RepromptKind:
				var p repromptPayload
				if err := json.Unmarshal(raw, &p); err != nil {
					return err
				}
				reprompts = append(reprompts, p)
			case EndingCallFailedKind:
				var p failedPayload
				if err := json.Unmarshal(raw, &p); err != nil {
					return err
				}
				failures = append(failures, p)
			}
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}

	if len(reprompts) != 3 {
		t.Fatalf("recorded %d reprompts, want 3: %+v", len(reprompts), reprompts)
	}
	for i, p := range reprompts {
		if p.Count != i+1 || p.ItemTitle != "Fix stuck run alert" || p.LaneID != "lane-3" {
			t.Fatalf("reprompt[%d] = %+v, want count=%d title='Fix stuck run alert' lane='lane-3'", i, p, i+1)
		}
	}

	if len(failures) != 3 {
		t.Fatalf("recorded %d ending failures, want 3: %+v", len(failures), failures)
	}
	if failures[0].Tool != "land" || !strings.Contains(failures[0].Error, "the adapter's hook failed") || failures[0].Count != 1 {
		t.Fatalf("failures[0] = %+v, want the hook fault only, not the hook refusal", failures[0])
	}
	if failures[1].Tool != "land" || failures[1].Error != "land refused: dirty tree" || failures[1].Count != 2 || failures[1].ItemTitle != "Fix stuck run alert" {
		t.Fatalf("failures[1] = %+v", failures[1])
	}
	if failures[2].Tool != "obstacle" || failures[2].Error != "obstacle missing fields" || failures[2].Count != 3 {
		t.Fatalf("failures[2] = %+v", failures[2])
	}
}
