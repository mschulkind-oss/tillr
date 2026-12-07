package drain

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// candidateSupersededKind records that an operator's retry superseded a held candidate: the
// candidate it names stays pinned under its run ref (and is never pruned, refs.go), and its
// run's examination is over, so the item routes by the retry.
const candidateSupersededKind = "drain.candidate-superseded"

// supersededHeadSuffix names the extra pin of a lane HEAD that differs from the recorded
// candidate head and is not on the trunk, such as the loop's own document-retirement commit:
// refs/tillr/runs/<run>-superseded-head.
const supersededHeadSuffix = "-superseded-head"

func init() {
	if err := event.Register(candidateSupersededKind, Utility); err != nil {
		panic(err)
	}
}

// supersededByRetry lists the fault holds under which a held candidate cannot proceed on its
// own: clearing the fault re-examines the same recorded candidate, which answers the same
// fault again. On 2026-11-18 item-gate-pinned-fork-inputs re-gated a retained retirement
// candidate whose tree pinned a stale fork commit (gate-harness-error), and item-ig-view-nodes
// re-raised candidate-record-mismatch at once because the mismatch was in the record. On
// 2026-11-22 two finished fixes (4b533cbda5 and 5e6c7d8ca5) stalled on a gate script that a
// later trunk landing fixed: clear-fault cleared work.GateStall while keeping work.Candidate
// and re-gated the same head tree, and a recorded `tillr drain retry --acknowledge gate-failed`
// was accepted by AuthorizeRetry (runJudged saw the stalled gate.verdict) but skipped here
// because ReasonGateStalled was absent, so plan kept routing to the retained candidate before
// consulting retryFor. An operator's retry of the run is the release such a hold names.
var supersededByRetry = map[string]bool{
	holdlifecycle.ReasonGateHarnessError:   true,
	holdlifecycle.ReasonGateStalled:        true,
	holdlifecycle.ReasonInstalledGateFault: true,
	holdlifecycle.ReasonCandidateMismatch:  true,
	holdlifecycle.ReasonLandHarnessError:   true,
	holdlifecycle.ReasonLandRecordMissing:  true,
}

// isTransientRetryFault reports whether reason is a transient fault hold that an active
// drain.retry authorization on the failed run supersedes.
func isTransientRetryFault(reason string) bool {
	return holdlifecycle.IsTransientRetryFault(reason)
}

// retrySupersedesTransientFault reports whether an active, unrefused retry authorization
// supersedes fault. A fault naming a specific run is only superseded when the retry
// supersedes that same run.
func retrySupersedesTransientFault(fault ItemFault, r *retry) bool {
	if r == nil || r.Refusal != "" || !isTransientRetryFault(fault.Reason) {
		return false
	}
	return fault.RunID == "" || fault.RunID == r.SupersedesRunID
}

type candidateSuperseded struct {
	Candidate Candidate `json:"candidate"`
	RetryID   string    `json:"retry_id"`
	Fault     ItemFault `json:"fault"`
	// PinRef and PinSHA are the run pin the candidate is kept under; PinSHA is what the ref
	// names, which a record that disagrees with its own pin shows beside the candidate head.
	PinRef string `json:"pin_ref"`
	PinSHA string `json:"pin_sha"`
	// HeadRef pins the lane HEAD when it was neither the candidate nor on the trunk.
	HeadRef string `json:"head_ref,omitempty"`
	HeadSHA string `json:"head_sha,omitempty"`
	// LaneReset is the trunk commit the lane was reset to, or "" with LaneNote saying why the
	// lane was not touched.
	LaneReset string `json:"lane_reset,omitempty"`
	LaneNote  string `json:"lane_note,omitempty"`
}

type supersession struct {
	work  *pendingWork
	fault ItemFault
	held  bool
	retry retryRow
}

