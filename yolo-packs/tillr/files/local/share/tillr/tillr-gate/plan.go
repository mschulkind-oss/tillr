package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-gate/gate"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
)

// PlanKind is the record kind the plan face emits. It is a stdout record kind, never an
// event: a plan is a function of a change and a registry, so appending it would claim a
// state transition that does not exist.
const PlanKind = gate.PlanKind

// Version is the producer version every record this binary emits carries.
const Version = "0.1.0"

func init() {
	// Registered from the module's own init so a conformance consumer can see the kind
	// without running a face. A kind already owned by another utility is a defect, and
	// there is no way to answer it from an init.
	if err := event.Register(PlanKind, "gate"); err != nil {
		panic(err)
	}
}

// Change is the `gate.change` payload: the change a plan is computed for.
type Change = gate.Change

// PlanCheck is one planned step as the plan record carries it.
type PlanCheck = gate.PlanCheck

// PlanInProcess is one in-process check the plan owes.
type PlanInProcess = gate.PlanInProcess

// PlanPayload is the `gate.plan` payload.
type PlanPayload = gate.PlanPayload

// Plan computes the plan record for one change against one registry.
//
// It is a pure function of `(registry, change, root)`: the same three produce the same
// bytes, so a plan can be compared and a digest can bind it. `plan_id` is derived from
// the change and the registry digest rather than from a clock or a counter, which is what
// makes a replayed plan recognisable; `gate.plan` carries no timestamp of its own, so
// there is no clock to inject.
//
// `root` is the worktree the change is against. A declaration's `must_exist` pattern reads
// it, so a plan computed against the wrong root silently selects nothing.
func Plan(reg *Registry, change Change, root string) (record.Envelope, error) {
	checks, err := reg.Plan(change.ChangedPaths, root)
	if err != nil {
		return record.Envelope{}, externalf("planning checks: %v", err)
	}
	var forkPackages []string
	if change.UpstreamBaseSHA != "" {
		forkPackages = forkPackagesFromPaths(change.ChangedPaths, root)
	}
	planned := make([]PlanCheck, 0, len(checks))
	for _, check := range checks {
		command := check.Command
		if len(forkPackages) > 0 || change.UpstreamBaseSHA != "" {
			command = expandPackages(command, forkPackages)
		}
		if check.Scope == "change" {
			if change.HeadSHA == "" {
				return record.Envelope{}, externalf("change check %q requires head_sha in gate.change; derive a new change record", check.ID)
			}
			rangeBase := change.BaseSHA
			if change.UpstreamBaseSHA != "" {
				rangeBase = change.UpstreamBaseSHA
			}
			command = append(command, rangeBase, change.HeadSHA)
		}
		planned = append(planned, PlanCheck{
			DeclarationDigest: check.DeclarationDigest,

			Scope:               check.Scope,
			BudgetMS:            check.BudgetMS,
			CPUBudgetMS:         check.CPUBudgetMS,
			Tools:               check.Tools,
			Remember:            check.Remember,
			CheckID:             check.ID,
			Command:             command,
			TimeoutMS:           check.TimeoutMS,
			Reads:               check.Reads,
			Writes:              check.Writes,
			DependsOn:           check.DependsOn,
			Kind:                check.Kind,
			Label:               check.Label,
			Env:                 check.Env,
			Drop:                check.Drop,
			Needs:               check.Needs,
			OutsideInputs:       check.OutsideInputs,
			Tier:                check.Tier,
			Environment:         check.Environment,
			UnavailableExitCode: check.UnavailableExitCode,
			Exclusive:           check.Exclusive,
			ExclusiveReason:     check.ExclusiveReason,
			Forced:              check.Forced,
		})
	}
	inProcess, err := owedInProcess(reg, change.ChangedPaths, root)
	if err != nil {
		return record.Envelope{}, externalf("planning in-process checks: %v", err)
	}
	payload := PlanPayload{
		PlanID:          planID(reg.Digest, change),
		BaseSHA:         change.BaseSHA,
		UpstreamBaseSHA: change.UpstreamBaseSHA,
		TreeSHA:         change.TreeSHA,
		RegistryDigest:  reg.Digest,
		ForkPackages:    forkPackages,
		Checks:          planned,
		InProcess:       inProcess,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return record.Envelope{}, internalf("encoding the plan payload: %v", err)
	}
	envelope := record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          PlanKind,
		ID:            payload.PlanID,
		Producer:      record.Producer{System: record.System, Utility: "gate", Version: Version},
		Payload:       raw,
	}
	if change.Subject != "" {
		envelope.Subject = &record.Subject{Kind: "candidate", ID: change.Subject}
	}
	return envelope, nil
}

