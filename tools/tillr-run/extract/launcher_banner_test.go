package extract

import (
	"bytes"
	"strings"
	"testing"
)

func TestRecordsIgnoresTillrRunLauncherStatusBanner(t *testing.T) {
	for _, state := range []string{"reused", "built"} {
		t.Run(state, func(t *testing.T) {
			stream := strings.Join([]string{
				`tillr-run: tree=/home/agent/.local/share/tillr hash=49f2a235abcd ` + state,
				`{"type":"system","subtype":"init","session_id":"sess-1","model":"claude-sonnet-4-5-20250929"}`,
				`{"type":"assistant","message":{"id":"msg_1","model":"claude-sonnet-4-5-20250929","role":"assistant","usage":{"input_tokens":100,"output_tokens":20,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"content":[{"type":"text","text":"RESULT: done"}]}}`,
				`{"type":"result","subtype":"success","is_error":false,"num_turns":1,"total_cost_usd":0.01,"usage":{"input_tokens":100,"output_tokens":20,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"result":"RESULT: done","session_id":"sess-1"}`,
			}, "\n")

			records, unparseable := Records(stream)
			if unparseable != 0 {
				t.Fatalf("Records unparseable = %d, want 0", unparseable)
			}
			if len(records) != 3 {
				t.Fatalf("len(Records) = %d, want 3", len(records))
			}

			res := ClaudeDialect(stream)
			if res.Unparseable != 0 {
				t.Fatalf("ClaudeDialect.Unparseable = %d, want 0", res.Unparseable)
			}
			if res.Events != 3 {
				t.Fatalf("ClaudeDialect.Events = %d, want 3", res.Events)
			}

			var out, errBuf bytes.Buffer
			code := RunCLI([]string{"--dialect", "claude", "--backend", "claude-build", "--effort", "medium"}, strings.NewReader(stream), &out, &errBuf)
			if code != ExitDone {
				t.Fatalf("RunCLI exit = %d, want %d; stderr=%s", code, ExitDone, errBuf.String())
			}
			if !strings.Contains(out.String(), "unparseable lines: 0\n") {
				t.Fatalf("report missing unparseable lines: 0:\n%s", out.String())
			}
		})
	}
}

func TestRecordsStillCountsGenuineCorruptionAfterLauncherBanner(t *testing.T) {
	stream := strings.Join([]string{
		`tillr-run: tree=/home/agent/.local/share/tillr hash=49f2a235abcd reused`,
		`tillr-run: error: genuine failure`,
		`{truncated json`,
		`{"type":"system","subtype":"init","session_id":"sess-1","model":"claude-sonnet-4-5-20250929"}`,
	}, "\n")

	records, unparseable := Records(stream)
	if unparseable != 2 {
		t.Fatalf("Records unparseable = %d, want 2", unparseable)
	}
	if len(records) != 1 {
		t.Fatalf("len(Records) = %d, want 1", len(records))
	}
}
