// Package settings reads the repository's .tillr.toml. It is shared by startup and
// validation-only callers; neither caller has a second set of parsing rules.
// Architecture and invariants: docs/reference/tillr-restart.md
package settings

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"
)

// DefaultTrunkBranch is the default branch name when [trunk] branch is unset.
const DefaultTrunkBranch = "main"

// DefaultChecksDir is the default check-declarations directory when [gate] checks_dir is unset.
const DefaultChecksDir = "tools/gate/checks"

// DefaultWorktreeDiskBudgetPerAgentBytes is the default worktree+scratch disk budget per
// running agent (4 GiB, D-VO10).
const DefaultWorktreeDiskBudgetPerAgentBytes int64 = 4 * 1024 * 1024 * 1024

// DefaultWorktreeCountMultiplier is the default worktree count bound multiplier against
// the running-agent limit (2x, D-VO10).
const DefaultWorktreeCountMultiplier = 2

// Default CI watcher target settings (D-CI2).
const (
	DefaultCIPollIntervalSeconds      int64 = 30
	DefaultCIProbeTimeoutSeconds      int64 = 30
	DefaultCIRegistrationGraceSeconds int64 = 120
	DefaultCIRunTimeoutSeconds        int64 = 3600
	DefaultCIMaxInFlight              int64 = 8
	DefaultCIMaxLogBytes              int64 = 2 * 1024 * 1024
)

// CI configures optional hosted CI observation targets (D-CI2).
type CI struct {
	Targets []CITarget
}

// Enabled reports whether at least one [[ci.target]] is configured.
func (c CI) Enabled() bool {
	return len(c.Targets) > 0
}

// CITarget configures one hosted CI target (for example trunk or an owned fork).
type CITarget struct {
	Name                     string
	PublishedRef             string
	GitDir                   string
	DeliveryRef              string
	Command                  []string
	LogCommand               []string
	PollIntervalSeconds      int64
	ProbeTimeoutSeconds      int64
	RegistrationGraceSeconds int64
	RunTimeoutSeconds        int64
	MaxInFlight              int64
	MaxLogBytes              int64
	AlertOnNoRun             bool
	AlertOnTipCancelled      bool
	RepairPriority           string
}

// EffectiveRepairPriority returns the configured repair priority ("express" or
// "ordinary") for hosted-CI repair requests targeting t, defaulting to "express"
// on trunk and "ordinary" on other targets (OQ-CI3 Option C).
func (t CITarget) EffectiveRepairPriority() string {
	if t.RepairPriority != "" {
		return t.RepairPriority
	}
	if t.Name == "trunk" {
		return "express"
	}
	return "ordinary"
}

// DefaultWorktreeDedupMinBytes is the default minimum tracked file size (1 MiB)
// for worktree deduplication when [worktrees] dedup_mode is enabled and
// dedup_min_bytes is unset.
const DefaultWorktreeDedupMinBytes int64 = 1024 * 1024

// Worktree dedup modes for [worktrees] dedup_mode.
const (
	WorktreeDedupOff      = "off"
	WorktreeDedupAuto     = "auto"
	WorktreeDedupHardlink = "hardlink"
	WorktreeDedupReflink  = "reflink"
)

// Worktrees configures worktree count, disk bounds (D-VO10), and opt-in
// large-file deduplication and sparse-checkout exclusions.
type Worktrees struct {
	DiskBudgetBytes  int64
	DiskBudgetSet    bool
	MaxCount         int64
	MaxCountSet      bool
	DedupMode        string
	DedupModeSet     bool
	DedupMinBytes    int64
	DedupMinBytesSet bool
	DedupPatterns    []string
	SparseExclude    []string
}

// EffectiveDedupMode returns the configured dedup mode or WorktreeDedupOff.
func (w Worktrees) EffectiveDedupMode() string {
	if w.DedupModeSet && w.DedupMode != "" {
		return w.DedupMode
	}
	return WorktreeDedupOff
}

// EffectiveDedupMinBytes returns the configured dedup minimum file size or
// DefaultWorktreeDedupMinBytes.
func (w Worktrees) EffectiveDedupMinBytes() int64 {
	if w.DedupMinBytesSet {
		return w.DedupMinBytes
	}
	return DefaultWorktreeDedupMinBytes
}

// DedupEnabled reports whether worktree file deduplication is enabled.
func (w Worktrees) DedupEnabled() bool {
	m := w.EffectiveDedupMode()
	return m != "" && m != WorktreeDedupOff
}

// EffectiveDiskBudgetBytes returns the configured disk budget or
// runningAgentLimit * DefaultWorktreeDiskBudgetPerAgentBytes.
func (w Worktrees) EffectiveDiskBudgetBytes(runningAgentLimit int) int64 {
	if w.DiskBudgetSet {
		return w.DiskBudgetBytes
	}
	if runningAgentLimit <= 0 {
		return 0
	}
	return int64(runningAgentLimit) * DefaultWorktreeDiskBudgetPerAgentBytes
}

// EffectiveMaxCount returns the configured worktree count bound or
// runningAgentLimit * DefaultWorktreeCountMultiplier.
func (w Worktrees) EffectiveMaxCount(runningAgentLimit int) int {
	if w.MaxCountSet {
		return int(w.MaxCount)
	}
	if runningAgentLimit <= 0 {
		return 0
	}
	return runningAgentLimit * DefaultWorktreeCountMultiplier
}

// Gate names the repository's check-declarations directory.
type Gate struct {
	ChecksDir string
	// DisabledTests is the repository-relative path of the tracked disabled-test list.
	DisabledTests string
	Set           bool
}

// Trunk names the branch where landings go.
type Trunk struct {
	Branch string
	Set    bool
}

// Intake names the tracked words directory and the paths an idea may change.
type Intake struct {
	Dir   string
	Paths []string
}

// Brief names a repository-specific brief template that overrides the installed default.
type Brief struct {
	Template string
}

// Drain configures defaults for tillr-drain loop.
type Drain struct {
	ExitWhenDrained        bool
	ExitWhenDrainedSet     bool
	Store                  string
	StoreSet               bool
	MaxAgents              int64
	MaxAgentsSet           bool
	WorktreeCount          int64
	WorktreeCountSet       bool
	WorktreeDiskBudget     int64
	WorktreeDiskBudgetSet  bool
	MaxConcurrentTriage    int64
	MaxConcurrentTriageSet bool
	LaneRoot               string
	LaneRootSet            bool
	BackoffBase            string
	BackoffBaseSet         bool
	FallbackPoll           string
	FallbackPollSet        bool
	NoNotify               bool
	NoNotifySet            bool
	Policy                 string
	PolicySet              bool
	Profile                string
	ProfileSet             bool
	Profiles               []string
	ProfilesSet            bool
	RunBin                 string
	RunBinSet              bool
	ItemBin                string
	ItemBinSet             bool
	BriefTemplate          string
	BriefTemplateSet       bool
	Gate                   string
	GateSet                bool
	Land                   string
	LandSet                bool
	Verdict                string
	VerdictSet             bool
	Replay                 string
	ReplaySet              bool
	HeavyGate              string
	HeavyGateSet           bool
	Rolling                string
	RollingSet             bool
	FixerGate              string
	FixerGateSet           bool
	QuestionsCmd           string
	QuestionsCmdSet        bool
	QuestionsIndex         string
	QuestionsIndexSet      bool
}

const (
	BreakerTillrBugEscalateWhale = "escalate-whale"
	BreakerTillrBugFileItem      = "file-item"
)

// Settings holds optional post-landing actions and review intake. Empty command
// and push.what "none" disable actions; empty remote/ref mean the trunk's
// configured upstream. A nil Comments disables automatic review intake.
type Settings struct {
	ContextDAG           bool
	BreakerTillrBugRoute string
	root                 string
	Trunk                Trunk
	Brief                Brief
	Gate                 Gate
	Drain                Drain
	Sync                 Sync
	Scope                Scope
	Tools                map[string]ToolProfile
	Intake               Intake
	Lanes                Lanes
	Worktrees            Worktrees
	Roll                 Roll
	Push                 Push
	Comments             *Comments
	Prose                Prose
	// WorkflowDefaults maps seats to workflow references; the drain validates files.
	WorkflowDefaults map[string]string
	// Charter optionally declares a repository-selected charter and workflow directory.
	CharterName         string
	CharterPath         string
	CharterWorkflowsDir string
	CandidateSize       CandidateSizeLimits
	Preservation        Preservation
	Review              Review
	Mechanic            MechanicSettings
	OutsideWork         OutsideWorkSettings
	WorkingMethods      WorkingMethods
	CI                  CI
	Tickets             Tickets
	Origin              Origin
	Conditions          map[string]Condition
	Hooks               Hooks
	Pool                Pool
	Storage             Storage
	Logging             Logging
	Land                Land
}

// Logging configures optional tillr structured logging.
type Logging struct {
	Levels       string
	MaxBytes     int64
	SegmentBytes int64
}

// Pool configures per-item lane worktree reuse: selective clean exclusions,
// lockfile-hash-gated dependency sync, and shared dependency links ([pool] in .tillr.toml).
type Pool struct {
	PreservePaths []string
	Lockfiles     []string
	DepsSyncCmd   []string
	SharedDeps    []SharedDependency
}

// SharedDependency reuses one ignored directory from the main checkout in lane worktrees.
// It is linked only when every lockfile is present and byte-identical in both checkouts.
type SharedDependency struct {
	Path      string
	Lockfiles []string
}

// DefaultPool returns the safe defaults used when [pool] is absent.
func DefaultPool() Pool {
	return Pool{}
}

// DefaultHookTimeoutSeconds is the default per-command timeout when [hooks] timeout_seconds is unset.
const DefaultHookTimeoutSeconds int64 = 30

// Hooks configures optional item lifecycle shell hooks ([hooks] in .tillr.toml).
// Commands are executed via `sh -c` after the corresponding state transition.
type Hooks struct {
	OnLand         []string
	OnClose        []string
	OnBlocked      []string
	TimeoutSeconds int64
}

// DefaultHooks returns the defaults used when [hooks] is absent.
func DefaultHooks() Hooks {
	return Hooks{TimeoutSeconds: DefaultHookTimeoutSeconds}
}

// Enabled reports whether at least one lifecycle hook command is configured.
func (h Hooks) Enabled() bool {
	return len(h.OnLand) > 0 || len(h.OnClose) > 0 || len(h.OnBlocked) > 0
}

// Timeout returns the configured per-command timeout duration, defaulting to
// DefaultHookTimeoutSeconds when TimeoutSeconds <= 0.
func (h Hooks) Timeout() time.Duration {
	if h.TimeoutSeconds <= 0 {
		return time.Duration(DefaultHookTimeoutSeconds) * time.Second
	}
	return time.Duration(h.TimeoutSeconds) * time.Second
}

// Default and minimum settings for repository-declared condition probes ([conditions."<key>"], D-OC4).
const (
	DefaultConditionInterval = 60 * time.Second
	MinConditionInterval     = 10 * time.Second
	DefaultConditionTimeout  = 10 * time.Second
)

// Condition configures an optional repository-declared shell-less probe for an outside
// condition ([conditions."<key>"], D-OC4).
type Condition struct {
	Key      string
	Label    string
	Probe    []string
	Interval time.Duration
	Timeout  time.Duration
}

// Default external ticket bridge settings (D-ETB1).
const (
	DefaultTicketBridgeMode                             = "bidirectional"
	DefaultTicketBridgePollIntervalSeconds        int64 = 60
	DefaultTicketBridgeTimeoutSeconds             int64 = 30
	DefaultTicketBridgeWatchHeartbeatSeconds      int64 = 60
	DefaultTicketBridgeWatchSilenceTimeoutSeconds int64 = 180
	DefaultTicketBridgeMaxOutboxAttempts          int64 = 10
	DefaultTicketBridgeDefaultDoor                      = "idea"
)

// Tickets configures external ticket bridges and execution-routing policy.
type Tickets struct {
	Bridges []TicketBridge
	Routes  []TicketRoute
}

// TicketRoute maps one ticket kind, passed trust/origin classification, and active
// drain modes to a repository-authorized execution level.
type TicketRoute struct {
	Kind       string
	Trust      string
	Origin     string
	DrainModes []string
	Execution  string
}

// Enabled reports whether at least one [[tickets.bridge]] is configured.
func (t Tickets) Enabled() bool {
	return len(t.Bridges) > 0
}

// TicketBridge configures one external ticket bridge entry in .tillr.toml (D-ETB1).
type TicketBridge struct {
	Name                       string
	Adapter                    []string
	Mode                       string
	Actor                      string
	EnvRefs                    []string
	PollIntervalSeconds        int64
	TimeoutSeconds             int64
	WatchHeartbeatSeconds      int64
	WatchSilenceTimeoutSeconds int64
	MaxOutboxAttempts          int64
	DefaultDoor                string
	SyncInProgress             bool
	AllowOutboundProjects      []string
	AcceptedKinds              []string
	Config                     map[string]any
}

// DefaultOutsideWorkMaxBlockChainDepth is the default max_block_chain_depth when
// [outside_work] max_block_chain_depth is unset.
const DefaultOutsideWorkMaxBlockChainDepth int64 = 3

// OutsideWorkSettings configures worker outside-work filing limits and self-block
// chain depth bounds ([outside_work] in .tillr.toml).
type OutsideWorkSettings struct {
	MaxBlockChainDepth    int64
	MaxBlockChainDepthSet bool
}