// supersedableCandidates answers the pending candidates an operator's retry supersedes: the
// item's pending candidate (either unheld, or held by a fault in supersededByRetry for its
// own run) is named by the item's latest retry authorization, which is still the item's
// latest finished run, under the same acknowledgment rule the plan honours (retryFor).
// Other holds (such as host-boundary-violation) are left to their own release.
func supersedableCandidates(r *store.Reader) ([]supersession, error) {
	works, err := readPending(r)
	if err != nil {
		return nil, err
	}
	faults, err := ReadItemFaults(r)
	if err != nil {
		return nil, err
	}
	var found []supersession
	var retries map[string]retryRow
	for id, w := range works {
		if w.Done || w.Decision.RunRequest == nil || w.Candidate == nil || w.BoundaryFailed {
			continue
		}
		f, held := faults[id]
		if held {
			runID := w.Decision.RunRequest.RunID
			candidateMatch := supersededByRetry[f.Reason] && f.RunID == runID
			transientMatch := isTransientRetryFault(f.Reason) && (f.RunID == "" || f.RunID == runID)
			if !candidateMatch && !transientMatch {
				continue
			}
		}
		if retries == nil {
			if retries, err = readRetries(r); err != nil {
				return nil, err
			}
		}
		row, ok := retries[id]
		if !ok || row.SupersedesRunID != w.Decision.RunRequest.RunID {
			continue
		}
		found = append(found, supersession{work: w, fault: f, held: held, retry: row})
	}
	if len(found) == 0 {
		return nil, nil
	}
	priors, err := readPriorRuns(r)
	if err != nil {
		return nil, err
	}
	classes, latest := indexPriorRuns(priors)
	conflicts, err := item.ReadConflicts(r)
	if err != nil {
		return nil, readFailure(err)
	}
	kept := found[:0]
	for _, s := range found {
		runID := s.work.Decision.RunRequest.RunID
		itemID := s.work.Decision.ItemID
		if latest[itemID] != runID {
			continue
		}
		if c, ok := conflicts[itemID]; ok && c.Status == "answered" {
			continue
		}
		judged, gateFailed, err := runNeedsGateFailedAck(r, runID)
		if err != nil {
			return nil, err
		}
		if gateFailed && s.retry.Acknowledge != RetryAckGateFailed {
			continue
		}
		if !judged && classes[runID] == AttemptUnjudged && s.retry.Acknowledge != RetryAckUnjudged {
			continue
		}
		kept = append(kept, s)
	}
	return kept, nil
}

