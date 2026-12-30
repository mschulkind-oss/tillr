package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-gate/gate"
	"github.com/mschulkind-oss/tillr-gate/internal/pathenv"
	"github.com/mschulkind-oss/tillr-gate/internal/storage"
	"github.com/mschulkind-oss/tillr-gate/shards"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/goflags"
	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/tlog"
)

// VerdictKind is the record kind the run face emits. Like the plan it is a stdout record
// kind, never an event: a verdict is a function of a plan and a tree, so appending it
// would claim a state transition that does not exist.
const VerdictKind = gate.VerdictKind

func init() {
	if err := event.Register(VerdictKind, "gate"); err != nil {
		panic(err)
	}
}

// Check outcomes also include unavailable: an optional declared machine ref is
// absent. It is neither a pass nor a failure, and does not block the run.
// `error` means the judge itself could not run, so the candidate was not judged.
const (
	ResultUnavailable   = gate.ResultUnavailable
	ResultDisabled      = gate.ResultDisabled
	ResultPass          = gate.ResultPass
	ResultPassInherited = gate.ResultPassInherited
	ResultInherited     = gate.ResultInherited
	ResultFail          = gate.ResultFail
	ResultSkipped       = gate.ResultSkipped
	ResultError         = gate.ResultError
	ResultStalled       = gate.ResultStalled
	ResultOverBudget    = gate.ResultOverBudget
)

// InheritedFailure records one check that failed on both the candidate and the trunk tip.
type InheritedFailure = gate.InheritedFailure

// VerdictCheck is one check's outcome as the verdict carries it.
type VerdictCheck = gate.VerdictCheck

// FastTierCapMS is the fast tier's admission cap: the sum of every fast `budget_ms` may
// not exceed it. `tools/gate/gate_budget.go` declares the same number as LimitMS,
// and TestTheTierCapIsTheAdmissionTestsLimit fails when the two disagree.
// It is only an arithmetic admission cap, never an execution deadline.
const FastTierCapMS = 9000

const TreeOverrunKeep = "keep"

// RunOptions supplies observation sources. Nil uses the real clock and CPU sampler.
type RunOptions struct {
	watchdog         *watchSources
	StallDetector    string
	measureLanding   bool
	profileCollector *slownessProfileCollector
	Context          context.Context
	ProveDisabled    []string
	disabledChecks   map[string]bool
}

// Carrying at a budget would drop a working check's judgment. Refuse it explicitly.
func treeOverrunFlag(value string) (RunOptions, error) {
	if value == TreeOverrunKeep {
		return RunOptions{}, nil
	}
	return RunOptions{}, usagef("--tree-overrun must be %q; stopping at a budget is not supported", TreeOverrunKeep)
}

const (
	executionRan    = "ran"
	executionReused = "reused"
	executionNotRun = "not-run"
)

func notRunCheck(id, result string, measure bool) VerdictCheck {
	out := VerdictCheck{CheckID: id, Result: result}
	if measure {
		out.Execution = executionNotRun
	}
	return out
}

func wallMS(started time.Time) *int64 {
	ms := time.Since(started).Milliseconds()
	return &ms
}

// VerdictPayload is the `gate.verdict` payload.
type VerdictPayload = gate.VerdictPayload

// OutsideInputReport records a check whose outside_inputs declaration prevented it from
// refusing a candidate, so callers can report or file work from its output.
type OutsideInputReport = gate.OutsideInputReport

// Run executes a plan in a worktree and returns the verdict record.
//
// The verdict is returned even when the error is non-nil: a check that could not be run
// is an outcome to record (exit 4), not a silence. The error is the exit the face answers
// with -- nil for a completed verdict, `externalf` for a check that could not be run, and
// a negative exit for a completed `fail`.
//
// Checks run serially in the plan's order. The plan's `writes` sets are what let a runner
// overlap checks that cannot collide, and this face does not overlap any: a serial run is
// the same verdict, later, and the order is the one the plan already fixed.
//
// A plan that owes an in-process check is refused before anything runs. The gate's own
// code checks have no command to execute, so a verdict from this face would omit them and
// assert a transition that did not happen; `error` is the only honest answer until a
// parity lane executes them (the next-steps ruling's A-INPROCESS).
//
// This is the plan-driven path: one command per planned check. Where the checks are the
// one gate implementation's rather than the plan's commands, the face runs the named
// program instead -- see `RunGate`.
func Run(planRecord record.Envelope, worktree, logDir string) (record.Envelope, error) {
	return RunWith(planRecord, worktree, logDir, RunOptions{})
}

// gateExecOutcome names a finished gate run for its span.
func gateExecOutcome(err error) string {
	if err != nil {
		return "error"
	}
	return "ok"
}

