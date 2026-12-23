package intake

import (
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-bridge/contract"
)

// LifecycleFact is the durable route and item evidence available to the transition projector.
type LifecycleFact struct {
	Route        string
	ItemID       string
	ItemState    string
	Question     string
	CloseReason  string
	LandedCommit string
}

// ProjectTransition derives one external status update only from committed local facts.
// Every projected outbound comment is refused when it carries an internal tillr ID (D-ETB14).
func ProjectTransition(fact LifecycleFact) (contract.UpdateRequest, error) {
	req, err := projectTransition(fact)
	if err != nil {
		return req, err
	}
	if err := RejectInternalIDs(req.Comment); err != nil {
		return contract.UpdateRequest{}, err
	}
	return req, nil
}

func projectTransition(fact LifecycleFact) (contract.UpdateRequest, error) {
	fact.Route = strings.TrimSpace(fact.Route)
	if fact.Route == "" || !triageRoutes[fact.Route] {
		return contract.UpdateRequest{}, fmt.Errorf("triage-route-required")
	}

	req := contract.UpdateRequest{Route: fact.Route, TillrItemID: strings.TrimSpace(fact.ItemID)}
	if sha := strings.TrimSpace(fact.LandedCommit); sha != "" {
		req.Status = contract.StatusResolved
		req.CommitSHA = sha
		req.Comment = fmt.Sprintf("Landed on trunk in commit `%s`.", sha)
		return req, req.Validate()
	}
	if reason := strings.TrimSpace(fact.CloseReason); reason != "" {
		req.Status = contract.StatusWontfix
		req.Comment = reason
		return req, req.Validate()
	}
	switch fact.ItemState {
	case "landed", "resolved-elsewhere":
		return contract.UpdateRequest{}, fmt.Errorf("missing-commit-sha: %s requires landed commit", fact.ItemState)
	}
	if fact.Route == TriageRouteDuplicate || fact.Route == TriageRouteClosed {
		req.Status = contract.StatusWontfix
		return req, req.Validate()
	}
	if fact.Route == TriageRouteNeedsInfo && strings.TrimSpace(fact.Question) == "" {
		return contract.UpdateRequest{}, fmt.Errorf("question-required: needs_info transition")
	}
	if question := strings.TrimSpace(fact.Question); question != "" &&
		(fact.Route == TriageRouteNeedsInfo || fact.ItemState == "blocked") {
		req.Status = contract.StatusNeedsInfo
		req.Comment = question
		return req, req.Validate()
	}
	if fact.ItemState == "in-progress" || fact.ItemState == "reviewing" {
		req.Status = contract.StatusInProgress
		return req, req.Validate()
	}
	req.Status = contract.StatusTriaged
	return req, req.Validate()
}
