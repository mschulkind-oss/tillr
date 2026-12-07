package domainpolicy

// RecordVersion is the wire/snapshot schema version emitted by Snapshot().
const RecordVersion = 1

// BuiltinScheme is the URI scheme for embedded default packs.
const BuiltinScheme = "builtin://"

// PackManifest represents a pack.toml file.
type PackManifest struct {
	Pack                PackMeta              `toml:"pack"`
	Imports             map[string]PackImport `toml:"imports"`
	Defaults            PackDefaults          `toml:"defaults"`
	Patches             PackPatches           `toml:"patches"`
	RequiresCredentials []string              `toml:"requires_credentials"`
}

// PackMeta holds the [pack] header in pack.toml.
type PackMeta struct {
	Name        string `toml:"name"`
	Schema      int    `toml:"schema"`
	Description string `toml:"description"`
}

// PackImport declares one [imports.<binding>] entry in pack.toml.
type PackImport struct {
	Source  string `toml:"source"`
	Version string `toml:"version"`
}

// PackDefaults holds [defaults] in pack.toml.
type PackDefaults struct {
	CheckTimeout      string   `toml:"check_timeout"`
	AppendFragments   []string `toml:"append_fragments"`
	InfraRetryMax     *int     `toml:"infra_retry_max"`
	MalformedRetryMax *int     `toml:"malformed_retry_max"`
}

// PackPatches holds [[patches.*]] overrides in pack.toml.
type PackPatches struct {
	Loop       []LoopPatch       `toml:"loop"`
	Escalation []EscalationPatch `toml:"escalation"`
	Check      []CheckPatch      `toml:"check"`
}

// LoopPatch overrides fields on an imported loop.
type LoopPatch struct {
	Target          string            `toml:"target"`
	Seat            string            `toml:"seat"`
	CheckTimeout    string            `toml:"check_timeout"`
	InfraRetryMax   *int              `toml:"infra_retry_max"`
	DescriptionFile string            `toml:"description_file"`
	Vars            map[string]string `toml:"vars"`
}

// EscalationPatch overrides fields on an imported escalation ladder.
type EscalationPatch struct {
	Target        string   `toml:"target"`
	Timeout       string   `toml:"timeout"`
	OnTimeout     string   `toml:"on_timeout"`
	OptionalRungs []string `toml:"optional_rungs"`
}

// CheckPatch adjusts or disables an imported check.
type CheckPatch struct {
	Target  string `toml:"target"`
	Enabled *bool  `toml:"enabled"`
	Timeout string `toml:"timeout"`
}

// PackLock represents a packs.lock file.
type PackLock struct {
	Schema  int             `toml:"schema"`
	Entries []PackLockEntry `toml:"entries"`
}

// PackLockEntry records one pinned transitive import in packs.lock.
type PackLockEntry struct {
	Binding     string `toml:"binding"`
	Source      string `toml:"source"`
	Subpath     string `toml:"subpath"`
	ResolvedSHA string `toml:"resolved_sha"`
	TreeSHA256  string `toml:"tree_sha256"`
}

// LoopSpec represents one loops/*.toml file.
type LoopSpec struct {
	Workflow string             `toml:"workflow"`
	Version  int                `toml:"version"`
	Extends  string             `toml:"extends"`
	Vars     map[string]VarSpec `toml:"vars"`
	Watch    *LoopWatchSpec     `toml:"watch"`
	Steps    []LoopStep         `toml:"steps"`
}

// VarSpec declares one [vars.<name>] entry in a loop file.
type VarSpec struct {
	Default     string `toml:"default"`
	Description string `toml:"description"`
}

// LoopWatchSpec holds [watch] in a loop file.
type LoopWatchSpec struct {
	OscillationPairs []OscillationPair `toml:"oscillation_pairs"`
}

// OscillationPair declares one oscillation detector pair.
type OscillationPair struct {
	A         string `toml:"a"`
	B         string `toml:"b"`
	Threshold int    `toml:"threshold"`
	Hint      string `toml:"hint"`
}

