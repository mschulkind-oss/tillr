package storelog

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// BaseReplayStartedKind records that the drain started a base replay of
	// one or more checks on a commit for a candidate.
	BaseReplayStartedKind = "drain.base-replay-started"
	// BaseReplayEndedKind records that a base replay finished, with its
	// outcome and elapsed milliseconds.
	BaseReplayEndedKind = "drain.base-replay-ended"
	// BaseReplayOutcomeOwnerLoopGone is the outcome recorded when a starting
	// loop reconciles an unended base replay whose owner loop is gone.
	BaseReplayOutcomeOwnerLoopGone = "owner-loop-gone"
)

func init() {
	for _, kind := range []string{BaseReplayStartedKind, BaseReplayEndedKind} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

// BaseReplayStartedPayload is the payload of a BaseReplayStartedKind event.
type BaseReplayStartedPayload struct {
	BaseSHA       string   `json:"base_sha"`
	ItemID        string   `json:"item_id"`
	RunID         string   `json:"run_id"`
	Checks        []string `json:"checks"`
	ActiveReplays int      `json:"active_replays"`
	SessionID     string   `json:"session_id,omitempty"`
}

// BaseReplayEndedPayload is the payload of a BaseReplayEndedKind event.
type BaseReplayEndedPayload struct {
	BaseSHA       string   `json:"base_sha"`
	ItemID        string   `json:"item_id"`
	RunID         string   `json:"run_id"`
	Checks        []string `json:"checks"`
	Outcome       string   `json:"outcome"`
	ElapsedMS     int64    `json:"elapsed_ms"`
	ActiveReplays int      `json:"active_replays"`
	SessionID     string   `json:"session_id,omitempty"`
}

// FormatBaseReplayOutcome classifies a completed base replay into cancelled, fault, unknown, red, or green.
func FormatBaseReplayOutcome(ctx context.Context, rev string, known bool, outRev string, redCount int, err, restartErr error) string {
	if ctx.Err() != nil || (restartErr != nil && errors.Is(err, restartErr)) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "cancelled"
	}
	if err != nil {
		return "fault"
	}
	if !known || (outRev != "" && outRev != rev) {
		return "unknown"
	}
	if redCount > 0 {
		return "red"
	}
	return "green"
}

// RecordBaseReplayEvent appends one base-replay lifecycle event best-effort.
func RecordBaseReplayEvent(ctx context.Context, storePath, kind, runID, rev string, payload any, at time.Time, reportf func(string, ...any)) {
	if storePath == "" {
		return
	}
	body, err := json.Marshal(payload)
	if err != nil {
		if reportf != nil {
			reportf("loop: %s was not marshaled: %v\n", kind, err)
		}
		return
	}
	objectType, objectID := "run", runID
	if objectID == "" {
		objectType, objectID = "commit", rev
	}
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		if ctx.Err() == nil && reportf != nil {
			reportf("loop: %s was not recorded: %v\n", kind, err)
		}
		return
	}
	writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind:       kind,
			ObjectType: objectType,
			ObjectID:   &objectID,
			Payload:    body,
			At:         at,
		})
		return err
	})
	closeErr := s.Close()
	if err := errors.Join(writeErr, closeErr); err != nil && ctx.Err() == nil && reportf != nil {
		reportf("loop: %s was not recorded: %v\n", kind, err)
	}
}

// ReplayWorktreeMeta records the owner loop and active process group for an in-flight
// base-replay worktree under <lane root>/.replay/.
type ReplayWorktreeMeta struct {
	Worktree  string   `json:"worktree"`
	OwnerPID  int      `json:"owner_pid"`
	SessionID string   `json:"session_id,omitempty"`
	RunID     string   `json:"run_id,omitempty"`
	ItemID    string   `json:"item_id,omitempty"`
	BaseSHA   string   `json:"base_sha,omitempty"`
	Checks    []string `json:"checks,omitempty"`
	PGID      int      `json:"pgid,omitempty"`
}

type replayMetaPathKey struct{}

// WithReplayMetaPath attaches the replay worktree metadata file path to ctx.
func WithReplayMetaPath(ctx context.Context, metaPath string) context.Context {
	if metaPath == "" {
		return ctx
	}
	return context.WithValue(ctx, replayMetaPathKey{}, metaPath)
}

// ReplayMetaPathFromContext returns the replay worktree metadata file path from ctx, if any.
func ReplayMetaPathFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(replayMetaPathKey{}).(string)
	return v
}

// ReplayMetaPath returns the sidecar metadata file path for a replay worktree dir.
func ReplayMetaPath(worktreeDir string) string {
	if worktreeDir == "" {
		return ""
	}
	return filepath.Clean(worktreeDir) + ".meta.json"
}

