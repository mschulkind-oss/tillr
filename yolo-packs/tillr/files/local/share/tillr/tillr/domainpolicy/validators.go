package domainpolicy

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	slugPattern   = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	pinnedSHAReg  = regexp.MustCompile(`^sha:[0-9a-f]{40}$`)
	defaultStates = []string{"not-started", "blocked", "in-queue", "landed", "resolved-elsewhere", "closed", "held", "owner_wait"}
)

// LoadedLoop pairs a parsed LoopSpec with its source file path and optional binding.
type LoadedLoop struct {
	File    string
	Binding string
	Spec    LoopSpec
}

// LoadedEscalation pairs a parsed EscalationSpec with its source file path and optional binding.
type LoadedEscalation struct {
	File    string
	Binding string
	Spec    EscalationSpec
}

// PackValidationContext carries pack manifest and lockfile data to a PackValidator.
type PackValidationContext struct {
	ManifestFile string
	Manifest     PackManifest
	LockFile     string
	Lock         *PackLock
	HasLock      bool
}

// LoopsValidationContext carries all loaded loop specs to a ReviewLoopsValidator.
type LoopsValidationContext struct {
	Loops []LoadedLoop
}

// EscalationValidationContext carries all loaded escalation specs to an EscalationValidator.
type EscalationValidationContext struct {
	Escalations []LoadedEscalation
}

// StateMachineCheckContext carries compiled escalation handlers, known .sm states,
// and optional registered handler IDs to a StateMachineChecker.
type StateMachineCheckContext struct {
	Handlers           []EscalationHandler
	KnownSMStates      map[string]bool
	RegisteredHandlers map[string]bool
}

// PackValidator validates pack.toml and packs.lock invariants.
type PackValidator interface {
	ValidatePack(ctx PackValidationContext) error
}

// PackValidatorFunc adapts a function to PackValidator.
type PackValidatorFunc func(ctx PackValidationContext) error

// ValidatePack calls f(ctx).
func (f PackValidatorFunc) ValidatePack(ctx PackValidationContext) error { return f(ctx) }

// ReviewLoopsValidator validates loops/*.toml schemas and cross-loop references.
type ReviewLoopsValidator interface {
	ValidateLoops(ctx LoopsValidationContext) error
}

// ReviewLoopsValidatorFunc adapts a function to ReviewLoopsValidator.
type ReviewLoopsValidatorFunc func(ctx LoopsValidationContext) error

// ValidateLoops calls f(ctx).
func (f ReviewLoopsValidatorFunc) ValidateLoops(ctx LoopsValidationContext) error { return f(ctx) }

// EscalationValidator validates escalation/*.toml schemas.
type EscalationValidator interface {
	ValidateEscalation(ctx EscalationValidationContext) error
}

// EscalationValidatorFunc adapts a function to EscalationValidator.
type EscalationValidatorFunc func(ctx EscalationValidationContext) error

// ValidateEscalation calls f(ctx).
func (f EscalationValidatorFunc) ValidateEscalation(ctx EscalationValidationContext) error {
	return f(ctx)
}

// StateMachineChecker cross-checks policy handlers and states against .sm definitions.
type StateMachineChecker interface {
	CheckStateMachine(ctx StateMachineCheckContext) ([]StateMachineCheck, error)
}

// StateMachineCheckerFunc adapts a function to StateMachineChecker.
type StateMachineCheckerFunc func(ctx StateMachineCheckContext) ([]StateMachineCheck, error)

// CheckStateMachine calls f(ctx).
func (f StateMachineCheckerFunc) CheckStateMachine(ctx StateMachineCheckContext) ([]StateMachineCheck, error) {
	return f(ctx)
}

