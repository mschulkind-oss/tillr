package flowgraph

import (
	"io"

	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/workflow"
)

const JoinConflictKind = "drain.join-conflict"

type Workflow = workflow.Workflow

type WorkflowWatch = workflow.WorkflowWatch

type WorkflowCycleAnchor = workflow.WorkflowCycleAnchor

type WorkflowOscillationPair = workflow.WorkflowOscillationPair

type WorkflowExit = workflow.WorkflowExit

type WorkflowGroup = workflow.WorkflowGroup

type WorkflowStage = workflow.WorkflowStage

type WorkflowEdge = workflow.WorkflowEdge

type WorkflowArgument = workflow.WorkflowArgument

type WorkflowPort = workflow.WorkflowPort

type WorkflowScope = workflow.WorkflowScope

// CheckWorkflows validates a file or directory without opening the item store.
func CheckWorkflows(root, target string, out io.Writer) bool {
	return workflow.CheckWorkflows(root, target, out)
}

func seatPolicyFor(policy *policy.Policy) *workflow.SeatPolicy {
	if policy == nil {
		return nil
	}
	return &workflow.SeatPolicy{
		Seats:           policy.Seats,
		ReadOnlySeats:   policy.ReadOnlySeats,
		SeatDeclaration: policy.SeatDeclaration(),
	}
}

func DecodeWorkflow(raw []byte, ref string) (*Workflow, error) {
	return workflow.DecodeWorkflow(raw, ref)
}

func LoadWorkflow(root, ref string, policy *policy.Policy) (*Workflow, error) {
	return workflow.LoadWorkflow(root, ref, seatPolicyFor(policy))
}

func LoadWorkflowWith(root, ref string, policy *policy.Policy, args map[string]any) (*Workflow, error) {
	return workflow.LoadWorkflowWith(root, ref, seatPolicyFor(policy), args)
}

func ReadWorkflow(root, p string, policy *policy.Policy, stack map[string]bool) (*Workflow, error) {
	return workflow.ReadWorkflow(root, p, seatPolicyFor(policy), stack)
}

func ExpandWorkflow(root, p string, policy *policy.Policy, stack map[string]bool, args map[string]any, symbols map[string]bool) (*Workflow, error) {
	return workflow.ExpandWorkflow(root, p, seatPolicyFor(policy), stack, args, symbols)
}

func BindWorkflow(root string, raw []byte, supplied map[string]any) ([]byte, error) {
	return workflow.BindWorkflow(root, raw, supplied)
}

func ScopeWithin(inner, outer []string) bool {
	return workflow.ScopeWithin(inner, outer)
}

func inheritWorkflowScope(w *Workflow, scope WorkflowScope) error {
	return workflow.InheritWorkflowScope(w, scope)
}

func ScopeForLane(paths []string, lane string) []string {
	return workflow.ScopeForLane(paths, lane)
}

func validateWorkflowWatchRefs(w *Workflow, stageIDs, seats map[string]bool) error {
	return workflow.ValidateWorkflowWatchRefs(w, stageIDs, seats)
}

func validateEvaluatorJudgeClasses(w *Workflow) error {
	return workflow.ValidateEvaluatorJudgeClasses(w)
}

func requiredWorkflowNodes(w *Workflow) []string {
	return workflow.RequiredWorkflowNodes(w)
}

func WorkflowSize(w *Workflow) (nodes, depth, fanout int) {
	return workflow.WorkflowSize(w)
}

const NodeAdvancedKind = "drain.node-advanced"

type NoChangeRecord struct {
	ItemID      string `json:"item_id"`
	Attempt     int    `json:"attempt"`
	NodeID      string `json:"node_id"`
	RunID       string `json:"run_id"`
	BaseSHA     string `json:"base_sha"`
	Cause       string `json:"cause"`
	Evidence    string `json:"evidence"`
	WhyNoChange string `json:"why_no_change"`
}

type PackSyncError struct{ Err error }

func (e *PackSyncError) Error() string { return e.Err.Error() }

func (e *PackSyncError) Unwrap() error { return e.Err }

func MalformedConflictVerdictPrompt(err error) string {
	return "Your artifacts/verdict output was invalid: " + err.Error() + ". Fix artifacts/verdict so it is strict JSON with verdict in {\"pass\", \"contradiction\"}, read_paths covering every file touched by the candidate's own changes (and at least one existing path outside docs/ when the diff cites code or config), and valid contradictions entries on \"contradiction\" (each entry an object with exactly the fields category, path, claim, checked, symbol_or_key and actual; no other field such as message is allowed, and category must be one of the five closed categories) (plus optional corrections entries {\"path\", \"old\", \"new\"} only on unambiguous wrong-symbol-or-type substitutions). End with RESULT: done."
}
