package drain

import (
	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// Type aliases to tools/tillr-drain/internal/triage.
type (
	Obstacle           = triage.Obstacle
	designReading      = triage.DesignReading
	rejectedTrunkCheck = triage.RejectedTrunkCheck
	trunkObstacleKind  = triage.TrunkObstacleKind
	trunkObstacleCheck = triage.TrunkObstacleCheck
	generatedBlock     = triage.GeneratedBlock
)

// Constants re-exported from tools/tillr-drain/internal/triage.
const (
	ReasonConflictAnswered = triage.ReasonConflictAnswered

	ObstacleField      = triage.ObstacleField
	ObstacleAccess     = triage.ObstacleAccess
	ObstacleDefinition = triage.ObstacleDefinition
	ObstacleTrunk      = triage.ObstacleTrunk
	ObstacleTooling    = triage.ObstacleTooling
	ObstacleSeat       = triage.ObstacleSeat
	ObstacleOwner      = triage.ObstacleOwner

	SeatNeedsAttempt = triage.SeatNeedsAttempt
	ObstacleContract = triage.ObstacleContract

	definitionDesignRules = triage.DefinitionDesignRules

	DesignNextActorField = triage.DesignNextActorField
	DesignNextOwner      = triage.DesignNextOwner
	DesignNextBuild      = triage.DesignNextBuild

	designAmended        = triage.DesignAmended
	designObjectionBuild = triage.DesignObjectionBuild
	designObjectionOwner = triage.DesignObjectionOwner
	designBlockRemoved   = triage.DesignBlockRemoved
	designMissingActor   = triage.DesignMissingActor

	GeneratedRepairRule = triage.GeneratedRepairRule
	GeneratedBlockKind  = triage.GeneratedBlockKind

	DefectCriterion      = triage.DefectCriterion
	RefusalToolingDefect = triage.RefusalToolingDefect
	defectEvidenceLimit  = triage.DefectEvidenceLimit

	repeatedObstacleMarker = triage.RepeatedObstacleMarker

	trunkObstacleInvalid      = triage.TrunkObstacleInvalid
	trunkObstacleProofChecks  = triage.TrunkObstacleProofChecks
	trunkObstaclePlainCommand = triage.TrunkObstaclePlainCommand
)

// Variables re-exported from tools/tillr-drain/internal/triage.
var (
	obstacleRequired         = triage.ObstacleRequired
	obstacleOptional         = triage.ObstacleOptional
	obstacleCheckID          = triage.ObstacleCheckID
	markdownHeadingRe        = triage.MarkdownHeadingRe
	noLongerReproducesPhrase = triage.NoLongerReproducesPhrase

	ObstacleKinds             = triage.ObstacleKinds
	DefectItemID              = triage.DefectItemID
	DefectItemIDFor           = triage.DefectItemIDFor
	IsGeneratedRepair         = triage.IsGeneratedRepair
	IsGeneratedItem           = triage.IsGeneratedItem
	ReadObstacleHolds         = triage.ReadObstacleHolds
	ReadObstacleHoldsForItems = triage.ReadObstacleHoldsForItems

	parseObstacle              = triage.ParseObstacle
	workerEndingProblem        = triage.WorkerEndingProblem
	missingOutputDetail        = triage.MissingOutputDetail
	obstacleDesignInstruction  = triage.ObstacleDesignInstruction
	looksLikePlainCommand      = triage.LooksLikePlainCommand
	formatInvalidTrunkObstacle = triage.FormatInvalidTrunkObstacle
	invalidTrunkObstacleDetail = triage.InvalidTrunkObstacleDetail

	workerConflictReport           = triage.WorkerConflictReport
	collapseSingleLine             = triage.CollapseSingleLine
	repeatedObstacleActor          = triage.RepeatedObstacleActor
	repeatedAnsweredObstacle       = triage.RepeatedAnsweredObstacle
	answeredObstacleCounts         = triage.AnsweredObstacleCounts
	answeredObstacleCountsForItems = triage.AnsweredObstacleCountsForItems

	designReadingOf         = triage.DesignReadingOf
	designNextActor         = triage.DesignNextActor
	generatedQuestion       = triage.GeneratedQuestion
	generatedRepeatQuestion = triage.GeneratedRepeatQuestion
	headingForLine          = triage.HeadingForLine
	mustJSON                = triage.MustJSON

	clip              = triage.Clip
	defectCriterion   = triage.DefectCriterionText
	defectCriterionIn = triage.DefectCriterionTextIn

	accessMissingEntries        = triage.AccessMissingEntries
	existingInDir               = triage.ExistingInDir
	invalidAccessObstacleDetail = triage.InvalidAccessObstacleDetail

	ownerReport = triage.OwnerReport
)

func parseNoChangeFinding(report string) (landingOfferFinding, string) {
	f, problem := triage.ParseNoChangeFinding(report)
	return landingOfferFinding{Cause: f.Cause, Evidence: f.Evidence, WhyNoChange: f.WhyNoChange}, problem
}

func requestObstacleDesignInstruction(o Obstacle) string {
	return triage.RequestObstacleDesignInstruction(o, DesignProvenanceRule)
}

func acquittedRefusal(step string) bool {
	return triage.AcquittedRefusal(step, RefusalTrunkAlreadyRed)
}

func obstacleProofPassed(p checkProof, checks []string, seen int64) bool {
	return triage.ObstacleProofPassed(fixer.CheckProof(p), checks, seen, provableChecks)
}

func decorateOwnerQuestion(d *Decision, report, file, id string) {
	c := triage.DecorateOwnerQuestion(*d.BlockConflict, d.RunRequest.RunID, report, file, id)
	d.BlockConflict = &c
}

var _ = obstacles.HeldKind
var _ = item.ConflictKind
var _ = (*store.Reader)(nil)
