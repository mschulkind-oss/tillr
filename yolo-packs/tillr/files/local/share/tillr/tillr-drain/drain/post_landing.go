package drain

// Architecture and invariants: docs/reference/tillr-restart.md

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/auditsched"
	"github.com/mschulkind-oss/tillr-drain/internal/ciwatch"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/dutysched"
	"github.com/mschulkind-oss/tillr-drain/internal/liverun"
	"github.com/mschulkind-oss/tillr-drain/internal/originwatch"
	"github.com/mschulkind-oss/tillr-drain/internal/readfacetiming"
	"github.com/mschulkind-oss/tillr-drain/internal/rollargs"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/shimbypass"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/loops"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
	toml "github.com/pelletier/go-toml/v2"
)

const (
	postLandingKind            = "drain.post-landing-action"
	rollPendingKind            = "drain.roll-pending"
	OriginWatchExitedKind      = "drain.origin-watch-exited"
	OriginWatchLineSkippedKind = "drain.origin-watch-line-skipped"
	OriginFetchFailedKind      = "drain.origin-fetch-failed"
	OriginDivergedKind         = "drain.origin-diverged"
	OriginFastForwardedKind    = "drain.origin-fast-forwarded"
)

func (l *Loop) startOriginWatch(ctx context.Context) (context.Context, *originwatch.Supervisor, error) {
	cfg, err := settings.ReadWithOverlay(l.cfg.Root)
	if err != nil {
		// Run already reports settings errors such as a ticket bridge declared in both
		// files as a non-fatal diagnostic. Only an origin table that may be configured
		// makes the error fatal, because then the watchers cannot be read safely.
		if !originTableDeclared(l.cfg.Root) {
			return ctx, nil, nil
		}
		return ctx, nil, err
	}
	if len(cfg.Origin.Watchers) == 0 {
		return ctx, nil, nil
	}
	if l.nonLanding {
		return ctx, nil, Usagef("origin watch %q refuses a non-landing definition", cfg.Origin.Watchers[0].Name)
	}
	remote, ref, err := pushDestination(ctx, l.cfg.Root, cfg.Push)
	if err != nil {
		return ctx, nil, Usagef("origin watch %q cannot resolve fetch target: %v", cfg.Origin.Watchers[0].Name, err)
	}
	if _, err := l.git(ctx, l.cfg.Root, "remote", "get-url", remote); err != nil {
		return ctx, nil, Usagef("origin watch %q cannot resolve fetch target %s %s: %v", cfg.Origin.Watchers[0].Name, remote, ref, err)
	}
	branch := strings.TrimPrefix(ref, "refs/heads/")
	if branch == ref || branch == "" {
		return ctx, nil, Usagef("origin watch %q cannot resolve fetch branch %q", cfg.Origin.Watchers[0].Name, ref)
	}
	sup, err := originwatch.Start(ctx, originwatch.Options{
		Root:      l.cfg.Root,
		BridgeBin: l.cfg.BridgeBin,
		Watchers:  cfg.Origin.Watchers,
		Since: func(ctx context.Context) (string, error) {
			return l.revParse(ctx, l.cfg.Root, l.trunkRef())
		},
		ResolveBranch: func(context.Context, string) (string, error) { return branch, nil },
		Wake:          l.actors.SignalPass,
		Record:        l.recordOriginTelemetry,
		Report:        l.reportf,
	})
	if err != nil {
		return ctx, nil, err
	}
	return originwatch.WithContext(ctx, sup), sup, nil
}

// originTableDeclared reports whether the tracked .tillr.toml or the local overlay
// declares an [origin] table, or whether either file cannot be decoded (fail closed).
func originTableDeclared(root string) bool {
	for _, name := range []string{filepath.Join(root, ".tillr.toml"), filepath.Join(root, ".tillr", "local.toml")} {
		raw, err := os.ReadFile(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return true
		}
		var tables map[string]any
		if err := toml.Unmarshal(raw, &tables); err != nil {
			return true
		}
		if _, ok := tables["origin"]; ok {
			return true
		}
	}
	return false
}

func (l *Loop) recordOriginTelemetry(ctx context.Context, tel originwatch.Telemetry) {
	if tel.Kind == "" || l.cfg.Store == "" {
		return
	}
	payload := map[string]any{"entry": tel.Entry}
	if tel.Prefix != "" {
		payload["prefix"] = tel.Prefix
	}
	if tel.Kind == OriginWatchExitedKind {
		payload["exit_code"] = tel.Exit
	}
	if tel.Stderr != "" {
		payload["stderr_tail"] = tel.Stderr
	}
	for k, v := range tel.Payload {
		payload[k] = v
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	at := l.cfg.Now().UTC()
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		l.reportf("loop: record %s: %v\n", tel.Kind, err)
		return
	}
	defer s.Close()
	id := tel.Entry
	if err := l.writeTx(ctx, s, func(tx *store.Tx) error {
		tx.SuppressNotify()
		_, err := tx.Append(event.Event{Kind: tel.Kind, ObjectType: "origin", ObjectID: &id, Payload: body, At: at})
		return err
	}); err != nil {
		l.reportf("loop: record %s: %v\n", tel.Kind, err)
	}
}

func (l *Loop) originDeadline(ctx context.Context) time.Time {
	if sup := originwatch.FromContext(ctx); sup != nil {
		return sup.NextRetry()
	}
	return time.Time{}
}

// originSyncWakeNow reports whether a due origin sync should wake the trigger
// at once. An active landing keeps the sync armed without a zero-wait loop.
func (l *Loop) originSyncWakeNow(ctx context.Context, at time.Time) bool {
	sup := originwatch.FromContext(ctx)
	if sup == nil || !sup.Due(at) {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.gateLand.Land.Active
}

func (l *Loop) runOriginSync(ctx context.Context, result *LoopResult) error {
	sup := originwatch.FromContext(ctx)
	if sup == nil {
		return nil
	}
	attempt, ok := sup.Begin(l.cfg.Now().UTC())
	if !ok {
		return nil
	}
	l.mu.Lock()
	landing := l.gateLand.Land.Active
	l.mu.Unlock()
	if landing {
		return nil
	}
	cfg, err := settings.ReadWithOverlay(l.cfg.Root)
	if err != nil {
		return err
	}
	remote, ref, err := pushDestination(ctx, l.cfg.Root, cfg.Push)
	if err != nil {
		return l.failOriginSync(sup, attempt, err)
	}
	if _, err := l.git(ctx, l.cfg.Root, "fetch", remote, ref); err != nil {
		return l.failOriginSync(sup, attempt, err)
	}
	fetched, err := l.revParse(ctx, l.cfg.Root, "FETCH_HEAD")
	if err != nil {
		return l.failOriginSync(sup, attempt, err)
	}
	local, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil {
		return l.failOriginSync(sup, attempt, err)
	}
	inLocal, err := l.gitIsAncestor(ctx, fetched, local)
	if err != nil {
		return l.failOriginSync(sup, attempt, err)
	}
	inFetched, err := l.gitIsAncestor(ctx, local, fetched)
	if err != nil {
		return l.failOriginSync(sup, attempt, err)
	}
	classification := originwatch.Classify(local, fetched, inLocal, inFetched)
	switch classification {
	case originwatch.AlreadyContained:
		sup.Terminal(attempt)
	case originwatch.Diverged:
		sup.Terminal(attempt)
		l.recordOriginTelemetry(ctx, originwatch.Telemetry{Kind: OriginDivergedKind, Entry: attempt.Entry, Payload: map[string]any{"from": local, "remote": fetched}})
	case originwatch.FastForward:
		trunkBranch := strings.TrimPrefix(l.trunkRef(), "refs/heads/")
		checkedOut, err := l.git(ctx, l.cfg.Root, "symbolic-ref", "--short", "-q", "HEAD")
		if err != nil {
			return l.failOriginSync(sup, attempt, fmt.Errorf("origin fast-forward requires %s checked out: %w", trunkBranch, err))
		}
		if strings.TrimSpace(checkedOut) != trunkBranch {
			return l.failOriginSync(sup, attempt, fmt.Errorf("origin fast-forward requires %s checked out, got %s", trunkBranch, strings.TrimSpace(checkedOut)))
		}
		if _, err := l.git(ctx, l.cfg.Root, "merge", "--ff-only", fetched); err != nil {
			return l.failOriginSync(sup, attempt, err)
		}
		trunkRef := l.trunkRef()
		if !strings.HasPrefix(trunkRef, "refs/") {
			trunkRef = "refs/heads/" + trunkRef
		}
		moved, err := l.git(ctx, l.cfg.Root, "show-ref", "--hash", "--verify", trunkRef)
		if err != nil {
			return l.failOriginSync(sup, attempt, fmt.Errorf("verify origin fast-forward of %s: %w", trunkRef, err))
		}
		if strings.TrimSpace(moved) != fetched {
			return l.failOriginSync(sup, attempt, fmt.Errorf("origin fast-forward left %s at %s, want %s", trunkRef, strings.TrimSpace(moved), fetched))
		}
		sup.Terminal(attempt)
		l.recordOriginTelemetry(ctx, originwatch.Telemetry{Kind: OriginFastForwardedKind, Entry: attempt.Entry, Payload: map[string]any{"from": local, "to": fetched}})
		if _, err := l.observeTrunk(ctx, fetched); err != nil {
			return err
		}
		if _, err := l.refreshDocuments(ctx, result); err != nil {
			return err
		}
	}
	return nil
}

func (l *Loop) gitIsAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	_, err := l.git(ctx, l.cfg.Root, "merge-base", "--is-ancestor", ancestor, descendant)
	if err == nil {
		return true, nil
	}
	if strings.Contains(err.Error(), "exit status 1") {
		return false, nil
	}
	return false, err
}

