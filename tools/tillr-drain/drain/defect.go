package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-drain/internal/unrelatedstop"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// A tooling obstacle names a defective tool: a hung suite, a broken adapter, a missing
// binary. The loop files a defect item for it, the way it files a trunk fixer for a red
// trunk, and the worker's item waits on that item with the tooling as its mover. The defect
// item is identified by the command it names, so a second report of the same command —
// from the same item or another — attaches to the one item and both wait on it.

// holdToolingDefect settles a complete tooling obstacle reported by a filed request or a
// workflow node: it files (or joins) the deduplicated defect item and holds the item behind it.
func (l *Loop) holdToolingDefect(ctx context.Context, d Decision, o Obstacle) error {
	if o.Kind == ObstacleTooling && o.Problem == "" && !IsGeneratedRepair(d.ItemID) && d.RunRequest != nil && l.cfg.Store != "" {
		if wmRes, wmErr := l.checkToolingObstacleMethod(ctx, d.ItemID, d.RunRequest.RunID, o); wmErr != nil {
			return wmErr
		} else if wmRes.AnswerInPlace {
			c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: d.RunRequest.RunID, RefusalDetail: wmRes.Detail, EvidenceKey: wmRes.EvidenceKey}
			return l.refuse(ctx, c, &LoopResult{}, RefusalNoOp)
		} else if wmRes.Matched {
			o = l.augmentObstacleForFailedMethod(o, wmRes.FailureMethodKey, wmRes.ContestedTracked)
		}
	}
	if triage.IsEphemeralToolingCommand(o.Field("COMMAND")) {
		if d.RunRequest == nil {
			return Externalf("ephemeral tooling obstacle needs its reporting run")
		}
		headSHA := ""
		if d.LaneID != "" {
			headSHA = l.headOf(ctx, d.LaneID)
		}
		c := Candidate{
			ItemID:        d.ItemID,
			LaneID:        d.LaneID,
			RunID:         d.RunRequest.RunID,
			HeadSHA:       headSHA,
			RefusalDetail: triage.EphemeralToolingRefusalDetail(o.Field("COMMAND")),
			EvidenceKey:   triage.EphemeralToolingEvidenceKey(o.Field("COMMAND"), o.Field("EVIDENCE")),
		}
		l.reportf("loop: %s named an ephemeral tooling obstacle: no defect item filed, returned to its worker\n", d.ItemID)
		return l.refuse(ctx, c, &LoopResult{}, RefusalNoOp)
	}
	if !l.toolingPathsExistInRepo(o, d.LaneID) {
		if err := l.recordObstacleHold(ctx, d, o); err != nil {
			return err
		}
		l.reportf("loop: %s named a tooling obstacle with paths outside this repository: held for operator\n", d.ItemID)
		return nil
	}
	if l.toolingUnreproducible(o) {
		if err := l.recordObstacleHold(ctx, d, o); err != nil {
			return err
		}
		l.reportf("loop: %s named a tooling obstacle whose command `%s` has no shim-compatible reproduction: held for operator, no defect item filed\n", d.ItemID, o.Field("COMMAND"))
		return nil
	}
	defect, err := l.fileDefectItem(ctx, d.ItemID, o)
	if err != nil {
		return err
	}
	c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: d.RunRequest.RunID}
	if err := l.holdBehindDefect(ctx, c, defect, o.Field("COMMAND")); err != nil {
		return err
	}
	l.reportf("loop: %s named a tooling obstacle: held behind %s\n", d.ItemID, defect)
	return nil
}

func (l *Loop) augmentObstacleForFailedMethod(o Obstacle, methodKey string, contestedTracked bool) Obstacle {
	fields := make(map[string]string, len(o.Fields)+1)
	for k, v := range o.Fields {
		fields[k] = v
	}
	if methodKey != "" {
		note := fmt.Sprintf("Recorded working method %s was present in the run's brief and did not resolve this failure", methodKey)
		if ev := strings.TrimSpace(fields["EVIDENCE"]); ev != "" {
			fields["EVIDENCE"] = ev + "; " + note
		} else {
			fields["EVIDENCE"] = note
		}
	}
	if contestedTracked {
		wmFile := l.postLandingSettings().WorkingMethods.File
		if wmFile == "" {
			wmFile = "config/tillr/working-methods.md"
		}
		if p := strings.TrimSpace(fields["PATHS"]); p != "" {
			fields["PATHS"] = p + ", " + wmFile
		} else {
			fields["PATHS"] = wmFile
		}
	}
	o.Fields = fields
	return o
}