// RunWith is Run with the caller's options.
func RunWith(planRecord record.Envelope, worktree, logDir string, options RunOptions) (envelope record.Envelope, err error) {
	ctx := options.Context
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, span := tlog.Start(ctx, tlog.GateExec, tlog.Info, "run")
	defer func() { span.End(gateExecOutcome(err)) }()
	started := time.Now()
	if _, err := resolveStallDetector(options.StallDetector); err != nil {
		return record.Envelope{}, err
	}
	plan, root, logs, err := prepareRun(planRecord, worktree, logDir)
	if err != nil {
		return record.Envelope{}, err
	}
	tlog.Event(ctx, tlog.GateSelect, tlog.Info, "gate.select", tlog.Str("selector", "plan"), tlog.Str("policy_digest", plan.RegistryDigest), tlog.Str("target_sha", plan.TreeSHA))
	verdict := newVerdict(plan)

	if len(plan.InProcess) > 0 {
		// Nothing runs: the plan cannot be honoured, and a partial run would cost the
		// caller time for a verdict that is already `error`. Every planned check is
		// recorded as `error` -- it could not be run -- so the verdict names what it
		// owes rather than reporting an empty plan.
		for _, check := range plan.Checks {
			verdict.Checks = append(verdict.Checks, notRunCheck(check.CheckID, ResultError, options.measureLanding))
		}
		verdict.Result = ResultError
		if options.measureLanding {
			verdict.WallMS = wallMS(started)
		}
		envelope, err := encodeVerdict(verdict, planRecord)
		if err != nil {
			return record.Envelope{}, err
		}
		return envelope, externalf("the plan owes %d in-process check(s) this face cannot run (%s): "+
			"a verdict that omitted them would assert a transition that did not happen",
			len(plan.InProcess), inProcessNames(plan.InProcess))
	}

	if len(plan.Checks) == 0 {
		// Nothing to run: skip log directory creation, disabled-test config loading,
		// tree memory (git ls-tree + git status), and worker scheduling.
		if options.measureLanding {
			verdict.WallMS = wallMS(started)
		}
		envelope, err := encodeVerdict(verdict, planRecord)
		if err != nil {
			return record.Envelope{}, err
		}
		return envelope, nil
	}

	// The log directory is made only once something will write to it: a plan this face
	// refuses or that has zero checks leaves no directory behind.
	if err := os.MkdirAll(logs, 0o755); err != nil {
		return record.Envelope{}, internalf("creating the log directory %q: %v", logs, err)
	}
	disabledPath, err := readDisabledTestsPath(root)
	if err != nil {
		return record.Envelope{}, externalf("reading settings: %v", err)
	}
	disabledList, err := disabledtests.Load(filepath.Join(root, filepath.FromSlash(disabledPath)))
	if err != nil {
		return record.Envelope{}, externalf("reading disabled tests: %v", err)
	}
	proveSet := make(map[string]bool, len(options.ProveDisabled))
	for _, id := range options.ProveDisabled {
		proveSet[id] = true
	}
	options.disabledChecks = make(map[string]bool)
	for _, id := range disabledList.Checks() {
		if !proveSet[id] {
			options.disabledChecks[id] = true
		}
	}
	memory, err := prepareTreeMemory(plan, root, options.disabledChecks)
	if err != nil {
		return record.Envelope{}, externalf("preparing tree result memory: %v", err)
	}
	outcomes, memoryErrs := runPlanChecks(plan.Checks, memory, root, logs, options)
	classified := make([]checkresult.Result, 0, len(plan.Checks))
	var errorDetail, failDetail error
	var stallDetail string
	for index, check := range plan.Checks {
		outcome := outcomes[index]
		memoryErr := memoryErrs[index]
		if memoryErr != nil {
			unreadable := classifyCheck(checkresult.Observation{
				Check:  check.CheckID,
				Commit: plan.TreeSHA,
				Source: checkresult.CachedRecord,
			})
			outcome.Result = verdictWord(unreadable)
			if errorDetail == nil {
				errorDetail = fmt.Errorf("tree check %q result memory: %v", check.CheckID, memoryErr)
			}
		}
		outcome.BudgetMS = checkTargetMS(check)
		res := classifyCheck(checkresult.Observation{
			Check:  check.CheckID,
			Commit: plan.TreeSHA,
			Source: checkresult.ResultWord,
			Word:   outcome.Result,
		})
		if len(check.OutsideInputs) > 0 && res.Outcome == checkresult.Fail {
			outcome.Result = ResultUnavailable
			outcome.OutsideInputs = slices.Clone(check.OutsideInputs)
			outcome.Cause = fmt.Sprintf("outside inputs (%s): reported without failing candidate", strings.Join(check.OutsideInputs, ", "))
			verdict.OutsideInputReports = append(verdict.OutsideInputReports, OutsideInputReport{
				CheckID:       check.CheckID,
				OutsideInputs: slices.Clone(check.OutsideInputs),
				LogRef:        outcome.LogRef,
				Cause:         outcome.Cause,
			})
			res = classifyCheck(checkresult.Observation{
				Check:  check.CheckID,
				Commit: plan.TreeSHA,
				Source: checkresult.ResultWord,
				Word:   outcome.Result,
			})
		}
		verdict.Checks = append(verdict.Checks, outcome)
		classified = append(classified, res)
		switch {
		case res.Outcome == checkresult.Unknown && res.Detail == checkresult.DetailStalled:
			stallDetail = stallNote(outcome)
		case res.Outcome == checkresult.Unknown && res.Detail == checkresult.DetailError:
			if errorDetail == nil {
				if outcome.Cause != "" {
					errorDetail = fmt.Errorf("the check %q could not be run (%s); its log is %s", check.CheckID, outcome.Cause, outcome.LogRef)
				} else {
					errorDetail = fmt.Errorf("the check %q could not be run; its log is %s", check.CheckID, outcome.LogRef)
				}
			}
		case res.Outcome == checkresult.Fail:
			if failDetail == nil {
				if len(outcome.MissingNeeds) > 0 {
					var parts []string
					for _, need := range outcome.MissingNeeds {
						parts = append(parts, fmt.Sprintf("needs %s; provide with: %s", need.Need, need.Command))
					}
					failDetail = fmt.Errorf("the check %q failed (%s)", check.CheckID, strings.Join(parts, "; "))
				} else {
					failDetail = fmt.Errorf("the check %q failed; its log is %s", check.CheckID, outcome.LogRef)
				}
			}
		}
	}
	runSummary := aggregateChecks(checkresult.RunnerOrder, classified)
	for _, check := range verdict.Checks {
		exitCode := 0
		if strings.Contains(check.Result, "fail") {
			exitCode = 1
		} else if strings.Contains(check.Result, "error") {
			exitCode = 2
		}
		tlog.Event(ctx, tlog.GateShardResult, tlog.Info, "gate.shard.result", tlog.Str("shard", check.CheckID), tlog.Str("check_id", check.CheckID), tlog.Int("attempt", 1), tlog.Str("status", check.Result), tlog.Int("exit_code", exitCode), tlog.DurMS("dur_ms", time.Duration(check.DurationMS)*time.Millisecond))
	}
	verdict.Result = runSummary.Detail
	var failure error
	switch {
	case runSummary.Outcome == checkresult.Pass:
		failure = nil
	case runSummary.Outcome == checkresult.Fail:
		if failDetail == nil {
			failDetail = fmt.Errorf("plan %s failed; logs in %s", plan.PlanID, logs)
		}
		failure = &exitError{code: runSummary.ExitCode, err: failDetail}
	case runSummary.Outcome == checkresult.Unknown && runSummary.Detail == checkresult.DetailStalled:
		if stallDetail == "" {
			stallDetail = fmt.Sprintf("plan %s stalled; logs in %s", plan.PlanID, logs)
		}
		failure = &exitError{code: runSummary.ExitCode, err: fmt.Errorf("%s", stallDetail)}
	default:
		if errorDetail == nil {
			errorDetail = fmt.Errorf("plan %s could not judge; logs in %s", plan.PlanID, logs)
		}
		failure = &exitError{code: runSummary.ExitCode, err: errorDetail}
	}
	if options.measureLanding {
		verdict.WallMS = wallMS(started)
	}
	envelope, err = encodeVerdict(verdict, planRecord)
	if err != nil {
		return record.Envelope{}, err
	}
	tlog.Event(ctx, tlog.GateVerdict, tlog.Info, "gate.verdict", tlog.Str("proof_scope", "plan"), tlog.Str("outcome", verdict.Result), tlog.Str("failure_class", verdict.Result), tlog.DurMS("dur_ms", time.Since(started)))
	return envelope, failure
}

// launchOrder is the order the scheduler offers checks a worker slot. Fast gofmt
// checks lead so a formatting failure surfaces before heavy checks spend CPU. Every
// other check keeps its plan position, so the order is deterministic for one plan.
// Outcomes stay indexed by plan position; only admission changes.
func launchOrder(checks []PlanCheck) []int {
	order := make([]int, len(checks))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		return isFastFormatCheck(checks[order[a]]) && !isFastFormatCheck(checks[order[b]])
	})
	return order
}

func isFastFormatCheck(check PlanCheck) bool {
	return check.Tier == "fast" && slices.Contains(check.Tools, "gofmt")
}

