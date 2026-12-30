// Architecture and invariants: docs/reference/tillr-queue-persistence.md
package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/retiretaking"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// prepareCandidate adds loop-owned maintenance after the worker's fence check. Document
// retirement and mirror regeneration share one bound commit, so the gate and the lander
// see the same tree while recovery can still check the original worker's diff.
func (l *Loop) prepareCandidate(ctx context.Context, candidate Candidate, retireBlock bool) (Candidate, error) {
	if candidate.BaseRef != "" {
		// A patch-branch candidate was already exported to the delivery repository.
		// A new commit here would be undeliverable, and its docs are not trunk docs.
		l.reportf("loop: %s patch-branch candidate: trunk maintenance does not apply\n", candidate.ItemID)
		return candidate, nil
	}
	if candidate.WorkerHeadSHA != "" {
		return candidate, nil // recoverRetirement already validated the prepared tree.
	}
	head, err := l.git(ctx, candidate.Worktree, "rev-parse", "HEAD")
	if err != nil {
		return candidate, err
	}
	if strings.TrimSpace(head) != candidate.HeadSHA {
		return candidate, Externalf("candidate %s HEAD differs from its recorded head; refusing unbound maintenance", candidate.ItemID)
	}
	if retireBlock {
		tip, err := l.staleBaseTip(ctx, candidate)
		if err != nil {
			return candidate, err
		}
		if tip != "" {
			// Before mirror staging, because a merge needs a clean index.
			if candidate, err = l.takeInTrunkForRetirement(ctx, candidate, tip); err != nil {
				return candidate, err
			}
		}
	}
	mirrored, err := l.stagePackMirror(ctx, candidate)
	if err != nil {
		if ctx.Err() != nil {
			return candidate, ctx.Err()
		}
		if err := l.holdItemFault(ctx, candidate, ReasonPackSyncFailed, err.Error()); err != nil {
			return candidate, err
		}
		return candidate, errItemFaultHeld
	}
	var retired bool
	if retireBlock {
		retired, err = l.retireDocumentBlock(ctx, candidate)
		if err != nil {
			return candidate, err
		}
	}
	if !mirrored && !retired {
		return candidate, nil
	}
	kind, message := candidatePreparedKind, "chore: regenerate tillr pack mirror"
	if retired {
		// Only a real block retirement is evidence for retiredOriginal.
		kind, message = candidateRetirementKind, "chore: retire landed document block"
	}
	tree, err := l.git(ctx, candidate.Worktree, "write-tree")
	if err != nil {
		return candidate, err
	}
	candidate.WorkerHeadSHA = candidate.HeadSHA
	candidate.RetirementTreeSHA = strings.TrimSpace(tree)
	// Persist the tree before the ref-changing commit. Recovery validates HEAD's parent
	// and tree against this intent; an interruption before the commit fails explicitly,
	// rather than silently landing the old worker tree.
	//
	// The binding is always appended, never deduplicated as a judgment: a mirror-only
	// conflict repair already recorded an unbound drain.prepared-candidate for this run, and
	// a skipped append left that record newest, so a restart during the gate compared the
	// prepared HEAD with the pre-maintenance head and held the loop's own commit as a
	// mismatch. Re-entry cannot double it: a recorded binding returns early above.
	if err := l.recordCandidateBinding(ctx, kind, candidate); err != nil {
		return candidate, err
	}
	if _, err := l.git(ctx, candidate.Worktree, "commit", "-m", message); err != nil {
		return candidate, err
	}
	candidate, err = l.recoverRetirement(ctx, candidate)
	if err == nil {
		l.reportf("loop: prepared %s (pack mirror: %t, document retirement: %t) at %s\n", candidate.ItemID, mirrored, retired, candidate.HeadSHA)
	}
	return candidate, err
}

// recordCandidateBinding appends the run's prepared-candidate record unconditionally, so
// the newest candidate record a replacement loop folds names the prepared head's binding.
func (l *Loop) recordCandidateBinding(ctx context.Context, kind string, candidate Candidate) error {
	if l.cfg.Store == "" {
		return Usagef("the loop cannot append %s: it was given no store", kind)
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		return appendEffect(tx, kind, candidate.RunID, candidate, l.cfg.Now().UTC())
	})
}

