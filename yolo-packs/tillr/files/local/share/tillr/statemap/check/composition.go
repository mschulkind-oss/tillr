package check

import (
	"fmt"
	"sort"

	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

// Rule IDs for composed recovery over the canonical graph. They run only on
// composed machines: strict ones, or any machine declaring slot, spawns or awaits.
const (
	RuleComposition   = "SM014"
	RuleWinningPath   = "SM016"
	RuleDeadlineReset = "SM017"
)

// timedOutOutcome is the outcome a deadline-bearing slot adds to its required set.
const timedOutOutcome = "timed-out"

// composed reports whether m takes part in composition checks.
func composed(m *spec.Machine) bool {
	if m.Strict || len(m.Slots) > 0 {
		return true
	}
	for _, s := range m.States {
		if s.Awaits != "" {
			return true
		}
	}
	for _, tr := range m.Transitions {
		if tr.Spawns != nil || tr.Awaits != nil {
			return true
		}
	}
	return false
}

// CheckComposition checks slot composition across canonical machines. Machines
// sharing a name are reported once per extra declaration and excluded from
// composition, so one canonical name never resolves to two graphs.
func CheckComposition(machines []*spec.Machine) []Diagnostic {
	var diags []Diagnostic
	byName := make(map[string]*spec.Machine, len(machines))
	for _, m := range machines {
		if prev, dup := byName[m.Name]; dup {
			diags = append(diags, compDiag(m, m.Line, RuleComposition,
				"duplicate machine %q (first declared at %s:%d)", m.Name, prev.File, prev.Line))
			continue
		}
		byName[m.Name] = m
	}
	for _, m := range machines {
		if byName[m.Name] != m || !composed(m) {
			continue
		}
		diags = append(diags, checkMachineComposition(m, byName)...)
	}
	return diags
}

func compDiag(m *spec.Machine, line int, rule, format string, args ...any) Diagnostic {
	if line <= 0 {
		line = m.Line
		if line <= 0 {
			line = 1
		}
	}
	return Diagnostic{File: m.File, Line: line, Rule: rule, Message: fmt.Sprintf(format, args...)}
}

// automaticEdge reports whether tr fires without a person, a shutdown or an observation.
func automaticEdge(m *spec.Machine, tr spec.Transition) bool {
	return m.TriggerOf(tr) == spec.TriggerAutomatic
}

// reachableTerminals returns the terminal states of child reachable from entry.
func reachableTerminals(child *spec.Machine, entry string) []string {
	adj := map[string][]string{}
	for _, tr := range child.Transitions {
		adj[tr.From] = append(adj[tr.From], tr.To)
	}
	seen := map[string]bool{entry: true}
	queue := []string{entry}
	var terms []string
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if st, ok := child.StateByName(n); ok && st.Terminal {
			terms = append(terms, n)
		}
		for _, next := range adj[n] {
			if !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
	}
	sort.Strings(terms)
	return terms
}

func checkMachineComposition(m *spec.Machine, byName map[string]*spec.Machine) []Diagnostic {
	var diags []Diagnostic
	add := func(line int, rule, format string, args ...any) {
		diags = append(diags, compDiag(m, line, rule, format, args...))
	}

	if m.Strict && len(m.Actors) == 0 {
		add(m.Line, RuleComposition, "strict router %q requires an actor stanza", m.Name)
	}

	slots := map[string]spec.SlotDecl{}
	for _, sd := range m.Slots {
		if _, dup := slots[sd.Name]; dup {
			add(sd.Line, RuleComposition, "duplicate slot %q in machine %q", sd.Name, m.Name)
			continue
		}
		slots[sd.Name] = sd
	}

	// Awaiting states must name a declared slot, and each slot binds exactly one.
	awaitStates := map[string][]spec.State{}
	for _, st := range m.States {
		if st.Awaits == "" {
			continue
		}
		if _, ok := slots[st.Awaits]; !ok {
			add(st.Line, RuleComposition, "state %q awaits undeclared slot %q", st.Name, st.Awaits)
			continue
		}
		awaitStates[st.Awaits] = append(awaitStates[st.Awaits], st)
	}

	for _, sd := range m.Slots {
		if slots[sd.Name].Line != sd.Line {
			continue // duplicate already reported
		}
		child, ok := byName[sd.Machine]
		if !ok {
			add(sd.Line, RuleComposition, "slot %q names unresolved machine %q", sd.Name, sd.Machine)
			continue
		}
		entry, ok := child.StateByName(sd.Entry)
		if !ok {
			add(sd.Line, RuleComposition, "slot %q names unresolved entry %q in machine %q", sd.Name, sd.Entry, sd.Machine)
			continue
		}
		if entry.Terminal {
			add(sd.Line, RuleComposition, "slot %q entry %q is terminal in machine %q", sd.Name, sd.Entry, sd.Machine)
		}

		required := map[string]bool{}
		for _, o := range reachableTerminals(child, sd.Entry) {
			required[o] = true
		}
		for _, o := range sd.Outcomes {
			required[o] = true
		}
		if sd.Deadline != "" {
			required[timedOutOutcome] = true
		}

		awaiting := awaitStates[sd.Name]
		switch {
		case len(awaiting) == 0:
			add(sd.Line, RuleComposition, "slot %q has no awaits=%s state", sd.Name, sd.Name)
			continue
		case len(awaiting) > 1:
			add(awaiting[1].Line, RuleComposition, "slot %q is awaited by more than one state", sd.Name)
			continue
		}
		w := awaiting[0]

		var spawns int
		for _, tr := range m.Transitions {
			if tr.Spawns != nil && tr.Spawns.Slot == sd.Name {
				spawns++
				if tr.Spawns.Machine != sd.Machine || tr.Spawns.Entry != sd.Entry {
					add(tr.Spawns.Line, RuleComposition, "spawns for slot %q disagrees with its machine=%s entry=%s", sd.Name, sd.Machine, sd.Entry)
				}
				if tr.To != w.Name {
					add(tr.Spawns.Line, RuleComposition, "spawns for slot %q enters %q, not awaiting state %q", sd.Name, tr.To, w.Name)
				}
				if tr.Admission != spec.AdmissionCommitted {
					add(tr.Spawns.Line, RuleComposition, "spawns for slot %q must be on admission committed", sd.Name)
				}
				if !automaticEdge(m, tr) {
					add(tr.Spawns.Line, RuleWinningPath, "spawns for slot %q is not automatic (manual-only admission)", sd.Name)
				}
			}
		}
		if spawns == 0 {
			add(sd.Line, RuleComposition, "slot %q has no committed spawns edge", sd.Name)
		}

		for o := range required {
			var auto, other bool
			for _, tr := range m.Transitions {
				if tr.From != w.Name || tr.Awaits == nil || tr.Awaits.Slot != sd.Name {
					continue
				}
				for _, got := range tr.Awaits.Outcomes {
					if got != o {
						continue
					}
					if automaticEdge(m, tr) {
						auto = true
					} else {
						other = true
					}
				}
			}
			switch {
			case auto:
			case other:
				add(w.Line, RuleWinningPath, "outcome %q of slot %q has only manual, shutdown or observation fallback", o, sd.Name)
			default:
				add(w.Line, RuleWinningPath, "outcome %q of slot %q has no winning automatic path", o, sd.Name)
			}
		}
	}

	for _, tr := range m.Transitions {
		if tr.Spawns != nil {
			if _, ok := slots[tr.Spawns.Slot]; !ok {
				add(tr.Spawns.Line, RuleComposition, "spawns names undeclared slot %q", tr.Spawns.Slot)
			}
		}
		if tr.Awaits != nil {
			sd, ok := slots[tr.Awaits.Slot]
			if !ok {
				add(tr.Awaits.Line, RuleComposition, "awaits names undeclared slot %q", tr.Awaits.Slot)
				continue
			}
			if from, _ := m.StateByName(tr.From); from == nil || from.Awaits != tr.Awaits.Slot {
				add(tr.Awaits.Line, RuleComposition, "awaits %q outcome edge leaves a state that does not await it", tr.Awaits.Slot)
			}
			child, ok := byName[sd.Machine]
			if !ok {
				continue
			}
			required := map[string]bool{}
			for _, o := range reachableTerminals(child, sd.Entry) {
				required[o] = true
			}
			for _, o := range sd.Outcomes {
				required[o] = true
			}
			if sd.Deadline != "" {
				required[timedOutOutcome] = true
			}
			for _, o := range tr.Awaits.Outcomes {
				if !required[o] {
					add(tr.Awaits.Line, RuleComposition, "awaits %q names outcome %q outside its required set", tr.Awaits.Slot, o)
				}
			}
		}
		if tr.To != "" && tr.From != tr.To && tr.Spawns == nil {
			if to, _ := m.StateByName(tr.To); to != nil && to.Awaits != "" {
				add(tr.Line, RuleComposition, "ingress into awaiting state %q must be a spawns edge", tr.To)
			}
		}
	}

	diags = append(diags, checkAdmissionFallbacks(m)...)
	diags = append(diags, checkDeadlineResets(m)...)
	return diags
}

// checkAdmissionFallbacks requires every committed spawn admission to have a
// winning automatic failed branch, and every failed branch to be automatic.
func checkAdmissionFallbacks(m *spec.Machine) []Diagnostic {
	var diags []Diagnostic
	type key struct{ from, event string }
	failed := map[key][]spec.Transition{}
	committed := map[key]spec.Transition{}
	for _, tr := range m.Transitions {
		k := key{tr.From, tr.Event}
		switch tr.Admission {
		case spec.AdmissionFailed:
			failed[k] = append(failed[k], tr)
		case spec.AdmissionCommitted:
			if tr.Spawns != nil {
				committed[k] = tr
			}
		}
	}
	for k, tr := range committed {
		var autoFailed bool
		for _, f := range failed[k] {
			if automaticEdge(m, f) {
				autoFailed = true
				continue
			}
			diags = append(diags, compDiag(m, f.Line, RuleWinningPath,
				"admission failed on %s/%s has only manual, shutdown or observation fallback", k.from, k.event))
		}
		if !autoFailed {
			diags = append(diags, compDiag(m, tr.Line, RuleWinningPath,
				"admission on %s/%s has no automatic admission failed branch (indefinite refusal)", k.from, k.event))
		}
	}
	return diags
}

// checkDeadlineResets proves every automatic cycle that carries a deadline
// (a spawn, an awaiting state) escapes through a finite episode-scoped bound
// whose escalation leaves the cycle. A failed admission self-loop with no
// episode bound is an indefinite refusal.
func checkDeadlineResets(m *spec.Machine) []Diagnostic {
	var diags []Diagnostic
	var nodes []string
	var edges []spec.Transition
	for _, st := range m.States {
		nodes = append(nodes, st.Name)
	}
	for _, tr := range m.Transitions {
		if tr.Admission == spec.AdmissionFailed && tr.From == tr.To {
			if tr.Bounded == nil || tr.Bounded.Scope != spec.BoundScopeEpisode {
				diags = append(diags, compDiag(m, tr.Line, RuleDeadlineReset,
					"admission failed self-loop on %s/%s needs bounded scope=episode (indefinite refusal)", tr.From, tr.Event))
			}
		}
		if automaticEdge(m, tr) {
			edges = append(edges, tr)
		}
	}
	return append(diags, deadlineCycles(m, nodes, edges)...)
}

// deadlineCycles reports each cyclic component that carries a deadline and has
// no escaping bound. An escaping bound breaks only the cycles it sits on, so the
// component is peeled of those edges and re-examined.
func deadlineCycles(m *spec.Machine, nodes []string, edges []spec.Transition) []Diagnostic {
	var diags []Diagnostic
	adj := map[string][]string{}
	for _, tr := range edges {
		adj[tr.From] = append(adj[tr.From], tr.To)
	}
	for _, comp := range tarjanSCC(nodes, adj) {
		inComp := map[string]bool{}
		for _, n := range comp {
			inComp[n] = true
		}
		var internal, escaping, rest []spec.Transition
		for _, tr := range edges {
			if !inComp[tr.From] || !inComp[tr.To] {
				continue
			}
			internal = append(internal, tr)
			if tr.Bounded != nil && tr.Bounded.Scope == spec.BoundScopeEpisode && !inComp[tr.Bounded.Escalate] {
				escaping = append(escaping, tr)
			} else {
				rest = append(rest, tr)
			}
		}
		cyclic := len(comp) > 1
		for _, tr := range internal {
			if tr.From == tr.To {
				cyclic = true
			}
		}
		if !cyclic {
			continue
		}
		if len(escaping) > 0 {
			diags = append(diags, deadlineCycles(m, comp, rest)...)
			continue
		}
		var deadline bool
		for _, tr := range internal {
			if tr.Spawns != nil || tr.Awaits != nil {
				deadline = true
			}
			if from, _ := m.StateByName(tr.From); from != nil && from.Awaits != "" {
				deadline = true
			}
		}
		if !deadline {
			continue
		}
		sort.Strings(comp)
		line := m.Line
		if len(internal) > 0 {
			line = internal[0].Line
		}
		diags = append(diags, compDiag(m, line, RuleDeadlineReset,
			"deadline-reset cycle through %v has no escaping bounded scope=episode", comp))
	}
	return diags
}
