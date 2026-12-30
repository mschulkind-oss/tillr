// Package gate defines the shared record types and decoders for tillr-gate
// (gate.change, gate.plan, gate.verdict) pinned by tools/tillr-gate/contract/.
package gate

import (
	"encoding/json"
	"fmt"

	"github.com/mschulkind-oss/tillr/record"
)

const (
	// ChangeKind is the record kind the change face emits and `plan` reads.
	ChangeKind = "gate.change"
	// PlanKind is the record kind the plan face emits.
	PlanKind = "gate.plan"
	// VerdictKind is the record kind the run face emits.
	VerdictKind = "gate.verdict"
)

// Check and verdict outcomes.
const (
	ResultUnavailable   = "unavailable"
	ResultDisabled      = "disabled"
	ResultPass          = "pass"
	ResultPassInherited = "pass-inherited"
	ResultInherited     = "inherited"
	ResultFail          = "fail"
	ResultSkipped       = "skipped: no changed path is read"
	ResultError         = "error"
	ResultStalled       = "stalled"
	ResultOverBudget    = "over-budget"
)

// Change is the `gate.change` payload: the change a plan is computed for.
type Change struct {
	HeadSHA         string   `json:"head_sha,omitempty"`
	BaseSHA         string   `json:"base_sha"`
	UpstreamBaseSHA string   `json:"upstream_base_sha,omitempty"`
	TreeSHA         string   `json:"tree_sha"`
	ChangedPaths    []string `json:"changed_paths"`
	Subject         string   `json:"subject,omitempty"`
}

// PlanCheck is one planned step as the plan record carries it.
type PlanCheck struct {
	DeclarationDigest   string            `json:"declaration_digest,omitempty"`
	Scope               string            `json:"scope,omitempty"`
	BudgetMS            int               `json:"budget_ms,omitempty"`
	CPUBudgetMS         int               `json:"cpu_budget_ms,omitempty"`
	Tools               []string          `json:"tools,omitempty"`
	Remember            *bool             `json:"remember,omitempty"`
	CheckID             string            `json:"check_id"`
	Command             []string          `json:"command"`
	TimeoutMS           int               `json:"timeout_ms"`
	Reads               []string          `json:"reads"`
	Writes              []string          `json:"writes"`
	DependsOn           []string          `json:"depends_on"`
	Kind                string            `json:"kind"`
	Label               string            `json:"label"`
	Env                 map[string]string `json:"env"`
	Drop                []string          `json:"drop"`
	Needs               []string          `json:"needs"`
	OutsideInputs       []string          `json:"outside_inputs,omitempty"`
	Tier                string            `json:"tier"`
	Environment         string            `json:"environment,omitempty"`
	UnavailableExitCode int               `json:"unavailable_exit_code,omitempty"`
	Exclusive           bool              `json:"exclusive"`
	ExclusiveReason     string            `json:"exclusive_reason"`
	Forced              string            `json:"forced"`
}

// PlanInProcess is one in-process check the plan owes.
type PlanInProcess struct {
	CheckID string `json:"check_id"`
	Kind    string `json:"kind"`
	Label   string `json:"label"`
	Tier    string `json:"tier,omitempty"`
}

// PlanPayload is the `gate.plan` payload.
type PlanPayload struct {
	PlanID          string          `json:"plan_id"`
	BaseSHA         string          `json:"base_sha"`
	UpstreamBaseSHA string          `json:"upstream_base_sha,omitempty"`
	TreeSHA         string          `json:"tree_sha"`
	RegistryDigest  string          `json:"registry_digest"`
	ForkPackages    []string        `json:"fork_packages,omitempty"`
	Checks          []PlanCheck     `json:"checks"`
	InProcess       []PlanInProcess `json:"in_process"`
}

// MissingNeed describes a declared ref need that is absent from the clone.
type MissingNeed struct {
	Need    string `json:"need"`
	Command string `json:"command"`
}

// GoBuildModule separates module reuse from the Go command's result cache.
type GoBuildModule struct {
	Module    string               `json:"module"`
	Execution string               `json:"execution"`
	Mode      string               `json:"mode,omitempty"`
	Discovery string               `json:"discovery,omitempty"`
	Packages  *[]GoPackageEvidence `json:"packages,omitempty"`
}

// GoPackageEvidence records one Go package's test cache status.
type GoPackageEvidence struct {
	ImportPath string `json:"import_path"`
	TestCache  string `json:"test_cache"`
}

// InheritedFailure records one check that failed on both the candidate and the trunk tip,
// with the tip commit and output that acquitted the candidate.
type InheritedFailure struct {
	CheckID string `json:"check_id"`
	TipSHA  string `json:"tip_sha,omitempty"`
	LogRef  string `json:"log_ref,omitempty"`
	Output  string `json:"output,omitempty"`
}