// isTillrBinaryCommand reports whether a tooling obstacle COMMAND invokes one of
// tillr's own binaries (such as tillr-land or tillr-gate).
func isTillrBinaryCommand(command string) bool {
	for _, f := range strings.Fields(command) {
		if strings.Contains(f, "=") && !strings.HasPrefix(f, "-") && !strings.HasPrefix(f, "/") {
			continue
		}
		switch filepath.Base(f) {
		case "tillr", "tillr-land", "tillr-gate", "tillr-drain", "tillr-loop",
			"tillr-item", "tillr-run", "tillr-watch", "tillr-store", "tillr-view":
			return true
		}
		return false
	}
	return false
}

// repoHasTillrSource reports whether root contains tillr's own source tree
// (tools/tillr/go.mod or tools/tillr-land/).
func repoHasTillrSource(root string) bool {
	if root == "" {
		return false
	}
	return invariants.IsTillrSourceRepo(root) || existingInDir(root, "tools/tillr-land")
}

// isTillrUnrelatedStop reports whether an unrelated-failure dispatch stop belongs
// to tillr's own landing/gate machinery rather than the operated repository.
func isTillrUnrelatedStop(s unrelatedstop.Stop) bool {
	if s.Stage == "land" {
		return true
	}
	for _, bin := range []string{"tillr-land", "tillr-gate", "tillr-loop", "tillr-drain"} {
		if strings.Contains(s.Error, bin) {
			return true
		}
	}
	return false
}

// toolingPathsExistInRepo reports whether a tooling obstacle belongs to the operated
// repository: its command must not name an external tillr binary in a consumer repo
// (one without tillr's own source tree), and every path named in o's PATHS field must
// exist in the lane worktree or l.cfg.Root. When neither directory is configured, it
// returns true so unit tests without a checkout still exercise defect filing.
func (l *Loop) toolingPathsExistInRepo(o Obstacle, laneID string) bool {
	target := ""
	if laneID != "" {
		target = l.laneTarget(laneID)
	}
	if target == "" && l.cfg.Root == "" {
		return true
	}
	if isTillrBinaryCommand(o.Field("COMMAND")) && !repoHasTillrSource(l.cfg.Root) && !repoHasTillrSource(target) {
		return false
	}
	paths := o.List("PATHS")
	if len(paths) == 0 {
		return true
	}
	for _, p := range paths {
		if !existingInDir(target, p) && !existingInDir(l.cfg.Root, p) {
			return false
		}
	}
	return true
}

// toolingUnreproducible reports whether a tooling obstacle's command has no shim-compatible
// reproduction in the repository, so a defect item for it could never be satisfied by a build
// lane. A command tied to a repository PATHS entry is itself the reproduction. Other such
// obstacles are escalated to the operator instead of filed. Without a configured checkout
// there is no tree to derive a reproduction from, so nothing is escalated.
func (l *Loop) toolingUnreproducible(o Obstacle) bool {
	if triage.ToolingCommandMatchesRepoPath(o.Field("COMMAND"), o.List("PATHS")) {
		return false
	}
	return l.cfg.Root != "" && triage.NoShimReproduction(l.cfg.Root, o.Field("COMMAND"), o.Field("EVIDENCE"))
}

