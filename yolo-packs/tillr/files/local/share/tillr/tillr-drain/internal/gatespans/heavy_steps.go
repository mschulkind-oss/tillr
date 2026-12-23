package gatespans

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/mschulkind-oss/tillr/subprocenv"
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

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/mechanicjob"
	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-gate/gate"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/settings"
)

func heavyArtifactsDir(only string) string {
	if only == "" {
		return "th-artifacts"
	}
	return "th-artifacts-" + only
}

var heavyStepTmpSeq atomic.Uint64

func makeHeavyStepTmp(fallbackDir string) (string, func()) {
	// Built under a staging name the sweeper does not parse, locked, then renamed
	// to its th- name, so the sweeper never sees the final name without the lock.
	parent := gate.ResolveEphemeralDir(fallbackDir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", func() {}
	}
	seq := heavyStepTmpSeq.Add(1)
	stage := filepath.Join(parent, fmt.Sprintf(".stage-th-%d-%d", os.Getpid(), seq))
	dir := filepath.Join(parent, fmt.Sprintf("th-%d-%d", os.Getpid(), seq))
	if err := os.Mkdir(stage, 0o700); err != nil {
		return "", func() {}
	}
	lockFile, err := os.OpenFile(filepath.Join(stage, ".tillr-live.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		_ = os.RemoveAll(stage)
		return "", func() {}
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lockFile.Close()
		_ = os.RemoveAll(stage)
		return "", func() {}
	}
	if err := os.Rename(stage, dir); err != nil {
		_ = lockFile.Close()
		_ = os.RemoveAll(stage)
		return "", func() {}
	}
	return dir, func() {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
		removeOwnLock(lockFile, filepath.Join(dir, ".tillr-live.lock"))
	}
}

func withHeavyStepTmp(env []string, tmp string) []string {
	if tmp == "" {
		return env
	}
	for _, kv := range [][2]string{
		{"TMPDIR", tmp},
		{"GOTMPDIR", tmp},
		{"TILLR_NOTIFY_DIR", filepath.Join(tmp, "n")},
		{"NODE_DISABLE_COMPILE_CACHE", "1"},
		{HeavyStepTmpEnv, tmp},
	} {
		env = slices.DeleteFunc(env, func(entry string) bool { return strings.HasPrefix(entry, kv[0]+"=") })
		env = append(env, kv[0]+"="+kv[1])
	}
	return env
}

// HeavyStep supplies the judge used by the one asynchronous trunk runner.
type HeavyStep interface {
	JudgeHeavy(context.Context, string, string) ([]HeavyCheck, error)
}

// HeavyJudgeConfig supplies step-runner configuration for heavy proof and replay calls.
type HeavyJudgeConfig struct {
	LaneRoot             string
	SelfExe              string
	Priority             *procguard.ProcessPriority
	CheckProcessEnv      func(base []string, extra ...string) []string
	CommandArgv          func(program string) []string
	GateProgram          string
	ReplayProgram        string
	HeavyReplaySelectors *sync.Map
	LogSampleInterval    time.Duration
	// BaseEnv is the environment judged children start from; nil is this process's own.
	BaseEnv []string
}

// baseEnv is a fresh copy of the environment judged children start from.
func (cfg HeavyJudgeConfig) baseEnv() []string {
	if cfg.BaseEnv != nil {
		return append([]string(nil), cfg.BaseEnv...)
	}
	return subprocenv.FromHost().Build()
}

func (cfg HeavyJudgeConfig) env(base []string, extra ...string) []string {
	if cfg.CheckProcessEnv != nil {
		return cfg.CheckProcessEnv(base, extra...)
	}
	return append(base, extra...)
}

func (cfg HeavyJudgeConfig) argv(program string) []string {
	if cfg.CommandArgv != nil {
		return cfg.CommandArgv(program)
	}
	return strings.Fields(program)
}

func (cfg HeavyJudgeConfig) applyPriority(ctx context.Context, cmd *exec.Cmd) error {
	if cfg.Priority == nil {
		return nil
	}
	return cfg.Priority.ApplyHeavyToCmd(ctx, cmd)
}

type HeavyDeclaration struct {
	Label               string
	Command             []string
	Reads, Needs, Tools []string
	Remember            *bool
}

func HeavyCheckDeclarations(dir string) (map[string]HeavyDeclaration, error) {
	all, err := readCheckDeclarations(dir)
	if err != nil {
		return nil, err
	}
	declared := map[string]HeavyDeclaration{}
	for _, check := range all {
		if check.Scope == "tree" && check.Tier == "heavy" {
			declared[check.ID] = HeavyDeclaration{
				Label:    check.Label,
				Command:  check.Command,
				Reads:    check.Reads,
				Needs:    check.Needs,
				Tools:    check.Tools,
				Remember: check.Remember,
			}
		}
	}
	return declared, nil
}

// CheckDeclarationIDs returns the ID of every check declared in the directory's gate
// checks directory, whatever its scope or tier. A check absent from this set is retired
// or undeclared at that tree.
func CheckDeclarationIDs(dir string) (map[string]bool, error) {
	all, err := readCheckDeclarations(dir)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(all))
	for _, check := range all {
		ids[check.ID] = true
	}
	return ids, nil
}

