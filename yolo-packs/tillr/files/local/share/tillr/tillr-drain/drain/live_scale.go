package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/reopenramp"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-drain/internal/scalepause"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const configChangedKind = runtimeconfig.ChangedKind

func init() {
	if err := event.Register(configChangedKind, Utility); err != nil {
		panic(err)
	}
}

// ScaleRequest is what `tillr drain scale` saves: an ordinary-lane target, an express
// target, or both (nil leaves a pool alone), and whether workers above a lowered target
// are paused rather than left to finish.
type ScaleRequest struct {
	Ordinary *int
	Express  *int
	Pause    bool
}

// ScaleResult reports what a ScaleTargets call saved and whether a loop was running.
type ScaleResult struct {
	Ordinary    *int `json:"ordinary_lanes"`
	Express     *int `json:"express_lanes"`
	Pause       bool `json:"pause"`
	LoopPresent bool `json:"loop_present"`
	// PauseQueued is true when a running loop will pause workers above a lowered target
	// on its next pass.
	PauseQueued bool `json:"pause_queued"`
}

// Scale saves an ordinary-lane target without claiming lanes or signaling workers.
func Scale(ctx context.Context, path string, count int) error {
	_, err := ScaleTargets(ctx, path, ScaleRequest{Ordinary: &count})
	return err
}

// ScaleTargets saves the requested pool targets in drain_runtime_config. Zero is a valid
// count for either pool. With Pause and a running loop it also records a pause request
// that the loop's next pass applies to workers above a lowered target.
func ScaleTargets(ctx context.Context, path string, req ScaleRequest) (ScaleResult, error) {
	res := ScaleResult{Ordinary: req.Ordinary, Express: req.Express, Pause: req.Pause}
	if req.Ordinary == nil && req.Express == nil {
		return res, Usagef("scale needs --max-agents N, --lanes N or --express M")
	}
	for _, count := range []*int{req.Ordinary, req.Express} {
		if count != nil && *count < 0 {
			return res, Usagef("scale counts must be zero or more, got %d", *count)
		}
	}
	operator, err := user.Current()
	if err != nil {
		return res, err
	}
	at := time.Now().UTC()
	res.LoopPresent, _ = HasLiveLoop(ctx, path, at)
	if req.Ordinary != nil {
		if _, err := runtimeconfig.Set(ctx, path, runtimeconfig.OrdinaryLanes, *req.Ordinary, operator.Username, at, res.LoopPresent); err != nil {
			return res, err
		}
	}
	if req.Express != nil {
		if _, err := runtimeconfig.Set(ctx, path, runtimeconfig.ExpressLanes, *req.Express, operator.Username, at, res.LoopPresent); err != nil {
			return res, err
		}
	}
	if req.Pause && res.LoopPresent {
		for pool, count := range map[string]*int{scalepause.Ordinary: req.Ordinary, scalepause.Express: req.Express} {
			if count == nil {
				continue
			}
			if err := scalepause.RequestPause(ctx, path, pool, at); err != nil {
				return res, err
			}
			res.PauseQueued = true
		}
	}
	return res, nil
}

// WaitScale blocks until a running loop has acknowledged every target in res (and applied
// any queued pause request), or until timeout. It returns false on timeout, leaving the
// stored targets in place. With no running loop there is nothing to wait for and it
// returns true: the targets apply at the next start.
func WaitScale(ctx context.Context, path string, res ScaleResult, timeout, poll time.Duration) (bool, error) {
	if !res.LoopPresent {
		return true, nil
	}
	want := map[string]int{}
	if res.Ordinary != nil {
		want[scalepause.Ordinary] = *res.Ordinary
	}
	if res.Express != nil {
		want[scalepause.Express] = *res.Express
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		acks, intents, err := scalepause.ReadAcks(ctx, path)
		if err != nil {
			return false, err
		}
		done := true
		for pool, value := range want {
			if a, ok := acks[pool]; !ok || a.Value != value || intents[pool] {
				done = false
			}
		}
		if done {
			return true, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-deadline.C:
			return false, nil
		case <-time.After(poll):
		}
	}
}

