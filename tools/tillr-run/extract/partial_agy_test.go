package extract_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/extract"
)

func TestPartialTokenSumsLabeledPartial(t *testing.T) {
	t.Run("pi partial counters", func(t *testing.T) {
		stream := `{"type":"turn_end","message":{"usage":{"input":10,"output":5}}}` + "\n" +
			`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"RESULT: done\n"}]}}` + "\n"
		res := extract.PiDialect(stream, false)
		if res.Tokens == nil || *res.Tokens != 15 || !res.PartialTokens {
			t.Fatalf("PiDialect = tokens:%v partial:%v, want 15 partial:true", res.Tokens, res.PartialTokens)
		}
		report, _ := extract.Render(extract.RenderInput{
			Backend:       "pi",
			Tokens:        res.Tokens,
			PartialTokens: res.PartialTokens,
			Text:          res.Text,
		})
		if !strings.Contains(report, "tokens: 15 (partial)\n") {
			t.Fatalf("report missing partial label:\n%s", report)
		}
	})

	t.Run("claude partial counters", func(t *testing.T) {
		stream := `{"type":"result","result":"RESULT: done\n","usage":{"input_tokens":7,"output_tokens":3}}` + "\n"
		res := extract.ClaudeDialect(stream)
		if res.Tokens == nil || *res.Tokens != 10 || !res.PartialTokens {
			t.Fatalf("ClaudeDialect = tokens:%v partial:%v, want 10 partial:true", res.Tokens, res.PartialTokens)
		}
	})

	t.Run("muse partial counters", func(t *testing.T) {
		stream := `{"payload_type":"run.output.delta","payload":{"text":"RESULT: done\n"}}` + "\n" +
			`{"payload_type":"run.usage","payload":{"models":[{"model":"m","input_tokens":8,"output_tokens":4}]}}` + "\n"
		res := extract.MuseDialect(stream)
		if res.Tokens == nil || *res.Tokens != 12 || !res.PartialTokens {
			t.Fatalf("MuseDialect = tokens:%v partial:%v, want 12 partial:true", res.Tokens, res.PartialTokens)
		}
	})

	t.Run("agy partial counters", func(t *testing.T) {
		stream := `{"response":"RESULT: done\n","usage":{"input_tokens":4,"output_tokens":6}}`
		var stderr bytes.Buffer
		res := extract.AgyDialect(stream, &stderr)
		if res.Tokens == nil || *res.Tokens != 10 || !res.PartialTokens {
			t.Fatalf("AgyDialect = tokens:%v partial:%v, want 10 partial:true", res.Tokens, res.PartialTokens)
		}
	})

	t.Run("complete counters not labeled partial", func(t *testing.T) {
		stream := `{"type":"result","result":"RESULT: done\n","usage":{"input_tokens":7,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":3}}` + "\n"
		res := extract.ClaudeDialect(stream)
		if res.Tokens == nil || *res.Tokens != 10 || res.PartialTokens {
			t.Fatalf("ClaudeDialect = tokens:%v partial:%v, want 10 partial:false", res.Tokens, res.PartialTokens)
		}
	})
}

func TestAgyDialectAccountsForMultiEnvelopeResumeStreams(t *testing.T) {
	streams := []string{
		`{"response":"old response","conversation_id":"old-session","usage":{"input_tokens":1,"output_tokens":2}}` + "\n" + `{
  "response": "middle response",
  "usage": {"thinking_tokens": 3}
}` + "\n" + `{"response":"RESULT: done\n","conversation_id":"resumed-session","usage":{"cache_read_tokens":4}}`,
		`{
  "response": "old response",
  "conversation_id": "old-session",
  "usage": {"input_tokens": 1}
}` + "\n" + `{"response":"middle response","usage":{"output_tokens":2,"thinking_tokens":3}}` + "\n" + `{
  "response": "RESULT: done\n",
  "conversation_id": "resumed-session",
  "usage": {"cache_read_tokens": 4}
}`,
	}
	for i, stream := range streams {
		t.Run(fmt.Sprintf("stream-%d", i), func(t *testing.T) {
			got := extract.AgyDialect(stream, &bytes.Buffer{})
			if got.Unparseable != 0 || got.Events != 3 || got.Text != "RESULT: done\n" || got.Session != "resumed-session" {
				t.Fatalf("AgyDialect = %+v, want 3 envelopes and latest response/session", got)
			}
			if got.Tokens == nil || *got.Tokens != 10 || got.PartialTokens {
				t.Fatalf("tokens = %v partial=%v, want aggregate 10 with complete counters", got.Tokens, got.PartialTokens)
			}
		})
	}
}

const agyRestartNotice = "\nThe session was interrupted by a restart. Preserve existing work and continue the same attempt.\n"

