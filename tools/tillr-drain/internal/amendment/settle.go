package amendment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr-item/itemmeta"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func tableExists(r *store.Reader, name string) (bool, error) {
	var n int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// ReadRewriteCallsForItems returns pending calls (keyed by item_id) and prior
// no-change calls (keyed by item_id) for the given items.
func ReadRewriteCallsForItems(r *store.Reader, itemIDs []string) (pending map[string]item.RewriteCall, noChange map[string][]item.RewriteCall, err error) {
	pending = map[string]item.RewriteCall{}
	noChange = map[string][]item.RewriteCall{}
	if len(itemIDs) == 0 {
		return pending, noChange, nil
	}
	ok, err := tableExists(r, "request_rewrite_calls")
	if err != nil || !ok {
		return pending, noChange, err
	}
	placeholders := strings.Repeat("?,", len(itemIDs))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]any, 0, len(itemIDs)+2)
	args = append(args, item.RewriteStatusPending, item.RewriteStatusNoChange)
	for _, id := range itemIDs {
		args = append(args, id)
	}
	rows, err := r.Query(
		`SELECT call_id, item_id, caller, flaws_json, evidence, status, design_run_id, amendment_id, no_change_reason, created_at, answered_at
		 FROM request_rewrite_calls
		 WHERE status IN (?,?) AND item_id IN (`+placeholders+`)
		 ORDER BY created_at, call_id`, args...,
	)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c item.RewriteCall
		var rawFlaws, created, answered string
		if err := rows.Scan(&c.CallID, &c.ItemID, &c.Caller, &rawFlaws, &c.Evidence, &c.Status, &c.DesignRunID, &c.AmendmentID, &c.NoChangeReason, &created, &answered); err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal([]byte(rawFlaws), &c.Flaws); err != nil {
			return nil, nil, err
		}
		c.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		if answered != "" {
			if t, err := time.Parse(time.RFC3339Nano, answered); err == nil {
				c.AnsweredAt = &t
			}
		}
		switch c.Status {
		case item.RewriteStatusPending:
			pending[c.ItemID] = c
		case item.RewriteStatusNoChange:
			noChange[c.ItemID] = append(noChange[c.ItemID], c)
		}
	}
	return pending, noChange, rows.Err()
}

