package flowgraph

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/workflow"
)

const GraphChangedKind = "drain.graph-changed"

type GraphProposal struct {
	Target   string         `json:"target"`
	Workflow string         `json:"workflow"`
	Args     map[string]any `json:"args,omitempty"`
	// Insert, when set, adds Workflow without replacing anything: "downstream"
	// or "append". Target then names the proposing stage itself.
	Insert string `json:"insert,omitempty"`
}

func InGraphGroup(id, target string) bool { return workflow.InGraphGroup(id, target) }

func ProposalLater(w *Workflow, proposer, target string) bool {
	return workflow.ProposalLater(w, proposer, target)
}

// ReplaceProposalGraph changes only the not-yet-started target subtree. Boundary
// dependencies and file interfaces are projected onto the replacement's entries
// and required exit nodes, just as for static workflow expansion.
func ReplaceProposalGraph(w *Workflow, target string, inner *Workflow) (*Workflow, error) {
	raw, err := json.Marshal(w)
	if err != nil {
		return nil, err
	}
	var next Workflow
	if err := json.Unmarshal(raw, &next); err != nil {
		return nil, err
	}
	group, grouped := w.Groups[target]
	oldPorts := map[string]WorkflowPort{}
	original := group.Stage
	if grouped {
		oldPorts = group.Outputs
	} else {
		found := false
		for _, s := range w.Stages {
			if s.ID == target {
				original = s
				found = true
				for name := range s.Outputs {
					oldPorts[name] = WorkflowPort{Node: target, Output: name}
				}
			}
		}
		if !found {
			return nil, fmt.Errorf("proposal-target: target %s does not exist", target)
		}
	}
	if err := inheritWorkflowScope(inner, original.WriteScope); err != nil {
		return nil, fmt.Errorf("proposal-scope-outside-fence: %w", err)
	}
	ports := map[string]WorkflowPort{}
	for name, typ := range original.Outputs {
		port, ok := inner.Exit.Outputs[name]
		valid := false
		for _, node := range inner.Stages {
			if node.ID == port.Node && node.Outputs[port.Output] == typ {
				valid = true
			}
		}
		if !ok || !valid {
			return nil, fmt.Errorf("proposal-output-promise: replacement does not export %s of type %s", name, typ)
		}
		port.Node = target + "/" + port.Node
		ports[name] = port
	}
	inputs := map[string][]string{}
	incoming := map[string]bool{}
	for _, e := range inner.Edges {
		incoming[e.To] = true
	}
	entries := []string{}
	for _, node := range inner.Stages {
		if !incoming[node.ID] {
			entries = append(entries, target+"/"+node.ID)
		}
		for name, typ := range original.Inputs {
			if inner.Inputs[name] != typ {
				return nil, fmt.Errorf("proposal-input-promise: replacement does not accept %s", name)
			}
			if node.Inputs[name] != typ {
				continue
			}
			fed := false
			for _, e := range inner.Edges {
				if e.To == node.ID && e.ToInput == name {
					fed = true
				}
			}
			if !fed {
				inputs[name] = append(inputs[name], target+"/"+node.ID)
			}
		}
	}
	for name := range original.Inputs {
		if len(inputs[name]) == 0 {
			return nil, fmt.Errorf("proposal-input-promise: unused input %s", name)
		}
	}
	required := []string{}
	for _, id := range requiredWorkflowNodes(inner) {
		required = append(required, target+"/"+id)
	}
	prefixEdge := func(e WorkflowEdge) WorkflowEdge {
		e.From, e.To = target+"/"+e.From, target+"/"+e.To
		refs := []string{}
		for _, id := range e.RequiresPassed {
			refs = append(refs, target+"/"+id)
		}
		e.RequiresPassed = refs
		return e
	}
	edges := []WorkflowEdge{}
	for _, e := range inner.Edges {
		edges = append(edges, prefixEdge(e))
	}
	for _, e := range w.Edges {
		from, to := InGraphGroup(e.From, target), InGraphGroup(e.To, target)
		if from && to {
			continue
		}
		refs := []string{}
		replaced := false
		for _, id := range e.RequiresPassed {
			if InGraphGroup(id, target) {
				replaced = true
			} else {
				refs = append(refs, id)
			}
		}
		if replaced {
			refs = append(refs, required...)
		}
		e.RequiresPassed = refs
		if from {
			if e.WhenOutcome != "fail" {
				seen := map[string]bool{}
				for _, id := range e.RequiresPassed {
					seen[id] = true
				}
				for _, id := range required {
					if !seen[id] {
						e.RequiresPassed = append(e.RequiresPassed, id)
						seen[id] = true
					}
				}
			}
			if e.FromOutput != "" {
				name := ""
				for n, port := range oldPorts {
					if port.Node == e.From && port.Output == e.FromOutput {
						name = n
					}
				}
				port, ok := ports[name]
				if !ok {
					return nil, fmt.Errorf("proposal-output-promise: missing boundary output %s.%s", e.From, e.FromOutput)
				}
				e.From, e.FromOutput = port.Node, port.Output
				edges = append(edges, e)
			} else {
				for _, id := range required {
					edge := e
					edge.From = id
					edges = append(edges, edge)
				}
			}
		} else if to {
			if e.ToInput != "" {
				for _, id := range inputs[e.ToInput] {
					edge := e
					edge.To = id
					edges = append(edges, edge)
				}
			}
			// A file edge also orders every entry, not only the consuming node.
			for _, id := range entries {
				edge := e
				edge.To = id
				edge.FromOutput, edge.ToInput = "", ""
				edges = append(edges, edge)
			}
		} else {
			edges = append(edges, e)
		}
	}
	stages := []WorkflowStage{}
	inserted := false
	for _, s := range w.Stages {
		if !InGraphGroup(s.ID, target) {
			stages = append(stages, s)
			continue
		}
		if inserted {
			continue
		}
		inserted = true
		for _, node := range inner.Stages {
			node.ID = target + "/" + node.ID
			if node.CopiesOf != "" {
				node.CopiesOf = target + "/" + node.CopiesOf
			}
			if node.Parent == "" {
				node.Parent = target
			} else {
				node.Parent = target + "/" + node.Parent
			}
			allowed := map[string][]string{}
			for id, refs := range node.MayReplace {
				allowed[target+"/"+id] = refs
			}
			node.MayReplace = allowed
			stages = append(stages, node)
		}
	}
	// Expanded input fan-out contains one boundary edge per old consumer.
	// Projecting those onto new consumers can yield the same edge repeatedly.
	// Coalesce exact projections so each named input still has one producer.
	uniqueEdges := []WorkflowEdge{}
	seenEdges := map[string]bool{}
	for _, edge := range edges {
		raw, err := json.Marshal(edge)
		if err != nil {
			return nil, err
		}
		key := string(raw)
		if !seenEdges[key] {
			uniqueEdges = append(uniqueEdges, edge)
			seenEdges[key] = true
		}
	}
	next.Stages, next.Edges = stages, uniqueEdges
	if next.Groups == nil {
		next.Groups = map[string]WorkflowGroup{}
	}
	for id := range next.Groups {
		if InGraphGroup(id, target) {
			delete(next.Groups, id)
		}
	}
	// An enclosing group's exported ports must follow a replacement inside it.
	for id, g := range next.Groups {
		out := map[string]WorkflowPort{}
		for name, port := range g.Outputs {
			if InGraphGroup(port.Node, target) {
				found := false
				for n, old := range oldPorts {
					if old == port {
						port = ports[n]
						found = true
						break
					}
				}
				if !found {
					return nil, fmt.Errorf("proposal-output-promise: missing enclosing output %s.%s", id, name)
				}
			}
			out[name] = port
		}
		g.Outputs = out
		next.Groups[id] = g
	}
	next.Groups[target] = WorkflowGroup{Stage: original, Outputs: ports}
	for id, g := range inner.Groups {
		g.Stage.ID = target + "/" + g.Stage.ID
		out := map[string]WorkflowPort{}
		for name, p := range g.Outputs {
			p.Node = target + "/" + p.Node
			out[name] = p
		}
		g.Outputs = out
		next.Groups[target+"/"+id] = g
	}
	if existing := EvaluatorSlot(w); existing != "" && InGraphGroup(existing, target) {
		return nil, fmt.Errorf("proposal-exit: cannot replace the selected evaluator %s", existing)
	}
	if next.Exit == nil {
		next.Exit = &WorkflowExit{RequiresNodes: requiredWorkflowNodes(w), RequiresCandidate: WorkflowCandidatePolicy(w)}
	}
	if evaluator := EvaluatorSlot(inner); evaluator != "" {
		if existing := EvaluatorSlot(&next); existing != "" && !InGraphGroup(existing, target) {
			return nil, fmt.Errorf("proposal-exit: workflow-evaluator-access: graph must have one evaluator run")
		}
		next.Exit.EvaluatorSlot = target + "/" + evaluator
	}
	keep := []string{}
	replaceExit := false
	for _, id := range next.Exit.RequiresNodes {
		if InGraphGroup(id, target) {
			replaceExit = true
		} else {
			keep = append(keep, id)
		}
	}
	if replaceExit {
		keep = append(keep, required...)
	}
	next.Exit.RequiresNodes = keep
	workflow.SynthesizeJoinStages(&next)
	for name, port := range next.Exit.Outputs {
		if !InGraphGroup(port.Node, target) {
			continue
		}
		found := false
		for n, old := range oldPorts {
			if old == port {
				next.Exit.Outputs[name] = ports[n]
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("proposal-output-promise: missing graph exit %s", name)
		}
	}
	if next.Sources == nil {
		next.Sources = map[string]string{}
	}
	for ref, digest := range inner.Sources {
		next.Sources[ref] = digest
	}
	next.Revision++
	if err := validateEvaluatorJudgeClasses(&next); err != nil {
		return nil, fmt.Errorf("proposal-exit: %w", err)
	}
	if err := validateWorkflowExit(&next); err != nil {
		return nil, fmt.Errorf("proposal-exit: %w", err)
	}
	if err := ValidateOutputWiring(&next); err != nil {
		return nil, fmt.Errorf("proposal-output-promise: %w", err)
	}
	// A workflow file is checked before expansion; the boundary splice must also
	// be acyclic, including dependencies carried by expanded exit barriers.
	seen := map[string]bool{}
	for len(seen) < len(next.Stages) {
		progress := false
		for _, node := range next.Stages {
			if seen[node.ID] {
				continue
			}
			ready := true
			for _, e := range next.Edges {
				if e.To == node.ID {
					if !seen[e.From] {
						ready = false
					}
					for _, id := range e.RequiresPassed {
						if !seen[id] {
							ready = false
						}
					}
				}
			}
			if ready {
				seen[node.ID] = true
				progress = true
			}
		}
		if !progress {
			return nil, fmt.Errorf("proposal-cycle: replacement creates a cycle")
		}
	}
	return &next, nil
}

func isDerivedPackMirrorPath(p string) bool {
	return p == "yolo-packs/tillr" ||
		p == "yolo-packs/tillr/files/local/share/tillr" ||
		strings.HasPrefix(p, "yolo-packs/tillr/files/local/share/tillr/")
}

func HasOverlappingWritePieces(inner *Workflow) (string, bool) {
	if inner == nil {
		return "", false
	}
	type writerScope struct {
		id       string
		nilScope bool
		packOnly bool
		paths    []string
	}
	var writers []writerScope
	for _, s := range inner.Stages {
		if s.Access != "write" || s.Kind == "join" {
			continue
		}
		if s.WriteScope.Paths == nil {
			writers = append(writers, writerScope{id: s.ID, nilScope: true})
			continue
		}
		var nonMirror, mirror []string
		for _, raw := range s.WriteScope.Paths {
			p := filepath.ToSlash(path.Clean(raw))
			if isDerivedPackMirrorPath(p) {
				mirror = append(mirror, p)
			} else {
				nonMirror = append(nonMirror, p)
			}
		}
		if len(nonMirror) > 0 {
			writers = append(writers, writerScope{id: s.ID, packOnly: false, paths: nonMirror})
		} else {
			writers = append(writers, writerScope{id: s.ID, packOnly: true, paths: mirror})
		}
	}
	if len(writers) < 2 {
		return "", false
	}
	for i := 0; i < len(writers); i++ {
		for j := i + 1; j < len(writers); j++ {
			wa, wb := writers[i], writers[j]
			if wa.nilScope || wb.nilScope {
				return fmt.Sprintf("pieces %s and %s share write paths (unscoped write_scope overlaps); running work as one build", wa.id, wb.id), true
			}
			pathsA, pathsB := wa.paths, wb.paths
			if wa.packOnly != wb.packOnly {
				if !wa.packOnly {
					pathsA = boundary.ClaimCompanionPaths(pathsA)
				} else {
					pathsB = boundary.ClaimCompanionPaths(pathsB)
				}
			}
			for _, a := range pathsA {
				for _, b := range pathsB {
					if a == b || a == "." || b == "." || workflow.InsideFence(a, []string{b}) || workflow.InsideFence(b, []string{a}) {
						return fmt.Sprintf("pieces %s and %s share write paths (%s overlaps %s); running work as one build", wa.id, wb.id, a, b), true
					}
				}
			}
		}
	}
	return "", false
}
