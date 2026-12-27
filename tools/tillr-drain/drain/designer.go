// Architecture and invariants: docs/reference/tillr-designer-sessions.md
package drain

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func preferredResumeFailureLine(stderr, log string) string {
	for _, source := range []string{stderr, log} {
		for _, line := range strings.Split(source, "\n") {
			line = strings.TrimSpace(line)
			if strings.Contains(line, "No conversation found with session ID:") {
				return line
			}
		}
	}
	return ""
}

// Compaction is dispatch work, not a timer. Its session/checkpoint journal
// reconciles interrupted completion before another dispatch can pay again.
func (l *Loop) compactDesigner(ctx context.Context, d Decision) error {
	if d.DesignerReason != "resumed-compacted" {
		return nil
	}
	journal, err := l.ensureDesignerCompaction(ctx, d)
	if err != nil || journal == nil {
		return err
	}
	receipt := *journal.Receipt
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		var recorded bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND object_id=?)", designerCompactedKind, journal.RunID).Scan(&recorded); err != nil {
			return err
		}
		if recorded {
			return nil
		}
		return appendEffect(tx, designerCompactedKind, journal.RunID, struct {
			ItemID    string `json:"item_id"`
			SessionID string `json:"session_id"`
			designerCompaction
		}{journal.ItemID, d.DesignerSessionID, receipt}, l.cfg.Now().UTC())
	})
}

// compactDesignerForStage compacts the previous desk session before launch, or
// gracefully falls back to a fresh desk session when the previous session or
// its worktree cannot be opened/compacted non-interactively.
func (l *Loop) compactDesignerForStage(ctx context.Context, d *Decision) error {
	if d == nil || d.DesignerReason != "resumed-compacted" {
		return nil
	}
	err := l.compactDesigner(ctx, *d)
	if err == nil {
		return nil
	}
	var unavailable *compactionUnavailableError
	if !errors.As(err, &unavailable) {
		return err
	}
	freshSession, sessionErr := sessionIDFor("")
	if sessionErr != nil {
		return sessionErr
	}
	oldSession := d.DesignerSessionID
	d.DesignerSessionID = freshSession
	d.DesignerReason = "resume-failed"
	if d.RunRequest != nil {
		req := *d.RunRequest
		req.Resume = false
		req.SessionTurn = false
		req.ResumePrompt = ""
		d.RunRequest = &req
	}
	if d.LaneID != "" && l.cfg.LaneRoot != "" {
		laneDir := l.laneDirPath(d.LaneID)
		if _, statErr := os.Stat(laneDir); statErr == nil {
			if wErr := os.WriteFile(filepath.Join(laneDir, SessionIDFile), []byte(freshSession+"\n"), 0o644); wErr != nil {
				return wErr
			}
		}
	}
	if l.cfg.Root != "" && d.RunRequest != nil && d.RunRequest.RunID != "" {
		runDir := RunDir(l.cfg.Root, d.RunRequest.RunID)
		if _, statErr := os.Stat(runDir); statErr == nil {
			if wErr := os.WriteFile(filepath.Join(runDir, SessionIDFile), []byte(freshSession+"\n"), 0o644); wErr != nil {
				return wErr
			}
		}
	}
	if item.IsCommentItem(d.ItemID) && l.cfg.Store != "" && d.RunRequest != nil && d.RunRequest.RunID != "" {
		s, openErr := store.Open(ctx, l.cfg.Store, true)
		if openErr != nil {
			return openErr
		}
		txErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, execErr := tx.Exec("UPDATE comment_runs SET session_id=?, reason=? WHERE run_id=?", freshSession, d.DesignerReason, d.RunRequest.RunID)
			return execErr
		})
		s.Close()
		if txErr != nil {
			return txErr
		}
	}
	l.reportf("loop: compact %s unavailable (%v); starting fresh desk session %s\n", oldSession, err, freshSession)
	return nil
}

