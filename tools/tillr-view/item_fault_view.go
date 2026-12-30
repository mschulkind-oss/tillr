package main

import (
	"fmt"
	"slices"

	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr/store"
)

// itemFaultView is the item's active fault and what ends it. ClearingFact states that no
// clearing fact is recorded when the hold predates the declaration.
type itemFaultView struct {
	PilotPressure *faults.PilotPressure `json:"pilot_pressure,omitempty"`
	Reason        string                `json:"reason"`
	Detail        string                `json:"detail"`
	Seq           int64                 `json:"seq"`
	ClearKind     string                `json:"clear_kind,omitempty"`
	ClearingFact  string                `json:"clearing_fact"`
}

func readItemFaultView(r *store.Reader, itemID string) (*itemFaultView, error) {
	holds, err := faults.ReadForItems(r, []string{itemID}, nil)
	if err != nil {
		return nil, err
	}
	h, ok := holds[itemID]
	pressure, err := faults.ReadPilotPressure(r)
	if err != nil {
		return nil, err
	}
	if !ok && !slices.ContainsFunc(pressure.Cords, func(c faults.PilotCord) bool { return slices.Contains(c.Affected, itemID) }) {
		return nil, nil
	}
	out := &itemFaultView{}
	if ok {
		out = &itemFaultView{Reason: h.Reason, Detail: h.Detail, Seq: h.Seq, ClearKind: h.ClearKind, ClearingFact: clearingFactText(h)}
	} else {
		out.Reason = faults.PilotCordHold
		out.ClearingFact = "requires matching proof, an admissible split, or explicit item closure"
	}
	if pressure.AdmittedBroken != 0 || pressure.Parked != 0 {
		out.PilotPressure = &pressure
	}
	return out, nil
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
