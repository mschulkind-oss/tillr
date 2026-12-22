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

type dutyPriority uint8

const (
	routine dutyPriority = iota
	starvedAdmission
	unownedTrunkRepair
)

// Fact is one actionable subject. Facts are coalesced by responsibility.
type Fact struct {
	Subject      string    `json:"subject"`
	ActionableAt time.Time `json:"actionable_at"`
	LastAdvance  time.Time `json:"last_advance,omitempty"`
	Rank         string    `json:"rank,omitempty"`
	Actor        string    `json:"actor,omitempty"`
	NextAction   string    `json:"next_action,omitempty"`
	priority     dutyPriority
}

// Evidence identifies the snapshot behind a decision, not a pressure reset.
type Evidence struct {
	PlanRevision      int64  `json:"plan_revision"`
	AdmissionRevision int64  `json:"admission_revision,omitempty"`
	ProofTip          string `json:"proof_tip,omitempty"`
	ProofState        string `json:"proof_state,omitempty"`
	Ready             *int   `json:"ready,omitempty"`
	Live              *int   `json:"live,omitempty"`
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
	Evidence          *Evidence  `json:"evidence,omitempty"`
}

// Payload is one coalesced briefing payload.
type Payload struct {
	Responsibility string        `json:"responsibility"`
	Responder      string        `json:"responder,omitempty"`
	OldestSubject  string        `json:"oldest_subject,omitempty"`
	Count          int           `json:"count"`
	ActionableAge  time.Duration `json:"actionable_age"`
	Unattended     bool          `json:"unattended,omitempty"`
	Blocker        string        `json:"blocker,omitempty"`
	BlockerRank    string        `json:"blocker_rank,omitempty"`
	Actor          string        `json:"actor,omitempty"`
	NextAction     string        `json:"next_action,omitempty"`
	BlockerAge     time.Duration `json:"blocker_age"`
	LastAdvance    *time.Time    `json:"last_advance,omitempty"`
	*Evidence
	priority dutyPriority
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
		Evidence:       in.Evidence,
	}}
	if in.Completed || len(in.Facts) == 0 {
		out.Decision = Complete
		return out, nil
	}
	oldest, blocker := in.Facts[0], in.Facts[0]
	var pressureAge time.Duration
	for _, fact := range in.Facts {
		if older(fact, oldest) {
			oldest = fact
		}
		if higherBlocker(fact, blocker) {
			blocker = fact
		}
		age, _ := factAge(in, fact)
		pressureAge = max(pressureAge, age)
	}
	out.Payload.OldestSubject = oldest.Subject
	out.Payload.ActionableAge = pressureAge
	out.Payload.Blocker = blocker.Subject
	out.Payload.BlockerRank = blocker.Rank
	out.Payload.Actor = blocker.Actor
	if out.Payload.Actor == "" {
		out.Payload.Actor = d.Responder
	}
	out.Payload.NextAction = blocker.NextAction
	out.Payload.BlockerAge, out.Payload.LastAdvance = factAge(in, blocker)
	out.Payload.priority = blocker.priority
	if d.Responder == "" || !in.ResponderAttached {
		out.Payload.Unattended = true
		return out, nil
	}
	out.Decision = pressureAt(d, pressureAge)
	return out, nil
}

func factAge(in Input, f Fact) (time.Duration, *time.Time) {
	advance := f.LastAdvance
	// The legacy single-fact input has no subject ambiguity. A duty-wide
	// timestamp is not evidence that any particular backlog subject advanced.
	if len(in.Facts) == 1 && !in.LastProgress.After(in.Now) && in.LastProgress.After(advance) {
		advance = in.LastProgress
	}
	if advance.After(f.ActionableAt) && !advance.After(in.Now) {
		return in.Now.Sub(advance), &advance
	}
	return max(0, in.Now.Sub(f.ActionableAt)), nil
}

func older(a, b Fact) bool {
	if a.ActionableAt.Equal(b.ActionableAt) {
		return a.Subject < b.Subject
	}
	return a.ActionableAt.Before(b.ActionableAt)
}

func higherBlocker(a, b Fact) bool {
	if a.priority != b.priority {
		return a.priority > b.priority
	}
	if a.Rank != b.Rank {
		return a.Rank != "" && (b.Rank == "" || a.Rank < b.Rank)
	}
	return older(a, b)
}

type plannedDuty struct {
	input  Input
	output Output
}

func orderDuties(duties []plannedDuty) {
	sort.SliceStable(duties, func(i, j int) bool {
		a, b := duties[i].output, duties[j].output
		if a.Payload.priority != b.Payload.priority {
			return a.Payload.priority > b.Payload.priority
		}
		if pressureRank(a.Decision) != pressureRank(b.Decision) {
			return pressureRank(a.Decision) > pressureRank(b.Decision)
		}
		if a.Payload.ActionableAge != b.Payload.ActionableAge {
			return a.Payload.ActionableAge > b.Payload.ActionableAge
		}
		return a.Payload.Responsibility < b.Payload.Responsibility
	})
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
