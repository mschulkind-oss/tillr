package native_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/native"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/fakes"
	"github.com/mschulkind-oss/tillr/fakes/contracts"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbin"
)

var tillrRunBin = testbin.New("tillr-run", "..", ".")

// TestMain removes the shared tillr-run test binary directory. os.Exit skips
// deferred calls, so the removal happens inside runTests before TestMain exits.
func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	defer tillrRunBin.Cleanup()
	defer cleanupGitTemplate()
	return m.Run()
}

func tillrRunBinary(t *testing.T) string {
	t.Helper()
	return tillrRunBin.Path(t)
}

func stageNativeLane(t *testing.T, laneRoot, laneID, sessionID string) (laneDir, workDir, briefPath string) {
	t.Helper()
	laneDir = filepath.Join(laneRoot, laneID)
	workDir = filepath.Join(laneDir, run.WorktreeDir)
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rawTemplate, err := os.ReadFile(filepath.Join("..", "backends", "brief-template.md"))
	if err != nil {
		t.Fatal(err)
	}
	replacements := map[string]string{
		"ITEM_ID":            "item-native-1",
		"TITLE":              "offline native test",
		"RUN_ID":             "run-native-1",
		"BACKEND":            "native",
		"BASE_SHA":           strings.Repeat("a", 40),
		"TARGET":             workDir,
		"TARGET_KIND":        "lane worktree",
		"DATE":               "2026-11-27",
		"TIMEOUT_SECONDS":    "0",
		"DRIVER_REASON":      "unused",
		"MAIN_STATUS_BEFORE": "unused",
		"TASK":               "Verify slice 1 offline.",
		"CRITERION_1":        "emits RESULT: done",
		"OUT_OF_FENCE_PATHS": "- everything else",
		"LEFT_UNDONE_RULE":   "",
		"SEAT_LINES":         "- `build` — build",
		"SETTLED":            "- none",
		"FACTS":              "- none",
		"METHOD":             "run mock turn",
		"VERIFICATION":       "```\ntrue\n```",
	}
	brief := string(rawTemplate)
	for k, v := range replacements {
		brief = strings.ReplaceAll(brief, "{{"+k+"}}", v)
	}
	briefPath = filepath.Join(laneDir, "brief.md")
	if err := os.WriteFile(briefPath, []byte(brief), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, run.SessionIDFile), []byte(sessionID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return laneDir, workDir, briefPath
}

func writeSSEEvent(w http.ResponseWriter, v any) {
	raw, _ := json.Marshal(v)
	fmt.Fprintf(w, "data: %s\n\n", raw)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func decodeRunRecord(t *testing.T, payload json.RawMessage) run.Record {
	t.Helper()
	var rec run.Record
	if err := json.Unmarshal(payload, &rec); err != nil {
		t.Fatalf("decoding run.Record: %v", err)
	}
	return rec
}

func TestLoopbackProviderRefusesNonLoopback(t *testing.T) {
	for _, bad := range []string{
		"https://api.anthropic.com/v1/messages",
		"http://example.com/turn",
		"https://127.0.0.1:8080/turn",
	} {
		if _, err := native.NewLoopbackProvider(bad, nil); err == nil {
			t.Errorf("NewLoopbackProvider(%q) succeeded, want refusal", bad)
		}
	}
}

func TestExecColdStartWritesHarnessSessionReportAndUsage(t *testing.T) {
	cost := 0.0025
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req native.TurnRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSEEvent(w, map[string]any{
			"type":  "delta",
			"delta": native.StreamDelta{Type: native.DeltaText, Delta: "All checks passed.\nRESULT: done\n"},
		})
		writeSSEEvent(w, map[string]any{
			"type": "response",
			"response": native.TurnResponse{
				ID:         "msg-cold-1",
				Model:      req.Model,
				StopReason: native.StopEndTurn,
				Content:    []native.ContentBlock{{Type: native.BlockText, Text: "All checks passed.\nRESULT: done\n"}},
				Usage: native.Usage{
					Input:       120,
					Output:      35,
					CacheRead:   10,
					TotalTokens: 165,
					CostUSD:     &cost,
				},
			},
		})
	}))
	defer srv.Close()

	t.Setenv("TILLR_RUN_BIN", tillrRunBinary(t))
	t.Setenv("TILLR_NATIVE_MOCK_URL", srv.URL)

	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "state.db")
	laneRoot := filepath.Join(tmp, "lanes")
	sessionID := "11111111-1111-4111-8111-111111111111"
	laneDir, workDir, _ := stageNativeLane(t, laneRoot, "lane-1", sessionID)

	ctx := context.Background()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	adapter, err := filepath.Abs(filepath.Join("..", "backends", "native", "run-native"))
	if err != nil {
		t.Fatal(err)
	}
	backendsDir, err := filepath.Abs(filepath.Join("..", "backends"))
	if err != nil {
		t.Fatal(err)
	}
	req := run.Request{
		RunID:      "run-native-cold-1",
		ItemID:     "item-native-1",
		LaneID:     "lane-1",
		Backend:    "native",
		Command:    []string{adapter, "--backend", "native", "--model", "mock/model-1", "--effort", "medium"},
		WorkingDir: run.WorktreeDir,
	}

	env, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: laneRoot, BackendsDir: backendsDir, Now: time.Now().UTC()})
	if err != nil {
		t.Fatalf("run.Exec failed: %v", err)
	}
	rec := decodeRunRecord(t, env.Payload)
	if rec.State != run.StateExited || rec.ExitCode == nil || *rec.ExitCode != 0 {
		t.Fatalf("record state=%q exit=%v, want exited 0", rec.State, rec.ExitCode)
	}
	if !strings.HasPrefix(rec.Harness, "tillr-native/") {
		t.Fatalf("Record.Harness = %q, want prefix tillr-native/", rec.Harness)
	}
	if rec.ExtensionSet != "" {
		t.Fatalf("Record.ExtensionSet = %q, want empty", rec.ExtensionSet)
	}

	// Verify session transcript exists outside workDir.
	transcriptPath := native.TranscriptPath(laneDir, sessionID)
	if strings.HasPrefix(transcriptPath, workDir) {
		t.Fatalf("transcript %s must live outside workDir %s", transcriptPath, workDir)
	}
	loaded, err := native.LoadSession(laneDir, sessionID)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if len(loaded.Messages) != 2 || loaded.Messages[0].Role != native.RoleUser || loaded.Messages[1].Role != native.RoleAssistant {
		t.Fatalf("unexpected transcript messages: %+v", loaded.Messages)
	}

	// Verify 19-key report.md (both pinned artifact and lane copy) and .usage.json.
	var pinnedReport, scratchDir string
	for _, ref := range rec.ArtifactRefs {
		switch ref.Kind {
		case "report":
			pinnedReport = ref.Ref
		case "scratch":
			scratchDir = ref.Ref
		}
	}
	if pinnedReport == "" {
		t.Fatalf("Record.ArtifactRefs missing report ref: %+v", rec.ArtifactRefs)
	}
	if scratchDir == "" {
		t.Fatalf("Record.ArtifactRefs missing scratch ref: %+v", rec.ArtifactRefs)
	}
	reportPath := filepath.Join(laneDir, "report.md")
	rawReport, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatalf("reading report.md: %v", err)
	}
	header, _, ok := strings.Cut(string(rawReport), "\n---\n")
	if !ok {
		t.Fatalf("report.md missing delimiter:\n%s", rawReport)
	}
	headerLines := 0
	for _, line := range strings.Split(header, "\n") {
		if strings.Contains(line, ": ") {
			headerLines++
		}
	}
	if headerLines != 19 {
		t.Fatalf("report.md header keys = %d, want 19:\n%s", headerLines, header)
	}
	if !strings.Contains(header, "tokens: 165") || !strings.Contains(header, "cost usd: 0.002500") || !strings.Contains(header, "result: done") {
		t.Fatalf("unexpected report.md header:\n%s", header)
	}

	usageFiles, err := filepath.Glob(filepath.Join(scratchDir, "spend-*", "report.md.usage.json"))
	if err != nil || len(usageFiles) == 0 {
		t.Fatalf("expected report.md.usage.json under %s/spend-*, got %v (err=%v)", scratchDir, usageFiles, err)
	}
	rawUsage, err := os.ReadFile(usageFiles[0])
	if err != nil {
		t.Fatalf("reading %s: %v", usageFiles[0], err)
	}
	var details run.UsageDetails
	if err := json.Unmarshal(rawUsage, &details); err != nil {
		t.Fatalf("parsing .usage.json: %v", err)
	}
	if len(details.Models) != 1 || len(details.Turns) != 1 {
		t.Fatalf("unexpected usage details: %+v", details)
	}
	if rec.Usage == nil || rec.Usage.Details == nil || len(rec.Usage.Details.Turns) != 1 {
		t.Fatalf("Record.Usage.Details = %+v, want 1 turn", rec.Usage)
	}
}