// ReadAnsweredRewriteRunsForItems returns the set of design_run_id values that recorded a
// settled item answer, so retryHoldReason does not treat them as unlinked runs. An answer is
// a rewrite call settled as amended or no-change, an amendment recorded by a design run (with
// or without a pending call), a left-undone list answered by a design run, or an answered
// conflict. For a closed conflict with a recorded answer head, this also includes the check
// run that landed that answer, even when the conflict names the answer node's run instead.
func ReadAnsweredRewriteRunsForItems(r *store.Reader, itemIDs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	placeholders := strings.Repeat("?,", len(itemIDs))
	placeholders = placeholders[:len(placeholders)-1]
	ids := make([]any, 0, len(itemIDs))
	for _, id := range itemIDs {
		ids = append(ids, id)
	}
	queries := []struct {
		table, where string
		args         []any
	}{
		{"request_rewrite_calls", "status IN (?,?)", []any{item.RewriteStatusAmended, item.RewriteStatusNoChange}},
		{"request_amendments", "1=1", nil},
		{"request_left_undone", "status != ?", []any{item.LeftUndoneStatusPending}},
	}
	for _, q := range queries {
		ok, err := tableExists(r, q.table)
		if err != nil {
			return out, err
		}
		if !ok {
			continue
		}
		args := append(append([]any{}, q.args...), ids...)
		rows, err := r.Query(
			`SELECT design_run_id FROM `+q.table+` WHERE `+q.where+` AND design_run_id != '' AND item_id IN (`+placeholders+`)`,
			args...,
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var runID string
			if err := rows.Scan(&runID); err != nil {
				rows.Close()
				return nil, err
			}
			out[runID] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	// A conflict answered by a design run with no amendment (NO-AMENDMENT) is also a settled
	// outcome: the latest conflict transition for the item names the run that answered it.
	// Once that answer has landed and the conflict closes, the row keeps the answering run and
	// its recorded answer, and the settlement still holds: the closed row is not reopened, and
	// without this the build run is held as run-link-missing. A closed row with no recorded
	// answer is not a settlement.
	conflicts, err := item.ReadConflictsForItems(r, itemIDs)
	if err != nil {
		return nil, err
	}
	for _, c := range conflicts {
		if c.DesignRunID == "" {
			continue
		}
		if c.Status == "answered" || (c.Status == "closed" && c.AnswerHead != "") {
			out[c.DesignRunID] = true
		}
		if c.Status != "closed" || c.AnswerHead == "" {
			continue
		}
		var checkRunID string
		err := r.QueryRow(`SELECT chk.run_id
FROM node_runs ans
JOIN node_runs chk ON chk.item_id = ans.item_id AND chk.attempt = ans.attempt
JOIN landings l ON l.item_id = chk.item_id AND l.run_id = chk.run_id
WHERE ans.item_id = ? AND ans.run_id = ? AND ans.node_id = 'answer' AND ans.outcome = 'passed'
  AND chk.node_id = 'check' AND chk.outcome = 'passed' AND l.result = 'landed' AND l.head_sha = ?`,
			c.ItemID, c.DesignRunID, c.AnswerHead).Scan(&checkRunID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if checkRunID != "" {
			out[checkRunID] = true
		}
	}
	return out, nil
}

// RewriteCallWhyText formats the queue reason for a pending rewrite call.
func RewriteCallWhyText(rc *item.RewriteCall) string {
	if rc == nil {
		return "waiting on the design seat: amendment called"
	}
	return fmt.Sprintf("waiting on the design seat: amendment called by %s for %s", rc.Caller, strings.Join(rc.Flaws, ", "))
}

// CriterionReplacementsForItem reads all criterion replacements for an item, keyed by amendment_id.
func CriterionReplacementsForItem(r *store.Reader, itemID string) (map[string][]item.CriterionReplacement, error) {
	out := map[string][]item.CriterionReplacement{}
	ok, err := tableExists(r, "request_criterion_replacements")
	if err != nil || !ok {
		return out, err
	}
	rows, err := r.Query(`SELECT amendment_id, criterion_id, action, old_text, new_text, reason FROM request_criterion_replacements WHERE item_id=? ORDER BY `+itemmeta.CriterionOrderSQL("criterion_id"), itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var aid string
		var c item.CriterionReplacement
		if err := rows.Scan(&aid, &c.CriterionID, &c.Action, &c.OldText, &c.NewText, &c.Reason); err != nil {
			return nil, err
		}
		out[aid] = append(out[aid], c)
	}
	return out, rows.Err()
}

// ReadCriteria reads an item's criteria in order.
func ReadCriteria(r *store.Reader, itemID string) ([]Criterion, error) {
	rows, err := r.Query(`SELECT criterion_id, text, state FROM item_criteria WHERE item_id=? ORDER BY `+itemmeta.CriterionOrderSQL("criterion_id")+`, rowid`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Criterion
	for rows.Next() {
		var c Criterion
		if err := rows.Scan(&c.CriterionID, &c.Text, &c.State); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ReadLastRejectionReason returns the latest malformed-statement rejection reason recorded for callID.
func ReadLastRejectionReason(r *store.Reader, callID string) (string, error) {
	if callID == "" {
		return "", nil
	}
	var raw []byte
	err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_type='item' ORDER BY seq DESC LIMIT 20`, RewriteCallRejectedKind).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	// Scan matching call_id from recent rejection events.
	rows, err := r.Query(`SELECT payload FROM events WHERE kind=? ORDER BY seq DESC LIMIT 50`, RewriteCallRejectedKind)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var p []byte
		if err := rows.Scan(&p); err != nil {
			return "", err
		}
		var rec struct {
			CallID string `json:"call_id"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(p, &rec) == nil && rec.CallID == callID {
			return rec.Reason, nil
		}
	}
	return "", rows.Err()
}

// ShouldSuppressRepeatCall reports whether a new call for (flaws, evidence) duplicates an
// earlier no-change answer without any new evidence (section 7.3).
func ShouldSuppressRepeatCall(priorNoChange []item.RewriteCall, flaws []string, evidence string) bool {
	ev := strings.TrimSpace(evidence)
	if ev == "" || len(priorNoChange) == 0 {
		return false
	}
	for _, prev := range priorNoChange {
		allCovered := true
		for _, f := range flaws {
			if !slices.Contains(prev.Flaws, f) {
				allCovered = false
				break
			}
		}
		if allCovered && strings.Contains(strings.TrimSpace(prev.Evidence), ev) {
			return true
		}
	}
	return false
}

// RecordRewriteCallIfNew records a rewrite call unless an earlier no-change answer
// already rejected the exact same flaws without new evidence.
func RecordRewriteCallIfNew(ctx context.Context, tx *store.Tx, in item.RewriteCallInput) (item.RewriteCall, bool, error) {
	calls, err := item.RewriteCalls(tx.Reader(), in.ItemID)
	if err != nil {
		return item.RewriteCall{}, false, err
	}
	var noChanges []item.RewriteCall
	for _, c := range calls {
		if c.Status == item.RewriteStatusNoChange {
			noChanges = append(noChanges, c)
		}
	}
	if ShouldSuppressRepeatCall(noChanges, in.Flaws, in.Evidence) {
		return item.RewriteCall{}, true, nil
	}
	c, err := item.RecordRewriteCall(ctx, tx, in)
	return c, false, err
}

// ParseDesignAnswer parses the design seat's output into one of the four answers of §7.3.
func ParseDesignAnswer(amendRaw, splitRaw []byte, log string) Answer {
	if len(amendRaw) > 0 {
		return Answer{Kind: SettleAmended, Raw: amendRaw}
	}
	if len(splitRaw) > 0 {
		return Answer{Kind: SettleSplit, Raw: splitRaw}
	}
	if found, reason := parseNoAmendmentReport(log); found {
		if strings.TrimSpace(reason) == "" {
			return Answer{Kind: SettleMalformed, ErrorReason: "NO-AMENDMENT requires a non-empty reason"}
		}
		return Answer{Kind: SettleNoChange, NoChangeReason: strings.TrimSpace(reason)}
	}
	if found, detail := parseOwnerEscalation(log); found {
		return Answer{Kind: SettleOwner, OwnerObstacle: detail}
	}
	if fenced, ok := extractFencedJSON(log); ok {
		var probe map[string]json.RawMessage
		if json.Unmarshal(fenced, &probe) == nil {
			if _, hasParts := probe["parts"]; hasParts {
				return Answer{Kind: SettleSplit, Raw: fenced}
			}
			if _, hasReasons := probe["reasons"]; hasReasons {
				return Answer{Kind: SettleAmended, Raw: fenced}
			}
		}
	}
	return Answer{Kind: SettleUnanswered, ErrorReason: "design run ended without amendment-statement.json, split-statement.json, NO-AMENDMENT, or OBSTACLE: owner"}
}

func stripMarkdownEmphasis(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "**")
	s = strings.TrimSuffix(s, "**")
	return strings.TrimSpace(s)
}

const (
	noAmendmentGuidanceLines = 20
	noAmendmentGuidanceBytes = 4000
)

// parseNoAmendmentReport returns the marker's bounded report block. Design reports commonly put
// the substantive answer in one or more paragraphs before the terminal answer line, and sometimes
// add a short paragraph after it; retaining those paragraphs prevents a no-change answer from
// becoming a one-line, context-free signal that the next build repeats.
func parseNoAmendmentReport(log string) (bool, string) {
	lines := strings.Split(strings.ReplaceAll(log, "\r\n", "\n"), "\n")
	for i, line := range lines {
		value, ok, section := noAmendmentMarker(line)
		if !ok {
			continue
		}

		before := boundedNoAmendmentLines(lines, i, -1)
		after := boundedNoAmendmentLines(lines, i, 1)
		if !section {
			// Keep the terminal marker's inline reason exactly as before for the common case.
			value = strings.TrimSpace(value)
		}
		return true, strings.TrimSpace(boundedNoAmendmentText(before, value, after))
	}
	return false, ""
}

func noAmendmentMarker(line string) (value string, found, section bool) {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "#") {
		trimmed = strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
	} else if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
		trimmed = strings.TrimSpace(trimmed[2:])
	}
	trimmed = stripMarkdownEmphasis(trimmed)
	const boldPrefix = "**NO-AMENDMENT:**"
	if len(trimmed) >= len(boldPrefix) && strings.EqualFold(trimmed[:len(boldPrefix)], boldPrefix) {
		trimmed = "NO-AMENDMENT:" + trimmed[len(boldPrefix):]
	}
	if len(trimmed) >= len("NO-AMENDMENT:") && strings.EqualFold(trimmed[:len("NO-AMENDMENT:")], "NO-AMENDMENT:") {
		return strings.TrimSpace(trimmed[len("NO-AMENDMENT:"):]), true, false
	}
	if strings.EqualFold(trimmed, "NO-AMENDMENT") {
		return "", true, true
	}
	return "", false, false
}

func boundedNoAmendmentLines(lines []string, marker, direction int) []string {
	var out []string
	for i := marker + direction; i >= 0 && i < len(lines) && len(out) < noAmendmentGuidanceLines; i += direction {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			// Blank lines separate paragraphs of one report; they do not end the block.
			continue
		}
		if noAmendmentReportBoundary(line) {
			break
		}
		out = append(out, line)
	}
	if direction < 0 {
		for left, right := 0, len(out)-1; left < right; left, right = left+1, right-1 {
			out[left], out[right] = out[right], out[left]
		}
	}
	return out
}

func noAmendmentReportBoundary(line string) bool {
	trimmed := stripMarkdownEmphasis(line)
	if strings.EqualFold(strings.TrimSuffix(trimmed, "."), "done") ||
		strings.EqualFold(strings.TrimSuffix(trimmed, "."), "completed") {
		return true
	}
	if trimmed == "---" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "```") {
		return true
	}
	for _, prefix := range []string{"RESULT:", "NEXT-ACTOR:", "OBSTACLE:", "QUESTION:", "NO-AMENDMENT:", "NO-AMENDMENT"} {
		if len(trimmed) >= len(prefix) && strings.EqualFold(trimmed[:len(prefix)], prefix) {
			return true
		}
	}
	return false
}

