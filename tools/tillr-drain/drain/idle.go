package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/capacity"
	"github.com/mschulkind-oss/tillr-drain/internal/dutysched"
	"github.com/mschulkind-oss/tillr-drain/internal/originreconcile"
	"github.com/mschulkind-oss/tillr-drain/internal/originwatch"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tlog"
)

type idleStateCount struct {
	state        string
	count        int
	maxUpdatedAt int64
}

// idlePlanState captures a lightweight fingerprint of every input that could
// turn an idle pass (nothing dispatchable, no live leases or workers) into a
// different plan. While unchanged, the loop skips repeated full passes and
// planDefinition scans so its own reads leave WAL checkpoints a reader-free
// moment.
type idlePlanState struct {
	disposition        idleDispositionMark // only the foreground wait loop reads or writes this
	eventSeq           int64               // guarded by idleWait.snapMu once shared with fallback actors
	itemStates         []idleStateCount
	leasedLanes        int
	runCount           int
	maxFinishedAt      int64
	trunkSHA           string
	greenSHA           string
	greenProof         string
	docsGen            int64
	gcGen              int64
	lanes              []string
	policies           []string
	held               map[string]string
	triagePending      string
	outsideWorkPending bool
	nextExpiry         time.Time
	heavyInFlight      bool
	backendWait        bool
	backendQuota       idleBackendQuota
}

func isIdleTelemetryEvent(kind, objectType string) bool {
	switch kind {
	case CheckpointNotRestartedKind, LoopPassKind, ProcessCPUKind, TmpUsageKind, StoreBusyKind,
		RunScratchProcessKind, SlotIdleKind, SlotIdleClearedKind:
		return objectType == "session"
	case CgroupPidsKind:
		return objectType == "cgroup"
	case worktreeBudgetOvershootKind:
		// The report restates disk usage, which drifts by bytes on every measurement.
		// The transition that unblocks planning is detected from the cached snapshot.
		return objectType == "loop"
	case worktreeCollectedKind:
		// Collection is a sweep output. GC refreshes the worktree snapshot itself and
		// invalidates the planner through that snapshot instead of store-head churn.
		return true
	case worktreeBudgetOvershootClearedKind:
		return objectType == "loop"
	case HeavyFaultKind:
		// A heavy fault records one failed attempt and changes no plan input, so it must not
		// wake an idle loop; the next real change still does.
		return objectType == "commit"
	case capacity.EventKind:
		return objectType == "drain"
	case ReadFaceTimingKind:
		return objectType == "read_face"
	case OriginWatchExitedKind, OriginWatchLineSkippedKind, OriginFetchFailedKind, OriginDivergedKind, OriginFastForwardedKind,
		originreconcile.CursorInitializedKind, originreconcile.CursorRewrittenKind, originreconcile.TruncatedKind:
		return objectType == "origin"
	case originreconcile.CandidateKind:
		// A candidate is advice about an open item and changes nothing in the plan.
		return objectType == "item"
	case "watch.alert.opened", "watch.alert.resolved", "watch.alert.escalated", "watch.alert.reopened",
		"watch.alert.settled", "watch.alert.acknowledged", "watch.alert.investigated":
		// The idle planner checks the eligible triage episodes separately.
		return objectType == "alert"
	case dutysched.EventDutyDecided, dutysched.EventDutyDelivered, whaleEscalationKind:
		// Whale duty records are advisory and dispatch nothing; they must not
		// keep an idle loop from staying idle.
		return objectType == "whale-duty"
	default:
		return false
	}
}

// hasNonTelemetryEventAfter reports whether any non-telemetry event was
// appended after afterSeq. Background actors use it instead of comparing raw
// head sequence numbers so concurrent idle telemetry (such as loop.pass or
// process.cpu) does not bump GCGen or spuriously wake an idle loop.
func (l *Loop) hasNonTelemetryEventAfter(ctx context.Context, afterSeq int64) (bool, error) {
	return l.hasEventAfterMatching(ctx, afterSeq, func(kind, objType string) bool {
		return !isIdleTelemetryEvent(kind, objType)
	})
}

// isActionableFrontierAdvisory reports events that change no planner, sweep, or
// sync input: idle telemetry and run heartbeats. Every other store event is
// actionable and must wake or invalidate.
func isActionableFrontierAdvisory(kind, objectType string) bool {
	return isIdleTelemetryEvent(kind, objectType) || kind == "run.activity"
}

// hasActionableEventAfter reports whether an event after afterSeq is actionable.
func (l *Loop) hasActionableEventAfter(ctx context.Context, afterSeq int64) (bool, error) {
	if l.cfg.Store == "" {
		return false, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	defer s.Close()
	var found bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, qErr := r.Query(`SELECT kind, COALESCE(object_type, ''), COALESCE(json_extract(payload,'$.phase'),'') FROM events WHERE seq > ?`, afterSeq)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		for rows.Next() {
			var kind, objType, phase string
			if scanErr := rows.Scan(&kind, &objType, &phase); scanErr != nil {
				return scanErr
			}
			if kind == "drain.heavy-progress" {
				if phase == "ended" {
					found = true
					return nil
				}
				continue
			}
			if !isActionableFrontierAdvisory(kind, objType) {
				found = true
				return nil
			}
		}
		return rows.Err()
	})
	return found, err
}