const pauseFileHangGuard = 5 * time.Minute

// waitForPauseFile polls until exec has written the pause file. The limit is a hang
// guard only: a normal wait ends in milliseconds, so a fixed short deadline would
// flake on a loaded machine. On a hang it returns and the state assertions report it.
func waitForPauseFile(path string) {
	guard := time.NewTimer(pauseFileHangGuard)
	defer guard.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case <-guard.C:
			return
		case <-ticker.C:
		}
	}
}

func TestExecPauseAtTurnGapAndResumeContinuesSameSession(t *testing.T) {
	var (
		mu          sync.Mutex
		calls       int
		turn1Active = make(chan struct{})
		releaseTurn = make(chan struct{})
		secondReq   native.TurnRequest
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req native.TurnRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		calls++
		callNum := calls
		if callNum == 2 {
			secondReq = req
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		if callNum == 1 {
			close(turn1Active)
			<-releaseTurn
			// Return a tool_use block so native-agent flushes the tool result
			// and hits the turn-gap pause check cleanly.
			writeSSEEvent(w, map[string]any{
				"type": "response",
				"response": native.TurnResponse{
					ID:         "msg-pause-1",
					Model:      req.Model,
					StopReason: native.StopToolUse,
					Content: []native.ContentBlock{
						{Type: native.BlockText, Text: "Checking state."},
						{Type: native.BlockToolUse, ID: "call_pause_1", Name: "noop", Input: json.RawMessage(`{}`)},
					},
					Usage: native.Usage{Input: 50, Output: 15, TotalTokens: 65},
				},
			})
			return
		}
		writeSSEEvent(w, map[string]any{
			"type": "response",
			"response": native.TurnResponse{
				ID:         "msg-pause-2",
				Model:      req.Model,
				StopReason: native.StopEndTurn,
				Content:    []native.ContentBlock{{Type: native.BlockText, Text: "Resumed and finished.\nRESULT: done\n"}},
				Usage:      native.Usage{Input: 90, Output: 20, TotalTokens: 110},
			},
		})
	}))
	defer srv.Close()

	t.Setenv("TILLR_RUN_BIN", tillrRunBinary(t))
	t.Setenv("TILLR_NATIVE_MOCK_URL", srv.URL)

	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "state.db")
	laneRoot := filepath.Join(tmp, "lanes")
	sessionID := "22222222-2222-4222-8222-222222222222"
	laneDir, _, _ := stageNativeLane(t, laneRoot, "lane-1", sessionID)

	ctx := context.Background()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	adapter, _ := filepath.Abs(filepath.Join("..", "backends", "native", "run-native"))
	backendsDir, _ := filepath.Abs(filepath.Join("..", "backends"))
	req := run.Request{
		RunID:      "run-native-pause-1",
		ItemID:     "item-native-1",
		LaneID:     "lane-1",
		Backend:    "native",
		Command:    []string{adapter, "--backend", "native", "--model", "mock/model-1"},
		WorkingDir: run.WorktreeDir,
	}

	// Request a pause as soon as turn 1 reaches the provider, then release turn 1 only
	// once exec has written TILLR_PAUSE_REQUEST. A fixed sleep here raced exec's poll
	// under load, so turn 1 could finish before the pause was visible and the run
	// continued to a second provider call instead of pausing at the gap.
	pausePath := filepath.Join(run.ScratchDir(laneDir, req.RunID), "pause-request")
	go func() {
		<-turn1Active
		_ = run.RequestPause(ctx, s, req.RunID, 30*time.Second, time.Now().UTC())
		waitForPauseFile(pausePath)
		close(releaseTurn)
	}()

	env, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: laneRoot, BackendsDir: backendsDir, Now: time.Now().UTC(), PausePoll: 20 * time.Millisecond})
	if err != nil {
		t.Fatalf("first run.Exec failed: %v", err)
	}
	rec := decodeRunRecord(t, env.Payload)
	if rec.State != run.StatePaused {
		t.Fatalf("first run state = %q, want %q", rec.State, run.StatePaused)
	}

	// Now resume the same run and verify it continues the same session.
	req.Resume = true
	req.ResumePrompt = "Continue from where you paused."
	env2, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: laneRoot, BackendsDir: backendsDir, Now: time.Now().UTC(), PausePoll: 20 * time.Millisecond})
	if err != nil {
		t.Fatalf("resumed run.Exec failed: %v", err)
	}
	rec2 := decodeRunRecord(t, env2.Payload)
	if rec2.State != run.StateExited || rec2.ExitCode == nil || *rec2.ExitCode != 0 {
		t.Fatalf("resumed run state=%q exit=%v, want exited 0", rec2.State, rec2.ExitCode)
	}

	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("provider calls = %d, want 2", calls)
	}
	if secondReq.SessionID != sessionID {
		t.Fatalf("resumed SessionID = %q, want %q", secondReq.SessionID, sessionID)
	}
	// History on turn 2 must carry: initial user brief, turn-1 assistant tool_use,
	// turn-1 user tool_result, and the resume user prompt.
	if len(secondReq.Messages) != 4 {
		t.Fatalf("resumed message count = %d, want 4: %+v", len(secondReq.Messages), secondReq.Messages)
	}
}