// checkDeclaration is the subset of a gate check declaration the drain reads.
type checkDeclaration struct {
	ID, Label, Scope, Tier string
	Command                []string
	Reads, Needs, Tools    []string
	Remember               *bool
}

// readCheckDeclarations decodes every .json check declaration under the checks directory.
func readCheckDeclarations(dir string) ([]checkDeclaration, error) {
	configured, err := settings.ReadChecksDir(dir)
	if err != nil {
		return nil, err
	}
	checksDir := filepath.Join(dir, filepath.FromSlash(configured))
	entries, err := os.ReadDir(checksDir)
	if err != nil {
		return nil, err
	}
	var out []checkDeclaration
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(checksDir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var check checkDeclaration
		if err := json.Unmarshal(raw, &check); err != nil {
			return nil, err
		}
		out = append(out, check)
	}
	return out, nil
}

type fixerExtraEnvKey struct{}

// WithFixerExtraEnv attaches opaque environment variables (such as TILLR_GATE_FAIL_FAST=1
// and TILLR_GATE_PRIORITY_UNITS=...) for ProcessSteps.fixerCheck subprocesses.
func WithFixerExtraEnv(ctx context.Context, env ...string) context.Context {
	if len(env) == 0 {
		return ctx
	}
	prev := FixerExtraEnv(ctx)
	merged := make([]string, 0, len(prev)+len(env))
	merged = append(merged, prev...)
	merged = append(merged, env...)
	return context.WithValue(ctx, fixerExtraEnvKey{}, merged)
}

// FixerExtraEnv returns any extra environment variables attached by WithFixerExtraEnv.
func FixerExtraEnv(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	env, _ := ctx.Value(fixerExtraEnvKey{}).([]string)
	return env
}

// JudgeHeavy judges declaration-file heavy checks plus the legacy rolling checks
// that have not yet migrated to declarations. Attribution runs exactly one named check.
// A same-HEAD judgement already in flight for dir (whole tree or the same check) is shared,
// not re-run; heavy-tree runs are capped at one at a time (see acquireRollingGateSlot).
func JudgeHeavy(ctx context.Context, cfg HeavyJudgeConfig, dir, only string) ([]HeavyCheck, error) {
	return coalescedJudgeHeavy(ctx, cfg, dir, only)
}

