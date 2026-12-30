package drain

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/setupcheck"
	"github.com/mschulkind-oss/tillr/store"
)

func workflowNodeRunID(d Decision, index int) string {
	id := attemptRunID(d.ItemID, d.Attempt) + "-n" + strconv.Itoa(index+1)
	if d.Workflow.Revision > 0 {
		sum := sha256.Sum256([]byte(d.Workflow.Stages[index].ID))
		id += fmt.Sprintf("-g%d-%x", d.Workflow.Revision, sum[:8])
	}
	return id
}

func (l *Loop) settleProposal(tx *store.Tx, d *Decision, artifacts []nodeArtifact) error {
	var proposal *nodeArtifact
	for i := range artifacts {
		if artifacts[i].Type == "graph.proposal" {
			if proposal != nil {
				return fmt.Errorf("proposal-not-allowed: at most one proposal")
			}
			proposal = &artifacts[i]
		}
	}
	if proposal == nil {
		return nil
	}
	stage := d.Workflow.Stages[d.NodeIndex]
	var policy definition.GraphPolicy
	rec, err := definition.ForReader(tx.Reader())
	if err != nil {
		return err
	}
	if rec.Parsed.GraphPolicy != nil {
		policy = *rec.Parsed.GraphPolicy
	}
	if len(stage.MayReplace) == 0 && !policy.AllowDownstreamInsert && !policy.AllowAppendAfterFinished {
		return fmt.Errorf("proposal-not-allowed: %s", stage.ID)
	}
	var recorded, rule string
	err = tx.QueryRow(`SELECT after_graph,rule FROM graph_revisions WHERE proposing_run=?`, d.RunRequest.RunID).Scan(&recorded, &rule)
	if err == nil {
		if rule == "" {
			var w Workflow
			if err := json.Unmarshal([]byte(recorded), &w); err != nil {
				return err
			}
			d.Workflow = &w
		}
		return nil
	}
	if err != sql.ErrNoRows {
		return err
	}
	works, err := readPending(tx.Reader())
	if err != nil {
		return err
	}
	work := works[d.ItemID]
	if work != nil {
		if work.Decision.RunRequest == nil || work.Decision.RunRequest.RunID != d.RunRequest.RunID {
			return fmt.Errorf("proposal-owner: proposing run no longer owns graph")
		}
		// Validate against the snapshot owned by this settlement transaction, not a
		// stale caller copy. The proposer itself cannot have been replaced.
		if work.Decision.Workflow == nil || work.Decision.Workflow.Stages[work.Decision.NodeIndex].ID != stage.ID {
			return fmt.Errorf("proposal-owner: proposing node changed")
		}
		d.Workflow, d.NodeIndex = work.Decision.Workflow, work.Decision.NodeIndex
		stage = d.Workflow.Stages[d.NodeIndex]
	}
	before, err := json.Marshal(d.Workflow)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(proposal.Location)
	if err != nil {
		return err
	}
	p := graphProposal{}
	detail := ""
	refuse := func(r string, err error) { rule = r; detail = err.Error() }
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	if err := uniqueJSON(raw); err != nil {
		refuse("proposal-json", err)
	} else if err := decoder.Decode(&p); err != nil {
		refuse("proposal-json", err)
	} else if err := decoder.Decode(new(any)); err != io.EOF {
		refuse("proposal-json", fmt.Errorf("trailing content"))
	}
	var next *Workflow
	insert := p.Insert != ""
	if rule == "" && insert {
		switch {
		case p.Target != stage.ID:
			refuse("proposal-insert-target", fmt.Errorf("an insertion names the proposing stage %s, not %s", stage.ID, p.Target))
		case p.Insert == "downstream" && !policy.AllowDownstreamInsert, p.Insert != "downstream" && p.Insert != "append":
			refuse("proposal-insert-not-allowed", fmt.Errorf("graph_policy does not allow insert %q", p.Insert))
		case p.Insert == "append":
			reopened, err := reopenedFromFinished(tx.Reader(), rec.Parsed, d.ItemID)
			if err != nil {
				return err
			}
			if !policy.AllowAppendAfterFinished || !reopened {
				refuse("proposal-insert-not-allowed", fmt.Errorf("append needs graph_policy.allow_append_after_finished and a reopened item"))
			}
		}
	}
	if rule == "" && !insert {
		if !proposalLater(d.Workflow, stage.ID, p.Target) {
			refuse("proposal-target-order", fmt.Errorf("%s is not after %s", p.Target, stage.ID))
		}
	}
	if rule == "" && !insert {
		rows, err := tx.Query(`SELECT node_id FROM node_runs WHERE item_id=? AND attempt=?`, d.ItemID, d.Attempt)
		if err != nil {
			return err
		}
		started := false
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			if inGraphGroup(id, p.Target) {
				started = true
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if started {
			refuse("proposal-target-started", fmt.Errorf("%s or a descendant has a run", p.Target))
		}
	}
	if rule == "" && !insert {
		allowed := false
		for _, ref := range stage.MayReplace[p.Target] {
			if ref == p.Workflow {
				allowed = true
			}
		}
		if !allowed || !item.WorkflowRefValid(p.Workflow) {
			refuse("proposal-workflow-not-allowed", fmt.Errorf("%s is not allowed for %s", p.Workflow, p.Target))
		}
	}
	if rule == "" && insert && !item.WorkflowRefValid(p.Workflow) {
		refuse("proposal-workflow-not-allowed", fmt.Errorf("%s is not a valid workflow reference", p.Workflow))
	}
	if rule == "" {
		innerPath, origin, err := setupcheck.ResolveWorkflow(l.cfg.Root, p.Workflow)
		if err != nil {
			refuse("proposal-workflow-untracked", err)
		} else if !l.nonLanding {
			if _, err := setupcheck.CheckWorkflowGitTracked(l.cfg.Root, innerPath, origin); err != nil {
				refuse("proposal-workflow-untracked", err)
			}
		}
		if rule == "" {
			inner, err := expandWorkflow(l.cfg.Root, innerPath, l.cfg.Policy, map[string]bool{}, p.Args, nil)
			if err != nil {
				r := "proposal-workflow-invalid"
				if strings.Contains(err.Error(), "workflow-argument-") {
					r = "proposal-argument-bounds"
				}
				if strings.Contains(err.Error(), "workflow-write-scope") {
					r = "proposal-scope-outside-fence"
				}
				if strings.Contains(err.Error(), "workflow-unknown-seat") {
					r = "proposal-seat-unmapped"
				} else if strings.Contains(err.Error(), "workflow-read-only-seat-writes") {
					r = "proposal-read-only-seat-writes"
				} else if strings.Contains(err.Error(), "workflow-task-outside-scope") {
					r = "proposal-task-outside-scope"
				} else if strings.Contains(err.Error(), "workflow-task-forbids-commit") {
					r = "proposal-task-forbids-commit"
				}
				refuse(r, err)
			} else {
				if err := inner.CheckScopes(nil); err != nil {
					refuse("proposal-scope-outside-fence", err)
				} else if err := inner.CheckNodeTasks(l.cfg.Root); err != nil {
					r := "proposal-task-outside-scope"
					if strings.Contains(err.Error(), "workflow-task-forbids-commit") {
						r = "proposal-task-forbids-commit"
					}
					refuse(r, err)
				} else {
					_, _, pinned, err := item.ReadWorkflowSelection(tx.Reader(), d.ItemID)
					if err != nil {
						return err
					}
					if compatibilityReviewSlot(pinned) != "" && evaluatorSlot(inner) != "" {
						refuse("proposal-exit", fmt.Errorf("cannot replace the selected compatibility evaluator"))
					} else if p.Workflow == "build-pieces@v1" {
						if detail, overlap := hasOverlappingWritePieces(inner); overlap {
							refuse("proposal-overlapping-write-scope", fmt.Errorf("%s", detail))
						}
					}
					if rule == "" {
						if insert {
							next, err = insertGraph(d.Workflow, p.Insert, stage.ID, inner)
						} else {
							next, err = replaceProposalGraph(d.Workflow, p.Target, inner)
						}
						if err != nil {
							r := strings.SplitN(err.Error(), ":", 2)[0]
							refuse(r, err)
						}
					}
				}
			}
		}
	}
	after := before
	afterCount := len(d.Workflow.Stages)
	if rule == "" {
		after, err = json.Marshal(next)
		if err != nil {
			return err
		}
		afterCount = len(next.Stages)
	}
	if _, err := tx.Exec(`INSERT INTO graph_revisions(item_id,attempt,proposing_run,proposing_node,target,workflow,rule,detail,before_graph,after_graph,before_nodes,after_nodes,recorded_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, d.ItemID, d.Attempt, d.RunRequest.RunID, stage.ID, p.Target, p.Workflow, rule, detail, string(before), string(after), len(d.Workflow.Stages), afterCount, l.cfg.Now().UnixMilli()); err != nil {
		return err
	}
	if rule != "" {
		l.reportf("loop: %s %s graph proposal for %s (%s) refused (%s): %s\n", d.ItemID, stage.ID, p.Target, p.Workflow, rule, detail)
		return nil
	}
	// Compatibility review is removed only from the execution graph. Keep that
	// authority in the persisted revision, and do not let an inner graph replace it.
	_, _, pinned, err := item.ReadWorkflowSelection(tx.Reader(), d.ItemID)
	if err != nil {
		return err
	}
	judgeGraph := string(after)
	if compatibilityReviewSlot(pinned) != "" {
		judgeGraph = schema.CompatibilityJudgeGraph(d.SelectedWorkflow, judgeGraph)
	}
	if _, err := tx.Exec(`UPDATE workflow_selections SET judge_graph=?, judge_attempt=? WHERE item_id=?`, judgeGraph, d.Attempt, d.ItemID); err != nil {
		return err
	}
	d.Workflow = next
	if work != nil {
		work.Decision = *d
		return appendEffect(tx, graphChangedKind, d.RunRequest.RunID, work, l.cfg.Now().UTC())
	}
	return nil
}

func reopenedFromFinished(r *store.Reader, def definition.Definition, itemID string) (bool, error) {
	var current string
	err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&current)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if def.IsFinished(current) {
		return false, nil
	}
	rows, err := r.Query(`SELECT json_extract(payload, '$.state') FROM events WHERE object_type = 'item' AND object_id = ? AND json_valid(payload) AND json_type(payload, '$.state') = 'text' ORDER BY seq`, itemID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		if err := rows.Scan(&state); err != nil {
			return false, err
		}
		if def.IsFinished(state) {
			return true, nil
		}
	}
	return false, rows.Err()
}
