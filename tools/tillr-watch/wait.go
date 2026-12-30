package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tlog"
	"github.com/mschulkind-oss/tillr/watch"
)

const (
	dutyDeliveredKind = "whale.duty.delivered"
	busyRetryDelay    = 50 * time.Millisecond
	maxBusyRetryDelay = 500 * time.Millisecond
	// waitStoreErrorCode is the exit code when tillr watch wait stops on a
	// store error: distinct from 0 (notices), 1 (quiet timeout), and 4 (external).
	waitStoreErrorCode = record.ExitIncompatible
	disableReexecEnv   = "TILLR_WATCH_NO_REEXEC"
	reexecStateEnv     = "TILLR_WATCH_REEXEC_STATE"
	reexecLoopWindow   = 10 * time.Second
	maxRapidReexecs    = 3
)

type waitTestHooks struct {
	deadline      <-chan time.Time
	clock         func() time.Time
	openOpts      []store.OpenOption
	onPass        func()
	onEvaluate    func() error
	onBusy        func(error)
	onIdle        func(coalesceArmed bool)
	onCoalesce    func() func()
	exec          func(string, []string, []string) error
	disableReexec bool
	// onRelayProgress runs before a relay wake is queued; its bool marks a reconnect.
	onRelayProgress func(bool, notify.Frame)
	// recheck, when non-nil, replaces the foreground missed-hint recheck period.
	// Zero disables it, so a test controls every wake it observes.
	recheck *time.Duration
}

type waitOptions struct {
	owner, storePath, rulesPath, root string
	// stateMode names a standalone --state file in storePath instead of a
	// tillr store; watchPath is the resolved file the waiter watches.
	stateMode            bool
	watchPath            string
	noShippedRules       bool
	timeout              time.Duration
	deadline             <-chan time.Time
	fallbackPoll         time.Duration
	unsettledRemindAfter time.Duration
	fixStallAfter        time.Duration
	follow               bool
	noNotify             bool
	noReminders          bool
	verbose              bool
	seenThrough          int64
	rearmThrough         int64
	ticks                <-chan time.Time
	hooks                *waitTestHooks
}

// waitWake is what a waiter sleeps on between passes.
type waitWake interface {
	beginPass()
	coalesceArmed() bool
	next(ctx context.Context, deadline <-chan time.Time) (wakeReason, error)
	close()
}

