package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/upkeep"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
)

// PassInterval bounds the wait for an asynchronous completion or a leased lane.
// It keeps session deadlines current without recording repeated, unchanged answers.
const PassInterval = time.Second

func (l *Loop) refreshSession(ctx context.Context, next time.Time) error {
	l.sessionMu.Lock()
	defer l.sessionMu.Unlock()
	at := l.cfg.Now().UTC()
	// A heartbeat during a scheduled backoff must not shorten the next-pass time.
	if next.UnixMilli() < l.sessionNextPass {
		next = time.UnixMilli(l.sessionNextPass)
	}
	l.sessionNextPass = next.UnixMilli()
	if _, err := l.ensureSessionID(at); err != nil {
		return err
	}
	l.mu.Lock()
	if l.sessionStarted == 0 {
		l.sessionStarted = at.UnixMilli()
	}
	l.mu.Unlock()
	// Only a successful first refresh proves this Loop initialized all registered
	// owners and legacy data. Later heartbeats open that existing store, not a
	// globally version-skipped migration path.
	if l.keepWAL && l.walKeeper == nil {
		// The keeper first, so the migration below, and every other program's close
		// meanwhile, runs with the owner held: startup is never a stretch without one.
		openKeeper := l.keeperOpen
		if openKeeper == nil {
			openKeeper = openWALKeeper
		}
		keeper, err := openKeeper(ctx, l.cfg.Store)
		if err != nil {
			return Incompatiblef("%v", err)
		}
		l.walKeeper, l.lastCheckpoint = keeper, at
		l.restartPending, l.notRestarted, l.retryWait = false, 0, 0
		telemetryOwner, telemetryErr := upkeep.OpenTelemetryWithRetention(ctx, l.cfg.Store, telemetryRetention(l.cfg.Root), l.reportf)
		if telemetryErr != nil {
			l.reportf("loop: telemetry database upkeep is unavailable: %v\n", telemetryErr)
		} else {
			l.processCPUTelemetry.upkeep = telemetryOwner
		}
	}
	if l.beforeSessionOpen != nil {
		l.beforeSessionOpen(!l.sessionInitialized)
	}
	s, err := store.Open(ctx, l.cfg.Store, !l.sessionInitialized, l.sessionOptions...)
	if err != nil {
		return Incompatiblef("%v", err)
	}
	defer s.Close()
	owner, err := currentLoopOwner()
	if err != nil {
		return err
	}
	// The presence file is held before the session is recorded, so a loop in another
	// process domain never sees this session open with no writer behind it.
	if err := holdLoopPresence(l.cfg.Store); err != nil {
		return err
	}
	raw, err := json.Marshal(owner)
	if err != nil {
		return err
	}
	lanesRaw, err := json.Marshal(l.lanes())
	if err != nil {
		return err
	}
	var priorityRaw any
	if l.priority != nil {
		b, err := json.Marshal(l.priority.Summary())
		if err != nil {
			return err
		}
		priorityRaw = string(b)
	}
	stopFlag := 0
	err = l.writeTx(ctx, s, func(tx *store.Tx) error {
		tx.SuppressNotify()
		if _, err := tx.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner, lanes, process_priority)
   VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(session_id) DO UPDATE SET
   refreshed_at = excluded.refreshed_at, next_pass_at = excluded.next_pass_at, lanes = excluded.lanes, process_priority = excluded.process_priority`,
			l.sessionID, l.sessionStarted, at.UnixMilli(), next.UnixMilli(), string(raw), string(lanesRaw), priorityRaw); err != nil {
			return err
		}
		return tx.QueryRow(`SELECT COALESCE(stop_requested, 0) FROM drain_sessions WHERE session_id = ?`, l.sessionID).Scan(&stopFlag)
	})
	if err == nil {
		l.mu.Lock()
		l.sessionInitialized = true
		l.mu.Unlock()
		if stopFlag > 0 {
			l.signalSessionStop()
		}
	}
	return err
}

func (l *Loop) checkpointTelemetryIfDue(ctx context.Context, now time.Time) {
	l.sessionMu.Lock()
	owner := l.processCPUTelemetry.upkeep
	l.sessionMu.Unlock()
	if owner == nil {
		return
	}
	if err := owner.CheckpointIfDue(ctx, now); err != nil && ctx.Err() == nil {
		l.reportf("loop: telemetry WAL checkpoint failed: %v\n", err)
	}
}

func (l *Loop) closeTelemetryUpkeep() {
	l.sessionMu.Lock()
	owner := l.processCPUTelemetry.upkeep
	l.processCPUTelemetry.upkeep = nil
	l.sessionMu.Unlock()
	if err := owner.Close(); err != nil {
		l.reportf("loop: close telemetry checkpoint owner: %v\n", err)
	}
}

func (l *Loop) ensureSessionID(at time.Time) (string, error) {
	l.mu.Lock()
	id := l.sessionID
	l.mu.Unlock()
	if id != "" {
		return id, nil
	}
	id, err := NewSessionID()
	if err != nil {
		return "", err
	}
	l.mu.Lock()
	if l.sessionID == "" {
		l.sessionID = id
		if l.sessionStarted == 0 {
			l.sessionStarted = at.UTC().UnixMilli()
		}
	} else {
		id = l.sessionID
	}
	l.mu.Unlock()
	return id, nil
}

func (l *Loop) currentSessionID() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sessionID
}

func (l *Loop) setSessionStop(stop func()) {
	l.mu.Lock()
	l.sessionStop = stop
	l.mu.Unlock()
}

func (l *Loop) signalSessionStop() {
	l.mu.Lock()
	stop := l.sessionStop
	l.mu.Unlock()
	if stop != nil {
		stop()
	}
}

func (l *Loop) stopRequested(ctx context.Context) (bool, error) {
	return l.stopRequestedWith(ctx, nil)
}

func (l *Loop) stopRequestedWith(ctx context.Context, scope *pollReaderScope) (bool, error) {
	l.mu.Lock()
	id, initialized := l.sessionID, l.sessionInitialized
	l.mu.Unlock()
	if id == "" || !initialized {
		return false, nil
	}
	if operatorStopped(ctx) {
		return true, nil
	}
	if l.stopQueryObs != nil {
		l.stopQueryObs()
	}
	flag := 0
	err := l.withPollReader(ctx, scope, func(r *store.Reader) error {
		err := r.QueryRow(`SELECT COALESCE(stop_requested, 0) FROM drain_sessions WHERE session_id = ?`, id).Scan(&flag)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return false, err
	}
	return flag > 0, nil
}

func (l *Loop) checkStopRequested(ctx context.Context) error {
	return l.checkStopRequestedWith(ctx, nil)
}

func (l *Loop) checkStopRequestedWith(ctx context.Context, scope *pollReaderScope) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stopped, err := l.stopRequestedWith(ctx, scope)
	if err != nil {
		return err
	}
	if stopped {
		l.signalSessionStop()
		if err := ctx.Err(); err != nil {
			return err
		}
		return errStopRequested
	}
	return nil
}

// heartbeatTicker is the clock the heartbeat waits on: C delivers one tick per
// PassInterval until Stop is called. newHeartbeatTicker's default is a time.Ticker.
type heartbeatTicker struct {
	C    <-chan time.Time
	Stop func()
}

// newHeartbeatTicker answers the production ticker unless a test supplied its own.
func (l *Loop) newHeartbeatTicker() heartbeatTicker {
	if l.heartbeatClock != nil {
		return l.heartbeatClock()
	}
	t := time.NewTicker(PassInterval)
	return heartbeatTicker{C: t.C, Stop: t.Stop}
}

// beat is one heartbeat of a running loop: refreshSession, except that a store too busy
// to take the write is reported and not a fault. The heartbeat is liveness bookkeeping.
// A beat that could not be written leaves refreshed_at where it was, so every reader of
// the session -- the view's "missed heartbeat", another process domain's stop judging
// the session stale after SessionGrace -- sees exactly what happened: a stale beat, never
// a false one. The next tick, a second later, writes the next beat; that is the
// heartbeat's ordinary schedule, not a retry of this one. What a failed beat must not do
// is stop the loop: on 2026-11-18 a beat that waited out the busy timeout behind the
// loop's own plan applications stopped the loop twice, and each stop cancelled the
// full-suite proof trunk was waiting on. Whatever held the lock is the defect, and the
// store's trace records it; the loop's own work goes on and meets the same store with
// its own errors. Any other refresh failure -- a store this program cannot open, an
// unrecordable presence -- is still a fault.
func (l *Loop) beat(ctx context.Context, next time.Time) error {
	return l.beatUnlessStopped(ctx, next, nil)
}

// beatUnlessStopped is beat whose claim-gate wait also answers errClaimGateAbandoned when
// stop closes. An abandoned beat writes nothing, so refreshed_at keeps its last true value,
// and ctx is not cancelled.
func (l *Loop) beatUnlessStopped(ctx context.Context, next time.Time, stop <-chan struct{}) error {
	// A run just started is claiming its lane with a write of its own (claim_gate.go); the
	// heartbeat is the loop's most frequent writer, so it takes its turn after the claim.
	if err := claimGateFor(l.cfg.Store).waitOrStop(ctx, stop); err != nil {
		return err
	}
	start := time.Now()
	err := l.refreshSession(ctx, next)
	if err != nil && store.IsBusy(err) && ctx.Err() == nil {
		l.recordBusyWrite("session-heartbeat", time.Since(start), l.cfg.Now())
		l.reportf("loop: the session heartbeat was not recorded, the store was busy: %v\n", err)
		return nil
	}
	return err
}

// checkpointRefreshBusy is a due checkpoint cycle whose session refresh met another
// connection's write lock: the same liveness write a beat makes, so it is what beat does
// with a busy store -- recorded and reported, never a fault. On 2026-11-28 at 08:43 ET a
// busy beat was tolerated and the same tick's checkpoint refresh, behind the same lock,
// ended the session. The cycle stays due and runs at the next heartbeat.
func (l *Loop) checkpointRefreshBusy(err error, waited time.Duration) {
	l.recordBusyWrite("checkpoint-session-refresh", waited, l.cfg.Now())
	l.reportf("loop: the checkpoint did not run, the store was busy: %v\n", err)
}

// keepSessionAlive refreshes the same session while synchronous startup, staging,
// planning, or rolling work prevents the pass goroutine from reaching its next read.
// A failed heartbeat cancels that work and returns a fault, never false liveness; a
// busy store is not a failed heartbeat (beat).
func (l *Loop) keepSessionAlive(ctx context.Context, cancel context.CancelFunc) func() error {
	l.primeProcessCPU()
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		ticker := l.newHeartbeatTicker()
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				done <- nil
				return
			case <-ctx.Done():
				done <- nil
				return
			case <-ticker.C:
				err := l.beatUnlessStopped(ctx, l.cfg.Now().Add(PassInterval), stop)
				if err == nil {
					// The checkpoint restarts the log before the process-CPU record commits, so
					// that write never lands in the log the cycle is about to restart.
					err = l.checkpointIfDueUnlessStopped(ctx, stop)
					if err == nil {
						l.recordProcessCPUSync(ctx)
						l.checkpointTelemetryIfDue(ctx, l.cfg.Now())
						if sweepErr := l.sweepStaleTmpDirsIfDue(); sweepErr != nil {
							l.reportf("loop: tmp sweep: %v\n", sweepErr)
						}
						l.sweepStaleLoopPresenceIfDue(ctx)
					}
				}
				if err != nil {
					// The stop closed while a claim-gate wait was pending: the beat or cycle is
					// abandoned, the work is not cancelled, and the stop is clean.
					if errors.Is(err, errClaimGateAbandoned) {
						done <- nil
					} else if ctx.Err() != nil {
						done <- nil
					} else {
						done <- err
						cancel()
					}
					return
				}
			}
		}
	}()
	return func() error { close(stop); return <-done }
}

const loopPresenceSweepInterval = 10 * time.Minute

func (l *Loop) sweepStaleLoopPresence(ctx context.Context) {
	if l.cfg.Store == "" {
		return
	}
	now := l.cfg.Now().UTC()
	l.mu.Lock()
	l.idleWait.lastPresenceSweepAt = now
	l.mu.Unlock()
	if _, err := sweepStaleLoopPresenceWithStore(ctx, l.cfg.Store, now); err != nil && ctx.Err() == nil {
		l.reportf("loop: presence sweep: %v\n", err)
	}
}

func (l *Loop) sweepStaleLoopPresenceIfDue(ctx context.Context) {
	if l.cfg.Store == "" {
		return
	}
	now := l.cfg.Now().UTC()
	l.mu.Lock()
	due := l.idleWait.lastPresenceSweepAt.IsZero() || now.Sub(l.idleWait.lastPresenceSweepAt) >= loopPresenceSweepInterval
	if due {
		l.idleWait.lastPresenceSweepAt = now
	}
	l.mu.Unlock()
	if !due {
		return
	}
	if _, err := sweepStaleLoopPresenceWithStore(ctx, l.cfg.Store, now); err != nil && ctx.Err() == nil {
		l.reportf("loop: presence sweep: %v\n", err)
	}
}

func (l *Loop) endSession() {
	if l.sessionID == "" {
		return
	}
	ctx := context.Background()
	s, err := store.Open(ctx, l.cfg.Store, !l.sessionInitialized)
	if err == nil {
		defer s.Close()
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			tx.SuppressNotify()
			_, err := tx.Exec(`UPDATE drain_sessions SET ended_at = ? WHERE session_id = ?`, l.cfg.Now().UnixMilli(), l.sessionID)
			return err
		})
	}
	if err != nil {
		l.reportf("loop: the session stop was not recorded: %v\n", err)
	}
}

// passAnswers excludes observation identity: seeing the same successor answers at
// another time or in another pass must not create another measurement.
func passAnswers(plans []plannedApplication) (string, map[string]int, error) {
	answers := make([]Decision, 0, len(plans))
	counts := map[string]int{}
	for _, p := range plans {
		d := p.decision
		d.PassID = ""
		if d.RunRequest != nil {
			request := *d.RunRequest
			request.CorrelationID = ""
			d.RunRequest = &request
		}
		answers = append(answers, d)
		counts[d.Action]++
	}
	raw, err := json.Marshal(answers)
	return string(raw), counts, err
}

func (l *Loop) observePass(timing *PassTiming, answers string) error {
	// The caller records only allocated generations. Equal planning answers do
	// not make an applied transition (such as another lease reap) a no-op.
	timing.EndMS = l.cfg.Now().UnixMilli()
	timing.OverBudget = timing.IsOverBudget()
	l.stampPassIndex(timing)
	if err := recordPassTiming(context.Background(), l.cfg.Store, *timing); err != nil {
		return fmt.Errorf("recording pass %s: %w", timing.TickID, err)
	}
	l.previousAnswers, l.hasAnswers = answers, true
	// Shadow mode: the partition is evaluated and its mismatches recorded, never acted on.
	if err := statepartition.Observe(context.Background(), l.cfg.Store, l.cfg.Now()); err != nil {
		l.reportf("loop: state partition shadow at pass %s could not run: %v\n", timing.TickID, err)
	}
	return nil
}

// stampPassIndex names the questions index the loop planned with and how old it is, sampled
// when the pass is recorded. An alert rule reads a refresh that never finishes as a growing
// age beside IndexRefreshing.
func (l *Loop) stampPassIndex(timing *PassTiming) {
	if snap, ok := l.actors.LastGoodIndex(); ok {
		timing.IndexRead = true
		timing.IndexSHA = snap.TrunkSHA
		if !snap.ReadAt.IsZero() {
			timing.IndexAgeMS = l.cfg.Now().Sub(snap.ReadAt).Milliseconds()
		}
	}
	_, timing.IndexRefreshing = l.actors.IndexRefreshSince()
}

// telemetryRetention maps the [storage] settings onto telemetry upkeep windows.
// An unreadable .tillr.toml falls back to the documented defaults.
func telemetryRetention(root string) upkeep.Retention {
	ret := upkeep.DefaultRetention()
	cfg, err := settings.Read(root)
	if err != nil {
		return ret
	}
	ret.Raw = time.Duration(cfg.Storage.RawRetentionHours) * time.Hour
	ret.Rollup5m = time.Duration(cfg.Storage.Rollup5mDays) * 24 * time.Hour
	ret.Rollup1h = time.Duration(cfg.Storage.Rollup1hDays) * 24 * time.Hour
	return ret
}
