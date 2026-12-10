package drain

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"

	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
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
		_, err := item.SetStateWithReceipt(ctx, tx, itemID, StateResolvedElsewhere, l.cfg.Now().UTC(), item.MoveReceipt{
			ResolvesVia: via,
			Reason:      "pre-dispatch trunk preflight: " + reason,
			By:          Utility,
		})
		if rejection, ok := item.RejectionOf(err); ok && rejection.Rule == "already-landed" {
			_, err = item.SetState(ctx, tx, itemID, StateLanded, l.cfg.Now().UTC())
		}
		if err != nil {
			return err
		}
		return endItemUnfinishedRunsInTx(ctx, tx, itemID, runID, l.cfg.Now().UTC())
	})
}
