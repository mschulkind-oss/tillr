package workflow

import (
	"bytes"
	"fmt"
	"path"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

type tomlWorkflow struct {
	Workflow            string               `toml:"workflow"`
	Name                string               `toml:"name"`
	Version             int                  `toml:"version"`
	Extends             []string             `toml:"extends"`
	Checkpoint          *bool                `toml:"checkpoint"`
	MaxParallel         any                  `toml:"max_parallel"`
	Vars                map[string]tomlVar   `toml:"vars"`
	Precondition        *Precondition        `toml:"precondition"`
	Watch               *Watch               `toml:"watch"`
	Inputs              map[string]string    `toml:"inputs"`
	Outputs             map[string]Port      `toml:"outputs"`
	Exit                *Exit                `toml:"exit"`
	Scopes              map[string]tomlScope `toml:"scopes"`
	Defaults            *tomlDefaults        `toml:"defaults"`
	Steps               []tomlStep           `toml:"steps"`
	Edges               []Edge               `toml:"edges"`
	EscalateAfterRounds any                  `toml:"escalate_after_rounds"`
}

type tomlVar struct {
	Default  any    `toml:"default"`
	Required bool   `toml:"required"`
	Pattern  string `toml:"pattern"`
}

type tomlScope struct {
	OnFail string `toml:"on_fail"`
}

type tomlDefaults struct {
	CheckTimeout                    string   `toml:"check_timeout"`
	InfraRetryMax                   any      `toml:"infra_retry_max"`
	InfraBackoff                    []string `toml:"infra_backoff"`
	MalformedRetryMax               any      `toml:"malformed_retry_max"`
	DescriptionFileInlineLimitBytes any      `toml:"description_file_inline_limit_bytes"`
}

type tomlStep struct {
	ID                  string              `toml:"id"`
	Title               string              `toml:"title"`
	Description         string              `toml:"description"`
	Prompt              string              `toml:"prompt"`
	DescriptionFile     string              `toml:"description_file"`
	Kind                string              `toml:"kind"`
	Seat                string              `toml:"seat"`
	Access              string              `toml:"access"`
	Role                string              `toml:"role"`
	Scope               string              `toml:"scope"`
	Checkpoint          *bool               `toml:"checkpoint"`
	Needs               []string            `toml:"needs"`
	Condition           string              `toml:"condition"`
	CommandRef          string              `toml:"command_ref"`
	Flags               map[string]any      `toml:"flags"`
	Argv                []string            `toml:"argv"`
	TimeoutMS           any                 `toml:"timeout_ms"`
	Skippable           bool                `toml:"skippable"`
	Precondition        *Precondition       `toml:"precondition"`
	WriteScope          any                 `toml:"write_scope"`
	Workflow            string              `toml:"workflow"`
	Args                map[string]any      `toml:"args"`
	Repeat              string              `toml:"repeat"`
	Inputs              map[string]any      `toml:"inputs"`
	Outputs             map[string]string   `toml:"outputs"`
	MayReplace          map[string][]string `toml:"may_replace"`
	JudgeClasses        []string            `toml:"judge_classes"`
	Check               *tomlCheck          `toml:"check"`
	Children            []string            `toml:"children"`
	RepairActorOrder    []string            `toml:"repair_actor_order"`
	SandboxProbe        string              `toml:"sandbox_probe"`
	OnFindings          string              `toml:"on_findings"`
	OnStall             string              `toml:"on_stall"`
	CheckTimeout        string              `toml:"check_timeout"`
	InfraRetryMax       any                 `toml:"infra_retry_max"`
	InfraBackoff        []string            `toml:"infra_backoff"`
	MalformedRetryMax   any                 `toml:"malformed_retry_max"`
	Gate                any                 `toml:"gate"`
	EscalateAfterRounds any                 `toml:"escalate_after_rounds"`
}

type tomlCheck struct {
	Mode                string   `toml:"mode"`
	Argv                []string `toml:"argv"`
	Seat                string   `toml:"seat"`
	Access              string   `toml:"access"`
	Prompt              string   `toml:"prompt"`
	DescriptionFile     string   `toml:"description_file"`
	SandboxProbe        string   `toml:"sandbox_probe"`
	Timeout             string   `toml:"timeout"`
	InfraRetryMax       any      `toml:"infra_retry_max"`
	InfraBackoff        []string `toml:"infra_backoff"`
	MalformedRetryMax   any      `toml:"malformed_retry_max"`
	OnFindings          string   `toml:"on_findings"`
	OnStall             string   `toml:"on_stall"`
	EscalateAfterRounds any      `toml:"escalate_after_rounds"`
}

func decodeTOML(raw []byte, source string) (tomlWorkflow, error) {
	var doc tomlWorkflow
	dec := toml.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return tomlWorkflow{}, fmt.Errorf("workflow-toml: %s: %w", source, err)
	}
	if doc.Workflow != "" && doc.Name != "" && doc.Workflow != doc.Name {
		return tomlWorkflow{}, fmt.Errorf("workflow-identity: %s: workflow %q and name %q conflict", source, doc.Workflow, doc.Name)
	}
	if doc.Workflow == "" {
		doc.Workflow = doc.Name
	}
	if doc.EscalateAfterRounds != nil {
		return tomlWorkflow{}, fmt.Errorf("workflow-forbidden-knob: %s: escalate_after_rounds is forbidden (no worker round-count ceilings)", source)
	}
	if d := doc.Defaults; d != nil {
		if d.InfraRetryMax != nil || d.MalformedRetryMax != nil {
			return tomlWorkflow{}, fmt.Errorf("workflow-forbidden-knob: %s: [defaults] infra_retry_max and malformed_retry_max are forbidden (no attempt-count ceilings)", source)
		}
	}
	for i, s := range doc.Steps {
		if s.InfraRetryMax != nil || s.MalformedRetryMax != nil {
			return tomlWorkflow{}, fmt.Errorf("workflow-forbidden-knob: %s: step %q: infra_retry_max and malformed_retry_max are forbidden (no attempt-count ceilings)", source, s.ID)
		}
		if s.Check != nil && (s.Check.InfraRetryMax != nil || s.Check.MalformedRetryMax != nil) {
			return tomlWorkflow{}, fmt.Errorf("workflow-forbidden-knob: %s: step %q check: infra_retry_max and malformed_retry_max are forbidden (no attempt-count ceilings)", source, s.ID)
		}
		if s.EscalateAfterRounds != nil {
			return tomlWorkflow{}, fmt.Errorf("workflow-forbidden-knob: %s: step %q: escalate_after_rounds is forbidden (no worker round-count ceilings)", source, s.ID)
		}
		if s.Check != nil && s.Check.EscalateAfterRounds != nil {
			return tomlWorkflow{}, fmt.Errorf("workflow-forbidden-knob: %s: step %q check: escalate_after_rounds is forbidden (no worker round-count ceilings)", source, s.ID)
		}
		if s.Check != nil && s.Gate != nil {
			return tomlWorkflow{}, fmt.Errorf("workflow-step-conflict: %s: step %q cannot combine check and gate", source, s.ID)
		}
		if s.Gate != nil {
			return tomlWorkflow{}, fmt.Errorf("workflow-step-conflict: %s: step %q: gate is not supported on TOML steps", source, s.ID)
		}
		_ = i
	}
	return doc, nil
}