func (l *Loop) failOriginSync(sup *originwatch.Supervisor, attempt originwatch.Attempt, syncErr error) error {
	n, next := sup.Failed(attempt, l.cfg.Now().UTC())
	l.recordOriginTelemetry(context.Background(), originwatch.Telemetry{
		Kind: OriginFetchFailedKind, Entry: attempt.Entry,
		Payload: map[string]any{"sha": attempt.SHA, "error": syncErr.Error(), "attempt": n, "next_retry_at": next.Format(time.RFC3339Nano)},
	})
	l.reportf("loop: origin sync %s failed (attempt %d; retry %s): %v\n", attempt.Entry, n, next.Format(time.RFC3339), syncErr)
	return nil
}

func originwatchEventKinds() []string {
	return []string{OriginWatchExitedKind, OriginWatchLineSkippedKind, OriginFetchFailedKind, OriginDivergedKind, OriginFastForwardedKind}
}

// pushTimeout bounds one push. The jail's git broker may ask the human and wait; a push that
// has not finished by then is recorded as failed and retried at the next trigger, rather than
// holding restarts (which wait for an idle push) for as long as it hangs.
const pushTimeout = 5 * time.Minute

func init() {
	if err := event.Register(postLandingKind, Utility); err != nil {
		panic(err)
	}
	if err := event.Register(rollPendingKind, Utility); err != nil {
		panic(err)
	}
}

// Each action has one worker and one replaceable pending landing. Replacing the
// pending tip is safe: both actions operate on the current trunk, not a lane.
type landingAction struct {
	mu      sync.Mutex
	running bool
	pending string
	done    chan struct{}
}

func (a *landingAction) busy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.running
}

// idle returns a channel closed when the running worker drains its pending
// landing, or nil if no worker is running.
func (a *landingAction) idle() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.done
}

// submit returns the pending trigger it replaced, if any.
func (a *landingAction) submit(landing string, run func(string)) string {
	return a.submitWithIdle(landing, run, nil)
}

func (a *landingAction) submitWithIdle(landing string, run func(string), onIdle func()) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.running {
		replaced := a.pending
		a.pending = landing
		return replaced
	}
	a.running = true
	done := make(chan struct{})
	a.done = done
	go func(tip string) {
		finished := false
		defer func() {
			if !finished {
				a.mu.Lock()
				a.running = false
				a.done = nil
				a.mu.Unlock()
				close(done)
				if onIdle != nil {
					onIdle()
				}
			}
		}()
		for {
			run(tip)
			a.mu.Lock()
			tip, a.pending = a.pending, ""
			if tip == "" {
				a.running = false
				a.done = nil
				finished = true
				a.mu.Unlock()
				close(done)
				if onIdle != nil {
					onIdle()
				}
				return
			}
			a.mu.Unlock()
		}
	}(landing)
	return ""
}

// rollBlocksDispatch reports whether a trunk landing that may roll or is rolling
// tillr's binaries is in progress, so no worker or judge run is dispatched against
// an adapter script from the new commit while old binaries are still installed.
func (l *Loop) rollBlocksDispatch() bool {
	return l.rollChecking.Load() > 0 || l.rollAction.busy()
}

func (l *Loop) recordRollPending(ctx context.Context, tip string) {
	if l.cfg.Store == "" || tip == "" {
		return
	}
	body, err := json.Marshal(struct {
		Commit string `json:"commit"`
	}{Commit: tip})
	if err != nil {
		return
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return
	}
	defer s.Close()
	_ = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: rollPendingKind, ObjectType: "landing", ObjectID: &tip, Payload: body, At: time.Now().UTC()})
		return err
	})
}

func (l *Loop) landWithActions(ctx context.Context, candidate Candidate) (LandOutcome, error) {
	mayRoll := candidate.BaseRef == "" && l.postLandingSettings().Roll.Command != ""
	if mayRoll {
		l.rollChecking.Add(1)
		defer func() {
			if l.rollChecking.Add(-1) == 0 && !l.rollAction.busy() {
				l.signalPassWake()
				l.signalExamineWake()
				l.signalGateWake()
			}
		}()
	}
	out, err := l.cfg.Steps.Land(ctx, candidate)
	if err == nil && out.Result == LandLanded {
		if recErr := l.afterLandSucceeded(ctx, candidate, out); recErr != nil {
			return out, recErr
		}
	}
	return out, err
}

func (l *Loop) afterLandSucceeded(ctx context.Context, candidate Candidate, out LandOutcome) error {
	if candidate.BaseRef == "" && l.cfg.Store != "" {
		if recErr := RecordTrunkBranchInStore(ctx, l.cfg.Store, l.trunkRef()); recErr != nil {
			return recErr
		}
	}
	if candidate.BaseRef == "" {
		tip := out.TrunkAfter
		if tip == "" && l.cfg.Root != "" {
			tip, _ = l.revParse(context.WithoutCancel(ctx), l.cfg.Root, l.trunkRef())
		}
		if tip != "" {
			l.checkActiveGatesOnTrunkMove(ctx, tip)
		}
	}
	if tip := out.TrunkAfter; tip != "" {
		l.settleLandedWorkingMethods(context.WithoutCancel(ctx), candidate.ItemID, candidate.RunID, tip)
		l.afterLandingCandidate(context.WithoutCancel(ctx), candidate, out.TrunkAfter)
	} else {
		l.settleLandedWorkingMethods(context.WithoutCancel(ctx), candidate.ItemID, candidate.RunID, "")
		if candidate.ItemID != "" {
			l.runLifecycleHooks(context.WithoutCancel(ctx), LifecycleHookLand, candidate.ItemID, StateLanded, "")
		}
	}
	return nil
}

// fileShimBypassReviews files the deduplicated follow-up review for each justified shim
// bypass of a landed candidate. A filing error is reported and never undoes the landing.
func (l *Loop) fileShimBypassReviews(ctx context.Context, c Candidate) {
	if c.ItemID == "" || c.Judge == nil || l.cfg.Store == "" {
		return
	}
	bypasses := l.shimBypassesFor(c)
	if len(bypasses) == 0 {
		return
	}
	var out item.JudgeOutput
	if json.Unmarshal(c.Judge.Raw, &out) != nil {
		return
	}
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		l.reportf("loop: shim bypass review for %s: %v\n", c.ItemID, err)
		return
	}
	defer s.Close()
	if _, err := shimbypass.FileReviews(ctx, s, c.ItemID, bypasses, out.ShimBypassReview, l.cfg.Now().UTC()); err != nil {
		l.reportf("loop: shim bypass review for %s: %v\n", c.ItemID, err)
	}
}

func (l *Loop) afterLanding(ctx context.Context, tip string) {
	l.afterLandingCandidate(ctx, Candidate{}, tip)
}

