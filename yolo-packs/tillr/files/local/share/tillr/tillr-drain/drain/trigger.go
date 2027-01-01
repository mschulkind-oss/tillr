// Architecture and invariants: docs/reference/tillr-drain-successor.md
// Scheduling and notifications: docs/design/tillr-scheduling-and-notifications.md (D-SN5, D-SN6, D-SN7)
package drain

import (
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/subprocenv"
	"github.com/mschulkind-oss/tillr/tlog"
)

// DefaultFallbackPollInterval is 15 seconds: the fallback store reconciliation
// interval when no relayed store-change notification arrives (D-SN6). Polling
// bounds observation latency, never the amount or duration of work.
const DefaultFallbackPollInterval = 15 * time.Second

// BackendWindowIdleHeartbeat is the lightweight reconciliation cadence while
// every eligible backend is blocked by a quota window or infrastructure close.
// Store, ref, profile and reset deadlines wake the foreground wait sooner;
// this timer does not fan out worktree/coordinator scans when the idle
// fingerprint is unchanged.
const BackendWindowIdleHeartbeat = time.Minute

const (
	notifyReconnectInitial = 100 * time.Millisecond
	notifyReconnectCap     = time.Second
	notifyAutoStartWait    = time.Second
)

type triggerNotify struct {
	wake   chan struct{}
	cancel context.CancelFunc
	done   chan struct{}

	relayMu sync.Mutex
	relay   *notifyRelayProcess
}

type notifyRelayProcess struct {
	cmd  *exec.Cmd
	done chan struct{}
}

func (r *notifyRelayProcess) stop() {
	select {
	case <-r.done:
		return
	default:
	}
	if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		_ = r.cmd.Process.Kill()
	}
	select {
	case <-r.done:
	case <-time.After(time.Second):
		_ = r.cmd.Process.Kill()
		<-r.done
	}
}

func (tn *triggerNotify) ownRelay(relay *notifyRelayProcess) {
	tn.relayMu.Lock()
	previous := tn.relay
	tn.relay = relay
	tn.relayMu.Unlock()
	if previous != nil {
		previous.stop()
	}
}

func (tn *triggerNotify) stopRelay() {
	tn.relayMu.Lock()
	relay := tn.relay
	tn.relay = nil
	tn.relayMu.Unlock()
	if relay != nil {
		relay.stop()
	}
}

func (l *Loop) notifyEnabled() bool {
	return !l.pollOnly && !l.cfg.NoNotify
}

func (l *Loop) notifyIdleExit() time.Duration {
	if l.cfg.NotifyIdleExit > 0 {
		return l.cfg.NotifyIdleExit
	}
	return notify.DefaultIdleExit
}

// startTriggerNotify establishes the loop's long-lived subscription to the local
// Unix-socket relay (auto-starting `tillr notify serve` if absent, per D-SN5) and
// runs a reconnect loop with jittered exponential backoff (100 ms to 1 s) and
// immediate resync wake on reconnect. Returning the stop function cleanly closes
// the subscription and joins the reader goroutine.
func (l *Loop) startTriggerNotify(ctx context.Context) func() {
	if !l.notifyEnabled() {
		return func() {}
	}
	subCtx, cancel := context.WithCancel(ctx)
	tn := &triggerNotify{
		wake:   make(chan struct{}, 1),
		cancel: cancel,
		done:   make(chan struct{}),
	}

	// Best-effort synchronous initial subscribe so frames emitted immediately
	// after Loop.Run starts are not missed before the first waitForTrigger.
	initCtx, initCancel := context.WithTimeout(subCtx, notifyAutoStartWait)
	initialSub, _ := l.subscribeWithAutoStart(initCtx, tn)
	initCancel()

	l.mu.Lock()
	l.triggerNotify = tn
	l.mu.Unlock()

	go l.runTriggerNotifyLoop(subCtx, initialSub, tn)

	var stopOnce sync.Once
	return func() {
		stopOnce.Do(func() {
			cancel()
			<-tn.done
			tn.stopRelay()
			l.mu.Lock()
			if l.triggerNotify == tn {
				l.triggerNotify = nil
			}
			l.mu.Unlock()
		})
	}
}

