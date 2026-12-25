package check

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

var sqlIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Rule IDs for static transition-graph verification.
const (
	RuleDeadEnd        = "SM001"
	RuleUnownedWait    = "SM002"
	RuleUnboundedLoop  = "SM003"
	RuleTerminalDefect = "SM004"
	RuleIntegrity      = "SM005"
)

// Diagnostic is a single static verification failure with exact source location.
type Diagnostic struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

func (d Diagnostic) String() string {
	file := d.File
	if file == "" {
		file = "<input>"
	}
	return fmt.Sprintf("%s:%d: %s: %s", file, d.Line, d.Rule, d.Message)
}

// Result holds the complete static check outcome for a machine spec.
type Result struct {
	OK          bool         `json:"ok"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}

// Options selects optional strict checks.
type Options struct{ Liveness bool }

// Check runs the default static checks on m.
func Check(m *spec.Machine) Result { return CheckWithOptions(m, Options{}) }

// CheckWithOptions runs static checks with optional strict liveness.
func CheckWithOptions(m *spec.Machine, opts Options) Result {
	var diags []Diagnostic
	add := func(line int, rule, format string, args ...any) {
		if line <= 0 {
			line = m.Line
			if line <= 0 {
				line = 1
			}
		}
		diags = append(diags, Diagnostic{
			File:    m.File,
			Line:    line,
			Rule:    rule,
			Message: fmt.Sprintf(format, args...),
		})
	}

	stateMap := make(map[string]*spec.State, len(m.States))
	stateOrder := make([]string, 0, len(m.States))
	var initials []string
	terminalCount := 0

	for i := range m.States {
		st := &m.States[i]
		if _, dup := stateMap[st.Name]; dup {
			add(st.Line, RuleIntegrity, "duplicate state %q", st.Name)
			continue
		}
		stateMap[st.Name] = st
		stateOrder = append(stateOrder, st.Name)
		if st.Initial {
			initials = append(initials, st.Name)
		}
		if st.Terminal {
			terminalCount++
		}
	}

	eventMap := make(map[string]*spec.Event, len(m.Events))
	for i := range m.Events {
		ev := &m.Events[i]
		if _, dup := eventMap[ev.Name]; dup {
			add(ev.Line, RuleIntegrity, "duplicate event %q", ev.Name)
			continue
		}
		eventMap[ev.Name] = ev
	}

	structSeen := make(map[string]bool, len(m.Structs))
	for _, sd := range m.Structs {
		if structSeen[sd.Name] {
			add(sd.Line, RuleIntegrity, "duplicate struct %q", sd.Name)
			continue
		}
		structSeen[sd.Name] = true
	}

	isStorage := m.Storage != nil
	if isStorage {
		for _, field := range []struct {
			name string
			val  string
		}{
			{"table", m.Storage.Table},
			{"id_column", m.Storage.IDColumn},
			{"state_column", m.Storage.StateColumn},
			{"generation_column", m.Storage.GenerationColumn},
		} {
			if !sqlIdentifier.MatchString(field.val) {
				add(m.Storage.Line, RuleIntegrity, "storage %s %q is not a valid SQL identifier", field.name, field.val)
			}
		}
	}

	if len(initials) == 0 {
		add(m.Line, RuleIntegrity, "machine %q declares no initial state", m.Name)
	}
	if !isStorage && terminalCount == 0 {
		add(m.Line, RuleTerminalDefect, "machine %q declares no terminal state", m.Name)
	}

	outDegree := make(map[string]int, len(stateMap))
	adj := make(map[string][]string, len(stateMap))

	// Check wait state invariants (SM002) and terminal wait conflicts (SM004).
	for _, name := range stateOrder {
		st := stateMap[name]
		if st.Terminal && (st.Kind == spec.StateWait || st.Kind == spec.StateHumanWait) {
			add(st.Line, RuleTerminalDefect, "terminal state %q cannot also be a %s state", st.Name, st.Kind)
		}
		switch st.Kind {
		case spec.StateWait:
			if st.Owner == "" {
				add(st.Line, RuleUnownedWait, "wait state %q omits owner", st.Name)
			}
			validTimeout := false
			if st.Timeout == "" {
				add(st.Line, RuleUnownedWait, "wait state %q omits timeout", st.Name)
			} else if d, err := time.ParseDuration(st.Timeout); err != nil || d <= 0 {
				add(st.Line, RuleUnownedWait, "wait state %q has invalid timeout %q", st.Name, st.Timeout)
			} else {
				validTimeout = true
			}
			if st.Escalate == "" {
				add(st.Line, RuleUnownedWait, "wait state %q omits escalate target", st.Name)
			} else if st.Escalate == st.Name {
				add(st.Line, RuleUnownedWait, "wait state %q cannot escalate to itself", st.Name)
			} else if _, ok := stateMap[st.Escalate]; !ok {
				add(st.Line, RuleIntegrity, "wait state %q escalates to undeclared state %q", st.Name, st.Escalate)
			} else if validTimeout {
				outDegree[st.Name]++
				adj[st.Name] = append(adj[st.Name], st.Escalate)
			}
		case spec.StateHumanWait:
			if st.Owner == "" {
				add(st.Line, RuleUnownedWait, "human_wait state %q omits owner", st.Name)
			}
		}
	}

	type pairKey struct {
		from  string
		event string
	}
	pairGroups := make(map[pairKey][]spec.Transition)
	guardEvent := make(map[string]string)
	effectEvent := make(map[string]string)

	// Edges without progress witness or bound, for multi-hop cycle detection.
	unguardedAdj := make(map[string][]string, len(stateMap))
	unguardedEdgeLine := make(map[[2]string]int)

	for _, tr := range m.Transitions {
		fromSt, fromOK := stateMap[tr.From]
		if !fromOK {
			add(tr.Line, RuleIntegrity, "transition references undeclared from-state %q", tr.From)
		}
		_, toOK := stateMap[tr.To]
		if !toOK {
			add(tr.Line, RuleIntegrity, "transition references undeclared target state %q", tr.To)
		}
		if _, evOK := eventMap[tr.Event]; !evOK {
			add(tr.Line, RuleIntegrity, "transition references undeclared event %q", tr.Event)
		}

		if fromOK {
			outDegree[tr.From]++
			if !isStorage && fromSt.Terminal {
				add(tr.Line, RuleTerminalDefect, "terminal state %q cannot have outgoing transition on %q -> %q", tr.From, tr.Event, tr.To)
			}
			if toOK {
				adj[tr.From] = append(adj[tr.From], tr.To)
			}
		}

		if tr.Guard != "" {
			if prevEv, seen := guardEvent[tr.Guard]; seen && prevEv != tr.Event {
				add(tr.Line, RuleIntegrity, "guard %q is bound to multiple events (%q and %q)", tr.Guard, prevEv, tr.Event)
			} else {
				guardEvent[tr.Guard] = tr.Event
			}
		}
		if tr.Effect != "" {
			if prevEv, seen := effectEvent[tr.Effect]; seen && prevEv != tr.Event {
				add(tr.Line, RuleIntegrity, "effect %q is bound to multiple events (%q and %q)", tr.Effect, prevEv, tr.Event)
			} else {
				effectEvent[tr.Effect] = tr.Event
			}
		}

		if tr.Bounded != nil {
			if tr.Bounded.Counter == "" {
				add(tr.Line, RuleUnboundedLoop, "bounded transition from %q on %q omits counter field", tr.From, tr.Event)
			}
			if tr.Bounded.Max <= 0 {
				add(tr.Line, RuleUnboundedLoop, "bounded transition from %q on %q must specify max > 0", tr.From, tr.Event)
			}
			if tr.Bounded.Escalate == "" {
				add(tr.Line, RuleUnboundedLoop, "bounded transition from %q on %q omits escalate target", tr.From, tr.Event)
			} else if tr.Bounded.Escalate == tr.From {
				add(tr.Line, RuleUnboundedLoop, "bounded transition from %q on %q cannot escalate to itself", tr.From, tr.Event)
			} else if _, ok := stateMap[tr.Bounded.Escalate]; !ok {
				add(tr.Line, RuleUnboundedLoop, "bounded transition from %q on %q escalates to undeclared state %q", tr.From, tr.Event, tr.Bounded.Escalate)
			} else if fromOK {
				adj[tr.From] = append(adj[tr.From], tr.Bounded.Escalate)
			}
		}

		if tr.From == tr.To {
			if tr.Witness == "" && tr.Bounded == nil {
				add(tr.Line, RuleUnboundedLoop, "self-loop on state %q via event %q lacks progress witness or bounded retry counter", tr.From, tr.Event)
			}
		} else if fromOK && toOK && tr.Witness == "" && tr.Bounded == nil {
			unguardedAdj[tr.From] = append(unguardedAdj[tr.From], tr.To)
			key := [2]string{tr.From, tr.To}
			if prev, exists := unguardedEdgeLine[key]; !exists || tr.Line < prev {
				unguardedEdgeLine[key] = tr.Line
			}
		}

		pk := pairKey{from: tr.From, event: tr.Event}
		pairGroups[pk] = append(pairGroups[pk], tr)
	}

	// Ambiguous transitions sharing (from, event) without distinct guards (SM005).
	for pk, group := range pairGroups {
		if len(group) <= 1 {
			continue
		}
		seenGuard := make(map[string]bool, len(group))
		seenError := make(map[string]bool, len(group))
		for _, tr := range group {
			if tr.OnError != "" {
				if seenError[tr.OnError] {
					add(tr.Line, RuleIntegrity, "duplicate on_error %q on transitions for (%q, %q)", tr.OnError, pk.from, pk.event)
				}
				seenError[tr.OnError] = true
				continue
			}
			if tr.Guard == "" {
				add(tr.Line, RuleIntegrity, "ambiguous transition (%q, %q) requires a guard when multiple edges share the same state and event", pk.from, pk.event)
				continue
			}
			if seenGuard[tr.Guard] {
				add(tr.Line, RuleIntegrity, "duplicate guard %q on transitions for (%q, %q)", tr.Guard, pk.from, pk.event)
			}
			seenGuard[tr.Guard] = true
		}
	}

	// Dead-end non-terminal states (SM001).
	for _, name := range stateOrder {
		st := stateMap[name]
		if !st.Terminal && outDegree[st.Name] == 0 {
			add(st.Line, RuleDeadEnd, "non-terminal state %q is a dead-end (no outgoing transitions)", st.Name)
		}
	}

	// Multi-hop cycle detection for loops lacking any progress witness or bound (SM003).
	for _, scc := range tarjanSCC(stateOrder, unguardedAdj) {
		if len(scc) < 2 {
			continue
		}
		inSCC := make(map[string]bool, len(scc))
		for _, n := range scc {
			inSCC[n] = true
		}
		minLine := 0
		for _, u := range scc {
			for _, v := range unguardedAdj[u] {
				if inSCC[v] {
					if ln := unguardedEdgeLine[[2]string{u, v}]; ln > 0 && (minLine == 0 || ln < minLine) {
						minLine = ln
					}
				}
			}
		}
		// Present states in declaration order for deterministic output.
		var ordered []string
		for _, n := range stateOrder {
			if inSCC[n] {
				ordered = append(ordered, n)
			}
		}
		add(minLine, RuleUnboundedLoop, "unbounded multi-hop cycle without progress witness or retry bound involving states: %s", strings.Join(ordered, " -> "))
	}

	// Reachability from initial states (SM005).
	if len(initials) > 0 {
		visited := make(map[string]bool, len(stateMap))
		queue := append([]string(nil), initials...)
		for _, init := range initials {
			visited[init] = true
		}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, next := range adj[cur] {
				if !visited[next] {
					visited[next] = true
					queue = append(queue, next)
				}
			}
		}
		for _, name := range stateOrder {
			if !visited[name] {
				st := stateMap[name]
				add(st.Line, RuleIntegrity, "state %q is unreachable from any initial state", st.Name)
			}
		}
	}

	checkLiveness(m, opts, stateMap, stateOrder, eventMap, initials, adj, effectEvent, add)
	if opts.Liveness && len(m.Actors) > 0 {
		checkAutomaticRecovery(m, stateMap, stateOrder, add)
	}

	sort.Slice(diags, func(i, j int) bool {
		if diags[i].Line != diags[j].Line {
			return diags[i].Line < diags[j].Line
		}
		if diags[i].Rule != diags[j].Rule {
			return diags[i].Rule < diags[j].Rule
		}
		return diags[i].Message < diags[j].Message
	})

	if diags == nil {
		diags = []Diagnostic{}
	}
	return Result{
		OK:          len(diags) == 0,
		Diagnostics: diags,
	}
}

func tarjanSCC(nodes []string, adj map[string][]string) [][]string {
	index := 0
	indices := make(map[string]int, len(nodes))
	lowlink := make(map[string]int, len(nodes))
	onStack := make(map[string]bool, len(nodes))
	var stack []string
	var sccs [][]string

	var strongConnect func(v string)
	strongConnect = func(v string) {
		index++
		indices[v] = index
		lowlink[v] = index
		stack = append(stack, v)
		onStack[v] = true

		for _, w := range adj[v] {
			if indices[w] == 0 {
				strongConnect(w)
				if lowlink[w] < lowlink[v] {
					lowlink[v] = lowlink[w]
				}
			} else if onStack[w] {
				if indices[w] < lowlink[v] {
					lowlink[v] = indices[w]
				}
			}
		}

		if lowlink[v] == indices[v] {
			var comp []string
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				comp = append(comp, w)
				if w == v {
					break
				}
			}
			sccs = append(sccs, comp)
		}
	}

	for _, n := range nodes {
		if indices[n] == 0 {
			strongConnect(n)
		}
	}
	return sccs
}