func defaultValidatePack(ctx PackValidationContext) error {
	m := ctx.Manifest
	file := ctx.ManifestFile
	if m.Pack.Schema != 1 {
		return fmt.Errorf("%s: pack.schema must be 1, got %d", file, m.Pack.Schema)
	}
	if !slugPattern.MatchString(m.Pack.Name) {
		return fmt.Errorf("%s: pack.name %q must match %s", file, m.Pack.Name, slugPattern.String())
	}
	if m.Defaults.CheckTimeout != "" {
		d, err := time.ParseDuration(m.Defaults.CheckTimeout)
		if err != nil || d <= 0 {
			return fmt.Errorf("%s: defaults.check_timeout %q must be a positive duration", file, m.Defaults.CheckTimeout)
		}
	}
	if m.Defaults.InfraRetryMax != nil && *m.Defaults.InfraRetryMax < 0 {
		return fmt.Errorf("%s: defaults.infra_retry_max must be >= 0", file)
	}
	if m.Defaults.MalformedRetryMax != nil && *m.Defaults.MalformedRetryMax < 0 {
		return fmt.Errorf("%s: defaults.malformed_retry_max must be >= 0", file)
	}

	bindings := make([]string, 0, len(m.Imports))
	for b := range m.Imports {
		bindings = append(bindings, b)
	}
	sort.Strings(bindings)

	for _, binding := range bindings {
		imp := m.Imports[binding]
		if !slugPattern.MatchString(strings.ReplaceAll(binding, "_", "-")) {
			return fmt.Errorf("%s: imports.%s: invalid binding name", file, binding)
		}
		if strings.TrimSpace(imp.Source) == "" {
			return fmt.Errorf("%s: imports.%s.source must be non-empty", file, binding)
		}
		if !strings.HasPrefix(imp.Source, "builtin://") {
			if !pinnedSHAReg.MatchString(imp.Version) {
				return fmt.Errorf("%s: imports.%s.version %q must be a pinned sha:<40-hex>", file, binding, imp.Version)
			}
			if !ctx.HasLock {
				return fmt.Errorf("%s: imports.%s requires packs.lock with pinned SHA", file, binding)
			}
		}
	}

	if ctx.HasLock && ctx.Lock != nil {
		if ctx.Lock.Schema != 1 {
			return fmt.Errorf("%s: schema must be 1, got %d", ctx.LockFile, ctx.Lock.Schema)
		}
		seenSourceSHA := map[string]string{}
		lockedBindings := map[string]bool{}
		for _, entry := range ctx.Lock.Entries {
			if strings.TrimSpace(entry.Binding) == "" || strings.TrimSpace(entry.Source) == "" {
				return fmt.Errorf("%s: lock entry missing binding or source", ctx.LockFile)
			}
			if !pinnedSHAReg.MatchString("sha:"+entry.ResolvedSHA) && !pinnedSHAReg.MatchString(entry.ResolvedSHA) {
				return fmt.Errorf("%s: entry %s has invalid resolved_sha %q", ctx.LockFile, entry.Binding, entry.ResolvedSHA)
			}
			key := entry.Source + "//" + entry.Subpath
			if prev, ok := seenSourceSHA[key]; ok && prev != entry.ResolvedSHA {
				return fmt.Errorf("%s: diamond conflict for %s: %s vs %s", ctx.LockFile, key, prev, entry.ResolvedSHA)
			}
			seenSourceSHA[key] = entry.ResolvedSHA
			lockedBindings[entry.Binding] = true
		}
		for _, binding := range bindings {
			imp := m.Imports[binding]
			if !strings.HasPrefix(imp.Source, "builtin://") && !lockedBindings[binding] {
				return fmt.Errorf("%s: imports.%s missing from %s", file, binding, ctx.LockFile)
			}
		}
	}
	return nil
}