// hasEventAfterMatching reports whether any event after afterSeq satisfies match.
func (l *Loop) hasEventAfterMatching(ctx context.Context, afterSeq int64, match func(kind, objType string) bool) (bool, error) {
	if l.cfg.Store == "" {
		return false, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	defer s.Close()
	var found bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, qErr := r.Query(`SELECT kind, COALESCE(object_type, '') FROM events WHERE seq > ?`, afterSeq)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		for rows.Next() {
			var kind, objType string
			if scanErr := rows.Scan(&kind, &objType); scanErr != nil {
				return scanErr
			}
			if match(kind, objType) {
				found = true
				return nil
			}
		}
		return rows.Err()
	})
	return found, err
}

// actorFrontierAdvisory excludes noise without changing planner quota or triage wakes.
func actorFrontierAdvisory(kind, objectType string) bool {
	return isActionableFrontierAdvisory(kind, objectType) || isBackendQuotaUpdate(kind, objectType) ||
		telemetrydb.IsTier2Kind(kind) || strings.HasPrefix(kind, "watch.alert.") ||
		kind == "perf.pressure.breach" || kind == "drain.heartbeat" || kind == "run.heartbeat"
}

// trunkSweepRelevantEvent reports whether an event can change trunk
// housekeeping, proof, or landing-call reconciliation inputs. Quota polling and
// duty/checkpoint telemetry are actor-local noise; quota updates remain
// actionable for the planner by the separate isIdleTelemetryEvent predicate.
func trunkSweepRelevantEvent(kind, objectType, phase string) bool {
	switch kind {
	case HeavyFaultKind:
		// An open fault can owe a cadence-free retry even if the refs match.
		return true
	case quotaUpdatedKind, CheckpointNotRestartedKind, dutysched.EventDutyDecided:
		return false
	}
	if kind == "drain.heavy-progress" {
		return phase == "ended"
	}
	return !actorFrontierAdvisory(kind, objectType)
}

// gcSweepRelevantEvent keeps GC and worktree collection keyed to lane, run,
// item, and worktree inputs. Global backend state and actor-local telemetry do
// not change collection eligibility.
func gcSweepRelevantEvent(kind, objectType, phase string) bool {
	if !trunkSweepRelevantEvent(kind, objectType, phase) {
		return false
	}
	switch kind {
	case "land.landing", "drain.heavy-progress":
		return true
	}
	switch objectType {
	case "item", "lane", "run", "worktree":
		return true
	}
	return strings.Contains(kind, "lane") || strings.Contains(kind, "worktree")
}

// actorEventHead finds the newest event matching an actor-specific frontier.
// The descending primary-key scan stops at the first match, so ignored tail
// telemetry is cheap and never causes a full rebuild.
func (l *Loop) actorEventHead(ctx context.Context, relevant func(kind, objectType, phase string) bool) (int64, error) {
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
		rows, qErr := r.Query(`SELECT seq, kind, COALESCE(object_type, ''), COALESCE(json_extract(payload,'$.phase'),'') FROM events ORDER BY seq DESC`)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		for rows.Next() {
			var seq int64
			var kind, objectType, phase string
			if scanErr := rows.Scan(&seq, &kind, &objectType, &phase); scanErr != nil {
				return scanErr
			}
			if relevant(kind, objectType, phase) {
				head = seq
				return nil
			}
		}
		return rows.Err()
	})
	return head, err
}

// actionableEventHead returns the newest actionable event's seq, or 0 when the
// store holds none.
func (l *Loop) actionableEventHead(ctx context.Context) (int64, error) {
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
		head, readErr = actionableEventHeadWith(r)
		return readErr
	})
	return head, err
}

// actionableEventHeadWith scans the newest events first and stops at the first
// actionable one, so a run of advisory telemetry costs only its own length.
func actionableEventHeadWith(r *store.Reader) (int64, error) {
	rows, err := r.Query(`SELECT seq, kind, COALESCE(object_type, ''), COALESCE(json_extract(payload,'$.phase'),'') FROM events ORDER BY seq DESC`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int64
		var kind, objType, phase string
		if err := rows.Scan(&seq, &kind, &objType, &phase); err != nil {
			return 0, err
		}
		if kind == "drain.heavy-progress" {
			if phase == "ended" {
				return seq, nil
			}
			continue
		}
		if !isActionableFrontierAdvisory(kind, objType) {
			return seq, nil
		}
	}
	return 0, rows.Err()
}

func (l *Loop) hasStageFaults() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.stageLaunch.HasFaults()
}

func (l *Loop) heldReasonsSnapshot() map[string]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.held) == 0 {
		return nil
	}
	out := make(map[string]string, len(l.held))
	for id, h := range l.held {
		out[id] = h.reason
	}
	return out
}

// idleStoreRows is the part of the idle fingerprint read from items, lanes and
// runs: the rows a hold change, a lease or a finished run moves even when no
// event records the change.
type idleStoreRows struct {
	states        []idleStateCount
	leasedLanes   int
	runCount      int
	maxFinishedAt int64
}

func (a idleStoreRows) equal(b idleStoreRows) bool {
	return a.leasedLanes == b.leasedLanes && a.runCount == b.runCount &&
		a.maxFinishedAt == b.maxFinishedAt && slices.Equal(a.states, b.states)
}