// VerdictCheck is one check's outcome as the verdict carries it.
type VerdictCheck struct {
	MissingNeeds        []MissingNeed   `json:"missing_needs,omitempty"`
	OutsideInputs       []string        `json:"outside_inputs,omitempty"`
	Memory              string          `json:"memory,omitempty"`
	Fingerprint         string          `json:"fingerprint,omitempty"`
	PassTime            string          `json:"pass_time,omitempty"`
	FailTime            string          `json:"fail_time,omitempty"`
	PassLogRef          string          `json:"pass_log_ref,omitempty"`
	FailLogRef          string          `json:"fail_log_ref,omitempty"`
	RepairItem          string          `json:"repair_item,omitempty"`
	UnboundPath         string          `json:"unbound_path,omitempty"`
	CheckID             string          `json:"check_id"`
	Result              string          `json:"result"`
	Cause               string          `json:"cause,omitempty"`
	DurationMS          int64           `json:"duration_ms"`
	Execution           string          `json:"execution,omitempty"`
	WallMS              *int64          `json:"wall_ms,omitempty"`
	GoBuild             []GoBuildModule `json:"go_build,omitempty"`
	GoAffected          json.RawMessage `json:"go_affected,omitempty"`
	BudgetMS            int             `json:"budget_ms,omitempty"`
	OverBudgetMS        int64           `json:"over_budget_ms,omitempty"`
	StartUnixNano       int64           `json:"start_unix_nano,omitempty"`
	EndUnixNano         int64           `json:"end_unix_nano,omitempty"`
	LastOutputLine      string          `json:"last_output_line,omitempty"`
	OutputReadError     string          `json:"output_read_error,omitempty"`
	CPUTimeMS           int64           `json:"cpu_time_ms"`
	CPUSource           string          `json:"cpu_source,omitempty"`
	SilentSamples       int             `json:"silent_samples,omitempty"`
	WatchdogUnavailable string          `json:"watchdog_unavailable,omitempty"`
	LogRef              string          `json:"log_ref"`
}

// OutsideInputReport records a check whose outside_inputs declaration prevented it from
// refusing a candidate.
type OutsideInputReport struct {
	CheckID       string   `json:"check_id"`
	OutsideInputs []string `json:"outside_inputs"`
	LogRef        string   `json:"log_ref,omitempty"`
	Cause         string   `json:"cause,omitempty"`
}

// VerdictPayload is the `gate.verdict` payload.
type VerdictPayload struct {
	VerdictID           string               `json:"verdict_id"`
	PlanID              string               `json:"plan_id"`
	RegistryDigest      string               `json:"registry_digest"`
	BaseSHA             string               `json:"base_sha"`
	TreeSHA             string               `json:"tree_sha"`
	Result              string               `json:"result"`
	Checks              []VerdictCheck       `json:"checks"`
	WallMS              *int64               `json:"wall_ms,omitempty"`
	InheritedFailures   []InheritedFailure   `json:"inherited_failures,omitempty"`
	OutsideInputReports []OutsideInputReport `json:"outside_input_reports,omitempty"`
}

// DecodeChange decodes a `gate.change` record envelope and its payload.
func DecodeChange(raw []byte) (record.Envelope, Change, error) {
	env, err := record.Decode(raw)
	if err != nil {
		return record.Envelope{}, Change{}, err
	}
	if env.Kind != ChangeKind {
		return record.Envelope{}, Change{}, fmt.Errorf("expected %s, got %q", ChangeKind, env.Kind)
	}
	var c Change
	if err := json.Unmarshal(env.Payload, &c); err != nil {
		return record.Envelope{}, Change{}, fmt.Errorf("reading the %s payload: %w", ChangeKind, err)
	}
	return env, c, nil
}

// DecodePlan decodes a `gate.plan` record envelope and its payload.
func DecodePlan(raw []byte) (record.Envelope, PlanPayload, error) {
	env, err := record.Decode(raw)
	if err != nil {
		return record.Envelope{}, PlanPayload{}, err
	}
	if env.Kind != PlanKind {
		return record.Envelope{}, PlanPayload{}, fmt.Errorf("expected %s, got %q", PlanKind, env.Kind)
	}
	var p PlanPayload
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		return record.Envelope{}, PlanPayload{}, fmt.Errorf("reading the %s payload: %w", PlanKind, err)
	}
	return env, p, nil
}

// DecodeVerdict decodes a `gate.verdict` record envelope and its payload.
func DecodeVerdict(raw []byte) (record.Envelope, VerdictPayload, error) {
	env, err := record.Decode(raw)
	if err != nil {
		return record.Envelope{}, VerdictPayload{}, err
	}
	if env.Kind != VerdictKind {
		return record.Envelope{}, VerdictPayload{}, fmt.Errorf("expected %s, got %q", VerdictKind, env.Kind)
	}
	var v VerdictPayload
	if err := json.Unmarshal(env.Payload, &v); err != nil {
		return record.Envelope{}, VerdictPayload{}, fmt.Errorf("reading the %s payload: %w", VerdictKind, err)
	}
	return env, v, nil
}