func failedDesignerResume(d Decision, rec run.Record) (bool, error) {
	return desk.FailedDesignerResume(desk.ResumeFacts{
		SessionTurn: d.RunRequest != nil && d.RunRequest.SessionTurn, ReadOnlyGroup: runReadOnlyGroup(d),
		QuotaSingleRun: quotaSingleRun(d), WorkerSessionReason: d.WorkerSessionReason,
		InfrastructureFrom: d.InfrastructureFrom, DesignContinuationFrom: d.DesignContinuationFrom,
		DesignerReason: d.DesignerReason, DesignerSessionID: d.DesignerSessionID,
	}, rec)
}

func runReadOnlyGroup(d Decision) string {
	if d.RunRequest == nil {
		return ""
	}
	return d.RunRequest.ReadOnlyGroup
}

// retireDesigners deletes only the loop's rows. Harness retention owns transcripts.
func (l *Loop) retireDesigners(ctx context.Context) error {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	docs := []string{}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='last_designers')").Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return nil
		}
		rows, err := r.Query("SELECT document FROM last_designers WHERE instr(document, char(31))=0 ORDER BY document")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var doc string
			if err := rows.Scan(&doc); err != nil {
				return err
			}
			docs = append(docs, doc)
		}
		return rows.Err()
	})
	s.Close()
	if err != nil || len(docs) == 0 {
		return err
	}
	questions := l.designerQuestions(ctx)
	retired := []string{}
	// refreshDocuments pins the trunk commit this pass read. Never consult the moving
	// ref here: a concurrent landing may have advanced it after that observation.
	trunkSHA := l.syncedTrunkSHA()
	for _, doc := range docs {
		if _, err := os.Stat(filepath.Join(l.cfg.Root, doc)); os.IsNotExist(err) {
			// A landing rewrites the document in place, and git unlinks a file before it
			// writes the new one, so absence from the working tree is not a deletion. The
			// trunk's tree is what says the document is gone.
			if trunkSHA == "" {
				// Standalone retirement (outside a refreshed pass) still takes one snapshot.
				trunkSHA, err = l.revParse(ctx, l.cfg.Root, l.trunkRef())
				if err != nil {
					return err
				}
			}
			listed, err := l.git(ctx, l.cfg.Root, "ls-tree", "--name-only", trunkSHA, "--", doc)
			if err != nil {
				return err
			}
			if strings.TrimSpace(listed) == "" {
				retired = append(retired, doc)
			}
			continue
		} else if err != nil {
			return err
		}
		var done bool
		if ds, ok := questions.(interface{ Done(string) (bool, error) }); ok {
			done, err = ds.Done(doc)
		}
		if err != nil {
			return err
		}
		if done {
			retired = append(retired, doc)
		}
	}
	if len(retired) == 0 {
		return nil
	}
	writable, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer writable.Close()
	return writable.WriteTx(ctx, func(tx *store.Tx) error {
		for _, doc := range retired {
			if _, err := tx.Exec("DELETE FROM last_designers WHERE document=? OR substr(document,1,?)=?", doc, len(doc+designerSep), doc+designerSep); err != nil {
				return err
			}
		}
		return nil
	})
}

const designerCompactedKind = "drain.designer-compacted"

