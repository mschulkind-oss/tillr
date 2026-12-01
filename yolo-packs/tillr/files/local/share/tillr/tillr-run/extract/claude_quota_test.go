package extract

import (
	"math"
	"strings"
	"testing"
)

func TestClaudeDialectQuotaPausePreservesTurnCostAndAddsContinuation(t *testing.T) {
	// Turn 1 on claude-sonnet-4-5-20250929:
	// 100_000 input ($0.33) + 10_000 output ($0.165) = $0.495.
	seg1NoResult := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"sess-1","model":"claude-sonnet-4-5-20250929"}`,
		`{"type":"assistant","message":{"id":"msg_1","model":"claude-sonnet-4-5-20250929","role":"assistant","usage":{"input_tokens":100000,"output_tokens":10000,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"content":[{"type":"text","text":"step 1"}]}}`,
		`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","utilization":1.0,"resetsAt":1795128600}}`,
		`{"type":"assistant","message":{"id":"msg_err","model":"<synthetic>","role":"assistant","usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"content":[{"type":"text","text":"You've hit your 5-hour limit"}]}}`,
	}, "\n")

	res1 := ClaudeDialect(seg1NoResult)
	if res1.Tokens == nil || *res1.Tokens != 110000 {
		t.Fatalf("no-result tokens = %v, want 110000", res1.Tokens)
	}
	if res1.Cost == nil || math.Abs(*res1.Cost-0.495) > 1e-9 {
		t.Fatalf("no-result cost = %v, want 0.495", res1.Cost)
	}
	if res1.Window == nil || res1.Window.Status != "rejected" {
		t.Fatalf("no-result window = %+v, want rejected", res1.Window)
	}

	// Same segment when Claude also emits an error result with zeroed usage/cost.
	seg1ErrResult := seg1NoResult + "\n" + `{"type":"result","subtype":"success","is_error":true,"num_turns":2,"total_cost_usd":0,"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"api_error_status":429,"api_error":"usage_limit_reached","session_id":"sess-1"}`
	resErr := ClaudeDialect(seg1ErrResult)
	if resErr.Tokens == nil || *resErr.Tokens != 110000 {
		t.Fatalf("error-result tokens = %v, want 110000", resErr.Tokens)
	}
	if resErr.Cost == nil || math.Abs(*resErr.Cost-0.495) > 1e-9 {
		t.Fatalf("error-result cost = %v, want 0.495", resErr.Cost)
	}

	// Continued segment appended to the same log adds to segment 1 rather than replacing it.
	seg2 := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"sess-1","model":"claude-sonnet-4-5-20250929"}`,
		`{"type":"assistant","message":{"id":"msg_2","model":"claude-sonnet-4-5-20250929","role":"assistant","usage":{"input_tokens":50000,"output_tokens":5000,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"content":[{"type":"text","text":"RESULT: done"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"num_turns":1,"total_cost_usd":0.2475,"usage":{"input_tokens":50000,"output_tokens":5000,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"result":"RESULT: done","session_id":"sess-1"}`,
	}, "\n")

	combined := ClaudeDialect(seg1ErrResult + "\n" + seg2)
	if combined.Tokens == nil || *combined.Tokens != 165000 {
		t.Fatalf("combined tokens = %v, want 165000", combined.Tokens)
	}
	if combined.Cost == nil || math.Abs(*combined.Cost-0.7425) > 1e-9 {
		t.Fatalf("combined cost = %v, want 0.7425", combined.Cost)
	}
	if combined.Window != nil {
		t.Fatalf("combined window = %+v, want nil after successful continuation", combined.Window)
	}
}

func TestClaudeDialectPausedWithoutUsageLeavesCostUnknown(t *testing.T) {
	// Unrecognized model or missing usage must stay unknown (nil), never 0.
	unrecognized := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"sess-1","model":"mock/unpriced"}`,
		`{"type":"assistant","message":{"id":"msg_1","model":"mock/unpriced","role":"assistant","usage":{"input_tokens":100,"output_tokens":20,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"content":[{"type":"text","text":"hi"}]}}`,
	}, "\n")
	res := ClaudeDialect(unrecognized)
	if res.Cost != nil {
		t.Fatalf("unrecognized model cost = %v, want nil", *res.Cost)
	}

	noUsage := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"sess-1","model":"claude-sonnet-4-5-20250929"}`,
		`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","utilization":1.0,"resetsAt":1795128600}}`,
	}, "\n")
	res2 := ClaudeDialect(noUsage)
	if res2.Tokens != nil || res2.Cost != nil {
		t.Fatalf("no-usage stream = (tokens=%v, cost=%v), want (nil, nil)", res2.Tokens, res2.Cost)
	}
}
