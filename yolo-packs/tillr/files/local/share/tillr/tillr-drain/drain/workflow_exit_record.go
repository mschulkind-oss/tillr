package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkgreen"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func (l *Loop) graphExitReadPath(laneID, runID string) string {
	runPath := filepath.Join(RunDir(l.cfg.Root, runID), graphExitFile)
	if _, err := os.Stat(runPath); err == nil {
		return runPath
	}
	return filepath.Join(run.DurableDir(l.laneDirPath(laneID), runID), graphExitFile)
}

// Persist evidence before any verdict or state mutation. Replaying settlement
// reads the same record; the terminal node is never dispatched again.
func (l *Loop) completeGraphWithoutCommit(ctx context.Context, d Decision, c Candidate) error {
	runPath := filepath.Join(RunDir(l.cfg.Root, c.RunID), graphExitFile)
	scratchPath := filepath.Join(run.DurableDir(l.laneDirPath(d.LaneID), c.RunID), graphExitFile)
	path := l.graphExitReadPath(d.LaneID, c.RunID)
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		s, openErr := store.Open(ctx, l.cfg.Store, false)
		if openErr != nil {
			return openErr
		}
		exit := graphExitRecord{ItemID: d.ItemID, Workflow: d.Workflow.Name + fmt.Sprintf("@v%d", d.Workflow.Version), WorkflowSHA256: d.Workflow.SHA256, Attempt: d.Attempt, BaseSHA: c.BaseSHA, Reason: "no commit by design"}
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			rows, err := effectiveNodeRuns(r, d.ItemID, d.Attempt)
			if err != nil {
				return err
			}
			for _, n := range rows {
				exit.Nodes = append(exit.Nodes, graphExitNode{NodeID: n.NodeID, RunID: n.RunID, Outcome: n.Outcome})
			}
			return nil
		})
		s.Close()
		if err != nil {
			return err
		}
		raw, err = json.MarshalIndent(exit, "", "  ")
		if err != nil {
			return err
		}
		// Write beside the run's log (outside scratch) so collection never loses it,
		// and mirror into scratch for active-run callers. The rename publishes a
		// complete record, never a partially written JSON file.
		for _, dst := range []string{runPath, scratchPath} {
			if err = os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
				return err
			}
			if err = os.WriteFile(dst+".pending", raw, 0644); err != nil {
				return err
			}
			if err = os.Rename(dst+".pending", dst); err != nil {
				return err
			}
		}
		path = runPath
	} else if err != nil {
		return err
	}
	var exit graphExitRecord
	if err = json.Unmarshal(raw, &exit); err != nil {
		return fmt.Errorf("reading graph exit %s: %w", path, err)
	}
	if exit.ItemID != d.ItemID || exit.Workflow != d.Workflow.Name+fmt.Sprintf("@v%d", d.Workflow.Version) || exit.Attempt != d.Attempt || exit.BaseSHA != c.BaseSHA || c.HeadSHA != c.BaseSHA || workflowCandidatePolicy(d.Workflow) == "commit_required" || exit.WorkflowSHA256 != d.Workflow.SHA256 || exit.Landed || exit.Reason != "no commit by design" {
		return fmt.Errorf("graph exit record does not bind this attempt: %s", path)
	}
	evidence := []string{path}
	for _, n := range exit.Nodes {
		if n.Outcome != "skipped" {
			evidence = append(evidence, "run:"+n.RunID)
		}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		// The worker can write its scratch directory. An existing file must
		// bind the store's settled graph, never authorize unfinished work.
		outcomes, err := workflowOutcomes(tx.Reader(), d.ItemID, d.Attempt)
		if err != nil {
			return err
		}
		if !workflowDone(d.Workflow, outcomes) || len(exit.Nodes) != len(d.Workflow.Stages) {
			return fmt.Errorf("graph exit does not name a completed graph: %s", path)
		}
		seen := map[string]bool{}
		for _, n := range exit.Nodes {
			source, err := nodeSourceAttempt(tx.Reader(), d.ItemID, d.Attempt, n.NodeID)
			if err != nil {
				return err
			}
			var runID string
			if err := tx.QueryRow(`SELECT run_id FROM node_runs WHERE item_id=? AND attempt=? AND node_id=?`, d.ItemID, source, n.NodeID).Scan(&runID); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("graph exit node differs from store: %s", n.NodeID)
				}
				return err
			}
			if seen[n.NodeID] || outcomes[n.NodeID] != n.Outcome || runID != n.RunID {
				return fmt.Errorf("graph exit node differs from store: %s", n.NodeID)
			}
			seen[n.NodeID] = true
		}
		var settled bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind='drain.graph-completed' AND object_id=?)`, c.RunID).Scan(&settled); err != nil {
			return err
		}
		if settled {
			return nil
		}
		rows, err := tx.Query(`SELECT criterion_id,text FROM item_criteria WHERE item_id=? AND claim_class=? ORDER BY `+itemmeta.CriterionOrderSQL("criterion_id"), d.ItemID, item.ClaimVerification)
		if err != nil {
			return err
		}
		type criterion struct{ id, text string }
		var criteria []criterion
		for rows.Next() {
			var cr criterion
			if err := rows.Scan(&cr.id, &cr.text); err != nil {
				rows.Close()
				return err
			}
			criteria = append(criteria, cr)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, cr := range criteria {
			payload, err := json.Marshal(map[string]any{"item_id": d.ItemID, "criterion_id": cr.id, "criterion_hash": item.CriterionHash(cr.text), "verdict": item.VerdictDone, "claim_class": item.ClaimVerification, "reason": exit.Reason, "evidence": evidence, "evaluated_head": exit.BaseSHA, "actor_kind": item.ActorMechanical, "actor": "drain/graph-exit"})
			if err != nil {
				return err
			}
			if _, err = item.RecordVerdict(ctx, tx, record.Envelope{RecordVersion: record.SupportedVersion, Kind: item.VerdictRecordKind, ID: c.RunID + "-exit-" + cr.id, Producer: record.Producer{System: record.System, Utility: Utility, Version: Version}, CreatedAt: l.cfg.Now(), Payload: payload}); err != nil {
				return err
			}
		}
		return appendEffect(tx, "drain.graph-completed", c.RunID, map[string]any{"item_id": d.ItemID, "attempt": d.Attempt, "landed": false, "reason": exit.Reason, "record": path}, l.cfg.Now().UTC())
	})
	if err != nil {
		return err
	}
	if err := l.cfg.Steps.ItemState(ctx, c.ItemID, c.RunID, StateLanded); err != nil {
		return err
	}
	l.signalTrunkProofWake()
	return l.endItemUnfinishedRuns(ctx, c.ItemID, c.RunID)
}

func (l *Loop) completeNoChangeExit(ctx context.Context, d Decision, c Candidate) error {
	if c.NoChange == nil {
		return fmt.Errorf("no_change exit requires a finding")
	}
	if d.BlockConflict != nil {
		return fmt.Errorf("no_change exit cannot close an item with an active block conflict")
	}
	if c.NoChange.RunID == c.RunID && (d.Seat == "verify" || c.Seat == "verify") {
		return fmt.Errorf("no_change exit cannot close from a self-originated verify finding")
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	closed := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		seen, err := judgmentSeen(tx, "drain.no-change-closed", "item", c.ItemID)
		if err != nil || seen != 0 {
			return err
		}
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, "no-change-closed"); err != nil {
			return err
		}
		closedBy := "run:" + c.NoChange.RunID
		judgeRun := ""
		if receipt := c.Judge; receipt != nil {
			options := receipt.Options
			options.Landed = ""
			options.At = at
			repo := l.cfg.Root
			if repo == "" {
				repo = c.Worktree
			}
			if err := bindSavedJudge(ctx, tx.Reader(), repo, c, receipt, &options); err != nil {
				return err
			}
			if _, err := item.RecordJudge(ctx, tx, receipt.Raw, options); err != nil {
				return err
			}
			closedBy = options.Actor
			judgeRun = receipt.Request.RunID
		}
		if err := item.RecordFinding(ctx, tx, c.ItemID, item.Finding{
			Cause:         c.NoChange.Cause,
			Evidence:      c.NoChange.Evidence,
			WhyNoChange:   c.NoChange.WhyNoChange,
			EvaluatedHead: c.BaseSHA,
			WorkerRun:     c.NoChange.RunID,
			JudgeRun:      judgeRun,
		}); err != nil {
			return err
		}
		if _, err := item.Close(ctx, tx, c.ItemID, "no_change: "+c.NoChange.WhyNoChange, closedBy, at); err != nil {
			return err
		}
		closed = true
		var callID string
		err = tx.QueryRow(`SELECT object_id FROM events WHERE kind=? AND object_type='call' AND json_extract(payload,'$.run_id')=? AND json_extract(payload,'$.tool')='no_change' ORDER BY seq DESC LIMIT 1`,
			callOffered, c.NoChange.RunID).Scan(&callID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if callID != "" {
			answered, err := judgmentSeen(tx, callAnswered, "call", callID)
			if err != nil {
				return err
			}
			closed, err := judgmentSeen(tx, callClosed, "call", callID)
			if err != nil {
				return err
			}
			if answered == 0 && closed == 0 {
				if err := appendLandingCallEvent(tx, callClosed, callID, map[string]string{"reason": "closed-no-change"}, at); err != nil {
					return err
				}
			}
		}
		if err := endItemUnfinishedRunsInTx(ctx, tx, c.ItemID, c.RunID, at); err != nil {
			return err
		}
		if err := l.settleLandedWorkingMethodsInTx(ctx, tx, c.ItemID, c.NoChange.RunID, at); err != nil {
			return err
		}
		return appendEffect(tx, "drain.no-change-closed", c.ItemID, map[string]any{
			"item_id":    c.ItemID,
			"attempt":    d.Attempt,
			"worker_run": c.NoChange.RunID,
			"judge_run":  judgeRun,
			"base_sha":   c.BaseSHA,
		}, at)
	})
	if err == nil && closed {
		if err := l.settleBlockingLandingCall(ctx, c.NoChange.RunID); err != nil {
			return err
		}
		l.runLifecycleHooks(context.WithoutCancel(ctx), LifecycleHookClose, c.ItemID, "closed", "")
	}
	return err
}

func stampGateFailingChecks(runDir string, candidate Candidate, root string, gate GateOutcome) []EndingCheck {
	runID := candidate.RunID
	if checks := gateFailingChecksForCandidate(runDir, candidate, root); len(checks) > 0 {
		return checks
	}
	byID := map[string]EndingCheck{}
	for _, id := range gate.FailingChecks {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, seen := byID[id]; seen {
			continue
		}
		logRef := gate.CheckLogs[id]
		c := EndingCheck{CheckID: id, LogRef: logRef}
		if logRef != "" {
			if output, err := os.ReadFile(logRef); err == nil {
				c.Digest = evidenceDigest(string(output), runID)
			}
			c.Failing = readTriageBlock(logRef)
		}
		byID[id] = c
	}
	checks := make([]EndingCheck, 0, len(byID))
	for _, c := range byID {
		checks = append(checks, c)
	}
	sort.Slice(checks, func(i, j int) bool { return checks[i].CheckID < checks[j].CheckID })
	return checks
}

// releaseStampGateSettleFaults clears settle-failed holds left by the earlier
// BUILT-stamp gate error path so those items re-enter settlement and return
// their recorded document check output to their builder without operator action.
func (l *Loop) releaseStampGateSettleFaults(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var toClear []ItemFault
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		var err error
		toClear, err = stampGateSettleFaults(tx)
		return err
	})
	r.Close()
	if err != nil || len(toClear) == 0 {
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
		current, err := stampGateSettleFaults(tx.Reader())
		if err != nil {
			return err
		}
		for _, f := range current {
			if err := clearItemFault(tx, f, at); err != nil {
				return err
			}
			cleared = append(cleared, f)
		}
		return nil
	})
	if err == nil {
		for _, f := range cleared {
			l.reportf("loop: cleared %s hold on %s: BUILT stamp gate failure now returns to builder\n", f.Reason, f.ItemID)
		}
	}
	return err
}

// releaseLegacyNeedsCompanionPlanSliceFaults clears retired needs-companion-plan-slice
// fault holds so parked item-design-* items re-enter the planner and dispatch to write
// their companion plans without operator intervention.
func (l *Loop) releaseLegacyNeedsCompanionPlanSliceFaults(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var toClear []ItemFault
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		var err error
		toClear, err = legacyNeedsCompanionPlanSliceFaults(tx)
		return err
	})
	r.Close()
	if err != nil || len(toClear) == 0 {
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
		current, err := legacyNeedsCompanionPlanSliceFaults(tx.Reader())
		if err != nil {
			return err
		}
		for _, f := range current {
			if err := clearItemFault(tx, f, at); err != nil {
				return err
			}
			cleared = append(cleared, f)
		}
		return nil
	})
	if err == nil {
		for _, f := range cleared {
			l.reportf("loop: cleared retired %s hold on %s: design item now dispatches to write companion plan\n", f.Reason, f.ItemID)
		}
	}
	return err
}

func (l *Loop) stampMirroredDesignBuiltOnNoChange(ctx context.Context, d Decision, c Candidate, result *LoopResult) (bool, Candidate, error) {
	if !isDesignItemWithSource(c.Kind, c.IntakeSource, c.ItemID) || l.nonLanding || c.Worktree == "" {
		return false, Candidate{}, nil
	}
	var designDoc string
	if err := l.readStore(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COALESCE(design_doc, '') FROM items WHERE item_id = ?`, c.ItemID).Scan(&designDoc)
	}); err != nil {
		return false, Candidate{}, err
	}
	docPath, _, _ := strings.Cut(designDoc, "#")
	docPath = strings.TrimSpace(docPath)
	if docPath == "" {
		return false, Candidate{}, nil
	}
	fullPath := filepath.Join(c.Worktree, filepath.FromSlash(docPath))
	raw, err := os.ReadFile(fullPath)
	if os.IsNotExist(err) {
		return false, Candidate{}, nil
	}
	if err != nil {
		return false, Candidate{}, err
	}
	updated, changed := stampDesignStageBuilt(raw)
	planPath := strings.TrimSuffix(docPath, ".md") + "-plan.md"
	planFullPath := filepath.Join(c.Worktree, filepath.FromSlash(planPath))
	planUpdated, planChanged := []byte(nil), false
	if planRaw, planErr := os.ReadFile(planFullPath); planErr == nil {
		planUpdated, planChanged = stampDesignStageBuilt(planRaw)
	} else if !os.IsNotExist(planErr) {
		return false, Candidate{}, planErr
	}
	var stampHead string
	if changed || planChanged {
		if changed {
			if err := os.WriteFile(fullPath, updated, 0o644); err != nil {
				return false, Candidate{}, err
			}
			if _, err := l.git(ctx, c.Worktree, "add", "--", docPath); err != nil {
				return false, Candidate{}, err
			}
		}
		if planChanged {
			if err := os.WriteFile(planFullPath, planUpdated, 0o644); err != nil {
				return false, Candidate{}, err
			}
			if _, err := l.git(ctx, c.Worktree, "add", "--", planPath); err != nil {
				return false, Candidate{}, err
			}
		}
		if _, err := l.git(ctx, c.Worktree, "commit", "-m", "docs: mark "+docPath+" built"); err != nil {
			return false, Candidate{}, err
		}
		newHead, err := l.git(ctx, c.Worktree, "rev-parse", "HEAD")
		if err != nil {
			return false, Candidate{}, err
		}
		stampHead = strings.TrimSpace(newHead)
	} else {
		curHead, err := l.git(ctx, c.Worktree, "rev-parse", "HEAD")
		if err != nil {
			return false, Candidate{}, err
		}
		stampHead = strings.TrimSpace(curHead)
		if stampHead == "" || stampHead == c.BaseSHA {
			return false, Candidate{}, nil
		}
	}
	// Keep the workflow's writer/producer provenance on the stamped candidate so
	// a recovered gate refusal can return to the writer rather than starting plan.
	stampCand := c
	stampCand.HeadSHA = stampHead
	if !changed {
		if priorChecks := gateFailingChecksForCandidate(RunDir(l.cfg.Root, stampCand.RunID), stampCand, l.cfg.Root); len(priorChecks) > 0 {
			stampCand.RequiredFailures = priorChecks
			stampCand.RefusalDetail = stampGateRefusalDetail(docPath, GateFailed, priorChecks)
			if err := l.refuse(ctx, stampCand, result, RefusalGate); err != nil {
				return false, Candidate{}, err
			}
			return true, stampCand, nil
		}
	}
	gate, err := l.runStepsGate(ctx, stampCand)
	if err != nil {
		return false, Candidate{}, err
	}
	if gate.Outcome == GateFailed {
		checks := stampGateFailingChecks(RunDir(l.cfg.Root, stampCand.RunID), stampCand, l.cfg.Root, gate)
		stampCand.RequiredFailures = checks
		stampCand.RefusalDetail = stampGateRefusalDetail(docPath, gate.Outcome, checks)
		if err := l.refuse(ctx, stampCand, result, RefusalGate); err != nil {
			return false, Candidate{}, err
		}
		return true, stampCand, nil
	}
	if gate.Outcome != GatePassed && gate.Outcome != GatePassedInherited {
		return false, Candidate{}, Externalf("stamping %s BUILT failed gate (%s): %s", docPath, gate.Outcome, strings.Join(gate.FailingChecks, ", "))
	}
	land, err := l.landWithActions(ctx, stampCand)
	if err != nil {
		return false, Candidate{}, err
	}
	if land.Result != LandLanded {
		return false, Candidate{}, Externalf("stamping %s BUILT refused to land (%s): %s", docPath, land.Result, land.Reason)
	}
	return false, Candidate{}, nil
}