// DefaultOutsideWorkSettings returns the defaults used when [outside_work] is absent.
func DefaultOutsideWorkSettings() OutsideWorkSettings {
	return OutsideWorkSettings{
		MaxBlockChainDepth: DefaultOutsideWorkMaxBlockChainDepth,
	}
}

// Working-method defaults and the values [working_methods] accepts
// (docs/reference/tillr-working-methods.md, D-WM1, OQ-WM1..OQ-WM3).
const (
	DefaultWorkingMethodsFile = "config/tillr/working-methods.md"

	BriefScopeAll          = "all"
	BriefScopeSameParent   = "same-parent"
	BriefScopeObstacleOnly = "obstacle-only"

	WorkingMethodCandidate = "candidate"
	WorkingMethodActive    = "active"
	WorkingMethodSuspect   = "suspect"
)

// WorkingMethods configures run-found working methods ([working_methods] in .tillr.toml).
type WorkingMethods struct {
	// File is the tracked Markdown file, repository-relative.
	File string
	// BriefScope is "all", "same-parent" or "obstacle-only".
	BriefScope string
	// WorkerActivation is the state a landed worker's method enters: "candidate" or "active".
	WorkerActivation string
	// FailureDemotion is the state an unpromoted method takes after an informed run still
	// hits OBSTACLE: tooling: "candidate" or "suspect".
	FailureDemotion string
}

// DefaultWorkingMethods returns the values used when [working_methods] or a key is absent.
func DefaultWorkingMethods() WorkingMethods {
	return WorkingMethods{
		File:             DefaultWorkingMethodsFile,
		BriefScope:       BriefScopeAll,
		WorkerActivation: WorkingMethodActive,
		FailureDemotion:  WorkingMethodSuspect,
	}
}

// MechanicSettings are the fixed escalation thresholds read from the trusted root
// .tillr.toml [mechanic] table (owner ruling R-MC1). They are never read from a candidate.
type MechanicSettings struct {
	NonConvergingRefusals int64
	DistinctFailingCauses int64
	UnprovedTrunkLandings int64
	MechanicRefusalLimit  int64
	MaxConcurrent         int64
}

// DefaultMechanicSettings returns the thresholds used when [mechanic] is absent.
func DefaultMechanicSettings() MechanicSettings {
	return MechanicSettings{NonConvergingRefusals: 5, DistinctFailingCauses: 4, UnprovedTrunkLandings: 10, MechanicRefusalLimit: 3, MaxConcurrent: 1}
}

// ChecksDir returns the configured check-declarations directory, or DefaultChecksDir when unset.
func (s Settings) ChecksDir() string {
	if s.Gate.ChecksDir == "" {
		return DefaultChecksDir
	}
	return s.Gate.ChecksDir
}

// DefaultDisabledTests is the disabled-test list path when [gate] disabled_tests is unset.
const DefaultDisabledTests = "tillr-disabled-tests.json"

// DisabledTestsPath returns the configured disabled-test list path, or DefaultDisabledTests when unset.
func (s Settings) DisabledTestsPath() string {
	if s.Gate.DisabledTests == "" {
		return DefaultDisabledTests
	}
	return s.Gate.DisabledTests
}

// TrunkBranch returns the configured landing branch, or DefaultTrunkBranch when unset.
func (s Settings) TrunkBranch() string {
	if s.Trunk.Branch == "" {
		return DefaultTrunkBranch
	}
	return s.Trunk.Branch
}

// TrunkRef returns the full branch reference for the configured landing branch.
func (s Settings) TrunkRef() string {
	return "refs/heads/" + s.TrunkBranch()
}

// DefaultDesignDirs is the default design-directory list when [sync] design_dirs is unset.
var DefaultDesignDirs = []string{"docs/design/"}

// Sync selects the roadmaps and their direct links read at each loop sync.
// Empty Roadmaps leaves sync unrestricted; the sync command validates paths.
// DesignDirs selects directories whose unstaged Markdown files route as designs;
// when DesignDirsSet is false, EffectiveDesignDirs returns DefaultDesignDirs.
type Sync struct {
	Roadmaps      []string
	RoadmapsSet   bool
	DesignDirs    []string
	DesignDirsSet bool
}

// EffectiveDesignDirs returns the configured design directories, or DefaultDesignDirs
// when [sync] design_dirs is unset.
func (s Sync) EffectiveDesignDirs() []string {
	if s.DesignDirsSet {
		return s.DesignDirs
	}
	return append([]string(nil), DefaultDesignDirs...)
}

func normalizeDesignDir(raw string) string {
	d := strings.TrimSpace(filepath.ToSlash(raw))
	if d == "" {
		return ""
	}
	d = filepath.ToSlash(filepath.Clean(d))
	if d == "." || d == "/" {
		return ""
	}
	return strings.TrimSuffix(d, "/") + "/"
}

// Prose enables automatic rewrite items; its zero value leaves findings advisory.
type Prose struct{ Rewrite bool }

// CandidateSizeLimits are the advisory thresholds shown with a refused candidate.
type CandidateSizeLimits struct {
	FileLimit      int64
	AddedLineLimit int64
}

// DefaultCandidateSizeLimits returns the thresholds used without overrides.
func DefaultCandidateSizeLimits() CandidateSizeLimits {
	return CandidateSizeLimits{FileLimit: 27, AddedLineLimit: 1200}
}

// Preservation bounds the non-ignored untracked files a lane save stages ([preservation]
// in .tillr.toml). A save whose untracked files pass any bound stages only tracked edits.
type Preservation struct {
	MaxUntrackedFiles      int64
	MaxUntrackedFileBytes  int64
	MaxUntrackedTotalBytes int64
}

// DefaultPreservation returns the bounds used without overrides: 256 files, 2 MiB for
// one file and 16 MiB in all.
func DefaultPreservation() Preservation {
	return Preservation{MaxUntrackedFiles: 256, MaxUntrackedFileBytes: 2 << 20, MaxUntrackedTotalBytes: 16 << 20}
}

// Lanes configures lanes reserved for owner-facing work and repository-declared shared
// paths that lane workers may not write (D-SIP1).
type Lanes struct {
	Express        int64
	ExpressSet     bool
	ProtectedPaths []string
	Env            map[string]string
	// WholeSuiteTestCeiling is the most tests one unnarrowed go test may run without a
	// whole-suite grant (0 means unset: the shim's default applies).
	WholeSuiteTestCeiling int64
	// WholeSuiteModules are repository-relative Go modules exempt from the go/whole-suite guard.
	WholeSuiteModules []string
}

// EffectivePaths returns configured comment paths, defaulting to ["docs/design"]
// in a document-fed landing store when none were configured.
func (c *Comments) EffectivePaths(documentFedGitLanding bool) []string {
	if c == nil {
		return nil
	}
	if len(c.Paths) > 0 {
		return c.Paths
	}
	if documentFedGitLanding {
		return []string{"docs/design"}
	}
	return nil
}

// Comments configures automatic review intake. Seconds and hours are wall-clock units;
// CompactOverTokens counts conversation tokens, and MaxRunning counts desk runs
// (0 means unset, defaulting to ordinary_lanes).
type Comments struct {
	VantageURL        string
	Repo              string
	Paths             []string
	QuietSeconds      int64
	PollSeconds       int64
	MaxRunning        int64
	CompactOverTokens int64
	RefreshHours      int64
}

// Roll names the paths and command for a post-landing build and the restart wait bound.
type Roll struct {
	Paths               []string
	Command             string
	PauseTimeoutSeconds int64
}

// Push modes: what the loop pushes, and so when. "none" pushes nothing; "after-land"
// (and existing "tip") pushes the trunk tip after each
// landing; "after-post-gate" pushes the green pointer's commit after a heavy post-gate
// run passes, so the remote never receives a commit the proof has not passed.
const (
	PushNone          = "none"
	PushTip           = "tip"
	PushAfterLand     = "after-land"
	PushAfterPostGate = "after-post-gate"
)

// Push names what to push and where. What is one of PushNone, PushAfterLand,
// PushAfterPostGate, and PushTip.
type Push struct {
	What   string
	Remote string
	Ref    string
	// HoldWhileDisabled holds the push of the proved commit while its disabled-test
	// list names any test. Off by default.
	HoldWhileDisabled bool
}

// Read loads only <root>/.tillr.toml. Missing files use the documented defaults;
// unreadable or malformed files refuse rather than silently disabling actions.
func Read(root string) (Settings, error) {
	return read(root, "")
}

// ReadWithoutLanding rejects explicitly configured trunk/roll/push keys, even empty
// strings and false flags, for the named definition that finishes without landing.
func ReadWithoutLanding(root, definitionName string) (Settings, error) {
	return read(root, definitionName)
}

