package drain

import (
	"context"

	"github.com/mschulkind-oss/tillr-drain/internal/stager"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/store"
)

// Type aliases to tools/tillr-drain/internal/stager.
type (
	pendingLogCopy         = stager.PendingLogCopy
	laneKept               = stager.LaneKept
	heldLaneStage          = stager.HeldLaneStage
	laneCopyCleared        = stager.LaneCopyCleared
	answeredOwnerQuestion  = stager.AnsweredOwnerQuestion
	answeredDesignConflict = stager.AnsweredDesignConflict
	recordedRetryReason    = stager.RecordedRetryReason
	ConflictBrief          = stager.ConflictBrief
	stagedItem             = stager.StagedItem
	briefValue             = stager.BriefValue
	briefValues            = stager.BriefValues
)

// Constants re-exported from tools/tillr-drain/internal/stager.
const (
	candidateLaneKind           = stager.CandidateLaneKind
	candidateReleaseStartedKind = stager.CandidateReleaseStartedKind
	candidateAssignedKind       = stager.CandidateAssignedKind
	candidateStagedKind         = stager.CandidateStagedKind
	workflowReleasedKind        = stager.WorkflowReleasedKind
	laneKeptKind                = stager.LaneKeptKind
	retiredHeadKeep             = stager.RetiredHeadKeep
	laneCopyClearedKind         = stager.LaneCopyClearedKind
	PlainDir                    = stager.PlainDir
	WorktreeDir                 = stager.WorktreeDir
	BriefFile                   = stager.BriefFile
	FenceFile                   = stager.FenceFile
	AccessFile                  = stager.AccessFile
	BaseSHAFile                 = stager.BaseSHAFile
	ItemBaseSHAFile             = stager.ItemBaseSHAFile
	ItemFenceFile               = stager.ItemFenceFile
	TargetFile                  = stager.TargetFile
	PatchRefFile                = stager.PatchRefFile
	tillrSkillPath              = stager.TillrSkillPath
	tillrDocsTest               = stager.TillrDocsTest
	braceLiteralsFile           = stager.BraceLiteralsFile
	DesignDocumentRule          = stager.DesignDocumentRule
	FiledRequestFlawRule        = stager.FiledRequestFlawRule
	LeftUndoneBriefRule         = stager.LeftUndoneBriefRule
	DesignProvenanceRule        = stager.DesignProvenanceRule
	DesignOpenQuestionRule      = stager.DesignOpenQuestionRule
	DesignCompanionPlanRule     = stager.DesignCompanionPlanRule
	PlanCompanionSchemaRule     = stager.PlanCompanionSchemaRule
	DesignDecisionRule          = stager.DesignDecisionRule
)

// Variables re-exported from tools/tillr-drain/internal/stager.
var (
	errCandidateLaneReleased = stager.ErrCandidateLaneReleased
	errTrunkAcquittedHeld    = stager.ErrTrunkAcquittedHeld
	docsDocumentPattern      = stager.DocsDocumentPattern
	leftUndoneRuleFor        = stager.LeftUndoneRuleFor
)

func forkCheckDeclID(kind string, label string, root string) string {
	return stager.ForkCheckDeclID(kind, label, root)
}

func readFailingSpanMetaWith(spansPath string, classify func(checkresult.Observation) checkresult.Result) []stager.ForkCheckSpanMeta {
	return stager.ReadFailingSpanMetaWith(spansPath, classify)
}

func readTriageString(text string) []FailingCheck {
	return stager.ReadTriageString(text)
}

func sanitizeLogComponent(id string) string {
	return stager.SanitizeLogComponent(id)
}

func extractForkCheckLogs(ctx context.Context, dir string, rev string, spansPath string, capturedLogPath string, capturedText string, outDir string) map[string]string {
	return stager.ExtractForkCheckLogs(ctx, dir, rev, spansPath, capturedLogPath, capturedText, outDir)
}

func copyLogWithWhole(root string, src string, dstDir string, dstName string) (string, bool) {
	return stager.CopyLogWithWhole(root, src, dstDir, dstName)
}

func fixerLogExcerpt(raw []byte) string {
	return stager.FixerLogExcerpt(raw)
}

func writeReplayCheckLog(ctx context.Context, dir string, rev string, checkID string, capturedText string, outDir string) string {
	return stager.WriteReplayCheckLog(ctx, dir, rev, checkID, capturedText, outDir)
}

func filterCheckLogs(logs map[string]string, allowed []string) map[string]string {
	return stager.FilterCheckLogs(logs, allowed)
}

func isFiledRequest(r *store.Reader, itemID string) (bool, error) {
	return stager.IsFiledRequest(r, itemID)
}

