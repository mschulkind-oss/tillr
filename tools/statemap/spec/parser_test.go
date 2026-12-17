package spec

import (
	"strings"
	"testing"
)

const sampleAlertTriage = `
# Sample alert triage machine from docs/reference/statemap.md
machine alert_triage
  package alertrouting
  rationale:
    Watch alert-episode triage routing outside the ordinary item-lane pool.

state eligible initial
state claimed wait owner=seat:triage timeout=15m escalate=escalated
  rationale:
    Waiting for the triage seat to finish or time out.
state settled terminal
state escalated terminal

event claim
  input  { AlertID string, RunID string }
  output { Slot string }

event finish
  input  { AlertID string, RunID string, ExitCode int, TimedOut bool }
  output { DefectItemID string }

subsystem triage_lifecycle
  rationale:
    Once an alert reaches settled, terminal monotonicity forbids hijacking it
    into escalated on teardown errors (2026-12-05 Bug 4).

  from eligible on claim -> claimed
    guard  HasRunnableTriageSeat
    effect ClaimAndStageTriage
    actor  seat:triage
    code   "(*Loop).dispatchAlertTriage in alert_triage.go"

  from claimed on finish -> settled
    guard  EpisodeAlreadySettled
    actor  drain
    code   "(*Loop).finishAlertTriage in alert_triage.go"

  from claimed on finish -> escalated
    guard  RunFailedOrUnrecorded
    effect RecordTriageFailureAndDefect
    actor  whale
    code   "(*Loop).finishAlertTriage in alert_triage.go"
`

func TestParseSampleAlertTriage(t *testing.T) {
	m, err := ParseString("alert-triage.sm", sampleAlertTriage)
	if err != nil {
		t.Fatalf("ParseString failed: %v", err)
	}
	if m.Name != "alert_triage" {
		t.Fatalf("Name = %q, want alert_triage", m.Name)
	}
	if m.Package != "alertrouting" {
		t.Fatalf("Package = %q, want alertrouting", m.Package)
	}
	if !strings.Contains(m.Rationale, "Watch alert-episode triage routing") {
		t.Fatalf("unexpected rationale: %q", m.Rationale)
	}
	if len(m.States) != 4 {
		t.Fatalf("len(States) = %d, want 4", len(m.States))
	}
	claimed, ok := m.StateByName("claimed")
	if !ok {
		t.Fatal("missing claimed state")
	}
	if claimed.Kind != StateWait || claimed.Owner != "seat:triage" || claimed.Timeout != "15m" || claimed.Escalate != "escalated" {
		t.Fatalf("claimed state = %+v", claimed)
	}
	if !strings.Contains(claimed.Rationale, "Waiting for the triage seat") {
		t.Fatalf("claimed rationale = %q", claimed.Rationale)
	}
	if len(m.Events) != 2 {
		t.Fatalf("len(Events) = %d, want 2", len(m.Events))
	}
	if len(m.Events[1].Input) != 4 || m.Events[1].Input[3].Name != "TimedOut" || m.Events[1].Input[3].Type != "bool" {
		t.Fatalf("finish event inputs = %+v", m.Events[1].Input)
	}
	if len(m.Subsystems) != 1 || m.Subsystems[0].Name != "triage_lifecycle" {
		t.Fatalf("Subsystems = %+v", m.Subsystems)
	}
	if len(m.Transitions) != 3 {
		t.Fatalf("len(Transitions) = %d, want 3", len(m.Transitions))
	}
	tr := m.Transitions[0]
	if tr.From != "eligible" || tr.Event != "claim" || tr.To != "claimed" || tr.Guard != "HasRunnableTriageSeat" || tr.Effect != "ClaimAndStageTriage" || tr.Actor != "seat:triage" || tr.Code != "(*Loop).dispatchAlertTriage in alert_triage.go" {
		t.Fatalf("tr[0] = %+v", tr)
	}
}

