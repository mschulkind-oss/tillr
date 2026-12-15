package dst

import "slices"

// Progress describes one recovery round. Goals, PlanRequired and AllowedWait
// (item to mover) come from the fixture, not from the planner. Offered is the
// eligible roster frozen in fixture order at round start. CanAct describes
// capabilities at round end by unfinished item, including new entrants.
// Supply explicit empty rosters and cause lists when none were observed;
// nil means the corresponding evidence was not collected.
type Progress struct {
	Round, Bound                         int
	Goals                                []Goal
	PlanRequired                         []string
	AllowedWait                          map[string]string
	Offered, Served                      []string
	CanAct                               map[string][]string
	LostEligibility                      map[string]string // actor to intervening cause
	Observed                             map[string]ProgressItem
	Unresolved                           []WaitCause
	Safety                               []Finding
	UnavailableDependency, BlockedScript string
	WatchdogExpired                      bool
}

// ProgressItem records durable state and the applied plan separately. Next
// lists enabled moves for this item, not attempts from the completed round.
// An observed empty list means quiescence; nil means the probe was omitted.
type ProgressItem struct {
	State        string
	Plan         Plan
	Next         []Action
	Mover, Cause string
}

// WaitCause comes from unresolved durable records, independent of a claimed wait.
type WaitCause struct{ Item, Mover, ID string }

// CheckProgress returns continue only for a fair, unfinished round with a
// remaining move. The bound belongs to the case, not to production policy.
func CheckProgress(p Progress) string {
	for _, f := range p.Safety {
		if f.Outcome == "safety" {
			return "safety"
		}
	}
	if slices.ContainsFunc(p.Safety, func(f Finding) bool { return f.Outcome != "pass" }) ||
		p.UnavailableDependency != "" || p.BlockedScript != "" || p.WatchdogExpired ||
		p.Round < 1 || p.Round > p.Bound || len(p.Goals) == 0 ||
		p.Offered == nil || p.Served == nil || p.CanAct == nil || !p.fair() {
		return "unverified"
	}
	for _, id := range p.PlanRequired {
		plan := p.Observed[id].Plan
		if plan.Item != id || plan.Status != "selected" {
			return "unverified"
		}
	}
	outcome := "pass"
	for _, goal := range p.Goals {
		item := p.Observed[goal.Item]
		if goal.Item == "" || goal.State == "" || item.State == "" {
			return "unverified"
		}
		if item.State == goal.State {
			continue
		}
		actors := p.CanAct[goal.Item]
		if actors == nil {
			return "unverified"
		}
		if item.Mover != "" {
			if !slices.Contains(actors, item.Mover) {
				outcome = "progress"
				continue
			}
			if item.Mover == p.AllowedWait[goal.Item] && item.Cause != "" {
				if p.Unresolved == nil {
					return "unverified"
				}
				if slices.Contains(p.Unresolved, WaitCause{Item: goal.Item, Mover: item.Mover, ID: item.Cause}) {
					continue
				}
			}
		}
		if item.Next == nil {
			return "unverified"
		}
		if p.Round == p.Bound || !slices.ContainsFunc(item.Next, func(a Action) bool {
			return a.Actor != "" && a.Op != "" && slices.Contains(actors, a.Actor)
		}) {
			outcome = "progress"
		} else if outcome == "pass" {
			outcome = "continue"
		}
	}
	return outcome
}

func (p Progress) fair() bool {
	served, lost := 0, 0
	for i, actor := range p.Offered {
		if actor == "" || slices.Contains(p.Offered[:i], actor) {
			return false
		}
		if cause, ok := p.LostEligibility[actor]; ok {
			if cause == "" {
				return false
			}
			lost++
			continue
		}
		if served == len(p.Served) || p.Served[served] != actor {
			return false
		}
		served++
	}
	return served == len(p.Served) && lost == len(p.LostEligibility)
}