func readIdleStoreRows(r *store.Reader) (idleStoreRows, error) {
	var rows idleStoreRows
	itemRows, err := r.Query(`SELECT state, COUNT(*), COALESCE(MAX(updated_at), 0) FROM items GROUP BY state ORDER BY state`)
	if err != nil {
		return rows, err
	}
	for itemRows.Next() {
		var sc idleStateCount
		if err := itemRows.Scan(&sc.state, &sc.count, &sc.maxUpdatedAt); err != nil {
			itemRows.Close()
			return rows, err
		}
		rows.states = append(rows.states, sc)
	}
	if err := itemRows.Close(); err != nil {
		return rows, err
	}
	if err := itemRows.Err(); err != nil {
		return rows, err
	}
	if err := r.QueryRow(`SELECT COUNT(*) FROM lanes WHERE state = ?`, LaneStateLeased).Scan(&rows.leasedLanes); err != nil {
		return rows, err
	}
	if err := r.QueryRow(`SELECT COUNT(*), COALESCE(MAX(finished_at), 0) FROM runs`).Scan(&rows.runCount, &rows.maxFinishedAt); err != nil {
		return rows, err
	}
	return rows, nil
}

// recordPlanStoreRows keeps the idle rows read in the plan's own snapshot, so
// captureIdleState can tell a change made after the plan read from the state
// the plan answered.
func (l *Loop) recordPlanStoreRows(r *store.Reader, docsGen int64) error {
	rows, err := readIdleStoreRows(r)
	if err != nil {
		return err
	}
	actionableSeq, err := actionableEventHeadWith(r)
	if err != nil {
		return err
	}
	l.mu.Lock()
	l.idleWait.planRows = &rows
	l.idleWait.planDocsGen = docsGen
	l.idleWait.planActionableSeq = actionableSeq
	l.mu.Unlock()
	return nil
}

func (l *Loop) currentIdleDataVersion(ctx context.Context) (int64, bool) {
	if l.cfg.Store == "" {
		return 0, false
	}
	l.idleWait.fpMu.Lock()
	defer l.idleWait.fpMu.Unlock()
	if l.idleWait.fpReader == nil || l.idleWait.fpStorePath != l.cfg.Store {
		return 0, false
	}
	var dv int64
	err := l.idleWait.fpReader.ReadTx(ctx, func(r *store.Reader) error {
		var dvErr error
		dv, dvErr = r.DataVersion()
		return dvErr
	})
	if err != nil {
		return 0, false
	}
	return dv, true
}

func (l *Loop) cachedPendingOutsideWorkTriage(ctx context.Context) (bool, error) {
	dv, hasDV := l.currentIdleDataVersion(ctx)
	if hasDV {
		l.idleWait.fpMu.Lock()
		if l.idleWait.fpHasOutsideWork && l.idleWait.fpOutsideWorkDV == dv {
			cached := l.idleWait.fpOutsideWork
			l.idleWait.fpMu.Unlock()
			return cached, nil
		}
		l.idleWait.fpMu.Unlock()
	}
	pending, err := hasPendingOutsideWorkTriage(ctx, l.cfg.Store)
	if err == nil && hasDV {
		l.idleWait.fpMu.Lock()
		l.idleWait.fpOutsideWork = pending
		l.idleWait.fpOutsideWorkDV = dv
		l.idleWait.fpHasOutsideWork = true
		l.idleWait.fpMu.Unlock()
	}
	return pending, err
}

func (l *Loop) closeIdleReader() {
	l.idleWait.fpMu.Lock()
	r := l.idleWait.fpReader
	l.idleWait.fpReader = nil
	l.idleWait.fpStorePath = ""
	l.idleWait.fpHasDataVersion = false
	l.idleWait.fpHasTriageDV = false
	l.idleWait.fpHasOutsideWork = false
	l.idleWait.fpHasLaneScale = false
	l.idleWait.fpMu.Unlock()
	if r != nil {
		_ = r.Close()
	}
}

type idleBackendQuota struct {
	windows map[string]time.Time
	shut    []map[string]bool // one per policy, which may have different reserves
}

func (l *Loop) readIdleBackendQuota(r *store.Reader, at time.Time) (idleBackendQuota, error) {
	windows, err := readBackendWindows(r, at)
	if err != nil {
		return idleBackendQuota{}, err
	}
	policies, _ := l.allPolicies()
	quota := idleBackendQuota{windows: windows, shut: make([]map[string]bool, 0, len(policies))}
	for _, p := range policies {
		shut, err := readQuotaOnlyShut(r, at, p)
		if err != nil {
			return idleBackendQuota{}, err
		}
		quota.shut = append(quota.shut, shut)
	}
	return quota, nil
}

func (q idleBackendQuota) equal(other idleBackendQuota) bool {
	return maps.Equal(q.windows, other.windows) && slices.EqualFunc(q.shut, other.shut, maps.Equal)
}

