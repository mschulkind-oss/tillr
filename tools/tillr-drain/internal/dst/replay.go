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
	r, _ := ReplayWithArtifact(ctx, c, a, enabled, check, nil)
	return r
}

// ReplayWithArtifact runs Replay with optional streaming evidence. Pass nil for
// no output, or a fresh NewArtifact for this exact resolved case. The caller
// validates the fixture vocabulary and must not mutate c or reuse the archive.
// This call owns finalization. Always check both returns: an archive error is
// separate from the first violation, which remains in the result.
func ReplayWithArtifact(ctx context.Context, c Case, a Adapter, enabled Enabled, check Check, archive *Artifact) (Result, error) {
	return ReplayAgainst(ctx, c, a, enabled, check, archive, nil, nil)
}

// ReplayAgainst stops before the next action if setup or a checked turn differs
// from expected. Pass nil for an original or repaired execution. Compare the
// results separately: a fresh violation must retain its own verdict and trace.
func ReplayAgainst(ctx context.Context, c Case, a Adapter, enabled Enabled, check Check, archive *Artifact, expected *Result, projectFacts ProjectFacts) (r Result, archiveErr error) {
	r.Case = c
	if archive != nil {
		if archive.finished || archive.next != 0 || archive.c.ID != c.ID {
			err := fmt.Errorf("expected a fresh archive for case %s", c.ID)
			return r.fail("driver", "archive", err.Error()), err
		}
		if err := verifyCase(c); err != nil {
			return r.fail("driver", "archive", err.Error()), err
		}
		defer func() {
			if !archive.finished {
				if r.Outcome == "" && archiveErr == nil {
					// A helper may panic or call Goexit. Do not recover it or invent
					// an observation for the last persisted attempt.
					r = r.fail("driver", "interrupted", "replay helper did not return")
					// Start or Check may not have produced a record for Finish.
					if archive.next != len(r.Turns)+1 {
						archiveErr = archive.seal(verdict{Outcome: r.Outcome, Code: r.Code, Reason: r.Reason, Turn: r.Turn, Incomplete: true})
						return
					}
				}
				if archiveErr == nil {
					archiveErr = archive.Finish(r)
				}
				if archiveErr != nil && !archive.finished {
					archiveErr = archive.incomplete(r.Turn, archiveErr)
				}
			}
			if archiveErr != nil && (r.Outcome == "" || r.Outcome == "pass") {
				r = r.fail("driver", "archive", archiveErr.Error())
			}
		}()
	}
	if c.Schema != 1 || c.FixtureVersion != 1 {
		return r.fail("unverified", "version", "unsupported case or fixture"), nil
	}
	if len(c.Actions) == 0 || len(c.Actions) > c.MaxSteps || len(c.Checks) == 0 {
		return r.fail("driver", "case", "invalid schedule or missing checks"), nil
	}
	if err := ctx.Err(); err != nil {
		r = r.fail("driver", "context", err.Error())
	} else {
		var err error
		r.Setup, err = a.Start(ctx)
		if err != nil {
			r = r.fail("setup", "start", err.Error())
		} else if ctxErr := ctx.Err(); ctxErr != nil {
			r = r.fail("driver", "context", ctxErr.Error())
		} else if r.Setup.Barrier == "" {
			r = r.fail("unverified", "barrier", "missing setup")
		}
	}
	if archive != nil {
		archiveErr = archive.Record(Turn{Observation: r.Setup})
	}
	if r.Outcome != "" || archiveErr != nil {
		return r, archiveErr
	}
	comparison := newTraceComparison(projectFacts)
	if expected != nil {
		if diff := comparison.at(*expected, r, 0); diff != "" {
			return r.fail("unverified", "divergence", diff), nil
		}
	}
	last := r.Setup
	for i, act := range c.Actions {
		r.Turn = i + 1
		if err := ctx.Err(); err != nil {
			return r.fail("driver", "context", err.Error()), nil
		}
		if !slices.Contains(enabled(last), act) {
			return r.fail("driver", "disabled", fmt.Sprintf("%+v after %s", act, last.Barrier)), nil
		}
		if archive != nil {
			if err := archive.Attempt(r.Turn, act); err != nil {
				return r, err
			}
		}
		var err error
		last, err = a.Step(ctx, act)
		r.Turns = append(r.Turns, Turn{Number: r.Turn, Action: act, Observation: last})
		r = r.checkTurn(ctx, err, check)
		if archive != nil {
			archiveErr = archive.Record(r.Turns[i])
		}
		if r.Outcome != "" || archiveErr != nil {
			return r, archiveErr
		}
		if expected != nil {
			if diff := comparison.at(*expected, r, r.Turn); diff != "" {
				return r.fail("unverified", "divergence", diff), nil
			}
		}
	}
	r.Outcome = "pass"
	return r, nil
}

// Keep partial observations on early exits. Record sees the same checked turn
// whether the prefix passed, failed, or could not be checked.
func (r Result) checkTurn(ctx context.Context, stepErr error, check Check) Result {
	if stepErr != nil {
		return r.fail("driver", "step", stepErr.Error())
	}
	if err := ctx.Err(); err != nil {
		return r.fail("driver", "context", err.Error())
	}
	last := &r.Turns[len(r.Turns)-1]
	if last.Barrier == "" {
		return r.fail("unverified", "barrier", "missing observation")
	}
	last.Checks = check(r.Case, r.Turns)
	for _, f := range last.Checks {
		switch f.Outcome {
		case "pass":
		case "safety", "progress", "unverified":
			return r.fail(f.Outcome, f.Code, f.Reason)
		default:
			return r.fail("driver", "check", "invalid finding outcome: "+f.Outcome)
		}
	}
	for _, name := range r.Case.Checks {
		if !slices.ContainsFunc(last.Checks, func(f Finding) bool { return f.Code == name }) {
			return r.fail("unverified", name, "missing check")
		}
	}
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

// Both online and final comparisons advance the same projections in turn order.
type traceComparison struct{ left, right traceProjection }

func newTraceComparison(facts ProjectFacts) traceComparison {
	return traceComparison{
		left:  traceProjection{aliases: Aliases{}, facts: facts},
		right: traceProjection{aliases: Aliases{}, facts: facts},
	}
}

func (c *traceComparison) at(first, second Result, n int) string {
	x, y := Turn{Observation: first.Setup}, Turn{Observation: second.Setup}
	if n == 0 {
		if diff := difference(first.Case, second.Case); diff != "" {
			return diff
		}
	} else {
		if n > len(first.Turns) || n > len(second.Turns) {
			return "turn count"
		}
		x, y = first.Turns[n-1], second.Turns[n-1]
	}
	var err error
	x.Observation, err = c.left.apply(x.Observation)
	if err != nil {
		return err.Error()
	}
	y.Observation, err = c.right.apply(y.Observation)
	if err != nil {
		return err.Error()
	}
	return difference(x, y)
}

// Compare preserves the first execution, even when the second diverges.
// Compare ordered fields, not hashes, so a mismatch names its first witness.
func Compare(first, second Result, projectFacts ProjectFacts) Result {
	comparison := newTraceComparison(projectFacts)
	mismatch := func(turn int, reason string) Result {
		r := first.fail("unverified", "divergence", reason)
		r.Turn = turn
		return r
	}
	for n := 0; n <= max(len(first.Turns), len(second.Turns)); n++ {
		if diff := comparison.at(first, second, n); diff != "" {
			return mismatch(n, diff)
		}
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
