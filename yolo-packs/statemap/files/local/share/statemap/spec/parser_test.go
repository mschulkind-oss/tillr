package spec

import (
	"strings"
	"testing"
)

const sampleAlertTriage = `
# Sample alert triage machine from docs/design/statemap.md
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
