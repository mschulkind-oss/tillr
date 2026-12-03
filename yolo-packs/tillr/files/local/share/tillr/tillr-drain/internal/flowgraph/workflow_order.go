package flowgraph

import (
	"github.com/mschulkind-oss/tillr/store"
)

// RetainedReaders answers what a retry of a workflow item keeps from attempt prev: every
// read-only node that passed there, provided no write node of that attempt had run. A
// read-only node changed no file, so its retained outputs are still the answer to its
// brief; a write node's work is the candidate a retry replaces, and whatever read the tree
// for it is read again. The new attempt starts at the first node not kept. An attempt with
// nothing to keep, or with a write node run, keeps nothing and starts at node 0.
func RetainedReaders(r *store.Reader, id string, prev int, w *Workflow) (int, []string, error) {
	if prev < 1 {
		return 0, nil, nil
	}
	outcomes, err := WorkflowOutcomes(r, id, prev)
	if err != nil {
		return 0, nil, err
	}
	first, kept := retainedReadersFromOutcomes(outcomes, prev, w)
	return first, kept, nil
}

func retainedReadersFromOutcomes(outcomes map[string]string, prev int, w *Workflow) (int, []string) {
	if prev < 1 {
		return 0, nil
	}
	kept, first := []string{}, -1
	for i, stage := range w.Stages {
		if stage.Access != "read_only" && outcomes[stage.ID] != "" {
			return 0, nil
		}
		if stage.Access == "read_only" && outcomes[stage.ID] == "passed" {
			kept = append(kept, stage.ID)
		} else if first < 0 {
			first = i
		}
	}
	if len(kept) == 0 || first < 0 {
		return 0, nil
	}
	return first, kept
}