func runPlanChecks(checks []PlanCheck, memory *treeMemory, root, logs string, options RunOptions) ([]VerdictCheck, []error) {
	n := len(checks)
	outcomes := make([]VerdictCheck, n)
	errs := make([]error, n)
	if n == 0 {
		return outcomes, errs
	}

	byID := make(map[string]int, n)
	for i, check := range checks {
		byID[check.CheckID] = i
	}

	// Build dependency edges so we preserve DependsOn, Exclusive, and overlapping Writes.
	deps := make([][]int, n)
	for i, check := range checks {
		for _, depID := range check.DependsOn {
			if depIdx, ok := byID[depID]; ok && depIdx != i {
				deps[i] = append(deps[i], depIdx)
			}
		}
	}

	var mu sync.Mutex
	completed := make([]bool, n)
	running := make([]bool, n)
	infraFailure := false
	// Checks launch external process trees. Keep independent checks able to
	// overlap even on one CPU, but never fan out to every core on a large host.
	limit := min(8, max(2, runtime.GOMAXPROCS(0)))
	active, doneCount := 0, 0
	cond := sync.NewCond(&mu)

	// Each heavy check can consume the full worker budget in its own
	// subprocesses. Admit only one per plan, without blocking lighter work.
	isHeavy := func(i int) bool {
		return checks[i].Tier == "heavy"
	}
	canStart := func(i int) bool {
		if completed[i] || running[i] {
			return false
		}
		for _, dep := range deps[i] {
			if !completed[dep] {
				return false
			}
		}
		for j := 0; j < n; j++ {
			if running[j] {
				if isHeavy(i) && isHeavy(j) {
					return false
				}
				if checks[i].Exclusive || checks[j].Exclusive || writesOverlap(checks[i].Writes, checks[j].Writes) {
					return false
				}
			}
		}
		return true
	}

	order := launchOrder(checks)
	var wg sync.WaitGroup
	mu.Lock()
	for doneCount < n {
		if options.Context != nil && options.Context.Err() != nil {
			for i := 0; i < n; i++ {
				if !completed[i] && !running[i] {
					outcomes[i] = notRunCheck(checks[i].CheckID, ResultError, options.measureLanding)
					errs[i] = options.Context.Err()
					completed[i] = true
					doneCount++
				}
			}
			break
		}
		if infraFailure {
			for i := 0; i < n; i++ {
				if completed[i] || running[i] {
					continue
				}
				outcomes[i] = notRunCheck(checks[i].CheckID, ResultError, options.measureLanding)
				outcomes[i].Cause = "infra-enospc: remaining checks not started after scratch exhaustion"
				completed[i] = true
				doneCount++
			}
			if active == 0 {
				break
			}
			cond.Wait()
			continue
		}
		startedAny := false
		for _, i := range order {
			if active >= limit {
				break
			}
			if !canStart(i) {
				continue
			}
			active++
			running[i] = true
			startedAny = true
			wg.Add(1)
			go func(index int, check PlanCheck) {
				defer wg.Done()
				checkOpts := options
				if options.Context != nil {
					sources := realWatchSources()
					if options.watchdog != nil {
						*sources = *options.watchdog
					}
					sources.Context = options.Context
					checkOpts.watchdog = sources
				}
				var outcome VerdictCheck
				var memoryErr error
				started := time.Now()
				if options.disabledChecks[check.CheckID] {
					outcome = notRunCheck(check.CheckID, ResultDisabled, options.measureLanding)
				} else if options.Context != nil && options.Context.Err() != nil {
					var treeSHA string
					if memory != nil {
						treeSHA = memory.tree
					}
					cancelled := classifyCheck(checkresult.Observation{
						Check:        check.CheckID,
						Commit:       treeSHA,
						Source:       checkresult.CheckCommand,
						ProcessError: true,
					})
					outcome = VerdictCheck{CheckID: check.CheckID, Result: verdictWord(cancelled)}
					memoryErr = options.Context.Err()
				} else {
					outcome, memoryErr = memory.run(check, root, logs, index, checkOpts)
				}
				if options.measureLanding {
					if outcome.Execution == "" {
						outcome.Execution = executionNotRun
					}
					if outcome.Execution != executionNotRun {
						outcome.WallMS = wallMS(started)
					}
				}
				mu.Lock()
				outcomes[index] = outcome
				errs[index] = memoryErr
				if isNoSpaceResult(outcome) {
					infraFailure = true
				}
				active--
				running[index] = false
				completed[index] = true
				doneCount++
				cond.Broadcast()
				mu.Unlock()
			}(i, checks[i])
		}
		if !startedAny && doneCount < n {
			if active == 0 {
				// No worker can complete a dependency or signal the condition.
				for i := 0; i < n; i++ {
					if !completed[i] {
						outcomes[i] = notRunCheck(checks[i].CheckID, ResultError, options.measureLanding)
						errs[i] = fmt.Errorf("check %q cannot be scheduled: unresolved dependencies with no active checks", checks[i].CheckID)
						completed[i] = true
						doneCount++
					}
				}
				break
			}
			cond.Wait()
		}
	}
	mu.Unlock()
	wg.Wait()
	return outcomes, errs
}

func writesOverlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	for _, wa := range a {
		for _, wb := range b {
			if wa == wb || strings.HasPrefix(wa, wb) || strings.HasPrefix(wb, wa) {
				return true
			}
		}
	}
	return false
}

// prepareRun is the validation both run paths share: the plan's binding fields, the
// worktree the checks run in, and the log directory, all resolved before anything runs.
// A path that refused after a check had run would have spent the caller's time for a
// verdict it could not write.
func prepareRun(planRecord record.Envelope, worktree, logDir string) (PlanPayload, string, string, error) {
	plan, err := planPayload(planRecord)
	if err != nil {
		return PlanPayload{}, "", "", err
	}
	if plan.PlanID == "" {
		return PlanPayload{}, "", "", usagef("the plan names no plan_id")
	}
	if plan.BaseSHA == "" || plan.TreeSHA == "" {
		return PlanPayload{}, "", "", usagef("the plan names no base_sha or no tree_sha: a verdict is bound to the tree it examined")
	}
	info, err := os.Stat(worktree)
	if err != nil || !info.IsDir() {
		return PlanPayload{}, "", "", usagef("the worktree %q is not a directory", worktree)
	}
	root, err := filepath.Abs(worktree)
	if err != nil {
		return PlanPayload{}, "", "", internalf("resolving the worktree %q: %v", worktree, err)
	}
	logs, err := filepath.Abs(logDir)
	if err != nil {
		return PlanPayload{}, "", "", internalf("resolving the log directory %q: %v", logDir, err)
	}
	return plan, root, logs, nil
}

// newVerdict is the verdict a run starts from: the plan's binding fields, a result a run
// then moves off `pass`, and room for one check per planned step.
func newVerdict(plan PlanPayload) VerdictPayload {
	return VerdictPayload{
		VerdictID:      verdictID(plan.PlanID, plan.TreeSHA),
		PlanID:         plan.PlanID,
		RegistryDigest: plan.RegistryDigest,
		BaseSHA:        plan.BaseSHA,
		TreeSHA:        plan.TreeSHA,
		Result:         ResultPass,
		Checks:         make([]VerdictCheck, 0, len(plan.Checks)),
	}
}

// runCheck runs one planned check in the worktree and answers its outcome.
//
// A check that cannot be started -- no command, a `needs` path that is not there, a
// binary that is not on the path -- is `error`, never `fail`: the candidate was not
// judged, and reading that as a red would isolate a candidate for a missing tool.
func runCheck(check PlanCheck, root, logDir string, index int) VerdictCheck {
	return runCheckWithOptions(check, root, logDir, index, RunOptions{}, nil)
}

