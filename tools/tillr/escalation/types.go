// Package escalation compiles, validates, and statically verifies declarative
// escalation/*.toml specifications against statemap .sm state machines and
// live handler registries.
package escalation

import (
	"slices"
	"time"
)

// HandlerKind is the closed set of executable-handler classes a hold can bind to.
type HandlerKind string

// Closed 7-value HandlerKind set (D-DEL4).
const (
	HandlerDrain    HandlerKind = "drain"
	HandlerWorker   HandlerKind = "worker"
	HandlerDesigner HandlerKind = "designer"
	HandlerWhale    HandlerKind = "whale"
	HandlerOwner    HandlerKind = "owner"
	HandlerHook     HandlerKind = "hook"
	HandlerHistory  HandlerKind = "history"
)

// HandlerKinds lists the closed 7-value HandlerKind spellings.
var HandlerKinds = []HandlerKind{
	HandlerDrain,
	HandlerWorker,
	HandlerDesigner,
	HandlerWhale,
	HandlerOwner,
	HandlerHook,
	HandlerHistory,
}

// IsValidHandlerKind reports whether k is in the closed 7-value HandlerKinds set.
func IsValidHandlerKind(k string) bool {
	return slices.Contains(HandlerKinds, HandlerKind(k))
}

// HandlerRetired is the required HandlerID for HandlerHistory.
const HandlerRetired = "retired"

// WhaleHandlerID is the required HandlerID for HandlerWhale.
const WhaleHandlerID = "rung:whale"

// WhaleBoundPromoteHandlerID is the required LoopHandlerRegistry binding when
// a ladder declares the "whale" rung or a hold uses HandlerWhale.
const WhaleBoundPromoteHandlerID = "drain:whaleBoundPromote"

// OwnerHandlerIDs is the closed rung:owner:* allowlist for HandlerOwner.
var OwnerHandlerIDs = []string{
	"rung:owner:question",
	"rung:owner:decision",
	"rung:owner:access",
	"rung:owner:parked",
}

// IsOwnerHandlerID reports whether id is in the closed OwnerHandlerIDs allowlist.
func IsOwnerHandlerID(id string) bool {
	return slices.Contains(OwnerHandlerIDs, id)
}

// Classes lists the closed valid hold Class spellings (matching holdrules.Classes).
var Classes = []string{
	"alarm",
	"needs you",
	"parked",
	"waits on work",
	"needs a cause",
	"ready",
	"moving",
	"waits on the loop",
}

// IsValidClass reports whether c is in the closed Classes set.
func IsValidClass(c string) bool {
	return slices.Contains(Classes, c)
}

// ReservedCoreHoldIDs lists the hold IDs owned exclusively by tillr core (D-DEL5).
// Domain packs are forbidden from redefining any of these IDs.
var ReservedCoreHoldIDs = []string{
	"backend-window",
	"backend-closed",
	"backend-missing",
	"obstacle-access",
	"obstacle-owner",
	"owner-only-owed",
	"not-due",
	"not-ready",
	"blocked",
	"capacity",
	"agent-limit",
	"backend-capped",
	"seat-capped",
	"work-capped",
	"ready",
	"workflow-invalid",
	"complete-item-fault",
	"item-definition-fault",
}

// IsReservedCoreHoldID reports whether id is reserved exclusively to tillr core.
func IsReservedCoreHoldID(id string) bool {
	return slices.Contains(ReservedCoreHoldIDs, id)
}

// Defaults applied during escalation compilation.
const (
	DefaultMaxAttempts = 3
	DefaultOnExhausted = "escalate:owner"
)

// DefaultBackoff is the default backoff schedule applied when [retry.<name>].backoff is omitted.
var DefaultBackoff = []string{"10s", "30s", "90s"}

// Spec represents one parsed escalation/*.toml file.
type Spec struct {
	Schema int                   `toml:"schema"`
	Domain string                `toml:"domain"`
	Ladder map[string]LadderSpec `toml:"ladder"`
	Retry  map[string]RetrySpec  `toml:"retry"`
	Holds  []HoldSpec            `toml:"holds"`
}

