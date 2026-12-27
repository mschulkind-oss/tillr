package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkproof"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

var closedFixCommitRe = regexp.MustCompile(`\b[0-9a-fA-F]{7,40}\b`)

// releasableItemWait returns the next state for a fulfilled named item wait.
// A disjoint release is not evidence that the repair landed or trunk went green.
func (l *Loop) releasableItemWait(ctx context.Context, r *store.Reader, id string, work *pendingWork) (state string, disjoint bool, err error) {
	if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, id).Scan(&state); err != nil {
		return "", false, err
	}
	if state != StateBlocked {
		return "", false, nil
	}
	waiting, underlying, err := item.ReadWaitingOn(r, id)
	if err != nil || waiting == nil {
		return "", false, err
	}
	fixer, ok := strings.CutPrefix(waiting.Waiter, "item:")
	if !ok || fixer == "" {
		return "", false, nil
	}
	declared, err := definition.ForReader(r)
	if err != nil {
		return "", false, err
	}
	effectiveFixer, err := resolveBlockerReplacement(r, declared.Parsed, fixer)
	if err != nil {
		return "", false, err
	}
	trunk := IsTrunkFixer(fixer)
	// A tooling obstacle's wait is released by the same rule: its defect item landed in
	// the base staging will select (defect.go).
	defect := IsDefectItem(fixer) && strings.HasPrefix(waiting.Reason, RefusalToolingDefect+":")
	if !trunk && !defect {
		// Release when the holding item (or its replacement via a replaces link) landed,
		// or when it closed with a reason naming the landed commit or item that fixed the
		// fault. Otherwise a closed blocker leaves the candidate held for the operator
		// retry command rather than faulting SetState.
		blocker, err := item.LandedBlocker(r, &item.WaitingOn{Waiter: "item:" + effectiveFixer})
		if err != nil {
			return "", false, err
		}
		if blocker == "" {
			_, ok, err := l.closedBlockerLandedFix(ctx, r, effectiveFixer)
			if err != nil {
				return "", false, err
			}
			if !ok {
				return "", false, nil
			}
		}
		if underlying == "not-started" {
			return underlying, false, nil // Restore a draft without admitting it to dispatch.
		}
		return StateInQueue, false, nil
	}
	if trunk && (underlying == StateInQueue || underlying == "not-started") && strings.HasPrefix(waiting.Reason, RefusalTrunkAlreadyRed+":") {
		disjoint, err := l.disjointTrunkWait(ctx, r, id, effectiveFixer, waiting.Reason, work)
		if err != nil {
			return "", false, err
		}
		if disjoint {
			return underlying, true, nil
		}
	}
	state, err = l.repairedTrunkWaiter(ctx, r, id, effectiveFixer, underlying, defect)
	return state, false, err
}