// boundedNoAmendmentText joins the report block around the terminal answer. When the block
// exceeds the byte bound, the oldest lines before the answer are dropped first so the answer
// line and the lines after it survive; only a single oversized tail is cut from its end.
func boundedNoAmendmentText(before []string, value string, after []string) string {
	var tail []string
	if value != "" {
		tail = append(tail, value)
	}
	if len(after) > 0 {
		tail = append(tail, strings.Join(after, "\n"))
	}
	parts := append(append([]string{}, before...), tail...)
	dropped := 0
	for dropped < len(before) && len(strings.Join(parts[dropped:], "\n")) > noAmendmentGuidanceBytes {
		dropped++
	}
	text := strings.Join(parts[dropped:], "\n")
	if len(text) <= noAmendmentGuidanceBytes {
		return text
	}
	limit := noAmendmentGuidanceBytes
	for limit > 0 && !utf8.ValidString(text[:limit]) {
		limit--
	}
	return strings.TrimSpace(text[:limit])
}

func parseOwnerEscalation(log string) (bool, string) {
	var isOwner bool
	var question string
	for _, line := range strings.Split(log, "\n") {
		trimmed := stripMarkdownEmphasis(line)
		if val, ok := cutFoldPrefix(trimmed, "OBSTACLE:"); ok && strings.EqualFold(strings.TrimSpace(val), "owner") {
			isOwner = true
		} else if val, ok := cutFoldPrefix(trimmed, "NEXT-ACTOR:"); ok && strings.EqualFold(strings.TrimSpace(val), "owner") {
			isOwner = true
		} else if val, ok := cutFoldPrefix(trimmed, "QUESTION:"); ok && question == "" {
			question = strings.TrimSpace(val)
		}
	}
	return isOwner, question
}