func (l *Loop) afterLandingCandidate(ctx context.Context, candidate Candidate, tip string) {
	defer l.signalCIWatchWake()
	defer l.signalLiveRunWake()
	if candidate.BaseRef == "" {
		l.reloadSettingsOnLanding(ctx, tip)
	}
	l.fileShimBypassReviews(ctx, candidate)
	if candidate.ItemID != "" {
		l.runLifecycleHooks(ctx, LifecycleHookLand, candidate.ItemID, StateLanded, tip)
	}
	postLanding := l.postLandingSettings()
	if candidate.BaseRef == "" {
		if p := postLanding.Push; p.What == settings.PushTip || p.What == settings.PushAfterLand {
			l.submitTipPush(ctx, p, tip)
		}
	}
	r := postLanding.Roll
	if r.Command == "" || candidate.BaseRef != "" {
		return
	}
	l.rollChecking.Add(1)
	defer func() {
		if l.rollChecking.Add(-1) == 0 && !l.rollAction.busy() {
			l.signalPassWake()
			l.signalExamineWake()
			l.signalGateWake()
		}
	}()
	changed, err := actionCommand(ctx, l.cfg.Root, "git", "diff-tree", "--no-commit-id", "--name-only", "--no-renames", "-r", "-z", tip+"^", tip, "--")
	if err != nil {
		l.reportRollFailure(tip, "", err)
		l.recordAction(ctx, "roll", tip, err)
		return
	}
	l.rollChanged(ctx, r, changed, tip)
}

// rollChanged submits the deployment actions selected by NUL-separated paths.
func (l *Loop) rollChanged(ctx context.Context, r settings.Roll, changed, tip string) {
	if matchesRollPaths(changed, r.Paths) {
		l.recordRollPending(ctx, tip)
		l.rollAction.submitWithIdle(tip, func(tip string) {
			// After-merge proof owns the suites for a landing. The deployment only
			// builds and smoke-checks the replacement; it does not queue another proof.
			program, args := "sh", []string{"-c", r.Command}
			var envArgs []string
			if l.gatePolicy.LandingStrategy == "after-merge" {
				envArgs = append(envArgs, "TILLR_ROLL_VERIFICATION=after-merge")
			}
			if v := l.rollLoopArgs(); v != "" {
				envArgs = append(envArgs, rollargs.Env+"="+v)
			}
			if len(envArgs) > 0 {
				program, args = "env", append(append(envArgs, program), args...)
			}
			rollStarted := time.Now().UnixMilli()
			output, cpuMS, cpuSource, err := actionCommandWithCPUEnv(ctx, l.cfg.ActionBaseEnv, l.cfg.Root, program, args...)
			if cpuMS != nil {
				recordLaneCPU(context.WithoutCancel(ctx), l.cfg.Root, l.cfg.Store, LaneCPUFact{
					LaneID:       "trunk",
					Category:     CPUCategoryBuild,
					Step:         "roll",
					CPUTimeMS:    *cpuMS,
					CPUSource:    cpuSource,
					StartedAtMS:  rollStarted,
					FinishedAtMS: time.Now().UnixMilli(),
				})
			}
			if err == nil {
				roles := []string{restart.RoleView, restart.RoleDrain}
				for _, line := range strings.Split(output, "\n") {
					if schemaRollRecord(line) {
						// The replacement requests the view after activating its binaries.
						roles = []string{restart.RoleDrain}
						break
					}
				}
				for _, role := range roles {
					if err = l.fileRestartRequest(ctx, role); err != nil {
						l.alarmStoreRoll(ctx, tip, role+" restart request", err)
						break
					}
				}
			}
			l.reportRollFailure(tip, "", err)
			if err != nil {
				l.fileScenarioRollTrunkFailure(ctx, tip, output, err)
			}
			l.recordAction(ctx, "roll", tip, err)
		}, func() {
			l.signalPassWake()
			l.signalExamineWake()
			l.signalGateWake()
			l.signalCIWatchWake()
		})
	}
}

// rollLoopArgs is the roll command's TILLR_ROLL_LOOP_ARGS value: the policy, profile and lane
// arguments this loop was started with, so the replacement's loop check uses the policy the
// running loop does. It is empty for a loop with no restart configuration.
func (l *Loop) rollLoopArgs() string {
	if l.cfg.Restart == nil {
		return ""
	}
	cwd, _ := os.Getwd()
	return rollargs.Encode(rollargs.Select(l.cfg.Restart.Argv, cwd))
}

// fileRestartRequest records one post-landing restart request for role, waiting
// on a busy store the same way the loop's pass writes do (no retry count, no
// time limit) until the write succeeds, ctx is cancelled, or a non-busy error
// occurs.
func (l *Loop) fileRestartRequest(ctx context.Context, role string) error {
	now := l.cfg.Now
	if now == nil {
		now = time.Now
	}
	for {
		start := time.Now()
		_, err := restart.FileWithOptions(ctx, l.cfg.Store, role, now(), l.sessionOptions...)
		if err == nil {
			return nil
		}
		if !store.IsBusy(err) || ctx.Err() != nil {
			return err
		}
		l.reportf("loop: store busy during %s restart request; will retry: %v\n", role, err)
		l.recordBusyWrite(role+"-restart-request", time.Since(start), now())
		delay := l.cfg.BackoffBase
		if delay <= 0 {
			delay = time.Second
		}
		if !waitFor(ctx, delay) {
			return ctx.Err()
		}
	}
}

func (l *Loop) submitTipPush(ctx context.Context, p settings.Push, tip string) {
	if len(l.cfg.ChildEnv) > 0 {
		ctx = heavy.WithGitEnv(ctx, l.cfg.ChildEnv)
	}
	what := p.What
	if what == "" {
		what = settings.PushAfterLand
	}
	l.pushAction.submit(tip, func(tip string) {
		_, err := l.pushTipOnce(ctx, p)
		l.recordPush(ctx, what, tip, err)
	})
}

// reportRollFailure puts a failed post-landing roll in the loop's report, as recordPush does
// for a push: the stored event alone is read only by whoever asks for it.
func (l *Loop) reportRollFailure(tip, what string, failure error) {
	if failure == nil {
		return
	}
	kind := "roll"
	if what != "" {
		kind = what + " roll"
	}
	l.reportf("loop: post-landing %s at %s failed: %s\n", kind, shortSHA(tip), strings.Join(strings.Fields(failure.Error()), " "))
}

// A restart waiting on this proof must go before new gates and proofs. Starting
// a push here would defer the restart and let those gates start in the old image.
func (l *Loop) offerGreenAdvance(ctx context.Context, tip string) {
	if l.postLandingSettings().Push.What != settings.PushAfterPostGate {
		l.reportf("loop: push of %s %s skipped: [push] what is not %s\n", settings.PushAfterPostGate, shortSHA(tip), settings.PushAfterPostGate)
		return
	}
	stop, err := l.restartStopsNextHeavyProof(ctx)
	if err != nil {
		l.reportf("loop: push of %s %s skipped: could not check restart: %s\n", settings.PushAfterPostGate, shortSHA(tip), strings.Join(strings.Fields(err.Error()), " "))
		return
	}
	if stop {
		l.reportf("loop: push of %s %s deferred to the replacement loop\n", settings.PushAfterPostGate, shortSHA(tip))
		return
	}
	l.afterGreen(context.WithoutCancel(ctx), tip)
}

func (l *Loop) offerStartupGreen(ctx context.Context) {
	if l.postLandingSettings().Push.What != settings.PushAfterPostGate || l.greenPushAtStart.Load() {
		return
	}
	// A pass can continue with a restart still pending behind an active proof.
	// Do not let the startup catch-up add a new reason to defer that restart.
	if l.cfg.Restart != nil {
		pending, err := l.restarterPendingWith(ctx, nil)
		if pending || err != nil {
			return
		}
	}
	if l.greenPushAtStart.CompareAndSwap(false, true) {
		l.afterGreen(context.WithoutCancel(ctx), "start")
	}
}

func isGreenAdvance(trigger string) bool {
	return trigger != "" && trigger != "start" && trigger != "hold-cleared"
}