func runCheckWithOptions(check PlanCheck, root, logDir string, index int, options RunOptions, priorFail *storedResult) VerdictCheck {
	notStarted := classifyCheck(checkresult.Observation{
		Check:        check.CheckID,
		Source:       checkresult.CheckCommand,
		ProcessError: true,
	})
	outcome := notRunCheck(check.CheckID, verdictWord(notStarted), options.measureLanding)
	if len(check.Command) == 0 {
		return outcome
	}
	for _, need := range check.Needs {
		if strings.HasPrefix(need, "ref:") {
			continue // resolved before execution and result lookup
		}
		if _, err := os.Stat(need); err != nil {
			return outcome
		}
	}
	if check.Tier == "heavy" && !storage.HasScratchHeadroom(checkTmpParent()) {
		outcome.Result = ResultError
		outcome.Cause = enospcCause + ": preflight found insufficient free bytes or inodes"
		return outcome
	}
	logFile, logPath, err := openCheckLog(logDir, index, check.CheckID, priorFail)
	if err != nil {
		return outcome
	}
	defer logFile.Close()
	outcome.LogRef = logPath

	if check.Tier == "fast" && check.BudgetMS <= 0 && check.CPUBudgetMS <= 0 {
		fmt.Fprintln(logFile, "fast check requires a positive budget_ms; no verdict")
		return outcome
	}
	sources := sourcesFor(options.watchdog)
	env, stripped := checkEnvWithStripped(check)
	if tool := commandStrippedTool(check.Command, stripped); tool != "" {
		cause := toolNotDeclaredCause(tool)
		fmt.Fprintf(logFile, "check %q %s\n", check.CheckID, cause)
		outcome.Cause = cause
		return outcome
	}
	cmd := sources.Command(check.Command)
	cmd.Dir = root
	cmd.Env = env
	if options.Context != nil {
		cmd.Env = append(cmd.Env, tlog.EnvForChild(options.Context)...)
	}
	tmp, unlockTmp := makeCheckTmp()
	var tmpMade os.FileInfo
	if tmp != "" {
		tmpMade, _ = os.Lstat(tmp)
	}
	defer func() {
		defer unlockTmp()
		if tmp == "" || checkTmpLost(tmp, tmpMade) != "" {
			// A TMPDIR that was removed or replaced during the run is not the gate's to
			// remove: whatever now sits at the path is not the directory the gate made.
			return
		}
		if logDir != "" && logPath != "" {
			c := classifyCheck(checkresult.Observation{Check: check.CheckID, Source: checkresult.ResultWord, Word: outcome.Result})
			if c.Outcome != checkresult.Pass {
				destDir := strings.TrimSuffix(logPath, filepath.Ext(logPath)) + "-artifacts"
				preserveCheckTmpArtifacts(tmp, destDir, maxCheckArtifactsBytes)
			}
		}
		_ = os.RemoveAll(tmp)
	}()
	if tmp != "" {
		_ = os.MkdirAll(filepath.Join(tmp, "n"), 0o700)
		cmd.Env = withCheckTmp(cmd.Env, check, tmp)
	}
	var evidencePath string
	if options.measureLanding && check.CheckID == "go-build" {
		// The optional sidecar is private to this execution, never a cache input.
		cmd.Env = slices.DeleteFunc(cmd.Env, func(entry string) bool {
			return strings.HasPrefix(entry, goBuildEvidenceEnv+"=")
		})
		if evidencePath = goBuildEvidencePath(logDir); evidencePath != "" {
			defer os.Remove(evidencePath)
			cmd.Env = append(cmd.Env, goBuildEvidenceEnv+"="+evidencePath)
		}
	}
	var affectedPath string
	if options.measureLanding && check.CheckID == "go-affected" {
		cmd.Env = slices.DeleteFunc(cmd.Env, func(entry string) bool {
			return strings.HasPrefix(entry, goAffectedEvidenceEnv+"=")
		})
		if affectedPath = goBuildEvidencePath(logDir); affectedPath != "" {
			defer os.Remove(affectedPath)
			cmd.Env = append(cmd.Env, goAffectedEvidenceEnv+"="+affectedPath)
		}
	}
	var checkProfilePath string
	if options.profileCollector != nil {
		cmd.Env = slices.DeleteFunc(cmd.Env, func(entry string) bool {
			return strings.HasPrefix(entry, checkProfileEnv+"=")
		})
		if checkProfilePath = goBuildEvidencePath(logDir); checkProfilePath != "" {
			defer os.Remove(checkProfilePath)
			cmd.Env = append(cmd.Env, checkProfileEnv+"="+checkProfilePath)
		}
	}
	var killPID atomic.Int64
	noSpaceOutput := newNoSpaceWriter(logFile, func() {
		if pid := killPID.Load(); pid > 0 {
			_ = procgroup.Signal(int(pid), syscall.SIGKILL)
		}
	})
	cmd.Stdout = noSpaceOutput
	cmd.Stderr = noSpaceOutput
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Output goes through a writer, so exec copies it on goroutines that only end at EOF.
	// A background child that inherited the pipe would hold the check open after its
	// command exited; WaitDelay bounds that wait so the group is ended below.
	cmd.WaitDelay = checkOutputWaitDelay
	if err := inheritHeavyOwnership(cmd); err != nil {
		fmt.Fprintln(logFile, err)
		return outcome
	}
	started := sources.Now()
	outcome.StartUnixNano = started.UnixNano()
	var cpu io.Closer
	if sources.Sample == nil {
		sources.Sample, cpu, err = startAccountedCommand(cmd, options.StallDetector)
	} else {
		err = cmd.Start()
	}
	if cpu != nil {
		defer cpu.Close()
	}
	if err != nil {
		if tool := missingStrippedToolFromError(err, stripped); tool != "" {
			cause := toolNotDeclaredCause(tool)
			fmt.Fprintf(logFile, "check %q %s: %v\n", check.CheckID, cause, err)
			outcome.Cause = cause
			return outcome
		}
		fmt.Fprintf(logFile, "check %q could not start: %v\n", check.CheckID, err)
		return outcome
	}
	if cmd.Process != nil {
		killPID.Store(int64(cmd.Process.Pid))
		applyGateSubprocessPriority(cmd.Process.Pid)
		if noSpaceOutput.Found() {
			_ = procgroup.Signal(cmd.Process.Pid, syscall.SIGKILL)
		}
	}
	if options.measureLanding {
		outcome.Execution = executionRan
		appendCheckTiming(logDir, check.CheckID, started.UnixMilli(), nil)
	}
	if timeout := checkTimeout(check); timeout > 0 && sources.Timeout <= 0 {
		sources.Timeout = timeout
	}
	waitErr, state := watchCommand(cmd, logFile, sources)
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		// The command itself exited successfully; only its orphaned children held the output.
		waitErr = nil
	}
	if cleanupErr := endCheckGroup(cmd.Process.Pid); cleanupErr != nil {
		fmt.Fprintf(logFile, "check process group cleanup failed: %v\n", cleanupErr)
		waitErr = cleanupErr
	}
	if tmp != "" {
		if why := checkTmpLost(tmp, tmpMade); why != "" {
			fmt.Fprintf(logFile, "check %q: its private TMPDIR %s was %s during the run by an external actor; "+
				"this is an external deletion, not a gate leak, so the check cannot be judged\n", check.CheckID, tmp, why)
			outcome.Result = ResultError
			outcome.Cause = fmt.Sprintf("private TMPDIR %s of check %q was %s during the run (external deletion)", tmp, check.CheckID, why)
			return outcome
		}
	}
	ended := sources.Now()
	outcome.EndUnixNano = ended.UnixNano()
	outcome.DurationMS = ended.Sub(started).Milliseconds()
	outcome.CPUTimeMS = state.Previous.CPUTimeMS
	outcome.CPUSource = state.Previous.CPUSource
	if rusageMS := rusageCPUTimeMS(cmd.ProcessState); rusageMS > outcome.CPUTimeMS {
		outcome.CPUTimeMS = rusageMS
		if outcome.CPUSource == "" {
			outcome.CPUSource = "rusage"
		}
	}
	outcome.LastOutputLine = state.Previous.LastLine
	outcome.OutputReadError = state.OutputReadError
	outcome.SilentSamples = state.SilentSamples
	outcome.WatchdogUnavailable = state.Unavailable
	if evidencePath != "" {
		outcome.GoBuild = readGoBuildEvidence(evidencePath)
	}
	if affectedPath != "" {
		outcome.GoAffected = readGoAffectedEvidence(affectedPath)
	}
	if checkProfilePath != "" {
		if cp, ok := readCheckProfileSidecar(checkProfilePath); ok {
			options.profileCollector.Set(check.CheckID, cp)
		}
	}
	var exitCodePtr *int
	processErr := false
	if waitErr == nil {
		zero := 0
		exitCodePtr = &zero
	} else {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitVal := exitErr.ExitCode()
			exitCodePtr = &exitVal
		} else {
			processErr = true
		}
	}
	obs := checkresult.Observation{
		Check:         check.CheckID,
		Source:        checkresult.CheckCommand,
		ExitCode:      exitCodePtr,
		ProcessError:  processErr,
		SilentSamples: state.SilentSamples,
	}
	noSpaceOutput.Flush()
	if noSpaceOutput.Found() {
		obs.ExitCode = nil
		obs.ProcessError = true
		outcome.Cause = enospcCause
		fmt.Fprintf(logFile, "check %q stopped after infrastructure error: %s\n", check.CheckID, enospcCause)
	} else if state.TimedOut {
		obs.ExitCode = nil
		obs.ProcessError = true
		processErr = true
		outcome.Cause = fmt.Sprintf("timed out after %d ms (timeout_ms=%d)", outcome.DurationMS, sources.Timeout.Milliseconds())
	} else if check.Tier == "live" && !processErr && exitCodePtr != nil {
		unavailableCode := check.UnavailableExitCode
		if unavailableCode == 0 {
			unavailableCode = defaultUnavailableExitCode
		}
		if *exitCodePtr == unavailableCode {
			obs.ExitCode = nil
			obs.ProcessError = true
			outcome.Cause = fmt.Sprintf("live environment %q unavailable (exit %d)", check.Environment, *exitCodePtr)
		}
	}
	classified := classifyCheck(obs)
	outcome.Result = verdictWord(classified)
	if state.Unavailable != "" && classified.Outcome == checkresult.Pass {
		// A check nobody could watch is not a pass: it ran unwatched, so a stall would have
		// gone unseen. Say why in the log, and finish as an error.
		fmt.Fprintf(logFile, "check %q finished as error: it exited 0 but could not be watched: %s\n",
			check.CheckID, state.Unavailable)
		outcome.Result = ResultError
	}
	if options.measureLanding {
		var waitSignaled bool
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				waitSignaled = true
			}
		}
		watchdogStalled := classified.Outcome == checkresult.Unknown && classified.Detail == checkresult.DetailStalled
		if !processErr && (!waitSignaled || watchdogStalled) {
			fin := max(started.UnixMilli(), ended.UnixMilli())
			appendCheckTiming(logDir, check.CheckID, started.UnixMilli(), &fin)
		}
	}
	if waitErr != nil && len(stripped) > 0 && classified.Detail != checkresult.DetailStalled {
		if logBytes, readErr := os.ReadFile(logPath); readErr == nil {
			if tool := missingStrippedToolFromOutput(string(logBytes), stripped); tool != "" {
				cause := toolNotDeclaredCause(tool)
				fmt.Fprintf(logFile, "check %q %s\n", check.CheckID, cause)
				outcome.Result = ResultError
				outcome.Cause = cause
			}
		}
	}
	if classified.Outcome == checkresult.Unknown && classified.Detail == checkresult.DetailStalled {
		fmt.Fprintln(logFile, stallNote(outcome))
	} else if processErr || outcome.Cause != "" {
		return outcome
	}
	outcome.BudgetMS = checkTargetMS(check)
	if outcome.BudgetMS > 0 && outcome.CPUTimeMS > int64(outcome.BudgetMS) {
		outcome.OverBudgetMS = outcome.CPUTimeMS - int64(outcome.BudgetMS)
		fmt.Fprintf(logFile, "check %q used %d ms CPU (wall %d ms), over its budget_ms %d by %d ms; its verdict (%s) stands, "+
			"and the overrun is a defect against the check's declared cost\n",
			check.CheckID, outcome.CPUTimeMS, outcome.DurationMS, outcome.BudgetMS, outcome.OverBudgetMS, outcome.Result)
	}
	return outcome
}

