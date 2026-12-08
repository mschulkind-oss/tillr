package pack

// SchemaVersion is the supported pack.toml and packs.lock schema version.
const SchemaVersion = 1

// BuiltinScheme is the URI scheme for embedded built-in domain packs.
const BuiltinScheme = "builtin://"

// Manifest represents a pack.toml file.
type Manifest struct {
	Pack                Meta              `toml:"pack"`
	Imports             map[string]Import `toml:"imports"`
	Defaults            Defaults          `toml:"defaults"`
	Patches             Patches           `toml:"patches"`
	RequiresCredentials []string          `toml:"requires_credentials"`
}

// Meta holds the [pack] header in pack.toml.
type Meta struct {
	Name        string `toml:"name"`
	Schema      int    `toml:"schema"`
	Description string `toml:"description"`
}

// Import declares one [imports.<binding>] entry in pack.toml.
type Import struct {
	Source  string `toml:"source"`
	Version string `toml:"version"`
}

// Defaults holds [defaults] in pack.toml.
type Defaults struct {
	CheckTimeout      string   `toml:"check_timeout"`
	AppendFragments   []string `toml:"append_fragments"`
	InfraRetryMax     *int     `toml:"infra_retry_max"`
	MalformedRetryMax *int     `toml:"malformed_retry_max"`
}

// Patches holds [[patches.*]] overrides in pack.toml.
type Patches struct {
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

// Lockfile represents a packs.lock file.
type Lockfile struct {
	Schema  int         `toml:"schema"`
	Entries []LockEntry `toml:"entries"`
}

// LockEntry records one pinned transitive import in packs.lock.
type LockEntry struct {
	Binding     string `toml:"binding"`
	Source      string `toml:"source"`
	Subpath     string `toml:"subpath"`
	ResolvedSHA string `toml:"resolved_sha"`
	TreeSHA256  string `toml:"tree_sha256"`
}
