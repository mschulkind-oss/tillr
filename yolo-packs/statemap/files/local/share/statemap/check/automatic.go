package check

import (
	"strings"

	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

// Rule IDs for automatic recovery. They run only under Options.Liveness, and
// only on a router that declares an actor stanza.
const (
	RuleDeclarations  = "SM011"
	RuleFaultRecovery = "SM012"
	RuleClosedCycle   = "SM013"
)

// autoEdge is one transition whose endpoints are declared, with its trigger
// already resolved through the actor stanza.
type autoEdge struct {
	tr      spec.Transition
	trigger spec.Trigger
}

// effectiveRole is the role a state plays for recovery, or "" for none. A
// storage machine's unnamed states are storage-view, which is exempt.
func effectiveRole(m *spec.Machine, s *spec.State) spec.StateRole {
	if s.Role != "" {
		return s.Role
	}
	if m.Storage != nil {
		return spec.RoleStorageView
	}
	if s.Terminal || s.Held || s.Kind == spec.StateHumanWait {
		return ""
	}
	return spec.RoleOperational
}

// admissionPaired reports whether exactly one committed and one failed
// admission sit on (from, event), with a failed self-loop that the automatic
// trigger fires.
func admissionPaired(m *spec.Machine, from, event string) bool {
	committed, failed, failedOK := 0, 0, false
	for _, tr := range m.Transitions {
		if tr.From != from || tr.Event != event {
			continue
		}
		switch tr.Admission {
		case spec.AdmissionCommitted:
			committed++
		case spec.AdmissionFailed:
			failed++
			failedOK = tr.To == from && m.TriggerOf(tr) == spec.TriggerAutomatic
		}
	}
	return committed == 1 && failed == 1 && failedOK
}

// backward returns the nodes that can reach a seed by walking edges in reverse.
func backward(seeds []string, reverse map[string][]string) map[string]bool {
	seen := map[string]bool{}
	queue := append([]string(nil), seeds...)
	for _, s := range seeds {
		seen[s] = true
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, prev := range reverse[cur] {
			if !seen[prev] {
				seen[prev] = true
				queue = append(queue, prev)
			}
		}
	}
	return seen
}

// checkAutomaticRecovery applies SM011 to SM013. The automatic graph holds the
// edges an automatic trigger fires, the wait timeouts, and the bounded
// escalations of those edges. It leaves out failed admissions, which never
// count as progress.
func checkAutomaticRecovery(m *spec.Machine, states map[string]*spec.State, order []string, add func(int, string, string, ...any)) {
	storage := m.Storage != nil

	seenActor := map[string]int{}
	for _, a := range m.Actors {
		if first, dup := seenActor[a.Name]; dup {
			add(a.Line, RuleDeclarations, "actor %q is mapped more than once (first at line %d)", a.Name, first)
			continue
		}
		seenActor[a.Name] = a.Line
	}

	var edges []autoEdge
	for _, tr := range m.Transitions {
		if states[tr.From] == nil || states[tr.To] == nil {
			continue
		}
		trig := m.TriggerOf(tr)
		switch {
		case trig != "":
		case tr.Actor == "":
			add(tr.Line, RuleDeclarations, "transition from %q on %q has no actor and no trigger line", tr.From, tr.Event)
		default:
			add(tr.Line, RuleDeclarations, "actor %q on transition from %q on %q is not mapped by an actor line and has no trigger line", tr.Actor, tr.From, tr.Event)
		}
		edges = append(edges, autoEdge{tr: tr, trigger: trig})
	}

	// Roles (SM011). Held and human-wait states must name one, except in storage mode.
	incoming := map[string][]autoEdge{}
	for _, e := range edges {
		incoming[e.tr.To] = append(incoming[e.tr.To], e)
	}
	for _, n := range order {
		s := states[n]
		if s.Terminal {
			if s.Role != "" {
				add(s.Line, RuleDeclarations, "terminal state %q cannot take a role", n)
			}
			continue
		}
		held := s.Held || s.Kind == spec.StateHumanWait
		if storage {
			if s.Role != "" && s.Role != spec.RoleStorageView {
				add(s.Line, RuleDeclarations, "storage-mode state %q may take only role storage-view", n)
			}
			continue
		}
		if s.Role == "" {
			if held {
				add(s.Line, RuleDeclarations, "held or human_wait state %q must name its role", n)
			}
			continue
		}
		switch s.Role {
		case spec.RoleOperational, spec.RoleFault:
		case spec.RoleIdle:
			if held {
				add(s.Line, RuleDeclarations, "idle state %q cannot be held or human_wait", n)
			}
		case spec.RoleOwnerDecision:
			if s.Kind != spec.StateHumanWait || s.Owner != "owner" {
				add(s.Line, RuleDeclarations, "owner-decision state %q must be human_wait with owner=owner", n)
			}
		case spec.RoleProjection:
			for _, e := range incoming[n] {
				if e.trigger != spec.TriggerObservation {
					add(e.tr.Line, RuleDeclarations, "projection state %q has an incoming %q transition; every edge into a projection must be observation", n, e.trigger)
				}
			}
		case spec.RoleStorageView:
			add(s.Line, RuleDeclarations, "role storage-view is legal only in storage mode (state %q)", n)
		default:
			add(s.Line, RuleDeclarations, "unknown role %q on state %q", s.Role, n)
		}
	}

	// Admission pairs (SM011). A committed edge with no partner in a fault
	// state is reported as SM012 instead.
	for _, e := range edges {
		tr := e.tr
		if tr.Admission == "" {
			continue
		}
		if e.trigger != "" && e.trigger != spec.TriggerAutomatic {
			add(tr.Line, RuleDeclarations, "admission %q on transition from %q on %q must be automatic, not %q", tr.Admission, tr.From, tr.Event, e.trigger)
		}
		if tr.Admission == spec.AdmissionFailed && tr.From != tr.To {
			add(tr.Line, RuleDeclarations, "failed admission from %q on %q must be a self-loop", tr.From, tr.Event)
		}
		committed, failed, others := 0, 0, 0
		for _, o := range m.Transitions {
			if o.From != tr.From || o.Event != tr.Event {
				continue
			}
			switch o.Admission {
			case spec.AdmissionCommitted:
				committed++
			case spec.AdmissionFailed:
				failed++
			default:
				others++
			}
		}
		if committed > 1 || failed > 1 {
			add(tr.Line, RuleDeclarations, "admission on (%q, %q) is not one committed and one failed transition", tr.From, tr.Event)
		}
		if others > 0 && (committed > 0 || failed > 0) {
			add(tr.Line, RuleDeclarations, "admission on (%q, %q) has a third transition on the same event", tr.From, tr.Event)
		}
		if tr.Admission == spec.AdmissionFailed && committed == 0 {
			add(tr.Line, RuleDeclarations, "failed admission from %q on %q has no committed partner", tr.From, tr.Event)
		}
		if tr.Admission == spec.AdmissionCommitted && failed == 0 && effectiveRole(m, states[tr.From]) != spec.RoleFault {
			add(tr.Line, RuleDeclarations, "committed admission from %q on %q has no failed partner", tr.From, tr.Event)
		}
	}

	// The automatic graph and its backward closures.
	auto := map[string][]string{}
	for _, e := range edges {
		if e.trigger != spec.TriggerAutomatic || e.tr.Admission == spec.AdmissionFailed {
			continue
		}
		auto[e.tr.From] = append(auto[e.tr.From], e.tr.To)
		if b := e.tr.Bounded; b != nil && states[b.Escalate] != nil {
			auto[e.tr.From] = append(auto[e.tr.From], b.Escalate)
		}
	}
	for _, n := range order {
		s := states[n]
		if s.Kind == spec.StateWait && s.Timeout != "" && s.Escalate != "" && states[s.Escalate] != nil {
			auto[n] = append(auto[n], s.Escalate)
		}
	}
	reverse := map[string][]string{}
	for from, targets := range auto {
		for _, to := range targets {
			reverse[to] = append(reverse[to], from)
		}
	}

	// Goals finish a machine: terminal, idle and owner-decision states.
	// Recovery is narrower: idle, or terminal and not held.
	var goals, recovery []string
	for _, n := range order {
		s := states[n]
		role := effectiveRole(m, s)
		if s.Terminal || role == spec.RoleIdle || role == spec.RoleOwnerDecision {
			goals = append(goals, n)
		}
		if role == spec.RoleIdle || (s.Terminal && !s.Held) {
			recovery = append(recovery, n)
		}
	}
	canFinish := backward(goals, reverse)
	canRecover := backward(recovery, reverse)

	// SM013: an operational state must reach a goal by automatic edges alone.
	for _, n := range order {
		s := states[n]
		if s.Terminal || effectiveRole(m, s) != spec.RoleOperational || canFinish[n] {
			continue
		}
		reach := reachable(n, auto)
		var closed []string
		for _, other := range order {
			if reach[other] {
				closed = append(closed, other)
			}
		}
		if len(closed) == 1 {
			if hasSelfLoop(auto, n) {
				add(s.Line, RuleClosedCycle, "operational state %q has no automatic path to a goal: its only automatic edges are self-loops", n)
			} else {
				add(s.Line, RuleClosedCycle, "operational state %q has no automatic path to a goal: it has no automatic exit", n)
			}
			continue
		}
		add(s.Line, RuleClosedCycle, "operational state %q has no automatic path to a goal: the closed automatic set is {%s}", n, strings.Join(closed, ", "))
	}

	// SM012: a fault state needs an assured exit, and one must lead to recovery.
	for _, n := range order {
		s := states[n]
		if effectiveRole(m, s) != spec.RoleFault {
			continue
		}
		var exitTargets []string
		var admission []bool
		conditional, manual, shutdown, missingPartner := false, false, false, false
		for _, e := range edges {
			if e.tr.From != n {
				continue
			}
			tr := e.tr
			switch tr.Admission {
			case spec.AdmissionFailed:
				continue
			case spec.AdmissionCommitted:
				if e.trigger == spec.TriggerAutomatic && admissionPaired(m, n, tr.Event) {
					exitTargets = append(exitTargets, tr.To)
					admission = append(admission, true)
				} else if e.trigger == spec.TriggerAutomatic {
					missingPartner = true
				} else {
					manual = true
				}
				continue
			}
			if tr.To == n {
				continue
			}
			alone := 0
			for _, o := range m.Transitions {
				if o.From == n && o.Event == tr.Event {
					alone++
				}
			}
			assured := e.trigger == spec.TriggerAutomatic && tr.Guard == "" && tr.OnError == "" && tr.Bounded == nil && alone == 1
			switch {
			case assured:
				exitTargets = append(exitTargets, tr.To)
				admission = append(admission, false)
			case e.trigger == spec.TriggerAutomatic:
				conditional = true
			case e.trigger == spec.TriggerShutdown:
				shutdown = true
			default:
				manual = true
			}
		}
		if s.Kind == spec.StateWait && s.Timeout != "" && s.Escalate != "" && s.Escalate != n && states[s.Escalate] != nil {
			exitTargets = append(exitTargets, s.Escalate)
			admission = append(admission, false)
		}
		if len(exitTargets) == 0 {
			switch {
			case missingPartner:
				add(s.Line, RuleFaultRecovery, "fault state %q: admission with no failed partner, so the committed edge is not an assured exit", n)
			case conditional:
				add(s.Line, RuleFaultRecovery, "fault state %q: conditional retry without fallback; its automatic exits are guarded, bounded or share their event", n)
			case manual:
				add(s.Line, RuleFaultRecovery, "fault state %q: only manual exits; no automatic way out", n)
			case shutdown:
				add(s.Line, RuleFaultRecovery, "fault state %q: only shutdown exits; no automatic way out", n)
			default:
				add(s.Line, RuleFaultRecovery, "fault state %q: only self-loops; no automatic way out", n)
			}
			continue
		}
		recovered := false
		for i, target := range exitTargets {
			if admission[i] || canRecover[target] {
				recovered = true
				break
			}
		}
		if !recovered {
			add(s.Line, RuleFaultRecovery, "fault state %q: no assured exit leads to recovery in the automatic graph (targets: %s)", n, strings.Join(exitTargets, ", "))
		}
	}
}

// hasSelfLoop reports whether n has an automatic edge back to itself.
func hasSelfLoop(auto map[string][]string, n string) bool {
	for _, to := range auto[n] {
		if to == n {
			return true
		}
	}
	return false
}