func (l *Loop) readIdleStoreFingerprint(ctx context.Context, afterSeq int64, idle *idlePlanState, at time.Time) (
	latestSeq int64,
	actionableKind string,
	states []idleStateCount,
	leasedLanes int,
	runCount int,
	maxFinishedAt int64,
	hasDesignDocs bool,
	quota idleBackendQuota,
	closed map[string]bool,
	rollingWatermark string,
	rollingLastRunAt time.Time,
	err error,
) {
	if l.cfg.Store == "" {
		return 0, "", nil, 0, 0, 0, false, idleBackendQuota{}, nil, "", time.Time{}, errors.New("store: a store path is required")
	}
	l.idleWait.fpMu.Lock()
	defer l.idleWait.fpMu.Unlock()

	if l.idleWait.fpReader != nil && l.idleWait.fpStorePath != l.cfg.Store {
		_ = l.idleWait.fpReader.Close()
		l.idleWait.fpReader = nil
		l.idleWait.fpStorePath = ""
		l.idleWait.fpHasDataVersion = false
		l.idleWait.fpHasTriageDV = false
		l.idleWait.fpHasOutsideWork = false
		l.idleWait.fpHasLaneScale = false
	}
	if l.idleWait.fpReader == nil {
		s, openErr := store.OpenRead(ctx, l.cfg.Store)
		if openErr != nil {
			return 0, "", nil, 0, 0, 0, false, idleBackendQuota{}, nil, "", time.Time{}, openErr
		}
		l.idleWait.fpReader = s
		l.idleWait.fpStorePath = l.cfg.Store
		l.idleWait.fpHasDataVersion = false
	}
	s := l.idleWait.fpReader
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		dv, dvErr := r.DataVersion()
		if afterSeq >= 0 && dvErr == nil && l.idleWait.fpHasDataVersion && dv == l.idleWait.fpDataVersion && l.idleWait.fpSeq >= afterSeq {
			l.idleWait.fpCacheHits.Add(1)
			latestSeq = l.idleWait.fpSeq
			states = l.idleWait.fpRows.states
			leasedLanes = l.idleWait.fpRows.leasedLanes
			runCount = l.idleWait.fpRows.runCount
			maxFinishedAt = l.idleWait.fpRows.maxFinishedAt
			return nil
		}
		l.idleWait.fpQueries.Add(1)
		if afterSeq < 0 {
			head, qErr := actionableEventHeadWith(r)
			if qErr != nil {
				return qErr
			}
			latestSeq = head
		} else {
			latestSeq = afterSeq
			var quotaUpdated bool
			rows, qErr := r.Query(`SELECT seq, kind, COALESCE(object_type, ''), CASE WHEN kind='drain.heavy-progress' THEN COALESCE(json_extract(payload,'$.phase'),'') ELSE '' END FROM events WHERE seq > ? ORDER BY seq`, afterSeq)
			if qErr != nil {
				return qErr
			}
			for rows.Next() {
				var seq int64
				var kind, objType, phase string
				if scanErr := rows.Scan(&seq, &kind, &objType, &phase); scanErr != nil {
					rows.Close()
					return scanErr
				}
				latestSeq = seq
				if isBackendQuotaUpdate(kind, objType) {
					quotaUpdated = true
				} else if kind == "drain.heavy-progress" && phase != "ended" {
					continue
				} else if !isIdleTelemetryEvent(kind, objType) && actionableKind == "" {
					actionableKind = kind
				}
			}
			if closeErr := rows.Close(); closeErr != nil {
				return closeErr
			}
			if rowsErr := rows.Err(); rowsErr != nil {
				return rowsErr
			}
			// Keep quota events on the general frontier, but the idle planner
			// only needs to wake when a probe changes admission or a retry window.
			if quotaUpdated && actionableKind == "" {
				quota, qErr = l.readIdleBackendQuota(r, at)
				if qErr != nil {
					return qErr
				}
				if !quota.equal(idle.backendQuota) {
					actionableKind = quotaUpdatedKind
				}
			}
			if actionableKind != "" {
				l.idleWait.fpHasDataVersion = false
				return nil
			}
		}

		storeRows, qErr := readIdleStoreRows(r)
		if qErr != nil {
			return qErr
		}
		states, leasedLanes, runCount, maxFinishedAt = storeRows.states, storeRows.leasedLanes, storeRows.runCount, storeRows.maxFinishedAt
		if afterSeq < 0 {
			if qErr = r.QueryRow(`SELECT EXISTS(SELECT 1 FROM items WHERE design_doc <> '')`).Scan(&hasDesignDocs); qErr != nil {
				return qErr
			}
			quota, qErr = l.readIdleBackendQuota(r, at)
			if qErr != nil {
				return qErr
			}
			closed, qErr = readInfrastructureClosed(r)
			if qErr != nil {
				return qErr
			}
			var lastRunMS int64
			qErr = r.QueryRow(`SELECT watermark_sha, last_run_at FROM rolling_state WHERE id = 1`).Scan(&rollingWatermark, &lastRunMS)
			if qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
				return qErr
			}
			if lastRunMS > 0 {
				rollingLastRunAt = time.UnixMilli(lastRunMS).UTC()
			}
		}
		if dvErr == nil {
			l.idleWait.fpDataVersion = dv
			l.idleWait.fpHasDataVersion = true
			l.idleWait.fpRows = storeRows
			l.idleWait.fpSeq = latestSeq
		}
		return nil
	})
	if err != nil && ctx.Err() == nil {
		_ = s.Close()
		l.idleWait.fpReader = nil
		l.idleWait.fpStorePath = ""
		l.idleWait.fpHasDataVersion = false
	}
	return latestSeq, actionableKind, states, leasedLanes, runCount, maxFinishedAt, hasDesignDocs, quota, closed, rollingWatermark, rollingLastRunAt, err
}

