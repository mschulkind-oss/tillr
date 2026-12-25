package item

import (
	"strings"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// latestLandingReturn finds the event boundary after which terminal evidence counts.
func latestLandingReturn(r *store.Reader, id string) (int64, error) {
	var returned int64
	err := r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM (
        SELECT seq, json_extract(payload, '$.state') AS state,
          json_extract(payload, '$.lifecycle_action') AS action,
          LAG(json_extract(payload, '$.state')) OVER (ORDER BY seq) AS previous
        FROM events WHERE object_type='item' AND object_id=? AND kind IN ('item.add','item.update')
    ) WHERE state='in-queue' AND (previous='landed' OR action='state')`, id).Scan(&returned)
	if err != nil {
		return 0, Internalf("checking landing returns: %v", err)
	}
	return returned, nil
}

func currentTerminalEvidence(r *store.Reader, id string) (bool, error) {
	returned, err := latestLandingReturn(r, id)
	if err != nil {
		return false, err
	}
	var graph, hasLandings bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind='drain.graph-completed' AND json_extract(payload, '$.item_id')=? AND seq>?)`, id, returned).Scan(&graph); err != nil {
		return false, Internalf("checking graph completion: %v", err)
	}
	if graph {
		return true, nil
	}
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='landings')`).Scan(&hasLandings); err != nil {
		return false, Internalf("checking landing schema: %v", err)
	}
	if !hasLandings {
		return false, nil
	}
	final, err := landingsFinalFilter(r, "")
	if err != nil {
		return false, Internalf("checking landing schema: %v", err)
	}
	var landed bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM landings WHERE item_id=? AND result='landed' AND (?=0 OR event_seq>?)`+final+`)`, id, returned, returned).Scan(&landed); err != nil {
		return false, Internalf("checking landing receipts: %v", err)
	}
	return landed, nil
}

// syncFinalLanding requires an unreverted final receipt newer than any recorded
// return to the queue. Graph completion alone cannot repair a landing projection.
func syncFinalLanding(r *store.Reader, id string) (bool, error) {
	landing, err := CurrentLanding(r, id)
	if err != nil {
		return false, Internalf("reading landings: %v", err)
	}
	if landing == nil {
		return false, nil
	}
	returned, err := latestLandingReturn(r, id)
	return returned == 0 || landing.EventSeq > returned, err
}

func checkLandedCriteria(id string, criteria []criterion) error {
	var unmet []string
	for _, c := range criteria {
		if c.ClaimClass == ClaimLiveRun {
			if c.State == VerdictBlocked || c.State == VerdictDefective {
				unmet = append(unmet, c.CriterionID)
			}
			continue
		}
		if c.State != VerdictDone {
			unmet = append(unmet, c.CriterionID)
		}
	}
	if len(criteria) == 0 || len(unmet) != 0 {
		return Rejectionf("landed-criteria-unmet", id, "item %q needs at least one criterion and every non-live-run criterion done (with no live-run criterion blocked or defective); unmet: %s", id, strings.Join(unmet, ", "))
	}
	return nil
}

func checkTerminalEvidence(r *store.Reader, d definition.Definition, id, from, to string, receipt MoveReceipt) error {
	if d.Name != definition.GitLeanName || from == "" || from == to || (to != "landed" && to != "resolved-elsewhere") {
		return nil
	}
	if to == "landed" {
		if receipt.reconcileSyncLanding {
			current, err := syncFinalLanding(r, id)
			if err != nil {
				return err
			}
			if !current {
				return Rejectionf("landed-receipt-missing", id, "item %q has no current final landing receipt", id)
			}
			return nil
		}
		if receipt.FinishExistingLanding {
			return checkExistingLandingFinish(r, id, receipt)
		}
		p, _, err := readStoredItem(r, id)
		if err != nil {
			return err
		}
		if err := checkLandedCriteria(id, p.Criteria); err != nil {
			return err
		}
	}
	current, err := currentTerminalEvidence(r, id)
	if err != nil {
		return err
	}
	if to == "landed" && !current {
		return Rejectionf("landed-receipt-missing", id, "item %q has no current landing or graph completion receipt", id)
	}
	if to == "resolved-elsewhere" {
		if current {
			return Rejectionf("already-landed", id, "item %q already has a current landing receipt", id)
		}
		if strings.TrimSpace(receipt.ResolvesVia) == "" {
			return Rejectionf("resolved-pointer-missing", id, "item %q needs --resolves-via", id)
		}
	}
	return nil
}

// Graph completion is not enough for an operator finish. Require an unreverted
// landing without changing the landing or its receipt.
func checkExistingLandingFinish(r *store.Reader, id string, receipt MoveReceipt) error {
	if strings.TrimSpace(receipt.Reason) == "" || strings.TrimSpace(receipt.By) == "" {
		return Usagef("--finish-existing-landing needs non-empty --reason and --by")
	}
	if strings.TrimSpace(receipt.ResolvesVia) == "" {
		return Rejectionf("resolved-pointer-missing", id, "item %q needs --resolves-via", id)
	}
	kind, _, _ := strings.Cut(receipt.ResolvesVia, ":")
	if kind != "commit" && kind != "item" {
		return Usagef("--finish-existing-landing needs --resolves-via item:<id> or commit:<sha>")
	}
	current, err := hasCurrentLanding(r, id)
	if err != nil {
		return Internalf("reading landings: %v", err)
	}
	if !current {
		return Rejectionf("landed-receipt-missing", id, "item %q has no unreverted landing receipt", id)
	}
	return nil
}
