package invariants

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr/record"
)

// CheckQueuedPlan rejects silent parks for queued items with an unused lane.
// A hold's next mover comes from the canonical rule, never the unknown-reason fallback.
func CheckQueuedPlan(queued []string, decisions []record.Envelope) error {
	if len(queued) == 0 {
		return nil
	}
	byID := make(map[string]record.Envelope, len(decisions))
	for _, env := range decisions {
		if env.Subject != nil && env.Subject.Kind == "item" {
			byID[env.Subject.ID] = env
		}
	}
	var violations []error
	for _, id := range queued {
		env, ok := byID[id]
		if !ok {
			violations = append(violations, fmt.Errorf("%s: no decision", id))
			continue
		}
		var d struct {
			Action     string `json:"action"`
			Reason     string `json:"reason"`
			LaneID     string `json:"lane_id"`
			RunRequest *struct {
				RunID string `json:"run_id"`
			} `json:"run_request"`
		}
		if err := json.Unmarshal(env.Payload, &d); err != nil {
			violations = append(violations, fmt.Errorf("%s: invalid decision: %w", id, err))
			continue
		}
		switch d.Action {
		case "dispatch", "retry":
			if d.LaneID != "" && d.RunRequest != nil && d.RunRequest.RunID != "" {
				continue
			}
		case "hold":
			rule := holdrules.For(d.Reason)
			if rule != holdrules.Unknown && strings.TrimSpace(rule.Mover) != "" &&
				strings.TrimSpace(rule.HandlerID) != "" && rule.HandlerKind != holdrules.HandlerHistory &&
				slices.Contains(holdrules.HandlerKinds, rule.HandlerKind) {
				continue
			}
		}
		violations = append(violations, fmt.Errorf("%s: %q / %q is neither a dispatch nor a declared hold with a next_mover", id, d.Action, d.Reason))
	}
	if err := errors.Join(violations...); err != nil {
		return fmt.Errorf("no third thing (queued with a free lane): %w", err)
	}
	return nil
}
