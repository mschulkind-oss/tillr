package drain

import (
	"context"
	"path/filepath"

	"github.com/mschulkind-oss/tillr-drain/internal/diffreview"
	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// Type aliases to tools/tillr-drain/internal/docintake.
type (
	Question              = docintake.Question
	DocumentQuestions     = docintake.DocumentQuestions
	QuestionSource        = docintake.QuestionSource
	VantageQuestions      = docintake.VantageQuestions
	VantageIndex          = docintake.VantageIndex
	savedVantageQuestions = docintake.SavedVantageQuestions
	versionSchema         = docintake.VersionSchema
	ideaIntake            = docintake.IdeaIntake
	ideaIntakeResult      = docintake.IdeaIntakeResult
	claimCheck            = docintake.ClaimCheck
	splitNoSplitJSON      = docintake.SplitNoSplitJSON
)

// Constants and variables re-exported from tools/tillr-drain/internal/docintake.
const (
	splitStatementFile = docintake.SplitStatementFile

	QuestionAnswered = docintake.QuestionAnswered
	IndexTimeout     = docintake.IndexTimeout

	RequestBlockRefusal = docintake.RequestBlockRefusal

	ReasonDesignUnderComment = docintake.ReasonDesignUnderComment
	ReasonWorkflowInvalid    = docintake.ReasonWorkflowInvalid
	ReasonNodeFailed         = docintake.ReasonNodeFailed
	ReasonNodeAnswerUnread   = docintake.ReasonNodeAnswerUnread
	ReasonVantageUnavailable = docintake.ReasonVantageUnavailable
	ReasonNodeOutputMissing  = docintake.ReasonNodeOutputMissing
	ReasonReportMissing      = docintake.ReasonReportMissing
	ReasonAwaitsRewrite      = docintake.ReasonAwaitsRewrite
	ReasonProseCriteriaCount = docintake.ReasonProseCriteriaCount
	ReasonIcebox             = docintake.ReasonIcebox
	ReasonTriageNoBlock      = docintake.ReasonTriageNoBlock
	ReasonSplitCallDesign    = docintake.ReasonSplitCallDesign
)

var (
	DefaultIndexCommand = docintake.DefaultIndexCommand
	landingHolds        = docintake.LandingHolds
	generalHolds        = docintake.GeneralHolds
	errNoIndexYet       = docintake.ErrNoIndexYet

	QuestionsIndexFile         = docintake.QuestionsIndexFile
	LoadSavedQuestionsIndex    = docintake.LoadSavedQuestionsIndex
	LoadSavedQuestionsIndexAny = docintake.LoadSavedQuestionsIndexAny
	SaveQuestionsIndex         = docintake.SaveQuestionsIndex

	firstUnanswered              = docintake.FirstUnanswered
	withoutQuestions             = docintake.WithoutQuestions
	newSavedQuestions            = docintake.NewSavedQuestions
	newSavedQuestionsInitialSync = docintake.NewSavedQuestionsInitialSync
	loadSavedQuestionsIndexAny   = docintake.LoadSavedQuestionsIndexAny

	readVersionSchema                = docintake.ReadVersionSchema
	readAllItemContentVersions       = docintake.ReadAllItemContentVersions
	readItemContentVersion           = docintake.ReadItemContentVersion
	readIceboxDesignDocs             = docintake.ReadIceboxDesignDocs
	finishedState                    = docintake.FinishedState
	closedState                      = docintake.ClosedState
	hasPrerequisite                  = docintake.HasPrerequisite
	edgeSatisfied                    = docintake.EdgeSatisfied
	holdEnabled                      = docintake.HoldEnabled
	requireHold                      = docintake.RequireHold
	clearCurrentFault                = docintake.ClearCurrentFault
	examinedLanding                  = docintake.ExaminedLanding
	evidenceClaimsAlreadyFixed       = docintake.EvidenceClaimsAlreadyFixed
	evidenceCommits                  = docintake.EvidenceCommits
	requestWordsFor                  = docintake.RequestWordsFor
	requestWordsSuffix               = docintake.RequestWordsSuffix
	triageDocument                   = docintake.TriageDocument
	requestVersion                   = docintake.RequestVersion
	parseSplitStatement              = docintake.ParseSplitStatement
	validateObstacleSplit            = docintake.ValidateSplitStatement
	isStatementRejection             = docintake.IsStatementRejection
	splitClosingHoldPresentation     = docintake.SplitClosingHoldPresentation
	readItemTitles                   = docintake.ReadItemTitles
	readItemTitlesFor                = docintake.ReadItemTitlesFor
	formatSplitCounts                = docintake.FormatSplitCounts
	splitCallWhyText                 = docintake.SplitCallWhyText
	readSplitCallsForPlanner         = docintake.ReadSplitCallsForPlanner
	readSplitCallsForPlannerForItems = docintake.ReadSplitCallsForPlannerForItems
	readSplitCallFindings            = docintake.ReadSplitCallFindings
	readMechanicProposal             = docintake.ReadMechanicProposal
	splitCallOutputPath              = docintake.SplitCallOutputPath
	splitCallBriefTask               = docintake.SplitCallBriefTask
	splitCallBriefFacts              = docintake.SplitCallBriefFacts
	splitCallBriefSettled            = docintake.SplitCallBriefSettled
	parseNoSplitReport               = docintake.ParseNoSplitReport
	extractFencedJSON                = docintake.ExtractFencedJSON
	splitSignalFor                   = docintake.SplitSignalFor
	s1Holds                          = docintake.S1Holds
)

type iceboxEntry = docintake.IceboxEntry

// Constants moved down to tools/tillr-drain/internal/drainmodel.
const (
	ReasonCompleteItemDeclined       = drainmodel.ReasonCompleteItemDeclined
	ReasonCompleteItemFault          = drainmodel.ReasonCompleteItemFault
	ReasonConflictDesign             = drainmodel.ReasonConflictDesign
	ReasonConflictOwner              = drainmodel.ReasonConflictOwner
	ReasonWorkflowSizeBudget         = drainmodel.ReasonWorkflowSizeBudget
	ReasonConflictWhale              = drainmodel.ReasonConflictWhale
	ReasonVerifyRepeatedUnfixed      = drainmodel.ReasonVerifyRepeatedUnfixed
	ReasonCriteriaUnjudged           = drainmodel.ReasonCriteriaUnjudged
	ReasonDeskCapacity               = drainmodel.ReasonDeskCapacity
	ReasonDocumentDeskBusy           = drainmodel.ReasonDocumentDeskBusy
	ReasonInfrastructureRepeat       = drainmodel.ReasonInfrastructureRepeat
	ReasonDiagnosisTicketHeld        = drainmodel.ReasonDiagnosisTicketHeld
	ReasonDiagnosisFleetSuspended    = drainmodel.ReasonDiagnosisFleetSuspended
	ReasonJudgeBlocked               = drainmodel.ReasonJudgeBlocked
	ReasonJudgeCloseRefused          = drainmodel.ReasonJudgeCloseRefused
	ReasonJudgeDefective             = drainmodel.ReasonJudgeDefective
	ReasonJudgeDefectiveMismatch     = drainmodel.ReasonJudgeDefectiveMismatch
	ReasonJudgeUnreadable            = drainmodel.ReasonJudgeUnreadable
	ReasonLaneBranchHeld             = drainmodel.ReasonLaneBranchHeld
	ReasonLaneChildren               = drainmodel.ReasonLaneChildren
	ReasonLaneUncommittedWork        = drainmodel.ReasonLaneUncommittedWork
	ReasonUntrackedSaveBoundExceeded = drainmodel.ReasonUntrackedSaveBoundExceeded
	ReasonLaneUnlandedChange         = drainmodel.ReasonLaneUnlandedChange
	ReasonObstacleAccess             = drainmodel.ReasonObstacleAccess
	ReasonObstacleDefinition         = drainmodel.ReasonObstacleDefinition
	ReasonObstacleOwner              = drainmodel.ReasonObstacleOwner
	ReasonObstacleSeat               = drainmodel.ReasonObstacleSeat
	ReasonObstacleTooling            = drainmodel.ReasonObstacleTooling
	ReasonObstacleTrunk              = drainmodel.ReasonObstacleTrunk
	ReasonQuestionRemoved            = drainmodel.ReasonQuestionRemoved
	ReasonToolingDefect              = drainmodel.ReasonToolingDefect
	ReasonBlockerLandingNotOnTrunk   = drainmodel.ReasonBlockerLandingNotOnTrunk
	ReasonPreserveFailed             = drainmodel.ReasonPreserveFailed
	ReasonPreserveIncomplete         = drainmodel.ReasonPreserveIncomplete
	ReasonPreservedWorkMissing       = drainmodel.ReasonPreservedWorkMissing
	ReasonPredecessorUnstaged        = drainmodel.ReasonPredecessorUnstaged
	ReasonItemDefinitionFault        = drainmodel.ReasonItemDefinitionFault
	ReasonStaleBase                  = drainmodel.ReasonStaleBase
	ReasonRedCap                     = drainmodel.ReasonRedCap
	ReasonRepairStagingFailed        = drainmodel.ReasonRepairStagingFailed
	ReasonTrunkPathDirty             = drainmodel.ReasonTrunkPathDirty
	ReasonTrunkUnproved              = drainmodel.ReasonTrunkUnproved
	ReasonTrunkProofPending          = drainmodel.ReasonTrunkProofPending
	StopGateHarnessError             = drainmodel.StopGateHarnessError
	ReasonInstalledGateFault         = drainmodel.ReasonInstalledGateFault
	StopHostBoundaryViolation        = drainmodel.StopHostBoundaryViolation
)

// Forwarding wrappers to tools/tillr-drain/internal/docintake.
func ReadVantageIndex(ctx context.Context, root string, command []string) VantageIndex {
	return docintake.ReadVantageIndex(ctx, root, command)
}

func needsDesignIndex(r *store.Reader, root string, proseRewrite *bool) (bool, error) {
	return docintake.NeedsDesignIndex(r, root, proseRewrite)
}

func documentPrerequisites(r *store.Reader, root string, proseRewrite *bool, questions QuestionSource) (map[string]bool, map[string]string, map[string]string, error) {
	return docintake.DocumentPrerequisites(r, root, proseRewrite, questions, IsGeneratedItem)
}

func readAllIdeaIntakes(r *store.Reader) (map[string]ideaIntakeResult, error) {
	return docintake.ReadAllIdeaIntakes(r)
}

func documentPrerequisitesFromInputs(root string, syncState item.SyncStoreState, intakes map[string]ideaIntakeResult, itemStates map[string]string) (map[string]bool, map[string]string, map[string]string, error) {
	return docintake.DocumentPrerequisitesFromInputs(root, syncState, intakes, itemStates, IsGeneratedItem)
}

func documentPrerequisitesFromInputsWithDocs(root string, docs []item.SyncDocument, syncState item.SyncStoreState, intakes map[string]ideaIntakeResult, itemStates map[string]string) (map[string]bool, map[string]string, map[string]string, error) {
	return docintake.DocumentPrerequisitesFromInputsWithDocs(root, docs, syncState, intakes, itemStates, IsGeneratedItem)
}

func splitCallBriefCriteria(recorded stagedItem) string {
	criteria := make([]docintake.Criterion, 0, len(recorded.Criteria))
	for _, c := range recorded.Criteria {
		criteria = append(criteria, docintake.Criterion{CriterionID: c.CriterionID, Text: c.Text})
	}
	return docintake.SplitCallBriefCriteria(criteria)
}

func requestTask(root string, recorded stagedItem, seat string) string {
	return docintake.RequestTaskForStaged(root, recorded.ItemID, recorded.Title, recorded.Category, seat, recorded.Workflow, recorded.IntakeSource, recorded.RoadmapMilestone, recorded.TrunkRepair, recorded.FiledBy, recorded.Delivery.WritePaths)
}

func triageTask(recorded stagedItem) string {
	return docintake.TriageTask(recorded.ItemID, recorded.Title, recorded.BodyRef, recorded.Seat, recorded.Workflow)
}

func checkIceboxHold(r *store.Reader, row itemRow, root string, defReady string, enabled bool, iceboxDocs map[string]docintake.IceboxEntry, schema versionSchema) (string, error) {
	return docintake.CheckIceboxHold(r, row.ItemID, row.State, row.DesignDoc, root, defReady, enabled, iceboxDocs, schema)
}

func (l *Loop) validateRequest(ctx context.Context, c Candidate) (string, error) {
	if c.BlockConflict != nil {
		return docintake.ValidateRequest(ctx, l.cfg.Store, c.ItemID, c.Worktree, c.BaseSHA, c.HeadSHA, l.git)
	}
	return docintake.ValidateRequestForCandidate(ctx, l.cfg.Root, l.cfg.Store, c.ItemID, c.Seat, c.Worktree, c.BaseSHA, c.HeadSHA, l.git)
}

func (l *Loop) requestLandingContext(ctx context.Context, itemID, seat string) (string, string, error) {
	return docintake.RequestLandingContext(ctx, l.cfg.Root, l.cfg.Store, itemID, seat)
}

func scopePromotedRequestCriteria(criteria []diffreview.Criterion) ([]diffreview.Criterion, string) {
	in := make([]docintake.Criterion, len(criteria))
	for i, c := range criteria {
		in[i] = docintake.Criterion{CriterionID: c.ID, Text: c.Text}
	}
	activeIn, deferred := docintake.ScopePromotedRequestCriteria(in)
	return diffreviewCriteria(activeIn), docintake.FormatDeferredRequestCriteria(deferred)
}

func diffreviewCriteria(in []docintake.Criterion) []diffreview.Criterion {
	out := make([]diffreview.Criterion, len(in))
	for i, c := range in {
		out[i] = diffreview.Criterion{ID: c.CriterionID, Text: c.Text}
	}
	return out
}

func (l *Loop) blobAt(ctx context.Context, c Candidate, sha, name string) ([]byte, error) {
	return docintake.BlobAt(ctx, l.git, c.Worktree, sha, name)
}

func (l *Loop) validateIdea(ctx context.Context, c Candidate) (string, error) {
	return docintake.ValidateIdea(ctx, l.cfg.Root, l.cfg.Store, c.ItemID, c.Worktree, c.BaseSHA, c.HeadSHA, l.git)
}

func (l *Loop) runCandidateCheck(ctx context.Context, c Candidate, argv []string) (string, error) {
	return docintake.RunCandidateCheck(ctx, l.cfg.Root, l.cfg.Store, c.ItemID, c.RunID, c.Worktree, c.BaseSHA, c.HeadSHA, argv)
}

func (l *Loop) validateProseRewrite(ctx context.Context, c Candidate, ref string) (string, error) {
	return docintake.ValidateProseRewrite(ctx, c.ItemID, c.Worktree, c.BaseSHA, c.HeadSHA, ref, l.git)
}

func (l *Loop) validateTriage(ctx context.Context, c Candidate) (string, error) {
	return docintake.ValidateTriage(ctx, l.cfg.Store, c.ItemID, c.BlockConflict.BodyRef, c.Worktree, c.HeadSHA, l.cfg.Now(), l.git)
}

func (s *LaneStager) ideaTask(ctx context.Context, id string) (string, []byte, error) {
	return docintake.IdeaTask(ctx, s.Root, s.Store, id)
}

func (s *LaneStager) proseRewriteTask(ctx context.Context, id string) (string, error) {
	recorded, err := s.readItem(ctx, id)
	if err != nil {
		return "", err
	}
	return docintake.ProseRewriteTask(ctx, s.Root, id, recorded.BodyRef)
}

func (l *Loop) readSplitAnswerRaw(lane, runID, log string) ([]byte, bool, bool, string) {
	paths := []string{splitCallOutputPath(run.DurableDir(filepath.Join(l.cfg.LaneRoot, lane), runID))}
	if l.cfg.Root != "" {
		paths = append(paths, splitCallOutputPath(nodeOutputsDir(l.cfg.Root, runID)))
	}
	return docintake.DecodeSplitAnswerRaw(paths, log)
}
