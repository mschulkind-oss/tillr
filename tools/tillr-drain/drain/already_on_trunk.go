package drain

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/originreconcile"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// LandAlreadyOnTrunk is the lander's refusal for a change the trunk already carries
// (tillr-land's `already-on-trunk`): the squash reproduced the tip's own tree, so nothing
// moved and no commit was written.
const LandAlreadyOnTrunk = land.ReasonAlreadyOnTrunk

// StateResolvedElsewhere is the item state for work whose change reached the trunk by
// another route. It is one of the item model's finished states in the store’s definition, so the
// item stops blocking its dependents and is not planned again.
const StateResolvedElsewhere = "resolved-elsewhere"

// settleAlreadyOnTrunk is landing principle 10 on the dispatch side: work whose change is
// already on the trunk exits the queue on that finding, never waits for a person. The
// lander found the whole change already there — the owner committed the candidate's
// content (as a dirty-path hold advises), applied it by hand, or this run's own landing
// lost both its receipt and its marker. The gate passed, so the verdict is recorded; the
// item did not land through this candidate, so it is resolved elsewhere rather than
// landed. The caller then marks the work examined and releases the lane, as after a
// landing, and the lander has already pinned the head.
func (l *Loop) settleAlreadyOnTrunk(ctx context.Context, candidate Candidate) error {
	// A hand landing that put the change there may already have moved the item to a
	// terminal state; it keeps that state, and no second verdict is recorded.
	if err := l.checkItemTerminal(ctx, candidate.ItemID, "already-on-trunk"); err != nil {
		return err
	}
	l.reportf("loop: %s is already on the trunk (%s): resolving it elsewhere\n", candidate.ItemID, candidate.HeadSHA)
	if candidate.BlockConflict != nil {
		if err := l.answerBlock(ctx, candidate); err != nil {
			return err
		}
		return l.clearSupersededPostGateConflictForCandidate(ctx, candidate, "", false)
	}
	if err := l.clearSupersededPostGateConflictForCandidate(ctx, candidate, "", false); err != nil {
		return err
	}
	if err := l.cfg.Steps.Verdict(ctx, candidate, VerdictPassed); err != nil {
		return err
	}
	// The state write rereads the item in its own transaction (resolveElsewhere), so a
	// hand landing that commits after the check above is never overwritten.
	return l.resolveElsewhere(ctx, candidate)
}

func (l *Loop) itemKindLifecycle(ctx context.Context, itemID, kind string) (definition.Definition, definition.Lifecycle, bool, error) {
	if l.cfg.Store == "" {
		d := defaultDefinition()
		lc, ok := d.LifecycleFor(kind)
		return d, lc, ok, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return definition.Definition{}, definition.Lifecycle{}, false, err
	}
	defer s.Close()
	var def definition.Definition
	var resolvedKind = kind
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rec, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		def = rec.Parsed
		if resolvedKind == "" && itemID != "" {
			_, k, readErr := readItemStateAndKind(r, itemID)
			if readErr == nil {
				resolvedKind = k
			}
		}
		return nil
	}); err != nil {
		return definition.Definition{}, definition.Lifecycle{}, false, err
	}
	lc, ok := def.LifecycleFor(resolvedKind)
	return def, lc, ok, nil
}

func (l *Loop) resolveKindElsewhere(ctx context.Context, candidate Candidate) error {
	if err := l.checkItemTerminal(ctx, candidate.ItemID, StateResolvedElsewhere); err != nil {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), candidate.ItemID, StateResolvedElsewhere); err != nil {
			return err
		}
		via := "commit:" + candidate.BaseSHA
		if candidate.BaseSHA == "" {
			via = "item:" + candidate.ItemID
		}
		if _, err := item.SetStateWithReceipt(ctx, tx, candidate.ItemID, StateResolvedElsewhere, l.cfg.Now().UTC(), item.MoveReceipt{
			ResolvesVia: via, Reason: "resolved without repository diff", By: Utility,
		}); err != nil {
			return err
		}
		return endItemUnfinishedRunsInTx(ctx, tx, candidate.ItemID, candidate.RunID, l.cfg.Now().UTC())
	})
}