// disjointTrunkWait rechecks the old hold without treating a scope mismatch as proof of repair.
func (l *Loop) disjointTrunkWait(ctx context.Context, r *store.Reader, id, fixerID, reason string, work *pendingWork) (bool, error) {
	var paths []string
	fence := false
	if _, recorded, ok := strings.Cut(reason, "; paths: "); ok {
		list, ok := strings.CutSuffix(recorded, ")")
		if !ok {
			return false, nil
		}
		paths = strings.Split(list, ", ")
	} else {
		if work != nil && !work.Done && work.Candidate != nil {
			c := work.Candidate
			paths = c.CandidateChangedPaths
			if len(paths) == 0 && c.BaseSHA != "" && c.HeadSHA != "" && c.Worktree != "" {
				if raw, err := l.git(ctx, c.Worktree, "diff", "--name-only", "--no-renames", "-z", c.BaseSHA, c.HeadSHA, "--"); err == nil && raw != "" {
					paths = strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00")
				}
			}
		}
		if len(paths) == 0 {
			var raw string
			if err := r.QueryRow(`SELECT COALESCE(allowed_paths, '[]') FROM items WHERE item_id=?`, id).Scan(&raw); err != nil {
				return false, err
			}
			if json.Unmarshal([]byte(raw), &paths) != nil {
				return false, nil
			}
			fence = true
		}
	}
	if len(paths) == 0 {
		return false, nil
	}
	for _, path := range paths {
		if strings.TrimSpace(path) == "" || !filepath.IsLocal(path) || filepath.Clean(path) == "." ||
			(fence && strings.ContainsAny(path, "*?[]")) {
			return false, nil
		}
	}

	var criterion string
	err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='trunk-green'`, fixerID).Scan(&criterion)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	checks := fixer.FixerChecks(criterion)
	if len(checks) == 0 {
		return false, nil
	}
	redSHA := TrunkFixerSHA(fixerID)
	reads := make(map[string][]string, len(checks))
	for _, check := range checks {
		data, err := gather(ctx, gitKey("trunk-wait-reads", l.cfg.Root, []string{redSHA, check}), func(ctx context.Context) (string, error) {
			scope, _ := fixer.ReadCheckReadsAtCommit(ctx, l.cfg.Root, redSHA, check)
			encoded, err := json.Marshal(scope)
			return string(encoded), err
		})
		if err != nil {
			return false, err
		}
		var scope []string
		if err := json.Unmarshal([]byte(data), &scope); err != nil {
			return false, err
		}
		if len(scope) == 0 {
			scope = goTestSelectorReads(check)
		}
		if len(scope) > 0 {
			reads[check] = scope
		}
		if fence {
			// Allowed paths are prefixes, so a fence containing a red scope is not disjoint.
			for _, read := range scope {
				if readsCoverPath(paths, read) {
					return false, nil
				}
			}
		}
	}
	return len(intersectingRedPaths(checks, reads, paths)) == 0, nil
}

func resolveBlockerReplacement(r *store.Reader, def definition.Definition, blockerID string) (string, error) {
	replaces, err := readReplacesMap(r)
	if err != nil || len(replaces) == 0 {
		return blockerID, err
	}
	var hasFindingCol bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'finding')`).Scan(&hasFindingCol); err != nil {
		return blockerID, err
	}
	cur := blockerID
	visited := map[string]bool{cur: true}
	for {
		var state string
		var hasFinding bool
		query := `SELECT state, 0 FROM items WHERE item_id=?`
		if hasFindingCol {
			query = `SELECT state, COALESCE(finding, '') != '' FROM items WHERE item_id=?`
		}
		err := r.QueryRow(query, cur).Scan(&state, &hasFinding)
		if errors.Is(err, sql.ErrNoRows) {
			return cur, nil
		}
		if err != nil {
			return blockerID, err
		}
		if !closedState(def, state) || edgeSatisfied(def, item.EdgeKindBlockedBy, state, hasFinding) {
			return cur, nil
		}
		next, ok := replaces[cur]
		if !ok || next == "" || visited[next] {
			return cur, nil
		}
		visited[next] = true
		cur = next
	}
}

