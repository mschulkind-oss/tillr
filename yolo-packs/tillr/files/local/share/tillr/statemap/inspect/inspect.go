// Package inspect parses and statically checks one statemap .sm spec and returns
// its state and transition graph as plain strings. A charter composer receives
// the result through an inspector function (composable-charters D-CB9), so the
// tillr core never imports this module. This package imports no tillr code.
package inspect

import (
	"fmt"
	"slices"
	"sort"

	"github.com/mschulkind-oss/tillr/tools/statemap/check"
	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

// Graph is the checked view of one .sm spec. Its method set matches the
// StateMachineGraph interface in tillr's definition package.
type Graph struct {
	states      []string
	initial     []string
	terminal    []string
	edges       [][2]string
	diagnostics []string
}

// StateNames returns every declared state, sorted.
func (g *Graph) StateNames() []string { return slices.Clone(g.states) }

// InitialStates returns the states marked initial, sorted.
func (g *Graph) InitialStates() []string { return slices.Clone(g.initial) }

// TerminalStates returns the states marked terminal, sorted.
func (g *Graph) TerminalStates() []string { return slices.Clone(g.terminal) }

// Edges returns the {from, to} pairs the spec declares, including each wait
// state's edge to its escalate state and each bounded transition's edge to its
// escalate state. The result is sorted and unique, with self-loops dropped.
func (g *Graph) Edges() [][2]string {
	out := make([][2]string, len(g.edges))
	copy(out, g.edges)
	return out
}

// Diagnostics returns "<file>:<line>: <rule>: <message>" for each failure of the
// default checks, the same set `statemap check` reports without --liveness. That
// set includes SM001 through SM005 and the default-on rules SM006 through SM009;
// only SM010 needs --liveness and is not run here. It is empty when the spec passes.
func (g *Graph) Diagnostics() []string { return slices.Clone(g.diagnostics) }

// Inspect parses raw as a statemap spec named file and runs the default checks.
// A parse failure returns an error; a check failure is reported by Diagnostics.
func Inspect(file string, raw []byte) (*Graph, error) {
	m, err := spec.ParseString(file, string(raw))
	if err != nil {
		return nil, err
	}
	res := check.Check(m)
	g := &Graph{}
	for _, d := range res.Diagnostics {
		g.diagnostics = append(g.diagnostics, fmt.Sprintf("%s:%d: %s: %s", file, d.Line, d.Rule, d.Message))
	}
	seenEdge := map[[2]string]bool{}
	addEdge := func(from, to string) {
		if from == to {
			return
		}
		e := [2]string{from, to}
		if !seenEdge[e] {
			seenEdge[e] = true
			g.edges = append(g.edges, e)
		}
	}
	for _, st := range m.States {
		g.states = append(g.states, st.Name)
		if st.Initial {
			g.initial = append(g.initial, st.Name)
		}
		if st.Terminal {
			g.terminal = append(g.terminal, st.Name)
		}
		if st.Kind == spec.StateWait && st.Escalate != "" {
			addEdge(st.Name, st.Escalate)
		}
	}
	addTransition := func(t spec.Transition) {
		addEdge(t.From, t.To)
		if t.Bounded != nil {
			addEdge(t.From, t.Bounded.Escalate)
		}
	}
	for _, t := range m.Transitions {
		addTransition(t)
	}
	for _, sub := range m.Subsystems {
		for _, t := range sub.Transitions {
			addTransition(t)
		}
	}
	sort.Strings(g.states)
	sort.Strings(g.initial)
	sort.Strings(g.terminal)
	sort.Slice(g.edges, func(i, j int) bool {
		if g.edges[i][0] != g.edges[j][0] {
			return g.edges[i][0] < g.edges[j][0]
		}
		return g.edges[i][1] < g.edges[j][1]
	})
	return g, nil
}
