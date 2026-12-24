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
	if pol == nil || d.RunRequest == nil {
		return claimCheck{}, nil
	}
	backends := pol.SeatList("verify")
	if len(backends) == 0 {
		return claimCheck{}, nil
	}
	if l.checkRestartAdmission(ctx, false) != nil {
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
	tree, err := l.revParse(ctx, repo, head+"^{tree}")
	if err != nil {
		return claimCheck{}, err
	}
	runID := "claim-" + d.RunRequest.RunID
	_, laneDir, durableDir := splitclosing.Dirs(l.cfg.Root, l.cfg.LaneRoot, l.laneDirPath, runID)
	claim := trunkclaim.Claim{
		ItemID: d.ItemID, RunID: runID, Target: repo, Head: head, Tree: tree,
		Output: filepath.Join(durableDir, evalOutputFile), Seats: seatLines(pol),
		Commits: []string{commitSHA},
	}
	var words []byte
	if err := l.readStore(ctx, func(r *store.Reader) error {
		var err error
		if words, err = item.RequestWords(r, d.ItemID); err != nil {
			return err
		}
		rows, err := r.Query(`SELECT criterion_id, text FROM item_criteria WHERE item_id=? ORDER BY `+itemmeta.CriterionOrderSQL("criterion_id"), d.ItemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c trunkclaim.Criterion
			if err := rows.Scan(&c.ID, &c.Text); err != nil {
				return err
			}
			claim.Criteria = append(claim.Criteria, c)
		}
		return rows.Err()
	}); err != nil {
		return claimCheck{}, err
	}
	brief := trunkclaim.Brief(claim)
	if len(words) > 0 {
		brief += requestWordsSuffix(words)
	}
	if err := splitclosing.StageBriefFiles(l.cfg.Root, runID, laneDir, durableDir, brief, braceLiteralCount(brief)); err != nil {
		return claimCheck{}, err
	}
	req := *pol.Request(d.ItemID, splitclosing.LaneID(runID), runID, backends[0])
	req.Seat = "verify"
	pinRequestBriefToLane(&req, laneDir)
	release, err := l.waitAcquireAdHocCapSlot(ctx, runID, splitclosing.LaneID(runID), d.ItemID, req.Backend, req.Seat, "already-on-trunk", d.RunRequest.RunID)
	if err != nil {
		return claimCheck{}, err
	}
	defer release()
	rec, _, runErr := l.runRestartable(ctx, req)
	if errors.Is(runErr, errRestartPending) {
		return claimCheck{}, runErr
	}
	if runErr != nil || (rec.ExitCode != nil && *rec.ExitCode != 0) {
		l.reportf("loop: %s already-on-trunk check %s did not finish; the claim settles nothing\n", d.ItemID, runID)
		return claimCheck{}, nil
	}
	raw, err := os.ReadFile(claim.Output)
	if err != nil {
		l.reportf("loop: %s already-on-trunk check %s wrote no verdict; the claim settles nothing\n", d.ItemID, runID)
		return claimCheck{}, nil
	}
	outcome, err := trunkclaim.Parse(raw, head, claim.Criteria)
	if err != nil {
		l.reportf("loop: %s already-on-trunk check %s verdict unusable (%v); the claim settles nothing\n", d.ItemID, runID, err)
		return claimCheck{}, nil
	}
	if !outcome.Pass {
		return claimCheck{Unmet: trunkclaim.Findings(outcome, runID, []string{shortSHA(commitSHA)})}, nil
	}
	if err := l.resolveVerifiedAlreadyOnTrunk(ctx, d, commitSHA, runID); err != nil {
		return claimCheck{}, err
	}
	return claimCheck{Resolved: true}, nil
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