// supersedeRetriedCandidates runs before planning. For each pending candidate an operator's
// retry supersedes, it pins the candidate under its run ref, saves the lane's uncommitted work
// and resets the lane to the trunk when the lane is still this candidate's, then records the
// candidate superseded, ends its run's examination and clears any superseded fault in one
// transaction. The plan then reads the retry as it reads any other: the item is dispatched
// fresh on the latest trunk. A pass with nothing to supersede writes nothing.
func (l *Loop) supersedeRetriedCandidates(ctx context.Context) error {
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var found []supersession
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		var err error
		found, err = supersedableCandidates(tx)
		return err
	})
	r.Close()
	if err != nil || len(found) == 0 {
		return err
	}
	for _, s := range found {
		if l.isRunActive(s.work.Decision.RunRequest.RunID) {
			continue
		}
		if err := l.supersedeCandidate(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

func (l *Loop) supersedeCandidate(ctx context.Context, s supersession) error {
	c := *s.work.Candidate
	runID := s.work.Decision.RunRequest.RunID
	itemID := s.work.Decision.ItemID
	record := candidateSuperseded{Candidate: c, RetryID: s.retry.RetryID, Fault: s.fault, PinRef: pinRef(runID)}
	repo := l.cfg.Root
	if c.BaseRef != "" {
		repo = c.Worktree
		if s.work.LaneReleased {
			// A released held fork may no longer have its original checkout.
			// The separate held-candidate pin is portable across lanes.
			if err := l.pinnedCandidate(ctx, c); err == nil {
				repo, record.PinRef = l.cfg.Root, candidatePinRef(c)
			}
		}
	}
	pinned, err := l.git(ctx, repo, "for-each-ref", "--format=%(objectname)", record.PinRef)
	if repo != l.cfg.Root && (err != nil || strings.TrimSpace(pinned) == "") {
		// Older runs imported their fork pin into root. Read that pin if it
		// still exists (even if the original checkout is gone), never write it.
		if legacy, lookupErr := l.git(ctx, l.cfg.Root, "for-each-ref", "--format=%(objectname)", record.PinRef); lookupErr == nil && strings.TrimSpace(legacy) != "" {
			pinned, err = legacy, nil
		}
	}
	if err != nil {
		return err
	}
	record.PinSHA = strings.TrimSpace(pinned)
	if record.PinSHA == "" {
		if _, err := l.git(ctx, repo, "cat-file", "-e", c.HeadSHA+"^{commit}"); err != nil {
			// Nothing may be superseded that is not kept: the candidate stays held, and the
			// report says what is missing.
			l.reportf("loop: retry %s cannot supersede %s: candidate head %s is not in this repository and no pin holds it\n", s.retry.RetryID, runID, c.HeadSHA)
			return nil
		}
		if err := writeRunPin(ctx, l.git, repo, runID, c.HeadSHA, false); err != nil {
			// This retry starts from an existing item fault. Keep that hold and
			// its mover; neither supersede the only copy nor stop other work.
			l.reportf("loop: retry %s cannot supersede %s: %v\n", s.retry.RetryID, runID, err)
			return nil
		}
		if err := writeItemPin(ctx, l.git, repo, c.ItemID, c.HeadSHA); err != nil {
			l.reportf("loop: retry %s cannot supersede %s: %v\n", s.retry.RetryID, runID, err)
			return nil
		}
		record.PinSHA = c.HeadSHA
	}
	lane := s.work.Decision.LaneID
	trunk, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil {
		return err
	}
	if !s.work.LaneReleased && lane != "" {
		path := l.lanePath(lane)
		if head, err := l.revParse(ctx, path, "HEAD"); err == nil && head != record.PinSHA && head != c.HeadSHA {
			if onTrunk, err := containsCommit(ctx, l.cfg.Root, head, trunk); err != nil {
				return err
			} else if !onTrunk {
				record.HeadRef, record.HeadSHA = record.PinRef+supersededHeadSuffix, head
				if _, err := l.git(ctx, l.cfg.Root, "update-ref", record.HeadRef, head); err != nil {
					return err
				}
			}
		}
		if err := l.preserveWork(ctx, lane, runID, "candidate superseded by retry "+s.retry.RetryID); err != nil {
			l.reportf("loop: retry %s cannot supersede %s yet: the lane's uncommitted work cannot be saved: %v\n", s.retry.RetryID, runID, err)
			return nil
		}
	}
	st, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	at := l.cfg.Now().UTC()
	var proceed, willReset, claimedLane bool
	var prevState string
	var prevRunID *string
	var prevUntil *int64
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		// Re-read under the writer: a fault cleared, a newer retry or a newer run since the
		// read means this supersession no longer speaks.
		current, err := supersedableCandidates(tx.Reader())
		if err != nil {
			return err
		}
		for _, other := range current {
			if other.work.Decision.RunRequest.RunID == runID && other.held == s.held && other.fault.Seq == s.fault.Seq && other.retry.RetryID == s.retry.RetryID {
				proceed = true
			}
		}
		if !proceed {
			return nil
		}
		if s.work.LaneReleased || lane == "" {
			record.LaneNote = "the candidate had already released its lane"
			return nil
		}
		note, err := laneSupersedable(tx.Reader(), lane, runID)
		if err != nil {
			return err
		}
		if note != "" {
			record.LaneNote = note
			return nil
		}
		if err := tx.QueryRow(`SELECT state,run_id,leased_until FROM lanes WHERE lane_id=?`, lane).Scan(&prevState, &prevRunID, &prevUntil); err == nil {
			if _, err := run.LeaseLane(tx, lane, runID, nil, at); err != nil {
				return err
			}
			claimedLane = true
		}
		willReset = true
		return nil
	})
	if err != nil || !proceed {
		return err
	}
	if willReset {
		if err := l.resetLaneTo(ctx, lane, trunk); err != nil {
			if claimedLane {
				_ = st.WriteTx(context.WithoutCancel(ctx), func(tx *store.Tx) error {
					return restoreClaimedLane(tx, lane, runID, prevState, prevRunID, prevUntil, l.cfg.Now().UTC())
				})
			}
			return err
		}
	}
	applied := false
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		current, err := supersedableCandidates(tx.Reader())
		if err != nil {
			return err
		}
		still := false
		for _, other := range current {
			if other.work.Decision.RunRequest.RunID == runID && other.held == s.held && other.fault.Seq == s.fault.Seq && other.retry.RetryID == s.retry.RetryID {
				still = true
			}
		}
		if !still {
			if claimedLane {
				_ = restoreClaimedLane(tx, lane, runID, prevState, prevRunID, prevUntil, at)
			}
			return nil
		}
		if willReset {
			record.LaneReset = trunk
			if _, err := run.ReleaseLaneAnyRun(tx, lane, []string{runID}, true, false, at); err != nil {
				return err
			}
		}
		if err := appendEffect(tx, candidateSupersededKind, runID, record, at); err != nil {
			return err
		}
		if err := appendEffect(tx, examinationDoneKind, runID, struct{}{}, at); err != nil {
			return err
		}
		if s.held {
			body := struct {
				ItemFault
				Why string `json:"why"`
			}{s.fault, "superseded by retry " + s.retry.RetryID}
			if err := appendEffectOn(tx, itemFaultClearedKind, "item", itemID, body, at); err != nil {
				return err
			}
			if err := item.ClearActiveHoldsByCause(tx, itemID, item.HoldCauseItemFault, "operator", "", at); err != nil {
				return err
			}
		}
		if err := supersedeItemUnfinishedRunsInTxAt(ctx, tx, itemID, s.work.Decision.Attempt, true, nil, "superseded by retry "+s.retry.RetryID, at); err != nil {
			return err
		}
		applied = true
		return nil
	})
	if err != nil || !applied {
		return err
	}
	where := "lane " + lane + " reset to " + shortSHA(trunk)
	if record.LaneReset == "" {
		where = "lane " + lane + " untouched: " + record.LaneNote
	}
	kept := record.PinRef + " (" + shortSHA(record.PinSHA) + ")"
	if record.HeadRef != "" {
		kept += " and " + record.HeadRef + " (" + shortSHA(record.HeadSHA) + ")"
	}
	reason := "candidate-state"
	if s.held && s.fault.Reason != "" {
		reason = s.fault.Reason
	}
	l.reportf("loop: retry %s supersedes %s's candidate %s (%s): kept at %s; %s; %s is dispatched fresh\n", s.retry.RetryID, runID, shortSHA(c.HeadSHA), reason, kept, where, itemID)
	return nil
}

