package item

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	LeftUndoneKind       = "item.left-undone"
	LeftUndoneAnswerKind = "item.left-undone-answer"

	LeftUndoneReasonOtherSeat            = "other-seat"
	LeftUndoneReasonTreeDoesNotEstablish = "tree-does-not-establish"
	LeftUndoneReasonTreeContradicts      = "tree-contradicts"
	LeftUndoneReasonRulingForbids        = "ruling-forbids"

	LeftUndoneStatusPending  = "pending"
	LeftUndoneStatusStands   = "stands"
	LeftUndoneStatusRejected = "rejected"
	LeftUndoneStatusOwner    = "owner"
)

var validLeftUndoneReasons = []string{
	LeftUndoneReasonOtherSeat,
	LeftUndoneReasonTreeDoesNotEstablish,
	LeftUndoneReasonTreeContradicts,
	LeftUndoneReasonRulingForbids,
}

var validLeftUndoneAnswerStatuses = []string{
	LeftUndoneStatusStands,
	LeftUndoneStatusRejected,
	LeftUndoneStatusOwner,
}

// IsValidLeftUndoneReason reports whether reason is one of the four allowed left-undone reasons (§7.2).
func IsValidLeftUndoneReason(reason string) bool {
	return slices.Contains(validLeftUndoneReasons, reason)
}

// LeftUndoneEntryInput is one entry submitted by a worker at the end of its run.
type LeftUndoneEntryInput struct {
	Quote       string `json:"quote,omitempty"`
	CriterionID string `json:"criterion_id,omitempty"`
	Reason      string `json:"reason"`
	Evidence    string `json:"evidence"`
}

// LeftUndoneInput is a worker's left-undone list for one candidate commit.
type LeftUndoneInput struct {
	ItemID  string
	RunID   string
	HeadSHA string
	Entries []LeftUndoneEntryInput
	At      time.Time
}

// LeftUndoneEntry is one stored left-undone entry and its design-seat answer.
type LeftUndoneEntry struct {
	EntryID     string     `json:"entry_id"`
	ItemID      string     `json:"item_id"`
	RunID       string     `json:"run_id"`
	HeadSHA     string     `json:"head_sha"`
	Seq         int        `json:"seq"`
	Quote       string     `json:"quote,omitempty"`
	CriterionID string     `json:"criterion_id,omitempty"`
	Reason      string     `json:"reason"`
	Evidence    string     `json:"evidence"`
	Status      string     `json:"status"`
	DesignRunID string     `json:"design_run_id,omitempty"`
	AmendmentID string     `json:"amendment_id,omitempty"`
	AnswerNote  string     `json:"answer_note,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	AnsweredAt  *time.Time `json:"answered_at,omitempty"`
}

// LeftUndoneEntryAnswer is the design seat's answer for one left-undone entry.
type LeftUndoneEntryAnswer struct {
	EntryID string `json:"entry_id"`
	Status  string `json:"status"`
	Note    string `json:"note,omitempty"`
}

// LeftUndoneAnswerInput settles a set of pending left-undone entries.
type LeftUndoneAnswerInput struct {
	ItemID      string
	DesignRunID string
	AmendmentID string
	Answers     []LeftUndoneEntryAnswer
	At          time.Time
}

type normalizedLeftUndoneQuote struct {
	text   string
	starts []int
	ends   []int
}

func normalizeLeftUndoneQuote(input string) normalizedLeftUndoneQuote {
	var out normalizedLeftUndoneQuote
	var b strings.Builder
	spaceStart, spaceEnd := -1, -1
	appendRune := func(value string, start, end int) {
		for range len(value) {
			out.starts = append(out.starts, start)
			out.ends = append(out.ends, end)
		}
		b.WriteString(value)
	}
	for at := 0; at < len(input); {
		r, size := utf8.DecodeRuneInString(input[at:])
		end := at + size
		if r == '`' {
			at = end
			continue
		}
		if unicode.IsSpace(r) {
			if spaceStart < 0 {
				spaceStart = at
			}
			spaceEnd = end
			at = end
			continue
		}
		if spaceStart >= 0 && b.Len() > 0 {
			appendRune(" ", spaceStart, spaceEnd)
		}
		spaceStart, spaceEnd = -1, -1
		appendRune(input[at:end], at, end)
		at = end
	}
	out.text = b.String()
	return out
}

// canonicalLeftUndoneQuote returns the exact request-words span matching quote after
// inline Markdown backticks and whitespace differences are ignored.
func canonicalLeftUndoneQuote(words, quote string) (string, bool) {
	wanted := normalizeLeftUndoneQuote(quote)
	if wanted.text == "" {
		return "", false
	}
	saved := normalizeLeftUndoneQuote(words)
	at := strings.Index(saved.text, wanted.text)
	if at < 0 {
		return "", false
	}
	end := at + len(wanted.text) - 1
	return words[saved.starts[at]:saved.ends[end]], true
}