// fileDefectItem files the defect item a tooling obstacle names, or attaches the report to
// the open one for the same command: the fence widens to the newly named paths and the
// criterion keeps its first evidence. A landed defect item for the command is reopened by
// nothing; a second report against it files nothing and the item waits on it as landed,
// which the release rule then releases.
func (l *Loop) fileDefectItem(ctx context.Context, reporter string, o Obstacle) (string, error) {
	if problem := run.ToolingObstacleCommandProblem(o.Field("COMMAND")); problem != "" {
		return "", Externalf("%s", problem)
	}
	command := strings.Join(strings.Fields(o.Field("COMMAND")), " ")
	paths := o.List("PATHS")
	sort.Strings(paths)
	id := DefectItemIDFor(command, paths)
	payload, err := json.Marshal(map[string]any{
		"item_id":       id,
		"title":         "make `" + clip(command, 80) + "` work",
		"state":         StateInQueue,
		"blocked_by":    []string{},
		"rank":          TrunkFixerRank,
		"allowed_paths": paths,
		"seat":          TrunkFixerSeat,
		"criteria": []map[string]string{{
			"criterion_id": DefectCriterion,
			"text":         defectCriterionIn(l.cfg.Root, command, o.Field("EVIDENCE"), reporter),
			"state":        "not-done",
		}},
	})
	if err != nil {
		return "", Internalf("encoding the defect item: %v", err)
	}
	env := record.Envelope{
		RecordVersion: 1,
		Kind:          item.RecordKind,
		ID:            "item-" + id,
		Producer:      record.Producer{System: "tillr", Utility: Utility, Version: Version},
		CreatedAt:     l.cfg.Now().UTC(),
		Payload:       payload,
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return "", Incompatiblef("%v", err)
	}
	defer s.Close()
	created := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var state, fence string
		scanErr := tx.QueryRow(`SELECT state, COALESCE(allowed_paths, '[]') FROM items WHERE item_id = ?`, id).Scan(&state, &fence)
		switch {
		case scanErr == nil:
			declared, err := definition.ForReader(tx.Reader())
			if err != nil {
				return err
			}
			if finishedState(declared.Parsed, state) {
				return nil
			}
			var old []string
			if err := json.Unmarshal([]byte(fence), &old); err != nil {
				return err
			}
			// OQ-TSM1 (R-VO2): do not widen per-item allowed_paths on existing items.
			return appendEffect(tx, FixerAttachedKind, id, map[string]any{"item_id": id, "defect_item": id, "reporter": reporter, "kept_candidate": false}, l.cfg.Now())
		case errors.Is(scanErr, sql.ErrNoRows):
			declared, err := definition.ForReader(tx.Reader())
			if err != nil {
				return err
			}
			rows, qErr := tx.Query(`
				SELECT i.item_id, i.state, COALESCE(i.allowed_paths, '[]'), COALESCE(c.text, '')
				FROM items i
				LEFT JOIN item_criteria c ON c.item_id = i.item_id AND c.criterion_id = ?
				WHERE i.item_id LIKE ?
				ORDER BY i.updated_at ASC, i.item_id ASC`,
				DefectCriterion, DefectItemPrefix+"%")
			if qErr != nil {
				return readFailure(qErr)
			}
			type openDefect struct {
				itemID, state, fence, criterion string
			}
			var candidates []openDefect
			for rows.Next() {
				var d openDefect
				if sErr := rows.Scan(&d.itemID, &d.state, &d.fence, &d.criterion); sErr != nil {
					rows.Close()
					return readFailure(sErr)
				}
				candidates = append(candidates, d)
			}
			if rErr := rows.Err(); rErr != nil {
				rows.Close()
				return readFailure(rErr)
			}
			rows.Close()
			evidence := o.Field("EVIDENCE")
			for _, d := range candidates {
				if finishedState(declared.Parsed, d.state) {
					continue
				}
				var old []string
				if err := json.Unmarshal([]byte(d.fence), &old); err != nil {
					continue
				}
				oldCmd, oldEvidence, ok := triage.ExtractDefectCommandAndEvidence(d.criterion)
				if !ok || !triage.SameToolingDefect(oldCmd, old, oldEvidence, command, paths, evidence) {
					continue
				}
				// OQ-TSM1 (R-VO2): do not widen per-item allowed_paths on existing items.
				id = d.itemID
				return appendEffect(tx, FixerAttachedKind, d.itemID, map[string]any{"item_id": d.itemID, "defect_item": d.itemID, "reporter": reporter, "kept_candidate": false}, l.cfg.Now())
			}
		default:
			return readFailure(scanErr)
		}
		if _, err := item.ApplyFiledAsRepair(ctx, tx, env, Utility, cutoffadmission.RepairDefect); err != nil {
			return err
		}
		created = true
		return nil
	})
	if err != nil {
		return "", classifyWrite(err)
	}
	if created {
		l.reportf("loop: filed %s for the tooling defect %s reported (fence %s)\n", id, reporter, strings.Join(paths, ", "))
	}
	return id, nil
}