// judgeHeavy is JudgeHeavy without coalescing.
func judgeHeavy(ctx context.Context, cfg HeavyJudgeConfig, dir, only string) ([]HeavyCheck, error) {
	if strings.HasPrefix(only, GoTestPrefix) {
		return JudgeHeavyGo(ctx, cfg, dir, only)
	}
	declared, err := HeavyCheckDeclarations(dir)
	if err != nil {
		return nil, drainmodel.Externalf("heavy declarations unavailable: %v", err)
	}
	if only == "" {
		ids := []string{}
		for id := range declared {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		paths, err := HeavyChangedPaths(ctx, dir)
		if err != nil {
			return nil, err
		}
		var first, rest []string
		for _, id := range ids {
			if HeavyReadsChanged(declared[id].Reads, paths) {
				first = append(first, id)
			} else {
				rest = append(rest, id)
			}
		}
		result := []HeavyCheck{}
		for _, id := range append(first, rest...) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if declared[id].Remember == nil || *declared[id].Remember {
				if check, ok := ReuseHeavyCheck(ctx, id); ok {
					result = append(result, check)
					continue
				}
			}
			checks, err := JudgeHeavy(ctx, cfg, dir, id)
			if err != nil {
				return nil, err
			}
			if len(checks) != 1 || checks[0].CheckID != id {
				return nil, drainmodel.Externalf("heavy check %s gave no verdict", id)
			}
			HeavyProgressReport(ctx, "loop: heavy %s %s in %s\n", id, checks[0].Result, (time.Duration(checks[0].DurationMS) * time.Millisecond).Round(time.Second))
			emitted := checks
			if !HeavyDisabling(ctx) && strings.HasPrefix(id, "go-test") && checks[0].Stalls < 2 &&
				drainmodel.ClassifyCheckFromContext(ctx, checkresult.Observation{Check: checks[0].CheckID, Source: checkresult.HeavyCheckWord, Word: checks[0].Result}).Outcome == checkresult.Fail {
				emitted = DeclarationGoSuiteFailures(ctx, cfg.LaneRoot, dir, id, declared[id], checks[0])
			}
			for _, check := range emitted {
				if err := SaveHeavyCheck(ctx, check); err != nil {
					return nil, err
				}
				HeavyStoreWholeStepCheck(ctx, check)
				HeavyCheckEnded(ctx, check)
				result = append(result, check)
			}
		}
		return result, nil
	}
	result := []HeavyCheck{}
	if _, exists := declared[only]; only == "" || exists {
		rev, err := HeavyGitOutput(ctx, dir, "rev-parse", "HEAD")
		if err != nil {
			return nil, err
		}
		bin := cfg.GateProgram
		if bin == "" {
			bin = "tillr-gate"
		}
		repoChecksDir, err := settings.ReadChecksDir(dir)
		if err != nil {
			return nil, drainmodel.Externalf("heavy declarations unavailable: %v", err)
		}
		logs := filepath.Join(cfg.LaneRoot, ".rolling", "logs", rev)
		args := []string{"checks", "--heavy-tree", "--base", rev, "--head", rev, "--worktree", dir, "--checks", repoChecksDir, "--logs", logs}
		if only != "" {
			args = append(args, "--only", only)
		}
		var extraEnv []string
		extraEnv = append(extraEnv, FixerExtraEnv(ctx)...)
		var checkProgressPath string
		if only != "" && HasHeavyStoreProgress(ctx) {
			rollingDir, err := filepath.Abs(filepath.Join(cfg.LaneRoot, ".rolling"))
			if err != nil {
				return nil, err
			}
			if err := os.MkdirAll(rollingDir, 0o755); err != nil {
				return nil, err
			}
			checkProgressPath = filepath.Join(rollingDir, "heavy-check-progress-"+NextHeavyLegacyNonce()+".json")
			extraEnv = append(extraEnv, "TILLR_GO_SHARDS_PROGRESS_OUT="+checkProgressPath)
		}
		isRolling := ctx.Value(HeavyOwnershipKey{}) != nil || isRollingWorktree(cfg.LaneRoot, dir)
		runCtx, releaseSlot, slotErr := acquireRollingGateSlot(ctx, cfg.LaneRoot, dir, only, rev, isRolling)
		if slotErr != nil {
			return nil, slotErr
		}
		defer releaseSlot()
		cmd := exec.CommandContext(runCtx, bin, args...)
		cmd.Dir = dir
		childEnv := cfg.env(cfg.baseEnv(), extraEnv...)
		stepFailed := false
		if stepTmp, unlockTmp := makeHeavyStepTmp(cfg.LaneRoot); stepTmp != "" {
			artDest := ""
			if logs != "" {
				artDest = filepath.Join(logs, heavyArtifactsDir(only))
			}
			defer func() {
				defer unlockTmp()
				if stepFailed && artDest != "" {
					PreserveTmpArtifacts(stepTmp, artDest, MaxHeavyArtifactsBytes)
				}
				_ = os.RemoveAll(stepTmp)
			}()
			childEnv = withHeavyStepTmp(childEnv, stepTmp)
			if artDest != "" {
				childEnv = append(childEnv, HeavyStepArtifactsEnv+"="+artDest)
			}
		}
		disabledPath := ""
		if HeavyDisabling(ctx) {
			// The trunk proof disables a failed test at once: the gate writes each failed
			// test here and answers pass when nothing else failed.
			rollingDir, err := filepath.Abs(filepath.Join(cfg.LaneRoot, ".rolling"))
			if err != nil {
				return nil, err
			}
			if err := os.MkdirAll(rollingDir, 0o755); err != nil {
				return nil, err
			}
			disabledPath = filepath.Join(rollingDir, "heavy-disabled-"+NextHeavyLegacyNonce()+".json")
			childEnv = append(childEnv, DisableFailedOutEnv+"="+disabledPath)
		}
		subprocenv.WorkerIsolated(childEnv).Apply(cmd)
		if err := cfg.applyPriority(ctx, cmd); err != nil {
			return nil, err
		}
		var stderr drainmodel.StderrTail
		cmd.Stderr = &stderr
		var stdout strings.Builder
		cmd.Stdout = &stdout
		stopProgressWatch := StartHeavyReplayProgressWatcher(runCtx, checkProgressPath, only)
		stopLogWatch := StartHeavyCheckLogProgressWatcher(runCtx, logs, only, cfg.LogSampleInterval)
		runErr := RunOwnedHeavy(runCtx, cmd, "declaration")
		stopProgressWatch()
		stopLogWatch()
		if checkProgressPath != "" {
			_ = os.Remove(checkProgressPath)
		}
		disabled := readDisabledFailures(disabledPath)
		if CleanupLost(runErr) {
			stepFailed = true
			return nil, runErr
		}
		if runCtx.Err() != nil {
			stepFailed = true
			return nil, context.Cause(runCtx)
		}
		env, err := DecodeHeavyVerdict([]byte(stdout.String()))
		if err != nil {
			stepFailed = true
			return nil, drainmodel.Externalf("heavy declaration judge gave no verdict: %v (%v): %s", err, runErr, stderr.String())
		}
		if runErr != nil {
			stepFailed = true
		}
		errTail := strings.TrimSpace(stderr.String())
		var outputReadErrs []string
		for i := range env {
			c := drainmodel.ClassifyCheckFromContext(ctx, checkresult.Observation{Check: env[i].CheckID, Source: checkresult.HeavyCheckWord, Word: env[i].Result})
			if c.Outcome != checkresult.Pass {
				stepFailed = true
			}
			meta := declared[env[i].CheckID]
			if only != "" && len(env) == 1 {
				env[i].Disabled = disabled
			}
			env[i].Reads, env[i].Needs, env[i].Tools, env[i].Remember = meta.Reads, meta.Needs, meta.Tools, meta.Remember
			if env[i].OutputReadError != "" {
				outputReadErrs = append(outputReadErrs, env[i].CheckID+": "+env[i].OutputReadError)
			}
			if env[i].Detail == "" && env[i].LogRef == "" && env[i].LogPath == "" && errTail != "" {
				c := drainmodel.ClassifyCheckFromContext(ctx, checkresult.Observation{Check: env[i].CheckID, Source: checkresult.HeavyCheckWord, Word: env[i].Result})
				if c.Outcome == checkresult.Unavailable || (c.Outcome == checkresult.Unknown && (c.Detail == checkresult.DetailError || c.Detail == checkresult.DetailStalled)) {
					env[i].Detail = errTail
				}
			}
		}
		if len(outputReadErrs) > 0 {
			HeavySideDutyReport(ctx, "watchdog-output", strings.Join(outputReadErrs, "; "))
		} else {
			HeavySideDutyReport(ctx, "watchdog-output", "")
		}
		result = append(result, env...)
		return result, nil
	}
	return nil, drainmodel.Externalf("heavy check %s is not declared", only)
}

