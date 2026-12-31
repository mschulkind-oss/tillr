package extract

import (
	"fmt"
	"strings"
)

// ValidateProbeOutput verifies that a --probe harness stream represents a
// non-error single-turn completion. Harnesses that emit an error envelope
// while exiting 0 are rejected.
func ValidateProbeOutput(backend, streamText string) error {
	switch backend {
	case "pi":
		return validatePiProbe(streamText)
	case "claude":
		return validateClaudeProbe(streamText)
	case "agy":
		return validateAgyProbe(streamText)
	case "muse":
		return validateMuseProbe(streamText)
	case "native":
		return validateNativeProbe(streamText)
	default:
		return fmt.Errorf("probe-check: unsupported backend %q", backend)
	}
}

func validatePiProbe(streamText string) error {
	records, _ := Records(streamText)
	if len(records) == 0 {
		return fmt.Errorf("pi probe produced no JSON events")
	}
	var lastAssistant map[string]any
	sawCompletion := false
	noteAssistant := func(msg map[string]any) {
		if role, _ := asString(msg["role"]); role == "assistant" {
			sawCompletion = true
			if stop, _ := asString(msg["stopReason"]); stop != "" {
				lastAssistant = msg
			}
		}
	}
	for _, rec := range records {
		kind, _ := asString(rec["type"])
		switch kind {
		case "error":
			msg, _ := asString(rec["message"])
			if strings.TrimSpace(msg) == "" {
				msg = "pi stream reported an error"
			}
			return fmt.Errorf("pi probe error: %s", msg)
		case "message", "message_end", "turn_end":
			noteAssistant(asMap(rec["message"]))
			if kind == "turn_end" {
				sawCompletion = true
			}
		case "agent_end":
			sawCompletion = true
			if msgs, ok := rec["messages"].([]any); ok {
				for i := len(msgs) - 1; i >= 0; i-- {
					msg := asMap(msgs[i])
					if role, _ := asString(msg["role"]); role == "assistant" {
						noteAssistant(msg)
						break
					}
				}
			}
		}
	}
	if lastAssistant != nil {
		if stop, _ := asString(lastAssistant["stopReason"]); stop == "error" || stop == "aborted" {
			msg, _ := asString(lastAssistant["errorMessage"])
			if strings.TrimSpace(msg) == "" {
				msg = "assistant stopReason=" + stop
			}
			return fmt.Errorf("pi probe error: %s", msg)
		}
	}
	if !sawCompletion {
		return fmt.Errorf("pi probe produced no completion event")
	}
	return nil
}

func validateClaudeProbe(streamText string) error {
	records, _ := Records(streamText)
	if len(records) == 0 {
		return fmt.Errorf("claude probe produced no JSON events")
	}
	var resultRec map[string]any
	for _, rec := range records {
		kind, _ := asString(rec["type"])
		switch kind {
		case "assistant":
			if isErr, _ := rec["is_api_error_message"].(bool); isErr {
				errCode, _ := asString(rec["error"])
				if errCode == "" {
					errCode = "api_error"
				}
				return fmt.Errorf("claude probe error: %s", errCode)
			}
			if errCode, _ := asString(rec["error"]); errCode != "" {
				return fmt.Errorf("claude probe error: %s", errCode)
			}
		case "result":
			resultRec = rec
		}
	}
	if resultRec == nil {
		return fmt.Errorf("claude probe produced no result event")
	}
	if isErr, _ := resultRec["is_error"].(bool); isErr {
		msg, _ := asString(resultRec["result"])
		if strings.TrimSpace(msg) == "" {
			msg, _ = asString(resultRec["api_error"])
		}
		if strings.TrimSpace(msg) == "" {
			msg = "result is_error=true"
		}
		return fmt.Errorf("claude probe error: %s", msg)
	}
	if sub, _ := asString(resultRec["subtype"]); sub != "" && sub != "success" {
		return fmt.Errorf("claude probe ended with subtype %q", sub)
	}
	return nil
}

func validateAgyProbe(streamText string) error {
	env := agyEnvelope(streamText)
	if env == nil {
		return fmt.Errorf("agy probe did not emit a JSON envelope")
	}
	status, _ := asString(env["status"])
	if status != "SUCCESS" {
		if msg, _ := asString(env["error"]); strings.TrimSpace(msg) != "" {
			return fmt.Errorf("agy probe status=%q: %s", status, msg)
		}
		return fmt.Errorf("agy probe status=%q", status)
	}
	if msg, _ := asString(env["error"]); strings.TrimSpace(msg) != "" {
		return fmt.Errorf("agy probe error: %s", msg)
	}
	text, _ := asString(env["response"])
	var tokens int64
	if usage := asMap(env["usage"]); usage != nil {
		for _, key := range agyUsageCounters {
			if v, ok := asFloat(usage[key]); ok {
				tokens += int64(v)
			}
		}
	}
	if strings.TrimSpace(text) == "" && tokens == 0 {
		return fmt.Errorf("agy probe returned empty response with zero usage")
	}
	return nil
}

func validateMuseProbe(streamText string) error {
	records, _ := Records(streamText)
	if len(records) == 0 {
		return fmt.Errorf("muse probe produced no JSON events")
	}
	sawCompleted := false
	for _, rec := range records {
		pt, _ := asString(rec["payload_type"])
		payload := asMap(rec["payload"])
		if strings.HasPrefix(pt, "run.terminal.") {
			if pt == "run.terminal.completed" {
				if payload != nil {
					if reason, _ := asString(payload["reason"]); strings.TrimSpace(reason) != "" {
						return fmt.Errorf("muse probe error: %s", reason)
					}
					if term, _ := asString(payload["terminal"]); term != "" && term != "completed" {
						return fmt.Errorf("muse probe terminal=%q", term)
					}
				}
				sawCompleted = true
			} else {
				reason := ""
				if payload != nil {
					reason, _ = asString(payload["reason"])
				}
				if strings.TrimSpace(reason) == "" {
					reason = pt
				}
				return fmt.Errorf("muse probe error: %s", reason)
			}
		}
	}
	if !sawCompleted {
		return fmt.Errorf("muse probe produced no run.terminal.completed event")
	}
	return nil
}

func validateNativeProbe(streamText string) error {
	records, _ := Records(streamText)
	if len(records) == 0 {
		return fmt.Errorf("native probe produced no JSON events")
	}
	sawSettled := false
	for _, rec := range records {
		kind, _ := asString(rec["type"])
		switch kind {
		case "error":
			msg, _ := asString(rec["message"])
			if strings.TrimSpace(msg) == "" {
				msg = "native stream reported an error"
			}
			return fmt.Errorf("native probe error: %s", msg)
		case "message_end":
			if msg := asMap(rec["message"]); msg != nil {
				if stop, _ := asString(msg["stopReason"]); stop == "error" || stop == "aborted" {
					return fmt.Errorf("native probe stopReason=%s", stop)
				}
			}
		case "agent_settled":
			if aborted, _ := rec["aborted"].(bool); aborted {
				return fmt.Errorf("native probe aborted")
			}
			sawSettled = true
		}
	}
	if !sawSettled {
		return fmt.Errorf("native probe produced no agent_settled event")
	}
	return nil
}