// LadderSpec holds one [ladder.<name>] entry.
type LadderSpec struct {
	Rungs         []string `toml:"rungs"`
	OptionalRungs []string `toml:"optional_rungs"`
	DirectToOwner []string `toml:"direct_to_owner"`
}

// RetrySpec holds one [retry.<name>] entry.
type RetrySpec struct {
	MaxAttempts *int     `toml:"max_attempts"`
	Backoff     []string `toml:"backoff"`
	OnExhausted string   `toml:"on_exhausted"`
}

// HoldSpec holds one [[holds]] entry.
type HoldSpec struct {
	ID          string `toml:"id"`
	MatchPrefix bool   `toml:"match_prefix"`
	Class       string `toml:"class"`
	Where       string `toml:"where"`
	Mover       string `toml:"mover"`
	HandlerKind string `toml:"handler_kind"`
	HandlerID   string `toml:"handler_id"`
	SMState     string `toml:"sm_state"`
	Timeout     string `toml:"timeout"`
	OnTimeout   string `toml:"on_timeout"`
}

// LoadedFile pairs a parsed Spec with its source file path and optional import binding.
type LoadedFile struct {
	File    string
	Binding string
	Spec    Spec
}

// Compiled is the validated, defaults-applied escalation configuration.
type Compiled struct {
	Ladders            map[string]CompiledLadder
	Retries            map[string]CompiledRetry
	Holds              []CompiledHold
	StateMachineChecks []StateMachineCheckResult
}

// CompiledLadder is a validated ladder with defaults applied.
type CompiledLadder struct {
	Name          string
	Rungs         []string
	OptionalRungs []string
	DirectToOwner []string
}

// CompiledRetry is a validated retry policy with defaults applied.
type CompiledRetry struct {
	Name             string
	MaxAttempts      int
	Backoff          []string
	BackoffDurations []time.Duration
	OnExhausted      string
}

// CompiledHold is a validated hold rule with defaults applied.
type CompiledHold struct {
	ID              string
	RawID           string
	Domain          string
	Binding         string
	MatchPrefix     bool
	Class           string
	Where           string
	Mover           string
	HandlerKind     HandlerKind
	HandlerID       string
	SMState         string
	Timeout         string
	TimeoutDuration time.Duration
	OnTimeout       string
	Source          string
}

// StateMachineCheckResult records one verified hold -> .sm state binding.
type StateMachineCheckResult struct {
	Target  string
	SMState string
	Handler string
	Status  string
}

// StateMachineState describes one state discovered from a compiled .sm topology.
type StateMachineState struct {
	Name     string
	Kind     string
	Terminal bool
}

// StateMachineEdge describes one directed edge discovered from a compiled .sm topology.
type StateMachineEdge struct {
	From string
	To   string
}

// VerifyConfig holds optional live registries and compiled statemap topology for
// static verification. Nil maps mean that verifier input was not supplied; a
// non-nil empty map is an explicitly empty live registry.
type VerifyConfig struct {
	LoopHandlers       map[string]bool
	SeatHandlers       map[string]bool
	HookHandlers       map[string]bool
	RegisteredHandlers map[string]bool
	KnownSMStates      map[string]bool
	SMStates           map[string]StateMachineState
	SMEdges            map[StateMachineEdge]bool
	RungSMStates       map[string]string
}

// Option configures escalation compilation and static verification.
type Option func(*VerifyConfig)

// WithLoopHandlers supplies live drain:* handler IDs (e.g. from LoopHandlerRegistry).
func WithLoopHandlers(ids ...string) Option {
	return func(c *VerifyConfig) {
		if c.LoopHandlers == nil {
			c.LoopHandlers = map[string]bool{}
		}
		for _, id := range ids {
			if id != "" {
				c.LoopHandlers[id] = true
			}
		}
	}
}