func (l *Loop) repairedTrunkWaiter(ctx context.Context, r *store.Reader, id, fixer, underlying string, defect bool) (string, error) {
	if underlying != StateInQueue && underlying != "not-started" {
		return "", nil
	}
	var state string
	err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, fixer).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	declared, err := definition.ForReader(r)
	if err != nil {
		return "", err
	}
	if closedState(declared.Parsed, state) {
		// Closing a fixer or defect item is the operator's ruling that it no longer stands
		// in the way (including when its fix was landed by hand): release every item held
		// behind it on the next pass without an operator retry.
		return underlying, nil
	}
	if defect {
		// A tooling defect is an obstacle record, not a repair fixer. Its landed state
		// means the named defect has been acquired into the base staging and must
		// release every wait behind it immediately; it needs no landed-fixer proof.
		if state == StateLanded || finishedState(declared.Parsed, state) {
			return underlying, nil
		}
		return "", nil
	}
	if !defect && state != StateLanded && (finishedState(declared.Parsed, state) || state == "done") {
		// Any terminal/satisfied non-landing fixer state (resolved-elsewhere, done, closed)
		// unblocks items waiting on item:fixer-main-* so waiters are never orphaned when a
		// fixer is resolved without landing or without a separate fixer-proved event.
		return underlying, nil
	}
	selectedBase, err := provedLaneBase(ctx, l.cfg.Root, l.gatePolicy.LaneBase)
	if err != nil {
		return "", err
	}
	if selectedBase == "" && l.cfg.Root != "" {
		selectedBase, err = l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil {
			return "", err
		}
	}
	if selectedBase == "" {
		return "", nil
	}
	if state != StateLanded {
		if quarantined, err := l.fixerQuarantinedAtTip(ctx, r, fixer); err != nil {
			return "", err
		} else if quarantined {
			return underlying, nil
		}
		// If trunk has gone green (refs/tillr/green caught up to trunk tip or strictly
		// passed the fixer's red commit), unblock waiters even if the fixer is still open.
		if !defect {
			if trunkGreen, err := l.trunkGreenForFixer(ctx, fixer); err != nil {
				return "", err
			} else if trunkGreen {
				return underlying, nil
			}
		}
		// A live fixer kept open after a rerun passed its checks repaired nothing itself
		// yet: the proof of its checks is the repair evidence, recorded by
		// resolveProvedFixers. Release once the selected base contains the proved commit,
		// so the fresh run starts from a green tree. An open fixer whose checks no proof
		// has passed after its last red observation releases nothing.
		proved, err := fixerProvedGreenAfterSeen(r, fixer)
		if err != nil {
			return "", err
		}
		if proved == "" {
			return "", nil
		}
		if _, _, hasProofRow, tipErr := trunkproof.ReadTip(r, selectedBase); tipErr == nil && hasProofRow {
			th, err := readTrunkHistory(r)
			if err != nil {
				return "", err
			}
			ok, err := trunkproof.CanClearTrunkRedHold(r, proved, selectedBase, func(ancestor, descendant string) (bool, error) {
				return proofPastRed(ctx, l.cfg.Root, th.Lost, ancestor, descendant)
			})
			if err != nil || !ok {
				return "", err
			}
		} else {
			th, err := readTrunkHistory(r)
			if err != nil {
				return "", err
			}
			ok, err := proofPastRed(ctx, l.cfg.Root, th.Lost, proved, selectedBase)
			if err != nil || !ok {
				return "", err
			}
		}
		return underlying, nil
	}
	// A waiter is not a dependency edge. Check its landing before clearing it,
	// using the same proof rule as ordinary blockers, so the fresh run cannot
	// start from a green pointer that still excludes the repair.
	waits, err := unprovedBlockers(ctx, r, l.cfg.Root, selectedBase, "",
		map[string]string{fixer: StateLanded}, map[string][]itemEdge{id: {{Target: fixer, Kind: item.EdgeKindBlockedBy}}})
	if err != nil {
		return "", err
	}
	if waits[id] == "" {
		return underlying, nil
	}
	if !defect {
		greenAtTip, err := l.landedFixerChecksGreenAtTip(ctx, r, fixer)
		if err != nil {
			return "", err
		}
		if greenAtTip {
			return underlying, nil
		}
	}
	return "", nil
}

// landedFixerChecksGreenAtTip reports whether a landed fixer-main-* item's named check(s)
// are already proved green at the current trunk tip (via check proofs, heavy.json, or
// per-check heavy watermarks), even when the global refs/tillr/green pointer has not yet
// advanced past the fixer's landed commit.
func (l *Loop) landedFixerChecksGreenAtTip(ctx context.Context, r *store.Reader, fixerID string) (bool, error) {
	if l.cfg.Root == "" || !IsTrunkFixer(fixerID) {
		return false, nil
	}
	tipSHA, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil || tipSHA == "" {
		return false, nil
	}
	landedSHA, err := landedBlockerSHA(r, fixerID)
	if err != nil {
		return false, err
	}
	if landedSHA != "" {
		onTrunk, err := trunkAncestor(ctx, l.cfg.Root, landedSHA, tipSHA)
		if err != nil || !onTrunk {
			return false, nil
		}
	}
	var criteriaText string
	if err := r.QueryRow(`SELECT COALESCE(text, '') FROM item_criteria WHERE item_id=? AND criterion_id='trunk-green'`, fixerID).Scan(&criteriaText); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	checks := provableChecks(fixerChecks(criteriaText))
	var seen sql.NullInt64
	if err := r.QueryRow(`SELECT MAX(ts) FROM events WHERE object_id=? AND kind IN (?, ?)`, fixerID, item.AddKind, FixerAttachedKind).Scan(&seen); err != nil {
		return false, err
	}
	args := append([]string{fixerID, tipSHA, landedSHA, strconv.FormatInt(seen.Int64, 10)}, checks...)
	out, err := gather(ctx, gitKey("landed-fixer-green-at-tip", l.cfg.Root, args), func(ctx context.Context) (string, error) {
		ok, err := l.checkFixerGreenAtTip(ctx, tipSHA, landedSHA, checks, seen.Int64)
		if err != nil {
			return "", err
		}
		if ok {
			return "yes", nil
		}
		return "no", nil
	})
	return out == "yes", err
}

