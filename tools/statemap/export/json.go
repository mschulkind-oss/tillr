package export

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr/tools/statemap/check"
	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

// JSONSchemaVersion is the current schema_version emitted by RenderJSON.
const JSONSchemaVersion = 1

// JSONMachine is the deterministic JSON AST representation of a .sm specification.
type JSONMachine struct {
	SchemaVersion int              `json:"schema_version"`
	Name          string           `json:"name"`
	Package       string           `json:"package,omitempty"`
	Storage       *JSONStorage     `json:"storage,omitempty"`
	Rationale     string           `json:"rationale,omitempty"`
	Structs       []JSONStruct     `json:"structs,omitempty"`
	States        []JSONState      `json:"states"`
	Events        []JSONEvent      `json:"events"`
	Subsystems    []JSONSubsystem  `json:"subsystems,omitempty"`
	Transitions   []JSONTransition `json:"transitions"`
	Actors        []JSONActor      `json:"actors,omitempty"`
}

// JSONActor maps an actor name, or a prefix:* family, to its trigger.
type JSONActor struct {
	Name    string `json:"name"`
	Trigger string `json:"trigger"`
}

// JSONStorage represents storage-mode persistence metadata.
type JSONStorage struct {
	Table            string `json:"table"`
	IDColumn         string `json:"id_column"`
	StateColumn      string `json:"state_column"`
	GenerationColumn string `json:"generation_column"`
}

// JSONStruct represents a standalone struct declared in the spec.
type JSONStruct struct {
	Name   string      `json:"name"`
	Fields []JSONField `json:"fields,omitempty"`
}

// JSONField represents a typed field on an event payload or standalone struct.
type JSONField struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// JSONState represents a declared state node.
type JSONState struct {
	Name        string `json:"name"`
	Initial     bool   `json:"initial,omitempty"`
	Terminal    bool   `json:"terminal,omitempty"`
	Reclaimable bool   `json:"reclaimable,omitempty"`
	Kind        string `json:"kind"`
	Role        string `json:"role,omitempty"`
	Owner       string `json:"owner,omitempty"`
	Timeout     string `json:"timeout,omitempty"`
	Escalate    string `json:"escalate,omitempty"`
	Rationale   string `json:"rationale,omitempty"`
}

// JSONEvent represents a declared event trigger and its typed payloads.
type JSONEvent struct {
	Name      string      `json:"name"`
	Input     []JSONField `json:"input,omitempty"`
	Output    []JSONField `json:"output,omitempty"`
	Rationale string      `json:"rationale,omitempty"`
}

// JSONSubsystem represents a named transition group.
type JSONSubsystem struct {
	Name      string `json:"name"`
	Rationale string `json:"rationale,omitempty"`
}

// JSONBounded represents a bounded self-loop retry counter and escalation target.
type JSONBounded struct {
	Counter  string `json:"counter"`
	Max      int    `json:"max"`
	Escalate string `json:"escalate"`
}

// JSONTransition represents a declared transition edge.
type JSONTransition struct {
	Subsystem string       `json:"subsystem,omitempty"`
	From      string       `json:"from"`
	Event     string       `json:"event"`
	To        string       `json:"to"`
	Guard     string       `json:"guard,omitempty"`
	Witness   string       `json:"witness,omitempty"`
	Bounded   *JSONBounded `json:"bounded,omitempty"`
	Effect    string       `json:"effect,omitempty"`
	Actor     string       `json:"actor,omitempty"`
	Trigger   string       `json:"trigger,omitempty"`
	Admission string       `json:"admission,omitempty"`
	Code      string       `json:"code,omitempty"`
	Rationale string       `json:"rationale,omitempty"`
}

// RenderJSON validates m and renders a deterministic, 2-space-indented JSON AST
// (schema_version 1) omitting source File and Line metadata.
func RenderJSON(m *spec.Machine) ([]byte, error) {
	res := check.Check(m)
	if !res.OK {
		var lines []string
		for _, d := range res.Diagnostics {
			lines = append(lines, d.String())
		}
		return nil, fmt.Errorf("cannot export invalid spec:\n%s", strings.Join(lines, "\n"))
	}

	doc := JSONMachine{
		SchemaVersion: JSONSchemaVersion,
		Name:          m.Name,
		Package:       m.Package,
		Rationale:     m.Rationale,
		States:        make([]JSONState, 0, len(m.States)),
		Events:        make([]JSONEvent, 0, len(m.Events)),
		Transitions:   make([]JSONTransition, 0, len(m.Transitions)),
	}

	if m.Storage != nil {
		doc.Storage = &JSONStorage{
			Table:            m.Storage.Table,
			IDColumn:         m.Storage.IDColumn,
			StateColumn:      m.Storage.StateColumn,
			GenerationColumn: m.Storage.GenerationColumn,
		}
	}

	if len(m.Structs) > 0 {
		doc.Structs = make([]JSONStruct, 0, len(m.Structs))
		for _, sd := range m.Structs {
			doc.Structs = append(doc.Structs, JSONStruct{
				Name:   sd.Name,
				Fields: toJSONFields(sd.Fields),
			})
		}
	}

	for _, a := range m.Actors {
		doc.Actors = append(doc.Actors, JSONActor{Name: a.Name, Trigger: string(a.Trigger)})
	}

	for _, st := range m.States {
		kind := string(st.Kind)
		if kind == "" {
			kind = string(spec.StateNormal)
		}
		doc.States = append(doc.States, JSONState{
			Name:        st.Name,
			Initial:     st.Initial,
			Terminal:    st.Terminal,
			Reclaimable: st.Reclaimable,
			Kind:        kind,
			Role:        string(st.Role),
			Owner:       st.Owner,
			Timeout:     st.Timeout,
			Escalate:    st.Escalate,
			Rationale:   st.Rationale,
		})
	}

	for _, ev := range m.Events {
		doc.Events = append(doc.Events, JSONEvent{
			Name:      ev.Name,
			Input:     toJSONFields(ev.Input),
			Output:    toJSONFields(ev.Output),
			Rationale: ev.Rationale,
		})
	}

	if len(m.Subsystems) > 0 {
		doc.Subsystems = make([]JSONSubsystem, 0, len(m.Subsystems))
		for _, sub := range m.Subsystems {
			doc.Subsystems = append(doc.Subsystems, JSONSubsystem{
				Name:      sub.Name,
				Rationale: sub.Rationale,
			})
		}
	}

	for _, tr := range m.Transitions {
		jt := JSONTransition{
			Subsystem: tr.Subsystem,
			From:      tr.From,
			Event:     tr.Event,
			To:        tr.To,
			Guard:     tr.Guard,
			Witness:   tr.Witness,
			Effect:    tr.Effect,
			Actor:     tr.Actor,
			Trigger:   string(m.TriggerOf(tr)),
			Admission: tr.Admission,
			Code:      tr.Code,
			Rationale: tr.Rationale,
		}
		if tr.Bounded != nil {
			jt.Bounded = &JSONBounded{
				Counter:  tr.Bounded.Counter,
				Max:      tr.Bounded.Max,
				Escalate: tr.Bounded.Escalate,
			}
		}
		doc.Transitions = append(doc.Transitions, jt)
	}

	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal json AST: %w", err)
	}
	return append(out, '\n'), nil
}

func toJSONFields(fields []spec.Field) []JSONField {
	if len(fields) == 0 {
		return nil
	}
	out := make([]JSONField, 0, len(fields))
	for _, f := range fields {
		out = append(out, JSONField{
			Name: f.Name,
			Type: f.Type,
		})
	}
	return out
}
