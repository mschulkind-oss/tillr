package dst

import (
	"encoding/json"
	"fmt"
	"slices"
)

// ReplayCase is the resolved-case replay used by schedule reduction.
// Implementations must replay the same fixture from a clean state.
type ReplayCase func(Case) Result

type failureEventRole struct {
	Kind, ObjectType, Object string
}

type failureLaneRole struct{ Owner string }

type failureIdentity struct {
	Outcome, Code, Reason, Barrier string
	Projection                     string
	PlanRun                        string
	Events                         []failureEventRole
	Lanes                          []failureLaneRole
}

// FailureIdentity identifies the original verdict and failing boundary. Raw
// run and landing identities are projected to stable roles in trace order.
func FailureIdentity(r Result, projectFacts ...ProjectFacts) string {
	var facts ProjectFacts
	if len(projectFacts) > 0 {
		facts = projectFacts[0]
	}
	projection := traceProjection{aliases: Aliases{}, facts: facts}
	observations := make([]Observation, 0, len(r.Turns)+1)
	observations = append(observations, r.Setup)
	for _, turn := range r.Turns {
		observations = append(observations, turn.Observation)
	}
	at := r.Turn
	if at < 0 || at >= len(observations) {
		at = len(observations) - 1
	}
	id := failureIdentity{
		Outcome: r.Outcome, Code: r.Code, Reason: r.Reason,
		Barrier: observations[at].Barrier,
	}
	var failing Observation
	for i := 0; i <= at; i++ {
		projected, err := projection.apply(observations[i])
		if err != nil {
			id.Projection = err.Error()
			break
		}
		failing = projected
	}
	if id.Projection == "" {
		id.Barrier = failing.Barrier
		id.PlanRun = failing.Plan.Run
		for _, event := range failing.Events {
			if event.ObjectType == "run" || event.ObjectType == "landing" {
				id.Events = append(id.Events, failureEventRole{event.Kind, event.ObjectType, event.Object})
			}
		}
		for _, lane := range failing.Lanes {
			if lane.Owner != nil {
				id.Lanes = append(id.Lanes, failureLaneRole{*lane.Owner})
			}
		}
	}
	encoded, err := json.Marshal(id)
	if err != nil {
		return fmt.Sprintf("projection:%s", err)
	}
	return string(encoded)
}

// ReduceCase removes optional facts while preserving the original failure
// identity. It returns the original case unchanged if the original replay does
// not reproduce or a replacement fails to replay twice consistently.
func ReduceCase(original Case, replay ReplayCase, projectFacts ...ProjectFacts) (Case, bool) {
	if replay == nil {
		return cloneCase(original), false
	}
	resolvedOriginal, err := ResolveCase(original)
	if err != nil {
		return cloneCase(original), false
	}
	first := replay(resolvedOriginal)
	if !productFailure(first.Outcome) {
		return cloneCase(resolvedOriginal), false
	}
	var facts ProjectFacts
	if len(projectFacts) > 0 {
		facts = projectFacts[0]
	}
	target := FailureIdentity(first, facts)
	reproduces := func(c Case) (Case, bool) {
		resolved, err := ResolveCase(c)
		if err != nil {
			return Case{}, false
		}
		one := replay(resolved)
		if !productFailure(one.Outcome) || FailureIdentity(one, facts) != target {
			return Case{}, false
		}
		two := replay(resolved)
		if !productFailure(two.Outcome) || FailureIdentity(two, facts) != target {
			return Case{}, false
		}
		if Compare(one, two, facts).Outcome == "unverified" {
			return Case{}, false
		}
		return resolved, true
	}

	current := cloneCase(resolvedOriginal)

	// Delete largest contiguous ranges first, advancing over the tail with
	// each chunk width before halving it. Replay, not a guessed prerequisite
	// table, decides whether a smaller prefix is legal.
	for len(current.Actions) > 1 {
		changed := false
		width := len(current.Actions) / 2
		for !changed && width >= 1 {
			for start := 0; start < len(current.Actions); start += width {
				end := min(start+width, len(current.Actions))
				candidate := cloneCase(current)
				candidate.Actions = append(append([]Action{}, candidate.Actions[:start]...), candidate.Actions[end:]...)
				if len(candidate.Actions) == 0 {
					continue
				}
				candidate = compactActionRounds(candidate)
				if resolved, ok := reproduces(candidate); ok {
					current = resolved
					changed = true
					break
				}
			}
			width /= 2
		}
		if !changed {
			break
		}
	}

	// Remove optional fault declarations in original order. After an accepted
	// deletion, the next undeclared fault has shifted into the same slot.
	for i := 0; i < len(current.Faults); {
		candidate := cloneCase(current)
		candidate.Faults = append(append([]string{}, candidate.Faults[:i]...), candidate.Faults[i+1:]...)
		if resolved, ok := reproduces(candidate); ok {
			current = resolved
			continue
		}
		i++
	}

	for i := range current.Actions {
		if current.Actions[i].Arg == "" {
			continue
		}
		candidate := cloneCase(current)
		candidate.Actions[i].Arg = ""
		if resolved, ok := reproduces(candidate); ok {
			current = resolved
		}
	}

	if _, ok := reproduces(current); !ok {
		return cloneCase(resolvedOriginal), false
	}
	return cloneCase(current), true
}

func productFailure(outcome string) bool {
	return outcome == "safety" || outcome == "progress"
}

func compactActionRounds(c Case) Case {
	c = cloneCase(c)
	next := 0
	last := 0
	for i := range c.Actions {
		if c.Actions[i].Round == 0 {
			continue
		}
		if c.Actions[i].Round != last {
			next++
			last = c.Actions[i].Round
		}
		c.Actions[i].Round = next
	}
	return c
}

func cloneCase(c Case) Case {
	out := c
	out.Inputs = slices.Clone(c.Inputs)
	out.Actors = slices.Clone(c.Actors)
	out.Faults = slices.Clone(c.Faults)
	out.Actions = slices.Clone(c.Actions)
	out.Checks = slices.Clone(c.Checks)
	out.Goals = slices.Clone(c.Goals)
	return out
}
