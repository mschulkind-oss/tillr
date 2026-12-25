package run

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"time"
)

// DefaultToolCallStallThreshold is the default number of consecutive identical
// or short-cycle tool calls observed in a run's normalized JSONL stream before
// the runner terminates the stuck run. It sits above Pi's 6-call in-session
// recovery so Pi's own recovery and LoopDetectedEvent handling run first.
const DefaultToolCallStallThreshold = 8

type toolCallStall struct {
	RepeatingCall
	Threshold   int
	Period      int
	Repetitions int
}

type toolCallEntry struct {
	tool       string
	args       string
	argsDigest string
	sig        string
}

type toolCallStallDetector struct {
	threshold  int
	seenIDs    map[string]struct{}
	history    []toolCallEntry
	bashStarts map[string]time.Time
	// callSigs maps the ID of each counted call to its signature until that call's
	// result arrives, so a result can be attributed to the call it answers.
	callSigs map[string]string
	// results holds, per signature, the digest of the last result seen for it. It
	// survives a cleared history (D-WO7).
	results map[string][sha256.Size]byte
}

func newToolCallStallDetector(threshold int) *toolCallStallDetector {
	if threshold < 0 {
		return nil
	}
	if threshold == 0 {
		threshold = DefaultToolCallStallThreshold
	}
	return &toolCallStallDetector{
		threshold: threshold,
		seenIDs:   make(map[string]struct{}),
		callSigs:  make(map[string]string),
		results:   make(map[string][sha256.Size]byte),
	}
}

// observeResults applies D-WO7 to each result the line carries. A result is read only
// when it answers a call this detector counted; a result for any other ID, such as a
// subagent's, is ignored. The first result for a signature clears nothing. A later
// result whose digest differs from the signature's last one clears the counted history.
func (d *toolCallStallDetector) observeResults(line []byte) {
	for _, r := range extractToolResults(line) {
		sig, counted := d.callSigs[r.callID]
		if !counted {
			continue
		}
		delete(d.callSigs, r.callID)
		digest := resultDigest(r.content, r.isError)
		prev, seen := d.results[sig]
		d.results[sig] = digest
		if seen && prev != digest {
			d.history = nil
		}
	}
}

// A completed, long-running shell call breaks a rapid-repeat streak. Match execution
// events rather than assistant messages, whose tool calls may not have started yet.
func (d *toolCallStallDetector) noteToolExecution(event, tool, callID string, at time.Time) {
	const longShellCall = time.Minute
	switch event {
	case "tool_execution_start":
		if callID == "" || !strings.EqualFold(tool, "bash") {
			return
		}
		if d.bashStarts == nil {
			d.bashStarts = make(map[string]time.Time)
		}
		if _, seen := d.bashStarts[callID]; !seen {
			d.bashStarts[callID] = at
		}
	case "tool_execution_end":
		if started, ok := d.bashStarts[callID]; ok {
			delete(d.bashStarts, callID)
			if at.Sub(started) >= longShellCall {
				d.history = nil
			}
		}
	case "agent_start", "agent_end", "agent_settled":
		clear(d.bashStarts)
	}
}

func (d *toolCallStallDetector) observeLine(line []byte) *toolCallStall {
	if d == nil {
		return nil
	}
	d.observeResults(line)
	calls := extractNormalizedToolCalls(line)
	for _, call := range calls {
		if call.id != "" {
			if _, seen := d.seenIDs[call.id]; seen {
				continue
			}
			d.seenIDs[call.id] = struct{}{}
		}
		quoted, digest := canonicalToolArgs(call.rawArgs)
		name := strings.TrimSpace(call.tool)
		if name == "" {
			name = "unnamed tool"
		}
		sig := name + "\x00" + digest
		d.history = append(d.history, toolCallEntry{
			tool:       name,
			args:       quoted,
			argsDigest: digest,
			sig:        sig,
		})
		if call.id != "" {
			d.callSigs[call.id] = sig
		}
		if stall := d.detect(); stall != nil {
			return stall
		}
	}
	return nil
}

func (d *toolCallStallDetector) detect() *toolCallStall {
	n := len(d.history)
	if n == 0 {
		return nil
	}
	last := d.history[n-1]

	// 1. Consecutive identical tool calls.
	streak := 1
	for i := n - 2; i >= 0; i-- {
		if d.history[i].sig != last.sig {
			break
		}
		streak++
	}
	if streak >= d.threshold {
		return &toolCallStall{
			RepeatingCall: RepeatingCall{
				Tool:       last.tool,
				Args:       last.args,
				ArgsDigest: last.argsDigest,
				Streak:     streak,
				Action:     "ended",
				Shape:      "identical",
			},
			Threshold: d.threshold,
		}
	}

	// 2. Repeating non-progressing short cycles of period 2 or 3.
	for period := 2; period <= 3; period++ {
		reps := (d.threshold + period - 1) / period
		if reps < 3 {
			reps = 3
		}
		need := reps * period
		if n < need {
			continue
		}
		base := n - need
		pattern := d.history[base : base+period]
		if !hasDistinctSignatures(pattern) {
			continue
		}
		matched := true
		for i := period; i < need; i++ {
			if d.history[base+i].sig != pattern[i%period].sig {
				matched = false
				break
			}
		}
		if matched {
			return &toolCallStall{
				RepeatingCall: RepeatingCall{
					Tool:       last.tool,
					Args:       last.args,
					ArgsDigest: last.argsDigest,
					Streak:     need,
					Action:     "ended",
					Shape:      "cycle",
				},
				Threshold:   d.threshold,
				Period:      period,
				Repetitions: reps,
			}
		}
	}
	return nil
}

