package item

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// EditedKind is the event appended when an open item is edited in place (OQ-RA2, §6.6).
const EditedKind = "item.edited"

// EditCriterion captures one criterion's identity and text in an edit snapshot.
type EditCriterion struct {
	CriterionID string `json:"criterion_id"`
	Text        string `json:"text"`
	ClaimClass  string `json:"claim_class,omitempty"`
}

// EditSnapshot captures the editable fields of an item before or after an in-place edit.
type EditSnapshot struct {
	RequestWords     string          `json:"request_words,omitempty"`
	Title            string          `json:"title"`
	Task             string          `json:"task,omitempty"`
	Criteria         []EditCriterion `json:"criteria"`
	Seat             string          `json:"seat,omitempty"`
	AllowedPaths     []string        `json:"allowed_paths,omitempty"`
	SharedPaths      []string        `json:"shared_paths,omitempty"`
	Workflow         string          `json:"workflow,omitempty"`
	Express          bool            `json:"express"`
	TimeoutMS        int64           `json:"timeout_ms,omitempty"`
	RoadmapMilestone string          `json:"roadmap_milestone,omitempty"`
}

// EditHistoryEntry is one immutable row in item_edit_history.
type EditHistoryEntry struct {
	EditID         string       `json:"edit_id"`
	ItemID         string       `json:"item_id"`
	Revision       int          `json:"revision"`
	EditedBy       string       `json:"edited_by"`
	Reason         string       `json:"reason,omitempty"`
	EditedAt       time.Time    `json:"edited_at"`
	WordingChanged bool         `json:"wording_changed"`
	Before         EditSnapshot `json:"before"`
	After          EditSnapshot `json:"after"`
}

// EditItemInput specifies an audited in-place edit on one open item.
type EditItemInput struct {
	ItemID           string            `json:"item_id"`
	By               string            `json:"by"`
	Reason           string            `json:"reason,omitempty"`
	At               time.Time         `json:"-"`
	AtStr            string            `json:"at,omitempty"`
	RequestWords     *string           `json:"request_words,omitempty"`
	Title            *string           `json:"title,omitempty"`
	Task             *string           `json:"task,omitempty"`
	Criteria         *[]string         `json:"criteria,omitempty"`
	CriterionUpdates map[string]string `json:"criterion_updates,omitempty"`
	Seat             *string           `json:"seat,omitempty"`
	AllowedPaths     *[]string         `json:"allowed_paths,omitempty"`
	SharedPaths      *[]string         `json:"shared_paths,omitempty"`
	Workflow         *string           `json:"workflow,omitempty"`
	Express          *bool             `json:"express,omitempty"`
	// TimeoutMS sets the item's own wall timeout; 0 clears it.
	TimeoutMS        *int64   `json:"timeout_ms,omitempty"`
	RoadmapMilestone *string  `json:"roadmap_milestone,omitempty"`
	DenyList         DenyList `json:"-"`
}

// EditItemResult is the outcome of one in-place edit.
type EditItemResult struct {
	EditID         string       `json:"edit_id,omitempty"`
	ItemID         string       `json:"item_id"`
	Revision       int          `json:"revision"`
	WordingChanged bool         `json:"wording_changed"`
	Edited         bool         `json:"edited"`
	EditedBy       string       `json:"edited_by"`
	Reason         string       `json:"reason,omitempty"`
	EditedAt       time.Time    `json:"edited_at"`
	Before         EditSnapshot `json:"before"`
	After          EditSnapshot `json:"after"`
}

func init() {
	if err := event.Register(EditedKind, Utility); err != nil {
		panic(err)
	}
}