func TestInterruptedTrailingToolUseRepairsCleanlyOnResume(t *testing.T) {
	dir := t.TempDir()
	sessionID := "33333333-3333-4333-8333-333333333333"
	sess, err := native.OpenNewSession(dir, native.SessionHeader{
		SessionID: sessionID,
		Backend:   "native",
		Model:     "mock/model-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.AppendMessage(native.Message{
		Role:    native.RoleUser,
		Content: []native.ContentBlock{{Type: native.BlockText, Text: "initial brief"}},
	}); err != nil {
		t.Fatal(err)
	}
	// Simulate crash/SIGKILL right after assistant emitted a tool_use with no tool_result.
	if err := sess.AppendMessage(native.Message{
		Role: native.RoleAssistant,
		Content: []native.ContentBlock{
			{Type: native.BlockToolUse, ID: "call_interrupted_99", Name: "bash", Input: json.RawMessage(`{"command":"sleep 99"}`)},
		},
	}); err != nil {
		t.Fatal(err)
	}

	resumePrompt := filepath.Join(dir, "resume.md")
	if err := os.WriteFile(resumePrompt, []byte("Continue after interruption."), 0o644); err != nil {
		t.Fatal(err)
	}

	var gotReq native.TurnRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSEEvent(w, map[string]any{
			"type": "response",
			"response": native.TurnResponse{
				ID:         "msg-repaired-1",
				Model:      gotReq.Model,
				StopReason: native.StopEndTurn,
				Content:    []native.ContentBlock{{Type: native.BlockText, Text: "Recovered.\nRESULT: done\n"}},
				Usage:      native.Usage{Input: 40, Output: 10, TotalTokens: 50},
			},
		})
	}))
	defer srv.Close()

	provider, err := native.NewLoopbackProvider(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	var stream bytes.Buffer
	code := native.Run(context.Background(), native.Config{
		Backend:          "native",
		Model:            "mock/model-1",
		SessionID:        sessionID,
		ArtifactDir:      dir,
		ResumePromptPath: resumePrompt,
		SessionMode:      "resume",
	}, provider, nil, &stream)
	if code != native.ExitOK {
		t.Fatalf("native.Run exit = %d, want 0", code)
	}

	// Expect: user(brief), assistant(tool_use), user(synthetic error tool_result), user(resume prompt).
	if len(gotReq.Messages) != 4 {
		t.Fatalf("provider received %d messages, want 4: %+v", len(gotReq.Messages), gotReq.Messages)
	}
	repaired := gotReq.Messages[2]
	if repaired.Role != native.RoleUser || len(repaired.Content) != 1 {
		t.Fatalf("repaired message = %+v, want user with 1 tool_result", repaired)
	}
	blk := repaired.Content[0]
	if blk.Type != native.BlockToolResult || blk.ToolUseID != "call_interrupted_99" || !blk.IsError {
		t.Fatalf("repaired block = %+v, want is_error tool_result for call_interrupted_99", blk)
	}
}