func read(root, nonLandingDefinition string) (Settings, error) {
	s := Settings{
		BreakerTillrBugRoute: BreakerTillrBugEscalateWhale,
		Trunk:                Trunk{Branch: DefaultTrunkBranch},
		Roll:                 Roll{PauseTimeoutSeconds: 120},
		Push:                 Push{What: PushNone},
		CandidateSize:        DefaultCandidateSizeLimits(),
		Preservation:         DefaultPreservation(),
		Mechanic:             DefaultMechanicSettings(),
		OutsideWork:          DefaultOutsideWorkSettings(),
		WorkingMethods:       DefaultWorkingMethods(),
		Hooks:                DefaultHooks(),
		Pool:                 DefaultPool(),
		Storage:              DefaultStorage(),
	}
	path := filepath.Join(root, ".tillr.toml")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		localPath := filepath.Join(root, ".tillr", "local.toml")
		if _, localErr := os.Stat(localPath); localErr == nil {
			s.root = root
		}
		return s, nil
	}
	if err != nil {
		return Settings{}, fmt.Errorf("%s: expected a readable settings file: %w", path, err)
	}
	if _, localErr := os.Stat(filepath.Join(root, ".tillr", "local.toml")); localErr == nil {
		s.root = root
	}
	var tables map[string]any
	if err := toml.Unmarshal(raw, &tables); err != nil {
		return Settings{}, fmt.Errorf("%s: expected valid TOML: %w", path, err)
	}
	refuse := func(key, expected string) error { return fmt.Errorf("%s: %s: expected %s", path, key, expected) }
	refuseValue := func(key string, val any, expected string) error {
		if str, ok := val.(string); ok {
			return fmt.Errorf("%s: %s=%q: expected %s", path, key, str, expected)
		}
		return fmt.Errorf("%s: %s=%v: expected %s", path, key, val, expected)
	}
	if nonLandingDefinition != "" {
		var incompatible []string
		for _, table := range []string{"trunk", "roll", "push"} {
			if values, ok := tables[table].(map[string]any); ok {
				for _, key := range keys(values) {
					incompatible = append(incompatible, table+"."+key)
				}
			}
		}
		if len(incompatible) != 0 {
			return Settings{}, fmt.Errorf("%s: definition %q does not complete on landing: remove settings %s", path, nonLandingDefinition, strings.Join(incompatible, ", "))
		}
	}
	commentsPathsSet := false
	for _, table := range keys(tables) {
		if table == "breaker_tillr_bug_route" {
			route, ok := tables[table].(string)
			if !ok || (route != BreakerTillrBugEscalateWhale && route != BreakerTillrBugFileItem) {
				return Settings{}, refuseValue(table, tables[table], `"escalate-whale" or "file-item"`)
			}
			s.BreakerTillrBugRoute = route
			continue
		}
		if table == "context_dag" {
			enabled, ok := tables[table].(bool)
			if !ok {
				return Settings{}, refuse(table, "a boolean")
			}
			s.ContextDAG = enabled
			continue
		}
		if table != "trunk" && table != "brief" && table != "gate" && table != "drain" && table != "roll" && table != "push" && table != "comments" && table != "workflows" && table != "charter" && table != "prose" && table != "intake" && table != "lanes" && table != "worktrees" && table != "sync" && table != "candidate_size" && table != "preservation" && table != "review" && table != "mechanic" && table != "outside_work" && table != "working_methods" && table != "ci" && table != "tickets" && table != "origin" && table != "conditions" && table != "hooks" && table != "pool" && table != "scope" && table != "tools" && table != "storage" && table != "logging" && table != "land" {
			return Settings{}, refuse(table, "a known table (trunk, brief, gate, drain, roll, push, comments, workflows, charter, prose, intake, lanes, worktrees, sync, scope, tools, candidate_size, preservation, review, mechanic, outside_work, working_methods, ci, tickets, origin, conditions, hooks, pool, storage or land)")
		}
		if table == "charter" {
			if str, ok := tables[table].(string); ok {
				str = strings.TrimSpace(str)
				if str == "" {
					return Settings{}, refuse(table, "a charter name or repository-relative charter path")
				}
				if strings.Contains(str, "/") || strings.Contains(str, "\\") || filepath.Ext(str) != "" {
					s.CharterPath = str
				} else {
					s.CharterName = str
				}
				continue
			}
		}
		values, ok := tables[table].(map[string]any)
		if !ok {
			return Settings{}, refuse(table, "a table")
		}
		if table == "worktrees" {
			wtCfg, err := parseWorktrees(path, values)
			if err != nil {
				return Settings{}, err
			}
			s.Worktrees = wtCfg
			continue
		}
		if table == "scope" {
			scopeCfg, err := parseScopeTable(path, values)
			if err != nil {
				return Settings{}, err
			}
			s.Scope = scopeCfg
			continue
		}
		if table == "tools" {
			toolsCfg, err := parseToolProfiles(path, values)
			if err != nil {
				return Settings{}, err
			}
			s.Tools = toolsCfg
			continue
		}
		if table == "pool" {
			poolCfg, err := parsePool(path, values)
			if err != nil {
				return Settings{}, err
			}
			s.Pool = poolCfg
			continue
		}
		if table == "storage" {
			storageCfg, err := parseStorage(path, values)
			if err != nil {
				return Settings{}, err
			}
			s.Storage = storageCfg
			continue
		}
		if table == "logging" {
			for _, key := range keys(values) {
				value := values[key]
				switch key {
				case "levels":
					v, ok := value.(string)
					if !ok {
						return Settings{}, refuse("logging.levels", "a string")
					}
					s.Logging.Levels = v
				case "max_bytes", "segment_bytes":
					v, ok := value.(int64)
					if !ok || v <= 0 {
						return Settings{}, refuse("logging."+key, "a positive integer")
					}
					if key == "max_bytes" {
						s.Logging.MaxBytes = v
					} else {
						s.Logging.SegmentBytes = v
					}
				default:
					return Settings{}, refuse("logging."+key, "a known logging setting")
				}
			}
			continue
		}
		if table == "land" {
			landCfg, err := parseLand(path, values)
			if err != nil {
				return Settings{}, err
			}
			s.Land = landCfg
			continue
		}
		if table == "hooks" {
			hooksCfg, err := parseHooks(path, values)
			if err != nil {
				return Settings{}, err
			}
			s.Hooks = hooksCfg
			continue
		}
		if table == "ci" {
			ciCfg, err := parseCI(path, values)
			if err != nil {
				return Settings{}, err
			}
			s.CI = ciCfg
			continue
		}
		if table == "tickets" {
			ticketsCfg, err := parseTickets(path, values)
			if err != nil {
				return Settings{}, err
			}
			s.Tickets = ticketsCfg
			continue
		}
		if table == "origin" {
			originCfg, err := parseOrigin(path, values)
			if err != nil {
				return Settings{}, err
			}
			s.Origin = originCfg
			continue
		}
		if table == "conditions" {
			conds, err := parseConditions(path, values)
			if err != nil {
				return Settings{}, err
			}
			s.Conditions = conds
			continue
		}
		if table == "comments" {
			s.Comments = &Comments{QuietSeconds: 60, PollSeconds: 15, CompactOverTokens: 40000}
		}
		for _, key := range keys(values) {
			value := values[key]
			full := table + "." + key
			switch full {
			case "charter.name", "charter.path", "charter.definition", "charter.workflows", "charter.workflows_dir":
				str, ok := value.(string)
				if !ok || strings.TrimSpace(str) == "" {
					return Settings{}, refuse(full, "a nonempty string")
				}
				switch key {
				case "name":
					s.CharterName = str
				case "path", "definition":
					s.CharterPath = str
				case "workflows", "workflows_dir":
					s.CharterWorkflowsDir = str
				}
			case "working_methods.file":
				str, ok := value.(string)
				if !ok || !validRepoFilePath(str) {
					return Settings{}, refuse(full, "a clean repository-relative file path")
				}
				s.WorkingMethods.File = str
			case "working_methods.brief_scope":
				str, ok := value.(string)
				if !ok || (str != BriefScopeAll && str != BriefScopeSameParent && str != BriefScopeObstacleOnly) {
					return Settings{}, refuseValue(full, value, `"all", "same-parent" or "obstacle-only"`)
				}
				s.WorkingMethods.BriefScope = str
			case "working_methods.worker_activation":
				str, ok := value.(string)
				if !ok || (str != WorkingMethodCandidate && str != WorkingMethodActive) {
					return Settings{}, refuseValue(full, value, `"candidate" or "active"`)
				}
				s.WorkingMethods.WorkerActivation = str
			case "working_methods.failure_demotion":
				str, ok := value.(string)
				if !ok || (str != WorkingMethodCandidate && str != WorkingMethodSuspect) {
					return Settings{}, refuseValue(full, value, `"candidate" or "suspect"`)
				}
				s.WorkingMethods.FailureDemotion = str
			case "outside_work.max_block_chain_depth":
				n, ok := value.(int64)
				if !ok || n < 1 {
					return Settings{}, refuseValue(full, value, "a positive integer")
				}
				s.OutsideWork.MaxBlockChainDepth = n
				s.OutsideWork.MaxBlockChainDepthSet = true
			case "lanes.express":
				n, ok := value.(int64)
				if !ok || n < 0 {
					return Settings{}, refuse(full, "a nonnegative integer")
				}
				s.Lanes.Express = n
				s.Lanes.ExpressSet = true
			case "lanes.protected_paths":
				paths, err := parseLaneProtectedPaths(path, value)
				if err != nil {
					return Settings{}, err
				}
				s.Lanes.ProtectedPaths = paths
			case "lanes.whole_suite_test_ceiling":
				n, ok := value.(int64)
				if !ok || n < 1 {
					return Settings{}, refuse(full, "a positive integer")
				}
				s.Lanes.WholeSuiteTestCeiling = n
			case "lanes.whole_suite_modules":
				mods, err := parseWholeSuiteModules(path, value)
				if err != nil {
					return Settings{}, err
				}
				s.Lanes.WholeSuiteModules = mods
			case "lanes.env":
				env, err := parseLaneEnv(path, value)
				if err != nil {
					return Settings{}, err
				}
				s.Lanes.Env = env
			case "candidate_size.file_limit", "candidate_size.added_line_limit":
				n, ok := value.(int64)
				if !ok || n < 0 {
					return Settings{}, refuse(full, "a nonnegative integer")
				}
				if key == "file_limit" {
					s.CandidateSize.FileLimit = n
				} else {
					s.CandidateSize.AddedLineLimit = n
				}
			case "preservation.max_untracked_files", "preservation.max_untracked_file_bytes", "preservation.max_untracked_total_bytes":
				n, ok := value.(int64)
				if !ok || n <= 0 {
					return Settings{}, refuse(full, "a positive integer")
				}
				switch key {
				case "max_untracked_files":
					s.Preservation.MaxUntrackedFiles = n
				case "max_untracked_file_bytes":
					s.Preservation.MaxUntrackedFileBytes = n
				default:
					s.Preservation.MaxUntrackedTotalBytes = n
				}
			case "mechanic.non_converging_refusals", "mechanic.distinct_failing_causes", "mechanic.unproved_trunk_landings", "mechanic.mechanic_refusal_limit", "mechanic.max_concurrent":
				n, ok := value.(int64)
				min, expected := int64(1), "an integer >= 1"
				if key == "distinct_failing_causes" {
					min, expected = 2, "an integer >= 2"
				}
				if !ok || n < min {
					return Settings{}, refuseValue(full, value, expected)
				}
				switch key {
				case "non_converging_refusals":
					s.Mechanic.NonConvergingRefusals = n
				case "distinct_failing_causes":
					s.Mechanic.DistinctFailingCauses = n
				case "unproved_trunk_landings":
					s.Mechanic.UnprovedTrunkLandings = n
				case "mechanic_refusal_limit":
					s.Mechanic.MechanicRefusalLimit = n
				default:
					s.Mechanic.MaxConcurrent = n
				}
			case "review.in_scope", "review.out_of_scope":
				patterns, ok := scopePatterns(value)
				if !ok {
					return Settings{}, refuseValue(full, value, "an array of clean repository-relative path globs or prefixes (no absolute paths, \"..\", .git or malformed globs)")
				}
				if key == "in_scope" {
					s.Review.InScope = patterns
				} else {
					s.Review.OutOfScope = patterns
				}
			case "review.compliance_dir":
				str, ok := value.(string)
				if !ok {
					return Settings{}, refuseValue(full, value, "a clean repository-relative subdirectory path outside .git")
				}
				clean, ok := cleanChecksDir(str)
				if !ok {
					return Settings{}, refuseValue(full, value, "a clean repository-relative subdirectory path outside .git")
				}
				s.Review.ComplianceDir = clean
			case "workflows.default":
				defaults, ok := value.(map[string]any)
				if !ok {
					return Settings{}, refuse(full, "a table from seats to workflow strings")
				}
				s.WorkflowDefaults = map[string]string{}
				for _, seat := range keys(defaults) {
					key := full + "." + seat
					if strings.TrimSpace(seat) == "" {
						return Settings{}, refuse(key, "a nonempty seat name")
					}
					ref, ok := defaults[seat].(string)
					if !ok || strings.TrimSpace(ref) == "" {
						return Settings{}, refuse(key, "a nonempty string")
					}
					s.WorkflowDefaults[seat] = ref
				}
			case "trunk.branch":
				str, ok := value.(string)
				if !ok || !validTrunkBranch(str) {
					return Settings{}, refuse(full, "a valid short branch name (for example \"main\" or \"dev\", without \"refs/heads/\")")
				}
				s.Trunk.Branch = str
				s.Trunk.Set = true
			case "brief.template":
				str, ok := value.(string)
				if !ok || !validRepoFilePath(str) {
					return Settings{}, refuse(full, "a clean repository-relative file path")
				}
				s.Brief.Template = str
			case "gate.checks_dir":
				str, ok := value.(string)
				if !ok {
					return Settings{}, refuse(full, "a clean repository-relative subdirectory path outside .git")
				}
				clean, ok := cleanChecksDir(str)
				if !ok {
					return Settings{}, refuse(full, "a clean repository-relative subdirectory path outside .git")
				}
				s.Gate.ChecksDir = clean
				s.Gate.Set = true
			case "gate.disabled_tests":
				str, ok := value.(string)
				if !ok || !validRepoFilePath(str) {
					return Settings{}, refuse(full, "a clean repository-relative file path outside .git")
				}
				s.Gate.DisabledTests = str
				s.Gate.Set = true
			case "roll.command", "push.remote", "push.ref", "comments.vantage_url", "comments.repo", "intake.dir":
				str, ok := value.(string)
				if !ok {
					return Settings{}, refuse(full, "a string")
				}
				switch full {
				case "intake.dir":
					s.Intake.Dir = str
				case "roll.command":
					s.Roll.Command = str
				case "push.remote":
					s.Push.Remote = str
				case "push.ref":
					s.Push.Ref = str
				case "comments.vantage_url":
					s.Comments.VantageURL = str
				case "comments.repo":
					s.Comments.Repo = str
				}
			case "roll.paths", "comments.paths", "intake.paths", "sync.roadmaps", "sync.design_dirs":
				list, ok := value.([]any)
				if !ok {
					return Settings{}, refuse(full, "an array of strings")
				}
				paths := make([]string, len(list))
				for i, entry := range list {
					str, ok := entry.(string)
					if !ok {
						return Settings{}, refuse(full, "an array of strings")
					}
					paths[i] = str
				}
				if table == "sync" && key == "roadmaps" {
					s.Sync.Roadmaps = paths
					s.Sync.RoadmapsSet = true
				} else if table == "sync" && key == "design_dirs" {
					normalized := make([]string, 0, len(paths))
					for _, p := range paths {
						if d := normalizeDesignDir(p); d != "" {
							normalized = append(normalized, d)
						}
					}
					s.Sync.DesignDirs = normalized
					s.Sync.DesignDirsSet = true
				} else if table == "sync" {
					s.Sync.Roadmaps = paths
					s.Sync.RoadmapsSet = true
				} else if table == "intake" {
					s.Intake.Paths = paths
				} else if table == "comments" {
					s.Comments.Paths = paths
					commentsPathsSet = true
				} else {
					s.Roll.Paths = paths
				}
			case "comments.quiet_seconds", "comments.poll_seconds", "comments.max_running", "comments.compact_over_tokens", "comments.refresh_hours":
				n, ok := value.(int64)
				if !ok || n < 0 || (key != "refresh_hours" && n == 0) {
					return Settings{}, refuse(full, "a positive integer (refresh_hours may be zero)")
				}
				switch key {
				case "quiet_seconds":
					s.Comments.QuietSeconds = n
				case "poll_seconds":
					s.Comments.PollSeconds = n
				case "max_running":
					s.Comments.MaxRunning = n
				case "compact_over_tokens":
					s.Comments.CompactOverTokens = n
				case "refresh_hours":
					s.Comments.RefreshHours = n
				}
			case "roll.pause_timeout_seconds":
				seconds, ok := value.(int64)
				if !ok || seconds <= 0 {
					return Settings{}, refuse(full, "a positive integer number of seconds")
				}
				s.Roll.PauseTimeoutSeconds = seconds
			case "prose.rewrite":
				flag, ok := value.(bool)
				if !ok {
					return Settings{}, refuse(full, "a boolean")
				}
				s.Prose.Rewrite = flag
			case "drain.exit_when_drained":
				flag, ok := value.(bool)
				if !ok {
					return Settings{}, refuseValue(full, value, "a boolean")
				}
				s.Drain.ExitWhenDrained = flag
				s.Drain.ExitWhenDrainedSet = true
			case "drain.no_notify":
				flag, ok := value.(bool)
				if !ok {
					return Settings{}, refuseValue(full, value, "a boolean")
				}
				s.Drain.NoNotify = flag
				s.Drain.NoNotifySet = true
			case "drain.max_agents":
				n, ok := value.(int64)
				if !ok || n < 0 {
					return Settings{}, refuseValue(full, value, "a nonnegative integer")
				}
				s.Drain.MaxAgents = n
				s.Drain.MaxAgentsSet = true
			case "drain.worktree_count":
				n, ok := value.(int64)
				if !ok || n < 0 {
					return Settings{}, refuseValue(full, value, "a nonnegative integer")
				}
				s.Drain.WorktreeCount = n
				s.Drain.WorktreeCountSet = true
			case "drain.worktree_disk_budget":
				n, ok := value.(int64)
				if !ok || n < 0 {
					return Settings{}, refuseValue(full, value, "a nonnegative integer")
				}
				s.Drain.WorktreeDiskBudget = n
				s.Drain.WorktreeDiskBudgetSet = true
			case "drain.max_concurrent_triage":
				n, ok := value.(int64)
				if !ok || n < 0 {
					return Settings{}, refuseValue(full, value, "a nonnegative integer")
				}
				s.Drain.MaxConcurrentTriage = n
				s.Drain.MaxConcurrentTriageSet = true
			case "drain.store":
				str, ok := value.(string)
				if !ok || !validRepoFilePath(str) {
					return Settings{}, refuseValue(full, value, "a clean repository-relative file path")
				}
				s.Drain.Store = str
				s.Drain.StoreSet = true
			case "drain.lane_root":
				str, ok := value.(string)
				if !ok {
					return Settings{}, refuseValue(full, value, "a clean repository-relative subdirectory path outside .git")
				}
				clean, ok := cleanChecksDir(str)
				if !ok {
					return Settings{}, refuseValue(full, value, "a clean repository-relative subdirectory path outside .git")
				}
				s.Drain.LaneRoot = clean
				s.Drain.LaneRootSet = true
			case "drain.backoff_base":
				str, ok := value.(string)
				if !ok {
					return Settings{}, refuseValue(full, value, "a nonnegative duration string (for example \"1s\")")
				}
				d, err := time.ParseDuration(str)
				if err != nil || d < 0 {
					return Settings{}, refuseValue(full, value, "a nonnegative duration string (for example \"1s\")")
				}
				s.Drain.BackoffBase = str
				s.Drain.BackoffBaseSet = true
			case "drain.fallback_poll":
				str, ok := value.(string)
				if !ok {
					return Settings{}, refuseValue(full, value, "a nonnegative duration string (for example \"10s\")")
				}
				d, err := time.ParseDuration(str)
				if err != nil || d < 0 {
					return Settings{}, refuseValue(full, value, "a nonnegative duration string (for example \"10s\")")
				}
				s.Drain.FallbackPoll = str
				s.Drain.FallbackPollSet = true
			case "drain.policy":
				str, ok := value.(string)
				if !ok || !validRepoFilePath(str) {
					return Settings{}, refuseValue(full, value, "a clean repository-relative file path")
				}
				s.Drain.Policy = str
				s.Drain.PolicySet = true
			case "drain.profile":
				str, ok := value.(string)
				if !ok || !ValidProfileName(str) {
					return Settings{}, refuseValue(full, value, "a valid profile name matching [a-z0-9][a-z0-9_-]*")
				}
				s.Drain.Profile = str
				s.Drain.ProfileSet = true
			case "drain.profiles":
				list, ok := value.([]any)
				if !ok || len(list) == 0 {
					return Settings{}, refuseValue(full, value, "a nonempty array of distinct valid profile names matching [a-z0-9][a-z0-9_-]*")
				}
				profiles := make([]string, len(list))
				seen := make(map[string]bool, len(list))
				for i, item := range list {
					str, ok := item.(string)
					if !ok || !ValidProfileName(str) {
						return Settings{}, refuseValue(full, value, "a nonempty array of distinct valid profile names matching [a-z0-9][a-z0-9_-]*")
					}
					if seen[str] {
						return Settings{}, fmt.Errorf("%s: %s: duplicate profile name %q", path, full, str)
					}
					seen[str] = true
					profiles[i] = str
				}
				s.Drain.Profiles = profiles
				s.Drain.ProfilesSet = true
			case "drain.run_bin":
				str, ok := value.(string)
				if !ok || strings.TrimSpace(str) == "" {
					return Settings{}, refuseValue(full, value, "a nonempty string")
				}
				s.Drain.RunBin = str
				s.Drain.RunBinSet = true
			case "drain.item_bin":
				str, ok := value.(string)
				if !ok || strings.TrimSpace(str) == "" {
					return Settings{}, refuseValue(full, value, "a nonempty string")
				}
				s.Drain.ItemBin = str
				s.Drain.ItemBinSet = true
			case "drain.brief_template":
				str, ok := value.(string)
				if !ok || !validRepoFilePath(str) {
					return Settings{}, refuseValue(full, value, "a clean repository-relative file path")
				}
				s.Drain.BriefTemplate = str
				s.Drain.BriefTemplateSet = true
			case "drain.gate":
				str, ok := value.(string)
				if !ok {
					return Settings{}, refuseValue(full, value, "a string")
				}
				s.Drain.Gate = str
				s.Drain.GateSet = true
			case "drain.land":
				str, ok := value.(string)
				if !ok {
					return Settings{}, refuseValue(full, value, "a string")
				}
				s.Drain.Land = str
				s.Drain.LandSet = true
			case "drain.verdict":
				str, ok := value.(string)
				if !ok {
					return Settings{}, refuseValue(full, value, "a string")
				}
				s.Drain.Verdict = str
				s.Drain.VerdictSet = true
			case "drain.replay":
				str, ok := value.(string)
				if !ok {
					return Settings{}, refuseValue(full, value, "a string")
				}
				s.Drain.Replay = str
				s.Drain.ReplaySet = true
			case "drain.heavy_gate":
				str, ok := value.(string)
				if !ok || strings.TrimSpace(str) == "" {
					return Settings{}, refuseValue(full, value, "a nonempty string")
				}
				s.Drain.HeavyGate = str
				s.Drain.HeavyGateSet = true
			case "drain.rolling":
				str, ok := value.(string)
				if !ok {
					return Settings{}, refuseValue(full, value, "a string")
				}
				s.Drain.Rolling = str
				s.Drain.RollingSet = true
			case "drain.fixer_gate":
				str, ok := value.(string)
				if !ok {
					return Settings{}, refuseValue(full, value, "a string")
				}
				s.Drain.FixerGate = str
				s.Drain.FixerGateSet = true
			case "drain.questions_cmd":
				str, ok := value.(string)
				if !ok {
					return Settings{}, refuseValue(full, value, "a string")
				}
				s.Drain.QuestionsCmd = str
				s.Drain.QuestionsCmdSet = true
			case "drain.questions_index":
				str, ok := value.(string)
				if !ok || !validRepoFilePath(str) {
					return Settings{}, refuseValue(full, value, "a clean repository-relative file path")
				}
				s.Drain.QuestionsIndex = str
				s.Drain.QuestionsIndexSet = true
			case "push.hold_while_disabled":
				flag, ok := value.(bool)
				if !ok {
					return Settings{}, refuse(full, "a boolean")
				}
				s.Push.HoldWhileDisabled = flag
			case "push.what":
				str, ok := value.(string)
				if !ok || (str != PushNone && str != PushTip && str != PushAfterLand && str != PushAfterPostGate) {
					return Settings{}, refuse(full, `"none", "after-land", "after-post-gate" or "tip"`)
				}
				s.Push.What = str
			default:
				expected := "a known push key (what, remote, ref or hold_while_disabled)"
				if table == "trunk" {
					expected = "a known trunk key (branch)"
				}
				if table == "charter" {
					expected = "a known charter key (name, path, definition, workflows or workflows_dir)"
				}
				if table == "brief" {
					expected = "a known brief key (template)"
				}
				if table == "gate" {
					expected = "a known gate key (checks_dir or disabled_tests)"
				}
				if table == "drain" {
					expected = "a known drain key (exit_when_drained, store, max_agents, worktree_count, worktree_disk_budget, max_concurrent_triage, lane_root, backoff_base, fallback_poll, no_notify, policy, profile, profiles, run_bin, item_bin, brief_template, gate, land, verdict, replay, heavy_gate, rolling, fixer_gate, questions_cmd or questions_index)"
				}
				if table == "candidate_size" {
					expected = "a known candidate_size key (file_limit or added_line_limit)"
				}
				if table == "preservation" {
					expected = "a known preservation key (max_untracked_files, max_untracked_file_bytes or max_untracked_total_bytes)"
				}
				if table == "review" {
					expected = "a known review key (in_scope, out_of_scope or compliance_dir)"
				}
				if table == "mechanic" {
					expected = "a known mechanic key (non_converging_refusals, distinct_failing_causes, unproved_trunk_landings, mechanic_refusal_limit or max_concurrent)"
				}
				if table == "outside_work" {
					expected = "a known outside_work key (max_block_chain_depth)"
				}
				if table == "working_methods" {
					expected = "a known working_methods key (file, brief_scope, worker_activation or failure_demotion)"
				}
				if table == "sync" {
					expected = "a known sync key (roadmaps or design_dirs)"
				}
				if table == "intake" {
					expected = "a known intake key (dir or paths)"
				}
				if table == "prose" {
					expected = "a known prose key (rewrite)"
				}
				if table == "lanes" {
					expected = "a known lanes key (express, protected_paths, env, whole_suite_test_ceiling or whole_suite_modules)"
				}
				if table == "workflows" {
					expected = "a known workflows key (default)"
				}
				if table == "roll" {
					expected = "a known roll key (command, paths or pause_timeout_seconds)"
				}
				if table == "comments" {
					expected = "a known comments key (vantage_url, repo, paths, quiet_seconds, poll_seconds, max_running, compact_over_tokens or refresh_hours)"
				}
				return Settings{}, refuse(full, expected)
			}
		}
	}
	pathsToCheck := append([]string{}, s.Intake.Paths...)
	if s.Intake.Dir != "" {
		pathsToCheck = append(pathsToCheck, s.Intake.Dir)
	}
	for _, p := range pathsToCheck {
		clean := strings.TrimSuffix(p, "/")
		if clean == "" || clean == "." || !filepath.IsLocal(clean) || filepath.ToSlash(filepath.Clean(clean)) != clean || strings.ContainsAny(p, "*?") {
			return Settings{}, refuse("intake", "clean repository-relative paths, not wildcards or the whole tree")
		}
	}
	if c := s.Comments; c != nil {
		if c.VantageURL != "" {
			u, err := url.Parse(c.VantageURL)
			if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
				return Settings{}, refuse("comments.vantage_url", "an HTTP server URL")
			}
		}
		if !commentsPathsSet {
			c.Paths = []string{"docs/design"}
		}
		if len(c.Paths) == 0 {
			return Settings{}, refuse("comments.paths", "a nonempty array of repository-relative paths")
		}
		for _, p := range c.Paths {
			clean := strings.TrimSuffix(p, "/")
			if !filepath.IsLocal(clean) || filepath.ToSlash(filepath.Clean(clean)) != clean {
				return Settings{}, refuse("comments.paths", "clean repository-relative paths")
			}
		}
	}
	if err := validateTicketPolicy(path, s.Tickets); err != nil {
		return Settings{}, err
	}
	if s.Drain.ProfileSet && s.Drain.ProfilesSet {
		return Settings{}, fmt.Errorf("%s: drain.profile and drain.profiles cannot both be set; set one", path)
	}
	if s.Worktrees.MaxCountSet && s.Drain.WorktreeCountSet && s.Worktrees.MaxCount != s.Drain.WorktreeCount {
		return Settings{}, fmt.Errorf("%s: worktrees.max_count (%d) and drain.worktree_count (%d) disagree; set one", path, s.Worktrees.MaxCount, s.Drain.WorktreeCount)
	}
	if s.Worktrees.DiskBudgetSet && s.Drain.WorktreeDiskBudgetSet && s.Worktrees.DiskBudgetBytes != s.Drain.WorktreeDiskBudget {
		return Settings{}, fmt.Errorf("%s: worktrees.disk_budget_bytes (%d) and drain.worktree_disk_budget (%d) disagree; set one", path, s.Worktrees.DiskBudgetBytes, s.Drain.WorktreeDiskBudget)
	}
	if s.Brief.Template != "" && s.Drain.BriefTemplateSet && s.Brief.Template != s.Drain.BriefTemplate {
		return Settings{}, fmt.Errorf("%s: brief.template (%q) and drain.brief_template (%q) disagree; set one", path, s.Brief.Template, s.Drain.BriefTemplate)
	}
	return s, nil
}

