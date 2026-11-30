package drain

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// workerContract answers whether a run is a worker's under the obstacle contract
// (obstacle.go): a build-seat run of an item, not a design answer, a comment desk, or a
// command node.
func workerContract(d Decision, req run.Request) bool {
	return req.Backend != "command" && d.BlockConflict == nil && !item.IsCommentItem(req.ItemID) && (d.Seat == "" || d.Seat == "build")
}

// laneAttempted answers whether a run left an attempt in its lane: a commit off the base, or
// an uncommitted change. A read failure counts as an attempt, so a git fault never turns a
// stated obstacle into a missing output.
func (l *Loop) laneAttempted(ctx context.Context, lane, mainSHA string) bool {
	if l.headOf(ctx, lane) != l.settleBase(lane, mainSHA) {
		return true
	}
	paths, err := l.uncommittedPaths(ctx, l.laneTarget(lane))
	return err != nil || len(paths) > 0
}

// routeObstacle takes a complete obstacle the loop acts on itself: delivery, trunk, tooling and seat.
// It answers false for a kind the blocked route takes (reportedBlock): access holds directly for
// the owner with no design run, and definition and owner go to the design seat, or to the owner
// for a generated repair item, and so do a generated item's tooling obstacle and a seat obstacle
// past the end of the escalation list.
func (l *Loop) routeObstacle(ctx context.Context, d Decision, req run.Request, lane, tick, mainSHA string, o Obstacle, result *LoopResult) (laneOutcome, bool) {
	if o.Kind == ObstacleDelivery && o.Problem == "" {
		target := l.laneTarget(lane)
		c := Candidate{ItemID: req.ItemID, LaneID: lane, RunID: req.RunID, TickID: tick, Worktree: target, BaseRef: l.lanePatchRef(lane), BaseSHA: l.settleBase(lane, mainSHA), HeadSHA: l.headOf(ctx, lane)}
		_, retained, err := l.settleDeliveryObstacle(ctx, c, d, o, result, false)
		if err != nil {
			return laneOutcome{err: err}, true
		}
		return laneOutcome{stop: retained}, true
	}
	if !IsGeneratedItem(req.ItemID) {
		if words, err := requestWordsFor(ctx, l.cfg.Store, req.ItemID); err == nil && words != nil {
			return laneOutcome{}, false
		}
	}
	target := l.laneTarget(lane)
	head := l.headOf(ctx, lane)
	candidate := Candidate{ItemID: req.ItemID, LaneID: lane, RunID: req.RunID, TickID: tick, Worktree: target, BaseRef: l.lanePatchRef(lane), BaseSHA: l.settleBase(lane, mainSHA), HeadSHA: head}
	if IsTrunkFixer(req.ItemID) {
		if resolved, err := l.resolveKeptProvedFixer(ctx, req.ItemID); err != nil {
			return laneOutcome{err: err}, true
		} else if resolved {
			l.forgetSegment(req.RunID)
			return laneOutcome{stop: l.abandon(ctx, lane, req.RunID, head, "resolved elsewhere: rerun passed")}, true
		}
	}
	returnToWorker := func(detail, key string) laneOutcome {
		candidate.RefusalDetail, candidate.EvidenceKey = detail, key
		if err := l.refuse(ctx, candidate, result, RefusalNoOp); err != nil {
			return laneOutcome{err: err}
		}
		l.forgetSegment(req.RunID)
		return laneOutcome{stop: l.abandon(ctx, lane, req.RunID, head, "returned to its worker: "+o.Kind+" obstacle")}
	}
	switch o.Kind {
	case ObstacleTrunk:
		if IsTrunkFixer(req.ItemID) {
			return returnToWorker(missingOutputDetail("this item is the trunk's repair, so a red trunk is its work and `trunk` is not an obstacle open to it"), ""), true
		}
		if IsRemoteSyncItem(req.ItemID) {
			return returnToWorker(missingOutputDetail("this item is the remote-sync conflict repair, so `trunk` is not an obstacle open to it"), ""), true
		}
		checks := o.trunkChecks()
		if len(checks) == 0 {
			classified, err := l.classifyTrunkObstacle(ctx, o)
			if err != nil {
				return laneOutcome{err: err}, true
			}
			if classified.Kind == trunkObstaclePlainCommand {
				holdDecision := d
				if holdDecision.NodeBaseSHA == "" {
					holdDecision.NodeBaseSHA = candidate.BaseSHA
				}
				if holdDecision.LaneID == "" {
					holdDecision.LaneID = lane
				}
				if holdDecision.RunRequest == nil {
					reqCopy := req
					holdDecision.RunRequest = &reqCopy
				}
				if err := l.recordObstacleHold(ctx, holdDecision, o); err != nil {
					return laneOutcome{err: err}, true
				}
				return laneOutcome{stop: l.abandonFromBase(ctx, lane, req.RunID, head, candidate.BaseSHA, "trunk obstacle outside gate checks: held for operator")}, true
			}
			l.reportf("loop: %s named an invalid trunk obstacle (%s): returned to its worker\n", req.ItemID, formatInvalidTrunkObstacle(classified.Entries, classified.Rejected))
			return returnToWorker(invalidTrunkObstacleDetail(o, classified.Rejected...), ""), true
		}
		// The replay runs in a scratch worktree of its own and holds no store transaction;
		// it holds this lane only because a refuted claim continues this lane's session.
		gate := GateOutcome{FailingChecks: checks}
		reading, err := l.trunkAlreadyRed(ctx, candidate, gate)
		red := reading.Red
		if err == nil && reading.Confirmed {
			gate.CheckLogs = preferReplayCheckLogs(gate.CheckLogs, reading.CheckLogs)
			var held bool
			if held, err = l.acquitRedWithPaths(ctx, &candidate, gate, reading.RedSHA, red, nil, result); err == nil {
				if !held {
					head = candidate.HeadSHA
					l.reportf("loop: %s named a trunk obstacle whose culprit landing was reverted; returned to its worker\n", req.ItemID)
					return returnToWorker(candidate.RefusalDetail+" "+ObstacleContract, ""), true
				}
				l.reportf("loop: %s named a trunk obstacle the replay confirmed on %s: held behind the trunk repair\n", req.ItemID, shortSHA(reading.RedSHA))
				return laneOutcome{stop: l.abandonFromBase(ctx, lane, req.RunID, head, candidate.BaseSHA, "trunk obstacle confirmed on the base")}, true
			}
		}
		if err == nil && reading.RepairedAt != "" {
			// The checks are red only on the base this run started from: the trunk is
			// repaired at its tip. The same session continues, on the tip.
			if recErr := recordTrunkRepair(ctx, l.cfg.Root, reading.RepairedAt, "trunk repaired at "+shortSHA(reading.RepairedAt)); recErr != nil {
				l.reportf("loop: %s trunk repair at %s not recorded: %v\n", req.ItemID, shortSHA(reading.RepairedAt), recErr)
			}
			oldBase := candidate.BaseSHA
			moved, moveErr := l.moveLaneOntoTip(ctx, lane, head, reading.RepairedAt)
			if moveErr != nil {
				return laneOutcome{err: moveErr}, true
			}
			if moved != "" {
				head, candidate.HeadSHA, candidate.BaseSHA = moved, moved, reading.RepairedAt
			}
			l.reportf("loop: %s named a trunk obstacle red only on its base %s; the trunk is repaired at %s: returned to its worker\n", req.ItemID, shortSHA(oldBase), shortSHA(reading.RepairedAt))
			return returnToWorker(repairedAtTipDetail(checks, oldBase, reading.RepairedAt, moved)+" "+ObstacleContract, ""), true
		}
		saw := "red: " + strings.Join(red, ", ")
		if len(red) == 0 {
			saw = "none of them red"
		}
		if err != nil {
			saw = "the replay or the repair filing failed: " + err.Error()
		} else if _, known := l.cfg.Steps.(ReplayStep); !known {
			saw = "this loop has no replay step, so the claim cannot be confirmed"
		}
		base := candidate.BaseSHA
		note := ""
		if claimed := o.Field("BASE"); claimed != "" && !strings.HasPrefix(base, claimed) && !strings.HasPrefix(claimed, base) {
			note = fmt.Sprintf(" The report named base %s; this run's base is %s, which is the one replayed.", claimed, shortSHA(base))
		}
		l.reportf("loop: %s named a trunk obstacle the base replay did not confirm (%s): returned to its worker\n", req.ItemID, saw)
		return returnToWorker(fmt.Sprintf("The run's trunk obstacle named checks %s. Replayed on this run's base %s, the loop found %s, so the failure is not the trunk's: it is this change's to repair, or the ids are not gate check ids the replay knows.%s A failing test within your own fence, including in a fork checkout, is work to continue. Continue the work and commit. %s", strings.Join(checks, ", "), shortSHA(base), saw, note, ObstacleContract), ""), true
	case ObstacleTooling:
		if IsGeneratedRepair(req.ItemID) {
			return laneOutcome{}, false
		}
		defect, err := l.fileDefectItem(ctx, req.ItemID, o)
		if err != nil {
			return laneOutcome{err: err}, true
		}
		if err := l.holdBehindDefect(ctx, candidate, defect, o.Field("COMMAND")); err != nil {
			return laneOutcome{err: err}, true
		}
		l.reportf("loop: %s named a tooling obstacle: held behind %s\n", req.ItemID, defect)
		return laneOutcome{stop: l.abandonFromBase(ctx, lane, req.RunID, head, candidate.BaseSHA, "tooling obstacle: waits on "+defect)}, true
	case ObstacleSeat:
		next, err := l.escalateSeat(ctx, req.ItemID, req.RunID, d.Seat, req.Backend)
		if err != nil {
			return laneOutcome{err: err}, true
		}
		if next == "" {
			return laneOutcome{}, false
		}
		l.reportf("loop: %s named a seat obstacle on %s: its next run is a fresh run on %s\n", req.ItemID, req.Backend, next)
		return returnToWorker(fmt.Sprintf("The run on backend %s named a seat obstacle, so this item moves to backend %s for every later run until it lands, and that run starts fresh with this record. Tried: %s Missing: %s The previous run's work is kept as described below; reuse what is sound. %s", req.Backend, next, o.Field("TRIED"), o.Field("MISSING"), ObstacleContract), "seat:"+req.Backend), true
	}
	return laneOutcome{}, false
}

