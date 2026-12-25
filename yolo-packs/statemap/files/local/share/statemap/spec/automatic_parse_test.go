package spec

import (
	"strings"
	"testing"
)

func TestParseAutomaticRecoveryDeclarations(t *testing.T) {
	src := `machine parked
actor drain trigger=automatic
actor operator trigger=manual
actor seat:* trigger=automatic

state start initial role=operational
state parked held role=fault
  rationale:
    Waiting on an investigation.
state done terminal
state gate human_wait owner=owner role=owner-decision

event begin
event admit

from start on begin -> parked
  actor drain
  trigger automatic

from parked on admit -> done
  guard InvestigationCommitted
  actor drain
  admission committed
`
	m, err := ParseString("auto.sm", src)
	if err != nil {
		t.Fatalf("ParseString: %v", err)
	}
	if len(m.Actors) != 3 || m.Actors[0].Name != "drain" || m.Actors[0].Trigger != TriggerAutomatic || m.Actors[1].Trigger != TriggerManual || m.Actors[2].Name != "seat:*" {
		t.Fatalf("actors = %#v", m.Actors)
	}
	parked, _ := m.StateByName("parked")
	if parked.Role != RoleFault || !parked.Held {
		t.Fatalf("parked = %#v", parked)
	}
	if st, _ := m.StateByName("gate"); st.Role != RoleOwnerDecision {
		t.Fatalf("gate role = %q", st.Role)
	}
	admit := m.Transitions[1]
	if admit.Admission != AdmissionCommitted {
		t.Fatalf("admission = %q", admit.Admission)
	}
	if got := m.TriggerOf(m.Transitions[0]); got != TriggerAutomatic {
		t.Fatalf("explicit trigger = %q", got)
	}
	if got := m.TriggerOf(admit); got != TriggerAutomatic {
		t.Fatalf("actor trigger = %q", got)
	}
	seat := Transition{From: "a", To: "b", Event: "e", Actor: "seat:triage"}
	if got := m.TriggerOf(seat); got != TriggerAutomatic {
		t.Fatalf("seat family trigger = %q", got)
	}
	if got := m.TriggerOf(Transition{Actor: "nobody"}); got != "" {
		t.Fatalf("unmapped actor trigger = %q", got)
	}
}

func TestParseAutomaticRecoveryMalformed(t *testing.T) {
	cases := []struct {
		name, src, message string
		line               int
	}{
		{"unknown role", "state a role=stuck", "unknown state role", 2},
		{"repeated role", "state a role=fault\n  role=idle", "repeated state role", 3},
		{"role without value", "state a role=", "unknown state attribute", 2},
		{"actor without trigger", "actor drain", "actor requires", 2},
		{"actor unknown trigger", "actor drain trigger=sometimes", "unknown trigger", 2},
		{"actor wildcard in the middle", "actor seat:*:x trigger=automatic", "invalid actor name", 2},
		{"actor bare wildcard", "actor * trigger=automatic", "invalid actor name", 2},
		{"transition unknown trigger", "from a on e -> b\n  trigger later", "unknown trigger", 3},
		{"transition repeated trigger", "from a on e -> b\n  trigger manual\n  trigger automatic", "repeated trigger", 4},
		{"transition unknown admission", "from a on e -> b\n  admission maybe", "admission must be", 3},
		{"transition repeated admission", "from a on e -> b\n  admission failed\n  admission committed", "repeated admission", 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseString("bad.sm", "machine m\n"+tc.src+"\n")
			pe, ok := err.(*ParseError)
			if !ok || pe.Line != tc.line || !strings.Contains(pe.Message, tc.message) {
				t.Fatalf("error = %#v, want line %d containing %q", err, tc.line, tc.message)
			}
		})
	}
}
