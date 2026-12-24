package extract

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestClaudeDialectPlainTextFiveHourQuotaRefusal(t *testing.T) {
	oldNow := claudeNow
	claudeNow = func() time.Time { return time.Date(2026, 12, 24, 12, 43, 0, 0, time.UTC) }
	t.Cleanup(func() { claudeNow = oldNow })

	const stream = `You've hit your 5-hour limit · resets 11am (America/New_York)`
	res := ClaudeDialect(stream)
	if res.Unparseable != 0 {
		t.Fatalf("Unparseable = %d, want recognized quota line", res.Unparseable)
	}
	if res.Text != stream {
		t.Fatalf("Text = %q, want %q", res.Text, stream)
	}
	if res.Window == nil || res.Window.RateLimitType != "five_hour" || res.Window.Status != "rejected" || res.Window.Utilization == nil || *res.Window.Utilization != 1 {
		t.Fatalf("Window = %+v, want spent five_hour refusal", res.Window)
	}
	if reset, ok := res.Window.ResetsAt.(float64); !ok || int64(reset) != time.Date(2026, 12, 24, 11, 0, 0, 0, mustLocation(t, "America/New_York")).Unix() {
		t.Fatalf("ResetsAt = %#v, want 11am America/New_York", res.Window.ResetsAt)
	}

	report, result := Render(RenderInput{Backend: "claude-build", ExitCode: "1", StreamLines: 1, Unparseable: res.Unparseable, Text: res.Text, Window: res.Window})
	if result != "" {
		t.Fatalf("unexpected footer result %q", result)
	}
	for _, want := range []string{"rate limit kind: five_hour\n", "fraction: 1\n", "status: rejected\n", "result: missing\n"} {
		if !strings.Contains(report, want) {
			t.Fatalf("report missing %q:\n%s", want, report)
		}
	}
}