// WriteReplayMeta atomically writes meta to metaPath.
func WriteReplayMeta(metaPath string, meta ReplayWorktreeMeta) error {
	if metaPath == "" {
		return nil
	}
	body, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	dir := filepath.Dir(metaPath)
	tmp, err := os.CreateTemp(dir, ".replay-meta-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(body); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, metaPath); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// ReadReplayMeta reads a ReplayWorktreeMeta file.
func ReadReplayMeta(metaPath string) (ReplayWorktreeMeta, error) {
	var meta ReplayWorktreeMeta
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return meta, err
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return meta, err
	}
	return meta, nil
}

// UpdateReplayMetaPGID updates the active PGID in metaPath best-effort.
func UpdateReplayMetaPGID(metaPath string, pgid int) {
	if metaPath == "" {
		return
	}
	meta, err := ReadReplayMeta(metaPath)
	if err != nil {
		return
	}
	meta.PGID = pgid
	_ = WriteReplayMeta(metaPath, meta)
}

// ReconcileOrphanedBaseReplays finds every drain.base-replay-started event in storePath
// without a matching drain.base-replay-ended event (excluding replays owned by
// currentSessionID or reported active by isActive) and appends one drain.base-replay-ended
// event per orphaned replay with Outcome BaseReplayOutcomeOwnerLoopGone.
func ReconcileOrphanedBaseReplays(ctx context.Context, storePath, currentSessionID string, isActive func(runID, baseSHA string) bool, currentActiveCount int, now time.Time, reportf func(string, ...any)) {
	if storePath == "" {
		return
	}
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		if ctx.Err() == nil && reportf != nil {
			reportf("loop: reconciling orphaned base replays: %v\n", err)
		}
		return
	}
	defer func() {
		if closeErr := s.Close(); closeErr != nil && ctx.Err() == nil && reportf != nil {
			reportf("loop: closing store after orphaned base replay reconciliation: %v\n", closeErr)
		}
	}()

	type replayKey struct {
		runID   string
		baseSHA string
	}
	type openStart struct {
		seq       int64
		startedAt time.Time
		payload   BaseReplayStartedPayload
	}
	var orphans []openStart
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(
			`SELECT kind, seq, ts, payload FROM events INDEXED BY events_by_kind WHERE kind IN (?, ?) ORDER BY seq ASC`,
			BaseReplayStartedKind, BaseReplayEndedKind,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		open := map[replayKey][]openStart{}
		for rows.Next() {
			var kind string
			var seq, tsMS int64
			var raw []byte
			if err := rows.Scan(&kind, &seq, &tsMS, &raw); err != nil {
				return err
			}
			switch kind {
			case BaseReplayStartedKind:
				var p BaseReplayStartedPayload
				if err := json.Unmarshal(raw, &p); err != nil {
					continue
				}
				k := replayKey{runID: p.RunID, baseSHA: p.BaseSHA}
				open[k] = append(open[k], openStart{
					seq:       seq,
					startedAt: time.UnixMilli(tsMS).UTC(),
					payload:   p,
				})
			case BaseReplayEndedKind:
				var p BaseReplayEndedPayload
				if err := json.Unmarshal(raw, &p); err != nil {
					continue
				}
				k := replayKey{runID: p.RunID, baseSHA: p.BaseSHA}
				if q := open[k]; len(q) > 0 {
					open[k] = q[1:]
				}
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, q := range open {
			for _, item := range q {
				if currentSessionID != "" && item.payload.SessionID == currentSessionID {
					continue
				}
				if isActive != nil && isActive(item.payload.RunID, item.payload.BaseSHA) {
					continue
				}
				orphans = append(orphans, item)
			}
		}
		return nil
	}); err != nil {
		if ctx.Err() == nil && reportf != nil {
			reportf("loop: reading orphaned base replays: %v\n", err)
		}
		return
	}
	if len(orphans) == 0 {
		return
	}
	sort.Slice(orphans, func(i, j int) bool { return orphans[i].seq < orphans[j].seq })
	at := now.UTC()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, item := range orphans {
			elapsedMS := at.Sub(item.startedAt).Milliseconds()
			if elapsedMS < 0 {
				elapsedMS = 0
			}
			body, err := json.Marshal(BaseReplayEndedPayload{
				BaseSHA:       item.payload.BaseSHA,
				ItemID:        item.payload.ItemID,
				RunID:         item.payload.RunID,
				Checks:        item.payload.Checks,
				Outcome:       BaseReplayOutcomeOwnerLoopGone,
				ElapsedMS:     elapsedMS,
				ActiveReplays: currentActiveCount,
				SessionID:     currentSessionID,
			})
			if err != nil {
				return err
			}
			objectType, objectID := "run", item.payload.RunID
			if objectID == "" {
				objectType, objectID = "commit", item.payload.BaseSHA
			}
			if _, err := tx.Append(event.Event{
				Kind:       BaseReplayEndedKind,
				ObjectType: objectType,
				ObjectID:   &objectID,
				Payload:    body,
				At:         at,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil && ctx.Err() == nil && reportf != nil {
		reportf("loop: recording orphaned base-replay-ended events: %v\n", err)
	}
}