// scaleState is the loop's live-scale state: the saved express target, the target each
// pool last acknowledged, and the gate that serializes scale-pause resumes.
type scaleState struct {
	express    atomic.Pointer[int]
	mu         sync.Mutex
	acked      map[string]int
	reopenRamp reopenramp.Tracker
}

func decisionProbeBackends(d Decision) []string {
	var backends []string
	for _, node := range parallelNodes(d) {
		if commandStage(node) || node.RunRequest == nil {
			continue
		}
		if b := node.RunRequest.Backend; b != "" && b != "command" {
			backends = append(backends, b)
		}
	}
	return backends
}

func (l *Loop) reserveDecisionProbes(d Decision) {
	for _, node := range parallelNodes(d) {
		if commandStage(node) || node.RunRequest == nil {
			continue
		}
		if b := node.RunRequest.Backend; b != "" && b != "command" {
			l.scale.reopenRamp.ReserveProbe(b, node.RunRequest.RunID)
		}
	}
}

func (l *Loop) cancelDecisionProbes(d Decision) {
	for _, node := range parallelNodes(d) {
		if node.RunRequest == nil {
			continue
		}
		if b := node.RunRequest.Backend; b != "" && b != "command" {
			l.scale.reopenRamp.CancelProbe(b, node.RunRequest.RunID)
		}
	}
}

// lanes returns the immutable set of currently offered lanes, not the set of all
// lanes with unfinished work. Pending work outside the rotation still settles.
func (l *Loop) lanes() []string {
	if live := l.liveLanes.Load(); live != nil {
		return *live
	}
	return l.cfg.Lanes
}

func ordinaryLaneCount(lanes []string) int {
	n := 0
	for _, lane := range lanes {
		if !strings.HasPrefix(lane, "express-") && !documentDesk(lane) {
			n++
		}
	}
	return n
}

func (l *Loop) targetLanesForOrdinaryCount(count int) []string {
	target := make([]string, 0, max(0, count)+len(l.cfg.Lanes))
	for i := 0; i < count; i++ {
		target = append(target, fmt.Sprintf("lane-%d", i+1))
	}
	for _, lane := range l.cfg.Lanes {
		if strings.HasPrefix(lane, "express-") {
			target = append(target, lane)
		}
	}
	return target
}

func readSavedOrdinaryLaneTarget(ctx context.Context, path string) (int, bool, error) {
	return readSavedLaneTarget(ctx, path, runtimeconfig.OrdinaryLanes)
}

func readSavedLaneTarget(ctx context.Context, path, key string) (int, bool, error) {
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		return 0, false, err
	}
	defer s.Close()
	var count int
	var found bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
			return err
		}
		err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, key).Scan(&count)
		found = err == nil
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	return count, found, err
}

func (l *Loop) storeLiveLanes(ctx context.Context, target []string, refreshSession bool) error {
	if slices.Equal(l.lanes(), target) {
		return nil
	}
	l.laneOfferMu.Lock()
	l.liveLanes.Store(&target)
	l.laneOfferMu.Unlock()
	l.signalPassWake()
	if refreshSession {
		return l.refreshSession(ctx, l.cfg.Now().Add(PassInterval))
	}
	return nil
}

