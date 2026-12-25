package workflow

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// resolveExtends replaces doc with the merge of its parents, folded left to
// right, and then doc itself on top. A workflow with no extends is returned as
// is. source names the child file; its base name, without .toml, seeds the
// cycle-detection stack so that a workflow that reaches itself is reported.
func resolveExtends(doc tomlWorkflow, source string, layers []Layer) (tomlWorkflow, error) {
	if len(doc.Extends) == 0 {
		return doc, nil
	}
	return resolveExtendsFrom(doc, source, layers, []string{refName(filepath.Base(source))})
}

// resolveExtendsFrom resolves doc's parents. stack holds the workflow names on
// the path from the root child to doc, so a parent already on it is a cycle.
// Each recursive call gets its own copy of the stack, which lets a diamond
// (two parents sharing one grandparent) resolve without a false cycle.
func resolveExtendsFrom(doc tomlWorkflow, source string, layers []Layer, stack []string) (tomlWorkflow, error) {
	if len(doc.Extends) == 0 {
		return doc, nil
	}
	var merged tomlWorkflow
	for _, ref := range doc.Extends {
		name := refName(ref)
		if i := slices.Index(stack, name); i >= 0 {
			cycle := append(slices.Clone(stack[i:]), name)
			return tomlWorkflow{}, fmt.Errorf("workflow-extends-cycle: %s: %s", source, strings.Join(cycle, " -> "))
		}
		parent, parentSource, err := loadParentWorkflow(ref, layers, source)
		if err != nil {
			return tomlWorkflow{}, err
		}
		parent, err = resolveExtendsFrom(parent, parentSource, layers, append(slices.Clone(stack), name))
		if err != nil {
			return tomlWorkflow{}, err
		}
		merged, err = mergeTOMLWorkflows(merged, parent, parentSource)
		if err != nil {
			return tomlWorkflow{}, err
		}
	}
	return mergeTOMLWorkflows(merged, doc, source)
}

// loadParentWorkflow finds the parent named by ref in the highest-priority layer
// that holds it, decodes it, and returns it with the resolved path it was read
// from. A ref that is empty, absolute or traverses upward is refused. A path
// that escapes its layer fails at once and never falls through to a lower layer.
func loadParentWorkflow(ref string, layers []Layer, source string) (tomlWorkflow, string, error) {
	name := refName(ref)
	if name == "" {
		return tomlWorkflow{}, "", fmt.Errorf("workflow-extends-ref: %s: extends entry must name a workflow", source)
	}
	if filepath.IsAbs(ref) || strings.HasPrefix(ref, "/") || slices.Contains(strings.Split(ref, "/"), "..") {
		return tomlWorkflow{}, "", fmt.Errorf("workflow-extends-escape: %s: parent %q is absolute or traverses upward", source, ref)
	}
	filename := name + ".toml"
	for _, layer := range layers {
		raw, resolved, err := readLayerFile(layer, filename)
		switch {
		case err == nil:
		case errors.Is(err, fs.ErrNotExist):
			continue
		case errors.Is(err, errLayerEscape):
			return tomlWorkflow{}, "", fmt.Errorf("workflow-extends-escape: %s: parent %q: %w", source, ref, err)
		default:
			return tomlWorkflow{}, "", fmt.Errorf("workflow-extends-read: %s: parent %q: %w", source, ref, err)
		}
		doc, err := decodeTOML(raw, resolved)
		if err != nil {
			return tomlWorkflow{}, "", err
		}
		return doc, resolved, nil
	}
	return tomlWorkflow{}, "", fmt.Errorf("workflow-extends-missing: %s: parent %q not found in any workflow layer", source, ref)
}

// refName maps an extends entry or file base name to the workflow name used
// for cycle detection: "a" and "a.toml" are the same workflow.
func refName(ref string) string {
	return strings.TrimSuffix(ref, ".toml")
}

// mergeTOMLWorkflows lays overlay on top of base. Steps keep base's order: an
// overlay step with the same ID replaces the base step whole, in its slot, and
// any other overlay step is appended. Maps are combined with overlay winning.
// Edges are concatenated, dropping only exact duplicates. source names overlay
// in error messages.
func mergeTOMLWorkflows(base, overlay tomlWorkflow, source string) (tomlWorkflow, error) {
	out := tomlWorkflow{
		Workflow: firstNonEmpty(overlay.Workflow, base.Workflow),
		Version:  overlay.Version,
		Extends:  overlay.Extends,
	}
	if out.Version == 0 {
		out.Version = base.Version
	}
	checkpoint, err := mergeCheckpoint(base.Checkpoint, overlay.Checkpoint, "workflow", source)
	if err != nil {
		return tomlWorkflow{}, err
	}
	out.Checkpoint = checkpoint
	if overlay.MaxParallel != nil {
		out.MaxParallel = overlay.MaxParallel
	} else {
		out.MaxParallel = base.MaxParallel
	}
	out.Vars = mergeMaps(base.Vars, overlay.Vars)
	out.Scopes = mergeMaps(base.Scopes, overlay.Scopes)
	out.Inputs = mergeMaps(base.Inputs, overlay.Inputs)
	out.Outputs = mergeMaps(base.Outputs, overlay.Outputs)
	out.Defaults = mergeDefaults(base.Defaults, overlay.Defaults)
	out.Precondition = overlayPtr(base.Precondition, overlay.Precondition)
	out.Watch = overlayPtr(base.Watch, overlay.Watch)
	out.Exit = overlayPtr(base.Exit, overlay.Exit)
	steps, err := mergeSteps(base.Steps, overlay.Steps, source)
	if err != nil {
		return tomlWorkflow{}, err
	}
	out.Steps = steps
	out.Edges = mergeEdges(base.Edges, overlay.Edges)
	return out, nil
}