func (l *Loop) runTriggerNotifyLoop(ctx context.Context, initialSub *notify.Subscription, tn *triggerNotify) {
	defer close(tn.done)
	sub := initialSub
	connectedOnce := initialSub != nil
	backoff := notifyReconnectInitial

	defer func() {
		if sub != nil {
			_ = sub.Close()
		}
	}()

	for ctx.Err() == nil {
		if sub == nil {
			if !waitFor(ctx, jitteredBackoff(backoff)) {
				return
			}
			backoff *= 2
			if backoff > notifyReconnectCap {
				backoff = notifyReconnectCap
			}
			attemptCtx, attemptCancel := context.WithTimeout(ctx, notifyAutoStartWait)
			nextSub, err := l.subscribeWithAutoStart(attemptCtx, tn)
			attemptCancel()
			if err != nil {
				continue
			}
			sub = nextSub
			backoff = notifyReconnectInitial
			if connectedOnce {
				// Reconnected after a disconnect: immediately run the fallback
				// poll query so events committed during the gap do not wait 15 s.
				signalWake(tn.wake)
				l.signalStageWake()
				l.signalLaunchWake()
				l.signalExamineWake()
				l.signalGateWake()
				l.signalLandWake()
				l.actors.SignalClosedProbe()
				l.signalSyncWake()
				l.signalTrunkProofWake()
				l.signalGCWake()
			}
			connectedOnce = true
		}

		for {
			frame, err := sub.Next(ctx)
			if err != nil {
				_ = sub.Close()
				sub = nil
				break
			}
			if l.notifyFrameObs != nil {
				l.notifyFrameObs(frame)
			}
			switch frame.Topic {
			case notify.TopicRunAssigned:
				l.signalStageWake()
			case notify.TopicRunStaged:
				l.signalLaunchWake()
			case notify.TopicRunExited:
				l.signalExamineWake()
				l.signalGCWake()
				signalWake(tn.wake)
			case notify.TopicCandidateReady, notify.TopicGateFinished:
				l.signalGateWake()
				signalWake(tn.wake)
			case notify.TopicGatePassed:
				l.signalLandWake()
				signalWake(tn.wake)
			case notify.TopicTrunkMoved:
				l.signalLandWake()
				l.signalTrunkProofWake()
				l.signalSyncWake()
				signalWake(tn.wake)
			case notify.TopicProofGreen:
				l.signalLandWake()
				l.signalTrunkProofWake()
				l.signalGCWake()
				signalWake(tn.wake)
			case notify.TopicBackendChanged:
				l.actors.SignalClosedProbe()
				signalWake(tn.wake)
			case notify.TopicQueueChanged:
				if frame.ItemID != "" {
					l.signalLandWake()
				}
				signalWake(tn.wake)
			case notify.TopicDocsChanged:
				l.actors.SignalDocsSync()
			case notify.TopicWhaleDuty:
				// Addressed foreground waiters consume this topic. The drain's own
				// delivery records must not turn back into a scheduling pass.
			case notify.TopicItemEnded, notify.TopicAgentSlotFreed:
				if frame.Topic == notify.TopicItemEnded {
					l.signalGateWake()
				}
				l.signalGCWake()
				signalWake(tn.wake)
			case notify.TopicResync:
				signalWake(tn.wake)
				l.signalStageWake()
				l.signalLaunchWake()
				l.signalExamineWake()
				l.signalGateWake()
				l.signalLandWake()
				l.actors.SignalClosedProbe()
				l.signalSyncWake()
				l.signalTrunkProofWake()
				l.signalGCWake()
			default:
				signalWake(tn.wake)
			}
		}
	}
}