func defaultValidateLoops(ctx LoopsValidationContext) error {
	byWorkflow := map[string]LoadedLoop{}
	for _, item := range ctx.Loops {
		file := item.File
		sp := item.Spec
		if !slugPattern.MatchString(sp.Workflow) {
			return fmt.Errorf("%s: workflow %q must match %s", file, sp.Workflow, slugPattern.String())
		}
		if sp.Version != 1 {
			return fmt.Errorf("%s: version must be 1, got %d", file, sp.Version)
		}
		id := sp.Workflow
		if item.Binding != "" {
			id = item.Binding + "." + sp.Workflow
		}
		if prev, dup := byWorkflow[id]; dup {
			return fmt.Errorf("%s: duplicate workflow %q (already defined in %s)", file, id, prev.File)
		}
		byWorkflow[id] = item

		if len(sp.Steps) == 0 && sp.Extends == "" {
			return fmt.Errorf("%s: workflow %q must declare at least one step", file, sp.Workflow)
		}

		stepIDs := map[string]bool{}
		for i, step := range sp.Steps {
			if strings.TrimSpace(step.ID) == "" {
				return fmt.Errorf("%s: steps[%d].id must be non-empty", file, i)
			}
			if stepIDs[step.ID] {
				return fmt.Errorf("%s: duplicate step id %q", file, step.ID)
			}
			stepIDs[step.ID] = true

			if step.Check != nil && strings.TrimSpace(step.Gate) != "" {
				return fmt.Errorf("%s: step %q cannot combine check and gate", file, step.ID)
			}
			if step.CheckTimeout != "" {
				d, err := time.ParseDuration(step.CheckTimeout)
				if err != nil || d <= 0 {
					return fmt.Errorf("%s: step %q check_timeout %q must be a positive duration", file, step.ID, step.CheckTimeout)
				}
			}
			if step.InfraRetryMax != nil && *step.InfraRetryMax < 0 {
				return fmt.Errorf("%s: step %q infra_retry_max must be >= 0", file, step.ID)
			}
			if step.MalformedRetryMax != nil && *step.MalformedRetryMax < 0 {
				return fmt.Errorf("%s: step %q malformed_retry_max must be >= 0", file, step.ID)
			}
			if step.Kind == "check_group" && len(step.Children) == 0 {
				return fmt.Errorf("%s: check_group step %q must declare non-empty children", file, step.ID)
			}
			if step.Check != nil {
				if step.Check.Mode != "" && step.Check.Mode != "exec" {
					return fmt.Errorf("%s: step %q check.mode %q is invalid", file, step.ID, step.Check.Mode)
				}
				if step.Check.Mode == "exec" && len(step.Check.Argv) == 0 {
					return fmt.Errorf("%s: step %q check.argv must be non-empty when mode=exec", file, step.ID)
				}
				if step.Check.Timeout != "" {
					d, err := time.ParseDuration(step.Check.Timeout)
					if err != nil || d <= 0 {
						return fmt.Errorf("%s: step %q check.timeout %q must be a positive duration", file, step.ID, step.Check.Timeout)
					}
				}
				if step.Check.InfraRetryMax != nil && *step.Check.InfraRetryMax < 0 {
					return fmt.Errorf("%s: step %q check.infra_retry_max must be >= 0", file, step.ID)
				}
			}
		}

		for _, step := range sp.Steps {
			if step.Kind == "check_group" {
				for _, child := range step.Children {
					if !stepIDs[child] {
						return fmt.Errorf("%s: check_group step %q references unknown child %q", file, step.ID, child)
					}
				}
			}
		}
	}

	// Detect extends cycles.
	for id := range byWorkflow {
		visiting := map[string]bool{}
		cur := id
		for cur != "" {
			if visiting[cur] {
				return fmt.Errorf("%s: cyclic extends detected involving %q", byWorkflow[id].File, cur)
			}
			visiting[cur] = true
			node, ok := byWorkflow[cur]
			if !ok {
				if cur == id {
					break
				}
				return fmt.Errorf("%s: extends unknown workflow %q", byWorkflow[id].File, cur)
			}
			cur = node.Spec.Extends
		}
	}
	return nil
}

