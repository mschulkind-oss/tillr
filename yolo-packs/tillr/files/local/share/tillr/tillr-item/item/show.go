package item

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
	"github.com/mschulkind-oss/tillr/watchlinks"
)

// Show answers the stored item.record for one item, read from the rows rather than
// from the newest record in the log: the row is the item's current state, and the log
// is the history of how it got there.
//
// Where the item carries a design_doc reference, the record also carries that
// document's unanswered questions, read through Vantage's index at show time. No
// question state is stored. An unreadable index is unknown, never an empty answer.
func Show(r *store.Reader, id, root string) (record.Envelope, error) {
	return ShowWithQuestions(r, id, root, docquestions.NewTreeQuestions(root))
}

// ReadStored answers the item's current stored fields without reading the question
// index. A design_doc must still name a regular file, resolved against root.
// Staging and resume use this read so neither starts a program for discarded questions.
func ReadStored(r *store.Reader, id, root string) (record.Envelope, error) {
	return readStored(r, id, root, false)
}

// landedGraduation reports whether id is a landed graduation item. Graduating a design
// deletes its source document by design, so a missing source is expected for it.
func landedGraduation(id string, payload itemPayload) bool {
	return isGraduateItemID(id) && payload.State == "landed"
}

func readStored(r *store.Reader, id, root string, allowMissingDesignDoc bool) (record.Envelope, error) {
	payload, updatedAt, err := readStoredItem(r, id)
	if err != nil {
		return record.Envelope{}, err
	}
	if payload.IntakeSource == "" {
		resolved, err := ResolveIntakeSource(r, id)
		if err != nil {
			return record.Envelope{}, err
		}
		payload.IntakeSource = resolved
	}
	if payload.Category == "" {
		classifyPayload := payload
		if classifyPayload.FiledBy == "" {
			filer, err := RequestFiler(r, id)
			if err != nil {
				return record.Envelope{}, err
			}
			classifyPayload.FiledBy = filer
		}
		payload.Category = ClassifyCategory(classifyPayload)
	}
	if payload.State == "blocked" && (payload.WaitingOn == nil || payload.WaitingOn.Waiter == "") {
		payload.WaitingOn = &WaitingOn{Waiter: "waiter not recorded"}
	}
	if payload.DesignDoc != "" && !allowMissingDesignDoc {
		path := payload.DesignDoc
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		info, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) && landedGraduation(id, payload) {
			// A landed graduation deletes its source document on purpose: a missing source is expected.
		} else if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.Mode().IsRegular()) {
			return record.Envelope{}, Rejectionf("design-doc-missing", id,
				"item %q points at %s, which is not there", id, payload.DesignDoc)
		} else if err != nil {
			return record.Envelope{}, Internalf("reading the design document %s: %v", payload.DesignDoc, err)
		}
	}
	places, err := OrderPlaces(r)
	if err != nil {
		return record.Envelope{}, Internalf("reading item places: %v", err)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return record.Envelope{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return record.Envelope{}, err
	}
	delete(fields, "rank")
	if place := places[id]; place > 0 {
		fields["place"], err = json.Marshal(place)
		if err != nil {
			return record.Envelope{}, err
		}
	}
	if err := addRequestFields(r, id, fields); err != nil {
		return record.Envelope{}, err
	}
	if err := addChecklistFields(r, id, fields); err != nil {
		return record.Envelope{}, err
	}
	if err := addAmendmentFields(r, id, fields); err != nil {
		return record.Envelope{}, err
	}
	if err := addEditHistoryFields(r, id, fields); err != nil {
		return record.Envelope{}, err
	}
	if err := addFollowupFields(r, id, fields); err != nil {
		return record.Envelope{}, err
	}
	if err := addGraphRevisionRejectionFields(r, id, fields); err != nil {
		return record.Envelope{}, err
	}
	return envelopeOf(RecordKind, "item-"+id, updatedAt, fields)
}

// addRequestFields sets request_words and filed_by on an item's fields. A document-backed
// item has no request words, so both keys stay absent; filed_by resolves through RequestFiler.
func addRequestFields(r *store.Reader, id string, fields map[string]json.RawMessage) error {
	words, err := RequestWords(r, id)
	if err != nil {
		return err
	}
	if len(words) == 0 {
		return nil
	}
	raw, err := json.Marshal(strings.ToValidUTF8(string(words), "\uFFFD"))
	if err != nil {
		return err
	}
	fields["request_words"] = raw
	filer, err := RequestFiler(r, id)
	if err != nil {
		return err
	}
	if filer != "" {
		raw, err = json.Marshal(filer)
		if err != nil {
			return err
		}
		fields["filed_by"] = raw
	}
	return nil
}

