package drain

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// landRemoteSync publishes one gated conflict resolution and the linear suffix
// on top of it.
func (l *Loop) landRemoteSync(ctx context.Context, c Candidate, result *LoopResult) (string, bool, error) {
	root := l.cfg.Root
	release, err := l.lockTrunkHistory(ctx)
	if err != nil {
		return "", false, err
	}
	defer release()
	if _, err := l.recoverRemoteSyncReplayLocked(ctx); err != nil {
		return "", false, err
	}
	refuse := func(detail string) (string, bool, error) {
		release()
		c.RefusalDetail = detail
		return "", false, l.refuse(ctx, c, result, RefusalLand)
	}
	if err := l.checkItemTerminal(ctx, c.ItemID, "land"); err != nil {
		return "", false, err
	}
	st, ok, err := l.readRemoteSyncState(ctx, c.ItemID)
	if err != nil {
		return "", false, err
	}
	pin := remoteSyncPinRef(c.ItemID)
	if !ok || st.BaseSHA == "" || optionalCommit(ctx, root, pin) != st.BaseSHA {
		return "", false, Externalf("remote-sync item %s has no pinned stage", c.ItemID)
	}
	// This also requires the candidate base and the head's parent to be st.BaseSHA.
	if msg, err := l.checkRemoteSyncTree(ctx, c); err != nil {
		return "", false, err
	} else if msg != "" {
		return refuse(msg)
	}
	tree, err := l.revParse(ctx, root, c.HeadSHA+"^{tree}")
	if err != nil {
		return "", false, err
	}
	raw, err := os.ReadFile(filepath.Join(RunDir(root, c.RunID), GateVerdictRecord))
	if err != nil {
		return "", false, fmt.Errorf("reading remote-sync gate verdict: %w", err)
	}
	verdict, err := land.DecodeVerdict(raw)
	if err != nil {
		return "", false, err
	}
	verdictOK := verdict.Result == land.VerdictPassInherited || classifyCheckFromContext(ctx, checkresult.Observation{
		Commit: c.HeadSHA,
		Source: checkresult.ResultWord,
		Word:   verdict.Result,
	}).Outcome == checkresult.Pass
	if c.BaseSHA != st.BaseSHA || verdict.BaseSHA != st.BaseSHA || verdict.TreeSHA != tree || !verdictOK {
		return refuse("remote-sync needs a passing gate verdict bound to the staged base and candidate tree")
	}
	trunkRef := l.trunkRef()
	before, err := l.revParse(ctx, root, "refs/heads/"+trunkRef)
	if err != nil {
		return "", false, err
	}
	if already, err := trunkAncestor(ctx, root, st.RemoteTip, before); err != nil {
		return "", false, err
	} else if already {
		return refuse("remote-sync remote tip is already on " + trunkRef)
	}
	if present, err := trunkAncestor(ctx, root, st.ConflictCommit, before); err != nil {
		return "", false, err
	} else if !present {
		return refuse("remote-sync conflicting commit is no longer on " + trunkRef)
	}
	trunk, err := land.OpenTrunk(root)
	if err != nil {
		return "", false, err
	}
	trunk.SetContext(ctx)
	trunk.Env = l.cfg.ChildEnv
	at := l.cfg.Now()
	prefix, err := l.stampRemoteSyncPrefix(ctx, trunk, st, at)
	if err != nil {
		return "", false, fmt.Errorf("stamping staged remote-sync prefix: %w", err)
	}
	// The prefix may have new commit IDs, but its base tree is unchanged.
	// Keep the original stage for the verdict, receipt, and pin operations.
	repair, err := trunk.StampRepair(prefix.BaseSHA, c.HeadSHA, tree, at)
	if err != nil {
		return "", false, fmt.Errorf("stamping remote-sync repair: %w", err)
	}
	known, next, err := replayRemoteSyncSuffix(ctx, trunk, root, prefix, repair, before)
	if err != nil {
		return "", false, err
	}
	if next != nil {
		_, next.CommitMessage, next.LandingSummary = l.collectRemoteSyncContext(ctx, "", "", next.ConflictCommit)
		conflict, err := l.fileOrUpdateRemoteSyncItemLocked(ctx, *next, st.BaseSHA)
		if err != nil {
			return "", false, err
		}
		release()
		l.recordPush(ctx, l.postLandingSettings().Push.What, before, conflict)
		return refuse(fmt.Sprintf("later commit %s conflicted on %s; %s advanced to base %s",
			shortSHA(next.ConflictCommit), strings.Join(next.ConflictPaths, ", "), st.ItemID, shortSHA(next.BaseSHA)))
	}
	dirty := func(detail string) (string, bool, error) {
		release()
		l.recordPush(ctx, l.postLandingSettings().Push.What, before, &pushStateError{
			Kind: pushKindWorktreeDirty, RemoteTip: st.RemoteTip, ResetTarget: known.Tip, Escalated: "operator",
			Detail: detail + "\nmover: operator; commit, stash, or restore clashing paths in the " + trunkRef + " checkout",
		})
		return "", false, l.holdDirty(ctx, c, nil)
	}
	// Establish the exact old tip before moving it so ordinary observation
	// cannot miss the replay, or absorb it without the repair's green override.
	if h, err := l.observeTrunkLocked(ctx, before, nil); err != nil {
		return "", false, err
	} else if h.Lost != "" || h.Observed != before {
		return "", false, Externalf("cannot replay from %s while %s has unresolved history", shortSHA(before), trunkRef)
	}
	known.GreenOverride, err = remoteSyncGreen(ctx, root, st, known.Pairs)
	if err != nil {
		return "", false, err
	}
	if behind, err := trunkAncestor(ctx, root, known.GreenOverride, prefix.BaseSHA); err != nil {
		return "", false, err
	} else if !behind {
		return "", false, Externalf("remote-sync replay cannot hold green behind the repair")
	}
	if err := l.checkItemTerminal(ctx, c.ItemID, "land"); err != nil {
		return "", false, err
	}
	if got, err := l.revParse(ctx, root, "refs/heads/"+trunkRef); err != nil || got != before {
		return "", false, Externalf("%s moved while preparing the remote-sync replay", trunkRef)
	}
	intent := &remoteSyncReplay{Candidate: c, Rewrite: *known, Tree: tree, Verdict: verdict, Stage: st}
	if err := l.writeRemoteSyncReplay(ctx, intent); err != nil {
		return "", false, err
	}
	if onTrunk(ctx, root, trunkRef) {
		if _, err := rawGit(ctx, root, nil, "reset", "--keep", "-q", known.Tip); err != nil {
			return dirty(fmt.Sprintf("remote-sync-worktree-dirty: the main checkout refused the replay reset: %v", err))
		}
	} else {
		wt, err := trunk.WorktreeFor("refs/heads/" + trunkRef)
		if err != nil {
			return "", false, err
		}
		if wt != "" {
			return dirty(fmt.Sprintf("remote-sync-worktree-dirty: %s is checked out at %s", trunkRef, wt))
		}
		if _, err := rawGit(ctx, root, nil, "update-ref", "refs/heads/"+trunkRef, known.Tip, before); err != nil {
			return "", false, Externalf("advancing %s: %v", trunkRef, err)
		}
	}
	if err := l.finishRemoteSyncReplayLocked(ctx, intent); err != nil {
		return "", false, err
	}
	release()
	l.afterRemoteSyncReplay(ctx, intent, result)
	return known.Tip, true, nil
}