func formatScalarDefault(v any) (string, bool, error) {
	if v == nil {
		return "", false, nil
	}
	switch x := v.(type) {
	case string:
		return x, true, nil
	case int64:
		return fmt.Sprintf("%d", x), true, nil
	case int:
		return fmt.Sprintf("%d", x), true, nil
	case float64:
		return fmt.Sprintf("%g", x), true, nil
	case bool:
		if x {
			return "true", true, nil
		}
		return "false", true, nil
	default:
		return "", false, fmt.Errorf("var default must be a scalar (string, integer, float, or bool), got %T", v)
	}
}

func parseTOMLWriteScope(raw any, stepID string) (WriteScope, error) {
	if raw == nil {
		return WriteScope{}, nil
	}
	ws := WriteScope{Explicit: true}
	switch v := raw.(type) {
	case string:
		if v == "inherit" {
			return ws, nil
		}
		return WriteScope{}, fmt.Errorf("workflow-write-scope: %s: expected \"inherit\" or a list of paths, got %q", stepID, v)
	case []any:
		if len(v) == 0 {
			return WriteScope{}, fmt.Errorf("workflow-write-scope-empty: %s: write_scope must not be empty", stepID)
		}
		paths := make([]string, 0, len(v))
		for _, elem := range v {
			s, ok := elem.(string)
			if !ok {
				return WriteScope{}, fmt.Errorf("workflow-write-scope: %s: write_scope entries must be strings", stepID)
			}
			if strings.TrimSpace(s) == "" || s != strings.TrimSpace(s) || strings.ContainsAny(s, "\r\n\x00") {
				return WriteScope{}, fmt.Errorf("workflow-write-scope: %s: expected nonempty single-line paths without surrounding whitespace", stepID)
			}
			if path.Clean(s) == ".." || strings.HasPrefix(path.Clean(s), "../") {
				return WriteScope{}, fmt.Errorf("workflow-write-scope: %s: parent traversal is not allowed in %q", stepID, s)
			}
			paths = append(paths, s)
		}
		ws.Paths = paths
		return ws, nil
	case []string:
		if len(v) == 0 {
			return WriteScope{}, fmt.Errorf("workflow-write-scope-empty: %s: write_scope must not be empty", stepID)
		}
		ws.Paths = append([]string(nil), v...)
		return ws, nil
	default:
		return WriteScope{}, fmt.Errorf("workflow-write-scope: %s: expected \"inherit\" or a list of paths", stepID)
	}
}