// holdBehindDefect records the tooling refusal and holds the item blocked on its defect
// item, with the tooling as mover.
func (l *Loop) holdBehindDefect(ctx context.Context, c Candidate, defectID, command string) error {
	trunkTip := ""
	if l.cfg.Root != "" {
		trunkTip, _ = l.revParse(ctx, l.cfg.Root, l.trunkRef())
	}
	baseSHA := c.BaseSHA
	if baseSHA == "" {
		baseSHA = trunkTip
	}
	payload := refusalPayload{
		Step: RefusalToolingDefect, ItemID: c.ItemID, LaneID: c.LaneID, TickID: c.TickID,
		DefectItem: defectID, Detail: "tooling defect: " + command,
		BaseSHA: baseSHA, TrunkBefore: trunkTip,
	}
	payload.RefusalCauses = computeRefusalCauses(payload)
	l.attachRepairedChecks(ctx, &payload)
	if err := appendJudgment(ctx, l.cfg.Store, RefusalKind, "run", c.RunID, payload, l.cfg.Now().UTC()); err != nil {
		return err
	}
	if err := l.writeBlockedByEdge(ctx, c.ItemID, defectID); err != nil {
		return err
	}
	if err := l.cfg.Steps.ItemState(ctx, c.ItemID, c.RunID, StateBlocked, item.WaitingOn{Waiter: "item:" + defectID, Reason: RefusalToolingDefect + ": " + clip(command, 200)}); err != nil {
		return err
	}
	l.runLifecycleHooks(context.WithoutCancel(ctx), LifecycleHookBlocked, c.ItemID, StateBlocked, "")
	return nil
}

// writeBlockedByEdge records that the item is blocked by the defect item in item_edges, so the
// wait is a scheduling edge as well as a waiter. It is idempotent, and it records nothing when
// the defect item would reach the waiter (a cycle).
func (l *Loop) writeBlockedByEdge(ctx context.Context, itemID, defectID string) error {
	if itemID == defectID {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return Incompatiblef("%v", err)
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM items WHERE item_id IN (?, ?)`, itemID, defectID).Scan(&n); err != nil {
			return err
		}
		if n != 2 {
			return nil
		}
		if err := tx.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id = ? AND blocked_by = ? AND COALESCE(NULLIF(kind, ''), ?) != 'derived_from'`, defectID, itemID, item.EdgeKindBlockedBy).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
		_, err := tx.Exec(`INSERT OR IGNORE INTO item_edges (item_id, blocked_by, kind) VALUES (?, ?, ?)`, itemID, defectID, item.EdgeKindAfter)
		return err
	})
	if err != nil {
		return classifyWrite(err)
	}
	return nil
}