// ValidProfileName reports whether name matches [a-z0-9][a-z0-9_-]*.
func ValidProfileName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isLower && !isDigit {
				return false
			}
			continue
		}
		if !isLower && !isDigit && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// validRepoFilePath checks that path is a clean repository-relative file path outside .git.
func validRepoFilePath(path string) bool {
	if path == "" || path == "." || path == ".." || strings.HasSuffix(path, "/") || strings.Contains(path, "\\") || strings.ContainsAny(path, "*?") {
		return false
	}
	if !filepath.IsLocal(path) || filepath.ToSlash(filepath.Clean(path)) != path {
		return false
	}
	if path == ".git" || strings.HasPrefix(path, ".git/") {
		return false
	}
	return true
}

// validTrunkBranch checks git check-ref-format rules for a short branch name.
func validTrunkBranch(name string) bool {
	if name == "" || name == "@" || strings.HasPrefix(name, "-") || strings.HasPrefix(name, "refs/") {
		return false
	}
	if strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.Contains(name, "//") {
		return false
	}
	if strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.HasSuffix(name, ".lock") {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c <= 0x20 || c == 0x7f || strings.ContainsRune("~^:?*[\\", rune(c)) {
			return false
		}
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// cleanChecksDir validates gate.checks_dir as a clean repository-relative subdirectory
// outside .git, trimming at most one trailing '/'.
func cleanChecksDir(raw string) (string, bool) {
	if strings.ContainsAny(raw, "*?\\") || strings.Contains(raw, "//") {
		return "", false
	}
	clean := strings.TrimSuffix(raw, "/")
	if clean == "" || clean == "." || clean == ".." || strings.HasSuffix(clean, "/") {
		return "", false
	}
	if clean == ".git" || strings.HasPrefix(clean, ".git/") {
		return "", false
	}
	if !filepath.IsLocal(clean) || filepath.ToSlash(filepath.Clean(clean)) != clean {
		return "", false
	}
	return clean, true
}

// keys keeps multiple refusals deterministic instead of depending on map iteration.
func keys(values map[string]any) []string {
	result := make([]string, 0, len(values))
	for key := range values {
		result = append(result, key)
	}
	sort.Strings(result)
	return result
}

// StartupLine names every setting, including inactive defaults. upstream denotes
// the trunk's configured upstream, not a guessed remote or branch. JSON quoting
// keeps newlines in TOML strings from turning this into several log lines.
func (s Settings) StartupLine() string {
	command := "none"
	if s.Roll.Command != "" {
		command = strconv.Quote(s.Roll.Command)
	}
	paths := s.Roll.Paths
	if paths == nil {
		paths = []string{}
	}
	encoded, _ := json.Marshal(paths)
	remote, ref := "trunk-upstream", "trunk-upstream"
	if s.Push.Remote != "" {
		remote = strconv.Quote(s.Push.Remote)
	}
	if s.Push.Ref != "" {
		ref = strconv.Quote(s.Push.Ref)
	}
	line := fmt.Sprintf("settings: trunk.branch=%s gate.checks_dir=%s roll.command=%s roll.paths=%s roll.pause_timeout_seconds=%d push.what=%s push.remote=%s push.ref=%s", strconv.Quote(s.TrunkBranch()), strconv.Quote(s.ChecksDir()), command, encoded, s.Roll.PauseTimeoutSeconds, s.Push.What, remote, ref)
	if s.Push.HoldWhileDisabled {
		line += " push.hold_while_disabled=true"
	}
	roadmaps := s.Sync.Roadmaps
	if roadmaps == nil {
		roadmaps = []string{}
	}
	scope, _ := json.Marshal(roadmaps)
	line += " sync.roadmaps=" + string(scope)
	designDirs := s.Sync.EffectiveDesignDirs()
	if designDirs == nil {
		designDirs = []string{}
	}
	encodedDesignDirs, _ := json.Marshal(designDirs)
	line += " sync.design_dirs=" + string(encodedDesignDirs)
	line += fmt.Sprintf(" prose.rewrite=%t lanes.express=%d", s.Prose.Rewrite, s.Lanes.Express)
	if len(s.Lanes.ProtectedPaths) > 0 {
		protected, _ := json.Marshal(s.Lanes.ProtectedPaths)
		line += " lanes.protected_paths=" + string(protected)
	}
	if len(s.Lanes.Env) > 0 {
		envKeys, _ := json.Marshal(sortedMapKeys(s.Lanes.Env))
		line += " lanes.env=" + string(envKeys)
	}
	if s.Worktrees.DiskBudgetSet {
		line += fmt.Sprintf(" worktrees.disk_budget_bytes=%d", s.Worktrees.DiskBudgetBytes)
	}
	if s.Worktrees.MaxCountSet {
		line += fmt.Sprintf(" worktrees.max_count=%d", s.Worktrees.MaxCount)
	}
	if s.Worktrees.DedupModeSet {
		line += fmt.Sprintf(" worktrees.dedup_mode=%s", s.Worktrees.DedupMode)
	}
	if s.Worktrees.DedupMinBytesSet {
		line += fmt.Sprintf(" worktrees.dedup_min_bytes=%d", s.Worktrees.DedupMinBytes)
	}
	if len(s.Worktrees.DedupPatterns) > 0 {
		line += fmt.Sprintf(" worktrees.dedup_patterns=%d", len(s.Worktrees.DedupPatterns))
	}
	if len(s.Worktrees.SparseExclude) > 0 {
		line += fmt.Sprintf(" worktrees.sparse_exclude=%d", len(s.Worktrees.SparseExclude))
	}
	if c := s.Comments; c != nil {
		paths, _ := json.Marshal(c.Paths)
		line += fmt.Sprintf(" comments.vantage_url=%s comments.repo=%s comments.paths=%s comments.quiet_seconds=%d comments.poll_seconds=%d comments.max_running=%d comments.compact_over_tokens=%d comments.refresh_hours=%d", strconv.Quote(c.VantageURL), strconv.Quote(c.Repo), paths, c.QuietSeconds, c.PollSeconds, c.MaxRunning, c.CompactOverTokens, c.RefreshHours)
	}
	if s.Brief.Template != "" {
		line += fmt.Sprintf(" brief.template=%s", strconv.Quote(s.Brief.Template))
	}
	if s.Drain.ExitWhenDrainedSet {
		line += fmt.Sprintf(" drain.exit_when_drained=%t", s.Drain.ExitWhenDrained)
	}
	if s.Drain.StoreSet {
		line += fmt.Sprintf(" drain.store=%s", strconv.Quote(s.Drain.Store))
	}
	if s.Drain.MaxAgentsSet {
		line += fmt.Sprintf(" drain.max_agents=%d", s.Drain.MaxAgents)
	}
	if s.Drain.WorktreeCountSet {
		line += fmt.Sprintf(" drain.worktree_count=%d", s.Drain.WorktreeCount)
	}
	if s.Drain.WorktreeDiskBudgetSet {
		line += fmt.Sprintf(" drain.worktree_disk_budget=%d", s.Drain.WorktreeDiskBudget)
	}
	if s.Drain.MaxConcurrentTriageSet {
		line += fmt.Sprintf(" drain.max_concurrent_triage=%d", s.Drain.MaxConcurrentTriage)
	}
	if s.Drain.LaneRootSet {
		line += fmt.Sprintf(" drain.lane_root=%s", strconv.Quote(s.Drain.LaneRoot))
	}
	if s.Drain.BackoffBaseSet {
		line += fmt.Sprintf(" drain.backoff_base=%s", strconv.Quote(s.Drain.BackoffBase))
	}
	if s.Drain.FallbackPollSet {
		line += fmt.Sprintf(" drain.fallback_poll=%s", strconv.Quote(s.Drain.FallbackPoll))
	}
	if s.Drain.NoNotifySet {
		line += fmt.Sprintf(" drain.no_notify=%t", s.Drain.NoNotify)
	}
	if s.Drain.PolicySet {
		line += fmt.Sprintf(" drain.policy=%s", strconv.Quote(s.Drain.Policy))
	}
	if s.Drain.Profile != "" {
		line += fmt.Sprintf(" drain.profile=%s", strconv.Quote(s.Drain.Profile))
	}
	if s.Drain.ProfilesSet {
		encodedProfiles, _ := json.Marshal(s.Drain.Profiles)
		line += " drain.profiles=" + string(encodedProfiles)
	}
	if s.Drain.RunBinSet {
		line += fmt.Sprintf(" drain.run_bin=%s", strconv.Quote(s.Drain.RunBin))
	}
	if s.Drain.ItemBinSet {
		line += fmt.Sprintf(" drain.item_bin=%s", strconv.Quote(s.Drain.ItemBin))
	}
	if s.Drain.BriefTemplateSet {
		line += fmt.Sprintf(" drain.brief_template=%s", strconv.Quote(s.Drain.BriefTemplate))
	}
	if s.Drain.GateSet {
		line += fmt.Sprintf(" drain.gate=%s", strconv.Quote(s.Drain.Gate))
	}
	if s.Drain.LandSet {
		line += fmt.Sprintf(" drain.land=%s", strconv.Quote(s.Drain.Land))
	}
	if s.Drain.VerdictSet {
		line += fmt.Sprintf(" drain.verdict=%s", strconv.Quote(s.Drain.Verdict))
	}
	if s.Drain.ReplaySet {
		line += fmt.Sprintf(" drain.replay=%s", strconv.Quote(s.Drain.Replay))
	}
	if s.Drain.HeavyGateSet {
		line += fmt.Sprintf(" drain.heavy_gate=%s", strconv.Quote(s.Drain.HeavyGate))
	}
	if s.Drain.RollingSet {
		line += fmt.Sprintf(" drain.rolling=%s", strconv.Quote(s.Drain.Rolling))
	}
	if s.Drain.FixerGateSet {
		line += fmt.Sprintf(" drain.fixer_gate=%s", strconv.Quote(s.Drain.FixerGate))
	}
	if s.Drain.QuestionsCmdSet {
		line += fmt.Sprintf(" drain.questions_cmd=%s", strconv.Quote(s.Drain.QuestionsCmd))
	}
	if s.Drain.QuestionsIndexSet {
		line += fmt.Sprintf(" drain.questions_index=%s", strconv.Quote(s.Drain.QuestionsIndex))
	}
	if s.WorkflowDefaults != nil {
		defaults, _ := json.Marshal(s.WorkflowDefaults)
		line += " workflows.default=" + string(defaults)
	}
	m := s.Mechanic
	if m == (MechanicSettings{}) {
		m = DefaultMechanicSettings()
	}
	line += fmt.Sprintf(" mechanic={refusals:%d,causes:%d,unproved_landings:%d,mechanic_limit:%d,max_concurrent:%d}", m.NonConvergingRefusals, m.DistinctFailingCauses, m.UnprovedTrunkLandings, m.MechanicRefusalLimit, m.MaxConcurrent)
	if len(s.CI.Targets) > 0 {
		names := make([]string, len(s.CI.Targets))
		for i, target := range s.CI.Targets {
			names[i] = target.Name
		}
		encodedNames, _ := json.Marshal(names)
		line += " ci.targets=" + string(encodedNames)
	}
	if len(s.Tickets.Bridges) > 0 {
		names := make([]string, len(s.Tickets.Bridges))
		for i, bridge := range s.Tickets.Bridges {
			names[i] = bridge.Name
		}
		encodedNames, _ := json.Marshal(names)
		line += " tickets.bridges=" + string(encodedNames)
	}
	if len(s.Origin.Watchers) > 0 {
		names := make([]string, len(s.Origin.Watchers))
		for i, watch := range s.Origin.Watchers {
			names[i] = watch.Name
		}
		encodedNames, _ := json.Marshal(names)
		line += " origin.watchers=" + string(encodedNames)
	}
	if len(s.Land.Regenerators) > 0 {
		ids := make([]string, len(s.Land.Regenerators))
		for i, regenerator := range s.Land.Regenerators {
			ids[i] = regenerator.ID
		}
		encodedIDs, _ := json.Marshal(ids)
		line += " land.regenerators=" + string(encodedIDs)
	}
	if s.Hooks.Enabled() {
		line += fmt.Sprintf(" hooks.on_land=%d hooks.on_close=%d hooks.on_blocked=%d hooks.timeout_seconds=%d", len(s.Hooks.OnLand), len(s.Hooks.OnClose), len(s.Hooks.OnBlocked), s.Hooks.TimeoutSeconds)
	}
	if len(s.Pool.PreservePaths) > 0 || len(s.Pool.Lockfiles) > 0 || len(s.Pool.DepsSyncCmd) > 0 || len(s.Pool.SharedDeps) > 0 {
		line += fmt.Sprintf(" pool.preserve_paths=%d pool.lockfiles=%d pool.deps_sync_cmd=%d pool.shared_deps=%d", len(s.Pool.PreservePaths), len(s.Pool.Lockfiles), len(s.Pool.DepsSyncCmd), len(s.Pool.SharedDeps))
	}
	return line
}

// ReadChecksDir reads only <root>/.tillr.toml's [gate] checks_dir and returns it, or
// DefaultChecksDir when the file, [gate] or checks_dir is absent. It is the reader for
// a candidate's settings and for check declarations: every other table and key is
// ignored, so a candidate that adds a key this build does not know is still settled and
// gated. Unreadable or malformed files, a non-table [gate] and an invalid checks_dir
// refuse; none falls back to DefaultChecksDir.
func ReadChecksDir(root string) (string, error) {
	path := filepath.Join(root, ".tillr.toml")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return DefaultChecksDir, nil
	}
	if err != nil {
		return "", fmt.Errorf("%s: expected a readable settings file: %w", path, err)
	}
	return ParseChecksDir(path, raw)
}

// ParseChecksDir is ReadChecksDir over bytes already read; path only names the file in
// refusals.
func ParseChecksDir(path string, raw []byte) (string, error) {
	var tables map[string]any
	if err := toml.Unmarshal(raw, &tables); err != nil {
		return "", fmt.Errorf("%s: expected valid TOML: %w", path, err)
	}
	gate, present := tables["gate"]
	if !present {
		return DefaultChecksDir, nil
	}
	values, ok := gate.(map[string]any)
	if !ok {
		return "", fmt.Errorf("%s: gate: expected a table", path)
	}
	value, present := values["checks_dir"]
	if !present {
		return DefaultChecksDir, nil
	}
	str, ok := value.(string)
	if ok {
		if clean, valid := cleanChecksDir(str); valid {
			return clean, nil
		}
	}
	return "", fmt.Errorf("%s: gate.checks_dir: expected a clean repository-relative subdirectory path outside .git", path)
}

// ReadLaneProtectedPaths reads only <root>/.tillr.toml's [lanes] protected_paths and
// returns it, or nil when the file, [lanes] or protected_paths is absent. Every other
// table and key is ignored so tillr-run can stage lane shims even while another key in
// .tillr.toml is newer than the running binary; unreadable or malformed files, a non-table
// [lanes] and an invalid protected_paths value refuse.
func ReadLaneProtectedPaths(root string) ([]string, error) {
	path := filepath.Join(root, ".tillr.toml")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: expected a readable settings file: %w", path, err)
	}
	return ParseLaneProtectedPaths(path, raw)
}

