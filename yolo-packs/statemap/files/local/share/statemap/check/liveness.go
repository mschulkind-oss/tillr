package check

import (
	"regexp"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

const (
	RuleLiveness       = "SM006"
	RuleLockLiveness   = "SM007"
	RuleBoundedRetry   = "SM008"
	RuleNonRetryable   = "SM009"
	RuleStrictLiveness = "SM010"
)

var monotonicWitness = regexp.MustCompile(`^([\pL_][\pL\p{Nd}_]*)\s*(?:>|!=)\s*prev$`)

func reachable(start string, adj map[string][]string) map[string]bool {
	seen := map[string]bool{start: true}
	queue := []string{start}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range adj[cur] {
			if !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
	}
	return seen
}

func checkLiveness(m *spec.Machine, opts Options, states map[string]*spec.State, order []string, events map[string]*spec.Event, initials []string, full map[string][]string, effects map[string]string, add func(int, string, string, ...any)) {
	// Retry SCCs exclude timeout and exhaustion edges: those are exits, not retries.
	retry := map[string][]string{}
	for _, tr := range m.Transitions {
		if states[tr.From] != nil && states[tr.To] != nil {
			retry[tr.From] = append(retry[tr.From], tr.To)
		}
	}
	component := map[string]int{}
	components := tarjanSCC(order, retry)
	for i, c := range components {
		for _, n := range c {
			component[n] = i
		}
	}
	reached := map[string]bool{}
	for _, n := range initials {
		for k := range reachable(n, full) {
			reached[k] = true
		}
	}
	goals := map[string]bool{}
	for _, n := range order {
		s := states[n]
		if s.Terminal || (m.Storage == nil && s.Kind == spec.StateHumanWait) || (m.Storage != nil && s.Reclaimable) {
			goals[n] = true
		}
	}
	if m.Storage == nil || len(goals) > 0 {
		reverse := map[string][]string{}
		for from, targets := range full {
			for _, to := range targets {
				reverse[to] = append(reverse[to], from)
			}
		}
		canFinish := map[string]bool{}
		queue := []string{}
		for _, n := range order {
			if goals[n] {
				canFinish[n] = true
				queue = append(queue, n)
			}
		}
		for len(queue) > 0 {
			n := queue[0]
			queue = queue[1:]
			for _, prev := range reverse[n] {
				if !canFinish[prev] {
					canFinish[prev] = true
					queue = append(queue, prev)
				}
			}
		}
		for _, n := range order {
			if reached[n] && !canFinish[n] {
				add(states[n].Line, RuleLiveness, "state %q has no path to a liveness destination", n)
			}
		}
	}
	holds := func(s *spec.State, resource string) bool {
		if s == nil {
			return false
		}
		for _, l := range s.Locks {
			if l == resource {
				return true
			}
		}
		return false
	}
	for _, n := range order {
		s := states[n]
		if len(s.Locks) == 0 {
			continue
		}
		d, err := time.ParseDuration(s.Timeout)
		if s.Kind != spec.StateWait || err != nil || d <= 0 || states[s.Escalate] == nil || len(states[s.Escalate].Locks) != 0 {
			add(s.Line, RuleLockLiveness, "lock-holding state %q requires a timed wait escalating to a lock-free state", n)
		}
		free := false
		for k := range reachable(n, full) {
			if states[k] != nil && len(states[k].Locks) == 0 {
				free = true
				break
			}
		}
		if !free {
			add(s.Line, RuleLockLiveness, "lock-holding state %q cannot reach a lock-free state", n)
		}
		for _, resource := range s.Locks {
			// Return paths include exhaustion, but only the ordinary branch
			// can be bounded. An exhausted counter can stay exhausted.
			locked := map[string][]string{}
			for from, targets := range full {
				if !holds(states[from], resource) {
					continue
				}
				for _, to := range targets {
					if holds(states[to], resource) {
						locked[from] = append(locked[from], to)
					}
				}
			}
			for _, tr := range m.Transitions {
				if tr.From != n {
					continue
				}
				if b := tr.Bounded; b != nil {
					if holds(states[b.Escalate], resource) && reachable(b.Escalate, locked)[n] {
						add(tr.Line, RuleLockLiveness, "cycle holding %q on exhaustion from %q to %q", resource, n, b.Escalate)
					}
					if b.Max > 0 && states[b.Escalate] != nil && !holds(states[b.Escalate], resource) {
						continue
					}
				}
				if holds(states[tr.To], resource) && reachable(tr.To, locked)[n] {
					add(tr.Line, RuleLockLiveness, "cycle holding %q has an unbounded edge from %q", resource, n)
				}
			}
		}
	}
	integer := map[string]bool{"int": true, "int32": true, "int64": true, "uint": true, "uint32": true, "uint64": true}
	errors := map[string]spec.ErrorClass{}
	for _, e := range m.Errors {
		errors[e.Name] = e
		if e.NonRetryable {
			s := states[e.Escalate]
			if s == nil || (!s.Held && !s.Terminal) || len(s.Locks) > 0 {
				add(e.Line, RuleNonRetryable, "non-retryable error %q must escalate to a lock-free held or terminal state", e.Name)
			}
		}
	}
	for _, tr := range m.Transitions {
		if b := tr.Bounded; b != nil {
			typed := false
			if m.Storage != nil {
				for _, c := range m.Storage.RetryColumns {
					if c == b.Counter {
						typed = true
					}
				}
			} else if ev := events[tr.Event]; ev != nil {
				for _, f := range ev.Input {
					if f.Name == b.Counter && integer[f.Type] {
						typed = true
					}
				}
			}
			if !typed {
				add(tr.Line, RuleBoundedRetry, "bounded counter %q is not a declared integer input or retry column", b.Counter)
			}
			if states[tr.From] != nil && states[b.Escalate] != nil && component[tr.From] == component[b.Escalate] {
				add(tr.Line, RuleBoundedRetry, "bounded escalation %q does not exit the retry SCC", b.Escalate)
			}
			if b.Escalate == "" || states[b.Escalate] == nil {
				add(tr.Line, RuleBoundedRetry, "bounded escalation %q is not a declared state", b.Escalate)
			}
			if b.EscalateEffect != "" {
				if prev, ok := effects[b.EscalateEffect]; ok && prev != tr.Event {
					add(tr.Line, RuleBoundedRetry, "escalation effect %q is bound to multiple events", b.EscalateEffect)
				} else {
					effects[b.EscalateEffect] = tr.Event
				}
			}
		}
		if e, ok := errors[tr.OnError]; ok && e.NonRetryable {
			dest := states[tr.To]
			if dest == nil || len(dest.Locks) > 0 || tr.To != e.Escalate || reachable(tr.To, full)[tr.From] {
				add(tr.Line, RuleNonRetryable, "non-retryable error %q retries or does not immediately escalate", e.Name)
			}
		}
	}
	if opts.Liveness && m.Storage == nil {
		checkStrictWitnesses(m, states, order, events, add)
	}
	// Coverage is per state and event, for lock holders and states with retry edges.
	for _, tr := range m.Transitions {
		s := states[tr.From]
		ev := events[tr.Event]
		if s == nil || ev == nil || ev.ErrorField == "" {
			continue
		}
		retryable := len(s.Locks) > 0
		for _, edge := range m.Transitions {
			if edge.From == tr.From && (edge.Bounded != nil || (states[edge.To] != nil && component[edge.From] == component[edge.To] && (edge.From == edge.To || len(components[component[edge.From]]) > 1))) {
				retryable = true
			}
		}
		if !retryable {
			continue
		}
		for _, e := range m.Errors {
			if !e.NonRetryable {
				continue
			}
			found := false
			for _, edge := range m.Transitions {
				if edge.From == tr.From && edge.Event == tr.Event && edge.OnError == e.Name {
					found = true
					break
				}
			}
			if !found {
				add(tr.Line, RuleNonRetryable, "state %q event %q lacks non-retryable error %q handler", tr.From, tr.Event, e.Name)
			}
		}
	}
}

func structuredWitness(tr spec.Transition, event *spec.Event) bool {
	match := monotonicWitness.FindStringSubmatch(strings.TrimSpace(tr.Witness))
	if match == nil || event == nil {
		return false
	}
	for _, f := range event.Input {
		if f.Name == match[1] {
			return true
		}
	}
	return false
}

func checkStrictWitnesses(m *spec.Machine, states map[string]*spec.State, order []string, events map[string]*spec.Event, add func(int, string, string, ...any)) {
	// Like SM003, remove edges proving progress before looking for cycles.
	// A prose witness alone cannot break a wait or lock-holding cycle.
	unproven := map[string][]string{}
	var prose []spec.Transition
	for _, tr := range m.Transitions {
		if states[tr.From] == nil || states[tr.To] == nil || tr.Bounded != nil || structuredWitness(tr, events[tr.Event]) {
			continue
		}
		unproven[tr.From] = append(unproven[tr.From], tr.To)
		if tr.Witness != "" {
			prose = append(prose, tr)
		}
	}
	for _, cycle := range tarjanSCC(order, unproven) {
		members := map[string]bool{}
		sensitive := false
		for _, n := range cycle {
			members[n] = true
			s := states[n]
			if s.Kind == spec.StateWait || len(s.Locks) > 0 {
				sensitive = true
			}
		}
		if !sensitive {
			continue
		}
		for _, tr := range prose {
			if members[tr.From] && members[tr.To] {
				add(tr.Line, RuleStrictLiveness, "cycle witness on %q must reference a monotonic event input field", tr.From)
			}
		}
	}
}