// deliveryAlreadyRecordedDetail reports whether a settle-failed detail is the
// pre-fix refusal of a re-run classification: settlement failed because the item
// already had a different delivery record, which settlement now supersedes.
func deliveryAlreadyRecordedDetail(f ItemFault) bool {
	return strings.HasSuffix(f.Detail, "delivery for "+f.ItemID+" is already recorded")
}

func rebasedBaseStagedAncestorDetail(detail string) bool {
	if strings.Contains(detail, trunkgreen.RebasedBaseFile+" staged_base_sha ") &&
		strings.Contains(detail, " is not an ancestor of effective_base_sha ") {
		return true
	}
	if strings.Contains(detail, trunkgreen.RebasedBaseFile+" effective_base_sha ") && rebasedBaseOffTrunkDetail(detail) {
		return true
	}
	return (strings.Contains(detail, trunkgreen.RebasedBaseFile+" effective_base_sha ") ||
		strings.Contains(detail, trunkgreen.RebasedBaseFile+" effective_node_base_sha ")) &&
		(strings.Contains(detail, " is not an ancestor of HEAD") || strings.Contains(detail, " is not a valid commit"))
}

// rebasedBaseOffTrunkDetail reports whether a settle detail says the effective base is not an
// ancestor of the trunk ref named by VerifyAndSettleRebasedBase: refs/heads/main, or a bare
// commit sha when the trunk ref was absent and the tip was passed in. A receipt written before
// the trunk advanced past its effective base holds this fault after rebase_trunk and landing.
func rebasedBaseOffTrunkDetail(detail string) bool {
	const marker = " is not an ancestor of "
	i := strings.LastIndex(detail, marker)
	if i < 0 {
		return false
	}
	tail := detail[i+len(marker):]
	if tail == "refs/heads/main" {
		return true
	}
	if len(tail) != 40 {
		return false
	}
	for _, c := range tail {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func rebasedBaseStagedAncestorFaults(r *store.Reader) ([]ItemFault, error) {
	faults, err := ReadItemFaults(r)
	if err != nil {
		return nil, err
	}
	var out []ItemFault
	for _, f := range faults {
		if f.Reason == ReasonSettleFailed && rebasedBaseStagedAncestorDetail(f.Detail) {
			out = append(out, f)
		}
	}
	return out, nil
}

// rebasedBaseStaleResultDetail reports whether a settle-failed detail is the strict landing-offer
// refusal of a receipt whose rebased_to_head is no longer on HEAD. That check is the only writer of
// this detail, and automatic recovery is the only path that settles such a receipt.
func rebasedBaseStaleResultDetail(detail string) bool {
	const marker = trunkgreen.RebasedBaseFile + " rebased_to_head "
	const tail = " is not an ancestor of HEAD"
	i := strings.Index(detail, marker)
	if i < 0 || !strings.HasSuffix(detail, tail) {
		return false
	}
	sha := strings.TrimSuffix(detail[i+len(marker):], tail)
	return sha != "" && !strings.ContainsAny(sha, " \t\n")
}

// releaseStaleRebasedResultFaults clears a settle-failed hold raised by the strict landing-offer
// check on an obsolete rebased_to_head. Automatic recovery runs only when a run is admitted, and a
// held item never reaches that path, so the hold stayed. Here the same recovery settlement runs for
// the fault's run; the hold clears only when it settles and removes the receipt. Any other outcome
// keeps the hold.
func (l *Loop) releaseStaleRebasedResultFaults(ctx context.Context) error {
	if l.nonLanding {
		return nil
	}
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var faults map[string]ItemFault
	var works map[string]*pendingWork
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		var err error
		if faults, err = ReadItemFaults(tx); err != nil {
			return err
		}
		works, err = readPending(tx)
		return err
	})
	r.Close()
	if err != nil {
		return err
	}
	var recovered []ItemFault
	for _, f := range faults {
		if f.Reason != ReasonSettleFailed || !rebasedBaseStaleResultDetail(f.Detail) {
			continue
		}
		runID, laneID := autoClearEffective(f, works[f.ItemID])
		if runID == "" || laneID == "" {
			continue
		}
		workingDir := ""
		if w := works[f.ItemID]; w != nil && w.Decision.RunRequest != nil {
			workingDir = w.Decision.RunRequest.WorkingDir
		}
		receipt := filepath.Join(run.DurableDir(l.laneDirPath(laneID), runID), trunkgreen.RebasedBaseFile)
		if _, statErr := os.Stat(receipt); statErr != nil {
			continue
		}
		trunkTip, revErr := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if revErr != nil || strings.TrimSpace(trunkTip) == "" {
			continue
		}
		if _, settleErr := l.settleRebasedBaseForRecovery(ctx, laneID, f.ItemID, runID, workingDir, strings.TrimSpace(trunkTip), l.cfg.Now().UTC()); settleErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}
		if _, statErr := os.Stat(receipt); !os.IsNotExist(statErr) {
			continue
		}
		recovered = append(recovered, f)
	}
	if len(recovered) == 0 {
		return nil
	}
	st, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	at := l.cfg.Now().UTC()
	var cleared []ItemFault
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		current, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		for _, f := range recovered {
			cur, ok := current[f.ItemID]
			if !ok || cur.Reason != f.Reason || cur.Detail != f.Detail {
				continue
			}
			if err := clearItemFault(tx, cur, at); err != nil {
				return err
			}
			cleared = append(cleared, cur)
		}
		return nil
	})
	if err == nil {
		for _, f := range cleared {
			l.reportf("loop: cleared %s hold on %s: obsolete %s rebased_to_head is off HEAD; recovery settled the effective base and removed the receipt\n", f.Reason, f.ItemID, trunkgreen.RebasedBaseFile)
		}
	}
	return err
}