const (
	fastWallTimeoutFloor       = 15 * time.Minute
	fastWallTimeoutCPUMultiple = 3
)

// checkOutputWaitDelay bounds how long a finished check's output may stay open
// because of background children before the check's process group is ended.
const checkOutputWaitDelay = 5 * time.Second

// checkTimeout returns the hard wall-clock cap for this execution. Fast checks do
// not declare timeout_ms: their CPU budget remains the reporting target, while a
// generous derived cap bounds a check whose CPU accounting keeps it apparently
// making progress without the command ever completing.
func checkTimeout(check PlanCheck) time.Duration {
	if check.TimeoutMS > 0 {
		return time.Duration(check.TimeoutMS) * time.Millisecond
	}
	budgetMS := check.CPUBudgetMS
	if budgetMS <= 0 {
		budgetMS = check.BudgetMS
	}
	if check.Tier != "fast" || budgetMS <= 0 {
		return 0
	}
	budget := time.Duration(budgetMS) * time.Millisecond
	if budget > time.Duration(1<<63-1)/fastWallTimeoutCPUMultiple {
		return time.Duration(1<<63 - 1)
	}
	wall := budget * fastWallTimeoutCPUMultiple
	if wall < fastWallTimeoutFloor {
		return fastWallTimeoutFloor
	}
	return wall
}

// checkTargetMS returns the reported CPU budget target for a check.
// An explicit cpu_budget_ms or budget_ms is a soft target; timeout_ms (> 0) is a liveness/progress-aware deadline.
func checkTargetMS(check PlanCheck) int {
	if check.CPUBudgetMS > 0 {
		return check.CPUBudgetMS
	}
	if check.BudgetMS > 0 {
		return check.BudgetMS
	}
	// Heavy/live declarations without budget_ms report timeout_ms as their budget target.
	if check.Tier != "fast" && check.TimeoutMS > 0 {
		return check.TimeoutMS
	}
	return check.BudgetMS
}

func rusageCPUTimeMS(ps *os.ProcessState) int64 {
	if ps == nil {
		return 0
	}
	total := ps.UserTime() + ps.SystemTime()
	if total <= 0 {
		return 0
	}
	return total.Milliseconds()
}

// budgetNotes are the lines a face prints for every fast check that ran past its budget,
// so a slow check is visible on the gate's own output and not only inside its log: a tree
// check that was stopped and carried, and a check that ran long and still answered.
func budgetNotes(verdict VerdictPayload) []string {
	var notes []string
	for _, check := range verdict.Checks {
		if check.WatchdogUnavailable != "" {
			notes = append(notes, check.CheckID+": "+check.WatchdogUnavailable)
		}
		if check.Result == ResultInherited {
			if check.OverBudgetMS > 0 {
				notes = append(notes, fmt.Sprintf("%s: used %d ms CPU (wall %d ms), %d ms over its budget_ms; its verdict (%s) stands",
					check.CheckID, check.CPUTimeMS, check.DurationMS, check.OverBudgetMS, check.Result))
			}
			continue
		}
		res := classifyCheck(checkresult.Observation{
			Check:  check.CheckID,
			Commit: verdict.TreeSHA,
			Source: checkresult.BudgetNote,
			Word:   check.Result,
		})
		switch {
		case res.Outcome == checkresult.Unknown && res.Detail == checkresult.DetailStalled:
			notes = append(notes, stallNote(check))
		case res.Outcome == checkresult.Unknown && res.Detail == checkresult.DetailOverBudget:
			notes = append(notes, fmt.Sprintf("%s: over-budget after %d ms; stopped, judgment deferred to the heavy tier",
				check.CheckID, check.DurationMS))
		case check.OverBudgetMS > 0:
			notes = append(notes, fmt.Sprintf("%s: used %d ms CPU (wall %d ms), %d ms over its budget_ms; its verdict (%s) stands",
				check.CheckID, check.CPUTimeMS, check.DurationMS, check.OverBudgetMS, check.Result))
		}
	}
	return notes
}

