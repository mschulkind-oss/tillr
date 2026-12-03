package item

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// A request amendment is an append-only record beside a filed request's saved words
// Architecture and invariants: docs/reference/tillr-request-amendment.md
// This file holds the flaw catalog, the three
// store tables, the rewrite-call and amendment writers, and the readers the verdict
// binding and `show` use. Nothing here ever writes request_words (P1).

const (
	RewriteCallKind   = "item.rewrite-call"
	RewriteAnswerKind = "item.rewrite-answer"
	AmendedKind       = "item.request-amended"
	FilingReadKind    = "item.filing-read"

	RewriteCallerFiling   = "filing"
	RewriteCallerPlanner  = "planner"
	RewriteCallerWorker   = "worker"
	RewriteCallerVerifier = "verifier"
	RewriteCallerOperator = "operator"

	RewriteStatusPending  = "pending"
	RewriteStatusAmended  = "amended"
	RewriteStatusSplit    = "split"
	RewriteStatusNoChange = "no-change"
	RewriteStatusOwner    = "owner"

	AmendActionKeep    = "keep"
	AmendActionReplace = "replace"
	AmendActionMove    = "move"
)

// requestFlawsJSON is the embedded copy of config/tillr/request-flaws.json, so a binary
// run outside the repository still knows the list. A test keeps the two byte-identical.
//
//go:embed request-flaws.json
var requestFlawsJSON []byte

// Flaw is one entry of the tracked flaw list (design section 5).
type Flaw struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Amendable bool   `json:"amendable"`
}

var requestFlaws = func() []Flaw {
	var file struct {
		Flaws []Flaw `json:"flaws"`
	}
	if err := json.Unmarshal(requestFlawsJSON, &file); err != nil {
		panic(fmt.Sprintf("request-flaws.json: %v", err))
	}
	return file.Flaws
}()

// RequestFlaws answers the flaw list in catalog order.
func RequestFlaws() []Flaw { return slices.Clone(requestFlaws) }

// LookupFlaw answers one flaw by id.
func LookupFlaw(id string) (Flaw, bool) {
	for _, f := range requestFlaws {
		if f.ID == id {
			return f, true
		}
	}
	return Flaw{}, false
}

var rewriteCallers = []string{RewriteCallerFiling, RewriteCallerPlanner, RewriteCallerWorker, RewriteCallerVerifier, RewriteCallerOperator}

// RewriteCall is a recorded statement that a request needs an amendment. It decides nothing.
type RewriteCall struct {
	CallID         string     `json:"call_id"`
	ItemID         string     `json:"item_id"`
	Caller         string     `json:"caller"`
	Flaws          []string   `json:"flaws"`
	Evidence       string     `json:"evidence"`
	Status         string     `json:"status"`
	DesignRunID    string     `json:"design_run_id,omitempty"`
	AmendmentID    string     `json:"amendment_id,omitempty"`
	NoChangeReason string     `json:"no_change_reason,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	AnsweredAt     *time.Time `json:"answered_at,omitempty"`
	// Coalesced is set on the answer to a call that joined a pending one.
	Coalesced bool `json:"coalesced,omitempty"`
}

// RewriteCallInput is one call to record.
type RewriteCallInput struct {
	ItemID   string
	Caller   string
	Flaws    []string
	Evidence string
	At       time.Time
}

func requireFiledRequest(r *store.Reader, itemID string) error {
	var present int
	if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id=?`, itemID).Scan(&present); err != nil {
		return Internalf("checking item %s: %v", itemID, err)
	}
	if present == 0 {
		return Rejectionf("not-found", itemID, "no item %q in this store", itemID)
	}
	var words int
	if err := r.QueryRow(`SELECT count(*) FROM request_words WHERE item_id=?`, itemID).Scan(&words); err != nil {
		return Internalf("checking request words of %s: %v", itemID, err)
	}
	if words == 0 {
		return Rejectionf("not-a-request", itemID, "item %q is not a filed request: an item declared by a block in a document keeps its existing path", itemID)
	}
	var parent int
	if err := r.QueryRow(`SELECT count(*) FROM item_splits WHERE parent_id=?`, itemID).Scan(&parent); err != nil {
		return Internalf("checking split parent %s: %v", itemID, err)
	}
	if parent > 0 {
		return Rejectionf("split-parent", itemID, "item %q is a split parent and is never amended: call on the part the flaw concerns", itemID)
	}
	return nil
}

