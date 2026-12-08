package escalation

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestCompileAppliesDefaults(t *testing.T) {
	raw := `
schema = 1
domain = "chart"

[ladder.default]
rungs = ["worker", "reviewer", "owner"]
direct_to_owner = ["access", "owner"]

[retry.default]

[[holds]]
id = "schema-check-stalled"
class = "waits on work"
where = "queue"
mover = "reviewer"
handler_kind = "designer"
handler_id = "seat:designer"
sm_state = "held"
`
	sp, err := ParseBytes("escalation/default.toml", []byte(raw))
	if err != nil {
		t.Fatalf("ParseBytes failed: %v", err)
	}
	compiled, err := CompileFiles([]LoadedFile{{File: "escalation/default.toml", Spec: sp}})
	if err != nil {
		t.Fatalf("CompileFiles failed: %v", err)
	}

	lad := compiled.Ladders["default"]
	if lad.OptionalRungs == nil || len(lad.OptionalRungs) != 0 {
		t.Fatalf("OptionalRungs = %#v, want non-nil empty slice", lad.OptionalRungs)
	}

	ret := compiled.Retries["default"]
	if ret.MaxAttempts != 3 {
		t.Fatalf("MaxAttempts = %d, want 3", ret.MaxAttempts)
	}
	wantBackoff := []string{"10s", "30s", "90s"}
	if !reflect.DeepEqual(ret.Backoff, wantBackoff) {
		t.Fatalf("Backoff = %v, want %v", ret.Backoff, wantBackoff)
	}
	wantDurs := []time.Duration{10 * time.Second, 30 * time.Second, 90 * time.Second}
	if !reflect.DeepEqual(ret.BackoffDurations, wantDurs) {
		t.Fatalf("BackoffDurations = %v, want %v", ret.BackoffDurations, wantDurs)
	}
	if ret.OnExhausted != "escalate:owner" {
		t.Fatalf("OnExhausted = %q, want escalate:owner", ret.OnExhausted)
	}

	if len(compiled.Holds) != 1 || compiled.Holds[0].MatchPrefix != false {
		t.Fatalf("Holds = %+v, want MatchPrefix=false", compiled.Holds)
	}
}

