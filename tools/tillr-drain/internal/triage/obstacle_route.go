package triage

import (
	"context"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

// RouteInput carries the loop-free fields needed by RouteObstacle.
type RouteInput struct {
	ItemID                string
	LaneID                string
	RunID                 string
	TickID                string
	Seat                  string
	Backend               string
	BaseSHA               string
	HeadSHA               string
	Obstacle              Obstacle
	HasReplayStep         bool
	DecoupleHeavyFailures bool
}

// TrunkRedReading summarizes the replay reading for a trunk obstacle claim.
type TrunkRedReading struct {
	Confirmed  bool
	RedSHA     string
	Red        []string
	RepairedAt string
	CheckLogs  map[string]string
}

// RouteOutcome is the result of RouteObstacle.
type RouteOutcome struct {
	Stop    string
	Err     error
	Handled bool
	Refused bool
}

// RouteDeps provides the loop-coupled callbacks required by RouteObstacle.
type RouteDeps struct {
	HasRequestWords           func(ctx context.Context, itemID string) bool
	ResolveKeptFixer          func(ctx context.Context, itemID string) (bool, error)
	ForgetSegment             func(runID string)
	Abandon                   func(ctx context.Context, laneID, runID, headSHA, reason string) string
	AbandonFromBase           func(ctx context.Context, laneID, runID, headSHA, baseSHA, reason string) string
	RefuseNoOp                func(ctx context.Context, headSHA, detail, key string) error
	ClassifyTrunkObstacle     func(ctx context.Context, o Obstacle) (TrunkObstacleCheck, error)
	RecordObstacleHold        func(ctx context.Context, o Obstacle) error
	ReplayTrunkChecks         func(ctx context.Context, checks []string) (TrunkRedReading, error)
	AcquitRedWithPaths        func(ctx context.Context, checks []string, reading TrunkRedReading) (held bool, newHead, refusalDetail string, err error)
	HoldForOpenTestFix        func(ctx context.Context, checks []string, reading TrunkRedReading) (bool, error)
	RecordTrunkRepair         func(ctx context.Context, repairedAt, note string) error
	MoveLaneOntoTip           func(ctx context.Context, laneID, headSHA, repairedAt string) (string, error)
	RepairedAtTipDetail       func(checks []string, oldBase, repairedAt, moved string) string
	FileDefectItem            func(ctx context.Context, reporter string, o Obstacle) (string, error)
	HoldBehindDefect          func(ctx context.Context, defectID, command string) error
	ToolingPathsExist         func(ctx context.Context, o Obstacle) bool
	ToolingUnreproducible     func(ctx context.Context, o Obstacle) bool
	AreHeavyPostMergeChecks   func(ctx context.Context, checks []string) (bool, error)
	FileBestEffortHeavyRepair func(ctx context.Context, baseSHA string, checks []string, evidence string) error
	Reportf                   func(format string, args ...any)
}

// RouteObstacle takes a complete obstacle the loop acts on itself: trunk and tooling.
// It answers Handled=false for a kind the blocked route takes (reportedBlock): access holds directly for
// the owner with no design run, and definition, owner, and tested seat obstacles go to the design seat,
// or to the owner for a generated repair item, and so does a generated item's tooling obstacle.
func RouteObstacle(ctx context.Context, in RouteInput, deps RouteDeps) RouteOutcome {
	o := in.Obstacle
	head := in.HeadSHA
	returnToWorker := func(detail, key string) RouteOutcome {
		if err := deps.RefuseNoOp(ctx, head, detail, key); err != nil {
			return RouteOutcome{Err: err, Handled: true}
		}
		deps.ForgetSegment(in.RunID)
		return RouteOutcome{Stop: deps.AbandonFromBase(ctx, in.LaneID, in.RunID, head, in.BaseSHA, "returned to its worker: "+o.Kind+" obstacle"), Handled: true, Refused: true}
	}
	isRequest := !IsGeneratedItem(in.ItemID) && deps.HasRequestWords(ctx, in.ItemID)
	if isRequest {
		if o.Kind != ObstacleTrunk || !in.DecoupleHeavyFailures || deps.AreHeavyPostMergeChecks == nil {
			return RouteOutcome{}
		}
		checks := o.TrunkChecks()
		if len(checks) == 0 && deps.ClassifyTrunkObstacle != nil {
			classified, err := deps.ClassifyTrunkObstacle(ctx, o)
			if err != nil {
				return RouteOutcome{Err: err, Handled: true}
			}
			if classified.Kind != TrunkObstacleProofChecks {
				return RouteOutcome{}
			}
			checks = classified.ProofChecks
			o = o.WithEvidence(classified.Evidence)
		}
		allHeavy, err := deps.AreHeavyPostMergeChecks(ctx, checks)
		if err != nil {
			return RouteOutcome{Err: err, Handled: true}
		}
		if !allHeavy {
			return RouteOutcome{}
		}
		if deps.FileBestEffortHeavyRepair != nil {
			if repErr := deps.FileBestEffortHeavyRepair(ctx, in.BaseSHA, checks, o.Field("EVIDENCE")); repErr != nil {
				return RouteOutcome{Err: repErr, Handled: true}
			}
		}
		deps.Reportf("loop: %s named decoupled heavy check(s) (%s) in normal mode: filed best-effort heavy repair and returned to its worker\n", in.ItemID, strings.Join(checks, ", "))
		return returnToWorker(fmt.Sprintf("The named check(s) (%s) are decoupled post-merge heavy checks and do not block ordinary landing in normal mode; continue and commit your change. %s", strings.Join(checks, ", "), ObstacleContract), "")
	}
	if drainmodel.IsTrunkFixer(in.ItemID) {
		if resolved, err := deps.ResolveKeptFixer(ctx, in.ItemID); err != nil {
			return RouteOutcome{Err: err, Handled: true}
		} else if resolved {
			deps.ForgetSegment(in.RunID)
			return RouteOutcome{Stop: deps.AbandonFromBase(ctx, in.LaneID, in.RunID, head, in.BaseSHA, "resolved elsewhere: rerun passed"), Handled: true}
		}
	}
	switch o.Kind {
	case ObstacleTrunk:
		if drainmodel.IsTrunkFixer(in.ItemID) {
			return returnToWorker(MissingOutputDetail("this item is the trunk's repair, so a red trunk is its work and `trunk` is not an obstacle open to it"), "")
		}
		if drainmodel.IsRemoteSyncItem(in.ItemID) {
			return returnToWorker(MissingOutputDetail("this item is the remote-sync conflict repair, so `trunk` is not an obstacle open to it"), "")
		}
		checks := o.TrunkChecks()
		if len(checks) == 0 {
			classified, err := deps.ClassifyTrunkObstacle(ctx, o)
			if err != nil {
				return RouteOutcome{Err: err, Handled: true}
			}
			switch classified.Kind {
			case TrunkObstaclePlainCommand:
				if err := deps.RecordObstacleHold(ctx, o); err != nil {
					return RouteOutcome{Err: err, Handled: true}
				}
				return RouteOutcome{Stop: deps.AbandonFromBase(ctx, in.LaneID, in.RunID, head, in.BaseSHA, "trunk obstacle outside gate checks: held for operator"), Handled: true}
			case TrunkObstacleProofChecks:
				checks = classified.ProofChecks
				o = o.WithEvidence(classified.Evidence)
			default:
				deps.Reportf("loop: %s named an invalid trunk obstacle (%s): returned to its worker\n", in.ItemID, FormatInvalidTrunkObstacle(classified.Entries, classified.Rejected))
				return returnToWorker(InvalidTrunkObstacleDetail(o, classified.Rejected...), "")
			}
		}
		if in.DecoupleHeavyFailures && deps.AreHeavyPostMergeChecks != nil {
			allHeavy, heavyErr := deps.AreHeavyPostMergeChecks(ctx, checks)
			if heavyErr != nil {
				return RouteOutcome{Err: heavyErr, Handled: true}
			}
			if allHeavy {
				if deps.FileBestEffortHeavyRepair != nil {
					if repErr := deps.FileBestEffortHeavyRepair(ctx, in.BaseSHA, checks, o.Field("EVIDENCE")); repErr != nil {
						return RouteOutcome{Err: repErr, Handled: true}
					}
				}
				deps.Reportf("loop: %s named decoupled heavy check(s) (%s) in normal mode: filed best-effort heavy repair and returned to its worker\n", in.ItemID, strings.Join(checks, ", "))
				return returnToWorker(fmt.Sprintf("The named check(s) (%s) are decoupled post-merge heavy checks and do not block ordinary landing in normal mode; continue and commit your change. %s", strings.Join(checks, ", "), ObstacleContract), "")
			}
		}
		// The replay runs in a scratch worktree of its own and holds no store transaction;
		// it holds this lane only because a refuted claim continues this lane's session.
		reading, err := deps.ReplayTrunkChecks(ctx, checks)
		red := reading.Red
		if err == nil && reading.Confirmed {
			held, newHead, refusalDetail, aqErr := deps.AcquitRedWithPaths(ctx, checks, reading)
			if aqErr == nil {
				if !held {
					head = newHead
					deps.Reportf("loop: %s named a trunk obstacle whose culprit landing was reverted; returned to its worker\n", in.ItemID)
					return returnToWorker(refusalDetail+" "+ObstacleContract, "")
				}
				deps.Reportf("loop: %s named a trunk obstacle the replay confirmed on %s: held behind the trunk repair\n", in.ItemID, boundary.ShortSHA(reading.RedSHA))
				return RouteOutcome{Stop: deps.AbandonFromBase(ctx, in.LaneID, in.RunID, head, in.BaseSHA, "trunk obstacle confirmed on the base"), Handled: true}
			}
			err = aqErr
		}
		if err == nil && reading.RepairedAt != "" {
			// The checks are red only on the base this run started from: the trunk is
			// repaired at its tip. The same session continues, on the tip.
			if recErr := deps.RecordTrunkRepair(ctx, reading.RepairedAt, "trunk repaired at "+boundary.ShortSHA(reading.RepairedAt)); recErr != nil {
				deps.Reportf("loop: %s trunk repair at %s not recorded: %v\n", in.ItemID, boundary.ShortSHA(reading.RepairedAt), recErr)
			}
			oldBase := in.BaseSHA
			moved, moveErr := deps.MoveLaneOntoTip(ctx, in.LaneID, head, reading.RepairedAt)
			if moveErr != nil {
				return RouteOutcome{Err: moveErr, Handled: true}
			}
			if moved != "" {
				head = moved
			}
			deps.Reportf("loop: %s named a trunk obstacle red only on its base %s; the trunk is repaired at %s: returned to its worker\n", in.ItemID, boundary.ShortSHA(oldBase), boundary.ShortSHA(reading.RepairedAt))
			return returnToWorker(deps.RepairedAtTipDetail(checks, oldBase, reading.RepairedAt, moved)+" "+ObstacleContract, "")
		}
		if err == nil && !reading.Confirmed && reading.RepairedAt == "" && in.HasReplayStep && deps.HoldForOpenTestFix != nil {
			held, holdErr := deps.HoldForOpenTestFix(ctx, checks, reading)
			if holdErr != nil {
				return RouteOutcome{Err: holdErr, Handled: true}
			}
			if held {
				deps.ForgetSegment(in.RunID)
				return RouteOutcome{Stop: deps.AbandonFromBase(ctx, in.LaneID, in.RunID, head, in.BaseSHA, "trunk obstacle held behind open test fix"), Handled: true}
			}
		}
		saw := "red: " + strings.Join(red, ", ")
		if len(red) == 0 {
			saw = "none of them red"
		}
		if err != nil {
			saw = "the replay or the repair filing failed: " + err.Error()
		} else if !in.HasReplayStep {
			saw = "this loop has no replay step, so the claim cannot be confirmed"
		}
		base := in.BaseSHA
		note := ""
		if claimed := o.Field("BASE"); claimed != "" && !strings.HasPrefix(base, claimed) && !strings.HasPrefix(claimed, base) {
			note = fmt.Sprintf(" The report named base %s; this run's base is %s, which is the one replayed.", claimed, boundary.ShortSHA(base))
		}
		deps.Reportf("loop: %s named a trunk obstacle the base replay did not confirm (%s): returned to its worker\n", in.ItemID, saw)
		return returnToWorker(fmt.Sprintf("The run's trunk obstacle named checks %s. Replayed on this run's base %s, the loop found %s, so the failure is not the trunk's: it is this change's to repair, or the ids are not gate check ids the replay knows.%s A failing test within your own fence, including in a fork checkout, is work to continue. Continue the work and commit. %s", strings.Join(checks, ", "), boundary.ShortSHA(base), saw, note, ObstacleContract), "")
	case ObstacleTooling:
		if IsGeneratedRepair(in.ItemID) {
			return RouteOutcome{}
		}
		if IsEphemeralToolingCommand(o.Field("COMMAND")) {
			deps.Reportf("loop: %s named an ephemeral tooling obstacle: no defect item filed, returned to its worker\n", in.ItemID)
			return returnToWorker(
				EphemeralToolingRefusalDetail(o.Field("COMMAND")),
				EphemeralToolingEvidenceKey(o.Field("COMMAND"), o.Field("EVIDENCE")),
			)
		}
		if deps.RecordObstacleHold != nil {
			if reason := toolingHoldReason(ctx, deps, o); reason != "" {
				if err := deps.RecordObstacleHold(ctx, o); err != nil {
					return RouteOutcome{Err: err, Handled: true}
				}
				deps.Reportf("loop: %s named a tooling obstacle %s: held for operator\n", in.ItemID, reason)
				return RouteOutcome{Stop: deps.AbandonFromBase(ctx, in.LaneID, in.RunID, head, in.BaseSHA, "tooling obstacle "+reason+": held for operator"), Handled: true}
			}
		}
		defect, err := deps.FileDefectItem(ctx, in.ItemID, o)
		if err != nil {
			return RouteOutcome{Err: err, Handled: true}
		}
		if err := deps.HoldBehindDefect(ctx, defect, o.Field("COMMAND")); err != nil {
			return RouteOutcome{Err: err, Handled: true}
		}
		deps.Reportf("loop: %s named a tooling obstacle: held behind %s\n", in.ItemID, defect)
		return RouteOutcome{Stop: deps.AbandonFromBase(ctx, in.LaneID, in.RunID, head, in.BaseSHA, "tooling obstacle: waits on "+defect), Handled: true}
	case ObstacleSeat:
		return RouteOutcome{}
	}
	return RouteOutcome{}
}

// toolingHoldReason answers why a tooling obstacle is held for the operator rather than filed
// as a defect item: its paths lie outside this repository, or no shim-compatible reproduction
// of its command exists for a build lane to satisfy. It answers "" when the obstacle files.
func toolingHoldReason(ctx context.Context, deps RouteDeps, o Obstacle) string {
	if deps.ToolingPathsExist != nil && !deps.ToolingPathsExist(ctx, o) {
		return "with paths outside this repository"
	}
	if deps.ToolingUnreproducible != nil && deps.ToolingUnreproducible(ctx, o) {
		return "whose command `" + o.Field("COMMAND") + "` has no shim-compatible reproduction"
	}
	return ""
}