func addChecklistFields(r *store.Reader, id string, fields map[string]json.RawMessage) error {
	applied, err := readAppliedChecklists(r, id)
	if err != nil {
		return err
	}
	if len(applied) == 0 {
		return nil
	}
	raw, err := json.Marshal(applied)
	if err != nil {
		return err
	}
	fields["checklists"] = raw
	return nil
}

// ShowWithQuestions shares the same question source as the loop and view. The CLI
// supplies a source with the caller's command override; Show uses the default.
func ShowWithQuestions(r *store.Reader, id, root string, source vantage.QuestionSource) (record.Envelope, error) {
	return showWithQuestions(r, id, root, source, false)
}

// ShowWithQuestionsAllowMissingDesignDoc answers the stored item.record even when
// payload.DesignDoc is absent on disk (for example after a landed graduation commit
// retired it).
func ShowWithQuestionsAllowMissingDesignDoc(r *store.Reader, id, root string, source vantage.QuestionSource) (record.Envelope, error) {
	return showWithQuestions(r, id, root, source, true)
}

func showWithQuestions(r *store.Reader, id, root string, source vantage.QuestionSource, allowMissingDesignDoc bool) (record.Envelope, error) {
	env, err := readStored(r, id, root, allowMissingDesignDoc)
	if err != nil {
		return record.Envelope{}, err
	}
	var payload itemPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return record.Envelope{}, Internalf("reading stored item %q: %v", id, err)
	}
	if payload.DesignDoc != "" {
		answer, err := source.Document(payload.DesignDoc)
		payload.QuestionsSource = payload.DesignDoc
		switch {
		case err != nil:
			payload.QuestionsStatus = "unknown"
			payload.QuestionsReason = err.Error()
		case !answer.Present:
			if allowMissingDesignDoc || landedGraduation(id, payload) {
				payload.QuestionsStatus = "unknown"
				payload.QuestionsReason = "design-doc-missing"
			} else {
				return record.Envelope{}, Rejectionf("design-doc-missing", id,
					"item %q points at %s, which is not there", id, payload.DesignDoc)
			}
		default:
			payload.QuestionsStatus = "known"
			payload.Questions = []Question{}
			for _, question := range answer.Questions {
				if question.State != vantage.QuestionAnswered {
					var blockedOn []Blocker
					for _, b := range question.BlockedOn {
						blockedOn = append(blockedOn, Blocker{
							Kind:     string(b.Kind),
							Target:   b.Target,
							Fragment: b.Fragment,
							Name:     b.Name,
							Display:  b.Display(),
						})
					}
					payload.Questions = append(payload.Questions, Question{
						QuestionID: question.ID,
						Text:       question.Title,
						State:      question.State,
						BlockedOn:  blockedOn,
					})
				}
			}
		}
	}
	// Question annotation must preserve the public shape ReadStored produced:
	// decoding it into itemPayload loses place and would reintroduce rank.
	var fields, annotated map[string]json.RawMessage
	if err := json.Unmarshal(env.Payload, &fields); err != nil {
		return record.Envelope{}, Internalf("reading stored item fields %q: %v", id, err)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return record.Envelope{}, err
	}
	if err := json.Unmarshal(raw, &annotated); err != nil {
		return record.Envelope{}, err
	}
	for _, key := range []string{"questions", "questions_source", "questions_status", "questions_reason"} {
		if value, ok := annotated[key]; ok {
			fields[key] = value
		}
	}
	// request_words and filed_by came from ReadStored's fields (filed_by through RequestFiler).
	_, dedupKey, err := readRequestProvenance(r, id)
	if err != nil {
		return record.Envelope{}, err
	}
	if dedupKey != "" {
		fields["dedup_key"], err = json.Marshal(dedupKey)
		if err != nil {
			return record.Envelope{}, err
		}
	}
	readings, err := currentMechanicReadings(r, id)
	if err != nil {
		return record.Envelope{}, Internalf("reading mechanic readings for %q: %v", id, err)
	}
	if readings != nil {
		fields["mechanic_readings"] = readings
	}
	linkedAlerts, err := watchlinks.LinkedAlertsForItem(r, id)
	if err != nil {
		return record.Envelope{}, Internalf("reading linked alerts for %q: %v", id, err)
	}
	if len(linkedAlerts) > 0 {
		rawLinked, err := json.Marshal(linkedAlerts)
		if err != nil {
			return record.Envelope{}, err
		}
		fields["linked_alerts"] = rawLinked
	}
	nodeOutputs, err := readNodeOutputs(r, id)
	if err != nil {
		return record.Envelope{}, err
	}
	if len(nodeOutputs) > 0 {
		rawOutputs, err := json.Marshal(nodeOutputs)
		if err != nil {
			return record.Envelope{}, err
		}
		fields["node_outputs"] = rawOutputs
	}
	receipt, err := readGraphCompleted(r, id)
	if err != nil {
		return record.Envelope{}, err
	}
	if receipt != nil {
		rawReceipt, err := json.Marshal(receipt)
		if err != nil {
			return record.Envelope{}, err
		}
		fields["graph_completed"] = rawReceipt
	}
	if payload.DesignDoc != "" {
		notices, err := readUnacknowledgedNoticesIfPresent(r, payload.DesignDoc)
		if err != nil {
			return record.Envelope{}, err
		}
		if len(notices) > 0 {
			rawNotices, err := json.Marshal(notices)
			if err != nil {
				return record.Envelope{}, err
			}
			fields["dependency_notices"] = rawNotices
		}
	}
	return envelopeOf(RecordKind, "item-"+id, env.CreatedAt, fields)
}