func (l *Loop) retireDocumentBlock(ctx context.Context, candidate Candidate) (bool, error) {
	docs, err := item.ReadSyncDocuments(candidate.Worktree)
	if err != nil {
		return false, Externalf("reading candidate documents for retirement: %v", err)
	}
	type change struct {
		path, text string
		mode       os.FileMode
	}
	var changes []change
	found := false
	for _, doc := range docs {
		text, present := item.RetireItemBlock(string(doc.Content), candidate.ItemID)
		found = found || present
		if text == string(doc.Content) {
			continue
		}
		path := filepath.Join(candidate.Worktree, filepath.FromSlash(doc.Path))
		info, err := os.Lstat(path)
		if err != nil {
			return false, Externalf("reading retirement document %s: %v", doc.Path, err)
		}
		if !info.Mode().IsRegular() {
			return false, Externalf("retirement document %s is not a regular file", doc.Path)
		}
		changes = append(changes, change{path: doc.Path, text: text, mode: info.Mode().Perm()})
	}
	if !found {
		bodyRef, required, err := l.retirementBlockRef(ctx, candidate)
		if err != nil {
			return false, err
		}
		if required {
			c := item.Conflict{
				ConflictID:      "conflict-" + candidate.RunID,
				ItemID:          candidate.ItemID,
				RunID:           candidate.RunID,
				BodyRef:         bodyRef,
				Text:            fmt.Sprintf("Document block for %s (%s) was not found in candidate %s for retirement.", candidate.ItemID, bodyRef, shortSHA(candidate.HeadSHA)),
				Status:          "raised",
				WaitingOn:       "design",
				BlockedCriteria: []string{},
			}
			if err := l.saveBlockConflict(ctx, c); err != nil {
				return false, err
			}
			if err := l.holdItemFault(ctx, candidate, ReasonSettleFailed, c.Text); err != nil {
				return false, err
			}
			return false, errItemFaultHeld
		}
		if bodyRef != "" {
			l.reportf("loop: %s document block not found; continuing candidate\n", candidate.ItemID)
		}
	}
	if len(changes) == 0 {
		return false, nil
	}
	paths := []string{"add", "--"}
	for _, c := range changes {
		if err := os.WriteFile(filepath.Join(candidate.Worktree, filepath.FromSlash(c.path)), []byte(c.text), c.mode); err != nil {
			return false, Externalf("retiring document %s: %v", c.path, err)
		}
		paths = append(paths, c.path)
	}
	_, err = l.git(ctx, candidate.Worktree, paths...)
	return err == nil, err
}

// recoverRetirement accepts only the one maintenance commit whose parent and tree the
// durable intent binds. No missing or partial intent is read as permission to skip scope.
// A take-in recorded before any retirement is recognized by its parents instead.
func (l *Loop) recoverRetirement(ctx context.Context, candidate Candidate) (Candidate, error) {
	if candidate.PendingTakeIn() {
		return l.recoverTakeIn(ctx, candidate)
	}
	if candidate.WorkerHeadSHA == "" && candidate.RetirementTreeSHA == "" {
		return candidate, nil
	}
	if candidate.WorkerHeadSHA == "" || candidate.RetirementTreeSHA == "" || candidate.BaseRef != "" {
		return candidate, Externalf("candidate %s has an incomplete or inapplicable retirement binding", candidate.ItemID)
	}
	head, err := l.git(ctx, candidate.Worktree, "rev-parse", "HEAD")
	if err != nil {
		return candidate, err
	}
	head = strings.TrimSpace(head)
	if head == candidate.WorkerHeadSHA {
		return candidate, Externalf("candidate %s retirement intent has no completed commit; worker tree must not land", candidate.ItemID)
	}
	parent, err := l.git(ctx, candidate.Worktree, "rev-parse", head+"^1")
	if err != nil {
		return candidate, err
	}
	tree, err := l.git(ctx, candidate.Worktree, "rev-parse", head+"^{tree}")
	if err != nil {
		return candidate, err
	}
	parents, err := l.git(ctx, candidate.Worktree, "rev-list", "--parents", "-n", "1", head)
	if err != nil {
		return candidate, err
	}
	if strings.TrimSpace(parent) != candidate.WorkerHeadSHA || strings.TrimSpace(tree) != candidate.RetirementTreeSHA || len(strings.Fields(parents)) != 2 {
		return candidate, Externalf("candidate %s retirement HEAD does not match the recorded worker parent and maintenance tree", candidate.ItemID)
	}
	candidate.HeadSHA = head
	return candidate, nil
}