func (l *Loop) checkFixerGreenAtTip(ctx context.Context, tipSHA, landedSHA string, checks []string, seen int64) (bool, error) {
	proofs, err := readCheckProofs(ctx, l.cfg.Root)
	if err != nil {
		return false, err
	}
	for _, proof := range proofs {
		if proof.Commit == tipSHA && proof.Passed(checks, seen) {
			return true, nil
		}
	}
	dir, err := heavyDirectory(ctx, l.cfg.Root)
	if err != nil || dir == "" {
		return false, nil
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "heavy.json")); err == nil {
		var run HeavyRun
		if json.Unmarshal(raw, &run) == nil && run.TipSHA == tipSHA {
			if run.Result == "green" || run.Result == "passed" {
				return true, nil
			}
			if len(checks) > 0 {
				passed := make(map[string]bool, len(run.Checks))
				for _, c := range run.Checks {
					if classifyCheckFromContext(ctx, checkresult.Observation{Check: c.CheckID, Source: checkresult.HeavyCheckWord, Word: c.Result}).Outcome == checkresult.Pass {
						passed[c.CheckID] = true
					}
				}
				if allChecksInSet(checks, passed) {
					return true, nil
				}
			}
		}
	}
	if len(checks) > 0 {
		if raw, err := os.ReadFile(filepath.Join(dir, heavy.CheckWatermarksFile)); err == nil {
			var wm heavy.CheckWatermarks
			if json.Unmarshal(raw, &wm) == nil && len(wm.Checks) > 0 {
				passed := make(map[string]bool, len(wm.Checks))
				for id, c := range wm.Checks {
					if c.RedSinceCommit != "" || c.GreenCommit == "" {
						continue
					}
					if c.GreenCommit == tipSHA || (landedSHA != "" && c.GreenCommit == landedSHA) {
						passed[id] = true
						continue
					}
					if landedSHA != "" {
						if past, ancErr := trunkAncestor(ctx, l.cfg.Root, landedSHA, c.GreenCommit); ancErr == nil && past {
							passed[id] = true
						}
					}
				}
				if allChecksInSet(checks, passed) {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func allChecksInSet(checks []string, passed map[string]bool) bool {
	if len(checks) == 0 {
		return false
	}
	for _, check := range checks {
		if passed[check] {
			continue
		}
		matched := false
		for _, suite := range fixer.GoSuiteProofIDs(check) {
			if passed[suite] {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// trunkGreenForFixer reports whether refs/tillr/green proves the trunk is green
// (at trunk tip, or strictly past the fixer's red commit).
func (l *Loop) trunkGreenForFixer(ctx context.Context, fixerID string) (bool, error) {
	if l.cfg.Root == "" {
		return false, nil
	}
	greenSHA, err := heavyGreen(ctx, l.cfg.Root)
	if err != nil || greenSHA == "" {
		return false, err
	}
	mainSHA, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil || mainSHA == "" {
		return false, err
	}
	if greenSHA == mainSHA {
		return true, nil
	}
	if short := fixer.ExtractShortSHAFromFixer(fixerID, ""); short != "" {
		if redSHA, revErr := l.revParse(ctx, l.cfg.Root, short+"^{commit}"); revErr == nil && redSHA != "" && greenSHA != redSHA {
			if past, ancErr := trunkAncestor(ctx, l.cfg.Root, redSHA, greenSHA); ancErr == nil && past {
				return true, nil
			}
		}
	}
	return false, nil
}

func (l *Loop) closedBlockerLandedFix(ctx context.Context, r *store.Reader, blockerID string) (string, bool, error) {
	var state, closeReason, lifecycleReason string
	err := r.QueryRow(
		`SELECT state, COALESCE(close_reason, ''), COALESCE(lifecycle_reason, '') FROM items WHERE item_id=?`,
		blockerID,
	).Scan(&state, &closeReason, &lifecycleReason)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	declared, err := definition.ForReader(r)
	if err != nil {
		return "", false, err
	}
	if !closedState(declared.Parsed, state) {
		return "", false, nil
	}
	reason := strings.TrimSpace(closeReason)
	if reason == "" {
		reason = strings.TrimSpace(lifecycleReason)
	}
	if reason == "" {
		return "", false, nil
	}
	for _, field := range strings.Fields(reason) {
		tok := strings.Trim(field, ".,;:()[]\"'`")
		if tok == "" || tok == blockerID {
			continue
		}
		var targetState string
		if qErr := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, tok).Scan(&targetState); qErr == nil && targetState == StateLanded {
			sha, _ := landedBlockerSHA(r, tok)
			return sha, true, nil
		}
	}
	if l.cfg.Root != "" {
		mainSHA, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err == nil && mainSHA != "" {
			for _, tok := range closedFixCommitRe.FindAllString(reason, -1) {
				sha, revErr := l.revParse(ctx, l.cfg.Root, tok+"^{commit}")
				if revErr != nil || sha == "" {
					continue
				}
				ok, ancErr := trunkAncestor(ctx, l.cfg.Root, sha, mainSHA)
				if ancErr == nil && ok {
					return sha, true, nil
				}
			}
		}
	}
	return "", false, nil
}

// unansweredClaimRun returns the run id of an item's latest finished run when that run is a
// claim-* run that neither a retry supersedes nor a trunk-already-red or tooling-defect refusal
// acquits: the same rule tillr-item applies when it refuses a blocked item's move. It returns
// "" for every other item.
func unansweredClaimRun(r *store.Reader, itemID string) (string, error) {
	var runID string
	err := r.QueryRow(
		`SELECT run_id FROM runs
		  WHERE item_id = ? AND state IN ('exited', 'failed-to-start', 'timed-out', 'succeeded', 'failed', 'interrupted', 'cancelled')
		  ORDER BY started_at DESC, event_seq DESC, rowid DESC
		  LIMIT 1`,
		itemID,
	).Scan(&runID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(runID, "claim-") {
		return "", nil
	}
	var superseded bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM retries WHERE item_id = ? AND supersedes_run_id = ?)`, itemID, runID).Scan(&superseded); err != nil {
		return "", err
	}
	if superseded {
		return "", nil
	}
	// Only the latest refusal decides, as tillr-item's isRunAcquittedByRepair does.
	var step sql.NullString
	err = r.QueryRow(
		`SELECT json_extract(payload, '$.step')
		   FROM events
		  WHERE kind = 'drain.refusal' AND object_type = 'run' AND object_id = ?
		  ORDER BY seq DESC
		  LIMIT 1`,
		runID,
	).Scan(&step)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if step.Valid && (step.String == "trunk-already-red" || step.String == "tooling-defect") {
		return "", nil
	}
	return runID, nil
}

func claimHeldInTx(r *store.Reader, id string) (bool, error) {
	var state string
	err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, id).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if state != StateBlocked {
		return false, nil
	}
	runID, err := unansweredClaimRun(r, id)
	return runID != "", err
}

// releaseTrunkBeforeWrite is a test seam: it runs after the read phase and before the write
// transaction, so a test can seed a claim run that only the write's recheck sees.
var releaseTrunkBeforeWrite func()

// releaseTrunkHydratedRows is a test seam for the bounded blocked-row read.
var releaseTrunkHydratedRows func(int)

// quarantineClosed reports whether a finished item's closing receipt is a flake quarantine's
// (resolveFixersDisabledByQuarantine). Such a closure releases the items waiting on it, but it
// is not a landed fix: it records no trunk repair and no fixer-proved event.
func quarantineClosed(r *store.Reader, itemID string) (bool, error) {
	var reason string
	err := r.QueryRow(`SELECT COALESCE(lifecycle_reason, '') FROM items WHERE item_id=?`, itemID).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return strings.HasPrefix(reason, quarantineReasonPrefix), nil
}

func trunkAcquittedWait(wait item.WaitingOn) bool {
	fixer, ok := strings.CutPrefix(wait.Waiter, "item:")
	return ok && IsTrunkFixer(fixer)
}

func (l *Loop) isRunBusy(runID string) bool {
	if runID == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.active[runID] || l.activeBrackets[runID] || l.examiningRuns[runID] || l.gateLand.HasRun(runID)
}

func (l *Loop) candidateCommitAvailable(ctx context.Context, work *pendingWork) bool {
	if work == nil || work.Candidate == nil || work.Candidate.HeadSHA == "" {
		return false
	}
	c := *work.Candidate
	if work.LaneReleased {
		return l.pinnedCandidate(ctx, c) == nil
	}
	if l.cfg.Root != "" && c.RunID != "" {
		if err := l.pinnedCandidate(ctx, c); err != nil {
			// preRebaseRepairedTrunk intentionally keeps the pre-rebase head at
			// refs/tillr/runs/<runID> while advancing worktree HEAD and c.HeadSHA.
			// When the candidate was pre-rebased and still occupies its worktree,
			// accept any intact run pin and verify the worktree HEAD below.
			if c.RebasedFromHead == "" {
				return false
			}
			if _, pinErr := l.revParse(ctx, l.cfg.Root, pinRef(c.RunID)+"^{commit}"); pinErr != nil {
				return false
			}
		}
	}
	if c.Worktree == "" {
		return false
	}
	head, err := l.revParse(ctx, c.Worktree, "HEAD")
	if err != nil {
		return false
	}
	if head == c.HeadSHA {
		return true
	}
	if (c.WorkerHeadSHA != "" && c.RetirementTreeSHA != "") || c.PendingTakeIn() {
		if retired, rerr := l.recoverRetirement(ctx, c); rerr == nil && retired.HeadSHA == head {
			return true
		}
	}
	return false
}

// releaseTrunkAcquittals also releases ordinary named item waits before planning.
// Recheck under the write transaction so an owner's newer disposition cannot be
// overwritten by an earlier read. No write is needed when nothing is releasable.
func (l *Loop) releaseTrunkAcquittals(ctx context.Context) error {
	registerRewriteStore(l.cfg.Root, l.cfg.Store)
	if err := l.releaseTrunkObstacleHolds(ctx); err != nil {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	var ready []string
	var pendingCandidates map[string]*pendingWork
	type landedTestFix struct {
		blockerID, sha string
	}
	var preReleasedFixes []landedTestFix
	// The read phase gathers the git answers (the green pointer, ancestry) the write's
	// recheck asks again, so the write runs none (gathered.go).
	gctx, facts := gatheringFor(ctx)
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		const blockedReleaseOrder = `ORDER BY CASE WHEN item_id LIKE 'fixer-main-%' THEN 0 WHEN item_id LIKE 'item-comments-%' THEN 1 WHEN item_id LIKE 'rewrite-item-%' THEN 2 ELSE 3 END,
			CASE WHEN item_id LIKE 'item-comments-%' THEN rowid ELSE 0 END,
			COALESCE(rank, '') = '', COALESCE(rank, ''), item_id`
		blockedRows, err := r.Query(`SELECT item_id, state FROM items WHERE state = ? `+blockedReleaseOrder, StateBlocked)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		blockedIDs := []string{}
		rowState := map[string]string{}
		for blockedRows.Next() {
			var id, state string
			if err := blockedRows.Scan(&id, &state); err != nil {
				blockedRows.Close()
				return storelog.ReadFailure(err)
			}
			blockedIDs = append(blockedIDs, id)
			rowState[id] = state
		}
		if err := blockedRows.Err(); err != nil {
			blockedRows.Close()
			return storelog.ReadFailure(err)
		}
		blockedRows.Close()
		if releaseTrunkHydratedRows != nil {
			releaseTrunkHydratedRows(len(blockedIDs))
		}
		works, err := readPending(r)
		if err != nil {
			return err
		}
		pendingStateIDs := make([]string, 0, len(works))
		for id, w := range works {
			if w != nil && !w.Done && w.Candidate != nil && w.Decision.RunRequest != nil {
				pendingStateIDs = append(pendingStateIDs, id)
			}
		}
		if err := readMissingItemStates(r, rowState, pendingStateIDs); err != nil {
			return err
		}
		for _, id := range blockedIDs {
			// A blocked item whose latest finished run is an unanswered claim-* run is held
			// on its own: no release move is attempted, so the pass neither fails nor
			// releases any other item.
			claimed, err := unansweredClaimRun(r, id)
			if err != nil {
				return err
			}
			if claimed != "" {
				continue
			}
			state, _, err := l.releasableItemWait(gctx, r, id, works[id])
			if err != nil {
				return err
			}
			if state != "" {
				ready = append(ready, id)
			}
		}
		for _, id := range ready {
			w := works[id]
			if w != nil && !w.Done && w.Candidate != nil && w.Decision.RunRequest != nil {
				if pendingCandidates == nil {
					pendingCandidates = map[string]*pendingWork{}
				}
				pendingCandidates[id] = w
			}
		}
		// Also handle pending candidates whose blocker was closed via item.Close, which
		// already unblocked the item to in-queue and recorded item.wait-released.
		var declaredForClose *definition.Definition
		for id, w := range works {
			if w == nil || w.Done || w.Candidate == nil || w.Decision.RunRequest == nil {
				continue
			}
			if rowState[id] != StateInQueue {
				continue
			}
			if pendingCandidates != nil && pendingCandidates[id] != nil {
				continue
			}
			var blockerID string
			if qerr := r.QueryRow(`SELECT COALESCE(json_extract(payload, '$.blocker'), '') FROM events WHERE kind = 'item.wait-released' AND object_id = ? ORDER BY seq DESC LIMIT 1`, id).Scan(&blockerID); qerr != nil || blockerID == "" {
				continue
			}
			var blockerState string
			if berr := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, blockerID).Scan(&blockerState); berr != nil {
				continue
			}
			if declaredForClose == nil {
				declared, derr := definition.ForReader(r)
				if derr != nil {
					return derr
				}
				declaredForClose = &declared.Parsed
			}
			if blockerState == StateLanded || (!closedState(*declaredForClose, blockerState) && !finishedState(*declaredForClose, blockerState) && blockerState != "done") {
				continue
			}
			quarantined, qerr := quarantineClosed(r, blockerID)
			if qerr != nil {
				return qerr
			}
			if !quarantined {
				if fixSHA, closedWithFix, cerr := l.closedBlockerLandedFix(gctx, r, blockerID); cerr == nil && closedWithFix {
					preReleasedFixes = append(preReleasedFixes, landedTestFix{blockerID: blockerID, sha: fixSHA})
				} else if strings.HasPrefix(blockerID, "defect-") || IsTrunkFixer(blockerID) {
					preReleasedFixes = append(preReleasedFixes, landedTestFix{blockerID: blockerID})
				}
			}
			if w.Candidate.RebasedFromHead != "" || l.isRunBusy(w.Decision.RunRequest.RunID) {
				continue
			}
			if pendingCandidates == nil {
				pendingCandidates = map[string]*pendingWork{}
			}
			pendingCandidates[id] = w
		}
		return nil
	})
	if err != nil || (len(ready) == 0 && len(pendingCandidates) == 0) {
		return err
	}
	type missingCandidate struct {
		itemID, runID, headSHA string
	}
	missing := map[string]missingCandidate{}
	for id, w := range pendingCandidates {
		runID := w.Decision.RunRequest.RunID
		if l.isRunBusy(runID) {
			continue
		}
		if !l.candidateCommitAvailable(ctx, w) && !l.isRunBusy(runID) {
			missing[id] = missingCandidate{
				itemID:  id,
				runID:   runID,
				headSHA: w.Candidate.HeadSHA,
			}
		}
	}
	var retired []missingCandidate
	landedFixes := append([]landedTestFix(nil), preReleasedFixes...)
	if len(ready) > 0 || len(missing) > 0 {
		if releaseTrunkBeforeWrite != nil {
			releaseTrunkBeforeWrite()
		}
		err = writeGatheredFrom(ctx, s, facts, func(ctx context.Context, tx *store.Tx) error {
			curWorks, err := readPending(tx.Reader())
			if err != nil {
				return err
			}
			at := l.cfg.Now().UTC()
			handledMissing := map[string]bool{}
			for _, id := range ready {
				claimed, err := claimHeldInTx(tx.Reader(), id)
				if err != nil {
					return err
				}
				if claimed {
					continue
				}
				state, disjoint, err := l.releasableItemWait(ctx, tx.Reader(), id, curWorks[id])
				if err != nil {
					return err
				}
				if state == "" {
					continue
				}
				var receipt item.MoveReceipt
				if wait, _, werr := item.ReadWaitingOn(tx.Reader(), id); werr == nil && wait != nil {
					if blockerID, ok := strings.CutPrefix(wait.Waiter, "item:"); ok && blockerID != "" {
						effectiveBlocker := blockerID
						if declared, derr := definition.ForReader(tx.Reader()); derr == nil {
							if rep, rerr := resolveBlockerReplacement(tx.Reader(), declared.Parsed, blockerID); rerr == nil && rep != "" {
								effectiveBlocker = rep
							}
						}
						quarantined, qerr := quarantineClosed(tx.Reader(), effectiveBlocker)
						if qerr != nil {
							return qerr
						}
						if landedID, berr := item.LandedBlocker(tx.Reader(), &item.WaitingOn{Waiter: "item:" + effectiveBlocker}); berr == nil && landedID != "" {
							if testFixHeldWait(*wait) || defectHeldWait(*wait) || surfacedBlockerHeldWait(*wait) || pendingCandidates[id] != nil {
								sha, _ := landedBlockerSHA(tx.Reader(), landedID)
								landedFixes = append(landedFixes, landedTestFix{blockerID: landedID, sha: sha})
							}
							if effectiveBlocker != blockerID && !trunkAcquittedWait(*wait) && !defectHeldWait(*wait) {
								receipt.WaitReleasedBlocker = landedID
							}
						} else if fixSHA, closedWithFix, cerr := l.closedBlockerLandedFix(ctx, tx.Reader(), effectiveBlocker); cerr == nil && closedWithFix && !quarantined {
							landedFixes = append(landedFixes, landedTestFix{blockerID: effectiveBlocker, sha: fixSHA})
							if !trunkAcquittedWait(*wait) && !defectHeldWait(*wait) {
								receipt.WaitReleasedBlocker = effectiveBlocker
							}
						} else if !quarantined && !disjoint && (defectHeldWait(*wait) || trunkAcquittedWait(*wait)) && pendingCandidates[id] != nil {
							landedFixes = append(landedFixes, landedTestFix{blockerID: effectiveBlocker})
						}
						if trunkAcquittedWait(*wait) && receipt.WaitReleasedBlocker == "" {
							if landedID, berr := item.LandedBlocker(tx.Reader(), &item.WaitingOn{Waiter: "item:" + effectiveBlocker}); berr == nil && landedID == "" {
								receipt.WaitReleasedBlocker = effectiveBlocker
							}
						}
						if defectHeldWait(*wait) || surfacedBlockerHeldWait(*wait) {
							if _, delErr := tx.Exec(`DELETE FROM item_edges WHERE item_id = ? AND blocked_by IN (?, ?) AND kind IN (?, ?)`, id, blockerID, effectiveBlocker, item.EdgeKindBlockedBy, item.EdgeKindAfter); delErr != nil {
								return delErr
							}
						}
					}
				}
				if m, ok := missing[id]; ok {
					handledMissing[id] = true
					if w := curWorks[id]; w != nil && !w.Done && w.Decision.RunRequest != nil && w.Decision.RunRequest.RunID == m.runID && w.Candidate != nil && w.Candidate.HeadSHA == m.headSHA {
						if err := appendEffect(tx, examinationDoneKind, m.runID, struct{}{}, at); err != nil {
							return err
						}
						retired = append(retired, m)
					}
				}
				if _, err := item.SetStateWithReceipt(ctx, tx, id, state, at, receipt); err != nil {
					return err
				}
			}
			for id, m := range missing {
				if handledMissing[id] {
					continue
				}
				held, err := claimHeldInTx(tx.Reader(), id)
				if err != nil {
					return err
				}
				if held {
					continue
				}
				if w := curWorks[id]; w != nil && !w.Done && w.Decision.RunRequest != nil && w.Decision.RunRequest.RunID == m.runID && w.Candidate != nil && w.Candidate.HeadSHA == m.headSHA {
					if err := appendEffect(tx, examinationDoneKind, m.runID, struct{}{}, at); err != nil {
						return err
					}
					retired = append(retired, m)
				}
			}
			return nil
		})
	}
	if err != nil {
		return err
	}
	if l.cfg.Root != "" {
		for _, tf := range landedFixes {
			repaired := tf.sha
			if repaired == "" {
				repaired, _ = l.revParse(ctx, l.cfg.Root, l.trunkRef())
			}
			if repaired != "" {
				if recErr := recordTrunkRepair(ctx, l.cfg.Root, repaired, "test fix "+tf.blockerID+" landed"); recErr != nil {
					l.reportf("loop: %s landed but could not record trunk repair at %s: %v\n", tf.blockerID, shortSHA(repaired), recErr)
				}
			}
		}
	}
	for _, m := range retired {
		l.reportf("loop: %s released from trunk hold, but kept candidate %s is gone; dispatching a new run\n", m.itemID, shortSHA(m.headSHA))
	}
	return nil
}