// afterGreen runs when the green pointer advances. In green mode it pushes the pointer's
// commit, not the trunk tip: the remote only ever receives what the proof has passed. The
// argument names the advance for the log; what is pushed is recomputed from the pointer when
// the push runs, so a failed push needs no counter or timer to be retried, only the next
// advance. It is also called once at loop start, so a remote left behind while no loop ran
// catches up.
func (l *Loop) afterGreen(ctx context.Context, advanced string) {
	if len(l.cfg.ChildEnv) > 0 {
		ctx = heavy.WithGitEnv(ctx, l.cfg.ChildEnv)
	}
	p := l.postLandingSettings().Push
	if p.What != settings.PushAfterPostGate {
		return
	}
	replaced := l.pushAction.submit(advanced, func(trigger string) {
		green, err := l.pushGreenOnce(ctx, p)
		// Proof, not publication, makes a roll due. Replay may have moved green.
		if l.postLandingSettings().Roll.Command != "" {
			l.flushPendingRemoteRoll(ctx, optionalCommit(ctx, l.cfg.Root, GreenRef))
		}
		if isGreenAdvance(trigger) {
			switch {
			case green != "" && green != trigger:
				l.reportf("loop: push of %s %s skipped: pointer now at %s\n", settings.PushAfterPostGate, shortSHA(trigger), shortSHA(green))
			case green == "" && err == nil:
				l.reportf("loop: push of %s %s skipped: green pointer is absent\n", settings.PushAfterPostGate, shortSHA(trigger))
			case green == "" && err != nil:
				green = trigger
			}
		}
		if green != "" || err != nil {
			l.recordPush(ctx, settings.PushAfterPostGate, green, err)
		}
	})
	if isGreenAdvance(replaced) && replaced != advanced {
		reason := "superseded by a newer push request"
		if isGreenAdvance(advanced) {
			reason = "superseded by green " + shortSHA(advanced)
		}
		l.reportf("loop: push of %s %s skipped: %s\n", settings.PushAfterPostGate, shortSHA(replaced), reason)
	}
}

func matchesRollPaths(changed string, patterns []string) bool {
	for _, file := range strings.Split(changed, "\x00") {
		if file == "" {
			continue
		}
		for _, pattern := range patterns {
			pattern = strings.TrimSuffix(pattern, "/")
			for part := file; part != "."; part = path.Dir(part) {
				if ok, _ := path.Match(pattern, part); ok {
					return true
				}
			}
		}
	}
	return false
}

// pushDestination resolves where a push goes: the settings' remote and ref, each defaulting
// to the trunk branch's configured upstream.
func pushDestination(ctx context.Context, root string, p settings.Push) (remote, ref string, err error) {
	remote, ref = p.Remote, p.Ref
	if remote == "" || ref == "" {
		upstream, err := actionCommand(ctx, root, "git", "for-each-ref", "--format=%(upstream:remotename)%09%(upstream:remoteref)", "refs/heads/"+trunkBranchFor(root))
		if err != nil {
			return "", "", err
		}
		pair := strings.SplitN(strings.TrimRight(upstream, "\n"), "\t", 2)
		if len(pair) != 2 {
			return "", "", fmt.Errorf("trunk has no configured upstream")
		}
		if remote == "" {
			remote = pair[0]
		}
		if ref == "" {
			ref = pair[1]
		}
	}
	if remote == "" || ref == "" {
		return "", "", fmt.Errorf("trunk has no configured upstream")
	}
	return remote, ref, nil
}

// CheckPushTarget validates the configured push destination when push.what != "none",
// verifying that the trunk upstream (when defaulted) and the target git remote exist.
func CheckPushTarget(ctx context.Context, root string, p settings.Push) (remote, ref string, err error) {
	if p.What == "" || p.What == settings.PushNone {
		return "", "", nil
	}
	remote, ref, err = pushDestination(ctx, root, p)
	if err != nil {
		return "", "", err
	}
	if _, err := actionCommand(ctx, root, "git", "remote", "get-url", remote); err != nil {
		return remote, ref, fmt.Errorf("push remote %q does not exist in git remote", remote)
	}
	return remote, ref, nil
}

// pushTrunk pushes the trunk tip (mode "tip"), proven or not.
func pushTrunk(ctx context.Context, root string, p settings.Push) error {
	_, err := pushTrunkResult(ctx, root, p)
	return err
}

func pushTrunkResult(ctx context.Context, root string, p settings.Push) (string, error) {
	remote, ref, err := pushDestination(ctx, root, p)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	_, err = guardPublished(ctx, root, remote, ref)
	trunkRef := trunkBranchFor(root)
	pushed := optionalCommit(ctx, root, "refs/heads/"+trunkRef)
	if err != nil {
		return pushed, err
	}
	if pushed == "" {
		return "", fmt.Errorf("cannot resolve %s for push", trunkRef)
	}
	// Push exactly the commit we will record, even if a landing advances main meanwhile.
	if err := pushCommand(ctx, root, "--", remote, pushed+":"+ref); err != nil {
		return pushed, err
	}
	fetchTagsBestEffort(ctx, root, remote)
	return pushed, advancePublished(ctx, root, remote, ref, pushed)
}