func (l *Loop) replaceFailedDesigner(ctx context.Context, old Decision, rec run.Record, mainSHA, tick string, at time.Time, result *LoopResult, timing *PassTiming, watched []string, deferJudge bool) laneOutcome {
	var held bool
	checkWait := func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, old.ItemID).Scan(&state); err != nil || state != StateBlocked {
			return err
		}
		wait, _, err := item.ReadWaitingOn(r, old.ItemID)
		if err != nil || wait == nil || wait.Waiter == "" {
			return err
		}
		conflicts, err := l.readConflictsCached(r)
		if err == nil {
			held = conflicts[old.ItemID].HasIndependentWait(wait)
		}
		return err
	}
	if err := l.readStore(ctx, checkWait); err != nil || held {
		return laneOutcome{err: err}
	}
	if ((rec.Resumed && old.DesignerSessionID == "" && (old.RunRequest == nil || !old.RunRequest.SessionTurn)) || (old.Reason != ReasonResumeFailed && old.DesignerReason != ReasonResumeFailed)) && old.RunRequest != nil {
		quotaClosed := false
		if err := l.readStore(ctx, func(r *store.Reader) error {
			shut, err := readQuotaOnlyShut(r, l.cfg.Now().UTC(), l.currentPolicy())
			if err != nil {
				return err
			}
			quotaClosed = shut[old.RunRequest.Backend]
			return nil
		}); err != nil {
			return laneOutcome{err: err}
		}
		if !quotaClosed {
			return l.replaceQuotaMissingConversation(ctx, old, rec, mainSHA, tick, at, result, timing, watched, deferJudge, checkWait, &held)
		}
	}
	sessionID := old.DesignerSessionID
	if sessionID == "" && old.Returned != nil && old.Returned.WorkerSession != nil {
		sessionID = old.Returned.WorkerSession.SessionID
	}
	if sessionID == "" {
		for _, ref := range rec.ArtifactRefs {
			if ref.Kind == "lane-root" {
				dir := ref.Ref
				if old.RunRequest != nil && old.RunRequest.ReadOnlyGroup != "" {
					dir = run.NodeDir(ref.Ref, rec.RunID)
				}
				if id, err := run.ReadSessionID(dir); err == nil && id != "" {
					sessionID = id
					break
				}
			}
		}
	}
	words := preferredResumeFailureLine(rec.StderrTail, rawLogTail(rec.ArtifactRefs))
	if words == "" {
		words = strings.TrimSpace(rec.StderrTail)
		if words == "" {
			words = strings.TrimSpace(rawLogTail(rec.ArtifactRefs))
		}
	}
	if words == "" {
		words = strings.TrimSpace(rec.EndingException)
	}
	detail := words
	if sessionID != "" {
		if detail != "" {
			detail = fmt.Sprintf("session %s: %s", sessionID, detail)
		} else {
			detail = fmt.Sprintf("session %s: resume failed", sessionID)
		}
	} else if detail == "" {
		detail = "resume failed"
	}
	itemID := old.ItemID
	if itemID == "" && old.RunRequest != nil {
		itemID = old.RunRequest.ItemID
	}
	if err := l.holdItemFault(ctx, Candidate{ItemID: itemID, RunID: rec.RunID, LaneID: old.LaneID}, ReasonResumeFailed, detail); err != nil {
		return laneOutcome{err: err}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return laneOutcome{err: err}
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec("UPDATE comment_runs SET outcome='resume-failed' WHERE run_id=?", rec.RunID)
		return err
	})
	s.Close()
	if err != nil {
		return laneOutcome{err: err}
	}
	l.reportf("loop: resume-failed %s (%s) on %s\n", rec.RunID, sessionID, old.LaneID)
	if l.laneWorktreeMissing(old.LaneID) {
		settled, err := l.settleMissingWorktreePreservation(ctx, old.LaneID, rec.RunID, "lane worktree missing at resume-failed settlement")
		if err != nil {
			return laneOutcome{err: err}
		}
		return laneOutcome{stop: l.abandonFromBase(ctx, old.LaneID, rec.RunID, "", l.settleBase(old.LaneID, mainSHA), settled.Reason)}
	}
	return laneOutcome{stop: l.abandon(ctx, old.LaneID, rec.RunID, l.headOf(ctx, old.LaneID), "resume failed")}
}