func hasDistinctSignatures(entries []toolCallEntry) bool {
	if len(entries) < 2 {
		return false
	}
	first := entries[0].sig
	for _, e := range entries[1:] {
		if e.sig != first {
			return true
		}
	}
	return false
}

// rawToolResult is one finished call's output as a stream line carries it: the ID of the
// call it answers, the raw result content, and the error flag. Content is absent when the
// line carries no output.
type rawToolResult struct {
	callID  string
	content json.RawMessage
	isError bool
}

// extractToolResults reads Claude's tool_result blocks in user lines and Pi's
// tool_execution_end output. Other lines carry no result.
func extractToolResults(line []byte) []rawToolResult {
	var e struct {
		Type       string          `json:"type"`
		ToolCallID string          `json:"toolCallId"`
		Result     json.RawMessage `json:"result"`
		IsError    bool            `json:"isError"`
		Message    *struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &e) != nil {
		return nil
	}
	switch e.Type {
	case "tool_execution_end":
		if e.ToolCallID == "" || len(bytesTrimSpace(e.Result)) == 0 {
			return nil
		}
		return []rawToolResult{{callID: e.ToolCallID, content: e.Result, isError: e.IsError}}
	case "user":
		if e.Message == nil {
			return nil
		}
		var blocks []struct {
			Type      string          `json:"type"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
			IsError   bool            `json:"is_error"`
		}
		if json.Unmarshal(e.Message.Content, &blocks) != nil {
			return nil
		}
		var out []rawToolResult
		for _, b := range blocks {
			if b.Type != "tool_result" || b.ToolUseID == "" || len(bytesTrimSpace(b.Content)) == 0 {
				continue
			}
			out = append(out, rawToolResult{callID: b.ToolUseID, content: b.Content, isError: b.IsError})
		}
		return out
	default:
		return nil
	}
}

// resultDigest fingerprints a result's content, compacted so that formatting alone does
// not count as a change, together with its error flag.
func resultDigest(content json.RawMessage, isError bool) [sha256.Size]byte {
	var buf bytes.Buffer
	if isError {
		buf.WriteByte(1)
	} else {
		buf.WriteByte(0)
	}
	if json.Compact(&buf, content) != nil {
		buf.Write(content)
	}
	return sha256.Sum256(buf.Bytes())
}

type rawNormalizedToolCall struct {
	id      string
	tool    string
	rawArgs json.RawMessage
}

type streamToolMessage struct {
	Role    string `json:"role"`
	Content []struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Input     json.RawMessage `json:"input"`
	} `json:"content"`
}

func extractNormalizedToolCalls(line []byte) []rawNormalizedToolCall {
	var e struct {
		Type            string              `json:"type"`
		ParentToolUseID string              `json:"parent_tool_use_id"`
		ID              string              `json:"id"`
		CallID          string              `json:"call_id"`
		ToolCallID      string              `json:"toolCallId"`
		Tool            string              `json:"tool"`
		ToolName        string              `json:"toolName"`
		Name            string              `json:"name"`
		Args            json.RawMessage     `json:"args"`
		Arguments       json.RawMessage     `json:"arguments"`
		Input           json.RawMessage     `json:"input"`
		Message         *streamToolMessage  `json:"message"`
		Messages        []streamToolMessage `json:"messages"`
	}
	if json.Unmarshal(line, &e) != nil {
		return nil
	}

	switch e.Type {
	case "tool_execution_start", "tool_call", "tool_call_start":
		id := firstNonEmpty(e.ToolCallID, e.CallID, e.ID)
		tool := firstNonEmpty(e.ToolName, e.Tool, e.Name)
		rawArgs := firstNonEmptyJSON(e.Args, e.Arguments, e.Input)
		return []rawNormalizedToolCall{{id: id, tool: tool, rawArgs: rawArgs}}
	case "assistant":
		if e.ParentToolUseID != "" || e.Message == nil {
			return nil
		}
		return extractMessageToolCalls(e.Message)
	case "message", "message_update", "message_end", "turn_end":
		if e.Message == nil {
			return nil
		}
		return extractMessageToolCalls(e.Message)
	case "agent_end":
		var out []rawNormalizedToolCall
		for i := range e.Messages {
			out = append(out, extractMessageToolCalls(&e.Messages[i])...)
		}
		return out
	default:
		return nil
	}
}

func extractMessageToolCalls(msg *streamToolMessage) []rawNormalizedToolCall {
	if msg == nil || msg.Role != "assistant" {
		return nil
	}
	var out []rawNormalizedToolCall
	for _, block := range msg.Content {
		if block.Type != "toolCall" && block.Type != "tool_use" {
			continue
		}
		rawArgs := firstNonEmptyJSON(block.Arguments, block.Input)
		out = append(out, rawNormalizedToolCall{
			id:      block.ID,
			tool:    block.Name,
			rawArgs: rawArgs,
		})
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func firstNonEmptyJSON(vals ...json.RawMessage) json.RawMessage {
	for _, v := range vals {
		if len(bytesTrimSpace(v)) > 0 {
			return v
		}
	}
	return nil
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}
