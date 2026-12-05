package fakes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/fakes/contracts"
)

const testSession = "11111111-1111-4111-8111-111111111111"

type harness struct {
	t    *testing.T
	p    *Provider
	url  string
	dir  string
	http *http.Client
}

func newHarness(t *testing.T, script string, mut func(*ProviderOptions)) *harness {
	t.Helper()
	s, err := ParseScript([]byte(script))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	opts := ProviderOptions{Script: s, StateDir: dir, ItemID: "item-t", RunID: "run-t", Seat: "build", Node: "work"}
	if mut != nil {
		mut(&opts)
	}
	p, err := NewProvider(opts)
	if err != nil {
		t.Fatal(err)
	}
	url, err := p.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return &harness{t: t, p: p, url: url, dir: dir, http: &http.Client{Timeout: 10 * time.Second}}
}

func userText(s string) map[string]any {
	return map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": s}}}
}

func loopbackBody(msgs ...map[string]any) []byte {
	raw, _ := json.Marshal(map[string]any{"session_id": testSession, "model": "mock/model-1", "messages": msgs})
	return raw
}

func (h *harness) loopback(body []byte) (*http.Response, []byte) {
	h.t.Helper()
	resp, err := h.http.Post(h.url+"/", "application/json", bytes.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

func bedrockBody(texts ...string) []byte {
	var msgs []map[string]any
	for _, s := range texts {
		msgs = append(msgs, map[string]any{"role": "user", "content": []any{map[string]any{"text": s}}})
	}
	raw, _ := json.Marshal(map[string]any{"messages": msgs})
	return raw
}

func (h *harness) bedrock(body []byte, auth string) (*http.Response, []byte) {
	h.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, h.url+"/model/us.anthropic.claude-x/converse-stream", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	req.Header.Set("X-Amz-Date", "20261130T000000Z")
	resp, err := h.http.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

const sigv4 = "AWS4-HMAC-SHA256 Credential=AKID/20261130/us-east-1/bedrock/aws4_request, SignedHeaders=host;x-amz-date, Signature=" +
	"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// sse and eventstream hold the Direction B check: every captured stream must
// pass the dialect contract with zero errors.
func mustSSE(t *testing.T, raw []byte) contracts.Summary {
	t.Helper()
	sum, err := (contracts.LoopbackContract{}).Validate(raw)
	if err != nil {
		t.Fatalf("LoopbackContract rejects the fake's stream: %v\n%s", err, raw)
	}
	return sum
}

func mustEventStream(t *testing.T, raw []byte) contracts.Summary {
	t.Helper()
	sum, err := (contracts.BedrockEventStreamContract{}).Validate(raw)
	if err != nil {
		t.Fatalf("BedrockEventStreamContract rejects the fake's stream: %v", err)
	}
	return sum
}

// lastResponse returns the response event of an SSE stream.
func lastResponse(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var resp map[string]any
	for _, rec := range strings.Split(strings.TrimSuffix(string(raw), "\n\n"), "\n\n") {
		var ev map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(rec, "data: ")), &ev); err != nil {
			t.Fatal(err)
		}
		if ev["type"] == "response" {
			resp = ev["response"].(map[string]any)
		}
	}
	if resp == nil {
		t.Fatalf("no response event in %s", raw)
	}
	return resp
}

func toolNames(resp map[string]any) []string {
	var out []string
	for _, b := range resp["content"].([]any) {
		if blk := b.(map[string]any); blk["type"] == "tool_use" {
			out = append(out, blk["name"].(string))
		}
	}
	return out
}

func TestFakeProvider(t *testing.T) {
	t.Run("workspace tool calls lower to native tools over both dialects", func(t *testing.T) {
		script := `{"record_version":1,"rules":[{"id":"edit","when":{},"thinking":"plan","text":"working",
		  "tool_calls":[
		    {"tool":"edit_file","path":"a.go","old_string":"x","new_string":"y"},
		    {"tool":"write_output","name":"proposal","content":"p"},
		    {"tool":"bash","command":"true"}],
		  "usage":{"input":1200,"output":180,"cache_read":800,"reasoning":60,"cost_usd":0.0042}}]}`
		h := newHarness(t, script, func(o *ProviderOptions) { o.OutputsDir = "/out" })
		resp, raw := h.loopback(loopbackBody(userText("go")))
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatalf("status %d type %q: %s", resp.StatusCode, resp.Header.Get("Content-Type"), raw)
		}
		mustSSE(t, raw)
		r := lastResponse(t, raw)
		if got := strings.Join(toolNames(r), ","); got != "edit_file,write_file,bash" {
			t.Fatalf("tools = %s", got)
		}
		if r["stop_reason"] != "tool_use" {
			t.Fatalf("stop_reason = %v", r["stop_reason"])
		}
		u := r["usage"].(map[string]any)
		if u["input"].(float64) != 1200 || u["cacheRead"].(float64) != 800 || u["costUsd"].(float64) != 0.0042 {
			t.Fatalf("usage = %v", u)
		}
		blocks := r["content"].([]any)
		edit := blocks[2].(map[string]any)["input"].(map[string]any)
		if e := edit["edits"].([]any)[0].(map[string]any); e["old_text"] != "x" || e["new_text"] != "y" {
			t.Fatalf("edit input = %v", edit)
		}

		h2 := newHarness(t, script, func(o *ProviderOptions) { o.OutputsDir = "/out" })
		resp, raw = h2.bedrock(bedrockBody("go"), sigv4)
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/vnd.amazon.eventstream" {
			t.Fatalf("bedrock status %d type %q: %s", resp.StatusCode, resp.Header.Get("Content-Type"), raw)
		}
		if sum := mustEventStream(t, raw); sum.Terminal != "metadata" {
			t.Fatalf("bedrock terminal = %q", sum.Terminal)
		}
		for _, want := range []string{"edit_file", "write_file", `"stopReason":"tool_use"`, "cacheReadInputTokens"} {
			if !bytes.Contains(raw, []byte(want)) {
				t.Errorf("bedrock stream lacks %s", want)
			}
		}
	})

	t.Run("call-suspends lowers each ending to its landing tool", func(t *testing.T) {
		for _, tc := range []struct {
			name, end, tool string
		}{
			{"land", `{"kind":"done","summary":"done"}`, "land"},
			{"obstacle", `{"kind":"obstacle","obstacle_kind":"trunk","fields":{"checks":"go-test","base":"abc"}}`, "obstacle"},
			{"no_change", `{"kind":"no_change","cause":"c","evidence":"e","why_no_change":"w"}`, "no_change"},
		} {
			script := `{"record_version":1,"rules":[{"id":"end","when":{},"end":` + tc.end + `}]}`
			h := newHarness(t, script, nil)
			_, raw := h.loopback(loopbackBody(userText("go")))
			mustSSE(t, raw)
			if got := toolNames(lastResponse(t, raw)); len(got) != 1 || got[0] != tc.tool {
				t.Errorf("%s: loopback tools = %v", tc.name, got)
			}
			h = newHarness(t, script, nil)
			_, raw = h.bedrock(bedrockBody("go"), "Bearer secret")
			mustEventStream(t, raw)
			if !bytes.Contains(raw, []byte(`"name":"`+tc.tool+`"`)) {
				t.Errorf("%s: bedrock stream lacks the %s tool", tc.name, tc.tool)
			}
		}
	})

	t.Run("footer mode lowers an ending to RESULT text and defers it past tool calls", func(t *testing.T) {
		script := `{"record_version":1,"rules":[
		  {"id":"finish","when":{"turn":1},"tool_calls":[{"tool":"bash","command":"true"}],
		   "end":{"kind":"obstacle","obstacle_kind":"trunk","fields":{"checks":"go-test"}}}]}`
		h := newHarness(t, script, func(o *ProviderOptions) { o.EndingCapability = "footer" })
		_, raw := h.loopback(loopbackBody(userText("go")))
		r := lastResponse(t, raw)
		if r["stop_reason"] != "tool_use" || len(toolNames(r)) != 1 {
			t.Fatalf("first turn = %v", r)
		}
		id := r["content"].([]any)[0].(map[string]any)["id"].(string)
		_, raw = h.loopback(loopbackBody(userText("go"),
			map[string]any{"role": "assistant", "content": r["content"]},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": "ok"}}}))
		mustSSE(t, raw)
		r = lastResponse(t, raw)
		text := r["content"].([]any)[0].(map[string]any)["text"].(string)
		if r["stop_reason"] != "end_turn" || !strings.Contains(text, "OBSTACLE: trunk\nchecks: go-test\nRESULT: blocked") {
			t.Fatalf("footer turn = %v", r)
		}

		for footer, want := range map[string]string{"done": "RESULT: done", "failed": "RESULT: failed", "omit": ""} {
			s := `{"record_version":1,"rules":[{"id":"f","when":{},"end":{"kind":"footer","summary":"s","footer":"` + footer + `"}}]}`
			_, raw := newHarness(t, s, nil).loopback(loopbackBody(userText("go")))
			text := lastResponse(t, raw)["content"].([]any)[0].(map[string]any)["text"].(string)
			if (want == "") == strings.Contains(text, "RESULT:") || !strings.Contains(text, want) {
				t.Errorf("footer %q text = %q", footer, text)
			}
		}
	})

	t.Run("repeat_call answers identical calls for count turns", func(t *testing.T) {
		script := `{"record_version":1,"rules":[{"id":"loop","when":{},"repeat_call":{"tool_call":{"tool":"read_file","path":"f"},"count":3}}]}`
		h := newHarness(t, script, nil)
		var inputs []string
		for i := 0; i < 3; i++ {
			_, raw := h.loopback(loopbackBody(userText("go")))
			blk := lastResponse(t, raw)["content"].([]any)[0].(map[string]any)
			in, _ := json.Marshal(blk["input"])
			inputs = append(inputs, blk["name"].(string)+string(in))
		}
		if inputs[0] != inputs[1] || inputs[1] != inputs[2] {
			t.Fatalf("repeat calls differ: %v", inputs)
		}
		if resp, _ := h.loopback(loopbackBody(userText("go"))); resp.StatusCode != 500 {
			t.Fatalf("a fourth turn after count=3 got %d, want the fail-closed 500", resp.StatusCode)
		}
	})

	t.Run("refusal is prose with no tool call", func(t *testing.T) {
		script := `{"record_version":1,"rules":[{"id":"no","when":{},"refusal":{"kind":"content_refusal","message":"I cannot do that."}}]}`
		_, raw := newHarness(t, script, nil).loopback(loopbackBody(userText("go")))
		r := lastResponse(t, raw)
		if len(toolNames(r)) != 0 || r["stop_reason"] != "end_turn" {
			t.Fatalf("refusal = %v", r)
		}
	})

	t.Run("quota_window answers HTTP 429 in each dialect", func(t *testing.T) {
		script := `{"record_version":1,"rules":[{"id":"q","when":{},"quota_window":{"kind":"five_hour","utilization":1.0,"status":"rejected","reset_after_sec":3600,"terminal":true}}]}`
		h := newHarness(t, script, nil)
		resp, raw := h.loopback(loopbackBody(userText("go")))
		if resp.StatusCode != 429 {
			t.Fatalf("loopback status %d", resp.StatusCode)
		}
		var body struct {
			Terminal  bool `json:"terminal"`
			RateLimit struct {
				Kind   string `json:"rateLimitType"`
				Status string `json:"status"`
			} `json:"rate_limit"`
		}
		if err := json.Unmarshal(raw, &body); err != nil || !body.Terminal || body.RateLimit.Kind != "five_hour" || body.RateLimit.Status != "rejected" {
			t.Fatalf("loopback 429 body = %s (%v)", raw, err)
		}
		h = newHarness(t, script, nil)
		resp, _ = h.bedrock(bedrockBody("go"), "Bearer secret")
		if resp.StatusCode != 429 || resp.Header.Get("x-amzn-errortype") != "ThrottlingException" {
			t.Fatalf("bedrock status %d errortype %q", resp.StatusCode, resp.Header.Get("x-amzn-errortype"))
		}
		burst := `{"record_version":1,"rules":[{"id":"q","when":{},"quota_window":{"kind":"burst","status":"allowed_warning","retry_after_ms":1500}}]}`
		resp, _ = newHarness(t, burst, nil).bedrock(bedrockBody("go"), "Bearer secret")
		if resp.Header.Get("Retry-After") != "1.5" {
			t.Fatalf("Retry-After = %q, want 1.5", resp.Header.Get("Retry-After"))
		}
	})

	t.Run("stall holds the response open until the client gives up", func(t *testing.T) {
		for _, phase := range []string{"headers", "body", "after_settled"} {
			script := `{"record_version":1,"rules":[{"id":"s","when":{},"text":"hi","stall":{"phase":"` + phase + `"}}]}`
			h := newHarness(t, script, nil)
			h.http.Timeout = 300 * time.Millisecond
			req, _ := http.NewRequest(http.MethodPost, h.url+"/", bytes.NewReader(loopbackBody(userText("go"))))
			resp, err := h.http.Do(req)
			if phase == "headers" {
				if err == nil {
					t.Fatalf("headers stall returned headers (%d)", resp.StatusCode)
				}
				continue
			}
			if err != nil {
				t.Fatalf("%s stall: headers should arrive: %v", phase, err)
			}
			if _, err := io.ReadAll(resp.Body); err == nil {
				t.Fatalf("%s stall: body ended instead of hanging", phase)
			}
			resp.Body.Close()
		}
		h := newHarness(t, `{"record_version":1,"rules":[{"id":"s","when":{},"text":"hi","stall":{"phase":"body"}}]}`, nil)
		h.http.Timeout = 300 * time.Millisecond
		req, _ := http.NewRequest(http.MethodPost, h.url+"/model/m/converse-stream", bytes.NewReader(bedrockBody("go")))
		req.Header.Set("Authorization", "Bearer x")
		resp, err := h.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if _, err := io.ReadAll(resp.Body); err == nil {
			t.Fatal("bedrock body stall ended instead of hanging")
		}
	})

	t.Run("crash drops the connection or answers the scripted status", func(t *testing.T) {
		h := newHarness(t, `{"record_version":1,"rules":[{"id":"c","when":{},"crash":{"exit_code":137}}]}`, nil)
		resp, err := h.http.Post(h.url+"/", "application/json", bytes.NewReader(loopbackBody(userText("go"))))
		if err == nil {
			_, err = io.ReadAll(resp.Body)
			resp.Body.Close()
		}
		if err == nil {
			t.Fatal("crash left a complete response")
		}
		h = newHarness(t, `{"record_version":1,"rules":[{"id":"c","when":{},"crash":{"http_status":502}}]}`, nil)
		if resp, _ := h.loopback(loopbackBody(userText("go"))); resp.StatusCode != 502 {
			t.Fatalf("status %d, want 502", resp.StatusCode)
		}
	})

	t.Run("pause_barrier signals reached then waits for release or a pause request", func(t *testing.T) {
		script := `{"record_version":1,"rules":[{"id":"p","when":{},"text":"hi","pause_barrier":{"barrier":"mid-work"}}]}`
		pause := filepath.Join(t.TempDir(), "pause-request")
		for _, viaPause := range []bool{false, true} {
			h := newHarness(t, script, func(o *ProviderOptions) { o.PauseRequestPath = pause })
			done := make(chan *http.Response, 1)
			go func() {
				resp, _ := h.loopback(loopbackBody(userText("go")))
				done <- resp
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := h.p.Barriers().WaitReached(ctx, "mid-work"); err != nil {
				t.Fatal(err)
			}
			cancel()
			select {
			case <-done:
				t.Fatal("the turn finished before its barrier was released")
			case <-time.After(30 * time.Millisecond):
			}
			if viaPause {
				if err := os.WriteFile(pause, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			} else if err := h.p.Barriers().Release("mid-work"); err != nil {
				t.Fatal(err)
			}
			if resp := <-done; resp == nil || resp.StatusCode != 200 {
				t.Fatalf("released turn = %v", resp)
			}
		}
	})

	t.Run("an unmatched turn fails closed with a diagnostic naming it", func(t *testing.T) {
		h := newHarness(t, `{"record_version":1,"rules":[{"id":"only","when":{"turn":1}}]}`, nil)
		h.loopback(loopbackBody(userText("go")))
		resp, raw := h.loopback(loopbackBody(userText("go")))
		if resp.StatusCode != 500 {
			t.Fatalf("status %d, want 500", resp.StatusCode)
		}
		for _, want := range []string{"item_id=item-t", "run_id=run-t", "seat=build", "node=work", "session_mode=new", "turn=2"} {
			if !strings.Contains(string(raw), want) {
				t.Errorf("diagnostic %q lacks %s", raw, want)
			}
		}
		h = newHarness(t, `{"record_version":1,"rules":[{"id":"only","when":{"turn":9}}]}`, nil)
		resp, raw = h.bedrock(bedrockBody("go"), "Bearer x")
		if resp.StatusCode != 500 || !strings.Contains(string(raw), "no model.script rule matched") {
			t.Fatalf("bedrock unmatched = %d %s", resp.StatusCode, raw)
		}
	})

	t.Run("bedrock requests need bearer or SigV4 for the bedrock service", func(t *testing.T) {
		script := `{"record_version":1,"rules":[{"id":"a","when":{},"text":"hi","max_matches":"unbounded"}]}`
		h := newHarness(t, script, nil)
		for name, tc := range map[string]struct {
			auth string
			want int
		}{
			"sigv4":           {sigv4, 200},
			"bearer":          {"Bearer tok", 200},
			"none":            {"", 403},
			"empty bearer":    {"Bearer ", 403},
			"basic":           {"Basic abc", 403},
			"wrong service":   {strings.Replace(sigv4, "/bedrock/", "/s3/", 1), 403},
			"short signature": {strings.Replace(sigv4, "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "abc", 1), 403},
			"missing scope":   {"AWS4-HMAC-SHA256 SignedHeaders=host, Signature=abc", 403},
		} {
			if resp, _ := h.bedrock(bedrockBody("go"), tc.auth); resp.StatusCode != tc.want {
				t.Errorf("%s: status %d, want %d", name, resp.StatusCode, tc.want)
			}
		}
	})

	t.Run("a resumed request with two user messages in a row is accepted as one turn", func(t *testing.T) {
		h := newHarness(t, `{"record_version":1,"rules":[{"id":"a","when":{"prompt_contains":"continue"}}]}`, nil)
		call := map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t1", "name": "bash", "input": map[string]any{}}}}
		result := map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "ok"}}}
		resp, raw := h.loopback(loopbackBody(userText("brief"), call, result, userText("continue")))
		if resp.StatusCode != 200 {
			t.Fatalf("status %d: %s", resp.StatusCode, raw)
		}
	})

	t.Run("a landing call after tool calls stands alone in the next turn", func(t *testing.T) {
		h := newHarness(t, `{"record_version":1,"rules":[{"id":"a","when":{},"tool_calls":[{"tool":"bash","command":"true"}],"end":{"kind":"done","summary":"offer"}}]}`, nil)
		_, raw := h.loopback(loopbackBody(userText("go")))
		r := lastResponse(t, raw)
		if got := strings.Join(toolNames(r), ","); got != "bash" {
			t.Fatalf("first turn tools = %s, want only bash", got)
		}
		id := r["content"].([]any)[0].(map[string]any)["id"].(string)
		_, raw = h.loopback(loopbackBody(userText("go"),
			map[string]any{"role": "assistant", "content": r["content"]},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": "ok"}}}))
		if got := toolNames(lastResponse(t, raw)); len(got) != 1 || got[0] != "land" {
			t.Fatalf("second turn tools = %v, want only land", got)
		}
	})

	t.Run("a malformed loopback request is refused before matching", func(t *testing.T) {
		h := newHarness(t, `{"record_version":1,"rules":[{"id":"a","when":{}}]}`, nil)
		bad := []byte(`{"session_id":"not-a-uuid","model":"m","messages":[]}`)
		if resp, _ := h.loopback(bad); resp.StatusCode != 400 {
			t.Fatalf("status %d, want 400", resp.StatusCode)
		}
	})

	t.Run("session mode, invocation and refusal predicates read the request", func(t *testing.T) {
		script := `{"record_version":1,"rules":[
		  {"id":"resumed","when":{"session_mode":"resume","invocation":2},"text":"R"},
		  {"id":"refused","when":{"has_refusal":true,"last_tool_result_contains":"gate refused","last_tool_is_error":true},"text":"F"},
		  {"id":"fresh","when":{"session_mode":"new","prompt_contains":"brief"},"text":"N"}]}`
		h := newHarness(t, script, nil)
		_, raw := h.loopback(loopbackBody(userText("the brief")))
		if lastResponse(t, raw)["content"].([]any)[0].(map[string]any)["text"] != "N" {
			t.Fatalf("new-session turn did not match fresh: %s", raw)
		}
		call := map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t1", "name": "land", "input": map[string]any{}}}}
		refusal := map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "is_error": true, "content": "gate refused the commit"}}}
		resp, raw := h.loopback(loopbackBody(userText("the brief"), call, refusal))
		if resp.StatusCode != 200 {
			t.Fatalf("refusal turn status %d: %s", resp.StatusCode, raw)
		}
		if lastResponse(t, raw)["content"].([]any)[0].(map[string]any)["text"] != "F" {
			t.Fatalf("refusal turn did not match: %s", raw)
		}
		if err := h.p.BeginInvocation(); err != nil {
			t.Fatal(err)
		}
		resumed := map[string]any{"role": "user", "content": append(refusal["content"].([]any), map[string]any{"type": "text", "text": "continue"})}
		resp, raw = h.loopback(loopbackBody(userText("the brief"), call, resumed))
		if resp.StatusCode != 200 {
			t.Fatalf("resumed turn status %d: %s", resp.StatusCode, raw)
		}
		if lastResponse(t, raw)["content"].([]any)[0].(map[string]any)["text"] != "R" {
			t.Fatalf("resumed turn did not match: %s", raw)
		}
	})

	t.Run("every exchange is captured for contract checks", func(t *testing.T) {
		h := newHarness(t, `{"record_version":1,"rules":[{"id":"a","when":{},"text":"hi","max_matches":"unbounded"}]}`, nil)
		h.loopback(loopbackBody(userText("go")))
		h.bedrock(bedrockBody("go"), "Bearer x")
		caps, err := h.p.Captures()
		if err != nil || len(caps) != 2 {
			t.Fatalf("captures = %v, %v", caps, err)
		}
		for _, c := range caps {
			req, _ := os.ReadFile(c.RequestPath)
			resp, _ := os.ReadFile(c.ResponsePath)
			switch c.Dialect {
			case "loopback":
				if err := (contracts.LoopbackContract{}).ValidateRequest(req); err != nil {
					t.Errorf("captured request: %v", err)
				}
				mustSSE(t, resp)
			case "bedrock":
				mustEventStream(t, resp)
			}
		}
	})

	t.Run("concurrent providers sharing StateDir write distinct valid captures", func(t *testing.T) {
		s, err := ParseScript([]byte(`{"record_version":1,"rules":[{"id":"a","when":{},"text":"hi","max_matches":"unbounded"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		const numProviders = 4
		const reqsPerProvider = 5
		providers := make([]*Provider, numProviders)
		urls := make([]string, numProviders)
		for i := range numProviders {
			p, err := NewProvider(ProviderOptions{
				Script:   s,
				StateDir: dir,
				Key:      fmt.Sprintf("p-%d", i),
				ItemID:   "item-t",
				RunID:    fmt.Sprintf("run-%d", i),
			})
			if err != nil {
				t.Fatal(err)
			}
			u, err := p.Start()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(p.Close)
			providers[i] = p
			urls[i] = u
		}

		client := &http.Client{Timeout: 10 * time.Second}
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make(chan error, numProviders*reqsPerProvider)
		for i := range numProviders {
			for range reqsPerProvider {
				wg.Add(1)
				go func(u string) {
					defer wg.Done()
					<-start
					resp, err := client.Post(u+"/", "application/json", bytes.NewReader(loopbackBody(userText("go"))))
					if err != nil {
						errs <- err
						return
					}
					defer resp.Body.Close()
					raw, err := io.ReadAll(resp.Body)
					if err != nil {
						errs <- err
						return
					}
					if resp.StatusCode != http.StatusOK {
						errs <- fmt.Errorf("status %d: %s", resp.StatusCode, raw)
						return
					}
					if _, err := (contracts.LoopbackContract{}).Validate(raw); err != nil {
						errs <- err
					}
				}(urls[i])
			}
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Errorf("concurrent request failed: %v", err)
		}

		caps, err := providers[0].Captures()
		if err != nil {
			t.Fatalf("Captures() error: %v", err)
		}
		if len(caps) != numProviders*reqsPerProvider {
			t.Fatalf("got %d captures, want %d", len(caps), numProviders*reqsPerProvider)
		}
		seenReq := make(map[string]bool, len(caps))
		seenResp := make(map[string]bool, len(caps))
		for _, c := range caps {
			if c.Dialect != "loopback" {
				t.Errorf("dialect = %q, want loopback", c.Dialect)
			}
			if c.Status != http.StatusOK {
				t.Errorf("status = %d, want 200", c.Status)
			}
			if seenReq[c.RequestPath] {
				t.Errorf("duplicate request capture path %s", c.RequestPath)
			}
			seenReq[c.RequestPath] = true
			if seenResp[c.ResponsePath] {
				t.Errorf("duplicate response capture path %s", c.ResponsePath)
			}
			seenResp[c.ResponsePath] = true

			req, err := os.ReadFile(c.RequestPath)
			if err != nil {
				t.Errorf("read %s: %v", c.RequestPath, err)
				continue
			}
			if err := (contracts.LoopbackContract{}).ValidateRequest(req); err != nil {
				t.Errorf("ValidateRequest(%s): %v", c.RequestPath, err)
			}
			resp, err := os.ReadFile(c.ResponsePath)
			if err != nil {
				t.Errorf("read %s: %v", c.ResponsePath, err)
				continue
			}
			if _, err := (contracts.LoopbackContract{}).Validate(resp); err != nil {
				t.Errorf("Validate(%s): %v", c.ResponsePath, err)
			}
		}
	})
}