// ParseLaneProtectedPaths is ReadLaneProtectedPaths over bytes already read; path only
// names the file in refusals.
func ParseLaneProtectedPaths(path string, raw []byte) ([]string, error) {
	var tables map[string]any
	if err := toml.Unmarshal(raw, &tables); err != nil {
		return nil, fmt.Errorf("%s: expected valid TOML: %w", path, err)
	}
	lanes, present := tables["lanes"]
	if !present {
		return nil, nil
	}
	values, ok := lanes.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: lanes: expected a table", path)
	}
	value, present := values["protected_paths"]
	if !present {
		return nil, nil
	}
	return parseLaneProtectedPaths(path, value)
}

func parseLaneProtectedPaths(path string, value any) ([]string, error) {
	const expected = "an array of nonempty path strings without wildcards, newlines or ~user prefixes"
	items, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: lanes.protected_paths: expected %s", path, expected)
	}
	paths := make([]string, 0, len(items))
	for _, item := range items {
		str, ok := item.(string)
		if !ok || strings.TrimSpace(str) == "" || strings.ContainsAny(str, "\x00\r\n*?") {
			return nil, fmt.Errorf("%s: lanes.protected_paths: expected %s", path, expected)
		}
		if strings.HasPrefix(str, "~") && str != "~" && !strings.HasPrefix(str, "~/") {
			return nil, fmt.Errorf("%s: lanes.protected_paths: expected %s", path, expected)
		}
		paths = append(paths, str)
	}
	return paths, nil
}

