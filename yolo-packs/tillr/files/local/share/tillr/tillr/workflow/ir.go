package workflow

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"
)

// Default operational limits and retry knobs (§4).
const (
	DefaultMaxParallel                = 4
	DefaultCheckTimeout               = 5 * time.Minute
	DefaultCheckTimeoutString         = "5m"
	DefaultInfraRetryMax              = 3
	DefaultMalformedRetryMax          = 1
	DefaultDescriptionFileInlineLimit = 4096
)

// DefaultInfraBackoff is the default exponential backoff schedule for infrastructure retries.
var DefaultInfraBackoff = []string{"10s", "30s", "90s"}

// Workflow is the format-agnostic compiled IR for both strict TOML loop specs
// and existing JSON workflow specs.
type Workflow struct {
	Name         string              `json:"name"`
	Version      int                 `json:"version"`
	Format       string              `json:"format,omitempty"`
	MaxParallel  int                 `json:"max_parallel,omitempty"`
	Checkpoint   bool                `json:"checkpoint,omitempty"`
	Extends      []string            `json:"extends,omitempty"`
	Precondition *Precondition       `json:"precondition,omitempty"`
	Watch        *Watch              `json:"watch,omitempty"`
	Args         map[string]Argument `json:"args,omitempty"`
	Vars         map[string]VarSpec  `json:"vars,omitempty"`
	ResolvedVars map[string]string   `json:"resolved_vars,omitempty"`
	Inputs       map[string]string   `json:"inputs,omitempty"`
	Outputs      map[string]Port     `json:"outputs,omitempty"`
	Exit         *Exit               `json:"exit,omitempty"`
	Groups       map[string]Group    `json:"groups,omitempty"`
	Scopes       map[string]Scope    `json:"scopes,omitempty"`
	Defaults     Defaults            `json:"defaults"`
	Stages       []Stage             `json:"stages"`
	Edges        []Edge              `json:"edges"`
	Sources      map[string]string   `json:"sources,omitempty"`
}

// Defaults records the resolved operational defaults for the compiled workflow.
type Defaults struct {
	CheckTimeout                    string          `json:"check_timeout"`
	CheckTimeoutDuration            time.Duration   `json:"-"`
	InfraRetryMax                   int             `json:"infra_retry_max"`
	InfraBackoff                    []string        `json:"infra_backoff"`
	InfraBackoffDurations           []time.Duration `json:"-"`
	MalformedRetryMax               int             `json:"malformed_retry_max"`
	DescriptionFileInlineLimitBytes int             `json:"description_file_inline_limit_bytes"`
}

// VarSpec declares a typed workflow variable under [vars.<name>].
type VarSpec struct {
	Default    string `json:"default,omitempty"`
	HasDefault bool   `json:"has_default,omitempty"`
	Required   bool   `json:"required,omitempty"`
	Pattern    string `json:"pattern,omitempty"`
}

// Scope declares a fail-closed scope grouping stages.
type Scope struct {
	Name   string `json:"name"`
	OnFail string `json:"on_fail"`
}

// Precondition declares a read-only registered command whose exit 77 skips the stage.
type Precondition struct {
	CommandRef string         `json:"command_ref,omitempty" toml:"command_ref"`
	Flags      map[string]any `json:"flags,omitempty" toml:"flags"`
	Command    []string       `json:"resolved_argv,omitempty" toml:"-"`
	Argv       []string       `json:"argv,omitempty" toml:"argv"`
}

// Watch declares optional per-workflow cycle and oscillation bounds.
type Watch struct {
	CycleAnchor      *CycleAnchor      `json:"cycle_anchor,omitempty" toml:"cycle_anchor"`
	OscillationPairs []OscillationPair `json:"oscillation_pairs,omitempty" toml:"oscillation_pairs"`
}

// CycleAnchor bounds an expected return path between two stages.
type CycleAnchor struct {
	From      string `json:"from" toml:"from"`
	To        string `json:"to" toml:"to"`
	MaxCycles int    `json:"max_cycles" toml:"max_cycles"`
}

