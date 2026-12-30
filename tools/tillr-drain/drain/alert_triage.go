package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/alertroute"
	"github.com/mschulkind-oss/tillr-drain/internal/alertrouting"
	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	pol "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

const (
	defaultMaxConcurrentTriage = 2
	// DefaultTriageMaxTurns bounds worker turns for watch-triage runs so routine
	// alert investigations never burn 35-60 turns.
	DefaultTriageMaxTurns = 15
	// DefaultTriageCooldown debounces repeat watch-triage dispatch for an alert,
	// rule/subject, or item that was recently triaged.
	DefaultTriageCooldown = 10 * time.Minute
)

func (l *Loop) maxConcurrentTriage() int {
	if l.cfg.MaxConcurrentTriage > 0 {
		return l.cfg.MaxConcurrentTriage
	}
	return defaultMaxConcurrentTriage
}

func (l *Loop) triageMaxTurns() int {
	if l.cfg.TriageMaxTurns > 0 {
		return l.cfg.TriageMaxTurns
	}
	return DefaultTriageMaxTurns
}

func (l *Loop) resolveTriageMaxTurns(currentMaxTurns int) int {
	capTurns := l.triageMaxTurns()
	if currentMaxTurns > 0 && currentMaxTurns < capTurns {
		return currentMaxTurns
	}
	return capTurns
}

func (l *Loop) triageCooldown() time.Duration {
	if l.cfg.TriageCooldown > 0 {
		return l.cfg.TriageCooldown
	}
	return DefaultTriageCooldown
}

func (l *Loop) activeTriageCount() int {
	l.triageMu.Lock()
	defer l.triageMu.Unlock()
	return len(l.triageActive)
}

func (l *Loop) isTriageRunActive(runID string) bool {
	if l.actors.IsCodeAuditRun(runID) {
		return true
	}
	l.triageMu.Lock()
	defer l.triageMu.Unlock()
	_, ok := l.triageActive[runID]
	return ok
}

// allocateTriageSlotAvoiding reserves the first triage lane that is neither
// held by an in-memory triage run nor in busyStore, the set of triage lanes the
// store records a running run on. A run that outlives its in-memory slot (for
// example one left by an earlier loop process) must never share its lane.
func (l *Loop) allocateTriageSlotAvoiding(busyStore map[string]bool) string {
	l.triageMu.Lock()
	defer l.triageMu.Unlock()
	limit := l.maxConcurrentTriage()
	for i := 1; i <= limit; i++ {
		slot := fmt.Sprintf("triage-%d", i)
		if !l.triageSlots[slot] && !busyStore[slot] {
			l.triageSlots[slot] = true
			return slot
		}
	}
	return ""
}

func (l *Loop) releaseTriageSlot(slot string) {
	if slot == "" {
		return
	}
	l.triageMu.Lock()
	delete(l.triageSlots, slot)
	l.triageMu.Unlock()
}

func (l *Loop) registerActiveTriage(runID, slot string) {
	l.triageMu.Lock()
	l.triageActive[runID] = slot
	l.triageSlots[slot] = true
	l.triageMu.Unlock()
}

// unregisterActiveTriage removes runID from the in-process active set without
// waking the triage or GC actors. Callers use it on pre-launch failure paths.
func (l *Loop) unregisterActiveTriage(runID string) {
	l.triageMu.Lock()
	delete(l.triageActive, runID)
	l.triageMu.Unlock()
}

func (l *Loop) releaseTriageRun(runID, slot string) {
	l.releaseAdHocCapSlot(runID)
	l.triageMu.Lock()
	delete(l.triageActive, runID)
	if slot != "" {
		delete(l.triageSlots, slot)
	}
	if l.triageWake != nil {
		select {
		case l.triageWake <- struct{}{}:
		default:
		}
	}
	l.triageMu.Unlock()
	l.signalGCWake()
}

func (l *Loop) signalTriageWake() {
	if l.triageWake == nil {
		return
	}
	select {
	case l.triageWake <- struct{}{}:
	default:
	}
	l.signalGCWake()
}

func (l *Loop) consumeTriageWake() bool {
	if l.triageWake == nil {
		return false
	}
	select {
	case <-l.triageWake:
		return true
	default:
		return false
	}
}

func (l *Loop) hasTriageSeat() bool {
	p := l.currentPolicy()
	return p != nil && strings.TrimSpace(p.Seats[item.SeatTriage]) != ""
}

// triageRuntime is the triage state Loop keeps outside its maps: the run
// counter, the held receiver lease, and recent triage cooldown timestamps,
// grouped to stay under Loop's field ceiling.
type triageRuntime struct {
	seq    atomic.Int64
	lease  atomic.Pointer[watch.ReceiverLease]
	recent map[string]time.Time // protected by l.triageMu; debounce key -> last triage timestamp
}

type recentTriagedEpisode struct {
	alertID        string
	ruleID         string
	subjectKey     string
	trackingItemID string
	variablesJSON  string
}

func triageEpisodeItemIDs(trackingItemID, subjectKey, variablesJSON string) []string {
	var out []string
	add := func(raw string) {
		v := strings.TrimSpace(raw)
		if v == "" || slices.Contains(out, v) {
			return
		}
		out = append(out, v)
	}
	add(trackingItemID)
	add(subjectKey)
	if strings.TrimSpace(variablesJSON) != "" && variablesJSON != "{}" {
		var vars map[string]string
		if json.Unmarshal([]byte(variablesJSON), &vars) == nil {
			add(vars["item_id"])
			add(vars["tracking_item_id"])
			add(vars["subject"])
		}
	}
	return out
}

func triageEpisodeDebounceKeys(alertID, ruleID, subjectKey, trackingItemID, variablesJSON string, knownItems map[string]bool) []string {
	var out []string
	add := func(k string) {
		if k == "" || slices.Contains(out, k) {
			return
		}
		out = append(out, k)
	}
	if id := strings.TrimSpace(alertID); id != "" {
		add("alert:" + id)
	}
	if r, s := strings.TrimSpace(ruleID), strings.TrimSpace(subjectKey); r != "" && s != "" {
		add("rule-subject:" + r + "\x00" + s)
	}
	if trk := strings.TrimSpace(trackingItemID); trk != "" {
		add("item:" + trk)
	}
	if subj := strings.TrimSpace(subjectKey); subj != "" && (knownItems[subj] || strings.HasPrefix(subj, "item-")) {
		add("item:" + subj)
	}
	if strings.TrimSpace(variablesJSON) != "" && variablesJSON != "{}" {
		var vars map[string]string
		if json.Unmarshal([]byte(variablesJSON), &vars) == nil {
			if id := strings.TrimSpace(vars["item_id"]); id != "" {
				add("item:" + id)
			}
			if id := strings.TrimSpace(vars["tracking_item_id"]); id != "" {
				add("item:" + id)
			}
		}
	}
	return out
}

func (l *Loop) isRecentlyTriagedInMemory(keys []string, now time.Time, cooldown time.Duration) bool {
	if cooldown <= 0 || len(keys) == 0 {
		return false
	}
	l.triageMu.Lock()
	defer l.triageMu.Unlock()
	if len(l.triageRT.recent) == 0 {
		return false
	}
	for _, k := range keys {
		if ts, ok := l.triageRT.recent[k]; ok && !ts.After(now) && now.Sub(ts) < cooldown {
			return true
		}
	}
	return false
}

func (l *Loop) recordTriageCooldown(keys []string, at time.Time, cooldown time.Duration) {
	if len(keys) == 0 {
		return
	}
	l.triageMu.Lock()
	defer l.triageMu.Unlock()
	if l.triageRT.recent == nil {
		l.triageRT.recent = map[string]time.Time{}
	}
	for _, k := range keys {
		l.triageRT.recent[k] = at
	}
	if len(l.triageRT.recent) > 256 && cooldown > 0 {
		for k, ts := range l.triageRT.recent {
			if !ts.After(at) && at.Sub(ts) >= cooldown {
				delete(l.triageRT.recent, k)
			}
		}
	}
}

// readBusyTriageLanes returns the triage-* lane IDs that the store shows as
// occupied: a live run (staged, running or stopping) on the lane, or a lane
// row leased to a run. Triage lane allocation must avoid all of them.
func readBusyTriageLanes(rd *store.Reader) (map[string]bool, error) {
	busy := map[string]bool{}
	var hasRuns, hasLanes bool
	if err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='runs')`).Scan(&hasRuns); err != nil {
		return nil, err
	}
	if hasRuns {
		rows, err := rd.Query(`SELECT DISTINCT lane_id FROM runs WHERE state IN ('staged', 'running', 'stopping') AND lane_id LIKE 'triage-%'`)
		if err != nil {
			return nil, err
		}
		if err := scanTriageLaneIDs(rows, busy); err != nil {
			return nil, err
		}
	}
	if err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='lanes')`).Scan(&hasLanes); err != nil {
		return nil, err
	}
	if hasLanes {
		rows, err := rd.Query(`SELECT DISTINCT lane_id FROM lanes WHERE state = ? AND lane_id LIKE 'triage-%'`, run.LaneStateLeased)
		if err != nil {
			return nil, err
		}
		if err := scanTriageLaneIDs(rows, busy); err != nil {
			return nil, err
		}
	}
	return busy, nil
}

