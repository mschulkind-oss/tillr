package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// blockingWaitLimit bounds every wait in these tests; it is long enough that a slow CI
// host never trips it, and a wedged server still fails the test rather than hanging it.
const blockingWaitLimit = 5 * time.Minute

type blockingMCPSession struct {
	t       *testing.T
	reqW    *io.PipeWriter
	replies chan map[string]any
	errCh   chan error
}

// startBlockingMCPSession runs serveMCPWith over pipes so a test can send tools/call lines
// and read each reply while the server is still blocked on an ending call.
func startBlockingMCPSession(t *testing.T, ctx context.Context, opts mcpServerOptions) *blockingMCPSession {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	reqR, reqW := io.Pipe()
	respR, respW := io.Pipe()
	s := &blockingMCPSession{t: t, reqW: reqW, replies: make(chan map[string]any, 8), errCh: make(chan error, 1)}
	go func() {
		scanner := bufio.NewScanner(respR)
		for scanner.Scan() {
			var reply map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &reply); err == nil {
				s.replies <- reply
			}
		}
	}()
	go func() {
		s.errCh <- serveMCPWith(ctx, opts, reqR, respW)
		_ = respW.Close()
	}()
	t.Cleanup(func() {
		cancel()
		_ = reqW.Close()
	})
	return s
}

func (s *blockingMCPSession) call(id int, name string, args map[string]any, toolUseID string) {
	s.t.Helper()
	params := map[string]any{"name": name, "arguments": args}
	if toolUseID != "" {
		params["_meta"] = map[string]any{"claudecode/toolUseId": toolUseID}
	}
	line, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": params})
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := s.reqW.Write(append(line, '\n')); err != nil {
		s.t.Fatalf("write tools/call %s: %v", name, err)
	}
}

func (s *blockingMCPSession) reply() map[string]any {
	s.t.Helper()
	select {
	case reply := <-s.replies:
		return reply
	case <-time.After(blockingWaitLimit):
		s.t.Fatal("timed out waiting for an MCP tools/call reply")
	}
	return nil
}

// toolResult extracts isError and the first text block from a tools/call reply.
func toolResult(t *testing.T, reply map[string]any) (bool, string) {
	t.Helper()
	result, _ := reply["result"].(map[string]any)
	if result == nil {
		t.Fatalf("reply has no result: %v", reply)
	}
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("reply has no content: %v", reply)
	}
	first, _ := content[0].(map[string]any)
	text, _ := first["text"].(string)
	isError, _ := result["isError"].(bool)
	return isError, text
}

// waitForOffer polls until landing-offer.json names callID and returns it; an empty callID
// accepts any offer with a call_id.
func waitForOffer(t *testing.T, durable, callID string) map[string]any {
	t.Helper()
	deadline := time.NewTimer(blockingWaitLimit)
	defer deadline.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		raw, err := os.ReadFile(filepath.Join(durable, LandingOfferFile))
		if err == nil {
			var offer map[string]any
			if json.Unmarshal(raw, &offer) == nil && strField(offer, "call_id") != "" && (callID == "" || strField(offer, "call_id") == callID) {
				return offer
			}
		}
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for landing-offer.json with call_id %q", callID)
		case <-ticker.C:
		}
	}
}

