package spec

// StorageConfig declares SQLite persistence metadata for a storage-mode state machine.
type StorageConfig struct {
	Line             int
	Table            string
	IDColumn         string
	StateColumn      string
	GenerationColumn string
	RetryColumns     []string
	ErrorColumn      string
}

// Machine is the top-level AST for a parsed .sm transition-graph specification.
type Machine struct {
	File        string
	Line        int
	Name        string
	Package     string
	Storage     *StorageConfig
	Rationale   string
	Structs     []StructDef
	States      []State
	Events      []Event
	Errors      []ErrorClass
	Subsystems  []Subsystem
	Transitions []Transition
}

// ErrorClass declares a machine-scoped error and its escalation metadata.
type ErrorClass struct {
	Line         int
	Name         string
	NonRetryable bool
	Escalate     string
	Code         string
	Rationale    string
}

// StructDef is an optional standalone typed struct declared in the spec.
type StructDef struct {
	Line   int
	Name   string
	Fields []Field
}

// StateKind classifies whether a state is a normal, timed wait, or human wait state.
type StateKind string

const (
	StateNormal    StateKind = "normal"
	StateWait      StateKind = "wait"
	StateHumanWait StateKind = "human_wait"
)

// State declares a node in the transition graph.
type State struct {
	Line        int
	Name        string
	Initial     bool
	Terminal    bool
	Reclaimable bool
	Held        bool
	Locks       []string
	Kind        StateKind
	Owner       string
	Timeout     string
	Escalate    string
	Rationale   string
}

// Field is a typed Go struct field declared on an event payload or struct.
type Field struct {
	Line int
	Name string
	Type string
}

// Event declares a trigger with typed Input and Output payloads.
type Event struct {
	Line       int
	Name       string
	Input      []Field
	Output     []Field
	ErrorField string
	Rationale  string
}

// Subsystem groups related transitions with shared prose rationale.
type Subsystem struct {
	Line        int
	Name        string
	Rationale   string
	Transitions []Transition
}

// BoundedSpec declares a bounded retry counter and its exhaustion escalation target.
type BoundedSpec struct {
	Counter        string
	Max            int
	Escalate       string
	EscalateEffect string
}

// Transition declares a directed edge from one state to another on an event.
type Transition struct {
	Line      int
	Subsystem string
	From      string
	Event     string
	To        string
	Guard     string
	OnError   string
	Witness   string
	Bounded   *BoundedSpec
	Effect    string
	Actor     string
	Code      string
	Rationale string
}

// StateByName looks up a state declaration by name.
func (m *Machine) StateByName(name string) (*State, bool) {
	for i := range m.States {
		if m.States[i].Name == name {
			return &m.States[i], true
		}
	}
	return nil, false
}

// EventByName looks up an event declaration by name.
func (m *Machine) EventByName(name string) (*Event, bool) {
	for i := range m.Events {
		if m.Events[i].Name == name {
			return &m.Events[i], true
		}
	}
	return nil, false
}
