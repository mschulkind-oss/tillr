package inspect

import (
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const validSpec = `
machine retry_worker

state queued initial
state running wait owner=seat:build timeout=30m escalate=escalated
state done terminal
state escalated terminal

event start
  input { ItemID string }
event step
  input { Attempt int, BaseSHA string }
event complete
  input { ItemID string }

from queued on start -> running
from running on step -> running
  guard  HasNewBaseSHA
  witness "base_sha != prev_base_sha"
from running on step -> running
  guard  TransientRetry
  bounded Attempt max=3 escalate=escalated
from running on complete -> done
`

func mustInspect(t *testing.T, file, src string) *Graph {
	t.Helper()
	g, err := Inspect(file, []byte(src))
	if err != nil {
		t.Fatalf("Inspect(%q) returned error: %v", file, err)
	}
	return g
}

func TestValidSpecHasNoDiagnostics(t *testing.T) {
	g := mustInspect(t, "retry.sm", validSpec)
	if d := g.Diagnostics(); len(d) != 0 {
		t.Fatalf("expected no diagnostics, got %q", d)
	}
	if want := []string{"escalated", "done", "queued", "running"}; !reflect.DeepEqual(g.StateNames(), sortedCopy(want)) {
		t.Errorf("StateNames() = %q, want sorted %q", g.StateNames(), sortedCopy(want))
	}
	if want := []string{"queued"}; !reflect.DeepEqual(g.InitialStates(), want) {
		t.Errorf("InitialStates() = %q, want %q", g.InitialStates(), want)
	}
	if want := []string{"done", "escalated"}; !reflect.DeepEqual(g.TerminalStates(), want) {
		t.Errorf("TerminalStates() = %q, want %q", g.TerminalStates(), want)
	}
}

func TestEdgesIncludeEscalatesSortedUniqueNoSelfLoops(t *testing.T) {
	g := mustInspect(t, "retry.sm", validSpec)
	want := [][2]string{
		{"queued", "running"},
		{"running", "done"},
		{"running", "escalated"},
	}
	if got := g.Edges(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Edges() = %v, want %v", got, want)
	}
	for _, e := range g.Edges() {
		if e[0] == e[1] {
			t.Errorf("self-loop %v must be dropped", e)
		}
	}
}

func TestEdgesOnlyFromWaitEscalateAndBoundedEscalate(t *testing.T) {
	// The wait state's escalate and the bounded transition's escalate both
	// become edges, even when no plain transition names them.
	src := `
machine waits

state start initial
state waiting wait owner=seat:build timeout=5m escalate=gave_up
state gave_up terminal
state done terminal

event go
event finish

from start on go -> waiting
from waiting on finish -> done
  guard Ready
  bounded Attempt max=2 escalate=gave_up
`
	g := mustInspect(t, "waits.sm", src)
	want := [][2]string{
		{"start", "waiting"},
		{"waiting", "done"},
		{"waiting", "gave_up"},
	}
	if got := g.Edges(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Edges() = %v, want %v", got, want)
	}
}

func TestEdgesAreDeduplicated(t *testing.T) {
	src := `
machine dup

state a initial
state b terminal

event one
event two

from a on one -> b
from a on two -> b
`
	g := mustInspect(t, "dup.sm", src)
	want := [][2]string{{"a", "b"}}
	if got := g.Edges(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Edges() = %v, want %v", got, want)
	}
}

func TestAccessorsReturnCopies(t *testing.T) {
	g := mustInspect(t, "retry.sm", validSpec)
	g.StateNames()[0] = "mutated"
	g.InitialStates()[0] = "mutated"
	g.TerminalStates()[0] = "mutated"
	g.Edges()[0][0] = "mutated"
	g.Diagnostics()
	if g.StateNames()[0] == "mutated" || g.InitialStates()[0] == "mutated" ||
		g.TerminalStates()[0] == "mutated" || g.Edges()[0][0] == "mutated" {
		t.Fatal("mutating a returned slice changed the graph")
	}
}

func TestDiagnosticsFormat(t *testing.T) {
	// Each violation must print as "<file>:<line>: <rule>: <message>".
	shape := regexp.MustCompile(`^fixture\.sm:[1-9][0-9]*: SM0[0-9]{2}: .+`)
	cases := []struct {
		name string
		rule string
		src  string
	}{
		{
			name: "SM001 dead end",
			rule: "SM001",
			src: `
machine dead_end

state start initial
state stuck
state done terminal

event go
event finish

from start on go -> stuck
from start on finish -> done
`,
		},
		{
			name: "SM002 unowned wait",
			rule: "SM002",
			src: `
machine unowned

state start initial
state waiting wait
state done terminal

event enter
event resolve

from start on enter -> waiting
from waiting on resolve -> done
`,
		},
		{
			name: "SM003 unbounded multi-hop cycle",
			rule: "SM003",
			src: `
machine cycle

state a initial
state b
state c
state done terminal

event step
event finish

from a on step -> b
from b on step -> c
from c on step -> a
from c on finish -> done
`,
		},
		{
			name: "SM004 no terminal state",
			rule: "SM004",
			src: `
machine no_terminal

state a initial
state b

event go

from a on go -> b
`,
		},
		{
			name: "SM005 undeclared target",
			rule: "SM005",
			src: `
machine undeclared

state start initial
state done terminal

event finish

from start on finish -> nonexistent
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := mustInspect(t, "fixture.sm", tc.src)
			diags := g.Diagnostics()
			if len(diags) == 0 {
				t.Fatalf("expected %s diagnostic, got none", tc.rule)
			}
			found := false
			for _, d := range diags {
				if !shape.MatchString(d) {
					t.Errorf("diagnostic %q does not match <file>:<line>: <rule>: <message>", d)
				}
				if strings.Contains(d, ": "+tc.rule+": ") {
					found = true
				}
			}
			if !found {
				t.Errorf("expected rule %s among diagnostics, got %q", tc.rule, diags)
			}
		})
	}
}

func TestDiagnosticLineNumberPointsAtDeclaration(t *testing.T) {
	// The undeclared target sits on line 9 of this fixture.
	src := "\nmachine undeclared\n\nstate start initial\nstate done terminal\n\nevent finish\n\nfrom start on finish -> nonexistent\n"
	g := mustInspect(t, "fixture.sm", src)
	want := `fixture.sm:9: SM005: transition references undeclared target state "nonexistent"`
	for _, d := range g.Diagnostics() {
		if d == want {
			return
		}
	}
	t.Fatalf("expected a diagnostic starting %q, got %q", want, g.Diagnostics())
}

func TestParseErrorIsReturned(t *testing.T) {
	g, err := Inspect("broken.sm", []byte("this is not a statemap spec {{{"))
	if err == nil {
		t.Fatalf("expected a parse error, got graph %+v", g)
	}
	if g != nil {
		t.Errorf("expected nil graph on parse error, got %+v", g)
	}
}

func sortedCopy(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}
