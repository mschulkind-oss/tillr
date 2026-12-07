// Package statedending exposes the shared node-outcome and ending classifier
// used by tillr-drain and graphstore so readers outside tillr-drain classify
// node_runs.outcome through the same contract without importing drain runtime
// side effects.
package statedending

import "github.com/mschulkind-oss/tillr/graphstore"

// EndingForOutcome maps a recorded run outcome of the legacy node_runs table to the
// stated ending it stands for, or false when the outcome is not terminal or maps to no
// cause in kind's closed list (a run still running has no ending yet).
func EndingForOutcome(kind graphstore.Kind, outcome string) (graphstore.Ending, bool) {
	switch outcome {
	case "passed":
		switch kind {
		case graphstore.KindCommand, graphstore.KindJudge, graphstore.KindGateRun:
			return graphstore.Ending{Cause: "pass"}, true
		case graphstore.KindJoin:
			return graphstore.Ending{Cause: "joined"}, true
		}
		return graphstore.Ending{Cause: "submitted"}, true
	case "refused":
		if kind == graphstore.KindGateRun {
			return graphstore.Ending{Cause: "refused"}, true
		}
		if kind != graphstore.KindCommand && kind != graphstore.KindJoin {
			return graphstore.Ending{Cause: "refused-by-check"}, true
		}
	case "failed":
		if kind == graphstore.KindCommand || kind == graphstore.KindJudge {
			return graphstore.Ending{Cause: "fail"}, true
		}
	}
	return graphstore.Ending{}, false
}

// ClassifyNodeOutcome maps a node_runs.outcome value into the observatory's closed
// node state vocabulary ("running", "skipped", "passed", "failed") using
// EndingForOutcome and graphstore's ending causes.
func ClassifyNodeOutcome(outcome string) string {
	switch outcome {
	case "running":
		return "running"
	case "skipped":
		return "skipped"
	case "handled-fail":
		return "passed"
	}
	if ending, ok := EndingForOutcome(graphstore.KindWork, outcome); ok {
		if ending.Cause == "submitted" || ending.Cause == "pass" || ending.Cause == "joined" {
			return "passed"
		}
		return "failed"
	}
	return "failed"
}
