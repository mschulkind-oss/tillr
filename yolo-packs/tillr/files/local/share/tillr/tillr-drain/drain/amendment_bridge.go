package drain

import (
	"context"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/amendment"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	ReasonRewriteCallDesign = amendment.ReasonRewriteCallDesign
	ReasonLeftUndoneDesign  = amendment.ReasonLeftUndoneDesign
	ReasonFilingRead        = amendment.ReasonFilingRead
	amendmentStatementFile  = amendment.AmendmentStatementFile
	rewriteSplitFile        = amendment.SplitStatementFile
	leftUndoneAnswerFile    = amendment.LeftUndoneAnswerFile
	flawCallFile            = amendment.FlawCallFile
	filingReadFile          = amendment.FilingReadFile
)

type (
	amendmentBriefContext  = amendment.BriefContext
	leftUndoneBriefContext = amendment.LeftUndoneBriefContext
	amendmentCriterion     = amendment.Criterion
	amendmentAnswer        = amendment.Answer
	leftUndoneDesignResult = amendment.LeftUndoneDesignResult
	amendedSplitCall       = amendment.AmendedSplitCall
	plannerFlawCall        = amendment.PlannerFlawCall
	plannerFlawCallError   = amendment.PlannerFlawCallError
	filingReadResult       = amendment.FilingReadResult
	editTracker            = amendment.EditTracker
	activeRunEditState     = amendment.ActiveRunEditState
)

const (
	amendmentSettleAmended    = amendment.SettleAmended
	amendmentSettleSplit      = amendment.SettleSplit
	amendmentSettleNoChange   = amendment.SettleNoChange
	amendmentSettleOwner      = amendment.SettleOwner
	amendmentSettleMalformed  = amendment.SettleMalformed
	amendmentSettleUnanswered = amendment.SettleUnanswered

	leftUndoneSettleStands     = amendment.LeftUndoneSettleStands
	leftUndoneSettleRejected   = amendment.LeftUndoneSettleRejected
	leftUndoneSettleSplit      = amendment.LeftUndoneSettleSplit
	leftUndoneSettleOwner      = amendment.LeftUndoneSettleOwner
	leftUndoneSettleMalformed  = amendment.LeftUndoneSettleMalformed
	leftUndoneSettleUnanswered = amendment.LeftUndoneSettleUnanswered
)