// ensureRequestWordsNonUnique migrates legacy request_words tables that still carry a
// global UNIQUE constraint on words_hash, replacing it with a non-unique index on words_hash.
func ensureRequestWordsNonUnique(ctx context.Context, tx *store.Tx) error {
	r := tx.Reader()
	ok, err := tableExists(r, "request_words")
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	hasUniqueWordsHash, err := requestWordsHasUniqueHash(r)
	if err != nil {
		return err
	}
	if hasUniqueWordsHash {
		cols, err := tableColumns(r, "request_words")
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE request_words_migrated (
  item_id TEXT PRIMARY KEY REFERENCES items(item_id),
  words_hash TEXT NOT NULL,
  words BLOB NOT NULL,
  input_hash TEXT NOT NULL,
  filed_by TEXT NOT NULL DEFAULT '',
  dedup_key TEXT NOT NULL DEFAULT '',
  mechanic_run_id TEXT NOT NULL DEFAULT '',
  seat_explicit INTEGER NOT NULL DEFAULT 0
)`); err != nil {
			return Internalf("creating migrated request_words: %v", err)
		}
		colList := strings.Join(cols, ", ")
		if _, err := tx.Exec(fmt.Sprintf(`INSERT INTO request_words_migrated (%s) SELECT %s FROM request_words`, colList, colList)); err != nil {
			return Internalf("copying request_words rows: %v", err)
		}
		if _, err := tx.Exec(`DROP TABLE request_words`); err != nil {
			return Internalf("dropping legacy request_words: %v", err)
		}
		if _, err := tx.Exec(`ALTER TABLE request_words_migrated RENAME TO request_words`); err != nil {
			return Internalf("renaming migrated request_words: %v", err)
		}
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS request_words_hash ON request_words(words_hash)`); err != nil {
		return Internalf("indexing request_words.words_hash: %v", err)
	}
	return nil
}