// NodeOutput describes one accepted node output artifact recorded for an item.
type NodeOutput struct {
	Attempt  int    `json:"attempt"`
	NodeID   string `json:"node_id"`
	RunID    string `json:"run_id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	SHA256   string `json:"sha256"`
	Location string `json:"location"`
}

// GraphCompletedReceipt holds the latest drain.graph-completed payload recorded for an item.
type GraphCompletedReceipt struct {
	Attempt int    `json:"attempt,omitempty"`
	Landed  bool   `json:"landed"`
	Reason  string `json:"reason,omitempty"`
	Record  string `json:"record,omitempty"`
}

func readNodeOutputs(r *store.Reader, id string) ([]NodeOutput, error) {
	var present bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('node_artifacts'))`).Scan(&present); err != nil {
		return nil, Internalf("checking node_artifacts: %v", err)
	}
	if !present {
		return nil, nil
	}
	rows, err := r.Query(
		`SELECT attempt, node_id, run_id, name, type, sha256, location FROM node_artifacts WHERE item_id = ? ORDER BY rowid`,
		id,
	)
	if err != nil {
		return nil, Internalf("reading node_artifacts for %q: %v", id, err)
	}
	defer rows.Close()
	var outputs []NodeOutput
	for rows.Next() {
		var out NodeOutput
		if err := rows.Scan(&out.Attempt, &out.NodeID, &out.RunID, &out.Name, &out.Type, &out.SHA256, &out.Location); err != nil {
			return nil, Internalf("scanning node_artifacts for %q: %v", id, err)
		}
		outputs = append(outputs, out)
	}
	if err := rows.Err(); err != nil {
		return nil, Internalf("reading node_artifacts for %q: %v", id, err)
	}
	return outputs, nil
}

func readGraphCompleted(r *store.Reader, id string) (*GraphCompletedReceipt, error) {
	var raw []byte
	err := r.QueryRow(
		`SELECT payload FROM events WHERE kind = 'drain.graph-completed' AND json_valid(payload) AND json_extract(payload, '$.item_id') = ? ORDER BY seq DESC LIMIT 1`,
		id,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, Internalf("reading graph completion for %q: %v", id, err)
	}
	var receipt GraphCompletedReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return nil, Internalf("decoding graph completion for %q: %v", id, err)
	}
	return &receipt, nil
}