func defaultValidateEscalation(ctx EscalationValidationContext) error {
	allRungs := map[string]bool{}
	for _, item := range ctx.Escalations {
		for _, lad := range item.Spec.Ladder {
			for _, r := range lad.Rungs {
				if strings.TrimSpace(r) != "" {
					allRungs[r] = true
				}
			}
		}
	}

	seenHolds := map[string]string{}
	for _, item := range ctx.Escalations {
		file := item.File
		sp := item.Spec
		if sp.Schema != 1 {
			return fmt.Errorf("%s: schema must be 1, got %d", file, sp.Schema)
		}
		if strings.TrimSpace(sp.Domain) == "" {
			return fmt.Errorf("%s: domain must be non-empty", file)
		}

		ladderNames := make([]string, 0, len(sp.Ladder))
		for k := range sp.Ladder {
			ladderNames = append(ladderNames, k)
		}
		sort.Strings(ladderNames)
		for _, name := range ladderNames {
			lad := sp.Ladder[name]
			if len(lad.Rungs) == 0 {
				return fmt.Errorf("%s: ladder.%s.rungs must be non-empty", file, name)
			}
			rungSet := map[string]bool{}
			for _, r := range lad.Rungs {
				if strings.TrimSpace(r) == "" {
					return fmt.Errorf("%s: ladder.%s.rungs contains empty entry", file, name)
				}
				if rungSet[r] {
					return fmt.Errorf("%s: ladder.%s.rungs has duplicate rung %q", file, name, r)
				}
				rungSet[r] = true
			}
			for _, opt := range lad.OptionalRungs {
				if !rungSet[opt] {
					return fmt.Errorf("%s: ladder.%s.optional_rungs %q is not in rungs", file, name, opt)
				}
			}
		}

		retryNames := make([]string, 0, len(sp.Retry))
		for k := range sp.Retry {
			retryNames = append(retryNames, k)
		}
		sort.Strings(retryNames)
		for _, name := range retryNames {
			ret := sp.Retry[name]
			if ret.MaxAttempts < 0 {
				return fmt.Errorf("%s: retry.%s.max_attempts must be >= 0", file, name)
			}
			for _, b := range ret.Backoff {
				d, err := time.ParseDuration(b)
				if err != nil || d <= 0 {
					return fmt.Errorf("%s: retry.%s.backoff %q must be a positive duration", file, name, b)
				}
			}
			if strings.HasPrefix(ret.OnExhausted, "escalate:") && len(allRungs) > 0 {
				rungName := strings.TrimPrefix(ret.OnExhausted, "escalate:")
				if !allRungs[rungName] {
					return fmt.Errorf("%s: retry.%s.on_exhausted references unknown rung %q", file, name, rungName)
				}
			}
		}

		for i, h := range sp.Holds {
			if strings.TrimSpace(h.ID) == "" {
				return fmt.Errorf("%s: holds[%d].id must be non-empty", file, i)
			}
			holdKey := h.ID
			if item.Binding != "" {
				holdKey = item.Binding + "." + h.ID
			}
			if prevFile, dup := seenHolds[holdKey]; dup {
				return fmt.Errorf("%s: duplicate hold id %q (already defined in %s)", file, holdKey, prevFile)
			}
			seenHolds[holdKey] = file

			if strings.TrimSpace(h.Class) == "" {
				return fmt.Errorf("%s: hold %q class must be non-empty", file, h.ID)
			}
			if strings.TrimSpace(h.Where) == "" {
				return fmt.Errorf("%s: hold %q where must be non-empty", file, h.ID)
			}
			if strings.TrimSpace(h.Mover) == "" {
				return fmt.Errorf("%s: hold %q mover must be non-empty", file, h.ID)
			}
			if strings.TrimSpace(h.HandlerKind) == "" {
				return fmt.Errorf("%s: hold %q handler_kind must be non-empty", file, h.ID)
			}
			if strings.TrimSpace(h.HandlerID) == "" {
				return fmt.Errorf("%s: hold %q handler_id must be non-empty", file, h.ID)
			}
			if strings.HasPrefix(h.HandlerID, "rung:") && len(allRungs) > 0 {
				rest := strings.TrimPrefix(h.HandlerID, "rung:")
				rungName, _, _ := strings.Cut(rest, ":")
				if !allRungs[rungName] {
					return fmt.Errorf("%s: hold %q handler_id %q references unknown rung %q", file, h.ID, h.HandlerID, rungName)
				}
			}
			if strings.TrimSpace(h.SMState) == "" {
				return fmt.Errorf("%s: hold %q sm_state must be non-empty", file, h.ID)
			}
			if h.Timeout != "" {
				d, err := time.ParseDuration(h.Timeout)
				if err != nil || d <= 0 {
					return fmt.Errorf("%s: hold %q timeout %q must be a positive duration", file, h.ID, h.Timeout)
				}
				if strings.TrimSpace(h.OnTimeout) == "" {
					return fmt.Errorf("%s: hold %q with timeout must declare on_timeout", file, h.ID)
				}
				if strings.HasPrefix(h.OnTimeout, "escalate:") && len(allRungs) > 0 {
					rungName := strings.TrimPrefix(h.OnTimeout, "escalate:")
					if !allRungs[rungName] {
						return fmt.Errorf("%s: hold %q on_timeout %q references unknown rung %q", file, h.ID, h.OnTimeout, rungName)
					}
				}
			}
		}
	}
	return nil
}

func defaultCheckStateMachine(ctx StateMachineCheckContext) ([]StateMachineCheck, error) {
	checks := make([]StateMachineCheck, 0, len(ctx.Handlers))
	for _, h := range ctx.Handlers {
		if len(ctx.KnownSMStates) > 0 && !ctx.KnownSMStates[h.SMState] {
			return nil, fmt.Errorf("%s: hold %q references unknown sm_state %q", h.Source, h.ID, h.SMState)
		}
		if len(ctx.RegisteredHandlers) > 0 && !ctx.RegisteredHandlers[h.HandlerID] {
			return nil, fmt.Errorf("%s: hold %q references unregistered handler_id %q", h.Source, h.ID, h.HandlerID)
		}
		checks = append(checks, StateMachineCheck{
			Target:  "hold:" + h.ID,
			SMState: h.SMState,
			Handler: h.HandlerID,
			Status:  "ok",
		})
	}
	sort.Slice(checks, func(i, j int) bool {
		if checks[i].Target != checks[j].Target {
			return checks[i].Target < checks[j].Target
		}
		return checks[i].SMState < checks[j].SMState
	})
	return checks, nil
}