func normalizeFlawIDs(itemID string, flaws []string) ([]string, error) {
	out := []string{}
	for _, id := range flaws {
		id = strings.TrimSpace(id)
		if _, ok := LookupFlaw(id); !ok {
			ids := make([]string, 0, len(requestFlaws))
			for _, f := range requestFlaws {
				ids = append(ids, f.ID)
			}
			return nil, Rejectionf("flaw-unknown", itemID, "%q is not a flaw on the list (%s)", id, strings.Join(ids, ", "))
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil, Rejectionf("flaw-required", itemID, "a rewrite call names at least one flaw")
	}
	slices.Sort(out)
	return out, nil
}

// RecordRewriteCall records one call in the caller's transaction. It refuses an unknown
// flaw, an unknown caller, an item that is not a filed request and a split parent. A call
// arriving while one is pending on the item joins it (P6): the flaws are merged and the
// evidence appended, so one design turn answers both.
func RecordRewriteCall(ctx context.Context, tx *store.Tx, in RewriteCallInput) (RewriteCall, error) {
	if strings.TrimSpace(in.ItemID) == "" {
		return RewriteCall{}, Usagef("a rewrite call needs an item id")
	}
	if !slices.Contains(rewriteCallers, in.Caller) {
		return RewriteCall{}, Rejectionf("rewrite-caller", in.ItemID, "caller %q is not one of %s", in.Caller, strings.Join(rewriteCallers, ", "))
	}
	flaws, err := normalizeFlawIDs(in.ItemID, in.Flaws)
	if err != nil {
		return RewriteCall{}, err
	}
	evidence := strings.TrimSpace(in.Evidence)
	if evidence == "" {
		return RewriteCall{}, Rejectionf("evidence-required", in.ItemID, "a rewrite call states its evidence")
	}
	if err := requireFiledRequest(tx.Reader(), in.ItemID); err != nil {
		return RewriteCall{}, err
	}
	at := in.At.UTC()
	if in.At.IsZero() {
		at = time.Now().UTC()
	}
	pending, err := PendingRewriteCall(tx.Reader(), in.ItemID)
	if err != nil {
		return RewriteCall{}, err
	}
	if pending != nil {
		for _, f := range flaws {
			if !slices.Contains(pending.Flaws, f) {
				pending.Flaws = append(pending.Flaws, f)
			}
		}
		slices.Sort(pending.Flaws)
		if !strings.Contains(pending.Evidence, evidence) {
			pending.Evidence += "\n\n(" + in.Caller + ") " + evidence
		}
		rawFlaws, _ := json.Marshal(pending.Flaws)
		if _, err := tx.Exec(`UPDATE request_rewrite_calls SET flaws_json=?, evidence=? WHERE call_id=?`, string(rawFlaws), pending.Evidence, pending.CallID); err != nil {
			return RewriteCall{}, Internalf("coalescing the rewrite call: %v", err)
		}
		pending.Coalesced = true
		if err := appendRewriteEvent(ctx, tx, RewriteCallKind, *pending, at); err != nil {
			return RewriteCall{}, err
		}
		return *pending, nil
	}
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM request_rewrite_calls WHERE item_id=?`, in.ItemID).Scan(&n); err != nil {
		return RewriteCall{}, Internalf("counting rewrite calls: %v", err)
	}
	call := RewriteCall{
		CallID: fmt.Sprintf("call-%s-%d", in.ItemID, n+1), ItemID: in.ItemID, Caller: in.Caller,
		Flaws: flaws, Evidence: evidence, Status: RewriteStatusPending, CreatedAt: at,
	}
	rawFlaws, _ := json.Marshal(call.Flaws)
	if _, err := tx.Exec(`INSERT INTO request_rewrite_calls(call_id, item_id, caller, flaws_json, evidence, status, created_at) VALUES(?,?,?,?,?,?,?)`,
		call.CallID, call.ItemID, call.Caller, string(rawFlaws), call.Evidence, call.Status, at.Format(time.RFC3339Nano)); err != nil {
		return RewriteCall{}, Internalf("recording the rewrite call: %v", err)
	}
	if err := appendRewriteEvent(ctx, tx, RewriteCallKind, call, at); err != nil {
		return RewriteCall{}, err
	}
	return call, nil
}

func appendRewriteEvent(_ context.Context, tx *store.Tx, kind string, call RewriteCall, at time.Time) error {
	body, err := json.Marshal(call)
	if err != nil {
		return Internalf("encoding the %s event: %v", kind, err)
	}
	id := call.ItemID
	if _, err := tx.Append(event.Event{Kind: kind, ObjectType: "item", ObjectID: &id, Payload: body, At: at}); err != nil {
		return Internalf("appending the %s event: %v", kind, err)
	}
	return nil
}

const rewriteCallColumns = `call_id, item_id, caller, flaws_json, evidence, status, design_run_id, amendment_id, no_change_reason, created_at, answered_at`

func scanRewriteCall(scan func(...any) error) (RewriteCall, error) {
	var c RewriteCall
	var rawFlaws, created, answered string
	if err := scan(&c.CallID, &c.ItemID, &c.Caller, &rawFlaws, &c.Evidence, &c.Status, &c.DesignRunID, &c.AmendmentID, &c.NoChangeReason, &created, &answered); err != nil {
		return RewriteCall{}, err
	}
	if err := json.Unmarshal([]byte(rawFlaws), &c.Flaws); err != nil {
		return RewriteCall{}, err
	}
	var err error
	if c.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return RewriteCall{}, err
	}
	if answered != "" {
		t, err := time.Parse(time.RFC3339Nano, answered)
		if err != nil {
			return RewriteCall{}, err
		}
		c.AnsweredAt = &t
	}
	return c, nil
}

func tableExists(r *store.Reader, name string) (bool, error) {
	var n int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n); err != nil {
		return false, Internalf("checking table %s: %v", name, err)
	}
	return n > 0, nil
}

// PendingRewriteCall answers the item's pending call, or nil.
func PendingRewriteCall(r *store.Reader, itemID string) (*RewriteCall, error) {
	if ok, err := tableExists(r, "request_rewrite_calls"); err != nil || !ok {
		return nil, err
	}
	c, err := scanRewriteCall(r.QueryRow(`SELECT `+rewriteCallColumns+` FROM request_rewrite_calls WHERE item_id=? AND status=? ORDER BY created_at DESC, call_id DESC LIMIT 1`, itemID, RewriteStatusPending).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, Internalf("reading the pending rewrite call of %s: %v", itemID, err)
	}
	return &c, nil
}

// RewriteCalls answers every call on the item, oldest first.
func RewriteCalls(r *store.Reader, itemID string) ([]RewriteCall, error) {
	if ok, err := tableExists(r, "request_rewrite_calls"); err != nil || !ok {
		return nil, err
	}
	rows, err := r.Query(`SELECT `+rewriteCallColumns+` FROM request_rewrite_calls WHERE item_id=? ORDER BY created_at, call_id`, itemID)
	if err != nil {
		return nil, Internalf("reading the rewrite calls of %s: %v", itemID, err)
	}
	defer rows.Close()
	var out []RewriteCall
	for rows.Next() {
		c, err := scanRewriteCall(rows.Scan)
		if err != nil {
			return nil, Internalf("reading a rewrite call of %s: %v", itemID, err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// AnswerRewriteNoChange answers a pending call "no change": the request is right as
// written. The reason is kept and shown; the same flaw is not called again without
// evidence the answer did not see.
func AnswerRewriteNoChange(ctx context.Context, tx *store.Tx, callID, designRunID, reason string, at time.Time) (RewriteCall, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return RewriteCall{}, Rejectionf("no-change-reason", "", "a no-change answer states its reason")
	}
	return answerRewrite(ctx, tx, callID, RewriteStatusNoChange, designRunID, "", reason, at)
}

func answerRewrite(ctx context.Context, tx *store.Tx, callID, status, designRunID, amendmentID, reason string, at time.Time) (RewriteCall, error) {
	c, err := scanRewriteCall(tx.QueryRow(`SELECT `+rewriteCallColumns+` FROM request_rewrite_calls WHERE call_id=?`, callID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return RewriteCall{}, Rejectionf("call-unknown", "", "no rewrite call %q", callID)
	}
	if err != nil {
		return RewriteCall{}, Internalf("reading rewrite call %s: %v", callID, err)
	}
	if c.Status != RewriteStatusPending {
		return RewriteCall{}, Rejectionf("call-answered", c.ItemID, "rewrite call %q is already %s", callID, c.Status)
	}
	at = at.UTC()
	if _, err := tx.Exec(`UPDATE request_rewrite_calls SET status=?, design_run_id=?, amendment_id=?, no_change_reason=?, answered_at=? WHERE call_id=?`,
		status, designRunID, amendmentID, reason, at.Format(time.RFC3339Nano), callID); err != nil {
		return RewriteCall{}, Internalf("answering rewrite call %s: %v", callID, err)
	}
	c.Status, c.DesignRunID, c.AmendmentID, c.NoChangeReason, c.AnsweredAt = status, designRunID, amendmentID, reason, &at
	if err := appendRewriteEvent(ctx, tx, RewriteAnswerKind, c, at); err != nil {
		return RewriteCall{}, err
	}
	return c, nil
}

// AmendmentReason is one flaw the amendment settles, with the evidence.
type AmendmentReason struct {
	Flaw     string `json:"flaw"`
	Evidence string `json:"evidence"`
}

// AmendmentReading quotes a sentence of the saved words and says how it is read.
type AmendmentReading struct {
	Quote     string `json:"quote"`
	Reading   string `json:"reading"`
	ShareSeat string `json:"share_seat,omitempty"`
}

// AmendmentCriterion is one of the request's own criteria in an amendment.
type AmendmentCriterion struct {
	Action   string `json:"action"`
	NewText  string `json:"new_text,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Followup string `json:"followup,omitempty"`
}

// AmendmentDeferredCase is a named case moved to a follow-up. Deferral lands in slice s5;
// until then a statement that carries one is refused.
type AmendmentDeferredCase struct {
	Label          string `json:"label"`
	Title          string `json:"title,omitempty"`
	CaseText       string `json:"case_text"`
	ExistingItemID string `json:"existing_item_id,omitempty"`
}

// AmendmentRemaining names the follow-up for the cases nobody has named (slice s5).
type AmendmentRemaining struct {
	Label    string `json:"label"`
	Title    string `json:"title"`
	CaseText string `json:"case_text"`
}

// AmendmentStatement is the design seat's output (amendment-statement.json).
type AmendmentStatement struct {
	Reasons                 []AmendmentReason             `json:"reasons"`
	Readings                []AmendmentReading            `json:"readings,omitempty"`
	Scope                   []string                      `json:"scope,omitempty"`
	Criteria                map[string]AmendmentCriterion `json:"criteria,omitempty"`
	DesignSections          []string                      `json:"design_sections,omitempty"`
	DeferredCases           []AmendmentDeferredCase       `json:"deferred_cases,omitempty"`
	RemainingFollowup       *AmendmentRemaining           `json:"remaining_followup,omitempty"`
	RequiresCandidateChange bool                          `json:"requires_candidate_change,omitempty"`
}

// Amendment is a recorded amendment.
type Amendment struct {
	AmendmentID string             `json:"amendment_id"`
	ItemID      string             `json:"item_id"`
	Seq         int                `json:"seq"`
	DesignRunID string             `json:"design_run_id"`
	CallIDs     []string           `json:"call_ids"`
	Statement   AmendmentStatement `json:"statement"`
	ContentHash string             `json:"content_hash"`
	CreatedAt   time.Time          `json:"created_at"`
	// Replayed is true when the statement was already recorded; nothing was written.
	Replayed bool `json:"replayed,omitempty"`
}

// AmendmentInput is one statement to record.
type AmendmentInput struct {
	ItemID      string
	DesignRunID string
	// CallIDs are the pending calls this amendment answers; empty means every pending call.
	CallIDs []string
	// Statement is the raw amendment-statement.json.
	Statement []byte
	At        time.Time
}

func decodeStatement(itemID string, raw []byte) (AmendmentStatement, error) {
	var s AmendmentStatement
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return s, Rejectionf("amendment-statement", itemID, "reading the amendment statement: %v", err)
	}
	if _, err := dec.Token(); err == nil {
		return s, Rejectionf("amendment-statement", itemID, "the amendment statement is more than one JSON value")
	}
	return s, nil
}