func scanTriageLaneIDs(rows *sql.Rows, busy map[string]bool) error {
	defer rows.Close()
	for rows.Next() {
		var laneID string
		if err := rows.Scan(&laneID); err != nil {
			return err
		}
		busy[strings.TrimSpace(laneID)] = true
	}
	return rows.Err()
}

func readActiveRunningLaneItems(rd *store.Reader, now time.Time) (map[string]bool, error) {
	active := map[string]bool{}
	var hasLanes bool
	if err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='lanes')`).Scan(&hasLanes); err != nil {
		return nil, err
	}
	if !hasLanes {
		return active, nil
	}
	nowMS := now.UnixMilli()
	var hasRuns bool
	if err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='runs')`).Scan(&hasRuns); err != nil {
		return nil, err
	}
	if hasRuns {
		rows, err := rd.Query(`SELECT l.lane_id, COALESCE(r.item_id, '')
			FROM lanes l
			LEFT JOIN runs r ON r.run_id = l.run_id
			WHERE l.state = ? AND (l.leased_until IS NULL OR l.leased_until > ?)`,
			run.LaneStateLeased, nowMS)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var laneID, runItemID string
			if err := rows.Scan(&laneID, &runItemID); err != nil {
				rows.Close()
				return nil, err
			}
			if laneID = strings.TrimSpace(laneID); laneID != "" {
				active[laneID] = true
			}
			if runItemID = strings.TrimSpace(runItemID); runItemID != "" {
				active[runItemID] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	} else {
		rows, err := rd.Query(`SELECT lane_id FROM lanes WHERE state = ? AND (leased_until IS NULL OR leased_until > ?)`,
			run.LaneStateLeased, nowMS)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var laneID string
			if err := rows.Scan(&laneID); err != nil {
				rows.Close()
				return nil, err
			}
			if laneID = strings.TrimSpace(laneID); laneID != "" {
				active[laneID] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	var hasReadOnly bool
	if err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='read_only_runs')`).Scan(&hasReadOnly); err != nil {
		return nil, err
	}
	if hasReadOnly {
		rows, err := rd.Query(`SELECT m.item_id
			FROM lanes l
			JOIN read_only_runs m ON m.group_id = l.run_id AND m.lane_id = l.lane_id
			WHERE l.state = ? AND (l.leased_until IS NULL OR l.leased_until > ?)
			  AND m.settled = 0 AND COALESCE(m.item_id, '') != ''`,
			run.LaneStateLeased, nowMS)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var itemID string
			if err := rows.Scan(&itemID); err != nil {
				rows.Close()
				return nil, err
			}
			if itemID = strings.TrimSpace(itemID); itemID != "" {
				active[itemID] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return active, nil
}

func readRecentTriagedEpisodes(q watch.StateQuerier, now time.Time, cooldown time.Duration) ([]recentTriagedEpisode, error) {
	if cooldown <= 0 {
		return nil, nil
	}
	var hasTable bool
	if err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='alert_episodes')`).Scan(&hasTable); err != nil || !hasTable {
		return nil, err
	}
	var hasTriagedAt bool
	if err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('alert_episodes') WHERE name='triaged_at')`).Scan(&hasTriagedAt); err != nil || !hasTriagedAt {
		return nil, err
	}
	var hasTracking, hasVars bool
	_ = q.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('alert_episodes') WHERE name='tracking_item_id')`).Scan(&hasTracking)
	_ = q.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('alert_episodes') WHERE name='variables_json')`).Scan(&hasVars)
	trackingExpr := "''"
	if hasTracking {
		trackingExpr = "COALESCE(tracking_item_id, '')"
	}
	varsExpr := "'{}'"
	if hasVars {
		varsExpr = "COALESCE(NULLIF(variables_json, ''), '{}')"
	}
	cutoffMS := now.Add(-cooldown).UnixMilli()
	nowMS := now.UnixMilli()
	rows, err := q.Query(`SELECT alert_id, rule_id, subject_key, `+trackingExpr+`, `+varsExpr+`
		FROM alert_episodes
		WHERE triaged_at IS NOT NULL AND triaged_at > ? AND triaged_at <= ?`,
		cutoffMS, nowMS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []recentTriagedEpisode
	for rows.Next() {
		var r recentTriagedEpisode
		if err := rows.Scan(&r.alertID, &r.ruleID, &r.subjectKey, &r.trackingItemID, &r.variablesJSON); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func readKnownItemSubjects(rd *store.Reader, subjects []string) map[string]bool {
	out := map[string]bool{}
	if len(subjects) == 0 {
		return out
	}
	var hasItems bool
	if err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='items')`).Scan(&hasItems); err != nil || !hasItems {
		return out
	}
	seen := map[string]bool{}
	for _, s := range subjects {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		var exists bool
		if err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM items WHERE item_id = ?)`, s).Scan(&exists); err == nil && exists {
			out[s] = true
		}
	}
	return out
}

func (l *Loop) hasActiveRunningLaneForEpisode(ep watch.EligibleTriageEpisode, storeActive map[string]bool) bool {
	for _, id := range triageEpisodeItemIDs(ep.TrackingItemID, ep.SubjectKey, ep.VariablesJSON) {
		if storeActive[id] || l.activeItems[id] != "" || l.stageLaunch.HasItem(id) {
			return true
		}
	}
	return false
}

// hasRunnableTriageSeat is whether dispatchAlertTriage can start a run under
// the policy in force: the triage seat names a backend the policy defines.
func (l *Loop) hasRunnableTriageSeat() bool {
	p := l.currentPolicy()
	if p == nil {
		return false
	}
	backend := strings.TrimSpace(p.Seats[item.SeatTriage])
	if backend == "" {
		return false
	}
	_, ok := p.Backends[backend]
	return ok
}

// syncTriageReceiver holds the store's "triage" receiver lease exactly while
// this loop can dispatch triage runs, so a watcher can tell a triage-routed
// alert that a run will take from one nothing will take. It runs at loop start
// and before every dispatch, so a policy or profile change is followed.
func (l *Loop) syncTriageReceiver() {
	if l.cfg.Store == "" {
		return
	}
	held := l.triageRT.lease.Load() != nil
	switch want := l.hasRunnableTriageSeat(); {
	case want && !held:
		lease, err := watch.AcquireReceiverLease(l.cfg.Store, "triage")
		if err != nil {
			l.reportf("loop: triage receiver lease: %v\n", err)
			return
		}
		if !l.triageRT.lease.CompareAndSwap(nil, lease) {
			lease.Close()
		}
	case !want && held:
		l.releaseTriageReceiver()
	}
}

// releaseTriageReceiver drops the lease: no triage run can take an alert now.
func (l *Loop) releaseTriageReceiver() {
	if lease := l.triageRT.lease.Swap(nil); lease != nil {
		lease.Close()
	}
}

func (l *Loop) effectiveWatchRules(ctx context.Context) []watch.Rule {
	var fileRules []watch.Rule
	if l.cfg.WatchRules != nil {
		fileRules = l.cfg.WatchRules
	} else {
		var shippedFS fs.FS
		var candidates []string
		if backendsDir, err := run.ResolveBackendsDir(); err == nil {
			candidates = append(candidates, filepath.Join(filepath.Dir(backendsDir), "..", "tillr-watch", "rules"))
		}
		if l.cfg.Root != "" {
			candidates = append(candidates, filepath.Join(l.cfg.Root, "tools", "tillr-watch", "rules"))
		}
		if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
			candidates = append(candidates, filepath.Join(xdg, "tillr", "tillr-watch", "rules"))
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			candidates = append(candidates, filepath.Join(home, ".local", "share", "tillr", "tillr-watch", "rules"))
		}
		for _, candidate := range candidates {
			if info, err := os.Stat(candidate); err == nil && info.IsDir() {
				shippedFS = os.DirFS(candidate)
				break
			}
		}
		repoDir := l.cfg.WatchRulesDir
		if repoDir == "" && l.cfg.Root != "" {
			if candidate := filepath.Join(l.cfg.Root, "config", "tillr", "watch"); dirExists(candidate) {
				repoDir = candidate
			}
		}
		if loaded, err := watch.LoadRuleLayersWithOptions(shippedFS, repoDir, watch.RuleLoadOptions{AllowUnregisteredKinds: true}); err == nil {
			fileRules = loaded
		} else if shippedFS != nil || (repoDir != "" && dirExists(repoDir)) {
			l.reportf("loop: alert triage could not load watch rules: %v\n", err)
		}
	}
	effective := fileRules
	if l.cfg.Store != "" {
		if watch.HasSidecar(l.cfg.Store) {
			_ = watch.ReadSidecarOrStore(ctx, l.cfg.Store, nil, func(q watch.StateQuerier) error {
				if merged, err := watch.ReadEffectiveRules(q, fileRules); err == nil {
					effective = merged
				}
				return nil
			})
		} else if rdStore, err := store.OpenRead(ctx, l.cfg.Store); err == nil {
			_ = rdStore.ReadTx(ctx, func(rd *store.Reader) error {
				if merged, err := watch.ReadEffectiveRules(rd, fileRules); err == nil {
					effective = merged
				}
				return nil
			})
			_ = rdStore.Close()
		}
	}
	return effective
}

func (l *Loop) watchEvaluator(ctx context.Context, wStore *store.Store) (watch.Evaluator, func()) {
	if watch.HasSidecar(wStore.Path()) {
		if st, s, err := watch.OpenSidecar(ctx, wStore.Path()); err == nil {
			return watch.Evaluator{State: st, Store: wStore, Clock: l.cfg.Now}, func() {
				_ = st.Close()
				_ = s.Close()
			}
		}
	}
	return watch.Evaluator{Store: wStore, Clock: l.cfg.Now}, func() {}
}

func (l *Loop) triageRuleIDs(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	for _, r := range l.effectiveWatchRules(ctx) {
		if r.Enabled && r.Delivery.EffectiveReceiver() == "triage" {
			out[r.ID] = true
		}
	}
	return out
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func (l *Loop) idleEligibleTriageFingerprint(ctx context.Context) (string, error) {
	if l.cfg.Store == "" || !l.hasTriageSeat() {
		return "", nil
	}
	ruleIDs := l.triageRuleIDs(ctx)
	if len(ruleIDs) == 0 {
		return "", nil
	}
	var eligible []watch.EligibleTriageEpisode
	var err error
	if watch.HasSidecar(l.cfg.Store) {
		err = watch.ReadSidecarOrStore(ctx, l.cfg.Store, nil, func(q watch.StateQuerier) error {
			eligible, err = watch.ReadEligibleTriageEpisodes(q, ruleIDs)
			return err
		})
	} else {
		s, openErr := store.OpenRead(ctx, l.cfg.Store)
		if openErr != nil {
			return "", openErr
		}
		defer s.Close()
		err = s.ReadTx(ctx, func(rd *store.Reader) error {
			eligible, err = watch.ReadEligibleTriageEpisodes(rd, ruleIDs)
			return err
		})
	}
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(eligible)
	return string(body), err
}

func (l *Loop) hasEligibleTriageEpisodes(ctx context.Context) bool {
	if l.cfg.Store == "" {
		return false
	}
	ruleIDs := l.triageRuleIDs(ctx)
	if len(ruleIDs) == 0 {
		return false
	}
	hasSidecar := watch.HasSidecar(l.cfg.Store)
	var dv int64
	var hasDV bool
	if !hasSidecar {
		dv, hasDV = l.currentIdleDataVersion(ctx)
		if hasDV {
			l.idleWait.fpMu.Lock()
			if l.idleWait.fpHasTriageDV && l.idleWait.fpTriageDV == dv {
				cached := l.idleWait.fpHasTriage
				l.idleWait.fpMu.Unlock()
				return cached
			}
			l.idleWait.fpMu.Unlock()
		}
	}
	rdStore, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false
	}
	defer rdStore.Close()
	var eligible []watch.EligibleTriageEpisode
	if hasSidecar {
		_ = watch.ReadSidecarOrStore(ctx, l.cfg.Store, nil, func(q watch.StateQuerier) error {
			eligible, err = watch.ReadEligibleTriageEpisodes(q, ruleIDs)
			return err
		})
	} else {
		_ = rdStore.ReadTx(ctx, func(rd *store.Reader) error {
			eligible, err = watch.ReadEligibleTriageEpisodes(rd, ruleIDs)
			return err
		})
		if err == nil && hasDV {
			l.idleWait.fpMu.Lock()
			l.idleWait.fpHasTriage = len(eligible) > 0
			l.idleWait.fpTriageDV = dv
			l.idleWait.fpHasTriageDV = true
			l.idleWait.fpMu.Unlock()
		}
	}
	return len(eligible) > 0
}

// consumerCoreRuleIDs returns the rule IDs a consumer repository must never
// file local queue items for: tillr core and shipped watch rules not defined in
// the operated repository's own config/tillr/watch/ (D-OD8). It is nil in the
// tillr source repository.
func (l *Loop) consumerCoreRuleIDs(ctx context.Context) map[string]bool {
	if l.cfg.Root == "" || invariants.IsTillrSourceRepo(l.cfg.Root) {
		return nil
	}
	return alertroute.ConsumerCoreSkipRules(l.effectiveWatchRules(ctx), nil)
}

// fileTriageDefectForRule is fileTriageDefect with the consumer-repo guard: it
// files nothing for a shipped tillr rule in a consumer repository and returns
// "", so the caller's triage failure record escalates to the operator session.
func (l *Loop) fileTriageDefectForRule(ctx context.Context, s *store.Store, subject, ruleID, alertID, dedupKey, title, words string) string {
	if l.cfg.Root != "" && !invariants.IsTillrSourceRepo(l.cfg.Root) &&
		(strings.HasPrefix(dedupKey, "triage-run-failed:") || strings.HasPrefix(dedupKey, "triage-stage-failed:")) {
		return ""
	}
	if l.consumerCoreRuleIDs(ctx)[ruleID] {
		return ""
	}
	return l.fileTriageDefect(ctx, s, alertID, subject, ruleID, dedupKey, title, words)
}

// fileTriageDefect files the triage-infrastructure meta-item. It deliberately
// passes no Alerts: a link would be a governing alert_item_links row and would
// hijack the subject alert's quiet/wake loop; alertID is diagnostic only.
func (l *Loop) fileTriageDefect(ctx context.Context, s *store.Store, alertID, subject, ruleID, dedupKey, title, words string) string {
	var itemID string
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if subject == "" && ruleID == "" {
			_ = watch.ReadSidecarOrStore(ctx, s.Path(), tx.Reader(), func(q watch.StateQuerier) error {
				return q.QueryRow(`SELECT subject_key, rule_id FROM alert_episodes WHERE alert_id = ?`, alertID).Scan(&subject, &ruleID)
			})
		}
		topics, topicErr := alertroute.AlertTopics(tx.Reader(), subject, ruleID)
		if topicErr != nil {
			return topicErr
		}
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:        []byte(words),
			Title:        title,
			Seat:         item.SeatBuild,
			Workflow:     item.SingleWorkerWorkflow,
			FiledBy:      "tillr-triage",
			DedupKey:     dedupKey,
			Topics:       topics,
			IntakeSource: item.IntakeSourceAlertTriage,
			Ordinary:     true,
			Destination:  item.Destination{To: "last"},
			At:           l.cfg.Now().UTC(),
			By:           "tillr-triage",
			Via:          "tillr-drain",
		})
		if err != nil {
			return err
		}
		var payload struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return err
		}
		itemID = payload.ItemID
		return nil
	})
	if err != nil {
		l.reportf("loop: alert triage could not file defect item for %s: %v\n", alertID, err)
		return ""
	}
	return itemID
}

// routeResolvedAlerts files an investigation item for each resolved alert nobody
// investigated and no item answers, leaving rules a runnable triage seat owns to it
// and skipping core/shipped tillr-watch rules in consumer repositories.
func (l *Loop) routeResolvedAlerts(ctx context.Context) {
	effective := l.effectiveWatchRules(ctx)
	var skip map[string]bool
	if l.hasRunnableTriageSeat() {
		skip = map[string]bool{}
		for _, r := range effective {
			if r.Enabled && r.Delivery.EffectiveReceiver() == "triage" {
				skip[r.ID] = true
			}
		}
	}
	consumerRepo := !invariants.IsTillrSourceRepo(l.cfg.Root)
	wStore, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		return
	}
	defer wStore.Close()
	if _, err := alertroute.RouteWithOptions(ctx, wStore, l.cfg.Now(), alertroute.Options{
		SkipRules:    skip,
		ConsumerRepo: consumerRepo,
		Rules:        effective,
	}); err != nil {
		l.reportf("loop: alert routing failed: %v\n", err)
	}
}

func (l *Loop) routeAutoItems(ctx context.Context) {
	effective := l.effectiveWatchRules(ctx)
	consumerRepo := l.cfg.Root != "" && !invariants.IsTillrSourceRepo(l.cfg.Root)
	wStore, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		l.reportf("loop: auto-item routing could not open store: %v\n", err)
		return
	}
	defer wStore.Close()
	if _, err := alertroute.RouteAutoItems(ctx, wStore, l.cfg.Now(), alertroute.AutoItemOptions{
		ConsumerRepo: consumerRepo,
		Rules:        effective,
	}); err != nil {
		l.reportf("loop: auto-item routing failed: %v\n", err)
	}
}

func (l *Loop) recoverStaleTriageClaims(ctx context.Context) {
	if l.cfg.Store == "" || ctx.Err() != nil {
		return
	}
	if err := recoverStaleOutsideWorkTriageClaims(ctx, l.cfg.Store, l.isTriageRunActive, l.cfg.Now()); err != nil {
		l.reportf("loop: outside-work triage stale claim recovery failed: %v\n", err)
	}
	rdStore, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return
	}
	var claims []watch.ActiveTriageClaim
	if watch.HasSidecar(l.cfg.Store) {
		err = watch.ReadSidecarOrStore(ctx, l.cfg.Store, nil, func(q watch.StateQuerier) error {
			var qErr error
			claims, qErr = watch.ReadActiveTriageClaims(q)
			return qErr
		})
	} else {
		_ = rdStore.ReadTx(ctx, func(rd *store.Reader) error {
			claims, err = watch.ReadActiveTriageClaims(rd)
			return err
		})
	}
	if err != nil || len(claims) == 0 {
		_ = rdStore.Close()
		return
	}
	type staleClaim struct {
		claim  watch.ActiveTriageClaim
		reason string
	}
	var stale []staleClaim
	_ = rdStore.ReadTx(ctx, func(rd *store.Reader) error {
		for _, c := range claims {
			if l.isTriageRunActive(c.ActiveRunID) {
				continue
			}
			env, found, qErr := run.StatusRecord(rd, c.ActiveRunID)
			if qErr != nil {
				continue
			}
			var status struct {
				Run *run.Record `json:"run"`
			}
			if found {
				// The status envelope wraps the run record under "run"; an
				// undecodable or run-less payload is skipped, never read as an
				// empty state.
				if err := json.Unmarshal(env.Payload, &status); err != nil || status.Run == nil {
					continue
				}
			}
			var leased int
			_ = rd.QueryRow(`SELECT COUNT(*) FROM lanes WHERE run_id = ? AND state = ?`, c.ActiveRunID, run.LaneStateLeased).Scan(&leased)
			if !found {
				stale = append(stale, staleClaim{claim: c, reason: fmt.Sprintf("triage run %s is missing from runs table", c.ActiveRunID)})
			} else if status.Run.State == "" {
				stale = append(stale, staleClaim{claim: c, reason: fmt.Sprintf("triage run %s has no recorded state", c.ActiveRunID)})
			} else if status.Run.State != run.StateRunning {
				stale = append(stale, staleClaim{claim: c, reason: fmt.Sprintf("triage run %s is terminal (%s)", c.ActiveRunID, status.Run.State)})
			} else if leased == 0 {
				stale = append(stale, staleClaim{claim: c, reason: fmt.Sprintf("triage run %s has no live lane lease", c.ActiveRunID)})
			}
		}
		return nil
	})
	_ = rdStore.Close()
	if len(stale) == 0 {
		return
	}

	wStore, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		l.reportf("loop: alert triage stale claim recovery could not open store: %v\n", err)
		return
	}
	defer wStore.Close()

	eval, closeStaleEval := l.watchEvaluator(ctx, wStore)
	defer closeStaleEval()
	for _, sc := range stale {
		// Re-check liveness: a run registered since the scan owns its claim.
		if l.isTriageRunActive(sc.claim.ActiveRunID) {
			continue
		}
		// Clear the claim first, as a compare-and-swap on the run ID the scan
		// read. The single UPDATE is the linearization point: a claim that
		// settled or changed since the scan is left alone, and only the pass
		// that clears it files the defect.
		if err := eval.RecordTriageFailure(ctx, sc.claim.AlertID, watch.TriageFailureOptions{
			RunID:               sc.claim.ActiveRunID,
			Finding:             sc.reason,
			ActionNeeded:        fmt.Sprintf("inspect stale triage claim %s for alert %s (%s)", sc.claim.ActiveRunID, sc.claim.AlertID, sc.claim.RuleID),
			ExpectedActiveRunID: sc.claim.ActiveRunID,
		}); err != nil {
			if !errors.Is(err, watch.ErrTriageClaimChanged) {
				l.reportf("loop: alert triage stale claim escalation failed for %s: %v\n", sc.claim.AlertID, err)
			}
			continue
		}
		// Stale active_triage_run_id claims are tillr-internal store/runtime defects,
		// so never file them into a consumer repository's work queue.
		if l.cfg.Root == "" || invariants.IsTillrSourceRepo(l.cfg.Root) {
			dedupKey := "triage-stale-claim:" + sc.claim.RuleID
			title := fmt.Sprintf("Fix stale alert triage claim for rule %s", sc.claim.RuleID)
			words := fmt.Sprintf("Alert %s (rule %s, subject %s) had stale active_triage_run_id %s: %s.\n",
				sc.claim.AlertID, sc.claim.RuleID, sc.claim.SubjectKey, sc.claim.ActiveRunID, sc.reason)
			_ = l.fileTriageDefectForRule(ctx, wStore, sc.claim.SubjectKey, sc.claim.RuleID, sc.claim.AlertID, dedupKey, title, words)
		}
	}
}

// subjectItemRuleIDs returns the IDs of refusal-history threshold rules keyed by
// a queue item alone (group_by item_id, reading drain.refusal events), such as
// drain-item-fifth-attempt: their threshold is met by that item's own refusal
// and attempt history. Rules grouped by anything beyond the item are excluded.
func subjectItemRuleIDs(rules []watch.Rule) map[string]bool {
	var out map[string]bool
	for _, r := range rules {
		if r.When.GroupBy != "item_id" || len(r.When.GroupByList) > 0 || len(r.When.GroupByAny) > 0 {
			continue
		}
		if !slices.Contains(r.Reads.Events, "drain.refusal") {
			continue
		}
		if out == nil {
			out = map[string]bool{}
		}
		out[r.ID] = true
	}
	return out
}

// subjectItemID returns the queue item an item-keyed episode measures: the
// item_id variable when the alert carries one, otherwise the subject key.
func subjectItemID(ep watch.EligibleTriageEpisode) string {
	if strings.TrimSpace(ep.VariablesJSON) != "" && ep.VariablesJSON != "{}" {
		var vars map[string]string
		if json.Unmarshal([]byte(ep.VariablesJSON), &vars) == nil && strings.TrimSpace(vars["item_id"]) != "" {
			return strings.TrimSpace(vars["item_id"])
		}
	}
	return ep.SubjectKey
}

// consumerCoreEscalation words the operator-session escalation for a shipped
// rule in a consumer repository. A subject-item threshold alert points the
// operator at the consumer item's own refusal and attempt history, since the
// rule shipping with tillr does not make the item's attempts a tillr fault.
func consumerCoreEscalation(ep watch.EligibleTriageEpisode, subjectItem bool) (string, string) {
	if subjectItem {
		itemID := subjectItemID(ep)
		return fmt.Sprintf("%s is a threshold alert on consumer item %s; the rule ships with tillr, but the refusals and attempts are this repository's own item history", ep.RuleID, itemID),
			fmt.Sprintf("inspect item %s refusal and attempt history (tillr drain why %s) in the operator session and fix or split the recurring cause; alert %s (%s)", itemID, itemID, ep.AlertID, ep.RuleID)
	}
	return fmt.Sprintf("%s is a shipped tillr watch rule; a consumer repository files no local queue item for it", ep.RuleID),
		fmt.Sprintf("inspect alert %s (%s) in the operator session; report a tillr-side fault upstream", ep.AlertID, ep.RuleID)
}

func (l *Loop) dispatchAlertTriage(ctx context.Context) {
	if l.cfg.Store == "" || ctx.Err() != nil {
		return
	}
	l.routeResolvedAlerts(ctx)
	l.routeAutoItems(ctx)
	l.syncTriageReceiver()
	policy := l.currentPolicy()
	if policy == nil {
		return
	}
	backendName := strings.TrimSpace(policy.Seats[item.SeatTriage])
	if backendName == "" {
		return
	}
	if _, ok := policy.Backends[backendName]; !ok {
		return
	}
	ruleIDs := l.triageRuleIDs(ctx)
	if len(ruleIDs) == 0 {
		return
	}

	rdStore, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return
	}
	var eligible []watch.EligibleTriageEpisode
	var recentStoreRows []recentTriagedEpisode
	var activeLaneItems map[string]bool
	var runningTriageLanes map[string]bool
	var knownItems map[string]bool
	var dispatchSources []string
	var dispatchRoadmaps []string
	var dispatchUnpaused []string
	var shut map[string]bool
	var closedPlans map[string]pol.ClosedBackendAlertPlan
	now := l.cfg.Now().UTC()
	cooldown := l.triageCooldown()
	var sidecarErr error
	if watch.HasSidecar(l.cfg.Store) {
		sidecarErr = watch.ReadSidecarOrStore(ctx, l.cfg.Store, nil, func(q watch.StateQuerier) error {
			var qErr error
			eligible, qErr = watch.ReadEligibleTriageEpisodes(q, ruleIDs)
			if qErr != nil || len(eligible) == 0 {
				return qErr
			}
			recentStoreRows, qErr = readRecentTriagedEpisodes(q, now, cooldown)
			return qErr
		})
	}
	readErr := sidecarErr
	if readErr == nil {
		readErr = rdStore.ReadTx(ctx, func(rd *store.Reader) error {
			var qErr error
			if !watch.HasSidecar(l.cfg.Store) {
				eligible, qErr = watch.ReadEligibleTriageEpisodes(rd, ruleIDs)
				if qErr != nil {
					return qErr
				}
				if len(eligible) > 0 {
					recentStoreRows, qErr = readRecentTriagedEpisodes(rd, now, cooldown)
					if qErr != nil {
						return qErr
					}
				}
			}
			if len(eligible) > 0 {
				pilot, err := runtimeconfig.ReadDispatchPilotFromReader(rd)
				if err != nil || pilot != nil {
					eligible = nil
					return err
				}
				storedSources, sourcesSet, qErr := runtimeconfig.ReadDispatchIntakeSourcesPresenceFromReader(rd)
				if qErr != nil {
					return qErr
				}
				dispatchRoadmaps, qErr = runtimeconfig.ReadDispatchRoadmapFocusFromReader(rd)
				if qErr != nil {
					return qErr
				}
				var scopeActive bool
				scopeActive, dispatchSources, _ = runtimeconfig.EffectiveDispatchScope(storedSources, sourcesSet, dispatchRoadmaps, nil, nil)
				if scopeActive && !slices.Contains(dispatchSources, definition.IntakeSourceAlertTriage) {
					dispatchUnpaused, qErr = runtimeconfig.ReadDispatchScopeUnpausedFromReader(rd)
					if qErr != nil {
						return qErr
					}
					unpausedSet := make(map[string]bool, len(dispatchUnpaused))
					for _, id := range dispatchUnpaused {
						unpausedSet[id] = true
					}
					filtered := eligible[:0]
					for _, ep := range eligible {
						if unpausedSet[ep.AlertID] {
							filtered = append(filtered, ep)
						}
					}
					eligible = filtered
				}
				if len(eligible) == 0 {
					return nil
				}
				activeLaneItems, qErr = readActiveRunningLaneItems(rd, now)
				if qErr != nil {
					return qErr
				}
				runningTriageLanes, qErr = readBusyTriageLanes(rd)
				if qErr != nil {
					return qErr
				}
				subjects := make([]string, 0, len(eligible)+len(recentStoreRows))
				for _, ep := range eligible {
					subjects = append(subjects, ep.SubjectKey)
				}
				for _, r := range recentStoreRows {
					subjects = append(subjects, r.subjectKey)
				}
				knownItems = readKnownItemSubjects(rd, subjects)
				shut, qErr = readQuotaShutBackends(rd, now, policy)
				if qErr != nil {
					return qErr
				}
				for _, ep := range eligible {
					if ep.RuleID != "drain-backend-closed" {
						continue
					}
					if closedPlans == nil {
						closedPlans = map[string]pol.ClosedBackendAlertPlan{}
					}
					plan, pErr := pol.PrepareClosedBackendAlert(ctx, rd, policy, ep.SubjectKey, ep.AlertID, ep.TrackingItemID, shut, now)
					if pErr != nil {
						return pErr
					}
					closedPlans[ep.AlertID] = plan
				}
			}
			return nil
		})
	}
	_ = rdStore.Close()
	if readErr != nil {
		l.reportf("loop: alert triage read failed: %v\n", readErr)
		return
	}
	if len(eligible) == 0 {
		return
	}

	wStore, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		l.reportf("loop: alert triage dispatch could not open store: %v\n", err)
		return
	}
	defer wStore.Close()

	eval, closeDispatchEval := l.watchEvaluator(ctx, wStore)
	defer closeDispatchEval()

	recentStoreKeys := map[string]bool{}
	for _, r := range recentStoreRows {
		for _, k := range triageEpisodeDebounceKeys(r.alertID, r.ruleID, r.subjectKey, r.trackingItemID, r.variablesJSON, knownItems) {
			recentStoreKeys[k] = true
		}
	}

	consumerCore := l.consumerCoreRuleIDs(ctx)
	subjectItemRules := subjectItemRuleIDs(l.effectiveWatchRules(ctx))
	for _, ep := range eligible {
		if ctx.Err() != nil {
			return
		}
		if consumerCore[ep.RuleID] {
			finding, action := consumerCoreEscalation(ep, subjectItemRules[ep.RuleID])
			if err := eval.RecordTriage(ctx, ep.AlertID, watch.RecordTriageOptions{
				RunID:        "drain-consumer-core-" + ep.AlertID,
				Outcome:      "escalated",
				EscalateTo:   "operator-session",
				Finding:      finding,
				ActionNeeded: action,
			}); err != nil {
				l.reportf("loop: consumer-core alert escalation failed for %s: %v\n", ep.AlertID, err)
			}
			continue
		}
		if l.hasActiveRunningLaneForEpisode(ep, activeLaneItems) {
			continue
		}
		debounceKeys := triageEpisodeDebounceKeys(ep.AlertID, ep.RuleID, ep.SubjectKey, ep.TrackingItemID, ep.VariablesJSON, knownItems)
		debounced := l.isRecentlyTriagedInMemory(debounceKeys, now, cooldown)
		if !debounced {
			for _, k := range debounceKeys {
				if recentStoreKeys[k] {
					debounced = true
					break
				}
			}
		}
		if debounced {
			continue
		}
		if ep.RuleID == "drain-backend-closed" {
			if plan, ok := closedPlans[ep.AlertID]; ok {
				if plan.WaitingBackoff {
					continue
				}
				if len(plan.BlockedRepairSeats) > 0 {
					opts := watch.RecordTriageOptions{
						RunID:        "drain-reachability-" + ep.AlertID,
						Outcome:      "escalated",
						EscalateTo:   "operator-session",
						Finding:      plan.Packet.Format(),
						ActionNeeded: plan.Packet.ActionNeeded,
					}
					if plan.Packet.LinkedItemID != "" {
						opts.ItemID = plan.Packet.LinkedItemID
						opts.OutcomeKind = "fix-fault"
					}
					if err := eval.RecordTriage(ctx, ep.AlertID, opts); err != nil {
						l.reportf("loop: self-repair reachability escalation failed for %s: %v\n", ep.AlertID, err)
					}
					continue
				}
			}
		}
		if shut[backendName] {
			finding := fmt.Sprintf("triage backend %s is closed (quota-shut)", backendName)
			action := fmt.Sprintf("reopen backend %s or wait for its quota window, then inspect alert %s (%s)", backendName, ep.AlertID, ep.RuleID)
			if err := eval.RecordTriageFailure(ctx, ep.AlertID, watch.TriageFailureOptions{
				Finding:      finding,
				ActionNeeded: action,
			}); err != nil {
				l.reportf("loop: alert triage closed-backend escalation failed for %s: %v\n", ep.AlertID, err)
			}
			continue
		}

		avail := l.maxConcurrentTriage() - l.activeTriageCount()
		if avail <= 0 {
			return
		}
		slot := l.allocateTriageSlotAvoiding(runningTriageLanes)
		if slot == "" {
			return
		}

		seq := l.triageRT.seq.Add(1)
		runID := fmt.Sprintf("triage-%s-%d-%d", ep.AlertID, now.UnixMilli(), seq)
		capOK, _, capErr := l.tryAcquireAdHocCapSlot(ctx, runID, slot, ep.AlertID, backendName, item.SeatTriage, "triage", "")
		if capErr != nil {
			l.releaseTriageSlot(slot)
			l.reportf("loop: alert triage cap check failed for %s: %v\n", ep.AlertID, capErr)
			return
		}
		if !capOK {
			l.releaseTriageSlot(slot)
			return
		}
		// Register before the durable claim: a recovery pass that reads
		// active_triage_run_id = runID must already see it as live.
		l.registerActiveTriage(runID, slot)
		if err := eval.ClaimTriage(ctx, ep.AlertID, runID); err != nil {
			l.unregisterActiveTriage(runID)
			l.releaseAdHocCapSlot(runID)
			l.releaseTriageSlot(slot)
			if !errors.Is(err, watch.ErrTriageAlreadyClaimed) && !errors.Is(err, watch.ErrTriageNotEligible) {
				l.reportf("loop: alert triage claim failed for %s: %v\n", ep.AlertID, err)
			}
			continue
		}

		req := *policy.Request(ep.AlertID, slot, runID, backendName)
		req.Seat = item.SeatTriage
		req.WorkingDir = "work"
		req.MaxTurns = l.resolveTriageMaxTurns(req.MaxTurns)

		if err := l.stageTriageBrief(ctx, wStore, ep, slot, runID, backendName, req.TimeoutMS, policy); err != nil {
			// runID stays registered until the claim is cleared, so recovery
			// never reads this live claim as missing from runs.
			itemID := ""
			outcomeKind := ""
			if ctx.Err() == nil {
				dedupKey := "triage-stage-failed:" + ep.RuleID
				itemID = l.fileTriageDefectForRule(ctx, wStore, ep.SubjectKey, ep.RuleID, ep.AlertID, dedupKey,
					fmt.Sprintf("Fix alert triage brief staging failure for %s", ep.RuleID),
					fmt.Sprintf("Failed to stage triage brief for alert %s (%s): %v\n", ep.AlertID, ep.RuleID, err))
				if itemID != "" {
					outcomeKind = "fix-fault"
				}
			}
			if rfErr := eval.RecordTriageFailure(context.WithoutCancel(ctx), ep.AlertID, watch.TriageFailureOptions{
				RunID:        runID,
				Finding:      fmt.Sprintf("triage brief staging failed: %v", err),
				ActionNeeded: fmt.Sprintf("inspect triage staging for alert %s (%s)", ep.AlertID, ep.RuleID),
				ItemID:       itemID,
				OutcomeKind:  outcomeKind,
			}); rfErr != nil {
				l.reportf("loop: alert triage staging failure escalation failed for %s: %v\n", ep.AlertID, rfErr)
			}
			l.releaseAdHocCapSlot(runID)
			l.releaseTriageSlot(slot)
			l.unregisterActiveTriage(runID)
			continue
		}

		l.recordTriageCooldown(debounceKeys, now, cooldown)
		l.triageWG.Add(1)
		go func(ep watch.EligibleTriageEpisode, slot, runID string, req run.Request) {
			defer l.triageWG.Done()
			rec, _, runErr := l.cfg.Steps.Run(ctx, req)
			l.finishAlertTriage(ctx, ep, slot, runID, rec, runErr)
		}(ep, slot, runID, req)
	}
}

func (l *Loop) resolveTriageTemplatePath() string {
	if l.cfg.TriageTemplate != "" {
		return l.cfg.TriageTemplate
	}
	if stager, ok := l.cfg.Stage.(*LaneStager); ok && stager != nil && stager.Template != "" {
		candidate := filepath.Join(filepath.Dir(stager.Template), "brief-template-triage.md")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	if l.cfg.Root != "" {
		candidate := filepath.Join(l.cfg.Root, "tools", "tillr-run", "backends", "brief-template-triage.md")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	if backendsDir, err := run.ResolveBackendsDir(); err == nil {
		return filepath.Join(backendsDir, "brief-template-triage.md")
	}
	return "brief-template-triage.md"
}

func (l *Loop) stageTriageBrief(
	ctx context.Context,
	s *store.Store,
	ep watch.EligibleTriageEpisode,
	slot, runID, backendName string,
	timeoutMS int,
	policy *Policy,
) error {
	tmplPath := l.resolveTriageTemplatePath()
	rawTmpl, err := os.ReadFile(tmplPath)
	if err != nil {
		return fmt.Errorf("read triage template %s: %w", tmplPath, err)
	}

	laneDir := filepath.Join(l.cfg.LaneRoot, slot)
	targetDir := filepath.Join(laneDir, "work")
	durableDir := run.DurableDir(laneDir, runID)
	for _, dir := range []string{laneDir, targetDir, durableDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create triage dir %s: %w", dir, err)
		}
	}

	storePath := l.cfg.Store
	if storePath != "" && !filepath.IsAbs(storePath) {
		if abs, err := filepath.Abs(storePath); err == nil {
			storePath = abs
		}
	}
	repoRoot := l.cfg.Root
	if repoRoot != "" && !filepath.IsAbs(repoRoot) {
		if abs, err := filepath.Abs(repoRoot); err == nil {
			repoRoot = abs
		}
	}

	corrCtx := "(none)"
	var alertTopics []string
	if watch.HasSidecar(s.Path()) {
		_ = watch.ReadSidecarOrStore(ctx, s.Path(), nil, func(q watch.StateQuerier) error {
			if c, qErr := watch.ReadTriageCorrelationContext(q, ep.AlertID, l.cfg.Now()); qErr == nil && c != "" {
				corrCtx = c
			}
			return nil
		})
	}
	_ = s.ReadTx(ctx, func(rd *store.Reader) error {
		if !watch.HasSidecar(s.Path()) {
			if c, qErr := watch.ReadTriageCorrelationContext(rd, ep.AlertID, l.cfg.Now()); qErr == nil && c != "" {
				corrCtx = c
			}
		}
		if ep.RuleID == "drain-backend-closed" {
			if plan, pErr := pol.PrepareClosedBackendAlert(ctx, rd, policy, ep.SubjectKey, ep.AlertID, ep.TrackingItemID, nil, l.cfg.Now().UTC()); pErr == nil {
				pktCtx := plan.Packet.FormatForTriage(ep.AlertID, storePath, runID)
				if corrCtx == "(none)" {
					corrCtx = pktCtx
				} else {
					corrCtx = corrCtx + "\n\n" + pktCtx
				}
			}
		}
		if l.cfg.ContextDAG {
			if topics, topicErr := alertroute.AlertTopics(rd, ep.SubjectKey, ep.RuleID); topicErr == nil {
				alertTopics = topics
			}
		}
		if ciCtx := hostedCITriageContext(rd, l.ciSettings(), ep.RuleID, ep.SubjectKey, ep.AlertID, storePath); ciCtx != "" {
			if corrCtx == "(none)" {
				corrCtx = ciCtx
			} else {
				corrCtx = corrCtx + "\n\n" + ciCtx
			}
		}
		return nil
	})
	corrCtx = appendLaneEnvFacts(repoRoot, durableDir, corrCtx)

	epMeta := fmt.Sprintf(
		"- **alert_id:** %s\n- **rule_id:** %s\n- **subject_key:** %s\n- **state:** %s\n- **severity:** %s\n- **condition_fingerprint:** %s\n- **repeat_count:** %d\n- **reopen_count_for_item:** %d\n- **tracking_item_id:** %s\n- **variables:** `%s`",
		ep.AlertID, ep.RuleID, ep.SubjectKey, ep.State, ep.Severity, ep.ConditionFingerprint,
		ep.ObservationCount, ep.ReopenCountForItem, ep.TrackingItemID, ep.VariablesJSON,
	)

	timeoutText := wallWords(timeoutMS)
	var trunkHead string
	if l.cfg.ContextDAG {
		trunkHead, _ = l.revParse(ctx, repoRoot, "HEAD")
	}
	evidence := contextdag.BuildAlertEvidenceBundle(ctx, contextdag.AlertEvidenceInput{
		RepoRoot: repoRoot, BaseSHA: trunkHead, StorePath: storePath, AlertID: ep.AlertID, SkipContextDAG: !l.cfg.ContextDAG,
		SubjectKey: ep.SubjectKey, TrackingItemID: ep.TrackingItemID, VariablesJSON: ep.VariablesJSON, EpisodeMetadata: epMeta, ExplicitTags: alertTopics,
	})

	replacements := []string{
		"{{ALERT_ID}}", ep.AlertID,
		"{{RULE_ID}}", ep.RuleID,
		"{{RUN_ID}}", runID,
		"{{BACKEND}}", backendName,
		"{{STORE_PATH}}", storePath,
		"{{REPO_ROOT}}", repoRoot,
		"{{TARGET}}", targetDir,
		"{{DURABLE_DIR}}", durableDir,
		"{{DATE}}", l.cfg.Now().UTC().Format("2006-01-02"),
		"{{TIMEOUT_SECONDS}}", timeoutText,
		"{{SEAT_LINES}}", seatLines(policy),
		"{{EPISODE_METADATA}}", epMeta,
		"{{TIMELINE_BUNDLE}}", ep.BundleJSON,
		"{{CORRELATION_CONTEXT}}", corrCtx,
	}
	rendered := strings.NewReplacer(replacements...).Replace(string(rawTmpl))
	rendered += "\n" + evidence

	braceCount := strconv.Itoa(braceLiteralCount(rendered)) + "\n"
	endingCap := run.EndingFooter + "\n"
	briefPath := filepath.Join(laneDir, "brief.md")
	if err := os.WriteFile(briefPath, []byte(rendered), 0o644); err != nil {
		return fmt.Errorf("write triage brief %s: %w", briefPath, err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, braceLiteralsFile), []byte(braceCount), 0o644); err != nil {
		return fmt.Errorf("write triage brace-literals %s: %w", filepath.Join(laneDir, braceLiteralsFile), err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, endingCapabilityFile), []byte(endingCap), 0o644); err != nil {
		return fmt.Errorf("write triage ending-capability %s: %w", filepath.Join(laneDir, endingCapabilityFile), err)
	}
	if l.cfg.Root != "" {
		archiveDir := RunDir(l.cfg.Root, runID)
		if err := os.MkdirAll(archiveDir, 0o755); err == nil {
			_ = os.WriteFile(filepath.Join(archiveDir, "brief.md"), []byte(rendered), 0o644)
			_ = os.WriteFile(filepath.Join(archiveDir, braceLiteralsFile), []byte(braceCount), 0o644)
			_ = os.WriteFile(filepath.Join(archiveDir, endingCapabilityFile), []byte(endingCap), 0o644)
		}
	}
	return nil
}

func (l *Loop) finishAlertTriage(
	ctx context.Context,
	ep watch.EligibleTriageEpisode,
	slot, runID string,
	rec run.Record,
	runErr error,
) {
	defer l.signalTriageWake()
	defer l.releaseTriageRun(runID, slot)

	if ctx.Err() != nil && (runErr != nil || errors.Is(runErr, context.Canceled)) {
		return
	}

	wStore, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		l.reportf("loop: alert triage finish could not open store for %s: %v\n", ep.AlertID, err)
		return
	}
	defer wStore.Close()

	var st watch.TriageEpisodeState
	var found bool
	var itemOpen, silenced bool
	var readErr error
	if watch.HasSidecar(l.cfg.Store) {
		readErr = watch.ReadSidecarOrStore(ctx, l.cfg.Store, nil, func(q watch.StateQuerier) error {
			var qErr error
			st, found, qErr = watch.ReadTriageEpisodeState(q, ep.AlertID)
			if qErr != nil || !found {
				return qErr
			}
			if st.TrackingItemID != "" {
				silenced, qErr = watch.HasActiveSilenceForItem(q, st.RuleID, st.VariablesJSON, st.TrackingItemID, l.cfg.Now())
			}
			return qErr
		})
		if readErr == nil && found && st.TrackingItemID != "" {
			readErr = wStore.ReadTx(ctx, func(rd *store.Reader) error {
				itemOpen = isTrackingItemOpen(rd, st.TrackingItemID)
				return nil
			})
		}
	} else {
		readErr = wStore.ReadTx(ctx, func(rd *store.Reader) error {
			var qErr error
			st, found, qErr = watch.ReadTriageEpisodeState(rd, ep.AlertID)
			if qErr != nil || !found {
				return qErr
			}
			if st.TrackingItemID != "" {
				itemOpen = isTrackingItemOpen(rd, st.TrackingItemID)
				silenced, qErr = watch.HasActiveSilenceForItem(rd, st.RuleID, st.VariablesJSON, st.TrackingItemID, l.cfg.Now())
			}
			return qErr
		})
	}
	if readErr != nil {
		l.reportf("loop: alert triage finish could not read episode %s: %v\n", ep.AlertID, readErr)
		return
	}

	if found {
		finishKeys := triageEpisodeDebounceKeys(ep.AlertID, ep.RuleID, ep.SubjectKey, st.TrackingItemID, st.VariablesJSON, nil)
		if ep.TrackingItemID != "" {
			finishKeys = append(finishKeys, "item:"+ep.TrackingItemID)
		}
		l.recordTriageCooldown(finishKeys, l.cfg.Now().UTC(), l.triageCooldown())
	}

	eval, closeFinishEval := l.watchEvaluator(ctx, wStore)
	defer closeFinishEval()

	timedOut := rec.EndCause == run.EndTimeLimit || rec.State == run.StateTimedOut
	nonZeroExit := rec.ExitCode == nil || *rec.ExitCode != 0

	h := &alertTriageFinishHandlers{
		loop:   l,
		wStore: wStore,
		eval:   eval,
		ep:     ep,
		runID:  runID,
		rec:    rec,
		runErr: runErr,
	}
	finishIn := alertrouting.FinishInput{
		AlertID:            ep.AlertID,
		RunID:              runID,
		Found:              found,
		ActiveTriageRunID:  st.ActiveTriageRunID,
		TriageState:        st.TriageState,
		TriageOutcome:      st.TriageOutcome,
		TriageOutcomeKind:  st.TriageOutcomeKind,
		TriageFinding:      st.TriageFinding,
		TrackingItemID:     st.TrackingItemID,
		ReopenCountForItem: st.ReopenCountForItem,
		ItemOpen:           itemOpen,
		Silenced:           silenced,
		HasRunErr:          runErr != nil,
		NonZeroExit:        nonZeroExit,
		TimedOut:           timedOut,
	}
	if _, err := alertrouting.Step(ctx, alertrouting.StateClaimed, alertrouting.EventFinish, finishIn, h); err != nil {
		l.reportf("loop: alert triage finish routing failed for %s: %v\n", ep.AlertID, err)
	}
}

type alertTriageFinishHandlers struct {
	loop   *Loop
	wStore *store.Store
	eval   watch.Evaluator
	ep     watch.EligibleTriageEpisode
	runID  string
	rec    run.Record
	runErr error
}

func (h *alertTriageFinishHandlers) HasRunnableTriageSeat(_ context.Context, _ alertrouting.ClaimInput) (bool, error) {
	return h.loop.hasRunnableTriageSeat(), nil
}

func (h *alertTriageFinishHandlers) ClaimAndStageTriage(_ context.Context, _ alertrouting.ClaimInput) (alertrouting.ClaimOutput, error) {
	return alertrouting.ClaimOutput{}, errors.New("alertrouting: ClaimAndStageTriage is not valid during finish")
}

func (h *alertTriageFinishHandlers) EpisodeSettledRepeatFlood(_ context.Context, in alertrouting.FinishInput) (bool, error) {
	return in.Found && in.ActiveTriageRunID == "" &&
		in.TriageState == "settled" && in.TriageOutcome == "linked" &&
		in.TrackingItemID != "" && in.ReopenCountForItem >= 3 && in.ItemOpen && !in.Silenced, nil
}

func (h *alertTriageFinishHandlers) EpisodeAlreadySettled(_ context.Context, in alertrouting.FinishInput) (bool, error) {
	return in.Found && in.ActiveTriageRunID == "" && in.TriageState == "settled", nil
}

func (h *alertTriageFinishHandlers) EpisodeAlreadyEscalated(_ context.Context, in alertrouting.FinishInput) (bool, error) {
	return in.Found && in.ActiveTriageRunID == "" && in.TriageState == "escalated", nil
}

func (h *alertTriageFinishHandlers) RunFailedOrUnrecorded(_ context.Context, in alertrouting.FinishInput) (bool, error) {
	unrecorded := !in.Found || in.ActiveTriageRunID != "" || (in.TriageState != "settled" && in.TriageState != "escalated")
	return in.HasRunErr || in.NonZeroExit || in.TimedOut || unrecorded, nil
}

func (h *alertTriageFinishHandlers) EscalateRepeatFlood(ctx context.Context, in alertrouting.FinishInput) (alertrouting.FinishOutput, error) {
	outcomeKind := in.TriageOutcomeKind
	if outcomeKind != "fix-fault" && outcomeKind != "fix-rule" {
		outcomeKind = "fix-fault"
	}
	finding := strings.TrimSpace(in.TriageFinding)
	if finding == "" {
		finding = fmt.Sprintf("linked to %s", in.TrackingItemID)
	}
	finding = fmt.Sprintf("%s; reopen_count_for_item=%d >= 3 without an active silence", finding, in.ReopenCountForItem)
	actionNeeded := fmt.Sprintf("decide whether to silence repeat alerts: tillr watch silence %s --store %s --by operator-session --item %s --reason \"repeat flood (%d reopens) while %s is open\" --until-change",
		h.ep.AlertID, h.loop.cfg.Store, in.TrackingItemID, in.ReopenCountForItem, in.TrackingItemID)
	if err := h.eval.RecordTriage(ctx, h.ep.AlertID, watch.RecordTriageOptions{
		RunID:        h.runID,
		Outcome:      "escalated",
		OutcomeKind:  outcomeKind,
		ItemID:       in.TrackingItemID,
		Finding:      finding,
		EscalateTo:   "operator-session",
		ActionNeeded: actionNeeded,
	}); err != nil {
		h.loop.reportf("loop: alert triage repeat-flood escalation failed for %s: %v\n", h.ep.AlertID, err)
	}
	return alertrouting.FinishOutput{Action: "repeat-flood"}, nil
}

// triageFailureDetail names how a failed triage run ended and carries its stderr
// tail, so the filed defect and the recorded finding show the cause.
func triageFailureDetail(rec run.Record) string {
	cause := rec.EndCause
	if cause == "" {
		cause = "none recorded"
	}
	signal := rec.Signal
	if signal == "" {
		signal = "none recorded"
	}
	tail := strings.TrimSpace(rec.StderrTail)
	if tail == "" {
		if logTail := strings.TrimSpace(rawLogTail(rec.ArtifactRefs)); logTail != "" {
			return fmt.Sprintf("; end cause: %s; signal: %s; stderr tail: no stderr recorded; log tail:\n%s", cause, signal, logTail)
		}
		tail = "no stderr recorded"
	}
	return fmt.Sprintf("; end cause: %s; signal: %s; stderr tail:\n%s", cause, signal, tail)
}

func (h *alertTriageFinishHandlers) RecordTriageFailureAndDefect(ctx context.Context, in alertrouting.FinishInput) (alertrouting.FinishOutput, error) {
	var reason string
	switch {
	case h.runErr != nil:
		reason = fmt.Sprintf("triage run %s failed: %v", h.runID, h.runErr)
	case in.TimedOut:
		reason = fmt.Sprintf("triage run %s timed out", h.runID)
	case h.rec.ExitCode == nil:
		reason = fmt.Sprintf("triage run %s ended without an exit code (state=%s)", h.runID, h.rec.State)
	case *h.rec.ExitCode != 0:
		reason = fmt.Sprintf("triage run %s exited with code %d", h.runID, *h.rec.ExitCode)
	default:
		reason = fmt.Sprintf("triage run %s exited 0 without recording a triage outcome", h.runID)
	}
	if h.runErr != nil || in.TimedOut || (h.rec.ExitCode != nil && *h.rec.ExitCode != 0) {
		reason += triageFailureDetail(h.rec)
	}

	var defectItemID, outcomeKind string
	if in.HasRunErr || in.NonZeroExit || in.TimedOut {
		dedupKey := "triage-run-failed:" + h.ep.RuleID
		defectItemID = h.loop.fileTriageDefectForRule(ctx, h.wStore, h.ep.SubjectKey, h.ep.RuleID, h.ep.AlertID, dedupKey,
			fmt.Sprintf("Fix alert triage failure for rule %s", h.ep.RuleID),
			fmt.Sprintf("Triage run %s for alert %s (%s) failed: %s\n", h.runID, h.ep.AlertID, h.ep.RuleID, reason))
		if defectItemID != "" {
			outcomeKind = "fix-fault"
		}
	}

	if h.ep.RuleID == "drain-backend-closed" {
		_ = h.wStore.ReadTx(ctx, func(rd *store.Reader) error {
			if plan, pErr := pol.PrepareClosedBackendAlert(ctx, rd, h.loop.currentPolicy(), h.ep.SubjectKey, h.ep.AlertID, h.ep.TrackingItemID, nil, h.loop.cfg.Now().UTC()); pErr == nil {
				plan.Packet.TriageRunID = h.runID
				reason = reason + "; " + plan.Packet.Format()
			}
			return nil
		})
	}
	if err := h.eval.RecordTriageFailure(ctx, h.ep.AlertID, watch.TriageFailureOptions{
		RunID:        h.runID,
		Finding:      reason,
		ActionNeeded: fmt.Sprintf("inspect failed triage run %s for alert %s (%s)", h.runID, h.ep.AlertID, h.ep.RuleID),
		ItemID:       defectItemID,
		OutcomeKind:  outcomeKind,
	}); err != nil {
		h.loop.reportf("loop: alert triage failure escalation failed for %s: %v\n", h.ep.AlertID, err)
	}
	return alertrouting.FinishOutput{DefectItemID: defectItemID, Action: "triage-failed"}, nil
}

func isTrackingItemOpen(rd *store.Reader, itemID string) bool {
	var state string
	if err := rd.QueryRow(`SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&state); err != nil {
		return false
	}
	return state != "landed" && state != "closed" && state != "abandoned" && state != "deleted" && state != "resolved-elsewhere"
}