// preflightTrunkBeforeDispatch runs a cheap read-only trunk/doc-status preflight before
// staging a worktree or spawning a worker on a non-fixer item. Returning proceed=false
// means the item is already terminal or its target document/companion plan is already
// settled on trunk (and has been transitioned to resolved-elsewhere), so no worker runs.
func (l *Loop) preflightTrunkBeforeDispatch(ctx context.Context, d Decision, baseSHA string) (bool, error) {
	if d.ItemID == "" || l.cfg.Store == "" || l.nonLanding || evaluatorNode(d) {
		return true, nil
	}
	if d.BlockConflict != nil || d.SplitCall != nil || d.RewriteCall != nil || d.FilingRead || len(d.LeftUndone) > 0 {
		return true, nil
	}
	var (
		finished     bool
		kind         string
		intakeSource string
		seat         string
		designDoc    string
		bodyRef      string
	)
	if err := l.readStore(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		var state string
		if err := r.QueryRow(
			`SELECT state, COALESCE(kind, ''), COALESCE(intake_source, ''), COALESCE(seat, ''), COALESCE(design_doc, ''), COALESCE(body_ref, '')
			   FROM items WHERE item_id = ?`,
			d.ItemID,
		).Scan(&state, &kind, &intakeSource, &seat, &designDoc, &bodyRef); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				finished = true
				return nil
			}
			return err
		}
		if finishedState(declared.Parsed, state) {
			finished = true
		}
		return nil
	}); err != nil {
		return false, err
	}
	if finished {
		return false, nil
	}
	if l.cfg.Root == "" {
		return true, nil
	}
	nodeID := ""
	if d.RunRequest != nil {
		nodeID = d.RunRequest.NodeID
	}
	if seat == "" {
		seat = d.Seat
	}
	if kind == "" {
		kind = d.Kind
	}
	if intakeSource == "" {
		intakeSource = d.IntakeSource
	}
	readDoc := func(relPath string) (string, bool) {
		if baseSHA != "" {
			if out, err := l.git(ctx, l.cfg.Root, "show", baseSHA+":"+relPath); err == nil {
				return out, true
			}
		}
		raw, err := os.ReadFile(filepath.Join(l.cfg.Root, filepath.FromSlash(relPath)))
		if err != nil {
			return "", false
		}
		return string(raw), true
	}
	outcome := docintake.EvaluateTrunkPreflight(docintake.TrunkPreflightInput{
		ItemID:           d.ItemID,
		Kind:             kind,
		IntakeSource:     intakeSource,
		Seat:             seat,
		NodeID:           nodeID,
		DesignDoc:        designDoc,
		BodyRef:          bodyRef,
		IsComment:        item.IsCommentItem(d.ItemID),
		HasBlockConflict: d.BlockConflict != nil,
	}, readDoc)
	if !outcome.Resolved {
		return true, nil
	}
	l.reportf("loop: pre-dispatch trunk preflight resolved %s (%s): resolving it elsewhere\n", d.ItemID, outcome.Reason)
	runID := ""
	if d.RunRequest != nil {
		runID = d.RunRequest.RunID
	}
	if err := l.resolvePreflightElsewhere(ctx, d.ItemID, runID, baseSHA, outcome.Reason); err != nil {
		var termErr *itemTerminalError
		if errors.As(err, &termErr) {
			return false, nil
		}
		return false, err
	}
	return false, nil
}

func (l *Loop) resolvePreflightElsewhere(ctx context.Context, itemID, runID, baseSHA, reason string) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), itemID, StateResolvedElsewhere); err != nil {
			return err
		}
		via := "commit:" + baseSHA
		if baseSHA == "" {
			via = "item:" + itemID
		}
		at := l.cfg.Now().UTC()
		_, err := item.SetStateWithReceipt(ctx, tx, itemID, StateResolvedElsewhere, at, item.MoveReceipt{
			ResolvesVia: via,
			Reason:      "pre-dispatch trunk preflight: " + reason,
			By:          Utility,
		})
		if rejection, ok := item.RejectionOf(err); ok && rejection.Rule == "already-landed" {
			// The item already has a current final landed receipt, so it is landed, not resolved
			// elsewhere. A plain landed move would also demand every criterion done and fail the
			// stage while one is open; the receipt-backed finish is the declared in-queue -> landed
			// path (as reconcileLandedItems uses) and writes no criterion verdict.
			err = finishPreflightWithFinalReceipt(ctx, tx, itemID, reason, at, err)
		}
		if err != nil {
			return err
		}
		return endItemUnfinishedRunsInTx(ctx, tx, itemID, runID, l.cfg.Now().UTC())
	})
}

