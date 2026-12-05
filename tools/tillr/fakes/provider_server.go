package fakes

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mschulkind-oss/tillr/fakes/contracts"
)

// ProviderOptions configures a Provider.
type ProviderOptions struct {
	Script *Script
	// StateDir is <sandbox>/fake-state: cursors/, barriers/ and captures/ live
	// under it. Empty keeps everything in memory and captures nothing.
	StateDir string
	// Key names the cursor file; empty means "provider".
	Key string

	// Labels matched by when.seat / when.node and named by an unmatched-turn error.
	Seat, Node, ItemID, RunID string

	// EndingCapability is the adapter's declared capability: "call-suspends"
	// (the default) or "footer".
	EndingCapability string
	// OutputsDir is where a write_output call lands ($TILLR_OUTPUTS_DIR).
	OutputsDir string
	// PauseRequestPath is the file whose presence ends a pause_barrier wait
	// ($TILLR_PAUSE_REQUEST).
	PauseRequestPath string
	// WorkDir is the worktree worktree_file_contains reads.
	WorkDir string
}

// Provider is the loopback fake model provider. One listener answers both the
// native LoopbackProvider wire (POST any path, JSON TurnRequest -> SSE) and the
// AWS Bedrock ConverseStream wire (POST /model/<id>/converse-stream, SigV4 or
// bearer auth -> application/vnd.amazon.eventstream), evaluating one
// model.script for both.
type Provider struct {
	opts   ProviderOptions
	engine *Engine
	bar    Barriers

	mu          sync.Mutex
	lastKey     string
	pendingNew  bool
	sessionMode string
	srv         *http.Server
	ln          net.Listener
}