func (l *Loop) readIdleRefs(ctx context.Context) (trunkSHA, greenSHA string, ok bool) {
	if l.nonLanding || l.cfg.Root == "" {
		return "", "", true
	}
	if l.actorsActive() {
		tip, green, valid := l.cachedTrunkAndGreen()
		return tip, green, valid && tip != ""
	}
	return l.readLiveIdleRefs(ctx)
}

// readLiveIdleRefs reads the configured trunk and refs/tillr/green directly from git
// (via loose-ref files first, falling back to git for-each-ref) without consulting
// trunkCache. Background actors whose own fallback skip checks checkRefs must use
// this so trunkProofActor and syncActor cannot self-lock on a stale trunkCache
// after an external commit advances main.
func (l *Loop) readLiveIdleRefs(ctx context.Context) (trunkSHA, greenSHA string, ok bool) {
	if l.nonLanding || l.cfg.Root == "" {
		return "", "", true
	}
	trunkFull := "refs/heads/" + l.trunkRef()
	if tSHA, gSHA, fastOK := readLooseRefsFast(l.cfg.Root, trunkFull, GreenRef); fastOK {
		return tSHA, gSHA, tSHA != ""
	}
	out, err := l.git(ctx, l.cfg.Root, "for-each-ref", "--format=%(refname) %(objectname)", trunkFull, GreenRef)
	if err != nil {
		return "", "", false
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		ref, sha, found := strings.Cut(strings.TrimSpace(line), " ")
		if !found {
			continue
		}
		switch ref {
		case trunkFull:
			trunkSHA = sha
		case GreenRef:
			greenSHA = sha
		}
	}
	return trunkSHA, greenSHA, trunkSHA != ""
}

func readLooseRefsFast(root, trunkFull, greenFull string) (trunkSHA, greenSHA string, ok bool) {
	dotGit := filepath.Join(root, ".git")
	info, err := os.Stat(dotGit)
	if err != nil || !info.IsDir() {
		return "", "", false
	}
	readLoose := func(ref string) (string, bool, bool) {
		raw, err := os.ReadFile(filepath.Join(dotGit, filepath.FromSlash(ref)))
		if errors.Is(err, os.ErrNotExist) {
			return "", false, true
		}
		if err != nil {
			return "", false, false
		}
		val := strings.TrimSpace(string(raw))
		if val == "" || strings.HasPrefix(val, "ref:") {
			return "", false, false
		}
		return val, true, true
	}
	var trunkFound, greenFound bool
	trunkSHA, trunkFound, ok = readLoose(trunkFull)
	if !ok {
		return "", "", false
	}
	greenSHA, greenFound, ok = readLoose(greenFull)
	if !ok {
		return "", "", false
	}
	if !trunkFound || !greenFound {
		if _, err := os.Stat(filepath.Join(dotGit, "packed-refs")); !errors.Is(err, os.ErrNotExist) {
			return "", "", false
		}
	}
	return trunkSHA, greenSHA, true
}

func (l *Loop) readIdleGreenProof(ctx context.Context) (string, bool) {
	if l.cfg.Root == "" {
		return "", true
	}
	proof, err := readGreenProof(ctx, l.cfg.Root)
	if err != nil {
		return "", false
	}
	if proof.Commit == "" {
		return "", true
	}
	passed := slices.Clone(proof.Passed)
	slices.Sort(passed)
	return proof.Commit + "|" + proof.ProvedAt.UTC().Format(time.RFC3339Nano) + "|" + strings.Join(passed, "\x00"), true
}

func (l *Loop) trunkMovedSinceSync(ctx context.Context) bool {
	synced := l.syncedTrunkSHA()
	if l.nonLanding || l.cfg.Root == "" || synced == "" {
		return false
	}
	trunkSHA, _, ok := l.readIdleRefs(ctx)
	return ok && trunkSHA != synced
}

func idlePolicyFingerprints(policies []*Policy) ([]string, error) {
	out := make([]string, len(policies))
	for i, p := range policies {
		if p == nil {
			continue
		}
		body, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		out[i] = p.Ref + "\x00" + p.Profile + "\x00" + p.Root + "\x00" + string(body)
	}
	return out, nil
}

// captureIdleState records the store a nothing-dispatchable pass read. The infrastructure
// streak is not a gate: it stays above zero after an ended infrastructure-class run, and
// with no active run, stage fault or dispatchable work a full pass would only repeat the
// same answer. Stage-fault backoff (stageFaultBackoffReadyLocked) still paces those faults.
func (l *Loop) captureIdleState(ctx context.Context, holds []Decision, at time.Time) *idlePlanState {
	return l.captureWaitState(ctx, holds, at, false)
}

func (l *Loop) captureWaitState(ctx context.Context, holds []Decision, at time.Time, heavyInFlight bool) *idlePlanState {
	state, reason := l.captureIdleStateReason(ctx, holds, at, heavyInFlight)
	if state == nil {
		tlog.Event(ctx, tlog.DrainPlan, tlog.Debug, "idle.capture.nil", tlog.Str("reason", reason))
		l.reportIdleSkipVeto("capture", reason)
	}
	return state
}

