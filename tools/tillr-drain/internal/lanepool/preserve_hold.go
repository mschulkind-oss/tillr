package lanepool

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// StopLaneRetained is the settlement's stop for when preservation failed.
const StopLaneRetained = "lane-retained"

// StopPreserveStoreBusy is the settlement's stop when preservation hit transient
// store contention or a store transaction timeout and should be retried on a later pass.
const StopPreserveStoreBusy = "preserve-store-busy"

// LaneDiscardedKind records what a terminal item's lane held when its work could not be
// preserved and was discarded.
const LaneDiscardedKind = "drain.lane-discarded"

// MissingWorktreeSettledKind records how an ended run was settled when its lane worktree
// no longer existed, stating whether its work was kept (via a preserved ref or recorded
// candidate) and why.
const MissingWorktreeSettledKind = "drain.missing-worktree-settled"

func init() {
	for _, kind := range []string{LaneDiscardedKind, MissingWorktreeSettledKind} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

// MissingWorktreeSettled is drain.missing-worktree-settled's payload.
type MissingWorktreeSettled struct {
	RunID            string `json:"run_id"`
	ItemID           string `json:"item_id,omitempty"`
	LaneID           string `json:"lane_id"`
	Worktree         string `json:"worktree"`
	WorkKept         bool   `json:"work_kept"`
	KeptRef          string `json:"kept_ref,omitempty"`
	CandidateHeadSHA string `json:"candidate_head_sha,omitempty"`
	Reason           string `json:"reason"`
}

// LaneDiscarded is drain.lane-discarded's payload. Status is the lane's `git status
// --porcelain` before the reset: the record of what was discarded.
type LaneDiscarded struct {
	RunID     string   `json:"run_id"`
	ItemID    string   `json:"item_id"`
	ItemState string   `json:"item_state"`
	LaneID    string   `json:"lane_id"`
	HeadSHA   string   `json:"head_sha,omitempty"`
	Status    []string `json:"status"`
	Cause     string   `json:"cause"`
}

// PreserveHoldError carries a specific hold reason (such as preserve-incomplete,
// preserved-work-missing, item-definition-fault, or stale-base) for the caller to hold.
type PreserveHoldError struct {
	Reason string
	Err    error
}

func (e *PreserveHoldError) Error() string { return e.Err.Error() }
func (e *PreserveHoldError) Unwrap() error { return e.Err }

// IsPreserveHoldReason reports whether reason holds an item for preservation without
// resetting its lane.
func IsPreserveHoldReason(reason string) bool {
	return reason == drainmodel.ReasonPreserveFailed || reason == drainmodel.ReasonPreserveIncomplete
}

// LaneRetainedError is a settlement step's answer when abandon retained its lane.
type LaneRetainedError struct{ Lane string }

func (e *LaneRetainedError) Error() string {
	return "lane " + e.Lane + " retained after preservation failed"
}

// PreserveStoreBusyError is a settlement step's answer when preservation deferred
// because the store was busy or timed out.
type PreserveStoreBusyError struct {
	Lane string
	Err  error
}

func (e *PreserveStoreBusyError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("lane %s preservation deferred (store busy): %v", e.Lane, e.Err)
	}
	if e.Lane != "" {
		return "lane " + e.Lane + " preservation deferred (store busy)"
	}
	return "lane preservation deferred (store busy)"
}

func (e *PreserveStoreBusyError) Unwrap() error { return e.Err }

// RetainedAfter answers the error for a non-empty abandon stop.
func RetainedAfter(lane, stop string) error {
	if stop == StopLaneRetained {
		return &LaneRetainedError{Lane: lane}
	}
	if stop == StopPreserveStoreBusy {
		return &PreserveStoreBusyError{Lane: lane}
	}
	return drainmodel.Externalf("lane %s retained after preservation failed", lane)
}