// NewProvider builds a provider over opts.Script.
func NewProvider(opts ProviderOptions) (*Provider, error) {
	if opts.Script == nil {
		return nil, errors.New("fake provider: a script is required")
	}
	switch opts.EndingCapability {
	case "":
		opts.EndingCapability = "call-suspends"
	case "call-suspends", "footer":
	default:
		return nil, fmt.Errorf("fake provider: ending capability %q: want call-suspends or footer", opts.EndingCapability)
	}
	key := opts.Key
	if key == "" {
		key = "provider"
	}
	eng, err := NewEngine(opts.Script, opts.StateDir, key)
	if err != nil {
		return nil, err
	}
	eng.ItemID, eng.RunID = opts.ItemID, opts.RunID
	p := &Provider{opts: opts, engine: eng}
	if opts.StateDir != "" {
		p.bar = Barriers{Dir: filepath.Join(opts.StateDir, "barriers")}
		if err := os.MkdirAll(filepath.Join(opts.StateDir, "captures"), 0o755); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// Barriers returns the barrier files a pause_barrier rule signals.
func (p *Provider) Barriers() Barriers { return p.bar }

// BeginInvocation marks the next request as the first turn of a new model
// invocation (a resumed run reuses the session id, so the fake cannot see it).
func (p *Provider) BeginInvocation() error {
	p.mu.Lock()
	p.pendingNew = true
	p.mu.Unlock()
	return nil
}

// Start listens on a free 127.0.0.1 port and returns the base URL for
// TILLR_NATIVE_MOCK_URL or TILLR_BEDROCK_MOCK_URL.
func (p *Provider) Start() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	p.ln = ln
	p.srv = &http.Server{Handler: p.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = p.srv.Serve(ln) }()
	return "http://" + ln.Addr().String(), nil
}

// Close stops the listener and drops open connections.
func (p *Provider) Close() {
	if p.srv != nil {
		_ = p.srv.Close()
	}
}

// Handler returns the HTTP handler for use under a caller's own listener.
func (p *Provider) Handler() http.Handler { return http.HandlerFunc(p.serve) }

// Capture is one request/response pair the provider recorded under
// <StateDir>/captures for Direction B contract checks.
type Capture struct {
	Dialect      string // "loopback" or "bedrock"
	RequestPath  string
	ResponsePath string
	Status       int
}

var (
	providerCaptureSeq atomic.Int64
	captureName        = regexp.MustCompile(`^(\d+-\d+)-(loopback|bedrock)\.req\.json$`)
)

// Captures lists recorded exchanges in order.
func (p *Provider) Captures() ([]Capture, error) {
	if p.opts.StateDir == "" {
		return nil, nil
	}
	dir := filepath.Join(p.opts.StateDir, "captures")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []Capture
	for _, e := range entries {
		m := captureName.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		c := Capture{Dialect: m[2], RequestPath: filepath.Join(dir, e.Name()), Status: http.StatusOK}
		for _, ext := range []string{"resp.sse", "resp.eventstream"} {
			if _, err := os.Stat(filepath.Join(dir, m[1]+"-"+m[2]+"."+ext)); err == nil {
				c.ResponsePath = filepath.Join(dir, m[1]+"-"+m[2]+"."+ext)
			}
		}
		if c.ResponsePath == "" {
			alt, _ := filepath.Glob(filepath.Join(dir, m[1]+"-"+m[2]+".resp.http-*"))
			if len(alt) == 1 {
				c.ResponsePath = alt[0]
				c.Status, _ = strconv.Atoi(strings.TrimPrefix(filepath.Ext(alt[0]), ".http-"))
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// --- wire views ---

type wireBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

type wireMessage struct {
	Role    string      `json:"role"`
	Content []wireBlock `json:"content"`
}

type wireTurn struct {
	SessionID string        `json:"session_id"`
	Model     string        `json:"model"`
	Messages  []wireMessage `json:"messages"`
}

func (w wireTurn) context() (TurnContext, string) {
	var prompt []string
	var tc TurnContext
	for i, m := range w.Messages {
		for _, b := range m.Content {
			if m.Role == "user" {
				switch b.Type {
				case "text":
					prompt = append(prompt, b.Text)
				case "tool_result":
					if strings.Contains(strings.ToLower(b.Content), "refus") {
						tc.HasRefusal = true
					}
				}
			}
			if i == len(w.Messages)-1 && b.Type == "tool_result" {
				if tc.LastToolResult != "" {
					tc.LastToolResult += "\n"
				}
				tc.LastToolResult += b.Content
				tc.LastToolIsError = tc.LastToolIsError || b.IsError
			}
		}
	}
	for _, t := range prompt {
		if strings.Contains(strings.ToLower(t), "refus") {
			tc.HasRefusal = true
		}
	}
	tc.Prompt = strings.Join(prompt, "\n")
	key := w.SessionID
	if key == "" && len(w.Messages) > 0 {
		key = fmt.Sprintf("%08x", crc32.ChecksumIEEE([]byte(firstText(w.Messages[0]))))
	}
	return tc, key
}

func firstText(m wireMessage) string {
	for _, b := range m.Content {
		if b.Type == "text" {
			return b.Text
		}
	}
	return ""
}

// MergeAdjacentRoles joins consecutive messages of one role into a single
// message. The native agent writes the resume prompt of a paused run as its
// own user message right after the tool_result message, so a resumed
// TurnRequest carries two user messages in a row; the fake accepts that and
// judges the request as the one user turn it is.
func MergeAdjacentRoles(body []byte) ([]byte, error) {
	var req map[string]json.RawMessage
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fmt.Errorf("TurnRequest is not a JSON object: %w", err)
	}
	var msgs []struct {
		Role    string            `json:"role"`
		Content []json.RawMessage `json:"content"`
	}
	if raw, ok := req["messages"]; ok {
		if err := json.Unmarshal(raw, &msgs); err != nil {
			return body, nil // let the contract report the malformed shape
		}
	}
	var out []struct {
		Role    string            `json:"role"`
		Content []json.RawMessage `json:"content"`
	}
	for _, m := range msgs {
		if n := len(out); n > 0 && out[n-1].Role == m.Role {
			out[n-1].Content = append(out[n-1].Content, m.Content...)
			continue
		}
		out = append(out, m)
	}
	merged, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	req["messages"] = merged
	return json.Marshal(req)
}

var modelPath = regexp.MustCompile(`^/model/(.+)/converse-stream$`)

func parseBedrockRequest(modelID string, body []byte) (wireTurn, error) {
	var raw struct {
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				Text             *string `json:"text"`
				ReasoningContent *struct {
					ReasoningText *struct {
						Text string `json:"text"`
					} `json:"reasoningText"`
				} `json:"reasoningContent"`
				ToolUse *struct {
					ToolUseID string          `json:"toolUseId"`
					Name      string          `json:"name"`
					Input     json.RawMessage `json:"input"`
				} `json:"toolUse"`
				ToolResult *struct {
					ToolUseID string `json:"toolUseId"`
					Status    string `json:"status"`
					Content   []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"toolResult"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return wireTurn{}, fmt.Errorf("ConverseStream body is not JSON: %w", err)
	}
	if len(raw.Messages) == 0 {
		return wireTurn{}, errors.New("ConverseStream body has no messages")
	}
	t := wireTurn{Model: modelID}
	for _, m := range raw.Messages {
		wm := wireMessage{Role: m.Role}
		for _, b := range m.Content {
			switch {
			case b.Text != nil:
				wm.Content = append(wm.Content, wireBlock{Type: "text", Text: *b.Text})
			case b.ReasoningContent != nil && b.ReasoningContent.ReasoningText != nil:
				wm.Content = append(wm.Content, wireBlock{Type: "thinking", Thinking: b.ReasoningContent.ReasoningText.Text})
			case b.ToolUse != nil:
				wm.Content = append(wm.Content, wireBlock{Type: "tool_use", ID: b.ToolUse.ToolUseID, Name: b.ToolUse.Name, Input: b.ToolUse.Input})
			case b.ToolResult != nil:
				var texts []string
				for _, c := range b.ToolResult.Content {
					texts = append(texts, c.Text)
				}
				wm.Content = append(wm.Content, wireBlock{Type: "tool_result", ToolUseID: b.ToolResult.ToolUseID,
					Content: strings.Join(texts, "\n"), IsError: b.ToolResult.Status == "error"})
			}
		}
		t.Messages = append(t.Messages, wm)
	}
	return t, nil
}

// --- reply ---

type toolUse struct {
	ID    string
	Name  string
	Input map[string]any
}

type reply struct {
	Thinking string
	Text     string
	Tools    []toolUse
	Stop     string
	Usage    UsageSpec
}

func (r reply) total() int64 {
	return r.Usage.Input + r.Usage.Output + r.Usage.CacheRead + r.Usage.Reasoning
}

func lowerCall(c ToolCall, outputsDir string) (string, map[string]any, error) {
	in := map[string]any{}
	set := func(k string, v any) {
		switch x := v.(type) {
		case string:
			if x == "" {
				return
			}
		case int:
			if x == 0 {
				return
			}
		case bool:
			if !x {
				return
			}
		}
		in[k] = v
	}
	switch c.Tool {
	case "read_file":
		set("path", c.Path)
		set("offset", c.Offset)
		set("limit", c.Limit)
	case "list_files":
		set("path", c.Path)
		set("glob", c.Glob)
	case "search_files":
		set("pattern", c.Pattern)
		set("path", c.Path)
		set("glob", c.Glob)
		set("literal", c.Literal)
		set("case_insensitive", c.CaseInsensitive)
	case "write_file":
		in["path"], in["content"] = c.Path, c.Content
	case "write_output":
		if outputsDir == "" {
			return "", nil, errors.New("write_output needs an outputs directory")
		}
		in["path"], in["content"] = filepath.Join(outputsDir, c.Name), c.Content
		return "write_file", in, nil
	case "edit_file":
		edits := c.Edits
		if len(edits) == 0 {
			edits = []Edit{{OldString: c.OldString, NewString: c.NewString}}
		}
		var out []map[string]string
		for _, e := range edits {
			out = append(out, map[string]string{"old_text": e.OldString, "new_text": e.NewString})
		}
		in["path"], in["edits"] = c.Path, out
	case "bash":
		in["command"] = c.Command
		set("timeout_seconds", c.TimeoutSeconds)
	case "report_progress":
		set("criterion", c.Criterion)
		if len(c.Criteria) > 0 {
			in["criteria"] = c.Criteria
		}
	default:
		return "", nil, fmt.Errorf("unknown tool %q", c.Tool)
	}
	return c.Tool, in, nil
}

func footerText(e *End) string {
	var b strings.Builder
	line := func(s string) { b.WriteString(s + "\n") }
	if e.Summary != "" {
		line(e.Summary)
	}
	switch e.Kind {
	case "done":
		line("RESULT: done")
	case "obstacle":
		line("OBSTACLE: " + e.ObstacleKind)
		for _, k := range sortedKeys(e.Fields) {
			line(k + ": " + e.Fields[k])
		}
		line("RESULT: blocked")
	case "no_change":
		line("CAUSE: " + e.Cause)
		line("EVIDENCE: " + e.Evidence)
		line("WHY_NO_CHANGE: " + e.WhyNoChange)
		line("RESULT: no_change")
	case "footer":
		if e.Footer != "omit" {
			line("RESULT: " + e.Footer)
		}
	}
	return b.String()
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func (p *Provider) buildReply(r *Rule, turn int) (reply, error) {
	rep := reply{Thinking: r.Thinking, Text: r.Text, Stop: "end_turn", Usage: UsageSpec{Input: 100, Output: 20}}
	if r.Usage != nil {
		rep.Usage = *r.Usage
	}
	if r.Refusal != nil {
		rep.Text = r.Refusal.Message
		return rep, nil
	}
	calls := append([]ToolCall(nil), r.ToolCalls...)
	if r.RepeatCall != nil {
		calls = append(calls, r.RepeatCall.ToolCall)
	}
	tag := callIDTag(p.opts.RunID, p.opts.Key)
	for i, c := range calls {
		name, in, err := lowerCall(c, p.opts.OutputsDir)
		if err != nil {
			return reply{}, err
		}
		id := fmt.Sprintf("toolu_%03d_%d", turn, i+1)
		if tag != "" {
			id = fmt.Sprintf("toolu_%s_%03d_%d", tag, turn, i+1)
		}
		rep.Tools = append(rep.Tools, toolUse{ID: id, Name: name, Input: in})
	}
	if e := r.End; e != nil {
		end := PendingEnd{}
		if p.opts.EndingCapability == "footer" || e.Kind == "footer" {
			end.Text = footerText(e)
		} else {
			end.Tool, end.Input = "land", map[string]any{}
			switch e.Kind {
			case "obstacle":
				end.Tool = "obstacle"
				end.Input["kind"] = e.ObstacleKind
				for k, v := range e.Fields {
					end.Input[k] = v
				}
			case "no_change":
				end.Tool = "no_change"
				end.Input["cause"], end.Input["evidence"], end.Input["why_no_change"] = e.Cause, e.Evidence, e.WhyNoChange
			}
			end.Text = e.Summary
		}
		if len(rep.Tools) > 0 {
			// The ending answers the turn after the tool results arrive.
			if err := p.engine.SetPendingEnd(end); err != nil {
				return reply{}, err
			}
		} else {
			rep.Text = joinText(rep.Text, end.Text)
			if end.Tool != "" {
				id := fmt.Sprintf("toolu_%03d_1", turn)
				if tag != "" {
					id = fmt.Sprintf("toolu_%s_%03d_1", tag, turn)
				}
				rep.Tools = append(rep.Tools, toolUse{ID: id, Name: end.Tool, Input: end.Input})
			}
		}
	}
	if len(rep.Tools) > 0 {
		rep.Stop = "tool_use"
	}
	return rep, nil
}

func joinText(a, b string) string {
	if a == "" {
		return b
	}
	return a + "\n" + b
}

// --- HTTP ---

type sink struct {
	w   http.ResponseWriter
	buf bytes.Buffer
}

func (s *sink) Write(b []byte) (int, error) {
	s.buf.Write(b)
	return s.w.Write(b)
}

func (s *sink) flush() {
	if f, ok := s.w.(http.Flusher); ok {
		f.Flush()
	}
}

func (p *Provider) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "fake provider: POST only", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	bedrock := false
	modelID := ""
	if m := modelPath.FindStringSubmatch(r.URL.Path); m != nil {
		bedrock = true
		modelID, _ = url.PathUnescape(m[1])
	}
	dialect := "loopback"
	if bedrock {
		dialect = "bedrock"
	}
	prefix := p.capture(dialect, body)
	record := func(status int, ext string, data []byte) {
		if p.opts.StateDir == "" {
			return
		}
		name := fmt.Sprintf("%s-%s.resp.%s", prefix, dialect, ext)
		if status != http.StatusOK {
			name = fmt.Sprintf("%s-%s.resp.http-%d", prefix, dialect, status)
		}
		_ = os.WriteFile(filepath.Join(p.opts.StateDir, "captures", name), data, 0o644)
	}
	fail := func(status int, msg string) {
		if bedrock {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": msg})
		} else {
			http.Error(w, msg, status)
		}
		record(status, "err", []byte(msg))
	}

	var turn wireTurn
	if bedrock {
		if err := validateBedrockAuth(r.Header); err != nil {
			fail(http.StatusForbidden, "fake provider: "+err.Error())
			return
		}
		turn, err = parseBedrockRequest(modelID, body)
	} else {
		var merged []byte
		if merged, err = MergeAdjacentRoles(body); err == nil {
			if err = (contracts.LoopbackContract{}).ValidateRequest(merged); err == nil {
				err = json.Unmarshal(merged, &turn)
			}
		}
	}
	if err != nil {
		fail(http.StatusBadRequest, "fake provider: invalid request: "+err.Error())
		return
	}
	tc, key := turn.context()
	tc.Seat, tc.Node, tc.WorkDir = p.opts.Seat, p.opts.Node, p.opts.WorkDir
	p.mu.Lock()
	if key != p.lastKey || p.pendingNew {
		p.lastKey, p.pendingNew = key, false
		p.sessionMode = "new"
		if len(turn.Messages) > 1 {
			p.sessionMode = "resume"
		}
		if inv, _ := p.engine.Position(); inv > 0 {
			_ = p.engine.BeginInvocation()
		}
	}
	tc.SessionMode = p.sessionMode
	p.mu.Unlock()

	var rep reply
	if end, ferr := p.engine.TakePendingEnd(); ferr != nil {
		fail(http.StatusInternalServerError, ferr.Error())
		return
	} else if end != nil {
		rep = reply{Text: end.Text, Stop: "end_turn", Usage: UsageSpec{Input: 100, Output: 20}}
		if end.Tool != "" {
			_, n := p.engine.Position()
			id := fmt.Sprintf("toolu_%03d_1", n)
			if tag := callIDTag(p.opts.RunID, p.opts.Key); tag != "" {
				id = fmt.Sprintf("toolu_%s_%03d_1", tag, n)
			}
			rep.Tools = []toolUse{{ID: id, Name: end.Tool, Input: end.Input}}
			rep.Stop = "tool_use"
		}
	} else {
		rule, err := p.engine.Next(tc)
		if err != nil {
			fail(http.StatusInternalServerError, err.Error())
			return
		}
		_, n := p.engine.Position()
		if rep, err = p.buildReply(rule, n); err != nil {
			fail(http.StatusInternalServerError, "fake provider: "+err.Error())
			return
		}
		if done := p.effects(w, r, rule, bedrock, fail, record); done {
			return
		}
		p.respond(w, r, rule, rep, bedrock, turn.Model, record)
		return
	}
	p.respond(w, r, nil, rep, bedrock, turn.Model, record)
}

// capture stores the request body and returns its unique filename prefix.
func (p *Provider) capture(dialect string, body []byte) string {
	seq := providerCaptureSeq.Add(1)
	prefix := fmt.Sprintf("%04d-%06d", os.Getpid()%10000, seq)
	if p.opts.StateDir != "" {
		_ = os.WriteFile(filepath.Join(p.opts.StateDir, "captures", fmt.Sprintf("%s-%s.req.json", prefix, dialect)), body, 0o644)
	}
	return prefix
}

// effects applies the rule's transport-level behavior that precedes or
// replaces a normal answer. It reports true when the response is finished.
func (p *Provider) effects(w http.ResponseWriter, r *http.Request, rule *Rule, bedrock bool,
	fail func(int, string), record func(int, string, []byte)) bool {
	if q := rule.QuotaWindow; q != nil {
		p.quota(w, q, bedrock, record)
		return true
	}
	if c := rule.Crash; c != nil {
		if c.HTTPStatus != 0 {
			fail(c.HTTPStatus, "fake provider: scripted crash")
			return true
		}
		crashConn(w, bedrock)
		record(http.StatusOK, "sse", nil)
		return true
	}
	if s := rule.Stall; s != nil && s.Phase == "headers" {
		<-r.Context().Done()
		return true
	}
	if b := rule.PauseBarrier; b != nil {
		if err := p.bar.Reach(b.Barrier); err != nil {
			fail(http.StatusInternalServerError, err.Error())
			return true
		}
		if _, err := p.bar.Wait(r.Context(), b.Barrier, p.opts.PauseRequestPath); err != nil {
			return true
		}
	}
	return false
}

func (p *Provider) quota(w http.ResponseWriter, q *QuotaWindow, bedrock bool, record func(int, string, []byte)) {
	status := q.Status
	if status == "" {
		status = "rejected"
	}
	if q.RetryAfterMs > 0 {
		w.Header().Set("Retry-After", strconv.FormatFloat(float64(q.RetryAfterMs)/1000, 'f', -1, 64))
	}
	var payload []byte
	if bedrock {
		errType := "ThrottlingException"
		if q.Terminal && q.Kind == "service_quota" {
			errType = "ServiceQuotaExceededException"
		}
		w.Header().Set("x-amzn-errortype", errType)
		payload, _ = json.Marshal(map[string]string{"message": "fake provider: " + q.Kind + " window " + status})
	} else {
		payload, _ = json.Marshal(map[string]any{
			"error":    "fake provider: " + q.Kind + " window " + status,
			"terminal": q.Terminal,
			"rate_limit": map[string]any{
				"rateLimitType": q.Kind,
				"utilization":   q.Utilization,
				"status":        status,
				"resetsAt":      time.Now().Add(time.Duration(q.ResetAfterSec) * time.Second).Unix(),
			},
		})
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write(payload)
	record(http.StatusTooManyRequests, "err", payload)
}

// crashConn writes the start of a chunked 200 response, then drops the TCP
// connection mid-chunk.
func crashConn(w http.ResponseWriter, bedrock bool) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		return
	}
	conn, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	ctype := "text/event-stream"
	if bedrock {
		ctype = "application/vnd.amazon.eventstream"
	}
	_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: " + ctype + "\r\nTransfer-Encoding: chunked\r\n\r\n40\r\ndata: {\"type\":\"del")
	_ = buf.Flush()
	_ = conn.Close()
}

func (p *Provider) respond(w http.ResponseWriter, r *http.Request, rule *Rule, rep reply, bedrock bool, model string,
	record func(int, string, []byte)) {
	s := &sink{w: w}
	stall := ""
	if rule != nil && rule.Stall != nil {
		stall = rule.Stall.Phase
	}
	hold := func(phase string) bool {
		if stall != phase {
			return false
		}
		s.flush()
		<-r.Context().Done()
		return true
	}
	ext := "sse"
	if bedrock {
		ext = "eventstream"
		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		w.WriteHeader(http.StatusOK)
		frames, err := bedrockFrames(rep)
		if err != nil {
			return
		}
		for i, f := range frames {
			_, _ = s.Write(f)
			if i == 0 {
				if hold("body") {
					record(http.StatusOK, ext, s.buf.Bytes())
					return
				}
			}
		}
	} else {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		events := loopbackEvents(rep, model)
		if len(events) == 1 && stall == "body" {
			_, _ = s.Write([]byte(": stall\n\n"))
			if hold("body") {
				record(http.StatusOK, ext, s.buf.Bytes())
				return
			}
		}
		for i, ev := range events {
			raw, _ := json.Marshal(ev)
			_, _ = fmt.Fprintf(s, "data: %s\n\n", raw)
			s.flush()
			if i == 0 && len(events) > 1 {
				if hold("body") {
					record(http.StatusOK, ext, s.buf.Bytes())
					return
				}
			}
		}
	}
	s.flush()
	hold("after_settled")
	record(http.StatusOK, ext, s.buf.Bytes())
}

func loopbackEvents(rep reply, model string) []map[string]any {
	var events []map[string]any
	var content []map[string]any
	if rep.Thinking != "" {
		events = append(events, map[string]any{"type": "delta", "delta": map[string]any{"type": "thinking_delta", "delta": rep.Thinking}})
		content = append(content, map[string]any{"type": "thinking", "thinking": rep.Thinking})
	}
	if rep.Text != "" {
		events = append(events, map[string]any{"type": "delta", "delta": map[string]any{"type": "text_delta", "delta": rep.Text}})
		content = append(content, map[string]any{"type": "text", "text": rep.Text})
	}
	for _, t := range rep.Tools {
		raw, _ := json.Marshal(t.Input)
		content = append(content, map[string]any{"type": "tool_use", "id": t.ID, "name": t.Name, "input": json.RawMessage(raw)})
	}
	u := map[string]any{"input": rep.Usage.Input, "output": rep.Usage.Output, "totalTokens": rep.total()}
	if rep.Usage.CacheRead > 0 {
		u["cacheRead"] = rep.Usage.CacheRead
	}
	if rep.Usage.Reasoning > 0 {
		u["reasoning"] = rep.Usage.Reasoning
	}
	if rep.Usage.CostUSD != nil {
		u["costUsd"] = *rep.Usage.CostUSD
	}
	events = append(events, map[string]any{"type": "response", "response": map[string]any{
		"id": "msg-fake", "model": model, "content": content, "stop_reason": rep.Stop, "usage": u,
	}})
	return events
}

func bedrockFrames(rep reply) ([][]byte, error) {
	var frames [][]byte
	add := func(event string, payload any) error {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		f, err := encodeEventFrame(map[string]string{
			":event-type": event, ":content-type": "application/json", ":message-type": "event",
		}, raw)
		frames = append(frames, f)
		return err
	}
	type m = map[string]any
	if err := add("messageStart", m{"role": "assistant"}); err != nil {
		return nil, err
	}
	idx := 0
	block := func(start m, delta m) error {
		if start != nil {
			if err := add("contentBlockStart", m{"contentBlockIndex": idx, "start": start}); err != nil {
				return err
			}
		}
		if err := add("contentBlockDelta", m{"contentBlockIndex": idx, "delta": delta}); err != nil {
			return err
		}
		err := add("contentBlockStop", m{"contentBlockIndex": idx})
		idx++
		return err
	}
	if rep.Thinking != "" {
		if err := block(nil, m{"reasoningContent": m{"text": rep.Thinking}}); err != nil {
			return nil, err
		}
	}
	if rep.Text != "" {
		if err := block(nil, m{"text": rep.Text}); err != nil {
			return nil, err
		}
	}
	for _, t := range rep.Tools {
		raw, _ := json.Marshal(t.Input)
		if err := block(m{"toolUse": m{"toolUseId": t.ID, "name": t.Name}}, m{"toolUse": m{"input": string(raw)}}); err != nil {
			return nil, err
		}
	}
	stop := "end_turn"
	if rep.Stop == "tool_use" {
		stop = "tool_use"
	}
	if err := add("messageStop", m{"stopReason": stop}); err != nil {
		return nil, err
	}
	usage := m{"inputTokens": rep.Usage.Input, "outputTokens": rep.Usage.Output, "totalTokens": rep.total()}
	if rep.Usage.CacheRead > 0 {
		usage["cacheReadInputTokens"] = rep.Usage.CacheRead
	}
	if err := add("metadata", m{"usage": usage, "metrics": m{"latencyMs": 1}}); err != nil {
		return nil, err
	}
	return frames, nil
}

// encodeEventFrame writes one AWS eventstream frame: prelude (lengths + CRC32),
// string headers, payload, and a CRC32 over everything before it.
func encodeEventFrame(headers map[string]string, payload []byte) ([]byte, error) {
	var hb bytes.Buffer
	for _, k := range sortedKeys(headers) {
		v := headers[k]
		if len(k) == 0 || len(k) > 255 || len(v) > 65535 {
			return nil, fmt.Errorf("eventstream header %q is out of range", k)
		}
		hb.WriteByte(byte(len(k)))
		hb.WriteString(k)
		hb.WriteByte(7)
		var l [2]byte
		binary.BigEndian.PutUint16(l[:], uint16(len(v)))
		hb.Write(l[:])
		hb.WriteString(v)
	}
	total := 12 + hb.Len() + len(payload) + 4
	buf := make([]byte, 0, total)
	buf = binary.BigEndian.AppendUint32(buf, uint32(total))
	buf = binary.BigEndian.AppendUint32(buf, uint32(hb.Len()))
	buf = binary.BigEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf[:8]))
	buf = append(buf, hb.Bytes()...)
	buf = append(buf, payload...)
	buf = binary.BigEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf))
	return buf, nil
}

var sigv4Credential = regexp.MustCompile(`Credential=[^/,\s]+/\d{8}/[^/,\s]+/bedrock/aws4_request`)
var sigv4Signature = regexp.MustCompile(`Signature=[0-9a-f]{64}(\s|,|$)`)

// validateBedrockAuth accepts a bearer token or a structurally complete SigV4
// Authorization header scoped to the bedrock service. It does not recompute the
// signature: the fake holds no secret key.
func validateBedrockAuth(h http.Header) error {
	if err := (contracts.BedrockEventStreamContract{}).ValidateHeaders(h); err != nil {
		return err
	}
	auth := h.Get("Authorization")
	if strings.HasPrefix(auth, "Bearer ") {
		return nil
	}
	if !sigv4Credential.MatchString(auth) {
		return errors.New("SigV4 Credential scope is not <key>/<date>/<region>/bedrock/aws4_request")
	}
	if !sigv4Signature.MatchString(auth) {
		return errors.New("SigV4 Signature is not 64 hex digits")
	}
	if !strings.Contains(strings.ToLower(auth), "x-amz-date") && h.Get("X-Amz-Date") == "" {
		return errors.New("SigV4 request lacks X-Amz-Date")
	}
	return nil
}