func (l *Loop) captureIdleStateReason(ctx context.Context, holds []Decision, at time.Time, heavyInFlight bool) (*idlePlanState, string) {
	if l.cfg.Store == "" {
		return nil, "store-empty"
	}
	if l.cfg.ExitWhenDrained {
		return nil, "exit-when-drained"
	}
	if l.activeCount() > 0 {
		return nil, "active-workers"
	}
	if l.activeTriageCount() > 0 {
		return nil, "active-triage"
	}
	if l.heavyInFlight() != heavyInFlight {
		return nil, "heavy-state-changed"
	}
	if l.hasStageFaults() {
		return nil, "stage-faults"
	}
	head, _, states, leasedLanes, runCount, maxFinishedAt, hasDesignDocs, quota, closed, rollingWatermark, rollingLastRunAt, err := l.readIdleStoreFingerprint(ctx, -1, nil, at)
	if err != nil {
		return nil, "idle-store-fingerprint: " + err.Error()
	}
	// The pass's holds answer the store its plan read. A hold, lease or run that
	// changed after that read and before this one would otherwise be absorbed
	// into the idle record and never wake a re-plan, so record nothing and let
	// the next pass plan the changed store. With no plan read recorded there is
	// nothing to compare, and the record is taken as read.
	l.mu.Lock()
	planned, planDocsGen, planSeq := l.idleWait.planRows, l.idleWait.planDocsGen, l.idleWait.planActionableSeq
	l.mu.Unlock()
	current := idleStoreRows{states: states, leasedLanes: leasedLanes, runCount: runCount, maxFinishedAt: maxFinishedAt}
	docsGen := l.actors.DocsGen.Load()
	if planned != nil && planDocsGen != docsGen {
		return nil, "plan-docs-generation-changed"
	}
	if heavyInFlight && (planned == nil || planSeq != head) {
		return nil, "plan-event-frontier-changed"
	}
	if planned != nil && !planned.equal(current) {
		return nil, "plan-store-rows-changed"
	}
	if !l.actorsActive() && hasDesignDocs {
		// Without the sync actor's filesystem watcher, a test or caller may edit
		// a design document on disk between passes without moving trunk or store.
		return nil, "standalone-design-docs"
	}

	trunkSHA, greenSHA, ok := l.readIdleRefs(ctx)
	if !ok {
		return nil, "refs-unavailable"
	}
	greenProof, ok := l.readIdleGreenProof(ctx)
	if !ok {
		return nil, "green-proof-unavailable"
	}
	synced := l.syncedTrunkSHA()
	if !l.nonLanding && l.cfg.Root != "" && synced != "" && trunkSHA != synced {
		return nil, "trunk-not-synced"
	}

	policies, _ := l.allPolicies()
	policyFingerprints, err := idlePolicyFingerprints(policies)
	if err != nil {
		return nil, "policy-fingerprint: " + err.Error()
	}
	triagePending, err := l.idleEligibleTriageFingerprint(ctx)
	if err != nil {
		return nil, "eligible-triage: " + err.Error()
	}
	outsideWorkPending, err := l.cachedPendingOutsideWorkTriage(ctx)
	if err != nil {
		return nil, "outside-work-triage: " + err.Error()
	}
	backendReset, backendWait := eligibleBackendIdleReset(policies, quota.windows, closed, at)
	var nextExpiry time.Time
	if backendWait {
		nextExpiry = backendReset
	} else {
		for _, exp := range quota.windows {
			if exp.After(at) && (nextExpiry.IsZero() || exp.Before(nextExpiry)) {
				nextExpiry = exp
			}
		}
	}
	sawBackendHold := false
	for _, h := range holds {
		if h.Reason == ReasonNotDue && h.DueAt != nil {
			dueAt := time.UnixMilli(*h.DueAt).UTC()
			if dueAt.After(at) && (nextExpiry.IsZero() || dueAt.Before(nextExpiry)) {
				nextExpiry = dueAt
			}
		}
		if !sawBackendHold && (h.BackendHoldCause != "" || h.Reason == ReasonBackendWindow || h.Reason == ReasonBackendClosed) {
			sawBackendHold = true
			if !backendWait {
				probeAt := at.Add(QuotaProbeInterval)
				if nextExpiry.IsZero() || probeAt.Before(nextExpiry) {
					nextExpiry = probeAt
				}
			}
		}
	}
	if retry := l.originDeadline(ctx); retry.After(at) && (nextExpiry.IsZero() || retry.Before(nextExpiry)) {
		nextExpiry = retry
	}
	if !l.nonLanding && l.gatePolicy.LandingStrategy != "after-merge" && trunkSHA != "" {
		if step, ok := l.cfg.Steps.(RollingStep); ok && step.RollingConfigured() && rollingWatermark != trunkSHA {
			rollingAt := rollingLastRunAt.Add(RollingEvery)
			// A first run is owned by the trunk-proof actor, and an overdue forced
			// check was considered by the pass immediately before this snapshot.
			// In either case, cache a future deadline rather than returning nil (or
			// an expired deadline) and forcing a full planner pass every 15 seconds.
			if rollingLastRunAt.IsZero() || !rollingAt.After(at) {
				rollingAt = at.Add(RollingEvery)
			}
			if nextExpiry.IsZero() || rollingAt.Before(nextExpiry) {
				nextExpiry = rollingAt
			}
		}
	}

	return &idlePlanState{
		eventSeq:           head,
		itemStates:         states,
		leasedLanes:        leasedLanes,
		runCount:           runCount,
		maxFinishedAt:      maxFinishedAt,
		trunkSHA:           trunkSHA,
		greenSHA:           greenSHA,
		greenProof:         greenProof,
		docsGen:            docsGen,
		lanes:              slices.Clone(l.lanes()),
		policies:           policyFingerprints,
		held:               l.heldReasonsSnapshot(),
		triagePending:      triagePending,
		outsideWorkPending: outsideWorkPending,
		nextExpiry:         nextExpiry,
		heavyInFlight:      heavyInFlight,
		backendWait:        backendWait && sawBackendHold,
		backendQuota:       quota,
	}, ""
}

