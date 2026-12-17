package workflow

import (
	"encoding/json"
	"fmt"
)

// EndingKind names the one way an agent node is allowed to end. Every agent
// stage must declare one explicitly in its workflow file; the ending decides
// which tool the node must call before its session may end.
type EndingKind string

const (
	// EndingLand is a writer that commits and offers the commit through land.
	EndingLand EndingKind = "land"
	// EndingVerdict is a judge that states done, failed, or blocked through verdict.
	EndingVerdict EndingKind = "verdict"
	// EndingPlan is a read-only planner that ends through finish_node.
	EndingPlan EndingKind = "plan"
	// EndingConflictAnswer answers a raised definition conflict through finish_node.
	EndingConflictAnswer EndingKind = "conflict-answer"
	// EndingMechanic runs a mechanical piece through finish_node.
	EndingMechanic EndingKind = "mechanic"
	// EndingReport writes or reads findings and ends through finish_node.
	EndingReport EndingKind = "report"
)

// EndingKinds lists every valid EndingKind in declaration order.
var EndingKinds = []EndingKind{
	EndingLand,
	EndingVerdict,
	EndingPlan,
	EndingConflictAnswer,
	EndingMechanic,
	EndingReport,
}

// ParseEndingKind accepts exactly the kinds in EndingKinds; an empty or unknown
// value is an error, never a default.
func ParseEndingKind(raw string) (EndingKind, error) {
	kind := EndingKind(raw)
	if _, err := kind.RequiredTools(); err != nil {
		return "", err
	}
	return kind, nil
}

// RequiredTools lists the tools that satisfy this ending. The obstacle tool
// always counts, because a node that cannot finish must say why. An unknown
// kind is an error.
func (k EndingKind) RequiredTools() ([]string, error) {
	switch k {
	case EndingLand:
		return []string{"land", "obstacle"}, nil
	case EndingVerdict:
		return []string{"verdict", "obstacle"}, nil
	case EndingPlan, EndingConflictAnswer, EndingMechanic, EndingReport:
		return []string{"finish_node", "obstacle"}, nil
	}
	return nil, fmt.Errorf("ending: unknown ending kind %q", string(k))
}

// EndingContract is the resolved per-node ending, exported to the Pi guard
// as TILLR_NODE_ENDING_CONTRACT.
type EndingContract struct {
	Kind          EndingKind `json:"kind"`
	RequiredTools []string   `json:"required_tools"`
	MaxNudges     int        `json:"max_nudges"`
}

// DefaultMaxNudges bounds how many follow-up nudges a node may receive for a
// missing ending tool before the session is allowed to end.
const DefaultMaxNudges = 2

// EndingContractFor resolves the explicit ending of an agent stage. A stage
// without a declared ending is an error.
func EndingContractFor(stage *WorkflowStage) (EndingContract, error) {
	if stage.Ending == "" {
		return EndingContract{}, fmt.Errorf("ending: stage %q declares no ending", stage.ID)
	}
	kind, err := ParseEndingKind(stage.Ending)
	if err != nil {
		return EndingContract{}, fmt.Errorf("ending: stage %q: %w", stage.ID, err)
	}
	tools, err := kind.RequiredTools()
	if err != nil {
		return EndingContract{}, err
	}
	return EndingContract{Kind: kind, RequiredTools: tools, MaxNudges: DefaultMaxNudges}, nil
}

// EndingContractJSON encodes a stage's resolved ending for the launch environment.
func EndingContractJSON(stage *WorkflowStage) (string, error) {
	contract, err := EndingContractFor(stage)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(contract)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}