func (l *Loop) finishRemoteSyncReplayLocked(ctx context.Context, intent *remoteSyncReplay) error {
	root := l.cfg.Root
	c, known, tree, verdict := intent.Candidate, &intent.Rewrite, intent.Tree, intent.Verdict
	registerRewriteStore(root, l.cfg.Store)
	if h, err := l.observeTrunkLocked(ctx, "", known); err != nil {
		return fmt.Errorf("recording remote-sync rewrite: %w", err)
	} else if h.Lost != "" {
		return Externalf("%s changed before the remote-sync replay was recorded", l.trunkRef())
	}
	// This mapping is also durable across recovery and names the actual repair,
	// not the worker head or the tip after replaying later commits.
	repair := known.Pairs[intent.Stage.ConflictCommit]
	if err := l.recordRemoteSyncLanding(ctx, c, known.Lost, known.Tip, repair, tree, verdict); err != nil {
		return fmt.Errorf("recording remote-sync landing: %w", err)
	}
	if err := l.completeRemoteSyncReplayItem(ctx, c, repair); err != nil {
		return err
	}
	// The pin was written from the stage, so the stage names the value to delete.
	if _, err := rawGit(ctx, root, nil, "update-ref", "-d", remoteSyncPinRef(c.ItemID), intent.Stage.BaseSHA); err != nil {
		return err
	}
	return l.writeRemoteSyncReplay(ctx, nil)
}

func (l *Loop) completeRemoteSyncReplayItem(ctx context.Context, c Candidate, repair string) error {
	if err := l.checkItemTerminal(ctx, c.ItemID, "settle-remote-sync"); err != nil {
		if terminal := asItemTerminal(err); terminal != nil && terminal.State == StateLanded {
			return l.endItemUnfinishedRuns(ctx, c.ItemID, c.RunID)
		}
		return err
	}
	if c.Judge != nil {
		receipt := *c.Judge
		receipt.Options.Landed = repair
		c.Judge = &receipt
		if err := appendJudgment(ctx, l.cfg.Store, judgeLandedKind, "run", c.RunID, c, l.cfg.Now()); err != nil {
			return err
		}
	} else if l.cfg.Steps == nil {
		return l.completeRemoteSyncWithoutSteps(ctx, c)
	}
	return l.completeItem(ctx, c)
}