func TestExecRateLimitRefusedWindowAndModelTimeoutEvent(t *testing.T) {
	t.Run("rate_limit_event satisfies RefusedWindow headers", func(t *testing.T) {
		resetAt := time.Now().UTC().Add(2 * time.Hour).Unix()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":    "quota exhausted",
				"terminal": true,
				"rate_limit": native.RateLimitInfo{
					RateLimitType: "five_hour",
					Utilization:   1,
					Status:        "rejected",
					ResetsAt:      resetAt,
				},
			})
		}))
		defer srv.Close()

		t.Setenv("TILLR_RUN_BIN", tillrRunBinary(t))
		t.Setenv("TILLR_NATIVE_MOCK_URL", srv.URL)

		tmp := t.TempDir()
		storePath := filepath.Join(tmp, "state.db")
		laneRoot := filepath.Join(tmp, "lanes")
		sessionID := "44444444-4444-4444-8444-444444444444"
		laneDir, _, _ := stageNativeLane(t, laneRoot, "lane-1", sessionID)

		ctx := context.Background()
		s, err := store.Open(ctx, storePath, true)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		adapter, _ := filepath.Abs(filepath.Join("..", "backends", "native", "run-native"))
		backendsDir, _ := filepath.Abs(filepath.Join("..", "backends"))
		req := run.Request{
			RunID:      "run-native-rl-1",
			ItemID:     "item-native-1",
			LaneID:     "lane-1",
			Backend:    "native",
			Command:    []string{adapter, "--backend", "native", "--model", "mock/model-1"},
			WorkingDir: run.WorktreeDir,
		}

		env, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: laneRoot, BackendsDir: backendsDir, Now: time.Now().UTC()})
		if err != nil {
			t.Fatalf("run.Exec failed: %v", err)
		}
		rec := decodeRunRecord(t, env.Payload)
		if rec.State != run.StateExited || rec.ExitCode == nil || *rec.ExitCode == 0 {
			t.Fatalf("record state=%q exit=%v, want non-zero exit", rec.State, rec.ExitCode)
		}

		// Verify report.md header satisfies drain/internal/policy.RefusedWindow's exact contract.
		rawReport, err := os.ReadFile(filepath.Join(laneDir, "report.md"))
		if err != nil {
			t.Fatal(err)
		}
		headerText, _, ok := strings.Cut(string(rawReport), "\n---\n")
		if !ok || !strings.HasPrefix(headerText, "# run report\n") {
			t.Fatalf("invalid report format:\n%s", rawReport)
		}
		header := map[string]string{}
		for _, line := range strings.Split(headerText, "\n") {
			if k, v, found := strings.Cut(line, ": "); found {
				header[k] = strings.TrimSpace(v)
			}
		}
		if header["rate limit kind"] != "five_hour" || header["status"] != "rejected" || header["fraction"] != "1" || header["reset"] != strconv.FormatInt(resetAt, 10) {
			t.Fatalf("RefusedWindow headers mismatch: %+v", header)
		}
	})

	t.Run("timeout errors record run.model-timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "request body timeout", http.StatusGatewayTimeout)
		}))
		defer srv.Close()

		t.Setenv("TILLR_RUN_BIN", tillrRunBinary(t))
		t.Setenv("TILLR_NATIVE_MOCK_URL", srv.URL)

		tmp := t.TempDir()
		storePath := filepath.Join(tmp, "state.db")
		laneRoot := filepath.Join(tmp, "lanes")
		sessionID := "55555555-5555-4555-8555-555555555555"
		stageNativeLane(t, laneRoot, "lane-1", sessionID)

		ctx := context.Background()
		s, err := store.Open(ctx, storePath, true)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		adapter, _ := filepath.Abs(filepath.Join("..", "backends", "native", "run-native"))
		backendsDir, _ := filepath.Abs(filepath.Join("..", "backends"))
		req := run.Request{
			RunID:      "run-native-to-1",
			ItemID:     "item-native-1",
			LaneID:     "lane-1",
			Backend:    "native",
			Command:    []string{adapter, "--backend", "native", "--model", "mock/model-1"},
			WorkingDir: run.WorktreeDir,
		}

		env, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: laneRoot, BackendsDir: backendsDir, Now: time.Now().UTC()})
		if err != nil {
			t.Fatalf("run.Exec failed: %v", err)
		}
		rec := decodeRunRecord(t, env.Payload)
		if rec.State != run.StateExited || rec.ExitCode == nil || *rec.ExitCode == 0 {
			t.Fatalf("record state=%q exit=%v, want non-zero exit", rec.State, rec.ExitCode)
		}

		var timeoutEvents int
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT count(*) FROM events WHERE object_id = ? AND kind = ?`, req.RunID, run.ModelTimeoutKind).Scan(&timeoutEvents)
		}); err != nil {
			t.Fatal(err)
		}
		if timeoutEvents == 0 {
			t.Fatalf("expected at least one %s event in store, got 0", run.ModelTimeoutKind)
		}
	})
}

func TestBedrockMockURLRefusesNonLoopbackBeforeNetworkIO(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer srv.Close()
	hostPort := strings.TrimPrefix(srv.URL, "http://")

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "brief.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	sid := "66666666-6666-4666-8666-666666666666"
	if err := os.WriteFile(filepath.Join(dir, "session-id"), []byte(sid+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Credentials are present, so a refusal below is the URL's, not a missing key's.
	t.Setenv("TILLR_NATIVE_MOCK_URL", "")
	t.Setenv("AWS_BEARER_TOKEN_BEDROCK", "fake-bearer")

	for name, bad := range map[string]string{
		"https scheme":        "https://127.0.0.1:8443",
		"public host":         "http://example.com:8080",
		"aws endpoint":        "https://bedrock-runtime.us-east-1.amazonaws.com",
		"link-local metadata": "http://169.254.169.254",
		"userinfo":            "http://user:secret@" + hostPort,
		"user only":           "http://user@" + hostPort,
		"lookalike host":      "http://localhost.example.com",
		"other scheme":        "ftp://127.0.0.1",
		"no scheme":           hostPort,
		"unspecified address": "http://0.0.0.0:80",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TILLR_BEDROCK_MOCK_URL", bad)
			var stdout, stderr bytes.Buffer
			code := native.RunCLI([]string{
				"--backend", "native", "--model", "bedrock/us.anthropic.claude-sonnet-4-20250514-v1:0",
				"--brief", filepath.Join(dir, "brief.md"), "--target", dir,
			}, &stdout, &stderr)
			if code != native.ExitRefused {
				t.Fatalf("RunCLI exited %d, want ExitRefused; stderr:\n%s", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), "bedrock mock url") {
				t.Fatalf("stderr does not name the mock url refusal:\n%s", stderr.String())
			}
			if strings.Contains(stderr.String(), "secret") {
				t.Fatalf("stderr leaks URL userinfo:\n%s", stderr.String())
			}
		})
	}
	if hits != 0 {
		t.Fatalf("the refused runs made %d network requests, want 0", hits)
	}
}

func TestBedrockMockURLAcceptsLoopbackHosts(t *testing.T) {
	for _, ok := range []string{"http://127.0.0.1:9", "http://localhost:9", "http://[::1]:9", "http://127.0.0.1:9/prefix"} {
		if _, err := native.ValidateBedrockMockURL(ok); err != nil {
			t.Errorf("ValidateBedrockMockURL(%q) refused: %v", ok, err)
		}
	}
}

func TestBedrockMockURLAndNativeMockURLTogetherAreRefused(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "brief.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	sid := "66666666-6666-4666-8666-666666666667"
	if err := os.WriteFile(filepath.Join(dir, "session-id"), []byte(sid+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_NATIVE_MOCK_URL", "http://127.0.0.1:9")
	t.Setenv("TILLR_BEDROCK_MOCK_URL", "http://127.0.0.1:9")
	var stdout, stderr bytes.Buffer
	code := native.RunCLI([]string{"--backend", "native", "--model", "mock/m", "--brief", filepath.Join(dir, "brief.md")}, &stdout, &stderr)
	if code != native.ExitRefused || !strings.Contains(stderr.String(), "both set") {
		t.Fatalf("exit %d, stderr:\n%s", code, stderr.String())
	}
}

func TestRunCLIAccessWriteOverridesReadOnlyGroup(t *testing.T) {
	dir := t.TempDir()
	workDir := filepath.Join(dir, "worktree")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "brief.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	sid := "77777777-7777-4777-8777-777777777777"
	if err := os.WriteFile(filepath.Join(dir, "session-id"), []byte(sid+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var turn int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req native.TurnRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		turn++
		w.Header().Set("Content-Type", "text/event-stream")
		if turn == 1 {
			writeSSEEvent(w, map[string]any{
				"type": "response",
				"response": native.TurnResponse{
					ID:         "msg-1",
					Model:      req.Model,
					StopReason: native.StopToolUse,
					Content: []native.ContentBlock{{
						Type:  native.BlockToolUse,
						ID:    "c1",
						Name:  "write_file",
						Input: json.RawMessage(`{"path":"out.txt","content":"ok\n"}`),
					}},
				},
			})
			return
		}
		writeSSEEvent(w, map[string]any{
			"type": "response",
			"response": native.TurnResponse{
				ID:         "msg-2",
				Model:      req.Model,
				StopReason: native.StopEndTurn,
				Content:    []native.ContentBlock{{Type: native.BlockText, Text: "RESULT: done"}},
			},
		})
	}))
	defer srv.Close()

	t.Setenv("TILLR_NATIVE_MOCK_URL", srv.URL)
	t.Setenv("TILLR_ACCESS", "write")
	t.Setenv("TILLR_READ_ONLY_GROUP", "group-writers")
	t.Setenv("TILLR_SEAT", "build")
	t.Setenv("TILLR_NON_LANDING", "1")
	t.Setenv("YOLO_DURABLE_DIR", filepath.Join(dir, "scratch"))

	var stdout, stderr bytes.Buffer
	code := native.RunCLI([]string{
		"--backend", "native",
		"--model", "mock/m",
		"--brief", filepath.Join(dir, "brief.md"),
		"--target", workDir,
	}, &stdout, &stderr)
	if code != native.ExitOK {
		t.Fatalf("RunCLI exited %d, want 0; stderr:\n%s\nstdout:\n%s", code, stderr.String(), stdout.String())
	}
	got, err := os.ReadFile(filepath.Join(workDir, "out.txt"))
	if err != nil {
		t.Fatalf("expected worktree file written: %v", err)
	}
	if string(got) != "ok\n" {
		t.Fatalf("out.txt = %q, want %q", string(got), "ok\n")
	}
}

func TestRunNativeGoalBaseHandling(t *testing.T) {
	adapter, err := filepath.Abs(filepath.Join("..", "backends", "native", "run-native"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	workDir := filepath.Join(dir, "worktree")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	briefPath := filepath.Join(dir, "brief.md")
	brief := strings.Join([]string{
		"# Brief",
		"",
		"## Header",
		"- **Target:** " + workDir + " (lane worktree)",
		"## Task",
		"## Scope and boundaries",
		"## Seats",
		"## Settled decisions",
		"## Facts carried",
		"## Method",
		"## Verification commands",
		"## Report shape",
		"## Stop conditions",
		"",
	}, "\n")
	if err := os.WriteFile(briefPath, []byte(brief), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base_sha"), []byte("staged-base-123\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(dir, "stub-tillr-run")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf 'goal=%s\\n' \"${TILLR_GOAL_BASE-unset}\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	runWithAccess := func(access string) string {
		cmd := exec.Command(adapter, "--backend", "native", "--model", "mock/m", "--brief", briefPath, "--target", workDir)
		cmd.Dir = workDir
		cmd.Env = append(os.Environ(),
			"TILLR_RUN_BIN="+stub,
			"TILLR_ACCESS="+access,
			"TILLR_GOAL_BASE=stale-outer-base",
			"TILLR_NON_LANDING=",
			"TILLR_READ_ONLY_GROUP=",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("run-native (access=%s) failed: %v\n%s", access, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	if got := runWithAccess("read_only"); got != "goal=unset" {
		t.Fatalf("read_only run-native got %q, want goal=unset", got)
	}
	if got := runWithAccess("write"); got != "goal=staged-base-123" {
		t.Fatalf("write run-native got %q, want goal=staged-base-123", got)
	}
}

func TestRunNativeExportsBoardDrainMarkers(t *testing.T) {
	adapter, err := filepath.Abs(filepath.Join("..", "backends", "native", "run-native"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	nodeDir := filepath.Join(dir, "nodes", "run-judge-1")
	workDir := filepath.Join(dir, "worktree")
	if err := os.MkdirAll(nodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	briefPath := filepath.Join(nodeDir, "brief.md")
	brief := strings.Join([]string{
		"# Brief",
		"",
		"## Header",
		"- **Target:** " + workDir + " (lane worktree)",
		"## Task",
		"## Scope and boundaries",
		"## Seats",
		"## Settled decisions",
		"## Facts carried",
		"## Method",
		"## Verification commands",
		"## Report shape",
		"## Stop conditions",
		"",
	}, "\n")
	if err := os.WriteFile(briefPath, []byte(brief), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "session-id"), []byte("sess-node-1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(dir, "stub-tillr-run")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf 'brief=%s\\nrun=%s\\nsession=%s\\n' \"${BOARD_DRAIN_BRIEF-}\" \"${BOARD_DRAIN_RUN-}\" \"${BOARD_DRAIN_SESSION-}\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(adapter, "--backend", "native", "--model", "mock/m", "--brief", briefPath, "--target", workDir)
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(),
		"TILLR_RUN_BIN="+stub,
		"TILLR_RUN_ID=run-judge-1",
		"TILLR_TRACE_DIR="+t.TempDir(),
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run-native failed: %v\n%s", err, out)
	}
	resolvedBrief, err := filepath.EvalSymlinks(briefPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "brief=" + resolvedBrief + "\nrun=run-judge-1\nsession=sess-node-1"
	if got := strings.TrimSpace(string(out)); got != want {
		t.Fatalf("run-native markers = %q, want %q", got, want)
	}
}

func TestRunCLIProbeAgainstLoopbackFakeProvider(t *testing.T) {
	tmp := t.TempDir()
	parsed, err := fakes.ParseScript([]byte(`{"record_version":1,"seat":"build","rules":[{"id":"probe","when":{"turn":1},"text":"ok"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	provider, err := fakes.NewProvider(fakes.ProviderOptions{
		Script:   parsed,
		StateDir: filepath.Join(tmp, "fake-state"),
		Seat:     "build",
		Node:     "probe",
		ItemID:   "item-probe-1",
		RunID:    "run-probe-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	url, err := provider.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer provider.Close()

	t.Setenv("TILLR_NATIVE_MOCK_URL", url)
	t.Setenv("TILLR_BEDROCK_MOCK_URL", "")

	var stdout, stderr bytes.Buffer
	code := native.RunCLI([]string{
		"--probe",
		"--backend", "native",
		"--model", "mock/model-1",
		"--target", tmp,
	}, &stdout, &stderr)
	if code != native.ExitOK {
		t.Fatalf("RunCLI(--probe) exited %d, want %d; stderr:\n%s\nstdout:\n%s", code, native.ExitOK, stderr.String(), stdout.String())
	}

	caps, err := provider.Captures()
	if err != nil {
		t.Fatalf("provider.Captures: %v", err)
	}
	if len(caps) != 1 {
		t.Fatalf("captured %d exchanges, want 1", len(caps))
	}
	if caps[0].Status != http.StatusOK {
		resp, _ := os.ReadFile(caps[0].ResponsePath)
		t.Fatalf("capture status = %d, want 200; response:\n%s", caps[0].Status, resp)
	}

	reqBytes, err := os.ReadFile(caps[0].RequestPath)
	if err != nil {
		t.Fatalf("read captured request: %v", err)
	}
	merged, err := fakes.MergeAdjacentRoles(reqBytes)
	if err != nil {
		t.Fatalf("MergeAdjacentRoles: %v", err)
	}
	if err := (contracts.LoopbackContract{}).ValidateRequest(merged); err != nil {
		t.Fatalf("LoopbackContract.ValidateRequest: %v", err)
	}

	firstLine, _, _ := strings.Cut(stdout.String(), "\n")
	var sessionEvent struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	}
	if err := json.Unmarshal([]byte(firstLine), &sessionEvent); err != nil {
		t.Fatalf("unmarshal session event %q: %v", firstLine, err)
	}
	if sessionEvent.Type != "session" || !native.ValidateUUID(sessionEvent.ID) {
		t.Fatalf("session event = %+v, want type=session and valid 36-char UUID id", sessionEvent)
	}
}

func TestRunCLIMaxTurnsEnv(t *testing.T) {
	cases := []struct {
		name      string
		envVal    string
		wantCode  int
		wantTurns int
	}{
		{name: "positive-limits-turns", envVal: "1", wantCode: native.ExitFailed, wantTurns: 1},
		{name: "zero-uses-default", envVal: "0", wantCode: native.ExitOK, wantTurns: 2},
		{name: "invalid-uses-default", envVal: "not-a-number", wantCode: native.ExitOK, wantTurns: 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			workDir := filepath.Join(dir, "worktree")
			if err := os.MkdirAll(workDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "brief.md"), []byte("hello"), 0o644); err != nil {
				t.Fatal(err)
			}
			sid := "88888888-8888-4888-8888-888888888888"
			if err := os.WriteFile(filepath.Join(dir, "session-id"), []byte(sid+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			var turn int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req native.TurnRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				turn++
				w.Header().Set("Content-Type", "text/event-stream")
				if turn == 1 {
					writeSSEEvent(w, map[string]any{
						"type": "response",
						"response": native.TurnResponse{
							ID:         "msg-1",
							Model:      req.Model,
							StopReason: native.StopToolUse,
							Content: []native.ContentBlock{{
								Type:  native.BlockToolUse,
								ID:    "c1",
								Name:  "write_file",
								Input: json.RawMessage(`{"path":"out.txt","content":"ok\n"}`),
							}},
						},
					})
					return
				}
				writeSSEEvent(w, map[string]any{
					"type": "response",
					"response": native.TurnResponse{
						ID:         "msg-2",
						Model:      req.Model,
						StopReason: native.StopEndTurn,
						Content:    []native.ContentBlock{{Type: native.BlockText, Text: "RESULT: done"}},
					},
				})
			}))
			defer srv.Close()

			t.Setenv("TILLR_NATIVE_MOCK_URL", srv.URL)
			t.Setenv("TILLR_ACCESS", "write")
			t.Setenv("TILLR_SEAT", "build")
			t.Setenv("TILLR_NON_LANDING", "1")
			t.Setenv("YOLO_DURABLE_DIR", filepath.Join(dir, "scratch"))
			t.Setenv("TILLR_MAX_TURNS", tc.envVal)

			var stdout, stderr bytes.Buffer
			code := native.RunCLI([]string{
				"--backend", "native",
				"--model", "mock/m",
				"--brief", filepath.Join(dir, "brief.md"),
				"--target", workDir,
			}, &stdout, &stderr)
			if code != tc.wantCode {
				t.Fatalf("RunCLI exited %d, want %d; stderr:\n%s\nstdout:\n%s", code, tc.wantCode, stderr.String(), stdout.String())
			}
			if turn != tc.wantTurns {
				t.Fatalf("turns = %d, want %d", turn, tc.wantTurns)
			}
		})
	}
}