// eligibleBackendIdleReset answers when every backend every configured profile
// can dispatch is unavailable. A profile may be blocked by a mix of quota
// windows and infrastructure closures; either kind prevents dispatch, while
// only windows contribute a reset deadline. Unreferenced configured backends
// cannot shorten or widen this wait. Policies with no seat or override
// references fall back to their complete backend map.
func eligibleBackendIdleReset(policies []*Policy, windows map[string]time.Time, closed map[string]bool, at time.Time) (time.Time, bool) {
	if len(policies) == 0 {
		return time.Time{}, false
	}
	var earliest time.Time
	for _, p := range policies {
		if p == nil {
			continue
		}
		eligible := make(map[string]bool)
		add := func(name string) {
			if name = strings.TrimSpace(name); name != "" {
				eligible[name] = true
			}
		}
		add(p.DefaultBackend)
		for _, name := range p.Seats {
			add(name)
		}
		for seat := range p.SeatLists {
			for _, name := range p.SeatList(seat) {
				add(name)
			}
		}
		for _, name := range p.Overrides {
			add(name)
		}
		if len(eligible) == 0 {
			for name := range p.Backends {
				add(name)
			}
		}
		if len(eligible) == 0 {
			return time.Time{}, false
		}
		profileBlocked := true
		for name := range eligible {
			if reset, ok := windows[name]; ok && reset.After(at) {
				if earliest.IsZero() || reset.Before(earliest) {
					earliest = reset
				}
				continue
			}
			if closed[name] {
				continue
			}
			profileBlocked = false
			break
		}
		if !profileBlocked {
			return time.Time{}, false
		}
	}
	return earliest, true
}

func (l *Loop) idleUnchanged(ctx context.Context, at time.Time) bool {
	return l.idleUnchangedIn(ctx, at, "idle")
}

// idleUnchangedIn is idleUnchanged for a named caller. A veto is reported once per
// (phase, reason) change, and a successful skip clears it so the next veto logs again.
func (l *Loop) idleUnchangedIn(ctx context.Context, at time.Time, phase string) bool {
	unchanged, reason := l.idleUnchangedReason(ctx, at)
	if !unchanged {
		tlog.Event(ctx, tlog.DrainPlan, tlog.Debug, "idle.unchanged.false", tlog.Str("reason", reason))
		l.reportIdleSkipVeto(phase, reason)
		return false
	}
	l.idleWait.vetoMu.Lock()
	l.idleWait.vetoPhase, l.idleWait.vetoReason = "", ""
	l.idleWait.vetoMu.Unlock()
	return true
}

func (l *Loop) reportIdleSkipVeto(phase, reason string) {
	l.idleWait.vetoMu.Lock()
	changed := l.idleWait.vetoPhase != phase || l.idleWait.vetoReason != reason
	l.idleWait.vetoPhase, l.idleWait.vetoReason = phase, reason
	l.idleWait.vetoMu.Unlock()
	if changed {
		l.reportf("loop: idle skip vetoed (%s): %s\n", phase, reason)
	}
}

func (l *Loop) idleUnchangedReason(ctx context.Context, at time.Time) (bool, string) {
	idle := l.idleState
	if idle == nil {
		return false, "idle-state-missing"
	}
	if l.cfg.ExitWhenDrained {
		return false, "exit-when-drained"
	}
	if l.activeCount() > 0 {
		return false, "active-workers"
	}
	if l.activeTriageCount() > 0 {
		return false, "active-triage"
	}
	if l.hasSplitClosingWork() {
		return false, "split-closing-work"
	}
	if l.heavyInFlight() != idle.heavyInFlight {
		return false, "heavy-state-changed"
	}
	if idle.heavyInFlight && l.actors.GCGen.Load() != idle.gcGen {
		return false, "gc-generation-changed"
	}
	if l.hasStageFaults() {
		return false, "stage-faults"
	}
	if l.completions.Len() > 0 {
		return false, "pending-completions"
	}
	if sup := originwatch.FromContext(ctx); sup != nil && sup.Due(at) {
		return false, "origin-sync-due"
	}
	if !idle.nextExpiry.IsZero() && !at.Before(idle.nextExpiry) {
		return false, "deadline-due"
	}
	policies, _ := l.allPolicies()
	policyFingerprints, err := idlePolicyFingerprints(policies)
	if err != nil {
		return false, "policy-fingerprint: " + err.Error()
	}
	if !slices.Equal(policyFingerprints, idle.policies) {
		return false, "policy-changed"
	}
	if !slices.Equal(l.lanes(), idle.lanes) {
		return false, "lanes-changed"
	}
	if !maps.Equal(l.heldReasonsSnapshot(), idle.held) {
		return false, "held-reasons-changed"
	}
	if l.actors.DocsGen.Load() != idle.docsGen {
		return false, "docs-generation-changed"
	}
	if trunkSHA, greenSHA, ok := l.readIdleRefs(ctx); !ok {
		return false, "refs-unavailable"
	} else if trunkSHA != idle.trunkSHA {
		return false, "trunk-changed"
	} else if greenSHA != idle.greenSHA {
		return false, "green-changed"
	}
	if greenProof, ok := l.readIdleGreenProof(ctx); !ok {
		return false, "green-proof-unavailable"
	} else if greenProof != idle.greenProof {
		return false, "green-proof-changed"
	}
	l.idleWait.snapMu.RLock()
	eventSeq := idle.eventSeq
	l.idleWait.snapMu.RUnlock()
	latestSeq, actionableKind, states, leasedLanes, runCount, maxFinishedAt, _, _, _, _, _, err := l.readIdleStoreFingerprint(ctx, eventSeq, idle, at)
	if err != nil {
		return false, "idle-store-fingerprint: " + err.Error()
	}
	if actionableKind != "" {
		return false, "actionable-event:" + actionableKind
	}
	if leasedLanes != idle.leasedLanes {
		return false, "leased-lanes-changed"
	}
	if runCount != idle.runCount {
		return false, "run-count-changed"
	}
	if maxFinishedAt != idle.maxFinishedAt {
		return false, "latest-run-finish-changed"
	}
	if !slices.Equal(states, idle.itemStates) {
		return false, "item-states-changed"
	}
	triagePending, err := l.idleEligibleTriageFingerprint(ctx)
	if err != nil {
		return false, "eligible-triage: " + err.Error()
	}
	if triagePending != idle.triagePending {
		return false, "eligible-triage-changed"
	}
	outsideWorkPending, err := l.cachedPendingOutsideWorkTriage(ctx)
	if err != nil {
		return false, "outside-work-triage: " + err.Error()
	}
	if outsideWorkPending != idle.outsideWorkPending {
		return false, "outside-work-triage-changed"
	}
	if latestSeq > eventSeq {
		l.advanceIdleEventSeq(idle, latestSeq)
	}
	return true, ""
}