// finishPreflightWithFinalReceipt moves an item that already has a current final landed
// receipt to landed, citing that receipt's trunk commit. It returns refusal unchanged when no
// usable receipt is found, so the caller reports the original already-landed rejection.
func finishPreflightWithFinalReceipt(ctx context.Context, tx *store.Tx, itemID, reason string, at time.Time, refusal error) error {
	landing, err := item.CurrentLanding(tx.Reader(), itemID)
	if err != nil {
		return err
	}
	if landing == nil || !isHexSHA(landing.TrunkAfter) {
		return refusal
	}
	receiptReason := "pre-dispatch trunk preflight: " + reason
	if landing.LandingID != "" {
		receiptReason += " " + landing.LandingID
	}
	_, err = item.SetStateWithReceipt(ctx, tx, itemID, StateLanded, at, item.MoveReceipt{
		FinishExistingLanding: true,
		By:                    Utility,
		Reason:                receiptReason,
		ResolvesVia:           "commit:" + landing.TrunkAfter,
	})
	return err
}

// candidateDiffEmpty reports whether baseSHA..headSHA changes no path. Identical commits
// are empty by definition; any Git error is returned so the caller records a fault rather
// than treating an unreadable diff as a no-op.
func (l *Loop) candidateDiffEmpty(ctx context.Context, dir, baseSHA, headSHA string) (bool, error) {
	if headSHA == baseSHA {
		return true, nil
	}
	out, err := l.git(ctx, dir, "diff", "--no-renames", "--name-only", baseSHA, headSHA)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == "", nil
}

// readOnlyCandidateSeat reports whether the candidate's seat is read-only by policy, so an
// empty diff is its ordinary outcome (a scout answers in its report, not in a commit).
func (l *Loop) readOnlyCandidateSeat(seat string) bool {
	if seat == "scout" {
		return true
	}
	return l.cfg.Policy != nil && seat != "" && slices.Contains(l.cfg.Policy.ReadOnlySeats, seat)
}

// emptyDiffExempt lists the candidates whose empty diff is a legitimate outcome and is
// settled by their own path rather than refused as a no-op.
func (l *Loop) emptyDiffExempt(ctx context.Context, c Candidate) (bool, error) {
	if c.NoChange != nil || item.IsCommentItem(c.ItemID) || IsRevertItem(c.ItemID) || l.readOnlyCandidateSeat(c.Seat) {
		return true, nil
	}
	_, lc, hasLC, err := l.itemKindLifecycle(ctx, c.ItemID, c.Kind)
	if err != nil {
		return false, err
	}
	return hasLC && lc.AllowsResolvedElsewhere, nil
}

// workerCandidate returns the candidate with the head the worker actually produced, so a
// fence or diff check judges the commit the builder wrote rather than a rebased replay.
func workerCandidate(c Candidate) Candidate {
	worker := c
	if c.WorkerHeadSHA != "" {
		worker.HeadSHA = c.WorkerHeadSHA
	}
	return worker
}

// refuseEmptyCandidateDiff is the pre-judge fast-fail (D-BRF4): an empty diff is refused
// mechanically before any judge or gate session is dispatched. handled reports that the
// candidate was settled here and the caller must return without advancing.
func (l *Loop) refuseEmptyCandidateDiff(ctx context.Context, c Candidate, result *LoopResult) (handled bool, err error) {
	exempt, err := l.emptyDiffExempt(ctx, c)
	if err != nil {
		return true, err
	}
	if exempt {
		return false, nil
	}
	worker := workerCandidate(c)
	empty, err := l.candidateDiffEmpty(ctx, worker.Worktree, worker.BaseSHA, worker.HeadSHA)
	if err != nil {
		return true, l.candidateFault(ctx, c, err.Error())
	}
	if !empty {
		return false, nil
	}
	if c.RebasedFromHead != "" {
		return true, l.settleAlreadyOnTrunk(ctx, c)
	}
	l.reportf("loop: refusing %s before the judge: empty diff against base %s\n", c.ItemID, shortSHA(worker.BaseSHA))
	if c.RefusalDetail == "" {
		c.RefusalDetail = "empty diff against base " + shortSHA(worker.BaseSHA)
	}
	if err := l.refuse(ctx, c, result, RefusalNoOp); err != nil {
		return true, err
	}
	return true, nil
}

