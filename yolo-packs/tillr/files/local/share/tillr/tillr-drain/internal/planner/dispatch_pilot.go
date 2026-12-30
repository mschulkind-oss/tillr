package planner

import (
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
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