// privateCheckEnv names invocation state, not check inputs. A command that
// starts its own gate must not inherit the parent's timing or output paths.
func privateCheckEnv(name string) bool {
	switch name {
	case "TILLR_ORDINARY_GATE_TIMING", "TILLR_FAST_TREE_TIMING", "TILLR_GATE_SPANS_OUT", "TILLR_FAST_VERDICT_OUT", gateProfileOutEnv, checkProfileEnv:
		return true
	}
	return false
}

// isLiveCredentialEnv reports whether an environment variable carries a live credential
// that must be stripped from non-live gate checks (D-UD3).
func isLiveCredentialEnv(name string) bool {
	upper := strings.ToUpper(strings.TrimSpace(name))
	if upper == "" {
		return false
	}
	switch {
	case strings.HasPrefix(upper, "AWS_ACCESS_KEY_ID"),
		strings.HasPrefix(upper, "AWS_SECRET_ACCESS_KEY"),
		strings.HasPrefix(upper, "AWS_SESSION_TOKEN"),
		strings.HasPrefix(upper, "AWS_BEARER_TOKEN_BEDROCK"),
		upper == "AWS_SHARED_CREDENTIALS_FILE",
		upper == "AWS_PROFILE",
		upper == "GITHUB_TOKEN",
		upper == "GH_TOKEN",
		upper == "NPM_TOKEN",
		strings.HasPrefix(upper, "COPILOT_"),
		strings.Contains(upper, "_API_KEY"),
		strings.Contains(upper, "_SECRET"),
		strings.Contains(upper, "_TOKEN"):
		return true
	default:
		return false
	}
}

// strippedTools are executables removed from PATH unless declared under "tools".
var strippedTools = []string{"uvx"}

func toolNotDeclaredCause(tool string) string {
	return fmt.Sprintf("tool not declared: %q was stripped from PATH; add %q to \"tools\" in its check file", tool, tool)
}

func commandStrippedTool(command, stripped []string) string {
	if len(command) == 0 || len(stripped) == 0 {
		return ""
	}
	exe := command[0]
	if exe == "env" || filepath.Base(exe) == "env" {
		for _, arg := range command[1:] {
			if arg == "--" {
				continue
			}
			if strings.HasPrefix(arg, "-") || strings.Contains(arg, "=") {
				continue
			}
			exe = arg
			break
		}
	}
	if strings.ContainsRune(exe, os.PathSeparator) || strings.ContainsRune(exe, '/') {
		return ""
	}
	if slices.Contains(stripped, exe) {
		return exe
	}
	return ""
}

func missingStrippedToolFromError(err error, stripped []string) string {
	if err == nil || len(stripped) == 0 {
		return ""
	}
	if !errors.Is(err, exec.ErrNotFound) && !os.IsNotExist(err) && !lineReportsMissingExecutable(err.Error()) {
		return ""
	}
	for _, tool := range stripped {
		if lineNamesToken(err.Error(), tool) {
			return tool
		}
	}
	return ""
}

func missingStrippedToolFromOutput(output string, stripped []string) string {
	for _, line := range strings.Split(output, "\n") {
		if !lineReportsMissingExecutable(line) {
			continue
		}
		for _, tool := range stripped {
			if lineNamesToken(line, tool) {
				return tool
			}
		}
	}
	return ""
}

func lineReportsMissingExecutable(line string) bool {
	lower := strings.ToLower(line)
	return strings.Contains(lower, "no such file or directory") ||
		strings.Contains(lower, "not found") ||
		strings.Contains(lower, "cannot find the file") ||
		strings.Contains(lower, "enoent")
}

func lineNamesToken(line, token string) bool {
	if token == "" {
		return false
	}
	start := 0
	for {
		idx := strings.Index(line[start:], token)
		if idx < 0 {
			return false
		}
		pos := start + idx
		beforeOK := pos == 0 || !isTokenChar(line[pos-1])
		afterPos := pos + len(token)
		afterOK := afterPos == len(line) || !isTokenChar(line[afterPos])
		if beforeOK && afterOK {
			return true
		}
		start = pos + len(token)
	}
}

func isTokenChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

// checkEnv is the environment a check runs with: this process's, minus private
// variables and the names the plan drops, plus the non-private names it sets.
func checkEnv(check PlanCheck) []string {
	env, _ := checkEnvWithStripped(check)
	return env
}