// LoopStep declares one [[steps]] entry in a loop file.
type LoopStep struct {
	ID                string         `toml:"id"`
	Kind              string         `toml:"kind"`
	Seat              string         `toml:"seat"`
	Access            string         `toml:"access"`
	Condition         string         `toml:"condition"`
	DescriptionFile   string         `toml:"description_file"`
	Description       string         `toml:"description"`
	Children          []string       `toml:"children"`
	RepairActorOrder  []string       `toml:"repair_actor_order"`
	SandboxProbe      string         `toml:"sandbox_probe"`
	OnFindings        string         `toml:"on_findings"`
	OnStall           string         `toml:"on_stall"`
	InfraRetryMax     *int           `toml:"infra_retry_max"`
	MalformedRetryMax *int           `toml:"malformed_retry_max"`
	CheckTimeout      string         `toml:"check_timeout"`
	Gate              string         `toml:"gate"`
	AppendFragments   []string       `toml:"append_fragments"`
	Check             *StepCheckSpec `toml:"check"`
}

// StepCheckSpec holds [steps.check] on a loop step.
type StepCheckSpec struct {
	Mode          string   `toml:"mode"`
	Argv          []string `toml:"argv"`
	Timeout       string   `toml:"timeout"`
	InfraRetryMax *int     `toml:"infra_retry_max"`
	OnFindings    string   `toml:"on_findings"`
	OnStall       string   `toml:"on_stall"`
}

// EscalationSpec represents one escalation/*.toml file.
type EscalationSpec struct {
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
	MaxAttempts int      `toml:"max_attempts"`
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

// Snapshot is the deterministic record_version: 1 JSON output of an EffectivePolicy.
type Snapshot struct {
	RecordVersion      int                 `json:"record_version"`
	PackGraph          PackGraph           `json:"pack_graph"`
	Loops              []CompiledLoop      `json:"loops"`
	EscalationHandlers []EscalationHandler `json:"escalation_handlers"`
	StateMachineChecks []StateMachineCheck `json:"state_machine_checks"`
}

// PackGraph describes the resolved pack hierarchy.
type PackGraph struct {
	Root    string     `json:"root"`
	Schema  int        `json:"schema"`
	Origin  string     `json:"origin"`
	Source  string     `json:"source"`
	Imports []PackEdge `json:"imports"`
	Packs   []PackNode `json:"packs"`
}

// PackEdge represents a resolved [imports.<binding>] edge.
type PackEdge struct {
	Binding     string `json:"binding"`
	Source      string `json:"source"`
	Version     string `json:"version,omitempty"`
	ResolvedSHA string `json:"resolved_sha,omitempty"`
}

// PackNode describes one pack in the resolved graph.
type PackNode struct {
	Name        string `json:"name"`
	Schema      int    `json:"schema"`
	Origin      string `json:"origin"`
	Source      string `json:"source"`
	Description string `json:"description,omitempty"`
}

// CompiledLoop is a compiled, validated review/iteration loop in EffectivePolicy.
type CompiledLoop struct {
	ID       string         `json:"id"`
	Binding  string         `json:"binding,omitempty"`
	Workflow string         `json:"workflow"`
	Version  int            `json:"version"`
	Extends  string         `json:"extends,omitempty"`
	Source   string         `json:"source"`
	Steps    []CompiledStep `json:"steps"`
}

// CompiledStep is one step in a CompiledLoop.
type CompiledStep struct {
	ID              string   `json:"id"`
	Kind            string   `json:"kind"`
	Seat            string   `json:"seat,omitempty"`
	Access          string   `json:"access,omitempty"`
	Condition       string   `json:"condition,omitempty"`
	DescriptionFile string   `json:"description_file,omitempty"`
	Children        []string `json:"children,omitempty"`
	OnFindings      string   `json:"on_findings,omitempty"`
	OnStall         string   `json:"on_stall,omitempty"`
	CheckTimeout    string   `json:"check_timeout,omitempty"`
}

// EscalationHandler is a bound escalation hold handler in EffectivePolicy.
type EscalationHandler struct {
	ID          string `json:"id"`
	Domain      string `json:"domain"`
	Binding     string `json:"binding,omitempty"`
	MatchPrefix bool   `json:"match_prefix,omitempty"`
	Class       string `json:"class"`
	Where       string `json:"where"`
	Mover       string `json:"mover"`
	HandlerKind string `json:"handler_kind"`
	HandlerID   string `json:"handler_id"`
	SMState     string `json:"sm_state"`
	Timeout     string `json:"timeout,omitempty"`
	OnTimeout   string `json:"on_timeout,omitempty"`
	Source      string `json:"source"`
}

// StateMachineCheck records one .sm cross-check result.
type StateMachineCheck struct {
	Target  string `json:"target"`
	SMState string `json:"sm_state"`
	Handler string `json:"handler_id,omitempty"`
	Status  string `json:"status"`
	Detail  string `json:"detail,omitempty"`
}