// HeavyChangedPaths compares the commit under proof with the green pointer.
func HeavyChangedPaths(ctx context.Context, dir string) ([]string, error) {
	green, err := HeavyGreen(ctx, dir)
	if err != nil || green == "" {
		return nil, err
	}
	diff := exec.CommandContext(ctx, "git", "-C", dir, "diff", "--name-only", "--no-renames", "-z", green, "HEAD", "--")
	subprocenv.Git(nil, "").Apply(diff)
	raw, err := diff.Output()
	if err != nil {
		return nil, drainmodel.Externalf("reading the paths changed since %s: %v", green, err)
	}
	if len(raw) == 0 {
		return nil, nil
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00"), nil
}

// LegacyLogPath is where the legacy program's output for the commit checked out in dir
// goes: the proof's log directory for that commit, the same one the declaration judge
// writes to. A proof of the whole program is legacy-proof.log; a replay of one check is
// legacy-replay-<check>.log. It answers "" when the directory cannot be made.
func LegacyLogPath(ctx context.Context, laneRoot, dir, only string) string {
	rev, err := HeavyGitOutput(ctx, dir, "rev-parse", "HEAD")
	if err != nil || rev == "" {
		return ""
	}
	logs := filepath.Join(laneRoot, ".rolling", "logs", rev)
	if err := os.MkdirAll(logs, 0o755); err != nil {
		return ""
	}
	name := "legacy-proof.log"
	if only != "" {
		name = "legacy-replay-" + strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
				return r
			}
			return '_'
		}, only) + ".log"
	}
	return filepath.Join(logs, name)
}

// LegacyKeptLog answers the log path for a failing verdict, or "" when the file is
// missing or empty: a path to nothing would send the fixer to read nothing.
func LegacyKeptLog(path, verdict string) string {
	return LegacyKeptLogWithClassifier(path, verdict, nil)
}