// ValidateLeftUndoneEntries validates a worker's left-undone entries against a filed request's
// saved words and filer criteria (§7.2, D-RA7).
func ValidateLeftUndoneEntries(r *store.Reader, itemID string, entries []LeftUndoneEntryInput) error {
	if strings.TrimSpace(itemID) == "" {
		return Usagef("a left-undone list needs an item id")
	}
	if len(entries) == 0 {
		return Rejectionf("left-undone-empty", itemID, "a left-undone list requires at least one entry")
	}
	if err := requireFiledRequest(r, itemID); err != nil {
		return err
	}
	words, err := RequestWords(r, itemID)
	if err != nil {
		return err
	}
	filerCriteria, err := LeftUndoneCriterionIDs(r, itemID)
	if err != nil {
		return err
	}
	for i, e := range entries {
		quote := e.Quote
		cid := strings.TrimSpace(e.CriterionID)
		if quote == "" && cid == "" {
			return Rejectionf("left-undone-target", itemID, "left_undone[%d] must name a quote from request_words or a filer criterion_id", i)
		}
		if quote != "" {
			if _, ok := canonicalLeftUndoneQuote(string(words), quote); !ok {
				return Rejectionf("quote-mismatch", itemID, "left_undone[%d].quote is not found in the saved words after ignoring inline Markdown backticks and whitespace: %q", i, quote)
			}
		}
		if cid != "" {
			if isStandardLeftUndoneCriterion(cid) {
				return Rejectionf("criterion-standard", itemID, "left_undone[%d].criterion_id %q is a standard criterion, not a filer criterion", i, cid)
			}
			if !slices.Contains(filerCriteria, cid) {
				return Rejectionf("criterion-unknown", itemID, "left_undone[%d].criterion_id %q is not a filer criterion of %q (standard criteria are not eligible)", i, cid, itemID)
			}
		}
		if !IsValidLeftUndoneReason(e.Reason) {
			return Rejectionf("left-undone-reason", itemID, "left_undone[%d].reason %q is not one of %s", i, e.Reason, strings.Join(validLeftUndoneReasons, ", "))
		}
		if strings.TrimSpace(e.Evidence) == "" {
			return Rejectionf("evidence-required", itemID, "left_undone[%d] must state non-empty evidence", i)
		}
	}
	return nil
}

func isStandardLeftUndoneCriterion(id string) bool {
	for i := range requestCriteria {
		if id == fmt.Sprintf("c%d", i+1) {
			return true
		}
	}
	return false
}

// LeftUndoneCriterionIDs lists the effective filer criteria a worker may report unfinished.
func LeftUndoneCriterionIDs(r *store.Reader, itemID string) ([]string, error) {
	stored, err := readCriteria(r, itemID)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, c := range stored {
		if !isStandardLeftUndoneCriterion(c.CriterionID) {
			ids = append(ids, c.CriterionID)
		}
	}
	return ids, nil
}