// WithSeatHandlers supplies live seat:* handler IDs (e.g. from SeatHandlerRegistry).
func WithSeatHandlers(ids ...string) Option {
	return func(c *VerifyConfig) {
		if c.SeatHandlers == nil {
			c.SeatHandlers = map[string]bool{}
		}
		for _, id := range ids {
			if id != "" {
				c.SeatHandlers[id] = true
			}
		}
	}
}

// WithLoopHandlerRegistry preserves false/nil entries so startup can reject an
// advertised registry ID that is not backed by a function.
func WithLoopHandlerRegistry(handlers map[string]bool) Option {
	return func(c *VerifyConfig) { c.LoopHandlers = cloneBoolMap(handlers) }
}

// WithSeatHandlerRegistry preserves false/nil entries for static binding.
func WithSeatHandlerRegistry(handlers map[string]bool) Option {
	return func(c *VerifyConfig) { c.SeatHandlers = cloneBoolMap(handlers) }
}

func cloneBoolMap(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

// WithHookHandlers supplies advertised hook:* handler IDs (from <hook-argv> describe).
func WithHookHandlers(ids ...string) Option {
	return func(c *VerifyConfig) {
		if c.HookHandlers == nil {
			c.HookHandlers = map[string]bool{}
		}
		for _, id := range ids {
			if id != "" {
				c.HookHandlers[id] = true
			}
		}
	}
}

// WithRegisteredHandlers supplies a unified set of live registered handler IDs.
func WithRegisteredHandlers(ids ...string) Option {
	return func(c *VerifyConfig) {
		if c.RegisteredHandlers == nil {
			c.RegisteredHandlers = map[string]bool{}
		}
		for _, id := range ids {
			if id != "" {
				c.RegisteredHandlers[id] = true
			}
		}
	}
}

// WithKnownSMStates supplies known .sm state names when full *spec.Machine ASTs are not provided.
func WithKnownSMStates(states ...string) Option {
	return func(c *VerifyConfig) {
		if c.KnownSMStates == nil {
			c.KnownSMStates = map[string]bool{}
		}
		for _, s := range states {
			if s != "" {
				c.KnownSMStates[s] = true
			}
		}
	}
}

// WithStateMachineStates supplies the state names, kinds, and terminality from
// compiled .sm machines. Supplying this option enables non-terminal wait checks.
func WithStateMachineStates(states ...StateMachineState) Option {
	return func(c *VerifyConfig) {
		if c.SMStates == nil {
			c.SMStates = map[string]StateMachineState{}
			c.KnownSMStates = map[string]bool{}
		}
		for _, state := range states {
			if state.Name == "" {
				continue
			}
			previous, exists := c.SMStates[state.Name]
			if !exists || previous.Terminal == state.Terminal {
				c.SMStates[state.Name] = state
			}
			c.KnownSMStates[state.Name] = true
		}
	}
}

// WithStateMachineEdges supplies directed edges from compiled .sm machines.
func WithStateMachineEdges(edges ...StateMachineEdge) Option {
	return func(c *VerifyConfig) {
		if c.SMEdges == nil {
			c.SMEdges = map[StateMachineEdge]bool{}
		}
		for _, edge := range edges {
			if edge.From != "" && edge.To != "" {
				c.SMEdges[edge] = true
			}
		}
	}
}

// WithRungStateBindings maps authority/seat rungs to the .sm states reached by
// their routing transition. It enables source-to-target timeout edge checks.
func WithRungStateBindings(bindings map[string]string) Option {
	return func(c *VerifyConfig) {
		if c.RungSMStates == nil {
			c.RungSMStates = map[string]string{}
		}
		for rung, state := range bindings {
			if rung != "" && state != "" {
				c.RungSMStates[rung] = state
			}
		}
	}
}

func buildVerifyConfig(opts []Option) *VerifyConfig {
	cfg := &VerifyConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	return cfg
}
