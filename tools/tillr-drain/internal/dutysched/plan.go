package dutysched

import (
	"fmt"
	"sort"
	"time"
)

const (
	Observe  Decision = "observe"
	Nudge    Decision = "nudge"
	Urgent   Decision = "urgent"
	Escalate Decision = "escalate"
	Complete Decision = "complete"
)

// Decision is one pressure level or completion result for a responsibility.
type Decision string

// PressureStep declares the age at which a pressure level becomes current.
type PressureStep struct {
	After time.Duration `json:"-"`
	Level Decision      `json:"level"`
}

// Definition is one stable whale responsibility contract.
type Definition struct {
	Responsibility string         `json:"responsibility"`
	Responder      string         `json:"responder"`
	Cadence        time.Duration  `json:"-"`
	Grace          time.Duration  `json:"-"`
	PressureSteps  []PressureStep `json:"pressure_steps,omitempty"`
	Completion     string         `json:"completion"`
}

// Fact is one actionable subject. Facts are coalesced by responsibility.
type Fact struct {
	Subject      string    `json:"subject"`
	ActionableAt time.Time `json:"actionable_at"`
}

// Input is the complete deterministic planning input.
type Input struct {
	Definition        Definition `json:"definition"`
	Facts             []Fact     `json:"facts,omitempty"`
	Now               time.Time  `json:"now"`
	ResponderAttached bool       `json:"responder_attached"`
	LastProgress      time.Time  `json:"last_progress,omitempty"`
	Completed         bool       `json:"completed,omitempty"`
	AcknowledgedAt    time.Time  `json:"acknowledged_at,omitempty"`
}

// Payload is one coalesced briefing payload.
type Payload struct {
	Responsibility string        `json:"responsibility"`
	Responder      string        `json:"responder,omitempty"`
	OldestSubject  string        `json:"oldest_subject,omitempty"`
	Count          int           `json:"count"`
	ActionableAge  time.Duration `json:"actionable_age"`
	Unattended     bool          `json:"unattended,omitempty"`
}

// Output is byte-replayable for identical durable inputs and time.
type Output struct {
	Decision Decision `json:"decision"`
	Payload  Payload  `json:"payload"`
}

// Plan returns one current pressure decision without I/O or mutation.
func Plan(in Input) (Output, error) {
	d := in.Definition
	if d.Responsibility == "" {
		return Output{}, fmt.Errorf("dutysched: responsibility-required")
	}
	if d.Cadence <= 0 {
		return Output{}, fmt.Errorf("dutysched: cadence-required for %s", d.Responsibility)
	}
	if d.Grace < 0 {
		return Output{}, fmt.Errorf("dutysched: negative-grace for %s", d.Responsibility)
	}
	out := Output{Decision: Observe, Payload: Payload{
		Responsibility: d.Responsibility,
		Responder:      d.Responder,
		Count:          len(in.Facts),
	}}
	if in.Completed || len(in.Facts) == 0 {
		out.Decision = Complete
		return out, nil
	}
	facts := append([]Fact(nil), in.Facts...)
	sort.SliceStable(facts, func(i, j int) bool {
		if facts[i].ActionableAt.Equal(facts[j].ActionableAt) {
			return facts[i].Subject < facts[j].Subject
		}
		return facts[i].ActionableAt.Before(facts[j].ActionableAt)
	})
	oldest := facts[0]
	out.Payload.OldestSubject = oldest.Subject
	ageStart := oldest.ActionableAt
	if in.LastProgress.After(ageStart) && !in.LastProgress.After(in.Now) {
		ageStart = in.LastProgress
	}
	age := in.Now.Sub(ageStart)
	if age < 0 {
		age = 0
	}
	out.Payload.ActionableAge = age
	if d.Responder == "" || !in.ResponderAttached {
		out.Payload.Unattended = true
		return out, nil
	}
	out.Decision = pressureAt(d, age)
	return out, nil
}

func pressureAt(d Definition, age time.Duration) Decision {
	steps := append([]PressureStep(nil), d.PressureSteps...)
	if len(steps) == 0 {
		first := d.Cadence + d.Grace
		steps = []PressureStep{{After: first, Level: Nudge}, {After: 2 * first, Level: Urgent}, {After: 3 * first, Level: Escalate}}
	}
	current := Observe
	for _, step := range steps {
		if step.After <= age && validDecision(step.Level) {
			current = step.Level
		}
	}
	return current
}

func validDecision(d Decision) bool {
	switch d {
	case Observe, Nudge, Urgent, Escalate:
		return true
	default:
		return false
	}
}
