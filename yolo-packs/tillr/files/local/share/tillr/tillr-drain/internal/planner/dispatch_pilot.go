package planner

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	flowgraph "github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
	workflowir "github.com/mschulkind-oss/tillr/workflow"
)

const pilotScopeHold = drainmodel.ReasonIntakeSourcePaused + ": strict pilot dispatch scope"

// pilotDispatchAdmitted intersects the explicit inventory and committed attachments with
// cutoff eligibility. It never uses ordinary scope expansion or filters out faulted roots.
func pilotDispatchAdmitted(r *store.Reader, pilot *runtimeconfig.DispatchPilot, cutoff *heavy.MilestoneCutoff, cutoffMembers map[string]bool) (map[string]bool, error) {
	admitted := map[string]bool{}
	if pilot.State != runtimeconfig.PilotActive {
		return admitted, nil
	}
	if problem, err := runtimeconfig.DispatchPilotProblem(r, pilot, cutoff); err != nil || problem != "" {
		return admitted, err
	}
	for _, id := range pilot.RootIDs {
		if cutoffMembers[id] {
			admitted[id] = true
		}
	}
	splits, err := item.ReadAllSplits(r)
	if err != nil {
		return nil, err
	}
	children := map[string][]string{}
	for id, part := range item.SplitPartIndex(splits) {
		if cutoffMembers[id] {
			children[part.ParentID] = append(children[part.ParentID], id)
		}
	}
	rows, err := r.Query(`SELECT e.blocked_by, i.item_id, i.repair_kind
 FROM item_edges e JOIN items i ON i.item_id=e.item_id
 WHERE e.kind=? AND i.intake_source=? AND i.repair_kind!=''`, item.EdgeKindDerivedFrom, definition.IntakeSourceGenerated)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var parent, id, repairKind string
		if err := rows.Scan(&parent, &id, &repairKind); err != nil {
			return nil, err
		}
		if cutoffadmission.ValidRepairKind(repairKind) {
			children[parent] = append(children[parent], id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := attachPilotRecoveryChildren(r, children, cutoffMembers); err != nil {
		return nil, err
	}
	queue := append([]string(nil), pilot.RootIDs...)
	for len(queue) > 0 {
		parent := queue[0]
		queue = queue[1:]
		if !admitted[parent] {
			continue
		}
		for _, id := range children[parent] {
			if !admitted[id] {
				admitted[id] = true
				queue = append(queue, id)
			}
		}
	}
	return admitted, nil
}

func attachPilotRecoveryChildren(r *store.Reader, children map[string][]string, cutoffMembers map[string]bool) error {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='recovery_episodes')`).Scan(&exists); err != nil || !exists {
		return err
	}
	rows, err := r.Query(`SELECT e.root_id,e.child_id,i.intake_source,i.repair_kind
 FROM recovery_episodes e JOIN items i ON i.item_id=e.child_id
 WHERE e.state='awaiting' AND e.consumed_at=0 AND e.child_id!=''`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var root, child, source, kind string
		if err := rows.Scan(&root, &child, &source, &kind); err != nil {
			return err
		}
		if cutoffMembers[child] || (source == definition.IntakeSourceGenerated && cutoffadmission.ValidRepairKind(kind)) {
			children[root] = append(children[root], child)
		}
	}
	return rows.Err()
}

func pilotDispatchHold(r *store.Reader, pilot *runtimeconfig.DispatchPilot, itemID string) (string, error) {
	var cutoff heavy.CutoffState
	if err := heavy.ReadCutoffFromReader(r, &cutoff); err != nil {
		return "", err
	}
	members, err := MilestoneAdmittedSet(r, cutoff.Cutoff)
	if err != nil {
		return "", err
	}
	admitted, err := pilotDispatchAdmitted(r, pilot, cutoff.Cutoff, members)
	if err != nil {
		return "", err
	}
	if !admitted[itemID] {
		return pilotScopeHold, nil
	}
	return "", nil
}

// ReadPilotAdmission uses the same inventory and attachment rules as dispatch.
func ReadPilotAdmission(r *store.Reader) (map[string]bool, error) {
	pilot, err := runtimeconfig.ReadDispatchPilotFromReader(r)
	if err != nil || pilot == nil || pilot.State != runtimeconfig.PilotActive {
		return nil, err
	}
	var cutoff heavy.CutoffState
	if err := heavy.ReadCutoffFromReader(r, &cutoff); err != nil {
		return nil, err
	}
	members, err := MilestoneAdmittedSet(r, cutoff.Cutoff)
	if err != nil {
		return nil, err
	}
	return pilotDispatchAdmitted(r, pilot, cutoff.Cutoff, members)
}

func PilotCordBlocks(r *store.Reader, p faults.PilotPressure, row ItemRow) ([]faults.PilotCord, error) {
	if len(p.Cords) == 0 {
		return nil, nil
	}
	if row.IntakeSource != definition.IntakeSourceGenerated || !cutoffadmission.ValidRepairKind(row.RepairKind) {
		return p.Blocking(row.ItemID, row.Rank, nil), nil
	}
	rows, err := r.Query(`SELECT blocked_by FROM item_edges WHERE item_id=? AND kind=?`, row.ItemID, item.EdgeKindDerivedFrom)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var parents []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		parents = append(parents, id)
	}
	return p.Blocking(row.ItemID, row.Rank, parents), rows.Err()
}

const PilotDesignWorkflow = "pilot-rung-design"
const PilotRungSpent = "pilot-rung-design-spent"

type PilotRung struct {
	EpisodeID string
	Next      string
	ForcedRun string
}

// PilotBriefDigest records scope and proof, not the prose rendering, run
// generation, backend, or attempt ordinal.
func PilotBriefDigest(r *store.Reader, row ItemRow) (string, error) {
	rows, err := r.Query(`SELECT text FROM item_criteria WHERE item_id=?`, row.ItemID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var proof []string
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return "", err
		}
		proof = append(proof, text)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	for n := range proof {
		proof[n] = strings.Join(strings.Fields(proof[n]), " ")
	}
	paths := slices.Clone(row.Allowed)
	slices.Sort(paths)
	slices.Sort(proof)
	payload, err := json.Marshal([]any{slices.Compact(paths), slices.Compact(proof), row.DesignDoc, row.BodyRef})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(payload)), nil
}

func ReadPilotRung(r *store.Reader, row ItemRow) (PilotRung, error) {
	var rung PilotRung
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pilot_rung_episodes WHERE item_id=?)`, row.ItemID).Scan(&exists); err != nil || !exists {
		return rung, err
	}
	digest, err := PilotBriefDigest(r, row)
	if err != nil {
		return rung, err
	}
	err = r.QueryRow(`SELECT episode_id,next_seat,forced_run FROM pilot_rung_episodes WHERE item_id=? AND brief_digest=?`, row.ItemID, digest).Scan(&rung.EpisodeID, &rung.Next, &rung.ForcedRun)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return rung, err
}

func pilotDesignGraph() *flowgraph.Workflow {
	w := &flowgraph.Workflow{Name: PilotDesignWorkflow, Version: 1, Stages: []flowgraph.WorkflowStage{{ID: "resolve", Kind: "agent", Seat: "design", Access: "read_only", Ending: "report", SeatFit: &workflowir.SeatFit{Version: 1, Tools: []string{"read"}, Output: "design-or-spike", Proof: []string{"sources", "decisions"}}, Prompt: `The original work exhausted its build and tricky allowance. Do not retry or edit the checkout. Return one line SPLIT: <JSON split statement>, SPIKE_REQUEST: <version 1 S2 JSON request>, or OWNER_QUESTION: <JSON object with question, choices (at least two concrete dispositions), and evidence>. Then report RESULT: done. After a spike only SPLIT or OWNER_QUESTION is allowed.`}}, Exit: &flowgraph.WorkflowExit{RequiresNodes: []string{"resolve"}, RequiresCandidate: "no_commit"}}
	return w
}
