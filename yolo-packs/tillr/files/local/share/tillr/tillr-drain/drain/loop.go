// Architecture and invariants: docs/reference/tillr-drain-successor.md
package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/scopelock"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/aimd"
	"github.com/mschulkind-oss/tillr-drain/internal/backgroundtask"
	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/candland"
	"github.com/mschulkind-oss/tillr-drain/internal/checkloop"
	"github.com/mschulkind-oss/tillr-drain/internal/completionq"
	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
	drainpolicy "github.com/mschulkind-oss/tillr-drain/internal/domainpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/flakequarantine"
	"github.com/mschulkind-oss/tillr-drain/internal/gateland"
	"github.com/mschulkind-oss/tillr-drain/internal/heavyproof"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/postgatereview"
	"github.com/mschulkind-oss/tillr-drain/internal/pprofsock"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/selfheal"
	"github.com/mschulkind-oss/tillr-drain/internal/stagelaunch"
	"github.com/mschulkind-oss/tillr-drain/internal/statedending"
	"github.com/mschulkind-oss/tillr-drain/internal/ticketbridge"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkgreen"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkland"
	"github.com/mschulkind-oss/tillr-drain/internal/upkeep"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr-drain/spend"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/docquestions"
	tillrpolicy "github.com/mschulkind-oss/tillr/domainpolicy"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/reviewrules"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
	"github.com/mschulkind-oss/tillr/tlog"
	"github.com/mschulkind-oss/tillr/vantage"
	"github.com/mschulkind-oss/tillr/watch"
)

// Loop stop and historical fault reason spellings. Boundary and gate faults now
// hold only their attributed item; the Stop-prefixed constants remain readable
// in historical reports and standalone exit-code mappings.
//
// The set has no count in it, by ruling (docs/design/momentum-principle.md): the pile is the
// only throttle, so nothing here is reached by a tick budget, a spend total or a token total.
// A wall of that kind stops the loop with work in the pile, which is the one outcome the loop
// exists to prevent.
const (
	// StopQueueDrained is a clean stop: a full tick planned nothing dispatchable, so the
	// pile has nothing the loop may run right now. It is the service waiting, not the
	// service finishing — a supervisor that reads it as "done" stops the loop exactly when
	// it should be idle but alive.
	StopQueueDrained = "queue-drained"
	// StopQueueStalled is a negative stop requested via ExitOnStalled: a full tick planned
	// nothing dispatchable, no run is in flight, and admitted work remains held/stalled
	// with no timed not-due wakeup pending.
	StopQueueStalled = "queue-stalled"
	// StopOperatorStop is a clean stop: the caller asked the loop to stop. That is the only
	// authority the ruling recognizes for ending the loop while work remains.
	StopOperatorStop = "operator-stop"
	// StopLanesLeased is a hard stop: a full tick planned nothing dispatchable because a
	// lane it may dispatch onto is held with no expiry. No clock will free that lane, so
	// the operator's `tillr run release` is the missing act; the reason says so rather
	// than reporting a drained queue that would stop the service while work remains.
	StopLanesLeased = "lanes-leased"
	// StopFault is a hard stop that is not a decision about the pile: the loop could not
	// complete a step. It is a policy that will not load or a program it cannot be given
	// (the loop never started), or a tick that could not read its store or its trunk. The
	// record's Detail names the fault and ExitCode is the status the caller answered with,
	// which is the one place such a death survives the terminal that printed it.
	StopFault = "fault"
)

// DefaultBackoffBase is the wait before the next attempt after the first consecutive
// infrastructure failure, and BackoffCap is the longest that wait grows to. The ruling's
// rule for a repeated fault is a backoff and not a count: the machinery is broken and the
// work is fine, so the loop reports the failure, waits longer, and tries again.
const (
	DefaultBackoffBase = time.Second
	BackoffCap         = 5 * time.Minute
)

// BackoffDelay answers how long to wait after streak consecutive infrastructure failures:
// base, doubled once per consecutive failure, capped at BackoffCap. A streak of zero is no
// wait at all.
//
// A backoff is not the artificial pause the ruling forbids, and the difference is what the
// wait is for. A pause withholds work that could be done — a night ending, a cool-down, a
// comfortable concurrency number. This wait is called only when the loop dispatched nothing
// because its own machinery failed (Run checks that), so there is no work being withheld:
// the wait is the absence of work made visible, and it grows because a broken harness does
// not heal faster when asked more often.
func BackoffDelay(streak int, base time.Duration) time.Duration {
	if streak <= 0 {
		return 0
	}
	delay := base
	for n := 1; n < streak && delay < BackoffCap; n++ {
		delay *= 2
	}
	if delay > BackoffCap {
		return BackoffCap
	}
	return delay
}

// waitFor waits d, and answers whether the wait finished: a false answer is the caller's
// context being done, which is how an operator stop interrupts a backoff instead of waiting
// it out.
func waitFor(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// StopExitCode is the exit status a stop reason answers with: 0 for the clean stops, and
// the record contract's codes for the hard ones, so a caller's `if tillr drain loop; then`
// is true exactly when nothing needs looking at.
func StopExitCode(reason string) int {
	switch reason {
	case StopQueueDrained, StopOperatorStop:
		return 0
	case StopHostBoundaryViolation, StopLanesLeased, StopQueueStalled:
		// A completed negative decision: the loop stopped itself rather than failing,
		// and the reason names the act a person has to take.
		return 1
	case StopGateHarnessError:
		// The gate could not judge: an external dependency, as `tillr-gate` answers.
		return 4
	}
	return 5
}

// ScopeEscape names the refusal the loop makes when a candidate's change is outside its
// lane's fence, or its worktree carries work the commit does not. It is a verdict about the
// work — the change is not the change the item asked for — and never an infrastructure
// failure: the harness ran fine, and re-dispatching the same item would produce the same
// escape.
const ScopeEscape = "boundary-scope-escape"

// Steps is what the loop drives and does not own: one run on a lane, then the gate, land
// and verdict that turn a candidate into landed work.
//
// The seam is deliberately four calls and not a store handle, because these four are
// processes: `tillr run exec`, and the caller-named gate, land and verdict programs. The
// loop owns the order, the boundary between them and the stopping conditions; each step
// owns its own judgment, so a step's exit code is never re-derived here.
type Steps interface {
	// Run executes one run.request and answers the terminal record and the run's log
	// text. The log is what the attempt is classified from, so a step that cannot read it
	// answers no log rather than failing.
	Run(ctx context.Context, req run.Request) (run.Record, string, error)
	// Gate judges one candidate: passed, failed, or errored (could not judge), with the gate
	// program's own wall time.
	Gate(ctx context.Context, candidate Candidate) (GateOutcome, error)
	// Land moves the trunk to one gated candidate, or answers what the lander recorded.
	// The outcome is the lander's own record, so a squash conflict and a refusal are told
	// apart by the record rather than by a shared exit code.
	Land(ctx context.Context, candidate Candidate) (LandOutcome, error)
	// Verdict records VerdictPassed only after the candidate lands. A gate failure,
	// refused landing, fence refusal or run with no commit records a `drain.refusal`
	// event instead and leaves the item's criteria unchanged.
	Verdict(ctx context.Context, candidate Candidate, verdict string) error
	// ItemState moves the item's own state — not a criterion's — through item's state
	// face. It is how a candidate's terminal outcome reaches the board: a landed
	// candidate's item is `landed`, and a run that answered `blocked` leaves it `blocked`
	// for a person to decide. A run that produced no landing leaves the item where it was,
	// in the queue; the planner's named hold is what keeps it from being dispatched again.
	// It is called after the verdict when the gate judged the candidate, because a verdict
	// retires criteria and this says where the item's work stands; a `blocked` report is the
	// one call made on its own, because the model's answer is about the item rather than
	// about a candidate. The run is named because the move is recorded against it: a step
	// span belongs to one run's record directory, and this call is the one step the loop
	// makes that has no candidate to read a run id from.
	ItemState(ctx context.Context, itemID, runID, state string, waiting ...item.WaitingOn) error
	// Sync materializes the item blocks of the repository's tracked documents into the
	// store, through item's sync face. The loop calls it before planning at each new trunk
	// commit, so the queue it drains is the one the documents declare (see
	// docs/reference/tillr-convergence.md).
	// A block with a finding is the documents' defect, not the loop's: it comes
	// back in the outcome and the loop drains what was written. An error is a sync that could
	// not run at all, which is a fault.
	Sync(ctx context.Context) (SyncOutcome, error)
}

// LoopConfig is one loop's parameters: where it works, what it may dispatch, and how it
// spends.
type LoopConfig struct {
	// ContextDAG enables context briefs, cache updates and compaction for this loop.
	ContextDAG bool
	// GetEnv reads the environment variables the loop consults in process (TILLR_RUN_BIN for
	// designer compaction); nil reads the process environment.
	GetEnv func(string) string
	// DiagnosisProbe optionally overrides or enables Tier 1 pre-admission probing
	// during planning. Nil uses the default agentless probe when staging with LaneStager.
	DiagnosisProbe func(DiagnosisProbeSpec) DiagnosisProbeResult
	// ActionBaseEnv is the environment (NAME=value entries) post-landing actions such as the
	// roll start from; nil starts them from this process's environment.
	ActionBaseEnv []string
	// ChildEnv is per-instance environment (NAME=value entries) merged over this
	// process's environment for capability probes, conflict checks, and lane-base git calls.
	ChildEnv []string
	// ConfigDir is the per-user tillr configuration directory seat profiles resolve in;
	// empty resolves it from TILLR_CONFIG_DIR, XDG_CONFIG_HOME and HOME.
	ConfigDir string
	// ResolveLowerPolicy re-walks policy sources below a removed seat_profile override.
	ResolveLowerPolicy func() (LowerPolicySelection, error)
	// LiveScale lets an operator override the startup ordinary lane pool in the store.
	LiveScale bool
	// ExpressDefault is the per-user or environment express cap below repository settings.
	// Nil preserves the built-in ratio default.
	ExpressDefault *int
	// ExplicitLanes is the --max-agents (or alias --lanes) count explicitly passed on the CLI, or nil when omitted.
	// On a fresh LiveScale start (TILLR_RESTART_REQUEST unset), it replaces any saved
	// ordinary_lanes target in drain_runtime_config rather than being overridden by it.
	ExplicitLanes *int
	// MinLanes is the --min-lanes floor explicitly passed on the CLI (or in tests), or nil when omitted.
	// On a fresh LiveScale start, it persists min_lanes in drain_runtime_config and sets the AIMD / host-pressure floor.
	MinLanes    *int
	PostLanding settings.Settings
	// CheckLoopHooks replaces checker process, reader, sandbox, and backoff seams in tests.
	CheckLoopHooks checkloop.Hooks
	// ToolName is the --tool profile the settings were resolved with; a trunk reload
	// resolves the same profile again so the drain keeps its tool's roadmaps and owns.
	ToolName string
	// ScopeLock is the drain's cooperative [scope] owns lease. Nil when the drain is not
	// leasing (--check, or a loop built without one); a trunk reload re-points it at owns.
	ScopeLock *scopelock.Lock
	// TrunkBranch overrides the landing branch; empty reads PostLanding or .tillr.toml.
	TrunkBranch string
	// CandidateSizeLimits comes from repository settings; nil uses the built-in defaults.
	CandidateSizeLimits *settings.CandidateSizeLimits
	// MigrateOwnerQuestions converts only existing owner decisions, through ordinary
	// command runs and the design gate, then exits without dispatching other work.
	MigrateOwnerQuestions bool
	// DomainPolicy holds the pre-compiled immutable EffectivePolicy for this loop.
	DomainPolicy *tillrpolicy.EffectivePolicy
	// Root is the repository the loop stages lanes from and lands onto. It is the main
	// checkout, and its refs and worktrees are the boundary every run is bracketed by.
	Root string
	// Store is the store the loop reaps and plans from. It must not live inside a run's
	// bracket: `run exec` writes it by design, so the loop never names it to the boundary
	// check (see BoundarySpec.Store).
	Store string
	// GateResultsStore overrides `<git-common-dir>/tillr-gate/results` when tests place
	// disabled-check markers outside Root's git directory.
	GateResultsStore string
	// LaneRoot is the directory the lanes' worktrees live under: lane `lane-1` is
	// <LaneRoot>/lane-1, which is also the lane directory `run exec` writes its log into.
	LaneRoot string
	// Lanes is the lane ids the loop may dispatch onto, in the order a tick prefers them.
	Lanes []string
	// ItemWorktrees plans dispatches into item-owned directories (<LaneRoot>/<item-id>)
	// instead of pool lanes. Off by default; pool lanes in Lanes still supply the
	// running-agent limit count.
	ItemWorktrees bool
	// ClassifyUnanchored classifies write_paths for unanchored repository requests (Pass.ClassifyUnanchored).
	ClassifyUnanchored bool
	// DisableFilingRead skips the pre-worker filing flaw reader in tests whose mock Steps
	// do not simulate filing-read.json.
	DisableFilingRead bool
	// FlakeJudge optionally overrides the default diff-vs-test flake judgment.
	FlakeJudge func(context.Context, flakequarantine.JudgmentInput) (flakequarantine.JudgmentResult, error)
	// WorktreeCountOverride optionally overrides [worktrees] max_count (--worktree-count).
	WorktreeCountOverride int
	// WorktreeDiskBudgetOverride optionally overrides [worktrees] disk_budget_bytes (--worktree-disk-budget).
	WorktreeDiskBudgetOverride int64
	// BackoffBase is the wait before the next attempt after the first consecutive
	// infrastructure failure; each further one doubles it up to BackoffCap. 0 is
	// DefaultBackoffBase. It is a wait, never a stop: the ruling's answer to a repeated
	// fault is to report it and try again, because the pile still holds work.
	BackoffBase time.Duration
	// MaxConcurrentTriage (max_concurrent_triage) caps concurrent alert triage runs
	// dispatched outside build lanes. Zero uses defaultMaxConcurrentTriage (2).
	MaxConcurrentTriage int
	// TriageMaxTurns caps worker turns for watch-triage runs. Zero uses
	// DefaultTriageMaxTurns (15).
	TriageMaxTurns int
	// TriageCooldown debounces watch-triage dispatch for alerts, rule/subject
	// pairs, or items recently triaged within the window. Zero uses
	// DefaultTriageCooldown (10m).
	TriageCooldown time.Duration
	// MaxConcurrentGates (--max-concurrent-gates) caps concurrent ordinary heavy
	// candidate gates. Zero uses DefaultMaxConcurrentGates (4). Fast/docs-only
	// gates use a dedicated fast pool, and express/trunk-repair gates also have
	// dedicated reserved slots.
	MaxConcurrentGates int
	// WatchRules optionally supplies pre-loaded watch rules for alert triage dispatch.
	// Nil loads shipped + repository rules from disk.
	WatchRules []watch.Rule
	// WatchRulesDir optionally overrides <Root>/config/tillr/watch when loading rules.
	WatchRulesDir string
	// TriageTemplate optionally overrides brief-template-triage.md path resolution.
	TriageTemplate string
	// StorePollInterval bounds the fallback wait before reconciling the store
	// when no notification arrives. Zero selects DefaultFallbackPollInterval
	// (15 s); it never bounds the amount of work.
	StorePollInterval time.Duration
	// HostCPUPSIThreshold pauses/backs off new lane launches when
	// /proc/pressure/cpu some avg10 exceeds this percentage (e.g. 40.0).
	// Zero disables CPU PSI dispatch throttling so hermetic tests do not
	// flake on a loaded host.
	HostCPUPSIThreshold float64
	// HostLoadThrottle pauses/backs off new lane launches when 1-minute host
	// loadavg exceeds runtime.NumCPU(). False by default so hermetic tests do
	// not flake on a loaded host.
	HostLoadThrottle bool
	// HostPSIThrottleBackoff sets the base backoff duration when host CPU PSI
	// or loadavg throttling trips. Zero uses DefaultHostPSIThrottleBackoff (5s).
	HostPSIThrottleBackoff time.Duration
	// ReadHostPressure optionally overrides aimd.ReadHostPressure in tests.
	ReadHostPressure func() aimd.HostPressure
	// NoNotify disables local relay subscription and auto-start, relying on
	// StorePollInterval fallback polling only (--no-notify, D-SN6, D-SN7).
	NoNotify bool
	// NotifyBin overrides the `tillr` binary invoked when auto-starting
	// `tillr notify serve`. Empty resolves a sibling `tillr` or PATH.
	NotifyBin string
	// NotifyIdleExit overrides the --idle-exit duration passed when
	// auto-starting `tillr notify serve`. Zero selects notify.DefaultIdleExit.
	NotifyIdleExit time.Duration
	// GateBudget is the bound on the gate's own wall time for one tick. 0 is
	// DefaultGateBudget, which is the one place the budget is stated; this field exists so a
	// test can measure the overrun path with a bound it can cross, and a face that never sets
	// it is reading the statement rather than a second copy of the number.
	GateBudget time.Duration
	// StageTimeout bounds the wall time of one lane stage operation. Zero selects
	// DefaultStageTimeout.
	StageTimeout time.Duration
	// Policy is the backend policy a dispatch's run.request is built from.
	Policy *Policy
	// PolicyRef enables content-checked reloads at the start of each pass.
	PolicyRef string
	// PolicySource, PolicyProfile, PolicyProfiles, and PolicyProfileRefs record how
	// PolicyRef (and any ordered profile list) were selected for PolicyState and startup validation.
	PolicySource      string
	PolicyProfile     string
	PolicyProfiles    []string
	PolicyProfileRefs []string
	// ProfilePolicies optionally supplies preloaded policies for the ordered profile list.
	ProfilePolicies []*Policy
	// LanesSource describes where the initial ordinary lane count came from when not from CLI or saved target.
	LanesSource string
	// StartOptions records every resolved loop start option and its source for PolicyState.
	StartOptions []StartOption
	// QuestionsCmd is the program that answers Vantage's index, cached lazily for each
	// trunk commit and discarded when the trunk moves. Empty is
	// DefaultIndexCommand, and a program that is not there holds the affected items with
	// `questions-unknown` rather than dispatching them.
	QuestionsCmd []string
	// QuestionsIndex overrides the shadow watcher's saved Vantage index path.
	// It does not replace the pass's trunk-bound question cache.
	QuestionsIndex string
	// VantageURL and VantageRepo are handed over at startup for reply confirmation.
	// Empty values disable confirmation; this check never reads settings.
	VantageURL           string
	VantageRepo          string
	WorkflowDefaults     map[string]string
	DefaultNodeTimeoutMS int
	Comments             *settings.Comments
	// Restart enables explicit requests to replace this loop's process in place.
	Restart *RestartConfig
	// ExitWhenDrained opts out of the default wait when nothing is dispatchable.
	ExitWhenDrained bool
	// ExitOnStalled opts out of the default wait when nothing is dispatchable, no
	// run is in flight, and admitted work remains held/stalled. When unset, the
	// loop preserves its default non-exiting daemon behavior.
	ExitOnStalled bool
	// Steps is what the loop drives.
	Steps Steps
	// CompactionScout overrides the production topic-overview scout runner; tests supply a stub.
	CompactionScout contextdag.ScoutRunner
	// Stage prepares each dispatch's lane directory before it runs: the worktree, the
	// brief, the fence and the base sha. It is required, because a tick that dispatches
	// without it launches an adapter with no brief — which is what the live canary did, and
	// every adapter refused it in a tenth of a second.
	Stage Stager
	// Now is the loop's clock, injected so a test's store and boundary agree.
	Now func() time.Time
	// Report is where the loop writes its one line per event. A nil report discards.
	Report io.Writer
	// CgroupMountRoot and ProcSelfCgroupPath override /sys/fs/cgroup and
	// /proc/self/cgroup for tests of process priority initialization.
	CgroupMountRoot    string
	ProcSelfCgroupPath string
	// PostGateReaders replaces the launcher of post-gate reader sessions
	// (docs/design/tillr-review-rules.md, Section 7) and returns a session's raw verdict.
	// Nil launches read-only runs through the backend policy, and post-gate review then
	// runs only when the policy names a compliance seat.
	PostGateReaders func(ctx context.Context, c Candidate, s postgatereview.Session) ([]byte, error)
	// reviewBooks are the layered compliance rulebooks, loaded on first use and reloaded
	// when a trunk landing changes .tillr.toml or the compliance directory.
	reviewBooks       []reviewrules.Rulebook
	reviewBooksLoaded bool

	// Per-instance test seams (nil in production).
	RemoveEndedDir         func(path string) error
	EndedLaneQuery         func(query string, args []any)
	GatheredHooks          runhistory.GatheredHooks
	PendingHistoryFoldHook func()
	// afterPhase1Proof, when set, runs between phase 1 (the carried-head proof) and phase 2
	// (the mutations that follow it in stageDispatches). Tests use it to change the world the
	// proof read, to show phase 2 acts on the proved verdict.
	afterPhase1Proof func(Decision, carriedProof)
	RepeatReading    func()
	ClassifyCheck    func(checkresult.Observation) checkresult.Result
	ProcScans        *atomic.Int64
	TmpUsagePath     string
	TmpUsageStatfs   func(string) (TmpStatfs, error)
	TmpUsageSweep    func(string) error
	BridgeBin        string
	// LiveRunWorkers, CurrentLoopOwner, and ProcessInCheckout replace the process probes
	// for this loop only (nil uses the package defaults in procguard_bridge.go).
	LiveRunWorkers    func(path, id string, here *LoopOwner) ([]*runFaceOwner, error)
	CurrentLoopOwner  func() (*LoopOwner, error)
	ProcessInCheckout func(p *runFaceOwner, path string) (bool, error)
}

func (l *Loop) classifyCtx(ctx context.Context) context.Context {
	if l != nil && l.cfg.ClassifyCheck != nil {
		return withClassifyCheck(ctx, l.cfg.ClassifyCheck)
	}
	return ctx
}

// liveRunWorkers, currentLoopOwner, and processInCheckout route the process probes
// through LoopConfig; a nil seam uses the package default.
func (l *Loop) liveRunWorkers(path, id string, here *LoopOwner) ([]*runFaceOwner, error) {
	if l != nil && l.cfg.LiveRunWorkers != nil {
		return l.cfg.LiveRunWorkers(path, id, here)
	}
	return liveRunWorkers(path, id, here)
}

func (l *Loop) currentLoopOwner() (*LoopOwner, error) {
	if l != nil && l.cfg.CurrentLoopOwner != nil {
		return l.cfg.CurrentLoopOwner()
	}
	return currentLoopOwner()
}

func (l *Loop) processInCheckout(p *runFaceOwner, path string) (bool, error) {
	if l != nil && l.cfg.ProcessInCheckout != nil {
		return l.cfg.ProcessInCheckout(p, path)
	}
	return processInCheckout(p, path)
}

// LoopResult is what the loop did and why it stopped.
//
// Its field names are the file's field names too: the loop writes it as the payload of the
// `drain.loop` record at <root>/.tillr/loop/drain-<stamp>.json (LoopResultFile), so an
// operator asking "why did it stop" reads the same words the caller's exit status was
// derived from.
type LoopResult struct {
	FirstGeneration string `json:"first_generation,omitempty"`
	LastGeneration  string `json:"last_generation,omitempty"`
	// Stop is the stop reason, one of the Stop* constants.
	Stop string `json:"stop"`
	// Ticks is the number of complete ticks.
	Ticks int `json:"ticks"`
	// Dispatched is the number of runs the loop started.
	Dispatched int `json:"dispatched"`
	// Landed is the number of candidates the loop landed.
	Landed int `json:"landed"`
	// TrunkAcquitted is the number of gate failures replayed onto the base and found to be
	// the trunk's, not the candidate's. Each one filed or reused one fixer and wrote no
	// failing verdict.
	TrunkAcquitted int `json:"trunk_acquitted,omitempty"`
	// RollingGreen and RollingRed count the rolling-tier runs this loop made: a green one
	// advanced the watermark, a red one filed the fixer for the tip and advanced nothing.
	RollingGreen int `json:"rolling_green,omitempty"`
	RollingRed   int `json:"rolling_red,omitempty"`
	// Rejected counts refused candidate examinations in this result, not lifetime run IDs.
	// Refusals record a `drain.refusal` event, never an item verdict.
	Rejected        int `json:"rejected"`
	countedRefusals map[refusalExamination]struct{}
	// Candidates is the number of runs that committed a candidate. Every one of them is
	// a run the fence, the gate or the land judged; a run that produced no commit is not
	// a candidate. It is the denominator that makes a repeated refusal measurable: a run
	// that has landed nothing has refused every candidate it produced, and Candidates
	// says how many that is.
	Candidates int `json:"candidates"`
	// RefusedSteps counts the refusals by the step that made them (`fence`, `gate`,
	// `land`, `no-op`), so a reader can tell a fence that admits nothing from a gate that
	// fails everything. It is the evidence a repeated refusal is built from.
	RefusedSteps map[string]int `json:"refused_steps,omitempty"`
	// RefusedItems is the items the loop's refusals left in the queue, in the order they
	// were refused and without repeats. It is the blast radius a person has to look at.
	RefusedItems []string `json:"refused_items,omitempty"`
	// RepeatedRefusal is set when the loop landed nothing and refused every run it
	// produced. It is a report and not a stop (see refusal.go), and it is the field that
	// keeps a drain that has never landed from reading like a drain that is merely
	// unlucky.
	RepeatedRefusal *RepeatedRefusal `json:"repeated_refusal,omitempty"`
	// InfraFailures is the number of infrastructure-class attempts the loop saw, across
	// all ticks, reset by a candidate. It is reported here and drives the backoff between
	// attempts; it never stops the loop.
	InfraFailures int `json:"infra_failures"`
	// SpendUSD sums the spend observed by this loop, for new work and work carried over.
	// Only reported prices contribute; CostUnknown counts the missing prices.
	SpendUSD     float64     `json:"spend_usd"`
	StartedSpend SpendTotals `json:"spend_started_in_loop"`
	CarriedSpend SpendTotals `json:"spend_carried_over"`
	spendRecords map[string]run.Record
	spendCarried map[string]bool
	// Tokens sums reported tokens in the started and carried groups.
	Tokens int64 `json:"tokens"`
	// SpendUnknown counts missing token measurements, and CostUnknown missing
	// prices, including wholly unreported runs. Each example names one missing
	// measurement instead of treating an absent measurement as zero.
	SpendUnknown        int    `json:"spend_unknown"`
	SpendUnknownExample string `json:"spend_unknown_example,omitempty"`
	CostUnknown         int    `json:"cost_unknown"`
	CostUnknownExample  string `json:"cost_unknown_example,omitempty"`
	// Detail names what stopped the loop when the reason alone does not: the boundary
	// paths of a violation, or the item and class of a broken harness.
	Detail          string           `json:"detail"`
	StopItemID      string           `json:"stop_item_id,omitempty"`
	StopStep        string           `json:"stop_step,omitempty"`
	StopExplanation *StopExplanation `json:"stop_explanation,omitempty"`
	// ExitCode is the status the process answered with, written for StopFault, where the
	// fault's own code (a policy that will not load is usage, a store that will not open is
	// incompatible) is the fact a reader cannot derive from the reason. A clean stop omits
	// it: there the reason is the answer, and 0 is not a status anyone needs to read.
	ExitCode int `json:"exit_code,omitempty"`
	// Sync is the latest document sync outcome. SyncedSHA names the trunk commit
	// whose documents were synced before planning. Both are absent before a sync.
	Sync      *SyncOutcome `json:"sync,omitempty"`
	SyncedSHA string       `json:"synced_sha,omitempty"`
	// Build is the binary that wrote this result. It is a pointer so a record written by a
	// loop that could not identify itself omits the field, which a reader draws as a build
	// that cannot be named rather than as a build with nothing to say (build.go).
	Build *BuildStamp `json:"build,omitempty"`
}

// Loop supervises per-item passes (docs/reference/tillr-drain-successor.md#one-pass-and-compare-and-swap-application).
// Dispatch, settlement and judgment each claim their resource before launching an
// independent worker. Terminal outcomes are read from the store; completion channels
// are only this process's wake triggers. Each run retains its own boundary bracket.
type loopTelemetryTrackers struct {
	asyncProcessCPUTracker
	systemCPU systemCPUTracker
	upkeep    *upkeep.Telemetry
}

// restartObservers exposes restart decisions to tests without running a second pass.
type restartObservers struct {
	restartTickArriveObs   func()
	restartTickDoneObs     func(coalesced bool)
	restartWaitObs         func()
	restartDispatchHeldObs func(itemID string)
}

type Loop struct {
	liveLanes atomic.Pointer[[]string]
	// dispatchDeclines counts claim-time dispatch declines recorded by this loop; a pass compares
	// it across one plan to tell a declined plan from a stale one.
	dispatchDeclines atomic.Int64
	// stateChangedDeclines counts the declines among them that report a stale plan
	// (declineStateChanged); a pass re-plans after one instead of waiting for a trigger.
	stateChangedDeclines atomic.Int64
	scale                scaleState   // saved express target and the scale-pause gate
	laneOfferMu          sync.RWMutex // orders target publication against claims
	passReports          struct {
		alarms           []string        // Previous pass's display, not an availability input.
		terminalEndSkips map[string]bool // Already-reported endRuns skip lines on terminal items.
	}
	actors                 bgactors.State
	endingCapabilities     map[string]string
	rollAction, pushAction landingAction
	rollChecking           atomic.Int32
	greenPushAtStart       atomic.Bool
	ownerMigrationItem     string
	laneBootstrapReported  bool
	staleRunsRepaired      bool
	orderWorkRetired       bool // pass-owned check for interrupted pre-upgrade recorder work
	releasedHoldsChecked   bool // pass-owned check for prior hold reasons released on this start
	// staleBaseChecked holds the owner conflicts already read for a stale base in this
	// process: a conflict's run base and dispatch record never change, so one read answers.
	staleBaseChecked      map[string]bool
	gatePolicy            GatePolicy
	domainPolicy          *drainpolicy.Holder
	restartMu             sync.Mutex
	restartReplaced       atomic.Bool
	stopInheritedReaper   func()
	restartMechanical     sync.RWMutex
	restartGateMu         sync.Mutex
	restartPendingWait    chan struct{} // non-nil while a restart not deferred by post-landing actions is pending; closed when answered or action-deferred
	restartAnswerGen      uint64        // incremented whenever restartPendingWait is cleared
	restartHoldWaiting    bool          // true while a pending restart is waiting for an active trunk proof or existing restartMechanical holds to drain
	restartSettlements    atomic.Int32  // admitted gate/landing holds currently blocking exec
	activeGatesMu         sync.Mutex
	activeGates           map[*activeGate]struct{}
	baseReplayMu          sync.Mutex
	activeBaseReplays     int
	baseReplayFlights     map[baseReplayFlightKey]*baseReplayFlight
	splitClosing          splitClosingState
	fixerWaitMu           sync.Mutex
	forkRebaseMu          sync.Mutex
	landLockHolds         []int64
	landLockUnmeasured    int
	heavyState            heavyproof.State // heavy-proof and revert bookkeeping
	settingsMu            sync.RWMutex
	settingsUnreadableTip string
	cfg                   LoopConfig
	// mu guards worker-side infrastructure bookkeeping and report measurements.
	// Each examination has its own result, transferred to the pass at completion.
	mu      sync.Mutex
	loopCtx context.Context
	// trunkState holds the trunk-history bookkeeping: retention pinning, the
	// unmapped-landing rewrite cache and the newest landed tip, each guarded inside it.
	trunkState  trunkland.HistoryState
	endedLaneMu sync.Mutex
	endedLanes  endedLaneHistory
	// reportMu serializes the loop's report writes, so a caller's io.Writer need not be
	// safe for concurrent use.
	reportMu sync.Mutex
	// busyWritesMu guards pendingBusyWrites, which holds writes refused as SQLITE_BUSY
	// until the next successful store write commits them as StoreBusyKind events.
	busyWritesMu      sync.Mutex
	pendingBusyWrites []StoreBusyFact
	// infraStreak is the run of consecutive infrastructure-class attempts. A candidate
	// attempt — pass or fail — resets it. It is the exponent of the backoff the loop waits
	// between attempts when it cannot dispatch anything, and it is not a stop condition:
	// the pile is the only throttle.
	infraStreak int
	// laneConditions is each lane a lane-owned staging refusal took out of rotation this
	// session (lane_rotation.go), and laneRefusedNow says the current staging refused its
	// lane, so the pass offers the item another. laneMu guards rotation state;
	// mu guards the staging flags and active-run bookkeeping.
	laneMu               sync.Mutex
	laneConditions       map[string]*laneCondition
	laneConditionsLoaded bool
	laneRefusedNow       bool
	// replanning is true while a pass re-plans after a refused claim: lanes that pass
	// took out of rotation are not re-checked until the next pass.
	replanning bool
	// infraLines is the last infrastructure-class staging line printed per item and lane,
	// so a refusal that repeats unchanged on every pass is printed once.
	infraLines map[string]string
	// gateBudget is the resolved bound on a tick's gate wall time: cfg.GateBudget when it
	// named one, DefaultGateBudget otherwise.
	gateBudget time.Duration
	activity   loopActivity
	// build is the binary this loop is running, read once when the loop is built. It is
	// printed before the first tick and written into every result record, so a record names
	// the build that made it (build.go).
	build BuildStamp
	// held is the items this run holds because their own record refused staging, keyed by
	// item id. It is the loop's memory and not the store's: the durable record is the
	// `drain.refusal` event, and a fresh process that finds the record unchanged fails the
	// same way once more and holds it again — which costs a staging attempt and no tokens.
	// The planner never sees it, so the plan stays a pure function of the store; passPlans
	// applies it to the decisions it read back.
	//
	// It is written by staging and read by passPlans on the pass goroutine, so it
	// needs no lock.
	held            map[string]heldItem
	quotaMu         sync.Mutex
	policyMu        sync.RWMutex
	policyState     PolicyState
	policyRecorded  bool
	profilePolicies []*Policy
	// active owns only completion triggers, never terminal outcomes. Outcomes are
	// reconstructed from the store by the next pass or a replacement Loop.
	examinations  sync.WaitGroup
	active        map[string]bool
	activeItems   map[string]string // item -> local run or examination
	activeCancels map[string]context.CancelFunc
	stoppedRuns   map[string]bool
	completions   completionq.Queue[runCompletion]
	laneChanges   map[string]int
	stagingLanes  map[string]int
	// segmentEvidence is each settling run's uncommitted-work evidence as it stood before
	// its session was last continued (segmentRepeated).
	segmentEvidence  map[string]string
	runDurations     map[string]int64
	sessionID        string
	sessionMu        sync.Mutex
	sessionStarted   int64
	sessionNextPass  int64
	invariantTracker invariants.Tracker
	previousAnswers  string

	sessionInitialized   bool
	lastLoopPassAt       time.Time
	passTimer            *loopPassTimer
	beforeRecordLoopPass func()
	processCPUTelemetry  loopTelemetryTrackers
	// spendReport and tmpSweep are report-only or housekeeping work kept off the
	// synchronous startup and dispatch path; see backgroundtask.Task.
	spendReport backgroundtask.Task
	tmpSweep    backgroundtask.Task
	procRoot    string
	selfPID     int
	// keepWAL and walKeeper are the store's checkpoint owner, lastCheckpoint is the clock
	// reading of its last checkpoint, restartPending is whether that cycle left the log
	// unrestarted, notRestarted counts consecutive log.not-restarted outcomes, and
	// retryWait bounds how soon the next retry runs (0 for the next heartbeat, then backed
	// off up to CheckpointInterval; see openWALKeeper); sessionMu guards all six.
	// missedRestarts, reportedLogFrames and reportedLockError are the heartbeat goroutine's
	// own. beforeCheckpoint and checkpointed are test seams, run just before and just after
	// each heartbeat checkpoint.
	keepWAL           bool
	walKeeper         *store.CheckpointOwner
	lastCheckpoint    time.Time
	restartPending    bool
	notRestarted      int
	retryWait         time.Duration
	missedRestarts    int
	reportedLogFrames int
	reportedLockError bool
	beforeCheckpoint  func()
	checkpointed      func(store.Checkpointed)
	// sessionStop cancels Run's context as an operator stop when drain_sessions
	// records stop_requested > 0.
	sessionStop func()
	// beforeSessionOpen is a test seam, run just before a session write opens the store,
	// with whether that open creates and migrates it.
	beforeSessionOpen func(create bool)
	// idleWait.detail retains all holds, not just the five printed examples, so
	// a changed reason outside the summary still reports a changed queue.
	// planRows and planDocsGen identify the store rows and document generation
	// of the latest full plan, guarded by mu. planActionableSeq is the newest
	// actionable event head in that same plan snapshot.
	idleWait struct {
		detail               string
		zeroProgressFrontier int64
		zeroProgressEventSeq int64
		zeroProgressReplans  int
		zeroProgressKnown    bool
		planRows             *idleStoreRows
		planDocsGen          int64
		planActionableSeq    int64
		nextExpiry           time.Time
		active               atomic.Bool
		snapMu               sync.RWMutex
		snap                 *idlePlanState
		lastPresenceSweepAt  time.Time
		vetoMu               sync.Mutex
		vetoPhase            string
		vetoReason           string

		fpMu             sync.Mutex
		fpReader         *store.Store
		fpStorePath      string
		fpDataVersion    int64
		fpHasDataVersion bool
		fpRows           idleStoreRows
		fpSeq            int64
		fpHasTriage      bool
		fpTriageDV       int64
		fpHasTriageDV    bool
		fpOutsideWork    bool
		fpOutsideWorkDV  int64
		fpHasOutsideWork bool
		fpLaneScaleDV    int64
		fpHasLaneScale   bool
		fpQueries        atomic.Int64
		fpCacheHits      atomic.Int64
	}
	idleState                *idlePlanState
	hasAnswers               bool
	pollOnly                 bool // test seam: suppress accelerators, retain store polling
	triggerNotify            *triggerNotify
	triggerTimer             func(time.Duration) (<-chan time.Time, func())
	notifyStartRelay         func(context.Context, string, time.Duration) error
	notifyFrameObs           func(notify.Frame)
	examineWake              chan struct{}
	examineCoordinatorActive bool
	activeBrackets           map[string]bool
	examiningRuns            map[string]bool
	examiningItems           map[string]int
	stageLaunch              stagelaunch.State
	gateLand                 gateland.State
	triageMu                 sync.Mutex
	triageWG                 sync.WaitGroup
	triageActive             map[string]string // runID -> slotName
	triageSlots              map[string]bool   // in-use "triage-1".."triage-<N>"
	triageWake               chan struct{}
	triageRT                 triageRuntime
	workers                  sync.WaitGroup
	examineTimer             func(time.Duration) (<-chan time.Time, func())
	// heartbeatClock is a test seam: when set, the heartbeat waits on the ticker it
	// returns instead of a wall-clock one, so a test decides when each tick happens.
	heartbeatClock func() heartbeatTicker
	// sessionOptions are the open options the session refresh uses; a test sets a zero
	// busy timeout to meet a held write lock without waiting out the default one.
	sessionOptions []store.OpenOption
	// keeperOpen lets tests shorten the checkpoint writer's SQLite lock wait.
	keeperOpen func(context.Context, string) (*store.CheckpointOwner, error)

	// pollReaderMu guards pollReaderEnabled and pollReader, the persistent
	// read-only store handle shared by stop/restart polling during Run.
	pollReaderMu      sync.RWMutex
	pollReaderEnabled bool
	pollReader        *store.Store
	pollOpenRead      func(context.Context, string, ...store.OpenOption) (*store.Store, error)
	stopQueryObs      func()
	restartClock      func() heartbeatTicker
	restartObservers
	restartPollMu   sync.Mutex
	lastRestartPoll time.Time
	restartCache    restartFingerprintCache
	// Document inputs belong to the pass goroutine, never its asynchronous workers.
	nonLanding       bool
	syncedSHA        string
	syncClearSeq     int64
	questions        QuestionSource
	ownerAnswerMu    sync.Mutex
	ownerAnswerBlobs map[string]string
	priority         *ProcessPriority
}

// loopActivity groups the counters used to distinguish a busy daemon from an
// idle one. mu guards the local counts and readiness flag; the generation also
// covers gate trackers that already have their own locks.
type loopActivity struct {
	gatesInFlight                      int // candidate gate concurrency for stall handling
	workers, detachedGates, otherGates int
	ready                              bool
	generation                         atomic.Uint64
}

func (l *Loop) trackPressureActivity(count *int) func() {
	l.mu.Lock()
	*count++
	l.activity.generation.Add(1)
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		*count--
		l.activity.generation.Add(1)
		l.mu.Unlock()
	}
}

// ActivitySnapshotProvider watches the executors owned by this loop. Check for
// detached processes from a previous loop before starting it; once those are gone,
// local activity accounting avoids a recurring process-table scan on idle drains.
func (l *Loop) ActivitySnapshotProvider() func() pprofsock.ActivitySnapshot {
	var mu sync.Mutex
	checkInherited := l.cfg.Store != ""
	if checkInherited {
		live, _, err := liveRunProcessIDs(l.cfg.Store)
		checkInherited = err != nil || len(live) > 0
	}
	return func() pprofsock.ActivitySnapshot {
		mu.Lock()
		defer mu.Unlock()
		generation := l.activity.generation.Load()
		l.mu.Lock()
		workers, gates, ready := l.activity.workers, l.activity.detachedGates+l.activity.otherGates, l.activity.ready
		l.mu.Unlock()
		if !ready {
			return pprofsock.ActivitySnapshot{}
		}
		if checkInherited && workers == 0 && gates == 0 {
			live, _, err := liveRunProcessIDs(l.cfg.Store)
			if err != nil || len(live) > 0 {
				// A detached run marker can belong to a worker or a gate.
				return pprofsock.ActivitySnapshot{}
			}
			checkInherited = false
		}
		l.baseReplayMu.Lock()
		gates += l.activeBaseReplays
		l.baseReplayMu.Unlock()
		if l.heavyInFlight() {
			gates++
		}
		return pprofsock.ActivitySnapshot{Workers: workers, Gates: gates, Generation: generation, OK: generation == l.activity.generation.Load()}
	}
}

func (l *Loop) isActive(runID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.active[runID] || l.stageLaunch.HasRun(runID) || l.examiningRuns[runID] || l.gateLand.HasRun(runID)
}

func (l *Loop) inFlightRunIDs() map[string]bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	seen := make(map[string]bool, len(l.active)+len(l.activeBrackets)+l.stageLaunch.RunCount()+len(l.examiningRuns)+l.gateLand.RunCount())
	for id := range l.active {
		seen[id] = true
	}
	for id := range l.activeBrackets {
		seen[id] = true
	}
	for id := range l.stageLaunch.Stage.Runs {
		seen[id] = true
	}
	for id := range l.stageLaunch.Launch.Runs {
		seen[id] = true
	}
	for id := range l.examiningRuns {
		seen[id] = true
	}
	for id := range l.gateLand.Gate.Runs {
		seen[id] = true
	}
	for id := range l.gateLand.Land.Runs {
		seen[id] = true
	}
	return seen
}

func (l *Loop) activeCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	seen := make(map[string]struct{}, len(l.active)+l.stageLaunch.RunCount()+len(l.examiningRuns)+l.gateLand.RunCount())
	for id := range l.active {
		seen[id] = struct{}{}
	}
	for id := range l.stageLaunch.Stage.Runs {
		seen[id] = struct{}{}
	}
	for id := range l.stageLaunch.Launch.Runs {
		seen[id] = struct{}{}
	}
	for id := range l.examiningRuns {
		seen[id] = struct{}{}
	}
	for id := range l.gateLand.Gate.Runs {
		seen[id] = struct{}{}
	}
	for id := range l.gateLand.Land.Runs {
		seen[id] = struct{}{}
	}
	return len(seen)
}

func (l *Loop) dispatched(result *LoopResult) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return result.Dispatched
}

func (l *Loop) addDispatched(result *LoopResult) {
	l.mu.Lock()
	result.Dispatched++
	l.mu.Unlock()
}

// heldItem binds a staging refusal to the content the loop held. The clock
// still orders explicit retries and lane restorations, and is the fallback
// when the content version could not be read at the time of the refusal.
type heldItem struct {
	reason         string
	at             time.Time
	contentVersion string
}

// NewLoop validates a configuration and answers the loop it describes. Everything it
// refuses is a configuration the loop cannot honour, refused before a tick runs rather
// than discovered mid-run.
func NewLoop(cfg LoopConfig) (*Loop, error) {
	if cfg.Root == "" {
		return nil, Usagef("the loop needs --root <repository>: the checkout it stages lanes from and lands onto")
	}
	if err := checkloop.CompileRoot(cfg.Root); err != nil {
		return nil, Usagef("declared workflow: %v", err)
	}
	if cfg.Store == "" {
		return nil, Usagef("the loop needs --store <path>: the store it reaps and plans from")
	}
	if cfg.LaneRoot == "" {
		return nil, Usagef("the loop needs --lane-root <dir>: where the lanes' worktrees live")
	}
	if cfg.ExplicitLanes != nil && *cfg.ExplicitLanes < 0 {
		return nil, Usagef("the loop needs --max-agents N (N >= 0)")
	}
	if cfg.MinLanes != nil && *cfg.MinLanes < 0 {
		return nil, Usagef("the loop needs --min-lanes N (N >= 0)")
	}
	if cfg.LiveScale && cfg.Lanes == nil {
		cfg.Lanes = []string{}
	}
	if !cfg.LiveScale && len(cfg.Lanes) == 0 {
		return nil, Usagef("the loop needs at least one lane: a tick with no lane dispatches nothing")
	}
	if cfg.BackoffBase < 0 {
		return nil, Usagef("the loop needs a non-negative backoff base: it is the wait after an infrastructure failure, not a bound on the run")
	}
	if cfg.MaxConcurrentTriage < 0 {
		return nil, Usagef("the loop needs a non-negative max_concurrent_triage")
	}
	if cfg.TriageMaxTurns < 0 {
		return nil, Usagef("the loop needs a non-negative triage_max_turns")
	}
	if cfg.TriageCooldown < 0 {
		return nil, Usagef("the loop needs a non-negative triage_cooldown")
	}
	if cfg.MaxConcurrentGates < 0 {
		return nil, Usagef("the loop needs a non-negative --max-concurrent-gates")
	}
	if cfg.BackoffBase == 0 {
		cfg.BackoffBase = DefaultBackoffBase
	}
	if cfg.StorePollInterval < 0 {
		return nil, Usagef("the loop needs a non-negative store poll interval")
	}
	if cfg.StorePollInterval == 0 {
		cfg.StorePollInterval = DefaultFallbackPollInterval
	}
	if cfg.GateBudget < 0 {
		return nil, Usagef("the loop needs a non-negative gate budget: it bounds the gate's own wall time, not a run's")
	}
	budget := cfg.GateBudget
	if budget == 0 {
		budget = DefaultGateBudget
	}
	if cfg.Policy == nil && cfg.PolicyRef == "" && !CommandOnlyWorkflows(cfg.Root) {
		return nil, Usagef("the loop needs --policy <file>: no tick can build a run.request without one")
	}
	if cfg.Steps == nil {
		return nil, Usagef("the loop needs its steps: the run, gate, land and verdict programs it drives")
	}
	if cfg.Stage == nil {
		return nil, Usagef("the loop needs a stager: nothing else writes a lane's brief, fence and base sha, and an adapter launched without them refuses in its preflight")
	}
	if c := cfg.Comments; c != nil {
		cfg.VantageURL, cfg.VantageRepo = c.VantageURL, c.Repo
		if cfg.VantageRepo == "" {
			root, err := filepath.Abs(cfg.Root)
			if err != nil {
				return nil, Usagef("--root: %v", err)
			}
			cfg.VantageRepo = filepath.Base(root)
		}
	}
	gatePolicy, _, err := ReadGatePolicy(cfg.Root)
	if err != nil {
		return nil, err
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	var clockMu sync.Mutex
	now := cfg.Now
	cfg.Now = func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now() }
	if cfg.Report == nil {
		cfg.Report = io.Discard
	}
	// Read the process identity now, outside every store transaction; each later
	// claim and reap answers it from memory.
	if _, err := currentLoopOwner(); err != nil {
		return nil, err
	}
	if cfg.TrunkBranch == "" {
		if cfg.PostLanding.Trunk.Branch != "" {
			cfg.TrunkBranch = cfg.PostLanding.Trunk.Branch
		} else {
			cfg.TrunkBranch = trunkBranchFor(cfg.Root)
		}
	}
	if err := CheckTrunkBranchStore(context.Background(), cfg.Store, cfg.TrunkBranch); err != nil {
		return nil, err
	}
	buildStamp := readBuildStamp()
	if buildStamp.ScenarioRun == "" && cfg.GetEnv != nil {
		buildStamp.ScenarioRun = cfg.GetEnv(restart.ScenarioRunEnv)
	}
	if buildStamp.Digest == "" {
		return nil, Externalf("loop startup refused: executable digest is unavailable")
	}
	l := &Loop{
		gatePolicy:       gatePolicy,
		domainPolicy:     drainpolicy.NewHolder(cfg.DomainPolicy),
		cfg:              cfg,
		gateBudget:       budget,
		build:            buildStamp,
		held:             map[string]heldItem{},
		active:           map[string]bool{},
		activeCancels:    map[string]context.CancelFunc{},
		stoppedRuns:      map[string]bool{},
		laneConditions:   map[string]*laneCondition{},
		infraLines:       map[string]string{},
		laneChanges:      map[string]int{},
		staleBaseChecked: map[string]bool{},
		examineWake:      make(chan struct{}, 1),
		activeBrackets:   map[string]bool{},
		examiningRuns:    map[string]bool{},
		examiningItems:   map[string]int{},
		gateLand:         gateland.NewState(),
		triageActive:     map[string]string{},
		triageSlots:      map[string]bool{},
		triageWake:       make(chan struct{}, 1),
	}
	l.gateLand.GateSem = gateland.NewGateSemaphore(cfg.MaxConcurrentGates)
	l.stageLaunch.Ensure()
	if cfg.MinLanes != nil {
		floor := *cfg.MinLanes
		l.scale.minLanes.Store(&floor)
	}
	if cfg.PolicyRef != "" {
		p, raw, hash, err := readPolicyContentAt(cfg.Root, cfg.PolicyRef)
		if err != nil {
			return nil, err
		}
		loaded := []*Policy{p}
		for i := 1; i < len(cfg.PolicyProfileRefs); i++ {
			other, _, _, err := readPolicyContentAt(cfg.Root, cfg.PolicyProfileRefs[i])
			if err != nil {
				name := cfg.PolicyProfileRefs[i]
				if i < len(cfg.PolicyProfiles) {
					name = cfg.PolicyProfiles[i]
				}
				return nil, Usagef("profile %q (index %d of %d): %v", name, i, len(cfg.PolicyProfileRefs), err)
			}
			loaded = append(loaded, other)
		}
		if err := CheckQuotaGroups(loaded...); err != nil {
			return nil, err
		}
		for i, lp := range loaded {
			if i < len(cfg.PolicyProfiles) {
				lp.Profile = cfg.PolicyProfiles[i]
			}
			if len(loaded) > 1 {
				if err := lp.RefuseDispatch("policy " + lp.Ref); err != nil {
					return nil, err
				}
				if err := lp.CheckAdapters(cfg.Root); err != nil {
					return nil, Usagef("profile policy %d: %v", i+1, err)
				}
			}
		}
		l.cfg.Policy = p
		l.profilePolicies = loaded
		activeProfile := cfg.PolicyProfile
		if activeProfile == "" && len(cfg.PolicyProfiles) > 0 {
			activeProfile = cfg.PolicyProfiles[0]
		}
		if p.Profile == "" {
			p.Profile = activeProfile
		}
		why := ""
		if len(cfg.PolicyProfiles) > 1 {
			why = fmt.Sprintf("preferred profile (1/%d); all quota windows open", len(cfg.PolicyProfiles))
		} else if activeProfile != "" {
			why = "preferred profile; all quota windows open"
		}
		l.policyState = PolicyState{
			Ref:          cfg.PolicyRef,
			Source:       cfg.PolicySource,
			Profile:      activeProfile,
			Profiles:     append([]string(nil), cfg.PolicyProfiles...),
			ProfileIndex: 0,
			Summary:      p.EffectiveSummary(),
			Why:          why,
			Hash:         hash,
			DiskHash:     hash,
			Content:      string(raw),
			StartOptions: append([]StartOption(nil), cfg.StartOptions...),
		}
	} else if len(cfg.ProfilePolicies) > 0 {
		if err := CheckQuotaGroups(cfg.ProfilePolicies...); err != nil {
			return nil, err
		}
		l.profilePolicies = append([]*Policy(nil), cfg.ProfilePolicies...)
		if l.cfg.Policy == nil {
			l.cfg.Policy = l.profilePolicies[0]
		}
	}
	if l.cfg.Policy != nil && l.cfg.Policy.Root == "" && cfg.Root != "" {
		policyCopy := *l.cfg.Policy
		policyCopy.Root = cfg.Root
		l.cfg.Policy = &policyCopy
	}
	if cfg.Root != "" {
		for i, p := range l.profilePolicies {
			if p != nil && p.Root == "" {
				policyCopy := *p
				policyCopy.Root = cfg.Root
				l.profilePolicies[i] = &policyCopy
			}
		}
	}
	if l.cfg.Policy != nil {
		for _, name := range backendNames(l.cfg.Policy.Backends) {
			if err := checkAdapterCompaction(cfg.Root, l.cfg.Policy.Backends[name].Adapter); err != nil {
				return nil, Usagef("the policy's backend %q: %v", name, err)
			}
		}
	}
	for i, p := range l.profilePolicies {
		if p == nil {
			continue
		}
		for _, name := range backendNames(p.Backends) {
			if err := checkAdapterCompaction(cfg.Root, p.Backends[name].Adapter); err != nil {
				return nil, Usagef("profile policy %d backend %q: %v", i+1, name, err)
			}
		}
	}
	if err := l.selectStartupProfile(context.Background()); err != nil {
		l.reportf("loop: startup profile selection read no stored quota facts (%v); the preferred profile starts in force\n", err)
	}
	for _, diagnostic := range WorkflowDefaultDiagnostics(cfg.Root, cfg.WorkflowDefaults, l.cfg.Policy) {
		l.reportf("workflow-invalid: %s\n", diagnostic)
	}
	if steps, ok := l.cfg.Steps.(*ProcessSteps); ok {
		steps.activityLoop = l
	}
	return l, nil
}

// DomainPolicy returns the active immutable EffectivePolicy for the current pass.
func (l *Loop) DomainPolicy() *tillrpolicy.EffectivePolicy {
	if l == nil || l.domainPolicy == nil {
		return nil
	}
	return l.domainPolicy.Current()
}

// Run drives ticks until a stopping condition, and answers what happened.
//
// There is no budget in this loop: it runs while the pile has work it may dispatch, and it
// waits by default when the pile has nothing dispatchable. With ExitWhenDrained it stops
// when nothing is dispatchable and no lane is held (queue-drained),
// when an operator stops it (the context is canceled, which main wires to SIGINT/SIGTERM),
// when a lane it may dispatch onto is held with no expiry (lanes-leased), or on a fault it
// cannot route around. A lane on a finite lease is waited on, not stopped for. See
// docs/design/momentum-principle.md — the pile is the only throttle, and a limit on how much
// work the service may do is a limit on the pile, not on the service.
//
// A run error is not a stop: it is a step that could not be completed (a store that would
// not open, a git that would not answer), and the caller reads it as exit 5 unless it was
// classified. Every honest stop is a LoopResult with a reason, and the reason is written to
// disk before the caller is answered (recordResult), so a stop is readable after the process
// that made it is gone.
func (l *Loop) Run(ctx context.Context) (result LoopResult, err error) {
	startupStarted := time.Now()
	_, startupSpan := tlog.Start(ctx, tlog.DrainStart, tlog.Info, "loop_startup")
	defer func() { startupSpan.End(tlogOutcome(err)) }()
	var safetyStartupTime, documentStartupTime, laneStartupTime, actorSeedStartupTime time.Duration
	phaseStarted := startupStarted
	if err := AuthorizeCheckoutRoot(l.cfg.Root); err != nil {
		return faultResult(result, err)
	}
	// The running loop is the legitimate internal writer of refs/tillr/* (its settle pins);
	// the writer-lock check accepts it for as long as Run is active (D-LS8).
	defer boundaryPkg.EnterLoop()()
	l.startRemovalReaper()
	defer l.stopRemovalReaper()
	// One shared store handle for the run's lifetime: every open of the store inside it
	// leases the same writable pool instead of opening another.
	if release, leaseErr := store.Lease(ctx, l.cfg.Store); leaseErr == nil {
		defer release()
	}
	if rs, rerr := store.OpenRead(ctx, l.cfg.Store); rerr == nil {
		defer rs.Close()
	}
	l.mu.Lock()
	l.loopCtx = ctx
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.loopCtx = nil
		l.mu.Unlock()
	}()
	fmt.Fprintf(l.cfg.Report, "loop: build %s\n", l.build)
	l.priority = InitProcessPriority(l.cfg.Store, l.cfg.CgroupMountRoot, l.cfg.ProcSelfCgroupPath)
	defer func() {
		if l.priority != nil {
			_ = l.priority.Close()
		}
	}()
	if ps, ok := l.cfg.Steps.(*ProcessSteps); ok {
		ps.priority = l.priority
	}
	defer l.closeDetachedPool()
	l.reportf("%s\n", l.priority.LogLine())
	// Persist the spend accumulated during execution; never rescan history on exit.
	defer l.recordResult(&result)
	defer l.closeWALKeeper()
	defer l.endSession()
	if err := CheckTrunkWorktree(ctx, l.cfg.Root); err != nil {
		if stoppedByOperator(ctx, err) {
			result.Stop, result.Detail = StopOperatorStop, "the loop was asked to stop"
			return result, nil
		}
		return faultResult(result, err)
	}
	l.keepWALWhileRunning()
	if err := l.activateSchemaRoll(ctx); err != nil {
		return faultResult(result, err)
	}
	// A schema roll is acknowledged only after migration and installation.
	// Adopt before starting any new child, so inherited-child collection cannot
	// steal a status from this image's subprocess waiters.
	inPlaceRestart := l.getenv(restart.RequestEnv) != ""
	if err := l.adoptRestart(ctx); err != nil {
		return faultResult(result, err)
	}
	if l.stopInheritedReaper != nil {
		defer l.stopInheritedReaper()
	}
	if (l.cfg.Policy == nil || len(l.cfg.Policy.Backends) == 0) && !CommandOnlyWorkflows(l.cfg.Root) {
		return faultResult(result, Usagef("the loop has no usable policy"))
	}
	if err := l.recordEndingCapabilities(ctx); err != nil {
		if ctx.Err() != nil {
			result.Stop, result.Detail = StopOperatorStop, "the loop was asked to stop"
			return result, nil
		}
		return faultResult(result, err)
	}
	if err := l.refreshSession(ctx, l.cfg.Now().Add(PassInterval)); err != nil {
		if ctx.Err() != nil {
			result.Stop, result.Detail = StopOperatorStop, "the loop was asked to stop"
			return result, nil
		}
		return faultResult(result, err)
	}
	l.enablePollReader()
	defer func() {
		l.disableAndClosePollReader()
		l.closeIdleReader()
	}()
	if l.cfg.Root != "" {
		repoCfg, cfgErr := settings.ReadWithOverlay(l.cfg.Root)
		if cfgErr != nil {
			l.reportf("loop: ticket bridge configuration: %v\n", cfgErr)
		} else if len(repoCfg.Tickets.Bridges) > 0 {
			bridgeSup, supErr := ticketbridge.Start(ctx, ticketbridge.Options{
				Root:      l.cfg.Root,
				Store:     l.cfg.Store,
				BridgeBin: l.cfg.BridgeBin,
				Bridges:   repoCfg.Tickets.Bridges,
				Report:    l.reportf,
			})
			if supErr != nil {
				l.reportf("loop: ticketbridge supervisor: %v\n", supErr)
			} else if bridgeSup != nil {
				defer bridgeSup.Close()
			}
		}
	}
	ctx, cancelCause := context.WithCancelCause(ctx)
	l.mu.Lock()
	l.loopCtx = ctx
	l.mu.Unlock()
	cancel := func() { cancelCause(nil) }
	l.setSessionStop(func() { cancelCause(errStopRequested) })
	defer l.setSessionStop(nil)
	if stopped, err := l.stopRequested(ctx); err != nil {
		if stoppedByOperator(ctx, err) {
			result.Stop, result.Detail = StopOperatorStop, "the loop was asked to stop"
			return result, nil
		}
		return faultResult(result, err)
	} else if stopped {
		l.signalSessionStop()
		result.Stop, result.Detail = StopOperatorStop, "the loop was asked to stop"
		return result, nil
	}
	stopHeartbeat := l.keepSessionAlive(ctx, func() {
		l.markFaultExit()
		cancelCause(errHeartbeatFailed)
	})
	defer func() {
		// The heartbeat's failure is reported beside the error Run already has, labelled
		// as the heartbeat's, never in its place: replacing it hid what startup was doing.
		if heartbeatErr := stopHeartbeat(); heartbeatErr != nil {
			heartbeatErr = fmt.Errorf("session heartbeat: %w", heartbeatErr)
			if err != nil {
				heartbeatErr = errors.Join(err, heartbeatErr)
			}
			result, err = faultResult(result, heartbeatErr)
		}
		l.spendReport.Wait()
		l.tmpSweep.Wait()
	}()
	// Deferred calls run last-first: the end-runs sweep below runs after the
	// examinations are cancelled and drained, so a wall continuation an
	// examination was about to start cannot start after the sweep.
	defer func() {
		if stopErr := l.endRequestedRuns(); stopErr != nil {
			result, err = faultResult(result, stopErr)
		}
	}()
	defer func() {
		if (result.Stop == StopQueueDrained || result.Stop == StopQueueStalled) && ctx.Err() == nil {
			l.heavyState.WG.Wait()
		}
		cancel()
		// A worker-end handoff registers under mu only while its context is
		// live. Cross that admission point before joining the examinations.
		l.mu.Lock()
		l.mu.Unlock()
		// Judging workers own short-lived leases, not model lifetimes. Finish
		// their cancellation cleanup before this process exits.
		l.workers.Wait()
		l.examinations.Wait()
		if l.isFaultExit() && !l.nonLanding && l.cfg.Store != "" {
			_ = l.releaseRestartExaminations(context.Background())
		}
		l.heavyState.WG.Wait()
		l.triageWG.Wait()
		l.actors.WaitEarlyCuts()
		l.releaseTriageReceiver()
	}()
	// The result is written on every way out, including the failing one: a loop that stopped
	// on a store it could not open is a stop an operator needs the record of, and a file
	// written only on the clean path would answer "why did it stop" for everything except
	// the stops that matter most.
	if err := l.resolveStartupLaneCount(ctx, inPlaceRestart); err != nil {
		if stoppedByOperator(ctx, err) {
			result.Stop, result.Detail = StopOperatorStop, "the loop was asked to stop"
			return result, nil
		}
		return faultResult(result, err)
	}
	if err := l.resolveStartupSeatProfile(ctx, inPlaceRestart); err != nil {
		if stoppedByOperator(ctx, err) {
			result.Stop, result.Detail = StopOperatorStop, "the loop was asked to stop"
			return result, nil
		}
		return faultResult(result, err)
	}
	if len(l.policyState.StartOptions) > 0 {
		l.reportf("%s\n", FormatStartOptionsLine(l.policyState.StartOptions))
	}
	if line := l.ProfileStartLine(); line != "" {
		l.reportf("%s\n", line)
	}
	// Cost is observation only. An unavailable measurement is explicit, but
	// cannot withhold work that the planner would otherwise dispatch, so the
	// 24-hour window is read in the background and joined when the loop exits.
	l.spendReport.Trigger(func() {
		if window, err := spend.Read(ctx, l.cfg.Store, l.cfg.Now()); err != nil {
			l.reportf("loop: spend, last 24h: unavailable: %v\n", err)
			l.recordSideDutyFailure(ctx, "spend-report", fmt.Sprintf("loop 24h spend report unavailable: %v", err))
		} else {
			l.reportf("loop: %s\n", window)
			l.clearSideDutyFailure(ctx, "spend-report")
		}
	})
	l.checkBuildMetadata(ctx)
	if err := l.startDefinition(ctx); err != nil {
		return faultResult(result, err)
	}
	originCtx, originSup, originErr := l.startOriginWatch(ctx)
	if originErr != nil {
		return faultResult(result, originErr)
	}
	if originSup != nil {
		defer originSup.Close()
		ctx = originCtx
	}
	if err := l.ensureAuthorityDirs(ctx); err != nil {
		return faultResult(result, err)
	}
	// Runs that ended while no loop was running have no saved class yet.
	if err := RecordBackendOutcomes(ctx, l.cfg.Store); err != nil {
		return faultResult(result, err)
	}
	l.syncTriageReceiver()
	l.recoverStaleTriageClaims(ctx)
	l.reconcileOrphanedBaseReplays(ctx)
	if err := l.reconcileRecoveryEpisodes(ctx, l.cfg.Now().UTC()); err != nil {
		return faultResult(result, err)
	}
	if l.cfg.Store != "" && l.cfg.Root != "" {
		if db, err := store.Open(ctx, l.cfg.Store, false); err == nil {
			_, _ = candland.RecoverPublishingClaims(ctx, db, l.cfg.Root, l.cfg.Now())
			if blast, recErr := statepartition.EvaluateAndRecord(ctx, db, "drain-startup", l.cfg.Now()); recErr != nil {
				l.reportf("loop: startup reconciliation check failed: %v\n", recErr)
			} else if blast.HasFaults() {
				l.reportf("loop: startup reconciliation detected %d fault(s) (global_halt=%v): %s\n", len(blast.Faults), blast.GlobalHalt, formatStartupFaults(blast.Faults))
			}
			_ = db.Close()
		}
	}
	l.sweepStaleLoopPresence(ctx)
	safetyStartupTime = time.Since(phaseStarted)
	phaseStarted = time.Now()
	// The documents are synced before anything is planned: an item block committed since
	// the last drain is work this drain should see, and the sync is the only way an item
	// enters the store. A finding does not stop the loop — the documents without one were
	// written, and the rest of the queue is still work — but a sync that cannot run at all
	// is a fault, because a drain over a queue it could not read is a drain over a guess.
	if _, err := l.refreshDocuments(ctx, &result); err != nil {
		if stoppedByOperator(ctx, err) {
			result.Stop = StopOperatorStop
			result.Detail = "the loop was asked to stop"
			return result, nil
		}
		return faultResult(result, err)
	}
	documentStartupTime = time.Since(phaseStarted)
	phaseStarted = time.Now()
	// The lanes are staged once, before the first tick: a bracket names its sibling lanes,
	// and a lane that does not exist yet cannot be watched. A stop that arrives during
	// staging is the operator's stop, not a staging failure: the signal is why the git
	// worktree add was abandoned.
	if err := l.refreshLaneCount(ctx, true); err != nil {
		if stoppedByOperator(ctx, err) {
			result.Stop, result.Detail = StopOperatorStop, "the loop was asked to stop"
			return result, nil
		}
		return faultResult(result, err)
	}
	if err := l.stageLandingLanes(ctx); err != nil {
		if stoppedByOperator(ctx, err) {
			result.Stop = StopOperatorStop
			result.Detail = "the loop was asked to stop"
			return result, nil
		}
		return faultResult(result, err)
	}
	laneStartupTime = time.Since(phaseStarted)
	phaseStarted = time.Now()
	l.checkInvariants(ctx, "startup")
	if l.cfg.MigrateOwnerQuestions {
		if err := l.migrateOwnerQuestions(ctx, &result); err != nil {
			return faultResult(result, err)
		}
		result.Stop, result.Detail = StopQueueDrained, "owner question migration finished"
		return result, nil
	}
	defer l.startTriggerNotify(ctx)()
	stopStage := func() {}
	stopLaunch := func() {}
	stopExamine := func() {}
	stopGate := func() {}
	stopLand := func() {}
	stopSync := func() {}
	stopTrunkProof := func() {}
	stopGC := func() {}
	stopCIWatch := func() {}
	stopLiveRun := func() {}
	stopClosedProbe := func() {}
	stopBugClassAudit := func() {}
	stopCodeAudit := func() {}
	stopReadFaceTiming := func() {}
	actorsCtx, cancelActors := context.WithCancel(ctx)
	defer cancelActors()
	if !l.pollOnly && l.ownerMigrationItem == "" {
		if err := l.seedActorCaches(ctx, &result); err != nil {
			if stoppedByOperator(ctx, err) {
				result.Stop = StopOperatorStop
				result.Detail = "the loop was asked to stop"
				return result, nil
			}
			return faultResult(result, err)
		}
		actorSeedStartupTime = time.Since(phaseStarted)
		l.actors.Active.Store(true)
		defer l.actors.Active.Store(false)
		stopSync = l.startSyncActor(actorsCtx, &result)
		if !l.nonLanding {
			stopTrunkProof = l.startTrunkProofActor(actorsCtx, &result)
		}
		stopGC = l.startGCActor(actorsCtx, &result)
		stopCIWatch = l.startCIWatchActor(actorsCtx, &result)
		if !l.nonLanding {
			stopLiveRun = l.startLiveRunActor(actorsCtx, &result)
			stopCodeAudit = l.startCodeAuditActor(actorsCtx)
		}
		stopClosedProbe = l.startClosedProbeActor(actorsCtx)
		stopBugClassAudit = l.startWhaleDutyActor(actorsCtx, &result)
		stopReadFaceTiming = l.startLoopReadFaceTimingActor(actorsCtx)
		stopStage = l.startStageCoordinator(actorsCtx, &result)
		stopLaunch = l.startLaunchCoordinator(actorsCtx, &result)
		stopExamine = l.startExamineCoordinator(actorsCtx, &result)
		if !l.nonLanding {
			stopGate = l.startGateCoordinator(actorsCtx, &result)
			stopLand = l.startLandCoordinator(actorsCtx, &result)
		}
	}
	if l.pollOnly || l.ownerMigrationItem != "" {
		actorSeedStartupTime = time.Since(phaseStarted)
	}
	stopStartupHousekeeping := l.startStartupHousekeeping(actorsCtx)
	defer stopStartupHousekeeping()
	l.reportf("loop: startup ready in %s (safety/reconciliation=%s documents=%s lane staging=%s actor seed=%s)\n", time.Since(startupStarted).Round(time.Millisecond), safetyStartupTime.Round(time.Millisecond), documentStartupTime.Round(time.Millisecond), laneStartupTime.Round(time.Millisecond), actorSeedStartupTime.Round(time.Millisecond))
	startupSpan.End("ready")
	l.mu.Lock()
	l.activity.ready = true
	l.mu.Unlock()
	_, shutdownSpan := tlog.Start(ctx, tlog.DrainStart, tlog.Info, "loop_shutdown")
	defer func() { shutdownSpan.End(tlogOutcome(err), tlog.Str("stop_reason", result.Stop)) }()
	err = l.runPasses(ctx, &result)
	l.mu.Lock()
	l.activity.ready = false
	l.mu.Unlock()
	if err != nil || result.Stop == StopFault {
		l.markFaultExit()
	}
	// Cancel all actors together before joining so an actor blocked on a lock held by
	// another actor (e.g. runSyncStep waiting on LandSettleMu while landCandidate holds
	// RLock) cannot deadlock shutdown, and join coordinators before background actors.
	l.actors.Active.Store(false)
	cancelActors()
	stopLand()
	stopGate()
	stopExamine()
	stopLaunch()
	stopStage()
	stopSync()
	stopTrunkProof()
	stopGC()
	stopCIWatch()
	stopLiveRun()
	stopClosedProbe()
	stopBugClassAudit()
	stopCodeAudit()
	stopReadFaceTiming()
	if err != nil {
		return faultResult(result, err)
	}
	return result, nil
}

func (l *Loop) runPasses(ctx context.Context, result *LoopResult) error {
	const maxIdleSettlePasses = 2
	idleSettlePasses := 0
	for {
		if err := ctx.Err(); err != nil {
			result.Stop = StopOperatorStop
			result.Detail = "the loop was asked to stop"
			return nil
		}
		l.startCompactionStep(ctx)
		if err, stopped := l.maybeStageFaultBackoff(ctx, 0, 0, result); err != nil {
			return err
		} else if stopped {
			return nil
		}
		pt := newLoopPassTimer(l.cfg.Now)
		l.passTimer = pt
		// The /tmp sweep is housekeeping; it runs in the background so a due sweep
		// never delays this pass's dispatch.
		l.tmpSweep.Trigger(func() {
			if err := l.sweepStaleTmpDirsIfDue(); err != nil {
				l.reportf("loop: tmp sweep: %v\n", err)
			}
		})
		l.sweepStaleLoopPresenceIfDue(ctx)
		l.mu.Lock()
		dispatched := result.Dispatched
		l.mu.Unlock()
		passStart := time.Now()
		if l.domainPolicy != nil {
			l.domainPolicy.BeginPass()
		}
		done, err := l.passMode(ctx, result)
		if l.domainPolicy != nil {
			l.domainPolicy.EndPass()
		}
		l.passTimer = nil
		if err != nil {
			// A stop that arrived while the tick was reading the store is still the
			// operator's stop, not a store failure: the signal is why the write was
			// abandoned, and the record says so.
			if stoppedByOperator(ctx, err) {
				result.Stop = StopOperatorStop
				result.Detail = "the loop was asked to stop"
				return nil
			}
			if isStoreBusyError(err) && ctx.Err() == nil {
				l.reportf("loop: store busy during pass; will retry on a later pass: %v\n", err)
				l.recordBusyWrite("pass", time.Since(passStart), l.cfg.Now())
				delay := l.cfg.BackoffBase
				if delay <= 0 {
					delay = time.Second
				}
				if !waitFor(ctx, delay) {
					result.Stop = StopOperatorStop
					result.Detail = "the loop was asked to stop"
					return nil
				}
				l.signalStageWake()
				continue
			}
			return err
		}
		l.recordLoopPass(ctx, pt)
		if done != "" {
			if ((done == StopQueueDrained && l.cfg.ExitWhenDrained) || (done == StopQueueStalled && l.cfg.ExitOnStalled)) && l.actorsActive() {
				idleSettlePasses++
				if idleSettlePasses <= maxIdleSettlePasses {
					changed, settleErr := l.settleActorsBeforeDrained(ctx, result)
					if settleErr != nil {
						if stoppedByOperator(ctx, settleErr) {
							result.Stop = StopOperatorStop
							result.Detail = "the loop was asked to stop"
							return nil
						}
						if !store.IsBusy(settleErr) {
							return settleErr
						}
					}
					if changed {
						continue
					}
				}
			}
			result.Stop = done
			return nil
		}
		idleSettlePasses = 0
		// The backoff applies when a tick dispatched nothing and the reason is the loop's
		// own machinery: the same plan will be attempted again, and asking a broken harness
		// faster does not make it work. It is deliberately conditional on the dispatch
		// count, because it must never ration work: when a tick dispatched anything, or when
		// the pile answered "nothing dispatchable", the loop has a real answer and does not
		// wait at all.
		if err, stopped := l.maybeStageFaultBackoff(ctx, l.dispatched(result), dispatched, result); err != nil {
			return err
		} else if stopped {
			return nil
		}
	}
}

func (l *Loop) maybeStageFaultBackoff(ctx context.Context, dispatchedNow, dispatchedBefore int, result *LoopResult) (error, bool) {
	if !l.consumeStageFaultBackoff(dispatchedNow, dispatchedBefore) {
		return nil, false
	}
	backOffStart := time.Now()
	waited, err := l.backOff(ctx)
	l.mu.Lock()
	l.stageLaunch.Backoff = false
	l.mu.Unlock()
	if err != nil && ctx.Err() == nil {
		if store.IsBusy(err) {
			l.reportf("loop: store busy during backoff; will retry: %v\n", err)
			l.recordBusyWrite("backoff", time.Since(backOffStart), l.cfg.Now())
			delay := l.cfg.BackoffBase
			if delay <= 0 {
				delay = time.Second
			}
			if !waitFor(ctx, delay) {
				result.Stop = StopOperatorStop
				result.Detail = "the loop was asked to stop"
				return nil, true
			}
			return nil, false
		}
		return err, false
	}
	if !waited {
		result.Stop = StopOperatorStop
		result.Detail = "the loop was asked to stop while waiting out an infrastructure failure"
		return nil, true
	}
	return nil, false
}

// startDefinition reads the store before any Git work. Old stores resolve to
// the embedded Git-landing definition through ForReader.
func (l *Loop) startDefinition(ctx context.Context) error {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var d definition.Definition
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err == nil {
			d = declared.Parsed
		}
		return err
	})
	s.Close()
	if err != nil {
		return err
	}
	l.nonLanding = d.Completes != "landing"
	if l.nonLanding {
		if steps, ok := l.cfg.Steps.(interface{ ConfigureNonLanding() }); ok {
			steps.ConfigureNonLanding()
		}
		if _, err := settings.Read(l.cfg.Root); err != nil {
			return Usagef("%v", err)
		}
		l.reportf("loop: definition: %s; skipped Git, item sync, trunk history, Git lane staging, rolling tier, roll and push\n", d.Name)
	}
	return nil
}

func (l *Loop) stageLandingLanes(ctx context.Context) error {
	if l.nonLanding {
		return nil
	}
	if err := authorizeWorktreeRoot(l.cfg.Root); err != nil {
		return err
	}
	if l.cfg.ItemWorktrees {
		if err := l.recheckLanes(ctx); err != nil {
			return err
		}
		// Pool lane directories from before item-owned worktrees are removed once
		// here unless something still needs them (ended_item_lane.go).
		l.sweepPoolLaneDirs(ctx)
		var desks []string
		for _, lane := range l.lanes() {
			if strings.HasPrefix(lane, "desk-") {
				desks = append(desks, lane)
			}
		}
		if len(desks) == 0 {
			return nil
		}
		if err := l.stageLaneSet(ctx, desks, true); err != nil {
			return err
		}
		return l.registerLaneSet(ctx, desks)
	}
	if err := l.stageLanes(ctx); err != nil {
		return err
	}
	return l.registerLanePools(ctx)
}

func (l *Loop) syncedTrunkSHA() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.syncedSHA
}

// refreshDocuments syncs before planning at a new trunk commit and retains the lazy
// question reader for all passes at that commit. A concurrent landing during the sync
// invalidates that read: retry at the new tip rather than label mixed inputs as synced.
//
// Every caller plans or idles from what it leaves in the store, so it then reconciles the
// external commits up to that trunk commit, even when the documents were already synced.
func (l *Loop) refreshDocuments(ctx context.Context, result *LoopResult) (string, error) {
	sha, err := l.refreshDocumentsAtTip(ctx, result)
	if err == nil {
		l.reconcileOrigin(ctx, sha)
	}
	return sha, err
}

func (l *Loop) refreshDocumentsAtTip(ctx context.Context, result *LoopResult) (string, error) {
	if l.nonLanding {
		return "", nil
	}
	for {
		sha, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil {
			return "", err
		}
		s, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return "", err
		}
		var clearSeq int64
		err = s.ReadTx(ctx, func(r *store.Reader) error { var err error; clearSeq, err = syncClearVersion(r); return err })
		s.Close()
		if err != nil {
			return "", err
		}
		if sha == l.syncedTrunkSHA() && clearSeq == l.syncClearSeq {
			if err := l.settleOwnerAnswers(ctx, sha); err != nil {
				return "", err
			}
			return sha, nil
		}
		if err := l.syncDocuments(ctx, result); err != nil {
			var refused *SyncRefusedError
			if errors.As(err, &refused) && !stoppedByOperator(ctx, err) {
				// The queue the store holds is still work. The trunk stays unsynced, so the
				// sync actor tries again on its schedule, and the alert rules see the refusal.
				l.recordSyncRefused(ctx, sha, err)
				return sha, nil
			}
			return "", err
		}
		if result.Sync != nil && result.Sync.CharterSyncError != "" {
			return sha, nil
		}
		after, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil {
			return "", err
		}
		if after != sha {
			continue
		}
		l.mu.Lock()
		l.syncedSHA = sha
		result.SyncedSHA = sha
		l.mu.Unlock()
		l.syncClearSeq = clearSeq
		l.idleWait.detail = ""
		l.resetPassQuestions(ctx)
		if err := l.settleOwnerAnswers(ctx, sha); err != nil {
			return "", err
		}
		l.reportf("loop: synced documents at %s\n", sha)
		return sha, nil
	}
}

// The pass's question source is loop-owned and pinned to its synced SHA.
func (l *Loop) resetPassQuestions(ctx context.Context) {
	q := newSavedQuestionsInitialSync(
		l.cfg.Root,
		l.syncedTrunkSHA(),
		l.cfg.QuestionsCmd,
		l.lastGoodAtTip(l.syncedTrunkSHA()),
		func() bool {
			_, refreshing := l.actors.IndexRefreshSince()
			return refreshing
		},
		func(trunkSHA string, loaded *VantageQuestions) {
			l.actors.SetLastGoodIndex(bgactors.IndexSnapshot{Questions: loaded, TrunkSHA: trunkSHA, ReadAt: l.cfg.Now()})
		},
	)
	l.mu.Lock()
	l.questions = q
	l.mu.Unlock()
}

func (l *Loop) designerQuestions(ctx context.Context) QuestionSource {
	l.mu.Lock()
	q := l.questions
	l.mu.Unlock()
	if q == nil {
		l.resetPassQuestions(ctx)
		l.mu.Lock()
		q = l.questions
		l.mu.Unlock()
	}
	return q
}

// concurrentQuestions returns a QuestionSource safe for background examination
// goroutines, reusing the loop's mutex-guarded saved question index when present.
func (l *Loop) concurrentQuestions(ctx context.Context) QuestionSource {
	l.mu.Lock()
	q := l.questions
	l.mu.Unlock()
	if saved, ok := q.(*savedVantageQuestions); ok {
		return saved
	}
	return l.lastGoodSource()
}

// lastGoodQuestions answers the index the loop last read successfully, whatever trunk
// commit it was read at, or nil. It reads the saved file once when memory holds none, and
// it never starts the index command.
func (l *Loop) lastGoodQuestions() *VantageQuestions {
	if snap, ok := l.actors.LastGoodIndex(); ok {
		return snap.Questions
	}
	q, sha, readAt, ok := loadSavedQuestionsIndexAny(l.cfg.Root, l.cfg.QuestionsCmd, true)
	if !ok {
		return nil
	}
	l.actors.SetLastGoodIndex(bgactors.IndexSnapshot{Questions: q, TrunkSHA: sha, ReadAt: readAt})
	return q
}

// lastGoodAtTip answers the last good index only when it was read at trunkSHA. An index
// read at an older trunk commit may lack a question that landed since, so a pass planning
// at trunkSHA never answers from it: the question state is unknown until a refresh at that
// commit lands, and the pass holds the affected items on questions-unknown in the meantime.
func (l *Loop) lastGoodAtTip(trunkSHA string) func() *VantageQuestions {
	return func() *VantageQuestions {
		if trunkSHA == "" {
			return nil
		}
		snap, ok := l.actors.LastGoodIndex()
		if !ok || snap.TrunkSHA != trunkSHA {
			return nil
		}
		return snap.Questions
	}
}

// lastGoodSource is lastGoodQuestions as a QuestionSource that refuses when no index has
// been read, so a caller outside the refresh never starts the index command.
func (l *Loop) lastGoodSource() QuestionSource {
	if q := l.lastGoodQuestions(); q != nil {
		return q
	}
	return vantage.Preloaded(l.cfg.Root, vantage.IndexError(errNoIndexYet))
}

func (l *Loop) refreshIndexSync(ctx context.Context, tip string) {
	if !l.actors.BeginIndexRefresh(l.cfg.Now()) {
		return
	}
	defer l.actors.EndIndexRefresh()
	// A retry can resolve questions-unknown without a store event or a
	// prerequisite change. Invalidate idle only when the first index arrives.
	_, hadIndex := l.actors.LastGoodIndex()
	if l.readAndSaveIndex(ctx, tip) && !hadIndex {
		l.actors.DocsGen.Add(1)
		l.signalPassWake()
	}
}

func (l *Loop) readAndSaveIndex(ctx context.Context, tip string) bool {
	var raw []byte
	var idx VantageIndex
	if len(l.cfg.QuestionsCmd) > 0 {
		var err error
		raw, err = vantage.RunIndexCommand(ctx, l.cfg.Root, l.cfg.QuestionsCmd)
		if err != nil {
			l.reportf("loop: question index refresh failed: %v\n", err)
			return false
		}
		idx = vantage.ParseIndex(raw, vantage.IndexCommandName(l.cfg.QuestionsCmd))
		if _, err := idx.Questions(""); err != nil {
			l.reportf("loop: question index refresh unreadable: %v\n", err)
			return false
		}
	} else {
		idx = docquestions.ReadTree(l.cfg.Root)
		if err := idx.Err(); err != nil {
			l.reportf("loop: question index refresh unreadable: %v\n", err)
			return false
		}
		var err error
		raw, err = idx.MarshalJSON()
		if err != nil {
			l.reportf("loop: question index marshal failed: %v\n", err)
			return false
		}
	}
	if tip != "" {
		_ = SaveQuestionsIndex(l.cfg.Root, tip, l.cfg.QuestionsCmd, raw)
	}
	l.actors.SetLastGoodIndex(bgactors.IndexSnapshot{Questions: vantage.Preloaded(l.cfg.Root, idx), TrunkSHA: tip, ReadAt: l.cfg.Now()})
	return true
}

// startIndexRefresh reads the questions index on its own goroutine, outside any store
// transaction, and publishes it as the last good index when it parses. Only one refresh
// runs at a time; a refresh that hangs delays no pass, which plans with the last good index.
func (l *Loop) startIndexRefresh(ctx context.Context, tip string) {
	if !l.actors.BeginIndexRefresh(l.cfg.Now()) {
		return
	}
	go func() {
		defer l.actors.EndIndexRefresh()
		if !l.readAndSaveIndex(ctx, tip) {
			return
		}
		l.actors.DocsGen.Add(1)
		l.actors.SignalDocsSync()
		l.signalPassWake()
	}()
}

// syncDocuments reports one summary line and each finding and frozen definition
// before any decision is made from the refreshed queue.
func (l *Loop) syncDocuments(ctx context.Context, result *LoopResult) error {
	// A reverted landing's verdicts would freeze the definition this sync applies.
	if err := l.withdrawRevertedVerdicts(ctx); err != nil {
		return err
	}
	// A landed defective-verdict answer would be frozen by its item's defective state.
	if err := l.withdrawAnsweredDefectiveVerdicts(ctx); err != nil {
		return err
	}
	outcome, err := l.cfg.Steps.Sync(ctx)
	if err != nil {
		if l.cfg.Root != "" {
			if _, settingsErr := settings.Read(l.cfg.Root); settingsErr != nil {
				tip, _ := l.revParse(ctx, l.cfg.Root, l.trunkRef())
				l.recordUnreadableSettings(ctx, tip, settingsErr)
				l.reportf("loop: skipping document sync at %.12s: .tillr.toml cannot be read by this build; keeping running settings\n", tip)
				return nil
			}
		}
		return err
	}
	result.Sync = &outcome
	l.reportf("loop: %s\n", outcome.Line())
	for _, n := range outcome.Frozen {
		l.reportf("loop: sync frozen: %s\n", n)
	}
	for _, n := range outcome.Findings {
		l.reportf("loop: sync finding: %s\n", n)
	}
	if outcome.CharterSyncError != "" {
		tip, _ := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		l.recordSyncRefused(ctx, tip, fmt.Errorf("charter-sync-failed: %s", outcome.CharterSyncError))
	}
	for itemID, detail := range outcome.ItemFaults {
		// A finished item is skipped inside the hold's own write, so a fault never lands on an
		// item that went terminal after the sync read it.
		if _, err := l.holdSyncItemFault(ctx, itemID, detail); err != nil {
			return err
		}
	}
	return l.settleDefinitionHolds(ctx, outcome)
}

// errHeartbeatFailed is the cause the session heartbeat cancels Run's work with. A step
// abandoned for it was stopped by the heartbeat's failure, not by the operator, so its
// error is kept and reported beside the heartbeat's.
var errHeartbeatFailed = errors.New("the session heartbeat failed")

// errStopRequested is the cause Run's context is canceled with when drain_sessions
// records stop_requested > 0.
var errStopRequested = errors.New("the loop session was asked to stop")

// operatorStopped answers whether ctx was canceled by the operator (a signal, or the
// caller's own cancel) rather than by a failed heartbeat.
func operatorStopped(ctx context.Context) bool {
	return ctx.Err() != nil && !errors.Is(context.Cause(ctx), errHeartbeatFailed)
}

// defaultSignalGrace is how long an error that reads as a child killed by SIGINT or SIGTERM
// waits for the loop's own context to be canceled before it is reported as a fault.
const defaultSignalGrace = 5 * time.Second

// stoppedByOperator answers whether err is the operator's stop. A terminal or supervisor
// signal goes to the loop's whole process group, so a child the loop is running (a `git
// ls-files`, a `git worktree add`) can die of it before the loop's own signal handler has
// canceled ctx. That error is the stop, not a fault: the loop's own copy of the signal is
// already on its way, so an error that reads as a child killed by SIGINT or SIGTERM waits for
// ctx to be canceled. If it never is, the signal was aimed at the child alone and the error
// is a fault after all.
func stoppedByOperator(ctx context.Context, err error) bool {
	return stoppedByOperatorWithGrace(ctx, err, defaultSignalGrace)
}

func stoppedByOperatorWithGrace(ctx context.Context, err error, grace time.Duration) bool {
	if operatorStopped(ctx) || errors.Is(err, errStopRequested) {
		return true
	}
	if err == nil || !diedOfStopSignal(err) {
		return false
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return operatorStopped(ctx)
	case <-timer.C:
		return false
	}
}

// diedOfStopSignal answers whether err reports a child process ended by SIGINT or SIGTERM.
// Errors cross the loop's layers as text, so the exit status is read from the chain when it
// survives and from the standard `signal: terminated` wording when it does not.
func diedOfStopSignal(err error) bool {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return status.Signal() == syscall.SIGTERM || status.Signal() == syscall.SIGINT
		}
	}
	text := err.Error()
	return strings.Contains(text, "signal: terminated") || strings.Contains(text, "signal: interrupt")
}

// faultResult names a run error in the result the deferred record writes, and answers the
// pair Run returns. Without it a loop that could not open its store wrote a record whose
// stop, detail and status were empty — a file that exists and says nothing, which reads as a
// loop that stopped for no reason rather than as one that never started.
// tlogOutcome is the span outcome for a step that returned err.
func tlogOutcome(err error) string {
	if err != nil {
		return "error"
	}
	return "ok"
}

func faultResult(result LoopResult, err error) (LoopResult, error) {
	result.Stop = StopFault
	result.Detail = err.Error()
	result.ExitCode = ExitCode(err)
	return result, err
}

// backOff waits before the next attempt after consecutive infrastructure failures, and
// answers whether the wait finished: false is the caller's context being done, and the loop
// stops then rather than sleeping out a wait an operator no longer wants. Every failure was
// already reported when it happened; this line says how long the loop is waiting, so a
// quiet log reads as a waiting loop rather than a hung one.
func (l *Loop) stageFaultBackoffReadyLocked() bool {
	if !l.stageLaunch.HasFaults() {
		return false
	}
	for id := range l.stageLaunch.Faults {
		if l.active[id] || l.stageLaunch.HasRun(id) {
			return false
		}
	}
	return l.infraStreak > 0 &&
		len(l.active) == 0 && len(l.examiningRuns) == 0 &&
		!l.gateLand.AnyRunning() && l.stageLaunch.RunCount() == 0
}

// retractingStageFaultsLocked names the recorded staging faults whose claim is still
// retracting, in l.active or in the stage/launch coordinators.
func (l *Loop) retractingStageFaultsLocked() map[string]bool {
	var ids map[string]bool
	for id := range l.stageLaunch.Faults {
		if l.active[id] || l.stageLaunch.HasRun(id) {
			if ids == nil {
				ids = map[string]bool{}
			}
			ids[id] = true
		}
	}
	return ids
}

// retractedStageFaultBackoffReady reports whether idle backoff is ready for a staging
// fault an earlier pass's claim recorded. That is a fault still retracting when the pass
// began (one of retracting), or, while the stage coordinator stages claims outside the
// pass, any recorded fault whose run this pass did not claim (not one of claimed): the
// coordinator can record and retract an earlier claim's fault after runPasses checked for
// one and before this pass took its snapshot, or after the snapshot and before plan, and
// a retry dispatched then is a second attempt with no backoff before it. Faults the
// pass's own dispatches record are its claims, so they never stop the rest of the batch:
// each is staged, counted, and the backoff waits until the pass ends.
func (l *Loop) retractedStageFaultBackoffReady(retracting, claimed map[string]bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	carried := false
	for id := range l.stageLaunch.Faults {
		if retracting[id] || (l.stageLaunch.Stage.Active && !claimed[id]) {
			carried = true
			break
		}
	}
	return carried && l.stageFaultBackoffReadyLocked()
}

// consumeStageFaultBackoff reports whether the loop should enter idle backoff
// for a recorded staging fault. It waits while any faulting claim is still
// retracting (in l.active or in the stage/launch coordinators) and suppresses
// idle backoff while any worker, examiner, gate/land, or stage/launch run is
// still active.
func (l *Loop) consumeStageFaultBackoff(dispatchedNow, dispatchedBefore int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.stageLaunch.HasFaults() {
		return false
	}
	for id := range l.stageLaunch.Faults {
		if l.active[id] || l.stageLaunch.HasRun(id) {
			return false
		}
	}
	backOff := dispatchedNow == dispatchedBefore && l.stageFaultBackoffReadyLocked()
	l.stageLaunch.ClearFaults()
	l.stageLaunch.Backoff = backOff
	return backOff
}

func (l *Loop) coordinatorCompletionEpochLocked() uint64 {
	return l.stageLaunch.Stage.Completions +
		l.stageLaunch.Launch.Completions +
		l.gateLand.Gate.Completions +
		l.gateLand.Land.Completions
}

func (l *Loop) infrastructureStreak() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.infraStreak
}

func (l *Loop) backOff(ctx context.Context) (bool, error) {
	streak := l.infrastructureStreak()
	delay := BackoffDelay(streak, l.cfg.BackoffBase)
	l.reportf("loop: %d consecutive infrastructure failure(s) and nothing dispatched; waiting %s before the next attempt\n",
		streak, delay)
	if err := l.beat(ctx, l.cfg.Now().Add(delay)); err != nil {
		return false, err
	}
	return waitFor(ctx, delay), nil
}

// planNothing is the tick's stop check: a full tick that dispatched nothing is either the
// queue's answer or a lane's, and the two are different facts.
//
// A lane held by a finite lease is a wait, not a stop: the loop's own work is waiting on
// the clock, so the honest answer is to wait until the earliest expiry and re-plan. A lane
// held with no expiry is a different fact — no clock will free it, so the operator's
// `tillr run release` is the missing act, and the loop stops with a reason that says so.
//
// `queue-drained` is reserved for the row with no live lease on any lane the loop offers,
// which is design §4.3's "0 ready and 0 active leases": the first night's drain reported it
// while every held item was `no-lane` behind a lane a killed run still held, and the word
// then told the operator the opposite of the truth.
func (l *Loop) planNothing(ctx context.Context, holds []Decision, leases []LaneLease, at time.Time, result *LoopResult) (string, error) {
	held := heldDetail(holds)
	for _, d := range holds {
		if strings.HasPrefix(d.Reason, ReasonTrunkPathDirty+": ") || strings.HasPrefix(d.Reason, ReasonTrunkRewritten+": ") {
			result.Detail = held
			if strings.HasPrefix(d.Reason, ReasonTrunkRewritten+": ") && len(leases) == 0 {
				if l.idleWait.detail != held {
					l.reportf("loop: holding for trunk rewrite: %s; waiting for trunk or store change%s\n", held, l.profileStatusSuffix())
				}
				l.idleWait.detail = held
				l.setIdleState(l.captureIdleState(ctx, holds, at))
			}
			return l.waitForTrigger(ctx, leases, at, result)
		}
	}
	retainedForFault := map[string]bool{}
	for _, d := range holds {
		if d.Reason == ReasonRunProcessesLive && d.LaneID != "" {
			retainedForFault[d.LaneID] = true
		}
	}
	unaccounted := make([]LaneLease, 0, len(leases))
	for _, lease := range leases {
		if lease.LeasedUntil == nil && retainedForFault[lease.LaneID] {
			continue
		}
		unaccounted = append(unaccounted, lease)
	}
	leases = unaccounted
	if len(leases) == 0 {
		detail := fmt.Sprintf("a full tick planned nothing dispatchable: %s", held)
		l.idleWait.nextExpiry = earliestNotDueExpiry(holds, at)
		stalledExit := l.cfg.ExitOnStalled && len(holds) > 0 && !hasNotDueHold(holds) && !hasHostPressureHold(holds)
		drainedExit := l.cfg.ExitWhenDrained && !hasNotDueHold(holds) && !hasHostPressureHold(holds)
		if !stalledExit && !drainedExit {
			if l.idleWait.detail != detail {
				l.reportf("loop: a full tick planned nothing dispatchable: %s; waiting for a trigger%s\n", waitingHolds(holds), l.profileStatusSuffix())
			}
			l.idleWait.detail = detail
			result.Detail = detail
			l.setIdleState(l.captureIdleState(ctx, holds, at))
			if l.idleState == nil && l.trunkMovedSinceSync(ctx) {
				if l.actorsActive() {
					l.signalSyncWake()
					return l.waitForTrigger(ctx, leases, at, result)
				}
				return "", nil
			}
			return l.waitForTrigger(ctx, leases, at, result)
		}
		l.reportf("loop: %s\n", detail)
		result.Detail = detail
		if stalledExit {
			return StopQueueStalled, nil
		}
		return StopQueueDrained, nil
	}
	for _, lease := range leases {
		if lease.LeasedUntil == nil {
			detail := fmt.Sprintf("a full tick planned nothing dispatchable and %s is held with no expiry: %s; the missing act is `tillr run release %s`, which is the one thing no clock can do",
				lease.LaneID, held, lease.LaneID)
			l.reportf("loop: %s\n", detail)
			result.Detail = detail
			return StopLanesLeased, nil
		}
	}
	l.idleWait.nextExpiry = earliestNotDueExpiry(holds, at)
	l.reportf("loop: %s; waiting for a lease expiry or new store fact before re-planning%s\n", held, l.profileStatusSuffix())
	return l.waitForTrigger(ctx, leases, at, result)
}

func (l *Loop) reportRestartWaiting(gateWaiting, conflictWaiting []Decision, result *LoopResult) {
	formatClause := func(prefix string, list []Decision, limit int) string {
		ids := make([]string, len(list))
		for i, d := range list {
			ids[i] = d.ItemID
		}
		if limit > 0 && len(ids) > limit {
			ids = ids[:limit]
		}
		return fmt.Sprintf("%d %s: %s", len(list), prefix, strings.Join(ids, ", "))
	}
	var detailParts, lineParts []string
	if len(gateWaiting) > 0 {
		detailParts = append(detailParts, formatClause("candidate(s) waiting for the restart", gateWaiting, 0))
		lineParts = append(lineParts, formatClause("candidate(s) waiting for the restart", gateWaiting, 5))
	}
	if len(conflictWaiting) > 0 {
		detailParts = append(detailParts, formatClause("candidate(s) waiting for the restart to stage conflict repair", conflictWaiting, 0))
		lineParts = append(lineParts, formatClause("candidate(s) waiting for the restart to stage conflict repair", conflictWaiting, 5))
	}
	detail := strings.Join(detailParts, "; ")
	if l.idleWait.detail != detail {
		waitFor := "waiting for the restart answer or a changed fact"
		if len(gateWaiting) == 0 && len(conflictWaiting) > 0 {
			waitFor = "waiting for the restart answer or a trunk move"
		}
		l.reportf("loop: %s; %s%s\n", strings.Join(lineParts, "; "), waitFor, l.profileStatusSuffix())
	}
	l.idleWait.detail = detail
	result.Detail = detail
}

// FormatProfileStartLine formats the active profile, ordered profile list, source,
// and reason for loop startup and --check output.
func FormatProfileStartLine(state PolicyState) string {
	if state.Profile == "" && len(state.Profiles) == 0 {
		return ""
	}
	active := state.Profile
	profiles := state.Profiles
	if len(profiles) == 0 && active != "" {
		profiles = []string{active}
	}
	idx := state.ProfileIndex
	if idx < 0 || idx >= len(profiles) {
		idx = 0
	}
	if active == "" && len(profiles) > 0 {
		active = profiles[idx]
	}
	var meta []string
	if len(profiles) > 0 {
		meta = append(meta, fmt.Sprintf("%d/%d of [%s]", idx+1, len(profiles), strings.Join(profiles, ", ")))
	}
	if state.Source != "" {
		meta = append(meta, "source "+state.Source)
	}
	line := fmt.Sprintf("loop: profile %s", active)
	if len(meta) > 0 {
		line += " (" + strings.Join(meta, ", ") + ")"
	}
	if state.Why != "" {
		line += ": " + state.Why
	}
	return line
}

// ProfileStartLine returns the formatted profile startup line for this loop, or "".
func (l *Loop) ProfileStartLine() string {
	l.policyMu.RLock()
	state := l.policyState
	l.policyMu.RUnlock()
	return FormatProfileStartLine(state)
}

func (l *Loop) profileStatusSuffix() string {
	l.policyMu.RLock()
	state := l.policyState
	l.policyMu.RUnlock()
	if state.Profile == "" && len(state.Profiles) == 0 {
		return ""
	}
	active := state.Profile
	if active == "" && state.ProfileIndex >= 0 && state.ProfileIndex < len(state.Profiles) {
		active = state.Profiles[state.ProfileIndex]
	}
	if active == "" {
		return ""
	}
	suffix := " profile=" + active
	if state.ProfileIndex > 0 && len(state.Profiles) > 0 {
		preferred := state.Profiles[0]
		var earliest *time.Time
		for i := range state.SkippedProfiles {
			sp := &state.SkippedProfiles[i]
			if sp.ResetAt == nil {
				continue
			}
			if sp.Profile == preferred {
				earliest = sp.ResetAt
				break
			}
			if earliest == nil || sp.ResetAt.Before(*earliest) {
				earliest = sp.ResetAt
			}
		}
		if earliest != nil {
			suffix += fmt.Sprintf(" (fallback from %s; resets %s)", preferred, earliest.UTC().Format(time.RFC3339))
		} else {
			suffix += fmt.Sprintf(" (fallback from %s)", preferred)
		}
	}
	return suffix
}

func holdText(hold Decision) string {
	if hold.BackendHoldCause != "" {
		return fmt.Sprintf("%s (%s: %s: %s; mover: %s)", hold.ItemID, hold.Reason, hold.DeferredBy, hold.BackendHoldCause, hold.BackendHoldMover)
	}
	if strings.HasPrefix(hold.Reason, ReasonSeatUnmapped+": ") {
		return fmt.Sprintf("%s (%s; mover: %s)", hold.ItemID, hold.Reason, holdrules.For(hold.Reason).Mover)
	}
	if hold.Reason == ReasonPathHeld && hold.DeferredBy != "" {
		return fmt.Sprintf("%s (%s behind %s on %s)", hold.ItemID, hold.Reason, hold.DeferredBy, strings.Join(hold.ContendedPaths, ", "))
	}
	if hold.DeferredBy != "" {
		return fmt.Sprintf("%s (%s behind %s)", hold.ItemID, hold.Reason, hold.DeferredBy)
	}
	return fmt.Sprintf("%s (%s)", hold.ItemID, hold.Reason)
}

// waitingHolds bounds the idle line to five examples while retaining the total.
func waitingHolds(holds []Decision) string {
	var examples []string
	for i, hold := range holds {
		if i == 5 {
			break
		}
		text := holdText(hold)
		examples = append(examples, text)
	}
	return fmt.Sprintf("%d held item(s): %s", len(holds), strings.Join(examples, ", "))
}

func (l *Loop) idleStateNextExpiry() time.Time {
	if l.idleState == nil {
		return time.Time{}
	}
	return l.idleState.nextExpiry
}

func hasNotDueHold(holds []Decision) bool {
	for _, h := range holds {
		if h.Reason == ReasonNotDue {
			return true
		}
	}
	return false
}

func earliestNotDueExpiry(holds []Decision, at time.Time) time.Time {
	var earliest time.Time
	for _, h := range holds {
		if h.Reason == ReasonNotDue && h.DueAt != nil {
			dueAt := time.UnixMilli(*h.DueAt).UTC()
			if dueAt.After(at) && (earliest.IsZero() || dueAt.Before(earliest)) {
				earliest = dueAt
			}
		}
	}
	return earliest
}

// heldDetail is one tick's holds as the operator reads them: each item, and the plan's own
// reason for holding it. The reasons are the closed vocabulary plan emits, so the detail
// says which rule held which item rather than repeating the rule's prose eight ways.
func heldDetail(holds []Decision) string {
	if len(holds) == 0 {
		return "the store holds no item, so there was nothing to plan"
	}
	var held, deferred, notDue []string
	for _, hold := range holds {
		text := holdText(hold)
		if hold.Reason == ReasonNoLane || isAgentCapacityReason(hold.Reason) || hold.Reason == ReasonExclusiveBusy || hold.Reason == ReasonExclusiveActive || hold.Reason == ReasonExclusiveWaiting || hold.Reason == ReasonForkHeld || hold.Reason == ReasonPathHeld || hold.Reason == ReasonFixerPackageBusy {
			deferred = append(deferred, text)
		} else if hold.Reason == ReasonNotDue {
			notDue = append(notDue, text)
		} else {
			held = append(held, text)
		}
	}
	base := fmt.Sprintf("%d held item(s): %s; %d deferred item(s): %s", len(held), strings.Join(held, ", "), len(deferred), strings.Join(deferred, ", "))
	if len(notDue) > 0 {
		return fmt.Sprintf("%s; %d not-due item(s): %s", base, len(notDue), strings.Join(notDue, ", "))
	}
	return base
}

// laneOutcome is one lane's pipeline as its goroutine reports it: the stop the lane
// reached, or the error that ended it. A lane that neither stopped nor failed answers the
// zero value.
type laneOutcome struct {
	stop            string
	err             error
	laneRefusal     *LaneRefusalError
	unsettledReason string
	refused         bool
}

// holdLocal captures the item content on a staging refusal, not its place in line.
func (l *Loop) holdLocal(ctx context.Context, itemID, reason string) error {
	hold := heldItem{reason: reason, at: l.cfg.Now().UTC()}
	if l.cfg.Store != "" {
		s, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return readFailure(err)
		}
		defer s.Close()
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			version, err := localHoldVersion(r, itemID)
			hold.contentVersion = version
			return err
		}); err != nil {
			return readFailure(err)
		}
	}
	l.mu.Lock()
	l.held[itemID] = hold
	l.mu.Unlock()
	return nil
}

func localHoldVersion(r *store.Reader, itemID string) (string, error) {
	schema, err := readVersionSchema(r)
	if err != nil {
		return "", err
	}
	return readItemContentVersion(r, schema, itemID)
}

type localHoldSnapshot struct {
	holds      map[string]heldItem
	updatedAt  map[string]int64
	versions   map[string]string
	retryAt    map[string]int64
	restoredAt map[string]int64
	dropped    map[string]heldItem
}

// readLocalHoldSnapshot loads every input used by heldFor in a bounded set of queries.
// Planning reuses this one snapshot in both read transactions instead of issuing several
// queries per held item while the checkpoint fence is held.
func (l *Loop) readLocalHoldSnapshot(r *store.Reader) (*localHoldSnapshot, error) {
	l.mu.Lock()
	holds := make(map[string]heldItem, len(l.held))
	for id, hold := range l.held {
		holds[id] = hold
	}
	l.mu.Unlock()
	s := &localHoldSnapshot{
		holds:      holds,
		updatedAt:  make(map[string]int64, len(holds)),
		versions:   make(map[string]string, len(holds)),
		retryAt:    make(map[string]int64, len(holds)),
		restoredAt: make(map[string]int64, len(holds)),
		dropped:    make(map[string]heldItem),
	}
	if len(holds) == 0 {
		return s, nil
	}

	rows, err := r.Query(`SELECT item_id, updated_at FROM items`)
	if err != nil {
		return nil, readFailure(err)
	}
	for rows.Next() {
		var id string
		var at int64
		if err := rows.Scan(&id, &at); err != nil {
			rows.Close()
			return nil, readFailure(err)
		}
		if _, ok := holds[id]; ok {
			s.updatedAt[id] = at
		}
	}
	if err := rows.Close(); err != nil {
		return nil, readFailure(err)
	}
	if err := rows.Err(); err != nil {
		return nil, readFailure(err)
	}

	needVersions := false
	needRetries := false
	lanes := make(map[string]bool)
	for _, hold := range holds {
		needVersions = needVersions || hold.contentVersion != ""
		needRetries = needRetries || strings.HasPrefix(hold.reason, ReasonStagingFailed)
		if lane, ok := strings.CutPrefix(hold.reason, ReasonStagingFailed+": "); ok && lane != "" {
			lanes[lane] = true
		}
	}
	if needVersions {
		schema, err := readVersionSchema(r)
		if err != nil {
			return nil, readFailure(err)
		}
		versions, err := readAllItemContentVersions(r, schema)
		if err != nil {
			return nil, readFailure(err)
		}
		for id := range holds {
			if hold := holds[id]; hold.contentVersion != "" {
				s.versions[id] = versions[id]
			}
		}
	}
	if needRetries {
		var hasRetries bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='retries')`).Scan(&hasRetries); err != nil {
			return nil, readFailure(err)
		}
		if hasRetries {
			rows, err := r.Query(`SELECT item_id, MAX(requested_at) FROM retries GROUP BY item_id`)
			if err != nil {
				return nil, readFailure(err)
			}
			for rows.Next() {
				var id string
				var at int64
				if err := rows.Scan(&id, &at); err != nil {
					rows.Close()
					return nil, readFailure(err)
				}
				if _, ok := holds[id]; ok {
					s.retryAt[id] = at
				}
			}
			if err := rows.Close(); err != nil {
				return nil, readFailure(err)
			}
			if err := rows.Err(); err != nil {
				return nil, readFailure(err)
			}
		}
	}
	if len(lanes) > 0 {
		rows, err := r.Query(`SELECT object_id, MAX(ts) FROM events WHERE kind = ? AND object_type = 'lane' GROUP BY object_id`, laneRestoredKind)
		if err != nil {
			return nil, readFailure(err)
		}
		for rows.Next() {
			var lane string
			var at int64
			if err := rows.Scan(&lane, &at); err != nil {
				rows.Close()
				return nil, readFailure(err)
			}
			if lanes[lane] {
				s.restoredAt[lane] = at
			}
		}
		if err := rows.Close(); err != nil {
			return nil, readFailure(err)
		}
		if err := rows.Err(); err != nil {
			return nil, readFailure(err)
		}
	}
	return s, nil
}

func (s *localHoldSnapshot) heldFor(itemID string) (string, bool, error) {
	hold, held := s.holds[itemID]
	if !held {
		return "", false, nil
	}
	drop := func() (string, bool, error) {
		s.dropped[itemID] = hold
		delete(s.holds, itemID)
		return "", false, nil
	}
	if hold.contentVersion != "" {
		if version, ok := s.versions[itemID]; !ok || version != hold.contentVersion {
			if !ok {
				return "", false, readFailure(sql.ErrNoRows)
			}
			return drop()
		}
	} else if updatedAt, ok := s.updatedAt[itemID]; ok && updatedAt > hold.at.UnixMilli() {
		return drop()
	}
	if strings.HasPrefix(hold.reason, ReasonStagingFailed) {
		if s.retryAt[itemID] > hold.at.UnixMilli() {
			return drop()
		}
		if lane, ok := strings.CutPrefix(hold.reason, ReasonStagingFailed+": "); ok && s.restoredAt[lane] > hold.at.UnixMilli() {
			return drop()
		}
	}
	return hold.reason, true, nil
}

func (l *Loop) localHoldsChangedSince(s *localHoldSnapshot) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.held) != len(s.holds) {
		return true
	}
	for id, hold := range l.held {
		if observed, ok := s.holds[id]; !ok || observed != hold {
			return true
		}
	}
	return false
}

func (l *Loop) applyLocalHoldSnapshot(s *localHoldSnapshot) {
	if len(s.dropped) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, observed := range s.dropped {
		if current, ok := l.held[id]; !ok || current != observed {
			continue
		}
		if lane, ok := strings.CutPrefix(observed.reason, ReasonStagingFailed+": "); ok {
			delete(l.infraLines, id+"\x00"+lane)
		} else if observed.reason == ReasonStagingFailed {
			delete(l.infraLines, id+"\x00")
		}
		delete(l.held, id)
	}
}

// heldFor drops the hold on a content edit, not a rerank.
func (l *Loop) heldFor(r *store.Reader, itemID string) (string, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	hold, held := l.held[itemID]
	if !held {
		return "", false, nil
	}
	drop := func() (string, bool, error) {
		if lane, ok := strings.CutPrefix(hold.reason, ReasonStagingFailed+": "); ok {
			delete(l.infraLines, itemID+"\x00"+lane)
		} else if hold.reason == ReasonStagingFailed {
			delete(l.infraLines, itemID+"\x00")
		}
		delete(l.held, itemID)
		return "", false, nil
	}
	if hold.contentVersion != "" {
		version, err := localHoldVersion(r, itemID)
		if err != nil {
			return "", false, readFailure(err)
		}
		if version != hold.contentVersion {
			return drop()
		}
	} else {
		var updatedAt int64
		err := r.QueryRow(`SELECT updated_at FROM items WHERE item_id = ?`, itemID).Scan(&updatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return hold.reason, true, nil
		}
		if err != nil {
			return "", false, readFailure(err)
		}
		if updatedAt > hold.at.UnixMilli() {
			return drop()
		}
	}
	if strings.HasPrefix(hold.reason, ReasonStagingFailed) {
		var hasRetries bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='retries')`).Scan(&hasRetries); err != nil {
			return "", false, readFailure(err)
		}
		if hasRetries {
			var retryAt int64
			if err := r.QueryRow(`SELECT COALESCE(MAX(requested_at), 0) FROM retries WHERE item_id = ?`, itemID).Scan(&retryAt); err != nil {
				return "", false, readFailure(err)
			}
			if retryAt > hold.at.UnixMilli() {
				return drop()
			}
		}
		if lane, ok := strings.CutPrefix(hold.reason, ReasonStagingFailed+": "); ok && lane != "" {
			var restoredAt int64
			if err := r.QueryRow(`SELECT COALESCE(MAX(ts), 0) FROM events WHERE kind = ? AND object_type = 'lane' AND object_id = ?`, laneRestoredKind, lane).Scan(&restoredAt); err != nil {
				return "", false, readFailure(err)
			}
			if restoredAt > hold.at.UnixMilli() {
				return drop()
			}
		}
	}
	return hold.reason, true, nil
}

func (l *Loop) prepareContinuedLane(ctx context.Context, decision Decision, itemID, expectedHead string) (bool, error) {
	target := l.laneTarget(decision.LaneID)
	head, err := l.revParse(ctx, target, "HEAD")
	if err != nil {
		return false, err
	}
	if head == expectedHead {
		return false, nil
	}
	status, err := l.git(ctx, target, "--no-optional-locks", "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(status) != "" {
		first := strings.TrimSpace(strings.Split(strings.TrimSpace(status), "\n")[0])
		return false, laneRefusalf(decision.LaneID, ReasonLaneUncommittedWork,
			"commit or remove the files, or reset the lane deliberately",
			"lane %s holds uncommitted work (%s)", decision.LaneID, first)
	}
	contained, err := containsCommit(ctx, l.cfg.Root, head, expectedHead)
	if err != nil {
		return false, err
	}
	if !contained {
		contained, err = containsCommit(ctx, l.cfg.Root, head, l.trunkRef())
		if err != nil {
			return false, err
		}
	}
	if !contained {
		stager := &LaneStager{Root: l.cfg.Root, Store: l.cfg.Store, LaneRoot: l.cfg.LaneRoot, Now: l.cfg.Now}
		clearable, err := stager.clearableLaneCopy(ctx, decision.LaneID, itemID, head, "")
		if err != nil {
			return false, err
		}
		if !clearable {
			return false, unlandedLaneRefusal(decision.LaneID, head, expectedHead)
		}
	}
	if _, err := l.git(ctx, target, "reset", "--hard", expectedHead); err != nil {
		return false, err
	}
	if _, err := l.git(ctx, target, "clean", "-fd"); err != nil {
		return false, err
	}
	return true, nil
}

// stageDispatches stages the pass's claimed dispatches and returns those that may run.
// Each lane is staged before its own run starts; siblings need not wait for it.
//
// Staging failures are held apart, because they are different facts and they earn
// different answers:
//
//   - The item's own record is what refused (`IsItemContent`: an empty title, an absent
//     criterion, an absent fence, or a brace pair in one of those fields). Staging that
//     record again fails the same way, so retrying is not a repair and waiting cannot fix
//     it. The loop records a per-item refusal and holds that one item; the rest of the
//     pass still runs, so one bad record does not stall the queue.
//   - A repairable staging fault (such as unretained commits in a fork checkout) holds
//     the item with an operator mover instead of retrying unchanged inputs.
//   - Anything else (a template that will not render, a git that will not answer) is the
//     machinery's fault. Nothing about the item was learned, so it is infrastructure-class:
//     it feeds the backoff and leaves the item in the plan for the next tick.
//
// DefaultStageTimeout is the default wall-time bound for a single lane stage
// operation so a wedged git/worktree/flock call cannot hang a lane indefinitely.
const DefaultStageTimeout = selfheal.DefaultStageTimeout

func (l *Loop) stageTimeout() time.Duration {
	if l.cfg.StageTimeout > 0 {
		return l.cfg.StageTimeout
	}
	return DefaultStageTimeout
}

type stageTimeoutError struct {
	timeout time.Duration
	err     error
}

func (e *stageTimeoutError) Error() string {
	if e.err != nil {
		return fmt.Sprintf("stage timed out after %s: %v", e.timeout, e.err)
	}
	return fmt.Sprintf("stage timed out after %s", e.timeout)
}

func (e *stageTimeoutError) Unwrap() error {
	if e.err != nil {
		return e.err
	}
	return context.DeadlineExceeded
}

func (e *stageTimeoutError) Is(target error) bool {
	return target == context.DeadlineExceeded
}

func isStageTimeout(err error) bool {
	var target *stageTimeoutError
	return errors.As(err, &target)
}

func isPerItemStageFailure(spec StageSpec, err error) bool {
	if err == nil || store.IsBusy(err) || isStageTimeout(err) {
		return false
	}
	if errors.Is(err, syscall.ENAMETOOLONG) {
		return true
	}
	msg := err.Error()
	if strings.Contains(strings.ToLower(msg), "file name too long") {
		return true
	}
	if spec.RunID != "" && strings.Contains(msg, spec.RunID) {
		return true
	}
	if spec.ItemID != "" && strings.Contains(msg, spec.ItemID) {
		return true
	}
	return false
}

// protectPlannedWorktrees marks lanes selected by this pass as staging. It closes the
// gap between preparation and launch so background or end-of-pass LRU collection cannot
// remove a checkout the pass still owns.
func (l *Loop) protectPlannedWorktrees(protected map[string]bool, plans []plannedApplication) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stagingLanes == nil {
		l.stagingLanes = map[string]int{}
	}
	for _, plan := range plans {
		if plan.decision.Action != ActionDispatch && plan.decision.Action != ActionRetry {
			continue
		}
		for _, lane := range []string{plan.decision.LaneID, plan.decision.ItemID} {
			if lane == "" || protected[lane] {
				continue
			}
			protected[lane] = true
			l.stagingLanes[lane]++
		}
	}
}

func (l *Loop) releasePlannedWorktrees(protected map[string]bool) {
	l.mu.Lock()
	for lane := range protected {
		l.stagingLanes[lane]--
	}
	l.mu.Unlock()
}

// beginLaneStaging excludes a writer from sibling snapshots and invalidates
// observations taken before or during staging, even when it fails.
func (l *Loop) beginLaneStaging(lane string) func() {
	l.mu.Lock()
	if l.stagingLanes == nil {
		l.stagingLanes = map[string]int{}
	}
	l.stagingLanes[lane]++
	l.bumpLaneEpoch(lane)
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		l.stagingLanes[lane]--
		l.bumpLaneEpoch(lane)
		l.mu.Unlock()
	}
}

func (l *Loop) stageLane(ctx context.Context, spec StageSpec) error {
	end := l.beginLaneStaging(spec.LaneID)
	defer end()
	started := time.Now().UnixMilli()
	ctx, acc := withLaneCPUAccumulator(ctx)
	defer func() {
		if totalMS, ok := acc.Total(); ok {
			recordLaneCPU(context.WithoutCancel(ctx), l.cfg.Root, l.cfg.Store, LaneCPUFact{
				LaneID:       spec.LaneID,
				RunID:        spec.RunID,
				ItemID:       spec.ItemID,
				Category:     CPUCategoryStagingGit,
				Step:         "stage",
				CPUTimeMS:    totalMS,
				CPUSource:    CPUSourceProcessRusage,
				StartedAtMS:  started,
				FinishedAtMS: time.Now().UnixMilli(),
			})
		}
	}()
	timeout := l.stageTimeout()
	stageCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if !spec.Continue && spec.RunID != "" {
		receipt := filepath.Join(run.DurableDir(l.laneDirPath(spec.LaneID), spec.RunID), trunkgreen.RebasedBaseFile)
		if err := os.Remove(receipt); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("clearing prior %s before fresh staging: %w", trunkgreen.RebasedBaseFile, err)
		}
	}
	err := stagelaunch.RetryGitConfigLock(stageCtx, waitFor, func() error {
		return l.cfg.Stage.Stage(stageCtx, spec)
	})
	if err != nil && ctx.Err() == nil && errors.Is(stageCtx.Err(), context.DeadlineExceeded) {
		return &stageTimeoutError{timeout: timeout, err: err}
	}
	return err
}

func (l *Loop) stageDispatches(ctx context.Context, decisions []Decision, mainSHA string, result *LoopResult) ([]Decision, error) {
	staged := make([]Decision, 0, len(decisions))
	for _, decision := range decisions {
		endInputs := timeHandoffPhase(ctx, "stage_dispatch_inputs")
		if decision.ItemID != "" && l.cfg.Store != "" {
			var retryDenied string
			if err := l.readStore(ctx, func(r *store.Reader) error {
				if decision.BreakerRetryRunID != "" {
					if err := clearInheritedBreakerRetry(r, &decision); err != nil {
						return err
					}
				}
				if decision.BreakerRetryRunID != "" {
					var err error
					retryDenied, err = internalplanner.CheckBreakerRetry(r, decision.ItemID, decision.BreakerRetryRunID, decision.BreakerBinding)
					if err != nil || retryDenied != "" {
						return err
					}
				}
				rev, rerr := item.CurrentEditRevision(r, decision.ItemID)
				if rerr != nil {
					return rerr
				}
				decision.EditRevision = rev
				return nil
			}); err != nil {
				endInputs()
				return nil, err
			}
			if retryDenied != "" {
				endInputs()
				continue
			}
		}
		request := decision.RunRequest
		if isPoolLaneName(decision.LaneID) && isConflictAnswerNode(decision, "answer") && decision.BlockConflict != nil &&
			decision.BlockConflict.ObjectorHeadSHA != "" && decision.NodeIndex == 0 && decision.DesignContinuationHead == "" {
			decision.ConflictAnswerOnTrunk = true
			decision.NodeBaseSHA = ""
		}
		// Build-attempt proof (D-ISD1, D-ISD3, D-ISD4): an empty origin is a defect and phase 1
		// reads only, so nothing below mutates before these lookups succeed. The non-retry
		// scope gate runs first: an out-of-scope decision is exempt and its retry origin is not
		// checked. An in-scope available retry with no origin is an error.
		if !nonRetryOutOfScope(decision) {
			if err := checkRetryOrigin(decision.RetryCandidate); err != nil {
				endInputs()
				return nil, fmt.Errorf("staging %s: %w", decision.ItemID, err)
			}
		}
		proof, proofErr := l.proveCarriedHeads(ctx, decision, mainSHA)
		if proofErr != nil {
			endInputs()
			return nil, fmt.Errorf("staging %s: %w", decision.ItemID, proofErr)
		}
		if l.cfg.afterPhase1Proof != nil {
			l.cfg.afterPhase1Proof(decision, proof)
		}
		// A proved-stale node base is never a reset target or a continuation point.
		if proof.isStale(decision.NodeBaseSHA) {
			decision.NodeBaseSHA = ""
		}
		retired, retireErr := l.retirePreviouslyRefusedSuccessor(ctx, decision)
		endInputs()
		if retireErr != nil {
			return nil, retireErr
		}
		if retired {
			continue
		}
		if evaluatorNode(decision) && !verifyNoVerdictReturn(decision.Returned) && decision.SplitDonor == nil {
			// The judge owns this node's staging, including the verdict location.
			// A returned evaluator first needs its pinned candidate staged, possibly
			// on a cold lane, before the judge can prepare its own inputs.
			// A split-part taking the donor whole also needs the donor candidate
			// staged onto the lane before its evaluator runs.
			if !l.nonLanding && decision.Workflow != nil && decision.NodeIndex > 0 && !decision.WorkflowRestart && len(decision.ReusedNodes) == 0 && !decision.FreshNodeStage && !freshConflictReturn(decision) {
				handled, rebaseErr := l.betweenNodeRebaseTrunkGreen(ctx, &decision, nil, mainSHA, result)
				if rebaseErr != nil {
					if holdErr := l.holdStageFailed(ctx, decision, "between-node rebase", rebaseErr); holdErr != nil {
						return nil, holdErr
					}
					continue
				}
				if handled {
					continue
				}
			}
			staged = append(staged, decision)
			continue
		}
		failStage := func(step string, stepErr error) error {
			if refusal := asLaneRefusal(stepErr); refusal != nil {
				refusal.ExcludedRunID = request.RunID
				if err := l.takeLaneOutOfRotation(ctx, refusal); err != nil {
					return err
				}
				l.mu.Lock()
				l.laneRefusedNow = true
				l.mu.Unlock()
				return nil
			}
			var ph *lanepool.PreserveHoldError
			if errors.As(stepErr, &ph) && ph.Reason != "" {
				if stoppedByOperator(ctx, stepErr) || ctx.Err() != nil || l.cfg.Store == "" {
					return stepErr
				}
				return l.holdItemFault(ctx, Candidate{ItemID: request.ItemID, RunID: request.RunID, LaneID: decision.LaneID}, ph.Reason, stepErr.Error())
			}
			return l.holdStageFailed(ctx, decision, step, stepErr)
		}
		boundRetry := decision.BreakerRetryRunID != "" && decision.BlockConflict == nil
		if boundRetry && decision.BreakerBinding.HeadSHA != "" {
			b := decision.BreakerBinding
			for _, sha := range []string{b.HeadSHA, b.BaseSHA} {
				if _, err := l.git(ctx, l.cfg.Root, "cat-file", "-e", sha+"^{commit}"); err != nil {
					if err := failStage("restore reviewed candidate", &lanepool.PreserveHoldError{Reason: ReasonCandidateLost, Err: fmt.Errorf("reviewed candidate %s (base %s) cannot be restored: %w", b.HeadSHA, b.BaseSHA, err)}); err != nil {
						return nil, err
					}
					boundRetry = false
					break
				}
			}
			if !boundRetry {
				continue
			}
		}
		endPrepare := timeHandoffPhase(ctx, "stage_prepare")
		baseSHA := mainSHA
		if IsTrunkFixer(decision.ItemID) || IsDisabledRepair(decision.ItemID) {
			proceed, checkedTip, tipErr := l.verifyTrunkFixerBeforeDispatch(ctx, decision)
			if tipErr != nil {
				endPrepare()
				if holdErr := failStage("pre-dispatch tip verification", tipErr); holdErr != nil {
					return nil, holdErr
				}
				continue
			}
			if !proceed {
				endPrepare()
				continue
			}
			if checkedTip != "" {
				baseSHA = checkedTip
			}
		} else {
			proceed, preErr := l.preflightTrunkBeforeDispatch(ctx, decision, baseSHA)
			if preErr != nil {
				endPrepare()
				if errors.Is(preErr, errRestartPending) {
					// A restart pause is not a stage failure: return it so the
					// loop pauses cleanly without faulting the item.
					return nil, preErr
				}
				if holdErr := failStage("pre-dispatch trunk preflight", preErr); holdErr != nil {
					return nil, holdErr
				}
				continue
			}
			if !proceed {
				endPrepare()
				continue
			}
		}
		var endingCapability string
		if request.Backend != "command" && len(request.Command) > 0 {
			endingCapability = l.endingCapabilities[request.Command[0]]
		}
		spec := StageSpec{
			EndingCapability: endingCapability,
			SessionHandoff:   decision.SessionHandoff,
			Policy:           l.currentPolicy(),
			Kind:             decision.Kind,
			IntakeSource:     decision.IntakeSource,
			LaneID:           decision.LaneID, ItemID: request.ItemID, RunID: request.RunID,
			ForkLane: l.laneForkTarget(decision.LaneID) != "",
			Backend:  request.Backend, BaseSHA: baseSHA, WorkingDir: request.WorkingDir,
			TimeoutMS: request.TimeoutMS, BlockConflict: decision.BlockConflict, SplitCall: decision.SplitCall, RewriteCall: decision.RewriteCall, FilingRead: decision.FilingRead,
			LeftUndone:      decision.LeftUndone,
			RepeatedUnfixed: decision.RepeatedUnfixed,
			Returned:        decision.Returned, RepeatedCall: decision.RepeatedCall,
			RetryCandidate:        decision.RetryCandidate,
			UnreadFooter:          decision.UnreadFooter,
			ClassifyRetry:         decision.ClassifyRetry,
			AllowsNoChange:        l.allowsNoChangeDecision(decision),
			ConflictAnswerOnTrunk: conflictAnswerSkipsObjectorHead(decision),
		}
		spec.BreakerRetryBrief = decision.BreakerRetryBrief
		if decision.BreakerTriage {
			spec.BreakerTrigger = decision.Reason
		}
		if len(decision.LeftUndone) > 0 {
			spec.Isolated = true
			if decision.LeftUndoneCandidate != nil {
				spec.KeptHeadSHA = decision.LeftUndoneCandidate.HeadSHA
				spec.KeptItemBaseSHA = decision.LeftUndoneCandidate.BaseSHA
			}
		} else if decision.LeftUndoneCandidate != nil {
			spec.KeptHeadSHA = decision.LeftUndoneCandidate.HeadSHA
			spec.KeptItemBaseSHA = decision.LeftUndoneCandidate.BaseSHA
		}
		spec.AnswerRunID = decision.AnswerRunID
		if decision.DesignContinuationFrom != "" {
			spec.SessionID = decision.DesignerSessionID
			spec.DesignContinuationHead = decision.DesignContinuationHead
		} else if decision.BlockConflict != nil && decision.BlockConflict.TriageVersion == "" && decision.BlockConflict.ObjectorHeadSHA != "" && !conflictAnswerSkipsObjectorHead(decision) {
			stale, staleErr := l.freshAnswerObjectorStale(ctx, decision, mainSHA)
			if staleErr != nil {
				if holdErr := failStage("prove fresh answer objector head", staleErr); holdErr != nil {
					return nil, holdErr
				}
				continue
			}
			if stale {
				decision.ConflictAnswerOnTrunk = true
				spec.ConflictAnswerOnTrunk = true
				if decision.NodeBaseSHA == decision.BlockConflict.ObjectorHeadSHA {
					decision.NodeBaseSHA = ""
				}
			} else {
				spec.KeptHeadSHA = decision.BlockConflict.ObjectorHeadSHA
				spec.KeptItemBaseSHA = decision.BlockConflict.LastTakeInSHA
				if spec.KeptItemBaseSHA == "" {
					spec.KeptItemBaseSHA = mainSHA
				}
			}
		} else if decision.Workflow != nil && decision.Workflow.Name == "conflict-answer" && decision.BlockConflict != nil &&
			decision.DesignContinuationHead == "" && decision.NodeBaseSHA == decision.BlockConflict.ObjectorHeadSHA &&
			(decision.BlockConflict.TriageVersion != "" || conflictAnswerSkipsObjectorHead(decision)) {
			decision.NodeBaseSHA = ""
		} else if decision.ConflictID != "" && decision.BlockConflict == nil && !decision.ConflictAnswerOnTrunk && l.cfg.Store != "" {
			if conflict, ok, err := l.stageConflictForItem(ctx, request.ItemID); err != nil {
				if holdErr := failStage("read answered conflict", err); holdErr != nil {
					return nil, holdErr
				}
				continue
			} else if ok && conflict.ObjectorHeadSHA != "" {
				branchOnlyCutLanded := conflict.CutSHA != "" && conflict.ObjectorHeadSHA == conflict.LastTakeInSHA
				if branchOnlyCutLanded {
					if target := l.laneTarget(decision.LaneID); target != "" && conflict.DesignBranchHeadSHA != "" && l.headOf(ctx, decision.LaneID) == conflict.DesignBranchHeadSHA {
						if status, sErr := l.git(ctx, target, "status", "--porcelain", "--untracked-files=all"); sErr == nil && strings.TrimSpace(status) == "" {
							_, _ = l.git(ctx, target, "reset", "--hard", "-q", mainSHA)
						}
					}
				} else if conflict.DesignBranchHeadSHA != "" || !objectorHeadStale(&conflict) {
					resumeHead := conflict.DesignBranchHeadSHA
					// A squash-landed conflict answer is a replay target, not the worker's
					// preserved build candidate. Keep the objector head so the answered
					// resume can rebase its build commits onto AnswerHead below.
					if decision.Reason == ReasonConflictAnswered && conflict.AnswerHead != "" && conflict.AnswerHead != conflict.DesignBranchHeadSHA && conflict.ObjectorHeadSHA != conflict.LastTakeInSHA {
						resumeHead = conflict.ObjectorHeadSHA
					} else if resumeHead == "" {
						resumeHead = conflict.ObjectorHeadSHA
					}
					spec.KeptHeadSHA = resumeHead
					if conflict.LastTakeInSHA != "" {
						spec.KeptItemBaseSHA = conflict.LastTakeInSHA
					}
				}
				if request.SessionTurn && conflict.ObjectorSessionID != "" && !proof.isStale(conflict.ObjectorHeadSHA) && !proof.isStale(conflict.DesignBranchHeadSHA) {
					spec.SessionID = conflict.ObjectorSessionID
					laneDir := l.laneDirPath(decision.LaneID)
					if mkErr := os.MkdirAll(laneDir, 0o755); mkErr != nil {
						if holdErr := failStage("create item lane directory", mkErr); holdErr != nil {
							return nil, holdErr
						}
						continue
					}
					if wErr := os.WriteFile(filepath.Join(laneDir, SessionIDFile), []byte(conflict.ObjectorSessionID+"\n"), 0o644); wErr != nil {
						if holdErr := failStage("restore objector session", wErr); holdErr != nil {
							return nil, holdErr
						}
						continue
					}
					if conflict.RunID != "" && l.cfg.Root != "" {
						objectorRunDir := RunDir(l.cfg.Root, conflict.RunID)
						if id, idErr := ReadSessionID(objectorRunDir); idErr == nil && id == conflict.ObjectorSessionID {
							cap, capErr := stagedEndingCapability(objectorRunDir)
							if capErr != nil {
								if holdErr := failStage("restore objector ending capability", capErr); holdErr != nil {
									return nil, holdErr
								}
								continue
							}
							if wErr := os.WriteFile(filepath.Join(laneDir, endingCapabilityFile), []byte(cap+"\n"), 0o644); wErr != nil {
								if holdErr := failStage("restore objector ending capability", wErr); holdErr != nil {
									return nil, holdErr
								}
								continue
							}
						}
					}
				}
			}
		}
		if isConflictAnswerNode(decision, "check") && decision.RetryCandidate != nil && decision.RetryCandidate.Available {
			// A read-only check retry keeps the already committed answer as its checkout.
			// Base and head are equal here by design: the preceding answer, not this check,
			// is the writer whose candidate must survive the retry.
			spec.KeptHeadSHA = decision.RetryCandidate.HeadSHA
			spec.KeptItemBaseSHA = decision.RetryCandidate.BaseSHA
			spec.ConflictAnswerOnTrunk = false
			spec.Continue = false
			spec.WorktreePrepared = false
		}
		if err := l.stageNodeSession(ctx, &decision, &spec); err != nil {
			if holdErr := failStage("stage node session", err); holdErr != nil {
				return nil, holdErr
			}
			continue
		}
		if err := l.stageWorkerSession(&decision, &spec); err != nil {
			if holdErr := failStage("stage worker session", err); holdErr != nil {
				return nil, holdErr
			}
			continue
		}
		if len(decision.Parallel) == 0 {
			if err := l.stageInfrastructureSession(ctx, &decision, &spec); err != nil {
				if holdErr := failStage("stage recovered backend session", err); holdErr != nil {
					return nil, holdErr
				}
				continue
			}
		}
		if err := l.stageLandingAnswer(ctx, decision, &spec); err != nil {
			if holdErr := failStage("stage landing answer", err); holdErr != nil {
				return nil, holdErr
			}
			continue
		}
		freshCandidateRetry := decision.RetryCandidate != nil && decision.RetryCandidate.Available
		if freshCandidateRetry {
			spec.KeptHeadSHA = decision.RetryCandidate.HeadSHA
			spec.KeptItemBaseSHA = decision.RetryCandidate.BaseSHA
		}
		conflictReturn := conflictBuildReturn(decision.Returned) && !request.SessionTurn
		freshCandidateReturn := (decision.Reason == ReasonReturned || decision.Action == ActionRetry) && (verifyBuildReturn(decision.Returned) || verifyNoVerdictReturn(decision.Returned) || gateBuildReturn(decision.Returned) || pieceScopeReturn(decision.Returned) || readOnlyBoundaryReturn(decision.Returned) || conflictBuildReturn(decision.Returned)) && !request.SessionTurn
		if freshCandidateReturn && !conflictReturn {
			// A fresh build run keeps the candidate the verifier or gate read, even on a cold lane.
			s := decision.Returned.WorkerSession
			spec.KeptHeadSHA = s.HeadSHA
			spec.KeptItemBaseSHA = s.BaseSHA
		} else if !request.SessionTurn &&
			(((decision.Reason == ReasonReturned || ((decision.Reason == ReasonConflictAnswered || decision.Reason == ReasonConflictDesign) && conflictBuildReturn(decision.Returned))) && decision.Returned != nil &&
				((decision.Returned.WorkerSession != nil && decision.LaneID == decision.Returned.WorkerSession.LaneID) ||
					decision.Returned.Cause == RefusalConflict ||
					(decision.Workflow != nil && decision.NodeIndex == 0))) ||
				(conflictAnswerSkipsObjectorHead(decision) && decision.NodeIndex == 0 && decision.DesignContinuationHead == "")) {
			// A conflict-answer run returned after a conflict carries ReasonConflictAnswered, not
			// ReasonReturned, but it is reset the same way: left on its stale base it would
			// repeat the identical rebase conflict on every attempt.
			// A returned run that continues no session starts from a clean lane. A workflow
			// restarted at its first stage is cut from the node base, so a commit the earlier
			// candidate left on the lane (it stays pinned) cannot turn a read-only first stage
			// into a boundary violation.
			revision := l.trunkRef()
			if decision.Workflow != nil && decision.NodeBaseSHA != "" {
				revision = decision.NodeBaseSHA
			}
			// A collected lane can retain its metadata directory after GC removes only
			// the checkout. Reset only a real worktree; Stage creates a cold one.
			if _, statErr := os.Stat(filepath.Join(l.laneTarget(decision.LaneID), ".git")); statErr != nil {
				revision = ""
			}
			if revision != "" {
				if err := l.resetLaneTo(ctx, decision.LaneID, revision); err != nil {
					if holdErr := failStage("reset lane", err); holdErr != nil {
						return nil, holdErr
					}
					continue
				}
			}
		}
		// Phase 2: drop only the carried heads phase 1 proved stale. This runs after the
		// candidate and returned-session carry-over is set and before the split donor is read.
		// A proved-stale evaluator SplitDonor is dropped too, so Continue stays false for it (D-ISD4 group 7).
		carriedHeadDropped := proof.isStale(spec.KeptHeadSHA) ||
			(decision.SplitDonor != nil && evaluatorNode(decision) && proof.isStale(decision.SplitDonor.SHA))
		dropStaleCarriedHead(&spec, &decision, proof)
		pinVerdict, applyErr := l.applyItemPinAndLane(ctx, decision, proof)
		if applyErr != nil {
			if holdErr := failStage("stale item pin or lane", applyErr); holdErr != nil {
				return nil, holdErr
			}
			continue
		}
		spec.PinVerdict = pinVerdict
		if decision.SplitDonor != nil {
			spec.KeptHeadSHA = decision.SplitDonor.SHA
			spec.KeptItemBaseSHA = decision.SplitDonor.BaseSHA
			spec.Continue = false
		}
		// Drop an inherited handle before stageComment, which pins and records the session
		// its comment run launches under; clearing later would launch a different one.
		normalizeDispatchSession(request, &spec)
		if err := l.stageComment(ctx, &decision, &spec); err != nil {
			if holdErr := failStage("stage comment", err); holdErr != nil {
				return nil, holdErr
			}
			continue
		}
		if conflictBuildReturn(decision.Returned) {
			spec.ConflictMarkers = l.conflictReturnMarkers(ctx, decision.Returned)
		}
		revertedSession := decision.Returned != nil && (decision.Returned.Cause == RefusalReverted || decision.Returned.Cause == RefusalLiveRun || decision.Returned.Cause == RefusalConflict) && request.SessionTurn
		// A retry that keeps the readers its earlier attempt passed starts a new attempt at
		// a later node (retainedReaders), on the current trunk and on whatever lane the plan
		// offered. Its first node is staged fresh, like node 0: it continues no lane state,
		// so the lane is not required to sit at this attempt's node start.
		if decision.Action == ActionRetry && len(decision.ReusedNodes) > 0 && decision.NodeBaseSHA != "" && spec.KeptHeadSHA == "" && decision.NodeBaseSHA != baseSHA {
			keptItemBase := baseSHA
			if mb, err := l.git(ctx, l.cfg.Root, "merge-base", baseSHA, decision.NodeBaseSHA); err == nil && strings.TrimSpace(mb) != "" {
				keptItemBase = strings.TrimSpace(mb)
			}
			spec.KeptHeadSHA = decision.NodeBaseSHA
			spec.KeptItemBaseSHA = keptItemBase
		}
		freshRetry := len(decision.ReusedNodes) > 0 && !decision.WorkflowRestart && decision.ConflictID == ""
		resumeCommitted := false
		if decision.Workflow != nil {
			refreshDecisionCommandStage(l.cfg.Root, &decision)
			if decision.RunRequest != nil && request != nil && decision.RunRequest.Backend == "command" {
				request.Command = append([]string(nil), decision.RunRequest.Command...)
			}
			node := decision.Workflow.Stages[decision.NodeIndex]
			spec.Node = &node
			paths, err := l.nodeInputPaths(ctx, decision)
			if err != nil {
				if holdErr := failStage("stage node inputs", err); holdErr != nil {
					return nil, holdErr
				}
				continue
			}
			spec.InputPaths = paths
			if !boundRetry && !revertedSession && !freshConflictReturn(decision) && !carriedHeadDropped {
				spec.Continue = spec.Continue || (decision.NodeIndex > 0 && !freshRetry && !freshCandidateReturn && decision.RetryCandidate == nil) || decision.WorkflowRestart
			}
			if decision.NodeIndex >= 1 && spec.KeptHeadSHA == "" &&
				decision.RetryCandidate == nil && decision.Returned == nil &&
				((decision.NodeIndex == 1 && classificationNode(decision.Workflow.Stages[0]) &&
					(l.laneForkTarget(decision.LaneID) == "" || (decision.Reason == "workflow-next-node" && decision.NodeStartRunID == ""))) ||
					(decision.FreshNodeStage && decision.Reason == "workflow-next-node" && decision.NodeStartRunID == "")) {
				// A fresh successor may have reclaimed a different lane. The
				// classifier's or released read-only first stage's repository base
				// and a prior item's target marker do not establish the next writer's base.
				spec.Continue = false
			}
			if spec.Continue {
				spec.PreviousRunID = decision.NodeStartRunID
				if decision.RepeatedCall != nil && decision.RepeatedCall.RunID != "" {
					spec.PreviousRunID = decision.RepeatedCall.RunID
				} else if decision.Returned != nil && decision.Returned.RunID != "" {
					spec.PreviousRunID = decision.Returned.RunID
				} else if spec.PreviousRunID == "" {
					if prev, prevErr := l.stagedNodeRun(decision); prevErr == nil && prev != "" {
						spec.PreviousRunID = prev
					} else if pred, predErr := l.workflowPredecessorRun(ctx, decision); predErr != nil {
						endPrepare()
						if holdErr := failStage("read workflow predecessor", predErr); holdErr != nil {
							return nil, holdErr
						}
						continue
					} else if pred != "" {
						spec.PreviousRunID = pred
					}
				}
			}
			if decision.WorkflowRestart && len(decision.Parallel) > 0 && decision.NodeIndex == 0 {
				previous, err := l.stagedNodeRun(decision)
				if err != nil {
					if holdErr := failStage("read staged node run", err); holdErr != nil {
						return nil, holdErr
					}
					continue
				}
				if previous == "" {
					spec.Continue = false
				}
			}
			if decision.WorkflowRestart && len(decision.Parallel) == 0 && !l.nonLanding {
				previous, stagedErr := l.stagedNodeRun(decision)
				if stagedErr != nil {
					if holdErr := failStage("read staged node run", stagedErr); holdErr != nil {
						return nil, holdErr
					}
					continue
				}
				// A crash before first staging owns no existing lane contents.
				// Keep the ordinary unlanded-commit refusal in that case.
				if previous == "" && decision.NodeIndex == 0 {
					spec.Continue = false
				} else {
					target := l.laneTarget(decision.LaneID)
					nodeBase := decision.NodeBaseSHA
					if decision.NodeIndex == 0 && previous != "" && (decision.NodeStartRunID == "" || nodeBase == "") {
						raw, err := os.ReadFile(filepath.Join(RunDir(l.cfg.Root, previous), BaseSHAFile))
						if err == nil {
							if s := strings.TrimSpace(string(raw)); s != "" {
								nodeBase = s
							}
						} else if decision.NodeStartRunID == "" {
							if holdErr := failStage("read staged base", err); holdErr != nil {
								return nil, holdErr
							}
							continue
						}
					}
					if nodeBase == "" {
						nodeBase = l.laneBase(decision.LaneID)
					}
					if nodeBase == "" && l.cfg.Store != "" {
						if pb, pbErr := l.pendingItemBase(ctx, request.ItemID); pbErr == nil && pb != "" {
							nodeBase = pb
						}
					}
					if decision.NodeIndex == 0 && nodeBase != "" {
						spec.BaseSHA = nodeBase
					}
					if spec.BaseSHA == "" {
						if nodeBase != "" {
							spec.BaseSHA = nodeBase
						} else {
							spec.BaseSHA = baseSHA
						}
					}
					forkTarget := l.laneForkTarget(decision.LaneID)
					_, gitStatErr := os.Stat(filepath.Join(target, ".git"))
					if forkTarget == "" && (os.IsNotExist(gitStatErr) || errors.Is(gitStatErr, syscall.ENOTDIR)) {
						// No salvageable worktree exists (missing directory, dangling pool
						// symlink, or directory without .git). Remove any stale symlink and
						// fall back to re-staging a fresh worktree from the pool or repo.
						if linfo, lerr := os.Lstat(target); lerr == nil && linfo.Mode()&os.ModeSymlink != 0 {
							if rmErr := os.Remove(target); rmErr != nil && !os.IsNotExist(rmErr) {
								if holdErr := failStage("remove broken restart worktree symlink", rmErr); holdErr != nil {
									return nil, holdErr
								}
								continue
							}
						}
						if decision.NodeIndex > 0 && nodeBase != "" && spec.KeptHeadSHA == "" {
							if _, revErr := l.revParse(ctx, l.cfg.Root, nodeBase+"^{commit}"); revErr == nil {
								itemBase := nodeBase
								if l.cfg.Store != "" {
									if base, baseErr := l.pendingItemBase(ctx, request.ItemID); baseErr == nil && base != "" {
										itemBase = base
									}
								}
								if itemBase == nodeBase {
									if laneItemBase := l.laneFile(decision.LaneID, ItemBaseSHAFile); laneItemBase != "" {
										itemBase = laneItemBase
									}
								}
								spec.KeptHeadSHA = nodeBase
								spec.KeptItemBaseSHA = itemBase
							}
						}
						if spec.BaseSHA == "" {
							if nodeBase != "" {
								spec.BaseSHA = nodeBase
							} else {
								spec.BaseSHA = baseSHA
							}
						}
						spec.Continue = false
					} else {
						if previous != "" && restartWriter(decision) {
							itemBase, scopeBase, err := l.committedRestartBases(ctx, decision.LaneID, nodeBase)
							if err != nil {
								if holdErr := failStage("inspect restart lane", err); holdErr != nil {
									return nil, holdErr
								}
								continue
							}
							if itemBase != "" {
								resumeCommitted = true
								spec.KeptItemBaseSHA = itemBase
								nodeBase, decision.NodeBaseSHA = scopeBase, scopeBase
							}
						}
						preserveReason := "orphaned workflow restarted"
						if decision.UnreadFooter != "" {
							preserveReason = unreadFooterReason(decision.UnreadFooter)
						}
						if err := l.preserveWorkFromBase(ctx, decision.LaneID, previous, nodeBase, preserveReason); err != nil {
							if holdErr := failStage("preserve workflow lane", err); holdErr != nil {
								return nil, holdErr
							}
							continue
						}
						resetTo := nodeBase
						if resumeCommitted {
							resetTo = "HEAD"
						}
						spec.RestartResetTo = resetTo
					}
				}
			}
			// Report-only workflows retain their original handoff. Once a graph
			// declares named files, only explicit producer edges carry inputs,
			// except when a proposal-only predecessor proposed no graph replacement.
			if !workflowHasNamedFiles(decision.Workflow) {
				spec.PreviousReport = decision.PreviousReport
			} else if workflowProposalOnlyPredecessors(decision.Workflow, decision.NodeIndex) {
				reportPath, reportText, reportErr := l.proposalPredecessorReport(ctx, decision)
				if reportErr != nil {
					if holdErr := failStage("read predecessor report", reportErr); holdErr != nil {
						return nil, holdErr
					}
					continue
				}
				spec.PreviousReport = reportPath
				spec.PreviousReportText = reportText
			}
		}
		if !l.nonLanding && spec.Continue && !decision.WorkflowRestart && !revertedSession && !freshRetry && !freshCandidateRetry {
			expectedHead := decision.NodeBaseSHA
			if request.SessionTurn && decision.Returned != nil && decision.Returned.WorkerSession != nil && decision.Returned.WorkerSession.HeadSHA != "" {
				expectedHead = decision.Returned.WorkerSession.HeadSHA
			}
			if expectedHead != "" && l.laneForkTarget(decision.LaneID) == "" {
				if _, statErr := os.Stat(filepath.Join(l.lanePath(decision.LaneID), ".git")); os.IsNotExist(statErr) {
					itemBase := expectedHead
					if l.cfg.Store != "" {
						if base, baseErr := l.pendingItemBase(ctx, request.ItemID); baseErr == nil && base != "" {
							itemBase = base
						}
					}
					if itemBase == expectedHead {
						if laneItemBase := l.laneFile(decision.LaneID, ItemBaseSHAFile); laneItemBase != "" {
							itemBase = laneItemBase
						}
					}
					spec.KeptHeadSHA = expectedHead
					spec.KeptItemBaseSHA = itemBase
					spec.Continue = false
				}
			}
			if spec.Continue && expectedHead != "" {
				restaged, prepErr := l.prepareContinuedLane(ctx, decision, request.ItemID, expectedHead)
				if prepErr != nil {
					if holdErr := failStage("prepare continued lane", prepErr); holdErr != nil {
						return nil, holdErr
					}
					continue
				}
				if restaged && l.cfg.Store != "" && spec.ItemBaseSHA == "" {
					if itemBase, baseErr := l.pendingItemBase(ctx, request.ItemID); baseErr == nil && itemBase != "" {
						spec.ItemBaseSHA = itemBase
					}
				}
			}
			if decision.Workflow != nil && decision.NodeIndex > 0 && len(decision.Parallel) == 0 && !strings.HasPrefix(request.WorkingDir, "nodes/") && !joinStage(decision) &&
				decision.BlockConflict == nil && decision.ConflictID == "" && decision.DesignContinuationFrom == "" && len(decision.LeftUndone) == 0 && decision.SplitDonor == nil && !decision.FreshNodeStage {
				handled, rebaseErr := l.betweenNodeRebaseTrunkGreen(ctx, &decision, &spec, mainSHA, result)
				if rebaseErr != nil {
					if holdErr := failStage("between-node rebase", rebaseErr); holdErr != nil {
						return nil, holdErr
					}
					continue
				}
				if handled {
					continue
				}
			}
		}
		if handled, restageErr := l.restageAnsweredConflict(ctx, &decision, &spec, mainSHA, result); restageErr != nil {
			endPrepare()
			if holdErr := failStage("restage answered conflict", restageErr); holdErr != nil {
				return nil, holdErr
			}
			continue
		} else if handled {
			endPrepare()
			continue
		}
		// The blocker advance runs before any preserved-work preparation, so it never
		// moves spec.BaseSHA after spec.WorktreePrepared is set (D-ORPD2).
		if !boundRetry {
			if handled, rebaseErr := l.advanceStaleWorkflowSpecForLandedBlockers(ctx, &decision, &spec, mainSHA, result); rebaseErr != nil {
				endPrepare()
				if holdErr := failStage("advance stale workflow base", rebaseErr); holdErr != nil {
					return nil, holdErr
				}
				continue
			} else if handled {
				endPrepare()
				continue
			}
		}
		retryDonor, retryErr := l.operatorRetryDonor(ctx, &decision, &spec, freshCandidateRetry, freshCandidateReturn, revertedSession)
		if retryErr != nil {
			if holdErr := failStage("read operator-retry donor", retryErr); holdErr != nil {
				return nil, holdErr
			}
			continue
		}
		readOnlyOrCommandNode := spec.Node != nil && (spec.Node.Access == "read_only" || spec.Node.Access == "read-only" || spec.Node.Kind == "command")
		normalWorkflowAdvance := decision.Reason == "workflow-next-node" && !decision.WorkflowRestart
		applyPreserved := !readOnlyOrCommandNode && (retryDonor != nil || (spec.Continue && !normalWorkflowAdvance) || decision.Reason == "earlier run orphaned by a loop stop" || decision.RepeatedCall != nil)
		if !boundRetry && !l.nonLanding && applyPreserved && (retryDonor != nil || (!freshRetry && !freshCandidateReturn && !freshCandidateRetry && !revertedSession &&
			(spec.KeptHeadSHA == "" || spec.KeptHeadSHA == spec.BaseSHA))) {
			prevRun := spec.PreviousRunID
			if prevRun == "" {
				if decision.RepeatedCall != nil && decision.RepeatedCall.RunID != "" {
					prevRun = decision.RepeatedCall.RunID
				} else if decision.Returned != nil && decision.Returned.RunID != "" {
					prevRun = decision.Returned.RunID
				} else if decision.SupersedesRunID != "" {
					prevRun = decision.SupersedesRunID
				}
			}
			donor, pErr := retryDonor, error(nil)
			if donor == nil {
				donor, pErr = l.preservedWorkForDecision(ctx, decision, prevRun)
			}
			if pErr != nil {
				if holdErr := failStage("read preserved work", pErr); holdErr != nil {
					return nil, holdErr
				}
				continue
			} else if p := donor; p != nil && p.Ref != "" {
				skipSameDirty := false
				if p.LaneID == decision.LaneID && (decision.WorkflowRestart || (spec.Continue && func() bool {
					status, err := l.git(ctx, l.laneTarget(decision.LaneID), "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal")
					return err == nil && strings.TrimSpace(status) != ""
				}())) {
					skipSameDirty = true
				}
				if !skipSameDirty {
					stager, isLaneStager := l.cfg.Stage.(*LaneStager)
					if spec.Continue || isLaneStager {
						if !spec.Continue {
							if err := stager.ensureWorktree(ctx, spec, l.lanePath(decision.LaneID), l.laneTarget(decision.LaneID)); err != nil {
								if holdErr := failStage("ensure worktree for preserved work", err); holdErr != nil {
									return nil, holdErr
								}
								continue
							}
							spec.WorktreePrepared = true
						}
						if retryDonor != nil && spec.Continue && l.laneForkTarget(decision.LaneID) == "" {
							// A continued lane was prepared at the pinned base; move it to the
							// trunk tip the carried donor replays onto (D-ORPD2).
							if _, err := l.prepareContinuedLane(ctx, decision, request.ItemID, spec.BaseSHA); err != nil {
								if holdErr := failStage("stage operator-retry donor at trunk tip", err); holdErr != nil {
									return nil, holdErr
								}
								continue
							}
							spec.KeptHeadSHA, spec.KeptItemBaseSHA = "", ""
						}
						end := l.beginLaneStaging(decision.LaneID)
						conflict, applyErr := l.applyPreservedWork(ctx, decision.LaneID, l.laneTarget(decision.LaneID), *p)
						end()
						if applyErr != nil {
							if holdErr := failStage("apply preserved work", applyErr); holdErr != nil {
								return nil, holdErr
							}
							continue
						}
						if conflict == nil && retryDonor != nil {
							// Only a clean replay carries the donor forward (D-ORPD2).
							spec.CarriedPreserved = retryDonor
						}
						if conflict != nil {
							spec.preservedConflict = conflict
							if l.laneForkTarget(decision.LaneID) == "" {
								// The dispatch's usual base may be green. Conflict work
								// starts at the actual trunk tip, with a fresh offer range.
								tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
								if err != nil {
									if holdErr := failStage("read trunk for preserved conflict", err); holdErr != nil {
										return nil, holdErr
									}
									continue
								}
								if _, err := l.prepareContinuedLane(ctx, decision, request.ItemID, tip); err != nil {
									if holdErr := failStage("stage preserved conflict at trunk tip", err); holdErr != nil {
										return nil, holdErr
									}
									continue
								}
								spec.BaseSHA, spec.ItemBaseSHA = tip, tip
								spec.KeptHeadSHA, spec.KeptItemBaseSHA = "", ""
							}
						}
					}
				}
			}
		}
		if boundRetry {
			b := decision.BreakerBinding
			spec.KeptHeadSHA, spec.KeptItemBaseSHA = b.HeadSHA, b.BaseSHA
			spec.Continue, spec.WorktreePrepared, spec.RestartResetTo = false, false, ""
			spec.BaseSHA = mainSHA
			if b.HeadSHA != "" {
				spec.BaseSHA = b.BaseSHA
			}
			spec.SessionID = ""
		}
		endPrepare()
		endStageLane := timeHandoffPhase(ctx, "stage_lane")
		observation, observeErr := pipelineStart(l.cfg.Root, spec.RunID, "stage")
		if observeErr != nil {
			endStageLane()
			if holdErr := failStage("start stage pipeline", observeErr); holdErr != nil {
				return nil, holdErr
			}
			continue
		}
		err := l.stageLane(ctx, spec)
		if refusal := asLaneRefusal(err); !boundRetry && refusal != nil && refusal.Reason == ReasonStaleBase {
			// The lane's base predates a landed dependency and the drain is the mover:
			// restage it onto that dependency now and stage again. A conflict is routed
			// by the rebase itself; a failure that remains is held with its clear command.
			moved, handled, restageErr := l.restageRefusedStaleBase(ctx, &decision, &spec, result)
			var holdMsg string
			switch {
			case restageErr != nil:
				holdMsg = fmt.Sprintf("%s; automatic restage failed: %v", refusal.Msg, restageErr)
			case handled:
				if _, routeErr := routeStaleBaseSettlement(ctx, holdlifecycle.SettleStaleBaseInput{
					ItemID: request.ItemID, RunID: request.RunID, RestageAdvanced: true, RestartSafe: true,
				}); routeErr != nil {
					return nil, routeErr
				}
				_ = pipelineFinishWithOutcome(l.cfg.Root, spec.RunID, observation, "failed", refusal.Msg)
				endStageLane()
				continue
			case moved:
				if _, routeErr := routeStaleBaseSettlement(ctx, holdlifecycle.SettleStaleBaseInput{
					ItemID: request.ItemID, RunID: request.RunID, RestageAdvanced: true, RestartSafe: true,
				}); routeErr != nil {
					return nil, routeErr
				}
				err = l.stageLane(ctx, spec)
				if again := asLaneRefusal(err); again != nil && again.Reason == ReasonStaleBase {
					holdMsg = fmt.Sprintf("%s; automatic restage did not clear it", again.Msg)
				}
			default:
				holdMsg = fmt.Sprintf("%s; automatic restage found no landed dependency on the trunk to restage onto", refusal.Msg)
			}
			if holdMsg != "" {
				if _, routeErr := routeStaleBaseSettlement(ctx, holdlifecycle.SettleStaleBaseInput{
					ItemID: request.ItemID, RunID: request.RunID,
				}); routeErr != nil {
					return nil, routeErr
				}
				_ = pipelineFinishWithOutcome(l.cfg.Root, spec.RunID, observation, "failed", holdMsg)
				endStageLane()
				if holdErr := failStage("restage stale base", &lanepool.PreserveHoldError{Reason: ReasonStaleBase, Err: errors.New(holdMsg)}); holdErr != nil {
					return nil, holdErr
				}
				continue
			}
		}
		var finishErr error
		switch {
		case err == nil:
			finishErr = pipelineFinish(l.cfg.Root, spec.RunID, observation)
		case isStageTimeout(err):
			finishErr = pipelineFinishWithOutcome(l.cfg.Root, spec.RunID, observation, "timed_out", err.Error())
		default:
			finishErr = pipelineFinishWithOutcome(l.cfg.Root, spec.RunID, observation, "failed", err.Error())
		}
		if finishErr != nil && err == nil {
			endStageLane()
			if holdErr := failStage("finish stage pipeline", finishErr); holdErr != nil {
				return nil, holdErr
			}
			continue
		}
		endStageLane()
		if err == nil {
			endRecordStaged := timeHandoffPhase(ctx, "record_staged_node")
			if compactErr := l.compactDesignerForStage(ctx, &decision); compactErr != nil {
				endRecordStaged()
				if holdErr := failStage("compact designer", compactErr); holdErr != nil {
					return nil, holdErr
				}
				continue
			}
			if restoreErr := l.restoreLane(ctx, decision.LaneID); restoreErr != nil {
				endRecordStaged()
				if holdErr := failStage("restore lane", restoreErr); holdErr != nil {
					return nil, holdErr
				}
				continue
			}
			l.clearStageInfraLine(request.ItemID, decision.LaneID)
			if decision.Workflow != nil {
				if !evaluatorNode(decision) {
					if spec.Node != nil && spec.Node.Access == "read_only" && !l.nonLanding {
						if head := l.headOf(ctx, decision.LaneID); head != "" {
							decision.NodeBaseSHA = head
						}
					} else {
						if spec.preservedConflict != nil || decision.NodeBaseSHA == "" || (decision.NodeIndex == 0 && !request.SessionTurn && !resumeCommitted && spec.KeptHeadSHA == "") || revertedSession ||
							(decision.Workflow.Name == "conflict-answer" && decision.BlockConflict != nil && spec.KeptHeadSHA == "" && spec.DesignContinuationHead == "" && !request.SessionTurn && !resumeCommitted && decision.NodeBaseSHA == decision.BlockConflict.ObjectorHeadSHA) {
							decision.NodeBaseSHA = l.laneBase(decision.LaneID)
						}
						var baseErr error
						decision.NodeBaseSHA, baseErr = l.baseInCheckout(ctx, decision.LaneID, decision.NodeBaseSHA)
						if baseErr != nil {
							endRecordStaged()
							if holdErr := failStage("read node base", &lanepool.PreserveHoldError{Reason: ReasonPreserveFailed, Err: baseErr}); holdErr != nil {
								return nil, holdErr
							}
							continue
						}
						if !l.nonLanding && decision.NodeBaseSHA != "" {
							decision.NodeBaseSHA = l.nodeBaseOnCandidate(ctx, l.laneTarget(decision.LaneID), l.laneBase(decision.LaneID), l.headOf(ctx, decision.LaneID), decision.NodeBaseSHA)
						}
					}
				}
				decision.NodeStartRunID = decision.RunRequest.RunID
				if l.nonLanding && !evaluatorNode(decision) {
					backup := spec.Node != nil && spec.Node.Access == "read_only"
					if snapErr := l.snapshotPlainTargetBefore(ctx, decision.RunRequest.RunID, l.plainWorkingTarget(decision), backup); snapErr != nil {
						endRecordStaged()
						if holdErr := failStage("snapshot plain target", snapErr); holdErr != nil {
							return nil, holdErr
						}
						continue
					}
				}
				if recErr := l.recordStagedNode(ctx, decision); recErr != nil {
					endRecordStaged()
					if holdErr := failStage("record staged node", recErr); holdErr != nil {
						return nil, holdErr
					}
					continue
				}
			}
			endRecordStaged()
			l.releaseMigratedPoolLane(ctx, decision)
			staged = append(staged, decision)
			continue
		}
		if stoppedByOperator(ctx, err) || ctx.Err() != nil {
			return nil, err
		}
		if refusal := asLaneRefusal(err); refusal != nil {
			// The lane's own state refused, not the item and not the machinery: the lane
			// leaves rotation and the item is offered another lane. No infrastructure
			// streak is counted, since nothing will change by waiting.
			refusal.ExcludedRunID = request.RunID
			if err := l.takeLaneOutOfRotation(ctx, refusal); err != nil {
				return nil, err
			}
			l.markStaleBaseAfterAdvance(ctx, refusal)
			l.mu.Lock()
			l.laneRefusedNow = true
			l.mu.Unlock()
			continue
		}
		var pinErr *runPinError
		if errors.As(err, &pinErr) || (!IsItemContent(err) && isPerItemStageFailure(spec, err)) {
			if holdErr := failStage("stage", err); holdErr != nil {
				return nil, holdErr
			}
			continue
		}
		if !IsItemContent(err) {
			l.mu.Lock()
			l.stageLaunch.RecordFault(request.RunID)
			result.InfraFailures++
			l.infraStreak++
			streak := l.infraStreak
			key := request.ItemID + "\x00" + decision.LaneID
			repeated := l.infraLines[key] == err.Error()
			l.infraLines[key] = err.Error()
			l.mu.Unlock()
			if boundaryPkg.IsRegistryLockWaitError(err) {
				l.reportf("loop: staging %s on %s is waiting on worktree registry contention; will retry on a later pass: %v\n", request.ItemID, decision.LaneID, err)
				continue
			}
			if !repeated {
				l.reportf("loop: staging %s on %s failed in the infrastructure class (%d consecutive): %v\n",
					request.ItemID, decision.LaneID, streak, err)
				continue
			}
			if holdErr := l.holdStageFailed(ctx, decision, "stage", fmt.Errorf("staging failure repeated unchanged: %w", err)); holdErr != nil {
				return nil, holdErr
			}
			continue
		}
		l.clearStageInfraLine(request.ItemID, decision.LaneID)
		// The record itself refused: hold this item and keep the rest of the pass. The
		// refusal is recorded before the hold, so a crash between the two still leaves the
		// event a reader needs.
		if holdErr := l.holdLocal(ctx, request.ItemID, ReasonItemUnstagleable); holdErr != nil {
			if faultErr := l.holdItemFault(ctx, Candidate{ItemID: request.ItemID, RunID: request.RunID, LaneID: decision.LaneID}, ReasonStoreReadFailed, holdErr.Error()); faultErr != nil {
				return nil, faultErr
			}
			continue
		}
		l.reportf("loop: holding %s on %s: its own record cannot be staged (%s): %v\n",
			request.ItemID, decision.LaneID, ReasonItemUnstagleable, err)
		if err := l.recordItemRefusal(ctx, request.ItemID, ReasonItemUnstagleable, err.Error()); err != nil {
			return nil, err
		}
	}
	return staged, nil
}

// releaseMigratedPoolLane resets and releases an idle pool lane that held an
// item's previous run after ItemWorktrees moves that item's next dispatch into
// its own item directory.
func (l *Loop) releaseMigratedPoolLane(ctx context.Context, decision Decision) {
	if l.nonLanding || !l.cfg.ItemWorktrees || decision.LaneID == "" || isPoolLaneName(decision.LaneID) {
		return
	}
	var oldLane string
	if decision.Returned != nil && decision.Returned.WorkerSession != nil && isPoolLaneName(decision.Returned.WorkerSession.LaneID) {
		oldLane = decision.Returned.WorkerSession.LaneID
	}
	if oldLane == "" && l.cfg.Store != "" && decision.ItemID != "" && decision.RunRequest != nil {
		s, err := store.OpenRead(ctx, l.cfg.Store)
		if err == nil {
			_ = s.ReadTx(ctx, func(r *store.Reader) error {
				var lane string
				if err := r.QueryRow(`SELECT lane_id FROM runs WHERE item_id = ? AND run_id != ? ORDER BY started_at DESC, run_id DESC LIMIT 1`,
					decision.ItemID, decision.RunRequest.RunID).Scan(&lane); err == nil && isPoolLaneName(lane) {
					oldLane = lane
				}
				return nil
			})
			s.Close()
		}
	}
	if oldLane == "" || oldLane == decision.LaneID || strings.HasPrefix(oldLane, "desk-") {
		return
	}
	if l.cfg.Store != "" {
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return
		}
		var busyByOther bool
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			var state string
			var runID sql.NullString
			var leasedUntil sql.NullInt64
			scanErr := tx.QueryRow(`SELECT state, run_id, leased_until FROM lanes WHERE lane_id = ?`, oldLane).Scan(&state, &runID, &leasedUntil)
			if errors.Is(scanErr, sql.ErrNoRows) {
				return nil
			}
			if scanErr != nil {
				return scanErr
			}
			if state == run.LaneStateLeased && (!leasedUntil.Valid || leasedUntil.Int64 > l.cfg.Now().UTC().UnixMilli()) {
				if !runID.Valid || runID.String == "" {
					busyByOther = true
					return nil
				}
				var ownerItem string
				if err := tx.QueryRow(`SELECT item_id FROM runs WHERE run_id = ?`, runID.String).Scan(&ownerItem); err != nil || ownerItem != decision.ItemID {
					busyByOther = true
					return nil
				}
				if _, err := run.ReleaseLaneByRun(tx, oldLane, runID.String, false, l.cfg.Now().UTC()); err != nil {
					return err
				}
			}
			return nil
		})
		s.Close()
		if err != nil || busyByOther {
			return
		}
	}
	if _, statErr := os.Stat(l.lanePath(oldLane)); statErr == nil {
		if err := l.resetLane(ctx, oldLane); err != nil {
			l.reportf("loop: migrated pool lane %s could not be reset: %v\n", oldLane, err)
		}
	}
}

// runLane executes the already durably handed-off conflict repair inside its
// own bracket. A later pass owns settlement and judgment just as it does for
// ordinary dispatches.
func (l *Loop) runLane(ctx context.Context, decision Decision, mainSHA, tick string, at time.Time, result *LoopResult, timing *PassTiming, watched []string) laneOutcome {
	lane := decision.LaneID
	worktree := l.lanePath(lane)
	request := *decision.RunRequest
	stampDecisionRequest(decision, &request)
	before, err := l.snapshot(ctx, []string{worktree}, watched)
	if err != nil {
		return laneOutcome{err: err}
	}
	if l.nonLanding && before != nil && before.Plain != nil {
		if wErr := writePlainBoundaryFile(l.cfg.Root, request.RunID, "boundary.before.json", before.Plain); wErr != nil {
			return laneOutcome{err: wErr}
		}
	}
	l.mu.Lock()
	if l.active == nil {
		l.active = map[string]bool{}
	}
	l.active[request.RunID] = true
	result.Dispatched++
	tickNumber := result.Ticks
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		delete(l.active, request.RunID)
		l.mu.Unlock()
	}()
	l.reportf("loop: tick %d dispatch %s -> %s on %s\n",
		tickNumber, request.ItemID, request.Backend, lane)
	l.markBracketActive(request.RunID)
	defer l.clearBracketActive(request.RunID)
	_, _, err = l.runRestartable(ctx, request)
	if err != nil {
		return laneOutcome{err: err}
	}
	stop, err := l.closeRunBracket(context.WithoutCancel(ctx), worktree, request, tick, at, before, result, watched)
	if err != nil || stop != "" {
		return laneOutcome{stop: stop, err: err}
	}
	return laneOutcome{}
}

// spendWords is one run's spend as a line reads it: what the backend reported, and
// `unreported` for each number it did not report. It never prints a zero the backend did not
// report, for the reason Usage's comment gives.
func spendWords(usage *run.Usage) string {
	tokens, cost := "unreported tokens", "unreported cost"
	if usage != nil && usage.Tokens != nil {
		tokens = fmt.Sprintf("%d tokens", *usage.Tokens)
	}
	if usage != nil && usage.CostUSD != nil {
		cost = fmt.Sprintf("$%f", *usage.CostUSD)
	}
	return tokens + ", " + cost
}

// closeRunBracket closes one run's bracket: the after snapshot, the narrow comparison that
// convicts only what a run may not do, and the event that records either answer. It answers
// the stop a violation is.
func (l *Loop) closeRunBracket(ctx context.Context, worktree string, request run.Request, tick string, at time.Time, before *Boundary, result *LoopResult, watched []string) (string, error) {
	defer timeHandoffPhase(ctx, "boundary")()
	after, err := l.snapshot(ctx, []string{worktree}, watched, before)
	if err != nil {
		return "", err
	}
	return l.finishRunBracket(ctx, worktree, request, tick, at, before, after, result)
}

func (l *Loop) finishRunBracket(ctx context.Context, worktree string, request run.Request, tick string, at time.Time, before, after *Boundary, result *LoopResult) (string, error) {
	var violations, observed []Violation
	var err error
	if l.nonLanding {
		if before == nil || after == nil || before.Plain == nil || after.Plain == nil {
			return "", nil
		}
		if wErr := writePlainBoundaryFile(l.cfg.Root, request.RunID, "boundary.after.json", after.Plain); wErr != nil {
			return "", wErr
		}
		violations, err = ComparePlain(before.Plain, after.Plain)
		if err != nil {
			return "", err
		}
	} else {
		violations, observed, err = CompareRunObserved(before, after)
		if err != nil {
			return "", err
		}
	}
	scope := BoundaryScopeRun
	if request.Resume || request.SessionTurn {
		scope = BoundaryScopeResume
	}
	if err := l.recordBoundaryCheck(ctx, scope, tick,
		[]runRef{{RunID: request.RunID, ItemID: request.ItemID, LaneID: laneOfWorktree(worktree)}}, []string{worktree}, violations, at, observed...); err != nil {
		return "", err
	}
	if len(observed) > 0 {
		more := ""
		if len(observed) > 1 {
			more = fmt.Sprintf(" (and %d more, on its boundary.check)", len(observed)-1)
		}
		l.reportf("loop: the repository changed outside lane %s during run %s: %s%s; recorded, not attributed to the run\n", laneOfWorktree(worktree), request.RunID, observed[0], more)
	}
	if len(violations) > 0 {
		l.stopForViolations(violations, []string{request.ItemID}, []string{laneOfWorktree(worktree)}, result)
		// The stored check holds this run's item on the next plan. It is not
		// a verdict about sibling runs and must not cancel them.
	}
	return "", nil
}

// laneOfWorktree answers the lane id a worktree path ends in, for a report line only: the
// worktree is <lane-root>/<lane>/worktree.
func laneOfWorktree(worktree string) string {
	return filepath.Base(filepath.Dir(worktree))
}

// countSpend adds one finished run's report to the loop's total, and prints that run's own
// line: the total is what the loop ends with, and the per-run line is how an operator sees
// which run spent what. Measurement is introspection and never a wall — the loop has no
// spend budget to compare against (docs/design/momentum-principle.md) — so every run's spend
// is counted and printed, and no total in this loop stops anything.
//
// A run the step could not start at all has no record and is not counted: the attempt is
// already reported as failed, and inventing a zero for it would be the same defect as
// reading a missing cost as free.
func (l *Loop) countSpend(result *LoopResult, rec run.Record) {
	if rec.RunID == "" {
		return
	}
	who := rec.RunID + " on " + rec.Backend
	l.mu.Lock()
	if result.spendRecords == nil {
		result.spendRecords = map[string]run.Record{}
	}
	result.spendRecords[rec.RunID] = rec
	result.recountSpend()
	l.mu.Unlock()
	if rec.State == run.StateExited && rec.ExitCode != nil && *rec.ExitCode == adapterRefusedExit {
		if words, ok := RecordAdapterRefusal(rec, logTail(rec.ArtifactRefs)); ok {
			l.reportf("loop: %s refused: %s\n", who, words)
			return
		}
	}
	l.reportf("loop: %s spent %s\n", who, spendWords(rec.Usage))
}

func (l *Loop) runAlreadySettled(ctx context.Context, runID string) (bool, error) {
	if l.cfg.Store == "" || runID == "" {
		return false, nil
	}
	var settled bool
	err := l.readStore(ctx, func(r *store.Reader) error {
		_, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		if w := byRun[runID]; w != nil && (w.Done || w.Candidate != nil) {
			settled = true
		}
		return nil
	})
	return settled, err
}

// settle takes one finished run the rest of the way: the attempt's class, the one permitted
// failover, and the gate/land/verdict section. It runs in the lane's own goroutine, so a
// lane's candidate is judged and landed as soon as its own run ends.
func (l *Loop) settle(ctx context.Context, decision Decision, record run.Record, log, mainSHA, tick string, at time.Time, result *LoopResult, timing *PassTiming, watched []string, deferJudge bool) (outcome laneOutcome) {
	ctx, span := tlog.Start(ctx, tlog.DrainCustody, tlog.Info, "settle", tlog.Str("item_id", decision.ItemID))
	defer func() { span.End(tlogOutcome(outcome.err), tlog.Str("stop_reason", outcome.stop)) }()
	prepared := false
	defer l.checkInvariants(ctx, "settlement")
	defer func() {
		if deferJudge && !prepared && outcome.err == nil && outcome.stop == "" {
			outcome.err = l.markExamined(ctx, decision)
		}
	}()
	if already, err := l.runAlreadySettled(ctx, record.RunID); err != nil {
		return laneOutcome{err: err}
	} else if already {
		prepared = true
		return laneOutcome{}
	}
	lane := decision.LaneID
	noChangePending := l.noChangeLandingOfferPending(lane, record.RunID)
	if !l.pendingBlockingLandingOffer(lane, record.RunID) {
		if out, held := l.checkSurvivingRunProcesses(ctx, decision.ItemID, lane, record.RunID); held {
			return out
		}
	}
	if isSpikeChild(decision) {
		if record.State == run.StatePaused {
			prepared = true
			return laneOutcome{}
		}
		prepared = true // spike settlement handles its own examination, without entering landing
		for _, ref := range record.ArtifactRefs {
			if ref.Kind == "report" {
				log = logTail(record.ArtifactRefs)
				break
			}
		}
		return laneOutcome{err: l.settleSpike(ctx, decision, record, log, at)}
	}

	if err := l.checkItemTerminal(ctx, decision.ItemID, "settle"); err != nil {
		return laneOutcome{err: err}
	}
	if decision.BreakerTriage {
		return l.settleBreakerTriage(ctx, decision, record, at)
	}
	worktree := l.lanePath(lane)
	request := *decision.RunRequest
	failedResume, err := failedDesignerResume(decision, record)
	if err != nil {
		return laneOutcome{err: err}
	}
	if !failedResume {
		if err := l.reconcileLandingDelivery(ctx, decision); err != nil {
			var surviving *survivingProcessesError
			if errors.As(err, &surviving) {
				return l.retainSurvivingProcesses(ctx, decision.ItemID, lane, surviving.RunID, surviving.Processes)
			}
			return laneOutcome{err: err}
		}
	}
	intake, err := l.intakeLandingOffer(ctx, decision, record, mainSHA)
	if err != nil {
		var surviving *survivingProcessesError
		if errors.As(err, &surviving) {
			return l.retainSurvivingProcesses(ctx, decision.ItemID, lane, surviving.RunID, surviving.Processes)
		}
		return laneOutcome{err: err}
	}
	if intake == landingOfferSettled {
		if _, parked, err := l.offeredObstacle(ctx, record.RunID); err != nil {
			return laneOutcome{err: err}
		} else if parked {
			return l.closeObstacleNode(ctx, record.RunID, laneOutcome{})
		}
		return laneOutcome{}
	}
	if intake == landingOfferDuplicate {
		l.reportf("loop: %s repeated a landing call already recorded; not judging it again\n", record.RunID)
		return laneOutcome{stop: l.abandon(ctx, lane, record.RunID, l.headOf(ctx, lane), "duplicate landing offer")}
	}
	offered := intake == landingOfferSubmitted
	noChangeOffered := false
	if offered {
		code := 0
		if _, isNoChange, err := l.offeredNoChange(ctx, request.RunID); err != nil {
			return laneOutcome{err: err}
		} else {
			noChangeOffered = isNoChange
		}
		record.State, record.ExitCode = run.StateExited, &code
	}
	l.observePiSettledExit(ctx, record)
	if err := RecordBackendOutcomes(ctx, l.cfg.Store); err != nil {
		return laneOutcome{err: err}
	}
	l.actors.SignalClosedProbe()
	if intake == landingOfferMissingCommit {
		if err := l.checkItemTerminal(ctx, request.ItemID, "settle"); err != nil {
			return laneOutcome{err: err}
		}
		var headSHA string
		if !l.nonLanding {
			if l.laneWorktreeMissing(lane) {
				settled, err := l.settleMissingWorktreePreservation(ctx, lane, request.RunID, "lane worktree missing at settlement")
				if err != nil {
					return laneOutcome{err: err}
				}
				l.reportf("loop: %s lane worktree %s no longer exists (work kept: %t: %s); settling without preservation fault\n", request.RunID, l.laneTarget(lane), settled.WorkKept, settled.Reason)
				return laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, "", l.settleBase(lane, mainSHA), settled.Reason)}
			}
			var err error
			headSHA, err = l.revParse(ctx, l.laneTarget(lane), "HEAD")
			if err != nil {
				return laneOutcome{err: &runPinError{Ref: pinRef(request.RunID), Err: fmt.Errorf("reading lane %s HEAD: %w", lane, err)}}
			}
		}
		detail := fmt.Sprintf("landing offer for %s is missing its commit or does not name a new HEAD on its staged base", record.RunID)
		l.reportf("loop: %s produced a landing offer without a commit: recording a refusal\n", request.ItemID)
		candidate := Candidate{
			ItemID:        request.ItemID,
			LaneID:        lane,
			RunID:         record.RunID,
			TickID:        tick,
			Worktree:      l.laneTarget(lane),
			BaseRef:       l.lanePatchRef(lane),
			BaseSHA:       l.settleBase(lane, mainSHA),
			HeadSHA:       headSHA,
			RefusalDetail: detail,
		}
		if err := l.refuse(ctx, candidate, result, RefusalNoOp); err != nil {
			return laneOutcome{err: err}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, headSHA, detail)}
	}
	if !offered && quotaSingleRun(decision) {
		interrupted, err := l.quotaInterrupted(ctx, record.RunID)
		if err != nil {
			return laneOutcome{err: err}
		}
		_, _, _, refused := refusedWindow(record)
		if refused {
			if err := l.recordBackendWindow(ctx, record); err != nil {
				return laneOutcome{err: err}
			}
			if !l.laneWorktreeMissing(lane) {
				paths, err := l.uncommittedPaths(ctx, l.laneTarget(lane))
				if err != nil {
					return laneOutcome{err: err}
				}
				head, err := l.revParse(ctx, l.laneTarget(lane), "HEAD")
				if err != nil {
					return laneOutcome{err: err}
				}
				interrupted = interrupted || len(paths) > 0 || head != l.settleBase(lane, mainSHA)
			}
		}
		if interrupted && (refused || record.State == run.StatePaused) {
			prepared = true
			if held, err := l.scaleHold(ctx, decision, record.RunID); err != nil || held {
				return laneOutcome{err: err}
			}
			resumed, resumedLog, stop, expectedBackend, err := l.resumeQuotaRun(ctx, decision, record, tick, at, result, watched)
			if err != nil || stop != "" || resumed.RunID == "" {
				return laneOutcome{stop: stop, err: err}
			}
			if resumed.Backend != expectedBackend {
				return laneOutcome{err: Externalf("quota continuation %s returned backend %s, not %s", resumed.RunID, resumed.Backend, expectedBackend)}
			}
			if decision.RunRequest != nil && resumed.Backend != decision.RunRequest.Backend {
				updated := *decision.RunRequest
				updated.Backend = resumed.Backend
				updated.SessionTurn = false
				updated.FreshSession = true
				decision.RunRequest = &updated
			}
			return l.settle(ctx, decision, resumed, resumedLog, mainSHA, tick, at, result, timing, watched, deferJudge)
		}
		// A peer that finished before the pause reached it is settled normally.
		if interrupted && record.State != run.StatePaused {
			if err := l.clearQuotaPause(ctx, record.RunID); err != nil {
				return laneOutcome{err: err}
			}
		}
	}
	if record.State == run.StatePaused && !evaluatorNode(decision) && !l.laneWorktreeMissing(lane) && !noChangeOffered && !noChangePending {
		// Pausing is not settlement: even an already committed tree belongs to
		// the continuing session until it answers. Keep pending work running.
		prepared = true
		return laneOutcome{}
	}
	if l.nonLanding {
		if decision.Workflow != nil {
			_, err := l.settleNode(ctx, decision, record, log, mainSHA, result, offered)
			if errors.Is(err, errJudgeBackendHeld) || errors.Is(err, errJudgePaused) {
				prepared = true
				return laneOutcome{unsettledReason: err.Error()}
			}
			return laneOutcome{err: err}
		}
		return l.settleHook(ctx, decision, result)
	}
	if err := pipelineCloseGraph(l.cfg.Root, record.RunID); err != nil {
		return laneOutcome{err: err}
	}
	if failedResume && !offered && (decision.Reason == ReasonResumeFailed || decision.DesignerReason == ReasonResumeFailed) {
		return l.replaceFailedDesigner(ctx, decision, record, mainSHA, tick, at, result, timing, watched, deferJudge)
	}
	if l.laneWorktreeMissing(lane) {
		settled, err := l.settleMissingWorktreePreservation(ctx, lane, request.RunID, "lane worktree missing at settlement")
		if err != nil {
			return laneOutcome{err: err}
		}
		l.reportf("loop: %s lane worktree %s no longer exists (work kept: %t: %s); settling without preservation fault\n", request.RunID, l.laneTarget(lane), settled.WorkKept, settled.Reason)
		if decision.Workflow != nil {
			if err := l.nodeOutcome(ctx, decision, "unjudged"); err != nil {
				return laneOutcome{err: err}
			}
		}
		return laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, "", l.settleBase(lane, mainSHA), settled.Reason)}
	}
	if failedResume && !offered {
		return l.replaceFailedDesigner(ctx, decision, record, mainSHA, tick, at, result, timing, watched, deferJudge)
	}
	if err := l.recordDesigner(ctx, decision, record); err != nil {
		return laneOutcome{err: err}
	}
	diagnostic, outputErr := runOutputTail(RunDir(l.cfg.Root, record.RunID))
	if outputErr != nil {
		return laneOutcome{err: outputErr}
	}
	if diagnostic != "" {
		l.reportf("loop: %s output: %s\n", record.RunID, diagnostic)
	}
	for _, ref := range record.ArtifactRefs {
		if ref.Kind == "report" {
			log = logTail(record.ArtifactRefs)
			break
		}
	}
	// A hand landing may have committed while this run was being taken up or continued.
	if err := l.checkItemTerminal(ctx, request.ItemID, "settle"); err != nil {
		return laneOutcome{err: err}
	}
	// An interrupted run is evidence about the supervisor, not the item. It is
	// neither judged nor charged to any attempt budget, even if it left a commit.
	orphaned, err := l.orphanedRun(ctx, record)
	if err != nil {
		return laneOutcome{err: err}
	}
	if orphaned && !offered && !(decision.Workflow != nil && decision.WorkflowSource != "implicit" && record.State == run.StateExited && record.ExitCode != nil && *record.ExitCode == 0) {
		runBase := mainSHA
		if decision.Workflow != nil && decision.NodeBaseSHA != "" {
			runBase = decision.NodeBaseSHA
		}
		if err := l.preserveWorkFromBase(ctx, lane, request.RunID, runBase, "orphaned by a loop stop"); err != nil {
			return laneOutcome{stop: l.retainUnpreserved(ctx, lane, request.RunID, l.headOf(ctx, lane), err)}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "orphaned by a loop stop")}
	}
	if decision.Workflow != nil && !(decision.WorkflowSource == "implicit" && ClassifyAttempt(record, log) == AttemptUnjudged && !l.nonLanding && l.headOf(ctx, lane) != l.settleBase(lane, mainSHA)) {
		if ClassifyAttempt(record, log) == AttemptUnjudged && !offered && !commandStage(decision) && !evaluatorNode(decision) && !l.completedReadOnlyArtifacts(decision, record, log) {
			if exKind, exObs, ok := statedending.IsExceptionRun(record); ok {
				_ = l.recordNodeException(ctx, decision, record, exKind, exObs)
			} else {
				_ = l.recordNodeException(ctx, decision, record, statedending.ExceptionStalled, "unjudged")
			}
			// A prior node's commit is not this node's answer. Continue the
			// interrupted node in place, or retain its unjudged hold; neither
			// route may enter the single-run candidate admission path.
			resumed, resumedLog, stop, err := l.resumeAfterWall(ctx, lane, request, worktree, record, tick, at, result, watched)
			if err != nil || stop != "" {
				return laneOutcome{err: err, stop: stop}
			}
			if resumed.RunID != "" {
				prepared = deferJudge
				return l.settle(ctx, decision, resumed, resumedLog, mainSHA, tick, at, result, timing, watched, deferJudge)
			}
			if err := l.nodeOutcome(ctx, decision, "unjudged"); err != nil {
				return laneOutcome{err: err}
			}
			return laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, l.headOf(ctx, lane), l.settleBase(lane, mainSHA), "workflow node was cut short and remains unjudged")}
		}
		var formatPrompt string
		handled, nodeErr := l.settleNodeFormat(ctx, decision, record, log, mainSHA, result, offered, &formatPrompt)
		if nodeErr == nil && formatPrompt != "" {
			req := request
			req.ResumePrompt = formatPrompt
			resumed, resumedLog, stop, err := l.resumeAfterWall(ctx, lane, req, worktree, record, tick, at, result, watched)
			if err != nil || stop != "" {
				return laneOutcome{err: err, stop: stop}
			}
			if resumed.RunID != "" {
				prepared = deferJudge
				return l.settle(ctx, decision, resumed, resumedLog, mainSHA, tick, at, result, timing, watched, deferJudge)
			}
			record.Resumed = true
			handled, nodeErr = l.settleNode(ctx, decision, record, log, mainSHA, result, offered)
		}
		if handled {
			if errors.Is(nodeErr, errJudgeBackendHeld) || errors.Is(nodeErr, errJudgePaused) {
				prepared = true
				return laneOutcome{unsettledReason: nodeErr.Error()}
			}
			prepared = nodeErr == nil
			return laneOutcome{err: nodeErr}
		}
		if nodeErr == nil && evaluatorNode(decision) && record.State == run.StatePaused {
			if readErr := l.readStore(ctx, func(r *store.Reader) error {
				fresh, err := terminalRecord(r, request.RunID)
				if err == nil && fresh != nil {
					record = *fresh
					log = logTail(record.ArtifactRefs)
				}
				return err
			}); readErr != nil {
				return laneOutcome{err: readErr}
			}
		}
	}
	// pi ended the session because the model kept repeating one identical call. That
	// conversation is not continued and the ending is not judged: the item starts again
	// fresh, fails over, or is held for the operator (repeating_call.go).
	if record.EndCause == run.EndRepeatingCall && !offered && decision.BlockConflict == nil && decision.DeskDocument == "" && decision.SplitCall == nil && decision.RewriteCall == nil && !decision.FilingRead && decision.RepeatedUnfixed == nil {
		return l.settleRepeatingCall(ctx, decision, record, lane)
	}
	// A usage refusal says nothing about the conflict. Release it for the next
	// planner pass instead of leaving the claimed design run awaiting forever.
	if decision.BlockConflict != nil {
		if _, _, _, refused := refusedWindow(record); refused {
			if err := l.recordBackendWindow(ctx, record); err != nil {
				return laneOutcome{err: err}
			}
			c := *decision.BlockConflict
			c.Status, c.WaitingOn, c.DesignRunID = "raised", "design", record.RunID
			c.Text += "\n\nDesign run " + record.RunID + " refused by backend quota on " + record.Backend
			if err := l.saveBlockConflictWithQuota(ctx, c, record.Backend); err != nil {
				return laneOutcome{err: err}
			}
			return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane))}
		}
	}
	if decision.SplitCall != nil {
		if _, _, _, refused := refusedWindow(record); refused {
			if err := l.recordBackendWindow(ctx, record); err != nil {
				return laneOutcome{err: err}
			}
			return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "split-call design run refused by backend quota")}
		}
	}
	class := AttemptAnswered
	if !offered {
		class = classifyDecisionAttempt(decision, record, log)
	}
	if fault := ReclassifyStoreFault(class, diagnostic); fault != class {
		// The backend-availability reader never sees tillr-run's stderr: save the answer.
		if err := l.saveInterruptedOutcome(ctx, record); err != nil {
			return laneOutcome{err: err}
		}
		class = fault
	}
	if evaluatorNode(decision) {
		class = AttemptAnswered
	}
	if class == AttemptInterrupted {
		runBase := mainSHA
		if decision.Workflow != nil && decision.NodeBaseSHA != "" {
			runBase = decision.NodeBaseSHA
		}
		if err := l.preserveWorkFromBase(ctx, lane, request.RunID, runBase, "run interrupted by signal"); err != nil {
			return laneOutcome{stop: l.retainUnpreserved(ctx, lane, request.RunID, l.headOf(ctx, lane), err)}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "run interrupted by signal")}
	}
	if class == AttemptRefused {
		// An adapter refused the brief before any model ran. The refusal is not a backend
		// failure: no streak, no closed backend, no failover. The item is held for the
		// operator with the adapter's words.
		stop, err := l.holdAdapterRefusal(ctx, lane, request, record, log)
		return laneOutcome{stop: stop, err: err}
	}
	if class == AttemptInfrastructure {
		if err := l.recordBackendWindow(ctx, record); err != nil {
			return laneOutcome{err: err}
		}
		if !isStaleSessionEnding(decision, record, log) {
			// A stale resumed session is not a backend failure, so it does not extend the streak.
			l.countInfrastructureFailure(result, request.ItemID)
		}
		held, err := l.recordInfrastructureFailure(ctx, decision, record, log)
		if err != nil {
			return laneOutcome{err: err}
		}
		abandonReason := "infrastructure failure"
		if detail, ok := providerTimeoutDetail(record, log); ok {
			abandonReason = detail
		} else if held {
			abandonReason = ReasonInfrastructureRepeat
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), abandonReason)}
	}
	l.mu.Lock()
	l.infraStreak = 0
	l.mu.Unlock()
	if decision.RewriteCall != nil || decision.FilingRead {
		if _, _, _, refused := refusedWindow(record); refused {
			if err := l.recordBackendWindow(ctx, record); err != nil {
				return laneOutcome{err: err}
			}
			return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "pre-worker run refused by backend quota")}
		}
	}
	if decision.FilingRead {
		return l.settleFilingReadRun(ctx, decision, request, record, lane, log, at)
	}
	if decision.SplitCall != nil {
		return l.settleSplitCallRun(ctx, decision, request, record, lane, log, at)
	}
	if decision.RewriteCall != nil {
		return l.settleRewriteCallRunWithContext(ctx, decision, request, record, lane, tick, mainSHA, log, at, result, timing, deferJudge, &prepared)
	}
	if len(decision.LeftUndone) > 0 {
		return l.settleLeftUndoneRun(ctx, decision, request, record, lane, log, at, result)
	}
	if decision.RepeatedUnfixed != nil && (decision.Workflow == nil || decision.Workflow.Stages[decision.NodeIndex].Seat == "design") {
		return l.settleRepeatedUnfixedRun(ctx, decision, request, record, lane, log, at)
	}
	if IsTrunkFixer(request.ItemID) {
		if resolved, err := l.resolveKeptProvedFixer(ctx, request.ItemID); err != nil {
			return laneOutcome{err: err}
		} else if resolved {
			l.forgetSegment(request.RunID)
			return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "resolved elsewhere: rerun passed")}
		}
	}
	// A run that answers `blocked` is the model's own statement that the item cannot be
	// done as written: a spec conflict, not a failing candidate. The item is blocked for a
	// person to decide, its criteria are left as they were, and nothing is judged.
	// A design run that names its next actor is an objection whatever its footer, when it
	// committed nothing: a commit is the answer, and goes to the gate (designObjection).
	// A worker's run has two endings: the commit, or a complete obstacle (obstacle.go). A
	// complete trunk, tooling or seat obstacle is acted on here; definition, fence and owner
	// take the blocked route below. Any other ending is a missing output: with no commit it
	// is returned to the same session saying what is missing, like a run that committed
	// nothing, and a commit is a candidate like any other.
	footer := "done"
	recoveredOwnerQuestion := false
	obstacleOffered := false
	var offeredFinding *landingOfferFinding
	if offered {
		if swCall, isSW, swErr := l.offeredSurfaceWork(ctx, request.RunID); swErr != nil {
			return laneOutcome{err: swErr}
		} else if isSW {
			return l.settleSurfaceWorkOffer(ctx, decision, request, record, lane, worktree, mainSHA, tick, at, result, timing, watched, deferJudge, swCall)
		}
		if obs, isObstacle, obsErr := l.offeredObstacle(ctx, request.RunID); obsErr != nil {
			return laneOutcome{err: obsErr}
		} else if isObstacle {
			offered = false
			obstacleOffered = true
			footer = "blocked"
			log = formatObstacleReport(obs)
		} else if nc, isNoChange, ncErr := l.offeredNoChange(ctx, request.RunID); ncErr != nil {
			return laneOutcome{err: ncErr}
		} else if isNoChange {
			footer = "no_change"
			offeredFinding = &nc
		}
	} else {
		footer = reportFooter(log)
		recoveredOwnerQuestion, err = l.recoverOwnerQuestion(ctx, &decision, log)
		if err != nil {
			return laneOutcome{err: err}
		}
	}
	endingNote := ""
	leftUndoneSchemaError := ""
	var leftUndone []item.LeftUndoneEntryInput
	if offered {
		if lu, luErr := l.offeredLeftUndone(ctx, request.RunID); luErr != nil {
			return laneOutcome{err: luErr}
		} else {
			leftUndone = lu
		}
	} else if footer == "done" {
		if lu, found, luErr := parseLeftUndoneBlock(log); luErr != nil {
			leftUndoneSchemaError = fmt.Sprintf("LEFT-UNDONE schema is invalid: %s", luErr)
			endingNote = missingOutputDetail(leftUndoneSchemaError)
		} else if found {
			leftUndone = lu
		}
		if owErr := l.settleFooterOutsideWork(ctx, request.ItemID, request.RunID, log); owErr != nil {
			return laneOutcome{err: owErr}
		}
	}
	if offered && footer != "blocked" {
		if owErr := l.settleOfferedOutsideWork(ctx, request.ItemID, request.RunID); owErr != nil {
			return laneOutcome{err: owErr}
		}
	}
	if decision.BlockConflict == nil {
		if info, objected := statedending.ObjectionFromRecord(record); objected && workerContract(decision, request) {
			// A structured obstacle is authoritative even when its offered base moved.
			// Keep its typed routing; stale commit candidates, but not obstacle calls,
			// are discarded as stale-base retries.
			if !obstacleOffered {
				if stale, err := l.staleBlockedReport(ctx, decision); err != nil {
					return laneOutcome{err: err}
				} else if stale {
					return l.closeObstacleNode(ctx, request.RunID, laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, l.headOf(ctx, lane), l.settleBase(lane, mainSHA), "reported objection on a stale base")})
				}
			}
			obs := statedObstacle(log, info)
			if obs.Problem == "" {
				if outcome, handled := l.routeObstacle(ctx, decision, request, lane, tick, mainSHA, obs, result); handled {
					return l.closeObstacleNode(ctx, request.RunID, outcome)
				}
			}
			if decision.NodeBaseSHA == "" {
				decision.NodeBaseSHA = l.settleBase(lane, mainSHA)
			}
			if err := l.reportedBlock(ctx, decision, formatObstacleReport(obs)); err != nil {
				return laneOutcome{err: err}
			}
			return l.closeObstacleNode(ctx, request.RunID, laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, l.headOf(ctx, lane), l.settleBase(lane, mainSHA), "reported stated objection")})
		}
	}
	if footer == "no_change" && l.allowsNoChangeDecision(decision) {
		target := l.laneTarget(lane)
		baseSHA := l.settleBase(lane, mainSHA)
		headSHA, err := l.revParse(ctx, target, "HEAD")
		if err != nil {
			return laneOutcome{err: err}
		}
		dirty, err := l.git(ctx, target, "status", "--porcelain", "--untracked-files=all")
		if err != nil {
			return laneOutcome{err: err}
		}
		if headSHA != baseSHA || strings.TrimSpace(dirty) != "" {
			detail := "single-worker reported no_change without a clean worktree at base"
			c := Candidate{ItemID: request.ItemID, LaneID: lane, RunID: request.RunID, TickID: tick, Worktree: target, BaseSHA: baseSHA, HeadSHA: headSHA, RefusalDetail: detail}
			if err := l.refuse(ctx, c, result, RefusalFence); err != nil {
				return laneOutcome{err: err}
			}
			return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, headSHA, detail)}
		}
		var finding landingOfferFinding
		var findingErr string
		if offeredFinding != nil {
			finding = *offeredFinding
		} else {
			finding, findingErr = parseNoChangeFinding(log)
		}
		if findingErr == "" {
			return l.settleSingleWorkerNoChange(ctx, decision, request, lane, tick, target, baseSHA, finding, at, deferJudge, &prepared, result)
		}
		endingNote = missingOutputDetail(findingErr)
	}
	contract := !offered && workerContract(decision, request) && !recoveredOwnerQuestion && endingNote == ""
	if contract {
		if (footer == "blocked" || footer == "trunk-broken") && parseObstacle(log).Kind == "" {
			if outcome, handled := l.trySettleFooterSurfaceBlock(ctx, request, lane, log); handled {
				return outcome
			}
		}
		if problem := workerEndingProblem(log); problem != "" {
			endingNote = missingOutputDetail(problem)
		} else if parseObstacle(log).Kind == ObstacleSeat && !l.laneAttempted(ctx, lane, mainSHA) {
			endingNote = missingOutputDetail(SeatNeedsAttempt)
		} else if footer == "blocked" || footer == "trunk-broken" {
			if !obstacleOffered {
				if stale, err := l.staleBlockedReport(ctx, decision); err != nil {
					return laneOutcome{err: err}
				} else if stale {
					return l.closeObstacleNode(ctx, request.RunID, laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, l.headOf(ctx, lane), l.settleBase(lane, mainSHA), "reported RESULT: blocked on a stale base")})
				}
			}
			if outcome, handled := l.routeObstacle(ctx, decision, request, lane, tick, mainSHA, parseObstacle(log), result); handled {
				return l.closeObstacleNode(ctx, request.RunID, outcome)
			}
		}
	}
	skipOwnerQuestionFallback := false
	if decision.BlockConflict != nil && (designNextActor(log) == DesignNextOwner || isOwnerObstacleReport(log)) {
		target := l.laneTarget(lane)
		headSHA := l.headOf(ctx, lane)
		nodeBase := l.conflictAnswerSettlementBase(ctx, decision, target, l.settleBase(lane, mainSHA), headSHA)
		qFile := ""
		if recoveredOwnerQuestion && decision.BlockConflict.QuestionRef != "" {
			qFile, _, _ = strings.Cut(decision.BlockConflict.QuestionRef, "#")
		} else if headSHA != "" && nodeBase != "" && headSHA != nodeBase {
			def, defErr := l.ownerQuestionDefinition(ctx, decision)
			if defErr != nil {
				return laneOutcome{err: defErr}
			}
			committedFile, committedID, _, nonDocChanged, findErr := l.findCommittedOwnerQuestion(ctx, target, nodeBase, headSHA, def)
			if findErr != nil {
				return laneOutcome{err: findErr}
			}
			if len(nonDocChanged) > 0 {
				c := Candidate{ItemID: request.ItemID, LaneID: lane, RunID: request.RunID, TickID: tick, Worktree: target, BaseSHA: nodeBase, HeadSHA: headSHA, Request: &request, Seat: decision.Seat, RefusalDetail: fmt.Sprintf("owner question commit modified non-document_paths: %s", strings.Join(nonDocChanged, ", "))}
				if err := l.refuse(ctx, c, result, RefusalFence); err != nil {
					return laneOutcome{err: err}
				}
				return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, headSHA, c.RefusalDetail)}
			}
			if committedFile != "" && committedID != "" {
				decorateOwnerQuestion(&decision, log, committedFile, committedID)
				decision.BlockConflict.DesignBranchHeadSHA = headSHA
				qFile = committedFile
			}
		}
		if qFile == "" && !recoveredOwnerQuestion {
			written, prepErr := l.prepareOwnerQuestion(ctx, &decision, log)
			if prepErr != nil {
				var refErr ownerQuestionRefusalError
				if errors.Is(prepErr, errOwnerQuestionOutsideDocs) {
					skipOwnerQuestionFallback = true
				} else if errors.As(prepErr, &refErr) {
					if refErr.Step == RefusalNodeOutput && isOwnerObstacleReport(log) {
						skipOwnerQuestionFallback = true
					} else {
						c := Candidate{ItemID: request.ItemID, LaneID: lane, RunID: request.RunID, TickID: tick, Worktree: target, BaseSHA: nodeBase, HeadSHA: headSHA, Request: &request, Seat: decision.Seat, RefusalDetail: refErr.Detail}
						if err := l.refuse(ctx, c, result, refErr.Step); err != nil {
							return laneOutcome{err: err}
						}
						return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, headSHA, refErr.Detail)}
					}
				} else {
					return laneOutcome{err: prepErr}
				}
			}
			if written {
				qFile, _, _ = strings.Cut(decision.BlockConflict.QuestionRef, "#")
				headSHA = l.headOf(ctx, lane)
			} else if !skipOwnerQuestionFallback && headSHA != "" && nodeBase != "" && headSHA != nodeBase && request.Backend != "command" {
				if isOwnerObstacleReport(log) {
					skipOwnerQuestionFallback = true
				} else {
					detail := missingOutputDetail("NEXT-ACTOR: owner without a vantage question anchor in any changed document_paths file")
					c := Candidate{ItemID: request.ItemID, LaneID: lane, RunID: request.RunID, TickID: tick, Worktree: target, BaseSHA: nodeBase, HeadSHA: headSHA, Request: &request, Seat: decision.Seat, RefusalDetail: detail}
					if err := l.refuse(ctx, c, result, RefusalNodeOutput); err != nil {
						return laneOutcome{err: err}
					}
					return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, headSHA, detail)}
				}
			}
		}
		if qFile != "" {
			if !l.nonLanding && l.cfg.Root != "" {
				return l.settleOwnerQuestionCut(ctx, decision, request, lane, tick, mainSHA, nodeBase, headSHA, qFile, result, timing, deferJudge, &prepared)
			}
			class = AttemptAnswered
		}
	}
	if (request.Backend != "command" && (footer == "blocked" || (contract && footer == "trunk-broken")) && (!contract || endingNote == "")) || (decision.BlockConflict != nil && decision.BlockConflict.TriageVersion != "" && l.headOf(ctx, lane) == l.laneBase(lane)) || (decision.BlockConflict != nil && decision.BlockConflict.TriageVersion == "" && designNextActor(log) != "" && (l.headOf(ctx, lane) == l.settleBase(lane, mainSHA) || l.headOf(ctx, lane) == decision.DesignContinuationHead || (decision.BlockConflict.ObjectorHeadSHA != "" && !conflictAnswerSkipsObjectorHead(decision) && l.headOf(ctx, lane) == decision.BlockConflict.ObjectorHeadSHA))) {
		// A report from a run staged on a base that lacked what made the item ready is
		// about the staging, which neither the design seat nor the owner can change.
		// A structured tool obstacle remains authoritative even with a moved offer base.
		if !obstacleOffered {
			if stale, err := l.staleBlockedReport(ctx, decision); err != nil {
				return laneOutcome{err: err}
			} else if stale {
				return l.closeObstacleNode(ctx, request.RunID, laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, l.headOf(ctx, lane), l.settleBase(lane, mainSHA), "reported RESULT: blocked on a stale base")})
			}
		}
		written := recoveredOwnerQuestion
		if !written && !skipOwnerQuestionFallback {
			written, err = l.prepareOwnerQuestion(ctx, &decision, log)
			if errors.Is(err, errOwnerQuestionOutsideDocs) {
				written, err = false, nil
			}
			if err != nil {
				return laneOutcome{err: err}
			}
		}
		if !written {
			l.reportf("loop: %s reported blocked: leaving it on the board to be decided\n", request.ItemID)
			if decision.NodeBaseSHA == "" {
				decision.NodeBaseSHA = l.settleBase(lane, mainSHA)
			}
			if err := l.reportedBlock(ctx, decision, log); err != nil {
				return laneOutcome{err: err}
			}
			return l.closeObstacleNode(ctx, request.RunID, laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, l.headOf(ctx, lane), l.settleBase(lane, mainSHA), "reported RESULT: blocked")})
		}
		// The report remains pinned evidence, but the loop-authored document is now
		// a design candidate, not the no-commit objection the report described.
		class = AttemptAnswered
	}
	if request.Backend != "command" && item.IsCommentItem(request.ItemID) && footer != "done" {
		candidate := Candidate{ItemID: request.ItemID, LaneID: lane, RunID: request.RunID, Worktree: l.laneTarget(lane), HeadSHA: l.headOf(ctx, lane)}
		candidate.RefusalDetail = "comment run did not report RESULT: done"
		if err := l.refuse(ctx, candidate, result, RefusalGate); err != nil {
			return laneOutcome{err: err}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, candidate.HeadSHA)}
	}
	if decision.Workflow == nil && !l.nonLanding && l.laneForkTarget(lane) == "" && !strings.HasPrefix(request.WorkingDir, "nodes/") {
		// Single-worker stale item_base_sha recovery (D-OD15): a clean no-candidate lane
		// is settled onto trunk, and a non-clean one is held before candidate admission.
		rb, hasReceipt, _ := trunkgreen.ReadRebasedBase(run.DurableDir(l.laneDirPath(lane), request.RunID))
		hasReceipt = hasReceipt && rb.EffectiveBaseSHA != ""
		clean, err := l.cleanStaleItemBase(ctx, lane, request.WorkingDir, mainSHA)
		if err != nil {
			return laneOutcome{err: err}
		}
		blocked, err := l.unpreservedStaleItemBase(ctx, lane, request.WorkingDir, mainSHA)
		if err != nil {
			return laneOutcome{err: err}
		}
		if hasReceipt || clean || blocked != "" {
			_, err := l.settleRebasedBaseForRecovery(ctx, lane, request.ItemID, request.RunID, request.WorkingDir, mainSHA, at)
			if errors.Is(err, errStaleItemBaseRecovered) {
				// The lane is back on trunk with no candidate: retire the run without a settle fault.
				return laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, "", mainSHA, "stale item base recovered on a clean lane with no candidate")}
			}
			if err != nil {
				return laneOutcome{err: err}
			}
		}
	}
	target := l.laneTarget(lane)
	baseSHA := l.settleBase(lane, mainSHA)
	baseRef := l.lanePatchRef(lane)
	headSHA, err := l.revParse(ctx, target, "HEAD")
	if err != nil {
		return laneOutcome{err: &runPinError{Ref: pinRef(request.RunID), Err: fmt.Errorf("reading lane %s HEAD: %w", lane, err)}}
	}
	_, auditedHead, auditErr := l.conflictAnswerCheckAudit(ctx, request.ItemID)
	if auditErr != nil {
		return laneOutcome{err: auditErr}
	}
	headSHA = conflictAnswerCandidateHead(decision, headSHA, auditedHead)
	if leftUndoneSchemaError != "" {
		candidate := Candidate{ItemID: request.ItemID, LaneID: lane, RunID: request.RunID, TickID: tick, Worktree: target, BaseRef: baseRef, BaseSHA: baseSHA, HeadSHA: headSHA, Request: &request, Seat: decision.Seat, Workflow: decision.WorkflowRef(), RefusalDetail: leftUndoneSchemaError}
		if err := l.refuse(ctx, candidate, result, RefusalLeftUndoneInvalid); err != nil {
			return laneOutcome{err: err}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, headSHA, leftUndoneSchemaError)}
	}
	if headSHA != l.headOf(ctx, lane) {
		if _, err := l.revParse(ctx, target, headSHA+"^{commit}"); err != nil {
			return laneOutcome{err: fmt.Errorf("audited conflict-answer head %s: %w", headSHA, err)}
		}
	}
	noNewCommit := headSHA == baseSHA || conflictAnswerAuditedNoOp(decision, headSHA, auditedHead) || (decision.BlockConflict != nil && decision.BlockConflict.ObjectorHeadSHA != "" && !conflictAnswerSkipsObjectorHead(decision) && headSHA == decision.BlockConflict.ObjectorHeadSHA)
	if decision.Returned != nil && decision.Returned.WorkerSession != nil && !verifyNoVerdictReturn(decision.Returned) && decision.Returned.Cause != RefusalPlanOutput && decision.Returned.Cause != RefusalClassifyNoDecision {
		previous := decision.Returned.WorkerSession.HeadSHA
		// An evaluator can ask for evidence without asking for a code change, and a resumed
		// gate worker can re-offer an intact candidate with flake claims.
		// Keep the real base guard above, but let that retained commit be judged again.
		// An equal hash is "nothing changed" only for a head a gate or judge verdict already
		// answered: a commit an earlier attempt left (a conflict repair, say) and nobody judged
		// is this attempt's candidate, not a no-commit refusal.
		retained := judgedCandidateReturn(decision)
		if retained != nil && decision.Returned.Cause == RefusalGate {
			var claims []FlakeClaimEntry
			if offered && l.cfg.Store != "" && request.RunID != "" {
				var cerr error
				claims, cerr = l.offeredFlakeClaims(ctx, request.RunID)
				if cerr != nil {
					return laneOutcome{err: cerr}
				}
			}
			if len(claims) == 0 {
				retained = nil
			}
		}
		if !noNewCommit && headSHA == previous && retained == nil {
			judged, err := l.headJudged(ctx, request.ItemID, target, headSHA)
			if err != nil {
				return laneOutcome{err: err}
			}
			noNewCommit = judged
		}
	}
	if noNewCommit {
		if settlesFiledRequestConflictNoCommit(decision) {
			if outcome, handled := l.settleFiledRequestConflictNoCommit(ctx, decision, request, lane, headSHA, baseSHA, log, at); handled {
				return outcome
			}
		}
		if len(leftUndone) > 0 {
			crit, ev := leftUndoneAsObstacle(leftUndone)
			obs := Obstacle{Kind: ObstacleDefinition, Fields: map[string]string{"CRITERIA": crit, "EVIDENCE": ev}}
			if outcome, handled := l.routeObstacle(ctx, decision, request, lane, tick, mainSHA, obs, result); handled {
				return l.closeObstacleNode(ctx, request.RunID, outcome)
			}
			if err := l.reportedBlock(ctx, decision, formatObstacleReport(obs)); err != nil {
				return laneOutcome{err: err}
			}
			return l.closeObstacleNode(ctx, request.RunID, laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, headSHA, baseSHA, "left-undone list without commit")})
		}
		paths, err := l.uncommittedPaths(ctx, target)
		if err != nil {
			return laneOutcome{err: err}
		}
		if len(paths) > 0 && !record.Resumed {
			record.Resumed, err = l.continuationStarted(ctx, request)
			if err != nil {
				return laneOutcome{err: err}
			}
		}
		// Uncommitted fenced work is continued in its own session for as long as each
		// segment changes it. The owner ruled on 2026-11-17 that this is not counted (audit
		// finding F-09): what ends it is a segment that left the work exactly as the one
		// before it did, an identical repeat, which is refused as `candidate-no-op` and goes
		// back to the item's worker with that evidence (returned.go).
		repeated := false
		if len(paths) > 0 && !item.IsCommentItem(request.ItemID) && (decision.Seat == "" || decision.Seat == "build") && class == AttemptAnswered && record.State == run.StateExited && record.EndCause == run.EndNormalExit {
			repeated = l.segmentRepeated(request.RunID, l.uncommittedEvidence(ctx, target))
			if !repeated {
				request.ResumePrompt = "Your previous turn ended without the requested commit. Uncommitted paths: " + strings.Join(paths, ", ") + ". Preserve this work, finish the applicable verification (wait for any checks still running), and make the one requested commit before ending. Do not bypass failed checks or change anything the item does not need. " + ObstacleContract
				resumed, resumedLog, stop, err := l.resumeAfterWall(ctx, lane, request, worktree, record, tick, at, result, watched)
				if err != nil || stop != "" {
					return laneOutcome{err: err, stop: stop}
				}
				if resumed.RunID != "" {
					prepared = deferJudge
					outcome := l.settle(ctx, decision, resumed, resumedLog, mainSHA, tick, at, result, timing, watched, deferJudge)
					l.forgetSegment(request.RunID)
					return outcome
				}
			}
		}
		if item.IsCommentItem(request.ItemID) && footer == "done" && record.ExitCode != nil && *record.ExitCode == 0 {
			candidate := Candidate{ItemID: request.ItemID, LaneID: lane, RunID: request.RunID, Worktree: target, BaseSHA: baseSHA, HeadSHA: headSHA}
			if err := l.answerCommentWithoutCommit(ctx, candidate, result); err != nil {
				return laneOutcome{err: err}
			}
			return laneOutcome{stop: l.abandon(ctx, lane, "", "")}
		}
		if decision.Seat == "scout" && l.cfg.Policy != nil && slices.Contains(l.cfg.Policy.ReadOnlySeats, "scout") && footer == "done" && record.ExitCode != nil && *record.ExitCode == 0 && len(paths) == 0 {
			candidate := Candidate{ItemID: request.ItemID, Kind: decision.Kind, IntakeSource: decision.IntakeSource, LaneID: lane, RunID: request.RunID, Worktree: target, BaseSHA: baseSHA, HeadSHA: headSHA}
			if err := l.settleReadOnlyScout(ctx, candidate, record); err != nil {
				return laneOutcome{err: err}
			}
			return laneOutcome{stop: l.abandon(ctx, lane, "", "")}
		}
		if footer == "done" && record.ExitCode != nil && *record.ExitCode == 0 && len(paths) == 0 {
			if _, lc, hasLC, lcErr := l.itemKindLifecycle(ctx, request.ItemID, decision.Kind); lcErr != nil {
				return laneOutcome{err: lcErr}
			} else if hasLC && lc.AllowsResolvedElsewhere {
				candidate := Candidate{ItemID: request.ItemID, Kind: decision.Kind, IntakeSource: decision.IntakeSource, LaneID: lane, RunID: request.RunID, TickID: tick, Worktree: target, BaseRef: baseRef, BaseSHA: baseSHA, HeadSHA: headSHA}
				if len(lc.CandidateCheck) > 0 {
					detail, checkErr := l.runCandidateCheck(ctx, candidate, lc.CandidateCheck)
					if checkErr != nil {
						return laneOutcome{err: checkErr}
					}
					if detail != "" {
						candidate.RefusalDetail = detail
						step, _, _ := strings.Cut(detail, ":")
						if err := l.refuse(ctx, candidate, result, step); err != nil {
							return laneOutcome{err: err}
						}
						return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, headSHA, detail)}
					}
				}
				if err := l.resolveKindElsewhere(ctx, candidate); err != nil {
					return laneOutcome{err: err}
				}
				return laneOutcome{stop: l.abandon(ctx, lane, "", "")}
			}
		}
		if class == AttemptUnjudged {
			// A wall cut the run short with nothing committed. The lane still holds this
			// run's worktree, brief and session id, so the attempt gets one continuation
			// segment in place before anything is reset — a run that committed there is a
			// candidate like any other (design D-RW3). A second wall on the same run_id
			// holds the item as unjudged rather than resuming again.
			if resumed, resumedLog, stop, err := l.resumeAfterWall(ctx, lane, request, worktree, record, tick, at, result, watched); err != nil {
				return laneOutcome{err: err}
			} else if stop != "" {
				return laneOutcome{stop: stop}
			} else if resumed.RunID != "" {
				// The continued segment is a finished run like any other, and this is the one
				// function that takes a finished run the rest of the way: `Record.Resumed` on
				// it is what makes the resume at most once per attempt.
				prepared = deferJudge
				return l.settle(ctx, decision, resumed, resumedLog, mainSHA, tick, at, result, timing, watched, deferJudge)
			}
			// No session to continue: an inspection is a person's, and re-dispatching is
			// not the loop's (design §4.2: not infrastructure, no failover).
			l.reportf("loop: %s was cut short and is left unjudged on %s\n", request.ItemID, lane)
			return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, headSHA)}
		}
		// The model answered with no commit: `candidate-no-op`, a refusal rather than an
		// infrastructure failure, and not a failover. Nobody judged the work, so the item
		// keeps its criteria and stays in the queue.
		l.reportf("loop: %s produced no commit: recording a refusal\n", request.ItemID)
		candidate := Candidate{ItemID: request.ItemID, LaneID: lane, RunID: request.RunID, TickID: tick, Worktree: target, BaseRef: baseRef, BaseSHA: baseSHA, HeadSHA: headSHA}
		candidate.RefusalDetail = endingNote
		if len(paths) > 0 {
			if candidate.RefusalDetail != "" {
				candidate.RefusalDetail += " "
			}
			candidate.RefusalDetail += "No commit; uncommitted paths: " + strings.Join(paths, ", ")
			if repeated {
				candidate.RefusalDetail += "; the last continuation of its session left this work exactly as the one before it did, and no commit was produced"
			} else if record.Resumed {
				candidate.RefusalDetail += "; a continuation was started, but no commit was produced"
			} else {
				candidate.RefusalDetail += "; no commit continuation was available (requires an eligible build exit, brief and session, and no operator stop)"
			}
		}
		err = l.refuse(ctx, candidate, result, RefusalNoOp)
		l.forgetSegment(request.RunID)
		if err != nil {
			return laneOutcome{err: err}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, headSHA, "ended without a candidate commit")}
	}
	if decision.BlockConflict != nil && decision.BlockConflict.TriageVersion != "" {
		c := *decision.BlockConflict
		c.DesignRunID = request.RunID
		c.Text += "\n\nTriage run " + request.RunID + ":\n" + strings.TrimSpace(log)
		decision.BlockConflict = &c
	}
	candidate := Candidate{
		ItemID: request.ItemID, LaneID: lane, RunID: request.RunID, TickID: tick,
		Worktree: target, BaseRef: baseRef, BaseSHA: baseSHA, HeadSHA: headSHA,
		Request: &request, Seat: decision.Seat, Workflow: decision.WorkflowRef(), BlockConflict: copyBlockConflict(decision.BlockConflict, decision.ConflictID), ConflictAnswerOnTrunk: conflictAnswerSkipsObjectorHead(decision), SplitCall: decision.SplitCall, RewriteCall: decision.RewriteCall,
		AnswerRunID: decision.AnswerRunID,
	}
	if err := l.attachWorkflowJudge(ctx, decision, &candidate); err != nil {
		return laneOutcome{err: err}
	}
	if len(leftUndone) > 0 {
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}
		}
		luErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.RecordLeftUndone(ctx, tx, item.LeftUndoneInput{
				ItemID:  candidate.ItemID,
				RunID:   request.RunID,
				HeadSHA: candidate.HeadSHA,
				Entries: leftUndone,
				At:      at,
			})
			return err
		})
		s.Close()
		if luErr != nil {
			step, detail := leftUndoneRecordRefusal(luErr)
			candidate.RefusalDetail = detail
			if err := l.refuse(ctx, candidate, result, step); err != nil {
				return laneOutcome{err: err}
			}
			return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, candidate.HeadSHA, detail)}
		}
	}
	if err := l.acknowledgeDependencyNotices(ctx, decision, request.RunID, at); err != nil {
		return laneOutcome{err: err}
	}
	if deferJudge || len(leftUndone) > 0 {
		if candidate.HeadSHA != "" && candidate.HeadSHA != candidate.BaseSHA {
			if err := l.pinLane(ctx, lane, candidate.ItemID, request.RunID, candidate.HeadSHA); err != nil {
				return laneOutcome{err: err}
			}
		}
		if candidate.BlockConflict == nil && candidate.LandingKind != "early" {
			l.actors.CancelPendingEarlyCut(candidate.ItemID)
		}
		if err := appendJudgmentThen(ctx, l.cfg.Store, candidateReadyKind, "run", request.RunID, candidate, at, func(tx *store.Tx) error {
			tx.Notify(notify.TopicAgentSlotFreed, candidate.ItemID, candidate.RunID)
			return nil
		}); err != nil {
			return laneOutcome{err: err}
		}
		prepared = true
		return laneOutcome{}
	}
	stop, landed, err := l.verify(ctx, &candidate, result, timing)
	if err != nil {
		return laneOutcome{err: err}
	}
	if stop != "" {
		// A stop is still a non-landing outcome: the head is pinned before this lane lets
		// go, so an operator can inspect what the gate or the harness saw.
		head := candidate.HeadSHA
		if head == "" {
			head = l.headOf(ctx, lane)
		}
		if head != "" {
			if err := l.pinLane(ctx, lane, candidate.ItemID, request.RunID, head); err != nil {
				return laneOutcome{err: err}
			}
		}
		return laneOutcome{stop: stop}
	}
	if landed {
		if candidate.HeadSHA != "" {
			if err := writeItemPin(ctx, l.git, l.lanePinRepository(lane), candidate.ItemID, candidate.HeadSHA); err != nil {
				return laneOutcome{err: err}
			}
		}
		l.reportRefSweepFailure(l.prunePreservedWork(ctx))
		return laneOutcome{stop: l.abandon(ctx, lane, "", "")}
	}
	// Every non-landing outcome pins the head before the lane is reset, so a refused head
	// survives garbage collection for the person or the conflict-fixer who reads it.
	return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, candidate.HeadSHA)}
}

func (l *Loop) settleSingleWorkerNoChange(ctx context.Context, decision Decision, request run.Request, lane, tick, target, baseSHA string, finding landingOfferFinding, at time.Time, deferJudge bool, prepared *bool, result *LoopResult) laneOutcome {
	nodeID := ""
	if decision.Workflow != nil && decision.NodeIndex >= 0 && decision.NodeIndex < len(decision.Workflow.Stages) {
		nodeID = decision.Workflow.Stages[decision.NodeIndex].ID
	}
	nc := noChangeRecord{
		ItemID:      request.ItemID,
		Attempt:     decision.Attempt,
		NodeID:      nodeID,
		RunID:       request.RunID,
		BaseSHA:     baseSHA,
		Cause:       strings.TrimSpace(finding.Cause),
		Evidence:    strings.TrimSpace(finding.Evidence),
		WhyNoChange: strings.TrimSpace(finding.WhyNoChange),
	}
	scratchDir := run.DurableDir(l.laneDirPath(lane), request.RunID)
	if err := writeLandingArtifact(scratchDir, noChangeFile, nc); err != nil {
		return laneOutcome{err: err}
	}
	runDir := RunDir(l.cfg.Root, request.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return laneOutcome{err: err}
	}
	if err := writeLandingArtifact(runDir, noChangeFile, nc); err != nil {
		return laneOutcome{err: err}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return laneOutcome{err: err}
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		seen, err := judgmentSeen(tx, noChangeKind, "run", request.RunID)
		if err != nil || seen != 0 {
			return err
		}
		return appendEffect(tx, noChangeKind, request.RunID, map[string]any{
			"item_id":  nc.ItemID,
			"attempt":  nc.Attempt,
			"node_id":  nc.NodeID,
			"run_id":   nc.RunID,
			"base_sha": nc.BaseSHA,
			"finding": landingOfferFinding{
				Cause:       nc.Cause,
				Evidence:    nc.Evidence,
				WhyNoChange: nc.WhyNoChange,
			},
		}, l.cfg.Now().UTC())
	})
	s.Close()
	if err != nil {
		return laneOutcome{err: err}
	}
	if err := l.acknowledgeDependencyNotices(ctx, decision, request.RunID, at); err != nil {
		return laneOutcome{err: err}
	}
	candidate := Candidate{
		ItemID: request.ItemID, LaneID: lane, RunID: request.RunID, TickID: tick,
		Worktree: target, BaseSHA: baseSHA, HeadSHA: baseSHA, BaseRef: l.lanePatchRef(lane),
		Request: &request, Seat: decision.Seat, Workflow: decision.WorkflowRef(),
		NoChange: &nc,
	}
	if deferJudge {
		if err := appendJudgmentThen(ctx, l.cfg.Store, candidateReadyKind, "run", request.RunID, candidate, at, func(tx *store.Tx) error {
			tx.Notify(notify.TopicAgentSlotFreed, candidate.ItemID, candidate.RunID)
			return nil
		}); err != nil {
			return laneOutcome{err: err}
		}
		*prepared = true
		return laneOutcome{}
	}
	stop, closed, err := l.verifyNoChange(ctx, decision, &candidate, result)
	if err != nil {
		return laneOutcome{err: err}
	}
	if stop != "" {
		return laneOutcome{stop: stop}
	}
	if !closed {
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, baseSHA)}
	}
	return laneOutcome{stop: l.abandon(ctx, lane, "", "")}
}

func (l *Loop) verifyNoChange(ctx context.Context, decision Decision, prepared *Candidate, result *LoopResult) (string, bool, error) {
	candidate := *prepared
	defer func() { *prepared = candidate }()
	defer func() {
		if pre, ok := l.takePreAcquiredGatePermit(candidate.RunID); ok {
			pre.Release()
		}
	}()
	if err := l.checkItemTerminal(ctx, candidate.ItemID, "gate"); err != nil {
		return "", false, err
	}
	candidate, accepted, err := l.judgeCandidate(ctx, candidate, result)
	if err != nil {
		return "", false, err
	}
	if !accepted {
		return "", false, nil
	}
	if err := l.completeNoChangeExit(ctx, decision, candidate); err != nil {
		return "", false, err
	}
	return "", true, nil
}

// segmentRepeated records the evidence of a run's uncommitted work before its session is
// continued, and answers whether it equals the evidence recorded before the previous
// continuation: the segment in between changed nothing. A replacement loop has no earlier
// evidence, so a continuation a stop killed is continued again, uncounted.
func (l *Loop) segmentRepeated(runID, evidence string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.segmentEvidence == nil {
		l.segmentEvidence = map[string]string{}
	}
	previous, seen := l.segmentEvidence[runID]
	l.segmentEvidence[runID] = evidence
	return seen && previous == evidence
}

// forgetSegment drops a run's continuation evidence once its settlement is done.
func (l *Loop) forgetSegment(runID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.segmentEvidence, runID)
}

// resumeAfterWall continues a time-limited, paused, or uncommitted build run in place,
// when the lane still holds everything the continuation needs: the brief, the harness
// session staging pinned, and the worktree the previous segment was working in. It is one attempt's second segment, not a
// second attempt — the same run id, no retry authorization, and no failover hop — so it
// spends nothing the retry budget tracks (design D-RW3).
//
// An empty Record means nothing was resumed, and the caller holds the item as unjudged:
// a wall-cut run already had its continuation (`Record.Resumed`, which bounds that at one
// per run_id; a continuation of uncommitted fenced work has no such bound), the lane carries no brief or no session id to continue, or the operator asked
// the loop to stop. Never resuming in `expire` is deliberate: that is a runner that
// vanished unobserved, not one a wall cut short.
//
// The bracket is taken at the resume and not reused from the dispatch, because the killed
// segment committed nothing but may still have written to the worktree, and a resumed
// segment has to answer for what it writes from where it actually starts.
func (l *Loop) resumeAfterWall(ctx context.Context, lane string, request run.Request, worktree string, record run.Record, tick string, at time.Time, result *LoopResult, watched []string) (run.Record, string, string, error) {
	// A continuation of uncommitted fenced work (ResumePrompt) is bounded by its own
	// identical-repeat rule (segmentRepeated), not by Record.Resumed.
	if record.Resumed && record.State != run.StatePaused && request.ResumePrompt == "" {
		return run.Record{}, "", "", nil
	}
	return l.runContinuation(ctx, lane, request, worktree, record, tick, at, result, watched, "")
}

// Quota and restarts can interrupt multiple segments of the same attempt.
// They use the same executor without the ordinary wall's one-continuation bound.
func (l *Loop) runContinuation(ctx context.Context, lane string, request run.Request, worktree string, record run.Record, tick string, at time.Time, result *LoopResult, watched []string, restartReason string) (run.Record, string, string, error) {
	if ctx.Err() != nil {
		return run.Record{}, "", "", nil
	}
	laneDir := l.laneDirPath(lane)
	if request.ReadOnlyGroup != "" {
		laneDir = run.NodeDir(laneDir, request.RunID)
	}
	if _, err := os.Stat(filepath.Join(laneDir, BriefFile)); err != nil {
		return run.Record{}, "", "", nil
	}
	sessionID, err := ReadSessionID(laneDir)
	if err != nil {
		// A malformed session-id is a lane defect to report, not a value to hand on.
		return run.Record{}, "", "", err
	}
	resumed := request
	pol := l.currentPolicy()
	if pol != nil && !policyHasBackend(pol, request.Backend) {
		if target, move, ok := resolveStepBackend(pol, request.ItemID, request.Seat, request.Backend, nil); ok && move != nil {
			if fresh, rebuilt := refreshRestartRequestForBackend(pol, Decision{}, &request, target); rebuilt {
				move.RunID = request.RunID
				move.NodeID = fresh.NodeID
				if err := recordBackendMove(ctx, l.cfg.Store, *move, l.cfg.Now().UTC()); err != nil {
					return run.Record{}, "", "", err
				}
				resumed = *fresh
				resumed.FreshSession = true
				resumed.SessionTurn = false
				if resumed.ResumePrompt == "" {
					resumed.ResumePrompt = fmt.Sprintf("The earlier session ran on %s, which is no longer in the active profile. Continue the same attempt on %s in a fresh session, preserving existing work.", request.Backend, target)
				}
			}
		}
	} else if !request.FreshSession && pol != nil && record.Backend != "" && record.Backend != request.Backend && policyHasBackend(pol, record.Backend) {
		// The segment being continued ran on record.Backend, and only that backend can resume
		// its session; a request that names another would hand the session to a harness that
		// cannot read it. Continue on the recorded backend with the prompt and session intact.
		if fresh, rebuilt := refreshRestartRequestForBackend(pol, Decision{}, &request, record.Backend); rebuilt {
			fresh.Resume, fresh.SessionTurn = request.Resume, request.SessionTurn
			fresh.ResumePrompt, fresh.FreshSession = request.ResumePrompt, request.FreshSession
			resumed = *fresh
		}
	} else if fresh, ok := refreshRestartRequest(l.currentPolicy(), Decision{}, &request); ok && fresh.Route() != request.Route() {
		resumed.Command = fresh.Command
		resumed.TimeoutMS = fresh.TimeoutMS
	}
	if sessionID == "" && !resumed.FreshSession {
		return run.Record{}, "", "", nil
	}
	resumed.Resume = true
	resumed.CorrelationID = tick
	l.noteLaneWrite(lane)
	epochs := l.idleLaneEpochs()
	before, err := l.snapshotIdleSiblings(ctx, worktree, watched, epochs)
	if err != nil {
		return run.Record{}, "", "", err
	}
	l.mu.Lock()
	result.Dispatched++
	l.mu.Unlock()
	if restartReason != "" {
		l.reportf("loop: continuing interrupted run %s on %s as the same attempt: %s\n", request.RunID, lane, restartReason)
	} else if record.State == run.StatePaused {
		l.reportf("loop: continuing paused run %s on %s as the same attempt: the runner recorded a pause and the staged session is available\n", request.RunID, lane)
	} else if request.ResumePrompt != "" {
		l.reportf("loop: %s exited with uncommitted fenced work; continuing its session on %s to finish and commit\n", request.ItemID, lane)
	} else {
		l.reportf("loop: %s hit the wall before committing; continuing its session once on %s\n", request.ItemID, lane)
	}
	if err := clearStaleLandingOffer(run.DurableDir(l.laneDirPath(lane), request.RunID), RunDir(l.cfg.Root, request.RunID), l.laneFile(lane, BaseSHAFile)); err != nil {
		return run.Record{}, "", "", err
	}
	if resumed.FreshSession && !resumed.SessionTurn {
		if err := clearStaleLandingSessionArtifacts(run.DurableDir(l.laneDirPath(lane), request.RunID), RunDir(l.cfg.Root, request.RunID)); err != nil {
			return run.Record{}, "", "", err
		}
	} else if !resumed.FreshSession {
		if err := reconcileStagedLandingAnswerForResume(ctx, l.cfg.Store, run.DurableDir(l.laneDirPath(lane), request.RunID), RunDir(l.cfg.Root, request.RunID), request.RunID, sessionID); err != nil {
			return run.Record{}, "", "", err
		}
	}
	record, log, err := l.runRestartable(ctx, resumed)
	if err != nil {
		return run.Record{}, "", "", err
	}
	// The record is the resume's bound, so it is stated here and not only relied on from the
	// step: `run exec` sets it, and a step that lost it would let this loop resume a stuck
	// prompt forever. The loop knows it just resumed; it says so.
	record.Resumed = true
	l.countSpend(result, record)
	origin := l.sessionID
	if result.spendCarried[record.RunID] {
		origin = ""
	}
	if err := l.recordSettlementSpend(context.WithoutCancel(ctx), tick, origin, record); err != nil {
		return record, log, "", err
	}
	stop, err := l.closeAsyncBracket(ctx, Decision{LaneID: lane, RunRequest: &resumed}, at, before, result, watched, epochs)
	if err != nil || stop != "" {
		return record, log, stop, err
	}
	return record, log, "", nil
}

// Verify takes one candidate through the gate and — only when the gate passed — the land and
// the verdict. It is no longer a serial section: two lanes may gate and land at once, and
// the only serialization left is the land step's own ref swap, which the lander takes
// through the repository's land lock.
//
// timing accumulates the gate and land wall times this candidate spent, and a nil one
// measures nothing. The gate's number is the gate program's own (GateOutcome.DurationMS),
// never this call's elapsed time.
func (l *Loop) Verify(ctx context.Context, candidate Candidate, result *LoopResult, timing *PassTiming) (string, bool, error) {
	return l.verify(ctx, &candidate, result, timing)
}

// verify returns the prepared head to internal callers so refusal pins retain the same
// tree the gate saw, including loop-owned maintenance.
func (l *Loop) verify(ctx context.Context, prepared *Candidate, result *LoopResult, timing *PassTiming) (string, bool, error) {
	return l.verifyStep(ctx, prepared, result, timing, false)
}

func (l *Loop) verifyOnly(ctx context.Context, prepared *Candidate, result *LoopResult, timing *PassTiming) (stop string, gated bool, alreadyLanded bool, err error) {
	prepared.GatedForLand = false
	stop, landed, err := l.verifyStep(ctx, prepared, result, timing, true)
	return stop, prepared.GatedForLand, landed, err
}

var errGateRebasedRepaired = errors.New("gate rebased onto repaired trunk")

func (l *Loop) verifyStep(ctx context.Context, prepared *Candidate, result *LoopResult, timing *PassTiming, skipLand bool) (string, bool, error) {
	rebasedRepaired := false
	for {
		stop, landed, err := l.verifyStepOnce(ctx, prepared, result, timing, skipLand, rebasedRepaired)
		if errors.Is(err, errHintedGateNeedsFullRun) && !prepared.SkipGateHints {
			prepared.SkipGateHints = true
			continue
		}
		if errors.Is(err, errGateRebasedRepaired) && !rebasedRepaired {
			rebasedRepaired = true
			continue
		}
		return stop, landed, err
	}
}

func (l *Loop) verifyStepOnce(ctx context.Context, prepared *Candidate, result *LoopResult, timing *PassTiming, skipLand, rebasedRepaired bool) (string, bool, error) {
	candidate := *prepared
	if stop, handled, err := l.settleUnavailableCandidate(ctx, candidate, candidate.BaseSHA); handled {
		return stop, false, err
	}
	defer func() { *prepared = candidate }()
	defer func() {
		if pre, ok := l.takePreAcquiredGatePermit(candidate.RunID); ok {
			pre.Release()
		}
	}()
	endPreGate := timeHandoffPhase(ctx, "verify_pre_gate")
	preGateEnded := false
	finishPreGate := func() {
		if !preGateEnded {
			preGateEnded = true
			endPreGate()
		}
	}
	defer finishPreGate()
	if err := l.checkItemTerminal(ctx, candidate.ItemID, "gate"); err != nil {
		return "", false, err
	}
	if concluded, err := l.concludedByRefusal(ctx, candidate.RunID); err != nil || concluded {
		// The run's examination already ended in a refusal, which released and recut its
		// lane, and only the examination's done record is missing. Replay that ending: no
		// second gate, and no comparison of the recut lane with the candidate it no longer
		// holds. The caller records the examination done.
		if concluded && candidate.BlockConflict != nil {
			if err := l.readStore(ctx, func(r *store.Reader) error {
				_, refusal, err := designOutcome(r, candidate.RunID, "", "")
				if refusal.DesignHeadSHA != "" {
					candidate.BaseSHA, candidate.HeadSHA = refusal.DesignBaseSHA, refusal.DesignHeadSHA
				}
				return err
			}); err != nil {
				return "", false, err
			}
		}
		if concluded {
			l.reportf("loop: %s run %s already ended in a refusal; its examination concludes without a second gate\n", candidate.ItemID, candidate.RunID)
		}
		return "", false, err
	}
	if published, err := l.recoverJudgePublication(ctx, candidate, result); published || err != nil {
		return "", published && err == nil, err
	}
	var accepted bool
	var recoveryErr error
	candidate, accepted, recoveryErr = l.recoverJudgeHandoff(ctx, candidate, result)
	if recoveryErr != nil || !accepted {
		return "", false, recoveryErr
	}
	if handled, err := l.recoverSecondGateStall(ctx, candidate); handled || err != nil {
		if errors.Is(err, errTrunkAcquittedHeld) {
			candidate.TrunkAcquitted = true
			return "", false, nil
		}
		return "", false, err
	}
	if item.IsCommentItem(candidate.ItemID) {
		if _, _, err := l.readCommentReplies(ctx, candidate); err != nil {
			candidate.RefusalDetail = err.Error()
			if err := l.rejectCommentReplies(ctx, candidate, result); err != nil {
				return "", false, err
			}
			return "", false, nil
		}
	}
	// A candidate reaching this point is a run that committed, and the count is taken here
	// rather than at the dispatch so a run that produced no commit is never read as a
	// candidate the loop refused.
	if candidate.MirrorRepairCount == 0 && candidate.MechanicalRebaseCount == 0 {
		l.mu.Lock()
		result.Candidates++
		l.mu.Unlock()
	}
	if refused, err := l.refuseOutOfOrderDelivery(ctx, candidate, result); refused || err != nil {
		return "", false, err
	}
	// A fixer is rebased onto the current trunk before anything judges it, so the tree the
	// gate sees is the tree the land would ship. The exemption's third rule depends on this
	// running before the fence: a rebase moves the candidate's head, and the fence must be
	// read against the tree that is actually judged.
	var err error
	recordedBase := candidate.BaseSHA
	candidate, err = l.recoverRetirement(ctx, candidate)
	if err != nil {
		if ExitCode(err) == record.ExitExternal {
			return "", false, l.candidateFault(ctx, candidate, err.Error())
		}
		return "", false, err
	}
	if candidate.BaseSHA != recordedBase {
		// The loop stopped between a take-in merge and its record: move the base now.
		if err := l.recordMirrorRebasedCandidate(ctx, candidate); err != nil {
			return "", false, err
		}
	}
	if landedTrunk, alreadyLanded, landErr := l.durableLandedRun(ctx, candidate); landErr != nil {
		return "", false, landErr
	} else if alreadyLanded {
		finishPreGate()
		return l.settleDurableLandedRun(ctx, candidate, landedTrunk, result)
	}
	if err := l.candidateInItsLane(ctx, candidate); err != nil {
		return "", false, err
	}
	head, err := l.revParse(ctx, candidate.Worktree, "HEAD")
	if err != nil {
		return "", false, l.candidateFault(ctx, candidate, err.Error())
	}
	if head != candidate.HeadSHA {
		return "", false, l.candidateFault(ctx, candidate, l.headMismatchDetail(ctx, candidate, head))
	}
	if _, err := l.git(ctx, candidate.Worktree, "cat-file", "-e", candidate.BaseSHA+"^{commit}"); err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		return "", false, l.candidateFault(ctx, candidate, fmt.Sprintf("cannot resolve candidate base %s for head %s in %s: %v", candidate.BaseSHA, candidate.HeadSHA, candidate.Worktree, err))
	}
	procSteps, isProc := l.cfg.Steps.(*ProcessSteps)
	var liveGate, doneGate bool
	if isProc && !rebasedRepaired {
		liveGate, doneGate = procSteps.hasDetachedGate(candidate)
	}
	reattaching := isProc && (liveGate || doneGate)
	var runnerChange bool
	if !reattaching {
		// A prepared maintenance tree is already bound; do not rebase it on rejudgment.
		if candidate.WorkerHeadSHA == "" && candidate.LandingKind != "early" {
			if rebased, err := l.preRebaseFixer(ctx, candidate); err != nil {
				if conflict := asFixerRebaseConflict(err); conflict != nil {
					return l.fixerRebaseConflicted(ctx, candidate, conflict, result, timing)
				}
				return "", false, err
			} else {
				candidate = rebased
			}
		}
		if replayed, err := l.replayOffBaseCandidate(ctx, candidate); err != nil {
			if conflict := asCandidateRebaseConflict(err); conflict != nil {
				l.reportf("loop: %s does not replay onto its base %s before gate (%s); the rebase is aborted\n",
					candidate.ItemID, shortSHA(conflict.Tip), strings.Join(conflictPaths(conflict.Reports), ", "))
				return l.conflictFix(ctx, candidate, LandOutcome{Result: LandSquashConflict, ConflictPaths: conflict.Reports, RebaseTargetSHA: conflict.Tip}, result, timing)
			}
			return "", false, err
		} else {
			candidate = replayed
		}
		if candidate.WorkerHeadSHA == "" && candidate.LandingKind != "early" {
			if rebased, err := l.preRebaseRepairedTrunk(ctx, candidate); err != nil {
				if conflict := asCandidateRebaseConflict(err); conflict != nil {
					l.reportf("loop: %s does not rebase onto %s before gate (%s); the rebase is aborted\n",
						candidate.ItemID, shortSHA(conflict.Tip), strings.Join(conflictPaths(conflict.Reports), ", "))
					return l.conflictFix(ctx, candidate, LandOutcome{Result: LandSquashConflict, ConflictPaths: conflict.Reports, RebaseTargetSHA: conflict.Tip}, result, timing)
				}
				return "", false, err
			} else {
				candidate = rebased
				if candidate.RebasedFromHead != "" && candidate.HeadSHA == candidate.BaseSHA {
					return "", false, l.settleAlreadyOnTrunk(ctx, candidate)
				}
			}
		}
		if retitled, err := l.retitleIntermittentFixer(ctx, candidate); err != nil {
			return "", false, err
		} else {
			candidate = retitled
		}
		// The fence is checked before the gate, because the gate answers a different question.
		// A gate that passes says the tests pass; it never says the change is the one the item
		// asked for, and a candidate that edits out of scope can pass every check in the
		// repository while landing behaviour nobody wanted.
		worker := candidate
		if candidate.WorkerHeadSHA != "" {
			worker.HeadSHA = candidate.WorkerHeadSHA
		}
		escape, err := l.fenceViolation(ctx, worker)
		if err != nil {
			return "", false, err
		}
		if escape != "" {
			l.reportf("loop: refusing %s before the gate: %s\n", candidate.ItemID, escape)
			if candidate.RefusalDetail == "" {
				candidate.RefusalDetail = escape
			}
			if err := l.refuse(ctx, candidate, result, RefusalFence); err != nil {
				return "", false, err
			}
			return "", false, nil
		}
		if handled, err := l.refuseEmptyCandidateDiff(ctx, candidate, result); handled || err != nil {
			return "", false, err
		}
		var candidateCheckDetail string
		var candidateCheckErr error
		if def, lc, hasLC, lcErr := l.itemKindLifecycle(ctx, worker.ItemID, worker.Kind); lcErr != nil {
			return "", false, lcErr
		} else if hasLC && len(lc.CandidateCheck) > 0 {
			candidateCheckDetail, candidateCheckErr = l.runCandidateCheck(ctx, worker, lc.CandidateCheck)
		} else if len(def.Kinds) == 0 {
			candidateCheckDetail, candidateCheckErr = l.validateIdea(ctx, worker)
		}
		if candidateCheckErr != nil {
			return "", false, candidateCheckErr
		} else if candidateCheckDetail != "" {
			candidate.RefusalDetail = candidateCheckDetail
			step, _, _ := strings.Cut(candidateCheckDetail, ":")
			l.reportf("loop: refusing %s before the gate: %s\n", candidate.ItemID, candidateCheckDetail)
			if err := l.refuse(ctx, candidate, result, step); err != nil {
				return "", false, err
			}
			return "", false, nil
		}
		if detail, err := l.validateRequest(ctx, worker); err != nil {
			return "", false, err
		} else if detail != "" {
			candidate.RefusalDetail = detail
			l.reportf("loop: refusing %s before the gate: %s\n", candidate.ItemID, detail)
			if err := l.refuse(ctx, candidate, result, RefusalFence); err != nil {
				return "", false, err
			}
			return "", false, nil
		}
		if detail, err := l.validateDesignZeroOQStage(ctx, worker); err != nil {
			return "", false, err
		} else if detail != "" {
			candidate.RefusalDetail = detail
			l.reportf("loop: refusing %s before the gate: %s\n", candidate.ItemID, detail)
			if err := l.refuse(ctx, candidate, result, RefusalDesignZeroOQStageMismatch); err != nil {
				return "", false, err
			}
			return "", false, nil
		}
		if item.IsCommentItem(worker.ItemID) {
			if _, detail, err := l.validateCommentSettlementCandidate(ctx, worker, nil, nil); err != nil {
				return "", false, err
			} else if detail != "" {
				candidate.RefusalDetail = detail
				l.reportf("loop: refusing %s before the gate: %s\n", candidate.ItemID, detail)
				if err := l.refuse(ctx, candidate, result, RefusalFence); err != nil {
					return "", false, err
				}
				return "", false, nil
			}
		}
		if detail, err := l.validateCompanionPlans(ctx, worker); err != nil {
			return "", false, err
		} else if detail != "" {
			candidate.RefusalDetail = detail
			l.reportf("loop: refusing %s before the gate: %s\n", candidate.ItemID, detail)
			if err := l.refuse(ctx, candidate, result, RefusalFence); err != nil {
				return "", false, err
			}
			return "", false, nil
		}
		if newHead, amended, err := l.stampOrClearDesignAuditCandidate(ctx, worker); err != nil {
			return "", false, err
		} else if amended {
			worker.HeadSHA = newHead
			candidate.HeadSHA = newHead
			if candidate.WorkerHeadSHA != "" {
				candidate.WorkerHeadSHA = newHead
			}
		}
		ref, err := l.blockReference(ctx, candidate.ItemID)
		if err != nil {
			return "", false, err
		}
		if item.ProseRewriteOriginal(candidate.ItemID) != "" {
			detail, err := l.validateProseRewrite(ctx, worker, ref)
			if err != nil {
				return "", false, err
			}
			if detail != "" {
				candidate.RefusalDetail = detail
				l.reportf("loop: refusing %s before the gate: %s\n", candidate.ItemID, detail)
				if err := l.refuse(ctx, candidate, result, RefusalFence); err != nil {
					return "", false, err
				}
				return "", false, nil
			}
		}
		defCand := worker
		if candidate.BlockConflict == nil && l.cfg.Store != "" {
			if conflict, ok, cErr := l.conflictForItem(ctx, candidate.ItemID); cErr != nil {
				return "", false, cErr
			} else if ok && conflict.DesignBranchHeadSHA != "" && worker.HeadSHA != "" {
				if _, ancErr := l.git(ctx, worker.Worktree, "merge-base", "--is-ancestor", conflict.DesignBranchHeadSHA, worker.HeadSHA); ancErr == nil {
					if worker.BaseSHA == "" {
						defCand.BaseSHA = conflict.DesignBranchHeadSHA
					} else if _, baseAncErr := l.git(ctx, worker.Worktree, "merge-base", "--is-ancestor", conflict.DesignBranchHeadSHA, worker.BaseSHA); baseAncErr != nil {
						defCand.BaseSHA = conflict.DesignBranchHeadSHA
					}
				}
			}
		}
		changed, err := l.definitionChanged(ctx, defCand, ref)
		if err != nil {
			return "", false, err
		}
		if candidate.BlockConflict == nil && item.ProseRewriteOriginal(candidate.ItemID) == "" && changed {
			l.reportf("loop: refusing %s before the gate: worker edited its own item block %s\n", candidate.ItemID, ref)
			candidate.RefusalDetail = "worker edited its own item block " + ref
			if err := l.refuse(ctx, candidate, result, RefusalFence); err != nil {
				return "", false, err
			}
			return "", false, nil
		}
		if candidate.BlockConflict != nil && candidate.BlockConflict.TriageVersion != "" {
			detail, err := l.validateTriage(ctx, candidate)
			if err != nil {
				return "", false, err
			}
			if detail != "" {
				l.reportf("loop: refusing %s before the gate: %s\n", candidate.ItemID, detail)
				return "", false, l.settleDesignStatement(ctx, *candidate.BlockConflict, candidate.RunID, candidate.BaseSHA, designCauseMissingActor, "triage failed: "+detail, func(c *item.Conflict) {
					c.Status, c.WaitingOn, c.DesignRunID, c.Mover = "raised", "design", "", ""
					c.Text += "\nTriage run " + candidate.RunID + ": " + detail
				})
			}
		}
		if candidate.BlockConflict != nil && candidate.LandingKind != "early" {
			if candidate.BlockConflict.ObjectorHeadSHA != "" && !candidate.ConflictAnswerOnTrunk && candidate.Worktree != "" && candidate.HeadSHA != "" {
				if candidate.BaseSHA != "" && candidate.BaseSHA != candidate.BlockConflict.ObjectorHeadSHA &&
					l.conflictAnswerDiffBase(ctx, candidate.Worktree, candidate.BaseSHA, candidate.BlockConflict.ObjectorHeadSHA, candidate.HeadSHA) == candidate.BaseSHA {
					candidate.ConflictAnswerOnTrunk = true
				} else if onHead, ancErr := containsCommit(ctx, candidate.Worktree, candidate.BlockConflict.ObjectorHeadSHA, candidate.HeadSHA); ancErr == nil && !onHead {
					candidate.ConflictAnswerOnTrunk = true
				}
			}
			answerCand := candidate
			if candidate.BlockConflict.ObjectorHeadSHA != "" && !candidate.ConflictAnswerOnTrunk {
				answerCand.BaseSHA = candidate.BlockConflict.ObjectorHeadSHA
			}
			triage := candidate.BlockConflict.TriageVersion != ""
			if !triage && candidate.BlockConflict.BodyRef == "" {
				stmtRun := statementRunID(candidate)
				amendRaw, splitRaw := l.readRewriteAnswerFiles(candidate.LaneID, stmtRun)
				if ans := parseRewriteDesignAnswer(amendRaw, splitRaw, ""); ans.Kind == amendmentSettleSplit {
					if splitErr := validateObstacleSplit(ctx, l.cfg.Store, candidate.ItemID, ans.Raw, l.cfg.Now().UTC()); splitErr != nil {
						if !isStatementRejection(splitErr) {
							return "", false, splitErr
						}
						if refErr := l.refuseObstacleAmendment(ctx, *candidate.BlockConflict, candidate.RunID, "split statement", splitErr.Error()); refErr != nil {
							return "", false, refErr
						}
						return "", false, nil
					}
				} else if ans.Kind == amendmentSettleAmended {
					if valErr := validateObstacleAmendment(ctx, l.cfg.Store, item.AmendmentInput{
						ItemID:      candidate.ItemID,
						DesignRunID: stmtRun,
						Statement:   ans.Raw,
						At:          l.cfg.Now().UTC(),
					}); valErr != nil {
						if refErr := l.refuseObstacleAmendment(ctx, *candidate.BlockConflict, candidate.RunID, "amendment statement", valErr.Error()); refErr != nil {
							return "", false, refErr
						}
						return "", false, nil
					}
				}
			}
			exists, answered := true, false
			if !triage && ref == "" {
				// A filed request has no item block to compare: a commit is the answer.
				answered = answerCand.HeadSHA != answerCand.BaseSHA
			} else {
				var err error
				if exists, answered, err = l.designBlockAnswer(ctx, answerCand, ref); err != nil {
					return "", false, err
				}
			}
			if !exists && triage {
				if err := l.pinLane(ctx, candidate.LaneID, candidate.ItemID, candidate.RunID, candidate.HeadSHA); err != nil {
					return "", false, err
				}
				return "", false, l.settleDesignStatement(ctx, *candidate.BlockConflict, candidate.RunID, candidate.BaseSHA, designCauseBlockRemoved, "removed its item block", func(c *item.Conflict) {
					c.Status, c.WaitingOn, c.DesignRunID, c.Mover = "raised", "design", "", ""
					c.Text += "\nDesign run " + candidate.RunID + " removed or renamed its item block " + ref
				})
			}
			if !triage && designReadingOf(true, exists, true, "") == designBlockRemoved {
				// A commit that removes the block leaves no item for the worker to build, so it
				// cannot be the answer: it goes back to the design seat, naming the commit, and
				// never to the owner (the owner's ruling of 2026-11-17).
				// An identical repeat (the same conflict, given the same block) goes to the owner
				// instead (design_repeat.go).
				if err := l.pinLane(ctx, candidate.LaneID, candidate.ItemID, candidate.RunID, candidate.HeadSHA); err != nil {
					return "", false, err
				}
				return "", false, l.settleDesignStatement(ctx, *candidate.BlockConflict, candidate.RunID, candidate.BaseSHA, designCauseBlockRemoved, "removed its item block", func(c *item.Conflict) {
					c.Status, c.WaitingOn, c.DesignRunID, c.Mover = "raised", "design", "", ""
					c.Text += "\n\nDesign run " + candidate.RunID + " removed or renamed its item block " + ref + " in commit " + shortSHA(candidate.HeadSHA) + " (pinned at refs/tillr/runs/" + candidate.RunID + "). An answer keeps the block's directive and item id; the design seat is dispatched again."
					l.reportf("loop: %s conflict %s is raised again for the design seat: design run %s removed its item block\n", c.ItemID, c.ConflictID, candidate.RunID)
				})
			}
			changed = answered
			if !triage && designReadingOf(true, exists, true, "") == designAmended {
				// A design run's gated commit is its answer whatever it changed: the owner
				// ruled on 2026-11-17 that a commit outside the block (the design document, a
				// sibling) is the design seat's judgment and not "no answer".
				changed = true
			}
		}
		if candidate.BlockConflict != nil && candidate.LandingKind != "early" && !changed {
			return "", false, l.settleDesignStatement(ctx, *candidate.BlockConflict, candidate.RunID, candidate.BaseSHA, designCauseMissingActor, "did not amend the blocked item block", func(c *item.Conflict) {
				c.Status, c.WaitingOn, c.DesignRunID, c.Mover = "raised", "design", "", ""
				c.Text += "\nDesign run " + candidate.RunID + " did not amend the blocked item block " + ref
			})
		}
		if candidate.BlockConflict != nil && candidate.LandingKind != "early" && candidate.BlockConflict.TriageVersion == "" && candidate.BlockConflict.ObjectorHeadSHA != "" && !candidate.ConflictAnswerOnTrunk {
			if err := l.pinLane(ctx, candidate.LaneID, candidate.ItemID, candidate.RunID, candidate.HeadSHA); err != nil {
				return "", false, err
			}
			branchCand := candidate
			branchCand.BaseSHA = candidate.BlockConflict.ObjectorHeadSHA
			req := bgactors.EarlyCutRequest{
				ItemID:      candidate.ItemID,
				LaneID:      candidate.LaneID,
				RunID:       candidate.RunID,
				TickID:      candidate.TickID,
				BranchHead:  candidate.HeadSHA,
				LastTakeIn:  candidate.BlockConflict.LastTakeInSHA,
				TriggerBase: candidate.BlockConflict.ObjectorHeadSHA,
				ConflictID:  candidate.BlockConflict.ConflictID,
				DesignRunID: candidate.RunID,
			}
			_, hasCut := l.earlyCutPaths(ctx, req)
			addsTasks := l.branchAnswerAddsTasksOrDependencies(ctx, branchCand)
			if addsTasks && hasCut {
				c := *candidate.BlockConflict
				c.Status, c.WaitingOn, c.DesignRunID, c.DesignBranchHeadSHA = "awaiting", "design", candidate.RunID, candidate.HeadSHA
				if err := l.saveBlockConflict(ctx, c); err != nil {
					return "", false, err
				}
				l.reportf("loop: holding %s (%s) until early cut lands new plan tasks/dependencies\n", candidate.ItemID, shortSHA(candidate.HeadSHA))
			} else if addsTasks {
				// No early cut will land these plan tasks on trunk, so refuse the answer back to the
				// design seat instead of filing items from an unlanded lane ref.
				c := *candidate.BlockConflict
				c.Status, c.WaitingOn, c.DesignRunID, c.Mover = "raised", "design", "", ""
				c.Text += "\nDesign run " + candidate.RunID + " added plan tasks or dependencies on " + shortSHA(candidate.HeadSHA) + " that no early cut lands on trunk; answer them on trunk"
				if err := l.saveBlockConflict(ctx, c); err != nil {
					return "", false, err
				}
				l.reportf("loop: refused branch design answer for %s (%s): no early cut lands its plan tasks\n", candidate.ItemID, shortSHA(candidate.HeadSHA))
			} else {
				if err := l.recordBlockAnswer(ctx, branchCand); err != nil {
					return "", false, err
				}
				l.reportf("loop: recorded branch design answer for %s (%s)\n", candidate.ItemID, shortSHA(candidate.HeadSHA))
			}
			l.queueAsyncEarlyCut(ctx, req)
			return "", true, nil
		}
		if candidate.BlockConflict == nil && candidate.LandingKind != "early" {
			l.actors.CancelPendingEarlyCut(candidate.ItemID)
			if candidateUsesTrunkSquash(candidate) && l.cfg.Root != "" {
				tip, tipErr := l.revParse(ctx, l.cfg.Root, l.trunkRef())
				if tipErr != nil {
					if ExitCode(tipErr) == record.ExitExternal {
						return "", false, l.candidateFault(ctx, candidate, tipErr.Error())
					}
					return "", false, tipErr
				}
				conflicts, conflictErr := l.checkTrunkSquashConflict(ctx, tip, candidate)
				if conflictErr != nil {
					if ExitCode(conflictErr) == record.ExitExternal {
						return "", false, l.candidateFault(ctx, candidate, conflictErr.Error())
					}
					return "", false, conflictErr
				}
				if len(conflicts) > 0 {
					finishPreGate()
					l.reportf("loop: %s does not apply to trunk %s before verify (%s); sending to conflict repair\n",
						candidate.ItemID, shortSHA(tip), strings.Join(conflictPaths(conflicts), ", "))
					endConflict := timeHandoffPhase(ctx, "conflict_fix")
					defer endConflict()
					return l.conflictFix(ctx, candidate, LandOutcome{Result: LandSquashConflict, ConflictPaths: conflicts}, result, timing)
				}
			}
			var accepted bool
			candidate, accepted, err = l.judgeCandidate(ctx, candidate, result)
			if err != nil || !accepted {
				return "", false, err
			}
		}
		// A design answer amends the block for the next worker, but still gets the
		// generated mirror before the gate binds a verdict to the prepared tree.
		retireBlock := candidate.LandingKind != "early" && candidate.BlockConflict == nil && item.ProseRewriteOriginal(candidate.ItemID) == ""
		if candidate.LandingKind != "early" {
			candidate, err = l.prepareCandidate(ctx, candidate, retireBlock)
			var takeIn *takeInConflict
			if errors.As(err, &takeIn) {
				finishPreGate()
				l.reportf("loop: %v; sending to conflict repair\n", takeIn)
				endConflict := timeHandoffPhase(ctx, "conflict_fix")
				defer endConflict()
				return l.conflictFix(ctx, candidate, LandOutcome{Result: LandSquashConflict, ConflictPaths: takeIn.Reports}, result, timing)
			}
			if err != nil {
				return "", false, err
			}
		}
		runnerChange, err = l.runnerProofChange(ctx, candidate)
		if err != nil {
			return "", false, err
		}
	} else {
		if err := l.verifyPreGateAncestry(ctx, candidate, "reattaching to a detached gate"); err != nil {
			return "", false, err
		}
		runnerChange, err = l.runnerProofChange(ctx, candidate)
		if err != nil {
			return "", false, err
		}
		if candidate.BlockConflict == nil {
			if handled, err := l.refuseOutOfFenceCandidate(ctx, candidate, result); handled || err != nil {
				return "", false, err
			}
			if handled, err := l.refuseEmptyCandidateDiff(ctx, candidate, result); handled || err != nil {
				return "", false, err
			}
			var accepted bool
			candidate, accepted, err = l.judgeCandidate(ctx, candidate, result)
			if err != nil || !accepted {
				return "", false, err
			}
		}
	}
	// Use the same returned-item evidence as the required check path, but do
	// not change when that path reads it or how its errors affect judgment.
	// If we cannot establish ordinary eligibility, omit the observation.
	required, _, timingErr := l.requiredChecks(ctx, candidate.ItemID)
	candidate.SkipFastGateTiming = timingErr != nil || len(required) != 0
	gateCtx, cancelGate := context.WithCancel(ctx)
	defer cancelGate()
	var active *activeGate
	if !doneGate {
		var conflicts []string
		var conflictTip string
		active, conflicts, conflictTip, err = l.prepareActiveGate(ctx, candidate, cancelGate)
		if err != nil {
			if ExitCode(err) == record.ExitExternal {
				return "", false, l.candidateFault(ctx, candidate, err.Error())
			}
			return "", false, err
		}
		if len(conflicts) > 0 {
			if isProc && liveGate {
				if handle, attachErr := procSteps.startOrAttachDetachedGate(ctx, candidate); attachErr == nil {
					procSteps.stopDetachedGate(handle)
					procSteps.recordGateStopped(ctx, candidate, "conflict")
				}
			}
			finishPreGate()
			l.reportf("loop: %s does not apply to trunk %s before gate (%s); sending to conflict repair\n",
				candidate.ItemID, shortSHA(conflictTip), strings.Join(conflictPaths(conflicts), ", "))
			endConflict := timeHandoffPhase(ctx, "conflict_fix")
			defer endConflict()
			if candidate.LandingKind == "early" && candidate.BlockConflict != nil && candidate.Request != nil {
				branchHead := candidate.BlockConflict.DesignBranchHeadSHA
				if branchHead == "" {
					branchHead = l.headOf(ctx, candidate.LaneID)
				}
				outcome := l.handleEarlyCutConflict(ctx, Decision{ItemID: candidate.ItemID, LaneID: candidate.LaneID, ConflictID: candidate.BlockConflict.ConflictID, BlockConflict: candidate.BlockConflict}, *candidate.Request, candidate.LaneID, l.laneTarget(candidate.LaneID), branchHead, conflictTip, conflicts)
				return outcome.stop, false, outcome.err
			}
			return l.conflictFix(ctx, candidate, LandOutcome{Result: LandSquashConflict, ConflictPaths: conflicts}, result, timing)
		}
		defer l.unregisterActiveGate(active)
		if l.cfg.Store != "" && active != nil {
			go l.watchActiveGateItemTerminal(gateCtx, active)
		}
	}
	if len(candidate.FlakeClaims) == 0 && l.cfg.Store != "" && candidate.RunID != "" {
		if claims, cerr := l.offeredFlakeClaims(ctx, candidate.RunID); cerr == nil && len(claims) > 0 {
			candidate.FlakeClaims = claims
		}
	}
	candidate.GateCount = l.gateCount
	candidate.Reenabled, candidate.ReenabledErr = l.reenabledSelectors(ctx, candidate)
	namedRepair := IsTrunkFixer(candidate.ItemID) || IsHeavyRepairItem(candidate.ItemID)
	candidate.DeferGateJudgment = namedRepair || candidate.ReenablesTests()
	finishPreGate()
	var fixerPhase1 *fixerPhase1Outcome
	if namedRepair {
		if loaded := l.loadFixerPhase1(candidate); loaded != nil {
			fixerPhase1 = loaded
		} else if !reattaching && !doneGate {
			var accepted bool
			fixerPhase1, accepted, err = l.runFixerPhase1(gateCtx, &candidate, result, nil)
			if active != nil {
				if termErr := active.itemTerminal(); termErr != nil && ctx.Err() == nil {
					return "", false, termErr
				}
				if staleTip := active.staleBase(); staleTip != "" && ctx.Err() == nil {
					return l.handleStaleBaseGate(ctx, &candidate, staleTip, result, timing, rebasedRepaired)
				}
				if conflicts, conflictTip := active.conflict(); len(conflicts) > 0 && ctx.Err() == nil {
					l.reportf("loop: %s no longer applies to trunk %s during fixer phase 1 (%s); stopping gate and sending to conflict repair\n",
						candidate.ItemID, shortSHA(conflictTip), strings.Join(conflictPaths(conflicts), ", "))
					endConflict := timeHandoffPhase(ctx, "conflict_fix")
					defer endConflict()
					return l.conflictFix(ctx, candidate, LandOutcome{Result: LandSquashConflict, ConflictPaths: conflicts}, result, timing)
				}
			}
			if err != nil || !accepted {
				return "", false, err
			}
		}
	}
	if !doneGate {
		l.writeConflictRepairPriorRun(ctx, candidate)
	}
	endGate := timeHandoffPhase(ctx, "candidate_gate")
	var gatePermit GatePermit
	if !doneGate {
		if pre, ok := l.takePreAcquiredGatePermit(candidate.RunID); ok {
			gatePermit = pre
		} else {
			var semErr error
			gatePermit, semErr = l.acquireGateSlot(gateCtx, candidate, true)
			if semErr != nil {
				endGate()
				l.unregisterActiveGate(active)
				if termErr := active.itemTerminal(); termErr != nil && ctx.Err() == nil {
					return "", false, termErr
				}
				if staleTip := active.staleBase(); staleTip != "" && ctx.Err() == nil {
					return l.handleStaleBaseGate(ctx, &candidate, staleTip, result, timing, rebasedRepaired)
				}
				if conflicts, conflictTip := active.conflict(); len(conflicts) > 0 && ctx.Err() == nil {
					l.reportf("loop: %s no longer applies to trunk %s while waiting for gate slot (%s); sending to conflict repair\n",
						candidate.ItemID, shortSHA(conflictTip), strings.Join(conflictPaths(conflicts), ", "))
					endConflict := timeHandoffPhase(ctx, "conflict_fix")
					defer endConflict()
					return l.conflictFix(ctx, candidate, LandOutcome{Result: LandSquashConflict, ConflictPaths: conflicts}, result, timing)
				}
				return "", false, semErr
			}
		}
		defer gatePermit.Release()
		waitMS := gatePermit.QueueWait.Milliseconds()
		candidate.GateQueueWaitMS = &waitMS
	}
	if !doneGate {
		var termErr error
		if activeTerm := active.itemTerminal(); activeTerm != nil && ctx.Err() == nil {
			termErr = activeTerm
		} else if l.cfg.Store != "" {
			termErr = l.checkItemTerminal(ctx, candidate.ItemID, "gate")
		}
		if termErr != nil {
			if isProc && liveGate {
				if handle, attachErr := procSteps.startOrAttachDetachedGate(ctx, candidate); attachErr == nil {
					procSteps.stopDetachedGate(handle)
					procSteps.recordGateStopped(ctx, candidate, "item-terminal")
				}
			}
			endGate()
			return "", false, termErr
		}
	}
	l.mu.Lock()
	l.activity.gatesInFlight++
	l.mu.Unlock()
	var gate GateOutcome
	var stalledGateCount int
	if isProc {
		// Hold restartMechanical only across detached-gate child cmd.Start (D-SN2).
		var startUnlock func()
		var startCtx context.Context
		var lockErr error
		if procSteps.hasSettledDetachedGate(candidate) {
			startCtx, startUnlock, lockErr = l.lockRestartLanding(gateCtx)
		} else {
			startCtx, startUnlock, lockErr = l.lockRestartGateStart(gateCtx)
		}
		var handle detachedGateHandle
		var startErr error
		if lockErr != nil {
			startErr = lockErr
		} else {
			handle, startErr = procSteps.startOrAttachDetachedGate(startCtx, candidate)
			startUnlock()
		}
		if startErr != nil {
			l.mu.Lock()
			stalledGateCount = l.activity.gatesInFlight
			l.activity.gatesInFlight--
			l.mu.Unlock()
			endGate()
			err = startErr
		} else {
			done, waitErr := restartWork(ctx, l, func(waitCtx context.Context) (detachedGateDone, error) {
				gateWaitCtx, cancelGateWait := context.WithCancel(waitCtx)
				stopCancel := context.AfterFunc(gateCtx, cancelGateWait)
				defer func() {
					stopCancel()
					cancelGateWait()
				}()
				d, err := procSteps.awaitDetachedGate(gateWaitCtx, l, handle)
				return d, err
			})
			l.mu.Lock()
			stalledGateCount = l.activity.gatesInFlight
			l.activity.gatesInFlight--
			l.mu.Unlock()
			if waitErr != nil {
				if !l.keepsDetachedGateOnCancel() {
					procSteps.stopDetachedGate(handle)
					reason := "aborted"
					if active != nil {
						if active.itemTerminal() != nil && ctx.Err() == nil {
							reason = "item-terminal"
						} else if active.staleBase() != "" && ctx.Err() == nil {
							reason = ReasonStaleBase
						} else if conflicts, _ := active.conflict(); len(conflicts) > 0 && ctx.Err() == nil {
							reason = "conflict"
						}
					}
					if reason == "aborted" && ctx.Err() != nil {
						reason = "loop-stopped"
					}
					procSteps.recordGateStopped(ctx, candidate, reason)
				}
				endGate()
				err = waitErr
			} else {
				gate, err = procSteps.finishDetachedGate(ctx, candidate, handle, done)
				endGate()
				if err == nil && gate.Finish != nil {
					defer func() {
						if gate.Finish != nil {
							reason := "aborted"
							if ctx.Err() != nil {
								reason = "loop-stopped"
							}
							procSteps.recordGateStopped(ctx, candidate, reason)
						}
					}()
				}
			}
		}
	} else {
		// Enforce pending-restart admission without holding restartMechanical
		// across gate execution (D-SN2).
		if lockErr := l.checkRestartAdmission(gateCtx, true); lockErr != nil {
			l.mu.Lock()
			stalledGateCount = l.activity.gatesInFlight
			l.activity.gatesInFlight--
			l.mu.Unlock()
			gatePermit.Release()
			endGate()
			if termErr := active.itemTerminal(); termErr != nil && ctx.Err() == nil {
				return "", false, termErr
			}
			return "", false, lockErr
		}
		finishActivity := l.trackPressureActivity(&l.activity.otherGates)
		gate, err = l.cfg.Steps.Gate(gateCtx, candidate)
		finishActivity()
		endGate()
		l.mu.Lock()
		stalledGateCount = l.activity.gatesInFlight
		l.activity.gatesInFlight--
		l.mu.Unlock()
	}
	gatePermit.Release()
	l.unregisterActiveGate(active)
	if termErr := active.itemTerminal(); termErr != nil && ctx.Err() == nil {
		return "", false, termErr
	}
	if staleTip := active.staleBase(); staleTip != "" && ctx.Err() == nil {
		return l.handleStaleBaseGate(ctx, &candidate, staleTip, result, timing, rebasedRepaired)
	}
	if conflicts, conflictTip := active.conflict(); len(conflicts) > 0 && ctx.Err() == nil {
		l.reportf("loop: %s no longer applies to trunk %s during gate (%s); stopping gate and sending to conflict repair\n",
			candidate.ItemID, shortSHA(conflictTip), strings.Join(conflictPaths(conflicts), ", "))
		endConflict := timeHandoffPhase(ctx, "conflict_fix")
		defer endConflict()
		return l.conflictFix(ctx, candidate, LandOutcome{Result: LandSquashConflict, ConflictPaths: conflicts}, result, timing)
	}
	endPostGate := timeHandoffPhase(ctx, "post_gate")
	postGateEnded := false
	finishPostGate := func() {
		if !postGateEnded {
			postGateEnded = true
			endPostGate()
		}
	}
	defer finishPostGate()
	if err != nil {
		var judgmentErr *gateJudgmentRecordError
		if ctx.Err() != nil || errors.As(err, &judgmentErr) {
			return "", false, err
		}
		if ExitCode(err) == record.ExitExternal {
			recovered, ok, recErr := l.attemptGateRecovery(ctx, candidate, "gate-external-error")
			if recErr != nil {
				return "", false, recErr
			}
			if ok {
				gate = recovered
			} else {
				acquitted, acqErr := l.acquitInstalledGateFault(ctx, &candidate, StopGateHarnessError, err.Error())
				if acqErr != nil {
					return "", false, acqErr
				}
				if acquitted {
					return "", false, nil
				}
				return "", false, l.gateFault(ctx, candidate, err.Error())
			}
		} else {
			return "", false, err
		}
	}
	if timing != nil {
		l.mu.Lock()
		timing.AddGateTime(gate.DurationMS, runnerChange)
		l.mu.Unlock()
	}
	// The gate is the long step: an item landed by hand while it ran gets no verdict,
	// refusal or fault from its answer.
	if err := l.checkItemTerminal(ctx, candidate.ItemID, "gate"); err != nil {
		return "", false, err
	}
	if gate.Outcome == GateStalled || gate.Outcome == GateErrored {
		recovered, ok, recErr := l.attemptGateRecovery(ctx, candidate, gate.Outcome)
		if recErr != nil {
			return "", false, recErr
		}
		if ok {
			gate = recovered
		}
	}
	var unprovedOfferedRepair bool
	if gate.Outcome == GatePassed || gate.Outcome == GatePassedInherited || gate.Outcome == GateFailed {
		var err error
		unprovedOfferedRepair, err = l.settleOfferedCheckProof(ctx, candidate, &gate)
		if err != nil {
			return "", false, err
		}
	}
	switch gate.Outcome {
	case GateStalled:
		l.clearGateStartFailed(ctx)
		if err := l.holdGateStall(ctx, candidate, gate, stalledGateCount); err != nil {
			if errors.Is(err, errTrunkAcquittedHeld) {
				candidate.TrunkAcquitted = true
				return "", false, nil
			}
			return "", false, err
		}
		return "", false, nil
	case GatePassed, GatePassedInherited:
		l.clearGateStartFailed(ctx)
		l.clearInstalledGateFault(ctx, candidate.ItemID)
		if err := l.evaluateWorkerFlakeClaims(ctx, candidate); err != nil {
			return "", false, err
		}
		// An item whose landing was reverted must pass the check that proved it broke
		// the trunk: the fast gate has shown it cannot see that failure.
		detail, err := l.judgeRequired(ctx, &candidate)
		if err != nil {
			return "", false, err
		}
		if detail != "" {
			l.reportf("loop: gate passed %s, but a required full-suite check failed: recording a refusal\n", candidate.ItemID)
			candidate.RefusalDetail = detail
			if err := l.refuse(ctx, candidate, result, RefusalGate); err != nil {
				return "", false, err
			}
			return "", false, nil
		}
		redHeld, redRefused, err := l.settleGatePassedRedHeavy(ctx, &candidate, &gate, result)
		if err != nil {
			return "", false, err
		}
		if redHeld {
			return "", false, nil
		}
		if redRefused {
			if err := l.refuse(ctx, candidate, result, RefusalGate); err != nil {
				return "", false, err
			}
			return "", false, nil
		}
	case GateFailed:
		l.bindGateFailure(&candidate, gate)
		l.clearGateStartFailed(ctx)
		l.clearInstalledGateFault(ctx, candidate.ItemID)
		// Capture candidate changed paths before any replay releases the lane worktree.
		if len(gate.CandidateChangedPaths) == 0 && len(gate.SuspectPaths) == 0 && candidate.BaseSHA != "" && candidate.Worktree != "" {
			if ps, ok := l.cfg.Steps.(*ProcessSteps); ok {
				var err error
				gate.CandidateChangedPaths, err = ps.changedPaths(candidate)
				if err != nil {
					return "", false, err
				}
			} else {
				gate.CandidateChangedPaths = candidateChangedPaths(ctx, candidate)
			}
		}
		if len(candidate.CandidateChangedPaths) == 0 {
			if len(gate.CandidateChangedPaths) > 0 {
				candidate.CandidateChangedPaths = append([]string(nil), gate.CandidateChangedPaths...)
			} else if len(gate.SuspectPaths) > 0 {
				candidate.CandidateChangedPaths = append([]string(nil), gate.SuspectPaths...)
			}
		}
		// A red gate is a suspect, not a conviction. Judge the failing checks on the base
		// and trunk tip, reusing exact recorded passes before replaying:
		// - If repaired on tip, send back to worker on tip.
		// - If red on base and tip (OQ-GP7):
		//   * Compare the candidate's changed paths against each red check's declared
		//     `reads` (defaulting to ["."] when undeclared, matching checkfiles.go).
		//   * If disjoint from every red check's declared reads, promote the gate outcome
		//     to GatePassedInherited (and update gate.verdict.json if present) so the
		//     candidate lands with inherited failures recorded.
		//   * Otherwise, acquit and hold behind the fixer naming the check, fixer, and
		//     intersecting paths.
		var (
			outcome   string
			acquitted bool
			err       error
		)
		if unprovedOfferedRepair {
			// Do not attach another child or inherit a pass for an unproved repair.
		} else if IsTrunkFixer(candidate.ItemID) {
			outcome, acquitted, err = l.settleFixerPhase2Refusal(ctx, &candidate, &gate, result, fixerPhase1)
		} else {
			outcome, acquitted, err = l.settleTrunkAlreadyRed(ctx, &candidate, gate, result)
		}
		if err != nil {
			if errors.Is(err, errHintedGateNeedsFullRun) {
				if finishErr := gate.FinishJudgment(); finishErr != nil {
					return "", false, finishErr
				}
				candidate.RefusalDetail = ""
				candidate.ReplayCheckLogs, candidate.RequiredFailures, candidate.FailingChecks = nil, nil, nil
				clearGatedBinding(&candidate)
				return "", false, err
			}
			if conflict := asCandidateRebaseConflict(err); conflict != nil {
				if finishErr := gate.FinishJudgment(); finishErr != nil {
					return "", false, finishErr
				}
				l.reportf("loop: %s does not rebase onto %s after base replay (%s); the rebase is aborted\n",
					candidate.ItemID, shortSHA(conflict.Tip), strings.Join(conflictPaths(conflict.Reports), ", "))
				return l.conflictFix(ctx, candidate, LandOutcome{Result: LandSquashConflict, ConflictPaths: conflict.Reports, RebaseTargetSHA: conflict.Tip}, result, timing)
			}
			return "", false, err
		}
		if outcome == gateRebasedRepaired {
			if err := gate.FinishJudgment(); err != nil {
				return "", false, err
			}
			if candidate.LaneReleasedForReplay() {
				return "", false, errCandidateLaneReleased
			}
			if !rebasedRepaired {
				candidate.RefusalDetail = ""
				candidate.ReplayCheckLogs, candidate.RequiredFailures, candidate.FailingChecks = nil, nil, nil
				clearGatedBinding(&candidate)
				return "", false, errGateRebasedRepaired
			}
		}
		if outcome == GatePassedInherited {
			gate.Outcome = GatePassedInherited
			if !namedRepair && !candidate.ReenablesTests() {
				if err := gate.FinishJudgment(); err != nil {
					return "", false, err
				}
			}
			break
		}
		if outcome == GateErrored {
			gate.Outcome = GateErrored
			if err := gate.FinishJudgment(); err != nil {
				return "", false, err
			}
			return "", false, l.holdGateNoVerdict(ctx, candidate)
		}
		if fixerPhase1 != nil && len(fixerPhase1.checks) > 0 {
			verdictPath := filepath.Join(RunDir(l.cfg.Root, candidate.RunID), GateVerdictRecord)
			if writeVerdict, _, vErr := pendingFixerVerdict(verdictPath); vErr == nil {
				_ = writeVerdict(GateFailed, fixerPhase1.checks)
			}
			candidate.RefusalDetail = strings.TrimSpace("phase 1 targeted checks passed; phase 2 ordinary pre-merge gate failed: " + candidate.RefusalDetail)
		}
		if err := gate.FinishJudgment(); err != nil {
			return "", false, err
		}
		if acquitted {
			if candidate.TrunkFixer != nil && l.cfg.Store != "" && candidate.RunID != "" {
				if err := l.recordKeptCandidateFixerAttached(ctx, candidate, *candidate.TrunkFixer); err != nil {
					return "", false, err
				}
			}
			return "", false, nil
		}
		// A red gate is a refusal about the code, never a verdict: no judge retired the
		// item's criteria, so the item stays in the queue with no verdict frozen against
		// it (MQ1). The refusal event is what holds it.
		if err := l.refuse(ctx, candidate, result, RefusalGate); err != nil {
			return "", false, err
		}
		refuseStep, stepErr := candland.Step(ctx, candland.StateCandidateReady, candland.EventGateRefused, candland.GateRefusedInput{
			LandingKind: candidate.LandingKind,
		}, candland.DefaultHandlers{})
		if stepErr != nil {
			return "", false, stepErr
		}
		if out, ok := refuseStep.Output.(candland.GateRefusedOutput); ok && out.HandleEarlyCutGateRefusal {
			if err := l.handleEarlyCutGateRefusal(ctx, candidate, candidate.RefusalDetail); err != nil {
				return "", false, err
			}
		}
		return "", false, nil
	case GateErrored:
		// The gate ran and reached no verdict: nothing was judged, so the same candidate is
		// gated again on the next pass (gate_no_verdict.go), never held for an operator.
		// A deterministic answer is the exception: a gate program that could not start
		// against this candidate or refused its own arguments answers the same on every
		// pass, so the item is held for the operator with the gate's error as the reason,
		// and its lane is released like any held one.
		// A non-ancestor precondition refusal is a candidate-record-mismatch fault and
		// never invokes acquitInstalledGateFault or raises gate-start-failed.
		if gate.PreconditionError || isGateNonAncestorDetail(gate.ErrorDetail) {
			detail := gate.ErrorDetail
			if detail == "" {
				detail = gateNonAncestorDetail(candidate.BaseSHA, candidate.HeadSHA, "", "")
			}
			return "", false, l.candidateFault(ctx, candidate, detail)
		}
		if gate.ErrorDetail != "" {
			if acquitted, acqErr := l.acquitInstalledGateFault(ctx, &candidate, StopGateHarnessError, gate.ErrorDetail); acqErr != nil {
				return "", false, acqErr
			} else if acquitted {
				return "", false, nil
			}
			if gate.StartError || isGateStartErrorDetail(gate.ErrorDetail) {
				l.recordGateStartFailed(ctx, candidate, gate.ErrorDetail)
			}
			return "", false, l.gateFault(ctx, candidate, gate.ErrorDetail)
		}
		priorNoVerdict, priorErr := l.hasPriorGateNoVerdict(ctx, candidate)
		if priorErr != nil {
			return "", false, priorErr
		}
		if priorNoVerdict {
			const detail = "gate returned no verdict twice for the same candidate binding"
			if acquitted, acqErr := l.acquitInstalledGateFault(ctx, &candidate, ReasonGateNoVerdict, detail); acqErr != nil {
				return "", false, acqErr
			} else if acquitted {
				return "", false, nil
			}
		}
		l.clearGateStartFailed(ctx)
		return "", false, l.holdGateNoVerdict(ctx, candidate)
	default:
		// An outcome the drain does not know is a contract defect between the drain and its
		// gate step; gating again would answer the same unknown word.
		detail := fmt.Sprintf("the gate answered %q", gate.Outcome)
		if acquitted, acqErr := l.acquitInstalledGateFault(ctx, &candidate, StopGateHarnessError, detail); acqErr != nil {
			return "", false, acqErr
		} else if acquitted {
			return "", false, nil
		}
		return "", false, l.gateFault(ctx, candidate, detail)
	}
	// Both ordinary passes and disjoint inherited passes must prove the named repairs.
	// A refusal or hold above never invokes the named checks.
	if candidate.ReenablesTests() {
		accepted, err := l.settleRepairGate(ctx, &candidate, &gate, result)
		if err != nil || !accepted {
			return "", false, err
		}
	}
	if namedRepair {
		if err := l.finishFixerPhase2(ctx, &candidate, &gate, fixerPhase1); err != nil {
			return "", false, err
		}
	}
	// The post-gate readers judge the gated head before it is recorded for landing
	// (docs/design/tillr-review-rules.md, Section 7).
	if advance, err := l.postGateReview(ctx, candidate, result); err != nil || !advance {
		return "", false, err
	}
	// The lane is released after landing, possibly long before a rolling check
	// reverts it. Capture its worker now, never from the later lane occupant.
	candidate.WorkerSession, err = l.captureLandedWorkerSession(ctx, candidate)
	if err != nil {
		return "", false, err
	}
	if err := l.withRestartCommit(ctx, func(txCtx context.Context) error {
		return appendJudgment(txCtx, l.cfg.Store, candidateGatedKind, "run", candidate.RunID, candidate, l.cfg.Now())
	}); err != nil {
		return "", false, err
	}
	if candidate.LaneReleasedForReplay() {
		// The lane was released to waiting work while trunk replay ran. With
		// candidateGatedKind recorded, the next pass assigns this pinned
		// candidate to a free lane and lands it directly without re-gating.
		return "", false, errCandidateLaneReleased
	}
	finishPostGate()
	if skipLand {
		candidate.GatedForLand = true
		return "", false, nil
	}
	return l.landCandidate(ctx, candidate, result, timing)
}

// settleBase is the commit a finished run's lane was cut from: the lane's recorded base,
// or the trunk the settlement read when the lane records none.
func (l *Loop) settleBase(lane, mainSHA string) string {
	if base := l.laneBase(lane); base != "" {
		return base
	}
	return mainSHA
}

// candidateInItsLane holds a recorded candidate whose checkout is not its lane's target.
// A recorded candidate outlives the loop that recorded it, and one recorded while a reused
// lane still read a fork item's leftover target (lane-9, 2026-11-17) names a trunk range
// in a fork checkout that no git there can diff: a mismatch to hold, not a loop fault.
func (l *Loop) candidateInItsLane(ctx context.Context, candidate Candidate) error {
	if candidate.LandingKind == "early" {
		if candidate.Worktree == l.cutWorktreePath(candidate.LaneID) || (l.cfg.Root == "" && candidate.Worktree == l.laneTarget(candidate.LaneID)) {
			return nil
		}
	}
	if target := l.laneTarget(candidate.LaneID); candidate.Worktree != target {
		return l.candidateFault(ctx, candidate, fmt.Sprintf("recorded candidate worktree %s is not lane %s's target %s", candidate.Worktree, candidate.LaneID, target))
	}
	// The same mismatch reached from the other side: a base recorded from another
	// repository (a fork item's later node given the trunk commit, 2026-11-20) names a
	// range no git in this checkout can diff.
	if candidate.BaseSHA != "" {
		if _, err := l.git(ctx, candidate.Worktree, "cat-file", "-e", candidate.BaseSHA+"^{commit}"); err != nil {
			return l.candidateFault(ctx, candidate, fmt.Sprintf("recorded candidate base %s is not a commit in %s, whose head is %s", candidate.BaseSHA, candidate.Worktree, candidate.HeadSHA))
		}
	}
	return nil
}

func (l *Loop) durableLandedRun(ctx context.Context, candidate Candidate) (string, bool, error) {
	if l.cfg.Store == "" || candidate.RunID == "" {
		return "", false, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "", false, err
	}
	defer s.Close()
	var trunkAfter string
	var found bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var hasLandings int
		if err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='landings'`).Scan(&hasLandings); err != nil {
			return err
		}
		if hasLandings == 0 {
			return nil
		}
		row := r.QueryRow(`SELECT COALESCE(trunk_after, '') FROM landings WHERE run_id = ? AND result = 'landed' ORDER BY event_seq DESC, rowid DESC LIMIT 1`, candidate.RunID)
		if scanErr := row.Scan(&trunkAfter); scanErr != nil {
			if errors.Is(scanErr, sql.ErrNoRows) {
				return nil
			}
			return scanErr
		}
		found = true
		return nil
	})
	return trunkAfter, found, err
}

// finalLandedReceipt answers the trunk_after of the final landed receipt that binds this
// candidate's item, run, base and head, and whether one exists. Early landings, refusals and
// squash conflicts are intermediate answers and never name a completed candidate.
func (l *Loop) finalLandedReceipt(ctx context.Context, candidate Candidate) (string, bool, error) {
	if l.cfg.Store == "" || candidate.ItemID == "" || candidate.RunID == "" || candidate.BaseSHA == "" || candidate.HeadSHA == "" || candidate.LandingKind == "early" || candidate.BlockConflict != nil {
		return "", false, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "", false, err
	}
	defer s.Close()
	var trunkAfter string
	var found bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var hasLandings int
		if err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='landings'`).Scan(&hasLandings); err != nil {
			return err
		}
		if hasLandings == 0 {
			return nil
		}
		var hasKind int
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('landings') WHERE name = 'kind')`).Scan(&hasKind); err != nil {
			return err
		}
		finalFilter := ""
		if hasKind != 0 {
			finalFilter = " AND COALESCE(NULLIF(kind, ''), 'final') = 'final'"
		}
		row := r.QueryRow(`SELECT COALESCE(trunk_after, '') FROM landings WHERE item_id = ? AND run_id = ? AND result = 'landed' AND base_sha = ? AND head_sha = ? AND COALESCE(trunk_after, '') != ''`+finalFilter+` ORDER BY event_seq DESC, rowid DESC LIMIT 1`, candidate.ItemID, candidate.RunID, candidate.BaseSHA, candidate.HeadSHA)
		if scanErr := row.Scan(&trunkAfter); scanErr != nil {
			if errors.Is(scanErr, sql.ErrNoRows) {
				return nil
			}
			return scanErr
		}
		found = true
		return nil
	})
	return trunkAfter, found, err
}

func (l *Loop) settleDurableLandedRun(ctx context.Context, candidate Candidate, trunkAfter string, result *LoopResult) (_ string, _ bool, err error) {
	ctx, span := tlog.Start(ctx, tlog.DrainCustody, tlog.Info, "settle_durable_landed_run", tlog.Str("item_id", candidate.ItemID))
	defer func() { span.End(tlogOutcome(err)) }()
	if err := l.recordLandedRepairWatermarks(ctx, candidate, trunkAfter); err != nil {
		return "", false, err
	}
	if err := l.clearSupersededPostGateConflictForCandidate(ctx, candidate, trunkAfter, true); err != nil {
		return "", false, err
	}
	if partial, err := l.settlePartialDelivery(ctx, candidate, trunkAfter); err != nil || partial {
		return "", partial, err
	}
	if err := l.withRestartCommit(ctx, func(txCtx context.Context) error {
		return l.recordLandingCallLanded(txCtx, judgeWriterRun(candidate), trunkAfter)
	}); err != nil {
		return "", false, err
	}
	if err := l.deliverCommentReplies(ctx, candidate); err != nil {
		return "", false, err
	}
	if err := l.checkItemTerminal(ctx, candidate.ItemID, "landed"); err != nil {
		terminal := asItemTerminal(err)
		if terminal == nil {
			return "", false, err
		}
		terminal.Landed = true
		return "", false, terminal
	}
	isDesign := isDesignItemWithSource(candidate.Kind, candidate.IntakeSource, candidate.ItemID)
	alreadyCompleted := false
	if !alreadyCompleted && l.cfg.Store != "" {
		s, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return "", false, err
		}
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT EXISTS(
				SELECT 1 FROM events WHERE (kind = ? AND object_id = ?)
				OR (kind = 'item.verdict' AND object_id = ? AND json_extract(payload, '$.run_id') = ?)
			)`, judgeLandedKind, candidate.RunID, candidate.ItemID, candidate.RunID).Scan(&alreadyCompleted)
		})
		s.Close()
		if err != nil {
			return "", false, err
		}
	}
	if !alreadyCompleted {
		if candidate.Judge != nil {
			receipt := *candidate.Judge
			receipt.Options.Landed = trunkAfter
			if receipt.Options.Landed == "" && l.cfg.Root != "" {
				ref := l.trunkRef()
				if candidate.BaseRef != "" {
					ref = candidate.BaseRef
				}
				var err error
				receipt.Options.Landed, err = l.revParse(ctx, l.cfg.Root, ref)
				if err != nil {
					return "", false, err
				}
			}
			candidate.Judge = &receipt
		}
		if err := l.withRestartCommit(ctx, func(txCtx context.Context) error {
			if candidate.Judge != nil {
				if err := appendJudgment(txCtx, l.cfg.Store, judgeLandedKind, "run", candidate.RunID, candidate, l.cfg.Now()); err != nil {
					return err
				}
			}
			return l.completeItem(txCtx, candidate)
		}); err != nil {
			return "", false, err
		}
		if err := l.clearSupersededPostGateConflictForCandidate(ctx, candidate, trunkAfter, false); err != nil {
			return "", false, err
		}
		l.mu.Lock()
		result.Landed++
		l.mu.Unlock()
		if err := l.bumpLandings(ctx); err != nil {
			l.reportf("loop: landed %s but could not record the landing count: %v\n", candidate.ItemID, err)
		}
		l.syncPostLanding(ctx, candidate, trunkAfter, result)
	} else if !isDesign && candidate.BlockConflict == nil && candidate.LandingKind != "early" {
		// judgeLandedKind or item.verdict was already recorded before a crash, yet
		// checkItemTerminal above confirmed the item is still non-terminal. Finish the
		// item state transition without duplicating the judgment event or landing count.
		if err := l.withRestartCommit(ctx, func(txCtx context.Context) error {
			if err := l.cfg.Steps.ItemState(txCtx, candidate.ItemID, candidate.RunID, StateLanded); err != nil {
				return err
			}
			return l.endItemUnfinishedRuns(txCtx, candidate.ItemID, candidate.RunID)
		}); err != nil {
			return "", false, err
		}
	} else {
		if err := l.clearSupersededPostGateConflictForCandidate(ctx, candidate, trunkAfter, false); err != nil {
			return "", false, err
		}
	}
	return "", true, nil
}

// landCandidate retries a retained, already-gated tree without another run or gate.
// Land still validates the verdict's tree binding and recomputes the squash.
func (l *Loop) landCandidate(ctx context.Context, candidate Candidate, result *LoopResult, timing *PassTiming) (_ string, _ bool, err error) {
	ctx, span := tlog.Start(ctx, tlog.DrainCustody, tlog.Info, "land_candidate", tlog.Str("item_id", candidate.ItemID))
	defer func() { span.End(tlogOutcome(err)) }()
	if stop, handled, err := l.settleUnavailableCandidate(ctx, candidate, candidate.BaseSHA); handled {
		return stop, false, err
	}
	endPreLand := timeHandoffPhase(ctx, "pre_land")
	preLandEnded := false
	finishPreLand := func() {
		if !preLandEnded {
			preLandEnded = true
			endPreLand()
		}
	}
	defer finishPreLand()
	if replay, err := l.recoverRemoteSyncReplay(ctx); err != nil {
		return "", false, err
	} else if replay != nil {
		l.afterRemoteSyncReplay(ctx, replay, result)
		if replay.Candidate.RunID == candidate.RunID {
			return replay.Rewrite.Tip, true, nil
		}
	}
	if err := l.checkItemTerminal(ctx, candidate.ItemID, "land"); err != nil {
		return "", false, err
	}
	if published, err := l.recoverJudgePublication(ctx, candidate, result); published || err != nil {
		return "", published && err == nil, err
	}
	if refused, err := l.refuseOutOfOrderDelivery(ctx, candidate, result); refused || err != nil {
		return "", false, err
	}
	if landedTrunk, alreadyLanded, landErr := l.durableLandedRun(ctx, candidate); landErr != nil {
		return "", false, landErr
	} else if alreadyLanded {
		finishPreLand()
		return l.settleDurableLandedRun(ctx, candidate, landedTrunk, result)
	}
	if handled, err := l.gateAgainstDesignComment(ctx, candidate, result); handled || err != nil {
		return "", false, err
	}
	// Retrying a durable verdict skips the gate, not the recorded-head guard.
	if err := l.candidateInItsLane(ctx, candidate); err != nil {
		return "", false, err
	}
	head, err := l.revParse(ctx, candidate.Worktree, "HEAD")
	if err != nil {
		return "", false, l.candidateFault(ctx, candidate, err.Error())
	}
	if head != candidate.HeadSHA {
		return "", false, l.candidateFault(ctx, candidate, l.headMismatchDetail(ctx, candidate, head))
	}
	if candidate.Judge != nil {
		checked, err := l.checkJudgeForLanding(ctx, candidate)
		if err != nil {
			if item.ExitCode(err) == record.ExitNegative {
				return "", false, l.holdJudge(ctx, candidate, candidate.Judge.Request.RunID, ReasonJudgeUnreadable, err.Error(), result)
			}
			return "", false, err
		}
		candidate.Judge = checked
	}
	var observedTip string
	if candidate.BaseRef == "" {
		h, err := l.observeTrunk(ctx, "")
		if err != nil {
			return "", false, err
		}
		if h.Lost != "" {
			return "", false, l.holdRewrite(ctx, candidate, h)
		}
		candidate.ObservedTrunk = h.Observed
		observedTip = h.Observed
	} else {
		candidate.ObservedTrunk = ""
		if !l.nonLanding && l.cfg.Root != "" {
			tip, err := l.revParse(ctx, l.cfg.Root, candidate.BaseRef)
			if err != nil {
				return "", false, err
			}
			candidate.ObservedTrunk = tip
			observedTip = tip
		}
	}
	if candidate.BaseRef == "" && observedTip != "" {
		if prior, ok, err := l.priorSquashConflict(ctx, candidate, observedTip); err != nil {
			return "", false, err
		} else if ok {
			finishPreLand()
			endConflict := timeHandoffPhase(ctx, "conflict_fix")
			defer endConflict()
			priorStep, stepErr := candland.Step(ctx, candland.StateCandidateGated, candland.EventResolveLandOutcome, candland.ResolveLandOutcomeInput{
				LandingKind:      candidate.LandingKind,
				HasBlockConflict: candidate.BlockConflict != nil,
				HasRequest:       candidate.Request != nil,
				LandResult:       LandSquashConflict,
			}, candland.DefaultHandlers{})
			if stepErr != nil {
				return "", false, stepErr
			}
			if priorStep.To == candland.StateCandidateEarlyConflictPending {
				l.cleanupCutWorktree(ctx, candidate.LaneID)
				branchHead := candidate.BlockConflict.DesignBranchHeadSHA
				if branchHead == "" {
					branchHead = l.headOf(ctx, candidate.LaneID)
				}
				tip := observedTip
				if l.cfg.Root != "" {
					if cur, rErr := l.revParse(ctx, l.cfg.Root, l.trunkRef()); rErr == nil && cur != "" {
						tip = cur
					}
				}
				outcome := l.handleEarlyCutConflict(ctx, Decision{ItemID: candidate.ItemID, LaneID: candidate.LaneID, ConflictID: candidate.BlockConflict.ConflictID, BlockConflict: candidate.BlockConflict}, *candidate.Request, candidate.LaneID, l.laneTarget(candidate.LaneID), branchHead, tip, prior.ConflictPaths)
				return outcome.stop, false, outcome.err
			}
			return l.conflictFix(ctx, candidate, prior, result, timing)
		}
	}
	runnerChange, err := l.runnerProofChange(ctx, candidate)
	if err != nil {
		return "", false, err
	}
	if IsRemoteSyncItem(candidate.ItemID) {
		return l.landRemoteSync(ctx, candidate, result)
	}
	// Enforce pending-restart admission without holding restartMechanical across
	// tillr-land execution (D-SN2).
	if lockErr := l.checkRestartAdmission(ctx, true); lockErr != nil {
		return "", false, lockErr
	}
	landStart := time.Now()
	finishPreLand()
	l.actors.LandSettleMu.RLock()
	landSettleHeld := true
	releaseLandSettle := func() {
		if landSettleHeld {
			landSettleHeld = false
			l.actors.LandSettleMu.RUnlock()
		}
	}
	defer releaseLandSettle()
	endLand := timeHandoffPhase(ctx, "land")
	landed, err := l.landWithActions(ctx, candidate)
	endLand()
	endPostLand := timeHandoffPhase(ctx, "post_land")
	postLandEnded := false
	finishPostLand := func() {
		if !postLandEnded {
			postLandEnded = true
			endPostLand()
		}
	}
	defer finishPostLand()
	if err == nil {
		l.mu.Lock()
		if hold, ok := landed.LockObservation.HoldNS(); ok {
			l.landLockHolds = append(l.landLockHolds, hold)
		} else {
			l.landLockUnmeasured++
		}
		l.mu.Unlock()
	}
	if timing != nil {
		l.mu.Lock()
		timing.AddLandTime(time.Since(landStart).Milliseconds(), runnerChange)
		l.mu.Unlock()
	}
	if err != nil {
		if ctx.Err() != nil {
			return "", false, err
		}
		if errors.Is(err, errLandRecordMissing) {
			if holdErr := l.holdItemFault(ctx, candidate, ReasonLandRecordMissing, err.Error()); holdErr != nil {
				return "", false, holdErr
			}
			return "", false, errItemFaultHeld
		}
		// A lander can write its final receipt and then lose its answer through SQLITE_BUSY
		// or another harness failure. The matching receipt is delivery proof regardless of
		// the error's exit-code shape, so settle through the normal landed path and never
		// spend the candidate twice.
		if trunkAfter, found, rerr := l.finalLandedReceipt(ctx, candidate); rerr != nil {
			return "", false, rerr
		} else if found {
			landed = LandOutcome{Result: LandLanded, TrunkAfter: trunkAfter}
			if actionErr := l.afterLandSucceeded(ctx, candidate, landed); actionErr != nil {
				return "", false, actionErr
			}
			err = nil
		} else if ExitCode(err) == record.ExitExternal {
			return "", false, l.landFault(ctx, candidate, err.Error())
		} else {
			return "", false, err
		}
	}
	var questionRef, conflictStatus string
	if candidate.BlockConflict != nil {
		questionRef = candidate.BlockConflict.QuestionRef
		conflictStatus = candidate.BlockConflict.Status
	}
	landStep, stepErr := candland.Step(ctx, candland.StateCandidateGated, candland.EventResolveLandOutcome, candland.ResolveLandOutcomeInput{
		LandingKind:      candidate.LandingKind,
		HasBlockConflict: candidate.BlockConflict != nil,
		HasRequest:       candidate.Request != nil,
		LandResult:       landed.Result,
		LandReason:       landed.Reason,
		QuestionRef:      questionRef,
		ConflictStatus:   conflictStatus,
		HasJudge:         candidate.Judge != nil,
	}, candland.DefaultHandlers{})
	if stepErr != nil {
		return "", false, stepErr
	}
	switch landStep.To {
	case candland.StateCandidateHeld:
		switch landed.Reason {
		case ReasonTrunkRewritten:
			if candidate.BaseRef != "" {
				detail := fmt.Sprintf("step land refused %s on %s (observed %s)", ReasonTrunkRewritten, candidate.BaseRef, candidate.ObservedTrunk)
				if holdErr := l.holdItemFault(ctx, candidate, ReasonTrunkRewritten, detail); holdErr != nil {
					return "", false, holdErr
				}
				return "", false, errItemFaultHeld
			}
			h, err := l.observeTrunk(ctx, candidate.ObservedTrunk)
			if err != nil {
				return "", false, err
			}
			if h.Lost == "" {
				detail := fmt.Sprintf("step land refused %s while trunk history reports no lost tip (observed %s)", ReasonTrunkRewritten, h.Observed)
				if holdErr := l.holdItemFault(ctx, candidate, ReasonTrunkRewritten, detail); holdErr != nil {
					return "", false, holdErr
				}
				return "", false, errItemFaultHeld
			}
			return "", false, l.holdRewrite(ctx, candidate, h)
		case "trunk-worktree-uncommitted":
			return "", false, l.holdDirty(ctx, candidate, landed.ConflictPaths)
		}
	case candland.StateCandidateFinalLanded:
		if landed.Result == LandRefused && landed.Reason == LandAlreadyOnTrunk {
			return "", false, l.settleAlreadyOnTrunk(ctx, candidate)
		}
	case candland.StateCandidateEarlyConflictPending:
		l.cleanupCutWorktree(ctx, candidate.LaneID)
		branchHead := candidate.BlockConflict.DesignBranchHeadSHA
		if branchHead == "" {
			branchHead = l.headOf(ctx, candidate.LaneID)
		}
		var tip string
		if l.cfg.Root != "" {
			tip, _ = l.revParse(ctx, l.cfg.Root, l.trunkRef())
		}
		if tip == "" {
			tip = candidate.ObservedTrunk
		}
		outcome := l.handleEarlyCutConflict(ctx, Decision{ItemID: candidate.ItemID, LaneID: candidate.LaneID, ConflictID: candidate.BlockConflict.ConflictID, BlockConflict: candidate.BlockConflict}, *candidate.Request, candidate.LaneID, l.laneTarget(candidate.LaneID), branchHead, tip, landed.ConflictPaths)
		return outcome.stop, false, outcome.err
	case candland.StateCandidateFinalConflictPending:
		// A conflict is not a refusal: the trunk moved and the candidate no longer squashes
		// onto it. It is the one negative outcome the next run can resolve, so it becomes
		// one bounded fix request instead of a failing verdict.
		finishPostLand()
		releaseLandSettle()
		endConflict := timeHandoffPhase(ctx, "conflict_fix")
		defer endConflict()
		return l.conflictFix(ctx, candidate, landed, result, timing)
	case candland.StateCandidateRefused:
		l.reportf("loop: land did not take %s (%s): recording a refusal\n", candidate.ItemID, landed.Result)
		landDetail := landRefusalDetail(landed)
		if candidate.RefusalDetail == "" {
			candidate.RefusalDetail = landDetail
		} else if landDetail != "" && !strings.Contains(candidate.RefusalDetail, landDetail) {
			candidate.RefusalDetail += "; " + landDetail
		}
		if err := l.refuse(ctx, candidate, result, RefusalLand); err != nil {
			return "", false, err
		}
		return "", false, nil
	}
	if err := l.recordLandedRepairWatermarks(ctx, candidate, landed.TrunkAfter); err != nil {
		return "", false, err
	}
	if landed.TrunkAfter != "" && !strings.HasPrefix(candidate.BaseRef, "refs/heads/patch/") {
		l.actors.NoteTrunkLanding(landed.TrunkAfter)
		l.actors.SignalBugClassAudit()
		l.actors.SignalCodeAudit()
	}
	if err := l.clearSupersededPostGateConflictForCandidate(ctx, candidate, landed.TrunkAfter, true); err != nil {
		return "", false, err
	}
	if partial, err := l.settlePartialDelivery(ctx, candidate, landed.TrunkAfter); err != nil || partial {
		return "", partial, err
	}
	if err := l.withRestartCommit(ctx, func(txCtx context.Context) error {
		if err := l.recordLandingCallLanded(txCtx, judgeWriterRun(candidate), landed.TrunkAfter); err != nil {
			return err
		}
		return nil
	}); err != nil {
		return "", false, err
	}
	if err := l.deliverCommentReplies(ctx, candidate); err != nil {
		return "", false, err
	}
	if err := l.checkItemTerminal(ctx, candidate.ItemID, "landed"); err != nil {
		terminal := asItemTerminal(err)
		if terminal == nil {
			return "", false, err
		}
		// The trunk carries this run's change, but the item reached a terminal state by
		// another route while the lander ran: its state and verdicts stay as they are.
		l.mu.Lock()
		result.Landed++
		l.mu.Unlock()
		if err := l.bumpLandings(ctx); err != nil {
			l.reportf("loop: landed %s but could not record the landing count: %v\n", candidate.ItemID, err)
		}
		terminal.Landed = true
		return "", false, terminal
	}
	if candidate.Judge != nil {
		receipt := *candidate.Judge
		receipt.Options.Landed = landed.TrunkAfter
		if receipt.Options.Landed == "" {
			ref := l.trunkRef()
			if candidate.BaseRef != "" {
				ref = candidate.BaseRef
			}
			receipt.Options.Landed, err = l.revParse(ctx, l.cfg.Root, ref)
			if err != nil {
				return "", false, err
			}
		}
		candidate.Judge = &receipt
	}
	if err := l.withRestartCommit(ctx, func(txCtx context.Context) error {
		if candidate.Judge != nil {
			if err := appendJudgment(txCtx, l.cfg.Store, judgeLandedKind, "run", candidate.RunID, candidate, l.cfg.Now()); err != nil {
				return err
			}
		}
		return l.completeItem(txCtx, candidate)
	}); err != nil {
		return "", false, err
	}
	releaseLandSettle()
	if err := l.clearSupersededPostGateConflictForCandidate(ctx, candidate, landed.TrunkAfter, false); err != nil {
		return "", false, err
	}
	if IsTrunkFixer(candidate.ItemID) && l.cfg.Root != "" {
		repaired := landed.TrunkAfter
		if repaired == "" {
			repaired, _ = l.revParse(ctx, l.cfg.Root, l.trunkRef())
		}
		if repaired != "" {
			if recErr := recordTrunkRepair(ctx, l.cfg.Root, repaired, "trunk fixer "+candidate.ItemID+" landed"); recErr != nil {
				l.reportf("loop: landed %s but could not record trunk repair at %s: %v\n", candidate.ItemID, shortSHA(repaired), recErr)
			}
		}
	}
	l.recordLandedRemainingTests(ctx, candidate, landed.TrunkAfter)
	l.mu.Lock()
	result.Landed++
	l.mu.Unlock()
	// Every landing moves the trunk the rolling tier has not proved yet. The count is what
	// makes "every 8 landings" a fact rather than a hope; a write that fails here is a
	// bookkeeping failure, reported rather than read as a refused landing.
	if err := l.bumpLandings(ctx); err != nil {
		if candidate.BlockConflict != nil {
			l.reportf("loop: landed design record for %s but could not record the landing count: %v\n", candidate.ItemID, err)
		} else {
			l.reportf("loop: landed %s but could not record the landing count: %v\n", candidate.ItemID, err)
		}
	}
	if candidate.BlockConflict != nil {
		l.reportf("loop: landed design record for %s (%s)\n", candidate.ItemID, candidate.HeadSHA)
	} else {
		l.reportf("loop: landed %s (%s)\n", candidate.ItemID, candidate.HeadSHA)
	}
	if item.IsCommentItem(candidate.ItemID) {
		if err := l.settleCommentLanding(ctx, candidate, landed.TrunkAfter); err != nil {
			l.reportf("loop: comment settlement for %s: %v\n", candidate.ItemID, err)
		}
	}
	if _, err := l.completeNeedsHelpItem(ctx, candidate.ItemID, run.Record{RunID: candidate.RunID, LaneID: candidate.LaneID}); err != nil {
		l.reportf("loop: needs_help completion for %s: %v\n", candidate.ItemID, err)
	}
	if isDesignItemWithSource(candidate.Kind, candidate.IntakeSource, candidate.ItemID) {
		if err := l.consumeNeedsHelpItems(ctx, candidate.ItemID); err != nil {
			l.reportf("loop: consume needs_help for %s: %v\n", candidate.ItemID, err)
		}
	}
	if landStep.To == candland.StateCandidateEarlyLanded {
		l.cleanupCutWorktree(ctx, candidate.LaneID)
		l.recordEarlyCutGraph(ctx, candidate.ItemID, candidate.RunID, "landed", "")
	}
	l.syncPostLanding(ctx, candidate, landed.TrunkAfter, result)
	if len(candidate.RedHeavyPassed) > 0 && len(candidate.RedHeavyFixers) > 0 {
		if rerr := l.resolveFixersFromPassedCandidate(ctx, candidate, candidate.RedHeavyPassed, candidate.RedHeavyFixers); rerr != nil {
			return "", true, rerr
		}
	}
	return "", true, nil
}

func (l *Loop) priorSquashConflict(ctx context.Context, candidate Candidate, trunkSHA string) (LandOutcome, bool, error) {
	if l.cfg.Store == "" || candidate.RunID == "" || trunkSHA == "" {
		return LandOutcome{}, false, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return LandOutcome{}, false, err
	}
	defer s.Close()
	var (
		res         string
		headSHA     string
		trunkBefore string
		trunkAfter  string
		pathsRaw    string
		found       bool
	)
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		row := r.QueryRow(`
			SELECT COALESCE(json_extract(payload, '$.result'), ''),
			       COALESCE(json_extract(payload, '$.head_sha'), ''),
			       COALESCE(json_extract(payload, '$.trunk_before'), ''),
			       COALESCE(json_extract(payload, '$.trunk_after'), ''),
			       COALESCE(json_extract(payload, '$.conflict_paths'), '[]')
			FROM events
			WHERE kind = 'land.landing' AND json_extract(payload, '$.run_id') = ?
			ORDER BY seq DESC LIMIT 1`, candidate.RunID)
		if scanErr := row.Scan(&res, &headSHA, &trunkBefore, &trunkAfter, &pathsRaw); scanErr != nil {
			if errors.Is(scanErr, sql.ErrNoRows) {
				return nil
			}
			return scanErr
		}
		found = true
		return nil
	}); err != nil {
		return LandOutcome{}, false, err
	}
	if !found || res != LandSquashConflict {
		return LandOutcome{}, false, nil
	}
	if headSHA != "" && candidate.HeadSHA != "" && headSHA != candidate.HeadSHA {
		return LandOutcome{}, false, nil
	}
	conflictTrunk := trunkAfter
	if conflictTrunk == "" {
		conflictTrunk = trunkBefore
	}
	if conflictTrunk != trunkSHA {
		return LandOutcome{}, false, nil
	}
	var paths []string
	_ = json.Unmarshal([]byte(pathsRaw), &paths)
	return LandOutcome{
		Result:        LandSquashConflict,
		TrunkAfter:    conflictTrunk,
		ConflictPaths: paths,
	}, true, nil
}

// headOf reads the worker checkout, not the boundary worktree of a fork lane.
// A pin that cannot name a head is skipped rather than failing bookkeeping.
func (l *Loop) headOf(ctx context.Context, lane string) string {
	head, _ := l.headOfErr(ctx, lane)
	return head
}

func (l *Loop) headOfErr(ctx context.Context, lane string) (string, error) {
	return l.revParse(ctx, l.laneTarget(lane), "HEAD")
}

// pin keeps a root commit reachable after lane reset and garbage collection.
func (l *Loop) pin(ctx context.Context, runID, sha string) error {
	return writeRunPin(ctx, l.git, l.cfg.Root, runID, sha, false)
}

func (l *Loop) lanePinRepository(lane string) string {
	if fork := l.laneForkTarget(lane); fork != "" {
		return fork
	}
	return l.cfg.Root
}

// pinLane also handles fork lanes, whose candidates live in a separate repository.
func (l *Loop) pinLane(ctx context.Context, lane, itemID, runID, sha string) error {
	if sha == "" {
		return &runPinError{Ref: pinRef(runID), Err: fmt.Errorf("cannot pin lane %s: head SHA is empty", lane)}
	}
	repo := l.lanePinRepository(lane)
	if err := writeRunPin(ctx, l.git, repo, runID, sha, false); err != nil {
		return err
	}
	return writeItemPin(ctx, l.git, repo, itemID, sha)
}

func (l *Loop) pendingItemBase(ctx context.Context, itemID string) (string, error) {
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "", err
	}
	defer r.Close()
	var base string
	err = r.ReadTx(ctx, func(reader *store.Reader) error {
		works, err := readPending(reader)
		if err != nil {
			return err
		}
		if w := works[itemID]; w != nil {
			base = w.BaseSHA
		}
		return nil
	})
	return base, err
}

// fenceViolation checks that the candidate worktree is clean and that the candidate
// does not touch any entry in the common deny-list (config/tillr/deny-list.json).
// Items no longer carry per-item allow-lists (owner ruling 2026-11-19).
func (l *Loop) fenceViolation(ctx context.Context, candidate Candidate) (string, error) {
	return l.fenceViolationAt(ctx, candidate, "")
}

func (l *Loop) itemFencePath(lane string) (string, error) {
	return filepath.Join(l.laneDirPath(lane), ItemFenceFile), nil
}

func (l *Loop) fenceViolationAt(ctx context.Context, candidate Candidate, fencePath string) (string, error) {
	return l.changeFenceViolationAt(ctx, candidate, fencePath, false)
}

// An empty fencePath means the node has no explicit write scope.
// A blocked node with a complete obstacle offers no candidate. Check its unfinished
// paths along with its commits, rather than requiring a clean candidate worktree.
func (l *Loop) changeFenceViolationAt(ctx context.Context, candidate Candidate, fencePath string, blocked bool) (string, error) {
	detail, _, err := l.changeFenceEscapeAt(ctx, candidate, fencePath, blocked)
	return detail, err
}

// changeFenceEscapeAt is changeFenceViolationAt that also answers every changed path outside
// the scope file when, and only when, the refusal is the scope comparison itself: a dirty
// candidate, a rebasing fork checkout, a deny-list entry or a remote-sync tree answers no
// paths, so a caller can tell a piece that wrote outside its own write_scope from every
// other boundary refusal.
func (l *Loop) changeFenceEscapeAt(ctx context.Context, candidate Candidate, fencePath string, blocked bool) (string, []string, error) {
	return l.changeFenceEscape(ctx, candidate, fencePath, blocked, false)
}

func (l *Loop) changeFenceEscape(ctx context.Context, candidate Candidate, fencePath string, blocked, exactFiles bool) (string, []string, error) {
	var pending []string
	if blocked {
		var err error
		pending, err = l.uncommittedPaths(ctx, candidate.Worktree)
		if err != nil {
			return "", nil, err
		}
	} else {
		// Generated pack-mirror copies are never the worker's change: clear them before the
		// clean-worktree comparison so their drift is not refused as a scope escape.
		if _, err := boundaryPkg.ClearGeneratedMirrorDrift(ctx, candidate.Worktree, l.git); err != nil {
			return "", nil, err
		}
		status, err := l.git(ctx, candidate.Worktree, "status", "--porcelain")
		if err != nil {
			return "", nil, err
		}
		if dirty := strings.TrimSpace(status); dirty != "" {
			return fmt.Sprintf("%s: the candidate worktree is not clean, so the commit is not the change that was judged: %s",
				ScopeEscape, strings.Join(strings.Split(dirty, "\n"), "; ")), nil, nil
		}
	}
	diffBase := candidate.BaseSHA
	if candidate.BaseSHA != "" && candidate.HeadSHA != "" {
		var err error
		diffBase, err = l.fenceDiffBase(ctx, candidate)
		if err != nil {
			return "", nil, err
		}
	}
	if !blocked {
		diffCand := candidate
		diffCand.BaseSHA = diffBase
		if detail, err := l.denyListViolation(ctx, diffCand); err != nil || detail != "" {
			return detail, nil, err
		}
		if detail, err := l.toolsBinaryViolation(ctx, diffCand); err != nil || detail != "" {
			return detail, nil, err
		}
		if detail, err := l.mechanicBoundaryViolation(ctx, diffCand); err != nil || detail != "" {
			return detail, nil, err
		}
		if detail, err := l.scopeOwnsViolation(ctx, diffCand); err != nil || detail != "" {
			return detail, nil, err
		}
		if IsRemoteSyncItem(candidate.ItemID) {
			if candidate.HeadSHA == candidate.BaseSHA {
				return "", nil, nil
			}
			detail, err := l.checkRemoteSyncTree(ctx, candidate)
			return detail, nil, err
		}
	}
	if fencePath == "" || l.isMechanicCandidate(ctx, candidate) {
		return "", nil, nil
	}
	body, err := os.ReadFile(fencePath)
	if err != nil {
		return "", nil, err
	}
	fence := fenceEntries(string(body))
	if len(fence) == 0 {
		return "", nil, nil
	}
	// Disable rename detection so both the removed source and added destination
	// are checked; a rename into scope must not hide a deletion outside it.
	changed, err := l.git(ctx, candidate.Worktree, "diff", "--no-renames", "--name-only", "-z", diffBase+".."+candidate.HeadSHA)
	if err != nil {
		return "", nil, err
	}
	prefix := l.fencePrefix(ctx, candidate.Worktree)
	var escaped []string
	for _, path := range append(strings.Split(changed, "\x00"), pending...) {
		if path == "" {
			continue
		}
		// A fork checkout is a repository of its own, so its diff names paths relative
		// to that checkout. The fence is repo-relative, so the path is moved into the
		// fence's spelling before it is compared.
		scoped := path
		if prefix != "" {
			scoped = prefix + path
		}
		within := insideFence(scoped, fence)
		if exactFiles {
			within = slices.ContainsFunc(fence, func(entry string) bool {
				return scoped == entry || strings.HasSuffix(entry, "/") && strings.HasPrefix(scoped, entry)
			})
		}
		if within || slices.Contains(escaped, scoped) {
			continue
		}
		escaped = append(escaped, scoped)
	}
	if len(escaped) == 0 {
		return "", nil, nil
	}
	return fmt.Sprintf("%s: %s is outside node write_scope (the scope file is %s)",
		ScopeEscape, escaped[0], fencePath), escaped, nil
}

// scopeOwnsViolation refuses a candidate that changes a path outside the drain's [scope]
// owns and the item's shared_paths, before the gate runs. A drain with empty owns has no
// boundary to cross.
func (l *Loop) scopeOwnsViolation(ctx context.Context, candidate Candidate) (string, error) {
	owns := l.scopeOwnsSettings()
	if len(owns) == 0 {
		return "", nil
	}
	changed, err := l.git(ctx, candidate.Worktree, "diff", "--no-renames", "--name-only", "-z", candidate.BaseSHA+".."+candidate.HeadSHA)
	if err != nil {
		return "", err
	}
	shared, err := itemSharedPaths(ctx, l.cfg.Store, candidate.ItemID)
	if err != nil {
		return "", err
	}
	prefix := l.fencePrefix(ctx, candidate.Worktree)
	var escaped []string
	for _, path := range strings.Split(changed, "\x00") {
		if path == "" {
			continue
		}
		scoped := prefix + path
		if settings.MatchAnyScopePath(owns, scoped) || settings.MatchAnyScopePath(shared, scoped) || slices.Contains(escaped, scoped) {
			continue
		}
		escaped = append(escaped, scoped)
	}
	if len(escaped) == 0 {
		return "", nil
	}
	return fmt.Sprintf("%s: %s is outside the drain's [scope] owns (%s) and the item's shared_paths",
		ScopeEscape, strings.Join(escaped, ", "), strings.Join(owns, ", ")), nil
}

func (l *Loop) isMechanicCandidate(ctx context.Context, c Candidate) bool {
	if c.Seat == item.SeatMechanic || (c.Request != nil && c.Request.Seat == item.SeatMechanic) {
		return true
	}
	if c.Seat == "" && c.ItemID != "" && l.cfg.Store != "" {
		if r, err := store.OpenRead(ctx, l.cfg.Store); err == nil {
			defer r.Close()
			var seat string
			_ = r.ReadTx(ctx, func(rd *store.Reader) error {
				_ = rd.QueryRow(`SELECT COALESCE(seat, '') FROM items WHERE item_id = ?`, c.ItemID).Scan(&seat)
				return nil
			})
			return seat == item.SeatMechanic
		}
	}
	return false
}

// fenceDiffBase skips landings already in a candidate that moved onto newer trunk.
// Only advance the comparison: a later workflow node can start at an earlier
// node's unlanded commit, which must remain its base rather than counting that
// earlier node's changes. A separate fork repository keeps its own staged base.
func (l *Loop) fenceDiffBase(ctx context.Context, c Candidate) (string, error) {
	if c.BaseSHA == "" || c.HeadSHA == "" || c.BaseSHA == c.HeadSHA {
		return c.BaseSHA, nil
	}
	if same, ok := l.sharesRepository(ctx, c.Worktree); !ok || !same {
		return c.BaseSHA, nil
	}
	trunkRef := l.trunkRef()
	if !strings.HasPrefix(trunkRef, "refs/") {
		trunkRef = "refs/heads/" + trunkRef
	}
	baseOnHead, err := containsCommit(ctx, c.Worktree, c.BaseSHA, c.HeadSHA)
	if err != nil {
		return "", err
	}
	out, err := l.git(ctx, c.Worktree, "merge-base", "--all", c.HeadSHA, trunkRef)
	if err != nil {
		return "", err
	}
	shared := strings.TrimSpace(out)
	singleShared := shared != "" && !strings.Contains(shared, "\n")
	if !baseOnHead {
		if singleShared {
			return shared, nil
		}
		mbOut, mbErr := l.git(ctx, c.Worktree, "merge-base", c.BaseSHA, c.HeadSHA)
		if mbErr != nil {
			return "", mbErr
		}
		mb := strings.TrimSpace(mbOut)
		if mb == "" {
			return "", fmt.Errorf("merge-base %s %s returned empty", c.BaseSHA, c.HeadSHA)
		}
		return mb, nil
	}
	if !singleShared || shared == c.BaseSHA {
		return c.BaseSHA, nil
	}
	// If HEAD itself is already on trunk, there are no unlanded commits in the
	// candidate; never sweep trunk commits between a stale base_sha and HEAD.
	if headOnTrunk, ancErr := containsCommit(ctx, c.Worktree, c.HeadSHA, trunkRef); ancErr == nil && headOnTrunk {
		return shared, nil
	}
	if baseOnShared, ancErr := containsCommit(ctx, c.Worktree, c.BaseSHA, shared); ancErr == nil && baseOnShared {
		return shared, nil
	}
	return c.BaseSHA, nil
}

// fencePrefix is the repo-relative prefix a candidate's checkout sits under, when that
// checkout is a REPOSITORY OF ITS OWN. A fork checkout is: its diff names paths relative
// to the checkout while the fence is repo-relative, so the prefix moves one spelling into
// the other. A worktree of the main repository is not — its diff is already repo-relative —
// so it needs no prefix, and prefixing it puts every path outside a fence that names it.
//
// This function used to answer the prefix for any checkout under the repository root, on
// the stated premise that "the lane worktree is outside the repository". It is not: the
// lane worktree is `<root>/.tillr/lanes/<lane>/worktree`. On 2026-11-14 that premise
// refused every candidate in take 7 with `boundary-scope-escape` naming a path that was
// inside its fence, so the premise is now read from the repository rather than assumed
// from the path shape.
//
// A checkout whose repository cannot be read gets no prefix, which is the refusing
// direction: a fork checkout's relative path then fails the fence rather than silently
// matching it.
func (l *Loop) fencePrefix(ctx context.Context, worktree string) string {
	rel, err := filepath.Rel(l.cfg.Root, worktree)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	if same, ok := l.sharesRepository(ctx, worktree); !ok || same {
		return ""
	}
	return filepath.ToSlash(rel) + "/"
}

// sharesRepository answers whether worktree and the loop's root are checkouts of one
// repository, and whether that could be read at all. A git worktree shares its common
// directory with the repository it was added to; a clone or a fork checkout has its own.
func (l *Loop) sharesRepository(ctx context.Context, worktree string) (bool, bool) {
	mine, ok := l.commonDir(ctx, worktree)
	if !ok {
		return false, false
	}
	theirs, ok := l.commonDir(ctx, l.cfg.Root)
	if !ok {
		return false, false
	}
	return mine == theirs, true
}

// commonDir answers the absolute, symlink-resolved common directory of the repository the
// checkout at dir belongs to.
func (l *Loop) commonDir(ctx context.Context, dir string) (string, bool) {
	out, err := l.git(ctx, dir, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", false
	}
	common := strings.TrimSpace(out)
	if common == "" {
		return "", false
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	if resolved, err := filepath.EvalSymlinks(common); err == nil {
		common = resolved
	}
	return filepath.Clean(common), true
}

// fenceEntries answers the fence as the paths it names: the file's non-empty lines, in the
// order staging wrote them.
func fenceEntries(body string) []string {
	entries := []string{}
	for _, line := range strings.Split(body, "\n") {
		if entry := strings.TrimSpace(line); entry != "" {
			entries = append(entries, entry)
		}
	}
	return entries
}

// insideFence answers whether one changed path is inside the fence. An entry admits itself
// and everything under it, so a directory may be spelled with or without its trailing slash
// (the item face calls the field a list of repo-relative path prefixes, and its own fixtures
// spell directories both ways). Nothing else is admitted: a path no entry covers is a path
// the fence does not cover.
func insideFence(path string, fence []string) bool {
	return workflow.InsideFence(path, fence)
}

// abandon resets a lane after a dispatch that did not land. The lane goes back to the trunk
// so the next tick's run starts from the same place, and a non-empty head is pinned first:
// a refused, conflicted or unjudged head is evidence, and a lane reset is what would make it
// unreachable.
func (l *Loop) abandon(ctx context.Context, lane, runID, headSHA string, reasons ...string) string {
	return l.abandonFromBase(ctx, lane, runID, headSHA, "", reasons...)
}

// A hold supplies the whole-item base so clean committed work is recorded against
// the item under a preserved ref before the lane is returned to rotation.
func (l *Loop) abandonFromBase(ctx context.Context, lane, runID, headSHA, base string, reasons ...string) string {
	if l.nonLanding {
		// Plain lane files stay available for inspection; there is no Git tree to preserve or reset.
		return ""
	}
	reason := "settled without landing"
	if len(reasons) > 0 {
		reason = reasons[0]
	}
	if err := l.preserveWorkFromBase(ctx, lane, runID, base, reason); err != nil {
		return l.retainUnpreserved(ctx, lane, runID, headSHA, err)
	}
	var itemID string
	var itemEnded bool
	if runID != "" {
		var state string
		var ended bool
		var err error
		itemID, state, ended, err = l.runItemTerminalState(ctx, runID)
		if err != nil {
			return l.retainUnpreserved(ctx, lane, runID, headSHA, err)
		}
		itemEnded = ended
		if ended {
			if _, err := l.saveEndedItemWork(ctx, lane, runID, itemID, state, reason); err != nil {
				return l.retainUnpreserved(ctx, lane, runID, headSHA, err)
			}
		}
	}
	if headSHA != "" {
		if err := l.pinLane(ctx, lane, itemID, runID, headSHA); err != nil {
			return l.retainUnpreserved(ctx, lane, runID, headSHA, err)
		}
	}
	if runID != "" && !itemEnded {
		retained, err := l.retainedWorkerSession(ctx, runID)
		if err != nil {
			return l.retainUnpreserved(ctx, lane, runID, headSHA, err)
		}
		if retained != nil {
			// Item-block retirement is loop-owned preparation, not work the
			// returning worker may inherit as its own change.
			if retained.HeadSHA != "" && headSHA != "" && retained.HeadSHA != headSHA {
				if _, err := l.git(ctx, l.laneTarget(lane), "reset", "--hard", retained.HeadSHA); err != nil {
					return l.retainUnpreserved(ctx, lane, runID, headSHA, err)
				}
			}
			return ""
		}
		retain, err := l.conflictRetainsItemBranch(ctx, runID)
		if err != nil {
			return l.retainUnpreserved(ctx, lane, runID, headSHA, err)
		}
		if retain {
			return ""
		}
	}
	if err := l.resetLane(ctx, lane); err != nil {
		// The reset is not the tick's outcome: the next tick's own stage step resets the
		// lane again, and failing the loop here would end an unattended run over a lane
		// that is about to be reset anyway.
		l.reportf("loop: lane %s could not be reset: %v\n", lane, err)
	}
	return ""
}

// reportBuffer holds the operator report lines a WriteTx callback decides on. The
// callback writes none of them while its transaction is open: Report can block on a
// stalled pipe, and a blocked writer must not hold the store's write lock. The lines are
// emitted by flushReports once the transaction has committed.
type reportBuffer []string

// addf formats one report line into the buffer.
func (b *reportBuffer) addf(format string, args ...any) {
	*b = append(*b, fmt.Sprintf(format, args...))
}

// flushReports emits the buffered lines. Callers invoke it only after WriteTx returns nil,
// so an operator never reads a line for a transaction that rolled back.
func (l *Loop) flushReports(reports reportBuffer) {
	for _, line := range reports {
		l.reportf("%s", line)
	}
}

// reportf writes one line to the loop's report under the report lock, so two lanes'
// goroutines never interleave a line and a caller need not hand in a safe writer.
func (l *Loop) reportf(format string, args ...any) {
	l.reportMu.Lock()
	defer l.reportMu.Unlock()
	fmt.Fprintf(l.cfg.Report, format, args...)
}

// snapshot takes one side of a boundary bracket whose targets are the given lane worktrees.
//
// The store is deliberately not named: `run exec` writes it inside the bracket, so a store
// delta there has a legitimate cause and cannot be a stop signal (BoundarySpec.Store). The
// sibling lanes are named: the loop holds them, and one run's write into another's worktree
// is an escape, not a neighbour's work.
func (l *Loop) snapshot(ctx context.Context, targets, watched []string, opening ...*Boundary) (*Boundary, error) {
	if l.nonLanding {
		return l.snapshotPlain(ctx, targets, watched, opening...)
	}
	spec := BoundarySpec{Repo: l.cfg.Root, Targets: targets, LaneRoot: l.cfg.LaneRoot}
	// Only the lanes this tick is not dispatching are watched. A lane whose own run is in
	// flight writes in its own worktree, and a sibling bracket that watched it would convict
	// the sibling's own work as a write into it.
	//
	// A pass computes its watched set from the lanes idle when it began, and a lane refusal
	// can re-plan an item onto one of them in the same pass (stageDispatches). That lane is
	// then this bracket's own target, and a run's own worktree is never a lane it watches:
	// naming it as both is a usage error TakeBoundary refuses, which stopped the loop on
	// 2026-11-17. A later sibling start on a watched lane is the epoch check's to excuse.
	for _, lane := range watched {
		if path := l.lanePath(lane); !isTarget(targets, path) {
			spec.Lanes = append(spec.Lanes, path)
		}
	}
	// A live resize must not change the identity of an open bracket.
	if len(opening) > 0 {
		spec.SiblingDirs = opening[0].SiblingDirs
		spec.PatchRefs = opening[0].PatchRefs
		return TakeBoundary(ctx, spec)
	}
	lanes := l.lanes()
	for _, target := range targets {
		lane := laneOfWorktree(target)
		if !slices.Contains(lanes, lane) && l.lanePath(lane) == target {
			if ref := l.lanePatchRef(lane); ref != "" {
				spec.PatchRefs = append(spec.PatchRefs, ref)
			}
		}
	}
	for _, lane := range lanes {
		if !isTarget(targets, l.lanePath(lane)) {
			// Every lane this bracket does not own, dispatching or not: what a sibling's
			// run registers inside its own lane directory is the sibling's to answer for.
			spec.SiblingDirs = append(spec.SiblingDirs, l.laneDirPath(lane))
			continue
		}
		// A fork-series lane delivers through its patch branch, so the branch this
		// bracket's run may move is named beside the worktree it owns.
		if ref := l.lanePatchRef(lane); ref != "" {
			spec.PatchRefs = append(spec.PatchRefs, ref)
		}
	}
	return TakeBoundary(ctx, spec)
}

func (l *Loop) plainLaneDir(target string) string {
	base := filepath.Base(target)
	if base == WorktreeDir || base == PlainDir {
		return filepath.Dir(target)
	}
	return target
}

func (l *Loop) snapshotPlain(ctx context.Context, targets, watched []string, opening ...*Boundary) (*Boundary, error) {
	plainTargets := make([]string, 0, len(targets))
	seenTarget := map[string]bool{}
	for _, t := range targets {
		dir := l.plainLaneDir(t)
		if !seenTarget[dir] {
			seenTarget[dir] = true
			plainTargets = append(plainTargets, dir)
		}
	}
	spec := PlainBoundarySpec{
		Root:       l.cfg.Root,
		LaneRoot:   l.cfg.LaneRoot,
		Store:      l.cfg.Store,
		Targets:    plainTargets,
		WorkingDir: PlainDir,
	}
	watchedSet := map[string]bool{}
	for _, lane := range watched {
		if dir := l.laneDirPath(lane); !seenTarget[dir] {
			watchedSet[dir] = true
			spec.Lanes = append(spec.Lanes, dir)
		}
	}
	if len(opening) > 0 && opening[0] != nil && opening[0].Plain != nil {
		spec.SiblingDirs = append([]string(nil), opening[0].Plain.SiblingDirs...)
	} else {
		for _, lane := range l.lanes() {
			if dir := l.laneDirPath(lane); !seenTarget[dir] && !watchedSet[dir] {
				spec.SiblingDirs = append(spec.SiblingDirs, dir)
			}
		}
	}
	if l.cfg.Store != "" {
		var knownLanes []string
		_ = l.readStore(ctx, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT lane_id FROM lanes WHERE lane_id != '' UNION SELECT lane_id FROM runs WHERE lane_id != ''`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var lane string
				if err := rows.Scan(&lane); err != nil {
					return err
				}
				knownLanes = append(knownLanes, lane)
			}
			return rows.Err()
		})
		seenSibling := map[string]bool{}
		for _, dir := range spec.SiblingDirs {
			seenSibling[dir] = true
		}
		for _, lane := range knownLanes {
			if dir := l.laneDirPath(lane); !seenTarget[dir] && !watchedSet[dir] && !seenSibling[dir] {
				seenSibling[dir] = true
				spec.SiblingDirs = append(spec.SiblingDirs, dir)
			}
		}
	}
	plain, err := TakePlainBoundary(ctx, spec)
	if err != nil {
		return nil, err
	}
	return &Boundary{Repo: l.cfg.Root, Targets: targets, Lanes: watched, LaneRoot: l.cfg.LaneRoot, Plain: plain}, nil
}

func writePlainBoundaryFile(root, runID, name string, b *PlainBoundary) error {
	if root == "" || runID == "" || b == nil {
		return nil
	}
	dir := RunDir(root, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), append(raw, '\n'), 0o644)
}

// stopForViolations reports one run's violations — the paths in the report, the same paths
// in the loop's stop detail, which is what an operator reads at exit — and answers the stop.
func (l *Loop) stopForViolations(violations []Violation, items, lanes []string, result *LoopResult) string {
	lines := make([]string, 0, len(violations))
	for _, violation := range violations {
		lines = append(lines, violation.String())
	}
	detail := fmt.Sprintf("%d change(s) outside %s: %s", len(violations), strings.Join(lanes, ", "), strings.Join(lines, "; "))
	l.mu.Lock()
	result.Detail = detail
	result.StopItemID = strings.Join(items, ", ")
	result.StopStep = "boundary check"
	l.mu.Unlock()
	l.reportf("loop: boundary violation during %s:\n  %s\n",
		strings.Join(items, ", "), strings.Join(lines, "\n  "))
	return StopHostBoundaryViolation
}

// laneDirPath is where one lane's directory lives: <lane-root>/<lane-id>. It is the lane
// directory `run exec` writes its log into, and the directory the brief, the fence and the
// base sha sit in — the parent of the worktree, so no staged artifact can land in the diff.
func (l *Loop) laneDirPath(lane string) string { return filepath.Join(l.cfg.LaneRoot, lane) }

// lanePath is the worktree a lane's run is confined to: <lane-dir>/worktree. It is the
// boundary target, the gate's directory and the candidate's tree, and it is what `run exec`
// makes the adapter's working directory.
func (l *Loop) lanePath(lane string) string {
	return filepath.Join(l.laneDirPath(lane), WorktreeDir)
}

// laneTarget is the checkout a lane's candidate lives in: the target staging wrote when the
// item is a fork-series item, and the lane worktree otherwise. A target that is missing or
// empty is the ordinary lane, which is also what a lane staged before this file existed
// reads as.
func (l *Loop) laneTarget(lane string) string {
	if target := l.laneForkTarget(lane); target != "" {
		return target
	}
	return l.lanePath(lane)
}

// laneForkTarget is the fork checkout staging recorded for the lane's item, or "" for an
// ordinary item. A recorded target counts only when the lane's own item fence names a path
// inside it — staging rewrites every fork-series fence to `.forks/lanes/<lane>/<fork>` —
// because a lane is reused, and a lane staged before staging cleared a fork item's files
// still holds a target its current item never asked for (lane-9, 2026-11-17).
func (l *Loop) laneForkTarget(lane string) string {
	target := l.laneFile(lane, TargetFile)
	if target == "" {
		return ""
	}
	fencePath, err := l.itemFencePath(lane)
	if err != nil {
		return ""
	}
	body, err := os.ReadFile(fencePath)
	if err != nil {
		return ""
	}
	root, err := filepath.Abs(l.cfg.Root)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return ""
	}
	rel = filepath.ToSlash(rel)
	for _, entry := range fenceEntries(string(body)) {
		entry = strings.TrimSuffix(entry, "/")
		if entry == rel || strings.HasPrefix(entry, rel+"/") {
			return target
		}
	}
	return ""
}

// laneBase is the sha staging pinned for the lane's candidate: the trunk for an ordinary
// item, and the fork checkout's own HEAD for a fork-series item.
func (l *Loop) laneBase(lane string) string {
	if base := l.laneFile(lane, ItemBaseSHAFile); base != "" {
		return base
	}
	return l.laneFile(lane, BaseSHAFile)
}

// lanePatchRef is the patch branch a fork-series item's delivery moves, and empty for an
// ordinary item whose landing moves the trunk.
func (l *Loop) lanePatchRef(lane string) string {
	if l.laneForkTarget(lane) == "" {
		return ""
	}
	return l.laneFile(lane, PatchRefFile)
}

// laneFile answers one line staging wrote in the lane directory, or "" when the file is not
// there. A lane is reused, so a file left by a previous run is overwritten by the next
// stage, and staging an ordinary item removes a fork item's target and patch ref.
func (l *Loop) laneFile(lane, name string) string {
	body, err := os.ReadFile(filepath.Join(l.laneDirPath(lane), name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(body))
}

// stageLanes creates the available lane worktrees before the first tick. A branch held
// elsewhere leaves its lane out of rotation, not the whole loop; no available lane is
// still a startup refusal.
func (l *Loop) stageLanes(ctx context.Context) error {
	if err := l.recheckLanes(ctx); err != nil {
		return err
	}
	return l.stageLaneSet(ctx, l.lanes(), true)
}

func (l *Loop) stageLaneSet(ctx context.Context, lanes []string, startup bool) error {
	if err := authorizeWorktreeRoot(l.cfg.Root); err != nil {
		return err
	}
	var held []string
	var poolCount int
	for _, lane := range lanes {
		if !isPoolLaneName(lane) {
			continue
		}
		poolCount++
		path := l.lanePath(lane)
		if err := os.MkdirAll(l.laneDirPath(lane), 0o755); err != nil {
			return Externalf("creating the lane directory %s: %v", l.laneDirPath(lane), err)
		}
		// A lane directory that was deleted leaves its registration behind, and that
		// registration is what makes `worktree add` refuse the branch the lane is on — the
		// canary's second attempt died on exactly that message before a tick could run.
		// Pruning first removes only registrations whose directory is already gone.
		if err := withWorktreeRegistryLock(ctx, l.cfg.Root, func() error {
			_, err := l.git(ctx, l.cfg.Root, "worktree", "prune")
			return err
		}); err != nil {
			return err
		}
		// The branch is scoped by the lane root, so a holder is this lane's own directory
		// moved aside; the check names it instead of leaving the fallback to git's `fatal:`
		// line, exactly as the stager's does. It runs after the prune so a registration whose
		// directory is gone is cleared rather than refused.
		branch := LaneBranch(l.cfg.LaneRoot, lane)
		holder, err := branchHolder(ctx, l.cfg.Root, branch, path)
		if err != nil {
			return err
		}
		if holder != "" {
			refusal := asLaneRefusal(refuseBranchHeld(lane, l.cfg.LaneRoot, branch, holder))
			if err := l.takeLaneOutOfRotation(ctx, refusal); err != nil {
				return err
			}
			held = append(held, refusal.Msg)
			continue
		}
		if _, err := os.Stat(path); err == nil {
			// An existing path can be detached or on a different branch, so check
			// for holders before leaving it to the stager to reuse or refuse.
			continue
		}
		// Removing a holder frees its branch, not the work committed on it.
		// Startup must protect that work just as dispatch staging does, before
		// recreating a missing worktree resets the branch to trunk.
		base, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil {
			return err
		}
		stager := &LaneStager{Root: l.cfg.Root, LaneRoot: l.cfg.LaneRoot, Store: l.cfg.Store, Now: l.cfg.Now}
		if err := stager.refuseUnlandedCommit(ctx, StageSpec{LaneID: lane, BaseSHA: base}, path); err != nil {
			refusal := asLaneRefusal(err)
			if refusal == nil {
				return err
			}
			if err := l.takeLaneOutOfRotation(ctx, refusal); err != nil {
				return err
			}
			held = append(held, refusal.Msg)
			continue
		}
		if err := withWorktreeRegistryLock(ctx, l.cfg.Root, func() error {
			_, err := l.git(ctx, l.cfg.Root, "worktree", "add", "--force", "-B", branch, path, base)
			return err
		}); err != nil {
			return err
		}
	}
	if startup && poolCount > 0 && len(held) == poolCount {
		return Externalf("no lane is available at loop start: %s", strings.Join(held, "\n"))
	}
	return nil
}

// registerLanePools records startup capacity separately from Git worktree staging.
// Register unused lanes too, so views can show the configured pools before
// their first dispatch. Never replace an existing lease or its holder.
func (l *Loop) registerLanePools(ctx context.Context) error {
	return l.registerLaneSet(ctx, l.lanes())
}

func (l *Loop) registerLaneSet(ctx context.Context, lanes []string) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return Externalf("registering configured lanes in %s: %v", l.cfg.Store, err)
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, lane := range lanes {
			if err := run.EnsureLaneFree(tx, lane); err != nil {
				return err
			}
		}
		return nil
	})
}

// resetLane puts one lane's worktree back on the trunk: the branch is re-created at the
// trunk and the working tree reset to it. Untracked files are left alone — the run's own
// log lives in the lane directory, and deleting a run's evidence to tidy a lane is not a
// reset's job.
func (l *Loop) resetLane(ctx context.Context, lane string) error {
	return l.resetLaneTo(ctx, lane, l.trunkRef())
}

func (l *Loop) resetLaneTo(ctx context.Context, lane, revision string) error {
	if err := authorizeWorktreeRoot(l.cfg.Root); err != nil {
		return err
	}
	if strings.HasPrefix(lane, "desk-") {
		return withWorktreeRegistryLock(ctx, l.cfg.Root, func() error {
			return l.resetLaneToRegistryLocked(ctx, lane, revision)
		})
	}
	return l.resetLaneToRegistryLocked(ctx, lane, revision)
}

// Desk removal requires the registry lock. Other lane resets do not change the
// registry. Release callers acquire it before their SQLite writer, not within it.
func (l *Loop) resetLaneToRegistryLocked(ctx context.Context, lane, revision string) error {
	path := l.lanePath(lane)
	if strings.HasPrefix(lane, "desk-") {
		if l.laneWorktreeMissing(lane) {
			return nil
		}
		if _, err := l.git(ctx, path, "reset", "--hard", revision); err != nil {
			return err
		}
		_, err := l.git(ctx, l.cfg.Root, "worktree", "remove", "--force", path)
		return err
	}
	if !isPoolLaneName(lane) {
		if l.laneWorktreeMissing(lane) {
			return nil
		}
	}
	// A lock a killed git left refuses every write below (index_lock.go).
	if err := l.clearStaleIndexLock(ctx, lane, ""); err != nil {
		return err
	}
	// A lane left mid-rebase, mid-merge or mid-cherry-pick keeps that state through a
	// checkout, so the next rebase there refuses; the operation is aborted first.
	l.abortInProgress(ctx, path)
	// A hard reset keeps untracked files. Every caller preserves the lane's dirty work
	// (preserveWork) before it resets, so those files already have a durable copy; left
	// behind, they released a lane with a settled run's files in it (2026-11-17, lane-12).
	// The clean runs before the reset, under the ignore rules the snapshot read: a file
	// the run's own ignore edit hid from the snapshot stays ignored here, and is not
	// deleted once the reset restores the trunk's rules. Ignored files stay, except those the
	// lane's committed rules hide: a candidate's new ignore entry (node_modules/, dist/) leaves
	// them untracked on a base that lacks the entry, so they are removed after the reset.
	candidateIgnored, err := l.committedIgnoredFiles(ctx, path)
	if err != nil {
		return err
	}
	if _, err := l.git(ctx, path, "clean", "-fd"); err != nil {
		return err
	}
	if _, err := l.git(ctx, path, "checkout", "--force", "-B", LaneBranch(l.cfg.LaneRoot, lane), revision); err != nil {
		return err
	}
	if _, err := l.git(ctx, path, "reset", "--hard", revision); err != nil {
		return err
	}
	if err := l.cleanNewlyUntrackedIgnored(ctx, path, candidateIgnored); err != nil {
		return err
	}
	if isPoolLaneName(lane) {
		// Pool lanes stay registered as warm worktrees. Releasing one must not leave
		// its reusable item branch checked out, because staging that branch in a
		// different worktree would otherwise fail as lane-branch-held.
		_, err := l.git(ctx, path, "checkout", "--detach", "--force", revision)
		return err
	}
	return nil
}

// ignoreVerdictBatch bounds the paths one check-ignore call names, so a candidate's build
// output (node_modules/) cannot overflow the argument list.
const ignoreVerdictBatch = 512

// committedIgnoredFiles lists, one path per file, the untracked files that the lane's
// committed ignore rules hide. Git answers the verdict itself: check-ignore runs against a
// temporary work tree holding only the .gitignore files HEAD commits, so the rule order and
// the quoting of unusual names are git's, not parsed text. The lane's worktree is not touched.
// A file hidden only by an uncommitted ignore edit is not listed, so the reset keeps it
// (TestAbandonKeepsAFileTheRunsOwnIgnoreEditHid).
func (l *Loop) committedIgnoredFiles(ctx context.Context, dir string) (map[string]bool, error) {
	out, err := l.git(ctx, dir, "ls-files", "--others", "-z")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, name := range strings.Split(out, "\x00") {
		if name != "" {
			paths = append(paths, name)
		}
	}
	files := map[string]bool{}
	if len(paths) == 0 {
		return files, nil
	}
	rules, err := l.committedRulesDir(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(rules)
	gitDir, err := l.git(ctx, dir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	gitDir = strings.TrimSpace(gitDir)
	for start := 0; start < len(paths); start += ignoreVerdictBatch {
		batch := paths[start:min(start+ignoreVerdictBatch, len(paths))]
		// --stdin takes the paths NUL-terminated, so no name is quoted or split, and -z
		// prints each ignored path the same way.
		verdicts, err := l.checkIgnoreVerdicts(ctx, rules, strings.Join(batch, "\x00")+"\x00",
			"--git-dir="+gitDir, "--work-tree="+rules, "check-ignore", "--no-index", "-z", "--stdin")
		if err != nil {
			return nil, err
		}
		for _, name := range strings.Split(verdicts, "\x00") {
			if name != "" {
				files[name] = true
			}
		}
	}
	return files, nil
}

// checkIgnoreVerdicts runs one check-ignore in dir with stdin and answers its stdout. Git
// exits 1 when no path it was given is ignored; that is an empty answer, not a failure. It
// takes the environment and the process settings l.git applies, but not its lane checks: dir
// is a temporary directory, not a lane worktree.
func (l *Loop) checkIgnoreVerdicts(ctx context.Context, dir, stdin string, args ...string) (string, error) {
	gitBin := "git"
	if resolved, err := lookPathInEnv("git", l.cfg.ChildEnv); err == nil {
		gitBin = resolved
	}
	cmd := exec.CommandContext(ctx, gitBin, append([]string{"-C", dir}, args...)...)
	subprocenv.Git(nil, laneCeilingDir(l.cfg.LaneRoot)).WithMergeRaw(l.cfg.ChildEnv...).Apply(cmd)
	cmd.Stdin = strings.NewReader(stdin)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	addLaneCPUToContext(ctx, cmd)
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return "", nil
	}
	if err != nil {
		return "", Externalf("git %s in %s: %v: %s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// committedRulesDir writes the .gitignore files HEAD commits into a new temporary directory
// at their own paths, and answers its path. Only regular files are copied: a symlink named
// .gitignore is not a rule file (git does not read it either), so it is skipped rather than
// materialized or followed. The directory holds no other file.
func (l *Loop) committedRulesDir(ctx context.Context, dir string) (string, error) {
	tmp, err := os.MkdirTemp("", "tillr-committed-rules-")
	if err != nil {
		return "", Externalf("make committed-rules directory: %v", err)
	}
	fail := func(err error) (string, error) {
		os.RemoveAll(tmp)
		return "", err
	}
	tree, err := l.git(ctx, dir, "ls-tree", "-r", "-z", "HEAD")
	if err != nil {
		return fail(err)
	}
	for _, record := range strings.Split(tree, "\x00") {
		meta, name, ok := strings.Cut(record, "\t")
		if !ok || filepath.Base(name) != ".gitignore" {
			continue
		}
		// ls-tree prints "<mode> <type> <sha>"; only a regular blob is a rule file.
		fields := strings.Fields(meta)
		if len(fields) != 3 || fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") {
			continue
		}
		if !filepath.IsLocal(name) {
			return fail(Externalf("committed ignore file %q is not a local path", name))
		}
		body, err := l.git(ctx, dir, "cat-file", "blob", fields[2])
		if err != nil {
			return fail(err)
		}
		if err := os.MkdirAll(filepath.Join(tmp, filepath.Dir(name)), 0755); err != nil {
			return fail(Externalf("make %s in committed-rules directory: %v", filepath.Dir(name), err))
		}
		if err := os.WriteFile(filepath.Join(tmp, name), []byte(body), 0644); err != nil {
			return fail(Externalf("write committed ignore file %s: %v", name, err))
		}
	}
	return tmp, nil
}

// cleanNewlyUntrackedIgnored removes the files the committed rules hid before the reset and
// that the rules after it do not hide: a candidate's new ignore entry otherwise leaves them
// untracked on a base that lacks the entry, and the next stage refuses the lane as
// lane-holds-uncommitted-work. The listing is per file, so a file the base still ignores is
// never removed with its directory. A non-ignored untracked file is not in candidateIgnored,
// so it is left to the refusal.
func (l *Loop) cleanNewlyUntrackedIgnored(ctx context.Context, dir string, candidateIgnored map[string]bool) error {
	if len(candidateIgnored) == 0 {
		return nil
	}
	out, err := l.git(ctx, dir, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return err
	}
	for _, name := range strings.Split(out, "\x00") {
		if name == "" || !candidateIgnored[name] {
			continue
		}
		if !filepath.IsLocal(name) {
			return Externalf("refusing to clean %q outside lane worktree %s", name, dir)
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			return Externalf("removing candidate-ignored %s: %v", name, err)
		}
		pruneEmptyParents(dir, name)
	}
	return nil
}

// pruneEmptyParents removes the directories a removed file left empty, up to the worktree
// root. os.Remove refuses a directory that still holds anything, so a directory with live
// content is never touched.
func pruneEmptyParents(dir, name string) {
	for d := filepath.Dir(filepath.Join(dir, name)); d != filepath.Clean(dir); d = filepath.Dir(d) {
		if os.Remove(d) != nil {
			return
		}
	}
}

// revParse answers one revision in one checkout, trimmed.
func (l *Loop) revParse(ctx context.Context, dir, rev string) (string, error) {
	out, err := l.git(ctx, dir, "rev-parse", rev)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// freshAnswerObjectorStale proves a fresh eligible conflict-answer objector head stale on
// the trunk tip mainSHA (D-CDHR2). Check 1 is head equal to or contained in mainSHA; Check 2
// is lanepool.DonorPredatesTrunkUpdate with donorBase LastTakeInSHA, or the merge-base of
// the head and mainSHA when that is empty. Any lookup error is returned, never read as false.
func (l *Loop) freshAnswerObjectorStale(ctx context.Context, d Decision, mainSHA string) (bool, error) {
	if l.cfg.Root == "" || mainSHA == "" {
		return false, nil
	}
	head := d.BlockConflict.ObjectorHeadSHA
	if head == mainSHA {
		return true, nil
	}
	onTrunk, err := containsCommit(ctx, l.cfg.Root, head, mainSHA)
	if err != nil {
		return false, fmt.Errorf("objector head %s of %s on trunk: %w", head, d.ItemID, err)
	}
	if onTrunk {
		return true, nil
	}
	donorBase := d.BlockConflict.LastTakeInSHA
	if donorBase != "" && donorBase != mainSHA {
		onTrunk, err := containsCommit(ctx, l.cfg.Root, donorBase, mainSHA)
		if err != nil {
			return false, fmt.Errorf("objector head %s of %s has donor base %s: checking it on trunk: %w", head, d.ItemID, donorBase, err)
		}
		if !onTrunk {
			return true, nil
		}
	}
	if l.cfg.Store == "" {
		return false, nil
	}
	if donorBase == "" {
		mb, mbErr := l.git(ctx, l.cfg.Root, "merge-base", head, mainSHA)
		if mbErr != nil {
			return false, fmt.Errorf("merge-base of objector head %s of %s: %w", head, d.ItemID, mbErr)
		}
		donorBase = strings.TrimSpace(mb)
		if donorBase == "" {
			return false, fmt.Errorf("objector head %s of %s has no merge base with trunk", head, d.ItemID)
		}
	}
	var stale bool
	err = l.readStore(ctx, func(r *store.Reader) error {
		var e error
		stale, e = lanepool.DonorPredatesTrunkUpdate(ctx, r, l.cfg.Root, donorBase, head, mainSHA, d.ItemID)
		return e
	})
	if err != nil {
		return false, fmt.Errorf("objector head %s of %s predates trunk update: %w", head, d.ItemID, err)
	}
	return stale, nil
}

// git runs one git command in a directory and answers its stdout. A failure is reported
// with git's own stderr, because "a git command failed" is not a diagnostic an operator can
// act on at 3am.
//
// Inside a gathered write (writeGathered) the answer is the one gathered before the write;
// a command that changes the repository must never be issued there, because a gathered
// answer is a read.
func (l *Loop) git(ctx context.Context, dir string, args ...string) (string, error) {
	return gather(ctx, gitKey("stdout", dir, args), func(ctx context.Context) (string, error) {
		if dir == l.cfg.Root {
			if err := CheckTrunkWorktree(ctx, dir); err != nil {
				return "", err
			}
		}
		if err := requireLaneWorktreeGit(dir, l.cfg.LaneRoot, args); err != nil {
			return "", err
		}
		if err := boundaryPkg.CheckRefsTillrWrite(dir, args); err != nil {
			return "", err
		}
		if out, err, handled := boundaryPkg.RevParseFast(dir, args...); handled {
			if err != nil {
				return "", Externalf("git %s in %s: %v", strings.Join(args, " "), dir, err)
			}
			return out, nil
		}
		gitBin := "git"
		if resolved, err := lookPathInEnv("git", l.cfg.ChildEnv); err == nil {
			gitBin = resolved
		}
		var cmd *exec.Cmd
		if isGitUpdateRef(args) {
			// A ref write holds a .lock file that SIGKILL from exec.CommandContext
			// would leave stale on disk for the next loop. Refuse to start once ctx
			// is canceled, and let an already-started update-ref finish cleanly.
			if err := ctx.Err(); err != nil {
				return "", Externalf("git %s in %s: %v", strings.Join(args, " "), dir, err)
			}
			cmd = exec.Command(gitBin, append([]string{"-C", dir}, args...)...)
		} else {
			cmd = exec.CommandContext(ctx, gitBin, append([]string{"-C", dir}, args...)...)
		}
		subprocenv.Git(nil, laneCeilingDir(l.cfg.LaneRoot)).WithMergeRaw(l.cfg.ChildEnv...).Apply(cmd)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		addLaneCPUToContext(ctx, cmd)
		if err != nil {
			return "", Externalf("git %s in %s: %v: %s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr.String()))
		}
		return string(out), nil
	})
}

func gitLayoutFast(dir string) (gitDir, commonDir string, ok bool) {
	return boundaryPkg.GitLayoutFast(dir)
}

func revParseLooseFast(dir, rev string) (string, bool) {
	return boundaryPkg.RevParseLooseFast(dir, rev)
}

func isGitUpdateRef(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "-c" || arg == "-C" || arg == "--git-dir" || arg == "--work-tree" {
			i++
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}
		return arg == "update-ref"
	}
	return false
}

// countPtr answers a pointer to a copy of n, for Pass's pointer fields.
func countPtr(n int) *int { return &n }

// Rebuild from each run's latest cumulative measurement, not each terminal segment.
func (result *LoopResult) recountSpend() {
	result.StartedSpend, result.CarriedSpend = SpendTotals{}, SpendTotals{}
	result.SpendUnknownExample, result.CostUnknownExample = "", ""
	ids := make([]string, 0, len(result.spendRecords))
	for id := range result.spendRecords {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		rec := result.spendRecords[id]
		group := &result.StartedSpend
		if result.spendCarried[id] {
			group = &result.CarriedSpend
		}
		group.Add(rec)
		if rec.SpendStatus == "not-applicable" {
			continue
		}
		who := rec.RunID + " on " + rec.Backend
		if (rec.Usage == nil || rec.Usage.Tokens == nil) && result.SpendUnknownExample == "" {
			result.SpendUnknownExample = who
		}
		if (rec.Usage == nil || rec.Usage.CostUSD == nil) && result.CostUnknownExample == "" {
			result.CostUnknownExample = who
		}
	}
	result.SpendUSD = result.StartedSpend.CostUSD + result.CarriedSpend.CostUSD
	result.Tokens = result.StartedSpend.Tokens + result.CarriedSpend.Tokens
	result.SpendUnknown = result.StartedSpend.TokensUnreported + result.CarriedSpend.TokensUnreported
	result.CostUnknown = result.StartedSpend.CostUnreported + result.CarriedSpend.CostUnreported
}

func mergeSpendRecords(dst, src *LoopResult) {
	if len(src.spendRecords) == 0 {
		return
	}
	if dst.spendRecords == nil {
		dst.spendRecords = map[string]run.Record{}
	}
	if dst.spendCarried == nil {
		dst.spendCarried = map[string]bool{}
	}
	for id, rec := range src.spendRecords {
		dst.spendRecords[id] = rec
		dst.spendCarried[id] = src.spendCarried[id]
	}
	dst.recountSpend()
}

func (l *Loop) countSettledSpend(result *LoopResult, rec run.Record, origin string) {
	l.mu.Lock()
	if result.spendCarried == nil {
		result.spendCarried = map[string]bool{}
	}
	result.spendCarried[rec.RunID] = origin == "" || origin != l.sessionID
	l.mu.Unlock()
	l.countSpend(result, rec)
}

func (l *Loop) actorsActive() bool {
	return l.actors.Active.Load()
}

func (l *Loop) signalPassWake() {
	if !l.notifyEnabled() {
		return
	}
	l.actors.SignalPass()
}

func (l *Loop) signalSyncWake() {
	l.actors.SignalSync()
}

func (l *Loop) signalTrunkProofWake() {
	l.actors.SignalTrunkProof()
}

func (l *Loop) signalGCWake() {
	l.actors.SignalGC()
}

func (l *Loop) signalCIWatchWake() {
	l.actors.SignalCIWatch()
}

func (l *Loop) signalLiveRunWake() {
	l.actors.SignalLiveRun()
}

func (l *Loop) cachedTrunkRefs() *startRefs {
	c := l.actors.CachedTrunk()
	if !c.Valid {
		return nil
	}
	landRevision := ""
	if c.LandRevisionTip == c.Tip {
		landRevision = c.LandRevision
	}
	return &startRefs{
		Tip:          c.Tip,
		LandRevision: landRevision,
		Green:        c.Green,
		ReadGreen:    true,
		PurePass:     true,
		UnprovedSet:  c.UnprovedSet,
		BlockBases:   c.BlockBases,
	}
}

func (l *Loop) cachedTrunkTip() string {
	return l.actors.CachedTrunkTip()
}

func (l *Loop) cachedTrunkAndGreen() (string, string, bool) {
	return l.actors.CachedTrunkAndGreen()
}

func (l *Loop) cachedWorktreeSnapshot() *worktreebudget.Snapshot {
	return l.actors.CachedWorktreeSnapshot()
}

func (l *Loop) cachedDocPrereqs() *bgactors.DocPrereqsCache {
	return l.actors.CachedDocPrereqs()
}

func (l *Loop) cachedVantageQuestions() QuestionSource {
	if q := l.actors.CachedVantageQuestions(); q != nil {
		return q
	}
	return nil
}

// seedActorCaches runs one initial pass of trunk/worktree/quota/comment cache
// population at Loop.Run startup before entering the pure scheduling pass loop,
// so the very first scheduling pass can select assignments with zero subprocesses.
func (l *Loop) seedActorCaches(ctx context.Context, result *LoopResult) (err error) {
	ctx, span := tlog.Start(ctx, tlog.DrainStart, tlog.Info, "seed_actor_caches")
	defer func() { span.End(tlogOutcome(err)) }()
	if err := l.refreshQuotasForced(ctx); err != nil {
		return err
	}
	if !l.nonLanding {
		if err := l.runTrunkProofStep(ctx, result, true); err != nil {
			return err
		}
	} else {
		l.actors.SetCachedTrunk(bgactors.TrunkCache{Valid: true})
	}
	if err := l.runSyncStep(ctx, result, true); err != nil {
		return err
	}
	if err := l.runGCMaintenanceStep(ctx, result, nil); err != nil {
		return err
	}
	return nil
}

// runInlineHousekeeping runs the three background actors' work inline when
// background actors are disabled (the pollOnly test seam or direct passMode
// unit tests). Ended-item and idle-worktree collection runs after dispatch in
// passMode so a collection backlog never holds up ready work.
func (l *Loop) runInlineHousekeeping(ctx context.Context, result *LoopResult, generation *string) error {
	if err := l.runGCMaintenanceStep(ctx, result, generation); err != nil {
		return err
	}
	var trunkErr error
	if !l.nonLanding {
		if err := l.runTrunkProofStep(ctx, result, false); err != nil {
			// A pending restart defers new rolling runs inside runTrunkProofStep,
			// but inline passes waiting on an in-flight mechanical step still run
			// document sync before yielding to passMode's deferred gateRestart.
			if !errors.Is(err, errRestartPending) {
				return err
			}
			trunkErr = err
		}
	} else {
		l.actors.SetCachedTrunk(bgactors.TrunkCache{Valid: true})
	}
	if err := l.runSyncStep(ctx, result, false); err != nil {
		return err
	}
	return trunkErr
}

// settleActorsBeforeDrained runs one barrier cycle of the three background
// actors before an ExitWhenDrained loop exits as queue-drained, reporting
// whether any actor changed store state or started background work (such as an
// after-merge heavy proof) that requires another scheduling pass.
func (l *Loop) settleActorsBeforeDrained(ctx context.Context, result *LoopResult) (_ bool, err error) {
	ctx, span := tlog.Start(ctx, tlog.DrainCustody, tlog.Info, "settle_actors_before_drained")
	defer func() { span.End(tlogOutcome(err)) }()
	beforeSnap := l.cachedWorktreeSnapshot()
	beforeSeq, err := l.readEventHeadSeq(ctx)
	if err != nil {
		return false, err
	}
	beforeRolling := l.rollingRuns(result)

	if err := l.runGCStep(ctx, result); err != nil {
		return false, err
	}
	if worktreeSnapshotUnblockedPlanner(beforeSnap, l.cachedWorktreeSnapshot()) {
		return true, nil
	}
	if !l.nonLanding {
		if err := l.runTrunkProofStep(ctx, result, false); err != nil {
			return false, err
		}
	}
	if err := l.runSyncStep(ctx, result, false); err != nil {
		return false, err
	}
	if !l.nonLanding {
		mainSHA := l.cachedTrunkTip()
		if err := l.maybeRolling(ctx, mainSHA, true, result); err != nil {
			return false, err
		}
	}

	afterSeq, err := l.readEventHeadSeq(ctx)
	if err != nil {
		return false, err
	}
	if l.rollingRuns(result) != beforeRolling || l.heavyInFlight() || l.activeTriageCount() > 0 || l.hasSplitClosingWork() {
		return true, nil
	}
	if afterSeq != beforeSeq {
		return l.hasActionableEventsSince(ctx, beforeSeq, afterSeq)
	}
	return false, nil
}

func (l *Loop) hasActionableEventsSince(ctx context.Context, beforeSeq, afterSeq int64) (bool, error) {
	if l.cfg.Store == "" || afterSeq <= beforeSeq {
		return false, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	defer s.Close()
	actionable := false
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT kind, payload FROM events WHERE seq > ? AND seq <= ?`, beforeSeq, afterSeq)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var kind string
			var raw []byte
			if err := rows.Scan(&kind, &raw); err != nil {
				return err
			}
			switch kind {
			case laneKeptKind, examinationOwnerKind, worktreeBudgetOvershootKind:
				continue
			case candidateLaneKind:
				var cl candidateLane
				if json.Unmarshal(raw, &cl) == nil && !cl.Released {
					continue
				}
			}
			actionable = true
			return nil
		}
		return rows.Err()
	})
	return actionable, err
}

func (l *Loop) readEventHeadSeq(ctx context.Context) (int64, error) {
	if l.cfg.Store == "" {
		return 0, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return 0, err
	}
	defer s.Close()
	var head int64
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var readErr error
		head, readErr = r.EventHeadSeq()
		return readErr
	})
	return head, err
}

func (l *Loop) reportActorError(ctx context.Context, step string, err error) {
	if err == nil || errors.Is(err, errRestartPending) || stoppedByOperator(ctx, err) {
		return
	}
	if store.IsBusy(err) && ctx.Err() == nil {
		return
	}
	l.reportf("loop: background actor %s: %v\n", step, err)
}

// ensureAuthorityDirs pre-creates the shared ref and gate directories a per-run mount
// namespace bind-mounts read-only (D-LS8). A root that is not a git repository has none.
func (l *Loop) ensureAuthorityDirs(ctx context.Context) error {
	if l.nonLanding {
		return nil
	}
	out, err := l.git(ctx, l.cfg.Root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil
	}
	return boundaryPkg.EnsureAuthorityDirs(strings.TrimSpace(out))
}

func (l *Loop) checkBuildMetadata(ctx context.Context) {
	if len(os.Args) == 0 || !strings.HasSuffix(os.Args[0], ".test") || buildStampTestCheck {
		if missing := l.build.MissingMetadata(); len(missing) > 0 {
			l.recordSideDutyFailure(ctx, "build-metadata", fmt.Sprintf("build stamp missing metadata: %s", strings.Join(missing, ", ")))
		} else {
			l.clearSideDutyFailure(ctx, "build-metadata")
		}
	}
}

func (l *Loop) gatePriority(ctx context.Context, c Candidate, forceTrunkRepair, allowFast bool) GatePriority {
	pri := GatePriority{Tier: GateTierOrdinary, LastLLMTurnAt: c.LastLLMTurnAt}
	if forceTrunkRepair || IsTrunkFixer(c.ItemID) || IsRevertItem(c.ItemID) || IsDisableItem(c.ItemID) {
		pri.Tier = GateTierTrunkRepair
	} else {
		var rank string
		var express int
		var readySeq int64
		if l.cfg.Store != "" && (c.ItemID != "" || c.RunID != "") {
			_ = l.readStore(ctx, func(r *store.Reader) error {
				if c.ItemID != "" {
					_ = r.QueryRow(
						`SELECT COALESCE(rank, ''), COALESCE(express, 0) FROM items WHERE item_id = ?`,
						c.ItemID,
					).Scan(&rank, &express)
				}
				if c.RunID != "" {
					if pri.LastLLMTurnAt.IsZero() {
						pri.LastLLMTurnAt = lastLLMTurnAtFromStore(r, c.RunID)
					}
					_ = r.QueryRow(
						`SELECT COALESCE(MIN(seq), 0) FROM events WHERE object_type = 'run' AND object_id = ? AND kind IN (?, ?, ?, ?)`,
						c.RunID, candidateReadyKind, candidatePreparedKind, candidateRetirementKind, candidateCarriedKind,
					).Scan(&readySeq)
				}
				return nil
			})
		}
		pri.Rank = rank
		if readySeq > 0 {
			pri.Place = int(readySeq)
		}
		if express != 0 || isExpressLane(c.LaneID) {
			pri.Tier = GateTierExpress
		}
	}
	if pri.LastLLMTurnAt.IsZero() && c.RunID != "" && l.cfg.Root != "" {
		pri.LastLLMTurnAt = lastLLMTurnAtFromRunDir(l.cfg.Root, c.RunID)
	}
	if allowFast && pri.Tier != GateTierTrunkRepair {
		paths := c.CandidateChangedPaths
		if len(paths) == 0 && c.Worktree != "" && c.BaseSHA != "" && c.HeadSHA != "" {
			paths = candidateChangedPaths(ctx, c)
		}
		if IsFastGatePaths(paths) {
			pri.Fast = true
		}
	}
	return pri
}

func lastLLMTurnAtFromStore(r *store.Reader, runID string) time.Time {
	var raw string
	if err := r.QueryRow(
		`SELECT payload FROM events WHERE object_id = ? AND kind = 'run.finish' ORDER BY seq DESC LIMIT 1`,
		runID,
	).Scan(&raw); err == nil && raw != "" {
		var finish struct {
			Usage *struct {
				Details *struct {
					Turns []struct {
						StartedMS  *float64 `json:"started_at_ms"`
						FinishedMS *float64 `json:"finished_at_ms"`
					} `json:"turns"`
				} `json:"details"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(raw), &finish) == nil && finish.Usage != nil && finish.Usage.Details != nil {
			var maxMS float64
			for _, turn := range finish.Usage.Details.Turns {
				ts := turn.FinishedMS
				if ts == nil {
					ts = turn.StartedMS
				}
				if ts != nil && *ts > maxMS {
					maxMS = *ts
				}
			}
			if maxMS > 0 {
				return time.UnixMilli(int64(maxMS)).UTC()
			}
		}
	}
	var finishedAt, startedAt int64
	if err := r.QueryRow(
		`SELECT COALESCE(finished_at, 0), COALESCE(started_at, 0) FROM runs WHERE run_id = ?`,
		runID,
	).Scan(&finishedAt, &startedAt); err == nil {
		if finishedAt > 0 {
			return time.UnixMilli(finishedAt).UTC()
		}
		if startedAt > 0 {
			return time.UnixMilli(startedAt).UTC()
		}
	}
	return time.Time{}
}

func lastLLMTurnAtFromRunDir(root, runID string) time.Time {
	dir := RunDir(root, runID)
	var latest time.Time
	for _, name := range []string{"events.jsonl", "stdout.log"} {
		if info, err := os.Stat(filepath.Join(dir, name)); err == nil && info.ModTime().After(latest) {
			latest = info.ModTime().UTC()
		}
	}
	return latest
}

func (l *Loop) acquireGateSlot(ctx context.Context, c Candidate, allowFast bool) (GatePermit, error) {
	if l == nil || l.gateLand.GateSem == nil {
		return GatePermit{}, nil
	}
	pri := l.gatePriority(ctx, c, false, allowFast)
	if expectedWait := l.estimatedGateQueueWait(c); expectedWait >= PrePauseMinDuration && !pri.LastLLMTurnAt.IsZero() {
		var cmd []string
		if c.Request != nil {
			cmd = c.Request.Command
		}
		var sessionID string
		if c.LaneID != "" && l.cfg.LaneRoot != "" {
			if id, err := run.ReadSessionID(l.lanePath(c.LaneID)); err == nil {
				sessionID = id
			}
		}
		l.maybePrePauseCompact(ctx, PrePauseCompactRequest{
			RunID:         c.RunID,
			ItemID:        c.ItemID,
			LaneID:        c.LaneID,
			SessionID:     sessionID,
			Reason:        PrePauseReasonGateWait,
			LastLLMTurnAt: pri.LastLLMTurnAt,
			ExpectedPause: expectedWait,
			WorkDir:       c.Worktree,
			Command:       cmd,
		})
	}
	return l.gateLand.GateSem.Acquire(ctx, pri)
}

func (l *Loop) acquireAdoptedGateSlot(ctx context.Context, c Candidate, allowFast bool) GatePermit {
	if l == nil || l.gateLand.GateSem == nil {
		return GatePermit{}
	}
	return l.gateLand.GateSem.AcquireAdopted(l.gatePriority(ctx, c, false, allowFast))
}

func (l *Loop) setPreAcquiredGatePermit(runID string, permit GatePermit) {
	if l == nil || runID == "" {
		return
	}
	l.mu.Lock()
	l.gateLand.SetPreAcquiredPermit(runID, permit)
	l.mu.Unlock()
}

func (l *Loop) takePreAcquiredGatePermit(runID string) (GatePermit, bool) {
	if l == nil || runID == "" {
		return GatePermit{}, false
	}
	l.mu.Lock()
	permit, ok := l.gateLand.TakePreAcquiredPermit(runID)
	l.mu.Unlock()
	return permit, ok
}

func (l *Loop) acquireFixerGateSlot(ctx context.Context, c Candidate) (GatePermit, error) {
	if l == nil || l.gateLand.GateSem == nil {
		return GatePermit{}, nil
	}
	return l.gateLand.GateSem.Acquire(ctx, l.gatePriority(ctx, c, true, false))
}

func (l *Loop) acquireReplaySlot(ctx context.Context, c Candidate) (GatePermit, error) {
	if l == nil || l.gateLand.GateSem == nil {
		return GatePermit{}, nil
	}
	return l.gateLand.GateSem.Acquire(ctx, l.gatePriority(ctx, c, false, false))
}

func (l *Loop) runStepsGate(ctx context.Context, c Candidate) (GateOutcome, error) {
	permit, err := l.acquireGateSlot(ctx, c, true)
	if err != nil {
		return GateOutcome{}, err
	}
	defer permit.Release()
	waitMS := permit.QueueWait.Milliseconds()
	c.GateQueueWaitMS = &waitMS
	if _, isProc := l.cfg.Steps.(*ProcessSteps); !isProc {
		defer l.trackPressureActivity(&l.activity.otherGates)()
	}
	return l.cfg.Steps.Gate(ctx, c)
}

func formatStartupFaults(faults []statepartition.Fault) string {
	parts := make([]string, 0, len(faults))
	for _, f := range faults {
		item := f.ItemID
		if item == "" && len(f.ItemIDs) > 0 {
			item = strings.Join(f.ItemIDs, ",")
		}
		if item != "" {
			parts = append(parts, fmt.Sprintf("%s[%s]: %s", f.Kind, item, f.Reason))
		} else {
			parts = append(parts, fmt.Sprintf("%s: %s", f.Kind, f.Reason))
		}
	}
	return strings.Join(parts, "; ")
}
