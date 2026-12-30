package workflow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
)

type jsonWorkflow struct {
	MaxParallel int                 `json:"max_parallel,omitempty"`
	Name        string              `json:"name"`
	Version     int                 `json:"version"`
	Stages      []jsonWorkflowStage `json:"stages"`
	Edges       []Edge              `json:"edges"`
	Exit        *Exit               `json:"exit,omitempty"`
	SHA256      string              `json:"sha256,omitempty"`
	Sources     map[string]string   `json:"sources,omitempty"`
	Args        map[string]Argument `json:"args,omitempty"`
	Inputs      map[string]string   `json:"inputs,omitempty"`
	Outputs     map[string]Port     `json:"outputs,omitempty"`
	Groups      map[string]Group    `json:"groups,omitempty"`
	Watch       *Watch              `json:"watch,omitempty"`
}

type jsonWorkflowStage struct {
	SeatFit      *SeatFit                   `json:"seat_fit,omitempty"`
	CopiesOf     string                     `json:"copies_of,omitempty"`
	MayReplace   map[string][]string        `json:"may_replace,omitempty"`
	ID           string                     `json:"id"`
	Parent       string                     `json:"parent,omitempty"`
	Args         map[string]any             `json:"args,omitempty"`
	Repeat       string                     `json:"repeat,omitempty"`
	Prompt       string                     `json:"prompt,omitempty"`
	WriteScope   WriteScope                 `json:"write_scope,omitempty"`
	Workflow     string                     `json:"workflow,omitempty"`
	Kind         string                     `json:"kind"`
	Seat         string                     `json:"seat"`
	Access       string                     `json:"access"`
	Ending       string                     `json:"ending,omitempty"`
	CommandRef   string                     `json:"command_ref,omitempty"`
	Flags        map[string]any             `json:"flags,omitempty"`
	Command      []string                   `json:"resolved_argv,omitempty"`
	TimeoutMS    int                        `json:"timeout_ms,omitempty"`
	Skippable    bool                       `json:"skippable,omitempty"`
	Precondition *Precondition              `json:"precondition,omitempty"`
	Inputs       map[string]json.RawMessage `json:"inputs,omitempty"`
	Outputs      map[string]string          `json:"outputs,omitempty"`
	JudgeClasses []string                   `json:"judge_classes,omitempty"`
}

type jsonStageInputSpec struct {
	Type     string `json:"type"`
	Optional bool   `json:"optional,omitempty"`
}

func decodeJSON(raw []byte, source, expectedRef string) (*Workflow, error) {
	if err := checkDuplicateJSONKeys(raw); err != nil {
		return nil, fmt.Errorf("workflow-json: %s: %w", source, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	var jw jsonWorkflow
	if err := dec.Decode(&jw); err != nil {
		rule := "workflow-json"
		if strings.Contains(err.Error(), "unknown field") {
			rule = "workflow-unknown-field"
		}
		return nil, fmt.Errorf("%s: %s: %w", rule, source, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("workflow-json: %s: trailing content", source)
	}
	if jw.Name == "" || jw.Version < 1 {
		return nil, fmt.Errorf("workflow-identity: %s: name and positive version required", source)
	}
	if expectedRef != "" {
		if !validWorkflowRef(expectedRef) || jw.Name+"@v"+strconv.Itoa(jw.Version) != expectedRef {
			return nil, fmt.Errorf("workflow-identity: %s: name and version must match %s", source, expectedRef)
		}
	}
	if jw.MaxParallel < 0 || jw.MaxParallel > 8 {
		return nil, fmt.Errorf("workflow-max-parallel: %s: expected 1 through 8, or omitted", source)
	}
	maxParallel := jw.MaxParallel
	if maxParallel == 0 {
		maxParallel = DefaultMaxParallel
	}
	if jw.Edges == nil {
		return nil, fmt.Errorf("workflow-edges: %s: edges must be a list", source)
	}
	if len(jw.Stages) == 0 {
		return nil, fmt.Errorf("workflow-empty-stages: %s: zero stages", source)
	}

	stages := make([]Stage, 0, len(jw.Stages))
	for _, js := range jw.Stages {
		st := Stage{
			CopiesOf:     js.CopiesOf,
			MayReplace:   js.MayReplace,
			ID:           js.ID,
			Parent:       js.Parent,
			Args:         js.Args,
			Repeat:       js.Repeat,
			Prompt:       js.Prompt,
			WriteScope:   js.WriteScope,
			SeatFit:      js.SeatFit,
			Workflow:     js.Workflow,
			Kind:         js.Kind,
			Seat:         js.Seat,
			Access:       js.Access,
			Ending:       js.Ending,
			CommandRef:   js.CommandRef,
			Flags:        js.Flags,
			Command:      js.Command,
			TimeoutMS:    js.TimeoutMS,
			Skippable:    js.Skippable,
			Precondition: js.Precondition,
			Outputs:      js.Outputs,
			JudgeClasses: js.JudgeClasses,
		}
		if js.Inputs != nil {
			st.Inputs = make(map[string]string, len(js.Inputs))
			for name, rawVal := range js.Inputs {
				trimmed := bytes.TrimSpace(rawVal)
				if len(trimmed) > 0 && trimmed[0] == '"' {
					var typ string
					if err := json.Unmarshal(trimmed, &typ); err != nil {
						return nil, fmt.Errorf("workflow-input: %s: %w", js.ID, err)
					}
					st.Inputs[name] = typ
					continue
				}
				if len(trimmed) > 0 && trimmed[0] == '{' {
					idDec := json.NewDecoder(bytes.NewReader(trimmed))
					idDec.DisallowUnknownFields()
					var spec jsonStageInputSpec
					if err := idDec.Decode(&spec); err != nil {
						return nil, fmt.Errorf("workflow-input: %s: %w", js.ID, err)
					}
					st.Inputs[name] = spec.Type
					if spec.Optional {
						if st.OptionalInputs == nil {
							st.OptionalInputs = map[string]bool{}
						}
						st.OptionalInputs[name] = true
					}
					continue
				}
				return nil, fmt.Errorf("workflow-input: %s: input %q must be a type string or object", js.ID, name)
			}
		}
		stages = append(stages, st)
	}

	wf := &Workflow{
		Name:        jw.Name,
		Version:     jw.Version,
		Format:      "json",
		MaxParallel: maxParallel,
		Watch:       jw.Watch,
		Args:        jw.Args,
		Inputs:      jw.Inputs,
		Outputs:     jw.Outputs,
		Exit:        jw.Exit,
		Groups:      jw.Groups,
		Defaults:    defaultDefaults(),
		Stages:      stages,
		Edges:       jw.Edges,
		Sources:     jw.Sources,
	}
	if err := validateCompiledWorkflow(wf); err != nil {
		return nil, err
	}
	return wf, nil
}

func checkDuplicateJSONKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return checkJSONValue(dec)
}

func checkJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			kTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := kTok.(string)
			if !ok {
				return fmt.Errorf("expected string key")
			}
			if seen[key] {
				return fmt.Errorf("duplicate key %q", key)
			}
			seen[key] = true
			if err := checkJSONValue(dec); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
	case '[':
		for dec.More() {
			if err := checkJSONValue(dec); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
	}
	return nil
}
