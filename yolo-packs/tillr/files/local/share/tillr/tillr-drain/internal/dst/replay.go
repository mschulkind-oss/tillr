package dst

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Case holds resolved actions, not instructions to generate a new schedule.
type Case struct {
	Schema, FixtureVersion   int
	ID, Scenario, Scope      string
	Inputs, Actors, Faults   []string
	MaxSteps, RecoveryRounds int
	Actions                  []Action
	Checks                   []string
	Goals                    []Goal
}

type Goal struct{ Item, State string }
type Action struct {
	Actor, Op, Arg string
	Round          int
}
type Plan struct {
	Status, Item, Action, Reason, Seat, Run, Lane string
	Waiter, WaitReason, WaitSource                string
}
type Observation struct {
	Barrier, LogicalTime string
	Snapshot
	Plan             Plan
	Delivery         string
	Queued, Consumed int
	Facts            json.RawMessage
}
type Finding struct{ Code, Outcome, Reason string }
type Turn struct {
	Number int
	Action Action
	Observation
	Checks []Finding
}
type Result struct {
	Case                  Case
	Setup                 Observation
	Turns                 []Turn
	Outcome, Code, Reason string
	Turn                  int
}
type Adapter interface {
	Start(context.Context) (Observation, error)
	Step(context.Context, Action) (Observation, error)
}
type Enabled func(Observation) []Action
type Check func(Case, []Turn) []Finding

func (r Result) fail(outcome, code, reason string) Result {
	r.Outcome, r.Code, r.Reason = outcome, code, reason
	return r
}

// Replay checks every observed prefix, including the last turn. Enabled and
// Check must only inspect their inputs; the adapter owns all effects.
func Replay(ctx context.Context, c Case, a Adapter, enabled Enabled, check Check) Result {
	r := Result{Case: c}
	if c.Schema != 1 || c.FixtureVersion != 1 {
		return r.fail("unverified", "version", "unsupported case or fixture")
	}
	if len(c.Actions) == 0 || len(c.Actions) > c.MaxSteps || len(c.Checks) == 0 {
		return r.fail("driver", "case", "invalid schedule or missing checks")
	}
	if err := ctx.Err(); err != nil {
		return r.fail("driver", "context", err.Error())
	}
	var err error
	r.Setup, err = a.Start(ctx)
	if err != nil {
		return r.fail("setup", "start", err.Error())
	}
	last := r.Setup
	if last.Barrier == "" {
		return r.fail("unverified", "barrier", "missing setup")
	}
	for i, act := range c.Actions {
		r.Turn = i + 1
		if err := ctx.Err(); err != nil {
			return r.fail("driver", "context", err.Error())
		}
		if !slices.Contains(enabled(last), act) {
			return r.fail("driver", "disabled", fmt.Sprintf("%+v after %s", act, last.Barrier))
		}
		last, err = a.Step(ctx, act)
		r.Turns = append(r.Turns, Turn{Number: r.Turn, Action: act, Observation: last})
		if err != nil {
			return r.fail("driver", "step", err.Error())
		}
		if err := ctx.Err(); err != nil {
			return r.fail("driver", "context", err.Error())
		}
		if last.Barrier == "" {
			return r.fail("unverified", "barrier", "missing observation")
		}
		results := check(c, r.Turns)
		r.Turns[i].Checks = results
		for _, f := range results {
			switch f.Outcome {
			case "pass":
			case "safety", "progress", "unverified":
				return r.fail(f.Outcome, f.Code, f.Reason)
			default:
				return r.fail("driver", "check", "invalid finding outcome: "+f.Outcome)
			}
		}
		for _, name := range c.Checks {
			if !slices.ContainsFunc(results, func(f Finding) bool { return f.Code == name }) {
				return r.fail("unverified", name, "missing check")
			}
		}
	}
	r.Outcome = "pass"
	return r
}

// Aliases assigns a distinct role to each observed identity in a namespace.
// The same table spans setup and all turns, including loop replacement.
type Aliases map[string][]string

func (a Aliases) Name(kind, value string) string {
	if value == "" {
		return ""
	}
	i := slices.Index(a[kind], value)
	if i < 0 {
		i = len(a[kind])
		a[kind] = append(a[kind], value)
	}
	return fmt.Sprintf("%s:%d", kind, i+1)
}

type ProjectFacts func(Aliases, json.RawMessage) (json.RawMessage, error)

func project(o Observation, a Aliases, projectFacts ProjectFacts) (Observation, error) {
	o.Plan.Run = a.Name("run", o.Plan.Run)
	o.Events = slices.Clone(o.Events)
	for i, e := range o.Events {
		e.Seq = int64(i + 1)
		switch e.ObjectType {
		case "run", "landing":
			e.Object = a.Name(e.ObjectType, e.Object)
		}
		o.Events[i] = e
	}
	o.Lanes = slices.Clone(o.Lanes)
	for i, l := range o.Lanes {
		if l.Owner != nil {
			owner := a.Name("run", *l.Owner)
			o.Lanes[i].Owner = &owner
		}
	}
	var err error
	if len(o.Facts) > 0 {
		if projectFacts == nil {
			return o, fmt.Errorf("missing facts projection")
		}
		o.Facts, err = projectFacts(a, o.Facts)
	}
	return o, err
}

// Compare preserves the first execution, even when the second diverges.
// Compare ordered fields, not hashes, so a mismatch names its first witness.
func Compare(first, second Result, projectFacts ProjectFacts) Result {
	left, right := Aliases{}, Aliases{}
	mismatch := func(turn int, reason string) Result {
		r := first.fail("unverified", "divergence", reason)
		r.Turn = turn
		return r
	}
	if diff := difference(first.Case, second.Case); diff != "" {
		return mismatch(0, diff)
	}
	for n := 0; n <= min(len(first.Turns), len(second.Turns)); n++ {
		x, y := Turn{Observation: first.Setup}, Turn{Observation: second.Setup}
		if n > 0 {
			x, y = first.Turns[n-1], second.Turns[n-1]
		}
		var err error
		x.Observation, err = project(x.Observation, left, projectFacts)
		if err != nil {
			return mismatch(n, err.Error())
		}
		y.Observation, err = project(y.Observation, right, projectFacts)
		if err != nil {
			return mismatch(n, err.Error())
		}
		if diff := difference(x, y); diff != "" {
			return mismatch(n, diff)
		}
	}
	if len(first.Turns) != len(second.Turns) {
		return mismatch(1+min(len(first.Turns), len(second.Turns)), "turn count")
	}
	if first.Outcome != second.Outcome || first.Code != second.Code || first.Reason != second.Reason || first.Turn != second.Turn {
		return mismatch(min(first.Turn, second.Turn), fmt.Sprintf("%s/%s/%s at %d vs %s/%s/%s at %d", first.Outcome, first.Code, first.Reason, first.Turn, second.Outcome, second.Code, second.Reason, second.Turn))
	}
	return first
}

func difference(x, y any) string {
	a, err := json.MarshalIndent(x, "", "  ")
	if err != nil {
		return err.Error()
	}
	b, err := json.MarshalIndent(y, "", "  ")
	if err != nil {
		return err.Error()
	}
	l, r := strings.Split(string(a), "\n"), strings.Split(string(b), "\n")
	for i := range min(len(l), len(r)) {
		if l[i] != r[i] {
			return fmt.Sprintf("field line %d: %s vs %s", i+1, l[i], r[i])
		}
	}
	if len(l) != len(r) {
		return "different field count"
	}
	return ""
}
