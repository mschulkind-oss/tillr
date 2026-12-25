package runrecovery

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

func DecodeMechanicVerdict(summary string) (MechanicVerdict, error) {
	var v MechanicVerdict
	if len(summary) > mechanicVerdictLimit || json.Unmarshal([]byte(summary), &v) != nil || strings.TrimSpace(v.Diagnosis) == "" {
		return MechanicVerdict{}, fmt.Errorf("expected a bounded mechanic verdict with a diagnosis")
	}
	return v, nil
}