func TestCompileRejectsUnknownKeysAndDegenerateInputs(t *testing.T) {
	tests := []struct {
		name    string
		toml    string
		wantErr string
	}{
		{
			name: "unknown top-level key",
			toml: `
schema = 1
domain = "chart"
extra_key = true
[ladder.default]
rungs = ["worker", "owner"]
direct_to_owner = ["access", "owner"]
`,
			wantErr: "escalation/default.toml:",
		},
		{
			name: "empty rungs",
			toml: `
schema = 1
domain = "chart"
[ladder.default]
rungs = []
direct_to_owner = ["access", "owner"]
`,
			wantErr: "rungs must be non-empty",
		},
		{
			name: "ladder not ending in owner",
			toml: `
schema = 1
domain = "chart"
[ladder.default]
rungs = ["worker", "reviewer"]
direct_to_owner = ["access", "owner"]
`,
			wantErr: `must end in "owner"`,
		},
		{
			name: "duplicate rungs",
			toml: `
schema = 1
domain = "chart"
[ladder.default]
rungs = ["worker", "worker", "owner"]
direct_to_owner = ["access", "owner"]
`,
			wantErr: "duplicate rung",
		},
		{
			name: "optional_rungs outside rungs",
			toml: `
schema = 1
domain = "chart"
[ladder.default]
rungs = ["worker", "owner"]
optional_rungs = ["whale"]
direct_to_owner = ["access", "owner"]
`,
			wantErr: "not in rungs",
		},
		{
			name: "missing access in direct_to_owner",
			toml: `
schema = 1
domain = "chart"
[ladder.default]
rungs = ["worker", "owner"]
direct_to_owner = ["owner"]
`,
			wantErr: `direct_to_owner must include both "access" and "owner"`,
		},
		{
			name: "missing owner in direct_to_owner",
			toml: `
schema = 1
domain = "chart"
[ladder.default]
rungs = ["worker", "owner"]
direct_to_owner = ["access"]
`,
			wantErr: `direct_to_owner must include both "access" and "owner"`,
		},
		{
			name: "duplicate holds id",
			toml: `
schema = 1
domain = "chart"
[ladder.default]
rungs = ["worker", "owner"]
direct_to_owner = ["access", "owner"]
[[holds]]
id = "dup-hold"
class = "alarm"
where = "queue"
mover = "owner"
handler_kind = "owner"
handler_id = "rung:owner:decision"
sm_state = "owner_wait"
[[holds]]
id = "dup-hold"
class = "alarm"
where = "queue"
mover = "owner"
handler_kind = "owner"
handler_id = "rung:owner:decision"
sm_state = "owner_wait"
`,
			wantErr: "duplicate hold id",
		},
		{
			name: "overlapping match_prefix prefixes",
			toml: `
schema = 1
domain = "chart"
[ladder.default]
rungs = ["worker", "owner"]
direct_to_owner = ["access", "owner"]
[[holds]]
id = "trunk"
match_prefix = true
class = "alarm"
where = "trunk"
mover = "owner"
handler_kind = "owner"
handler_id = "rung:owner:decision"
sm_state = "owner_wait"
[[holds]]
id = "trunk-rewritten"
match_prefix = true
class = "needs you"
where = "trunk"
mover = "owner"
handler_kind = "owner"
handler_id = "rung:owner:decision"
sm_state = "owner_wait"
`,
			wantErr: "match_prefix overlaps",
		},
		{
			name: "redefined reserved core hold ID",
			toml: `
schema = 1
domain = "chart"
[ladder.default]
rungs = ["worker", "owner"]
direct_to_owner = ["access", "owner"]
[[holds]]
id = "backend-window"
class = "alarm"
where = "backend"
mover = "owner"
handler_kind = "owner"
handler_id = "rung:owner:decision"
sm_state = "owner_wait"
`,
			wantErr: "reserved core hold ID",
		},
		{
			name: "max_attempts < 1",
			toml: `
schema = 1
domain = "chart"
[ladder.default]
rungs = ["worker", "owner"]
direct_to_owner = ["access", "owner"]
[retry.bad]
max_attempts = 0
`,
			wantErr: "max_attempts must be >= 1",
		},
		{
			name: "non-positive timeout",
			toml: `
schema = 1
domain = "chart"
[ladder.default]
rungs = ["worker", "owner"]
direct_to_owner = ["access", "owner"]
[[holds]]
id = "api-down"
class = "alarm"
where = "external"
mover = "hook"
handler_kind = "hook"
handler_id = "hook:health"
sm_state = "held"
timeout = "0s"
on_timeout = "escalate:owner"
`,
			wantErr: "must be a positive duration",
		},
		{
			name: "missing on_timeout when timeout set",
			toml: `
schema = 1
domain = "chart"
[ladder.default]
rungs = ["worker", "owner"]
direct_to_owner = ["access", "owner"]
[[holds]]
id = "api-down"
class = "alarm"
where = "external"
mover = "hook"
handler_kind = "hook"
handler_id = "hook:health"
sm_state = "held"
timeout = "15m"
`,
			wantErr: "must declare on_timeout",
		},
		{
			name: "unknown on_exhausted target",
			toml: `
schema = 1
domain = "chart"
[ladder.default]
rungs = ["worker", "owner"]
direct_to_owner = ["access", "owner"]
[retry.bad]
on_exhausted = "escalate:nonexistent"
`,
			wantErr: `unknown rung "nonexistent"`,
		},
		{
			name: "unknown on_exhausted hold target",
			toml: `
schema = 1
domain = "chart"
[ladder.default]
rungs = ["worker", "owner"]
direct_to_owner = ["access", "owner"]
[retry.bad]
on_exhausted = "hold:missing-hold"
`,
			wantErr: `unknown hold "missing-hold"`,
		},
		{
			name: "unknown on_timeout target",
			toml: `
schema = 1
domain = "chart"
[ladder.default]
rungs = ["worker", "owner"]
direct_to_owner = ["access", "owner"]
[[holds]]
id = "api-down"
class = "alarm"
where = "external"
mover = "hook"
handler_kind = "hook"
handler_id = "hook:health"
sm_state = "held"
timeout = "15m"
on_timeout = "escalate:missing"
`,
			wantErr: `unknown rung "missing"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sp, err := ParseBytes("escalation/default.toml", []byte(tc.toml))
			if err != nil {
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("ParseBytes error %q does not contain %q", err.Error(), tc.wantErr)
				}
				return
			}
			_, err = CompileFiles([]LoadedFile{{File: "escalation/default.toml", Spec: sp}})
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}