func cutFoldPrefix(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return "", false
}

func extractFencedJSON(log string) ([]byte, bool) {
	start := strings.Index(log, "```json")
	if start < 0 {
		return nil, false
	}
	rest := log[start+len("```json"):]
	end := strings.Index(rest, "```")
	if end < 0 {
		return nil, false
	}
	return []byte(strings.TrimSpace(rest[:end])), true
}

// RecordCallRejection appends a rejection event for callID so the next design run sees it.
func RecordCallRejection(ctx context.Context, tx *store.Tx, itemID, callID, designRunID, reason string, at time.Time) error {
	payload, err := json.Marshal(struct {
		CallID      string `json:"call_id"`
		DesignRunID string `json:"design_run_id"`
		Reason      string `json:"reason"`
	}{CallID: callID, DesignRunID: designRunID, Reason: reason})
	if err != nil {
		return err
	}
	_, err = tx.Append(event.Event{
		Kind:       RewriteCallRejectedKind,
		ObjectType: "item",
		ObjectID:   &itemID,
		Payload:    payload,
		At:         at.UTC(),
	})
	return err
}

// MarkCallSplit settles a pending rewrite call as "split" in the same transaction as FileSplit.
func MarkCallSplit(ctx context.Context, tx *store.Tx, callID, designRunID string, at time.Time) error {
	at = at.UTC()
	var itemID, caller, flawsJSON, evidence, created string
	err := tx.QueryRow(`SELECT item_id, caller, flaws_json, evidence, created_at FROM request_rewrite_calls WHERE call_id=?`, callID).
		Scan(&itemID, &caller, &flawsJSON, &evidence, &created)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE request_rewrite_calls SET status=?, design_run_id=?, answered_at=? WHERE call_id=?`,
		item.RewriteStatusSplit, designRunID, at.Format(time.RFC3339Nano), callID); err != nil {
		return err
	}
	var flaws []string
	_ = json.Unmarshal([]byte(flawsJSON), &flaws)
	createdAt, _ := time.Parse(time.RFC3339Nano, created)
	c := item.RewriteCall{
		CallID: callID, ItemID: itemID, Caller: caller, Flaws: flaws, Evidence: evidence,
		Status: item.RewriteStatusSplit, DesignRunID: designRunID, CreatedAt: createdAt, AnsweredAt: &at,
	}
	body, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = tx.Append(event.Event{Kind: item.RewriteAnswerKind, ObjectType: "item", ObjectID: &itemID, Payload: body, At: at})
	return err
}

// MarkCallOwnerStatus settles a pending rewrite call as "owner" without recording a
// conflict row (used when the design run committed a draft design doc whose Vantage OQ
// conflict is recorded by early-cut settlement).
func MarkCallOwnerStatus(ctx context.Context, tx *store.Tx, call item.RewriteCall, designRunID string, at time.Time) error {
	at = at.UTC()
	if _, err := tx.Exec(`UPDATE request_rewrite_calls SET status=?, design_run_id=?, answered_at=? WHERE call_id=?`,
		item.RewriteStatusOwner, designRunID, at.Format(time.RFC3339Nano), call.CallID); err != nil {
		return err
	}
	c := call
	c.Status = item.RewriteStatusOwner
	c.DesignRunID = designRunID
	c.AnsweredAt = &at
	body, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = tx.Append(event.Event{Kind: item.RewriteAnswerKind, ObjectType: "item", ObjectID: &call.ItemID, Payload: body, At: at})
	return err
}

// MarkCallOwner settles a pending rewrite call as "owner" and re-routes the report to
// the design seat so a genuine owner choice becomes a contextualized open question.
func MarkCallOwner(ctx context.Context, tx *store.Tx, call item.RewriteCall, designRunID, question string, at time.Time) error {
	at = at.UTC()
	if err := MarkCallOwnerStatus(ctx, tx, call, designRunID, at); err != nil {
		return err
	}
	text := fmt.Sprintf("Amendment call %s (%s) escalated to owner by design run %s.", call.CallID, strings.Join(call.Flaws, ", "), designRunID)
	if strings.TrimSpace(question) != "" {
		text += " Question: " + strings.TrimSpace(question)
	}
	text += " The design seat must resolve this from standing rulings, or amend the owning design with a contextualized Vantage OQ-* and context for every genuine owner-only choice."
	return item.RecordConflict(tx, item.Conflict{
		ConflictID:      "rewrite-call-" + call.CallID,
		ItemID:          call.ItemID,
		RunID:           designRunID,
		Text:            text,
		Status:          "raised",
		WaitingOn:       "design",
		Mover:           "",
		DesignRunID:     designRunID,
		BlockedCriteria: []string{},
	}, at)
}

func init() {
	if err := event.Register(RewriteCallRejectedKind, "tillr-drain"); err != nil {
		panic(err)
	}
}