// mergeCheckpoint keeps an inherited checkpoint = true. An overlay that sets it
// to false against an inherited true is refused, because checkpointing is monotonic.
func mergeCheckpoint(base, overlay *bool, what, source string) (*bool, error) {
	if base != nil && *base {
		if overlay != nil && !*overlay {
			return nil, fmt.Errorf("workflow-checkpoint-monotonic: %s: %s sets checkpoint = false, but an inherited checkpoint = true cannot be turned off", source, what)
		}
		kept := true
		return &kept, nil
	}
	if overlay != nil {
		return overlay, nil
	}
	return base, nil
}

// mergeSteps replaces or appends overlay steps. Only the first base step with a
// given ID is a replacement target, and each target is used once. A later
// duplicate is appended so that the step-id check reports it.
func mergeSteps(base, overlay []tomlStep, source string) ([]tomlStep, error) {
	out := slices.Clone(base)
	slot := map[string]int{}
	for i, s := range out {
		if _, ok := slot[s.ID]; !ok {
			slot[s.ID] = i
		}
	}
	for _, s := range overlay {
		i, ok := slot[s.ID]
		if !ok {
			out = append(out, s)
			continue
		}
		checkpoint, err := mergeCheckpoint(out[i].Checkpoint, s.Checkpoint, fmt.Sprintf("step %q", s.ID), source)
		if err != nil {
			return nil, err
		}
		s.Checkpoint = checkpoint
		out[i] = s
		delete(slot, s.ID)
	}
	return out, nil
}

// mergeEdges keeps base's edges, then overlay's, dropping a later edge only when
// all six fields equal an earlier edge. Edges that differ only in requires_passed
// are both kept, because each is a separate alternative prerequisite.
func mergeEdges(base, overlay []Edge) []Edge {
	var out []Edge
	for _, list := range [][]Edge{base, overlay} {
		for _, e := range list {
			if !slices.ContainsFunc(out, func(x Edge) bool { return sameEdge(x, e) }) {
				out = append(out, e)
			}
		}
	}
	return out
}

func sameEdge(a, b Edge) bool {
	return a.From == b.From && a.To == b.To && a.WhenOutcome == b.WhenOutcome &&
		a.FromOutput == b.FromOutput && a.ToInput == b.ToInput &&
		slices.Equal(a.RequiresPassed, b.RequiresPassed)
}

// mergeDefaults overlays the fields that overlay sets onto a copy of base.
func mergeDefaults(base, overlay *tomlDefaults) *tomlDefaults {
	if base == nil && overlay == nil {
		return nil
	}
	out := tomlDefaults{}
	if base != nil {
		out = *base
	}
	if overlay == nil {
		return &out
	}
	if overlay.CheckTimeout != "" {
		out.CheckTimeout = overlay.CheckTimeout
	}
	if overlay.InfraRetryMax != nil {
		out.InfraRetryMax = overlay.InfraRetryMax
	}
	if overlay.InfraBackoff != nil {
		out.InfraBackoff = overlay.InfraBackoff
	}
	if overlay.MalformedRetryMax != nil {
		out.MalformedRetryMax = overlay.MalformedRetryMax
	}
	if overlay.DescriptionFileInlineLimitBytes != nil {
		out.DescriptionFileInlineLimitBytes = overlay.DescriptionFileInlineLimitBytes
	}
	return &out
}

// mergeMaps returns a new map with base's entries and then overlay's, so
// neither input is mutated. It returns nil when both inputs are nil.
func mergeMaps[V any](base, overlay map[string]V) map[string]V {
	if base == nil && overlay == nil {
		return nil
	}
	out := make(map[string]V, len(base)+len(overlay))
	maps.Copy(out, base)
	maps.Copy(out, overlay)
	return out
}

func overlayPtr[T any](base, overlay *T) *T {
	if overlay != nil {
		return overlay
	}
	return base
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