func requestWordsHasUniqueHash(r *store.Reader) (bool, error) {
	rows, err := r.Query(`SELECT name, "unique" FROM pragma_index_list('request_words')`)
	if err != nil {
		return false, Internalf("probing request_words indexes: %v", err)
	}
	var uniqueIndexes []string
	for rows.Next() {
		var name string
		var uniq int
		if err := rows.Scan(&name, &uniq); err != nil {
			rows.Close()
			return false, Internalf("scanning request_words index: %v", err)
		}
		if uniq != 0 {
			uniqueIndexes = append(uniqueIndexes, name)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, Internalf("iterating request_words indexes: %v", err)
	}
	rows.Close()

	for _, idxName := range uniqueIndexes {
		infoRows, err := r.Query(`SELECT name FROM pragma_index_info(?)`, idxName)
		if err != nil {
			return false, Internalf("probing request_words index %s: %v", idxName, err)
		}
		var idxCols []string
		for infoRows.Next() {
			var col string
			if err := infoRows.Scan(&col); err != nil {
				infoRows.Close()
				return false, Internalf("scanning request_words index %s: %v", idxName, err)
			}
			idxCols = append(idxCols, col)
		}
		infoRows.Close()
		if len(idxCols) == 1 && idxCols[0] == "words_hash" {
			return true, nil
		}
	}
	return false, nil
}

func tableColumns(r *store.Reader, table string) ([]string, error) {
	rows, err := r.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid ASC`, table)
	if err != nil {
		return nil, Internalf("reading %s columns: %v", table, err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, Internalf("scanning %s column: %v", table, err)
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

func validateEditActor(itemID, by string) (string, error) {
	actor := strings.TrimSpace(by)
	if actor == "" {
		return "", Rejectionf("edit-actor-required", itemID, "an in-place edit requires --by naming an authorized actor")
	}
	lower := strings.ToLower(actor)
	if lower == "worker" || lower == "verifier" || lower == "judge" ||
		strings.HasPrefix(lower, "worker:") || strings.HasPrefix(lower, "verifier:") || strings.HasPrefix(lower, "judge:") {
		return "", Rejectionf("edit-unauthorized-actor", itemID, "actor %q cannot edit an item in place", actor)
	}
	return actor, nil
}

func criterionNumber(cid string) (int, bool) {
	if !strings.HasPrefix(cid, "c") {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(cid, "c"))
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func isStandardCriterion(hasRequestWords bool, d definition.Definition, kind string, c criterion) bool {
	if hasRequestWords {
		n, ok := criterionNumber(c.CriterionID)
		return ok && n >= 1 && n <= len(requestCriteria)
	}
	for _, dc := range d.DefaultCriteriaFor(kind) {
		if dc.Text == c.Text {
			return true
		}
	}
	return slices.Contains(requestCriteria, c.Text)
}

func editSnapshotsEqual(a, b EditSnapshot) bool {
	if a.RequestWords != b.RequestWords ||
		a.Title != b.Title ||
		a.Task != b.Task ||
		a.Seat != b.Seat ||
		a.Workflow != b.Workflow ||
		a.Express != b.Express ||
		a.TimeoutMS != b.TimeoutMS ||
		a.RoadmapMilestone != b.RoadmapMilestone ||
		!slices.Equal(a.AllowedPaths, b.AllowedPaths) ||
		!slices.Equal(a.SharedPaths, b.SharedPaths) ||
		len(a.Criteria) != len(b.Criteria) {
		return false
	}
	for i := range a.Criteria {
		if a.Criteria[i] != b.Criteria[i] {
			return false
		}
	}
	return true
}

func criteriaChanged(a, b []EditCriterion) bool {
	if len(a) != len(b) {
		return true
	}
	for i := range a {
		if a[i] != b[i] {
			return true
		}
	}
	return false
}

// EditItem updates an open (non-terminal) item in place with full append-only audit history.
func EditItem(ctx context.Context, tx *store.Tx, in EditItemInput) (record.Envelope, error) {
	res, err := editItemTx(ctx, tx, in)
	if err != nil {
		return record.Envelope{}, err
	}
	id := res.EditID
	if id == "" {
		id = "edit-noop-" + res.ItemID
	}
	return envelopeOf(EditedKind, id, res.EditedAt, res)
}

// EditItemsBatch applies multiple audited in-place edits atomically within one transaction.
func EditItemsBatch(ctx context.Context, tx *store.Tx, inputs []EditItemInput) (record.Envelope, error) {
	if len(inputs) == 0 {
		return record.Envelope{}, Rejectionf("edit-empty", "", "batch edit requires at least one edit")
	}
	results := make([]EditItemResult, 0, len(inputs))
	var at time.Time
	for _, in := range inputs {
		res, err := editItemTx(ctx, tx, in)
		if err != nil {
			return record.Envelope{}, err
		}
		if at.IsZero() {
			at = res.EditedAt
		}
		results = append(results, res)
	}
	payload := struct {
		Count int              `json:"count"`
		Edits []EditItemResult `json:"edits"`
	}{
		Count: len(results),
		Edits: results,
	}
	return envelopeOf(EditedKind, "edit-batch", at, payload)
}

func editItemTx(ctx context.Context, tx *store.Tx, in EditItemInput) (EditItemResult, error) {
	itemID := strings.TrimSpace(in.ItemID)
	if itemID == "" {
		return EditItemResult{}, Rejectionf("not-found", "", "item_id is required")
	}
	actor, err := validateEditActor(itemID, in.By)
	if err != nil {
		return EditItemResult{}, err
	}
	if in.RequestWords == nil && in.Title == nil && in.Task == nil &&
		in.Criteria == nil && len(in.CriterionUpdates) == 0 &&
		in.Seat == nil && in.AllowedPaths == nil && in.SharedPaths == nil && in.Workflow == nil && in.Express == nil && in.TimeoutMS == nil && in.RoadmapMilestone == nil {
		return EditItemResult{}, Rejectionf("edit-empty", itemID, "edit requires at least one field to update")
	}
	at := in.At
	if at.IsZero() && strings.TrimSpace(in.AtStr) != "" {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(in.AtStr))
		if err != nil {
			return EditItemResult{}, Usagef("at %q is not an RFC 3339 timestamp: %v", in.AtStr, err)
		}
		at = parsed
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}

	if err := ensureRequestWordsNonUnique(ctx, tx); err != nil {
		return EditItemResult{}, err
	}

	r := tx.Reader()
	var (
		title, task, state, kind, rawAllowedPaths, rawSharedPaths, seat, workflow, roadmapMilestone string
		expressInt, exclusiveInt, currentRev                                                        int
		dueAtNull, recurNull                                                                        sql.NullInt64
	)
	err = r.QueryRow(
		`SELECT title, COALESCE(task, ''), state, COALESCE(kind, ''), COALESCE(allowed_paths, ''), COALESCE(shared_paths, ''), COALESCE(seat, ''), COALESCE(workflow, ''), express, exclusive, due_at, recur_interval_ms, COALESCE(edit_revision, 0), COALESCE(roadmap_milestone, '')
		 FROM items WHERE item_id = ?`, itemID,
	).Scan(&title, &task, &state, &kind, &rawAllowedPaths, &rawSharedPaths, &seat, &workflow, &expressInt, &exclusiveInt, &dueAtNull, &recurNull, &currentRev, &roadmapMilestone)
	if errors.Is(err, sql.ErrNoRows) {
		return EditItemResult{}, Rejectionf("not-found", itemID, "no item %q in this store", itemID)
	}
	if err != nil {
		return EditItemResult{}, Internalf("reading item %s: %v", itemID, err)
	}

	timeoutMS, err := readTimeoutMS(r, itemID)
	if err != nil {
		return EditItemResult{}, err
	}
	d, err := itemDefinition(r)
	if err != nil {
		return EditItemResult{}, err
	}
	if !isOpenState(d, state) {
		return EditItemResult{}, Rejectionf("edit-terminal", itemID, "item %q is in terminal state %q and cannot be edited in place", itemID, state)
	}

	beforeAllowedPaths, err := decodeAllowedPaths(rawAllowedPaths)
	if err != nil {
		return EditItemResult{}, err
	}
	beforeSharedPaths, err := decodeSharedPaths(rawSharedPaths)
	if err != nil {
		return EditItemResult{}, err
	}

	var (
		hasRequestWords bool
		rwWords         []byte
		rwFiledBy       string
		rwDedupKey      string
		rwSeatExplicit  int
	)
	err = r.QueryRow(`SELECT words, filed_by, dedup_key, seat_explicit FROM request_words WHERE item_id = ?`, itemID).
		Scan(&rwWords, &rwFiledBy, &rwDedupKey, &rwSeatExplicit)
	if err == nil {
		hasRequestWords = true
	} else if !errors.Is(err, sql.ErrNoRows) {
		return EditItemResult{}, Internalf("reading request_words for %s: %v", itemID, err)
	}
	if in.RequestWords != nil && !hasRequestWords {
		if route := syncDesignCriterionRoute(r, itemID); route != "" {
			return EditItemResult{}, Rejectionf("not-a-request", itemID, "item %q is not a filed request and has no request_words: a sync-design item's criterion is changed with %s", itemID, route)
		}
		return EditItemResult{}, Rejectionf("not-a-request", itemID, "item %q is not a filed request and has no request_words", itemID)
	}

	storedCriteria, err := readCriteria(r, itemID)
	if err != nil {
		return EditItemResult{}, err
	}
	beforeCriteria := make([]EditCriterion, len(storedCriteria))
	for i, c := range storedCriteria {
		beforeCriteria[i] = EditCriterion{
			CriterionID: c.CriterionID,
			Text:        c.Text,
			ClaimClass:  c.ClaimClass,
		}
	}

	before := EditSnapshot{
		RequestWords:     string(rwWords),
		Title:            title,
		Task:             task,
		Criteria:         beforeCriteria,
		Seat:             seat,
		AllowedPaths:     append([]string(nil), beforeAllowedPaths...),
		SharedPaths:      append([]string(nil), beforeSharedPaths...),
		Workflow:         workflow,
		Express:          expressInt != 0,
		TimeoutMS:        timeoutMS,
		RoadmapMilestone: roadmapMilestone,
	}
	after := EditSnapshot{
		RequestWords:     before.RequestWords,
		Title:            before.Title,
		Task:             before.Task,
		Criteria:         slices.Clone(before.Criteria),
		Seat:             before.Seat,
		AllowedPaths:     append([]string(nil), before.AllowedPaths...),
		SharedPaths:      append([]string(nil), before.SharedPaths...),
		Workflow:         before.Workflow,
		Express:          before.Express,
		TimeoutMS:        before.TimeoutMS,
		RoadmapMilestone: before.RoadmapMilestone,
	}

	if in.RoadmapMilestone != nil {
		after.RoadmapMilestone = strings.TrimSpace(*in.RoadmapMilestone)
	}
	if in.RequestWords != nil {
		if _, err := IdeaHash([]byte(*in.RequestWords)); err != nil {
			return EditItemResult{}, err
		}
		after.RequestWords = *in.RequestWords
	}
	if in.Title != nil {
		t := strings.TrimSpace(*in.Title)
		if t == "" || strings.ContainsAny(t, "\r\n") {
			return EditItemResult{}, Rejectionf("title-required", itemID, "an item needs a one-line title")
		}
		if strings.Contains(t, "{{") {
			return EditItemResult{}, Rejectionf("title-braces", itemID, "the title carries a literal `{{`, which the brief template reads as a placeholder")
		}
		after.Title = t
	}
	if in.Task != nil {
		after.Task = *in.Task
	}
	if in.Seat != nil {
		s := strings.TrimSpace(*in.Seat)
		if s != "" && !ValidSeatName(s) {
			return EditItemResult{}, Usagef(invalidSeatName, s)
		}
		after.Seat = s
	}
	if in.Workflow != nil {
		w := strings.TrimSpace(*in.Workflow)
		if w != "" && !WorkflowRefValid(w) {
			return EditItemResult{}, Rejectionf("workflow-reference", itemID, "%q is not a workflow reference of the form <name>@v<N>", w)
		}
		after.Workflow = w
	}
	if in.Express != nil {
		after.Express = *in.Express
	}
	if in.TimeoutMS != nil {
		if err := checkTimeoutMS(itemID, *in.TimeoutMS); err != nil {
			return EditItemResult{}, err
		}
		after.TimeoutMS = *in.TimeoutMS
	}
	if in.AllowedPaths != nil {
		if err := checkAllowedPaths(itemID, *in.AllowedPaths); err != nil {
			return EditItemResult{}, err
		}
		if err := in.DenyList.CheckPaths(itemID, addedAllowedPaths(before.AllowedPaths, *in.AllowedPaths)); err != nil {
			return EditItemResult{}, err
		}
		after.AllowedPaths = append([]string(nil), (*in.AllowedPaths)...)
	}
	if in.SharedPaths != nil {
		if err := checkSharedPaths(itemID, *in.SharedPaths, in.DenyList); err != nil {
			return EditItemResult{}, err
		}
		after.SharedPaths = append([]string(nil), (*in.SharedPaths)...)
	}

	if len(in.CriterionUpdates) > 0 {
		byID := make(map[string]int, len(after.Criteria))
		for i, c := range after.Criteria {
			byID[c.CriterionID] = i
		}
		for cid, rawText := range in.CriterionUpdates {
			idx, ok := byID[cid]
			if !ok {
				return EditItemResult{}, Rejectionf("criterion-unknown", itemID, "unknown criterion %q", cid)
			}
			if isStandardCriterion(hasRequestWords, d, kind, storedCriteria[idx]) {
				return EditItemResult{}, Rejectionf("criterion-standard", itemID, "criterion %s is a standard criterion and cannot be changed", cid)
			}
			text := strings.TrimSpace(rawText)
			if text == "" {
				return EditItemResult{}, Rejectionf("criterion-empty", itemID, "criterion %s must not be empty", cid)
			}
			if strings.Contains(text, "{{") {
				return EditItemResult{}, Rejectionf("criterion-braces", itemID, "criterion %s carries a literal `{{`, which the brief template reads as a placeholder", cid)
			}
			after.Criteria[idx].Text = text
		}
	}

	if in.Criteria != nil {
		cleanedCriteria := make([]string, 0, len(*in.Criteria))
		for _, rawText := range *in.Criteria {
			text := strings.TrimSpace(rawText)
			if text == "" {
				return EditItemResult{}, Rejectionf("criterion-empty", itemID, "a --criterion must not be empty")
			}
			if strings.Contains(text, "{{") {
				return EditItemResult{}, Rejectionf("criterion-braces", itemID, "a --criterion carries a literal `{{`, which the brief template reads as a placeholder")
			}
			cleanedCriteria = append(cleanedCriteria, text)
		}
		var standard []EditCriterion
		maxNum := 0
		for i, c := range storedCriteria {
			if isStandardCriterion(hasRequestWords, d, kind, c) {
				standard = append(standard, after.Criteria[i])
				if n, ok := criterionNumber(c.CriterionID); ok && n > maxNum {
					maxNum = n
				}
			}
		}
		if hasRequestWords && len(standard)+len(cleanedCriteria) > MaxRequestCriteria {
			return EditItemResult{}, Rejectionf("too-many-criteria", itemID, "a request carries at most %d total criteria (got %d)", MaxRequestCriteria, len(standard)+len(cleanedCriteria))
		}
		nextCriteria := make([]EditCriterion, 0, len(standard)+len(cleanedCriteria))
		nextCriteria = append(nextCriteria, standard...)
		nextIdx := maxNum + 1
		if hasRequestWords && nextIdx <= len(requestCriteria) {
			nextIdx = len(requestCriteria) + 1
		}
		for _, text := range cleanedCriteria {
			nextCriteria = append(nextCriteria, EditCriterion{
				CriterionID: fmt.Sprintf("c%d", nextIdx),
				Text:        text,
				ClaimClass:  ClaimVerification,
			})
			nextIdx++
		}
		after.Criteria = nextCriteria
	}

	reason := strings.TrimSpace(in.Reason)
	if editSnapshotsEqual(before, after) {
		if in.Seat != nil {
			// An explicit --seat records the operator's override even when it names the seat already stored,
			// so a later sync-plan reconciliation keeps it.
			if _, err := tx.Exec(`UPDATE items SET seat_override = 1 WHERE item_id = ?`, itemID); err != nil {
				return EditItemResult{}, Internalf("recording seat override of %s: %v", itemID, err)
			}
		}
		return EditItemResult{
			ItemID:         itemID,
			Revision:       currentRev,
			WordingChanged: false,
			Edited:         false,
			EditedBy:       actor,
			Reason:         reason,
			EditedAt:       at,
			Before:         before,
			After:          after,
		}, nil
	}

	wordingChanged := before.RequestWords != after.RequestWords ||
		before.Task != after.Task ||
		criteriaChanged(before.Criteria, after.Criteria)

	newRev := currentRev
	if wordingChanged {
		newRev++
	}

	encodedAllowedPaths, err := encodeAllowedPaths(after.AllowedPaths)
	if err != nil {
		return EditItemResult{}, err
	}
	encodedSharedPaths, err := encodeSharedPaths(after.SharedPaths)
	if err != nil {
		return EditItemResult{}, err
	}
	expressVal := 0
	if after.Express {
		expressVal = 1
	}

	if _, err := tx.Exec(
		`UPDATE items SET title = ?, task = ?, allowed_paths = ?, shared_paths = ?, seat = ?, seat_override = CASE WHEN ? THEN 1 ELSE seat_override END, workflow = ?, express = ?, timeout_ms = ?, roadmap_milestone = ?, edit_revision = ?, updated_at = ? WHERE item_id = ?`,
		after.Title, after.Task, encodedAllowedPaths, encodedSharedPaths, after.Seat, in.Seat != nil, after.Workflow, expressVal, after.TimeoutMS, after.RoadmapMilestone, newRev, at.UnixMilli(), itemID,
	); err != nil {
		return EditItemResult{}, Internalf("updating item %s: %v", itemID, err)
	}
	if after.Workflow != before.Workflow {
		if err := ClearWorkflowSelection(tx, itemID); err != nil {
			return EditItemResult{}, err
		}
	}

	if criteriaChanged(before.Criteria, after.Criteria) {
		if _, err := tx.Exec(`DELETE FROM item_criteria WHERE item_id = ?`, itemID); err != nil {
			return EditItemResult{}, Internalf("replacing criteria for %s: %v", itemID, err)
		}
		for _, c := range after.Criteria {
			cc := c.ClaimClass
			if cc == "" {
				cc = ClaimVerification
			}
			if _, err := tx.Exec(
				`INSERT INTO item_criteria (item_id, criterion_id, text, state, claim_class, live_check) VALUES (?, ?, ?, '', ?, '')`,
				itemID, c.CriterionID, c.Text, cc,
			); err != nil {
				return EditItemResult{}, Internalf("inserting edited criterion %s.%s: %v", itemID, c.CriterionID, err)
			}
		}
	} else if wordingChanged {
		if _, err := tx.Exec(`UPDATE item_criteria SET state = '' WHERE item_id = ?`, itemID); err != nil {
			return EditItemResult{}, Internalf("resetting criterion states for %s: %v", itemID, err)
		}
	}

	if hasRequestWords {
		newWordsHash, err := IdeaHash([]byte(after.RequestWords))
		if err != nil {
			return EditItemResult{}, err
		}
		blockedBy, err := readBlockedByForInputHash(r, itemID)
		if err != nil {
			return EditItemResult{}, err
		}
		appliedChecklists, err := readAppliedChecklists(r, itemID)
		if err != nil {
			return EditItemResult{}, err
		}
		checklists := make([]Checklist, 0, len(appliedChecklists))
		for _, ac := range appliedChecklists {
			checklists = append(checklists, Checklist{Checklist: ac.Name, SHA256: ac.SHA256})
		}
		var filerCriteria []string
		for _, c := range after.Criteria {
			if !isStandardCriterion(true, d, kind, criterion{CriterionID: c.CriterionID, Text: c.Text}) {
				filerCriteria = append(filerCriteria, c.Text)
			}
		}
		var dueAtPtr, recurPtr *int64
		if dueAtNull.Valid {
			v := dueAtNull.Int64
			dueAtPtr = &v
		}
		if recurNull.Valid {
			v := recurNull.Int64
			recurPtr = &v
		}
		newInputHash := requestInputHash(RequestFiling{
			Words:           []byte(after.RequestWords),
			Title:           after.Title,
			Seat:            after.Seat,
			SeatExplicit:    rwSeatExplicit != 0,
			Workflow:        after.Workflow,
			Paths:           after.AllowedPaths,
			SharedPaths:     after.SharedPaths,
			Checklists:      checklists,
			Criteria:        filerCriteria,
			BlockedBy:       blockedBy,
			Express:         after.Express,
			Exclusive:       exclusiveInt != 0,
			DueAt:           dueAtPtr,
			RecurIntervalMs: recurPtr,
		})
		if _, err := tx.Exec(
			`UPDATE request_words SET words_hash = ?, words = ?, input_hash = ? WHERE item_id = ?`,
			newWordsHash, []byte(after.RequestWords), newInputHash, itemID,
		); err != nil {
			return EditItemResult{}, Internalf("updating request_words for %s: %v", itemID, err)
		}
	}

	var editCount int
	if err := r.QueryRow(`SELECT COUNT(*) FROM item_edit_history WHERE item_id = ?`, itemID).Scan(&editCount); err != nil {
		return EditItemResult{}, Internalf("counting edits for %s: %v", itemID, err)
	}
	editID := fmt.Sprintf("edit-%s-%d", itemID, editCount+1)
	beforeJSON, err := json.Marshal(before)
	if err != nil {
		return EditItemResult{}, Internalf("encoding before snapshot: %v", err)
	}
	afterJSON, err := json.Marshal(after)
	if err != nil {
		return EditItemResult{}, Internalf("encoding after snapshot: %v", err)
	}
	wordingInt := 0
	if wordingChanged {
		wordingInt = 1
	}
	if _, err := tx.Exec(
		`INSERT INTO item_edit_history (edit_id, item_id, revision, edited_by, reason, edited_at, before_json, after_json, wording_changed) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		editID, itemID, newRev, actor, reason, at.UTC().Format(time.RFC3339Nano), string(beforeJSON), string(afterJSON), wordingInt,
	); err != nil {
		return EditItemResult{}, Internalf("recording edit history for %s: %v", itemID, err)
	}

	res := EditItemResult{
		EditID:         editID,
		ItemID:         itemID,
		Revision:       newRev,
		WordingChanged: wordingChanged,
		Edited:         true,
		EditedBy:       actor,
		Reason:         reason,
		EditedAt:       at.UTC(),
		Before:         before,
		After:          after,
	}
	body, err := json.Marshal(res)
	if err != nil {
		return EditItemResult{}, Internalf("encoding %s event: %v", EditedKind, err)
	}
	if _, err := tx.Append(event.Event{Kind: EditedKind, ObjectType: "item", ObjectID: &itemID, Payload: body, At: at.UTC()}); err != nil {
		return EditItemResult{}, Internalf("appending %s event: %v", EditedKind, err)
	}
	return res, nil
}

func readBlockedByForInputHash(r *store.Reader, itemID string) ([]string, error) {
	rows, err := r.Query(`SELECT blocked_by FROM item_edges WHERE item_id = ? AND kind = ? ORDER BY blocked_by ASC`, itemID, EdgeKindBlockedBy)
	if err != nil {
		return nil, Internalf("reading blocked_by for %s: %v", itemID, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var dep string
		if err := rows.Scan(&dep); err != nil {
			return nil, Internalf("scanning blocked_by for %s: %v", itemID, err)
		}
		out = append(out, dep)
	}
	return out, rows.Err()
}

// CurrentEditRevision returns the item's current edit_revision, or 0 if unedited or
// on a store whose schema predates edit_revision.
func CurrentEditRevision(r *store.Reader, itemID string) (int, error) {
	var hasCol bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'edit_revision')`).Scan(&hasCol); err != nil {
		return 0, Internalf("probing items.edit_revision: %v", err)
	}
	if !hasCol {
		return 0, nil
	}
	var rev int
	err := r.QueryRow(`SELECT COALESCE(edit_revision, 0) FROM items WHERE item_id = ?`, itemID).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, Internalf("reading edit_revision of %s: %v", itemID, err)
	}
	return rev, nil
}

// checkEditRevisionBinding refuses a verdict judged under an older edit_revision.
func checkEditRevisionBinding(r *store.Reader, v verdictPayload) error {
	current, err := CurrentEditRevision(r, v.ItemID)
	if err != nil {
		return err
	}
	if v.EditRevision == current || (v.EditRevision == 0 && v.ActorKind != ActorAgent) {
		return nil
	}
	return Rejectionf("edit-stale", v.ItemID,
		"this verdict was judged under edit_revision %d, but the item's current edit_revision is %d: the item is judged again under the current revision",
		v.EditRevision, current)
}

// criterionEditedInPlace reports whether an in-place edit (tillr-item edit) has ever changed
// the item's criteria. Sync keeps such a criterion rather than regenerating it.
func criterionEditedInPlace(r *store.Reader, itemID string) (bool, error) {
	history, err := EditHistory(r, itemID)
	if err != nil {
		return false, err
	}
	for _, e := range history {
		if criteriaChanged(e.Before.Criteria, e.After.Criteria) {
			return true, nil
		}
	}
	return false, nil
}

// EditHistory returns all in-place edit history entries for an item, newest-first.
func EditHistory(r *store.Reader, itemID string) ([]EditHistoryEntry, error) {
	ok, err := tableExists(r, "item_edit_history")
	if err != nil || !ok {
		return nil, err
	}
	rows, err := r.Query(
		`SELECT edit_id, item_id, revision, edited_by, reason, edited_at, before_json, after_json, wording_changed
		 FROM item_edit_history WHERE item_id = ? ORDER BY edited_at DESC, rowid DESC`,
		itemID,
	)
	if err != nil {
		return nil, Internalf("reading edit history for %s: %v", itemID, err)
	}
	defer rows.Close()
	var out []EditHistoryEntry
	for rows.Next() {
		var (
			entry      EditHistoryEntry
			atStr      string
			beforeJSON string
			afterJSON  string
			wordingInt int
		)
		if err := rows.Scan(&entry.EditID, &entry.ItemID, &entry.Revision, &entry.EditedBy, &entry.Reason, &atStr, &beforeJSON, &afterJSON, &wordingInt); err != nil {
			return nil, Internalf("scanning edit history for %s: %v", itemID, err)
		}
		if t, err := time.Parse(time.RFC3339Nano, atStr); err == nil {
			entry.EditedAt = t
		}
		if err := json.Unmarshal([]byte(beforeJSON), &entry.Before); err != nil {
			return nil, Internalf("decoding before_json for %s: %v", entry.EditID, err)
		}
		if err := json.Unmarshal([]byte(afterJSON), &entry.After); err != nil {
			return nil, Internalf("decoding after_json for %s: %v", entry.EditID, err)
		}
		entry.WordingChanged = wordingInt != 0
		out = append(out, entry)
	}
	return out, rows.Err()
}

func addEditHistoryFields(r *store.Reader, id string, fields map[string]json.RawMessage) error {
	history, err := EditHistory(r, id)
	if err != nil {
		return err
	}
	if len(history) == 0 {
		return nil
	}
	raw, err := json.Marshal(history)
	if err != nil {
		return Internalf("encoding edit_history for %s: %v", id, err)
	}
	fields["edit_history"] = raw
	return nil
}
