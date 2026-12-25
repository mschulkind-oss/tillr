package run

import (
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
		d.history = append(d.history, toolCallEntry{
			tool:       name,
			args:       quoted,
			argsDigest: digest,
			sig:        name + "\x00" + digest,
		})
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