// fetchTagsBestEffort refreshes local tags from remote after a push or remote check
// without ever failing the push or landing if offline or if tag fetch fails.
func fetchTagsBestEffort(ctx context.Context, root, remote string) {
	if strings.TrimSpace(remote) == "" {
		return
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, _ = rawGit(fetchCtx, root, nil, "fetch", "--tags", "--quiet", "--no-recurse-submodules", "--", remote)
}

// pushGreen pushes the commit `refs/tillr/green` holds now to the remote branch, unless the
// remote branch already contains it. It answers the commit it considered, empty when there
// is no pointer yet. The refspec has no `+`, so a remote that is not an ancestor of the
// commit refuses it; nothing here pulls, rebases or merges to make it succeed. The pre-push
// hook runs as for any push (see docs/reference/tillr-restart.md, "Pushing what the proof has passed").
func pushGreen(ctx context.Context, root string, p settings.Push) (string, error) {
	return pushGreenChecked(ctx, root, p, nil)
}

func pushGreenChecked(ctx context.Context, root string, p settings.Push, proofHold func(context.Context, string, string, string) (string, error)) (string, error) {
	green, err := heavyGreen(ctx, root)
	if err != nil || green == "" {
		return green, err
	}
	remote, ref, err := pushDestination(ctx, root, p)
	if err != nil {
		return green, err
	}
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	remoteTip, err := guardPublished(ctx, root, remote, ref)
	if err != nil {
		return green, err
	}
	alreadyPublished := false
	if remoteTip != "" {
		alreadyPublished, err = trunkAncestor(ctx, root, green, remoteTip)
		if err != nil {
			return green, err
		}
	}
	if proofHold != nil {
		rebased, err := proofHold(ctx, remote, ref, green)
		if err != nil {
			return green, fmt.Errorf("checking the rebased tip's proof: %w", err)
		}
		if rebased != "" {
			detail := "publication deferred"
			if alreadyPublished {
				detail = errAlreadyPublished.Error()
			}
			return green, &pushStateError{Kind: pushKindProving, RebasedTip: rebased,
				Detail: detail + "; " + awaitingRebasedProof(rebased)}
		}
	}
	if alreadyPublished {
		fetchTagsBestEffort(ctx, root, remote)
		return green, errAlreadyPublished
	}
	if err := pushCommand(ctx, root, "--", remote, green+":"+ref); err != nil {
		return green, err
	}
	fetchTagsBestEffort(ctx, root, remote)
	return green, advancePublished(ctx, root, remote, ref, green)
}

// errAlreadyPublished marks the push that was not needed; it is a success, not a failure.
var errAlreadyPublished = errors.New("remote already holds the green commit")

// recordPush records and logs the outcome of the push turn, after any replay and retry.
func (l *Loop) recordPush(ctx context.Context, what, tip string, failure error) (PushOutcome, error) {
	conflict, err := l.activeRemoteSyncConflict(ctx)
	if err != nil {
		l.reportf("loop: push of %s %s could not be classified: reading active remote-sync repair: %s\n", what, shortSHA(tip), strings.Join(strings.Fields(err.Error()), " "))
		return PushOutcome{}, err
	}
	if conflict != nil {
		failure = conflict
	} else if errors.Is(failure, errAlreadyPublished) {
		l.reportf("loop: push of %s %s skipped: %s\n", what, shortSHA(tip), errAlreadyPublished)
		return l.recordPushState(ctx, what, tip, pushKindOK, nil, nil)
	}
	kind, state := pushKindOK, (*pushStateError)(nil)
	if failure != nil {
		kind, state = l.classifyPushFailure(ctx, failure)
	}
	retry := "retried at the next landing"
	if what == settings.PushAfterPostGate {
		retry = "retried at the next green advance"
	}
	if kind == pushKindProving {
		l.reportf("loop: push of %s %s waits for proof: %s\n", what, shortSHA(tip), strings.Join(strings.Fields(failure.Error()), " "))
	} else if kind == pushKindConflict && state != nil && state.Escalated == "" {
		l.reportf("loop: push of %s %s waits for conflict repair: %s\n", what, shortSHA(tip), strings.Join(strings.Fields(failure.Error()), " "))
	} else if kind == pushKindHeldDisabled {
		l.reportf("loop: push of %s %s %s (released when the list is empty at the proved commit)\n", what, shortSHA(tip), strings.Join(strings.Fields(failure.Error()), " "))
	} else if failure != nil {
		l.reportf("loop: push of %s %s failed as %s (%s; the loop goes on): %s\n", what, shortSHA(tip), kind, retry, strings.Join(strings.Fields(failure.Error()), " "))
	} else {
		l.reportf("loop: pushed %s %s\n", what, shortSHA(tip))
		l.signalCIWatchWake()
	}
	return l.recordPushState(ctx, what, tip, kind, state, failure)
}

func actionCommand(ctx context.Context, root, program string, args ...string) (string, error) {
	out, _, _, err := actionCommandWithCPU(ctx, root, program, args...)
	return out, err
}

func actionCommandWithCPU(ctx context.Context, root, program string, args ...string) (string, *int64, string, error) {
	return actionCommandWithCPUEnv(ctx, nil, root, program, args...)
}

// actionCommandWithCPUEnv runs one action from base (nil is this process's environment),
// with the SQLite trace toggle stripped.
func actionCommandWithCPUEnv(ctx context.Context, base []string, root, program string, args ...string) (string, *int64, string, error) {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = root
	subprocenv.Tool(base).Apply(cmd)
	output, err := cmd.CombinedOutput()
	cpuMS, cpuSource := cmdCPUMS(cmd)
	if err != nil {
		return "", cpuMS, cpuSource, fmt.Errorf("%s: %w: %s", program, err, summarizeActionOutput(output))
	}
	return string(output), cpuMS, cpuSource, nil
}

func appendUnique(dst []string, seen map[string]bool, items ...string) []string {
	for _, item := range items {
		if item != "" && !seen[item] {
			seen[item] = true
			dst = append(dst, item)
		}
	}
	return dst
}

// summarizeActionOutput strips opt-in store/git trace lines and, when a test or shard
// runner failed, records the shard runner's failure lines and failing test names rather
// than the trailing bytes of passing test output.
func summarizeActionOutput(output []byte) string {
	rawLines := strings.Split(strings.TrimRight(string(output), "\n"), "\n")
	var lines []string
	for _, line := range rawLines {
		if isTraceLine([]byte(line)) || isShardSlotNoticeLine(strings.TrimSpace(line)) {
			continue
		}
		lines = append(lines, line)
	}
	// The roller has already summarized this failure from the unabridged Go output.
	// Don't let generic test/stack-tail summarization drop its timeout or running tests.
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "tillr-roll: scenario suite: scenario timeout: ") {
			return strings.Join(lines[i:], "\n")
		}
	}

	var shardLines, failedTests, diagnostics []string
	seenShards := map[string]bool{}
	seenTests := map[string]bool{}
	seenDiag := map[string]bool{}
	var pendingIndented []string
	inTest := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if shardLine, names := parseShardFailureLine(trimmed); shardLine != "" {
			shardLines = appendUnique(shardLines, seenShards, shardLine)
			failedTests = appendUnique(failedTests, seenTests, names...)
			continue
		}
		if strings.HasPrefix(trimmed, "=== RUN ") || strings.HasPrefix(trimmed, "=== CONT ") || strings.HasPrefix(trimmed, "=== PAUSE ") {
			pendingIndented = nil
			inTest = true
			continue
		}
		if strings.HasPrefix(trimmed, "--- PASS:") {
			pendingIndented = nil
			inTest = false
			continue
		}
		if strings.HasPrefix(trimmed, "--- FAIL:") {
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "--- FAIL:"))
			if fields := strings.Fields(rest); len(fields) > 0 {
				failedTests = appendUnique(failedTests, seenTests, fields[0])
			}
			diagnostics = appendUnique(diagnostics, seenDiag, trimmed)
			if len(pendingIndented) > 2 {
				pendingIndented = pendingIndented[len(pendingIndented)-2:]
			}
			diagnostics = appendUnique(diagnostics, seenDiag, pendingIndented...)
			pendingIndented = nil
			inTest = false
			continue
		}
		if inTest && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) {
			pendingIndented = append(pendingIndented, trimmed)
		}
	}

	if len(shardLines) > 0 || len(failedTests) > 0 {
		summary := append([]string(nil), shardLines...)
		joined := strings.Join(summary, "\n")
		var missing []string
		for _, name := range failedTests {
			if !strings.Contains(joined, name) {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			summary = append(summary, "failing tests: "+strings.Join(missing, ", "))
		}
		if len(diagnostics) > 12 {
			diagnostics = diagnostics[:12]
		}
		summary = append(summary, diagnostics...)
		return strings.Join(summary, "\n")
	}

	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	return strings.Join(lines, "\n")
}

func (l *Loop) recordAction(ctx context.Context, action, tip string, failure error) {
	l.recordActionWhat(ctx, action, "", tip, failure)
}

func (l *Loop) fileScenarioRollTrunkFailure(ctx context.Context, tip, output string, failure error) {
	if failure == nil || l.cfg.Store == "" || tip == "" {
		return
	}
	step, detail := "", ""
	_ = l.readStore(ctx, func(r *store.Reader) error {
		var payload []byte
		err := r.QueryRow(
			`SELECT payload FROM events WHERE kind = ? AND object_id = ? ORDER BY seq DESC LIMIT 1`,
			"drain.roll-failed", tip,
		).Scan(&payload)
		if err != nil {
			return nil
		}
		var fact struct {
			Step   string `json:"step"`
			Detail string `json:"detail"`
		}
		if json.Unmarshal(payload, &fact) == nil {
			step, detail = fact.Step, fact.Detail
		}
		return nil
	})
	isScenario := step == "scenario suite" ||
		strings.Contains(output, "scenario suite") ||
		strings.Contains(failure.Error(), "scenario suite")
	if !isScenario {
		return
	}
	if _, current, ok := strings.Cut(failure.Error(), "tillr-roll: scenario suite: "); ok {
		// Prefer this attempt's evidence over an older receipt for the same tip.
		detail = current
	} else if detail == "" {
		detail = strings.TrimSpace(output)
		if detail == "" {
			detail = failure.Error()
		}
	}
	cases := runhistory.ScenarioRollCases(detail)
	if len(cases) == 0 {
		const reproduce = "go -C tools/tillr-roll test -count=1 -run '^TestScenarioSuiteGatesRollAdmission$' ./roll"
		evidence := fmt.Sprintf("Scenario roll at %s has no named test and no focused reproduction command. Record the configured timeout and the failed or still-running test names before filing a test repair; a package result or stack frame alone is not a test. Recorded roll failure: %s", shortSHA(tip), detail)
		o := Obstacle{Kind: ObstacleTooling, Fields: map[string]string{
			"COMMAND":  reproduce,
			"EVIDENCE": evidence,
			"PATHS":    "tools/tillr-roll/roll tools/tillr-drain/drain/post_landing.go tools/tillr-drain/internal/runhistory/refusal_cases.go",
		}}
		if _, err := l.fileDefectItem(ctx, "scenario-roll-"+shortSHA(tip), o); err != nil {
			l.reportf("loop: could not route unnamed scenario roll failure at %s to tooling: %v\n", shortSHA(tip), err)
		}
		return
	}

	logDir := filepath.Join(RunDir(l.cfg.Root, "scenario-roll-"+tip), "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		l.reportf("loop: could not keep scenario roll evidence at %s: %v\n", shortSHA(tip), err)
		return
	}
	var checks []string
	checkLogs := make(map[string]string, len(cases))
	for i, c := range cases {
		id := goTestPrefix + "tools/tillr:github.com/mschulkind-oss/tillr/scenario:" + c.Name
		log := filepath.Join(logDir, fmt.Sprintf("%02d-scenario-suite.log", i))
		body := fmt.Sprintf("fork-check: triage -- 1 case from the scenario roll at %s:\n  triage %s: staged-binary scenario suite\n       case: %s\n       assertion: %s\n       one case: %s\n\n%s\n", tip, id, c.Name, c.Assertion, c.Reproduce, detail)
		if err := writeFileAtomic(log, []byte(body), 0o644); err != nil {
			l.reportf("loop: could not keep scenario roll evidence at %s: %v\n", shortSHA(tip), err)
			return
		}
		checks = append(checks, id)
		checkLogs[id] = log
	}
	note := fmt.Sprintf("Scenario suite failed for new drain build at %s; live loop remains on previous binary", shortSHA(tip))
	gate := GateOutcome{RepairDetail: detail, CheckLogs: checkLogs}
	if _, err := l.fileTrunkFixerNoted(ctx, tip, checks, gate, note); err != nil {
		l.reportf("loop: could not file trunk failure for red scenario suite at %s: %v\n", shortSHA(tip), err)
	}
}

