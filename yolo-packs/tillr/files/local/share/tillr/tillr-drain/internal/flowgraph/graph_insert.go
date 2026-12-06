package flowgraph

import (
	"encoding/json"
	"fmt"

	"github.com/mschulkind-oss/tillr-drain/workflow"
)

// Insert modes a graph proposal may name. Both leave every existing node, and
// so every started node, exactly as it was; they only add nodes.
const (
	InsertDownstream = "downstream"
	InsertAppend     = "append"
)

// InsertGraph adds inner to w without replacing anything. InsertDownstream
// places it immediately after proposer, whose outputs must supply the inner
// inputs and whose consumers must still receive each output they read from
// inner's exit. InsertAppend adds it after every exit node and takes no input.
func InsertGraph(w *Workflow, mode, proposer string, inner *Workflow) (*Workflow, error) {
	raw, err := json.Marshal(w)
	if err != nil {
		return nil, err
	}
	var next Workflow
	if err := json.Unmarshal(raw, &next); err != nil {
		return nil, err
	}
	var anchor *WorkflowStage
	for i := range w.Stages {
		if w.Stages[i].ID == proposer {
			anchor = &w.Stages[i]
		}
	}
	if anchor == nil {
		return nil, fmt.Errorf("proposal-target: proposer %s does not exist", proposer)
	}
	if EvaluatorSlot(inner) != "" {
		return nil, fmt.Errorf("proposal-exit: an inserted workflow cannot carry the evaluator")
	}
	key := proposer + "+" + mode
	if _, taken := w.Groups[key]; taken {
		return nil, fmt.Errorf("proposal-insert-exists: %s already has an insertion", proposer)
	}
	if err := inheritWorkflowScope(inner, anchor.WriteScope); err != nil {
		return nil, fmt.Errorf("proposal-scope-outside-fence: %w", err)
	}
	prefix := key + "/"
	incoming := map[string]bool{}
	for _, e := range inner.Edges {
		incoming[e.To] = true
	}
	var entries, required []string
	for _, node := range inner.Stages {
		if !incoming[node.ID] {
			entries = append(entries, prefix+node.ID)
		}
	}
	for _, id := range requiredWorkflowNodes(inner) {
		required = append(required, prefix+id)
	}
	var edges []WorkflowEdge
	for _, e := range inner.Edges {
		e.From, e.To = prefix+e.From, prefix+e.To
		var refs []string
		for _, id := range e.RequiresPassed {
			refs = append(refs, prefix+id)
		}
		e.RequiresPassed = refs
		edges = append(edges, e)
	}
	ports := map[string]WorkflowPort{}
	switch mode {
	case InsertDownstream:
		for name, typ := range inner.Inputs {
			if anchor.Outputs[name] != typ {
				return nil, fmt.Errorf("proposal-input-promise: %s does not output %s of type %s", proposer, name, typ)
			}
			used := false
			for _, node := range inner.Stages {
				if node.Inputs[name] != typ {
					continue
				}
				nodeFed := false
				for _, e := range inner.Edges {
					if e.To == node.ID && e.ToInput == name {
						nodeFed = true
						break
					}
				}
				if !nodeFed {
					edges = append(edges, WorkflowEdge{From: proposer, To: prefix + node.ID, FromOutput: name, ToInput: name})
					used = true
				}
			}
			if !used {
				return nil, fmt.Errorf("proposal-input-promise: unused input %s", name)
			}
		}
		for _, id := range entries {
			edges = append(edges, WorkflowEdge{From: proposer, To: id})
		}
		for name, typ := range anchor.Outputs {
			port, ok := inner.Exit.Outputs[name]
			if !ok {
				continue
			}
			valid := false
			for _, node := range inner.Stages {
				if node.ID == port.Node && node.Outputs[port.Output] == typ {
					valid = true
				}
			}
			if !valid {
				return nil, fmt.Errorf("proposal-output-promise: insertion exports %s with the wrong type", name)
			}
			port.Node = prefix + port.Node
			ports[name] = port
		}
		var rewired []WorkflowEdge
		consumers := 0
		for _, e := range w.Edges {
			if e.From != proposer {
				rewired = append(rewired, e)
				continue
			}
			consumers++
			if e.FromOutput != "" {
				port, ok := ports[e.FromOutput]
				if !ok {
					return nil, fmt.Errorf("proposal-output-promise: insertion does not export %s read by %s", e.FromOutput, e.To)
				}
				e.From, e.FromOutput = port.Node, port.Output
			}
			if e.WhenOutcome != "fail" {
				e.RequiresPassed = append(append([]string{}, e.RequiresPassed...), required...)
			}
			rewired = append(rewired, e)
		}
		if consumers == 0 {
			return nil, fmt.Errorf("proposal-no-downstream: %s has no downstream stage", proposer)
		}
		next.Edges = append(rewired, edges...)
	case InsertAppend:
		if len(inner.Inputs) != 0 {
			return nil, fmt.Errorf("proposal-input-promise: an appended workflow takes no input")
		}
		if next.Exit == nil {
			return nil, fmt.Errorf("proposal-exit: graph has no exit")
		}
		for _, from := range next.Exit.RequiresNodes {
			for _, id := range entries {
				edges = append(edges, WorkflowEdge{From: from, To: id})
			}
		}
		next.Edges = append(append([]WorkflowEdge{}, w.Edges...), edges...)
		next.Exit.RequiresNodes = append(append([]string{}, next.Exit.RequiresNodes...), required...)
	default:
		return nil, fmt.Errorf("proposal-insert-mode: unknown insert %q", mode)
	}
	var stages []WorkflowStage
	var added []WorkflowStage
	for _, node := range inner.Stages {
		node.ID = prefix + node.ID
		if node.CopiesOf != "" {
			node.CopiesOf = prefix + node.CopiesOf
		}
		if node.Parent == "" {
			node.Parent = key
		} else {
			node.Parent = prefix + node.Parent
		}
		allowed := map[string][]string{}
		for id, refs := range node.MayReplace {
			allowed[prefix+id] = refs
		}
		node.MayReplace = allowed
		added = append(added, node)
	}
	for _, s := range w.Stages {
		stages = append(stages, s)
		if mode == InsertDownstream && s.ID == proposer {
			stages = append(stages, added...)
		}
	}
	if mode == InsertAppend {
		stages = append(stages, added...)
	}
	next.Stages = stages
	if next.Groups == nil {
		next.Groups = map[string]WorkflowGroup{}
	}
	next.Groups[key] = WorkflowGroup{Stage: WorkflowStage{ID: key, Inputs: inner.Inputs, Outputs: anchor.Outputs}, Outputs: ports}
	for id, g := range inner.Groups {
		g.Stage.ID = prefix + g.Stage.ID
		out := map[string]WorkflowPort{}
		for name, p := range g.Outputs {
			p.Node = prefix + p.Node
			out[name] = p
		}
		g.Outputs = out
		next.Groups[prefix+id] = g
	}
	workflow.SynthesizeJoinStages(&next)
	if next.Sources == nil {
		next.Sources = map[string]string{}
	}
	for ref, digest := range inner.Sources {
		next.Sources[ref] = digest
	}
	next.Revision++
	if err := validateWorkflowExit(&next); err != nil {
		return nil, fmt.Errorf("proposal-exit: %w", err)
	}
	if err := ValidateOutputWiring(&next); err != nil {
		return nil, fmt.Errorf("proposal-output-promise: %w", err)
	}
	if !acyclic(&next) {
		return nil, fmt.Errorf("proposal-cycle: insertion creates a cycle")
	}
	return &next, nil
}

func acyclic(w *Workflow) bool {
	seen := map[string]bool{}
	for len(seen) < len(w.Stages) {
		progress := false
		for _, node := range w.Stages {
			if seen[node.ID] {
				continue
			}
			ready := true
			for _, e := range w.Edges {
				if e.To != node.ID {
					continue
				}
				if !seen[e.From] {
					ready = false
				}
				for _, id := range e.RequiresPassed {
					if !seen[id] {
						ready = false
					}
				}
			}
			if ready {
				seen[node.ID] = true
				progress = true
			}
		}
		if !progress {
			return false
		}
	}
	return true
}
