package drain

import (
	"context"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/fixerloop"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// abortFixerRebase reads the conflicted paths of a failed fixer rebase, then aborts it and
// puts the lane back on the fixer's head in the same step. A rebase that fails for any
// reason is aborted: the loop never leaves a lane mid-rebase.
func (l *Loop) abortFixerRebase(ctx context.Context, candidate Candidate, tip string, cause error) error {
	unmerged, _ := l.git(ctx, candidate.Worktree, "diff", "--name-only", "--diff-filter=U")
	reports := fixerloop.ConflictReports(unmerged)
	_, _ = l.git(ctx, candidate.Worktree, "rebase", "--abort")
	if candidate.HeadSHA != "" {
		if _, err := l.git(ctx, candidate.Worktree, "reset", "-q", "--hard", candidate.HeadSHA); err != nil {
			return Externalf("restoring fixer %s's lane after a failed rebase: %v (rebase: %v)", candidate.ItemID, err, cause)
		}
	}
	return &fixerRebaseConflict{ItemID: candidate.ItemID, Tip: tip, Reports: reports, Cause: cause}
}

// fixerRebaseConflicted answers a fixer whose pre-landing rebase conflicted. The first
// question is whether the fixer is still needed: when every check it names already passes
// on the trunk tip (the tip judgment redOnTip makes), another commit repaired the trunk, so
// the fixer is resolved elsewhere with a proof event, which releases its waiters, and the
// run settles as one whose item is terminal. Otherwise the conflict is a landing conflict
// like any other (conflictFix): it goes back to its producer with the paths, on the latest
// trunk, uncounted, and an identical repeat is the stop.
func (l *Loop) fixerRebaseConflicted(ctx context.Context, candidate Candidate, conflict *fixerRebaseConflict, result *LoopResult, timing *PassTiming) (string, bool, error) {
	l.reportf("loop: the fixer %s does not rebase onto %s (%s); the rebase is aborted\n",
		candidate.ItemID, shortSHA(conflict.Tip), strings.Join(conflictPaths(conflict.Reports), ", "))
	checks, err := l.fixerNamedChecks(ctx, candidate.ItemID)
	if err != nil {
		return "", false, err
	}
	if len(checks) > 0 {
		replay, ok := l.cfg.Steps.(ReplayStep)
		if !ok {
			replay = unknownReplay{}
		}
		// Proving a fixer is stale requires the whole check to pass on trunk tip,
		// never a case-only replay from an earlier run log.
		candidate.WholeCheckReplay = true
		red, _, known, err := l.redOnTip(ctx, replay, candidate, conflict.Tip, checks)
		if err != nil {
			return "", false, err
		}
		if known && len(red) == 0 {
			intermittent, err := l.isIntermittentFixer(ctx, candidate.ItemID)
			if err != nil {
				return "", false, err
			}
			if !intermittent {
				if err := l.resolveStaleFixer(ctx, candidate.ItemID, conflict.Tip, checks); err != nil {
					return "", false, err
				}
				return "", false, l.checkItemTerminal(ctx, candidate.ItemID, "fixer rebase")
			}
		}
	}
	return l.conflictFix(ctx, candidate, LandOutcome{Result: LandSquashConflict, ConflictPaths: conflict.Reports}, result, timing)
}

// unknownReplay is the replay a Steps without the capability answers with: it judges
// nothing, so only a recorded pass can show the tip green.
type unknownReplay struct{}

func (unknownReplay) Replay(context.Context, Candidate, string, []string) (ReplayOutcome, error) {
	return ReplayOutcome{}, nil
}

// fixerNamedChecks answers the checks a fixer's trunk-green criterion names.
func (l *Loop) fixerNamedChecks(ctx context.Context, fixer string) ([]string, error) {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var checks []string
	err = s.ReadTx(ctx, func(r *store.Reader) (e error) {
		checks, e = fixerloop.NamedChecks(r, fixer)
		return e
	})
	return checks, err
}

func (l *Loop) isIntermittentFixer(ctx context.Context, fixer string) (bool, error) {
	if l.cfg.Store == "" {
		return false, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	defer s.Close()
	var intermittent bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var e error
		intermittent, _, e = readIntermittentFixer(r, fixer)
		return e
	})
	return intermittent, err
}

// resolveStaleFixer moves a fixer whose named checks pass on tip to resolved-elsewhere and
// records the proof event the trunk acquittals are released by (repairedTrunkWaiter).
func (l *Loop) resolveStaleFixer(ctx context.Context, fixer, tip string, checks []string) error {
	return l.resolveFixerPassingOnTip(ctx, fixer, tip, checks, "every check the fixer names ("+strings.Join(checks, ", ")+") passes on the trunk tip "+tip+": another commit repaired the trunk, and the fixer's own change no longer rebases onto it")
}

// resolveFixerPassingOnTip is resolveStaleFixer with the reason the fixer ended stated by
// the caller.
func (l *Loop) resolveFixerPassingOnTip(ctx context.Context, fixer, tip string, checks []string, reason string) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		lifecycle, err := definition.ForReader(tx.Reader())
		if err != nil {
			return err
		}
		var state string
		if err := tx.QueryRow(`SELECT state FROM items WHERE item_id=?`, fixer).Scan(&state); err != nil {
			return err
		}
		if finishedState(lifecycle.Parsed, state) {
			return nil
		}
		if _, err := item.SetStateWithReceipt(ctx, tx, fixer, StateResolvedElsewhere, at, item.MoveReceipt{Reason: reason, By: Utility, ResolvesVia: "commit:" + tip}); err != nil {
			return err
		}
		return appendEffect(tx, FixerProvedKind, fixer, fixerProof{FixerItem: fixer, Green: tip, ProvedAt: at.Format("2006-01-02T15:04:05.000Z"), Checks: checks}, at)
	})
	_ = s.Close()
	if err == nil {
		if recErr := recordTrunkRepair(ctx, l.cfg.Root, tip, "trunk fixer "+fixer+" resolved at "+shortSHA(tip)); recErr != nil {
			l.reportf("loop: %s trunk repair at %s not recorded: %v\n", fixer, shortSHA(tip), recErr)
		}
		l.recordWatermarkProofAndDerive(ctx, tip, checks)
		l.reportf("loop: %s resolved: %s\n", fixer, reason)
	}
	return err
}