func TestParseErrorsHaveLineNumbers(t *testing.T) {
	cases := []struct {
		name     string
		src      string
		wantSub  string
		wantLine int
	}{
		{
			name:     "missing machine",
			src:      "state a initial\n",
			wantSub:  "missing required machine",
			wantLine: 1,
		},
		{
			name:     "bad top-level directive",
			src:      "machine m\nbogus foo\n",
			wantSub:  "unknown top-level directive",
			wantLine: 2,
		},
		{
			name:     "bad transition syntax",
			src:      "machine m\nstate a initial\nfrom a on ev\n",
			wantSub:  "invalid transition syntax",
			wantLine: 3,
		},
		{
			name:     "unterminated field list",
			src:      "machine m\nevent ev\n  input { A string\n",
			wantSub:  "unterminated field list",
			wantLine: 3,
		},
		{
			name:     "invalid bounded max",
			src:      "machine m\nfrom a on ev -> a\n  bounded retries max=abc escalate=done\n",
			wantSub:  "invalid bounded max value",
			wantLine: 3,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseString("test.sm", tc.src)
			if err == nil {
				t.Fatal("expected parse error, got nil")
			}
			pe, ok := err.(*ParseError)
			if !ok {
				t.Fatalf("expected *ParseError, got %T: %v", err, err)
			}
			if pe.Line != tc.wantLine {
				t.Fatalf("line = %d, want %d (err: %v)", pe.Line, tc.wantLine, err)
			}
			if !strings.Contains(pe.Error(), tc.wantSub) {
				t.Fatalf("err = %q, want substring %q", pe.Error(), tc.wantSub)
			}
		})
	}
}

func TestParseLivenessDirectives(t *testing.T) {
	src := `machine m
  storage:
    retry_column attempts
    retry_column other
    error_column reason
error fatal non_retryable escalate=held_state
  code "source anchor"
  rationale:
    Cannot retry.
error transient retryable
state active wait locks=lane,trunk locks=other
  locks=lease
  held
state held_state terminal held
event failure
  error_field Reason
from active on failure -> held_state
  on_error fatal
  bounded attempts max=3 escalate=held_state escalate_effect=Cleanup
`
	m, err := ParseString("liveness.sm", src)
	if err != nil {
		t.Fatal(err)
	}
	if m.Storage.ErrorColumn != "reason" || strings.Join(m.Storage.RetryColumns, ",") != "attempts,other" {
		t.Fatalf("storage: %+v", m.Storage)
	}
	if len(m.Errors) != 2 || m.Errors[0].Line != 6 || m.Errors[0].Name != "fatal" || !m.Errors[0].NonRetryable || m.Errors[0].Escalate != "held_state" || m.Errors[0].Code != "source anchor" || m.Errors[0].Rationale != "Cannot retry." || m.Errors[1].NonRetryable {
		t.Fatalf("errors: %+v", m.Errors)
	}
	if !m.States[0].Held || !m.States[1].Held || strings.Join(m.States[0].Locks, ",") != "lane,trunk,other,lease" {
		t.Fatalf("states: %+v", m.States)
	}
	if m.Events[0].ErrorField != "Reason" || m.Transitions[0].OnError != "fatal" {
		t.Fatalf("event/transition: %+v %+v", m.Events, m.Transitions)
	}
	b := m.Transitions[0].Bounded
	if b == nil || b.Counter != "attempts" || b.Max != 3 || b.Escalate != "held_state" || b.EscalateEffect != "Cleanup" {
		t.Fatalf("bounded: %+v", b)
	}
}