// A slower fingerprint read must not rewind another reader's progress or
// advance a replacement snapshot past events it has not checked.
func (l *Loop) advanceIdleEventSeq(snap *idlePlanState, latestSeq int64) {
	l.idleWait.snapMu.Lock()
	defer l.idleWait.snapMu.Unlock()
	if l.idleWait.snap == snap && latestSeq > snap.eventSeq {
		snap.eventSeq = latestSeq
	}
}

func (l *Loop) idleBackendWaitActive() bool {
	l.idleWait.snapMu.RLock()
	defer l.idleWait.snapMu.RUnlock()
	return l.idleWait.snap != nil && l.idleWait.snap.backendWait
}

func (l *Loop) setIdleState(state *idlePlanState) {
	l.idleState = state
	l.idleWait.snapMu.Lock()
	l.idleWait.snap = state
	l.idleWait.snapMu.Unlock()
	l.idleWait.active.Store(state != nil)
}

// idleFallbackUnchanged reports whether a background actor wake or periodic
// fallback can safely skip its full scan because the loop is idle and no store,
// ref, or timer-expiry change has occurred since idleState was captured. Real
// notifications bypass the skip because their durable store/ref change is visible.
func (l *Loop) idleFallbackUnchanged(ctx context.Context, checkRefs bool) bool {
	if !l.idleWait.active.Load() {
		return false
	}
	if l.cfg.ExitWhenDrained ||
		l.activeCount() > 0 || l.activeTriageCount() > 0 || l.hasSplitClosingWork() ||
		l.heavyInFlight() || l.hasStageFaults() ||
		l.completions.Len() > 0 {
		return false
	}
	l.idleWait.snapMu.RLock()
	snap := l.idleWait.snap
	if snap == nil {
		l.idleWait.snapMu.RUnlock()
		return false
	}
	eventSeq := snap.eventSeq
	itemStates := snap.itemStates
	leasedLanes := snap.leasedLanes
	runCount := snap.runCount
	maxFinishedAt := snap.maxFinishedAt
	trunkSHA := snap.trunkSHA
	greenSHA := snap.greenSHA
	nextExpiry := snap.nextExpiry
	l.idleWait.snapMu.RUnlock()

	at := l.cfg.Now().UTC()
	if !nextExpiry.IsZero() && !at.Before(nextExpiry) {
		return false
	}
	if checkRefs {
		if curTrunk, curGreen, ok := l.readLiveIdleRefs(ctx); !ok || curTrunk != trunkSHA || curGreen != greenSHA {
			return false
		}
	}
	// The actionable event-head is a cheap frontier check. If it matches the
	// captured idle frontier, no store-row snapshot is needed: advisory telemetry,
	// run heartbeats, and repeated fallback ticks are all unchanged.
	latestActionable, err := l.actionableEventHead(ctx)
	if err != nil {
		return false
	}
	if latestActionable == eventSeq {
		return true
	}
	latestSeq, actionableKind, states, curLeased, curRuns, curMaxFin, _, _, _, _, _, err := l.readIdleStoreFingerprint(ctx, eventSeq, snap, at)
	if err != nil || actionableKind != "" {
		return false
	}
	if curLeased != leasedLanes || curRuns != runCount || curMaxFin != maxFinishedAt {
		return false
	}
	if !slices.Equal(states, itemStates) {
		return false
	}
	if latestSeq > eventSeq {
		l.advanceIdleEventSeq(snap, latestSeq)
	}
	return true
}