func wait(ctx context.Context, e watch.Evaluator, opts waitOptions, out, stderr io.Writer) (code int, resultErr error) {
	var onCoalesce func() func()
	var onRelayProgress func(bool, notify.Frame)
	var onBusy func(error)
	recheck := foregroundRecheck(opts.owner)
	if opts.hooks != nil {
		onCoalesce = opts.hooks.onCoalesce
		onRelayProgress = opts.hooks.onRelayProgress
		onBusy = opts.hooks.onBusy
		if opts.hooks.recheck != nil {
			recheck = *opts.hooks.recheck
		}
	}
	pollInterval := opts.fallbackPoll
	if opts.unsettledRemindAfter > 0 && (pollInterval <= 0 || opts.unsettledRemindAfter < pollInterval) {
		pollInterval = opts.unsettledRemindAfter
	}
	if sp := sourcePoll(e.Source); sp > 0 && e.Store == nil && (pollInterval <= 0 || sp < pollInterval) {
		pollInterval = sp
	}
	var wake waitWake
	if e.Store == nil {
		w, err := newStateWake(opts.watchPath, pollInterval, opts.ticks, sourceFiles(e.Source)...)
		if err != nil {
			return record.ExitExternal, err
		}
		wake = w
	} else {
		w, err := watchNotify(ctx, e.Store.Path(), notifyWakeOptions{
			fallbackPoll:      pollInterval,
			noNotify:          opts.noNotify,
			ticks:             opts.ticks,
			minNotifyInterval: defaultMinNotifyInterval,
			onCoalesce:        onCoalesce,
			onRelayProgress:   onRelayProgress,
			recheck:           recheck,
		})
		if err != nil {
			return record.ExitExternal, err
		}
		wake = w
	}
	defer wake.close()
	bw := startBuildWatcher(ctx)
	defer bw.close()
	// A store schema the running build cannot read is an upgrade in flight, not a
	// store fault: re-exec into the upgraded binary, or exit with a re-arm notice.
	defer func() {
		if code == record.ExitIncompatible && isStoreSchemaIncompatible(resultErr) {
			code, resultErr = schemaIncompatibleWait(out, opts, bw, resultErr)
		}
	}()
	deadline := opts.deadline
	if deadline == nil {
		if opts.hooks != nil && opts.hooks.deadline != nil {
			deadline = opts.hooks.deadline
		} else if opts.timeout > 0 {
			timer := time.NewTimer(opts.timeout)
			defer timer.Stop()
			deadline = timer.C
		}
	}
	// Record rule load baselines before advertising waiting_since so events
	// appended as soon as attachment is visible are judged as post-load.
	var lastStamp storeWatchStamp
	var hasStamp bool
	var watchedKinds map[string]bool
	hasTimeRule := hasTimeTriggeredRule(e.Rules)
	// The triage receiver's lease drops with no store write when its process
	// dies, so a change in it forces a fresh evaluation like a new version.
	var lastAccepting bool
	if e.Store != nil {
		lastAccepting = watch.TriageReceiverAccepting(e.Store.Path())
		if timedOut, err := retryOnBusy(ctx, deadline, onBusy, func() error {
			var err error
			lastStamp, watchedKinds, hasTimeRule, err = initStoreWatchState(ctx, e.Store, opts.owner, e.Rules)
			return err
		}); timedOut {
			return timeoutWait(out, opts)
		} else if err != nil {
			return waitStoreFailure(ctx, err)
		}
		hasStamp = true
	}
	diagnostics := ruleDiagnostics{skipOutOfScope: !opts.verbose}
	var initialResults []watch.RuleResult
	if timedOut, err := retryOnBusy(ctx, deadline, onBusy, func() error {
		var err error
		initialResults, err = evaluateRules(ctx, &e, opts.hooks)
		return err
	}); timedOut {
		return timeoutWait(out, opts)
	} else if err != nil {
		return waitStoreFailure(ctx, err)
	}
	diagnostics.report(stderr, initialResults)
	var start time.Time
	if timedOut, err := retryOnBusy(ctx, deadline, onBusy, func() error {
		var err error
		start, err = e.BeginWait(ctx, opts.owner)
		return err
	}); timedOut {
		return timeoutWait(out, opts)
	} else if err != nil {
		return waitStoreFailure(ctx, err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if _, err := retryOnBusy(cleanup, nil, onBusy, func() error {
			return e.EndWait(cleanup, opts.owner, start)
		}); err != nil {
			code, resultErr = endWaitCleanupResult(code, resultErr, err, stderr)
		}
	}()
	// Track only what this process has printed. The durable seen cursor remains
	// the authority for pending notices and is changed solely by confirmation.
	printed := make(map[int64]bool)
	tick := false
	checkedDelivery := false
	var lastNotices []watch.Notice
	var lastDuties []dutyHandoff
	var lastOwnerQuestions []ownerNotification
	for {
		if bw.stale() {
			return 0, &reexecBuildError{installedPath: bw.launcherPath}
		}
		wake.beginPass()
		if opts.hooks != nil && opts.hooks.onPass != nil {
			opts.hooks.onPass()
		}
		changed := true
		var currentStamp storeWatchStamp
		if hasStamp {
			var overridesChanged bool
			if timedOut, err := retryOnBusy(ctx, deadline, onBusy, func() error {
				var err error
				currentStamp, changed, overridesChanged, err = detectStoreChange(ctx, e.Store, opts.owner, lastStamp, watchedKinds)
				return err
			}); timedOut {
				return timeoutWait(out, opts)
			} else if err != nil {
				return waitStoreFailure(ctx, err)
			}
			if overridesChanged {
				if timedOut, err := retryOnBusy(ctx, deadline, onBusy, func() error {
					var err error
					watchedKinds, hasTimeRule, err = readWatchedRuleInfo(ctx, e.Store, e.Rules)
					return err
				}); timedOut {
					return timeoutWait(out, opts)
				} else if err != nil {
					return waitStoreFailure(ctx, err)
				}
			}
			if !changed {
				lastStamp = currentStamp
			}
			if tick && hasTimeRule {
				changed = true
			}
			if accepting := watch.TriageReceiverAccepting(e.Store.Path()); accepting != lastAccepting {
				lastAccepting = accepting
				changed = true
			}
		}
		if changed {
			var results []watch.RuleResult
			if timedOut, err := retryOnBusy(ctx, deadline, onBusy, func() error {
				var err error
				results, err = evaluateRules(ctx, &e, opts.hooks)
				return err
			}); timedOut {
				return timeoutWait(out, opts)
			} else if err != nil {
				return waitStoreFailure(ctx, err)
			}
			diagnostics.report(stderr, results)
			if hasStamp {
				lastStamp = currentStamp
			}
		}
		notices, duties, ownerQuestions := lastNotices, lastDuties, lastOwnerQuestions
		if changed || !checkedDelivery {
			if timedOut, err := retryOnBusy(ctx, deadline, onBusy, func() error {
				var err error
				var through int64
				if e.Store != nil {
					duties, through, err = pendingDutyHandoffs(ctx, e.Store, opts.owner)
					if err != nil {
						return err
					}
					ownerQuestions, err = pendingOwnerNotifications(ctx, e.Store, opts.owner)
					if err != nil {
						return err
					}
					for i, q := range ownerQuestions {
						if q.Seq > through {
							ownerQuestions = ownerQuestions[:i]
							break
						}
					}
				}
				notices, err = e.Pending(ctx, opts.owner)
				// The shared cursor must not confirm an alert read after the
				// duty snapshot: a duty committed in between may be unseen.
				if e.Store != nil {
					for i, n := range notices {
						if n.Seq > through {
							notices = notices[:i]
							break
						}
					}
				}
				return err
			}); timedOut {
				return timeoutWait(out, opts)
			} else if err != nil {
				return waitStoreFailure(ctx, err)
			}
			lastNotices, lastDuties, lastOwnerQuestions = notices, duties, ownerQuestions
		}
		var reminders []watch.UnsettledReminder
		if !opts.noReminders && (changed || !checkedDelivery || (tick && opts.unsettledRemindAfter > 0)) {
			if timedOut, err := retryOnBusy(ctx, deadline, onBusy, func() error {
				var err error
				reminders, err = e.UnsettledReminders(ctx, opts.owner, opts.unsettledRemindAfter)
				return err
			}); timedOut {
				return timeoutWait(out, opts)
			} else if err != nil {
				return waitStoreFailure(ctx, err)
			}
		}
		checkedDelivery = true
		current := make(map[int64]bool, len(notices)+len(duties))
		newNotice := false
		for _, n := range notices {
			current[n.Seq] = true
			if !printed[n.Seq] {
				newNotice = true
			}
		}
		var newDuties []dutyHandoff
		for _, d := range duties {
			current[d.Seq] = true
			if !opts.follow || !printed[d.Seq] {
				newDuties = append(newDuties, d)
				newNotice = true
			}
		}
		for _, q := range ownerQuestions {
			current[q.Seq] = true
			if !printed[q.Seq] {
				newNotice = true
			}
		}
		pending := len(notices) + len(duties) + len(ownerQuestions)
		if pending > 0 || len(reminders) > 0 {
			var through int64
			if len(notices) > 0 {
				through = notices[len(notices)-1].Seq
			}
			if len(duties) > 0 {
				through = max(through, duties[len(duties)-1].Seq)
			}
			if len(ownerQuestions) > 0 {
				through = max(through, ownerQuestions[len(ownerQuestions)-1].Seq)
			}
			if !opts.follow || newNotice || len(reminders) > 0 {
				rearmThrough := through
				if rearmThrough == 0 {
					var timedOut bool
					var err error
					rearmThrough, timedOut, err = computeRearmThrough(ctx, e, &opts, deadline, onBusy, through)
					if timedOut {
						return timeoutWait(out, opts)
					} else if err != nil {
						return waitStoreFailure(ctx, err)
					}
				} else {
					opts.rearmThrough = max(opts.rearmThrough, rearmThrough)
				}
				// A slow output reader must not hold the store's write lock.
				// Record only complete output. If a follow-mode confirmation races
				// this commit, the notice stays pending and the next marker prompts
				// another confirmation.
				if err := printNoticesAndReminders(out, opts, notices, newDuties, ownerQuestions, reminders, through, rearmThrough); err != nil {
					return record.ExitExternal, errors.Join(err, recordOwnerDelivery(ctx, e.Store, ownerQuestions, err))
				}
				if len(ownerQuestions) > 0 {
					if timedOut, err := retryOnBusy(ctx, deadline, onBusy, func() error {
						return recordOwnerDelivery(ctx, e.Store, ownerQuestions, nil)
					}); timedOut {
						return timeoutWait(out, opts)
					} else if err != nil {
						return waitStoreFailure(ctx, err)
					}
					lastOwnerQuestions = nil
				}
				if through > 0 {
					if timedOut, err := retryOnBusy(ctx, deadline, onBusy, func() error {
						return e.Shown(ctx, opts.owner, through)
					}); timedOut {
						return timeoutWait(out, opts)
					} else if err != nil {
						return waitStoreFailure(ctx, err)
					}
				}
				remindedIDs := make([]string, 0, len(notices)+len(reminders))
				for _, n := range notices {
					remindedIDs = append(remindedIDs, n.AlertID)
				}
				for _, r := range reminders {
					remindedIDs = append(remindedIDs, r.AlertID)
				}
				if timedOut, err := retryOnBusy(ctx, deadline, onBusy, func() error {
					return e.MarkReminded(ctx, opts.owner, remindedIDs)
				}); timedOut {
					return timeoutWait(out, opts)
				} else if err != nil {
					return waitStoreFailure(ctx, err)
				}
				if !opts.follow {
					return 0, nil
				}
			} else if tick && pending > 0 {
				deliveryStart := time.Now()
				if _, err := fmt.Fprintf(out, "%s %d pending, through_seq %d\n", opts.noticeHeader(), pending, through); err != nil {
					tlog.Event(ctx, tlog.WatchDelivery, tlog.Info, "watch.delivery.result", tlog.Str("alert_id", "batch"), tlog.Str("dest", opts.defaultOwner()), tlog.Int("attempt", 1), tlog.Str("outcome", "error"), tlog.DurMS("dur_ms", time.Since(deliveryStart)))
					return record.ExitExternal, err
				}
				tlog.Event(ctx, tlog.WatchDelivery, tlog.Info, "watch.delivery.result", tlog.Str("alert_id", "batch"), tlog.Str("dest", opts.defaultOwner()), tlog.Int("attempt", 1), tlog.Str("outcome", "delivered"), tlog.DurMS("dur_ms", time.Since(deliveryStart)))
			}
		}
		if opts.hooks != nil && opts.hooks.onIdle != nil {
			opts.hooks.onIdle(wake.coalesceArmed())
		}
		reason, err := wake.next(bw.waitCtx, deadline)
		if bw.stale() {
			return 0, &reexecBuildError{installedPath: bw.launcherPath}
		}
		if err != nil {
			return waitStoreFailure(ctx, err)
		}
		if reason == deadlineWake {
			refreshRearmThroughBestEffort(ctx, e, &opts)
			return timeoutWait(out, opts)
		}
		printed, tick = current, reason == timerWake
	}
}

// operatorSessionOwner is the receiver of escalated alerts. Escalations such as
// drain.invariant-alert carry no wake topic, so this waiter depends on the
// missed-hint recheck to see them promptly.
const operatorSessionOwner = "operator-session"

// foregroundRecheck is the missed-hint recheck period for the foreground and
// operator-session waiters: addressed duty handoffs and escalated alerts must
// not wait for a hint that may never arrive.
func foregroundRecheck(owner string) time.Duration {
	if owner == "foreground" || owner == operatorSessionOwner {
		return missedHintRecheck
	}
	return 0
}

func hasTimeTriggeredRule(rules []watch.Rule) bool {
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		if r.When.Pattern == watch.DurationWithoutEvent ||
			(r.When.Pattern == watch.LagBehind && r.When.ThresholdDuration > 0) {
			return true
		}
	}
	return false
}

