package verify

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/callgraph/rta"
	"golang.org/x/tools/go/callgraph/vta"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// LiveConsumerConfig opts a spec into verification from shipped Go commands.
type LiveConsumerConfig struct {
	Commands []string          `json:"commands"`
	Durable  []DurableConsumer `json:"durable,omitempty"`
}

// DurableConsumer binds an edge that is implemented outside Step to a specific
// reachable production call. The mapping to the durable operation is a review
// obligation; the verifier checks that both symbols and the call still exist.
type DurableConsumer struct {
	From    string `json:"from"`
	Event   string `json:"event"`
	To      string `json:"to"`
	Guard   string `json:"guard,omitempty"`
	Caller  string `json:"caller"`
	Handoff string `json:"handoff"`
}

type consumerSite struct{ from, event string }
type consumerEdge struct{ from, event, to, guard string }

func liveConsumerFindings(root, rel, goRel string, m *spec.Machine, cfg *LiveConsumerConfig) []Finding {
	sites, calls, err := loadConsumers(root, goRel, cfg.Commands)
	if err != nil {
		return []Finding{{Spec: rel, Message: fmt.Sprintf("live consumers: %v", err)}}
	}
	bindings := make(map[consumerEdge]DurableConsumer)
	for _, bind := range cfg.Durable {
		edge := consumerEdge{bind.From, bind.Event, bind.To, bind.Guard}
		if _, exists := bindings[edge]; exists {
			return []Finding{{Spec: rel, Message: fmt.Sprintf("live consumers: duplicate durable binding for %+v", edge)}}
		}
		bindings[edge] = bind
	}
	var findings []Finding
	checkExit := func(tr spec.Transition, target, alternative string) {
		if target == tr.From {
			return
		}
		edge := consumerEdge{tr.From, tr.Event, target, alternative}
		bind, bound := bindings[edge]
		delete(bindings, edge)
		if bound {
			if calls[[2]string{bind.Caller, bind.Handoff}] {
				return
			}
		} else if sites[consumerSite{tr.From, tr.Event}] {
			return
		}
		if alternative != "" {
			alternative = fmt.Sprintf(" (alternative %s)", alternative)
		}
		message := fmt.Sprintf("line %d: state %s on event %s -> %s%s: missing live production consumer", tr.Line, tr.From, tr.Event, target, alternative)
		if bound {
			message += fmt.Sprintf(" (no reachable call from %s to %s)", bind.Caller, bind.Handoff)
		}
		findings = append(findings, Finding{Spec: rel, Message: message})
	}
	for _, tr := range m.Transitions {
		state, _ := m.StateByName(tr.From) // Structural validation ran first.
		if state.Terminal {
			continue
		}
		alternative := tr.Guard
		if tr.OnError != "" {
			alternative = "on_error " + tr.OnError
		}
		checkExit(tr, tr.To, alternative)
		if tr.Bounded != nil && tr.Bounded.Escalate != tr.To {
			checkExit(tr, tr.Bounded.Escalate, strings.TrimSpace(alternative+" bounded "+tr.Bounded.Counter))
		}
	}

	for _, bind := range cfg.Durable {
		if _, stale := bindings[consumerEdge{bind.From, bind.Event, bind.To, bind.Guard}]; stale {
			findings = append(findings, Finding{Spec: rel, Message: fmt.Sprintf("live consumers: stale durable binding for %s on %s -> %s (%s)", bind.From, bind.Event, bind.To, bind.Guard)})
		}
	}
	return findings
}

