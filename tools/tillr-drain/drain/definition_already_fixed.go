package drain

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/splitclosing"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkclaim"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

func (l *Loop) definitionObstacleBase(d Decision) (repo, baseSHA string) {
	if d.LaneID != "" && l.laneForkTarget(d.LaneID) != "" {
		baseSHA = l.laneBase(d.LaneID)
		if baseSHA == "" {
			baseSHA = d.NodeBaseSHA
		}
		return l.laneTarget(d.LaneID), baseSHA
	}
	baseSHA = d.NodeBaseSHA
	if baseSHA == "" && d.LaneID != "" {
		baseSHA = l.laneBase(d.LaneID)
	}
	return l.cfg.Root, baseSHA
}

// definitionAlreadyFixedCommit checks whether a definition obstacle's evidence
// claims the requested fix is already on the run's base and names a commit that
// is an ancestor of that base. When both the base commit and a strict ancestor
// commit are named, it prefers the strict ancestor.
func (l *Loop) definitionAlreadyFixedCommit(ctx context.Context, d Decision, obs Obstacle) (string, error) {
	if l.nonLanding {
		return "", nil
	}
	evidence := obs.Field("EVIDENCE")
	if !evidenceClaimsAlreadyFixed(evidence) {
		return "", nil
	}
	candidates := evidenceCommits(evidence)
	if len(candidates) == 0 {
		return "", nil
	}
	repo, baseSHA := l.definitionObstacleBase(d)
	if repo == "" || baseSHA == "" {
		return "", nil
	}
	resolvedBase, err := resolveCommit(ctx, repo, baseSHA)
	if err != nil || resolvedBase == "" {
		return "", err
	}
	fallback := ""
	for _, cand := range candidates {
		full, err := resolveCommit(ctx, repo, cand)
		if err != nil {
			return "", err
		}
		if full == "" {
			continue
		}
		ok, err := containsCommit(ctx, repo, full, resolvedBase)
		if err != nil {
			return "", err
		}
		if !ok {
			continue
		}
		if full != resolvedBase {
			return full, nil
		}
		if fallback == "" {
			fallback = full
		}
	}
	return fallback, nil
}

// closingCheckAlreadyOnTrunk never closes an item on a claim alone. It runs a
// read-only verify seat given the item's words, criteria, the named commit and the
// trunk tip, and resolves the item elsewhere only when the check passes every
// criterion, naming the verifier run in By and the commit in ResolvesVia. Unmet
// criteria come back as findings for the item's next worker brief.
func (l *Loop) closingCheckAlreadyOnTrunk(ctx context.Context, d Decision, obs Obstacle) (claimCheck, error) {
	commitSHA, err := l.definitionAlreadyFixedCommit(ctx, d, obs)
	if err != nil || commitSHA == "" {
		return claimCheck{}, err
	}
	pol := l.currentPolicy()
	if pol == nil || d.RunRequest == nil || len(pol.SeatList("verify")) == 0 {
		return claimCheck{}, nil
	}
	repo, baseSHA := l.definitionObstacleBase(d)
	head := baseSHA
	if repo == l.cfg.Root {
		if tip, err := l.revParse(ctx, repo, l.trunkRef()); err == nil && tip != "" {
			head = tip
		}
	}
	if head, err = resolveCommit(ctx, repo, head); err != nil || head == "" {
		return claimCheck{}, err
	}
	var words []byte
	if err := l.readStore(ctx, func(r *store.Reader) error {
		var err error
		words, err = item.RequestWords(r, d.ItemID)
		return err
	}); err != nil {
		return claimCheck{}, err
	}
	v, err := l.runAlreadyOnTrunkCheck(ctx, alreadyOnTrunkCheck{
		itemID:   d.ItemID,
		runID:    "claim-" + d.RunRequest.RunID,
		repo:     repo,
		head:     head,
		commits:  []string{commitSHA},
		words:    words,
		pool:     "already-on-trunk",
		replaces: d.RunRequest.RunID,
	})
	if err != nil {
		return claimCheck{}, err
	}
	if !v.Parsed {
		return claimCheck{}, nil
	}
	if !v.Outcome.Pass {
		return claimCheck{Unmet: v.Findings}, nil
	}
	if err := l.resolveVerifiedAlreadyOnTrunk(ctx, d, commitSHA, v.VerifyRunID); err != nil {
		return claimCheck{}, err
	}
	return claimCheck{Resolved: true}, nil
}