// RecordLeftUndone validates and records a worker's left-undone list for one candidate commit.
// It is idempotent per (item_id, run_id).
func RecordLeftUndone(ctx context.Context, tx *store.Tx, in LeftUndoneInput) ([]LeftUndoneEntry, error) {
	if strings.TrimSpace(in.RunID) == "" {
		return nil, Rejectionf("run-required", in.ItemID, "a left-undone list names the worker run")
	}
	if strings.TrimSpace(in.HeadSHA) == "" {
		return nil, Rejectionf("head-required", in.ItemID, "a left-undone list names the candidate commit head_sha")
	}
	if err := ValidateLeftUndoneEntries(tx.Reader(), in.ItemID, in.Entries); err != nil {
		return nil, err
	}
	entries := append([]LeftUndoneEntryInput(nil), in.Entries...)
	words, err := RequestWords(tx.Reader(), in.ItemID)
	if err != nil {
		return nil, err
	}
	for i := range entries {
		if entries[i].Quote != "" {
			entries[i].Quote, _ = canonicalLeftUndoneQuote(string(words), entries[i].Quote)
		}
	}
	existing, err := leftUndoneForRun(tx.Reader(), in.ItemID, in.RunID)
	if err != nil {
		return nil, err
	}
	if len(existing) > 0 {
		return existing, nil
	}
	var total int
	if err := tx.QueryRow(`SELECT count(*) FROM request_left_undone WHERE item_id=?`, in.ItemID).Scan(&total); err != nil {
		return nil, Internalf("counting left-undone entries of %s: %v", in.ItemID, err)
	}
	at := in.At.UTC()
	if in.At.IsZero() {
		at = time.Now().UTC()
	}
	out := make([]LeftUndoneEntry, 0, len(entries))
	for i, e := range entries {
		entry := LeftUndoneEntry{
			EntryID:     fmt.Sprintf("lu-%s-%d", in.ItemID, total+i+1),
			ItemID:      in.ItemID,
			RunID:       in.RunID,
			HeadSHA:     in.HeadSHA,
			Seq:         i + 1,
			Quote:       e.Quote,
			CriterionID: strings.TrimSpace(e.CriterionID),
			Reason:      e.Reason,
			Evidence:    strings.TrimSpace(e.Evidence),
			Status:      LeftUndoneStatusPending,
			CreatedAt:   at,
		}
		if _, err := tx.Exec(
			`INSERT INTO request_left_undone(entry_id, item_id, run_id, head_sha, seq, quote, criterion_id, reason, evidence, status, created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			entry.EntryID, entry.ItemID, entry.RunID, entry.HeadSHA, entry.Seq, entry.Quote, entry.CriterionID, entry.Reason, entry.Evidence, entry.Status, at.Format(time.RFC3339Nano),
		); err != nil {
			return nil, Internalf("recording left-undone entry %s: %v", entry.EntryID, err)
		}
		out = append(out, entry)
	}
	body, err := json.Marshal(struct {
		ItemID  string            `json:"item_id"`
		RunID   string            `json:"run_id"`
		HeadSHA string            `json:"head_sha"`
		Entries []LeftUndoneEntry `json:"entries"`
	}{ItemID: in.ItemID, RunID: in.RunID, HeadSHA: in.HeadSHA, Entries: out})
	if err != nil {
		return nil, Internalf("encoding %s event: %v", LeftUndoneKind, err)
	}
	id := in.ItemID
	if _, err := tx.Append(event.Event{Kind: LeftUndoneKind, ObjectType: "item", ObjectID: &id, Payload: body, At: at}); err != nil {
		return nil, Internalf("appending %s event: %v", LeftUndoneKind, err)
	}
	return out, nil
}

// AnswerLeftUndone records the design seat's per-entry answers for pending left-undone entries.
func AnswerLeftUndone(ctx context.Context, tx *store.Tx, in LeftUndoneAnswerInput) ([]LeftUndoneEntry, error) {
	if strings.TrimSpace(in.ItemID) == "" {
		return nil, Usagef("answering a left-undone list needs an item id")
	}
	if strings.TrimSpace(in.DesignRunID) == "" {
		return nil, Rejectionf("design-run-required", in.ItemID, "answering a left-undone list names the design run")
	}
	if len(in.Answers) == 0 {
		return nil, Rejectionf("left-undone-answers-empty", in.ItemID, "answering a left-undone list requires at least one entry answer")
	}
	pending, err := PendingLeftUndone(tx.Reader(), in.ItemID)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]LeftUndoneEntry, len(pending))
	for _, e := range pending {
		byID[e.EntryID] = e
	}
	at := in.At.UTC()
	if in.At.IsZero() {
		at = time.Now().UTC()
	}
	updated := make([]LeftUndoneEntry, 0, len(in.Answers))
	for _, ans := range in.Answers {
		entry, ok := byID[ans.EntryID]
		if !ok {
			return nil, Rejectionf("left-undone-unknown", in.ItemID, "no pending left-undone entry %q on %q", ans.EntryID, in.ItemID)
		}
		if !slices.Contains(validLeftUndoneAnswerStatuses, ans.Status) {
			return nil, Rejectionf("left-undone-status", in.ItemID, "left-undone answer status %q is not one of %s", ans.Status, strings.Join(validLeftUndoneAnswerStatuses, ", "))
		}
		amendID := ""
		if ans.Status == LeftUndoneStatusStands {
			amendID = in.AmendmentID
		}
		note := strings.TrimSpace(ans.Note)
		if _, err := tx.Exec(
			`UPDATE request_left_undone SET status=?, design_run_id=?, amendment_id=?, answer_note=?, answered_at=? WHERE entry_id=?`,
			ans.Status, in.DesignRunID, amendID, note, at.Format(time.RFC3339Nano), ans.EntryID,
		); err != nil {
			return nil, Internalf("updating left-undone entry %s: %v", ans.EntryID, err)
		}
		entry.Status = ans.Status
		entry.DesignRunID = in.DesignRunID
		entry.AmendmentID = amendID
		entry.AnswerNote = note
		entry.AnsweredAt = &at
		updated = append(updated, entry)
	}
	body, err := json.Marshal(struct {
		ItemID      string            `json:"item_id"`
		DesignRunID string            `json:"design_run_id"`
		AmendmentID string            `json:"amendment_id,omitempty"`
		Entries     []LeftUndoneEntry `json:"entries"`
	}{ItemID: in.ItemID, DesignRunID: in.DesignRunID, AmendmentID: in.AmendmentID, Entries: updated})
	if err != nil {
		return nil, Internalf("encoding %s event: %v", LeftUndoneAnswerKind, err)
	}
	id := in.ItemID
	if _, err := tx.Append(event.Event{Kind: LeftUndoneAnswerKind, ObjectType: "item", ObjectID: &id, Payload: body, At: at}); err != nil {
		return nil, Internalf("appending %s event: %v", LeftUndoneAnswerKind, err)
	}
	return updated, nil
}

const leftUndoneColumns = `entry_id, item_id, run_id, head_sha, seq, quote, criterion_id, reason, evidence, status, design_run_id, amendment_id, answer_note, created_at, answered_at`

func scanLeftUndoneEntry(scan func(...any) error) (LeftUndoneEntry, error) {
	var e LeftUndoneEntry
	var created, answered string
	if err := scan(&e.EntryID, &e.ItemID, &e.RunID, &e.HeadSHA, &e.Seq, &e.Quote, &e.CriterionID, &e.Reason, &e.Evidence, &e.Status, &e.DesignRunID, &e.AmendmentID, &e.AnswerNote, &created, &answered); err != nil {
		return LeftUndoneEntry{}, err
	}
	var err error
	if e.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return LeftUndoneEntry{}, err
	}
	if answered != "" {
		t, err := time.Parse(time.RFC3339Nano, answered)
		if err != nil {
			return LeftUndoneEntry{}, err
		}
		e.AnsweredAt = &t
	}
	return e, nil
}

func leftUndoneForRun(r *store.Reader, itemID, runID string) ([]LeftUndoneEntry, error) {
	if ok, err := tableExists(r, "request_left_undone"); err != nil || !ok {
		return nil, err
	}
	rows, err := r.Query(`SELECT `+leftUndoneColumns+` FROM request_left_undone WHERE item_id=? AND run_id=? ORDER BY seq`, itemID, runID)
	if err != nil {
		return nil, Internalf("reading left-undone entries of %s run %s: %v", itemID, runID, err)
	}
	defer rows.Close()
	var out []LeftUndoneEntry
	for rows.Next() {
		e, err := scanLeftUndoneEntry(rows.Scan)
		if err != nil {
			return nil, Internalf("reading left-undone entry of %s: %v", itemID, err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// PendingLeftUndone returns all unanswered left-undone entries on itemID, oldest first.
func PendingLeftUndone(r *store.Reader, itemID string) ([]LeftUndoneEntry, error) {
	if ok, err := tableExists(r, "request_left_undone"); err != nil || !ok {
		return nil, err
	}
	rows, err := r.Query(`SELECT `+leftUndoneColumns+` FROM request_left_undone WHERE item_id=? AND status=? ORDER BY created_at, seq`, itemID, LeftUndoneStatusPending)
	if err != nil {
		return nil, Internalf("reading pending left-undone entries of %s: %v", itemID, err)
	}
	defer rows.Close()
	var out []LeftUndoneEntry
	for rows.Next() {
		e, err := scanLeftUndoneEntry(rows.Scan)
		if err != nil {
			return nil, Internalf("reading pending left-undone entry of %s: %v", itemID, err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// LeftUndoneEntries returns all left-undone entries on itemID, oldest first.
func LeftUndoneEntries(r *store.Reader, itemID string) ([]LeftUndoneEntry, error) {
	if ok, err := tableExists(r, "request_left_undone"); err != nil || !ok {
		return nil, err
	}
	rows, err := r.Query(`SELECT `+leftUndoneColumns+` FROM request_left_undone WHERE item_id=? ORDER BY created_at, seq`, itemID)
	if err != nil {
		return nil, Internalf("reading left-undone entries of %s: %v", itemID, err)
	}
	defer rows.Close()
	var out []LeftUndoneEntry
	for rows.Next() {
		e, err := scanLeftUndoneEntry(rows.Scan)
		if err != nil {
			return nil, Internalf("reading left-undone entry of %s: %v", itemID, err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func addLeftUndoneFields(r *store.Reader, id string, fields map[string]json.RawMessage) error {
	entries, err := LeftUndoneEntries(r, id)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		if fields["left_undone"], err = json.Marshal(entries); err != nil {
			return err
		}
	}
	return nil
}

func init() {
	for _, kind := range []string{LeftUndoneKind, LeftUndoneAnswerKind} {
		if err := event.Register(kind, Utility); err != nil {
			panic(err)
		}
	}
}
