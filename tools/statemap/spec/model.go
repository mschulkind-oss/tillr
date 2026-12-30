package spec

import "strings"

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
	Actors      []ActorDecl
	Strict      bool
	Slots       []SlotDecl
}

// SlotDecl declares a machine-scoped child slot that this machine spawns and awaits.
type SlotDecl struct {
	Line     int
	Name     string
	Machine  string
	Entry    string
	Outcomes []string
	Deadline string
}

// SpawnSpec names the child machine, entry state and slot that a transition admits.
type SpawnSpec struct {
	Line    int
	Machine string
	Entry   string
	Slot    string
}

// AwaitSpec names the slot and the outcomes that an outcome edge observes.
type AwaitSpec struct {
	Line     int
	Slot     string
	Outcomes []string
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

// StateRole says what a state means for recovery. It is not the state's owner.
type StateRole string

const (
	RoleOperational   StateRole = "operational"
	RoleFault         StateRole = "fault"
	RoleOwnerDecision StateRole = "owner-decision"
	RoleIdle          StateRole = "idle"
	RoleProjection    StateRole = "projection"
	RoleStorageView   StateRole = "storage-view"
)

// ParseRole reports whether s names a known state role.
func ParseRole(s string) (StateRole, bool) {
	switch r := StateRole(s); r {
	case RoleOperational, RoleFault, RoleOwnerDecision, RoleIdle, RoleProjection, RoleStorageView:
		return r, true
	}
	return "", false
}

// Trigger says what makes a transition fire. It is not the event name.
type Trigger string

const (
	TriggerAutomatic   Trigger = "automatic"
	TriggerManual      Trigger = "manual"
	TriggerShutdown    Trigger = "shutdown"
	TriggerObservation Trigger = "observation"
)

// ParseTrigger reports whether s names a known transition trigger.
func ParseTrigger(s string) (Trigger, bool) {
	switch t := Trigger(s); t {
	case TriggerAutomatic, TriggerManual, TriggerShutdown, TriggerObservation:
		return t, true
	}
	return "", false
}

// Admission outcomes for the two transitions of one investigation admission.
const (
	AdmissionCommitted = "committed"
	AdmissionFailed    = "failed"
)

// ActorDecl maps an actor name, or a `prefix:*` pattern, to a trigger.
type ActorDecl struct {
	Line    int
	Name    string
	Trigger Trigger
}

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
	Awaits      string
	Role        StateRole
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
	Scope          string
}

// BoundScopeEpisode marks a bound that restart, polling, and re-entry do not reset.
const BoundScopeEpisode = "episode"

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
	Trigger   Trigger
	Admission string
	Spawns    *SpawnSpec
	Awaits    *AwaitSpec
	Code      string
	Rationale string
}

// TriggerOf returns the trigger that fires tr: its own trigger line when it has
// one, otherwise the mapping of its actor. An exact actor line wins over a
// `prefix:*` pattern. It returns "" when neither applies.
func (m *Machine) TriggerOf(tr Transition) Trigger {
	if tr.Trigger != "" {
		return tr.Trigger
	}
	if tr.Actor == "" {
		return ""
	}
	for _, a := range m.Actors {
		if a.Name == tr.Actor {
			return a.Trigger
		}
	}
	var best Trigger
	bestLen := -1
	for _, a := range m.Actors {
		prefix, wild := strings.CutSuffix(a.Name, "*")
		if wild && strings.HasPrefix(tr.Actor, prefix) && len(prefix) > bestLen {
			best, bestLen = a.Trigger, len(prefix)
		}
	}
	return best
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