func TestParseLivenessValidForms(t *testing.T) {
	cases := []struct {
		name, src string
		check     func(*Machine) bool
	}{
		{"inline locks held", "state a held locks=one,two", func(m *Machine) bool { return m.States[0].Held && strings.Join(m.States[0].Locks, ",") == "one,two" }},
		{"indented held first", "state a\n  held locks=one", func(m *Machine) bool { return m.States[0].Held && strings.Join(m.States[0].Locks, ",") == "one" }},
		{"indented locks first", "state a\n  locks=one held", func(m *Machine) bool { return m.States[0].Held && strings.Join(m.States[0].Locks, ",") == "one" }},
		{"retryable error", "error x retryable\n  rationale: transient", func(m *Machine) bool { return !m.Errors[0].NonRetryable && m.Errors[0].Rationale == "transient" }},
		{"nonretryable error", "error x non_retryable escalate=b\n  code anchor", func(m *Machine) bool {
			return m.Errors[0].NonRetryable && m.Errors[0].Escalate == "b" && m.Errors[0].Code == "anchor"
		}},
		{"hyphenated error target", "state read-only-group terminal\nerror failed non_retryable escalate=read-only-group", func(m *Machine) bool {
			return m.Errors[0].Escalate == "read-only-group"
		}},
		{"hyphenated bounded target", "state read-only-group terminal\nfrom a on e -> b\n  bounded Count max=3 escalate=read-only-group escalate_effect=Cleanup", func(m *Machine) bool {
			b := m.Transitions[0].Bounded
			return b.Escalate == "read-only-group" && b.EscalateEffect == "Cleanup"
		}},
		{"legacy hyphenated bounded target", "state read-only-group terminal\nfrom a on e -> b\n  bounded Count max=3 escalate=read-only-group", func(m *Machine) bool {
			b := m.Transitions[0].Bounded
			return b.Escalate == "read-only-group" && b.EscalateEffect == ""
		}},
		{"event field", "event e\n  error_field Reason", func(m *Machine) bool { return m.Events[0].ErrorField == "Reason" }},
		{"unicode field", "event e\n  error_field Échec", func(m *Machine) bool { return m.Events[0].ErrorField == "Échec" }},
		{"unicode counter", "from a on e -> b\n  bounded Échecs max=3 escalate=b", func(m *Machine) bool { return m.Transitions[0].Bounded.Counter == "Échecs" }},
		{"unicode target and effect", "from a on e -> b\n  bounded Count max=3 escalate=épuisé escalate_effect=Épuisé", func(m *Machine) bool {
			b := m.Transitions[0].Bounded
			return b.Escalate == "épuisé" && b.EscalateEffect == "Épuisé"
		}},
		{"error transition", "from a on e -> b\n  on_error x", func(m *Machine) bool { return m.Transitions[0].OnError == "x" }},
		{"bounded", "from a on e -> b\n  bounded count max=3 escalate=b", func(m *Machine) bool {
			b := m.Transitions[0].Bounded
			return b.Max == 3 && b.Escalate == "b" && b.EscalateEffect == ""
		}},
		{"bounded effect", "from a on e -> b\n  bounded count max=3 escalate=b escalate_effect=Cleanup", func(m *Machine) bool { return m.Transitions[0].Bounded.EscalateEffect == "Cleanup" }},
		{"storage columns", "  storage:\n    retry_column count\n    error_column reason", func(m *Machine) bool {
			return m.Storage.RetryColumns[0] == "count" && m.Storage.ErrorColumn == "reason"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, err := ParseString("valid.sm", "machine m\n"+tc.src+"\n")
			if err != nil {
				t.Fatal(err)
			}
			if !tc.check(m) {
				t.Fatalf("unexpected AST: %+v", m)
			}
		})
	}
}