func readRequestProvenance(r *store.Reader, id string) (string, string, error) {
	var present int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='request_words'`).Scan(&present); err != nil {
		return "", "", Internalf("checking request_words: %v", err)
	}
	if present == 0 {
		return "", "", nil
	}
	hasFiledBy := false
	hasDedupKey := false
	rows, err := r.Query(`SELECT name FROM pragma_table_info('request_words')`)
	if err != nil {
		return "", "", Internalf("checking request_words columns: %v", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return "", "", Internalf("scanning request_words columns: %v", err)
		}
		switch name {
		case "filed_by":
			hasFiledBy = true
		case "dedup_key":
			hasDedupKey = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", "", Internalf("reading request_words columns: %v", err)
	}
	rows.Close()
	if !hasFiledBy && !hasDedupKey {
		return "", "", nil
	}
	fbExpr := `''`
	if hasFiledBy {
		fbExpr = `COALESCE(filed_by, '')`
	}
	dkExpr := `''`
	if hasDedupKey {
		dkExpr = `COALESCE(dedup_key, '')`
	}
	var filedBy, dedupKey string
	err = r.QueryRow(`SELECT `+fbExpr+`, `+dkExpr+` FROM request_words WHERE item_id = ?`, id).Scan(&filedBy, &dedupKey)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", Internalf("reading request provenance for %q: %v", id, err)
	}
	return filedBy, dedupKey, nil
}

// readStoredItem answers one item's record as the rows hold it, with the clock the row was
// last written at. It is the read both faces that answer an item share: show adds the
// design document's open questions, which are the document's rather than the store's, and
// the state face echoes the item without them.
func readStoredItem(r *store.Reader, id string) (itemPayload, time.Time, error) {
	var (
		payload      itemPayload
		updatedAt    int64
		allowedPaths string
		sharedPaths  string
	)
	cols, err := itemColumns(r)
	if err != nil {
		return itemPayload{}, time.Time{}, err
	}
	err = r.QueryRow(
		`SELECT item_id, title, COALESCE(body_ref, ''), state, COALESCE(design_doc, ''),
		        updated_at, event_seq, COALESCE(allowed_paths, ''), `+itemTextColumnExpr(cols, "shared_paths")+`, COALESCE(rank, ''), COALESCE(seat, ''), COALESCE(prose, '')
		   FROM items WHERE item_id = ?`, id,
	).Scan(
		&payload.ItemID, &payload.Title, &payload.BodyRef, &payload.State,
		&payload.DesignDoc, &updatedAt, &payload.EventSeq, &allowedPaths, &sharedPaths, &payload.Rank, &payload.Seat, &payload.Prose,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return itemPayload{}, time.Time{}, Rejectionf("not-found", id, "no item %q in this store", id)
	}
	if err != nil {
		return itemPayload{}, time.Time{}, Internalf("reading item %q: %v", id, err)
	}
	if payload.Express, err = readExpress(r, id); err != nil {
		return itemPayload{}, time.Time{}, err
	}
	if payload.Exclusive, err = readExclusive(r, id); err != nil {
		return itemPayload{}, time.Time{}, err
	}
	if payload.TrunkRepair, err = readTrunkRepair(r, id); err != nil {
		return itemPayload{}, time.Time{}, err
	}
	var hasTask bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'task')`).Scan(&hasTask); err != nil {
		return itemPayload{}, time.Time{}, Internalf("checking task metadata: %v", err)
	}
	if hasTask {
		if err := r.QueryRow(`SELECT task FROM items WHERE item_id=?`, id).Scan(&payload.Task); err != nil {
			return itemPayload{}, time.Time{}, Internalf("reading task metadata: %v", err)
		}
	}
	// A read-only open cannot add the workflow column to a pre-workflow store.
	// Such items named no workflow; return the empty value without mutating them.
	var hasWorkflow bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'workflow')`).Scan(&hasWorkflow); err != nil {
		return itemPayload{}, time.Time{}, Internalf("checking workflow metadata: %v", err)
	}
	if hasWorkflow {
		if err := r.QueryRow(`SELECT workflow FROM items WHERE item_id=?`, id).Scan(&payload.Workflow); err != nil {
			return itemPayload{}, time.Time{}, Internalf("reading workflow metadata: %v", err)
		}
	}
	if payload.WorkflowArgs, err = readWorkflowArgs(r, id); err != nil {
		return itemPayload{}, time.Time{}, err
	}
	if payload.SelectedWorkflow, payload.WorkflowSource, _, err = ReadWorkflowSelection(r, id); err != nil {
		return itemPayload{}, time.Time{}, Internalf("reading workflow selection: %v", err)
	}
	if payload.JudgeMode, err = readJudgeMode(r, id); err != nil {
		return itemPayload{}, time.Time{}, err
	}
	var hasKind bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'kind')`).Scan(&hasKind); err != nil {
		return itemPayload{}, time.Time{}, Internalf("checking kind metadata: %v", err)
	}
	if hasKind {
		if err := r.QueryRow(`SELECT COALESCE(kind, '') FROM items WHERE item_id = ?`, id).Scan(&payload.Kind); err != nil {
			return itemPayload{}, time.Time{}, Internalf("reading kind metadata: %v", err)
		}
	}
	var hasIntakeSource bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'intake_source')`).Scan(&hasIntakeSource); err != nil {
		return itemPayload{}, time.Time{}, Internalf("checking intake_source metadata: %v", err)
	}
	if hasIntakeSource {
		if err := r.QueryRow(`SELECT COALESCE(intake_source, '') FROM items WHERE item_id = ?`, id).Scan(&payload.IntakeSource); err != nil {
			return itemPayload{}, time.Time{}, Internalf("reading intake_source metadata: %v", err)
		}
	}
	var hasEditRevision bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'edit_revision')`).Scan(&hasEditRevision); err != nil {
		return itemPayload{}, time.Time{}, Internalf("checking edit_revision metadata: %v", err)
	}
	if hasEditRevision {
		if err := r.QueryRow(`SELECT COALESCE(edit_revision, 0) FROM items WHERE item_id = ?`, id).Scan(&payload.EditRevision); err != nil {
			return itemPayload{}, time.Time{}, Internalf("reading edit_revision metadata: %v", err)
		}
	}
	// Read-only opens do not migrate old stores. Absence means no close metadata
	// was recorded; all other query failures remain explicit errors.
	var hasClose bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'closed_from')`).Scan(&hasClose); err != nil {
		return itemPayload{}, time.Time{}, Internalf("checking close metadata: %v", err)
	}
	if hasClose {
		if err := r.QueryRow(`SELECT close_reason, closed_at, closed_by, closed_from FROM items WHERE item_id = ?`, id).Scan(&payload.CloseReason, &payload.ClosedAt, &payload.ClosedBy, &payload.ClosedFrom); err != nil {
			return itemPayload{}, time.Time{}, Internalf("reading close metadata: %v", err)
		}
	}
	// Read-only opens must also work before finished-state receipt columns exist.
	for column, value := range map[string]*string{
		"lifecycle_reason":  &payload.LifecycleReason,
		"lifecycle_by":      &payload.LifecycleBy,
		"resolves_via":      &payload.ResolvesVia,
		"roadmap_file":      &payload.RoadmapFile,
		"rank_before":       &payload.RankBefore,
		"roadmap_milestone": &payload.RoadmapMilestone,
		"category":          &payload.Category,
	} {
		var present bool
		if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = ?)`, column).Scan(&present); err != nil {
			return itemPayload{}, time.Time{}, Internalf("checking finished-state receipt: %v", err)
		}
		if present {
			if err := r.QueryRow(`SELECT `+column+` FROM items WHERE item_id = ?`, id).Scan(value); err != nil {
				return itemPayload{}, time.Time{}, Internalf("reading finished-state receipt: %v", err)
			}
		}
	}
	var hasFinding bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'finding')`).Scan(&hasFinding); err != nil {
		return itemPayload{}, time.Time{}, Internalf("checking finding metadata: %v", err)
	}
	if hasFinding {
		var rawFinding string
		if err := r.QueryRow(`SELECT finding FROM items WHERE item_id = ?`, id).Scan(&rawFinding); err != nil {
			return itemPayload{}, time.Time{}, Internalf("reading finding metadata: %v", err)
		}
		if rawFinding != "" {
			var finding Finding
			if err := json.Unmarshal([]byte(rawFinding), &finding); err != nil {
				return itemPayload{}, time.Time{}, Internalf("decoding finding metadata: %v", err)
			}
			payload.Finding = &finding
		}
	}
	if payload.WaitingOn, payload.UnderlyingState, err = ReadWaitingOn(r, id); err != nil {
		return itemPayload{}, time.Time{}, err
	}
	var hasSchedule bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'due_at')`).Scan(&hasSchedule); err != nil {
		return itemPayload{}, time.Time{}, Internalf("checking schedule metadata: %v", err)
	}
	if hasSchedule {
		var dueAt, recurIntervalMs sql.NullInt64
		if err := r.QueryRow(`SELECT due_at, recur_interval_ms FROM items WHERE item_id = ?`, id).Scan(&dueAt, &recurIntervalMs); err != nil {
			return itemPayload{}, time.Time{}, Internalf("reading schedule metadata: %v", err)
		}
		if dueAt.Valid {
			v := dueAt.Int64
			payload.DueAt = &v
		}
		if recurIntervalMs.Valid {
			v := recurIntervalMs.Int64
			payload.RecurIntervalMs = &v
		}
	}
	if payload.TimeoutMS, err = readTimeoutMS(r, id); err != nil {
		return itemPayload{}, time.Time{}, err
	}
	stored := time.UnixMilli(updatedAt).UTC()
	payload.UpdatedAt = stored.Format(time.RFC3339)
	if payload.AllowedPaths, err = decodeAllowedPaths(allowedPaths); err != nil {
		return itemPayload{}, time.Time{}, err
	}
	if payload.SharedPaths, err = decodeSharedPaths(sharedPaths); err != nil {
		return itemPayload{}, time.Time{}, err
	}
	if payload.Criteria, err = readCriteria(r, id); err != nil {
		return itemPayload{}, time.Time{}, err
	}
	if payload.BlockedBy, payload.After, err = readEdges(r, id); err != nil {
		return itemPayload{}, time.Time{}, err
	}
	return payload, stored, nil
}

