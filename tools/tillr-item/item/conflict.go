package item

import (
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// ConflictKind records an item-linked specification conflict and each routing change.
const ConflictKind = "item.conflict"

// CitedDecision snapshots one settled decision a conflict broke, as it stood when the
// conflict was recorded, so a reader needs no document to show it.
type CitedDecision struct {
	ID             string `json:"id"`
	Authority      string `json:"authority"` // "owner" | "designer"
	Source         string `json:"source"`    // "store:decisions" | "docs/...#decision-ledger" | "docs/...#OQ-..."
	Summary        string `json:"summary"`
	NamedInRequest bool   `json:"named_in_request,omitempty"`
}

// Conflict retains the report, its origin and the document the design seat may amend.
// Status is raised, awaiting, whale, owner, question, answered, or closed. Question means
// a decision was published in a document but has not yet been answered there.
// Closed means the ordinary worker was dispatched against the answer, or a legacy
// conflict was migrated into a document question; neither passes its criteria.
type Conflict struct {
	ConflictID          string   `json:"conflict_id"`
	ItemID              string   `json:"item_id"`
	RunID               string   `json:"run_id"`
	BodyRef             string   `json:"body_ref"`
	Text                string   `json:"text"`
	BlockedCriteria     []string `json:"blocked_criteria"`
	WaitingOn           string   `json:"waiting_on"`
	Status              string   `json:"status"`
	DesignRunID         string   `json:"design_run_id,omitempty"`
	QuestionRemovedHead string   `json:"question_removed_head,omitempty"`
	AnswerHead          string   `json:"answer_head,omitempty"`
	AnswerDetail        string   `json:"answer_detail,omitempty"`
	// DesignAnswer is the latest design run's answer alone, kept apart from Text so a resumed
	// obstacle tool result leads with the answer, not the echoed conflict text. DesignAnswerRunID
	// names the design run that wrote it.
	DesignAnswer      string `json:"design_answer,omitempty"`
	DesignAnswerRunID string `json:"design_answer_run_id,omitempty"`
	// QuestionRef and QuestionHead identify publication, not an owner ruling.
	// The document and shared Vantage reader own whether it is still open.
	QuestionRef   string `json:"question_ref,omitempty"`
	QuestionHead  string `json:"question_head,omitempty"`
	QuestionRunID string `json:"question_run_id,omitempty"`

	// TriageVersion hashes the stored title, body reference, and criteria of a request
	// that has no document block. Empty for an ordinary specification conflict.
	TriageVersion string `json:"triage_version,omitempty"`

	// ObstacleKind is the obstacle the worker named ("definition", "owner", "seat",
	// "tooling"). Mover is who moves a conflict that skips design ("operator", "owner",
	// "design"); WaitingOn stays one of the store's waiters. FiledBy is the request's
	// filer. CitedDecisionIDs and CitedDecisions snapshot the settled decisions the
	// report broke; UnverifiedDecisions are DECISIONS entries the closed index lacks.
	// All are empty on an event recorded before they existed.
	ObstacleKind        string          `json:"obstacle_kind,omitempty"`
	Mover               string          `json:"mover,omitempty"`
	FiledBy             string          `json:"filed_by,omitempty"`
	CitedDecisionIDs    []string        `json:"cited_decision_ids,omitempty"`
	CitedDecisions      []CitedDecision `json:"cited_decisions,omitempty"`
	UnverifiedDecisions []string        `json:"unverified_decisions,omitempty"`

	// Optional item-branch lineage fields for early design landing and session preservation.
	ObjectorHeadSHA     string `json:"objector_head_sha,omitempty"`
	LastTakeInSHA       string `json:"last_take_in_sha,omitempty"`
	ObjectorSessionID   string `json:"objector_session_id,omitempty"`
	ObjectorBackend     string `json:"objector_backend,omitempty"`
	ObjectorRoute       string `json:"objector_route,omitempty"`
	DesignBranchHeadSHA string `json:"design_branch_head_sha,omitempty"`
	CutSHA              string `json:"cut_sha,omitempty"`
	CutTrunkSHA         string `json:"cut_trunk_sha,omitempty"`
}

func init() {
	if err := event.Register(ConflictKind, Utility); err != nil {
		panic(err)
	}
}

// ReadConflicts returns the last recorded transition for each item's conflict.
func ReadConflicts(r *store.Reader) (map[string]Conflict, error) {
	rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? ORDER BY seq`, ConflictKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]Conflict{}
	for rows.Next() {
		var body []byte
		var c Conflict
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(body, &c); err != nil {
			return nil, err
		}
		result[c.ItemID] = c
	}
	return result, rows.Err()
}

// ReadConflictsForItems returns the last recorded conflict transition for each named item.
func ReadConflictsForItems(r *store.Reader, itemIDs []string) (map[string]Conflict, error) {
	result := map[string]Conflict{}
	if len(itemIDs) == 0 {
		return result, nil
	}
	events, err := r.EventsForObjects(0, itemIDs, ConflictKind)
	if err != nil {
		return nil, err
	}
	for _, e := range events {
		var c Conflict
		if err := json.Unmarshal(e.Payload, &c); err != nil {
			return nil, err
		}
		result[c.ItemID] = c
	}
	return result, nil
}

func (c Conflict) wait() WaitingOn {
	reason, _, _ := strings.Cut(c.Text, "\n")
	return WaitingOn{Waiter: c.WaitingOn, Reason: strings.TrimSpace(reason), Source: "conflict:" + c.ConflictID}
}

// HasIndependentWait reports whether the item's blocked metadata names a wait
// outside the current conflict's routing.
func (c Conflict) HasIndependentWait(waiting *WaitingOn) bool {
	return waiting != nil && waiting.Waiter != "" && !c.ownsWait(*waiting)
}

func (c Conflict) ownsWait(waiting WaitingOn) bool {
	switch c.Status {
	case "raised", "awaiting", "owner", "whale":
	default:
		return false
	}
	want := c.wait()
	if waiting.Source == "" { // Legacy writes used the conflict's waiter and first line.
		want.Source = ""
	}
	return waiting == want
}

// RecordConflict appends a transition and, unless an independent wait stands,
// changes the item's disposition in the same transaction. Repeating the current
// record writes nothing. Criteria and verdicts are never written by this operation.
func RecordConflict(tx *store.Tx, c Conflict, at time.Time) error {
	noRunTriage := c.TriageVersion != "" && c.DesignRunID == "" &&
		(c.Status == "owner" || c.Status == "whale" || c.Status == "answered" || c.Status == "closed")
	if c.ConflictID == "" || c.ItemID == "" || (c.RunID == "" && !noRunTriage) || c.Text == "" || c.WaitingOn == "" {
		return Usagef("a conflict needs its identity, item, run, report, and waiting seat; owner triage with no run may omit the run")
	}
	switch c.Status {
	case "raised", "awaiting", "owner", "whale", "question", "answered", "closed":
	default:
		return Usagef("unknown conflict status %q", c.Status)
	}
	if c.Status == "question" && (c.QuestionRef == "" || c.QuestionHead == "" || c.QuestionRunID == "" || c.WaitingOn != "owner") {
		return Usagef("a published owner question needs its document reference, publication head, and owner waiter")
	}
	var previous []byte
	var last Conflict
	err := tx.Reader().QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_type = 'item' AND object_id = ?
 ORDER BY seq DESC LIMIT 1`, ConflictKind, c.ItemID).Scan(&previous)
	if err == nil {
		if err := json.Unmarshal(previous, &last); err != nil {
			return err
		}
		if reflect.DeepEqual(last, c) {
			return nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	state := "blocked"
	if c.Status == "question" || c.Status == "answered" || c.Status == "closed" {
		state = "in-queue"
	}
	var currentState string
	if err := tx.QueryRow(`SELECT state FROM items WHERE item_id = ?`, c.ItemID).Scan(&currentState); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Rejectionf("not-found", c.ItemID, "no item %q in this store", c.ItemID)
		}
		return err
	}
	var waiting *WaitingOn
	if currentState == "blocked" {
		waiting, _, err = ReadWaitingOn(tx.Reader(), c.ItemID)
		if err != nil {
			return err
		}
	}
	if !last.HasIndependentWait(waiting) {
		if _, err := SetStateWithReceipt(nil, tx, c.ItemID, state, at, MoveReceipt{conflictRelease: state == "in-queue"}, c.wait()); err != nil {
			return err
		}
	}
	body, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = tx.Append(event.Event{Kind: ConflictKind, ObjectType: "item", ObjectID: &c.ItemID, Payload: body, At: at})
	return err
}
