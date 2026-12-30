package drain

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/setupcheck"
	"github.com/mschulkind-oss/tillr/store"
)

// WorkflowDefaultDiagnostics validates all defaults at startup, even unused seats.
// Invalid defaults hold affected items rather than stopping unrelated seats.
func WorkflowDefaultDiagnostics(root string, defaults map[string]string, policy *Policy) []string {
	seats := make([]string, 0, len(defaults))
	for seat := range defaults {
		seats = append(seats, seat)
	}
	sort.Strings(seats)
	var lines []string
	for _, seat := range seats {
		if _, err := loadDefaultWorkflow(root, seat, defaults[seat], policy); err != nil {
			lines = append(lines, err.Error())
		}
	}
	return lines
}

func loadDefaultWorkflow(root, seat, ref string, policy *Policy) (*Workflow, error) {
	key := "workflows.default." + seat
	if !item.WorkflowRefValid(ref) {
		return nil, fmt.Errorf("%s: workflow-reference: %q", key, ref)
	}
	wfPath, origin, err := setupcheck.ResolveWorkflow(root, ref)
	if err != nil {
		path := filepath.Join("config", "tillr", "workflows", ref+".json")
		return nil, fmt.Errorf("%s: workflow-missing-reference: %s: no tracked workflow defines %s", key, path, ref)
	}
	if rel, err := setupcheck.CheckWorkflowGitTracked(root, wfPath, origin); err != nil {
		if rel == "" {
			rel = filepath.Join("config", "tillr", "workflows", ref+".json")
		}
		return nil, fmt.Errorf("%s: workflow-missing-reference: %s: no tracked workflow defines %s", key, rel, ref)
	}
	var w *Workflow
	if ref == singleWorkerWorkflow {
		targetSeat := seat
		if seat == conflictDesignSeat {
			targetSeat = "design"
		}
		w, err = loadSingleWorkerWorkflow(root, targetSeat, policy)
	} else {
		w, err = loadWorkflow(root, ref, policy)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	return w, nil
}

type storedWorkflowSelection struct {
	selected string
	source   string
	graph    string
}

func selectWorkflow(r *store.Reader, root string, row itemRow, defaults map[string]string, policy *Policy) (*Workflow, string, string, error) {
	// Generated repairs and rebase requests already specify their work and delivery.
	if IsGeneratedRepair(row.ItemID) {
		seat := row.Seat
		if seat == "" {
			seat = "build"
		}
		w, err := loadSingleWorkerWorkflow(root, seat, policy)
		return w, singleWorkerWorkflow, "repair", err
	}
	if item.IsCommentItem(row.ItemID) {
		seat := row.Seat
		if seat == "" {
			seat = "design"
		}
		w, err := loadSingleWorkerWorkflow(root, seat, policy)
		return w, singleWorkerWorkflow, "comment", err
	}
	selected, source, graph, err := item.ReadWorkflowSelection(r, row.ItemID)
	if err != nil {
		return nil, "", "", err
	}
	return selectWorkflowFromStored(storedWorkflowSelection{selected: selected, source: source, graph: graph}, root, row, defaults, policy)
}

// selectWorkflowDeferred reads the stored workflow selection for row (the only part that
// needs r) and returns a loader that resolves the workflow file once the transaction ends.
func selectWorkflowDeferred(r *store.Reader, root string, row itemRow, defaults map[string]string, policy *Policy) func() (*Workflow, string, string, error) {
	if IsGeneratedRepair(row.ItemID) || item.IsCommentItem(row.ItemID) {
		return func() (*Workflow, string, string, error) {
			return selectWorkflow(nil, root, row, defaults, policy)
		}
	}
	selected, source, graph, err := item.ReadWorkflowSelection(r, row.ItemID)
	if err != nil {
		return func() (*Workflow, string, string, error) { return nil, "", "", err }
	}
	return func() (*Workflow, string, string, error) {
		return selectWorkflowFromStored(storedWorkflowSelection{selected: selected, source: source, graph: graph}, root, row, defaults, policy)
	}
}

// isRequestDefaultSelection recognizes requests that materialized the configured
// default into items.workflow before selection provenance distinguished defaults from blocks.
func isRequestDefaultSelection(row itemRow, selected string) bool {
	return selected != "" && selected == row.Workflow &&
		(row.IntakeSource == item.IntakeSourceRequest || strings.HasPrefix(row.ItemID, "item-request-"))
}

func selectWorkflowFromStored(stored storedWorkflowSelection, root string, row itemRow, defaults map[string]string, policy *Policy) (*Workflow, string, string, error) {
	if IsGeneratedRepair(row.ItemID) {
		seat := row.Seat
		if seat == "" {
			seat = "build"
		}
		w, err := loadSingleWorkerWorkflow(root, seat, policy)
		return w, singleWorkerWorkflow, "repair", err
	}
	if item.IsCommentItem(row.ItemID) {
		seat := row.Seat
		if seat == "" {
			seat = "design"
		}
		w, err := loadSingleWorkerWorkflow(root, seat, policy)
		return w, singleWorkerWorkflow, "comment", err
	}
	selected, source, graph := stored.selected, stored.source, stored.graph
	var err error
	if source != "" {
		requestDefault := source == "block" && isRequestDefaultSelection(row, selected)
		if (source == "default" || source == "implicit" || requestDefault) && row.State != StateInProgress {
			currentDefault := row.KindDefaultWorkflow
			if currentDefault == "" {
				currentDefault = defaults[row.Seat]
			}
			if currentDefault != "" && (currentDefault != selected || requestDefault) {
				if currentDefault == singleWorkerWorkflow {
					w, err := loadSingleWorkerWorkflow(root, row.Seat, policy)
					return w, currentDefault, "default", err
				}
				w, err := loadDefaultWorkflow(root, row.Seat, currentDefault, policy)
				if err == nil {
					err = applyWorkThenJudgeItemSeat(w, row.Seat, policy)
				}
				return w, currentDefault, "default", err
			}
		}
		if graph == "" {
			if selected == "" || selected == singleWorkerWorkflow {
				w, err := loadSingleWorkerWorkflow(root, row.Seat, policy)
				return w, selected, source, err
			}
			return nil, selected, source, nil
		}
		var w Workflow
		if err := json.Unmarshal([]byte(graph), &w); err != nil {
			return nil, selected, source, fmt.Errorf("stored workflow graph: %w", err)
		}
		if selected != "" && !flowgraph.WorkflowMatchesSelection(selected, &w) {
			if source == "default" || source == "implicit" {
				return selectWorkflowFromStored(storedWorkflowSelection{}, root, row, defaults, policy)
			}
			var reloaded *Workflow
			if selected == singleWorkerWorkflow {
				reloaded, err = loadSingleWorkerWorkflow(root, row.Seat, policy)
			} else {
				reloaded, err = loadWorkflowWith(root, selected, policy, row.WorkflowArgs)
				if err == nil {
					err = applyWorkThenJudgeItemSeat(reloaded, row.Seat, policy)
				}
			}
			if err != nil {
				return nil, selected, source, fmt.Errorf("stored workflow graph %q does not match selection %q and cannot be reloaded: %w", flowgraph.CanonicalWorkflowRef(&w), selected, err)
			}
			return reloaded, selected, source, nil
		}
		// The compatibility step uses the existing post-worker review transport;
		// the graph runner must not dispatch it a second time.
		if review := compatibilityReviewSlot(graph); review != "" && evaluatorSlot(&w) == review {
			w.Stages = slices.DeleteFunc(w.Stages, func(s WorkflowStage) bool { return s.ID == review })
			w.Edges = slices.DeleteFunc(w.Edges, func(e WorkflowEdge) bool { return e.To == review })
			w.Exit.RequiresNodes = slices.DeleteFunc(w.Exit.RequiresNodes, func(s string) bool { return s == review })
			w.Exit.EvaluatorSlot = ""
			if len(w.Stages) == 0 && selected == singleWorkerWorkflow {
				w, err := loadSingleWorkerWorkflow(root, row.Seat, policy)
				return w, selected, source, err
			}
		}
		if (selected == singleWorkerWorkflow || (selected == "" && w.Name == "single-worker")) && row.Seat != "" {
			if policy != nil && policy.Seats[row.Seat] == "" {
				return nil, selected, source, fmt.Errorf("workflow-unknown-seat: work: seat %s is not mapped by policy; %s", row.Seat, policy.SeatDeclaration())
			}
			for i := range w.Stages {
				if w.Stages[i].ID == "work" {
					w.Stages[i].Seat = row.Seat
				}
			}
		}
		if err := applyWorkThenJudgeItemSeat(&w, row.Seat, policy); err != nil {
			return nil, selected, source, err
		}
		return &w, selected, source, nil
	}
	if strings.HasPrefix(row.ItemID, "item-part-") {
		w, err := loadSingleWorkerWorkflow(root, row.Seat, policy)
		return w, singleWorkerWorkflow, "split-part", err
	}
	selected, source = row.Workflow, "block"
	if isRequestDefaultSelection(row, selected) && row.State != StateInProgress {
		currentDefault := row.KindDefaultWorkflow
		if currentDefault == "" {
			currentDefault = defaults[row.Seat]
		}
		if currentDefault != "" {
			if currentDefault == singleWorkerWorkflow {
				w, err := loadSingleWorkerWorkflow(root, row.Seat, policy)
				return w, currentDefault, "default", err
			}
			w, err := loadDefaultWorkflow(root, row.Seat, currentDefault, policy)
			if err == nil {
				err = applyWorkThenJudgeItemSeat(w, row.Seat, policy)
			}
			return w, currentDefault, "default", err
		}
	}
	if selected == "" && row.KindDefaultWorkflow != "" {
		selected, source = row.KindDefaultWorkflow, "default"
	}
	if selected == "" {
		selected, source = defaults[row.Seat], "default"
	}
	if selected == "" && row.Kind == "" && isDesignItemRow(row) && row.Seat == "plan" {
		selected, source = "planned-build@v1", "default"
	}
	if selected == "" {
		w, err := loadSingleWorkerWorkflow(root, row.Seat, policy)
		return w, singleWorkerWorkflow, "implicit", err
	}
	if selected == singleWorkerWorkflow {
		w, err := loadSingleWorkerWorkflow(root, row.Seat, policy)
		return w, selected, source, err
	}
	var w *Workflow
	if source == "default" {
		w, err = loadDefaultWorkflow(root, row.Seat, selected, policy)
	} else {
		w, err = loadWorkflowWith(root, selected, policy, row.WorkflowArgs)
	}
	if err == nil {
		err = applyWorkThenJudgeItemSeat(w, row.Seat, policy)
	}
	return w, selected, source, err
}

// applyWorkThenJudgeItemSeat gives the work stage of work-then-judge workflows the item's
// seat and leaves the judge stage on its own review seat. An unmapped seat fails as
// single-worker@v1 does.
func applyWorkThenJudgeItemSeat(w *Workflow, seat string, policy *Policy) error {
	if !isWorkThenJudgeWorkflow(w) || seat == "" {
		return nil
	}
	if policy != nil && policy.Seats[seat] == "" {
		return fmt.Errorf("workflow-unknown-seat: work: seat %s is not mapped by policy; %s", seat, policy.SeatDeclaration())
	}
	for i := range w.Stages {
		if w.Stages[i].ID == "work" {
			w.Stages[i].Seat = seat
		}
	}
	return nil
}

func recordWorkflowSelection(tx *store.Tx, d Decision) error {
	if d.WorkflowSource == "" {
		return nil
	}
	graph := ""
	if d.Workflow != nil {
		if d.SelectedWorkflow != "" && !flowgraph.WorkflowMatchesSelection(d.SelectedWorkflow, d.Workflow) {
			return fmt.Errorf("workflow graph %q does not match selection %q", flowgraph.CanonicalWorkflowRef(d.Workflow), d.SelectedWorkflow)
		}
		raw, err := json.Marshal(d.Workflow)
		if err != nil {
			return err
		}
		graph = string(raw)
	}
	var mode string
	if err := tx.QueryRow(`SELECT judge_mode FROM items WHERE item_id=?`, d.ItemID).Scan(&mode); err != nil {
		return err
	}
	if mode == "agent" {
		graph = schema.CompatibilityJudgeGraph(d.SelectedWorkflow, graph)
	}
	if d.SelectedWorkflow != "" && graph != "" {
		var written Workflow
		if json.Unmarshal([]byte(graph), &written) != nil || !flowgraph.WorkflowMatchesSelection(d.SelectedWorkflow, &written) {
			return fmt.Errorf("workflow graph after judge compatibility does not match selection %q", d.SelectedWorkflow)
		}
		var previous string
		err := tx.QueryRow(`SELECT graph FROM workflow_selections WHERE item_id=? AND workflow=?`, d.ItemID, d.SelectedWorkflow).Scan(&previous)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if previous != "" && previous != graph {
			var old Workflow
			if json.Unmarshal([]byte(previous), &old) != nil || !flowgraph.WorkflowMatchesSelection(d.SelectedWorkflow, &old) {
				// Repair only the poisoned graph we read, not a valid frozen selection.
				if _, err := tx.Exec(`UPDATE workflow_selections SET graph=? WHERE item_id=? AND workflow=? AND graph=?`, graph, d.ItemID, d.SelectedWorkflow, previous); err != nil {
					return err
				}
			}
		}
	}
	revised := ""
	if d.Workflow != nil && d.Workflow.Revision > 0 {
		revised = graph
	}
	_, err := tx.Exec(`INSERT INTO workflow_selections(item_id,workflow,source,graph,judge_graph,judge_attempt) VALUES(?,?,?,?,?,?)
ON CONFLICT(item_id) DO UPDATE SET
	workflow=CASE WHEN workflow_selections.source IN ('default','implicit') AND workflow_selections.workflow <> excluded.workflow
		OR (workflow_selections.source = 'block' AND excluded.source = 'default') THEN excluded.workflow ELSE workflow_selections.workflow END,
	source=CASE WHEN workflow_selections.source IN ('default','implicit') AND workflow_selections.workflow <> excluded.workflow
		OR (workflow_selections.source = 'block' AND excluded.source = 'default') THEN excluded.source ELSE workflow_selections.source END,
	graph=CASE WHEN workflow_selections.source IN ('default','implicit') AND workflow_selections.workflow <> excluded.workflow
		OR (workflow_selections.source = 'block' AND excluded.source = 'default') THEN excluded.graph ELSE workflow_selections.graph END,
	judge_graph=excluded.judge_graph,
	judge_attempt=excluded.judge_attempt
WHERE (workflow_selections.source IN ('default','implicit') AND workflow_selections.workflow <> excluded.workflow)
   OR (workflow_selections.source = 'block' AND excluded.source = 'default')
   OR (workflow_selections.judge_attempt <> excluded.judge_attempt AND (workflow_selections.judge_graph <> '' OR excluded.judge_graph <> ''))`,
		d.ItemID, d.SelectedWorkflow, d.WorkflowSource, graph, revised, d.Attempt)
	return err
}

const (
	conflictDesignSeat       = "conflict-design"
	conflictAnswerWorkflow   = "conflict-answer@v1"
	conflictAnswerReviewSeat = "review"
)

// conflictDesignWorkflow answers the workflow a conflict-design dispatch runs, or nil for
// the single-turn design run. An explicit workflows.default["conflict-design"] wins
// (single-worker@v1 opts out); otherwise conflict-answer@v1 attaches whenever the policy
// maps the review seat, and an unmapped review seat falls back to the single turn.
// It never reads or writes workflow_selections: that row is the blocked item's own.
func conflictDesignWorkflow(root string, defaults map[string]string, policy *Policy) (*Workflow, error) {
	if ref := defaults[conflictDesignSeat]; ref != "" {
		if ref == singleWorkerWorkflow {
			return nil, nil
		}
		return loadDefaultWorkflow(root, conflictDesignSeat, ref, policy)
	}
	if policy == nil || policy.Seats[conflictAnswerReviewSeat] == "" {
		return nil, nil
	}
	return loadWorkflow(root, conflictAnswerWorkflow, policy)
}