// resolveStartupLaneCount reconciles the loop's startup ordinary lane count with
// drain_runtime_config and writes one provenance line before lanes are staged.
func (l *Loop) resolveStartupLaneCount(ctx context.Context, inPlaceRestart bool) error {
	if !l.cfg.LiveScale {
		if l.cfg.ExplicitLanes != nil {
			l.reportf("loop: ordinary lanes: %d (from --lanes flag)\n", *l.cfg.ExplicitLanes)
			return nil
		}
		l.reportf("loop: ordinary lanes: %d (from config)\n", ordinaryLaneCount(l.cfg.Lanes))
		return nil
	}
	if l.cfg.ExplicitLanes != nil && !inPlaceRestart {
		count := *l.cfg.ExplicitLanes
		if count < 0 {
			return Usagef("loop needs --max-agents N (N >= 0)")
		}
		operator, err := user.Current()
		if err != nil {
			return err
		}
		s, err := store.Open(ctx, l.cfg.Store, false)
		if err != nil {
			return err
		}
		at := l.cfg.Now().UTC()
		var previous *int
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(runtimeConfigSchema); err != nil {
				return err
			}
			if err := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key='ordinary_lanes'`).Scan(&previous); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by)
VALUES('ordinary_lanes',?,'operator',?,?) ON CONFLICT(key) DO UPDATE SET
value_json=excluded.value_json,source=excluded.source,updated_at=excluded.updated_at,updated_by=excluded.updated_by`, count, at.Format(time.RFC3339Nano), operator.Username); err != nil {
				return err
			}
			if previous != nil && *previous != count {
				return appendEffectOn(tx, configChangedKind, "drain-config", "ordinary_lanes", map[string]any{
					"key": "ordinary_lanes", "previous": previous, "value": count, "source": "operator", "updated_by": operator.Username, "loop_present": true,
				}, at)
			}
			return nil
		})
		s.Close()
		if err != nil {
			return err
		}
		if err := l.storeLiveLanes(ctx, l.targetLanesForOrdinaryCount(count), true); err != nil {
			return err
		}
		if previous != nil && *previous != count {
			l.reportf("loop: ordinary lanes: %d (from --lanes flag; replaced saved target %d)\n", count, *previous)
		} else {
			l.reportf("loop: ordinary lanes: %d (from --lanes flag)\n", count)
		}
		return nil
	}

	count, found, err := readSavedOrdinaryLaneTarget(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	if found {
		if count < 0 {
			return Usagef("invalid saved ordinary lane count %d", count)
		}
		if err := l.storeLiveLanes(ctx, l.targetLanesForOrdinaryCount(count), true); err != nil {
			return err
		}
		for i := range l.policyState.StartOptions {
			if l.policyState.StartOptions[i].Name == "lanes" || l.policyState.StartOptions[i].Name == "max-agents" {
				l.policyState.StartOptions[i].Value = strconv.Itoa(count)
				l.policyState.StartOptions[i].Source = "saved scale target"
				l.policyState.StartOptions[i].Detail = "drain_runtime_config"
			}
		}
		l.reportf("loop: ordinary lanes: %d (from saved target)\n", count)
		return nil
	}
	if l.cfg.ExplicitLanes != nil {
		l.reportf("loop: ordinary lanes: %d (from --lanes flag)\n", *l.cfg.ExplicitLanes)
		return nil
	}
	if l.cfg.LanesSource != "" {
		l.reportf("loop: ordinary lanes: %d (from %s)\n", ordinaryLaneCount(l.cfg.Lanes), l.cfg.LanesSource)
		return nil
	}
	l.reportf("loop: ordinary lanes: %d (from default)\n", ordinaryLaneCount(l.cfg.Lanes))
	return nil
}

// FormatStartOptionsLine formats the resolved start options and their sources
// for the loop's startup log line.
func FormatStartOptionsLine(opts []StartOption) string {
	parts := make([]string, 0, len(opts))
	for _, opt := range opts {
		src := opt.Source
		if opt.Detail != "" {
			src = fmt.Sprintf("%s %s", opt.Source, opt.Detail)
		}
		parts = append(parts, fmt.Sprintf("%s=%s (%s)", opt.Name, opt.Value, src))
	}
	return "loop: start-options: " + strings.Join(parts, ", ")
}