// LaneWholeSuite is the [lanes] go/whole-suite configuration a lane shim enforces. A zero
// TestCeiling means the key is unset.
type LaneWholeSuite struct {
	TestCeiling int64
	Modules     []string
}

// ReadLaneWholeSuite reads only <root>/.tillr.toml's [lanes] whole_suite_test_ceiling and
// whole_suite_modules. A missing file or key yields the zero LaneWholeSuite; unreadable or
// malformed files and invalid values refuse, as ReadLaneProtectedPaths does.
func ReadLaneWholeSuite(root string) (LaneWholeSuite, error) {
	path := filepath.Join(root, ".tillr.toml")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return LaneWholeSuite{}, nil
	}
	if err != nil {
		return LaneWholeSuite{}, fmt.Errorf("%s: expected a readable settings file: %w", path, err)
	}
	return ParseLaneWholeSuite(path, raw)
}

// ParseLaneWholeSuite is ReadLaneWholeSuite over bytes already read; path only names the
// file in refusals.
func ParseLaneWholeSuite(path string, raw []byte) (LaneWholeSuite, error) {
	var tables map[string]any
	if err := toml.Unmarshal(raw, &tables); err != nil {
		return LaneWholeSuite{}, fmt.Errorf("%s: expected valid TOML: %w", path, err)
	}
	lanes, present := tables["lanes"]
	if !present {
		return LaneWholeSuite{}, nil
	}
	values, ok := lanes.(map[string]any)
	if !ok {
		return LaneWholeSuite{}, fmt.Errorf("%s: lanes: expected a table", path)
	}
	var cfg LaneWholeSuite
	if value, present := values["whole_suite_test_ceiling"]; present {
		n, ok := value.(int64)
		if !ok || n < 1 {
			return LaneWholeSuite{}, fmt.Errorf("%s: lanes.whole_suite_test_ceiling: expected a positive integer", path)
		}
		cfg.TestCeiling = n
	}
	if value, present := values["whole_suite_modules"]; present {
		mods, err := parseWholeSuiteModules(path, value)
		if err != nil {
			return LaneWholeSuite{}, err
		}
		cfg.Modules = mods
	}
	return cfg, nil
}

// parseWholeSuiteModules accepts "." for a module at the repository root: the go shim names that
// module "." and matches entries by exact path, so "." exempts no nested module.
func parseWholeSuiteModules(path string, value any) ([]string, error) {
	const expected = "an array of repository-relative module directories without whitespace, wildcards or .."
	items, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: lanes.whole_suite_modules: expected %s", path, expected)
	}
	mods := make([]string, 0, len(items))
	for _, item := range items {
		str, ok := item.(string)
		if !ok || str == "" || strings.ContainsAny(str, " \t\r\n\x00*?[") || !filepath.IsLocal(str) || filepath.Clean(str) != str {
			return nil, fmt.Errorf("%s: lanes.whole_suite_modules: expected %s", path, expected)
		}
		mods = append(mods, str)
	}
	return mods, nil
}

func parseCI(path string, values map[string]any) (CI, error) {
	var cfg CI
	for _, key := range keys(values) {
		if key != "target" {
			return CI{}, fmt.Errorf("%s: ci.%s: expected a known ci key (target)", path, key)
		}
		rawTargets, ok := values["target"].([]any)
		if !ok {
			return CI{}, fmt.Errorf("%s: ci.target: expected an array of tables ([[ci.target]])", path)
		}
		seen := make(map[string]bool, len(rawTargets))
		cfg.Targets = make([]CITarget, 0, len(rawTargets))
		for i, raw := range rawTargets {
			entry, ok := raw.(map[string]any)
			if !ok {
				return CI{}, fmt.Errorf("%s: ci.target[%d]: expected a table", path, i)
			}
			target, err := parseCITarget(path, i, entry)
			if err != nil {
				return CI{}, err
			}
			if seen[target.Name] {
				return CI{}, fmt.Errorf("%s: ci.target[%d].name: duplicate target name %q", path, i, target.Name)
			}
			seen[target.Name] = true
			cfg.Targets = append(cfg.Targets, target)
		}
	}
	return cfg, nil
}

func parseCITarget(path string, idx int, values map[string]any) (CITarget, error) {
	prefix := fmt.Sprintf("ci.target[%d]", idx)
	refuse := func(key, expected string) error {
		return fmt.Errorf("%s: %s.%s: expected %s", path, prefix, key, expected)
	}
	target := CITarget{
		PollIntervalSeconds:      DefaultCIPollIntervalSeconds,
		ProbeTimeoutSeconds:      DefaultCIProbeTimeoutSeconds,
		RegistrationGraceSeconds: DefaultCIRegistrationGraceSeconds,
		RunTimeoutSeconds:        DefaultCIRunTimeoutSeconds,
		MaxInFlight:              DefaultCIMaxInFlight,
		MaxLogBytes:              DefaultCIMaxLogBytes,
	}
	for _, key := range keys(values) {
		val := values[key]
		switch key {
		case "name":
			str, ok := val.(string)
			if !ok || strings.TrimSpace(str) == "" || str == "." || str == ".." || strings.ContainsAny(str, "/\\\x00") {
				return CITarget{}, refuse(key, "a nonempty target name without path separators")
			}
			target.Name = str
		case "published_ref":
			str, ok := val.(string)
			if !ok || strings.TrimSpace(str) == "" {
				return CITarget{}, refuse(key, "a nonempty git ref name")
			}
			target.PublishedRef = str
		case "git_dir":
			str, ok := val.(string)
			if !ok {
				return CITarget{}, refuse(key, "a string path")
			}
			target.GitDir = str
		case "delivery_ref":
			str, ok := val.(string)
			if !ok {
				return CITarget{}, refuse(key, "a string ref name")
			}
			target.DeliveryRef = str
		case "command":
			argv, err := parseCIArgv(path, prefix+"."+key, val, false)
			if err != nil {
				return CITarget{}, err
			}
			target.Command = argv
		case "log_command":
			argv, err := parseCIArgv(path, prefix+"."+key, val, true)
			if err != nil {
				return CITarget{}, err
			}
			target.LogCommand = argv
		case "poll_interval_seconds":
			n, ok := val.(int64)
			if !ok || n <= 0 {
				return CITarget{}, refuse(key, "a positive integer")
			}
			target.PollIntervalSeconds = n
		case "probe_timeout_seconds":
			n, ok := val.(int64)
			if !ok || n <= 0 {
				return CITarget{}, refuse(key, "a positive integer")
			}
			target.ProbeTimeoutSeconds = n
		case "registration_grace_seconds":
			n, ok := val.(int64)
			if !ok || n < 0 {
				return CITarget{}, refuse(key, "a nonnegative integer")
			}
			target.RegistrationGraceSeconds = n
		case "run_timeout_seconds":
			n, ok := val.(int64)
			if !ok || n <= 0 {
				return CITarget{}, refuse(key, "a positive integer")
			}
			target.RunTimeoutSeconds = n
		case "max_in_flight":
			n, ok := val.(int64)
			if !ok || n <= 0 {
				return CITarget{}, refuse(key, "a positive integer")
			}
			target.MaxInFlight = n
		case "max_log_bytes":
			n, ok := val.(int64)
			if !ok || n <= 0 {
				return CITarget{}, refuse(key, "a positive integer")
			}
			target.MaxLogBytes = n
		case "alert_on_no_run":
			b, ok := val.(bool)
			if !ok {
				return CITarget{}, refuse(key, "a boolean")
			}
			target.AlertOnNoRun = b
		case "alert_on_tip_cancelled":
			b, ok := val.(bool)
			if !ok {
				return CITarget{}, refuse(key, "a boolean")
			}
			target.AlertOnTipCancelled = b
		case "repair_priority":
			str, ok := val.(string)
			if !ok || (str != "express" && str != "ordinary") {
				return CITarget{}, refuse(key, `"express" or "ordinary"`)
			}
			target.RepairPriority = str
		default:
			return CITarget{}, refuse(key, "a known ci.target key (name, published_ref, git_dir, delivery_ref, command, log_command, poll_interval_seconds, probe_timeout_seconds, registration_grace_seconds, run_timeout_seconds, max_in_flight, max_log_bytes, alert_on_no_run, alert_on_tip_cancelled or repair_priority)")
		}
	}
	if target.Name == "" {
		return CITarget{}, refuse("name", "a nonempty target name")
	}
	if target.PublishedRef == "" {
		return CITarget{}, refuse("published_ref", "a nonempty git ref name")
	}
	if len(target.Command) == 0 {
		return CITarget{}, refuse("command", "a nonempty argv array")
	}
	return target, nil
}

func parseCIArgv(path, full string, val any, allowEmpty bool) ([]string, error) {
	items, ok := val.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: %s: expected an array of strings", path, full)
	}
	if !allowEmpty && len(items) == 0 {
		return nil, fmt.Errorf("%s: %s: expected a nonempty argv array", path, full)
	}
	argv := make([]string, len(items))
	for i, item := range items {
		str, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s: %s: expected an array of strings", path, full)
		}
		if i == 0 && strings.TrimSpace(str) == "" {
			return nil, fmt.Errorf("%s: %s: expected a nonempty program name at index 0", path, full)
		}
		argv[i] = str
	}
	return argv, nil
}

func parseTickets(path string, values map[string]any) (Tickets, error) {
	var cfg Tickets
	for _, key := range keys(values) {
		switch key {
		case "bridge":
			rawBridges, ok := values[key].([]any)
			if !ok {
				return Tickets{}, fmt.Errorf("%s: tickets.bridge: expected an array of tables ([[tickets.bridge]])", path)
			}
			seen := make(map[string]bool, len(rawBridges))
			cfg.Bridges = make([]TicketBridge, 0, len(rawBridges))
			for i, raw := range rawBridges {
				entry, ok := raw.(map[string]any)
				if !ok {
					return Tickets{}, fmt.Errorf("%s: tickets.bridge[%d]: expected a table", path, i)
				}
				bridge, err := parseTicketBridge(path, i, entry)
				if err != nil {
					return Tickets{}, err
				}
				if seen[bridge.Name] {
					return Tickets{}, fmt.Errorf("%s: tickets.bridge[%d].name: duplicate bridge name %q", path, i, bridge.Name)
				}
				seen[bridge.Name] = true
				cfg.Bridges = append(cfg.Bridges, bridge)
			}
		case "route":
			rawRoutes, ok := values[key].([]any)
			if !ok {
				return Tickets{}, fmt.Errorf("%s: tickets.route: expected an array of tables ([[tickets.route]])", path)
			}
			cfg.Routes = make([]TicketRoute, 0, len(rawRoutes))
			for i, raw := range rawRoutes {
				entry, ok := raw.(map[string]any)
				if !ok {
					return Tickets{}, fmt.Errorf("%s: tickets.route[%d]: expected a table", path, i)
				}
				route, err := parseTicketRoute(path, i, entry)
				if err != nil {
					return Tickets{}, err
				}
				cfg.Routes = append(cfg.Routes, route)
			}
		default:
			return Tickets{}, fmt.Errorf("%s: tickets.%s: expected a known tickets key (bridge or route)", path, key)
		}
	}
	if err := validateTicketRoutes(path, cfg.Routes); err != nil {
		return Tickets{}, err
	}
	return cfg, nil
}