// checkInvariants checks the state the drain owns when it starts and when a run settles,
// repairs drain-owned dead-PID missing worktree registrations on startup per OQ-OD1
// (Option A) while still filing a deduplicated defect item, and routes remaining findings
// between deduplicated defect items and operator alerts per D-OD8. A failure to check,
// repair, or route is reported and never stops the loop, because the check observes the
// loop rather than serving it.
func (l *Loop) checkInvariants(ctx context.Context, when string) {
	if ctx.Err() != nil {
		return
	}
	l.mu.Lock()
	offered := l.stageLaunch.OfferedItems()
	held := make(map[string]bool, len(l.held))
	for id := range l.held {
		held[id] = true
	}
	l.mu.Unlock()
	now := l.cfg.Now()
	owned := []string{l.cfg.LaneRoot, filepath.Join(l.cfg.Root, ".tillr")}
	filing := invariants.Filing{
		Store: l.cfg.Store, Prefix: DefectItemPrefix, Rank: TrunkFixerRank, Seat: TrunkFixerSeat,
		Utility: Utility, Version: Version, Now: now, RepairKind: cutoffadmission.RepairDefect,
		SeatMapped: func(seat string) bool {
			p := l.currentPolicy()
			return p == nil || len(p.SeatList(seat)) != 0
		},
	}
	// A definition that skips Git has no worktree registrations to check: leave Git
	// unset so the worktree check answers without running it.
	invariantGit := boundaryGit
	if l.nonLanding {
		invariantGit = nil
	}
	if when == "startup" && invariantGit != nil {
		repaired, err := invariants.RepairStartupDeadWorktreeLocks(ctx, invariants.RepairEnv{
			Root:     l.cfg.Root,
			Owned:    owned,
			Git:      invariantGit,
			WithLock: withWorktreeRegistryLock,
		})
		if err != nil {
			l.reportf("loop: startup dead-lock repair failed: %v\n", err)
		}
		if len(repaired) > 0 {
			var defectViolations []invariants.Violation
			for _, rep := range repaired {
				l.reportf("loop: startup cleared stale dead-holder worktree registration %s (lock %q, pid %d)\n", rep.Path, rep.Lock, rep.PID)
				defectViolations = append(defectViolations, invariants.Violation{
					Kind:     invariants.KindLockDead,
					Subject:  rep.Path,
					Observed: fmt.Sprintf("missing worktree registration locked %q; process %d is not running (cleared on startup)", rep.Lock, rep.PID),
				})
			}
			if invariants.IsTillrSourceRepo(l.cfg.Root) {
				filed, fErr := invariants.File(ctx, filing, defectViolations)
				if fErr != nil {
					l.reportf("loop: filing defect for cleared dead-holder worktree failed: %v\n", fErr)
				} else {
					for _, f := range filed {
						if f.Created {
							l.reportf("loop: filed defect %s for cleared dead-holder worktree %s\n", f.ItemID, f.Violation.Subject)
						}
					}
				}
			}
		}
	}
	violations, err := invariants.Check(ctx, invariants.Env{
		Root: l.cfg.Root, LaneRoot: l.cfg.LaneRoot, Owned: owned,
		Store: l.cfg.Store, Now: now, Startup: when == "startup", Held: held, Offered: offered,
		Git: invariantGit, Holders: boundary.HoldersOfWorktree,
	})
	if err != nil {
		l.reportf("loop: invariant check at %s could not run: %v\n", when, err)
		return
	}
	l.mu.Lock()
	active := l.invariantTracker.Filter(violations)
	l.mu.Unlock()
	routed, err := invariants.Route(ctx, invariants.Routing{
		Root:         l.cfg.Root,
		ManagedKinds: invariants.CheckKinds,
		Filing:       filing,
	}, active)
	if err != nil {
		l.reportf("loop: invariant routing at %s failed: %v\n", when, err)
		return
	}
	for _, f := range routed.Filed {
		if f.Created || len(f.Waiting) > 0 {
			l.reportf("loop: invariant %s violated (%s): %s; defect %s, waited on by %s\n", f.Violation.Kind, f.Violation.Subject, f.Violation.Observed, f.ItemID, strings.Join(f.Waiting, ", "))
		}
	}
	for _, a := range routed.Alerted {
		l.reportf("loop: invariant %s violated (%s): %s; alert emitted\n", a.Kind, a.Subject, a.Observed)
	}
	for _, c := range routed.Cleared {
		l.reportf("loop: invariant %s cleared (%s)\n", c.Kind, c.Subject)
	}
}

// fileUnrelatedFailureStop files the one defect item for a failure that holds two items
// whose allowed paths share nothing, and says that dispatch is stopped. The planner holds
// each new dispatch behind that item; landing it ends the stop on the next pass. A third
// item held by the same failure joins the same item and files nothing.
func (l *Loop) fileUnrelatedFailureStop(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		return err
	}
	var stop *unrelatedstop.Stop
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		if pilot, err := runtimeconfig.ReadDispatchPilotFromReader(r); err != nil || pilot != nil {
			return err
		}
		stop, err = unrelatedstop.Find(ctx, r)
		return err
	})
	s.Close()
	if err != nil || stop == nil || stop.Filed {
		return err
	}
	if l.cfg.Root != "" && !repoHasTillrSource(l.cfg.Root) && isTillrUnrelatedStop(*stop) {
		l.reportf("loop: %s (external tillr tooling fault in consumer repo; not filing repo defect item)\n", stop.Line())
		return nil
	}
	created, err := unrelatedstop.File(ctx, unrelatedstop.Filing{Store: l.cfg.Store, Rank: TrunkFixerRank, Seat: TrunkFixerSeat, Utility: Utility, Version: Version, Now: l.cfg.Now()}, *stop)
	if created {
		l.reportf("loop: %s\n", stop.Line())
	}
	return err
}
