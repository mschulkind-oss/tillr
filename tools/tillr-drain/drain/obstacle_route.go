package drain

import (
	"context"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/statedending"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
)

// workerContract answers whether a run is a worker's under the obstacle contract
// (obstacle.go): a build-seat run of an item, not a design answer, a comment desk, or a
// command node.
func workerContract(d Decision, req run.Request) bool {
	return req.Backend != "command" && d.BlockConflict == nil && !item.IsCommentItem(req.ItemID) && (d.Seat == "" || d.Seat == "build")
}

// statedObstacle is the obstacle a stated objection routes: the report's own obstacle, with
// the objection's evidence filled into the field its kind requires where the report left
// that field out. A report that names no kind takes the objection's actor as its kind. Its
// Problem is recomputed from the merged fields, so it is "" only when the obstacle is complete.
func statedObstacle(log string, info statedending.ObjectionInfo) Obstacle {
	kind, fields := info.MinimalObstacle()
	obs := parseObstacle(log)
	if obs.Kind == "" {
		obs = Obstacle{Kind: kind, Fields: map[string]string{}}
	}
	if obs.Kind == kind {
		for name, value := range fields {
			if obs.Field(name) == "" {
				obs.Fields[name] = value
			}
		}
	}
	obs.Problem = obs.ValidateProblem()
	return obs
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

// routeObstacle takes a complete obstacle the loop acts on itself: delivery, trunk, and tooling.
// It answers false for a kind the blocked route takes (reportedBlock): access holds directly for
// the owner with no design run, and definition, owner, and tested seat obstacles go to the design seat,
// or to the owner for a generated repair item, and so does a generated item's tooling obstacle.
func (l *Loop) routeObstacle(ctx context.Context, d Decision, req run.Request, lane, tick, mainSHA string, o Obstacle, result *LoopResult) (laneOutcome, bool) {
	target := l.laneTarget(lane)
	base := l.settleBase(lane, mainSHA)
	head := l.headOf(ctx, lane)
	candidate := Candidate{ItemID: req.ItemID, LaneID: lane, RunID: req.RunID, TickID: tick, Worktree: target, BaseRef: l.lanePatchRef(lane), BaseSHA: base, HeadSHA: head, BypassReplayMemo: o.Kind == ObstacleTrunk}
	if o.Kind == ObstacleTooling && o.Problem == "" && !triage.IsGeneratedRepair(req.ItemID) && l.cfg.Store != "" {
		if wmRes, wmErr := l.checkToolingObstacleMethod(ctx, req.ItemID, req.RunID, o); wmErr != nil {
			return laneOutcome{err: wmErr}, true
		} else if wmRes.AnswerInPlace {
			c := candidate
			c.RefusalDetail = wmRes.Detail
			c.EvidenceKey = wmRes.EvidenceKey
			if err := l.refuse(ctx, c, result, RefusalNoOp); err != nil {
				return laneOutcome{err: err}, true
			}
			l.forgetSegment(req.RunID)
			return laneOutcome{stop: l.abandonFromBase(ctx, lane, req.RunID, head, base, "returned to its worker: tooling obstacle answered by recorded working method"), refused: true}, true
		} else if wmRes.Matched {
			o = l.augmentObstacleForFailedMethod(o, wmRes.FailureMethodKey, wmRes.ContestedTracked)
		}
	}
	_, hasReplayStep := l.cfg.Steps.(ReplayStep)
	out := triage.RouteObstacle(ctx, triage.RouteInput{
		ItemID:                req.ItemID,
		LaneID:                lane,
		RunID:                 req.RunID,
		TickID:                tick,
		Seat:                  d.Seat,
		Backend:               req.Backend,
		BaseSHA:               base,
		HeadSHA:               head,
		Obstacle:              o,
		HasReplayStep:         hasReplayStep,
		DecoupleHeavyFailures: l.decoupleHeavyFailures(ctx),
	}, triage.RouteDeps{
		HasRequestWords: func(ctx context.Context, itemID string) bool {
			words, err := requestWordsFor(ctx, l.cfg.Store, itemID)
			return err == nil && words != nil
		},
		ResolveKeptFixer: l.resolveKeptProvedFixer,
		ForgetSegment:    l.forgetSegment,
		Abandon: func(ctx context.Context, laneID, runID, headSHA, reason string) string {
			return l.abandon(ctx, laneID, runID, headSHA, reason)
		},
		AbandonFromBase: func(ctx context.Context, laneID, runID, headSHA, baseSHA, reason string) string {
			return l.abandonFromBase(ctx, laneID, runID, headSHA, baseSHA, reason)
		},
		RefuseNoOp: func(ctx context.Context, headSHA, detail, key string) error {
			c := candidate
			c.HeadSHA = headSHA
			if o.Kind == ObstacleTrunk && l.laneBasedOnTrunk(lane) && l.cfg.Root != "" {
				freshTip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
				if err != nil {
					return err
				}
				if moved, err := l.moveLaneOntoTip(ctx, lane, headSHA, freshTip); err != nil {
					return err
				} else if moved != "" {
					c.BaseSHA, c.HeadSHA = freshTip, moved
				}
			}
			c.RefusalDetail, c.EvidenceKey = detail, key
			return l.refuse(ctx, c, result, RefusalNoOp)
		},
		ClassifyTrunkObstacle: l.classifyTrunkObstacle,
		RecordObstacleHold: func(ctx context.Context, obs Obstacle) error {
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
			return l.recordObstacleHold(ctx, holdDecision, obs)
		},
		ReplayTrunkChecks: func(ctx context.Context, checks []string) (triage.TrunkRedReading, error) {
			reading, err := l.trunkAlreadyRed(ctx, candidate, GateOutcome{FailingChecks: checks})
			return triage.TrunkRedReading{
				Confirmed:  reading.Confirmed,
				RedSHA:     reading.RedSHA,
				Red:        reading.Red,
				RepairedAt: reading.RepairedAt,
				CheckLogs:  reading.CheckLogs,
			}, err
		},
		AcquitRedWithPaths: func(ctx context.Context, checks []string, reading triage.TrunkRedReading) (bool, string, string, error) {
			gate := GateOutcome{FailingChecks: checks, CheckLogs: preferReplayCheckLogs(nil, reading.CheckLogs)}
			c := candidate
			held, err := l.acquitRedWithPaths(ctx, &c, gate, reading.RedSHA, reading.Red, nil, result)
			return held, c.HeadSHA, c.RefusalDetail, err
		},
		HoldForOpenTestFix: func(ctx context.Context, checks []string, reading triage.TrunkRedReading) (bool, error) {
			c := candidate
			return l.holdForObstacleOpenTestFix(ctx, &c, checks, reading.CheckLogs)
		},
		RecordTrunkRepair: func(ctx context.Context, repairedAt, note string) error {
			return recordTrunkRepair(ctx, l.cfg.Root, repairedAt, note)
		},
		MoveLaneOntoTip:     l.moveLaneOntoTip,
		RepairedAtTipDetail: repairedAtTipDetail,
		FileDefectItem:      l.fileDefectItem,
		HoldBehindDefect: func(ctx context.Context, defectID, command string) error {
			return l.holdBehindDefect(ctx, candidate, defectID, command)
		},
		ToolingPathsExist: func(_ context.Context, obs Obstacle) bool {
			return l.toolingPathsExistInRepo(obs, lane)
		},
		ToolingUnreproducible: func(_ context.Context, obs Obstacle) bool {
			return l.toolingUnreproducible(obs)
		},
		AreHeavyPostMergeChecks: l.allHeavyPostMergeChecks,
		FileBestEffortHeavyRepair: func(ctx context.Context, baseSHA string, checks []string, evidence string) error {
			heavyChecks := make([]HeavyCheck, 0, len(checks))
			for _, id := range checks {
				heavyChecks = append(heavyChecks, HeavyCheck{
					CheckID: id,
					Result:  "fail",
					Detail:  evidence,
				})
			}
			return l.fileBestEffortHeavyRepairs(ctx, baseSHA, heavyChecks)
		},
		Reportf: l.reportf,
	})
	return laneOutcome{stop: out.Stop, err: out.Err, refused: out.Refused}, out.Handled
}

// singleWorkerToolingObjection answers whether a run's stated objection names the tooling as its
// next actor on a single-worker@v1 build run. Such an objection holds its item on the first
// occurrence, so it never routes back to the worker or re-dispatches on the same base.
func singleWorkerToolingObjection(d Decision, rec run.Record) (statedending.ObjectionInfo, bool) {
	info, objected := statedending.ObjectionFromRecord(rec)
	if !objected || strings.ToLower(info.NextActor) != ObstacleTooling {
		return statedending.ObjectionInfo{}, false
	}
	if d.Workflow == nil || d.Workflow.Name != "single-worker" || d.Workflow.Version != 1 || d.RunRequest == nil || !workerContract(d, *d.RunRequest) {
		return statedending.ObjectionInfo{}, false
	}
	return info, true
}

// holdSingleWorkerToolingObjection records the obstacle-tooling hold for a tooling objection.
// The objection's evidence is the hold's evidence; an objection that names no evidence holds
// on a fixed fallback, so the hold never retries the run or files a defect item.
func (l *Loop) holdSingleWorkerToolingObjection(ctx context.Context, d Decision, log string, info statedending.ObjectionInfo) error {
	_, fields := info.MinimalObstacle()
	obs := parseObstacle(log)
	if obs.Kind != ObstacleTooling {
		obs = Obstacle{Kind: ObstacleTooling, Fields: map[string]string{}}
	}
	for name, value := range fields {
		if obs.Field(name) == "" {
			obs.Fields[name] = value
		}
	}
	if obs.Field("EVIDENCE") == "" {
		obs.Fields["EVIDENCE"] = "objection named the tooling without evidence"
	}
	return l.recordObstacleHold(ctx, d, obs)
}
