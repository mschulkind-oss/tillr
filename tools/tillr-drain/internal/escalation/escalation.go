package escalation

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

const ownerHoldRuleID = "drain-obstacle-hold"

// BuildOwnerOptions constructs concrete, non-"Please run X" owner options for
// an owner-only obstacle hold.
func BuildOwnerOptions(itemID, reason string) []string {
	return []string{
		fmt.Sprintf("Inspect waiting details and evidence: tillr drain why %s --json", itemID),
		fmt.Sprintf("Grant access or answer the owner question, then retry: tillr drain retry %s", itemID),
		fmt.Sprintf("Close the item if no longer needed: tillr item close %s --reason %q", itemID, reason),
	}
}

// PromoteOwnerHoldInTx idempotently records a Rung 3 owner escalation for an
// item held for the owner inside tx and returns an OwnerEscalationNotice for
// post-commit dispatch via tillr notify.
func PromoteOwnerHoldInTx(ctx context.Context, tx *store.Tx, itemID, reason, evidence string, options []string, now time.Time) (*notify.OwnerEscalationNotice, error) {
	if strings.TrimSpace(reason) == "" {
		reason = "obstacle-access"
	}
	if strings.TrimSpace(evidence) == "" {
		evidence = fmt.Sprintf("item %s is held on owner (%s)", itemID, reason)
	}
	if len(options) == 0 {
		options = BuildOwnerOptions(itemID, reason)
	}
	alertID, promoted, err := watch.EscalateStoreItemToOwner(ctx, tx, itemID, ownerHoldRuleID, reason, evidence, options, now)
	if err != nil || !promoted {
		return nil, err
	}
	return &notify.OwnerEscalationNotice{
		AlertID:  alertID,
		RuleID:   ownerHoldRuleID,
		Subject:  itemID,
		Reason:   reason,
		Evidence: evidence,
		Options:  options,
		ItemID:   itemID,
		AtMS:     now.UnixMilli(),
	}, nil
}
