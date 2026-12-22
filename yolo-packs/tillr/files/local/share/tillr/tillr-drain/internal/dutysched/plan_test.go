package dutysched

import (
	"encoding/json"
	"testing"
	"time"
)

func TestPlanDutyCadenceAndPressure(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	def := Definition{Responsibility: "ticket-triage", Responder: "triage", Cadence: 5 * time.Minute, Grace: time.Minute}
	base := Input{Definition: def, Facts: []Fact{{Subject: "ticket-1", ActionableAt: now}}, ResponderAttached: true, Now: now}
	cases := []struct {
		name     string
		at       time.Time
		progress time.Time
		ack      time.Time
		want     Decision
	}{
		{"observe", now, time.Time{}, time.Time{}, Observe},
		{"nudge", now.Add(6 * time.Minute), time.Time{}, time.Time{}, Nudge},
		{"urgent", now.Add(12 * time.Minute), time.Time{}, time.Time{}, Urgent},
		{"escalate", now.Add(18 * time.Minute), time.Time{}, time.Time{}, Escalate},
		{"progress-resets", now.Add(18 * time.Minute), now.Add(14 * time.Minute), time.Time{}, Observe},
		{"ack-does-not-reset", now.Add(12 * time.Minute), time.Time{}, now.Add(11 * time.Minute), Urgent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := base
			in.Now = tc.at
			in.LastProgress = tc.progress
			in.AcknowledgedAt = tc.ack
			got, err := Plan(in)
			if err != nil {
				t.Fatal(err)
			}
			if got.Decision != tc.want {
				t.Fatalf("decision = %s, want %s", got.Decision, tc.want)
			}
		})
	}
}

func TestPlanDutyCoalescesBacklog(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	var facts []Fact
	for i := 0; i < 10; i++ {
		facts = append(facts, Fact{Subject: string(rune('j' - i)), ActionableAt: now.Add(time.Duration(i) * time.Minute)})
	}
	in := Input{Definition: Definition{Responsibility: "ticket-triage", Responder: "triage", Cadence: time.Minute}, Facts: facts, Now: now.Add(5 * time.Minute), ResponderAttached: true}
	got, err := Plan(in)
	if err != nil {
		t.Fatal(err)
	}
	if got.Decision != Escalate || got.Payload.Count != 10 || got.Payload.OldestSubject != "j" {
		t.Fatalf("unexpected coalesced plan: %+v", got)
	}
}

func TestPlanDutyWithoutResponder(t *testing.T) {
	now := time.Now().UTC()
	got, err := Plan(Input{Definition: Definition{Responsibility: "drain-health", Cadence: 2 * time.Minute}, Facts: []Fact{{Subject: "lane-starved", ActionableAt: now.Add(-time.Hour)}}, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if got.Decision != Observe || !got.Payload.Unattended {
		t.Fatalf("unexpected unattended plan: %+v", got)
	}
}

func TestPlanDutyRestart(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	in := Input{Definition: Definition{Responsibility: "trunk-roll", Responder: "operator-session", Cadence: 15 * time.Minute}, Facts: []Fact{{Subject: "proof-abc", ActionableAt: now.Add(-45 * time.Minute)}}, Now: now, ResponderAttached: true}
	a, err := Plan(in)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Plan(in)
	if err != nil {
		t.Fatal(err)
	}
	aj, _ := json.Marshal(a)
	bj, _ := json.Marshal(b)
	if string(aj) != string(bj) || a.Decision != Escalate {
		t.Fatalf("replay mismatch: %s != %s", aj, bj)
	}
}

func TestPlanKeepsOlderBacklogPressureWhenRankedBlockerAdvances(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	advance := now.Add(-time.Minute)
	in := Input{
		Definition: Definition{Responsibility: "drain-health", Responder: "operator-session", Cadence: 5 * time.Minute},
		Now:        now, ResponderAttached: true, LastProgress: now,
		Facts: []Fact{
			{Subject: "top", Rank: "01", ActionableAt: now.Add(-10 * time.Minute), LastAdvance: advance, priority: starvedAdmission},
			{Subject: "oldest", Rank: "02", ActionableAt: now.Add(-30 * time.Minute), priority: starvedAdmission},
		},
	}
	got, err := Plan(in)
	if err != nil {
		t.Fatal(err)
	}
	if got.Decision != Escalate || got.Payload.ActionableAge != 30*time.Minute || got.Payload.OldestSubject != "oldest" ||
		got.Payload.Blocker != "top" || got.Payload.BlockerAge != time.Minute || got.Payload.LastAdvance == nil || !got.Payload.LastAdvance.Equal(advance) {
		t.Fatalf("coalesced pressure: %+v", got)
	}
}
