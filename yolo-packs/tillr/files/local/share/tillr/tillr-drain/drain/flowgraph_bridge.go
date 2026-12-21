package drain

import (
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"io"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// Type aliases to tools/tillr-drain/internal/flowgraph.
type (
	Workflow           = flowgraph.Workflow
	WorkflowExit       = flowgraph.WorkflowExit
	WorkflowStage      = flowgraph.WorkflowStage
	WorkflowEdge       = flowgraph.WorkflowEdge
	WorkflowScope      = flowgraph.WorkflowScope
	noChangeRecord     = flowgraph.NoChangeRecord
	packSyncError      = flowgraph.PackSyncError
	workflowNodeRow    = flowgraph.WorkflowNodeRow
	JudgeWriter        = flowgraph.JudgeWriter
	graphExitNode      = flowgraph.GraphExitNode
	graphExitRecord    = flowgraph.GraphExitRecord
	graphProposal      = flowgraph.GraphProposal
	NodeInput          = flowgraph.NodeInput
	nodeArtifact       = flowgraph.NodeArtifact
	nodeOutputAccepted = flowgraph.NodeOutputAccepted
	WorkerSession      = flowgraph.WorkerSession
	NodeSessionBinding = flowgraph.NodeSessionBinding
)

// Constants re-exported from tools/tillr-drain/internal/flowgraph.
const (
	joinConflictKind                = flowgraph.JoinConflictKind
	nodeAdvancedKind                = flowgraph.NodeAdvancedKind
	singleWorkerWorkflow            = flowgraph.SingleWorkerWorkflow
	graphExitFile                   = flowgraph.GraphExitFile
	examinationReleasedDetailPrefix = flowgraph.ExaminationReleasedDetailPrefix
	graphChangedKind                = flowgraph.GraphChangedKind
	goPackageVerdictsPriorFile      = flowgraph.GoPackageVerdictsPriorFile
)

func CheckWorkflows(root, target string, out io.Writer) bool {
	return flowgraph.CheckWorkflows(root, target, out)
}

func decodeWorkflow(raw []byte, ref string) (*Workflow, error) {
	return flowgraph.DecodeWorkflow(raw, ref)
}

func loadWorkflow(root, ref string, policy *Policy) (*Workflow, error) {
	return flowgraph.LoadWorkflow(root, ref, policy)
}

func loadWorkflowWith(root, ref string, policy *Policy, args map[string]any) (*Workflow, error) {
	return flowgraph.LoadWorkflowWith(root, ref, policy, args)
}

func readWorkflow(root, p string, policy *Policy, stack map[string]bool) (*Workflow, error) {
	return flowgraph.ReadWorkflow(root, p, policy, stack)
}

func expandWorkflow(root, p string, policy *Policy, stack map[string]bool, args map[string]any, symbols map[string]bool) (*Workflow, error) {
	return flowgraph.ExpandWorkflow(root, p, policy, stack, args, symbols)
}

func bindWorkflow(root string, raw []byte, supplied map[string]any) ([]byte, error) {
	return flowgraph.BindWorkflow(root, raw, supplied)
}

func scopeWithin(inner, outer []string) bool {
	return flowgraph.ScopeWithin(inner, outer)
}

func scopeForLane(paths []string, lane string) []string {
	return flowgraph.ScopeForLane(paths, lane)
}

func malformedConflictVerdictPrompt(verdictPath string, err error) string {
	return flowgraph.MalformedConflictVerdictPrompt(verdictPath, err)
}

func loadSingleWorkerWorkflow(root, seat string, policy *Policy) (*Workflow, error) {
	return flowgraph.LoadSingleWorkerWorkflow(root, seat, policy)
}

func compatibilityReviewSlot(graph string) string {
	return flowgraph.CompatibilityReviewSlot(graph)
}

func evaluatorSlot(w *Workflow) string {
	return flowgraph.EvaluatorSlot(w)
}

func validateEvaluator(w *Workflow) error {
	return flowgraph.ValidateEvaluator(w)
}

func evaluatorInputFiles(inputs map[string][]NodeInput) map[string]string {
	return flowgraph.EvaluatorInputFiles(inputs)
}

func workflowCandidatePolicy(w *Workflow) string {
	return flowgraph.WorkflowCandidatePolicy(w)
}

func workflowOutcomes(r *store.Reader, id string, attempt int) (map[string]string, error) {
	return flowgraph.WorkflowOutcomes(r, id, attempt)
}

func workflowDone(w *Workflow, outcomes map[string]string) bool {
	return flowgraph.WorkflowDone(w, outcomes)
}

func copyBlockConflict(c *item.Conflict, conflictID string) *item.Conflict {
	return flowgraph.CopyBlockConflict(c, conflictID)
}

func stampDesignStageBuilt(raw []byte) ([]byte, bool) {
	return flowgraph.StampDesignStageBuilt(raw)
}

func stampGateRefusalDetail(docPath, outcome string, checks []EndingCheck) string {
	return flowgraph.StampGateRefusalDetail(docPath, outcome, checks)
}

func stampGateSettleFaults(r *store.Reader) ([]ItemFault, error) {
	return flowgraph.StampGateSettleFaults(r)
}

func legacyNeedsCompanionPlanSliceFaults(r *store.Reader) ([]ItemFault, error) {
	return flowgraph.LegacyNeedsCompanionPlanSliceFaults(r)
}

func reportMissingDetail(node, runID string) string {
	return flowgraph.ReportMissingDetail(node, runID)
}

func retainedReaders(r *store.Reader, id string, prev int, w *Workflow) (int, []string, error) {
	return flowgraph.RetainedReaders(r, id, prev, w)
}

func inGraphGroup(id, target string) bool {
	return flowgraph.InGraphGroup(id, target)
}

func proposalLater(w *Workflow, proposer, target string) bool {
	return flowgraph.ProposalLater(w, proposer, target)
}

func replaceProposalGraph(w *Workflow, target string, inner *Workflow) (*Workflow, error) {
	return flowgraph.ReplaceProposalGraph(w, target, inner)
}

func insertGraph(w *Workflow, mode, proposer string, inner *Workflow) (*Workflow, error) {
	return flowgraph.InsertGraph(w, mode, proposer, inner)
}

func hasOverlappingWritePieces(inner *Workflow) (string, bool) {
	return flowgraph.HasOverlappingWritePieces(inner)
}

func sortedNames[V any](m map[string]V) []string {
	return flowgraph.SortedNames(m)
}

func validateOutputWiring(w *Workflow) error {
	return flowgraph.ValidateOutputWiring(w)
}

func workflowHasNamedFiles(w *Workflow) bool {
	return flowgraph.WorkflowHasNamedFiles(w)
}

func uniqueJSON(raw []byte) error {
	return flowgraph.UniqueJSON(raw)
}

func objectorSessionReason(c item.Conflict, req *run.Request) string {
	return flowgraph.ObjectorSessionReason(c, req)
}

func nodeSourceAttempt(r *store.Reader, itemID string, attempt int, node string) (int, error) {
	return flowgraph.NodeSourceAttempt(r, itemID, attempt, node)
}

func effectiveNodeRuns(r *store.Reader, itemID string, attempt int) ([]workflowNodeRow, error) {
	return flowgraph.EffectiveNodeRuns(r, itemID, attempt)
}

func returnedNodeSource(r *store.Reader, itemID string, from, before int, node string) (int, bool, error) {
	return flowgraph.ReturnedNodeSource(r, itemID, from, before, node)
}

func copyPreservedPlanOutputs(srcDir, dstDir, skipFile string) error {
	return flowgraph.CopyPreservedPlanOutputs(srcDir, dstDir, skipFile)
}
