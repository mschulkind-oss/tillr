package flowgraph

import (
	"encoding/json"
	"fmt"

	"github.com/mschulkind-oss/tillr-drain/internal/policy"
)

const SingleWorkerWorkflow = "single-worker@v1"

func LoadSingleWorkerWorkflow(root, seat string, policy *policy.Policy) (*Workflow, error) {
	if seat != "" && policy != nil && policy.Seats[seat] == "" {
		return nil, fmt.Errorf("workflow-unknown-seat: work: seat %s is not mapped by policy; %s", seat, policy.SeatDeclaration())
	}
	w, err := LoadWorkflow(root, SingleWorkerWorkflow, nil)
	if err != nil {
		return nil, err
	}
	if seat != "" {
		for i := range w.Stages {
			if w.Stages[i].ID == "work" {
				w.Stages[i].Seat = seat
			}
		}
	}
	return w, nil
}

func CompatibilityReviewSlot(graph string) string {
	var marker struct {
		Review string `json:"compatibility_review"`
	}
	if json.Unmarshal([]byte(graph), &marker) != nil {
		return ""
	}
	return marker.Review
}
