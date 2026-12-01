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
	amendmentStatementFile  = amendment.AmendmentStatementFile
	rewriteSplitFile        = amendment.SplitStatementFile
)

type (
	amendmentBriefContext = amendment.BriefContext
	amendmentCriterion    = amendment.Criterion
	amendmentAnswer       = amendment.Answer
)

const (
	amendmentSettleAmended    = amendment.SettleAmended
	amendmentSettleSplit      = amendment.SettleSplit
	amendmentSettleNoChange   = amendment.SettleNoChange
	amendmentSettleOwner      = amendment.SettleOwner
	amendmentSettleMalformed  = amendment.SettleMalformed
	amendmentSettleUnanswered = amendment.SettleUnanswered
)

var (
	readRewriteCallsForItems    = amendment.ReadRewriteCallsForItems
	rewriteCallWhyText          = amendment.RewriteCallWhyText
	criterionReplacementsFor    = amendment.CriterionReplacementsForItem
	readAmendmentCriteria       = amendment.ReadCriteria
	readRewriteLastRejection    = amendment.ReadLastRejectionReason
	recordRewriteCallIfNew      = amendment.RecordRewriteCallIfNew
	parseRewriteDesignAnswer    = amendment.ParseDesignAnswer
	formatWorkerAmendmentBrief  = amendment.FormatWorkerAmendmentSection
	formatVerifierAmendmentBody = amendment.FormatVerifierAmendmentSection
	rewriteBriefTask            = amendment.BriefTask
	rewriteBriefCriteria        = amendment.BriefCriteria
	rewriteBriefFacts           = amendment.BriefFacts
	rewriteBriefSettled         = amendment.BriefSettled
	readDeferralSummaries       = amendment.ReadDeferralSummariesForItems
	readDeferralOrigins         = amendment.ReadDeferralOriginsForItems
	formatAmendmentGapsBrief    = amendment.FormatAmendmentGapsBrief
)

func recordRewriteCallRejection(ctx context.Context, tx *store.Tx, itemID, callID, runID, reason string, at time.Time) error {
	return amendment.RecordCallRejection(ctx, tx, itemID, callID, runID, reason, at)
}

func markRewriteCallSplit(ctx context.Context, tx *store.Tx, callID, runID string, at time.Time) error {
	return amendment.MarkCallSplit(ctx, tx, callID, runID, at)
}

func markRewriteCallOwner(ctx context.Context, tx *store.Tx, call item.RewriteCall, runID, question string, at time.Time) error {
	return amendment.MarkCallOwner(ctx, tx, call, runID, question, at)
}