// readCriteria answers the item's criteria in criterion-id order, so two reads of one
// item produce the same record.
func readCriteria(r *store.Reader, id string) ([]criterion, error) {
	var hasLiveCheck bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('item_criteria') WHERE name = 'live_check')`).Scan(&hasLiveCheck); err != nil {
		return nil, Internalf("checking live_check metadata: %v", err)
	}
	query := `SELECT criterion_id, text, state, claim_class FROM item_criteria WHERE item_id = ? ORDER BY ` + CriterionOrderSQL("criterion_id")
	if hasLiveCheck {
		query = `SELECT criterion_id, text, state, claim_class, live_check FROM item_criteria WHERE item_id = ? ORDER BY ` + CriterionOrderSQL("criterion_id")
	}
	rows, err := r.Query(query, id)
	if err != nil {
		return nil, Internalf("reading the criteria of %q: %v", id, err)
	}
	defer rows.Close()
	criteria := []criterion{}
	for rows.Next() {
		var c criterion
		if hasLiveCheck {
			err = rows.Scan(&c.CriterionID, &c.Text, &c.State, &c.ClaimClass, &c.LiveCheck)
		} else {
			err = rows.Scan(&c.CriterionID, &c.Text, &c.State, &c.ClaimClass)
		}
		if err != nil {
			return nil, Internalf("reading a criterion of %q: %v", id, err)
		}
		criteria = append(criteria, c)
	}
	if err := rows.Err(); err != nil {
		return nil, Internalf("reading the criteria of %q: %v", id, err)
	}
	supersessions, err := readCriterionSupersessions(r, id)
	if err != nil {
		return nil, err
	}
	for i := range criteria {
		if history := supersessions[criteria[i].CriterionID]; len(history) > 0 {
			criteria[i].Supersessions = history
		}
	}
	return criteria, nil
}

// readExpress preserves the default for a read-only, pre-express store.
func readExpress(r *store.Reader, id string) (bool, error) {
	var present, express bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'express')`).Scan(&present); err != nil {
		return false, Internalf("checking express metadata: %v", err)
	}
	if present {
		if err := r.QueryRow(`SELECT express FROM items WHERE item_id=?`, id).Scan(&express); err != nil {
			return false, Internalf("reading express metadata: %v", err)
		}
	}
	return express, nil
}