func (l *Loop) afterRemoteSyncReplay(ctx context.Context, replay *remoteSyncReplay, result *LoopResult) {
	if replay != nil && replay.Rewrite.Tip != "" {
		l.checkActiveGatesOnTrunkMove(ctx, replay.Rewrite.Tip)
	}
	l.publishRemoteSyncReplay(ctx, replay.Candidate.ItemID, replay.publication())
	l.mu.Lock()
	result.Landed++
	l.mu.Unlock()
	if err := l.bumpLandings(ctx); err != nil {
		l.reportf("loop: landed %s but could not record the landing count: %v\n", replay.Candidate.ItemID, err)
	}
}

// stampRemoteSyncPrefix normalizes only the unpublished replay above RemoteTip.
// Older stages saved raw worker heads and used ambient committers on clean
// steps. Earlier stage events identify repairs without judging author metadata
// on the original commits or rerunning an already-gated merge.
func (l *Loop) stampRemoteSyncPrefix(ctx context.Context, trunk *land.Trunk, st remoteSyncState, at time.Time) (remoteSyncState, error) {
	repairs := map[string]bool{}
	if st.FirstConflictParent != "" {
		s, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return st, err
		}
		defer s.Close()
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT json_extract(payload,'$.conflict_commit') FROM events WHERE kind=? AND object_id=?`, remoteSyncStagedKind, st.ItemID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var old string
				if err := rows.Scan(&old); err != nil {
					return err
				}
				repairs[old] = true
			}
			return rows.Err()
		}); err != nil {
			return st, err
		}
	}
	identity, err := trunk.LandingIdentity()
	if err != nil {
		return st, err
	}
	root := l.cfg.Root
	oldParent, parent := st.RemoteTip, st.RemoteTip
	pairs := make(map[string]string, len(st.ReplayedPairs))
	for _, old := range st.ReplayedOrder {
		saved := st.ReplayedPairs[old]
		if saved == oldParent {
			// An empty clean replay points at the preceding commit.
			pairs[old] = parent
			continue
		}
		meta, err := rawGit(ctx, root, nil, "show", "-s", "--format=%P%x00%T%x00%an%x00%ae%x00%cn%x00%ce", saved)
		if err != nil {
			return st, err
		}
		fields := strings.Split(strings.TrimSuffix(meta, "\n"), "\x00")
		if len(fields) != 6 || fields[0] != oldParent {
			return st, Externalf("staged remote-sync commit %s does not follow %s", shortSHA(saved), shortSHA(oldParent))
		}
		isRepair := repairs[old]
		committerMatches := fields[4] == identity.Name && fields[5] == identity.Email
		authorMatches := fields[2] == identity.Name && fields[3] == identity.Email
		if parent == oldParent && committerMatches && (!isRepair || authorMatches) {
			parent = saved
		} else if isRepair {
			parent, err = trunk.StampRepair(parent, saved, fields[1], at)
		} else {
			parent, err = commitReplay(ctx, trunk, root, fields[1], parent, saved)
		}
		if err != nil {
			return st, err
		}
		oldParent, pairs[old] = saved, parent
	}
	if oldParent != st.BaseSHA || len(pairs) != len(st.ReplayedPairs) {
		return st, Externalf("staged remote-sync mappings do not describe the prefix ending at %s", shortSHA(st.BaseSHA))
	}
	st.BaseSHA, st.ReplayedPairs = parent, pairs
	return st, nil
}

func (l *Loop) publishRemoteSyncReplay(ctx context.Context, itemID string, res healResult) {
	p := l.postLandingSettings().Push
	switch p.What {
	case settings.PushTip, settings.PushAfterLand:
		l.rollAfterRemoteSync(ctx, res)
		l.submitTipPush(ctx, p, res.NewTip)
	case settings.PushAfterPostGate:
		l.maybeRollAfterRemoteSync(ctx, res)
		l.recordPush(ctx, settings.PushAfterPostGate, res.NewTip, &pushStateError{
			Kind: pushKindProving, RemoteTip: res.RemoteTip, RebasedTip: res.NewTip,
			Detail: fmt.Sprintf("rebased %d local commit(s) onto remote %s via %s; %s", res.Replayed, shortSHA(res.RemoteTip), itemID, awaitingRebasedProof(res.NewTip)),
		})
	}
}

func (l *Loop) recordRemoteSyncLanding(ctx context.Context, c Candidate, before, after, repair, tree string, verdict land.Verdict) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := land.RecordReplayLanding(ctx, tx, c.ItemID, c.RunID, before, after, c.HeadSHA, repair, c.BaseSHA, tree, verdict, l.cfg.Now())
		return err
	})
}
