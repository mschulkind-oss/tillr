package drain

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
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
	if len(stage.MayReplace) == 0 {
		return fmt.Errorf("proposal-not-allowed: %s", stage.ID)
	}
	var recorded, rule string
	err := tx.QueryRow(`SELECT after_graph,rule FROM graph_revisions WHERE proposing_run=?`, d.RunRequest.RunID).Scan(&recorded, &rule)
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
	if rule == "" {
		if !proposalLater(d.Workflow, stage.ID, p.Target) {
			refuse("proposal-target-order", fmt.Errorf("%s is not after %s", p.Target, stage.ID))
		}
	}
	if rule == "" {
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
	if rule == "" {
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
	if rule == "" {
		innerPath, fromRepo, err := item.ResolveWorkflowFile(l.cfg.Root, p.Workflow)
		if err != nil {
			refuse("proposal-workflow-untracked", err)
		} else if fromRepo {
			rel := filepath.Join("config/tillr/workflows", p.Workflow+".json")
			if err := exec.Command("git", "-C", l.cfg.Root, "ls-files", "--error-unmatch", "--", rel).Run(); err != nil {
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
						if next, err = replaceProposalGraph(d.Workflow, p.Target, inner); err != nil {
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
		judgeGraph = store.CompatibilityJudgeGraph(d.SelectedWorkflow, judgeGraph)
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