func TestClaudeDialectPlainTextWeeklyQuotaRefusal(t *testing.T) {
	oldNow := claudeNow
	claudeNow = func() time.Time { return time.Date(2026, 12, 23, 17, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { claudeNow = oldNow })

	res := ClaudeDialect(`You've hit your weekly limit · resets Friday 11am (America/New_York)`)
	if res.Window == nil || res.Window.RateLimitType != "seven_day" {
		t.Fatalf("Window = %+v, want seven_day refusal", res.Window)
	}
	want := time.Date(2026, 12, 25, 11, 0, 0, 0, mustLocation(t, "America/New_York")).Unix()
	if reset, ok := res.Window.ResetsAt.(float64); !ok || int64(reset) != want {
		t.Fatalf("ResetsAt = %#v, want %d", res.Window.ResetsAt, want)
	}
}

func mustLocation(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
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

func TestClaudeDialectRateLimitedWithPrecedingBenignStderr(t *testing.T) {
	for _, limitType := range []string{"five_hour", "seven_day"} {
		t.Run(limitType, func(t *testing.T) {
			stream := strings.Join([]string{
				`yolo: claude: replaced or cleared AWS_ACCESS_KEY_ID in environment`,
				`yolo: claude: launcher notice before json stream`,
				`{"type":"system","subtype":"init","session_id":"sess-1","model":"claude-sonnet-4-5-20250929"}`,
				`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"` + limitType + `","utilization":1.0,"resetsAt":1796449800}}`,
				`{"type":"assistant","message":{"id":"msg_err","model":"<synthetic>","role":"assistant","usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"content":[{"type":"text","text":"You've hit your limit"}]},"error":"rate_limit","is_api_error_message":true,"api_error_status":429,"api_error":"usage_limit_reached"}`,
				`{"type":"result","subtype":"success","is_error":true,"num_turns":1,"duration_ms":937,"duration_api_ms":0,"total_cost_usd":0,"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"api_error_status":429,"api_error_type":"rate_limit_error","api_error":"usage_limit_reached","result":"You've hit your limit","session_id":"sess-1"}`,
			}, "\n")

			res := ClaudeDialect(stream)
			if res.Unparseable != 2 {
				t.Fatalf("Unparseable = %d, want 2", res.Unparseable)
			}
			if res.Window == nil {
				t.Fatal("Window = nil, want rejected rate limit window")
			}
			if res.Window.Status != "rejected" {
				t.Fatalf("Window.Status = %q, want rejected", res.Window.Status)
			}
			if res.Window.RateLimitType != limitType {
				t.Fatalf("Window.RateLimitType = %q, want %q", res.Window.RateLimitType, limitType)
			}
			if res.Window.Utilization == nil || *res.Window.Utilization != 1.0 {
				t.Fatalf("Window.Utilization = %v, want 1.0", res.Window.Utilization)
			}
			if got, ok := res.Window.ResetsAt.(float64); !ok || got != 1796449800 {
				t.Fatalf("Window.ResetsAt = %#v, want 1796449800", res.Window.ResetsAt)
			}

			report, _ := Render(RenderInput{
				Backend:     "claude-build",
				ExitCode:    "1",
				StreamLines: len(SplitLines(stream)),
				Events:      res.Events,
				Unparseable: res.Unparseable,
				Tokens:      res.Tokens,
				Cost:        res.Cost,
				Text:        res.Text,
				Window:      res.Window,
			})
			for _, want := range []string{
				"rate limit kind: " + limitType + "\n",
				"fraction: 1\n",
				"status: rejected\n",
				"reset: 1796449800\n",
			} {
				if !strings.Contains(report, want) {
					t.Fatalf("report missing %q:\n%s", want, report)
				}
			}
		})
	}
}

// A Claude 5-hour refusal can arrive as a rejected rate_limit_event with no utilization
// figure. The window must read as spent (fraction 1), or the post-gate reader cannot
// classify the refusal as a backend window.
func TestClaudeDialectRejectedFiveHourWindowWithoutUtilizationIsSpent(t *testing.T) {
	t.Parallel()
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"sess-1","model":"claude-sonnet-4-5-20250929"}`,
		`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1796449800,"rateLimitType":"five_hour"}}`,
	}, "\n")
	res := ClaudeDialect(stream)
	if res.Window == nil || res.Window.Utilization == nil || *res.Window.Utilization != 1 {
		t.Fatalf("window = %+v, want rejected five_hour with utilization 1", res.Window)
	}
}

func TestClaudeDialectRejectsFiveHourResultWindowAsSpent(t *testing.T) {
	t.Parallel()
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"sess-1","model":"claude-sonnet-4-5-20250929"}`,
		`{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"api_error":"usage_limit_reached","rate_limit_info":{"status":"rejected","resetsAt":1796449800,"rateLimitType":"five_hour"},"result":"You've hit your 5-hour limit","session_id":"sess-1"}`,
	}, "\n")
	res := ClaudeDialect(stream)
	if res.Window == nil || res.Window.RateLimitType != "five_hour" || res.Window.Status != "rejected" || res.Window.Utilization == nil || *res.Window.Utilization != 1 {
		t.Fatalf("window = %+v, want rejected five_hour with utilization 1", res.Window)
	}
	report, _ := Render(RenderInput{Backend: "claude", ExitCode: "1", Window: res.Window, Text: res.Text})
	for _, want := range []string{"rate limit kind: five_hour\n", "fraction: 1\n", "status: rejected\n", "reset: 1796449800\n"} {
		if !strings.Contains(report, want) {
			t.Fatalf("report missing %q:\n%s", want, report)
		}
	}
}