func (l *Loop) startCIWatchActor(ctx context.Context, _ *LoopResult) func() {
	actorCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	l.actors.Ensure()
	l.actors.SetCIWatchCancel(cancel)
	l.mu.Lock()
	l.actors.CIWatch.Active = true
	timerFn := l.actors.CIWatch.Timer
	l.mu.Unlock()

	if timerFn == nil {
		timerFn = func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTimer(d)
			return t.C, func() { t.Stop() }
		}
	}

	go func() {
		defer close(done)
		defer func() {
			l.mu.Lock()
			l.actors.CIWatch.Active = false
			l.mu.Unlock()
		}()
		if l.cfg.Root == "" || l.cfg.Store == "" {
			<-actorCtx.Done()
			return
		}
		w := ciwatch.NewWatcher(l.cfg.Root, l.cfg.Store, l.cfg.Now)
		runStep := func() time.Duration {
			if actorCtx.Err() != nil || l.isRestartReplaced() {
				return 0
			}
			l.actors.CIWatch.Runs.Add(1)
			nextDelay, err := w.Step(actorCtx, l.ciSettings())
			if err != nil && actorCtx.Err() == nil {
				l.reportActorError(actorCtx, "ci-watch", err)
			}
			return nextDelay
		}

		nextDelay := runStep()
		for {
			if actorCtx.Err() != nil || l.isRestartReplaced() {
				return
			}
			if nextDelay <= 0 {
				select {
				case <-actorCtx.Done():
					return
				case <-l.actors.CIWatchWakeChan():
				}
			} else {
				ch, stopTimer := timerFn(nextDelay)
				select {
				case <-actorCtx.Done():
					stopTimer()
					return
				case <-l.actors.CIWatchWakeChan():
					stopTimer()
				case <-ch:
					stopTimer()
				}
			}
			nextDelay = runStep()
		}
	}()

	return func() {
		cancel()
		l.actors.SetCIWatchCancel(nil)
		<-done
	}
}

func (l *Loop) startLiveRunActor(ctx context.Context, _ *LoopResult) func() {
	actorCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	l.actors.Ensure()
	l.actors.SetLiveRunCancel(cancel)
	l.mu.Lock()
	l.actors.LiveRun.Active = true
	timerFn := l.actors.LiveRun.Timer
	l.mu.Unlock()

	if timerFn == nil {
		timerFn = func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTimer(d)
			return t.C, func() { t.Stop() }
		}
	}

	go func() {
		defer close(done)
		defer func() {
			l.mu.Lock()
			l.actors.LiveRun.Active = false
			l.mu.Unlock()
		}()
		if l.cfg.Root == "" || l.cfg.Store == "" {
			<-actorCtx.Done()
			return
		}
		coord := liverun.NewCoordinator(liverun.Config{
			Root:     l.cfg.Root,
			Store:    l.cfg.Store,
			LaneRoot: l.cfg.LaneRoot,
			Now:      l.cfg.Now,
		})
		runStep := func() time.Duration {
			if actorCtx.Err() != nil || l.isRestartReplaced() {
				return 0
			}
			l.actors.LiveRun.Runs.Add(1)
			nextDelay, err := coord.Step(actorCtx)
			if err != nil && actorCtx.Err() == nil {
				l.reportActorError(actorCtx, "live-run", err)
			}
			return nextDelay
		}

		nextDelay := runStep()
		for {
			if actorCtx.Err() != nil || l.isRestartReplaced() {
				return
			}
			if nextDelay <= 0 {
				select {
				case <-actorCtx.Done():
					return
				case <-l.actors.LiveRunWakeChan():
				}
			} else {
				ch, stopTimer := timerFn(nextDelay)
				select {
				case <-actorCtx.Done():
					stopTimer()
					return
				case <-l.actors.LiveRunWakeChan():
					stopTimer()
				case <-ch:
					stopTimer()
				}
			}
			nextDelay = runStep()
		}
	}()

	return func() {
		cancel()
		l.actors.SetLiveRunCancel(nil)
		<-done
	}
}

// startLoopReadFaceTimingActor keeps the expensive CLI sampler opt-in for loop runs.
// A non-nil Faces slice is the explicit opt-in; the zero-value loop never starts it.
func (l *Loop) startLoopReadFaceTimingActor(ctx context.Context) func() {
	l.mu.Lock()
	facesConfigured := l.actors.ReadFaceTiming.Faces != nil
	l.mu.Unlock()
	if !facesConfigured {
		return func() {}
	}
	return l.startReadFaceTimingActor(ctx)
}

func (l *Loop) startReadFaceTimingActor(ctx context.Context) func() {
	actorCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	l.actors.Ensure()
	l.mu.Lock()
	l.actors.ReadFaceTiming.Slot.Active = true
	faces := l.actors.ReadFaceTiming.Faces
	initialDelay := l.actors.ReadFaceTiming.InitialDelay
	cycleInterval := l.actors.ReadFaceTiming.CycleInterval
	ceiling := l.actors.ReadFaceTiming.Ceiling
	timerFn := l.actors.ReadFaceTiming.Slot.Timer
	executable := l.actors.ReadFaceTiming.Executable
	stderrOut := l.actors.ReadFaceTiming.Stderr
	onSample := l.actors.ReadFaceTiming.OnSample
	l.mu.Unlock()

	go func() {
		defer close(done)
		defer func() {
			l.mu.Lock()
			l.actors.ReadFaceTiming.Slot.Active = false
			l.mu.Unlock()
		}()
		nonLanding := false
		if l.cfg.Store != "" {
			_ = l.readStore(actorCtx, func(r *store.Reader) error {
				if rec, err := definition.ForReader(r); err == nil {
					nonLanding = rec.Parsed.Completes != "landing"
				}
				return nil
			})
		}
		if l.cfg.Store == "" || nonLanding {
			<-actorCtx.Done()
			return
		}
		readfacetiming.Run(actorCtx, readfacetiming.Config{
			StorePath:     l.cfg.Store,
			Root:          l.cfg.Root,
			PolicyRef:     l.cfg.PolicyRef,
			Faces:         faces,
			InitialDelay:  initialDelay,
			CycleInterval: cycleInterval,
			Ceiling:       ceiling,
			Now:           l.cfg.Now,
			Timer:         timerFn,
			Executable:    executable,
			Stderr:        stderrOut,
			OnSample: func(face string) {
				l.actors.ReadFaceTiming.Slot.Runs.Add(1)
				if onSample != nil {
					onSample(face)
				}
			},
			ShouldSample: func(string) bool {
				return !l.idleBackendWaitActive()
			},
		})
	}()

	return func() {
		cancel()
		<-done
	}
}

func (l *Loop) startBugClassAuditActor(ctx context.Context, result *LoopResult) func() {
	return l.startWhaleDutyActor(ctx, result)
}

