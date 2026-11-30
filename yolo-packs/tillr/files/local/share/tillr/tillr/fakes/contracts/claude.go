package contracts

import (
	"fmt"
	"strings"
)

// ClaudeDialectContract validates `claude -p --output-format stream-json`
// output: one system/init record, assistant and user records tied to its
// session, tool_result records answering earlier tool_use ids, optional
// rate_limit_event records, and a terminal result record. A stream that ends
// with an open mcp__tillr__* tool_use is a deferred (parked) run.
type ClaudeDialectContract struct{}

func (ClaudeDialectContract) Dialect() string { return "claude" }
func (ClaudeDialectContract) Name() string    { return "ClaudeDialectContract" }

func (ClaudeDialectContract) Validate(data []byte) (Summary, error) {
	lines, err := parseJSONLines(data, nil)
	if err != nil {
		return Summary{}, err
	}
	var (
		session  string
		sawInit  bool
		open     = map[string]string{} // tool_use id -> tool name
		seen     = map[string]bool{}
		terminal string
	)
	for _, l := range lines {
		where := fmt.Sprintf("line %d", l.n)
		if terminal != "" {
			return Summary{}, fmt.Errorf("%s: record after the terminal result", where)
		}
		typ, _ := l.obj["type"].(string)
		if typ == "" {
			return Summary{}, fmt.Errorf("%s: missing string key \"type\"", where)
		}
		if typ != "system" && !sawInit {
			return Summary{}, fmt.Errorf("%s: %q record before system/init", where, typ)
		}
		switch typ {
		case "system":
			if err := require(where, l.obj, "subtype", isString, "a string"); err != nil {
				return Summary{}, err
			}
			if l.obj["subtype"] != "init" {
				continue
			}
			if sawInit {
				return Summary{}, fmt.Errorf("%s: second system/init", where)
			}
			if err := requireAll(where, l.obj,
				keyRule{"session_id", isUUID, "a UUID"},
				keyRule{"model", nonEmptyString, "a non-empty string"}); err != nil {
				return Summary{}, err
			}
			for _, k := range []string{"tools", "mcp_servers"} {
				if v, ok := l.obj[k]; ok && !isArray(v) {
					return Summary{}, fmt.Errorf("%s: key %q must be an array", where, k)
				}
			}
			if v, ok := l.obj["permissionMode"]; ok && !isString(v) {
				return Summary{}, fmt.Errorf("%s: key \"permissionMode\" must be a string", where)
			}
			sawInit = true
			session, _ = l.obj["session_id"].(string)
		case "assistant":
			if err := checkSession(where, l.obj, session); err != nil {
				return Summary{}, err
			}
			msg := child(l.obj, "message")
			if msg == nil {
				return Summary{}, fmt.Errorf("%s: missing object key \"message\"", where)
			}
			if err := requireAll(where+" message", msg,
				keyRule{"id", nonEmptyString, "a non-empty string"},
				keyRule{"role", func(v any) bool { return v == "assistant" }, `"assistant"`},
				keyRule{"content", isArray, "an array"},
				keyRule{"usage", isObject, "an object"}); err != nil {
				return Summary{}, err
			}
			for _, b := range msg["content"].([]any) {
				blk, _ := b.(object)
				if blk["type"] != "tool_use" {
					continue
				}
				id, _ := blk["id"].(string)
				name, _ := blk["name"].(string)
				if id == "" || name == "" {
					return Summary{}, fmt.Errorf("%s: tool_use needs an id and a name", where)
				}
				if seen[id] {
					return Summary{}, fmt.Errorf("%s: duplicate tool_use id %q", where, id)
				}
				seen[id] = true
				open[id] = name
			}
		case "user":
			if err := checkSession(where, l.obj, session); err != nil {
				return Summary{}, err
			}
			msg := child(l.obj, "message")
			content, _ := msg["content"].([]any)
			if msg == nil || msg["role"] != "user" || content == nil {
				return Summary{}, fmt.Errorf("%s: user record needs message.role \"user\" and message.content", where)
			}
			for _, b := range content {
				blk, _ := b.(object)
				if blk["type"] != "tool_result" {
					continue
				}
				id, _ := blk["tool_use_id"].(string)
				if _, ok := open[id]; !ok {
					return Summary{}, fmt.Errorf("%s: tool_result answers %q, which is not an open tool_use", where, id)
				}
				delete(open, id)
			}
		case "rate_limit_event":
			info := child(l.obj, "rate_limit_info")
			if info == nil {
				return Summary{}, fmt.Errorf("%s: missing object key \"rate_limit_info\"", where)
			}
			if err := requireAll(where+" rate_limit_info", info,
				keyRule{"status", nonEmptyString, "a non-empty string"},
				keyRule{"rateLimitType", nonEmptyString, "a non-empty string"},
				keyRule{"resetsAt", isNumber, "a number"}); err != nil {
				return Summary{}, err
			}
		case "result":
			if err := checkSession(where, l.obj, session); err != nil {
				return Summary{}, err
			}
			if err := requireAll(where, l.obj,
				keyRule{"subtype", isString, "a string"},
				keyRule{"is_error", isBool, "a boolean"},
				keyRule{"result", isString, "a string"},
				keyRule{"total_cost_usd", isNumber, "a number"},
				keyRule{"num_turns", isInteger, "an integer"},
				keyRule{"usage", isObject, "an object"}); err != nil {
				return Summary{}, err
			}
			if len(open) > 0 {
				return Summary{}, fmt.Errorf("%s: result while tool_use ids are unanswered: %v", where, openIDs(open))
			}
			terminal = "result"
		default:
			// Other record kinds (stream events, hook output) are tolerated.
		}
	}
	if !sawInit {
		return Summary{}, fmt.Errorf("no system/init record")
	}
	if terminal == "" && len(open) > 0 {
		for _, name := range open {
			if !strings.HasPrefix(name, "mcp__tillr__") {
				return Summary{}, fmt.Errorf("stream ends with an open %q tool_use that is not a deferred mcp__tillr__ call", name)
			}
		}
		terminal = "deferred"
	}
	return Summary{Terminal: terminal, Records: len(lines)}, nil
}

func checkSession(where string, obj object, session string) error {
	got, ok := obj["session_id"].(string)
	if !ok {
		return fmt.Errorf("%s: missing string key \"session_id\"", where)
	}
	if got != session {
		return fmt.Errorf("%s: session_id %q differs from system/init session_id %q", where, got, session)
	}
	return nil
}

func openIDs(open map[string]string) []string {
	ids := make([]string, 0, len(open))
	for id := range open {
		ids = append(ids, id)
	}
	return ids
}
