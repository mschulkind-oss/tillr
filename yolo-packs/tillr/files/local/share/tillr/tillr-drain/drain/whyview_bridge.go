package drain

import (
	"github.com/mschulkind-oss/tillr-drain/internal/whyview"
)

const (
	whyRunAwaitsRecovery = whyview.WhyRunAwaitsRecovery
	whyDispatchDeclined  = whyview.WhyDispatchDeclined

	QuestionHoldLiveOpenOQ   = whyview.QuestionHoldLiveOpenOQ
	QuestionHoldStaleDecided = whyview.QuestionHoldStaleDecided
)

type (
	WhySplitHeldPart     = whyview.WhySplitHeldPart
	WhySplitParent       = whyview.WhySplitParent
	WhySplitPart         = whyview.WhySplitPart
	WhyReadyStepHold     = whyview.WhyReadyStepHold
	WhyRow               = whyview.WhyRow
	WhySummary           = whyview.WhySummary
	WhyGoal              = whyview.WhyGoal
	QuestionsIndexStatus = whyview.QuestionsIndexStatus
	WhyAnswer            = whyview.WhyAnswer
	liveLoopSession      = whyview.LiveLoopSession
	activeRestartBlocker = whyview.ActiveRestartBlocker
)

var (
	ErrLoopPresenceUnknown = whyview.ErrLoopPresenceUnknown

	readWhyRefusals            = whyview.ReadWhyRefusals
	readWhyRefusalsForItems    = whyview.ReadWhyRefusalsForItems
	evaluateNoOrderedWork      = whyview.EvaluateNoOrderedWork
	whyPresentation            = whyview.WhyPresentation
	splitDeferredRuns          = whyview.SplitDeferredRuns
	candidateWaitingFor        = whyview.CandidateWaitingFor
	nextActorAction            = whyview.NextActorAction
	formatShortDuration        = whyview.FormatShortDuration
	loopOwnerQuestion          = whyview.LoopOwnerQuestion
	segmentPredatesReplacement = whyview.SegmentPredatesReplacement
	confirmedReplacement       = whyview.ConfirmedReplacement
	joinRestartBlockerNames    = whyview.JoinRestartBlockerNames
	restartCommand             = whyview.RestartCommand
	LiveLoopLanes              = whyview.LiveLoopLanes
	LiveLoopProcessPriority    = whyview.LiveLoopProcessPriority
	findLiveLoopSession        = whyview.FindLiveLoopSession
	laneWaitHolders            = whyview.LaneWaitHolders
	routeBoundaryNoSplit       = whyview.RouteBoundaryNoSplit
	itemIntakeSource           = whyview.ItemIntakeSource
	explainHoldRetryStatus     = whyview.ExplainHoldRetryStatus
)