func TestParseLivenessMalformed(t *testing.T) {
	cases := []struct {
		name, src, message string
		line               int
	}{
		{"locks empty", "state a locks=", "unknown state attribute", 2},
		{"locks csv", "state a\n  locks=a,,b", "invalid locks", 3},
		{"double equals lock", "state a\n  locks==lane", "invalid locks", 3},
		{"invalid error name", "error x=y retryable", "error requires", 2},
		{"invalid error escalation", "error x retryable escalate==held", "invalid error attribute", 2},
		{"keyword error field", "event e\n  error_field type", "error_field requires", 3},
		{"keyword bounded effect", "from a on e -> b\n  bounded Count max=3 escalate=b escalate_effect=return", "escalate_effect requires", 3},
		{"invalid error field", "event e\n  error_field =Reason", "error_field requires", 3},
		{"invalid on error", "from a on e -> b\n  on_error =fatal", "on_error requires", 3},
		{"invalid retry column", "machine m\n  storage:\n    retry_column =count", "retry_column requires", 3},
		{"invalid error column", "machine m\n  storage:\n    error_column =reason", "error_column requires", 3},
		{"held argument", "state a\n  held extra", "unknown state attribute", 3},
		{"error missing class", "error fatal", "error requires", 2},
		{"error bad class", "error fatal unknown", "error requires", 2},
		{"error bad escalation", "error fatal retryable escalate=", "invalid error attribute", 2},
		{"error bad body", "error fatal retryable\n  other x", "unknown error attribute", 3},
		{"error rationale spelling", "error fatal retryable\n  rationale missing-colon", "unknown error attribute", 3},
		{"error code", "error fatal retryable\n  code", "code requires", 3},
		{"unterminated code", "error fatal retryable\n  code \"source anchor", "invalid quoted code anchor", 3},
		{"invalid code escape", "error fatal retryable\n  code \"invalid\\q\"", "invalid quoted code anchor", 3},
		{"error field", "event e\n  error_field A B", "error_field requires", 3},
		{"on error", "from a on e -> b\n  on_error", "on_error requires", 3},
		{"bounded effect", "from a on e -> b\n  bounded n max=3 escalate=b escalate_effect=", "escalate_effect requires", 3},
		{"bounded missing max", "from a on e -> b\n  bounded count escalate=b escalate_effect=Cleanup", "bounded requires max and escalate", 3},
		{"bounded missing escalate", "from a on e -> b\n  bounded count max=3 escalate_effect=Cleanup", "bounded requires max and escalate", 3},
		{"bounded invalid effect", "from a on e -> b\n  bounded count max=3 escalate=b escalate_effect==Cleanup", "escalate_effect requires", 3},
		{"bounded double equals target", "from a on e -> b\n  bounded n max=3 escalate==b", "escalate requires", 3},
		{"bounded escalation", "from a on e -> b\n  bounded n max=3 escalate=", "escalate requires", 3},
		{"retry column", "machinebody", "retry_column requires", 3},
		{"error column", "errorbody", "error_column requires", 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := "machine m\n" + tc.src + "\n"
			if strings.HasPrefix(tc.src, "machine m\n") {
				src = tc.src + "\n"
			}
			if tc.src == "machinebody" {
				src = "machine m\n  storage:\n    retry_column\n"
			}
			if tc.src == "errorbody" {
				src = "machine m\n  storage:\n    error_column a b\n"
			}
			_, err := ParseString("bad.sm", src)
			pe, ok := err.(*ParseError)
			if !ok || pe.File != "bad.sm" || pe.Line != tc.line || !strings.Contains(pe.Message, tc.message) || !strings.HasPrefix(pe.Error(), "bad.sm:") {
				t.Fatalf("error = %#v", err)
			}
		})
	}
}

func TestParseStorageMetadataAndReclaimable(t *testing.T) {
	src := `
machine lane
  package run
  storage
    table lanes
    id_column lane_id
    state_column retention_state
    generation_column lease_epoch

state free initial reclaimable
state leased initial

event lease
from free on lease -> leased
  witness "lease_epoch + 1"
`
	m, err := ParseString("lane.sm", src)
	if err != nil {
		t.Fatalf("ParseString: %v", err)
	}
	if m.Storage == nil {
		t.Fatal("expected Storage != nil")
	}
	if m.Storage.Table != "lanes" || m.Storage.IDColumn != "lane_id" ||
		m.Storage.StateColumn != "retention_state" || m.Storage.GenerationColumn != "lease_epoch" {
		t.Fatalf("unexpected Storage: %+v", m.Storage)
	}
	st, ok := m.StateByName("free")
	if !ok || !st.Reclaimable || !st.Initial {
		t.Fatalf("unexpected free state: %+v", st)
	}
}