func (l *Loop) refreshOrdinaryLaneCount(ctx context.Context, startup bool) error {
	if !l.cfg.LiveScale {
		return nil
	}
	count, found, err := readSavedOrdinaryLaneTarget(ctx, l.cfg.Store)
	if err != nil || !found {
		return err
	}
	if count < 0 {
		return Usagef("invalid saved ordinary lane count %d", count)
	}
	current := l.lanes()
	target := l.targetLanesForOrdinaryCount(count)
	var added []string
	for _, lane := range target {
		if !strings.HasPrefix(lane, "express-") && !slices.Contains(current, lane) {
			added = append(added, lane)
		}
	}
	if slices.Equal(current, target) {
		return nil
	}
	if !startup && !l.nonLanding && !l.cfg.ItemWorktrees && len(added) > 0 {
		// Prepare only the new slots, without moving a worktree used by a run.
		if err := l.stageLaneSet(ctx, added, false); err != nil {
			return err
		}
		if err := l.registerLaneSet(ctx, added); err != nil {
			return err
		}
	}
	// Order publication against a fast-start claim from an older proposal.
	if err := l.storeLiveLanes(ctx, target, startup); err != nil {
		return err
	}
	l.reportf("loop: ordinary lane target is now %d\n", count)
	return nil
}

// SaveSeatProfile persists seat_profile in drain_runtime_config and appends a
// drain.config-changed event in one write transaction, returning the previous
// selection (if any) and whether a live loop was detected via presence.
func SaveSeatProfile(ctx context.Context, path string, sel SeatProfileSelection) (*SeatProfileSelection, bool, error) {
	if sel.IsZero() {
		return nil, false, Usagef("seat_profile selection must not be empty")
	}
	operator, err := user.Current()
	if err != nil {
		return nil, false, err
	}
	encoded, err := json.Marshal(sel)
	if err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, false, err
	}
	s, err := store.Open(ctx, path, true)
	if err != nil {
		return nil, false, err
	}
	defer s.Close()
	at := time.Now().UTC()
	loopPresent, _ := HasLiveLoop(ctx, path, at)
	var previous *SeatProfileSelection
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(runtimeConfigSchema); err != nil {
			return err
		}
		var prevRaw string
		if err := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key='seat_profile'`).Scan(&prevRaw); err == nil {
			if decoded, decErr := policy.DecodeSeatProfile([]byte(prevRaw)); decErr == nil {
				previous = &decoded
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by)
VALUES('seat_profile',?,'operator',?,?) ON CONFLICT(key) DO UPDATE SET
value_json=excluded.value_json,source=excluded.source,updated_at=excluded.updated_at,updated_by=excluded.updated_by`, string(encoded), at.Format(time.RFC3339Nano), operator.Username); err != nil {
			return err
		}
		var prevEvent any
		if previous != nil {
			prevEvent = previous
		}
		return appendEffectOn(tx, configChangedKind, "drain-config", "seat_profile", map[string]any{
			"key": "seat_profile", "previous": prevEvent, "value": sel, "source": "operator", "updated_by": operator.Username, "loop_present": loopPresent,
		}, at)
	}); err != nil {
		return nil, false, err
	}
	return previous, loopPresent, nil
}

// HasLiveLoop reports whether an active loop session is currently alive
// according to drain_sessions and presence.
func HasLiveLoop(ctx context.Context, storePath string, now time.Time) (bool, error) {
	if storePath == "" {
		return false, nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer s.Close()
	here, _ := currentLoopOwner()
	var live bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_sessions')`).Scan(&exists); err != nil || !exists {
			return err
		}
		rows, err := r.Query(`SELECT loop_owner, next_pass_at FROM drain_sessions WHERE ended_at IS NULL AND loop_owner IS NOT NULL`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			var nextPassAt int64
			if err := rows.Scan(&raw, &nextPassAt); err != nil {
				return err
			}
			var owner LoopOwner
			if err := json.Unmarshal(raw, &owner); err != nil {
				continue
			}
			if here != nil && (owner.Domain != here.Domain || owner.UID != here.UID) {
				if now.UnixMilli() <= nextPassAt+SessionGrace.Milliseconds() {
					live = true
					return nil
				}
				continue
			}
			if !sessionOwnerGone(r, storePath, owner) {
				live = true
				return nil
			}
		}
		return rows.Err()
	})
	return live, err
}