func (l *Loop) replaceQuotaMissingConversation(ctx context.Context, old Decision, rec run.Record, mainSHA, tick string, at time.Time, result *LoopResult, timing *PassTiming, watched []string, deferJudge bool, checkWait func(*store.Reader) error, held *bool) laneOutcome {
	next := old
	next.Action = ActionDispatch
	next.Attempt++
	next.Reason = "resume-failed"
	next.DesignerReason = "resume-failed"
	session, err := sessionIDFor("")
	if err != nil {
		return laneOutcome{err: err}
	}
	next.DesignerSessionID = session
	next.InfrastructureFrom = ""
	req := *old.RunRequest
	req.RunID = attemptRunID(old.ItemID, next.Attempt)
	req.Resume = false
	req.SessionTurn = false
	req.ResumePrompt = ""
	stampDecisionRequest(next, &req)
	next.RunRequest = &req
	identifyDecision(&next)
	spec := StageSpec{Policy: l.currentPolicy(), Continue: true, LaneID: next.LaneID, ItemID: next.ItemID, RunID: req.RunID, Backend: req.Backend, BaseSHA: l.laneBase(next.LaneID), WorkingDir: req.WorkingDir, TimeoutMS: req.TimeoutMS, SessionID: session, Returned: old.Returned}
	if err := l.stageLane(ctx, spec); err != nil {
		return laneOutcome{err: err}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return laneOutcome{err: err}
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := checkWait(tx.Reader()); err != nil || *held {
			return err
		}
		if err := appendEffect(tx, examinationDoneKind, rec.RunID, struct{}{}, l.cfg.Now().UTC()); err != nil {
			return err
		}
		owner, err := currentLoopOwner()
		if err != nil {
			return err
		}
		if _, err = run.ReleaseLaneByRun(tx, next.LaneID, rec.RunID, false, l.cfg.Now().UTC()); err != nil {
			return err
		}
		if _, err = run.ClaimLease(ctx, tx, req, next.LaneID, l.cfg.Now().UTC()); err != nil {
			return err
		}
		if err := carryReturnedNodeInputs(tx, next); err != nil {
			return err
		}
		if err := startNode(tx, next); err != nil {
			return err
		}
		if err = recordPassDecision(tx, next, l.cfg.Now().UTC()); err != nil {
			return err
		}
		if item.IsCommentItem(next.ItemID) {
			if _, err := tx.Exec("UPDATE comment_runs SET outcome='resume-failed' WHERE run_id=?", rec.RunID); err != nil {
				return err
			}
			if _, err := tx.Exec("INSERT INTO comment_runs(run_id,item_id,session_id,reason) VALUES(?,?,?,?) ON CONFLICT(run_id) DO NOTHING", req.RunID, next.ItemID, session, next.DesignerReason); err != nil {
				return err
			}
		}
		l.mu.Lock()
		l.stageLaunch.MarkLaunched(req.RunID)
		if l.examiningRuns == nil {
			l.examiningRuns = map[string]bool{}
		}
		if l.examiningItems == nil {
			l.examiningItems = map[string]int{}
		}
		l.examiningRuns[req.RunID] = true
		l.examiningItems[next.ItemID]++
		l.mu.Unlock()
		if err := appendEffect(tx, examinationOwnerKind, req.RunID, owner, l.cfg.Now().UTC()); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, req.RunID, &pendingWork{Decision: next, BaseSHA: spec.BaseSHA, Owner: owner, ParentRunID: rec.RunID, LoopID: l.sessionID, Staged: true}, l.cfg.Now().UTC())
	})
	s.Close()
	if err != nil || *held {
		l.mu.Lock()
		delete(l.examiningRuns, req.RunID)
		if n := l.examiningItems[next.ItemID]; n <= 1 {
			delete(l.examiningItems, next.ItemID)
		} else {
			l.examiningItems[next.ItemID] = n - 1
		}
		l.mu.Unlock()
		return laneOutcome{err: err}
	}
	releaseExam := func(markDone bool) {
		defer func() {
			l.mu.Lock()
			delete(l.examiningRuns, req.RunID)
			if n := l.examiningItems[next.ItemID]; n <= 1 {
				delete(l.examiningItems, next.ItemID)
			} else {
				l.examiningItems[next.ItemID] = n - 1
			}
			l.mu.Unlock()
		}()
		rs, rerr := store.Open(context.WithoutCancel(ctx), l.cfg.Store, true)
		if rerr != nil {
			return
		}
		defer rs.Close()
		_ = rs.WriteTx(context.WithoutCancel(ctx), func(tx *store.Tx) error {
			at := l.cfg.Now().UTC()
			if err := appendEffect(tx, examinationOwnerKind, req.RunID, (*LoopOwner)(nil), at); err != nil {
				return err
			}
			if markDone {
				return appendEffect(tx, examinationDoneKind, req.RunID, struct{}{}, at)
			}
			return nil
		})
	}
	settled := false
	defer func() {
		releaseExam(settled)
	}()
	before, err := l.snapshot(ctx, []string{l.lanePath(next.LaneID)}, watched)
	if err != nil {
		return laneOutcome{err: err}
	}
	l.addDispatched(result)
	l.reportf("loop: resume-failed %s -> new session on %s\n", rec.RunID, next.LaneID)
	replacement, log, err := l.runRestartable(ctx, req)
	if err != nil {
		return laneOutcome{err: err}
	}
	l.countSpend(result, replacement)
	stop, err := l.closeRunBracket(ctx, l.lanePath(next.LaneID), req, tick, at, before, result, watched)
	if err != nil || stop != "" {
		return laneOutcome{stop: stop, err: err}
	}
	out := l.settle(ctx, next, replacement, log, mainSHA, tick, at, result, timing, watched, false)
	if out.err == nil && out.unsettledReason == "" {
		settled = true
	}
	return out
}