// refuseOutOfFenceCandidate is the pre-judge fence fast-fail (D-BRF4): a candidate that
// changes a path outside its scope, or leaves its worktree dirty, is refused before the
// judge or a gate session is dispatched. handled reports that the caller must return.
func (l *Loop) refuseOutOfFenceCandidate(ctx context.Context, c Candidate, result *LoopResult) (bool, error) {
	escape, err := l.fenceViolation(ctx, workerCandidate(c))
	if err != nil {
		return true, err
	}
	if escape == "" {
		return false, nil
	}
	l.reportf("loop: refusing %s before the judge: %s\n", c.ItemID, escape)
	if c.RefusalDetail == "" {
		c.RefusalDetail = escape
	}
	if err := l.refuse(ctx, c, result, RefusalFence); err != nil {
		return true, err
	}
	return true, nil
}

// settleBoundaryCandidate is the writing-boundary fast-fail (D-BRF4, seam 1) for a node whose
// next stage is read-only: the cumulative fence and the empty-diff refusal run before any
// verify, judge or check stage. handled reports that the node was refused and the caller must
// return without advancing.
func (l *Loop) settleBoundaryCandidate(ctx context.Context, d Decision, c Candidate, result *LoopResult) (bool, error) {
	handled, err := l.refuseOutOfFenceCandidate(ctx, c, result)
	if err != nil || !handled {
		if err != nil || c.Worktree == "" {
			return handled, err
		}
		handled, err = l.refuseEmptyCandidateDiff(ctx, c, result)
		if err != nil || !handled {
			return handled, err
		}
	}
	if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
		return true, err
	}
	if stop := l.abandon(ctx, d.LaneID, c.RunID, c.HeadSHA, c.RefusalDetail); stop != "" {
		return true, retainedAfter(d.LaneID, stop)
	}
	return true, l.markExamined(ctx, d)
}

// originReconcileActor is the actor recorded on an item an external origin commit resolved.
const originReconcileActor = "tillr-drain/origin-reconcile"

// reconcileOrigin settles the open items that external origin commits up to tip name
// (internal/originreconcile). It never fails its caller: the cursor stays where it was on an
// error, so the next pass repeats the work.
func (l *Loop) reconcileOrigin(ctx context.Context, tip string) {
	if l.nonLanding || l.cfg.Store == "" || tip == "" {
		return
	}
	l.trunkState.Observe.Lock()
	defer l.trunkState.Observe.Unlock()
	if err := originreconcile.Run(ctx, originEffects{l}, tip); err != nil && ctx.Err() == nil {
		l.reportf("loop: origin reconciliation at %s failed; the next pass tries again: %v\n", shortSHA(tip), err)
	}
}

// originEffects is the git and store side of the origin reconciliation pass.
type originEffects struct{ l *Loop }

func (e originEffects) git(ctx context.Context, args ...string) (string, error) {
	return e.l.git(ctx, e.l.cfg.Root, args...)
}

func (e originEffects) write(ctx context.Context, fn func(*store.Tx) error) error {
	s, err := store.Open(ctx, e.l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, fn)
}

func (e originEffects) Cursor(ctx context.Context) (string, error) {
	var sha string
	err := e.l.readStore(ctx, func(r *store.Reader) error {
		var err error
		sha, _, err = readOriginCursor(r)
		return err
	})
	return sha, err
}

// readOriginCursor returns the reconciled commit and when it was recorded, in milliseconds.
func readOriginCursor(r *store.Reader) (string, int64, error) {
	var sha string
	var at int64
	ok, err := tableExists(r, "origin_reconcile_cursor")
	if err != nil || !ok {
		return "", 0, err
	}
	err = r.QueryRow(`SELECT cursor_sha, updated_at FROM origin_reconcile_cursor WHERE id = 1`).Scan(&sha, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, nil
	}
	return sha, at, err
}