// settleDeliveryObstacle settles a complete `OBSTACLE: delivery` from a writing run, a
// single worker's or a workflow node's (node). A delivery that does not apply goes back to
// the same worker as a no-op refusal naming why. A valid one preserves the repository run's
// work, records the fork delivery decision ("both" when work was preserved, fork first),
// clears the repository workflow selection and the lane's session so the fork piece starts
// fresh in its own checkout, and releases the lane. It answers the lane's retained stop, if any.
func (l *Loop) settleDeliveryObstacle(ctx context.Context, c Candidate, d Decision, o Obstacle, result *LoopResult, node bool) (bool, string, error) {
	if o.Kind != ObstacleDelivery || o.Problem != "" {
		return false, "", nil
	}
	recorded, err := l.recordedDelivery(ctx, c.ItemID)
	if err != nil {
		return true, "", err
	}
	known, err := deliveryCatalog(l.cfg.Root)
	if err != nil {
		return true, "", err
	}
	dc := boundary.DeliveryObstacleCase{Fork: o.Field("FORK"), Known: known, GeneratedRepair: IsGeneratedRepair(c.ItemID), ForkStaged: l.laneForkTarget(c.LaneID) != "", Recorded: recorded}
	outcome := func(name string) error {
		if node {
			return l.nodeOutcome(ctx, d, name)
		}
		return nil
	}
	if problem := dc.Problem(); problem != "" {
		if err := outcome("refused"); err != nil {
			return true, "", err
		}
		c.RefusalDetail = missingOutputDetail("the delivery obstacle does not apply: " + problem)
		if err := l.refuse(ctx, c, result, RefusalNoOp); err != nil {
			return true, "", err
		}
		l.forgetSegment(c.RunID)
		if stop := l.abandon(ctx, c.LaneID, c.RunID, c.HeadSHA, "returned to its worker: delivery obstacle does not apply"); stop != "" || !node {
			return true, stop, nil
		}
		return true, "", l.markExamined(ctx, d)
	}
	paths, err := l.uncommittedPaths(ctx, c.Worktree)
	if err != nil {
		return true, "", err
	}
	preserved := c.HeadSHA != c.BaseSHA || len(paths) > 0
	if err := outcome("blocked"); err != nil {
		return true, "", err
	}
	l.forgetSegment(c.RunID)
	if stop := l.abandonFromBase(ctx, c.LaneID, c.RunID, c.HeadSHA, c.BaseSHA, "delivery obstacle: restaged onto fork "+dc.Fork); stop != "" {
		return true, stop, nil
	}
	if err := l.recordDeliveryRestage(ctx, c.ItemID, dc.Decision(preserved)); err != nil {
		return true, "", err
	}
	if err := os.Remove(filepath.Join(l.laneDirPath(c.LaneID), SessionIDFile)); err != nil && !os.IsNotExist(err) {
		return true, "", err
	}
	l.reportf("loop: %s named a delivery obstacle: restaged onto fork %s\n", c.ItemID, dc.Fork)
	if node {
		return true, "", l.markExamined(ctx, d)
	}
	return true, "", nil
}

// recordDeliveryRestage appends the delivery decision and drops the repository run's
// workflow selection, so the next pass plans the fork delivery from a clean graph.
func (l *Loop) recordDeliveryRestage(ctx context.Context, itemID string, delivery deliveryDecision) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := appendEffectOn(tx, deliveryDecisionKind, "item", itemID, delivery, l.cfg.Now().UTC()); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE workflow_selections SET judge_graph='' WHERE item_id=?`, itemID)
		return err
	})
}