// readExclusive preserves the default for a read-only, pre-exclusive store.
func readExclusive(r *store.Reader, id string) (bool, error) {
	var present, exclusive bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'exclusive')`).Scan(&present); err != nil {
		return false, Internalf("checking exclusive metadata: %v", err)
	}
	if present {
		if err := r.QueryRow(`SELECT exclusive FROM items WHERE item_id=?`, id).Scan(&exclusive); err != nil {
			return false, Internalf("reading exclusive metadata: %v", err)
		}
	}
	return exclusive, nil
}

// readTrunkRepair preserves the default for a read-only, pre-trunk_repair store.
func readTrunkRepair(r *store.Reader, id string) (bool, error) {
	var present, trunkRepair bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'trunk_repair')`).Scan(&present); err != nil {
		return false, Internalf("checking trunk_repair metadata: %v", err)
	}
	if present {
		if err := r.QueryRow(`SELECT trunk_repair FROM items WHERE item_id=?`, id).Scan(&trunkRepair); err != nil {
			return false, Internalf("reading trunk_repair metadata: %v", err)
		}
	}
	return trunkRepair, nil
}

// readJudgeMode is shared by the show and definition readers. A legacy store
// without the column requested no judge; reading it must not migrate that store.
func readJudgeMode(r *store.Reader, id string) (string, error) {
	var present bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'judge_mode')`).Scan(&present); err != nil {
		return "", Internalf("checking judge metadata: %v", err)
	}
	if !present {
		return "", nil
	}
	var mode string
	if err := r.QueryRow(`SELECT judge_mode FROM items WHERE item_id=?`, id).Scan(&mode); err != nil {
		return "", Internalf("reading judge metadata: %v", err)
	}
	return mode, nil
}

// readEdges answers the items this one is blocked by and runs after, each in id order.
// A legacy store without item_edges.kind reads all rows as blocked_by without migrating.
func readEdges(r *store.Reader, id string) ([]string, []string, error) {
	var hasKind bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('item_edges') WHERE name = 'kind')`).Scan(&hasKind); err != nil {
		return nil, nil, Internalf("checking edge kind metadata: %v", err)
	}
	query := `SELECT blocked_by, 'blocked_by' FROM item_edges WHERE item_id = ? ORDER BY blocked_by`
	if hasKind {
		query = `SELECT blocked_by, kind FROM item_edges WHERE item_id = ? ORDER BY blocked_by`
	}
	rows, err := r.Query(query, id)
	if err != nil {
		return nil, nil, Internalf("reading the edges of %q: %v", id, err)
	}
	defer rows.Close()
	blockedBy := []string{}
	var after []string
	for rows.Next() {
		var target, kind string
		if err := rows.Scan(&target, &kind); err != nil {
			return nil, nil, Internalf("reading an edge of %q: %v", id, err)
		}
		switch kind {
		case EdgeKindAfter:
			after = append(after, target)
		case EdgeKindDerivedFrom:
			// Lineage edge; not a scheduling dependency.
		default:
			blockedBy = append(blockedBy, target)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, Internalf("reading the edges of %q: %v", id, err)
	}
	return blockedBy, after, nil
}