// releaseResumeFailedFaults clears resume-failed holds so the item restarts in a fresh
// session on the next pass, up to a bounded number of automatic clears per item.
func (l *Loop) releaseResumeFailedFaults(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	var anyHeld bool
	if err := l.readStore(ctx, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		for _, f := range faults {
			if f.Reason == ReasonResumeFailed {
				anyHeld = true
				break
			}
		}
		return nil
	}); err != nil || !anyHeld {
		return err
	}
	st, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	at := l.cfg.Now().UTC()
	var cleared []ItemFault
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		var candidates []ItemFault
		for _, f := range faults {
			if f.Reason == ReasonResumeFailed {
				candidates = append(candidates, f)
			}
		}
		if len(candidates) == 0 {
			return nil
		}
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].ItemID < candidates[j].ItemID })
		works, err := readPending(tx.Reader())
		if err != nil {
			return err
		}
		hasNodes, err := tableExists(tx.Reader(), "node_runs")
		if err != nil {
			return err
		}
		hasDesigners, err := tableExists(tx.Reader(), "last_designers")
		if err != nil {
			return err
		}
		for _, f := range candidates {
			var autoClears int
			if err := tx.QueryRow(
				`SELECT count(*) FROM events WHERE kind=? AND object_id=? AND json_extract(payload,'$.reason')=? AND json_extract(payload,'$.by')='drain'`,
				itemFaultClearedKind, f.ItemID, ReasonResumeFailed,
			).Scan(&autoClears); err != nil {
				return err
			}
			if autoClears >= 2 {
				continue
			}
			if w := works[f.ItemID]; w != nil && !w.Done && w.Decision.RunRequest != nil && (f.RunID == "" || w.Decision.RunRequest.RunID == f.RunID) {
				if err := appendEffect(tx, examinationDoneKind, w.Decision.RunRequest.RunID, struct{}{}, at); err != nil {
					return err
				}
			}
			if hasNodes && f.RunID != "" {
				if _, err := tx.Exec(`UPDATE node_runs SET outcome='superseded' WHERE run_id=? AND outcome='running'`, f.RunID); err != nil {
					return err
				}
			}
			if hasDesigners {
				if rest, ok := strings.CutPrefix(f.Detail, "session "); ok {
					if sessionID, _, ok := strings.Cut(rest, ": "); ok && sessionID != "" {
						if _, err := tx.Exec(`DELETE FROM last_designers WHERE json_extract(record,'$.session_id')=?`, sessionID); err != nil {
							return err
						}
					}
				}
			}
			if f.ClearKind == "item" && f.ClearItem != "" {
				if _, err := tx.Exec(
					`DELETE FROM item_edges WHERE item_id = ? AND blocked_by = ? AND COALESCE(NULLIF(kind, ''), ?) = ?`,
					f.ItemID, f.ClearItem, item.EdgeKindBlockedBy, item.EdgeKindBlockedBy,
				); err != nil {
					return err
				}
			}
			if err := clearItemFault(tx, f, at); err != nil {
				return err
			}
			cleared = append(cleared, f)
		}
		return nil
	})
	if err == nil {
		for _, f := range cleared {
			l.reportf("loop: cleared %s hold on %s: starting a fresh session on the next pass\n", f.Reason, f.ItemID)
		}
	}
	return err
}