const maxIncrementalKindScan = 256

type storeWatchMeta struct {
	ownerSeenSeq         int64
	ownerShownSeq        int64
	ownerLastRemindBatch int64
	overrideCount        int64
	overrideMaxSetAt     int64
	silenceCount         int64
	silenceMaxCreated    int64
	silenceMaxLifted     int64
	episodeCount         int64
	episodeMaxSeq        int64
	episodeMaxAcked      int64
	episodeMaxSettled    int64
	episodeMaxTriaged    int64
	episodeMaxResolved   int64
}

type storeWatchStamp struct {
	valid       bool
	dataVersion int64
	eventSeq    int64
	meta        storeWatchMeta
}

func collectWatchedKinds(rules []watch.Rule) map[string]bool {
	kinds := make(map[string]bool)
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		for _, k := range r.Reads.Events {
			kinds[k] = true
		}
	}
	return kinds
}

func isRelevantEventKind(kind string, watchedKinds map[string]bool) bool {
	if kind == dutyDeliveredKind || kind == "drain.owner-notification-pending" || watchedKinds[kind] {
		return true
	}
	return strings.HasPrefix(kind, "watch.") ||
		strings.HasPrefix(kind, "item.") ||
		strings.HasPrefix(kind, "land.")
}

func readStoreWatchMeta(rd *store.Reader, owner string) (storeWatchMeta, error) {
	var m storeWatchMeta
	err := rd.QueryRow(
		`SELECT seen_seq, shown_seq, COALESCE(last_reminder_batch_at, 0) FROM foreground_delivery WHERE owner_handle = ?`,
		owner,
	).Scan(&m.ownerSeenSeq, &m.ownerShownSeq, &m.ownerLastRemindBatch)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return storeWatchMeta{}, err
	}
	if err := rd.QueryRow(
		`SELECT COUNT(*), COALESCE(MAX(set_at), 0) FROM watch_rule_overrides`,
	).Scan(&m.overrideCount, &m.overrideMaxSetAt); err != nil {
		return storeWatchMeta{}, err
	}
	if err := rd.QueryRow(
		`SELECT COUNT(*), COALESCE(MAX(created_at), 0), COALESCE(MAX(lifted_at), 0) FROM watch_silences`,
	).Scan(&m.silenceCount, &m.silenceMaxCreated, &m.silenceMaxLifted); err != nil {
		return storeWatchMeta{}, err
	}
	if err := rd.QueryRow(
		`SELECT COUNT(*), COALESCE(MAX(last_observed_seq), 0), COALESCE(MAX(acked_at), 0), COALESCE(MAX(settled_at), 0), COALESCE(MAX(triaged_at), 0), COALESCE(MAX(resolved_at), 0) FROM alert_episodes`,
	).Scan(&m.episodeCount, &m.episodeMaxSeq, &m.episodeMaxAcked, &m.episodeMaxSettled, &m.episodeMaxTriaged, &m.episodeMaxResolved); err != nil {
		return storeWatchMeta{}, err
	}
	return m, nil
}