var (
	readRewriteCallsForItems             = amendment.ReadRewriteCallsForItems
	readAnsweredRewriteRuns              = amendment.ReadAnsweredRewriteRunsForItems
	readPendingLeftUndoneForItems        = amendment.ReadPendingLeftUndoneForItems
	rewriteCallWhyText                   = amendment.RewriteCallWhyText
	leftUndoneWhyText                    = amendment.LeftUndoneWhyText
	criterionReplacementsFor             = amendment.CriterionReplacementsForItem
	readAmendmentCriteria                = amendment.ReadCriteria
	readRewriteLastRejection             = amendment.ReadLastRejectionReason
	recordRewriteCallIfNew               = amendment.RecordRewriteCallIfNew
	parseRewriteDesignAnswer             = amendment.ParseDesignAnswer
	parseLeftUndoneBlock                 = amendment.ParseLeftUndoneBlock
	leftUndoneAsObstacle                 = amendment.LeftUndoneAsObstacle
	parseLeftUndoneDesignAnswer          = amendment.ParseLeftUndoneDesignAnswer
	parseLeftUndoneDesignAnswerWithSplit = amendment.ParseLeftUndoneDesignAnswerWithSplit
	amendmentClaimsUnlandedDocsEdit      = amendment.AmendmentClaimsUnlandedDocsEdit
	formatRejectedLeftUndone             = amendment.FormatRejectedLeftUndoneFindings
	formatWorkerAmendmentBrief           = amendment.FormatWorkerAmendmentSection
	formatVerifierAmendmentBody          = amendment.FormatVerifierAmendmentSection
	formatVerifierLeftUndoneBody         = amendment.FormatVerifierLeftUndoneSection
	rewriteBriefTask                     = amendment.BriefTask
	rewriteBriefCriteria                 = amendment.BriefCriteria
	rewriteBriefFacts                    = amendment.BriefFacts
	rewriteBriefSettled                  = amendment.BriefSettled
	leftUndoneBriefTask                  = amendment.LeftUndoneBriefTask
	leftUndoneBriefCriteria              = amendment.LeftUndoneBriefCriteria
	leftUndoneBriefFacts                 = amendment.LeftUndoneBriefFacts
	leftUndoneBriefSettled               = amendment.LeftUndoneBriefSettled
	readDeferralSummaries                = amendment.ReadDeferralSummariesForItems
	readDeferralOrigins                  = amendment.ReadDeferralOriginsForItems
	formatAmendmentGapsBrief             = amendment.FormatAmendmentGapsBrief
	readAmendedSplitCalls                = amendment.ReadAmendedSplitCallsForPlanner
	splitCallAmendmentTask               = amendment.SplitCallBriefTaskAddendum
	splitCallAmendmentFacts              = amendment.SplitCallBriefFactsAddendum
	splitCallAmendmentSettled            = amendment.SplitCallBriefSettledAddendum
	parseSplitCallAmendment              = amendment.ParseSplitCallAmendment
	parsePlannerFlawCall                 = amendment.ParsePlannerFlawCall
	amendmentAltersPlan                  = amendment.AmendmentAltersPlan
	formatPlannerFlawCallNote            = amendment.FormatPlannerFlawCallInstruction
	obstacleBriefTask                    = amendment.ObstacleBriefTask
	obstacleBriefFacts                   = amendment.ObstacleBriefFacts
	obstacleBriefSettled                 = amendment.ObstacleBriefSettled
	validateObstacleAmendment            = amendment.ValidateAmendmentStatement
	recordObstacleAmendment              = amendment.RecordObstacleAmendment
	recordObstacleNoAmendment            = amendment.RecordObstacleNoAmendment
	refuseObstacleStatement              = amendment.RefuseObstacleStatement
	parseFilingReadResult                = amendment.ParseFilingReadResult
	filingReadBriefTask                  = amendment.FilingReadBriefTask
	filingReadBriefCriteria              = amendment.FilingReadBriefCriteria
	filingReadBriefFacts                 = amendment.FilingReadBriefFacts
	filingReadBriefSettled               = amendment.FilingReadBriefSettled
	readFilingReadsForItems              = item.ReadFilingReadsForItems
	readFiledRequestsForItems            = item.ReadFiledRequestsForItems
	newEditTracker                       = amendment.NewEditTracker
)

func recordRewriteCallRejection(ctx context.Context, tx *store.Tx, itemID, callID, runID, reason string, at time.Time) error {
	return amendment.RecordCallRejection(ctx, tx, itemID, callID, runID, reason, at)
}

func markRewriteCallSplit(ctx context.Context, tx *store.Tx, callID, runID string, at time.Time) error {
	return amendment.MarkCallSplit(ctx, tx, callID, runID, at)
}

func markRewriteCallOwnerStatus(ctx context.Context, tx *store.Tx, call item.RewriteCall, runID string, at time.Time) error {
	return amendment.MarkCallOwnerStatus(ctx, tx, call, runID, at)
}

func markRewriteCallOwner(ctx context.Context, tx *store.Tx, call item.RewriteCall, runID, question string, at time.Time) error {
	return amendment.MarkCallOwner(ctx, tx, call, runID, question, at)
}

func markLeftUndoneOwner(ctx context.Context, tx *store.Tx, itemID, runID string, entries []item.LeftUndoneEntry, answers []item.LeftUndoneEntryAnswer, question string, at time.Time) error {
	return amendment.MarkLeftUndoneOwner(ctx, tx, itemID, runID, entries, answers, question, at)
}

func recordPlannerFlawCall(ctx context.Context, tx *store.Tx, itemID string, call plannerFlawCall, at time.Time) (item.RewriteCall, bool, error) {
	return amendment.RecordPlannerFlawCall(ctx, tx, itemID, call, at)
}

func recordFilingReadOutcome(ctx context.Context, tx *store.Tx, itemID, runID string, res filingReadResult, at time.Time) (item.RewriteCall, bool, error) {
	return amendment.RecordFilingReadOutcome(ctx, tx, itemID, runID, res, at)
}
