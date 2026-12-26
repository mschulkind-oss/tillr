package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseAgyBuildJSONLStream(t *testing.T) {
	work := t.TempDir()
	logPath := filepath.Join(work, "run-agy-build.log")
	raw := `{"event":"init","conversation_id":"conv-123","init":{"model":"gemini-4-hydrogen-medium"}}
{"event":"step_update","step_update":{"step_type":"agent_response","text":"working","usage":{"input_tokens":100,"output_tokens":20,"cache_read_tokens":50,"total_tokens":120}}}
{"event":"result","result":{"conversation_id":"conv-123","status":"SUCCESS","response":"Done.\nRESULT: done\n","duration_seconds":12.5,"num_turns":1,"usage":{"input_tokens":100,"output_tokens":25,"cache_read_tokens":50,"total_tokens":125}}}
`
	if err := os.WriteFile(logPath, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	backend := "agy-build"
	parsed := parseRunLog(logPath, &TraceContext{RunID: "run-agy-build", Backend: &backend}, false)
	if parsed.State != "ok" {
		t.Fatalf("parsed.State = %q (%s), want ok", parsed.State, parsed.Detail)
	}
	if len(parsed.Summary.Models) != 1 || parsed.Summary.Models[0] != "gemini-4-hydrogen-medium" {
		t.Fatalf("Models = %v, want [gemini-4-hydrogen-medium]", parsed.Summary.Models)
	}
	if parsed.Summary.FinalText != "Done.\nRESULT: done\n" {
		t.Fatalf("FinalText = %q", parsed.Summary.FinalText)
	}
	if !parsed.Summary.HasTokens || parsed.Summary.TokensIn != 100 || parsed.Summary.TokensOut != 25 || parsed.Summary.CacheRead != 50 {
		t.Fatalf("tokens = (has=%v, in=%d, out=%d, cacheRead=%d), want (true, 100, 25, 50)", parsed.Summary.HasTokens, parsed.Summary.TokensIn, parsed.Summary.TokensOut, parsed.Summary.CacheRead)
	}
}