func (l *Loop) dispatchOutsideWorkTriage(ctx context.Context) {
	if l.cfg.Store == "" || ctx.Err() != nil {
		return
	}
	sources, err := listEligibleOutsideWorkTriageSources(ctx, l.cfg.Store)
	if err != nil {
		l.reportf("loop: outside-work triage read failed: %v\n", err)
		return
	}
	if len(sources) == 0 {
		return
	}
	rdStore, openErr := store.OpenRead(ctx, l.cfg.Store)
	if openErr != nil {
		l.reportf("loop: outside-work triage read failed: %v\n", openErr)
		return
	}
	readErr := rdStore.ReadTx(ctx, func(rd *store.Reader) error {
		pilot, err := runtimeconfig.ReadDispatchPilotFromReader(rd)
		if err != nil || pilot != nil {
			sources = nil
			return err
		}
		storedSources, sourcesSet, readErr := runtimeconfig.ReadDispatchIntakeSourcesPresenceFromReader(rd)
		if readErr != nil {
			return readErr
		}
		roadmaps, readErr := runtimeconfig.ReadDispatchRoadmapFocusFromReader(rd)
		if readErr != nil {
			return readErr
		}
		scopeActive, dispatchSources, _ := runtimeconfig.EffectiveDispatchScope(storedSources, sourcesSet, roadmaps, nil, nil)
		if !scopeActive || slices.Contains(dispatchSources, definition.IntakeSourceAlertTriage) {
			return nil
		}
		unpaused, readErr := runtimeconfig.ReadDispatchScopeUnpausedFromReader(rd)
		if readErr != nil {
			return readErr
		}
		unpausedSet := make(map[string]bool, len(unpaused))
		for _, id := range unpaused {
			unpausedSet[id] = true
		}
		filtered := sources[:0]
		for _, sourceID := range sources {
			if unpausedSet[sourceID] {
				filtered = append(filtered, sourceID)
			}
		}
		sources = filtered
		return nil
	})
	_ = rdStore.Close()
	if readErr != nil {
		l.reportf("loop: outside-work triage read failed: %v\n", readErr)
		return
	}
	if len(sources) == 0 {
		return
	}
	now := l.cfg.Now().UTC()
	policy := l.currentPolicy()
	backendName := ""
	if policy != nil {
		backendName = strings.TrimSpace(policy.Seats[item.SeatTriage])
	}
	if policy == nil || backendName == "" {
		for _, sourceID := range sources {
			_ = recordMissingOutsideWorkTriageBackendOnce(ctx, l.cfg.Store, sourceID, "no SeatTriage backend configured in policy", now)
		}
		return
	}
	if _, ok := policy.Backends[backendName]; !ok {
		for _, sourceID := range sources {
			_ = recordMissingOutsideWorkTriageBackendOnce(ctx, l.cfg.Store, sourceID, fmt.Sprintf("SeatTriage backend %q missing from policy", backendName), now)
		}
		return
	}
	var shut map[string]bool
	var runningTriageLanes map[string]bool
	rdStore, openErr = store.OpenRead(ctx, l.cfg.Store)
	if openErr != nil {
		l.reportf("loop: outside-work triage read failed: %v\n", openErr)
		return
	}
	readErr = rdStore.ReadTx(ctx, func(rd *store.Reader) error {
		var err error
		shut, err = readQuotaShutBackends(rd, now, policy)
		return err
	})
	_ = rdStore.Close()
	if readErr != nil {
		l.reportf("loop: outside-work triage read failed: %v\n", readErr)
		return
	}
	if shut[backendName] {
		for _, sourceID := range sources {
			_ = recordMissingOutsideWorkTriageBackendOnce(ctx, l.cfg.Store, sourceID, fmt.Sprintf("triage backend %s is closed (quota-shut)", backendName), now)
		}
		return
	}
	if _, reapErr := l.reapDeadAndExpired(ctx, now, nil); reapErr != nil {
		l.reportf("loop: outside-work triage pre-dispatch reap failed: %v\n", reapErr)
	}
	// Read the triage lanes still running after the reap, so a stale run the reap
	// just ended frees its lane for reuse.
	rdStore, openErr = store.OpenRead(ctx, l.cfg.Store)
	if openErr != nil {
		l.reportf("loop: outside-work triage read failed: %v\n", openErr)
		return
	}
	readErr = rdStore.ReadTx(ctx, func(rd *store.Reader) error {
		var err error
		runningTriageLanes, err = readBusyTriageLanes(rd)
		return err
	})
	_ = rdStore.Close()
	if readErr != nil {
		l.reportf("loop: outside-work triage read failed: %v\n", readErr)
		return
	}
	for _, sourceID := range sources {
		if ctx.Err() != nil {
			return
		}
		if l.maxConcurrentTriage()-l.activeTriageCount() <= 0 {
			return
		}
		slot := l.allocateTriageSlotAvoiding(runningTriageLanes)
		if slot == "" {
			return
		}
		seq := l.triageRT.seq.Add(1)
		runID := fmt.Sprintf("ow-triage-%s-%d-%d", sourceID, now.UnixMilli(), seq)
		capOK, _, capErr := l.tryAcquireAdHocCapSlot(ctx, runID, slot, sourceID, backendName, item.SeatTriage, "triage", "")
		if capErr != nil {
			l.releaseTriageSlot(slot)
			l.reportf("loop: outside-work triage cap check failed for %s: %v\n", sourceID, capErr)
			return
		}
		if !capOK {
			l.releaseTriageSlot(slot)
			return
		}
		claimed, err := claimOutsideWorkTriage(ctx, l.cfg.Store, sourceID, runID, now)
		if err != nil || len(claimed) == 0 {
			l.releaseAdHocCapSlot(runID)
			l.releaseTriageSlot(slot)
			if err != nil {
				l.reportf("loop: outside-work triage claim failed for %s: %v\n", sourceID, err)
			}
			continue
		}
		req := *policy.Request(sourceID, slot, runID, backendName)
		req.Seat = item.SeatTriage
		req.WorkingDir = "work"
		req.MaxTurns = l.resolveTriageMaxTurns(req.MaxTurns)
		laneDir := filepath.Join(l.cfg.LaneRoot, slot)
		if err := stageOutsideWorkTriageBrief(ctx, l.cfg.Store, l.cfg.Root, laneDir, runID, sourceID, backendName, req.TimeoutMS, seatLines(policy), now, claimed); err != nil {
			l.releaseAdHocCapSlot(runID)
			l.releaseTriageSlot(slot)
			_ = failOutsideWorkTriage(ctx, l.cfg.Store, sourceID, runID, fmt.Sprintf("outside-work triage brief staging failed: %v", err), now)
			continue
		}
		l.registerActiveTriage(runID, slot)
		l.triageWG.Add(1)
		go func(sourceID, slot, runID string, req run.Request) {
			defer l.triageWG.Done()
			rec, log, runErr := l.cfg.Steps.Run(ctx, req)
			l.finishOutsideWorkTriage(ctx, sourceID, slot, runID, rec, log, runErr)
		}(sourceID, slot, runID, req)
	}
}

