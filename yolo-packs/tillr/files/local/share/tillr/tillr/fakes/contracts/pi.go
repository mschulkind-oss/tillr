package contracts

import (
	"encoding/json"
	"errors"
	"fmt"
)

// PiDialectContract validates `pi --print --mode json` output: a leading
// session record (version 3), message_start -> message_update* -> message_end
// balanced per message id, tool_execution_start/end paired per toolCallId,
// turn_end records carrying the full usage block, and one terminal: parked,
// loop_detected (followed by agent_end) or agent_end. A stream that stops
// before any terminal is a crash and is accepted as a prefix.
type PiDialectContract struct{}

func (PiDialectContract) Dialect() string { return "pi" }
func (PiDialectContract) Name() string    { return "PiDialectContract" }

var piUsageKeys = []string{"input", "output", "cacheRead", "cacheWrite", "reasoning", "totalTokens"}

func (PiDialectContract) Validate(data []byte) (Summary, error) {
	lines, err := parseJSONLines(data, nil)
	if err != nil {
		return Summary{}, err
	}
	first := lines[0]
	if first.obj["type"] != "session" {
		return Summary{}, fmt.Errorf("line %d: first record must be type \"session\"", first.n)
	}
	if err := requireAll("session", first.obj,
		keyRule{"version", func(v any) bool { return v == float64(3) }, "3"},
		keyRule{"id", isUUID, "a UUID"},
		keyRule{"timestamp", isRFC3339, "an RFC 3339 timestamp"},
		keyRule{"cwd", isString, "a string"}); err != nil {
		return Summary{}, err
	}
	var (
		messages = map[string]bool{} // message id -> still open
		tools    = map[string]bool{} // toolCallId -> still open
		terminal string
		looped   bool
	)
	for _, l := range lines[1:] {
		where := fmt.Sprintf("line %d", l.n)
		typ, _ := l.obj["type"].(string)
		if typ == "" {
			return Summary{}, fmt.Errorf("%s: missing string key \"type\"", where)
		}
		if terminal != "" {
			return Summary{}, fmt.Errorf("%s: %q record after terminal %q", where, typ, terminal)
		}
		if looped && typ != "agent_end" {
			return Summary{}, fmt.Errorf("%s: %q record after loop_detected, which only agent_end may follow", where, typ)
		}
		switch typ {
		case "session":
			return Summary{}, fmt.Errorf("%s: second session record", where)
		case "message_start", "message_update", "message_end":
			msg := child(l.obj, "message")
			id, _ := msg["id"].(string)
			if id == "" {
				return Summary{}, fmt.Errorf("%s: %s needs message.id", where, typ)
			}
			open, known := messages[id]
			switch typ {
			case "message_start":
				if known {
					return Summary{}, fmt.Errorf("%s: message %q started twice", where, id)
				}
				messages[id] = true
			case "message_update":
				if !known || !open {
					return Summary{}, fmt.Errorf("%s: message_update for %q outside message_start..message_end", where, id)
				}
			default:
				if !known || !open {
					return Summary{}, fmt.Errorf("%s: message_end for %q with no open message_start", where, id)
				}
				messages[id] = false
			}
		case "tool_execution_start":
			id, _ := l.obj["toolCallId"].(string)
			if id == "" {
				return Summary{}, fmt.Errorf("%s: tool_execution_start needs toolCallId", where)
			}
			if _, dup := tools[id]; dup {
				return Summary{}, fmt.Errorf("%s: toolCallId %q started twice", where, id)
			}
			tools[id] = true
		case "tool_execution_end":
			id, _ := l.obj["toolCallId"].(string)
			if !tools[id] {
				return Summary{}, fmt.Errorf("%s: tool_execution_end for %q with no open tool_execution_start", where, id)
			}
			tools[id] = false
		case "turn_end":
			if err := checkPiUsage(where, l.obj); err != nil {
				return Summary{}, err
			}
		case "loop_detected":
			looped = true
		case "agent_end":
			terminal = "agent_end"
			if looped {
				terminal = "loop_detected"
			}
		case "parked":
			terminal = "parked"
		}
	}
	if terminal != "" && terminal != "parked" {
		for id, open := range messages {
			if open {
				return Summary{}, fmt.Errorf("message %q was never ended before %s", id, terminal)
			}
		}
	}
	if terminal != "" && terminal != "parked" {
		for id, open := range tools {
			if open {
				return Summary{}, fmt.Errorf("tool call %q never ended before %s", id, terminal)
			}
		}
	}
	if looped && terminal == "" {
		terminal = "loop_detected"
	}
	return Summary{Terminal: terminal, Records: len(lines)}, nil
}

func checkPiUsage(where string, obj object) error {
	usage := child(child(obj, "message"), "usage")
	if usage == nil {
		return fmt.Errorf("%s: turn_end needs message.usage", where)
	}
	for _, k := range piUsageKeys {
		if err := require(where+" usage", usage, k, isNumber, "a number"); err != nil {
			return err
		}
	}
	cost := child(usage, "cost")
	if cost == nil {
		return errors.New(where + ": turn_end usage needs a cost object")
	}
	return require(where+" usage.cost", cost, "total", isNumber, "a number")
}

// ValidateLandingOffer checks the landing-offer.json a parked pi run writes.
// It must be one non-empty JSON object.
func ValidateLandingOffer(data []byte) error {
	var obj object
	if err := json.Unmarshal(data, &obj); err != nil || len(obj) == 0 {
		return errors.New("landing-offer.json must be one non-empty JSON object")
	}
	return nil
}