// Ancestor answers false only when git says so: exit status 1 from merge-base, or a cursor
// commit that no longer exists. Any other failure is an error, never a rewritten history.
func (e originEffects) Ancestor(ctx context.Context, old, tip string) (bool, error) {
	_, err := e.git(ctx, "merge-base", "--is-ancestor", old, tip)
	if err == nil {
		return true, nil
	}
	if gitAnsweredNo(err) {
		return false, nil
	}
	if _, missing := e.git(ctx, "cat-file", "-e", old); missing != nil && gitAnsweredNo(missing) {
		return false, nil
	}
	return false, err
}

// gitAnsweredNo reports whether a git query exited 1, and not 128, which is a git failure.
// The status ends the error, or a colon and git's message follow it.
func gitAnsweredNo(err error) bool {
	return strings.Contains(err.Error()+":", "exit status 1:")
}

func (e originEffects) Commits(ctx context.Context, old, tip string) ([]originreconcile.Commit, error) {
	out, err := e.git(ctx, "log", "-z", "--first-parent", "--reverse", "--no-show-signature", "--no-patch",
		"--format="+originreconcile.LogFormat, old+".."+tip)
	if err != nil {
		return nil, err
	}
	return originreconcile.ParseLog(out)
}

func (e originEffects) ChangedPaths(ctx context.Context, sha string) ([]string, error) {
	parents, err := e.git(ctx, "rev-list", "--parents", "--max-count=1", sha)
	if err != nil {
		return nil, err
	}
	args := []string{"diff-tree", "--root", "--no-commit-id", "--name-only", "--no-renames", "-r", "-z"}
	if fields := strings.Fields(parents); len(fields) > 1 {
		// Two trees rather than the commit, which prints nothing for a merge.
		args = append(args, fields[1])
	}
	out, err := e.git(ctx, append(args, sha)...)
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(out, func(r rune) bool { return r == 0 }), nil
}

func (e originEffects) Touching(ctx context.Context, old, tip string, paths []string) ([]string, error) {
	args := []string{"--literal-pathspecs", "log", "--first-parent", "--no-show-signature", "--no-patch", "--format=%H", old + ".." + tip, "--"}
	out, err := e.git(ctx, append(args, paths...)...)
	return strings.Fields(out), err
}

func (e originEffects) Landings(ctx context.Context) (landed, inProgress []string, err error) {
	err = e.l.readStore(ctx, func(r *store.Reader) error {
		var err error
		if landed, err = originColumn(r, "landings", `SELECT trunk_after FROM landings WHERE result = 'landed' AND trunk_after != ''`); err != nil {
			return err
		}
		inProgress, err = originColumn(r, "landing_claims", `SELECT commit_sha FROM landing_claims WHERE commit_sha != ''`)
		return err
	})
	return landed, inProgress, err
}

// originColumn reads one text column, or nothing on a store without the table.
func originColumn(r *store.Reader, table, query string, args ...any) ([]string, error) {
	ok, err := tableExists(r, table)
	if err != nil || !ok {
		return nil, err
	}
	rows, err := r.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}

func (e originEffects) Snapshot(ctx context.Context) (originreconcile.Snapshot, error) {
	snap := originreconcile.Snapshot{Claimed: map[string]bool{}}
	err := e.l.readStore(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		items, err := readItems(r)
		if err != nil {
			return err
		}
		for _, row := range items {
			if finishedState(declared.Parsed, row.State) {
				continue
			}
			open := originreconcile.Item{ID: row.ItemID, Title: row.Title, State: row.State, Fence: row.Allowed}
			source := row.IntakeSource
			if source == "" {
				if source, err = item.ResolveIntakeSource(r, row.ItemID); err != nil {
					return err
				}
			}
			if source == "sync-plan" {
				open.PlanTaskID = originreconcile.PlanTask(row.ItemID, row.BodyRef)
			}
			snap.Items = append(snap.Items, open)
		}
		claimed, err := originColumn(r, "landing_claims", `SELECT item_id FROM landing_claims`)
		if err != nil {
			return err
		}
		for _, id := range claimed {
			snap.Claimed[id] = true
		}
		if snap.Links, err = originLinks(r); err != nil {
			return err
		}
		snap.Synced, err = originDocSynced(r)
		return err
	})
	return snap, err
}