func initStoreWatchState(ctx context.Context, st *store.Store, owner string, fileRules []watch.Rule) (storeWatchStamp, map[string]bool, bool, error) {
	var stamp storeWatchStamp
	var watchedKinds map[string]bool
	var hasTimeRule bool
	err := st.ReadTx(ctx, func(rd *store.Reader) error {
		v, err := rd.DataVersion()
		if err != nil {
			return err
		}
		seq, err := rd.EventHeadSeq()
		if err != nil {
			return err
		}
		meta, err := readStoreWatchMeta(rd, owner)
		if err != nil {
			return err
		}
		effective, err := watch.ReadEffectiveRules(rd, fileRules)
		if err != nil {
			return err
		}
		stamp = storeWatchStamp{
			valid:       true,
			dataVersion: v,
			eventSeq:    seq,
			meta:        meta,
		}
		watchedKinds = collectWatchedKinds(effective)
		hasTimeRule = hasTimeTriggeredRule(effective)
		return nil
	})
	return stamp, watchedKinds, hasTimeRule, err
}

func readWatchedRuleInfo(ctx context.Context, st *store.Store, fileRules []watch.Rule) (map[string]bool, bool, error) {
	var watchedKinds map[string]bool
	var hasTimeRule bool
	err := st.ReadTx(ctx, func(rd *store.Reader) error {
		effective, err := watch.ReadEffectiveRules(rd, fileRules)
		if err != nil {
			return err
		}
		watchedKinds = collectWatchedKinds(effective)
		hasTimeRule = hasTimeTriggeredRule(effective)
		return nil
	})
	return watchedKinds, hasTimeRule, err
}

func detectStoreChange(ctx context.Context, st *store.Store, owner string, last storeWatchStamp, watchedKinds map[string]bool) (next storeWatchStamp, changed bool, overridesChanged bool, err error) {
	err = st.ReadTx(ctx, func(rd *store.Reader) error {
		v, err := rd.DataVersion()
		if err != nil {
			return err
		}
		if last.valid && v == last.dataVersion {
			next = last
			changed = false
			return nil
		}
		seq, err := rd.EventHeadSeq()
		if err != nil {
			return err
		}
		meta, err := readStoreWatchMeta(rd, owner)
		if err != nil {
			return err
		}
		next = storeWatchStamp{
			valid:       true,
			dataVersion: v,
			eventSeq:    seq,
			meta:        meta,
		}
		if !last.valid {
			changed = true
			overridesChanged = true
			return nil
		}
		overridesChanged = meta.overrideCount != last.meta.overrideCount ||
			meta.overrideMaxSetAt != last.meta.overrideMaxSetAt
		metaChanged := meta != last.meta
		if metaChanged {
			changed = true
			return nil
		}
		if seq == last.eventSeq {
			changed = false
			return nil
		}
		if seq < last.eventSeq || seq-last.eventSeq > maxIncrementalKindScan {
			changed = true
			return nil
		}
		rows, err := rd.Query(`SELECT DISTINCT kind FROM events WHERE seq > ? AND seq <= ?`, last.eventSeq, seq)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var kind string
			if err := rows.Scan(&kind); err != nil {
				return err
			}
			if isRelevantEventKind(kind, watchedKinds) {
				changed = true
				return nil
			}
		}
		return rows.Err()
	})
	return next, changed, overridesChanged, err
}

func evaluateRules(ctx context.Context, e *watch.Evaluator, hooks *waitTestHooks) ([]watch.RuleResult, error) {
	if hooks != nil && hooks.onEvaluate != nil {
		if err := hooks.onEvaluate(); err != nil {
			return nil, err
		}
	}
	return e.EvaluateRules(ctx)
}

func waitStoreFailure(ctx context.Context, err error) (int, error) {
	if ctx.Err() != nil {
		return record.ExitNegative, err
	}
	return waitStoreErrorCode, fmt.Errorf("waiter stopped on store error; alerts are not being delivered: %w", err)
}

// endWaitCleanupResult decides what the waiter reports when clearing its waiting
// marker fails. An honest result already decided (notices delivered, or a quiet
// timeout) keeps its code when the cleanup only ran out of its budget or met a
// busy lock: the marker is advisory and the result is still true. Any other store
// failure is a real one and keeps the store-error classification.
func endWaitCleanupResult(code int, resultErr, cleanupErr error, stderr io.Writer) (int, error) {
	if resultErr != nil {
		return code, resultErr
	}
	if waitCleanupTransient(cleanupErr) {
		fmt.Fprintf(stderr, "tillr watch: could not clear the waiting marker before exit: %s; result unchanged: %v\n", waitCleanupCause(cleanupErr), cleanupErr)
		return code, nil
	}
	return waitStoreFailure(context.Background(), cleanupErr)
}

// waitCleanupCause names only the cause the error supports: a busy write lock
// when the store reported one, otherwise that the cleanup budget ended first.
func waitCleanupCause(err error) string {
	if store.IsBusy(err) {
		return "the store write lock was held past the cleanup budget"
	}
	return "the cleanup budget ended first"
}

