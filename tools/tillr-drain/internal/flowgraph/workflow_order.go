package flowgraph

import (
	"database/sql"
	"errors"

	"github.com/mschulkind-oss/tillr/store"
)

// RetainedReaders answers what a retry of a workflow item keeps from attempt prev: every
// read-only node that passed there with its declared non-proposal outputs and retained
// upstream nodes intact, provided no write node of that attempt had run. A read-only node
// changed no file, so its retained outputs are still the answer to its brief; a write
// node's work is the candidate a retry replaces, and whatever read the tree for it is read
// again. The new attempt starts at the first node not kept. An attempt with nothing to
// keep, or with a write node run, keeps nothing and starts at node 0.
func RetainedReaders(r *store.Reader, id string, prev int, w *Workflow) (int, []string, error) {
	if prev < 1 {
		return 0, nil, nil
	}
	outcomes, err := WorkflowOutcomes(r, id, prev)
	if err != nil {
		return 0, nil, err
	}
	kept, keptSet, first := []string{}, map[string]bool{}, -1
	for i, stage := range w.Stages {
		if stage.Access != "read_only" && outcomes[stage.ID] != "" {
			return 0, nil, nil
		}
		if stage.Access == "read_only" && outcomes[stage.ID] == "passed" {
			retainable, err := readerStageRetainable(r, id, prev, w, stage, keptSet)
			if err != nil {
				return 0, nil, err
			}
			if retainable {
				kept = append(kept, stage.ID)
				keptSet[stage.ID] = true
				continue
			}
		}
		if first < 0 {
			first = i
		}
	}
	if len(kept) == 0 || first < 0 {
		return 0, nil, nil
	}
	return first, kept, nil
}

// StageRequiredInputsPresent reports whether every required non-optional input of
// w.Stages[resumeNode] has a passed producer run (resolved via ReturnedNodeSource) and
// a matching artifact row in node_artifacts.
func StageRequiredInputsPresent(r *store.Reader, itemID string, fromAttempt, beforeAttempt int, w *Workflow, resumeNode int) (bool, error) {
	if w == nil || resumeNode <= 0 || resumeNode >= len(w.Stages) {
		return true, nil
	}
	stage := w.Stages[resumeNode]
	for _, e := range w.Edges {
		if e.To != stage.ID || e.ToInput == "" || stage.OptionalInputs[e.ToInput] {
			continue
		}
		source, ok, err := ReturnedNodeSource(r, itemID, fromAttempt, beforeAttempt, e.From)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
		var present int
		err = r.QueryRow(
			`SELECT 1 FROM node_artifacts a JOIN node_runs n ON n.item_id=a.item_id AND n.attempt=a.attempt AND n.node_id=a.node_id AND n.run_id=a.run_id WHERE a.item_id=? AND a.attempt=? AND a.node_id=? AND a.name=? AND n.outcome='passed'`,
			itemID, source, e.From, e.FromOutput,
		).Scan(&present)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	return true, nil
}

func readerStageRetainable(r *store.Reader, itemID string, prev int, w *Workflow, stage WorkflowStage, keptSet map[string]bool) (bool, error) {
	for _, e := range w.Edges {
		if e.To == stage.ID && !keptSet[e.From] {
			return false, nil
		}
	}
	source, err := NodeSourceAttempt(r, itemID, prev, stage.ID)
	if err != nil {
		return false, err
	}
	for _, name := range SortedNames(stage.Outputs) {
		if stage.Outputs[name] == "graph.proposal" {
			continue
		}
		var ok int
		err := r.QueryRow(
			`SELECT 1 FROM node_artifacts a JOIN node_runs n ON n.item_id=a.item_id AND n.attempt=a.attempt AND n.node_id=a.node_id AND n.run_id=a.run_id WHERE a.item_id=? AND a.attempt=? AND a.node_id=? AND a.name=? AND n.outcome='passed'`,
			itemID, source, stage.ID, name,
		).Scan(&ok)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	return true, nil
}
