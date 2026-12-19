package main

import "testing"

func TestParseLiveActivity(t *testing.T) {
	cases := []struct {
		name, log, state, tool, target string
		partial                        bool
	}{
		{"running tool", `{"type":"turn_start"}
{"type":"tool_execution_start","toolName":"bash","args":{"command":"go  test ./..."}}
{"type":"tool_execution_update","toolName":"bash"}
`, "tool", "bash", "go test ./...", false},
		{"finished tool then waiting", `{"type":"tool_execution_start","toolName":"read","args":{"path":"a.go"}}
{"type":"tool_execution_end","toolName":"read"}
{"type":"request_start"}
`, "waiting", "read", "a.go", false},
		{"streaming", `{"type":"tool_execution_start","toolName":"edit","args":{"file_path":"b.go"}}
{"type":"tool_execution_end"}
{"type":"message_update","assistantMessageEvent":{"type":"text_delta"}}
`, "streaming", "edit", "b.go", false},
		{"thinking with half-written tail", `{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta"}}
{"type":"message_upd`, "thinking", "", "", false},
		{"partial first line skipped", `ool_execution_start","toolName":"x"}
{"type":"message_update","assistantMessageEvent":{"type":"text_delta"}}
`, "streaming", "", "", true},
	}
	for _, c := range cases {
		got := parseLiveActivity([]byte(c.log), c.partial)
		if got.State != c.state || got.Tool != c.tool || got.Target != c.target {
			t.Errorf("%s: got %+v, want %s/%s/%s", c.name, got, c.state, c.tool, c.target)
		}
	}
}