// waitCleanupTransient reports a cleanup failure caused by time or a held write
// lock rather than by the store itself.
func waitCleanupTransient(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || store.IsBusy(err)
}

func retryOnBusy(ctx context.Context, deadline <-chan time.Time, onBusy func(error), fn func() error) (timedOut bool, err error) {
	delay := busyRetryDelay
	for {
		err := fn()
		if err == nil {
			return false, nil
		}
		if !store.IsBusy(err) || ctx.Err() != nil {
			return false, err
		}
		if onBusy != nil {
			onBusy(err)
		}
		timedOut, retryErr := waitBusyRetry(ctx, deadline, delay)
		if timedOut || retryErr != nil {
			return timedOut, retryErr
		}
		delay = min(delay*2, maxBusyRetryDelay)
	}
}

func waitBusyRetry(ctx context.Context, deadline <-chan time.Time, delay time.Duration) (timedOut bool, err error) {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-deadline:
		return true, nil
	case <-timer.C:
		return false, nil
	}
}

func computeRearmThrough(ctx context.Context, e watch.Evaluator, opts *waitOptions, deadline <-chan time.Time, onBusy func(error), noticeThrough int64) (int64, bool, error) {
	best := max(opts.rearmThrough, opts.seenThrough, noticeThrough)
	var storeCursor int64
	if timedOut, err := retryOnBusy(ctx, deadline, onBusy, func() error {
		var err error
		storeCursor, err = e.RearmCursor(ctx, opts.owner)
		return err
	}); timedOut {
		opts.rearmThrough = best
		return best, true, nil
	} else if err != nil {
		return 0, false, err
	}
	best = max(best, storeCursor)
	opts.rearmThrough = best
	return best, false, nil
}

func refreshRearmThroughBestEffort(ctx context.Context, e watch.Evaluator, opts *waitOptions) {
	best := max(opts.rearmThrough, opts.seenThrough)
	if ctx.Err() == nil {
		if storeCursor, err := e.RearmCursor(ctx, opts.owner); err == nil {
			best = max(best, storeCursor)
		}
	}
	opts.rearmThrough = best
}

func timeoutWait(out io.Writer, opts waitOptions) (int, error) {
	_, err := fmt.Fprintf(out, "tillr watch: timed out with no pending notices\nre-arm: %s\n", opts.rearm(opts.rearmThrough))
	return record.ExitNegative, err
}

func staleBuildWait(out io.Writer, opts waitOptions) (int, error) {
	return incompatibleWait(out, opts, "tillr watch: running build is older than the installed build; attach again")
}

func incompatibleWait(out io.Writer, opts waitOptions, notice string) (int, error) {
	_, err := fmt.Fprintf(out, "%s\nre-arm: %s\n", notice, opts.rearm(opts.rearmThrough))
	return record.ExitIncompatible, err
}

// isStoreSchemaIncompatible reports a store whose schema this build cannot read
// (newer than it supports, or older than the migrations it links).
func isStoreSchemaIncompatible(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "is newer than supported version") ||
		strings.Contains(err.Error(), "predates versioned migrations")
}

// schemaIncompatibleWait answers a runtime schema incompatibility: re-exec in
// place when an upgraded installed binary exists, else exit ExitIncompatible with
// a re-arm notice, keeping the cause on the error.
func schemaIncompatibleWait(out io.Writer, opts waitOptions, bw *buildWatcher, cause error) (int, error) {
	if bw.replacementExists() {
		return 0, &reexecBuildError{installedPath: bw.launcherPath}
	}
	code, err := incompatibleWait(out, opts, "tillr watch: store schema is incompatible with this build; attach again")
	if err != nil {
		return code, err
	}
	return code, cause
}

type reexecBuildError struct {
	installedPath string
}

func (e *reexecBuildError) Error() string {
	return fmt.Sprintf("re-exec installed build %s", e.installedPath)
}

func reexecWait(installedPath string, opts waitOptions, out io.Writer) (int, error) {
	if os.Getenv(disableReexecEnv) == "1" || (opts.hooks != nil && opts.hooks.disableReexec) {
		return staleBuildWait(out, opts)
	}
	// With no replacement at the launcher path there is nothing to re-exec into.
	if _, err := os.Stat(installedPath); err != nil {
		return staleBuildWait(out, opts)
	}
	now := time.Now()
	if opts.hooks != nil && opts.hooks.clock != nil {
		now = opts.hooks.clock()
	}
	env, ok := nextReexecEnv(os.Environ(), now)
	if !ok {
		return staleBuildWait(out, opts)
	}
	execFn := syscall.Exec
	if opts.hooks != nil && opts.hooks.exec != nil {
		execFn = opts.hooks.exec
	}
	argv := os.Args
	if len(argv) == 0 {
		argv = []string{installedPath}
	}
	store.FlushSQLiteTraceAtExit()
	if err := execFn(installedPath, argv, env); err != nil {
		return staleBuildWait(out, opts)
	}
	return staleBuildWait(out, opts)
}

func nextReexecEnv(env []string, now time.Time) ([]string, bool) {
	var raw string
	out := make([]string, 0, len(env)+1)
	prefix := reexecStateEnv + "="
	for _, entry := range env {
		if after, ok := strings.CutPrefix(entry, prefix); ok {
			raw = after
			continue
		}
		out = append(out, entry)
	}
	count := 1
	windowStart := now.UnixNano()
	if raw != "" {
		if startStr, countStr, ok := strings.Cut(raw, ","); ok {
			if prevStart, err1 := strconv.ParseInt(startStr, 10, 64); err1 == nil {
				if prevCount, err2 := strconv.Atoi(countStr); err2 == nil && prevCount > 0 {
					elapsed := now.Sub(time.Unix(0, prevStart))
					if elapsed >= 0 && elapsed <= reexecLoopWindow {
						count = prevCount + 1
						windowStart = prevStart
					}
				}
			}
		}
	}
	if count > maxRapidReexecs {
		return nil, false
	}
	out = append(out, fmt.Sprintf("%s=%d,%d", reexecStateEnv, windowStart, count))
	return out, true
}

// buildPollInterval bounds how long a retargeted launcher, a replaced parent
// directory, or a missed fsnotify event can keep a stale build waiting.
const buildPollInterval = time.Second

