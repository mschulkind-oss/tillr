package escalation

import (
	"strings"
	"testing"
)

const verificationSpec = `
schema = 1
domain = "chart"

[ladder.default]
rungs = ["worker", "designer", "whale", "owner"]
optional_rungs = ["whale"]
direct_to_owner = ["access", "owner"]

[[holds]]
id = "api-down"
class = "alarm"
where = "external"
mover = "recover the API"
handler_kind = "drain"
handler_id = "drain:probe-api"
sm_state = "held"
timeout = "30m"
on_timeout = "escalate:whale"
`

func compileVerificationSpec(t *testing.T, opts ...Option) (*Compiled, error) {
	t.Helper()
	spec, err := ParseBytes("escalation/default.toml", []byte(verificationSpec))
	if err != nil {
		t.Fatal(err)
	}
	return CompileFiles([]LoadedFile{{File: "escalation/default.toml", Spec: spec}}, opts...)
}

func verificationTopology() []Option {
	return []Option{
		WithStateMachineStates(
			StateMachineState{Name: "held", Kind: "wait"},
			StateMachineState{Name: "whale_held", Kind: "wait"},
			StateMachineState{Name: "owner_wait", Kind: "human_wait"},
			StateMachineState{Name: "routed", Terminal: true},
		),
		WithStateMachineEdges(
			StateMachineEdge{From: "held", To: "whale_held"},
			StateMachineEdge{From: "owner_wait", To: "routed"},
		),
		WithRungStateBindings(map[string]string{
			"worker": "held", "designer": "held", "whale": "whale_held", "owner": "owner_wait",
		}),
	}
}

func TestCompileFilesVerifiesLiveTopologyAndHandlers(t *testing.T) {
	valid := append(verificationTopology(),
		WithLoopHandlers("drain:probe-api", WhaleBoundPromoteHandlerID),
		WithSeatHandlers("seat:worker", "seat:designer"),
	)
	compiled, err := compileVerificationSpec(t, valid...)
	if err != nil {
		t.Fatalf("valid compile: %v", err)
	}
	if len(compiled.StateMachineChecks) != 1 || compiled.StateMachineChecks[0].Status != "ok" {
		t.Fatalf("state machine checks = %+v", compiled.StateMachineChecks)
	}

	tests := []struct {
		name string
		opts []Option
		want string
	}{
		{"unknown state", []Option{WithKnownSMStates("other")}, "unknown sm_state"},
		{"unregistered drain handler", []Option{WithLoopHandlers(WhaleBoundPromoteHandlerID)}, "missing or nil loop handler"},
		{"nil drain handler", []Option{WithLoopHandlerRegistry(map[string]bool{"drain:probe-api": false, WhaleBoundPromoteHandlerID: true})}, "missing or nil loop handler"},
		{"invalid timeout edge", append(verificationTopology()[:2], WithRungStateBindings(map[string]string{"worker": "held", "designer": "held", "whale": "owner_wait", "owner": "owner_wait"})), "no statemap edge held -> owner_wait"},
		{"missing whale promoter", append(verificationTopology(), WithLoopHandlers("drain:probe-api")), "whale rung without bound"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := compileVerificationSpec(t, tc.opts...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestCompileFilesAcceptsBoundExecutableHumanWait(t *testing.T) {
	opts := append(verificationTopology(),
		WithStateMachineStates(StateMachineState{Name: "held", Kind: "human_wait"}),
		WithLoopHandlers("drain:probe-api", WhaleBoundPromoteHandlerID),
		WithSeatHandlers("seat:worker", "seat:designer"),
	)
	compiled, err := compileVerificationSpec(t, opts...)
	if err != nil {
		t.Fatalf("bound human_wait compile: %v", err)
	}
	if len(compiled.StateMachineChecks) != 1 || compiled.StateMachineChecks[0].Status != "ok" {
		t.Fatalf("state machine checks = %+v", compiled.StateMachineChecks)
	}
}

func TestCompileFilesVerifiesSeatAndHookCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name, kind, id, want string
		opts                 []Option
	}{
		{"missing seat", "designer", "seat:designer", "without registered seat handler", []Option{WithSeatHandlers()}},
		{"absent hook capability", "hook", "hook:check-api", "absent from explicit capabilities", []Option{WithHookHandlers()}},
		{"unregistered hook capability", "hook", "hook:check-api", "absent from explicit capabilities", []Option{WithHookHandlers("hook:other")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(verificationSpec, `handler_kind = "drain"`, `handler_kind = "`+tc.kind+`"`, 1)
			raw = strings.Replace(raw, `handler_id = "drain:probe-api"`, `handler_id = "`+tc.id+`"`, 1)
			parsed, err := ParseBytes("escalation/default.toml", []byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			_, err = CompileFiles([]LoadedFile{{File: "escalation/default.toml", Spec: parsed}}, tc.opts...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestCompileFilesRefusesCheckAttemptBudgetAsEscalation(t *testing.T) {
	raw := `schema = 1
domain = "chart"
[ladder.default]
rungs = ["worker", "owner"]
direct_to_owner = ["access", "owner"]
[retry.check_policy]
max_attempts = 1
max_rounds = 3
`
	_, err := ParseBytes("escalation/default.toml", []byte(raw))
	if err == nil || !strings.Contains(err.Error(), "strict mode") {
		t.Fatalf("check attempt budget error = %v", err)
	}
}

func TestCompileFilesOwnerQuestionAndForbiddenLiveOwnerHolds(t *testing.T) {
	raw := strings.Replace(verificationSpec, `id = "api-down"`, `id = "question-open"`, 1)
	raw = strings.Replace(raw, `handler_kind = "drain"`, `handler_kind = "owner"`, 1)
	raw = strings.Replace(raw, `handler_id = "drain:probe-api"`, `handler_id = "rung:owner:question"`, 1)
	raw = strings.Replace(raw, `sm_state = "held"`, `sm_state = "owner_wait"`, 1)
	raw = strings.Replace(raw, "timeout = \"30m\"\non_timeout = \"escalate:whale\"\n", "", 1)
	parsed, err := ParseBytes("escalation/default.toml", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	opts := append(verificationTopology(),
		WithLoopHandlers(WhaleBoundPromoteHandlerID),
		WithSeatHandlers("seat:worker", "seat:designer"),
		WithRegisteredHandlers("rung:owner:question"),
	)
	if _, err := CompileFiles([]LoadedFile{{File: "escalation/default.toml", Spec: parsed}}, opts...); err != nil {
		t.Fatalf("question-open owner route did not compile: %v", err)
	}

	for _, forbidden := range []string{"conflict-owner", "obstacle-owner"} {
		t.Run(forbidden, func(t *testing.T) {
			forbiddenRaw := strings.Replace(verificationSpec, `id = "api-down"`, `id = "`+forbidden+`"`, 1)
			sp, err := ParseBytes("escalation/default.toml", []byte(forbiddenRaw))
			if err != nil {
				t.Fatal(err)
			}
			_, err = CompileFiles([]LoadedFile{{File: "escalation/default.toml", Spec: sp}})
			if err == nil || (!strings.Contains(err.Error(), "forbidden live owner") && !strings.Contains(err.Error(), "reserved core hold ID")) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}