func TestAgyDialectReadsEnvelopesAcrossRestartNotice(t *testing.T) {
	const resumed = `{
  "status": "SUCCESS",
  "response": "Completed after pause.\nRESULT: done\n",
  "conversation_id": "resumed-session",
  "usage": {"input_tokens": 4, "output_tokens": 3, "thinking_tokens": 0, "cache_read_tokens": 0}
}`
	for _, tc := range []struct {
		name   string
		prior  string
		events int
		tokens int64
	}{
		{name: "interrupted before first envelope", events: 1, tokens: 7},
		{name: "interrupted after an envelope", prior: `{"response":"Earlier output","usage":{"input_tokens":2}}` + "\n", events: 2, tokens: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := tc.prior + agyRestartNotice + resumed + "\n"
			got := extract.AgyDialect(stream, &bytes.Buffer{})
			if got.Unparseable != 0 || got.Events != tc.events || got.Text != "Completed after pause.\nRESULT: done\n" || got.Session != "resumed-session" {
				t.Fatalf("AgyDialect = %+v, want the resumed response and session across %d envelope(s)", got, tc.events)
			}
			if got.Tokens == nil || *got.Tokens != tc.tokens || got.PartialTokens {
				t.Fatalf("AgyDialect = %+v, want %d tokens with complete counters", got, tc.tokens)
			}
		})
	}
}

func TestAgyDialectRejectsMalformedMultiLineResumedEnvelope(t *testing.T) {
	for _, stream := range []string{
		`{"response":"valid"}` + "\n" + `{"response":`,
		`{"response":"valid"}` + "\nwarning",
		"{" + agyRestartNotice + `"response":"invalid"}`,
		`{"response":"stale"}` + agyRestartNotice,
	} {
		got := extract.AgyDialect(stream, &bytes.Buffer{})
		if got.Unparseable == 0 || got.Events != 0 {
			t.Fatalf("AgyDialect(%q) = %+v, want rejected stream", stream, got)
		}
	}
}

func TestAgyIncompleteOnNoisyOutputOrDeniedActions(t *testing.T) {
	t.Run("noisy output rejected by agyEnvelope", func(t *testing.T) {
		noisy := "warning: debug line\n" + `{"response":"RESULT: done\n","usage":{"input_tokens":1,"output_tokens":1,"thinking_tokens":0,"cache_read_tokens":0}}` + "\n"
		var stdout, stderr bytes.Buffer
		code := extract.RunCLI([]string{"-dialect", "agy"}, strings.NewReader(noisy), &stdout, &stderr)
		if code != extract.ExitIncomplete {
			t.Fatalf("RunCLI exit = %d, want %d (stderr=%s)", code, extract.ExitIncomplete, stderr.String())
		}
	})

	t.Run("auto-denied actions mark report incomplete", func(t *testing.T) {
		denied := `{"response":"RESULT: done\n","denied_actions":["write_file"],"usage":{"input_tokens":1,"output_tokens":1,"thinking_tokens":0,"cache_read_tokens":0}}`
		var stdout, stderr bytes.Buffer
		code := extract.RunCLI([]string{"-dialect", "agy"}, strings.NewReader(denied), &stdout, &stderr)
		if code != extract.ExitIncomplete {
			t.Fatalf("RunCLI exit = %d, want %d (stderr=%s)", code, extract.ExitIncomplete, stderr.String())
		}
		if !strings.Contains(stderr.String(), "INCOMPLETE") || !strings.Contains(stderr.String(), "write_file") {
			t.Fatalf("stderr = %q, want INCOMPLETE and write_file", stderr.String())
		}
	})
}

func TestAgyDialectParsesStreamJSON(t *testing.T) {
	t.Run("complete stream-json does not double count step_update usage", func(t *testing.T) {
		stream := strings.Join([]string{
			`{"event":"init","conversation_id":"conv-stream-1"}`,
			`{"event":"step_update","step_update":{"conversation_id":"conv-stream-1","step_index":1,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":10,"output_tokens":5,"thinking_tokens":2,"cache_read_tokens":3}}}`,
			`{"event":"step_update","step_update":{"conversation_id":"conv-stream-1","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"run_command"}}`,
			`{"event":"result","result":{"conversation_id":"conv-stream-1","status":"SUCCESS","response":"Done.\nRESULT: done\n","usage":{"input_tokens":10,"output_tokens":5,"thinking_tokens":2,"cache_read_tokens":3}}}`,
		}, "\n") + "\n"
		res := extract.AgyDialect(stream, &bytes.Buffer{})
		if res.Unparseable != 0 || res.Events != 4 || res.Session != "conv-stream-1" {
			t.Fatalf("AgyDialect = %+v, want Events=4 Session=conv-stream-1 Unparseable=0", res)
		}
		if res.Tokens == nil || *res.Tokens != 20 || res.PartialTokens {
			t.Fatalf("Tokens = %v partial=%v, want 20 partial=false", res.Tokens, res.PartialTokens)
		}
		if res.IncompleteReason != "" || !strings.Contains(res.Text, "RESULT: done") {
			t.Fatalf("unexpected text/incomplete: %+v", res)
		}
	})

	t.Run("truncated mid-stream preserves session and marks incomplete without unparseable", func(t *testing.T) {
		stream := strings.Join([]string{
			`{"event":"init","conversation_id":"conv-trunc-1"}`,
			`{"event":"step_update","step_update":{"conversation_id":"conv-trunc-1","step_index":1,"state":"ACTIVE","step_type":"tool","tool_name":"view_file"}}`,
		}, "\n") + "\n"
		res := extract.AgyDialect(stream, &bytes.Buffer{})
		if res.Unparseable != 0 || res.Events != 2 || res.Session != "conv-trunc-1" {
			t.Fatalf("AgyDialect = %+v, want Events=2 Session=conv-trunc-1 Unparseable=0", res)
		}
		if !strings.Contains(res.IncompleteReason, "result") {
			t.Fatalf("IncompleteReason = %q, want mention of missing result", res.IncompleteReason)
		}
	})
}