func (l *Loop) resolveStartupSeatProfile(ctx context.Context, inPlaceRestart bool) error {
	if l.cfg.Store == "" || l.cfg.PolicySource != "option" || inPlaceRestart {
		return nil
	}
	var sel SeatProfileSelection
	switch {
	case len(l.cfg.PolicyProfiles) > 1:
		sel.Profiles = append([]string(nil), l.cfg.PolicyProfiles...)
	case l.cfg.PolicyProfile != "":
		sel.Profile = l.cfg.PolicyProfile
	case l.cfg.PolicyRef != "":
		abs, err := filepath.Abs(l.cfg.PolicyRef)
		if err != nil {
			return err
		}
		sel.Path = filepath.Clean(abs)
	default:
		return nil
	}
	operator, err := user.Current()
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(sel)
	if err != nil {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(runtimeConfigSchema); err != nil {
			return err
		}
		var previous *SeatProfileSelection
		var prevRaw string
		if err := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key='seat_profile'`).Scan(&prevRaw); err == nil {
			if decoded, decErr := policy.DecodeSeatProfile([]byte(prevRaw)); decErr == nil {
				previous = &decoded
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by)
VALUES('seat_profile',?,'operator',?,?) ON CONFLICT(key) DO UPDATE SET
value_json=excluded.value_json,source=excluded.source,updated_at=excluded.updated_at,updated_by=excluded.updated_by`, string(encoded), at.Format(time.RFC3339Nano), operator.Username); err != nil {
			return err
		}
		if previous != nil && !previous.Equal(sel) {
			return appendEffectOn(tx, configChangedKind, "drain-config", "seat_profile", map[string]any{
				"key": "seat_profile", "previous": previous, "value": sel, "source": "operator", "updated_by": operator.Username, "loop_present": true,
			}, at)
		}
		return nil
	})
}

// refreshLaneCount applies the saved pool targets at a pass boundary: the ordinary lane
// set, the express limit, any queued scale-pause request, and the acknowledgements a
// waiting `scale --wait` reads.
func (l *Loop) refreshLaneCount(ctx context.Context, startup bool) error {
	if err := l.refreshOrdinaryLaneCount(ctx, startup); err != nil {
		return err
	}
	if !l.cfg.LiveScale {
		return nil
	}
	if err := l.refreshExpressTarget(ctx); err != nil {
		return err
	}
	if !startup {
		if err := l.applyScalePauses(ctx); err != nil {
			return err
		}
	}
	return l.acknowledgeScale(ctx)
}

func (l *Loop) refreshExpressTarget(ctx context.Context) error {
	count, found, err := readSavedLaneTarget(ctx, l.cfg.Store, runtimeconfig.ExpressLanes)
	if err != nil {
		return err
	}
	if !found {
		if l.scale.express.Swap(nil) != nil {
			l.signalPassWake()
		}
		return nil
	}
	if count < 0 {
		return Usagef("invalid saved express lane count %d", count)
	}
	if prev := l.scale.express.Load(); prev == nil || *prev != count {
		l.scale.express.Store(&count)
		l.signalPassWake()
		l.reportf("loop: express lane target is now %d\n", count)
	}
	return nil
}

// scaleTarget is the live concurrency target of pool, and whether the pool is bounded.
func (l *Loop) scaleTarget(pool string) (int, bool) {
	if pool == scalepause.Express {
		return l.expressAgentLimit()
	}
	return ordinaryLaneCount(l.lanes()), true
}

// acknowledgeScale records each saved target this loop now enforces, so `scale --wait`
// can tell the next pass saw it. It writes only when a value changed.
func (l *Loop) acknowledgeScale(ctx context.Context) error {
	for _, pool := range scalepause.Pools {
		key := runtimeconfig.OrdinaryLanes
		if pool == scalepause.Express {
			key = runtimeconfig.ExpressLanes
		}
		saved, found, err := readSavedLaneTarget(ctx, l.cfg.Store, key)
		if err != nil || !found {
			if err != nil {
				return err
			}
			continue
		}
		l.scale.mu.Lock()
		last, seen := l.scale.acked[pool]
		l.scale.mu.Unlock()
		if seen && last == saved {
			continue
		}
		if err := scalepause.Acknowledge(ctx, l.cfg.Store, pool, saved, l.cfg.Now().UTC()); err != nil {
			return err
		}
		l.scale.mu.Lock()
		if l.scale.acked == nil {
			l.scale.acked = map[string]int{}
		}
		l.scale.acked[pool] = saved
		l.scale.mu.Unlock()
	}
	return nil
}