func LegacyKeptLogWithClassifier(path, verdict string, classify func(checkresult.Observation) checkresult.Result) string {
	if classify == nil {
		classify = drainmodel.ClassifyCheck
	}
	if path == "" || classify(checkresult.Observation{Source: checkresult.HeavyCheckWord, Word: verdict}).Outcome == checkresult.Pass {
		return ""
	}
	if info, err := os.Stat(path); err != nil || info.Size() == 0 {
		return ""
	}
	return path
}

// RunHeavyDeclarationGroup runs a declaration check in its own process group.
// Declaration checks have their own process groups for CPU observation. Give the
// gate a termination signal so it cancels and reaps those groups before tree removal.
func RunHeavyDeclarationGroup(cmd *exec.Cmd) error {
	return RunHeavyDeclarationGroupStarted(cmd, nil)
}

func DecodeHeavyVerdict(raw []byte) ([]HeavyCheck, error) {
	return DecodeHeavyVerdictWithClassifier(raw, nil)
}

func DecodeHeavyVerdictWithClassifier(raw []byte, classify func(checkresult.Observation) checkresult.Result) ([]HeavyCheck, error) {
	if classify == nil {
		classify = drainmodel.ClassifyCheck
	}
	var v gate.VerdictPayload
	if _, decoded, err := gate.DecodeVerdict(raw); err == nil {
		v = decoded
	} else {
		var env struct {
			Kind    string              `json:"kind"`
			Payload gate.VerdictPayload `json:"payload"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return nil, err
		}
		if env.Kind != gate.VerdictKind {
			return nil, fmt.Errorf("expected %s with checks", gate.VerdictKind)
		}
		v = env.Payload
	}
	if v.Checks == nil {
		return nil, fmt.Errorf("expected %s with checks", gate.VerdictKind)
	}
	checks := make([]HeavyCheck, len(v.Checks))
	for i, vc := range v.Checks {
		c := &checks[i]
		*c = HeavyCheck{
			CheckID:         vc.CheckID,
			Result:          vc.Result,
			DurationMS:      vc.DurationMS,
			CPUTimeMS:       vc.CPUTimeMS,
			CPUSource:       vc.CPUSource,
			BudgetMS:        int64(vc.BudgetMS),
			OverBudgetMS:    vc.OverBudgetMS,
			Memory:          vc.Memory,
			UnboundPath:     vc.UnboundPath,
			OutputReadError: vc.OutputReadError,
			LogRef:          vc.LogRef,
		}
		classified := classify(checkresult.Observation{Check: c.CheckID, Source: checkresult.HeavyCheckWord, Word: c.Result})
		if classified.Outcome == checkresult.Fail && c.UnboundPath != "" {
			// The gate ran the command in a worktree that no longer matched the tip, so
			// the failure is not evidence about the tree. The runner stopped trusting
			// it; record that, with its reason, and file no trunk fixer.
			c.Result = checkresult.DetailError
			c.Detail = "stopped by the runner: " + c.UnboundPath + " differs from the judged tree, so the failure is not the tree's"
			classified = classify(checkresult.Observation{Check: c.CheckID, Source: checkresult.HeavyCheckWord, Word: c.Result})
		}
		if (classified.Outcome == checkresult.Fail || (classified.Outcome == checkresult.Unknown && (classified.Detail == checkresult.DetailError || classified.Detail == checkresult.DetailStalled))) && c.LogPath == "" && c.LogRef != "" {
			whole := strings.TrimSuffix(c.LogRef, ".triage.log")
			if whole != c.LogRef {
				if kept := LegacyKeptLogWithClassifier(whole+".log", c.Result, classify); kept != "" {
					c.LogPath = kept
				}
			}
			if c.LogPath == "" {
				c.LogPath = LegacyKeptLogWithClassifier(c.LogRef, c.Result, classify)
			}
		}
	}
	return checks, nil
}

// DisableFailedOutEnv names the file tillr-gate's shards runner writes each failed test to
// instead of failing the check.
const DisableFailedOutEnv = "TILLR_GO_SHARDS_DISABLE_FAILED_OUT"

// readDisabledFailures reads the tests the gate disabled in one check's run. A missing or
// unreadable file means none: the check's own verdict already stands.
func readDisabledFailures(path string) []heavy.DisabledTest {
	if path == "" {
		return nil
	}
	defer func() { _ = os.Remove(path) }()
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	// The file carries each test's whole output slice; the check keeps its head, within the
	// mechanic job's bounds, so a mass failure cannot bloat the published run.
	var out []heavy.DisabledTest
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	kept := 0
	for i := range out {
		slice := mechanicjob.Slice(out[i].Output)
		if kept+len(slice) > mechanicjob.MaxTextBytes {
			slice = ""
		}
		kept += len(slice)
		out[i].Output = slice
	}
	return out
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