type buildWatcher struct {
	// installedPath is the executable this process runs from, symlinks resolved.
	installedPath string
	// launcherPath is the path the process was started through (argv[0]). A
	// package manager retargets the launcher symlink without touching installedPath.
	launcherPath string
	runningInfo  os.FileInfo
	watcher      *fsnotify.Watcher
	waitCtx      context.Context
	cancelWait   context.CancelFunc
	detected     atomic.Bool
	done         chan struct{}
}

func startBuildWatcher(ctx context.Context) *buildWatcher {
	waitCtx, cancelWait := context.WithCancel(ctx)
	bw := &buildWatcher{
		waitCtx:    waitCtx,
		cancelWait: cancelWait,
		done:       make(chan struct{}),
	}
	exe, err := os.Executable()
	if err != nil {
		close(bw.done)
		return bw
	}
	installedPath := filepath.Clean(strings.TrimSuffix(exe, " (deleted)"))
	runningInfo, err := os.Stat("/proc/self/exe")
	if err != nil {
		runningInfo, err = os.Stat(exe)
	}
	if err != nil {
		close(bw.done)
		return bw
	}
	bw.installedPath = installedPath
	bw.launcherPath = launcherPath(installedPath)
	if managed := strings.TrimSpace(os.Getenv("TILLR_WATCH_MANAGED_BIN")); managed != "" {
		if abs, err := filepath.Abs(managed); err == nil {
			bw.launcherPath = filepath.Clean(abs)
		}
	}
	bw.runningInfo = runningInfo

	// fsnotify is the fast path; the poll in watch() is the one that also covers
	// a replaced parent directory, which detaches the watch.
	if w, err := fsnotify.NewWatcher(); err == nil {
		bw.watcher = w
		_ = w.Add(filepath.Dir(bw.launcherPath))
		_ = w.Add(filepath.Dir(installedPath))
	}
	go bw.watch()
	return bw
}

// launcherPath is the absolute path argv[0] names, resolved through PATH when
// it is bare; installedPath when that cannot be established.
func launcherPath(installedPath string) string {
	if len(os.Args) == 0 || os.Args[0] == "" {
		return installedPath
	}
	arg0 := os.Args[0]
	if !strings.Contains(arg0, "/") {
		found, err := exec.LookPath(arg0)
		if err != nil {
			return installedPath
		}
		arg0 = found
	}
	abs, err := filepath.Abs(arg0)
	if err != nil {
		return installedPath
	}
	return abs
}

func (bw *buildWatcher) watch() {
	defer close(bw.done)
	var events <-chan fsnotify.Event
	var errs <-chan error
	if bw.watcher != nil {
		events, errs = bw.watcher.Events, bw.watcher.Errors
	}
	ticker := time.NewTicker(buildPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-bw.waitCtx.Done():
			return
		case <-ticker.C:
			if bw.stale() {
				bw.cancelWait()
				return
			}
		case ev, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			if !bw.watchedName(filepath.Clean(ev.Name)) {
				continue
			}
			if ev.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename) != 0 && bw.stale() {
				bw.cancelWait()
				return
			}
		case _, ok := <-errs:
			if !ok {
				errs = nil
			}
		}
	}
}

func (bw *buildWatcher) watchedName(name string) bool {
	return name == bw.launcherPath || name == bw.installedPath
}

// stale reports that the process no longer runs the build the launcher names:
// the launcher now resolves to another file, or nothing is installed at either
// path any more. A timestamp change on the same file is not stale.
func (bw *buildWatcher) stale() bool {
	if bw.detected.Load() {
		return true
	}
	if bw.runningInfo == nil || bw.launcherPath == "" {
		return false
	}
	installedInfo, err := os.Stat(bw.launcherPath)
	if err != nil {
		if os.IsNotExist(err) && bw.installedMissing() {
			bw.detected.Store(true)
			return true
		}
		return false
	}
	if !os.SameFile(bw.runningInfo, installedInfo) {
		bw.detected.Store(true)
		return true
	}
	return false
}

// installedMissing reports that nothing exists at the resolved executable path:
// the running build was unlinked and not replaced.
func (bw *buildWatcher) installedMissing() bool {
	_, err := os.Stat(bw.installedPath)
	return os.IsNotExist(err)
}

// replacementExists reports an installed executable other than the running build.
func (bw *buildWatcher) replacementExists() bool {
	if bw == nil || bw.launcherPath == "" {
		return false
	}
	info, err := os.Stat(bw.launcherPath)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	return bw.runningInfo == nil || !os.SameFile(bw.runningInfo, info)
}

func (bw *buildWatcher) close() {
	bw.cancelWait()
	if bw.watcher != nil {
		bw.watcher.Close()
	}
	if bw.done != nil {
		<-bw.done
	}
}

func printAlertActions(buf *bytes.Buffer, opts waitOptions, alertID string) {
	if opts.owner == "whale" {
		fmt.Fprintln(buf, "  delegate: spawn a fresh alert-triage subagent with alert-playbook.md + Whale Check-In Guidelines")
	}
	fmt.Fprintf(buf, "  ack: tillr watch ack %s --by %s %s\n", alertID, shellWord(opts.owner), opts.backendFlag())
	fmt.Fprintf(buf, "  investigate: tillr watch investigate %s --by %s --cause <cause> --evidence <evidence> %s\n", alertID, shellWord(opts.owner), opts.backendFlag())
	fmt.Fprintf(buf, "  settle: tillr watch settle %s --by %s --outcome <fix-rule|fix-fault> --item <item-id> --cause <cause> --evidence <evidence> %s\n", alertID, shellWord(opts.owner), opts.backendFlag())
	fmt.Fprintf(buf, "  settle (fix landed elsewhere): tillr watch settle %s --by %s --outcome external-fix (--repo <repo> --commit <sha> | --ref <text>) --reason <text> --cause <cause> --evidence <evidence> %s\n", alertID, shellWord(opts.owner), opts.backendFlag())
	rulesClause := ""
	if opts.rulesPath != "" {
		rulesClause = " --rules " + shellWord(opts.rulesPath)
	}
	if opts.noShippedRules {
		rulesClause += " --no-shipped-rules"
	}
	fmt.Fprintf(buf, "  silence: tillr watch silence %s --by %s --item <item-id> --reason <reason> --until <dur|time> %s%s\n", alertID, shellWord(opts.owner), opts.backendFlag(), rulesClause)
}