// owedInProcess is the in-process checks a change owes: every one that selects nothing,
// and every one a changed path selects. They are named in the plan because a plan that
// dropped them would attest less than the gate it replaces while binding a digest, and
// because `run` has no other way to know it cannot honour the plan.
func owedInProcess(reg *Registry, changed []string, root string) ([]PlanInProcess, error) {
	owed := make([]PlanInProcess, 0, len(reg.InProcess))
	for _, check := range reg.InProcess {
		if len(check.Selects) > 0 {
			selected, err := selectedPaths(check.Selects, changed, root)
			if err != nil {
				return nil, err
			}
			if len(selected) == 0 {
				continue
			}
		}
		owed = append(owed, PlanInProcess{CheckID: check.ID, Kind: check.Kind, Label: check.Label, Tier: check.Tier})
	}
	return owed, nil
}

// planID is the plan's identity: a hash of the change and the registry digest, so two
// plans of one change against one registry are one plan and a replayed plan is
// recognisable. The changed paths are hashed in the order the change names them, because
// that order is part of the change.
func planID(registryDigest string, change Change) string {
	parts := []string{
		registryDigest,
		change.BaseSHA,
		change.HeadSHA,
		change.TreeSHA,
		strings.Join(change.ChangedPaths, "\x00"),
	}
	if change.UpstreamBaseSHA != "" {
		parts = append(parts, change.UpstreamBaseSHA)
	}
	body := strings.Join(parts, "\x00")
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func forkPackagesFromPaths(changed []string, root string) []string {
	pkgSet := make(map[string]struct{})
	for _, rel := range changed {
		if rel == "" {
			continue
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) >= 2 && parts[0] == "packages" {
			pkg := "packages/" + parts[1]
			if root != "" {
				info, err := os.Stat(filepath.Join(root, "packages", parts[1]))
				if err != nil || !info.IsDir() {
					continue
				}
			}
			pkgSet[pkg] = struct{}{}
		}
	}
	if len(pkgSet) == 0 {
		return nil
	}
	pkgs := make([]string, 0, len(pkgSet))
	for pkg := range pkgSet {
		pkgs = append(pkgs, pkg)
	}
	sort.Strings(pkgs)
	return pkgs
}

func expandPackages(command, packages []string) []string {
	out := make([]string, 0, len(command))
	for _, part := range command {
		if part == "{packages}" {
			out = append(out, packages...)
			continue
		}
		out = append(out, part)
	}
	return out
}

// decodeChange reads a `gate.change` record and returns its payload.
func decodeChange(raw []byte) (Change, error) {
	envelope, err := record.Decode(raw)
	if err != nil {
		return Change{}, usagef("the input is not a tillr record: %v", err)
	}
	if envelope.Kind != ChangeKind {
		return Change{}, usagef("the input is a %q record, not a gate.change", envelope.Kind)
	}
	var change Change
	if err := json.Unmarshal(envelope.Payload, &change); err != nil {
		return Change{}, usagef("decoding the gate.change payload: %v", err)
	}
	if change.BaseSHA == "" || change.TreeSHA == "" {
		return Change{}, usagef("the gate.change names no base_sha or no tree_sha")
	}
	if change.ChangedPaths == nil {
		return Change{}, usagef("the gate.change names no changed_paths")
	}
	return change, nil
}

// encodePlan writes the plan record as the bytes the face emits.
func encodePlan(envelope record.Envelope) ([]byte, error) {
	raw, err := record.Encode(envelope)
	if err != nil {
		return nil, internalf("encoding the plan record: %v", err)
	}
	return append(raw, '\n'), nil
}