// releaseRebasedBaseSettleFaults clears settle-failed holds left by the earlier
// VerifyAndSettleRebasedBase check that refused an off-trunk staged_base_sha
// (a refused lane commit whose item_base_sha sits below both staged_base_sha
// and effective_base_sha), so those items re-settle without operator action.
// It also releases a pre-fix item_base_sha hold (D-OD15 rule 5): each such clear is
// marked, releases the inactive run's examination, and happens once per effective run.
func (l *Loop) releaseRebasedBaseSettleFaults(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	if err := l.releaseStaleRebasedResultFaults(ctx); err != nil {
		return err
	}
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var toClear []ItemFault
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		var err error
		toClear, _, err = rebasedBaseReleaseFaults(tx)
		return err
	})
	r.Close()
	if err != nil || len(toClear) == 0 {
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
		current, works, err := rebasedBaseReleaseFaults(tx.Reader())
		if err != nil {
			return err
		}
		for _, f := range current {
			if !isStaleItemBaseSettleFault(f) {
				if err := clearItemFault(tx, f, at); err != nil {
					return err
				}
				cleared = append(cleared, f)
				continue
			}
			runID, laneID := autoClearEffective(f, works[f.ItemID])
			again, err := autoClearRecorded(tx.Reader(), staleItemBaseAutoClearKind, f.ItemID, runID, laneID)
			if err != nil {
				return err
			}
			if again {
				// D-OD15 rule 5: a second marked clear for the same effective run stays held.
				continue
			}
			if err := clearItemFaultWith(tx, f, at, "drain", map[string]any{
				autoClearField:      staleItemBaseAutoClearKind,
				"effective_run_id":  runID,
				"effective_lane_id": laneID,
				"class_key":         staleBaseNoCandidateClassKey,
			}); err != nil {
				return err
			}
			if err := l.releaseInactiveExaminationTx(tx, works[f.ItemID], at); err != nil {
				return err
			}
			cleared = append(cleared, f)
		}
		return nil
	})
	if err == nil {
		for _, f := range cleared {
			if isStaleItemBaseSettleFault(f) {
				refusal := "item_base_sha is off HEAD on a lane that settles from current trunk"
				if strings.Contains(f.Detail, " is not on the staged/effective base lineage") {
					refusal = "item_base_sha is not on the staged/effective base lineage, which settles on trunk history"
				}
				l.reportf("loop: cleared %s hold on %s: %s; class: %s\n", f.Reason, f.ItemID, refusal, staleBaseNoCandidateClassKey)
				continue
			}
			l.reportf("loop: cleared %s hold on %s: rebased-base.json off-trunk staged_base_sha now settles via item_base_sha lineage\n", f.Reason, f.ItemID)
		}
	}
	return err
}