// laneSupersedable answers "" when the superseded run's lane may be reset: it is idle or held
// by that run, and no other unfinished candidate records it. Otherwise it answers why the
// lane is left alone; the candidate is superseded either way, because its pin keeps it.
func laneSupersedable(r *store.Reader, lane, runID string) (string, error) {
	var state string
	var leased *string
	if err := r.QueryRow(`SELECT state,run_id FROM lanes WHERE lane_id=?`, lane).Scan(&state, &leased); err == nil {
		if leased != nil && *leased != runID {
			return fmt.Sprintf("lane %s is leased by run %s", lane, *leased), nil
		}
	}
	works, err := readPending(r)
	if err != nil {
		return "", err
	}
	for _, w := range works {
		if !w.Done && !w.LaneReleased && w.Decision.LaneID == lane && w.Decision.RunRequest != nil && w.Decision.RunRequest.RunID != runID {
			return fmt.Sprintf("lane %s holds run %s's candidate", lane, w.Decision.RunRequest.RunID), nil
		}
	}
	return "", nil
}

func restoreClaimedLane(tx *store.Tx, lane, runID, prevState string, prevRunID *string, prevUntil *int64, at time.Time) error {
	if prevState == run.LaneStateLeased && prevRunID != nil {
		_, err := run.LeaseLane(tx, lane, *prevRunID, prevUntil, at)
		return err
	}
	_, err := run.ReleaseLaneByRun(tx, lane, runID, true, at)
	return err
}