func loadConsumers(root, goRel string, commands []string) (map[consumerSite]bool, map[[2]string]bool, error) {
	if len(commands) == 0 {
		return nil, nil, fmt.Errorf("no shipped Go commands configured")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, nil, err
	}
	goAbs := filepath.Join(root, goRel)
	sites := make(map[consumerSite]bool)
	calls := make(map[[2]string]bool)
	for _, command := range commands {
		cfg := &packages.Config{Mode: packages.LoadAllSyntax | packages.NeedModule, Dir: filepath.Join(root, command), ParseFile: parseConsumerFile}
		pkgs, err := packages.Load(cfg, ".")
		if err != nil {
			return nil, nil, err
		}
		var loadErr error
		generated := make(map[string]bool)
		packages.Visit(pkgs, func(p *packages.Package) bool {
			if loadErr == nil && len(p.Errors) > 0 {
				loadErr = p.Errors[0]
			}
			// External dependencies provide types, not deployment ingress.
			if p.Module == nil || (p.Module.Dir != root && !strings.HasPrefix(p.Module.Dir, root+string(filepath.Separator))) {
				p.Syntax = nil
				p.TypesInfo = nil
			}
			for _, f := range p.Syntax {
				if ast.IsGenerated(f) {
					generated[p.Fset.Position(f.Pos()).Filename] = true
				}
			}
			return loadErr == nil
		}, nil)
		if loadErr != nil {
			return nil, nil, loadErr
		}
		if len(pkgs) != 1 || pkgs[0].Name != "main" {
			return nil, nil, fmt.Errorf("%s is not a Go command", command)
		}
		prog, mains := ssautil.AllPackages(pkgs, ssa.InstantiateGenerics)
		prog.Build()
		main := mains[0].Func("main")
		if main == nil {
			return nil, nil, fmt.Errorf("%s has no main function", command)
		}
		init := mains[0].Func("init")
		approx := rta.Analyze([]*ssa.Function{init, main}, true)
		functions := make(map[*ssa.Function]bool, len(approx.Reachable))
		for fn := range approx.Reachable {
			functions[fn] = true
		}
		// RTA's signature matching alone would count an unused callback if some
		// reachable call happened to invoke a different callback of the same type.
		graph := vta.CallGraph(functions, approx.CallGraph)
		reachable := make(map[*callgraph.Node]bool)
		var visit func(*callgraph.Node)
		visit = func(node *callgraph.Node) {
			if node == nil || reachable[node] {
				return
			}
			reachable[node] = true
			for _, edge := range node.Out {
				visit(edge.Callee)
			}
		}
		visit(graph.Nodes[init])
		visit(graph.Nodes[main])
		production := func(fn *ssa.Function) bool {
			pos := fn.Pos()
			if !pos.IsValid() && fn.Parent() != nil {
				pos = fn.Parent().Pos()
			}
			file := prog.Fset.Position(pos).Filename
			return file != "" && !generated[file] && file != goAbs
		}
		for node := range reachable {
			fn := node.Func
			if !production(fn) {
				continue
			}
			for _, edge := range node.Out {
				callee := edge.Callee.Func
				if edge.Site == nil {
					continue
				}
				if strings.HasSuffix(callee.Name(), "Step") && prog.Fset.Position(callee.Pos()).Filename == goAbs {
					args := edge.Site.Common().Args
					if len(args) != 5 || edge.Site.Common().StaticCallee() != callee {
						continue
					}
					if _, ok := args[4].(*ssa.MakeInterface); !ok {
						continue
					}
					recordRoutedSites(node, args[1], args[2], production, reachable, make(map[routeValues]bool), sites)
				} else if production(callee) && edge.Site.Common().StaticCallee() == callee {
					calls[[2]string{fn.String(), callee.String()}] = true
				}
			}
		}
	}
	return sites, calls, nil
}

type routeValues struct {
	node         *callgraph.Node
	state, event ssa.Value
}

// Resolve a pair together through forwarding wrappers. Collecting states and
// events independently would invent pairs that no caller supplies.
func recordRoutedSites(node *callgraph.Node, state, event ssa.Value, production func(*ssa.Function) bool, reachable map[*callgraph.Node]bool, seen map[routeValues]bool, sites map[consumerSite]bool) {
	pair := routeValues{node, state, event}
	if seen[pair] {
		return
	}
	seen[pair] = true
	constantString := func(v ssa.Value) (string, bool) {
		if c, ok := v.(*ssa.Const); ok && c.Value != nil && c.Value.Kind() == constant.String {
			return constant.StringVal(c.Value), true
		}
		return "", false
	}
	s, isState := constantString(state)
	e, isEvent := constantString(event)
	if isState && isEvent {
		sites[consumerSite{s, e}] = true
		return
	}
	for _, in := range node.In {
		if in.Site == nil || !reachable[in.Caller] || !production(in.Caller.Func) || in.Site.Common().StaticCallee() != node.Func {
			continue
		}
		forward := func(v ssa.Value) ssa.Value {
			for i, p := range node.Func.Params {
				if p == v && i < len(in.Site.Common().Args) {
					return in.Site.Common().Args[i]
				}
			}
			return v
		}
		recordRoutedSites(in.Caller, forward(state), forward(event), production, reachable, seen, sites)
	}
}

// Keep comments for generated-file detection without asking callers to use any
// particular filename for their generated code.
func parseConsumerFile(fset *token.FileSet, filename string, src []byte) (*ast.File, error) {
	return parser.ParseFile(fset, filename, src, parser.ParseComments|parser.SkipObjectResolution)
}
