package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/settings"
)

// The snapshot is written atomically by drain at a pass boundary. Reading it
// never validates or activates a different policy on behalf of the loop.
func policyWaitingRows(root string, rows []waitingRow) ([]waitingRow, error) {
	path := filepath.Join(settings.EffectiveLoopDir(root), "backend-policy.json")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return rows, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading policy in force: %w", err)
	}
	var state struct {
		Profile string `json:"profile"`
		Refusal string `json:"refusal"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, fmt.Errorf("reading policy in force: %w", err)
	}
	if state.Refusal != "" {
		why := "policy on disk is not the policy in force: " + strings.Join(strings.Fields(state.Refusal), " ")
		if state.Profile != "" {
			why = fmt.Sprintf("profile %q on disk is not the policy in force: %s", state.Profile, strings.Join(strings.Fields(state.Refusal), " "))
		}
		rows = append(rows, waitingRow{ItemID: "backend-policy", Class: "needs you", Where: "policy", Why: why, Mover: "the owner", ClassSource: "rule"})
	}
	return rows, nil
}