func (l *Loop) finishOutsideWorkTriage(
	ctx context.Context,
	sourceItemID, slot, runID string,
	rec run.Record,
	log string,
	runErr error,
) {
	defer l.signalTriageWake()
	defer l.releaseTriageRun(runID, slot)

	if ctx.Err() != nil && (runErr != nil || errors.Is(runErr, context.Canceled)) {
		return
	}
	now := l.cfg.Now().UTC()
	timedOut := rec.EndCause == run.EndTimeLimit || rec.State == run.StateTimedOut
	nonZeroExit := rec.ExitCode == nil || *rec.ExitCode != 0
	if runErr != nil || nonZeroExit || timedOut {
		var reason string
		switch {
		case runErr != nil:
			reason = fmt.Sprintf("outside-work triage run %s failed: %v", runID, runErr)
		case timedOut:
			reason = fmt.Sprintf("outside-work triage run %s timed out", runID)
		case rec.ExitCode == nil:
			reason = fmt.Sprintf("outside-work triage run %s ended without an exit code (state=%s)", runID, rec.State)
		default:
			reason = fmt.Sprintf("outside-work triage run %s exited with code %d", runID, *rec.ExitCode)
		}
		if err := failOutsideWorkTriage(ctx, l.cfg.Store, sourceItemID, runID, reason, now); err != nil {
			l.reportf("loop: outside-work triage failure recording failed for %s: %v\n", sourceItemID, err)
		}
		return
	}
	durableDir := run.DurableDir(filepath.Join(l.cfg.LaneRoot, slot), runID)
	out, err := parseOutsideWorkTriageOutput(durableDir, log)
	if err != nil {
		if fErr := failOutsideWorkTriage(ctx, l.cfg.Store, sourceItemID, runID, err.Error(), now); fErr != nil {
			l.reportf("loop: outside-work triage parse failure recording failed for %s: %v\n", sourceItemID, fErr)
		}
		return
	}
	if err := l.settleOutsideWorkTriage(ctx, l.cfg.Root, l.cfg.Store, sourceItemID, runID, out, now); err != nil {
		if fErr := failOutsideWorkTriage(ctx, l.cfg.Store, sourceItemID, runID, fmt.Sprintf("outside-work triage settlement failed: %v", err), now); fErr != nil {
			l.reportf("loop: outside-work triage settlement failure recording failed for %s: %v\n", sourceItemID, fErr)
		}
	}
}