// OscillationPair bounds back-and-forth transitions between two stages.
type OscillationPair struct {
	A         string `json:"a" toml:"a"`
	B         string `json:"b" toml:"b"`
	Threshold int    `json:"threshold,omitempty" toml:"threshold"`
	Hint      string `json:"hint,omitempty" toml:"hint"`
}

// Argument declares a typed workflow parameter.
type Argument struct {
	Type string `json:"type"`
	Most int    `json:"most,omitempty"`
}

// Port identifies the executable node that produces an exported file.
type Port struct {
	Node   string `json:"node"`
	Output string `json:"output"`
}

// Exit names the stages required to pass and candidate commit requirements.
type Exit struct {
	EvaluatorSlot     string          `json:"evaluator_slot,omitempty" toml:"evaluator_slot"`
	RequiresNodes     []string        `json:"requires_nodes" toml:"requires_nodes"`
	RequiresCandidate string          `json:"requires_candidate,omitempty" toml:"requires_candidate"`
	Outputs           map[string]Port `json:"outputs,omitempty" toml:"outputs"`
}

// Group retains the interface of an expanded stage for later replacements.
type Group struct {
	Stage   Stage           `json:"stage"`
	Outputs map[string]Port `json:"outputs"`
}

// WriteScope is either inherit (nil Paths) or a nonempty list of path prefixes.
type WriteScope struct {
	Paths    []string
	Explicit bool
}

// UnmarshalJSON decodes a WriteScope from "inherit" or a nonempty string slice.
func (s *WriteScope) UnmarshalJSON(raw []byte) error {
	s.Explicit = true
	if string(raw) == `"inherit"` {
		s.Paths = nil
		return nil
	}
	if err := json.Unmarshal(raw, &s.Paths); err != nil || s.Paths == nil {
		return fmt.Errorf("workflow-write-scope: expected inherit or a path list")
	}
	if len(s.Paths) == 0 {
		return fmt.Errorf("workflow-write-scope-empty: expected a nonempty path list")
	}
	for _, p := range s.Paths {
		if strings.TrimSpace(p) == "" || p != strings.TrimSpace(p) || strings.ContainsAny(p, "\r\n\x00") {
			return fmt.Errorf("workflow-write-scope: expected nonempty single-line paths without surrounding whitespace")
		}
		if path.Clean(p) == ".." || strings.HasPrefix(path.Clean(p), "../") {
			return fmt.Errorf("workflow-write-scope: parent traversal is not allowed in %q", p)
		}
	}
	return nil
}

// MarshalJSON encodes WriteScope as "inherit" or a string slice.
func (s WriteScope) MarshalJSON() ([]byte, error) {
	if s.Paths == nil {
		return []byte(`"inherit"`), nil
	}
	return json.Marshal(s.Paths)
}

// CheckSpec defines an orchestrator-driven [steps.check] verifier or reader.
type CheckSpec struct {
	Mode                    string          `json:"mode,omitempty"`
	Argv                    []string        `json:"argv,omitempty"`
	Seat                    string          `json:"seat,omitempty"`
	Access                  string          `json:"access,omitempty"`
	Prompt                  string          `json:"prompt,omitempty"`
	DescriptionFile         string          `json:"description_file,omitempty"`
	ResolvedDescriptionFile string          `json:"resolved_description_file,omitempty"`
	PromptMode              string          `json:"prompt_mode,omitempty"`
	PromptBytes             int             `json:"prompt_bytes,omitempty"`
	SandboxProbe            string          `json:"sandbox_probe,omitempty"`
	Timeout                 string          `json:"timeout,omitempty"`
	TimeoutDuration         time.Duration   `json:"-"`
	InfraRetryMax           int             `json:"infra_retry_max"`
	InfraBackoff            []string        `json:"infra_backoff,omitempty"`
	InfraBackoffDurations   []time.Duration `json:"-"`
	MalformedRetryMax       int             `json:"malformed_retry_max"`
	OnFindings              string          `json:"on_findings,omitempty"`
	OnStall                 string          `json:"on_stall,omitempty"`
}

