package drain

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/escalation"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func triageDecision(p *planner, r *store.Reader, row itemRow) (Decision, error) {
	version, ref, err := requestVersion(r, row.ItemID)
	if err != nil {
		return Decision{}, err
	}
	whaleActive, err := escalation.WhaleActiveInReader(r)
	if err != nil {
		return Decision{}, err
	}
	c := item.Conflict{ConflictID: "triage-" + row.ItemID + "-" + version, ItemID: row.ItemID, BodyRef: ref, Text: "Request has no document block; triage must declare it before it is built.", Status: "raised", WaitingOn: "design", BlockedCriteria: []string{}, TriageVersion: version}
	// Look through history, not just the latest conflict: changing A to B and back
	// to A must not spend a second run for the same request version.
	var raw []byte
	err = r.QueryRow(`SELECT payload FROM events WHERE kind='item.conflict' AND json_extract(payload,'$.item_id')=? AND json_extract(payload,'$.triage_version')=? ORDER BY seq DESC LIMIT 1`, row.ItemID, version).Scan(&raw)
	if err == nil {
		if err = json.Unmarshal(raw, &c); err != nil {
			return Decision{}, err
		}
		if c.DesignRunID != "" && p.Classes[c.DesignRunID] == AttemptInterrupted {
			// The claim stamps its run on the conflict before the run starts, so a stamped
			// run is not proof that triage ran. A run a loop stop interrupted is no attempt
			// (failover.go): the version keeps its one triage run, including after an owner
			// hold recorded from the stamp alone. A never-started claim is released before
			// planning (releaseUnlaunchedClaims).
			interrupted := c.DesignRunID
			c.Status, c.WaitingOn, c.DesignRunID, c.RunID, c.Mover = "raised", "design", "", "", ""
			c.Text = "Request has no document block; triage must declare it before it is built.\nTriage run " + interrupted + " was interrupted before it answered; an interrupted run is no attempt, so triage is dispatched again."
		} else if c.Status != "owner" && c.Status != "whale" && failedBackendFor(p, row.ItemID, c.DesignRunID) != "" {
			// A machinery ending did not perform triage. Keep the failed run's
			// identity so conflictDecision waits for, then reuses, that backend.
			c.Status, c.WaitingOn, c.Mover = "raised", "design", ""
		} else if c.DesignRunID != "" {
			route := escalation.RouteEscalation(escalation.Input{Whale: whaleActive})
			c.Status, c.WaitingOn, c.Mover = route.Status, route.WaitingOn, route.Mover
			if !strings.Contains(c.Text, "still has no document block") {
				c.Text += "\nRequest still has no document block after triage; the owner must close it or answer the conflict."
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Decision{}, err
	}
	if triageDocument(ref) == "" {
		route := escalation.RouteEscalation(escalation.Input{Whale: whaleActive})
		c.Status, c.WaitingOn, c.Mover = route.Status, route.WaitingOn, route.Mover
		c.Text = "Request has no repository-relative Markdown document under docs/ in its body reference; sync reads only that document scope. The owner must supply one or close the item."
	}
	d := conflictDecision(p, row, c)
	d.BlockConflict = &c
	if c.WaitingOn == "design" {
		if d.Action == ActionDispatch || d.Reason == ReasonConflictDesign {
			d.Reason = ReasonTriageNoBlock
		}
		if d.RunRequest != nil {
			c.RunID = d.RunRequest.RunID
			d.BlockConflict = &c
		}
	}
	identifyDecision(&d)
	return d, nil
}