func statementHash(s AmendmentStatement) string {
	raw, _ := json.Marshal(s)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// RecordAmendment validates a statement and writes the amendment, the criterion
// replacements and the answered calls in the caller's transaction, so all of it is stored
// or none. It is keyed on (item, content hash): a replay returns the first record and
// writes nothing. request_words is never written (P1).
func RecordAmendment(ctx context.Context, tx *store.Tx, in AmendmentInput) (Amendment, error) {
	id := in.ItemID
	if strings.TrimSpace(id) == "" {
		return Amendment{}, Usagef("an amendment needs an item id")
	}
	if strings.TrimSpace(in.DesignRunID) == "" {
		return Amendment{}, Rejectionf("design-run-required", id, "an amendment names the design run that wrote it")
	}
	st, err := decodeStatement(id, in.Statement)
	if err != nil {
		return Amendment{}, err
	}
	r := tx.Reader()
	if err := requireFiledRequest(r, id); err != nil {
		return Amendment{}, err
	}
	hash := statementHash(st)
	if prior, err := amendmentByHash(r, id, hash); err != nil || prior != nil {
		if prior != nil {
			prior.Replayed = true
			return *prior, nil
		}
		return Amendment{}, err
	}
	deferPlan, err := planDeferrals(r, id, st)
	if err != nil {
		return Amendment{}, err
	}
	if len(st.Reasons) == 0 {
		return Amendment{}, Rejectionf("reason-required", id, "an amendment names at least one flaw it settles, with the evidence")
	}
	for _, reason := range st.Reasons {
		flaw, ok := LookupFlaw(reason.Flaw)
		switch {
		case !ok:
			return Amendment{}, Rejectionf("flaw-unknown", id, "%q is not a flaw on the list", reason.Flaw)
		case !flaw.Amendable:
			return Amendment{}, Rejectionf("flaw-not-amendable", id, "%s (%s) is not answered by an amendment: the design seat answers it with a split statement", flaw.ID, flaw.Title)
		case strings.TrimSpace(reason.Evidence) == "":
			return Amendment{}, Rejectionf("reason-evidence", id, "the reason for %s states its evidence", flaw.ID)
		}
	}
	words, err := RequestWords(r, id)
	if err != nil {
		return Amendment{}, err
	}
	for i, rd := range st.Readings {
		switch {
		case rd.Quote == "":
			return Amendment{}, Rejectionf("quote-empty", id, "readings[%d] quotes nothing", i)
		case !bytes.Contains(words, []byte(rd.Quote)):
			return Amendment{}, Rejectionf("quote-mismatch", id, "readings[%d].quote is not found byte for byte in the saved words: %q", i, rd.Quote)
		case strings.TrimSpace(rd.Reading) == "":
			return Amendment{}, Rejectionf("reading-empty", id, "readings[%d] states no reading", i)
		}
	}
	stored, err := readCriteria(r, id)
	if err != nil {
		return Amendment{}, err
	}
	checklistCriteria, err := readChecklistCriterionIDs(r, id)
	if err != nil {
		return Amendment{}, err
	}
	held := map[string]criterion{}
	for _, c := range stored {
		held[c.CriterionID] = c
	}
	for cid := range st.Criteria {
		if _, ok := held[cid]; !ok {
			return Amendment{}, Rejectionf("criterion-unknown", id, "item %q carries no criterion %q", id, cid)
		}
	}
	type replacement struct {
		cid, oldText, newText, reason string
	}
	var replaced []replacement
	var moved []movedCriterion
	for i := range stored {
		c := stored[i]
		var num int
		fmt.Sscanf(c.CriterionID, "c%d", &num)
		standard := num >= 1 && num <= len(requestCriteria)
		ac, said := st.Criteria[c.CriterionID]
		if standard {
			if said && ac.Action != AmendActionKeep {
				return Amendment{}, Rejectionf("criterion-standard", id, "criterion %s is one of the four standard criteria, the same for every request, and is not changed", c.CriterionID)
			}
			continue
		}
		if checklistCriteria[c.CriterionID] {
			if !said {
				return Amendment{}, Rejectionf("criterion-unaccounted", id, "criterion %s of the request is neither kept nor replaced: nothing is dropped", c.CriterionID)
			}
			if ac.Action != AmendActionKeep {
				return Amendment{}, Rejectionf("criterion-checklist", id, "criterion %s comes from a tracked checklist and is locked like c1-c4 (keep only): waiving it requires editing the checklist on trunk or an owner release", c.CriterionID)
			}
			continue
		}
		if !said {
			return Amendment{}, Rejectionf("criterion-unaccounted", id, "criterion %s of the request is neither kept nor replaced: nothing is dropped", c.CriterionID)
		}
		switch ac.Action {
		case AmendActionKeep:
		case AmendActionMove:
			mc, err := validateMovedCriterion(id, c, ac, deferPlan)
			if err != nil {
				return Amendment{}, err
			}
			moved = append(moved, mc)
		case AmendActionReplace:
			if c.State != "" {
				return Amendment{}, Rejectionf("criterion-frozen", id, "criterion %s has a recorded verdict (%s) and is frozen: criterion supersession owns that change", c.CriterionID, c.State)
			}
			newText := strings.TrimSpace(ac.NewText)
			switch {
			case newText == "":
				return Amendment{}, Rejectionf("criterion-text", id, "replacing criterion %s needs new_text", c.CriterionID)
			case strings.Contains(newText, "{{"):
				return Amendment{}, Rejectionf("criterion-braces", id, "new_text of %s carries a literal `{{`, which the brief template reads as a placeholder", c.CriterionID)
			case newText == c.Text:
				return Amendment{}, Rejectionf("criterion-unchanged", id, "new_text of %s equals the current text: keep it instead", c.CriterionID)
			case strings.TrimSpace(ac.Reason) == "":
				return Amendment{}, Rejectionf("criterion-reason", id, "replacing criterion %s states the reason", c.CriterionID)
			}
			replaced = append(replaced, replacement{c.CriterionID, c.Text, newText, strings.TrimSpace(ac.Reason)})
		default:
			return Amendment{}, Rejectionf("criterion-action", id, "criterion %s: action %q is not keep or replace", c.CriterionID, ac.Action)
		}
	}
	if len(stored) > MaxRequestCriteria {
		return Amendment{}, Rejectionf("too-many-criteria", id, "an item carries at most %d criteria", MaxRequestCriteria)
	}
	callIDs := slices.Clone(in.CallIDs)
	if len(callIDs) == 0 {
		rows, err := tx.Query(`SELECT call_id FROM request_rewrite_calls WHERE item_id=? AND status=? ORDER BY created_at, call_id`, id, RewriteStatusPending)
		if err != nil {
			return Amendment{}, Internalf("reading pending calls: %v", err)
		}
		for rows.Next() {
			var cid string
			if err := rows.Scan(&cid); err != nil {
				rows.Close()
				return Amendment{}, Internalf("reading pending calls: %v", err)
			}
			callIDs = append(callIDs, cid)
		}
		rows.Close()
	}
	for _, cid := range callIDs {
		var item, status string
		err := tx.QueryRow(`SELECT item_id, status FROM request_rewrite_calls WHERE call_id=?`, cid).Scan(&item, &status)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return Amendment{}, Rejectionf("call-unknown", id, "no rewrite call %q", cid)
		case err != nil:
			return Amendment{}, Internalf("reading rewrite call %s: %v", cid, err)
		case item != id:
			return Amendment{}, Rejectionf("call-other-item", id, "rewrite call %q belongs to item %q", cid, item)
		case status != RewriteStatusPending:
			return Amendment{}, Rejectionf("call-answered", id, "rewrite call %q is already %s", cid, status)
		}
	}
	at := in.At.UTC()
	if in.At.IsZero() {
		at = time.Now().UTC()
	}
	var seq int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM request_amendments WHERE item_id=?`, id).Scan(&seq); err != nil {
		return Amendment{}, Internalf("reading amendment sequence: %v", err)
	}
	am := Amendment{
		AmendmentID: fmt.Sprintf("amend-%s-%d", id, seq+1), ItemID: id, Seq: seq + 1, DesignRunID: in.DesignRunID,
		CallIDs: append([]string{}, callIDs...), Statement: st, ContentHash: hash, CreatedAt: at,
	}
	rawStatement, _ := json.Marshal(st)
	rawCalls, _ := json.Marshal(am.CallIDs)
	if _, err := tx.Exec(`INSERT INTO request_amendments(amendment_id, item_id, seq, design_run_id, call_ids_json, statement_json, content_hash, created_at) VALUES(?,?,?,?,?,?,?,?)`,
		am.AmendmentID, id, am.Seq, am.DesignRunID, string(rawCalls), string(rawStatement), hash, at.Format(time.RFC3339Nano)); err != nil {
		return Amendment{}, Internalf("recording the amendment: %v", err)
	}
	for _, rp := range replaced {
		if _, err := tx.Exec(`INSERT INTO request_criterion_replacements(amendment_id, item_id, criterion_id, action, old_text, new_text, reason) VALUES(?,?,?,?,?,?,?)`,
			am.AmendmentID, id, rp.cid, AmendActionReplace, rp.oldText, rp.newText, rp.reason); err != nil {
			return Amendment{}, Internalf("recording the replacement of %s: %v", rp.cid, err)
		}
		if _, err := tx.Exec(`UPDATE item_criteria SET text=? WHERE item_id=? AND criterion_id=?`, rp.newText, id, rp.cid); err != nil {
			return Amendment{}, Internalf("replacing criterion %s: %v", rp.cid, err)
		}
	}
	if err := recordDeferrals(ctx, tx, id, am.AmendmentID, words, deferPlan, moved, at); err != nil {
		return Amendment{}, err
	}
	for _, cid := range callIDs {
		if _, err := answerRewrite(ctx, tx, cid, RewriteStatusAmended, in.DesignRunID, am.AmendmentID, "", at); err != nil {
			return Amendment{}, err
		}
	}
	body, err := json.Marshal(am)
	if err != nil {
		return Amendment{}, Internalf("encoding the %s event: %v", AmendedKind, err)
	}
	if _, err := tx.Append(event.Event{Kind: AmendedKind, ObjectType: "item", ObjectID: &id, Payload: body, At: at}); err != nil {
		return Amendment{}, Internalf("appending the %s event: %v", AmendedKind, err)
	}
	return am, nil
}

const amendmentColumns = `amendment_id, item_id, seq, design_run_id, call_ids_json, statement_json, content_hash, created_at`

func scanAmendment(scan func(...any) error) (Amendment, error) {
	var a Amendment
	var calls, statement, created string
	if err := scan(&a.AmendmentID, &a.ItemID, &a.Seq, &a.DesignRunID, &calls, &statement, &a.ContentHash, &created); err != nil {
		return Amendment{}, err
	}
	if err := json.Unmarshal([]byte(calls), &a.CallIDs); err != nil {
		return Amendment{}, err
	}
	if err := json.Unmarshal([]byte(statement), &a.Statement); err != nil {
		return Amendment{}, err
	}
	t, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return Amendment{}, err
	}
	a.CreatedAt = t
	return a, nil
}

func amendmentByHash(r *store.Reader, itemID, hash string) (*Amendment, error) {
	a, err := scanAmendment(r.QueryRow(`SELECT `+amendmentColumns+` FROM request_amendments WHERE item_id=? AND content_hash=?`, itemID, hash).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, Internalf("reading amendment of %s: %v", itemID, err)
	}
	return &a, nil
}

// Amendments answers the item's amendments, newest first.
func Amendments(r *store.Reader, itemID string) ([]Amendment, error) {
	if ok, err := tableExists(r, "request_amendments"); err != nil || !ok {
		return nil, err
	}
	rows, err := r.Query(`SELECT `+amendmentColumns+` FROM request_amendments WHERE item_id=? ORDER BY seq DESC`, itemID)
	if err != nil {
		return nil, Internalf("reading the amendments of %s: %v", itemID, err)
	}
	defer rows.Close()
	var out []Amendment
	for rows.Next() {
		a, err := scanAmendment(rows.Scan)
		if err != nil {
			return nil, Internalf("reading an amendment of %s: %v", itemID, err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// LatestAmendmentID answers the item's newest amendment id, or "" when it has none.
func LatestAmendmentID(r *store.Reader, itemID string) (string, error) {
	if ok, err := tableExists(r, "request_amendments"); err != nil || !ok {
		return "", err
	}
	var id string
	err := r.QueryRow(`SELECT amendment_id FROM request_amendments WHERE item_id=? ORDER BY seq DESC LIMIT 1`, itemID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", Internalf("reading the latest amendment of %s: %v", itemID, err)
	}
	return id, nil
}

// CriterionReplacement is a replaced or moved criterion with both texts, as shown to a reader.
type CriterionReplacement struct {
	CriterionID string `json:"criterion_id"`
	Action      string `json:"action"`
	OldText     string `json:"old_text"`
	NewText     string `json:"new_text"`
	FollowupID  string `json:"followup_id,omitempty"`
	Reason      string `json:"reason"`
}

// checkAmendmentBinding refuses a verdict judged under an earlier amendment. A verdict
// that names an amendment must name the item's latest; an agent's verdict that names none
// is judged before any amendment, so it is stale once one exists.
func checkAmendmentBinding(r *store.Reader, v verdictPayload) error {
	latest, err := LatestAmendmentID(r, v.ItemID)
	if err != nil {
		return err
	}
	if v.AmendmentID == latest || (v.AmendmentID == "" && v.ActorKind != ActorAgent) {
		return nil
	}
	return Rejectionf("amendment-stale", v.ItemID,
		"this verdict was judged under amendment %q, but the item's latest amendment is %q: the item is judged again under the current one",
		v.AmendmentID, latest)
}

func amendmentView(r *store.Reader, itemID string) ([]map[string]any, []RewriteCall, error) {
	ams, err := Amendments(r, itemID)
	if err != nil {
		return nil, nil, err
	}
	var views []map[string]any
	for _, a := range ams {
		reps := []CriterionReplacement{}
		rows, err := r.Query(`SELECT criterion_id, action, old_text, new_text, followup_id, reason FROM request_criterion_replacements WHERE amendment_id=? ORDER BY `+CriterionOrderSQL("criterion_id"), a.AmendmentID)
		if err != nil {
			return nil, nil, Internalf("reading replacements of %s: %v", a.AmendmentID, err)
		}
		for rows.Next() {
			var c CriterionReplacement
			if err := rows.Scan(&c.CriterionID, &c.Action, &c.OldText, &c.NewText, &c.FollowupID, &c.Reason); err != nil {
				rows.Close()
				return nil, nil, Internalf("reading a replacement of %s: %v", a.AmendmentID, err)
			}
			reps = append(reps, c)
		}
		rows.Close()
		views = append(views, map[string]any{
			"amendment_id": a.AmendmentID, "seq": a.Seq, "design_run_id": a.DesignRunID, "call_ids": a.CallIDs,
			"created_at": a.CreatedAt, "statement": a.Statement, "replaced_criteria": reps,
		})
	}
	calls, err := RewriteCalls(r, itemID)
	return views, calls, err
}

// addAmendmentFields adds amendments (newest first) and rewrite_calls to an item's fields
// when it has any; an item that never had either keeps its shape.
func addAmendmentFields(r *store.Reader, id string, fields map[string]json.RawMessage) error {
	views, calls, err := amendmentView(r, id)
	if err != nil {
		return err
	}
	if len(views) > 0 {
		if fields["amendments"], err = json.Marshal(views); err != nil {
			return err
		}
	}
	if len(calls) > 0 {
		if fields["rewrite_calls"], err = json.Marshal(calls); err != nil {
			return err
		}
	}
	if err := addDeferralFields(r, id, fields); err != nil {
		return err
	}
	if err := addLeftUndoneFields(r, id, fields); err != nil {
		return err
	}
	fr, err := ReadFilingRead(r, id)
	if err != nil {
		return err
	}
	if fr != nil {
		if fields["filing_read"], err = json.Marshal(fr); err != nil {
			return err
		}
	}
	return nil
}

// FilingRead records the one-time pre-worker flaw check on a filed request.
type FilingRead struct {
	ItemID string    `json:"item_id"`
	RunID  string    `json:"run_id"`
	Clean  bool      `json:"clean"`
	CallID string    `json:"call_id,omitempty"`
	ReadAt time.Time `json:"read_at"`
}

// RecordFilingRead marks a filed request as having completed its pre-worker flaw read.
// It records at most once per item_id (s9 c2).
func RecordFilingRead(ctx context.Context, tx *store.Tx, in FilingRead) error {
	if strings.TrimSpace(in.ItemID) == "" {
		return Usagef("a filing read needs an item id")
	}
	if strings.TrimSpace(in.RunID) == "" {
		return Usagef("a filing read needs a run id")
	}
	if err := requireFiledRequest(tx.Reader(), in.ItemID); err != nil {
		return err
	}
	at := in.ReadAt.UTC()
	if in.ReadAt.IsZero() {
		at = time.Now().UTC()
	}
	cleanInt := 0
	if in.Clean {
		cleanInt = 1
	}
	res, err := tx.Exec(
		`INSERT INTO request_filing_reads(item_id, run_id, clean, call_id, read_at) VALUES(?, ?, ?, ?, ?)
		 ON CONFLICT(item_id) DO NOTHING`,
		in.ItemID, in.RunID, cleanInt, strings.TrimSpace(in.CallID), at.Format(time.RFC3339Nano),
	)
	if err != nil {
		return Internalf("recording filing read: %v", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Internalf("checking filing read rows: %v", err)
	}
	if n == 0 {
		return nil
	}
	in.ReadAt = at
	body, err := json.Marshal(in)
	if err != nil {
		return Internalf("encoding the %s event: %v", FilingReadKind, err)
	}
	id := in.ItemID
	if _, err := tx.Append(event.Event{Kind: FilingReadKind, ObjectType: "item", ObjectID: &id, Payload: body, At: at}); err != nil {
		return Internalf("appending the %s event: %v", FilingReadKind, err)
	}
	return nil
}

// ReadFilingRead returns the recorded filing read for one item, or nil when unread.
func ReadFilingRead(r *store.Reader, itemID string) (*FilingRead, error) {
	if ok, err := tableExists(r, "request_filing_reads"); err != nil || !ok {
		return nil, err
	}
	var fr FilingRead
	var cleanInt int
	var readAt string
	err := r.QueryRow(
		`SELECT item_id, run_id, clean, call_id, read_at FROM request_filing_reads WHERE item_id=?`, itemID,
	).Scan(&fr.ItemID, &fr.RunID, &cleanInt, &fr.CallID, &readAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, Internalf("reading filing read for %s: %v", itemID, err)
	}
	fr.Clean = cleanInt != 0
	fr.ReadAt, _ = time.Parse(time.RFC3339Nano, readAt)
	return &fr, nil
}

// ReadFilingReadsForItems returns recorded filing reads keyed by item_id.
func ReadFilingReadsForItems(r *store.Reader, itemIDs []string) (map[string]FilingRead, error) {
	out := map[string]FilingRead{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	if ok, err := tableExists(r, "request_filing_reads"); err != nil || !ok {
		return out, err
	}
	placeholders := strings.Repeat("?,", len(itemIDs))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]any, len(itemIDs))
	for i, id := range itemIDs {
		args[i] = id
	}
	rows, err := r.Query(
		`SELECT item_id, run_id, clean, call_id, read_at FROM request_filing_reads WHERE item_id IN (`+placeholders+`)`,
		args...,
	)
	if err != nil {
		return nil, Internalf("reading filing reads: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var fr FilingRead
		var cleanInt int
		var readAt string
		if err := rows.Scan(&fr.ItemID, &fr.RunID, &cleanInt, &fr.CallID, &readAt); err != nil {
			return nil, Internalf("scanning filing read: %v", err)
		}
		fr.Clean = cleanInt != 0
		fr.ReadAt, _ = time.Parse(time.RFC3339Nano, readAt)
		out[fr.ItemID] = fr
	}
	return out, rows.Err()
}

// ReadFiledRequestsForItems reports which item_ids in the slice have saved request words.
func ReadFiledRequestsForItems(r *store.Reader, itemIDs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	if ok, err := tableExists(r, "request_words"); err != nil || !ok {
		return out, err
	}
	placeholders := strings.Repeat("?,", len(itemIDs))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]any, len(itemIDs))
	for i, id := range itemIDs {
		args[i] = id
	}
	rows, err := r.Query(
		`SELECT item_id FROM request_words WHERE item_id IN (`+placeholders+`)`,
		args...,
	)
	if err != nil {
		return nil, Internalf("reading filed requests: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, Internalf("scanning filed request: %v", err)
		}
		out[id] = true
	}
	return out, rows.Err()
}

// RewriteCallEnvelope wraps a call for a face to print.
func RewriteCallEnvelope(call RewriteCall, at time.Time) (record.Envelope, error) {
	return envelopeOf(RewriteCallKind, call.CallID, at, call)
}

func init() {
	for _, kind := range []string{RewriteCallKind, RewriteAnswerKind, AmendedKind, FilingReadKind} {
		if err := event.Register(kind, Utility); err != nil {
			panic(err)
		}
	}
	if err := store.RegisterDDL("request-rewrite-calls", `CREATE TABLE IF NOT EXISTS request_rewrite_calls (
 call_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, caller TEXT NOT NULL, flaws_json TEXT NOT NULL,
 evidence TEXT NOT NULL, status TEXT NOT NULL, design_run_id TEXT NOT NULL DEFAULT '',
 amendment_id TEXT NOT NULL DEFAULT '', no_change_reason TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL, answered_at TEXT NOT NULL DEFAULT ''
 );
 CREATE INDEX IF NOT EXISTS request_rewrite_calls_item ON request_rewrite_calls(item_id, status);`); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("request-amendments", `CREATE TABLE IF NOT EXISTS request_amendments (
 amendment_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, seq INTEGER NOT NULL, design_run_id TEXT NOT NULL,
 call_ids_json TEXT NOT NULL, statement_json TEXT NOT NULL, content_hash TEXT NOT NULL, created_at TEXT NOT NULL,
 UNIQUE(item_id, content_hash)
 );`); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("request-criterion-replacements", `CREATE TABLE IF NOT EXISTS request_criterion_replacements (
 amendment_id TEXT NOT NULL, item_id TEXT NOT NULL, criterion_id TEXT NOT NULL, action TEXT NOT NULL,
 old_text TEXT NOT NULL, new_text TEXT NOT NULL DEFAULT '', followup_id TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL,
 PRIMARY KEY(amendment_id, criterion_id)
 );`); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("request-filing-reads", `CREATE TABLE IF NOT EXISTS request_filing_reads (
 item_id TEXT PRIMARY KEY, run_id TEXT NOT NULL, clean INTEGER NOT NULL,
 call_id TEXT NOT NULL DEFAULT '', read_at TEXT NOT NULL
 );`); err != nil {
		panic(err)
	}
}