// SeatFit declares the work and proof the stage is asking its seat to take.
type SeatFit struct {
	Version int      `json:"version"`
	Tools   []string `json:"tools"`
	Output  string   `json:"output"`
	Proof   []string `json:"proof"`
}

// Stage defines one node in the compiled workflow DAG.
type Stage struct {
	SeatFit                 *SeatFit            `json:"seat_fit,omitempty"`
	ID                      string              `json:"id"`
	Title                   string              `json:"title,omitempty"`
	Description             string              `json:"description,omitempty"`
	Prompt                  string              `json:"prompt,omitempty"`
	DescriptionFile         string              `json:"description_file,omitempty"`
	ResolvedDescriptionFile string              `json:"resolved_description_file,omitempty"`
	PromptMode              string              `json:"prompt_mode,omitempty"`
	PromptBytes             int                 `json:"prompt_bytes,omitempty"`
	Kind                    string              `json:"kind"`
	Seat                    string              `json:"seat,omitempty"`
	Access                  string              `json:"access,omitempty"`
	Ending                  string              `json:"ending,omitempty"`
	Role                    string              `json:"role,omitempty"`
	Scope                   string              `json:"scope,omitempty"`
	Checkpoint              bool                `json:"checkpoint,omitempty"`
	Needs                   []string            `json:"needs,omitempty"`
	Condition               string              `json:"condition,omitempty"`
	CommandRef              string              `json:"command_ref,omitempty"`
	Flags                   map[string]any      `json:"flags,omitempty"`
	Command                 []string            `json:"resolved_argv,omitempty"`
	Argv                    []string            `json:"argv,omitempty"`
	TimeoutMS               int                 `json:"timeout_ms,omitempty"`
	Skippable               bool                `json:"skippable,omitempty"`
	Precondition            *Precondition       `json:"precondition,omitempty"`
	WriteScope              WriteScope          `json:"write_scope,omitempty"`
	Workflow                string              `json:"workflow,omitempty"`
	Args                    map[string]any      `json:"args,omitempty"`
	Repeat                  string              `json:"repeat,omitempty"`
	Inputs                  map[string]string   `json:"inputs,omitempty"`
	OptionalInputs          map[string]bool     `json:"optional_inputs,omitempty"`
	Outputs                 map[string]string   `json:"outputs,omitempty"`
	MayReplace              map[string][]string `json:"may_replace,omitempty"`
	JudgeClasses            []string            `json:"judge_classes,omitempty"`
	Parent                  string              `json:"parent,omitempty"`
	CopiesOf                string              `json:"copies_of,omitempty"`
	Check                   *CheckSpec          `json:"check,omitempty"`
	Children                []string            `json:"children,omitempty"`
	RepairActorOrder        []string            `json:"repair_actor_order,omitempty"`
	SandboxProbe            string              `json:"sandbox_probe,omitempty"`
	OnFindings              string              `json:"on_findings,omitempty"`
	OnStall                 string              `json:"on_stall,omitempty"`
	CheckTimeout            string              `json:"check_timeout,omitempty"`
	CheckTimeoutDuration    time.Duration       `json:"-"`
	InfraRetryMax           *int                `json:"infra_retry_max,omitempty"`
	InfraBackoff            []string            `json:"infra_backoff,omitempty"`
	MalformedRetryMax       *int                `json:"malformed_retry_max,omitempty"`
}

// Edge defines a dependency and optional outcome/port wiring between stages.
type Edge struct {
	From           string   `json:"from_node" toml:"from_node"`
	To             string   `json:"to_node" toml:"to_node"`
	WhenOutcome    string   `json:"when_outcome,omitempty" toml:"when_outcome"`
	FromOutput     string   `json:"from_output,omitempty" toml:"from_output"`
	ToInput        string   `json:"to_input,omitempty" toml:"to_input"`
	RequiresPassed []string `json:"requires_passed,omitempty" toml:"requires_passed"`
}