// startWhaleDutyActor evaluates every responsibility through one scheduler while
// preserving bug-class-audit as a landing-triggered duty.
func (l *Loop) startWhaleDutyActor(ctx context.Context, _ *LoopResult) func() {
	actorCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	l.actors.Ensure()
	l.mu.Lock()
	l.actors.BugClassAudit.Active = true
	timerFn := l.actors.BugClassAudit.Timer
	l.mu.Unlock()

	if timerFn == nil {
		timerFn = func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTimer(d)
			return t.C, func() { t.Stop() }
		}
	}

	go func() {
		defer close(done)
		defer func() {
			l.mu.Lock()
			l.actors.BugClassAudit.Active = false
			l.mu.Unlock()
		}()
		if l.cfg.Root == "" || l.cfg.Store == "" {
			<-actorCtx.Done()
			return
		}
		audit := auditsched.New(l.cfg.Root, l.cfg.Store, l.cfg.Now)
		duties := dutysched.Scheduler{Root: l.cfg.Root, StorePath: l.cfg.Store, Now: l.cfg.Now, Deliver: dutysched.DeliverForeground}
		runStep := func() time.Duration {
			if actorCtx.Err() != nil || l.isRestartReplaced() {
				return 0
			}
			l.actors.BugClassAudit.Runs.Add(1)
			nextDelay := 5 * time.Minute
			res, err := audit.Step(actorCtx)
			if err != nil && actorCtx.Err() == nil {
				l.reportActorError(actorCtx, "bug-class-audit", err)
			} else if res.NextDelay > 0 {
				nextDelay = res.NextDelay
			}
			if err := l.recordResolvedWatchDuty(actorCtx); err != nil && actorCtx.Err() == nil {
				l.reportActorError(actorCtx, "whale-duty-progress", err)
			}
			dutyRes, err := duties.Step(actorCtx)
			if err != nil && actorCtx.Err() == nil {
				l.reportActorError(actorCtx, "whale-duty", err)
			} else if dutyRes.NextDelay > 0 && dutyRes.NextDelay < nextDelay {
				nextDelay = dutyRes.NextDelay
			}
			return nextDelay
		}

		nextDelay := runStep()
		for {
			if actorCtx.Err() != nil || l.isRestartReplaced() {
				return
			}
			if nextDelay <= 0 {
				select {
				case <-actorCtx.Done():
					return
				case <-l.actors.WhaleDutyWakeChan():
				}
			} else {
				ch, stopTimer := timerFn(nextDelay)
				select {
				case <-actorCtx.Done():
					stopTimer()
					return
				case <-l.actors.WhaleDutyWakeChan():
					stopTimer()
				case <-ch:
					stopTimer()
				}
			}
			nextDelay = runStep()
		}
	}()

	return func() {
		cancel()
		<-done
	}
}

// codeAuditLane is the auditor's own directory under the lane root. The planner exempts it
// from every agent pool. The triage- prefix makes readBusyTriageLanes see a run that
// outlived an earlier loop; the name is not one of the numbered alert-triage slots.
const (
	codeAuditLane       = drainmodel.CodeAuditLane
	codeAuditReportFile = "code-audit.json"
)

// codeAuditFiler is the optional Steps face that files a finding through tillr-item.
type codeAuditFiler interface {
	FileCodeAuditFinding(context.Context, auditsched.CodeAuditReservation, auditsched.CodeAuditFinding) (auditsched.CodeAuditFiling, error)
}

func codeAuditRunID(cycleID string) string {
	return "code-audit-" + strings.TrimPrefix(cycleID, "cycle-code-audit-")
}

// startCodeAuditActor runs the detached audit of each batch of landed commits. The actor
// waits on the session itself, so a landing only signals it and never waits for it.
func (l *Loop) startCodeAuditActor(ctx context.Context) func() {
	actorCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	l.actors.Ensure()
	l.mu.Lock()
	l.actors.CodeAudit.Active = true
	timerFn := l.actors.CodeAudit.Timer
	l.mu.Unlock()
	if timerFn == nil {
		timerFn = func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTimer(d)
			return t.C, func() { t.Stop() }
		}
	}

	go func() {
		defer close(done)
		defer func() {
			l.mu.Lock()
			l.actors.CodeAudit.Active = false
			l.mu.Unlock()
		}()
		if l.cfg.Root == "" || l.cfg.Store == "" || l.cfg.LaneRoot == "" {
			<-actorCtx.Done()
			return
		}
		audit := auditsched.NewCodeAudit(l.cfg.Root, l.cfg.Store, l.cfg.Now, l.codeAuditHost())
		for actorCtx.Err() == nil && !l.isRestartReplaced() {
			l.actors.CodeAudit.Runs.Add(1)
			res, err := audit.Step(actorCtx)
			if err != nil && actorCtx.Err() == nil {
				l.reportActorError(actorCtx, "code-audit", err)
			}
			var timer <-chan time.Time
			stopTimer := func() {}
			if res.NextDelay > 0 {
				timer, stopTimer = timerFn(res.NextDelay)
			}
			select {
			case <-actorCtx.Done():
			case <-l.actors.CodeAuditWakeChan():
			case <-timer:
			}
			stopTimer()
		}
	}()

	return func() {
		cancel()
		<-done
	}
}

func (l *Loop) codeAuditHost() auditsched.CodeAuditHost {
	return auditsched.CodeAuditHost{
		Head: func(ctx context.Context) (string, error) {
			return l.revParse(ctx, l.cfg.Root, l.trunkRef())
		},
		Count: func(ctx context.Context, base, head string) (int, error) {
			mergeBase, err := l.codeAuditMergeBase(ctx, base, head)
			if err != nil {
				return 0, err
			}
			if mergeBase != base {
				return 0, &auditsched.CodeAuditRewrittenError{Base: base, Head: head, MergeBase: mergeBase}
			}
			out, err := l.git(ctx, l.cfg.Root, "rev-list", "--count", "--first-parent", base+".."+head)
			if err != nil {
				return 0, err
			}
			return strconv.Atoi(strings.TrimSpace(out))
		},
		Admit: l.admitCodeAudit,
		Live: func(ctx context.Context) (bool, error) {
			rd, err := store.OpenRead(ctx, l.cfg.Store)
			if err != nil {
				return false, err
			}
			defer rd.Close()
			var busy map[string]bool
			err = rd.ReadTx(ctx, func(r *store.Reader) error {
				busy, err = readBusyTriageLanes(r)
				return err
			})
			return busy[codeAuditLane], err
		},
		Run:     l.runCodeAudit,
		Recover: l.readCodeAuditReport,
		File: func(ctx context.Context, res auditsched.CodeAuditReservation, f auditsched.CodeAuditFinding) (auditsched.CodeAuditFiling, error) {
			filer, ok := l.cfg.Steps.(codeAuditFiler)
			if !ok {
				return auditsched.CodeAuditFiling{}, Usagef("the loop's steps cannot file code-audit findings")
			}
			return filer.FileCodeAuditFinding(ctx, res, f)
		},
	}
}

// codeAuditMergeBase answers the merge base of base and head, or "" when they share no
// commit or base is gone from the repository, as after a rewrite and a prune. Any other git
// failure is an error, because reading one as a rewrite would skip commits.
func (l *Loop) codeAuditMergeBase(ctx context.Context, base, head string) (string, error) {
	out, err := l.git(ctx, l.cfg.Root, "merge-base", base, head)
	if err == nil {
		return strings.TrimSpace(out), nil
	}
	// git's own failures exit 128, which also contains "exit status 1".
	exitedOne := func(err error) bool { return strings.Contains(err.Error(), "exit status 1:") }
	if exitedOne(err) {
		return "", nil
	}
	if _, headErr := l.git(ctx, l.cfg.Root, "rev-parse", "--verify", "--quiet", head+"^{commit}"); headErr != nil {
		return "", err
	}
	if _, baseErr := l.git(ctx, l.cfg.Root, "rev-parse", "--verify", "--quiet", base+"^{commit}"); baseErr != nil && exitedOne(baseErr) {
		return "", nil
	}
	return "", err
}

// codeAuditBackend picks the review seat's backend, whose job is judging diffs, and falls
// back to the triage seat's when review is unmapped or shut.
func (l *Loop) codeAuditBackend(ctx context.Context) (*Policy, string, error) {
	policy := l.currentPolicy()
	if policy == nil {
		return nil, "", nil
	}
	rd, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, "", err
	}
	defer rd.Close()
	var shut map[string]bool
	if err := rd.ReadTx(ctx, func(r *store.Reader) error {
		shut, err = readQuotaShutBackends(r, l.cfg.Now().UTC(), policy)
		return err
	}); err != nil {
		return nil, "", err
	}
	for _, seat := range []string{item.SeatReview, item.SeatTriage} {
		name := strings.TrimSpace(policy.Seats[seat])
		if _, ok := policy.Backends[name]; ok && !shut[name] {
			return policy, name, nil
		}
	}
	return policy, "", nil
}

// admitCodeAudit counts the session against its backend's cap only. It names no seat, so
// it cannot take a slot from alert triage or candidate review.
func (l *Loop) admitCodeAudit(ctx context.Context) (func(), string, error) {
	_, backend, err := l.codeAuditBackend(ctx)
	if err != nil {
		return nil, "", err
	}
	if backend == "" {
		return nil, "no-open-backend", nil
	}
	ok, hold, err := l.tryAcquireAdHocCapSlot(ctx, codeAuditLane, codeAuditLane, "", backend, "", "code-audit", "")
	if err != nil {
		return nil, "", err
	}
	if !ok {
		return nil, hold, nil
	}
	return func() { l.releaseAdHocCapSlot(codeAuditLane) }, "", nil
}

