package diagnosis

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

func openTicket(cond string) *Ticket {
	return &Ticket{Fingerprint: "fp1", Status: TicketStatusOpen, ClearingCondition: cond, OpenedAt: 100}
}

func TestTicketHoldDurationWithNothingToCheckIsUnstated(t *testing.T) {
	for _, cond := range []string{"", "duration:10m", "retry-after:soon", "10 minutes", "field:", "lock-holder:"} {
		got := Admit(Observation{Fingerprint: "fp1"}, openTicket(cond), 1, Facts{Now: t0.Add(24 * time.Hour)})
		if got.Admit || got.Reason != ReasonTicketHeld || got.TicketRef != "fp1" {
			t.Errorf("condition %q: got %+v, want held by fp1", cond, got)
		}
	}
}

func TestTicketHoldClearingChecks(t *testing.T) {
	later := t0.Add(time.Hour).Format(time.RFC3339)
	cases := []struct {
		name  string
		cond  string
		facts Facts
		admit bool
	}{
		{"retry-after not reached", "retry-after:" + later, Facts{Now: t0}, false},
		{"retry-after reached", "retry-after:" + later, Facts{Now: t0.Add(time.Hour)}, true},
		{"quota-reset reached", "quota-reset:" + later, Facts{Now: t0.Add(2 * time.Hour)}, true},
		{"quota-reset pending", "quota-reset:" + later, Facts{Now: t0}, false},
		{"lock holder live", "lock-holder:lane-a", Facts{LiveHolders: map[string]bool{"lane-a": true}}, false},
		{"lock holder gone", "lock-holder:lane-a", Facts{LiveHolders: map[string]bool{}}, true},
		{"named field unchanged", "field:backend_policy@p1", Facts{Fields: map[string]string{"backend_policy": "p1"}}, false},
		{"named field changed", "field:backend_policy@p1", Facts{Fields: map[string]string{"backend_policy": "p2"}}, true},
		{"unnamed field changed", "field:backend_policy@p1", Facts{Fields: map[string]string{"tillr_build": "x"}}, false},
	}
	for _, c := range cases {
		got := Admit(Observation{Fingerprint: "fp1"}, openTicket(c.cond), 1, c.facts)
		if got.Admit != c.admit {
			t.Errorf("%s: admit=%v, want %v", c.name, got.Admit, c.admit)
		}
	}
}

func TestTicketHoldRepeatAfterClearDiagnoses(t *testing.T) {
	cond := "retry-after:" + t0.Format(time.RFC3339)
	got := Admit(Observation{Fingerprint: "fp1"}, openTicket(cond), 2, Facts{Now: t0.Add(time.Hour)})
	if got.Admit || !got.Diagnose {
		t.Fatalf("repeat after verified-clear: got %+v, want held for diagnosis", got)
	}
}

func TestTicketHoldNoTicketOrClosedAdmits(t *testing.T) {
	if !Admit(Observation{}, nil, 1, Facts{}).Admit {
		t.Fatal("no ticket must admit (unknown first failure returns to its session)")
	}
	closed := openTicket("")
	closed.Status = "closed"
	if !Admit(Observation{}, closed, 1, Facts{}).Admit {
		t.Fatal("closed ticket must admit")
	}
}

func TestFleetTripSuspendsInputsHashUntilTicketClears(t *testing.T) {
	tk := Ticket{Fingerprint: "fp9", Status: TicketStatusOpen, SuspendedInputsHash: "h1"}
	if got, ok := SuspendedBy("h1", []Ticket{tk}); !ok || got.Fingerprint != "fp9" {
		t.Fatalf("h1 must be suspended by fp9, got %+v %v", got, ok)
	}
	if _, ok := SuspendedBy("h2", []Ticket{tk}); ok {
		t.Fatal("another inputs_hash must not be suspended")
	}
	tk.Status = "closed"
	if _, ok := SuspendedBy("h1", []Ticket{tk}); ok {
		t.Fatal("a cleared ticket must lift the suspension")
	}
	if _, ok := SuspendedBy("", []Ticket{{Status: TicketStatusOpen}}); ok {
		t.Fatal("empty inputs_hash is never suspended")
	}
}

func TestMigrationLegacyHoldBecomesTicketReference(t *testing.T) {
	h := LegacyHold{ItemID: "i1", Stage: "build", LogLines: []string{"no space left on device", " "}, InputsHash: "h"}
	m := MigrateLegacyHold(h, 500)
	if want := Fingerprint("build", []string{"no space left on device"}); m.Fingerprint != want {
		t.Fatalf("fingerprint %q, want %q", m.Fingerprint, want)
	}
	if m.Ticket.Status != TicketStatusOpen || m.Ticket.ClearingCondition != "" || m.Ticket.Fingerprint != m.Fingerprint {
		t.Fatalf("ticket %+v", m.Ticket)
	}
	st := State{Tickets: map[string]Ticket{m.Fingerprint: m.Ticket}, Last: map[string]Observation{"i1": m.Observation}, Attempts: map[string]int{}}
	if got := st.ItemAdmission("i1", Facts{Now: t0}); got.Admit || got.TicketRef != m.Fingerprint {
		t.Fatalf("migrated item must be held by its ticket, got %+v", got)
	}
}

func TestFleetTripHoldsLaneUnderSuspendedHashOnly(t *testing.T) {
	ih := ComputeInputsHash(Inputs{Model: "m1", Provider: "p1", BaseTip: "abc", GateIdentity: "g1"})
	st := State{
		Tickets:  map[string]Ticket{"fp9": {Fingerprint: "fp9", Status: TicketStatusOpen, SuspendedInputsHash: ih}},
		Last:     map[string]Observation{},
		Attempts: map[string]int{},
	}
	got := st.Hold("fresh", Facts{Now: t0}, ih)
	if got.Admit || got.Reason != ReasonFleetSuspended || got.TicketRef != "fp9" {
		t.Fatalf("lane under tripped hash: got %+v", got)
	}
	other := ComputeInputsHash(Inputs{Model: "m2", Provider: "p1", BaseTip: "abc", GateIdentity: "g1"})
	if !st.Hold("fresh", Facts{Now: t0}, other).Admit {
		t.Fatal("a changed inputs_hash is not suspended")
	}
	if !st.Hold("fresh", Facts{Now: t0}, "").Admit {
		t.Fatal("unknown inputs must not match a suspension")
	}
}
