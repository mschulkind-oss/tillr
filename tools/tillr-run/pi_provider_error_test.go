package main_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	runner "github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// fakeStreamPi replays FAKE_STREAM and exits with FAKE_EXIT, the way pi does when its
// provider refuses a request and it has nothing else to say: it still exits 0.
const fakeStreamPi = `#!/usr/bin/env python3
import os, sys
sys.stdin.read()
with open(os.environ["FAKE_STREAM"], "rb") as f:
    os.write(1, f.read())
sys.exit(int(os.environ.get("FAKE_EXIT", "0")))
`

const providerRefusal = "github-copilot API error (400): {\"error\":{\"message\":\"This model is compatible only with 24h extended prompt caching\",\"code\":\"invalid_request_body\"}}"

func assistantTurn(kind, stop, errText, text string) string {
	msg := map[string]any{"role": "assistant", "stopReason": stop, "content": []any{}, "usage": map[string]any{"totalTokens": 0}}
	if errText != "" {
		msg["errorMessage"] = errText
	}
	if text != "" {
		msg["content"] = []any{map[string]any{"type": "text", "text": text}}
	}
	b, _ := json.Marshal(map[string]any{"type": kind, "message": msg})
	return string(b) + "\n"
}

// runFakePi runs the real Pi adapter against a fake Pi that replays the stream.
func runFakePi(t *testing.T, stream string, processExit int) (runner.Record, int) {
	t.Helper()
	dir := scratch(t, "pi-provider-error")
	root := filepath.Join(dir, "lanes")
	lane := filepath.Join(root, "lane")
	worktree := filepath.Join(lane, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brief.md"), []byte(filledBrief(t, worktree)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "session-id"), []byte("12345678-1234-1234-1234-123456789abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(dir, "bin")
	writeExecutable(t, filepath.Join(binDir, "pi"), fakeStreamPi)
	streamPath := filepath.Join(dir, "stream.jsonl")
	if err := os.WriteFile(streamPath, []byte(stream), 0o644); err != nil {
		t.Fatal(err)
	}
	ensureTillrRunBin(t)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_STREAM", streamPath)
	t.Setenv("FAKE_EXIT", strconv.Itoa(processExit))
	t.Setenv("TILLR_RESUME_PROMPT_FILE", "")
	t.Setenv("TILLR_SESSION_MODE", "new")
	t.Setenv("TILLR_TRACE_DIR", filepath.Join(dir, "trace"))
	s, err := store.InitFixture(context.Background(), filepath.Join(dir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	adapter, _ := filepath.Abs("backends/pi/run-pi")
	backends, _ := filepath.Abs("backends")
	req := runner.Request{RunID: "run", LaneID: "lane", Backend: "pi", WorkingDir: "worktree", Command: []string{adapter, "--backend", "pi", "--model", "fixture", "--effort", "low"}}
	opts := runner.ExecOptions{LaneRoot: root, BackendsDir: backends, Now: time.Now()}
	env, err := runner.Exec(context.Background(), s, req, opts)
	if err != nil {
		t.Fatal(err)
	}
	var rec runner.Record
	if err := json.Unmarshal(env.Payload, &rec); err != nil {
		t.Fatal(err)
	}
	var status runner.Record
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		got, found, err := runner.StatusRecord(r, "run")
		if err != nil || !found {
			t.Fatalf("status: found=%v err=%v", found, err)
		}
		var body struct {
			Run runner.Record `json:"run"`
		}
		if err := json.Unmarshal(got.Payload, &body); err != nil {
			return err
		}
		status = body.Run
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if status.EndCause != rec.EndCause || status.ProviderError != rec.ProviderError ||
		status.ExitCode == nil || rec.ExitCode == nil || *status.ExitCode != *rec.ExitCode {
		t.Fatalf("status classification differs from terminal record: status %+v, terminal %+v", status, rec)
	}
	code := -1
	if rec.ExitCode != nil {
		code = *rec.ExitCode
	}
	return rec, code
}

func TestPiTerminalAssistantExit(t *testing.T) {
	errorTurn := assistantTurn("message_end", "error", providerRefusal, "")
	stopTurn := assistantTurn("message_end", "stop", "", "All done.\n\nRESULT: done")
	terminalError := `{"type":"agent_end","messages":[{"role":"assistant","stopReason":"error","errorMessage":` + strconv.Quote(providerRefusal) + `}]}`
	for _, tc := range []struct {
		name, stream, wantCause, wantProviderError string
		processExit, wantExit                      int
	}{
		{"provider refusal", errorTurn + terminalError + "\n", runner.EndProviderError, providerRefusal, 0, 1},
		{"provider refusal at EOF", terminalError, runner.EndProviderError, providerRefusal, 0, 1},
		{"provider refusal after parked event", "{\"type\":\"parked\"}\n" + errorTurn, runner.EndProviderError, providerRefusal, 0, 1},
		{"provider refusal with loop marker", `{"type":"loop_detected","shape":"no-tool"}` + "\n" + errorTurn, runner.EndProviderError, providerRefusal, 0, 1},
		{"assistant snapshot without a stop reason", errorTurn + `{"type":"agent_end","messages":[{"role":"assistant"}]}` + "\n", runner.EndProviderError, providerRefusal, 0, 1},
		{"ordinary stop", stopTurn, runner.EndNormalExit, "", 0, 0},
		{"recovered provider refusal", errorTurn + stopTurn, runner.EndNormalExit, "", 0, 0},
		{"thrown error", "{\"type\":\"error\",\"message\":\"harness failed\"}\n", runner.EndNormalExit, "", 2, 2},
		{"provider refusal with nonzero exit", errorTurn, runner.EndProviderError, providerRefusal, 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, code := runFakePi(t, "{\"type\":\"agent_start\"}\n"+tc.stream, tc.processExit)
			if rec.State != runner.StateExited || rec.EndCause != tc.wantCause || rec.ProviderError != tc.wantProviderError || code != tc.wantExit {
				t.Fatalf("record = %s/%s/%q/exit %d, want exited/%s/%q/exit %d", rec.State, rec.EndCause, rec.ProviderError, code, tc.wantCause, tc.wantProviderError, tc.wantExit)
			}
		})
	}
}

// An auto_retry_end that gave up names the provider's final error when no turn carries one.
func TestPiAutoRetryGiveUpIsAProviderError(t *testing.T) {
	stream := `{"type":"agent_start"}` + "\n" +
		`{"type":"auto_retry_end","success":false,"attempt":3,"finalError":"503 overloaded"}` + "\n"
	rec, code := runFakePi(t, stream, 0)
	if rec.EndCause != runner.EndProviderError || rec.ProviderError != "503 overloaded" || code != 1 {
		t.Fatalf("record = %s/%q/exit %d, want provider-error/503 overloaded/exit 1", rec.EndCause, rec.ProviderError, code)
	}
}