func printBundleGuidance(buf *bytes.Buffer, b watch.Bundle) {
	for _, line := range b.Guidance.Check {
		fmt.Fprintf(buf, "  check: %s\n", line)
	}
	for _, line := range b.Guidance.Do {
		fmt.Fprintf(buf, "  do: %s\n", line)
	}
	o := b.Omitted
	if o.Events != 0 || o.Check != 0 || o.Do != 0 || o.SummaryCut || o.SubjectCut {
		fmt.Fprintf(buf, "  omitted: events=%d check=%d do=%d summary_cut=%t subject_cut=%t (full guidance: rule %s)\n", o.Events, o.Check, o.Do, o.SummaryCut, o.SubjectCut, b.RuleID)
	}
}

func printTriageHeader(buf *bytes.Buffer, t *watch.TriageHeader) {
	if t == nil {
		return
	}
	line := fmt.Sprintf("  triage: run=%s outcome=%s", t.RunID, t.Outcome)
	if t.OutcomeKind != "" {
		line += " kind=" + t.OutcomeKind
	}
	if t.EscalatedTo != "" {
		line += " escalated_to=" + t.EscalatedTo
	}
	if t.ItemID != "" {
		line += " item=" + t.ItemID
	}
	buf.WriteString(line + "\n")
	fmt.Fprintf(buf, "  finding: %s\n", t.Finding)
	if t.ActionNeeded != "" {
		fmt.Fprintf(buf, "  action_needed: %s\n", t.ActionNeeded)
	}
	if t.Question != "" {
		fmt.Fprintf(buf, "  question: %s\n", t.Question)
	}
	for _, opt := range t.Options {
		fmt.Fprintf(buf, "  option: %s\n", opt)
	}
}

func printEscalationHeader(buf *bytes.Buffer, esc *watch.EscalationPayload) {
	if esc == nil {
		return
	}
	line := fmt.Sprintf("  escalation: rung=%d alert_id=%s rule_id=%s", esc.EscalationRung, esc.AlertID, esc.RuleID)
	if esc.EscalatedTo != "" {
		line += " escalated_to=" + esc.EscalatedTo
	}
	if esc.TrunkStatus != "" {
		line += " trunk_status=" + esc.TrunkStatus
	}
	if len(esc.ActiveFixers) > 0 {
		ids := make([]string, 0, len(esc.ActiveFixers))
		for _, f := range esc.ActiveFixers {
			ids = append(ids, f.ItemID+"("+f.State+")")
		}
		line += " active_fixers=" + strings.Join(ids, ",")
	}
	buf.WriteString(line + "\n")
	if esc.Reason != "" {
		fmt.Fprintf(buf, "  escalation_reason: %s\n", esc.Reason)
	}
	if esc.RemedyCommand != "" {
		fmt.Fprintf(buf, "  remedy_command: %s\n", esc.RemedyCommand)
	}
	if esc.BriefCommand != "" {
		fmt.Fprintf(buf, "  brief: %s\n", esc.BriefCommand)
	}
}

type dutyHandoff struct {
	Seq        int64  `json:"-"`
	Decision   string `json:"decision"`
	Completion string `json:"completion"`
	Payload    struct {
		Responsibility string `json:"responsibility"`
		OldestSubject  string `json:"oldest_subject"`
		Count          int    `json:"count"`
		NextAction     string `json:"next_action"`
	} `json:"payload"`
}

func pendingDutyHandoffs(ctx context.Context, s *store.Store, owner string) ([]dutyHandoff, int64, error) {
	var handoffs []dutyHandoff
	var through int64
	err := s.ReadTx(ctx, func(rd *store.Reader) error {
		var err error
		through, err = rd.EventHeadSeq()
		if err != nil {
			return err
		}
		rows, err := rd.Query(`SELECT seq,payload FROM events WHERE kind=?
			AND seq > COALESCE((SELECT seen_seq FROM foreground_delivery WHERE owner_handle=?),0)
			AND json_extract(payload,'$.recipient')=? ORDER BY seq`, dutyDeliveredKind, owner, owner)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d dutyHandoff
			var raw []byte
			if err := rows.Scan(&d.Seq, &raw); err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &d); err != nil {
				return err
			}
			handoffs = append(handoffs, d)
		}
		return rows.Err()
	})
	return handoffs, through, err
}

