package extract

import "testing"

func TestValidateProbeOutput(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		backend string
		stream  string
		wantErr bool
	}{
		{
			name:    "pi valid",
			backend: "pi",
			stream:  `{"type":"turn_end","message":{"role":"assistant","stopReason":"stop"}}` + "\n" + `{"type":"agent_end","messages":[{"role":"assistant","stopReason":"stop"}]}`,
		},
		{
			name:    "pi stream error",
			backend: "pi",
			stream:  `{"type":"error","message":"rate limit"}`,
			wantErr: true,
		},
		{
			name:    "pi stopReason error",
			backend: "pi",
			stream:  `{"type":"agent_end","messages":[{"role":"assistant","stopReason":"error","errorMessage":"auth failed"}]}`,
			wantErr: true,
		},
		{
			name:    "pi message error survives incomplete final snapshot",
			backend: "pi",
			stream:  `{"type":"message","message":{"role":"assistant","stopReason":"error","errorMessage":"auth failed"}}` + "\n" + `{"type":"agent_end","messages":[{"role":"assistant"}]}`,
			wantErr: true,
		},
		{
			name:    "claude valid",
			backend: "claude",
			stream:  `{"type":"system","subtype":"init"}` + "\n" + `{"type":"result","subtype":"success","is_error":false,"result":"ok"}`,
		},
		{
			name:    "claude zero-exit is_error",
			backend: "claude",
			stream:  `{"type":"result","subtype":"success","is_error":true,"result":"API Error: 401"}`,
			wantErr: true,
		},
		{
			name:    "claude api error message",
			backend: "claude",
			stream:  `{"type":"assistant","is_api_error_message":true,"error":"rate_limit"}` + "\n" + `{"type":"result","subtype":"success","is_error":false}`,
			wantErr: true,
		},
		{
			name:    "agy valid",
			backend: "agy",
			stream:  `{"status":"SUCCESS","response":"ok","usage":{"input_tokens":5,"output_tokens":1}}`,
		},
		{
			name:    "agy empty timeout envelope",
			backend: "agy",
			stream:  `{"status":"SUCCESS","response":"","usage":{"input_tokens":0,"output_tokens":0}}`,
			wantErr: true,
		},
		{
			name:    "agy error status",
			backend: "agy",
			stream:  `{"status":"ERROR","error":"bad model"}`,
			wantErr: true,
		},
		{
			name:    "muse valid",
			backend: "muse",
			stream:  `muse: workspace root: /tmp` + "\n" + `{"payload_type":"run.terminal.completed","payload":{"kind":"run_terminal","terminal":"completed","reason":null}}`,
		},
		{
			name:    "muse terminal failed",
			backend: "muse",
			stream:  `{"payload_type":"run.terminal.failed","payload":{"kind":"run_terminal","terminal":"failed","reason":"upstream error"}}`,
			wantErr: true,
		},
		{
			name:    "native valid",
			backend: "native",
			stream:  `{"type":"message_end","message":{"role":"assistant","stopReason":"end_turn"}}` + "\n" + `{"type":"agent_settled","aborted":false}`,
		},
		{
			name:    "native stopReason error",
			backend: "native",
			stream:  `{"type":"message_end","message":{"role":"assistant","stopReason":"error"}}` + "\n" + `{"type":"agent_settled","aborted":false}`,
			wantErr: true,
		},
		{
			name:    "native aborted",
			backend: "native",
			stream:  `{"type":"agent_settled","aborted":true}`,
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateProbeOutput(tc.backend, tc.stream)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.name, err)
			}
		})
	}
}