func parseTicketRoute(path string, idx int, values map[string]any) (TicketRoute, error) {
	prefix := fmt.Sprintf("tickets.route[%d]", idx)
	refuse := func(key, expected string) error {
		return fmt.Errorf("%s: %s.%s: expected %s", path, prefix, key, expected)
	}
	var route TicketRoute
	for _, key := range keys(values) {
		val := values[key]
		switch key {
		case "kind":
			str, ok := val.(string)
			if !ok || !validTicketKindToken(str) {
				return TicketRoute{}, refuse(key, `"bug", "feature", "question", "unclassified" or "*"`)
			}
			route.Kind = str
		case "trust":
			str, ok := val.(string)
			if !ok || !validTicketTrustToken(str) {
				return TicketRoute{}, refuse(key, `"trusted", "untrusted" or "*"`)
			}
			route.Trust = str
		case "origin":
			str, ok := val.(string)
			if !ok || !validTicketOriginToken(str) {
				return TicketRoute{}, refuse(key, `"local-agent", "remote-agent", "human", "github", "flapboard", "external" or "*"`)
			}
			route.Origin = str
		case "drain_modes":
			modes, err := parseTicketBridgeStringSlice(path, prefix+"."+key, val)
			if err != nil {
				return TicketRoute{}, err
			}
			for _, mode := range modes {
				if !validTicketDrainModeToken(mode) {
					return TicketRoute{}, refuse(key, `an array containing only "all", "scoped", "only", "none" or "*"`)
				}
			}
			route.DrainModes = modes
		case "execution":
			str, ok := val.(string)
			if !ok || !validTicketExecution(str) {
				return TicketRoute{}, refuse(key, `"immediate", "roadmap", "hold" or "disabled"`)
			}
			route.Execution = str
		default:
			return TicketRoute{}, refuse(key, "a known tickets.route key (kind, trust, origin, drain_modes or execution)")
		}
	}
	for _, required := range []struct{ key, value string }{{"kind", route.Kind}, {"trust", route.Trust}, {"origin", route.Origin}, {"execution", route.Execution}} {
		if required.value == "" {
			return TicketRoute{}, refuse(required.key, "a required route value")
		}
	}
	if len(route.DrainModes) == 0 {
		return TicketRoute{}, refuse("drain_modes", "a nonempty array")
	}
	return route, nil
}

func validTicketKindToken(s string) bool {
	return s == "*" || s == "bug" || s == "feature" || s == "question" || s == "unclassified"
}

func validTicketTrustToken(s string) bool {
	return s == "*" || s == "trusted" || s == "untrusted"
}

func validTicketOriginToken(s string) bool {
	switch s {
	case "*", "local-agent", "remote-agent", "human", "github", "flapboard", "external":
		return true
	default:
		return false
	}
}

func validTicketDrainModeToken(s string) bool {
	return s == "*" || s == "all" || s == "scoped" || s == "only" || s == "none"
}

func validTicketExecution(s string) bool {
	return s == "immediate" || s == "roadmap" || s == "hold" || s == "disabled"
}

func validateTicketRoutes(path string, routes []TicketRoute) error {
	seen := make(map[string]int)
	for i, route := range routes {
		modes := make(map[string]bool, len(route.DrainModes))
		for _, mode := range route.DrainModes {
			if modes[mode] {
				return fmt.Errorf("%s: tickets.route[%d].drain_modes: duplicate mode %q", path, i, mode)
			}
			modes[mode] = true
			for _, concreteMode := range []string{"all", "scoped", "only", "none"} {
				if mode != "*" && mode != concreteMode {
					continue
				}
				key := route.Kind + "\x00" + route.Trust + "\x00" + route.Origin + "\x00" + concreteMode
				if previous, ok := seen[key]; ok {
					return fmt.Errorf("%s: tickets.route[%d]: duplicate matcher (first declared at tickets.route[%d])", path, i, previous)
				}
				seen[key] = i
			}
		}
	}
	return nil
}

func validateTicketPolicy(path string, tickets Tickets) error {
	kindCovered := make(map[string]bool)
	for _, route := range tickets.Routes {
		if route.Kind == "*" {
			for _, kind := range []string{"bug", "feature", "question", "unclassified"} {
				kindCovered[kind] = true
			}
		} else {
			kindCovered[route.Kind] = true
		}
	}
	for i, bridge := range tickets.Bridges {
		for _, kind := range bridge.AcceptedKinds {
			if !kindCovered[kind] {
				return fmt.Errorf("%s: tickets.bridge[%d].accepted_kinds: kind %q has no [[tickets.route]] policy", path, i, kind)
			}
		}
	}
	return nil
}

func parseTicketBridge(path string, idx int, values map[string]any) (TicketBridge, error) {
	prefix := fmt.Sprintf("tickets.bridge[%d]", idx)
	refuse := func(key, expected string) error {
		return fmt.Errorf("%s: %s.%s: expected %s", path, prefix, key, expected)
	}
	bridge := TicketBridge{
		Mode:                       DefaultTicketBridgeMode,
		PollIntervalSeconds:        DefaultTicketBridgePollIntervalSeconds,
		TimeoutSeconds:             DefaultTicketBridgeTimeoutSeconds,
		WatchHeartbeatSeconds:      DefaultTicketBridgeWatchHeartbeatSeconds,
		WatchSilenceTimeoutSeconds: DefaultTicketBridgeWatchSilenceTimeoutSeconds,
		MaxOutboxAttempts:          DefaultTicketBridgeMaxOutboxAttempts,
		DefaultDoor:                DefaultTicketBridgeDefaultDoor,
	}
	for _, key := range keys(values) {
		val := values[key]
		switch key {
		case "name":
			str, ok := val.(string)
			if !ok || !validTicketBridgeName(str) {
				return TicketBridge{}, refuse(key, "a nonempty lowercase ASCII [a-z0-9-]+ bridge name")
			}
			bridge.Name = str
		case "adapter":
			argv, err := parseCIArgv(path, prefix+"."+key, val, false)
			if err != nil {
				return TicketBridge{}, err
			}
			if !validTicketBridgeAdapterProg(argv[0]) {
				return TicketBridge{}, refuse(key, "a command name on PATH or a non-escaping repository-relative adapter path at index 0")
			}
			bridge.Adapter = argv
		case "mode":
			str, ok := val.(string)
			if !ok || (str != "inbound" && str != "outbound" && str != "bidirectional") {
				return TicketBridge{}, refuse(key, `"inbound", "outbound" or "bidirectional"`)
			}
			bridge.Mode = str
		case "actor":
			str, ok := val.(string)
			if !ok || strings.ContainsRune(str, '\x00') {
				return TicketBridge{}, refuse(key, "a string actor identity")
			}
			bridge.Actor = str
		case "env_refs":
			refs, err := parseTicketBridgeStringSlice(path, prefix+"."+key, val)
			if err != nil {
				return TicketBridge{}, err
			}
			bridge.EnvRefs = refs
		case "poll_interval_seconds":
			n, ok := val.(int64)
			if !ok || n < 10 {
				return TicketBridge{}, refuse(key, "an integer >= 10 (seconds)")
			}
			bridge.PollIntervalSeconds = n
		case "timeout_seconds":
			n, ok := val.(int64)
			if !ok || n < 5 {
				return TicketBridge{}, refuse(key, "an integer >= 5 (seconds)")
			}
			bridge.TimeoutSeconds = n
		case "watch_heartbeat_seconds":
			n, ok := val.(int64)
			if !ok || n <= 0 {
				return TicketBridge{}, refuse(key, "a positive integer (seconds)")
			}
			bridge.WatchHeartbeatSeconds = n
		case "watch_silence_timeout_seconds":
			n, ok := val.(int64)
			if !ok || n <= 0 {
				return TicketBridge{}, refuse(key, "a positive integer (seconds)")
			}
			bridge.WatchSilenceTimeoutSeconds = n
		case "max_outbox_attempts":
			n, ok := val.(int64)
			if !ok || n <= 0 {
				return TicketBridge{}, refuse(key, "a positive integer")
			}
			bridge.MaxOutboxAttempts = n
		case "default_door":
			str, ok := val.(string)
			if !ok || (str != "idea" && str != "request" && str != "triage") {
				return TicketBridge{}, refuse(key, `"idea", "request" or "triage"`)
			}
			bridge.DefaultDoor = str
		case "sync_in_progress":
			b, ok := val.(bool)
			if !ok {
				return TicketBridge{}, refuse(key, "a boolean")
			}
			bridge.SyncInProgress = b
		case "allow_outbound_projects":
			projects, err := parseTicketBridgeStringSlice(path, prefix+"."+key, val)
			if err != nil {
				return TicketBridge{}, err
			}
			bridge.AllowOutboundProjects = projects
		case "accepted_kinds":
			kinds, err := parseTicketBridgeStringSlice(path, prefix+"."+key, val)
			if err != nil {
				return TicketBridge{}, err
			}
			if len(kinds) == 0 {
				return TicketBridge{}, refuse(key, "a nonempty array of kinds")
			}
			seen := make(map[string]bool, len(kinds))
			for _, kind := range kinds {
				if kind == "*" || !validTicketKindToken(kind) {
					return TicketBridge{}, refuse(key, `an array containing "bug", "feature", "question" or "unclassified"`)
				}
				if seen[kind] {
					return TicketBridge{}, refuse(key, fmt.Sprintf("unique kinds (duplicate %q)", kind))
				}
				seen[kind] = true
			}
			bridge.AcceptedKinds = kinds
		case "config":
			m, ok := val.(map[string]any)
			if !ok {
				return TicketBridge{}, refuse(key, "a table")
			}
			bridge.Config = m
		default:
			return TicketBridge{}, refuse(key, "a known tickets.bridge key (name, adapter, mode, actor, env_refs, poll_interval_seconds, timeout_seconds, watch_heartbeat_seconds, watch_silence_timeout_seconds, max_outbox_attempts, default_door, sync_in_progress, allow_outbound_projects, accepted_kinds or config)")
		}
	}
	if bridge.Name == "" {
		return TicketBridge{}, refuse("name", "a nonempty lowercase ASCII [a-z0-9-]+ bridge name")
	}
	if len(bridge.Adapter) == 0 {
		return TicketBridge{}, refuse("adapter", "a nonempty argv array")
	}
	return bridge, nil
}

func validTicketBridgeName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isDigit && c != '-' {
			return false
		}
	}
	return true
}

func validTicketBridgeAdapterProg(prog string) bool {
	if prog == "" || strings.TrimSpace(prog) != prog || prog == "." || prog == ".." || strings.HasSuffix(prog, "/") || strings.ContainsAny(prog, "\\\x00") {
		return false
	}
	if !filepath.IsLocal(prog) {
		return false
	}
	return prog != ".git" && !strings.HasPrefix(prog, ".git/")
}

func parseTicketBridgeStringSlice(path, full string, val any) ([]string, error) {
	items, ok := val.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: %s: expected an array of strings", path, full)
	}
	out := make([]string, len(items))
	for i, item := range items {
		str, ok := item.(string)
		if !ok || strings.TrimSpace(str) == "" || strings.ContainsRune(str, '\x00') {
			return nil, fmt.Errorf("%s: %s[%d]: expected a nonempty string", path, full, i)
		}
		out[i] = str
	}
	return out, nil
}

var conditionKeyShape = regexp.MustCompile(`^[a-z0-9][a-z0-9 _./:-]*$`)

func normalizeConditionKey(raw string) (key, label string, err error) {
	if strings.ContainsAny(raw, "\r\n\t") {
		return "", "", fmt.Errorf("condition name must not contain a newline or a tab")
	}
	if strings.ContainsAny(raw, "#*") {
		return "", "", fmt.Errorf("condition name must not contain `#` or `*`: %q", raw)
	}
	label = strings.Join(strings.Fields(strings.ReplaceAll(raw, "\u00a0", " ")), " ")
	if label == "" {
		return "", "", fmt.Errorf("condition name must not be empty")
	}
	if n := utf8.RuneCountInString(label); n > 64 {
		return "", "", fmt.Errorf("condition name is at most 64 characters, got %d", n)
	}
	b := []byte(label)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	key = string(b)
	if strings.HasPrefix(key, "item:") {
		return "", "", fmt.Errorf("condition name must not start with the reserved prefix `item:`: %q", raw)
	}
	if !conditionKeyShape.MatchString(key) {
		return "", "", fmt.Errorf("condition name is lowercase ASCII letters, digits, spaces and _ . / : -, starting with a letter or digit: %q", raw)
	}
	return key, label, nil
}

func isShellWithDashC(argv []string) bool {
	if len(argv) < 2 {
		return false
	}
	base := strings.ToLower(filepath.Base(argv[0]))
	switch base {
	case "sh", "bash", "zsh", "dash":
	default:
		return false
	}
	for _, arg := range argv[1:] {
		if arg == "-c" {
			return true
		}
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.ContainsRune(arg[1:], 'c') {
			return true
		}
	}
	return false
}

