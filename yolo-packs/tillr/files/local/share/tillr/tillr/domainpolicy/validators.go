package domainpolicy

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/escalation"
)

var (
	slugPattern  = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	pinnedSHAReg = regexp.MustCompile(`^sha:[0-9a-f]{40}$`)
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

func defaultValidateEscalation(ctx EscalationValidationContext) error {
	files := make([]escalation.LoadedFile, 0, len(ctx.Escalations))
	for _, item := range ctx.Escalations {
		files = append(files, escalation.LoadedFile{File: item.File, Binding: item.Binding, Spec: item.Spec})
	}
	_, err := escalation.CompileFiles(files)
	return err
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