// isStaleItemBaseSettleFault reports whether a settle-failed fault is a recorded refusal of an
// item_base_sha that settlement no longer needs to fail on: the pre-fix refusal of a lane whose
// item_base_sha is not an ancestor of HEAD (D-OD15 rule 5), or the lineage refusal of an item
// base that is not on the staged/effective lineage (D-OD19 rule 4). A detail that the
// staged-ancestor release already selects is not counted here.
func isStaleItemBaseSettleFault(f ItemFault) bool {
	return f.Reason == ReasonSettleFailed &&
		strings.Contains(f.Detail, "item_base_sha ") &&
		(strings.Contains(f.Detail, " is not an ancestor of HEAD") ||
			strings.Contains(f.Detail, " is not on the staged/effective base lineage")) &&
		!rebasedBaseStagedAncestorDetail(f.Detail)
}

// rebasedBaseReleaseFaults selects the settle-failed faults releaseRebasedBaseSettleFaults
// clears, with the pending work by item when a stale-item-base fault needs its run.
func rebasedBaseReleaseFaults(r *store.Reader) ([]ItemFault, map[string]*pendingWork, error) {
	out, err := rebasedBaseStagedAncestorFaults(r)
	if err != nil {
		return nil, nil, err
	}
	faults, err := ReadItemFaults(r)
	if err != nil {
		return nil, nil, err
	}
	var works map[string]*pendingWork
	for _, f := range faults {
		if !isStaleItemBaseSettleFault(f) {
			continue
		}
		if works == nil {
			if works, err = readPending(r); err != nil {
				return nil, nil, err
			}
		}
		out = append(out, f)
	}
	return out, works, nil
}