func parseConditions(path string, values map[string]any) (map[string]Condition, error) {
	out := make(map[string]Condition, len(values))
	for _, rawKey := range keys(values) {
		key, label, err := normalizeConditionKey(rawKey)
		if err != nil {
			return nil, fmt.Errorf("%s: conditions.%q: %w", path, rawKey, err)
		}
		if _, exists := out[key]; exists {
			return nil, fmt.Errorf("%s: conditions.%q: duplicate normalized condition key %q", path, rawKey, key)
		}
		entry, ok := values[rawKey].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: conditions.%q: expected a table", path, rawKey)
		}
		cond := Condition{
			Key:      key,
			Label:    label,
			Interval: DefaultConditionInterval,
			Timeout:  DefaultConditionTimeout,
		}
		prefix := fmt.Sprintf("conditions.%q", rawKey)
		for _, field := range keys(entry) {
			val := entry[field]
			full := prefix + "." + field
			switch field {
			case "label":
				str, ok := val.(string)
				if !ok || strings.TrimSpace(str) == "" {
					return nil, fmt.Errorf("%s: %s: expected a nonempty string", path, full)
				}
				cond.Label = strings.Join(strings.Fields(str), " ")
			case "probe":
				argv, err := parseCIArgv(path, full, val, false)
				if err != nil {
					return nil, err
				}
				if isShellWithDashC(argv) {
					return nil, fmt.Errorf("%s: %s: shell-less probe argv required (refusing %s with -c)", path, full, filepath.Base(argv[0]))
				}
				cond.Probe = argv
			case "interval":
				str, ok := val.(string)
				if !ok {
					return nil, fmt.Errorf("%s: %s: expected a duration string (at least %s)", path, full, MinConditionInterval)
				}
				d, err := time.ParseDuration(str)
				if err != nil || d < MinConditionInterval {
					return nil, fmt.Errorf("%s: %s=%q: expected a duration of at least %s", path, full, str, MinConditionInterval)
				}
				cond.Interval = d
			case "timeout":
				str, ok := val.(string)
				if !ok {
					return nil, fmt.Errorf("%s: %s: expected a positive duration string", path, full)
				}
				d, err := time.ParseDuration(str)
				if err != nil || d <= 0 {
					return nil, fmt.Errorf("%s: %s=%q: expected a positive duration", path, full, str)
				}
				cond.Timeout = d
			default:
				return nil, fmt.Errorf("%s: %s: expected a known condition key (label, probe, interval or timeout)", path, full)
			}
		}
		out[key] = cond
	}
	return out, nil
}

func parseHooks(path string, values map[string]any) (Hooks, error) {
	h := DefaultHooks()
	for _, key := range keys(values) {
		val := values[key]
		full := "hooks." + key
		switch key {
		case "on_land":
			cmds, err := parseHookCommands(path, full, val)
			if err != nil {
				return Hooks{}, err
			}
			h.OnLand = cmds
		case "on_close":
			cmds, err := parseHookCommands(path, full, val)
			if err != nil {
				return Hooks{}, err
			}
			h.OnClose = cmds
		case "on_blocked":
			cmds, err := parseHookCommands(path, full, val)
			if err != nil {
				return Hooks{}, err
			}
			h.OnBlocked = cmds
		case "timeout_seconds":
			n, ok := val.(int64)
			if !ok || n <= 0 {
				return Hooks{}, fmt.Errorf("%s: %s: expected a positive integer number of seconds", path, full)
			}
			h.TimeoutSeconds = n
		default:
			return Hooks{}, fmt.Errorf("%s: %s: expected a known hooks key (on_land, on_close, on_blocked or timeout_seconds)", path, full)
		}
	}
	return h, nil
}

func parseHookCommands(path, full string, val any) ([]string, error) {
	switch v := val.(type) {
	case string:
		if strings.ContainsRune(v, '\x00') {
			return nil, fmt.Errorf("%s: %s: expected a command string without NUL bytes", path, full)
		}
		if strings.TrimSpace(v) == "" {
			return nil, nil
		}
		return []string{v}, nil
	case []any:
		if len(v) == 0 {
			return nil, nil
		}
		out := make([]string, len(v))
		for i, entry := range v {
			str, ok := entry.(string)
			if !ok || strings.TrimSpace(str) == "" || strings.ContainsRune(str, '\x00') {
				return nil, fmt.Errorf("%s: %s[%d]: expected a nonempty command string", path, full, i)
			}
			out[i] = str
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%s: %s: expected a command string or array of command strings", path, full)
	}
}

// ReadWorktrees reads only <root>/.tillr.toml's [worktrees] table and returns
// it, or the zero Worktrees when the file or [worktrees] is absent.
func ReadWorktrees(root string) (Worktrees, error) {
	path := filepath.Join(root, ".tillr.toml")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return Worktrees{}, nil
	}
	if err != nil {
		return Worktrees{}, fmt.Errorf("%s: expected a readable settings file: %w", path, err)
	}
	return ParseWorktrees(path, raw)
}

// ParseWorktrees is ReadWorktrees over bytes already read; path only names the
// file in refusals.
func ParseWorktrees(path string, raw []byte) (Worktrees, error) {
	var tables map[string]any
	if err := toml.Unmarshal(raw, &tables); err != nil {
		return Worktrees{}, fmt.Errorf("%s: expected valid TOML: %w", path, err)
	}
	rawWT, present := tables["worktrees"]
	if !present {
		return Worktrees{}, nil
	}
	values, ok := rawWT.(map[string]any)
	if !ok {
		return Worktrees{}, fmt.Errorf("%s: worktrees: expected a table", path)
	}
	return parseWorktrees(path, values)
}

func parseWorktrees(path string, values map[string]any) (Worktrees, error) {
	var w Worktrees
	for _, key := range keys(values) {
		val := values[key]
		full := "worktrees." + key
		switch key {
		case "disk_budget_bytes":
			n, ok := val.(int64)
			if !ok || n <= 0 {
				return Worktrees{}, fmt.Errorf("%s: %s: expected a positive integer", path, full)
			}
			w.DiskBudgetBytes = n
			w.DiskBudgetSet = true
		case "max_count":
			n, ok := val.(int64)
			if !ok || n <= 0 {
				return Worktrees{}, fmt.Errorf("%s: %s: expected a positive integer", path, full)
			}
			w.MaxCount = n
			w.MaxCountSet = true
		case "dedup_mode":
			s, ok := val.(string)
			if !ok {
				return Worktrees{}, fmt.Errorf("%s: %s: expected one of %q, %q, %q, or %q", path, full, WorktreeDedupOff, WorktreeDedupAuto, WorktreeDedupHardlink, WorktreeDedupReflink)
			}
			switch s {
			case WorktreeDedupOff, WorktreeDedupAuto, WorktreeDedupHardlink, WorktreeDedupReflink:
				w.DedupMode = s
				w.DedupModeSet = true
			default:
				return Worktrees{}, fmt.Errorf("%s: %s: expected one of %q, %q, %q, or %q", path, full, WorktreeDedupOff, WorktreeDedupAuto, WorktreeDedupHardlink, WorktreeDedupReflink)
			}
		case "dedup_min_bytes":
			n, ok := val.(int64)
			if !ok || n <= 0 {
				return Worktrees{}, fmt.Errorf("%s: %s: expected a positive integer", path, full)
			}
			w.DedupMinBytes = n
			w.DedupMinBytesSet = true
		case "dedup_patterns":
			patterns, err := parseWorktreePatterns(path, full, val)
			if err != nil {
				return Worktrees{}, err
			}
			w.DedupPatterns = patterns
		case "sparse_exclude":
			patterns, err := parseWorktreePatterns(path, full, val)
			if err != nil {
				return Worktrees{}, err
			}
			w.SparseExclude = patterns
		default:
			return Worktrees{}, fmt.Errorf("%s: %s: expected a known worktrees key (disk_budget_bytes, max_count, dedup_mode, dedup_min_bytes, dedup_patterns or sparse_exclude)", path, full)
		}
	}
	return w, nil
}

func parseWorktreePatterns(path, full string, val any) ([]string, error) {
	rawList, ok := val.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: %s: expected an array of repository-relative patterns", path, full)
	}
	out := make([]string, 0, len(rawList))
	seen := make(map[string]bool, len(rawList))
	for i, elem := range rawList {
		s, ok := elem.(string)
		if !ok {
			return nil, fmt.Errorf("%s: %s[%d]: expected a string", path, full, i)
		}
		if strings.ContainsRune(s, '\x00') || !utf8.ValidString(s) {
			return nil, fmt.Errorf("%s: %s[%d]: expected a valid UTF-8 pattern without NUL bytes", path, full, i)
		}
		s = strings.TrimSpace(s)
		if s == "" || filepath.IsAbs(s) || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "\\") {
			return nil, fmt.Errorf("%s: %s[%d]: expected a non-empty repository-relative pattern", path, full, i)
		}
		clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(s)))
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || clean == ".git" || strings.HasPrefix(clean, ".git/") || clean == ".tillr" || strings.HasPrefix(clean, ".tillr/") {
			return nil, fmt.Errorf("%s: %s[%d]: pattern %q escapes or targets repository metadata", path, full, i, s)
		}
		if !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	return out, nil
}

// ReadPool reads only <root>/.tillr.toml's [pool] table and returns it, or
// DefaultPool() when the file or [pool] is absent.
func ReadPool(root string) (Pool, error) {
	path := filepath.Join(root, ".tillr.toml")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return DefaultPool(), nil
	}
	if err != nil {
		return Pool{}, fmt.Errorf("%s: expected a readable settings file: %w", path, err)
	}
	return ParsePool(path, raw)
}

// ParsePool is ReadPool over bytes already read; path only names the file in refusals.
func ParsePool(path string, raw []byte) (Pool, error) {
	var tables map[string]any
	if err := toml.Unmarshal(raw, &tables); err != nil {
		return Pool{}, fmt.Errorf("%s: expected valid TOML: %w", path, err)
	}
	rawPool, present := tables["pool"]
	if !present {
		return DefaultPool(), nil
	}
	values, ok := rawPool.(map[string]any)
	if !ok {
		return Pool{}, fmt.Errorf("%s: pool: expected a table", path)
	}
	return parsePool(path, values)
}

func parsePool(path string, values map[string]any) (Pool, error) {
	p := DefaultPool()
	for _, key := range keys(values) {
		val := values[key]
		full := "pool." + key
		switch key {
		case "preserve_paths":
			paths, err := parsePoolRelPaths(path, full, val)
			if err != nil {
				return Pool{}, err
			}
			p.PreservePaths = paths
		case "lockfiles":
			files, err := parsePoolRelPaths(path, full, val)
			if err != nil {
				return Pool{}, err
			}
			p.Lockfiles = files
		case "deps_sync_cmd":
			cmd, err := parsePoolDepsSyncCmd(path, full, val)
			if err != nil {
				return Pool{}, err
			}
			p.DepsSyncCmd = cmd
		case "shared_deps":
			deps, err := parseSharedDependencies(path, full, val)
			if err != nil {
				return Pool{}, err
			}
			p.SharedDeps = deps
		default:
			return Pool{}, fmt.Errorf("%s: %s: expected a known pool key (preserve_paths, lockfiles, deps_sync_cmd or shared_deps)", path, full)
		}
	}
	return p, nil
}

func parsePoolRelPaths(path, full string, val any) ([]string, error) {
	rawList, ok := val.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: %s: expected an array of repository-relative paths", path, full)
	}
	if len(rawList) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(rawList))
	out := make([]string, 0, len(rawList))
	for i, entry := range rawList {
		str, ok := entry.(string)
		if !ok || strings.ContainsRune(str, '\x00') {
			return nil, fmt.Errorf("%s: %s[%d]: expected a clean repository-relative path", path, full, i)
		}
		trimmed := strings.TrimSuffix(strings.TrimSpace(str), "/")
		if !validRepoFilePath(trimmed) {
			return nil, fmt.Errorf("%s: %s[%d]: expected a clean repository-relative path outside .git", path, full, i)
		}
		clean := filepath.ToSlash(filepath.Clean(trimmed))
		if !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	return out, nil
}

func parseSharedDependencies(path, full string, val any) ([]SharedDependency, error) {
	rawList, ok := val.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: %s: expected an array of shared dependency tables", path, full)
	}
	out := make([]SharedDependency, 0, len(rawList))
	seen := make(map[string]bool, len(rawList))
	for i, raw := range rawList {
		entry, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: %s[%d]: expected a shared dependency table", path, full, i)
		}
		var dep SharedDependency
		for _, key := range keys(entry) {
			switch key {
			case "path":
				value, ok := entry[key].(string)
				if !ok || strings.ContainsRune(value, '\x00') || !validRepoFilePath(strings.TrimSuffix(strings.TrimSpace(value), "/")) {
					return nil, fmt.Errorf("%s: %s[%d].path: expected a clean repository-relative directory path", path, full, i)
				}
				dep.Path = filepath.ToSlash(filepath.Clean(strings.TrimSuffix(strings.TrimSpace(value), "/")))
			case "lockfiles":
				files, err := parsePoolRelPaths(path, fmt.Sprintf("%s[%d].lockfiles", full, i), entry[key])
				if err != nil {
					return nil, err
				}
				dep.Lockfiles = files
			default:
				return nil, fmt.Errorf("%s: %s[%d].%s: expected path or lockfiles", path, full, i, key)
			}
		}
		if dep.Path == "" || len(dep.Lockfiles) == 0 {
			return nil, fmt.Errorf("%s: %s[%d]: expected path and at least one lockfile", path, full, i)
		}
		if seen[dep.Path] {
			return nil, fmt.Errorf("%s: %s[%d].path: duplicate shared dependency path %q", path, full, i, dep.Path)
		}
		seen[dep.Path] = true
		out = append(out, dep)
	}
	return out, nil
}

func parsePoolDepsSyncCmd(path, full string, val any) ([]string, error) {
	switch v := val.(type) {
	case string:
		if strings.ContainsRune(v, '\x00') {
			return nil, fmt.Errorf("%s: %s: expected a command string without NUL bytes", path, full)
		}
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return nil, nil
		}
		return []string{"sh", "-c", trimmed}, nil
	case []any:
		if len(v) == 0 {
			return nil, nil
		}
		out := make([]string, len(v))
		for i, entry := range v {
			str, ok := entry.(string)
			if !ok || strings.TrimSpace(str) == "" || strings.ContainsRune(str, '\x00') {
				return nil, fmt.Errorf("%s: %s[%d]: expected a nonempty argument string", path, full, i)
			}
			out[i] = str
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%s: %s: expected a command string or argv array", path, full)
	}
}
