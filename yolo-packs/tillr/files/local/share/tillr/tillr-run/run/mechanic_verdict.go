package run

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

const mechanicVerdictLimit = 8192

type MechanicFinding struct {
	Criterion string   `json:"criterion,omitempty"`
	Check     string   `json:"check,omitempty"`
	Problem   string   `json:"problem"`
	Paths     []string `json:"paths"`
}

func (f MechanicFinding) Valid() bool {
	if (strings.TrimSpace(f.Criterion) == "") == (strings.TrimSpace(f.Check) == "") ||
		(f.Criterion != "" && f.Check != "") || strings.TrimSpace(f.Problem) == "" || len(f.Paths) == 0 {
		return false
	}
	for _, path := range f.Paths {
		if strings.TrimSpace(path) == "" || filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
			return false
		}
		for _, part := range strings.Split(path, "/") {
			if part == ".." {
				return false
			}
		}
	}
	return true
}

type MechanicVerdict struct {
	Findings  []MechanicFinding `json:"findings"`
	Verdict   string            `json:"verdict"`
	Diagnosis string            `json:"diagnosis"`
	CommitSHA string            `json:"commit_sha"`
	Command   string            `json:"command"`
	Paths     []string          `json:"paths"`
}

// DecodeMechanicVerdict reads the breaker mechanic’s structured finish_node summary.
func DecodeMechanicVerdict(summary string) (MechanicVerdict, error) {
	var v MechanicVerdict
	envelope := struct {
		*MechanicVerdict
		Findings json.RawMessage `json:"findings"`
	}{MechanicVerdict: &v}
	if len(summary) > mechanicVerdictLimit || json.Unmarshal([]byte(summary), &envelope) != nil || strings.TrimSpace(v.Diagnosis) == "" {
		return MechanicVerdict{}, fmt.Errorf("expected a bounded mechanic verdict with a diagnosis")
	}
	// Malformed findings rule out retry, but the diagnosis is still a verdict
	// that settlement must route to the whale rather than re-arm as infrastructure.
	if err := json.Unmarshal(envelope.Findings, &v.Findings); err != nil {
		v.Findings = nil
	}
	switch v.Verdict {
	case "close_obsolete", "retry_with_brief", "amend_or_split", "file_defect_and_wait", "escalate_whale":
		return v, nil
	default:
		return MechanicVerdict{}, fmt.Errorf("unknown mechanic verdict %q", v.Verdict)
	}
}