// releaseDeliveryRecordedSettleFaults clears settle-failed holds written by the earlier
// settlement that refused a re-run classification's delivery record, so the item
// re-settles (the new record supersedes the old) without operator action.
func (l *Loop) releaseDeliveryRecordedSettleFaults(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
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
		for _, f := range faults {
			if f.Reason != ReasonSettleFailed || !deliveryAlreadyRecordedDetail(f) {
				continue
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
			l.reportf("loop: cleared %s hold on %s: a re-run classification now supersedes the recorded delivery\n", f.Reason, f.ItemID)
		}
	}
	return err
}

// releaseUnsettledExaminationFaults clears settle-failed holds an examination wrote for a run
// it released without settling, where that run is still pending: an exit-zero run with no
// report, or a concurrent writer, now settles (D-JL38), so the item continues without an
// operator clearing the fault.
func (l *Loop) releaseUnsettledExaminationFaults(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	at := l.cfg.Now().UTC()
	facts := newGitFacts()
	var cleared []ItemFault
	// The bare-retry answer is git state. It is gathered from a read of the same candidates
	// before the write lock is taken; the write re-reads the stored decision and uses an answer
	// only when its key matches, otherwise it retries the gather.
	err := runWithGitFacts(facts, func() (bool, error) {
		var due bool
		err := l.readStore(ctx, func(r *store.Reader) error {
			cands, err := examinationReleaseCandidates(r)
			if err != nil {
				return err
			}
			due = len(cands) > 0
			for _, c := range cands {
				if c.rec == nil || !needsBareRetry(c.rec) {
					continue
				}
				key := bareRetryKey(c.runID, c.d)
				facts.gather(key, func() bool { return l.bareRetryNow(ctx, c.d) })
			}
			return nil
		})
		if err == nil {
			err = ctx.Err()
		}
		return due, err
	}, func() error {
		st, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return err
		}
		defer st.Close()
		cleared = cleared[:0]
		return st.WriteTx(ctx, func(tx *store.Tx) error {
			cands, err := examinationReleaseCandidates(tx.Reader())
			if err != nil {
				return err
			}
			for _, c := range cands {
				settles := c.rec == nil || agentReportMissing(*c.rec)
				if !settles && needsBareRetry(c.rec) {
					settles = facts.answer(bareRetryKey(c.runID, c.d))
				}
				if !settles {
					continue
				}
				if err := clearItemFault(tx, c.f, at); err != nil {
					return err
				}
				cleared = append(cleared, c.f)
			}
			return facts.missedErr()
		})
	})
	if err == nil {
		for _, f := range cleared {
			l.reportf("loop: cleared %s hold on %s: the unsettled run now settles\n", f.Reason, f.ItemID)
		}
	}
	return err
}