// hintEnvFor routes the fail-fast and priority-unit hints to the checks they name. It
// returns the inherited names the check must not see, and the one unit file the check
// receives ("" for none). With TILLR_GATE_HINT_CHECKS unset, the hints pass through as
// before. Once it is set, the shared unit file is dropped because it does not say whose
// IDs it holds; a check the filter does not name also loses fail-fast.
func hintEnvFor(checkID string, environ []string) ([]string, string) {
	drop := []string{shards.HintChecksEnv, shards.PriorityUnitsByCheckEnv}
	filter, set := lookupEnvIn(environ, shards.HintChecksEnv)
	if !set {
		return drop, ""
	}
	var ids []string
	for _, id := range strings.Split(filter, ",") {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	drop = append(drop, shards.PriorityUnitsEnv)
	if !slices.Contains(ids, checkID) {
		return append(drop, shards.FailFastEnv), ""
	}
	mapPath, _ := lookupEnvIn(environ, shards.PriorityUnitsByCheckEnv)
	return drop, hintUnitsFor(mapPath, checkID)
}

// lookupEnvIn returns the value of name in an environment slice of NAME=value entries.
func lookupEnvIn(environ []string, name string) (string, bool) {
	for _, entry := range environ {
		if key, value, ok := strings.Cut(entry, "="); ok && key == name {
			return value, true
		}
	}
	return "", false
}

// hintUnitsFor reads the JSON map at mapPath and returns the unit file for checkID. An
// unset, unreadable or malformed map, or one with no entry for the check, yields "".
func hintUnitsFor(mapPath, checkID string) string {
	raw, err := os.ReadFile(strings.TrimSpace(mapPath))
	if err != nil {
		return ""
	}
	var units map[string]string
	if json.Unmarshal(raw, &units) != nil {
		return ""
	}
	return strings.TrimSpace(units[checkID])
}

func checkEnvWithStripped(check PlanCheck) ([]string, []string) {
	return checkEnvFrom(check, os.Environ())
}

// checkEnvFrom is checkEnvWithStripped over an explicit process environment.
func checkEnvFrom(check PlanCheck, environ []string) ([]string, []string) {
	dropped := make(map[string]bool, len(check.Drop)+1)
	dropped["TILLR_SQLITE_TRACE"] = true
	for _, name := range check.Drop {
		dropped[name] = true
	}
	hintDrop, unitsPath := hintEnvFor(check.CheckID, environ)
	for _, name := range hintDrop {
		dropped[name] = true
	}
	env := make([]string, 0, len(environ)+len(check.Env))
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		if dropped[name] || privateCheckEnv(name) {
			continue
		}
		if check.Tier != "live" && isLiveCredentialEnv(name) {
			continue
		}
		if _, overridden := check.Env[name]; overridden {
			continue
		}
		env = append(env, entry)
	}
	names := make([]string, 0, len(check.Env))
	for name := range check.Env {
		if !privateCheckEnv(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		env = append(env, name+"="+check.Env[name])
	}
	if unitsPath != "" {
		env = append(env, shards.PriorityUnitsEnv+"="+unitsPath)
	}
	var stripped []string
	envMap := shards.EnvSliceToMap(env)
	if strings.TrimSpace(envMap["GOCACHE"]) == "" {
		// Pin the shared build cache explicitly so every check in every gate
		// worktree resolves the same directory, not a per-HOME default.
		pinned := shards.SharedCacheDir(envMap)
		setEnvEntry(&env, "GOCACHE", pinned)
		envMap["GOCACHE"] = pinned
	}
	origGoFlags, hadGoFlags := envMap["GOFLAGS"]
	goflags.EnsureTrimpathMap(envMap)
	if updated, ok := envMap["GOFLAGS"]; ok && (!hadGoFlags || updated != origGoFlags) {
		setEnvEntry(&env, "GOFLAGS", updated)
	}
	if pathVal, ok := envMap["PATH"]; ok {
		currentPath := pathVal
		for _, tool := range strippedTools {
			if slices.Contains(check.Tools, tool) {
				continue
			}
			nextPath := pathenv.StripExecutableFromPath(currentPath, tool, shards.SharedCacheDir(envMap), envMap["YOLO_DURABLE_DIR"], envMap["TMPDIR"], os.TempDir())
			if nextPath != currentPath {
				stripped = append(stripped, tool)
				currentPath = nextPath
			}
		}
		if currentPath != pathVal {
			envMap["PATH"] = currentPath
			setEnvEntry(&env, "PATH", currentPath)
		}
	}
	bypassed := shards.BypassGitShimEnv(envMap, shards.SharedCacheDir(envMap), envMap["YOLO_DURABLE_DIR"], envMap["TMPDIR"], os.TempDir())
	if pathVal, ok := bypassed["PATH"]; ok && pathVal != envMap["PATH"] {
		setEnvEntry(&env, "PATH", pathVal)
	}
	if bypassVal, ok := bypassed["YOLO_BYPASS_SHIMS"]; ok && bypassVal != envMap["YOLO_BYPASS_SHIMS"] {
		setEnvEntry(&env, "YOLO_BYPASS_SHIMS", bypassVal)
	}
	return env, stripped
}

func setEnvEntry(env *[]string, key, value string) {
	prefix := key + "="
	for i, entry := range *env {
		if strings.HasPrefix(entry, prefix) {
			(*env)[i] = prefix + value
			return
		}
	}
	*env = append(*env, prefix+value)
}

const maxCheckArtifactsBytes int64 = 16 << 20

// preserveCheckTmpArtifacts copies bounded diagnostic logs and artifacts from a
// failing check's private /tmp directory onto disk before /tmp/tc-* teardown.
func preserveCheckTmpArtifacts(srcDir, destDir string, budget int64) int64 {
	if srcDir == "" || destDir == "" || budget <= 0 {
		return 0
	}
	type candidate struct {
		path string
		rel  string
		size int64
	}
	var candidates []candidate
	_ = filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, relErr := filepath.Rel(srcDir, path)
		if relErr != nil || rel == "." {
			return nil
		}
		if d.IsDir() {
			base := d.Name()
			if rel == "n" || strings.HasPrefix(base, "go-build") || strings.HasPrefix(base, ".go-link-cache-") || base == ".git" || base == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if rel == ".tillr-live.lock" || rel == ".lock" {
			return nil
		}
		switch strings.ToLower(filepath.Ext(d.Name())) {
		case ".test", ".a", ".o", ".so", ".dylib", ".exe":
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		candidates = append(candidates, candidate{path: path, rel: rel, size: info.Size()})
		return nil
	})
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].size != candidates[j].size {
			return candidates[i].size < candidates[j].size
		}
		return candidates[i].rel < candidates[j].rel
	})
	remaining := budget
	for _, c := range candidates {
		if remaining <= 0 {
			break
		}
		src, openErr := os.Open(c.path)
		if openErr != nil {
			continue
		}
		var hdr [4]byte
		n, _ := io.ReadFull(src, hdr[:])
		if n == 4 && string(hdr[:]) == "\x7fELF" {
			_ = src.Close()
			continue
		}
		if _, seekErr := src.Seek(0, io.SeekStart); seekErr != nil {
			_ = src.Close()
			continue
		}
		target := filepath.Join(destDir, c.rel)
		if mkErr := os.MkdirAll(filepath.Dir(target), 0o755); mkErr != nil {
			_ = src.Close()
			continue
		}
		dst, createErr := os.Create(target)
		if createErr != nil {
			_ = src.Close()
			continue
		}
		written, copyErr := io.Copy(dst, io.LimitReader(src, remaining))
		_ = dst.Close()
		_ = src.Close()
		if copyErr != nil && written == 0 {
			_ = os.Remove(target)
			continue
		}
		remaining -= written
	}
	return budget - remaining
}

var checkTmpSeq atomic.Uint64
var runGoTmpSeq atomic.Uint64

// makeRunGoTmpDir creates an isolated per-run GOTMPDIR inside the gate's scratch dir
// (preferring TILLR_RUN_TMPDIR, then the configured scratch dir from storage.ScratchDir
// (TILLR_SCRATCH_DIR, then [storage] scratch_dir), then fallbackDir, then
// storage.ResolveEphemeralDir(YOLO_DURABLE_DIR)) so concurrent gate runs never contend
// on shared /tmp. The returned cleanup removes the directory on exit.
func makeRunGoTmpDir(fallbackDir string) (string, func()) {
	parent := resolveRunGoTmpParent(fallbackDir)
	if parent == "" {
		return "", func() {}
	}
	dir := filepath.Join(parent, fmt.Sprintf("gotmp-%d-%d", os.Getpid(), runGoTmpSeq.Add(1)))
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", func() {}
	}
	return dir, func() {
		_ = os.RemoveAll(dir)
	}
}

func resolveRunGoTmpParent(fallbackDir string) string {
	for _, candidate := range []string{
		strings.TrimSpace(os.Getenv("TILLR_RUN_TMPDIR")),
		storage.ScratchDir(),
		strings.TrimSpace(fallbackDir),
		storage.ResolveEphemeralDir(strings.TrimSpace(os.Getenv("YOLO_DURABLE_DIR"))),
	} {
		if candidate == "" {
			continue
		}
		abs, err := filepath.Abs(candidate)
		if err != nil {
			continue
		}
		if info, err := os.Stat(abs); err == nil && info.IsDir() {
			return abs
		}
	}
	return ""
}

func withEnvVar(env []string, key, value string) []string {
	prefix := key + "="
	env = slices.DeleteFunc(env, func(entry string) bool {
		return strings.HasPrefix(entry, prefix)
	})
	return append(env, prefix+value)
}

func checkTmpParent() string {
	if runTmp := strings.TrimSpace(os.Getenv("TILLR_RUN_TMPDIR")); runTmp != "" {
		if abs, err := filepath.Abs(runTmp); err == nil {
			if info, err := os.Stat(abs); err == nil && info.IsDir() {
				return abs
			}
		}
	}
	return storage.ResolveEphemeralDir(strings.TrimSpace(os.Getenv("YOLO_DURABLE_DIR")))
}

// checkTmpLost says how a check's private TMPDIR was lost during the run: "removed"
// when nothing is at the path any more, "replaced" when something other than the
// directory made (made is its identity from before the run) is there now, and ""
// while it is still that directory.
func checkTmpLost(tmp string, made os.FileInfo) string {
	if made == nil {
		return "removed"
	}
	info, err := os.Lstat(tmp)
	if err != nil {
		return "removed"
	}
	if !info.IsDir() || !os.SameFile(info, made) {
		return "replaced"
	}
	return ""
}