func TestBlockingEndingToolsUnblockOnAnswerOrSettlement(t *testing.T) {
	cases := []struct {
		name          string
		tool          string
		args          map[string]any
		allowNoChange bool
		commit        bool
		// answer is the landing-answer.json body; nil writes landing-settled.json instead.
		answer   map[string]any
		wantErr  bool
		wantText string
	}{
		{name: "land refusal", tool: "land", args: map[string]any{}, commit: true,
			answer: map[string]any{"text": "Refused: fix it."}, wantErr: true, wantText: "Refused: fix it."},
		{name: "land settled", tool: "land", args: map[string]any{}, commit: true,
			wantErr: false, wantText: "Landing settled."},
		{name: "obstacle refusal", tool: "obstacle", args: map[string]any{"kind": "access", "missing": "token", "evidence": "no credential"},
			answer: map[string]any{"text": "Obstacle refused."}, wantErr: true, wantText: "Obstacle refused."},
		{name: "obstacle settled", tool: "obstacle", args: map[string]any{"kind": "access", "missing": "token", "evidence": "no credential"},
			wantErr: false, wantText: "Landing settled."},
		{name: "no_change refusal", tool: "no_change", args: map[string]any{"cause": "c", "evidence": "e", "why_no_change": "w"}, allowNoChange: true,
			answer: map[string]any{"text": "No change refused."}, wantErr: true, wantText: "No change refused."},
		{name: "no_change settled", tool: "no_change", args: map[string]any{"cause": "c", "evidence": "e", "why_no_change": "w"}, allowNoChange: true,
			wantErr: false, wantText: "Landing settled."},
		{name: "surface_work surfaced", tool: "surface_work", args: map[string]any{"mode": "continue", "title": "Other bug", "words": "details"},
			answer: map[string]any{"kind": "surfaced", "text": "Surfaced."}, wantErr: false, wantText: "Surfaced."},
		{name: "surface_work refusal", tool: "surface_work", args: map[string]any{"mode": "continue", "title": "Other bug", "words": "details"},
			answer: map[string]any{"text": "Surface refused."}, wantErr: true, wantText: "Surface refused."},
		{name: "surface_work settled", tool: "surface_work", args: map[string]any{"mode": "continue", "title": "Other bug", "words": "details"},
			wantErr: false, wantText: "Landing settled."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newLandingFixture(t)
			if tc.commit {
				f.commit("2")
			}
			t.Chdir(f.repo)
			s := startBlockingMCPSession(t, context.Background(), mcpServerOptions{
				durable: f.durable, base: f.base, allowNoChange: tc.allowNoChange, blocking: true,
			})
			const callID = "toolu_blocking_1"
			s.call(1, tc.tool, tc.args, callID)
			offer := waitForOffer(t, f.durable, callID)
			// A land offer is the commit record; the other ending tools name themselves in "tool".
			if tc.tool == "land" {
				if strField(offer, "commit") == "" {
					t.Fatalf("land offer has no commit: %v", offer)
				}
			} else if got := strField(offer, "tool"); got != tc.tool {
				t.Fatalf("offer tool = %q, want %q", got, tc.tool)
			}
			if tc.answer != nil {
				record := map[string]any{"call_id": callID}
				for k, v := range tc.answer {
					record[k] = v
				}
				writeBlockingTestRecord(t, f.durable, LandingAnswerFile, record)
			} else {
				writeBlockingTestRecord(t, f.durable, LandingSettledFile, map[string]any{"call_id": callID})
			}
			isError, text := toolResult(t, s.reply())
			if isError != tc.wantErr || text != tc.wantText {
				t.Fatalf("result = (isError %v, %q), want (isError %v, %q)", isError, text, tc.wantErr, tc.wantText)
			}
		})
	}
}

func TestBlockingSequentialOffersRefusedThenSettledInOneSession(t *testing.T) {
	f := newLandingFixture(t)
	f.commit("2")
	t.Chdir(f.repo)
	s := startBlockingMCPSession(t, context.Background(), mcpServerOptions{durable: f.durable, base: f.base, blocking: true})

	s.call(1, "land", map[string]any{}, "C1")
	waitForOffer(t, f.durable, "C1")
	writeBlockingTestRecord(t, f.durable, LandingAnswerFile, map[string]any{"call_id": "C1", "text": "Refused C1."})
	isError, text := toolResult(t, s.reply())
	if !isError || text != "Refused C1." {
		t.Fatalf("C1 result = (isError %v, %q), want refusal", isError, text)
	}

	// C2 must not be released by the stale C1 answer still on disk.
	s.call(2, "land", map[string]any{}, "C2")
	waitForOffer(t, f.durable, "C2")
	writeBlockingTestRecord(t, f.durable, LandingSettledFile, map[string]any{"call_id": "C2"})
	isError, text = toolResult(t, s.reply())
	if isError || text != "Landing settled." {
		t.Fatalf("C2 result = (isError %v, %q), want settled", isError, text)
	}
}

func TestBlockingSurfaceWorkRecordsCallAndEnforcesPerRunCap(t *testing.T) {
	f := newLandingFixture(t)
	t.Chdir(f.repo)
	s := startBlockingMCPSession(t, context.Background(), mcpServerOptions{durable: f.durable, base: f.base, blocking: true})
	surfaceArgs := map[string]any{"mode": "continue", "title": "Other bug", "words": "details"}

	// A surface_work offer records its call in surface-work-calls.json before the drain answers.
	s.call(1, "surface_work", surfaceArgs, "C-sw-1")
	waitForOffer(t, f.durable, "C-sw-1")
	raw, err := os.ReadFile(filepath.Join(f.durable, surfaceWorkCallsFile))
	if err != nil {
		t.Fatalf("surface-work-calls.json not written: %v", err)
	}
	var calls []string
	if err := json.Unmarshal(raw, &calls); err != nil || !slices.Contains(calls, "C-sw-1") {
		t.Fatalf("surface-work-calls.json = %q (err %v), want call C-sw-1 recorded", raw, err)
	}
	writeBlockingTestRecord(t, f.durable, LandingAnswerFile, map[string]any{"call_id": "C-sw-1", "kind": "surfaced", "text": "Surfaced."})
	isError, text := toolResult(t, s.reply())
	if isError || text != "Surfaced." {
		t.Fatalf("surfaced result = (isError %v, %q), want (false, Surfaced.)", isError, text)
	}

	// Once MaxOutsideWorkPerCall calls are recorded, a new surface_work call is refused locally with no offer.
	full := make([]string, MaxOutsideWorkPerCall)
	for i := range full {
		full[i] = "prev-call-" + string(rune('a'+i))
	}
	rawFull, _ := json.Marshal(full)
	if err := os.WriteFile(filepath.Join(f.durable, surfaceWorkCallsFile), rawFull, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.durable, LandingOfferFile)); err != nil {
		t.Fatal(err)
	}
	s.call(2, "surface_work", surfaceArgs, "C-sw-17")
	isError, text = toolResult(t, s.reply())
	if !isError || !strings.Contains(text, "at most 16 times") {
		t.Fatalf("17th surface_work = (isError %v, %q), want at most 16 times refusal", isError, text)
	}
	if _, err := os.Stat(filepath.Join(f.durable, LandingOfferFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("capped surface_work must not write landing-offer.json, stat err = %v", err)
	}
}