// examinationRelease is one held examination fault whose released run may now settle: the
// fault, the decision the item waits on, and the run's terminal record when it has one.
type examinationRelease struct {
	f     ItemFault
	d     Decision
	runID string
	rec   *run.Record
}

// examinationReleaseCandidates reads each active examination-release fault that names the
// run the item still waits on, with that run's terminal record. It writes nothing.
func examinationReleaseCandidates(r *store.Reader) ([]examinationRelease, error) {
	faults, err := ReadItemFaults(r)
	if err != nil {
		return nil, err
	}
	var candidates []ItemFault
	for _, f := range faults {
		if f.Reason == ReasonSettleFailed && strings.HasPrefix(f.Detail, examinationReleasedDetailPrefix) {
			candidates = append(candidates, f)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	works, err := readPending(r)
	if err != nil {
		return nil, err
	}
	var out []examinationRelease
	for _, f := range candidates {
		w := works[f.ItemID]
		runID := strings.Fields(strings.TrimPrefix(f.Detail, examinationReleasedDetailPrefix))
		if w == nil || w.Decision.RunRequest == nil || len(runID) == 0 || w.Decision.RunRequest.RunID != runID[0] {
			continue
		}
		rec, err := terminalRecord(r, runID[0])
		if err != nil {
			return nil, err
		}
		out = append(out, examinationRelease{f: f, d: w.Decision, runID: runID[0], rec: rec})
	}
	return out, nil
}

// needsBareRetry reports whether a run that exited 0 and wrote no missing report is the
// pre-fix bare retry shape, the case that needs the git answer bareRetryNow gives.
func needsBareRetry(rec *run.Record) bool {
	return !agentReportMissing(*rec) && rec.State == run.StateExited && rec.ExitCode != nil && *rec.ExitCode == 0
}

// bareRetryKey names the decision fields bareRetryNow reads, so an answer gathered for one
// decision is used only for that decision.
func bareRetryKey(runID string, d Decision) string {
	return fmt.Sprintf("bare\x00%s\x00%s\x00%d\x00%s", runID, d.LaneID, d.NodeIndex, d.NodeBaseSHA)
}

// releaseUndeclaredSucceededSettleFaults clears settle-failed holds that a second finish of
// an already-succeeded run wrote (exec refused the undeclared succeeded -> failed transition).
// Exec now answers that finish with the stored succeeded record and writes nothing, so the
// hold is stale: the run's own record is the settled outcome. A hold whose run did not settle
// succeeded is left in place.
func (l *Loop) releaseUndeclaredSucceededSettleFaults(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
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
		for _, f := range faults {
			if !runhistory.UndeclaredSucceededTransition(f) {
				continue
			}
			rec, err := terminalRecord(tx.Reader(), f.RunID)
			if err != nil {
				return err
			}
			if rec == nil || run.RunMachineStateForRecord(rec.State, rec.ExitCode) != run.RunMachineSucceeded {
				continue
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
			l.reportf("loop: cleared %s hold on %s: the run already settled succeeded\n", f.Reason, f.ItemID)
		}
	}
	return err
}

func isExaminationStoreBusyDetail(detail string) bool {
	if !strings.HasPrefix(detail, ActionJudge+": ") && !strings.HasPrefix(detail, ActionSettle+": ") {
		return false
	}
	return isStoreBusyDetail(detail)
}

// releaseExaminationBusySettleFaults clears settle-failed holds written before
// holdExaminationFailure recognized subprocess SQLITE_BUSY / database-is-locked
// errors (such as `tillr-item` exiting 5 from the verdict program) as transient
// store contention, so the item re-examines and settles without operator action.
func (l *Loop) releaseExaminationBusySettleFaults(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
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
		for _, f := range faults {
			if f.Reason != ReasonSettleFailed || !isExaminationStoreBusyDetail(f.Detail) {
				continue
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
			l.reportf("loop: cleared %s hold on %s: transient store contention during examination is retried automatically\n", f.Reason, f.ItemID)
		}
	}
	return err
}