func readUnacknowledgedNoticesIfPresent(r *store.Reader, dependentDoc string) ([]DocumentChangeNotice, error) {
	var present int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='document_change_notices'`).Scan(&present); err != nil {
		return nil, Internalf("checking document_change_notices: %v", err)
	}
	if present == 0 {
		return nil, nil
	}
	return UnacknowledgedNotices(r, dependentDoc)
}

// FormatShowText formats an item.record envelope as human-readable text, naming the
// intake door in words alongside the stored fields.
func FormatShowText(env record.Envelope) (string, error) {
	var payload struct {
		ItemID                  string                 `json:"item_id"`
		Title                   string                 `json:"title"`
		State                   string                 `json:"state"`
		IntakeSource            string                 `json:"intake_source"`
		Place                   int                    `json:"place"`
		Seat                    string                 `json:"seat"`
		Workflow                string                 `json:"workflow"`
		SelectedWorkflow        string                 `json:"selected_workflow"`
		DesignDoc               string                 `json:"design_doc"`
		BodyRef                 string                 `json:"body_ref"`
		FiledBy                 string                 `json:"filed_by"`
		BlockedBy               []string               `json:"blocked_by"`
		After                   []string               `json:"after"`
		UpdatedAt               string                 `json:"updated_at"`
		Criteria                []criterion            `json:"criteria"`
		Questions               []Question             `json:"questions"`
		DependencyNotices       []DocumentChangeNotice `json:"dependency_notices"`
		GraphRevisionRejections []struct {
			ProposingNode string `json:"proposing_node"`
			Target        string `json:"target"`
			Workflow      string `json:"workflow"`
			Rule          string `json:"rule"`
			Detail        string `json:"detail"`
		} `json:"graph_revision_rejections"`
	}
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return "", Internalf("decoding item record: %v", err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Item: %s\n", payload.ItemID)
	fmt.Fprintf(&b, "Title: %s\n", payload.Title)
	fmt.Fprintf(&b, "State: %s\n", payload.State)
	fmt.Fprintf(&b, "Door: %s (%s)\n", IntakeSourceLabel(payload.IntakeSource), payload.IntakeSource)
	if payload.Place > 0 {
		fmt.Fprintf(&b, "Place: %d\n", payload.Place)
	}
	if payload.Seat != "" {
		fmt.Fprintf(&b, "Seat: %s\n", payload.Seat)
	}
	wf := payload.SelectedWorkflow
	if wf == "" {
		wf = payload.Workflow
	}
	if wf != "" {
		fmt.Fprintf(&b, "Workflow: %s\n", wf)
	}
	if payload.DesignDoc != "" {
		fmt.Fprintf(&b, "Design doc: %s\n", payload.DesignDoc)
	}
	if payload.BodyRef != "" {
		fmt.Fprintf(&b, "Body ref: %s\n", payload.BodyRef)
	}
	if payload.FiledBy != "" {
		fmt.Fprintf(&b, "Filed by: %s\n", payload.FiledBy)
	}
	if len(payload.BlockedBy) > 0 {
		fmt.Fprintf(&b, "Blocked by: %s\n", strings.Join(payload.BlockedBy, ", "))
	}
	if len(payload.After) > 0 {
		fmt.Fprintf(&b, "After: %s\n", strings.Join(payload.After, ", "))
	}
	if len(payload.Criteria) > 0 {
		b.WriteString("Criteria:\n")
		for _, c := range payload.Criteria {
			fmt.Fprintf(&b, "  - %s [%s]: %s\n", c.CriterionID, c.State, c.Text)
		}
	}
	if len(payload.Questions) > 0 {
		b.WriteString("Questions:\n")
		for _, q := range payload.Questions {
			line := fmt.Sprintf("  - %s [%s]: %s", q.QuestionID, q.State, q.Text)
			if len(q.BlockedOn) > 0 {
				displays := make([]string, 0, len(q.BlockedOn))
				for _, blk := range q.BlockedOn {
					if blk.Display != "" {
						displays = append(displays, blk.Display)
					}
				}
				if len(displays) > 0 {
					line += " (blocked on: " + strings.Join(displays, ", ") + ")"
				}
			}
			b.WriteString(line + "\n")
		}
	}
	for _, n := range payload.DependencyNotices {
		shortSHA := n.TrunkSHA
		if len(shortSHA) > 7 {
			shortSHA = shortSHA[:7]
		}
		fmt.Fprintf(&b, "Notice: dependency %s changed at %s\n", n.DependencyDoc, shortSHA)
	}
	for _, r := range payload.GraphRevisionRejections {
		fmt.Fprintf(&b, "Graph revision rejected (%s): node=%s target=%s workflow=%s: %s\n", r.Rule, r.ProposingNode, r.Target, r.Workflow, r.Detail)
	}
	if payload.UpdatedAt != "" {
		fmt.Fprintf(&b, "Updated: %s\n", payload.UpdatedAt)
	}
	return b.String(), nil
}

func addGraphRevisionRejectionFields(r *store.Reader, id string, fields map[string]json.RawMessage) error {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='graph_revisions')`).Scan(&exists); err != nil {
		return Internalf("checking graph_revisions table: %v", err)
	}
	if !exists {
		return nil
	}
	rows, err := r.Query(`SELECT proposing_node, target, workflow, rule, detail FROM graph_revisions WHERE item_id=? AND rule != '' ORDER BY revision_id`, id)
	if err != nil {
		return Internalf("reading graph_revisions for %s: %v", id, err)
	}
	defer rows.Close()
	type rejection struct {
		ProposingNode string `json:"proposing_node"`
		Target        string `json:"target"`
		Workflow      string `json:"workflow"`
		Rule          string `json:"rule"`
		Detail        string `json:"detail"`
	}
	var out []rejection
	for rows.Next() {
		var item rejection
		if err := rows.Scan(&item.ProposingNode, &item.Target, &item.Workflow, &item.Rule, &item.Detail); err != nil {
			return Internalf("scanning graph_revisions for %s: %v", id, err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return Internalf("iterating graph_revisions for %s: %v", id, err)
	}
	if len(out) > 0 {
		raw, err := json.Marshal(out)
		if err != nil {
			return err
		}
		fields["graph_revision_rejections"] = raw
	}
	return nil
}
