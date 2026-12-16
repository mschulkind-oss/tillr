package pack

import (
	"fmt"
	"path"
	"sort"
	"strings"
	"time"
)

// Patch precedence layers, lowest first (see docs/design/portable-domain-packs.md §3).
// A patch belongs to the layer of the pack that declares it: patches declared by
// transitive imports apply first, then patches declared by direct imports, then
// repo-local [[patches.*]], and finally the user-local seat policy layer.
const (
	layerTransitive = iota
	layerDirect
	layerRepoLocal
	layerUserLocal
)

// patchSet is one pack's [[patches.*]] tables. A patch target is <id> or
// <binding>.<id> relative to the declaring pack's scope.
type patchSet struct {
	layer   int
	scope   string // binding the declaring pack is imported as ("" for root and user-local)
	label   string // diagnostic name of the declaring pack
	strict  bool   // enforce strict attestation (user-local layer only)
	patches Patches
}

// applyPatchSets applies every patch set in precedence order. Each target
// <binding>.<id> must name an existing item of the matching kind; a dangling
// target is a hard validation error.
func applyPatchSets(items map[string]*Item, sets []patchSet) error {
	sort.SliceStable(sets, func(i, j int) bool {
		if sets[i].layer != sets[j].layer {
			return sets[i].layer < sets[j].layer
		}
		if sets[i].layer == layerTransitive {
			// Deeper transitive dependencies apply before their importers, so a
			// shallower binding's override is never overwritten by its own dependency.
			di := strings.Count(sets[i].scope, ".")
			dj := strings.Count(sets[j].scope, ".")
			if di != dj {
				return di > dj
			}
		}
		return sets[i].scope < sets[j].scope
	})
	for _, set := range sets {
		for _, p := range set.patches.Loop {
			it, err := lookupTarget(items, set, KindLoop, p.Target)
			if err != nil {
				return err
			}
			if err := applyLoopPatch(it, p); err != nil {
				return fmt.Errorf("%s: patches.loop %s: %w", set.label, p.Target, err)
			}
		}
		for _, p := range set.patches.Escalation {
			it, err := lookupTarget(items, set, KindEscalation, p.Target)
			if err != nil {
				return err
			}
			if err := applyEscalationPatch(it, p); err != nil {
				return fmt.Errorf("%s: patches.escalation %s: %w", set.label, p.Target, err)
			}
		}
		for _, p := range set.patches.Check {
			it, err := lookupTarget(items, set, KindCheck, p.Target)
			if err != nil {
				return err
			}
			if err := applyCheckPatch(it, p, set); err != nil {
				return fmt.Errorf("%s: patches.check %s: %w", set.label, p.Target, err)
			}
		}
	}
	return nil
}

// lookupTarget resolves a patch target relative to the declaring pack's scope
// and requires an existing item of the expected kind.
func lookupTarget(items map[string]*Item, set patchSet, kind ItemKind, target string) (*Item, error) {
	if strings.TrimSpace(target) == "" {
		return nil, fmt.Errorf("%s: patches.%s target must be <binding>.<id>", set.label, kind)
	}
	for _, seg := range strings.Split(target, ".") {
		if seg == "" {
			return nil, fmt.Errorf("%s: patches.%s target %q is not <binding>.<id>", set.label, kind, target)
		}
	}
	qualified := qualifyName(set.scope, target)
	it, ok := items[string(kind)+":"+qualified]
	if !ok {
		return nil, fmt.Errorf("%s: patches.%s target %q does not exist (no %s %q in the resolved closure)", set.label, kind, target, kind, qualified)
	}
	return it, nil
}

func requirePositiveDuration(label, value string) error {
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		return fmt.Errorf("%s %q must be a positive duration", label, value)
	}
	return nil
}

func applyLoopPatch(it *Item, p LoopPatch) error {
	n := 0
	if p.Seat != "" {
		it.Fields["seat"] = p.Seat
		n++
	}
	if p.CheckTimeout != "" {
		if err := requirePositiveDuration("check_timeout", p.CheckTimeout); err != nil {
			return err
		}
		it.Fields["check_timeout"] = p.CheckTimeout
		n++
	}
	if p.InfraRetryMax != nil {
		if *p.InfraRetryMax < 0 {
			return fmt.Errorf("infra_retry_max must be >= 0")
		}
		it.Fields["infra_retry_max"] = *p.InfraRetryMax
		n++
	}
	if p.DescriptionFile != "" {
		if err := checkPackRelative(p.DescriptionFile); err != nil {
			return err
		}
		it.Fields["description_file"] = p.DescriptionFile
		n++
	}
	if len(p.Vars) > 0 {
		merged := map[string]any{}
		if old, ok := it.Fields["vars"].(map[string]any); ok {
			for k, v := range old {
				merged[k] = v
			}
		}
		for k, v := range p.Vars {
			merged[k] = v
		}
		it.Fields["vars"] = merged
		n++
	}
	if n == 0 {
		return fmt.Errorf("patch sets no fields")
	}
	return nil
}

// checkPackRelative refuses description files that escape the pack's loops/ scope.
func checkPackRelative(p string) error {
	if path.IsAbs(p) {
		return fmt.Errorf("description_file %q must be pack-relative", p)
	}
	clean := path.Clean(path.Join("loops", p))
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("description_file %q escapes the pack root", p)
	}
	return nil
}

func applyEscalationPatch(it *Item, p EscalationPatch) error {
	n := 0
	if p.Timeout != "" {
		if err := requirePositiveDuration("timeout", p.Timeout); err != nil {
			return err
		}
		it.Fields["timeout"] = p.Timeout
		n++
	}
	if p.OnTimeout != "" {
		if !strings.Contains(p.OnTimeout, ":") {
			return fmt.Errorf("on_timeout %q must be escalate:<rung> or hold:<hold>", p.OnTimeout)
		}
		it.Fields["on_timeout"] = p.OnTimeout
		n++
	}
	if p.OptionalRungs != nil {
		rungs := stringList(it.Fields["rungs"])
		for _, r := range p.OptionalRungs {
			if !containsString(rungs, r) {
				return fmt.Errorf("optional rung %q is not a declared rung of %s", r, it.Qualified)
			}
		}
		it.Fields["optional_rungs"] = append([]string{}, p.OptionalRungs...)
		n++
	}
	if n == 0 {
		return fmt.Errorf("patch sets no fields")
	}
	return nil
}

func applyCheckPatch(it *Item, p CheckPatch, set patchSet) error {
	n := 0
	if p.Enabled != nil {
		if !*p.Enabled && set.strict && set.layer == layerUserLocal && it.Fields["required"] == true {
			return fmt.Errorf("--strict refuses user-local override that disables required organization check %s", it.Qualified)
		}
		it.Fields["enabled"] = *p.Enabled
		n++
	}
	if p.Timeout != "" {
		if err := requirePositiveDuration("timeout", p.Timeout); err != nil {
			return err
		}
		it.Fields["timeout"] = p.Timeout
		n++
	}
	if n == 0 {
		return fmt.Errorf("patch sets no fields")
	}
	return nil
}

func stringList(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