// A Claude 7-day refusal arrives the same way: a rejected rate_limit_event with no utilization
// figure reads as spent, so an HTTP 429 usage_limit_reached judge run routes to the backend
// window instead of judge-unreadable.
func TestClaudeDialectRejectedSevenDayWindowWithoutUtilizationIsSpent(t *testing.T) {
	t.Parallel()
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"sess-1","model":"claude-sonnet-4-5-20250929"}`,
		`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1796449800,"rateLimitType":"seven_day"}}`,
	}, "\n")
	res := ClaudeDialect(stream)
	if res.Window == nil || res.Window.Utilization == nil || *res.Window.Utilization != 1 {
		t.Fatalf("window = %+v, want rejected seven_day with utilization 1", res.Window)
	}
}

// A rejected native-agent window with no utilization figure stays unknown: the spent rule
// is Claude's subscription-window rule only.
func TestRejectedNativeWindowWithoutUtilizationStaysUnknown(t *testing.T) {
	t.Parallel()
	native := normalizeWindow(map[string]any{"status": "rejected", "rateLimitType": "five_hour", "resetsAt": 1796449800.0})
	if native == nil || native.Utilization != nil {
		t.Fatalf("native five_hour window = %+v, want unknown utilization", native)
	}
}

func TestClaudeDialectPlainQuotaRefusalEndsWithItsSegment(t *testing.T) {
	const refusal = "You've hit your 5-hour limit · resets 11am (America/New_York)"
	const init = `{"type":"system","subtype":"init","session_id":"sess-1","model":"claude-sonnet-4-5-20250929"}`
	const done = `{"type":"result","subtype":"success","is_error":false,"result":"RESULT: done","session_id":"sess-1"}`
	for name, stream := range map[string]string{
		"later segment opens with init": strings.Join([]string{init, refusal, init, done}, "\n"),
		"later segment has only result": strings.Join([]string{refusal, done}, "\n"),
		"refusal after an error result": strings.Join([]string{init, `{"type":"result","is_error":true,"result":""}`, refusal, init, done}, "\n"),
	} {
		t.Run(name, func(t *testing.T) {
			res := ClaudeDialect(stream)
			if res.Window != nil || res.Text != "RESULT: done" || res.Unparseable != 0 {
				t.Fatalf("window=%+v text=%q unparseable=%d, want the successful segment alone", res.Window, res.Text, res.Unparseable)
			}
			report, result := Render(RenderInput{Backend: "claude", ExitCode: "0", Text: res.Text, Window: res.Window})
			if result != "done" || strings.Contains(report, "status: rejected") {
				t.Fatalf("result=%q report:\n%s", result, report)
			}
		})
	}

	// The refusal still stands when it is what ended the last segment.
	res := ClaudeDialect(strings.Join([]string{init, done, init, refusal}, "\n"))
	if res.Window == nil || res.Window.Status != "rejected" {
		t.Fatalf("window = %+v, want the last segment's refusal", res.Window)
	}
}

func TestClaudeDialectPlainQuotaResetIsDatedFromTheRefusal(t *testing.T) {
	oldNow := claudeNow
	claudeNow = func() time.Time { return time.Date(2026, 12, 26, 20, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { claudeNow = oldNow })
	const refusal = "You've hit your 5-hour limit · resets 11am (America/New_York)"
	want := time.Date(2026, 12, 24, 11, 0, 0, 0, mustLocation(t, "America/New_York")).Unix()

	res := ClaudeDialect(`{"type":"system","subtype":"init","session_id":"sess-1","timestamp":"2026-12-24T12:43:00Z"}` + "\n" + refusal)
	if res.Window == nil {
		t.Fatal("no window for the refusal")
	}
	if got, ok := res.Window.ResetsAt.(float64); !ok || int64(got) != want {
		t.Fatalf("ResetsAt from the segment timestamp = %#v, want %d", res.Window.ResetsAt, want)
	}

	// With no timestamp in the stream, the log's last write dates the refusal.
	path := filepath.Join(t.TempDir(), "run.log")
	if err := os.WriteFile(path, []byte(refusal+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	printed := time.Date(2026, 12, 24, 12, 43, 0, 0, time.UTC)
	if err := os.Chtimes(path, printed, printed); err != nil {
		t.Fatal(err)
	}
	var out, errOut strings.Builder
	RunCLI([]string{"--dialect", "claude", "--exit-code", "1", path}, strings.NewReader(""), &out, &errOut)
	if line := fmt.Sprintf("reset: %d\n", want); !strings.Contains(out.String(), line) {
		t.Fatalf("report missing %q:\n%s%s", line, out.String(), errOut.String())
	}
}