func signalWake(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func jitteredBackoff(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	// +/- 25% jitter around base, preserving [100ms..1s] bounds roughly.
	quarter := int64(base / 4)
	if quarter <= 0 {
		return base
	}
	delta := rand.Int64N(2*quarter+1) - quarter
	return base + time.Duration(delta)
}

func (l *Loop) subscribeWithAutoStart(ctx context.Context, tn *triggerNotify) (*notify.Subscription, error) {
	sub, err := notify.Subscribe(ctx, l.cfg.Store, "*")
	if err == nil {
		return sub, nil
	}
	if !isRelayAbsent(err) {
		return nil, err
	}
	if startErr := l.ensureRelayStarted(ctx, tn); startErr != nil {
		return nil, startErr
	}
	delay := 5 * time.Millisecond
	for {
		sub, err = notify.Subscribe(ctx, l.cfg.Store, "*")
		if err == nil {
			return sub, nil
		}
		if !isRelayAbsent(err) || ctx.Err() != nil {
			return nil, err
		}
		if !waitFor(ctx, delay) {
			return nil, ctx.Err()
		}
		if delay < 100*time.Millisecond {
			delay *= 2
			if delay > 100*time.Millisecond {
				delay = 100 * time.Millisecond
			}
		}
	}
}

func isRelayAbsent(err error) bool {
	return errors.Is(err, os.ErrNotExist) ||
		errors.Is(err, syscall.ENOENT) ||
		errors.Is(err, syscall.ECONNREFUSED)
}

func (l *Loop) ensureRelayStarted(ctx context.Context, tn *triggerNotify) error {
	idleExit := l.notifyIdleExit()
	if l.notifyStartRelay != nil {
		return l.notifyStartRelay(ctx, l.cfg.Store, idleExit)
	}
	sockPath, err := notify.SocketPath(l.cfg.Store)
	if err != nil {
		return err
	}
	dir := filepath.Dir(sockPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lockPath := notify.LockPath(sockPath)
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	flockErr := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if flockErr != nil {
		_ = lockFile.Close()
		if errors.Is(flockErr, syscall.EWOULDBLOCK) || errors.Is(flockErr, syscall.EAGAIN) {
			// Another relay already holds the lock and is starting or listening.
			return nil
		}
		return flockErr
	}
	// Release the lock before spawning so the child relay does not inherit the
	// descriptor and can acquire <sock>.lock immediately. If two subscribers
	// race here, one spawned relay wins <sock>.lock and the other exits cleanly.
	_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
	_ = lockFile.Close()

	bin, err := resolveNotifyBin(l.cfg.NotifyBin)
	if err != nil {
		return err
	}
	cmd := exec.Command(bin, "notify", "serve", "--store", l.cfg.Store, "--idle-exit", idleExit.String())
	subprocenv.Tool(nil).Apply(cmd)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	relay := &notifyRelayProcess{cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(relay.done)
	}()
	tn.ownRelay(relay)
	return nil
}

func resolveNotifyBin(configured string) (string, error) {
	if strings.TrimSpace(configured) != "" {
		return exec.LookPath(configured)
	}
	if self, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(self), "tillr")
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return exec.LookPath("tillr")
}

func (l *Loop) coordinatorFallbackTimer(specific func(time.Duration) (<-chan time.Time, func())) func(time.Duration) (<-chan time.Time, func()) {
	if specific != nil {
		return specific
	}
	if l.triggerTimer != nil {
		// When a test injects triggerTimer, waitForTrigger owns the stepped
		// fallback clock and fans out fallback wakes to every coordinator on
		// each timer tick so coordinators do not spin independent wall-clock
		// timers or compete for the test's stepped-clock channel.
		return func(time.Duration) (<-chan time.Time, func()) {
			return make(chan time.Time), func() {}
		}
	}
	return nil
}

func (l *Loop) signalAllCoordinatorFallbackWakes() {
	l.signalStageWake()
	l.signalLaunchWake()
	l.signalExamineWake()
	l.signalGateWake()
	l.signalLandWake()
	l.signalSyncWake()
	l.signalTrunkProofWake()
	l.signalGCWake()
}

// idleTriggerUnchanged keeps a wake storm from re-running a full idle pass when
// the notification only reflected telemetry or another no-op reconciliation.
// A real store/ref change makes idleUnchanged false and the next pass runs at once.
func (l *Loop) idleTriggerUnchanged(ctx context.Context) bool {
	return l.idleState != nil && l.idleUnchangedIn(ctx, l.cfg.Now().UTC(), "trigger")
}

// leasedTriggerUnchanged is the active-lease counterpart of idleTriggerUnchanged.
// It reports true only when the wake changed no planner input since the latest
// plan: no actionable store event, no document generation bump, and no trunk
// move. Leases, completions, and deadlines keep their own wakes.
func (l *Loop) leasedTriggerUnchanged(ctx context.Context) bool {
	l.mu.Lock()
	planned, planDocsGen, plannedSeq := l.idleWait.planRows, l.idleWait.planDocsGen, l.idleWait.planActionableSeq
	l.mu.Unlock()
	if planned == nil || planDocsGen != l.actors.DocsGen.Load() {
		return false
	}
	head, err := l.actionableEventHead(ctx)
	if err != nil || head != plannedSeq {
		return false
	}
	return true
}

func (l *Loop) triggerWaitDuration(ctx context.Context, leases []LaneLease, at time.Time) time.Duration {
	backendWait := l.idleBackendWaitActive()
	wait := l.cfg.StorePollInterval
	if backendWait {
		wait = BackendWindowIdleHeartbeat
	}
	for _, lease := range leases {
		if !l.pollOnly && lease.LeasedUntil != nil {
			until := lease.LeasedUntil.Sub(at)
			if until > 0 && until < wait {
				wait = until
			}
		}
	}
	for _, expiry := range []time.Time{l.idleWait.nextExpiry, l.idleStateNextExpiry(), l.scale.reopenRamp.NextCoolInExpiry(), l.hostPressureNextExpiry(), l.originDeadline(ctx)} {
		if !expiry.IsZero() && expiry.After(at) {
			until := expiry.Sub(at)
			if until < wait {
				wait = until
			}
		}
	}
	if l.originSyncWakeNow(ctx, at) {
		wait = 0
	}
	if wait < 0 {
		wait = 0
	}
	return wait
}

func (l *Loop) fallbackReplanInterval() time.Duration {
	poll := l.cfg.StorePollInterval
	if poll <= 0 {
		poll = DefaultFallbackPollInterval
	}
	// Twenty fallback polls preserve the five-minute production backstop while
	// keeping tests with deliberately short poll intervals proportionate.
	return 20 * poll
}

func (l *Loop) fallbackReplanDue(now time.Time) bool {
	interval := l.fallbackReplanInterval()
	last := l.actors.FallbackReplanUnixNano.Load()
	if last == 0 {
		l.actors.FallbackReplanUnixNano.CompareAndSwap(0, now.UnixNano())
		return false
	}
	return now.Sub(time.Unix(0, last)) >= interval
}

func (l *Loop) triggerDeadlineDue(ctx context.Context, leases []LaneLease, at time.Time, armedWait time.Duration) bool {
	baseWait := l.cfg.StorePollInterval
	if l.idleBackendWaitActive() {
		baseWait = BackendWindowIdleHeartbeat
	}
	if baseWait <= 0 {
		baseWait = DefaultFallbackPollInterval
	}
	// A timer armed shorter than the ordinary poll was selected by a concrete
	// lease, quota, retry, or origin deadline.
	if armedWait < baseWait {
		return true
	}
	for _, lease := range leases {
		if !l.pollOnly && lease.LeasedUntil != nil && !lease.LeasedUntil.After(at) {
			return true
		}
	}
	for _, expiry := range []time.Time{l.idleWait.nextExpiry, l.idleStateNextExpiry(), l.scale.reopenRamp.NextCoolInExpiry(), l.hostPressureNextExpiry(), l.originDeadline(ctx)} {
		if !expiry.IsZero() && !expiry.After(at) {
			return true
		}
	}
	return false
}

func (l *Loop) waitForTrigger(ctx context.Context, leases []LaneLease, at time.Time, result *LoopResult) (stop string, err error) {
	started := time.Now()
	waitStarted := l.cfg.Now().UTC()
	l.actors.FallbackReplanUnixNano.Store(waitStarted.UnixNano())
	wakeReason := "unknown"
	ctx, span := tlog.Start(ctx, tlog.DrainWake, tlog.Info, "wait_for_trigger", tlog.Int("lease_count", len(leases)))
	defer func() {
		outcome := "ok"
		if err != nil {
			outcome = "error"
		}
		span.End(outcome, tlog.Str("wake_reason", wakeReason), tlog.DurMS("wait_dur_ms", time.Since(started)), tlog.Int("lease_count", len(leases)))
		tlog.Event(ctx, tlog.DrainWake, tlog.Info, "wake.selected", tlog.Str("wake_reason", wakeReason), tlog.DurMS("dur_ms", time.Since(started)))
	}()
	defer l.startPassPhase("wait_for_trigger")()
	if err := l.checkStopRequested(ctx); err != nil {
		if stoppedByOperator(ctx, err) {
			result.Detail = "the loop was asked to stop while waiting for a trigger"
			return StopOperatorStop, nil
		}
		return "", err
	}
	// This wait is still part of the pass and may last until an outside event. Only
	// an idle loop plans again here: no later pass runs to replace its snapshot.
	if l.idleState != nil && !l.idleState.heavyInFlight {
		if err := l.refreshQueueDisposition(ctx); err != nil {
			return "", err
		}
	}
	wait := l.triggerWaitDuration(ctx, leases, at)
	armTimer := func() (<-chan time.Time, func()) {
		// A configured store poll must not stretch idle liveness telemetry
		// past the watch rule's five-minute no-pass threshold.
		delay := min(wait, loopPassInterval)
		if l.triggerTimer != nil {
			return l.triggerTimer(delay)
		}
		timer := time.NewTimer(delay)
		return timer.C, func() { timer.Stop() }
	}
	timerC, stopTimer := armTimer()
	defer func() { stopTimer() }()

	var notifyWake <-chan struct{}
	passWake := l.actors.PassWakeChan()
	if l.notifyEnabled() {
		l.mu.Lock()
		tn := l.triggerNotify
		l.mu.Unlock()
		if tn == nil {
			stopLocal := l.startTriggerNotify(ctx)
			defer stopLocal()
			l.mu.Lock()
			tn = l.triggerNotify
			l.mu.Unlock()
		}
		if tn != nil {
			notifyWake = tn.wake
		}
	}

	useLeasedFrontier := len(leases) > 0 && (l.idleState == nil || !l.idleState.heavyInFlight)
	completions := l.completions.Wake()
	// Tests can suppress completion/expiry accelerators; polling alone must
	// converge on the same durable outcomes. The next pass drains completions.
	if l.pollOnly {
		completions = nil
	}
	_, restartWaitCh := l.restartWaitState()
	rollIdle := l.rollAction.idle()
	handleCompletion := func(c runCompletion) (bool, string, error) {
		before := l.dispatched(result)
		stop, err := l.finishRunStep(ctx, c, result)
		l.mu.Lock()
		advanced := result.Dispatched != before || (l.activeItems[c.itemID] == "" && l.examiningItems[c.itemID] == 0 && !l.gateLand.HasItem(c.itemID))
		l.mu.Unlock()
		if stop != "" || err != nil || advanced {
			return true, stop, err
		}
		// The handoff began this item's examination. Keep listening for its
		// answer on completions without letting the handoff's own store writes
		// wake notifyWake prematurely (any external wake remains buffered on
		// tn.wake for the next waitForTrigger).
		notifyWake = nil
		passWake = nil
		return false, "", nil
	}
	for {
		if completions != nil {
			if c, ok := l.completions.TryPop(); ok {
				if done, stop, err := handleCompletion(c); done {
					return stop, err
				}
				continue
			}
		}
		select {
		case <-completions:
			c, ok := l.completions.TryPop()
			if !ok {
				continue
			}
			if done, stop, err := handleCompletion(c); done {
				return stop, err
			}
		case <-restartWaitCh:
			wakeReason = "restart"
			if err := l.checkStopRequested(ctx); err != nil {
				if stoppedByOperator(ctx, err) {
					result.Detail = "the loop was asked to stop while waiting for a trigger"
					return StopOperatorStop, nil
				}
				return "", err
			}
			return "", nil
		case <-rollIdle:
			wakeReason = "roll_idle"
			if err := l.checkStopRequested(ctx); err != nil {
				if stoppedByOperator(ctx, err) {
					result.Detail = "the loop was asked to stop while waiting for a trigger"
					return StopOperatorStop, nil
				}
				return "", err
			}
			return "", nil
		case <-l.triageWake:
			wakeReason = "triage"
			if err := l.checkStopRequested(ctx); err != nil {
				if stoppedByOperator(ctx, err) {
					result.Detail = "the loop was asked to stop while waiting for a trigger"
					return StopOperatorStop, nil
				}
				return "", err
			}
			l.dispatchAlertTriage(ctx)
			l.dispatchOutsideWorkTriage(ctx)
			return "", nil
		case <-notifyWake:
			wakeReason = "notification"
			l.actors.SignalWhaleDuty()
			if err := l.checkStopRequested(ctx); err != nil {
				if stoppedByOperator(ctx, err) {
					result.Detail = "the loop was asked to stop while waiting for a trigger"
					return StopOperatorStop, nil
				}
				return "", err
			}
			if l.idleTriggerUnchanged(ctx) || (useLeasedFrontier && l.leasedTriggerUnchanged(ctx)) {
				continue
			}
			return "", nil
		case <-passWake:
			wakeReason = "pass_signal"
			if err := l.checkStopRequested(ctx); err != nil {
				if stoppedByOperator(ctx, err) {
					result.Detail = "the loop was asked to stop while waiting for a trigger"
					return StopOperatorStop, nil
				}
				return "", err
			}
			if l.idleTriggerUnchanged(ctx) || (useLeasedFrontier && l.leasedTriggerUnchanged(ctx)) {
				continue
			}
			return "", nil
		case tickAt := <-timerC:
			wakeReason = "fallback_timer"
			if err := l.checkStopRequested(ctx); err != nil {
				if stoppedByOperator(ctx, err) {
					result.Detail = "the loop was asked to stop while waiting for a trigger"
					return StopOperatorStop, nil
				}
				return "", err
			}
			now := tickAt
			if now.IsZero() {
				now = l.cfg.Now().UTC()
			}
			idleUnchanged := l.idleTriggerUnchanged(ctx)
			unchanged := idleUnchanged || (useLeasedFrontier && l.leasedTriggerUnchanged(ctx))
			due := unchanged && l.triggerDeadlineDue(ctx, leases, now, wait)
			if idleUnchanged && !due {
				if err := l.revalidateIdleQueueDisposition(ctx, l.cfg.Now().UTC()); err != nil {
					return "", err
				}
			}
			if unchanged && !due && !l.fallbackReplanDue(now) {
				// This wait is still inside the prior pass. Keep reporting liveness
				// without returning just to run another scheduling pass.
				if !l.lastLoopPassAt.IsZero() || now.Sub(waitStarted) >= loopPassInterval {
					l.recordLoopPass(ctx, nil)
				}
				stopTimer()
				wait = l.triggerWaitDuration(ctx, leases, l.cfg.Now().UTC())
				timerC, stopTimer = armTimer()
				continue
			}
			l.actors.FallbackReplanUnixNano.Store(now.UnixNano())
			if l.triggerTimer != nil {
				l.signalAllCoordinatorFallbackWakes()
			}
			return "", nil
		case <-ctx.Done():
			wakeReason = "context_cancelled"
			result.Detail = "the loop was asked to stop while waiting for a trigger"
			return StopOperatorStop, nil
		}
	}
}