func firstParagraph(s string) string {
	return stager.FirstParagraph(s)
}

func quoteBriefLines(s string) string {
	return stager.QuoteBriefLines(s)
}

func scopeRefNamesItem(scopeRef string, itemID string) bool {
	return stager.ScopeRefNamesItem(scopeRef, itemID)
}

func extractVantageAnswer(raw []byte, questionID string) (title, answer, by string) {
	return stager.ExtractVantageAnswer(raw, questionID)
}

func fencePaths(allowed []string) []string {
	return stager.FencePaths(allowed)
}

func fenceText(allowed []string) string {
	return stager.FenceText(allowed)
}

func OutOfFence(durableDir string) string {
	return stager.OutOfFence(durableDir)
}

func checkRunID(runID string) error {
	return stager.CheckRunID(runID)
}

func checkItemID(itemID string) error {
	return stager.CheckItemID(itemID)
}

func checkLaneID(laneID string) error {
	return stager.CheckLaneID(laneID)
}

func blockConflictPaths(recorded stager.StagedItem, c item.Conflict) []string {
	return stager.BlockConflictPaths(recorded, c)
}

func readStagedItem(ctx context.Context, storePath string, root string, itemID string) (stager.StagedItem, error) {
	return stager.ReadStagedItem(ctx, storePath, root, itemID)
}

func worktreeInProgress(gitDir string) bool {
	return stager.WorktreeInProgress(gitDir)
}

func LaneBranch(laneRoot string, lane string) string {
	return stager.LaneBranch(laneRoot, lane)
}

func laneRootScope(laneRoot string) string {
	return stager.LaneRootScope(laneRoot)
}

func branchHolder(ctx context.Context, repo string, branch string, target string) (string, error) {
	return stager.BranchHolder(ctx, repo, branch, target)
}

func refuseBranchHeld(lane string, laneRoot string, branch string, holder string) error {
	return stager.RefuseBranchHeld(lane, laneRoot, branch, holder)
}

func samePath(a string, b string) bool {
	return stager.SamePath(a, b)
}

func braceLiteralCount(brief string) int {
	return stager.BraceLiteralCount(brief)
}

func renderBrief(templatePath string, itemID string, values stager.BriefValues) (string, error) {
	return stager.RenderBrief(templatePath, itemID, values)
}

func renderBriefWithEnding(templatePath string, itemID string, values stager.BriefValues, capability string) (string, error) {
	return stager.RenderBriefWithEnding(templatePath, itemID, values, capability)
}

func scopedUnprovedBaseNotice(ctx context.Context, root string, storePath string, baseSHA string, greenSHA string, capability string, predicted []string) (string, bool) {
	return stager.ScopedUnprovedBaseNotice(ctx, root, storePath, baseSHA, greenSHA, capability, predicted)
}

func carriesDesignDecisionRule(seat string) bool {
	return stager.CarriesDesignDecisionRule(seat)
}

func carriesDesignDocumentRule(seat string) bool {
	return stager.CarriesDesignDocumentRule(seat)
}

func carriesDesignProvenanceRule(seat string) bool {
	return stager.CarriesDesignProvenanceRule(seat)
}

func carriesDesignOpenQuestionRule(seat string) bool {
	return stager.CarriesDesignOpenQuestionRule(seat)
}

func carriesDesignCompanionPlanRule(seat string) bool {
	return stager.CarriesDesignCompanionPlanRule(seat)
}

func carriesPlanCompanionSchemaRule(seat string) bool {
	return stager.CarriesPlanCompanionSchemaRule(seat)
}

func seatLines(policy *Policy) string {
	return stager.SeatLines(policy)
}

func wallWords(timeoutMS int) string {
	return stager.WallWords(timeoutMS)
}

func taskField(recorded stager.StagedItem) string {
	return stager.TaskField(recorded)
}

func taskSection(recorded stager.StagedItem) string {
	return stager.TaskSection(recorded)
}

func conflictTask(recorded stager.StagedItem, conflict stager.ConflictBrief, continued bool) string {
	return stager.ConflictTask(recorded, conflict, continued)
}

func conflictFacts(conflict stager.ConflictBrief, durableDir string) string {
	return stager.ConflictFacts(conflict, durableDir)
}

func formatSplitDonorLine(donor *item.SplitDonor) string {
	return stager.FormatSplitDonorLine(donor)
}

func splitPartCarvingBrief(info *item.SplitPartInfo) string {
	return stager.SplitPartCarvingBrief(info)
}

func appendLaneEnvFacts(root string, durableDir string, facts string) string {
	return stager.AppendLaneEnvFacts(root, durableDir, facts)
}
