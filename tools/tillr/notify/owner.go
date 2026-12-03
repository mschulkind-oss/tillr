package notify

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// TopicAlertEscalated is the wake-hint topic emitted when an alert escalates to
// the owner (Rung 3 of D-WO4).
const TopicAlertEscalated = "alert.escalated"

// OwnerEscalationNotice carries primary evidence and concrete options for a
// Rung 3 owner escalation. Approval-monkey prompts ("Please run X") are refused.
type OwnerEscalationNotice struct {
	AlertID  string   `json:"alert_id,omitempty"`
	RuleID   string   `json:"rule_id,omitempty"`
	Subject  string   `json:"subject,omitempty"`
	Reason   string   `json:"reason"`
	Evidence string   `json:"evidence"`
	Options  []string `json:"options"`
	ItemID   string   `json:"item_id,omitempty"`
	RunID    string   `json:"run_id,omitempty"`
	AtMS     int64    `json:"at_ms,omitempty"`
}

// ValidateOwnerEscalationNotice verifies that n carries primary evidence, at
// least one concrete option, and no "Please run X" approval-monkey prompt.
func ValidateOwnerEscalationNotice(n OwnerEscalationNotice) error {
	if strings.TrimSpace(n.Reason) == "" {
		return errors.New("notify: owner escalation requires a non-empty reason")
	}
	if strings.TrimSpace(n.Evidence) == "" {
		return errors.New("notify: owner escalation requires primary evidence")
	}
	if hasPleaseRunPrompt(n.Reason) || hasPleaseRunPrompt(n.Evidence) {
		return errors.New("notify: owner escalation must not emit \"Please run X\" prompts; provide concrete options")
	}
	validOptions := 0
	for _, opt := range n.Options {
		trimmed := strings.TrimSpace(opt)
		if trimmed == "" {
			continue
		}
		if hasPleaseRunPrompt(trimmed) {
			return fmt.Errorf("notify: owner escalation option %q must not be a \"Please run X\" prompt", trimmed)
		}
		validOptions++
	}
	if validOptions == 0 {
		return errors.New("notify: owner escalation requires at least one concrete option")
	}
	return nil
}

func hasPleaseRunPrompt(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	return strings.Contains(lower, "please run ") || strings.Contains(lower, "please execute ")
}

// DispatchOwnerEscalation validates n and publishes an alert.escalated wake
// hint to the store's local notify relay when storePath is non-empty.
func DispatchOwnerEscalation(ctx context.Context, storePath string, n OwnerEscalationNotice) error {
	if err := ValidateOwnerEscalationNotice(n); err != nil {
		return err
	}
	if strings.TrimSpace(storePath) == "" {
		return nil
	}
	atMS := n.AtMS
	if atMS == 0 {
		atMS = time.Now().UTC().UnixMilli()
	}
	return Publish(storePath, Frame{
		Topic:  TopicAlertEscalated,
		ItemID: n.ItemID,
		RunID:  n.RunID,
		AtMS:   atMS,
	})
}