// retiredOriginal answers whether the loop recorded a completed retirement binding for
// runID: its newest drain.retirement names both the worker head and the maintenance tree.
// Only that record excuses a conflict-fix run's block removal, so a run the loop never
// retired is judged exactly as before.
func (l *Loop) retiredOriginal(ctx context.Context, runID string) (bool, error) {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	defer s.Close()
	var raw []byte
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`, candidateRetirementKind, runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(&raw); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil || raw == nil {
		return false, err
	}
	var c Candidate
	if err := json.Unmarshal(raw, &c); err != nil {
		return false, err
	}
	return c.WorkerHeadSHA != "" && c.RetirementTreeSHA != "", nil
}

type retireTakeAdapter struct{ loop *Loop }

func (a retireTakeAdapter) staleBaseOps() retiretaking.StaleBaseOps {
	return retiretaking.StaleBaseOps{
		BlockRef:        a.loop.retirementBlockRef,
		BlockAtCommit:   a.loop.blockAtCommit,
		RevParseTrunk:   a.revParseTrunk,
		IsTrunkAncestor: a.isTrunkAncestor,
		IsLaneAncestor:  a.isLaneAncestor,
		UsesTrunkSquash: candidateUsesTrunkSquash,
	}
}

func (a retireTakeAdapter) revParseTrunk(ctx context.Context) (string, error) {
	return a.loop.revParse(ctx, a.loop.cfg.Root, a.loop.trunkRef())
}

func (a retireTakeAdapter) isTrunkAncestor(ctx context.Context, from, to string) bool {
	return a.loop.isCommitAncestor(ctx, a.loop.cfg.Root, from, to)
}

func (a retireTakeAdapter) isLaneAncestor(ctx context.Context, candidate Candidate, from, to string) bool {
	return a.loop.isCommitAncestor(ctx, candidate.Worktree, from, to)
}

func (a retireTakeAdapter) takeInOps() retiretaking.TakeInOps {
	return retiretaking.TakeInOps{
		Restore:        a.restore,
		RecordBinding:  a.recordBinding,
		WithLaneLock:   a.withLaneLock,
		Recover:        a.loop.recoverTakeIn,
		RecordMirrored: a.loop.recordMirrorRebasedCandidate,
		Report:         a.loop.reportf,
	}
}

func (a retireTakeAdapter) withLaneLock(ctx context.Context, c Candidate, fn func() error) error {
	return a.loop.withLaneIndexLock(ctx, c, fn)
}

func (a retireTakeAdapter) restore(ctx context.Context, candidate Candidate, head string) error {
	return a.loop.restoreCandidateLane(ctx, candidate, head)
}

func (a retireTakeAdapter) recordBinding(ctx context.Context, candidate Candidate) error {
	return a.loop.recordCandidateBinding(ctx, candidatePreparedKind, candidate)
}

func (l *Loop) takeInParents(ctx context.Context, worktree, head string) ([]string, error) {
	line, err := l.git(ctx, worktree, "rev-list", "--parents", "-n", "1", head)
	return strings.Fields(line), err
}

func (l *Loop) recoverTakeInLoop(ctx context.Context, candidate Candidate) (Candidate, error) {
	head, err := l.revParse(ctx, candidate.Worktree, "HEAD")
	if err != nil {
		return candidate, err
	}
	parents, err := l.takeInParents(ctx, candidate.Worktree, head)
	if err != nil {
		return candidate, err
	}
	return retiretaking.Recover(candidate, head, parents)
}
