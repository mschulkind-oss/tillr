package main

import "testing"

func TestParseBacktestStreamJSONAGYAndClaude(t *testing.T) {
	agyRaw := []byte(`{"event":"step_update","data":"ignored"}
{"event":"result","result":{"conversation_id":"119fbcd7-d382-4bb3-ab44-b01dc8efc73a","status":"SUCCESS","response":"Classified delivery.\n\nRESULT: done\n","duration_seconds":31.26,"num_turns":1,"usage":{"input_tokens":31663,"output_tokens":2241,"thinking_tokens":1075,"cache_read_tokens":70662,"total_tokens":33904}}}
`)
	got := parseBacktestStreamJSON(agyRaw)
	if got.Verdict != "PASS" {
		t.Fatalf("AGY Verdict = %q, want PASS (error=%q)", got.Verdict, got.Error)
	}
	if got.Tokens != 33904 {
		t.Fatalf("AGY Tokens = %d, want 33904", got.Tokens)
	}
	if got.Error != "" {
		t.Fatalf("AGY Error = %q, want empty", got.Error)
	}

	claudeRaw := []byte(`{"type":"result","result":"Checked.\n\nRESULT: done\n","is_error":false,"total_cost_usd":0.12,"usage":{"input_tokens":100,"output_tokens":50}}
`)
	cgot := parseBacktestStreamJSON(claudeRaw)
	if cgot.Verdict != "PASS" || cgot.CostUSD != 0.12 || cgot.Tokens != 150 {
		t.Fatalf("Claude parsed = %+v", cgot)
	}
}
