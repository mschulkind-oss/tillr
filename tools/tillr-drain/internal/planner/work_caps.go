package planner

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// WorkKeyFixer and WorkKeyMechanic are the built-in work_caps kinds. Every other work_caps key
// is a workflow reference such as scouted-design@v1.
const (
	WorkKeyFixer    = "fixer"
	WorkKeyMechanic = "mechanic"
)

// WorkClaim is the work one run counts under: its item and its work_caps keys.
type WorkClaim struct {
	ItemID string
	Keys   []string
}

// WorkCapHold names the work cap that holds a claim. Reason is empty when no cap holds it.
type WorkCapHold struct {
	Reason string
	// Text names the cap, its active count and its limit, such as "work cap fixer (1/1)".
	Text string
	// Runs lists the runs that hold the cap, sorted and comma separated.
	Runs string
}

// WorkKeysOf lists the work_caps keys of one run: its workflow reference, the fixer kind for an
// item whose id starts with fixer-, and the mechanic kind for a mechanic run.
func WorkKeysOf(workflowRef, itemID string, mechanic bool) []string {
	var keys []string
	if workflowRef != "" {
		keys = append(keys, workflowRef)
	}
	if strings.HasPrefix(itemID, WorkKeyFixer+"-") {
		keys = append(keys, WorkKeyFixer)
	}
	if mechanic {
		keys = append(keys, WorkKeyMechanic)
	}
	return keys
}

// DecisionWorkClaim is the work claim of one of an item's decisions. A design, split or filing
// run that starts beside the item's own workflow counts under a workflow only when it carries one.
func DecisionWorkClaim(d Decision, itemID string, mechanic bool) WorkClaim {
	ref := d.WorkflowRef()
	beside := d.BlockConflict != nil || d.SplitCall != nil || d.RewriteCall != nil || d.FilingRead || d.RepeatedUnfixed != nil || len(d.LeftUndone) > 0
	if beside && d.SelectedWorkflow == "" && d.Workflow == nil {
		ref = ""
	}
	return WorkClaim{ItemID: itemID, Keys: WorkKeysOf(ref, itemID, mechanic)}
}

// AuxiliaryWorkClaim is the work claim of a design, split or filing run started beside an item's
// own workflow. Such a run carries no workflow, so it counts under the item's fixer kind only.
func AuxiliaryWorkClaim(itemID string) WorkClaim {
	return WorkClaim{ItemID: itemID, Keys: WorkKeysOf("", itemID, false)}
}

// ItemWorkClaim is the work claim of a run that has no pending decision. It reads the item's
// stored workflow selection, so a run with no workflow still counts under its fixer or mechanic kind.
func ItemWorkClaim(r *store.Reader, itemID string, mechanic bool) (WorkClaim, error) {
	ref := ""
	if itemID != "" {
		selected, _, _, err := item.ReadWorkflowSelection(r, itemID)
		if err != nil {
			return WorkClaim{}, storelog.ReadFailure(err)
		}
		ref = selected
	}
	return WorkClaim{ItemID: itemID, Keys: WorkKeysOf(ref, itemID, mechanic)}, nil
}

// WorkCapHoldFor is the first work cap that holds claim, given the runs already active or
// already admitted in this pass. A mechanic cap counts runs. A workflow or fixer cap counts
// items: an item already counted under the key continues to its next run, and its parallel
// runs count once. A cap of zero holds every new claim on its key.
func WorkCapHoldFor(limits map[string]int, runs map[string]ActiveRun, claim WorkClaim) WorkCapHold {
	for _, key := range claim.Keys {
		limit, capped := limits[key]
		if !capped {
			continue
		}
		var holders []string
		units := map[string]bool{}
		for id, run := range runs {
			if !slices.Contains(run.WorkKeys, key) {
				continue
			}
			holders = append(holders, id)
			if run.ItemID != "" {
				units[run.ItemID] = true
			} else {
				units["run:"+id] = true
			}
		}
		sort.Strings(holders)
		count := len(holders)
		if key != WorkKeyMechanic {
			if claim.ItemID != "" && units[claim.ItemID] {
				continue
			}
			count = len(units)
		}
		if count+1 <= limit {
			continue
		}
		return WorkCapHold{
			Reason: drainmodel.ReasonWorkCapped,
			Text:   fmt.Sprintf("work cap %s (%d/%d)", key, count, limit),
			Runs:   strings.Join(holders, ", "),
		}
	}
	return WorkCapHold{}
}