// makeCheckTmp creates the private tc-<pid>-<seq> directory one check gets as
// TMPDIR and GOTMPDIR; it returns "" when it cannot be made. When
// TILLR_RUN_TMPDIR is set to an existing directory, the directory is created
// inside it so outer-host tmp sweepers do not mistake an inner-namespace PID
// for a dead host process. Otherwise it follows the ephemeral storage policy.
//
// The directory is built under a staging name the sweeper does not parse, locked,
// and only then renamed to its tc- name, so the sweeper never sees the final name
// without the lock held.
func makeCheckTmp() (string, func()) {
	parent := checkTmpParent()
	seq := checkTmpSeq.Add(1)
	return makeLockedTmpDir(parent, fmt.Sprintf("tc-%d-%d", os.Getpid(), seq), fmt.Sprintf(".stage-tc-%d-%d", os.Getpid(), seq))
}

// makeLockedTmpDir makes parent/final with its .tillr-live.lock held. It builds the
// directory as parent/stage first and renames it into place once locked. It returns
// "" when it cannot be made.
func makeLockedTmpDir(parent, final, stage string) (string, func()) {
	stagePath := filepath.Join(parent, stage)
	if err := os.Mkdir(stagePath, 0o700); err != nil {
		return "", func() {}
	}
	lockFile, err := os.OpenFile(filepath.Join(stagePath, ".tillr-live.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		_ = os.RemoveAll(stagePath)
		return "", func() {}
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lockFile.Close()
		_ = os.RemoveAll(stagePath)
		return "", func() {}
	}
	dir := filepath.Join(parent, final)
	if err := os.Rename(stagePath, dir); err != nil {
		_ = lockFile.Close()
		_ = os.RemoveAll(stagePath)
		return "", func() {}
	}
	return dir, func() {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
		removeOwnLock(lockFile, filepath.Join(dir, ".tillr-live.lock"))
	}
}

// withCheckTmp points TMPDIR and GOTMPDIR at tmp, TILLR_NOTIFY_DIR at tmp/n
// (the notify relay's socket and lock directory, removed with tmp) and turns
// off Node's compile cache, leaving any name the check sets explicitly alone.
func withCheckTmp(env []string, check PlanCheck, tmp string) []string {
	for _, kv := range [][2]string{{"TMPDIR", tmp}, {"GOTMPDIR", tmp}, {"TILLR_NOTIFY_DIR", filepath.Join(tmp, "n")}, {"NODE_DISABLE_COMPILE_CACHE", "1"}} {
		if _, set := check.Env[kv[0]]; set {
			continue
		}
		env = slices.DeleteFunc(env, func(entry string) bool { return strings.HasPrefix(entry, kv[0]+"=") })
		env = append(env, kv[0]+"="+kv[1])
	}
	return env
}

var checkTimingMu sync.Mutex

func appendCheckTiming(logDir, checkID string, startedAtMS int64, finishedAtMS *int64) {
	if logDir == "" || checkID == "" || startedAtMS <= 0 {
		return
	}
	payload := struct {
		CheckID      string `json:"check_id"`
		StartedAtMS  int64  `json:"started_at_ms"`
		FinishedAtMS *int64 `json:"finished_at_ms,omitempty"`
	}{CheckID: checkID, StartedAtMS: startedAtMS, FinishedAtMS: finishedAtMS}
	line, err := json.Marshal(payload)
	if err != nil {
		return
	}
	line = append(line, '\n')
	checkTimingMu.Lock()
	defer checkTimingMu.Unlock()
	f, err := os.OpenFile(filepath.Join(logDir, "gate.checks.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o666)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(line)
}

// openCheckLog opens the file a check writes its output to. On a first run it is
// logName(index, checkID); on a rerun after a recorded failure it takes the first
// unused attempt suffix so the failing record's log_ref keeps its own output.
func openCheckLog(logDir string, index int, checkID string, priorFail *storedResult) (*os.File, string, error) {
	base := logName(index, checkID)
	if priorFail == nil {
		logPath := filepath.Join(logDir, base)
		logFile, err := os.OpenFile(logPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
		if !errors.Is(err, os.ErrExist) {
			return logFile, logPath, err
		}
	}
	stem := strings.TrimSuffix(base, ".log")
	for attempt := 2; ; attempt++ {
		logPath := filepath.Join(logDir, fmt.Sprintf("%s.attempt-%d.log", stem, attempt))
		if priorFail != nil && priorFail.LogRef != "" && filepath.Clean(logPath) == filepath.Clean(priorFail.LogRef) {
			continue
		}
		logFile, err := os.OpenFile(logPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return logFile, logPath, err
	}
}

// logName is one check's log file name: its plan index and its id, so the logs sort in
// plan order and a check id that carries a slash cannot escape the log directory.
func logName(index int, checkID string) string {
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '.', r == '-', r == '_':
			return r
		default:
			return '_'
		}
	}, checkID)
	return fmt.Sprintf("%02d-%s.log", index, safe)
}

// verdictID is the verdict's identity: a hash of the plan it ran and the tree it
// examined, so two runs of one plan against one tree are one verdict and a replayed
// verdict is recognisable. It is derived rather than counted, which is what lets a
// caller name the log directory before the run starts.
func verdictID(planID, treeSHA string) string {
	sum := sha256.Sum256([]byte(planID + "\x00" + treeSHA))
	return hex.EncodeToString(sum[:])
}

// inProcessNames names the owed in-process checks for the diagnostic.
func inProcessNames(owed []PlanInProcess) string {
	names := make([]string, 0, len(owed))
	for _, check := range owed {
		names = append(names, check.CheckID)
	}
	return strings.Join(names, ", ")
}

// decodePlan reads a `gate.plan` record and returns it, refusing a record of another
// kind before its payload is read.
func decodePlan(raw []byte) (record.Envelope, error) {
	envelope, err := record.Decode(raw)
	if err != nil {
		return record.Envelope{}, usagef("the input is not a tillr record: %v", err)
	}
	if envelope.Kind != PlanKind {
		return record.Envelope{}, usagef("the input is a %q record, not a gate.plan", envelope.Kind)
	}
	if _, err := planPayload(envelope); err != nil {
		return record.Envelope{}, err
	}
	return envelope, nil
}

// encodeVerdictRecord writes the verdict record as the bytes the face emits.
func encodeVerdictRecord(envelope record.Envelope) ([]byte, error) {
	raw, err := record.Encode(envelope)
	if err != nil {
		return nil, internalf("encoding the verdict record: %v", err)
	}
	return append(raw, '\n'), nil
}

// planPayload decodes a plan record's payload.
func planPayload(envelope record.Envelope) (PlanPayload, error) {
	var plan PlanPayload
	if err := json.Unmarshal(envelope.Payload, &plan); err != nil {
		return PlanPayload{}, usagef("decoding the gate.plan payload: %v", err)
	}
	return plan, nil
}

// encodeVerdict writes the verdict record as the bytes the face emits. The plan's subject
// and correlation id are carried through, so a verdict stays attached to the candidate
// and the pipeline run the plan belonged to.
func encodeVerdict(verdict VerdictPayload, plan record.Envelope) (record.Envelope, error) {
	raw, err := json.Marshal(verdict)
	if err != nil {
		return record.Envelope{}, internalf("encoding the verdict payload: %v", err)
	}
	envelope := record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          VerdictKind,
		ID:            verdict.VerdictID,
		Producer:      record.Producer{System: record.System, Utility: "gate", Version: Version},
		CreatedAt:     time.Now().UTC(),
		Subject:       plan.Subject,
		CorrelationID: plan.CorrelationID,
		Payload:       raw,
	}
	return envelope, nil
}

// removeOwnLock unlinks the lock file at path only while the path still names the
// inode held through lockFile. A directory replaced mid-run may carry a lock of its
// own at the same path; that file is not ours to remove.
func removeOwnLock(lockFile *os.File, path string) {
	held, err := lockFile.Stat()
	if err != nil {
		return
	}
	if at, err := os.Lstat(path); err == nil && os.SameFile(held, at) {
		_ = os.Remove(path)
	}
}
