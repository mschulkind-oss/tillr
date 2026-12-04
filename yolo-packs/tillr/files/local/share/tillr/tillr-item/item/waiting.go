package item

import (
	"strings"

	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

// WaitingOn records who must act and why an item is blocked. Waiter is owner,
// design, plan, or item:<id> for an item held by the same store.
type WaitingOn = itemmeta.WaitingOn

// ReadWaitingOn reads blocked metadata without migrating a legacy store. Missing
// columns mean the old writer never recorded it, not a failed new state write.
func ReadWaitingOn(r *store.Reader, id string) (*WaitingOn, string, error) {
	w, underlying, err := itemmeta.ReadWaitingOn(r, id)
	if err != nil {
		return nil, "", Internalf("%v", err)
	}
	return w, underlying, nil
}

func checkWaitingOn(r *store.Reader, id string, waiting WaitingOn) error {
	if strings.TrimSpace(waiting.Waiter) == "" || strings.TrimSpace(waiting.Reason) == "" {
		return Rejectionf("blocked-waiter-missing", id, "blocking item %q needs both --waiter and --reason", id)
	}
	switch waiting.Waiter {
	case "owner", "whale", "design", "plan":
		return nil
	}
	if strings.HasPrefix(waiting.Waiter, "item:") {
		exists, err := itemExists(nil, r, strings.TrimPrefix(waiting.Waiter, "item:"))
		if err != nil {
			return err
		}
		if exists {
			return nil
		}
	}
	return Rejectionf("blocked-waiter-invalid", id, "waiter %q must be owner, whale, design, plan, or item:<id> for a stored item", waiting.Waiter)
}