// RunItem answers the item a run belongs to, or "" for no run.
func RunItem(ctx context.Context, storePath, runID string) (string, error) {
	if runID == "" {
		return "", nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", err
	}
	defer s.Close()
	var itemID sql.NullString
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id FROM runs WHERE run_id = ?`, runID).Scan(&itemID)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return itemID.String, err
}

// AbortInProgress aborts a rebase, merge, cherry-pick or revert left in progress in one
// checkout, and answers whether one was found.
func (h RepoHost) AbortInProgress(ctx context.Context, dir string) bool {
	names := []string{"rebase-merge", "rebase-apply", "REBASE_HEAD", "MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD"}
	args := []string{"rev-parse"}
	for _, name := range names {
		args = append(args, "--git-path", name)
	}
	out, err := h.git(ctx, dir, args...)
	if err != nil {
		return false
	}
	abort := map[string][]string{
		"rebase-merge": {"rebase", "--abort"}, "rebase-apply": {"rebase", "--abort"}, "REBASE_HEAD": {"rebase", "--abort"},
		"MERGE_HEAD": {"merge", "--abort"}, "CHERRY_PICK_HEAD": {"cherry-pick", "--abort"}, "REVERT_HEAD": {"revert", "--abort"},
	}
	found := false
	paths := strings.Split(strings.TrimSpace(out), "\n")
	for i, path := range paths {
		if i >= len(names) {
			break
		}
		path = strings.TrimSpace(path)
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		if _, err := os.Stat(path); err != nil {
			continue
		}
		found = true
		if _, err := h.git(ctx, dir, abort[names[i]]...); err != nil {
			h.reportf("loop: aborting the %s left in %s failed: %v\n", abort[names[i]][0], dir, err)
		} else {
			h.reportf("loop: aborted the %s left in progress in %s\n", abort[names[i]][0], dir)
		}
	}
	return found
}

// SettleMissingWorktreePreservation records the settlement disposition for an ended
// run whose lane worktree no longer exists.
func (h RepoHost) SettleMissingWorktreePreservation(ctx context.Context, lane, runID, reason, repo, runPin string) (MissingWorktreeSettled, error) {
	if runID == "" {
		return MissingWorktreeSettled{}, nil
	}
	var existing *MissingWorktreeSettled
	var itemID, candidateHead string
	if h.Store != "" {
		s, err := store.OpenRead(ctx, h.Store)
		if err != nil {
			return MissingWorktreeSettled{}, err
		}
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			var raw []byte
			err := r.QueryRow(
				`SELECT payload FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`,
				MissingWorktreeSettledKind, runID,
			).Scan(&raw)
			if err == nil && len(raw) > 0 {
				var rec MissingWorktreeSettled
				if uErr := json.Unmarshal(raw, &rec); uErr == nil {
					existing = &rec
					return nil
				}
			} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			var runItem sql.NullString
			if err := r.QueryRow(`SELECT item_id FROM runs WHERE run_id = ?`, runID).Scan(&runItem); err == nil && runItem.Valid {
				itemID = runItem.String
			}
			var candHead sql.NullString
			err = r.QueryRow(
				`SELECT COALESCE(json_extract(payload, '$.head_sha'), json_extract(payload, '$.worker_head_sha'), '')
				 FROM events WHERE object_id = ? AND kind IN ('drain.candidate-ready', 'drain.candidate', 'drain.prepared-candidate', 'drain.candidate-gated', 'drain.retirement')
				 ORDER BY seq DESC LIMIT 1`,
				runID,
			).Scan(&candHead)
			if err == nil && candHead.Valid {
				candidateHead = strings.TrimSpace(candHead.String)
			}
			return nil
		})
		s.Close()
		if err != nil {
			return MissingWorktreeSettled{}, err
		}
	}
	if existing != nil {
		return *existing, nil
	}
	if itemID == "" && h.Store != "" {
		itemID, _ = RunItem(ctx, h.Store, runID)
	}
	target := h.laneTarget(lane)
	ref := PreservedPrefix + runID
	rec := MissingWorktreeSettled{
		RunID:    runID,
		ItemID:   itemID,
		LaneID:   lane,
		Worktree: target,
	}
	if repo != "" {
		if refs, err := h.git(ctx, repo, "for-each-ref", "--format=%(refname)", ref); err == nil {
			for _, name := range strings.Split(refs, "\n") {
				if strings.TrimSpace(name) == ref {
					rec.WorkKept = true
					rec.KeptRef = ref
					rec.Reason = "lane worktree no longer exists; preserved ref kept"
					if old, terminal, dispErr := h.PreservationDisposition(ctx, runID); dispErr == nil && !terminal && old == nil {
						if body, showErr := h.git(ctx, repo, "show", "-s", "--format=%B", ref); showErr == nil {
							var p preserved.PreservedWork
							if json.Unmarshal([]byte(body), &p) == nil && p.RunID == runID {
								_ = storelog.AppendJudgment(ctx, h.Store, WorkPreservedKind, "run", runID, p, h.now().UTC())
							}
						}
					}
					break
				}
			}
		}
	}
	if !rec.WorkKept {
		pinFound := ""
		if repo != "" && runPin != "" {
			if out, err := h.git(ctx, repo, "for-each-ref", "--format=%(objectname)", runPin); err == nil {
				pinFound = strings.TrimSpace(out)
			}
		}
		if candidateHead != "" {
			rec.WorkKept = true
			rec.CandidateHeadSHA = candidateHead
			if pinFound != "" {
				rec.KeptRef = runPin
			}
			rec.Reason = "lane worktree no longer exists; recorded candidate kept"
		} else if pinFound != "" {
			rec.WorkKept = true
			rec.KeptRef = runPin
			rec.CandidateHeadSHA = pinFound
			rec.Reason = "lane worktree no longer exists; pinned run ref kept"
		} else {
			rec.WorkKept = false
			rec.Reason = "lane worktree no longer exists; no preserved ref or recorded candidate exists"
			if reason != "" {
				rec.Reason = fmt.Sprintf("%s (%s)", rec.Reason, reason)
			}
		}
	}
	if h.Store != "" {
		if err := storelog.AppendJudgment(ctx, h.Store, MissingWorktreeSettledKind, "run", runID, rec, h.now().UTC()); err != nil {
			return MissingWorktreeSettled{}, err
		}
	}
	return rec, nil
}