func TestBlockingEndingToolPublishesNoOfferForLocalRefusal(t *testing.T) {
	f := newLandingFixture(t)
	t.Chdir(f.repo)
	s := startBlockingMCPSession(t, context.Background(), mcpServerOptions{durable: f.durable, base: f.base, blocking: true})

	// HEAD is still the base, so land has no commit to offer.
	s.call(1, "land", map[string]any{}, "C-local")
	isError, text := toolResult(t, s.reply())
	if !isError || !strings.Contains(text, "no commit to offer") {
		t.Fatalf("local refusal = (isError %v, %q), want no-commit refusal", isError, text)
	}
	if _, err := os.Stat(filepath.Join(f.durable, LandingOfferFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("local refusal must not write landing-offer.json, stat err = %v", err)
	}
}

func TestBlockingEndingToolGeneratesCallIDWithoutToolUseID(t *testing.T) {
	f := newLandingFixture(t)
	f.commit("2")
	t.Chdir(f.repo)
	s := startBlockingMCPSession(t, context.Background(), mcpServerOptions{durable: f.durable, base: f.base, blocking: true})

	s.call(1, "land", map[string]any{}, "")
	callID := strField(waitForOffer(t, f.durable, ""), "call_id")
	if !strings.HasPrefix(callID, "mcp-blocking-") {
		t.Fatalf("generated call_id = %q, want mcp-blocking- prefix", callID)
	}
	writeBlockingTestRecord(t, f.durable, LandingSettledFile, map[string]any{"call_id": callID})
	isError, text := toolResult(t, s.reply())
	if isError || text != "Landing settled." {
		t.Fatalf("result = (isError %v, %q), want settled", isError, text)
	}
}

func TestBlockingCancellationReturnsWithoutLeakingGoroutines(t *testing.T) {
	f := newLandingFixture(t)
	f.commit("2")
	t.Chdir(f.repo)
	baseline := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reqR, reqW := io.Pipe()
	respR, respW := io.Pipe()
	go func() { _, _ = io.Copy(io.Discard, respR) }()
	errCh := make(chan error, 1)
	go func() {
		errCh <- serveMCPWith(ctx, mcpServerOptions{durable: f.durable, base: f.base, blocking: true}, reqR, respW)
		_ = respW.Close()
	}()
	line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "land", "arguments": map[string]any{}, "_meta": map[string]any{"claudecode/toolUseId": "C-cancel"}}})
	if _, err := reqW.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	waitForOffer(t, f.durable, "C-cancel")

	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("serveMCPWith error = %v, want context.Canceled", err)
		}
	case <-time.After(blockingWaitLimit):
		t.Fatal("serveMCPWith did not return after ctx cancellation")
	}
	_ = reqW.Close()

	deadline := time.NewTimer(blockingWaitLimit)
	defer deadline.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for runtime.NumGoroutine() > baseline {
		select {
		case <-deadline.C:
			t.Fatalf("goroutines = %d after cancellation, want at most baseline %d", runtime.NumGoroutine(), baseline)
		case <-ticker.C:
		}
	}
}

func TestNonBlockingEndingCallKeepsExistingBehavior(t *testing.T) {
	f := newLandingFixture(t)
	f.commit("2")
	t.Chdir(f.repo)
	line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "land", "arguments": map[string]any{}, "_meta": map[string]any{"claudecode/toolUseId": "C-plain"}}})
	var out strings.Builder
	if err := serveMCP(f.durable, false, strings.NewReader(string(line)+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	var reply map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out.String())), &reply); err != nil {
		t.Fatalf("reply %q: %v", out.String(), err)
	}
	isError, text := toolResult(t, reply)
	if !isError || !strings.Contains(text, "This call was not parked") {
		t.Fatalf("non-blocking result = (isError %v, %q), want the existing not-parked refusal", isError, text)
	}
	if _, err := os.Stat(filepath.Join(f.durable, LandingOfferFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("non-blocking server must not write landing-offer.json, stat err = %v", err)
	}
}
