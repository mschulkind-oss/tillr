package run

import (
	"encoding/json"
	"fmt"
	"strings"
)

const mechanicVerdictLimit = 8192

type MechanicVerdict struct {
	Verdict   string   `json:"verdict"`
	Diagnosis string   `json:"diagnosis"`
	CommitSHA string   `json:"commit_sha"`
	Command   string   `json:"command"`
	Paths     []string `json:"paths"`
}

// DecodeMechanicVerdict reads the breaker mechanic’s structured finish_node summary.
func DecodeMechanicVerdict(summary string) (MechanicVerdict, error) {
	var v MechanicVerdict
	if len(summary) > mechanicVerdictLimit || json.Unmarshal([]byte(summary), &v) != nil || strings.TrimSpace(v.Diagnosis) == "" {
		return MechanicVerdict{}, fmt.Errorf("expected a bounded mechanic verdict with a diagnosis")
	}
	switch v.Verdict {
	case "close_obsolete", "retry_with_brief", "amend_or_split", "file_defect_and_wait", "escalate_whale":
		return v, nil
	default:
		return MechanicVerdict{}, fmt.Errorf("unknown mechanic verdict %q", v.Verdict)
	}
}
