package main

import (
	"fmt"

	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr/store"
)

// itemFaultView is the item's active fault and what ends it. ClearingFact states that no
// clearing fact is recorded when the hold predates the declaration.
type itemFaultView struct {
	Reason       string `json:"reason"`
	Detail       string `json:"detail"`
	Seq          int64  `json:"seq"`
	ClearKind    string `json:"clear_kind,omitempty"`
	ClearingFact string `json:"clearing_fact"`
}

func readItemFaultView(r *store.Reader, itemID string) (*itemFaultView, error) {
	holds, err := faults.ReadForItems(r, []string{itemID}, nil)
	if err != nil {
		return nil, err
	}
	h, ok := holds[itemID]
	if !ok {
		return nil, nil
	}
	return &itemFaultView{Reason: h.Reason, Detail: h.Detail, Seq: h.Seq, ClearKind: h.ClearKind, ClearingFact: clearingFactText(h)}, nil
}

func clearingFactText(h faults.Hold) string {
	switch h.ClearKind {
	case "check-and-commit":
		return fmt.Sprintf("check-and-commit: %s green at a commit containing %s", orUnnamed(h.ClearChecks, "(checks not named)"), orUnnamed(h.ClearCommit, "(commit not recorded)"))
	case "item":
		return fmt.Sprintf("item: %s landed", orUnnamed(h.ClearItem, "(item not named)"))
	case "none":
		return "none: the cause is not known when raised; the design seat diagnoses it"
	}
	return "no clearing fact is recorded; diagnosis is needed"
}

func orUnnamed(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