func (l *Loop) runCodeAudit(ctx context.Context, res auditsched.CodeAuditReservation) (auditsched.CodeAuditReport, error) {
	policy, backend, err := l.codeAuditBackend(ctx)
	if err != nil {
		return auditsched.CodeAuditReport{}, err
	}
	if backend == "" {
		return auditsched.CodeAuditReport{}, errors.New("no backend is open for the code audit")
	}
	runID := codeAuditRunID(res.CycleID)
	if err := l.stageCodeAudit(ctx, res, runID); err != nil {
		return auditsched.CodeAuditReport{}, fmt.Errorf("staging the code audit: %w", err)
	}
	req := *policy.Request(res.CycleID, codeAuditLane, runID, backend)
	req.Seat = item.SeatTriage // the seat whose confinement is a read-only repository view
	req.Access = run.AccessReadOnly
	req.WorkingDir = "work"
	if wall := int(res.WallBudget.Milliseconds()); req.TimeoutMS <= 0 || req.TimeoutMS > wall {
		req.TimeoutMS = wall
	}
	l.actors.SetCodeAuditRun(runID)
	defer l.actors.SetCodeAuditRun("")
	rec, _, err := l.cfg.Steps.Run(ctx, req)
	switch {
	case err != nil:
		return auditsched.CodeAuditReport{}, fmt.Errorf("run %s: %w", runID, err)
	case rec.EndCause == run.EndTimeLimit || rec.State == run.StateTimedOut:
		return auditsched.CodeAuditReport{}, fmt.Errorf("run %s timed out", runID)
	case rec.ExitCode == nil || *rec.ExitCode != 0:
		return auditsched.CodeAuditReport{}, fmt.Errorf("run %s failed%s", runID, triageFailureDetail(rec))
	}
	return l.readCodeAuditReport(ctx, res)
}

func (l *Loop) codeAuditDurableDir(runID string) string {
	return run.DurableDir(filepath.Join(l.cfg.LaneRoot, codeAuditLane), runID)
}

func (l *Loop) readCodeAuditReport(_ context.Context, res auditsched.CodeAuditReservation) (auditsched.CodeAuditReport, error) {
	raw, err := os.ReadFile(filepath.Join(l.codeAuditDurableDir(codeAuditRunID(res.CycleID)), codeAuditReportFile))
	if errors.Is(err, os.ErrNotExist) {
		return auditsched.CodeAuditReport{}, errors.New("the session ended without a report")
	}
	if err != nil {
		return auditsched.CodeAuditReport{}, err
	}
	return auditsched.ParseCodeAuditReport(raw)
}

// stageCodeAudit writes the frozen range and the brief before the session starts.
func (l *Loop) stageCodeAudit(ctx context.Context, res auditsched.CodeAuditReservation, runID string) error {
	span := res.LastAuditedSHA + ".." + res.TargetSHA
	diff, err := l.git(ctx, l.cfg.Root, "diff", "--binary", "--no-ext-diff", "--no-textconv", span)
	if err != nil {
		return err
	}
	commits, err := l.git(ctx, l.cfg.Root, "log", "--first-parent", "--reverse", "--format=commit %H%n%n%B", span)
	if err != nil {
		return err
	}
	subjects, err := l.git(ctx, l.cfg.Root, "log", "--first-parent", "--reverse", "--format=- %h %s", span)
	if err != nil {
		return err
	}
	laneDir := filepath.Join(l.cfg.LaneRoot, codeAuditLane)
	durableDir := l.codeAuditDurableDir(runID)
	archiveDir := RunDir(l.cfg.Root, runID)
	for _, dir := range []string{filepath.Join(laneDir, "work"), durableDir, archiveDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	storePath, err := filepath.Abs(l.cfg.Store)
	if err != nil {
		return err
	}
	diffPath, commitsPath := filepath.Join(durableDir, "range.diff"), filepath.Join(durableDir, "commits.txt")
	brief := auditsched.CodeAuditBrief(res, strings.TrimSpace(subjects), diffPath, commitsPath,
		filepath.Join(durableDir, codeAuditReportFile), storePath)
	files := map[string]string{diffPath: diff, commitsPath: commits}
	for _, dir := range []string{laneDir, archiveDir} {
		files[filepath.Join(dir, "brief.md")] = brief
		files[filepath.Join(dir, braceLiteralsFile)] = strconv.Itoa(braceLiteralCount(brief)) + "\n"
		files[filepath.Join(dir, endingCapabilityFile)] = run.EndingFooter + "\n"
	}
	for name, body := range files {
		if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// FileCodeAuditFinding files one finding with `tillr-item request`, whose dedup key joins
// an open item for the same cause instead of creating a second one.
func (s *ProcessSteps) FileCodeAuditFinding(ctx context.Context, res auditsched.CodeAuditReservation, f auditsched.CodeAuditFinding) (auditsched.CodeAuditFiling, error) {
	if s.ItemBin == "" {
		return auditsched.CodeAuditFiling{}, Usagef("the loop was given no item binary: it cannot file code-audit findings")
	}
	oneLine := func(v string) string {
		return strings.ReplaceAll(strings.Join(strings.Fields(v), " "), "{{", "{ {")
	}
	cmd := exec.CommandContext(ctx, s.ItemBin, "request", "--store", s.Store, "--root", s.Root,
		"--title", oneLine(f.Title), "--body-file", "-", "--criterion", oneLine(f.Acceptance),
		"--filed-by", auditsched.CodeAuditActor, "--dedup-key", loops.CodeAuditLoopID+":"+f.DedupeKey,
		"--independent", "--now", s.Now().UTC().Format(time.RFC3339))
	cmd.Stdin = strings.NewReader(auditsched.CodeAuditItemBody(res, f))
	var stderr stderrTail
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return auditsched.CodeAuditFiling{}, Externalf("%s request: %v: %s %s", s.ItemBin, err, stderr.String(), strings.TrimSpace(string(out)))
	}
	var answer struct {
		Payload struct {
			ItemID       string `json:"item_id"`
			Deduplicated bool   `json:"deduplicated"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &answer); err != nil || answer.Payload.ItemID == "" {
		return auditsched.CodeAuditFiling{}, Externalf("%s request named no item (%v): %s", s.ItemBin, err, strings.TrimSpace(string(out)))
	}
	return auditsched.CodeAuditFiling{ItemID: answer.Payload.ItemID, Deduplicated: answer.Payload.Deduplicated}, nil
}

// Only a resolution of the duty's tracked alert advances watch completion.
// Seeing, acknowledging, or temporarily losing the alert is not progress.
func (l *Loop) recordResolvedWatchDuty(ctx context.Context) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	const responsibility = "watch-alerts"
	var subject string
	var resolvedAt int64
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='alert_episodes')`).Scan(&exists); err != nil || !exists {
			return err
		}
		err := r.QueryRow(`SELECT a.alert_id,a.resolved_at FROM whale_duties d
			JOIN alert_episodes a ON a.alert_id=d.oldest_actionable_subject
			WHERE d.responsibility=? AND a.state='resolved'
			  AND a.resolved_reason IN ('condition-cleared','item-landed','item-resolved-elsewhere') AND a.resolved_at > 0`, responsibility).Scan(&subject, &resolvedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}); err != nil || subject == "" {
		return err
	}
	return dutysched.RecordProgress(ctx, s, responsibility, subject, time.UnixMilli(resolvedAt), true)
}

func (l *Loop) recordActionWhat(ctx context.Context, action, what, tip string, failure error) {
	detail := ""
	if failure != nil {
		detail = failure.Error()
	}
	l.appendPostLanding(ctx, action, tip, map[string]any{"action": action, "detail": detail, "what": what}, failure)
}

// schemaRollRecord reads one line of the roll command's output as the record `loop --check
// --json` prints. The roller relays that record from the replacement's own check, so the
// loop reads a record its own face made and not a sentence the roller could rephrase.
func schemaRollRecord(line string) bool {
	var rec struct {
		Required bool `json:"schema_migration_required"`
	}
	return strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &rec) == nil && rec.Required
}