// alreadyOnTrunkCheck is one read-only verify closing check over a trunk tip.
type alreadyOnTrunkCheck struct {
	itemID string
	// runID names the verifier run: "claim-<worker run>" after a definition obstacle,
	// "preflight-<worker run>" before the first dispatch.
	runID string
	repo  string
	// head is the full trunk commit the verdict must evaluate.
	head    string
	commits []string
	// trigger says what raised the check; "" keeps the post-obstacle wording.
	trigger string
	// words are the item's words for the brief. Empty words add no section.
	words []byte
	// pool and replaces name the ad-hoc capacity request the verifier waits on.
	pool     string
	replaces string
}

// alreadyOnTrunkVerdict is one reading of a closing check. Parsed false means no usable
// verdict was read, so the check settled nothing and the caller decides what that means.
type alreadyOnTrunkVerdict struct {
	Parsed      bool
	Outcome     trunkclaim.Outcome
	Findings    string
	VerifyRunID string
}

// pausedError is the error a check returns when the loop is restarting or its context was
// cancelled, so the caller pauses instead of reading the check as unavailable.
func pausedError(ctx context.Context, err error) error {
	if errors.Is(err, errRestartPending) {
		return err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return nil
}

// stepErr is the error a failed runner step leaves: a pending restart or a cancelled context
// wins over the step's own error, so the caller pauses instead of reading the check as faulted.
func stepErr(ctx context.Context, err error) error {
	if paused := pausedError(ctx, err); paused != nil {
		return paused
	}
	return err
}

// runAlreadyOnTrunkCheck stages the brief, runs the verify seat against the trunk tip, and
// reads its verdict. It is the one runner for both closing checks. It writes nothing to the
// store and runs no Git write, so callers may hold it outside any store transaction. An
// unavailable or unusable verifier returns Parsed false with a nil error; only a restart, a
// cancelled context, or a staging failure returns an error.
func (l *Loop) runAlreadyOnTrunkCheck(ctx context.Context, c alreadyOnTrunkCheck) (alreadyOnTrunkVerdict, error) {
	pol := l.currentPolicy()
	if pol == nil {
		return alreadyOnTrunkVerdict{}, nil
	}
	backends := pol.SeatList("verify")
	if len(backends) == 0 {
		return alreadyOnTrunkVerdict{}, nil
	}
	if err := l.checkRestartAdmission(ctx, false); err != nil {
		if paused := pausedError(ctx, err); paused != nil {
			return alreadyOnTrunkVerdict{}, paused
		}
		return alreadyOnTrunkVerdict{}, nil
	}
	tree, err := l.revParse(ctx, c.repo, c.head+"^{tree}")
	if err != nil {
		return alreadyOnTrunkVerdict{}, stepErr(ctx, err)
	}
	_, laneDir, durableDir := splitclosing.Dirs(l.cfg.Root, l.cfg.LaneRoot, l.laneDirPath, c.runID)
	claim := trunkclaim.Claim{
		ItemID: c.itemID, RunID: c.runID, Target: c.repo, Head: c.head, Tree: tree,
		Output: filepath.Join(durableDir, evalOutputFile), Seats: seatLines(pol),
		Commits: c.commits, Trigger: c.trigger,
	}
	if err := l.readStore(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT criterion_id, text FROM item_criteria WHERE item_id=? ORDER BY `+itemmeta.CriterionOrderSQL("criterion_id"), c.itemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var cr trunkclaim.Criterion
			if err := rows.Scan(&cr.ID, &cr.Text); err != nil {
				return err
			}
			claim.Criteria = append(claim.Criteria, cr)
		}
		return rows.Err()
	}); err != nil {
		return alreadyOnTrunkVerdict{}, stepErr(ctx, err)
	}
	brief := trunkclaim.Brief(claim)
	if len(c.words) > 0 {
		brief += requestWordsSuffix(c.words)
	}
	if err := splitclosing.StageBriefFiles(l.cfg.Root, c.runID, laneDir, durableDir, brief, braceLiteralCount(brief)); err != nil {
		return alreadyOnTrunkVerdict{}, stepErr(ctx, err)
	}
	req := *pol.Request(c.itemID, splitclosing.LaneID(c.runID), c.runID, backends[0])
	req.Seat = "verify"
	pinRequestBriefToLane(&req, laneDir)
	release, err := l.waitAcquireAdHocCapSlot(ctx, c.runID, splitclosing.LaneID(c.runID), c.itemID, req.Backend, req.Seat, c.pool, c.replaces)
	if err != nil {
		return alreadyOnTrunkVerdict{}, stepErr(ctx, err)
	}
	defer release()
	rec, _, runErr := l.runRestartable(ctx, req)
	if runErr != nil {
		if paused := pausedError(ctx, runErr); paused != nil {
			return alreadyOnTrunkVerdict{}, paused
		}
	}
	if err := ctx.Err(); err != nil {
		return alreadyOnTrunkVerdict{}, err
	}
	if runErr != nil || (rec.ExitCode != nil && *rec.ExitCode != 0) {
		l.reportf("loop: %s closing check %s did not finish; it settles nothing\n", c.itemID, c.runID)
		return alreadyOnTrunkVerdict{}, nil
	}
	raw, err := os.ReadFile(claim.Output)
	if err != nil {
		l.reportf("loop: %s closing check %s wrote no verdict; it settles nothing\n", c.itemID, c.runID)
		return alreadyOnTrunkVerdict{}, nil
	}
	outcome, err := trunkclaim.Parse(raw, c.head, claim.Criteria)
	if err != nil {
		l.reportf("loop: %s closing check %s verdict unusable (%v); it settles nothing\n", c.itemID, c.runID, err)
		return alreadyOnTrunkVerdict{}, nil
	}
	v := alreadyOnTrunkVerdict{Parsed: true, Outcome: outcome, VerifyRunID: c.runID}
	if !outcome.Pass {
		short := make([]string, 0, len(c.commits))
		for _, sha := range c.commits {
			short = append(short, shortSHA(sha))
		}
		v.Findings = trunkclaim.Findings(outcome, c.runID, short)
	}
	return v, nil
}

func (l *Loop) resolveVerifiedAlreadyOnTrunk(ctx context.Context, d Decision, commitSHA, verifyRun string) error {
	workerRun := d.RunRequest.RunID
	reason := fmt.Sprintf("already fixed on base by commit %s (claimed by %s, verified by read-only run %s)", shortSHA(commitSHA), workerRun, verifyRun)
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), d.ItemID, "blocked-report"); err != nil {
			return err
		}
		_, err := item.SetStateWithReceipt(ctx, tx, d.ItemID, StateResolvedElsewhere, at, item.MoveReceipt{
			ResolvesVia: "commit:" + commitSHA,
			Reason:      reason,
			By:          "run:" + verifyRun,
		})
		if rejection, ok := item.RejectionOf(err); ok && rejection.Rule == "already-landed" {
			_, err = item.SetState(ctx, tx, d.ItemID, StateLanded, at)
		}
		if err != nil {
			return err
		}
		return endItemUnfinishedRunsInTx(ctx, tx, d.ItemID, workerRun, at)
	}); err != nil {
		return err
	}
	l.reportf("loop: %s resolved elsewhere via %s: %s\n", d.ItemID, shortSHA(commitSHA), reason)
	return nil
}

// resolveDefinitionAlreadyFixed handles a worker's definition obstacle that says the
// requested fix is already on the base. The claim alone closes nothing: it runs the
// closing check. A passing check resolves the item; unmet criteria leave it in the
// queue with the findings carried into its next worker brief. It answers true when
// the claim was settled either way, and false when the check could not run, so the
// obstacle takes its ordinary hold.
func (l *Loop) resolveDefinitionAlreadyFixed(ctx context.Context, d Decision, obs Obstacle) (bool, error) {
	res, err := l.closingCheckAlreadyOnTrunk(ctx, d, obs)
	if err != nil || (!res.Resolved && res.Unmet == "") {
		return false, err
	}
	if res.Resolved {
		return true, nil
	}
	c := item.Conflict{ConflictID: "conflict-" + d.RunRequest.RunID, ItemID: d.ItemID, RunID: d.RunRequest.RunID, Status: "answered", WaitingOn: "build", BlockedCriteria: []string{}}
	c.Text = strings.TrimSpace(obs.Field("EVIDENCE")) + "\n\n" + res.Unmet
	l.reportf("loop: %s already-on-trunk claim not upheld; back to its worker: %s\n", d.ItemID, res.Unmet)
	return true, l.saveBlockConflict(ctx, c)
}