// applyScalePauses answers a `scale --pause` request: for each requested pool it asks the
// newest running single-worker runs above the target to pause their session (bounded by
// roll.pause_timeout_seconds) and records a scale pause for each beside its quota pause,
// so the pause survives a restart. Workflow runs above the target finish gracefully.
func (l *Loop) applyScalePauses(ctx context.Context) error {
	rd, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var intents map[string]bool
	err = rd.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		intents, err = scalepause.Intents(r)
		return err
	})
	rd.Close()
	if err != nil || len(intents) == 0 {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		return err
	}
	defer s.Close()
	now := l.cfg.Now()
	timeout := l.pauseTimeoutSeconds()
	var paused []string
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		paused = nil
		if err := scalepause.EnsureSchema(tx); err != nil {
			return err
		}
		if err := scalepause.Prune(tx); err != nil {
			return err
		}
		works, err := readPending(tx.Reader())
		if err != nil {
			return err
		}
		single := map[string]Decision{}
		for _, w := range works {
			if !w.Done && quotaSingleRun(w.Decision) {
				single[w.Decision.RunRequest.RunID] = w.Decision
			}
		}
		for _, pool := range scalepause.Pools {
			if !intents[pool] {
				continue
			}
			if target, bounded := l.scaleTarget(pool); bounded {
				running, err := scalepause.Running(tx.Reader(), pool, now)
				if err != nil {
					return err
				}
				excess := len(running) - target
				for _, w := range running {
					if excess <= 0 {
						break
					}
					excess--
					d, ok := single[w.RunID]
					if !ok {
						continue
					}
					if err := policy.RecordQuotaPeerPause(tx, w.RunID, d.ItemID, d.LaneID, w.Backend, timeout, now); err != nil {
						return err
					}
					if backend, err := policy.QuotaPauseBackend(tx.Reader(), w.RunID); err != nil {
						return err
					} else if backend == "" {
						continue
					}
					if err := scalepause.Record(tx, w, pool, now); err != nil {
						return err
					}
					paused = append(paused, w.RunID)
				}
			}
			if err := scalepause.ClearIntent(tx, pool); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, id := range paused {
		l.reportf("loop: scale pause requested for run %s\n", id)
	}
	return nil
}

// scaleHold reports whether a paused run must stay dormant: it holds a scale pause and its
// pool is still at or over target. When the pool has room it releases the hold, under the
// scale gate so two held runs cannot both take the one open slot, and the caller resumes
// the run in place.
func (l *Loop) scaleHold(ctx context.Context, d Decision, runID string) (bool, error) {
	rd, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	var hold *scalepause.Hold
	err = rd.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		hold, err = scalepause.Lookup(r, runID)
		return err
	})
	rd.Close()
	if err != nil || hold == nil {
		return false, err
	}
	l.scale.mu.Lock()
	defer l.scale.mu.Unlock()
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		return false, err
	}
	defer s.Close()
	held := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		target, bounded := l.scaleTarget(hold.Pool)
		running, err := scalepause.Running(tx.Reader(), hold.Pool, l.cfg.Now())
		if err != nil {
			return err
		}
		if bounded && len(running) >= target {
			held = true
			return nil
		}
		return scalepause.Release(tx, runID)
	})
	if err != nil || !held {
		return false, err
	}
	backend := ""
	if d.RunRequest != nil {
		backend = d.RunRequest.Backend
	}
	return true, l.holdQuotaRun(ctx, d, backend)
}