func originLinks(r *store.Reader) ([]originreconcile.Link, error) {
	ok, err := tableExists(r, "external_ticket_links")
	if err != nil || !ok {
		return nil, err
	}
	rows, err := r.Query(`SELECT item_id, external_id FROM external_ticket_links WHERE direction = 'inbound' AND active = 1 ORDER BY item_id, external_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var links []originreconcile.Link
	for rows.Next() {
		var link originreconcile.Link
		if err := rows.Scan(&link.ItemID, &link.ExternalID); err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	return links, rows.Err()
}

// originDocSynced reads the items document sync resolved since the cursor last moved, less
// those an observation already accounts for, with the documents each one is declared in.
func originDocSynced(r *store.Reader) ([]originreconcile.DocSynced, error) {
	_, since, err := readOriginCursor(r)
	if err != nil {
		return nil, err
	}
	rows, err := r.Query(`
		SELECT i.item_id, COALESCE(i.design_doc,''), COALESCE(i.body_ref,''), COALESCE(i.roadmap_file,''), COALESCE(i.resolves_via,'')
		  FROM items i
		 WHERE i.state = ? AND i.lifecycle_by = 'tillr-item/sync'
		   AND EXISTS (
		       SELECT 1 FROM events e
		        WHERE e.kind = 'item.update' AND e.object_id = i.item_id AND e.ts >= ?
		          AND json_extract(e.payload, '$.state') = i.state
		          AND json_extract(e.payload, '$.lifecycle_by') = i.lifecycle_by
		          AND NOT EXISTS (SELECT 1 FROM events o WHERE o.kind = ? AND o.object_id = i.item_id AND o.seq > e.seq))
		 ORDER BY i.item_id`, StateResolvedElsewhere, since, originreconcile.ObservedKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var synced []originreconcile.DocSynced
	for rows.Next() {
		var id, design, body, roadmap, via string
		if err := rows.Scan(&id, &design, &body, &roadmap, &via); err != nil {
			return nil, err
		}
		target, _ := strings.CutPrefix(via, "doc:")
		if target == via {
			target = ""
		}
		d := originreconcile.DocSynced{ItemID: id}
		for _, ref := range []string{design, body, roadmap, target} {
			doc, _, _ := strings.Cut(ref, "#")
			if doc != "" && filepath.IsLocal(doc) && !slices.Contains(d.DocPaths, doc) {
				d.DocPaths = append(d.DocPaths, doc)
			}
		}
		synced = append(synced, d)
	}
	return synced, rows.Err()
}

// Settle holds the run-start lock so that no run of the item starts between ending its
// records and signaling its live processes.
func (e originEffects) Settle(ctx context.Context, itemID string, observed []originreconcile.Observed) (settled bool, err error) {
	err = withRunStartLock(ctx, e.l.cfg.Store, func() error {
		var runs []string
		err := e.write(ctx, func(tx *store.Tx) error {
			runs = nil
			if err := refuseTerminalItem(tx.Reader(), itemID, "origin-reconcile"); err != nil {
				return err
			}
			var err error
			if runs, err = originItemRuns(tx.Reader(), itemID); err != nil {
				return err
			}
			at, cause := e.l.cfg.Now().UTC(), observed[0]
			if _, err := item.SetStateWithReceipt(ctx, tx, itemID, StateResolvedElsewhere, at, item.MoveReceipt{
				ResolvesVia: "commit:" + cause.CommitSHA,
				By:          originReconcileActor,
				Reason:      "external origin commit " + shortSHA(cause.CommitSHA) + ": " + cause.Subject,
			}); err != nil {
				return err
			}
			if err := endItemUnfinishedRunsInTx(ctx, tx, itemID, "", at); err != nil {
				return err
			}
			for _, o := range observed {
				if err := appendOriginEvent(tx, originreconcile.ObservedKind, o.CommitSHA, itemID, o, at); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		return e.stopRuns(runs)
	})
	var terminal *itemTerminalError
	if errors.As(err, &terminal) {
		return true, nil
	}
	if refused, ok := item.RejectionOf(err); ok {
		if refused.Rule == "landing-in-progress" {
			return false, nil
		}
		// The item model refuses this move, and will again: holding the cursor for it
		// would stop reconciliation for every other item.
		e.l.reportf("loop: external origin commit %s did not resolve %s: %v\n", shortSHA(observed[0].CommitSHA), itemID, err)
		return true, nil
	}
	return err == nil, err
}

// originItemRuns lists the item's runs that may still have a process.
func originItemRuns(r *store.Reader, itemID string) ([]string, error) {
	var ids []string
	for _, q := range []struct{ table, query string }{
		{"runs", `SELECT run_id FROM runs WHERE item_id = ? AND state = 'running'`},
		{"node_runs", `SELECT run_id FROM node_runs WHERE item_id = ? AND outcome = 'running' AND run_id != ''`},
		{"read_only_runs", `SELECT run_id FROM read_only_runs WHERE item_id = ? AND settled = 0`},
	} {
		found, err := originColumn(r, q.table, q.query, itemID)
		if err != nil {
			return nil, err
		}
		ids = append(ids, found...)
	}
	works, err := readPending(r)
	if err != nil {
		return nil, err
	}
	for _, work := range works {
		if work.Done || work.Decision.ItemID != itemID || work.Decision.RunRequest == nil {
			continue
		}
		for _, node := range parallelNodes(work.Decision) {
			ids = append(ids, node.RunRequest.RunID)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// stopRuns signals the live processes of runs whose item is already resolved. The item and
// its run records are committed by now, so a process that cannot be signaled is reported and
// left to end by itself; its result is settled unjudged.
func (e originEffects) stopRuns(runs []string) error {
	if len(runs) == 0 {
		return nil
	}
	report := func(id string, err error) {
		e.l.reportf("loop: could not stop run %s of an item an external commit resolved: %v\n", id, err)
	}
	here, err := e.l.currentLoopOwner()
	if err != nil {
		report(strings.Join(runs, ", "), err)
		return nil
	}
	for _, id := range runs {
		owners, err := liveRunFaces(e.l.cfg.Store, id, here)
		if err == nil && len(owners) == 0 {
			owners, err = e.l.liveRunWorkers(e.l.cfg.Store, id, here)
		}
		if err != nil {
			report(id, err)
			continue
		}
		for _, owner := range owners {
			if dead, err := ownerDead(&owner.LoopOwner, here); err != nil {
				report(id, err)
			} else if !dead {
				if err := syscall.Kill(owner.PID, syscall.SIGTERM); err != nil && !processGone(err) {
					report(id, err)
				}
			}
		}
	}
	return nil
}

func (e originEffects) Finish(ctx context.Context, move originreconcile.Move) error {
	return e.write(ctx, func(tx *store.Tx) error {
		at := e.l.cfg.Now().UTC()
		if move.Initialized != nil {
			if err := appendEffectOn(tx, originreconcile.CursorInitializedKind, "origin", move.Tip, move.Initialized, at); err != nil {
				return err
			}
		}
		if move.Rewritten != nil {
			if err := appendEffectOn(tx, originreconcile.CursorRewrittenKind, "origin", move.Tip, move.Rewritten, at); err != nil {
				return err
			}
		}
		if move.Truncated != nil {
			if err := appendEffectOn(tx, originreconcile.TruncatedKind, "origin", move.Tip, move.Truncated, at); err != nil {
				return err
			}
		}
		for _, o := range move.Observed {
			if err := appendOriginEvent(tx, originreconcile.ObservedKind, o.CommitSHA, o.ItemID, o, at); err != nil {
				return err
			}
		}
		for _, c := range move.Candidates {
			if err := appendOriginEvent(tx, originreconcile.CandidateKind, c.CommitSHA, c.ItemID, c, at); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO origin_reconcile_cursor (id, cursor_sha, updated_at) VALUES (1, ?, ?)
			ON CONFLICT(id) DO UPDATE SET cursor_sha = excluded.cursor_sha, updated_at = excluded.updated_at`, move.Tip, at.UnixMilli())
		return err
	})
}

// appendOriginEvent records one commit and item pair once per kind.
func appendOriginEvent(tx *store.Tx, kind, commit, itemID string, payload any, at time.Time) error {
	var recorded bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM events WHERE kind = ? AND object_id = ? AND json_extract(payload, '$.commit_sha') = ?)`,
		kind, itemID, commit).Scan(&recorded); err != nil || recorded {
		return err
	}
	return appendEffectOn(tx, kind, "item", itemID, payload, at)
}
