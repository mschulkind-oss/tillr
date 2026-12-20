package planner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/amendment"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

const plannerBatchChunk = 400

// readBlockedWaitingOnForItems batch-reads waiting_on metadata for the named items,
// matching item.ReadWaitingOn semantics (including legacy stores without the column).
func readBlockedWaitingOnForItems(r *store.Reader, itemIDs []string) (map[string]item.WaitingOn, error) {
	out := map[string]item.WaitingOn{}
	if r == nil || len(itemIDs) == 0 {
		return out, nil
	}
	for start := 0; start < len(itemIDs); start += plannerBatchChunk {
		end := min(start+plannerBatchChunk, len(itemIDs))
		batch := itemIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT item_id, COALESCE(waiting_on, '') FROM items WHERE item_id IN (`+placeholders+`)`, args...)
		if err != nil && strings.Contains(err.Error(), "no such column") {
			return out, nil
		}
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for rows.Next() {
			var id, raw string
			if err := rows.Scan(&id, &raw); err != nil {
				rows.Close()
				return nil, storelog.ReadFailure(err)
			}
			if raw == "" {
				continue
			}
			var w item.WaitingOn
			if err := json.Unmarshal([]byte(raw), &w); err != nil {
				rows.Close()
				return nil, storelog.ReadFailure(fmt.Errorf("reading blocked metadata for %q: %w", id, err))
			}
			out[id] = w
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, storelog.ReadFailure(err)
		}
		rows.Close()
	}
	return out, nil
}

// readConflictReturnEvidenceForItems batch-checks whether each item's latest run has a
// conflict refusal event, matching hasConflictReturnEvidence.
func readConflictReturnEvidenceForItems(r *store.Reader, itemIDs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if r == nil || len(itemIDs) == 0 {
		return out, nil
	}
	runToItems := map[string][]string{}
	runIDs := make([]string, 0, len(itemIDs))
	for start := 0; start < len(itemIDs); start += plannerBatchChunk {
		end := min(start+plannerBatchChunk, len(itemIDs))
		batch := itemIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT item_id, run_id FROM runs WHERE rowid IN (SELECT MAX(rowid) FROM runs WHERE item_id IN (`+placeholders+`) GROUP BY item_id)`, args...)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for rows.Next() {
			var itemID, runID string
			if err := rows.Scan(&itemID, &runID); err != nil {
				rows.Close()
				return nil, storelog.ReadFailure(err)
			}
			if runID == "" {
				continue
			}
			if _, seen := runToItems[runID]; !seen {
				runIDs = append(runIDs, runID)
			}
			runToItems[runID] = append(runToItems[runID], itemID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, storelog.ReadFailure(err)
		}
		rows.Close()
	}
	if len(runIDs) == 0 {
		return out, nil
	}
	for start := 0; start < len(runIDs); start += plannerBatchChunk {
		end := min(start+plannerBatchChunk, len(runIDs))
		batch := runIDs[start:end]
		args := make([]any, 0, len(batch)+2)
		args = append(args, storelog.RefusalKind)
		for _, id := range batch {
			args = append(args, id)
		}
		args = append(args, runhistory.RefusalConflict)
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT DISTINCT object_id FROM events WHERE kind = ? AND object_type = 'run' AND object_id IN (`+placeholders+`) AND json_extract(payload, '$.step') = ?`, args...)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for rows.Next() {
			var runID string
			if err := rows.Scan(&runID); err != nil {
				rows.Close()
				return nil, storelog.ReadFailure(err)
			}
			for _, itemID := range runToItems[runID] {
				out[itemID] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, storelog.ReadFailure(err)
		}
		rows.Close()
	}
	return out, nil
}

// readStoredBlockFieldsForItems batch-reads title, body_ref, and criteria for itemIDs,
// matching runhistory.ReadStoredBlockFields.
func readStoredBlockFieldsForItems(r *store.Reader, itemIDs []string) (map[string]runhistory.StoredBlockFields, error) {
	out := make(map[string]runhistory.StoredBlockFields, len(itemIDs))
	if r == nil || len(itemIDs) == 0 {
		return out, nil
	}
	for start := 0; start < len(itemIDs); start += plannerBatchChunk {
		end := min(start+plannerBatchChunk, len(itemIDs))
		batch := itemIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT item_id, title, COALESCE(body_ref,'') FROM items WHERE item_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for rows.Next() {
			var id, title, bodyRef string
			if err := rows.Scan(&id, &title, &bodyRef); err != nil {
				rows.Close()
				return nil, storelog.ReadFailure(err)
			}
			out[id] = runhistory.StoredBlockFields{
				Title:    title,
				BodyRef:  bodyRef,
				Criteria: [][2]string{},
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, storelog.ReadFailure(err)
		}
		rows.Close()

		cRows, err := r.Query(`SELECT item_id, criterion_id, text FROM item_criteria WHERE item_id IN (`+placeholders+`) ORDER BY item_id, `+itemmeta.CriterionOrderSQL("criterion_id"), args...)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for cRows.Next() {
			var id, cid, text string
			if err := cRows.Scan(&id, &cid, &text); err != nil {
				cRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			if f, ok := out[id]; ok {
				f.Criteria = append(f.Criteria, [2]string{cid, text})
				out[id] = f
			}
		}
		if err := cRows.Err(); err != nil {
			cRows.Close()
			return nil, storelog.ReadFailure(err)
		}
		cRows.Close()
	}
	return out, nil
}

// computeRunInputsBatch computes RunInputs for all readyRows, reusing the policy hash,
// build hash, workflow file hashes, and empty allowed-paths hash across rows.
func computeRunInputsBatch(ctx context.Context, rows []ItemRow, stored map[string]runhistory.StoredBlockFields, pol *policyPkg.Policy, root, buildHash string) (map[string]*runhistory.RunInputs, error) {
	out := make(map[string]*runhistory.RunInputs, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	var seatLists any
	if pol != nil {
		seatLists = pol.SeatLists
	}
	policyHash, err := drainmodel.InputHash([]any{pol, seatLists})
	if err != nil {
		return nil, err
	}
	nilAllowedHash, err := drainmodel.InputHash([]string(nil))
	if err != nil {
		return nil, err
	}
	emptyAllowedHash, err := drainmodel.InputHash([]string{})
	if err != nil {
		return nil, err
	}
	workflowHashes := map[string]string{}
	for _, row := range rows {
		fields := stored[row.ItemID]
		var body string
		if fields.BodyRef == "" || root == "" {
			body, err = item.DefinitionBody(root, fields.BodyRef, row.ItemID)
		} else {
			body, err = runhistory.Gather(ctx, "definition body "+fields.BodyRef+" of "+row.ItemID+" in "+root, func(context.Context) (string, error) {
				return item.DefinitionBody(root, fields.BodyRef, row.ItemID)
			})
		}
		if err != nil {
			return nil, err
		}
		wfHash, cached := workflowHashes[row.Workflow]
		if !cached {
			var workflowBody, workflowError string
			if row.Workflow != "" && item.WorkflowRefValid(row.Workflow) {
				path := filepath.Join(root, "config", "tillr", "workflows", row.Workflow+".json")
				raw, rErr := runhistory.Gather(ctx, "read "+path, func(context.Context) (string, error) {
					raw, err := os.ReadFile(path)
					return string(raw), err
				})
				if runhistory.IsGatherMiss(rErr) {
					return nil, rErr
				}
				workflowBody = raw
				if rErr != nil {
					workflowError = rErr.Error()
				}
			}
			wfHash, err = drainmodel.InputHash([]any{workflowBody, workflowError})
			if err != nil {
				return nil, err
			}
			workflowHashes[row.Workflow] = wfHash
		}
		itemBlockHash, err := runhistory.ItemBlockHash(runhistory.BlockFields{
			Title:     fields.Title,
			BodyRef:   fields.BodyRef,
			DesignDoc: row.DesignDoc,
			Seat:      row.Seat,
			Workflow:  row.Workflow,
			Criteria:  fields.Criteria,
		}, body)
		if err != nil {
			return nil, err
		}
		var allowedHash string
		if row.Allowed == nil {
			allowedHash = nilAllowedHash
		} else if len(row.Allowed) == 0 {
			allowedHash = emptyAllowedHash
		} else {
			allowedHash, err = drainmodel.InputHash(row.Allowed)
			if err != nil {
				return nil, err
			}
		}
		out[row.ItemID] = &runhistory.RunInputs{
			WorkflowDefinition: wfHash,
			ItemBlock:          itemBlockHash,
			AllowedPaths:       allowedHash,
			BackendPolicy:      policyHash,
			TillrBuild:         buildHash,
		}
	}
	return out, nil
}

// readRequestMetaForItems batch-reads seat_explicit and filed_by metadata for itemIDs,
// matching requestmeta.SeatExplicit and requestmeta.Filer semantics.
func readRequestMetaForItems(r *store.Reader, itemIDs []string) (map[string]bool, map[string]string, error) {
	seatExplicit := map[string]bool{}
	filedBy := map[string]string{}
	if r == nil || len(itemIDs) == 0 {
		return seatExplicit, filedBy, nil
	}
	var hasReqSeatExplicit, hasReqFiledBy, hasItemsFiledBy bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('request_words') WHERE name = 'seat_explicit')`).Scan(&hasReqSeatExplicit); err != nil {
		return nil, nil, err
	}
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('request_words') WHERE name = 'filed_by')`).Scan(&hasReqFiledBy); err != nil {
		return nil, nil, err
	}
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'filed_by')`).Scan(&hasItemsFiledBy); err != nil {
		return nil, nil, err
	}

	if hasReqSeatExplicit || hasReqFiledBy {
		seCol := "0"
		if hasReqSeatExplicit {
			seCol = "COALESCE(seat_explicit, 0)"
		}
		fbCol := "''"
		if hasReqFiledBy {
			fbCol = "COALESCE(filed_by, '')"
		}
		for start := 0; start < len(itemIDs); start += plannerBatchChunk {
			end := min(start+plannerBatchChunk, len(itemIDs))
			batch := itemIDs[start:end]
			args := make([]any, len(batch))
			for i, id := range batch {
				args[i] = id
			}
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			rows, err := r.Query(`SELECT item_id, `+seCol+`, `+fbCol+` FROM request_words WHERE item_id IN (`+placeholders+`)`, args...)
			if err != nil {
				return nil, nil, err
			}
			for rows.Next() {
				var id, fb string
				var se int
				if err := rows.Scan(&id, &se, &fb); err != nil {
					rows.Close()
					return nil, nil, err
				}
				if se != 0 {
					seatExplicit[id] = true
				}
				if fb = strings.TrimSpace(fb); fb != "" {
					filedBy[id] = fb
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return nil, nil, err
			}
			rows.Close()
		}
	}

	var missing []string
	for _, id := range itemIDs {
		if filedBy[id] == "" {
			missing = append(missing, id)
		}
	}
	if hasItemsFiledBy && len(missing) > 0 {
		for start := 0; start < len(missing); start += plannerBatchChunk {
			end := min(start+plannerBatchChunk, len(missing))
			batch := missing[start:end]
			args := make([]any, len(batch))
			for i, id := range batch {
				args[i] = id
			}
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			rows, err := r.Query(`SELECT item_id, COALESCE(filed_by, '') FROM items WHERE item_id IN (`+placeholders+`)`, args...)
			if err != nil {
				return nil, nil, err
			}
			for rows.Next() {
				var id, fb string
				if err := rows.Scan(&id, &fb); err != nil {
					rows.Close()
					return nil, nil, err
				}
				if fb = strings.TrimSpace(fb); fb != "" {
					filedBy[id] = fb
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return nil, nil, err
			}
			rows.Close()
		}
		var stillMissing []string
		for _, id := range missing {
			if filedBy[id] == "" {
				stillMissing = append(stillMissing, id)
			}
		}
		missing = stillMissing
	}

	if len(missing) > 0 {
		for start := 0; start < len(missing); start += plannerBatchChunk {
			end := min(start+plannerBatchChunk, len(missing))
			batch := missing[start:end]
			args := make([]any, len(batch))
			for i, id := range batch {
				args[i] = id
			}
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			rows, err := r.Query(`SELECT object_id, TRIM(json_extract(payload, '$.placed_by')) FROM events
 WHERE object_type = 'item' AND object_id IN (`+placeholders+`) AND kind = 'item.update'
   AND TRIM(COALESCE(json_extract(payload, '$.placed_by'), '')) != ''
 ORDER BY seq ASC`, args...)
			if err != nil {
				return nil, nil, err
			}
			for rows.Next() {
				var id, fb string
				if err := rows.Scan(&id, &fb); err != nil {
					rows.Close()
					return nil, nil, err
				}
				if fb != "" && filedBy[id] == "" {
					filedBy[id] = fb
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return nil, nil, err
			}
			rows.Close()
		}
	}

	return seatExplicit, filedBy, nil
}

// readCommandNodeHoldCandidates returns the subset of itemIDs that have at least one
// node_runs row with an outcome that commandNodeHold or unreadAnswerHold inspects.
func readCommandNodeHoldCandidates(r *store.Reader, itemIDs []string) ([]string, error) {
	if r == nil || len(itemIDs) == 0 {
		return nil, nil
	}
	var out []string
	for start := 0; start < len(itemIDs); start += plannerBatchChunk {
		end := min(start+plannerBatchChunk, len(itemIDs))
		batch := itemIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT DISTINCT item_id FROM node_runs WHERE item_id IN (`+placeholders+`) AND outcome IN ('failed','fault','refused','unjudged','repeating-call','blocked')`, args...)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, storelog.ReadFailure(err)
			}
			out = append(out, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, storelog.ReadFailure(err)
		}
		rows.Close()
	}
	return out, nil
}

// ReadInputDecisionsForRuns loads the latest drain.inputs Decision for each
// runID via events_by_object without scanning the full drain.inputs history.
func ReadInputDecisionsForRuns(r *store.Reader, runIDs []string) (map[string]Decision, error) {
	decisions := make(map[string]Decision, len(runIDs))
	loaded := make(map[string]bool, len(runIDs))
	if err := readInputDecisionsForRuns(r, runIDs, decisions, loaded); err != nil {
		return nil, err
	}
	return decisions, nil
}

// readInputDecisionsForRuns batch-loads the latest drain.input_recorded Decision for
// every runID in runIDs and marks all of them loaded so p.inputDecision never issues
// per-run SQLite queries for open runs.
func readInputDecisionsForRuns(r *store.Reader, runIDs []string, decisions map[string]Decision, loaded map[string]bool) error {
	if r == nil || len(runIDs) == 0 {
		return nil
	}
	for _, id := range runIDs {
		if id != "" {
			loaded[id] = true
		}
	}
	latest := map[string][]byte{}
	for start := 0; start < len(runIDs); start += plannerBatchChunk {
		end := min(start+plannerBatchChunk, len(runIDs))
		batch := runIDs[start:end]
		args := make([]any, 0, len(batch)+1)
		for _, id := range batch {
			args = append(args, id)
		}
		args = append(args, runhistory.InputRecordedKind)
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT object_id, payload FROM events WHERE object_id IN (`+placeholders+`) AND +kind = ? ORDER BY seq ASC`, args...)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		for rows.Next() {
			var id string
			var payload []byte
			if err := rows.Scan(&id, &payload); err != nil {
				rows.Close()
				return storelog.ReadFailure(err)
			}
			cp := make([]byte, len(payload))
			copy(cp, payload)
			latest[id] = cp
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return storelog.ReadFailure(err)
		}
		rows.Close()
	}
	for id, payload := range latest {
		var d Decision
		if err := json.Unmarshal(payload, &d); err != nil {
			continue
		}
		if err := HydrateDecision(r, &d); err != nil {
			return storelog.ReadFailure(err)
		}
		decisions[id] = d
	}
	return nil
}

// readPendingLeftUndoneForItems pre-filters openItemIDs against request_left_undone
// in batch chunks so amendment.ReadPendingLeftUndoneForItems is only called for items
// that actually have rows in request_left_undone.
func readPendingLeftUndoneForItems(r *store.Reader, itemIDs []string) (map[string][]item.LeftUndoneEntry, error) {
	out := map[string][]item.LeftUndoneEntry{}
	if r == nil || len(itemIDs) == 0 {
		return out, nil
	}
	var exists int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='request_left_undone'`).Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return out, nil
	}
	var present []string
	for start := 0; start < len(itemIDs); start += plannerBatchChunk {
		end := min(start+plannerBatchChunk, len(itemIDs))
		batch := itemIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT DISTINCT item_id FROM request_left_undone WHERE item_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			present = append(present, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	if len(present) == 0 {
		return out, nil
	}
	return amendment.ReadPendingLeftUndoneForItems(r, present)
}
