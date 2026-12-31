package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// NodeResettledKind records an operator-triggered re-settlement of a finished node's
// declared outputs on disk into node_artifacts.
const NodeResettledKind = "drain.node.resettled"

func init() {
	if err := event.Register(NodeResettledKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// ReSettleRequest describes an operator request to re-verify and index a passed
// workflow node's declared outputs into node_artifacts.
type ReSettleRequest struct {
	StorePath string
	Root      string
	RunID     string
	By        string
	Why       string
	At        time.Time
}

// ReSettleResult summarizes what ReSettleNode recorded.
type ReSettleResult struct {
	ItemID        string         `json:"item_id"`
	Attempt       int            `json:"attempt"`
	NodeID        string         `json:"node_id"`
	RunID         string         `json:"run_id"`
	Artifacts     []nodeArtifact `json:"artifacts"`
	ClearedFault  bool           `json:"cleared_fault,omitempty"`
	AlreadySynced bool           `json:"already_synced,omitempty"`
}

type nodeResettledPayload struct {
	ItemID    string         `json:"item_id"`
	Attempt   int            `json:"attempt"`
	NodeID    string         `json:"node_id"`
	RunID     string         `json:"run_id"`
	By        string         `json:"by"`
	Why       string         `json:"why"`
	Artifacts []nodeArtifact `json:"artifacts"`
}

// ReSettleNode validates declared outputs on disk for an already-passed workflow node run
// and idempotently records them in node_artifacts, clearing any matching node-input-missing
// stage-failed fault on the item.
func ReSettleNode(ctx context.Context, req ReSettleRequest) (ReSettleResult, error) {
	if req.StorePath == "" {
		return ReSettleResult{}, Usagef("re-settle needs --store <path> (or --root <repository>)")
	}
	if req.Root == "" {
		return ReSettleResult{}, Usagef("re-settle needs --root <repository>")
	}
	if req.RunID == "" {
		return ReSettleResult{}, Usagef("re-settle needs --run <run-id>")
	}
	if strings.TrimSpace(req.By) == "" {
		return ReSettleResult{}, Usagef("re-settle needs --by <who>")
	}
	if strings.TrimSpace(req.Why) == "" {
		return ReSettleResult{}, Usagef("re-settle needs --why <reason>")
	}
	at := req.At
	if at.IsZero() {
		at = time.Now().UTC()
	}

	s, err := store.Open(ctx, req.StorePath, true)
	if err != nil {
		return ReSettleResult{}, err
	}
	defer s.Close()

	var itemID, nodeID, outcome string
	var attempt int
	var wf *Workflow
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(
			`SELECT item_id, attempt, node_id, outcome FROM node_runs WHERE run_id = ?`, req.RunID,
		).Scan(&itemID, &attempt, &nodeID, &outcome); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return Usagef("the store holds no workflow node run %q", req.RunID)
			}
			return readFailure(err)
		}
		if outcome != "passed" {
			return Usagef("run %q (node %q) has outcome %q, want \"passed\"", req.RunID, nodeID, outcome)
		}
		var err error
		wf, err = loadItemWorkflowForRecovery(r, req.Root, itemID)
		return err
	}); err != nil {
		return ReSettleResult{}, err
	}

	stageIndex := -1
	for i, st := range wf.Stages {
		if st.ID == nodeID {
			stageIndex = i
			break
		}
	}
	if stageIndex < 0 {
		return ReSettleResult{}, Usagef("workflow for item %q has no stage %q", itemID, nodeID)
	}
	if len(wf.Stages[stageIndex].Outputs) == 0 {
		return ReSettleResult{}, Usagef("stage %q for item %q declares no outputs to re-settle", nodeID, itemID)
	}

	d := Decision{
		ItemID:     itemID,
		Attempt:    attempt,
		Workflow:   wf,
		NodeIndex:  stageIndex,
		RunRequest: &run.Request{RunID: req.RunID, NodeID: nodeID},
	}
	artifacts, err := checkNodeOutputs(req.Root, d)
	if err != nil {
		return ReSettleResult{}, Usagef("declared outputs for %s (%s) failed verification: %v", req.RunID, nodeID, err)
	}

	var res ReSettleResult
	res.ItemID = itemID
	res.Attempt = attempt
	res.NodeID = nodeID
	res.RunID = req.RunID
	res.Artifacts = artifacts

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		newlyInserted := 0
		for _, a := range artifacts {
			execRes, err := tx.Exec(
				`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(item_id,attempt,node_id,name) DO NOTHING`,
				itemID, attempt, nodeID, req.RunID, a.Name, a.Type, a.SHA256, a.Location,
			)
			if err != nil {
				return err
			}
			var stored nodeArtifact
			var storedRunID string
			if err := tx.QueryRow(
				`SELECT run_id,name,type,sha256,location FROM node_artifacts WHERE item_id=? AND attempt=? AND node_id=? AND name=?`,
				itemID, attempt, nodeID, a.Name,
			).Scan(&storedRunID, &stored.Name, &stored.Type, &stored.SHA256, &stored.Location); err != nil {
				return err
			}
			if stored != a || storedRunID != req.RunID {
				if drainmodel.IsResumedRunID(req.RunID) && storedRunID != req.RunID {
					if _, err := tx.Exec(
						`UPDATE node_artifacts SET run_id=?, type=?, sha256=?, location=? WHERE item_id=? AND attempt=? AND node_id=? AND name=?`,
						req.RunID, a.Type, a.SHA256, a.Location, itemID, attempt, nodeID, a.Name,
					); err != nil {
						return err
					}
					newlyInserted++
					ev := nodeOutputAccepted{
						ItemID:   itemID,
						Attempt:  attempt,
						NodeID:   nodeID,
						RunID:    req.RunID,
						Name:     a.Name,
						Type:     a.Type,
						SHA256:   a.SHA256,
						Location: a.Location,
					}
					if err := appendEffectOn(tx, nodeOutputAcceptedKind, "item", itemID, ev, at.UTC()); err != nil {
						return err
					}
					continue
				}
				return fmt.Errorf("node artifact %s.%s already recorded with different contents or run (%s)", nodeID, a.Name, storedRunID)
			}
			rows, err := execRes.RowsAffected()
			if err != nil {
				return err
			}
			if rows > 0 {
				newlyInserted++
				ev := nodeOutputAccepted{
					ItemID:   itemID,
					Attempt:  attempt,
					NodeID:   nodeID,
					RunID:    req.RunID,
					Name:     a.Name,
					Type:     a.Type,
					SHA256:   a.SHA256,
					Location: a.Location,
				}
				if err := appendEffectOn(tx, nodeOutputAcceptedKind, "item", itemID, ev, at.UTC()); err != nil {
					return err
				}
			}
		}

		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		if f, ok := faults[itemID]; ok && f.Reason == ReasonStageFailed && strings.Contains(f.Detail, "node-input-missing") {
			if err := runhistory.ClearItemFaultTx(tx, f, at.UTC()); err != nil {
				return err
			}
			res.ClearedFault = true
		}

		if newlyInserted == 0 && !res.ClearedFault {
			res.AlreadySynced = true
			return nil
		}

		payload, err := json.Marshal(nodeResettledPayload{
			ItemID:    itemID,
			Attempt:   attempt,
			NodeID:    nodeID,
			RunID:     req.RunID,
			By:        req.By,
			Why:       req.Why,
			Artifacts: artifacts,
		})
		if err != nil {
			return Internalf("encoding re-settle event: %v", err)
		}
		_, err = tx.Append(event.Event{
			Kind:       NodeResettledKind,
			ObjectType: "item",
			ObjectID:   &itemID,
			Payload:    payload,
			At:         at.UTC(),
		})
		return err
	}); err != nil {
		return ReSettleResult{}, err
	}
	return res, nil
}

func loadItemWorkflowForRecovery(r *store.Reader, root, itemID string) (*Workflow, error) {
	var selected, graphJSON string
	err := r.QueryRow(`SELECT COALESCE(workflow,''), COALESCE(graph,'') FROM workflow_selections WHERE item_id = ?`, itemID).Scan(&selected, &graphJSON)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, readFailure(err)
	}
	if strings.TrimSpace(graphJSON) != "" {
		var wf Workflow
		if err := json.Unmarshal([]byte(graphJSON), &wf); err == nil && len(wf.Stages) > 0 {
			return &wf, nil
		}
	}
	if selected == "" {
		if err := r.QueryRow(`SELECT COALESCE(workflow,'') FROM items WHERE item_id = ?`, itemID).Scan(&selected); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, readFailure(err)
		}
	}
	if selected == "" {
		return nil, Usagef("item %q has no selected workflow in the store", itemID)
	}
	wf, err := loadWorkflow(root, selected, nil)
	if err != nil {
		return nil, Usagef("loading workflow %q for item %q: %v", selected, itemID, err)
	}
	return wf, nil
}