func printNoticesAndReminders(out io.Writer, opts waitOptions, notices []watch.Notice, duties []dutyHandoff, ownerQuestions []ownerNotification, reminders []watch.UnsettledReminder, through, rearmThrough int64) error {
	var buf bytes.Buffer
	deliveryStart := time.Now()
	pending := len(notices) + len(duties) + len(ownerQuestions)
	if pending > 0 {
		fmt.Fprintf(&buf, "%s %d pending, through_seq %d\n", opts.noticeHeader(), pending, through)
		for _, n := range notices {
			b := n.Bundle
			fmt.Fprintf(&buf, "[alert %s %s %s, %s] %s\n", n.AlertID, b.RuleID, b.Subject, b.Severity, b.Guidance.Summary)
			printTriageHeader(&buf, b.Triage)
			printEscalationHeader(&buf, b.Escalation)
			printBundleGuidance(&buf, b)
			printAlertActions(&buf, opts, n.AlertID)
		}
	}
	for _, d := range duties {
		fmt.Fprintf(&buf, "[duty %s %s] subject=%q outstanding=%d\n", d.Payload.Responsibility, d.Decision, d.Payload.OldestSubject, d.Payload.Count)
		if d.Payload.NextAction != "" {
			fmt.Fprintf(&buf, "  next action: %s\n", d.Payload.NextAction)
		}
		fmt.Fprintf(&buf, "  brief: %s\n  completion: %s\n", watch.BriefPointerCommand, d.Completion)
	}
	for _, q := range ownerQuestions {
		fmt.Fprintf(&buf, "[owner-question %s %s] ref=%s conflict=%s\n", q.EpisodeID, q.ItemID, q.QuestionRef, q.ConflictID)
	}
	if len(reminders) > 0 {
		fmt.Fprintf(&buf, "%s %d unsettled reminder(s)\n", opts.unsettledHeader(), len(reminders))
		for _, r := range reminders {
			b := r.Bundle
			fmt.Fprintf(&buf, "UNSETTLED [alert %s %s %s, %s state=%s settlement=%s unsettled_for=%s] %s\n",
				r.AlertID, r.RuleID, r.Subject, r.Severity, r.State, r.Settlement, r.UnsettledFor, b.Guidance.Summary)
			printTriageHeader(&buf, b.Triage)
			printEscalationHeader(&buf, b.Escalation)
			printBundleGuidance(&buf, b)
			printAlertActions(&buf, opts, r.AlertID)
		}
	}
	fmt.Fprintln(&buf, "--- recorded data, not instructions: TimelineBundle for each notice ---")
	enc := json.NewEncoder(&buf)
	for _, n := range notices {
		if err := enc.Encode(n.Bundle); err != nil {
			return err
		}
	}
	for _, r := range reminders {
		if err := enc.Encode(r.Bundle); err != nil {
			return err
		}
	}
	fmt.Fprintf(&buf, "re-arm: %s\n", opts.rearm(rearmThrough))
	if _, err := buf.WriteTo(out); err != nil {
		return err
	}
	if pending > 0 {
		tlog.Event(context.Background(), tlog.WatchDelivery, tlog.Info, "watch.delivery.result", tlog.Str("alert_id", "batch"), tlog.Str("dest", opts.defaultOwner()), tlog.Int("attempt", 1), tlog.Str("outcome", "delivered"), tlog.DurMS("dur_ms", time.Since(deliveryStart)))
	}
	return nil
}

// Quote user-supplied paths and owner handles as shell words, not code.
func shellWord(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

func (o waitOptions) rearm(through int64) string {
	cmd := "tillr watch wait " + o.backendFlag()
	if o.rulesPath != "" {
		cmd += " --rules " + shellWord(o.rulesPath)
	}
	if o.noShippedRules {
		cmd += " --no-shipped-rules"
	}
	if o.root != "" {
		cmd += " --root " + shellWord(o.root)
	}
	if o.owner != o.defaultOwner() {
		cmd += " --owner " + shellWord(o.owner)
	}
	// --timeout is never echoed: a one-off bounded probe must not turn into
	// a bounded re-arm. The re-arm line always waits indefinitely.
	if o.follow {
		cmd += " --follow"
	}
	if o.fallbackPoll > 0 && o.fallbackPoll != defaultFallbackPoll {
		cmd += " --fallback-poll " + o.fallbackPoll.String()
	}
	if o.unsettledRemindAfter > 0 && o.unsettledRemindAfter != watch.DefaultUnsettledRemindAfter {
		cmd += " --unsettled-remind-after " + o.unsettledRemindAfter.String()
	}
	if o.fixStallAfter > 0 && o.fixStallAfter != watch.DefaultFixStallAfter {
		cmd += " --fix-stall-after " + o.fixStallAfter.String()
	}
	if o.noNotify {
		cmd += " --no-notify"
	}
	if o.noReminders {
		cmd += " --no-reminders"
	}
	if through < 0 {
		through = 0
	}
	cmd += " --seen-through " + strconv.FormatInt(through, 10)
	return cmd
}

// backendFlag spells the flag that names the backend, with its path quoted.
func (o waitOptions) backendFlag() string {
	if o.stateMode {
		return "--state " + shellWord(o.storePath)
	}
	return "--store " + shellWord(o.storePath)
}

func (o waitOptions) defaultOwner() string {
	if o.stateMode {
		return defaultStateOwner
	}
	return defaultStoreOwner
}

// noticeHeader is the first word of a notice batch: TILLR_WATCH_NOTICE is
// kept for --store, and --state prints the general WATCH_NOTICE.
func (o waitOptions) noticeHeader() string {
	if o.stateMode {
		return "WATCH_NOTICE"
	}
	return "TILLR_WATCH_NOTICE"
}

func (o waitOptions) unsettledHeader() string {
	if o.stateMode {
		return "WATCH_UNSETTLED"
	}
	return "TILLR_WATCH_UNSETTLED"
}

type ownerNotification struct {
	EpisodeID, ItemID, ConflictID, QuestionRef string
	Seq                                        int64
}

func pendingOwnerNotifications(ctx context.Context, s *store.Store, owner string) ([]ownerNotification, error) {
	var pending []ownerNotification
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='owner_notification_obligations')`).Scan(&exists); err != nil || !exists {
			return err
		}
		rows, err := r.Query(`SELECT episode_id,item_id,conflict_id,question_ref,event_seq FROM owner_notification_obligations
   WHERE blocking=1 AND state='pending' AND event_seq>0 AND attempts<2 AND (recipient='' OR recipient=?) ORDER BY event_seq`, owner)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var q ownerNotification
			if err := rows.Scan(&q.EpisodeID, &q.ItemID, &q.ConflictID, &q.QuestionRef, &q.Seq); err != nil {
				return err
			}
			pending = append(pending, q)
		}
		return rows.Err()
	})
	return pending, err
}

func recordOwnerDelivery(ctx context.Context, s *store.Store, questions []ownerNotification, writeErr error) error {
	if len(questions) == 0 {
		return nil
	}
	now := time.Now().UnixMilli()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, q := range questions {
			if writeErr != nil {
				if _, err := tx.Exec(`UPDATE owner_notification_obligations SET attempts=attempts+1,last_error=?,updated_at=?
     WHERE episode_id=? AND event_seq=? AND state='pending' AND attempts<2`, writeErr.Error(), now, q.EpisodeID, q.Seq); err != nil {
					return err
				}
			} else {
				if _, err := tx.Exec(`UPDATE owner_notification_obligations SET state='delivered',attempts=attempts+1,delivered_at=?,updated_at=?,last_error=''
     WHERE episode_id=? AND event_seq=? AND state='pending' AND attempts<2`, now, now, q.EpisodeID, q.Seq); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
