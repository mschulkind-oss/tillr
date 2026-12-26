package item

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/requestmeta"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/itemid"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watchlinks"
)

// A filed request is an item the owner or an operator files straight into the queue from
// the command line: its words are the whole statement of the work, it names an existing
// workflow, and it never has a document block. The store holds the words
// (request_words), so the record is the item's only declaration and sync never counts it
// as unshared (see StoreDeclared in sync.go). The face is `tillr item request`.

// SingleWorkerWorkflow is the drain's built-in one-node workflow; no file defines it.
const SingleWorkerWorkflow = "single-worker@v1"

// RequestDefaultWorkflow is the workflow a request runs when the filer names none, by seat.
var RequestDefaultWorkflow = map[string]string{
	"design": SingleWorkerWorkflow,
	"build":  SingleWorkerWorkflow,
}

// MaxRequestCriteria bounds the fixed criteria (4) plus checklist steps (8) plus filer criteria (4).
const (
	MaxRequestChecklistSteps = 8
	MaxRequestFilerCriteria  = 4
	MaxRequestCriteria       = 16
)

// requestCriteria are every request's criteria. They judge the work against the words and
// the repository's rules, and never ask for an item block.
var requestCriteria = []string{
	"The change does what the request's words ask, and nothing the words do not ask for is changed.",
	"The change is verified the way this repository's rules require for its kind: new or changed behavior has a test in the same commit, and each changed Markdown document passes `uvx vantage-check` on that file.",
	"No `<!-- tillr: item … -->` comment is added, edited or relied on: the item finishes with no document block.",
	"Nothing only the owner can decide is guessed: such a decision is left to the owner, with a question and its options, not settled in the change.",
}

// RequestFiling is one request to file. Words are the request's own words, byte for byte.
type RequestFiling struct {
	// AlertsInSidecar is set when a watch.db sidecar sits beside the store. The alerts are
	// then checked and linked in watch.db by the caller, so this filing skips the store link.
	AlertsInSidecar  bool
	Words            []byte
	Title            string
	Seat             string
	Category         string
	RoadmapMilestone string
	IntakeSource     string
	// SeatExplicit is true when the filer named the seat (--seat) rather than taking
	// the build default.
	SeatExplicit bool
	Workflow     string
	Paths        []string
	// SharedPaths are the repo-relative globs this item may change outside its drain's
	// [scope] owns (shared_paths.go).
	SharedPaths []string
	DenyList    DenyList
	Checklists  []Checklist
	Criteria    []string
	BlockedBy   []string
	Alerts      []string
	// Topics are the --topic tags stored with the item (see NormalizeTopics).
	Topics []string
	// WaitConditions are outside condition names the item waits on from its first
	// moment (source 'request'); ConditionReason is the shared reason text.
	WaitConditions  []string
	ConditionReason string
	FiledBy         string
	DedupKey        string
	IncidentClass   string
	// MechanicRunID names the mechanic run a --filed-by mechanic filing counts against.
	MechanicRunID   string
	InitialState    string
	Express         bool
	Ordinary        bool
	Exclusive       bool
	TrunkRepair     bool
	DueAt           *int64
	RecurIntervalMs *int64
	Destination     Destination
	At              time.Time
	By, Via         string
}

// RequestWorkflowCheck reads the named workflow from the repository (falling back to the
// tillr installation when no file exists in the repository) and refuses one the drain could
// not run for a request: a reference of the wrong shape, a file that is not there, or a
// workflow whose top-level args a request cannot supply. It reads files, so it runs before
// the store's write transaction opens, never inside it.
func RequestWorkflowCheck(root, ref string) error {
	if !WorkflowRefValid(ref) {
		return Rejectionf("workflow-reference", "", "%q is not a workflow reference of the form <name>@v<N>", ref)
	}
	if ref == SingleWorkerWorkflow {
		return nil
	}
	file, _, err := ResolveWorkflowFile(root, ref)
	if err != nil {
		return Rejectionf("workflow-missing", "", "no workflow file config/tillr/workflows/%s.json under %s (or in tillr installation): %v", ref, root, err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return Rejectionf("workflow-missing", "", "workflow file %s is not readable: %v", file, err)
	}
	var w struct {
		Args map[string]json.RawMessage `json:"args"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return Rejectionf("workflow-missing", "", "%s is not a workflow: %v", file, err)
	}
	if len(w.Args) != 0 {
		return Rejectionf("workflow-needs-args", "", "%s declares top-level args, which a request does not supply; use the face made for it (doc-triage@v1 has `tillr item doc-triage`) or another workflow", ref)
	}
	return nil
}

// requestInputHash is the identity of everything the filer chose except the place: a
// refile with the same words and the same choices is the same request.
func requestInputHash(f RequestFiling) string {
	// Keep the legacy ordinary bit in the hash so existing filings retain their identity.
	ordinary := f.Ordinary || !f.Express && !f.Exclusive
	fields := []any{string(f.Words), f.Title, f.Seat, f.Workflow, f.Paths, f.Criteria, ordinary, f.BlockedBy, f.Alerts}
	if len(f.Checklists) > 0 {
		type checklistDigest struct {
			Name   string `json:"name"`
			SHA256 string `json:"sha256"`
		}
		digests := make([]checklistDigest, 0, len(f.Checklists))
		for _, cl := range f.Checklists {
			digests = append(digests, checklistDigest{Name: cl.Checklist, SHA256: cl.SHA256})
		}
		fields = append(fields, "checklists", digests)
	}
	if len(f.Topics) > 0 {
		fields = append(fields, "topics", f.Topics)
	}
	if len(f.WaitConditions) > 0 {
		fields = append(fields, "wait_conditions", f.WaitConditions, f.ConditionReason)
	}
	if len(f.SharedPaths) > 0 {
		fields = append(fields, "shared_paths", f.SharedPaths)
	}
	if f.SeatExplicit {
		fields = append(fields, "seat_explicit")
	}
	if f.Exclusive {
		fields = append(fields, "exclusive")
	}
	if f.TrunkRepair {
		fields = append(fields, "trunk_repair")
	}
	if f.DueAt != nil {
		fields = append(fields, "due_at", *f.DueAt)
	}
	if f.RecurIntervalMs != nil {
		fields = append(fields, "recur_interval_ms", *f.RecurIntervalMs)
	}
	raw, _ := json.Marshal(fields)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// ValidateRequestLaneFlags lets the CLI refuse incompatible flags before reading the body.
func ValidateRequestLaneFlags(express, ordinary, exclusive bool) error {
	if express && ordinary {
		return Usagef("cannot combine --express and --ordinary")
	}
	if express && exclusive {
		return Usagef("cannot combine --express and --exclusive")
	}
	return nil
}

// normalizeRequest validates and cleans a filing. It reads nothing but its argument.
func normalizeRequest(f *RequestFiling) error {
	if err := ValidateRequestLaneFlags(f.Express, f.Ordinary, f.Exclusive); err != nil {
		return err
	}
	if _, err := IdeaHash(f.Words); err != nil {
		return err
	}
	f.Title = strings.TrimSpace(f.Title)
	if f.Title == "" || strings.ContainsAny(f.Title, "\r\n") {
		return Rejectionf("title-required", "", "a request needs a one-line --title")
	}
	if strings.Contains(f.Title, "{{") {
		return Rejectionf("title-braces", "", "the title carries a literal `{{`, which the brief template reads as a placeholder")
	}
	if f.Seat == "" {
		f.Seat = "build"
	}
	if !ValidSeatName(f.Seat) {
		return Usagef(invalidSeatName, f.Seat)
	}
	if f.Workflow == "" {
		f.Workflow = RequestDefaultWorkflow[f.Seat]
		if f.Workflow == "" {
			f.Workflow = SingleWorkerWorkflow
		}
	}
	if !WorkflowRefValid(f.Workflow) {
		return Rejectionf("workflow-reference", "", "%q is not a workflow reference of the form <name>@v<N>", f.Workflow)
	}
	if err := f.DenyList.CheckPaths("", f.Paths); err != nil {
		return err
	}
	f.Paths = nil
	if err := checkSharedPaths("", f.SharedPaths, f.DenyList); err != nil {
		return err
	}
	if err := f.DenyList.CheckRequestBoilerplate("", f.Words, nil); err != nil {
		return err
	}
	criteria := []string{}
	own := map[string]bool{}
	for _, c := range f.Criteria {
		c = strings.TrimSpace(c)
		if c == "" {
			return Rejectionf("criterion-empty", "", "a --criterion must not be empty")
		}
		if strings.Contains(c, "{{") {
			return Rejectionf("criterion-braces", "", "a --criterion carries a literal `{{`, which the brief template reads as a placeholder")
		}
		criteria = append(criteria, c)
		// A fixed criterion repeated here is not the filer's own; expansion merges it.
		if !slices.Contains(requestCriteria, c) {
			own[c] = true
		}
	}
	if len(own) > MaxRequestFilerCriteria {
		return Rejectionf("too-many-criteria", "", "a request carries %d fixed criteria and at most %d of its own", len(requestCriteria), MaxRequestFilerCriteria)
	}
	f.Criteria = criteria
	if len(f.Checklists) > 0 {
		seenCL := make(map[string]bool, len(f.Checklists))
		dedupCL := make([]Checklist, 0, len(f.Checklists))
		totalSteps := 0
		for _, cl := range f.Checklists {
			if seenCL[cl.Checklist] {
				continue
			}
			seenCL[cl.Checklist] = true
			totalSteps += len(cl.Steps)
			dedupCL = append(dedupCL, cl)
		}
		if totalSteps > MaxRequestChecklistSteps {
			return Rejectionf("too-many-criteria", "", "a request carries at most %d checklist steps across all checklists (got %d)", MaxRequestChecklistSteps, totalSteps)
		}
		f.Checklists = dedupCL
	}
	expanded, err := expandRequestCriteria(f.Checklists, f.Criteria)
	if err != nil {
		return err
	}
	if len(expanded) > MaxRequestCriteria {
		return Rejectionf("too-many-criteria", "", "a request carries at most %d total criteria (got %d)", MaxRequestCriteria, len(expanded))
	}
	for _, c := range expanded {
		if err := f.DenyList.CheckRequestBoilerplate("", nil, []string{c.Text}); err != nil {
			return err
		}
	}
	seenDeps := map[string]bool{}
	deps := []string{}
	for _, dep := range f.BlockedBy {
		dep = strings.TrimSpace(dep)
		if dep == "" {
			return Rejectionf("edge-target-missing", "", "--blocked-by must name an item id")
		}
		if !seenDeps[dep] {
			seenDeps[dep] = true
			deps = append(deps, dep)
		}
	}
	slices.Sort(deps)
	f.BlockedBy = deps
	seenConds := map[string]bool{}
	var conds []string
	for _, raw := range f.WaitConditions {
		key, _, err := NormalizeConditionKey(raw)
		if err != nil {
			return err
		}
		if !seenConds[key] {
			seenConds[key] = true
			conds = append(conds, key)
		}
	}
	slices.Sort(conds)
	f.WaitConditions = conds
	f.ConditionReason = strings.TrimSpace(f.ConditionReason)
	seenAlerts := map[string]bool{}
	alerts := []string{}
	for _, alertID := range f.Alerts {
		alertID = strings.TrimSpace(alertID)
		if alertID == "" {
			return Rejectionf("alert-id-empty", "", "--alert must name an alert id")
		}
		if !seenAlerts[alertID] {
			seenAlerts[alertID] = true
			alerts = append(alerts, alertID)
		}
	}
	slices.Sort(alerts)
	f.Alerts = alerts
	topics, err := NormalizeTopics(f.Topics)
	if err != nil {
		return err
	}
	f.Topics = topics
	f.FiledBy = strings.TrimSpace(f.FiledBy)
	f.By = strings.TrimSpace(f.By)
	if f.FiledBy == "" && f.By != "" {
		f.FiledBy = f.By
	}
	if f.By == "" && f.FiledBy != "" {
		f.By = f.FiledBy
	}
	f.DedupKey = strings.TrimSpace(f.DedupKey)
	f.IncidentClass = strings.TrimSpace(f.IncidentClass)
	if f.DedupKey != "" {
		ruleID, causeKey, ok := strings.Cut(f.DedupKey, ":")
		if !ok || strings.TrimSpace(ruleID) == "" || strings.TrimSpace(causeKey) == "" || strings.ContainsAny(f.DedupKey, "\r\n") {
			return Rejectionf("dedup-key-invalid", "", "--dedup-key must have the form <rule_id>:<cause_key>")
		}
	}
	if !f.Destination.Valid() {
		return Usagef("a request needs at most one of --to first|last, --before <item>, --after <item>")
	}
	return nil
}

func isOpenState(d definition.Definition, state string) bool {
	return !d.IsFinished(state) && state != d.Closed && state != "abandoned" && state != "deleted"
}

func findOpenByDedupKey(r *store.Reader, d definition.Definition, dedupKey string) (string, string, bool, error) {
	rows, err := r.Query(`SELECT rw.item_id, i.state, rw.filed_by FROM request_words rw JOIN items i USING(item_id) WHERE rw.dedup_key = ? ORDER BY i.updated_at ASC, rw.item_id ASC`, dedupKey)
	if err != nil {
		return "", "", false, Internalf("checking dedup_key %q: %v", dedupKey, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, state, fb string
		if err := rows.Scan(&id, &state, &fb); err != nil {
			return "", "", false, Internalf("scanning dedup_key %q: %v", dedupKey, err)
		}
		if isOpenState(d, state) {
			return id, fb, true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return "", "", false, Internalf("iterating dedup_key %q: %v", dedupKey, err)
	}
	return "", "", false, nil
}

// FileRequest files one request in the caller's transaction and places it. It does no I/O
// but the store's: the words arrive in the filing, and the workflow file was checked
// (RequestWorkflowCheck) before the transaction opened. Filing the same words with the same
// choices again answers the first item's place and writes nothing, unless the item is
// closed. The same words with different choices are refused, naming the item they already
// filed.
func FileRequest(ctx context.Context, tx *store.Tx, f RequestFiling) (record.Envelope, error) {
	if err := normalizeRequest(&f); err != nil {
		return record.Envelope{}, err
	}
	if err := ensureRequestWordsNonUnique(ctx, tx); err != nil {
		return record.Envelope{}, err
	}
	r := tx.Reader()
	if f.DedupKey != "" {
		d, err := itemDefinition(r)
		if err != nil {
			return record.Envelope{}, err
		}
		existingID, existingFiledBy, found, err := findOpenByDedupKey(r, d, f.DedupKey)
		if err != nil {
			return record.Envelope{}, err
		}
		if found {
			for _, alertID := range f.Alerts {
				if f.AlertsInSidecar {
					break
				}
				if err := watchlinks.LinkAlertItemInTx(tx, alertID, existingID, watchlinks.LinkRelationFiled, f.By, "", f.At); err != nil {
					if errors.Is(err, watchlinks.ErrAlertNotFound) {
						return record.Envelope{}, Rejectionf("alert-not-found", alertID, "no alert %q in this store", alertID)
					}
					return record.Envelope{}, Internalf("linking alert %s to item %s: %v", alertID, existingID, err)
				}
			}
			pos, err := queuePosition(r, "item.request", existingID, f.At)
			if err != nil {
				return record.Envelope{}, err
			}
			var answer map[string]any
			if err := json.Unmarshal(pos.Payload, &answer); err != nil {
				return record.Envelope{}, Internalf("reading deduplicated position: %v", err)
			}
			answer["deduplicated"] = true
			answer["dedup_key"] = f.DedupKey
			if existingFiledBy != "" {
				answer["filed_by"] = existingFiledBy
			}
			linked, err := watchlinks.LinkedAlertsForItem(r, existingID)
			if err != nil {
				return record.Envelope{}, Internalf("reading linked alerts for %s: %v", existingID, err)
			}
			if len(linked) > 0 {
				ids := make([]string, 0, len(linked))
				for _, la := range linked {
					ids = append(ids, la.AlertID)
				}
				answer["linked_alerts"] = ids
			}
			return envelopeOf("item.request", existingID, f.At, answer)
		}
	}
	hash, _ := IdeaHash(f.Words)
	input := requestInputHash(f)
	d, err := itemDefinition(r)
	if err != nil {
		return record.Envelope{}, err
	}
	rows, err := r.Query(`SELECT rw.item_id, rw.input_hash, i.state FROM request_words rw JOIN items i USING(item_id) WHERE rw.words_hash=? ORDER BY i.updated_at ASC, rw.item_id ASC`, hash)
	if err != nil {
		return record.Envelope{}, Internalf("reading request words: %v", err)
	}
	var matchedID, matchedHeld string
	var matchedOpen bool
	var closedID string
	for rows.Next() {
		var candID, candHeld, candState string
		if err := rows.Scan(&candID, &candHeld, &candState); err != nil {
			rows.Close()
			return record.Envelope{}, Internalf("reading request words: %v", err)
		}
		if isOpenState(d, candState) {
			matchedID, matchedHeld, matchedOpen = candID, candHeld, true
			break
		}
		if candState == d.Closed && candHeld == input && closedID == "" {
			closedID = candID
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return record.Envelope{}, Internalf("reading request words: %v", err)
	}
	rows.Close()
	if matchedOpen {
		if matchedHeld != input {
			return record.Envelope{}, Rejectionf("request-differs", matchedID, "these words already filed %s with a different title, seat, workflow, criteria, express, exclusive or trunk-repair choice or dependencies; change that item, or file different words", matchedID)
		}
		return queuePosition(r, "item.request", matchedID, f.At)
	}
	if closedID != "" {
		return record.Envelope{}, Rejectionf("request-closed", closedID, "request matched closed item %s; nothing was queued. To resume it, use tillr item reopen --item %s --reason <text> --by <who>", closedID, closedID)
	}
	id, err := uniqueRequestID(tx.Reader(), f.Title, input)
	if err != nil {
		return record.Envelope{}, err
	}
	if f.FiledBy == MechanicFiler {
		if f.MechanicRunID == "" {
			return record.Envelope{}, Usagef("--filed-by mechanic needs --mechanic-run-id <run-id> (or TILLR_RUN_ID)")
		}
		var filed int
		if err := r.QueryRow(`SELECT count(*) FROM request_words WHERE filed_by = ? AND mechanic_run_id = ?`, MechanicFiler, f.MechanicRunID).Scan(&filed); err != nil {
			return record.Envelope{}, Internalf("counting mechanic filings for run %q: %v", f.MechanicRunID, err)
		}
		if filed >= MechanicFilingCap {
			return record.Envelope{}, Usagef("mechanic run %q already filed %d new items, the per-run cap; join an open item with --dedup-key or stop", f.MechanicRunID, filed)
		}
	}
	return insertRequest(ctx, tx, f, id, hash, input)
}

func uniqueRequestID(r *store.Reader, title, identity string) (string, error) {
	widths := append([]int{0}, itemid.SuffixWidths()...)
	for _, width := range widths {
		candidate := itemid.Candidate("item-request-", title, "request", identity, width)
		var count int
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id=?`, candidate).Scan(&count); err != nil {
			return "", Internalf("checking item %s: %v", candidate, err)
		}
		if count == 0 {
			return candidate, nil
		}
	}
	return "", Internalf("no unique request id for title %q", title)
}

// MechanicFiler is the --filed-by actor of the mechanic seat.
const MechanicFiler = "mechanic"

// MechanicFilingCap is the most new items one mechanic run may file. A filing that joins
// an open item by dedup_key creates nothing and does not count.
const MechanicFilingCap = 8

type expandedRequestCriterion struct {
	Text            string
	ClaimClass      string
	ChecklistName   string
	ChecklistSHA256 string
	StepIndex       int
	StepID          string
}

func stricterClaimClass(a, b string) (string, bool) {
	if a == "" {
		a = ClaimVerification
	}
	if b == "" {
		b = ClaimVerification
	}
	if a == b {
		return a, true
	}
	if checkClaimMove("", criterion{ClaimClass: a}, criterion{ClaimClass: b}) == nil {
		return b, true
	}
	if checkClaimMove("", criterion{ClaimClass: b}, criterion{ClaimClass: a}) == nil {
		return a, true
	}
	return "", false
}

func expandRequestCriteria(checklists []Checklist, filerCriteria []string) ([]expandedRequestCriterion, error) {
	out := make([]expandedRequestCriterion, 0, len(requestCriteria)+len(filerCriteria))
	byText := make(map[string]int, len(requestCriteria)+len(filerCriteria))
	for _, text := range requestCriteria {
		byText[text] = len(out)
		out = append(out, expandedRequestCriterion{
			Text:       text,
			ClaimClass: ClaimVerification,
		})
	}
	for _, cl := range checklists {
		for i, st := range cl.Steps {
			cc := st.ClaimClass
			if cc == "" {
				cc = ClaimVerification
			}
			if idx, ok := byText[st.Text]; ok {
				merged, compat := stricterClaimClass(out[idx].ClaimClass, cc)
				if !compat {
					return nil, Rejectionf("checklist-claim-conflict", "", "criterion %q has incomparable claim classes %q and %q", st.Text, out[idx].ClaimClass, cc)
				}
				out[idx].ClaimClass = merged
				continue
			}
			byText[st.Text] = len(out)
			out = append(out, expandedRequestCriterion{
				Text:            st.Text,
				ClaimClass:      cc,
				ChecklistName:   cl.Checklist,
				ChecklistSHA256: cl.SHA256,
				StepIndex:       i,
				StepID:          st.ID,
			})
		}
	}
	for _, text := range filerCriteria {
		if idx, ok := byText[text]; ok {
			merged, compat := stricterClaimClass(out[idx].ClaimClass, ClaimVerification)
			if !compat {
				return nil, Rejectionf("checklist-claim-conflict", "", "criterion %q has incomparable claim classes %q and %q", text, out[idx].ClaimClass, ClaimVerification)
			}
			out[idx].ClaimClass = merged
			continue
		}
		byText[text] = len(out)
		out = append(out, expandedRequestCriterion{
			Text:       text,
			ClaimClass: ClaimVerification,
		})
	}
	return out, nil
}

// insertRequest writes a validated filing. Split parts have their own identity namespace;
// their request words and criteria otherwise use the ordinary request path.
func insertRequest(ctx context.Context, tx *store.Tx, f RequestFiling, id, hash, input string) (record.Envelope, error) {
	expanded, err := expandRequestCriteria(f.Checklists, f.Criteria)
	if err != nil {
		return record.Envelope{}, err
	}
	criteria := make([]criterion, len(expanded))
	for i, ec := range expanded {
		criteria[i] = criterion{
			CriterionID: fmt.Sprintf("c%d", i+1),
			Text:        ec.Text,
			ClaimClass:  ec.ClaimClass,
		}
	}
	payload := itemPayload{
		ItemID: id, Title: f.Title, State: "in-queue", Seat: f.Seat, Category: f.Category, RoadmapMilestone: f.RoadmapMilestone, Workflow: f.Workflow,
		AllowedPaths: f.Paths, SharedPaths: f.SharedPaths, BlockedBy: f.BlockedBy, Express: f.Express, Exclusive: f.Exclusive, TrunkRepair: f.TrunkRepair,
		DueAt: f.DueAt, RecurIntervalMs: f.RecurIntervalMs, Criteria: criteria,
	}
	env, err := envelopeOf(RecordKind, id, f.At, payload)
	if err != nil {
		return record.Envelope{}, err
	}
	intakeSource := f.IntakeSource
	if intakeSource == "" {
		intakeSource = IntakeSourceRequest
	}
	if _, err := ApplyWithReceipt(ctx, tx, env, MoveReceipt{FiledBy: f.FiledBy, DedupKey: f.DedupKey, IncidentClass: f.IncidentClass, By: f.By, IntakeSource: intakeSource}); err != nil {
		return record.Envelope{}, err
	}
	for i, ec := range expanded {
		if ec.ChecklistName == "" {
			continue
		}
		if _, err := tx.Exec(
			`INSERT INTO item_checklist_criteria (item_id, criterion_id, checklist_name, checklist_sha256, step_index, step_id) VALUES (?, ?, ?, ?, ?, ?)`,
			id, criteria[i].CriterionID, ec.ChecklistName, ec.ChecklistSHA256, ec.StepIndex, ec.StepID,
		); err != nil {
			return record.Envelope{}, Internalf("saving checklist provenance for %s %s: %v", id, criteria[i].CriterionID, err)
		}
	}
	if _, err := tx.Exec(`INSERT INTO request_words(item_id, words_hash, words, input_hash, filed_by, dedup_key, seat_explicit, mechanic_run_id) VALUES(?,?,?,?,?,?,?,?)`, id, hash, f.Words, input, f.FiledBy, f.DedupKey, f.SeatExplicit, f.MechanicRunID); err != nil {
		return record.Envelope{}, Internalf("saving the request's words: %v", err)
	}
	if err := RecordItemTopics(ctx, tx, id, TopicSourceExplicit, f.Topics); err != nil {
		return record.Envelope{}, err
	}
	placed, err := Place(ctx, tx, id, f.Destination, f.At, f.By, f.Via)
	if err != nil {
		return record.Envelope{}, err
	}
	for _, name := range f.WaitConditions {
		if _, err := WaitCondition(ctx, tx, WaitConditionRequest{ItemID: id, Condition: name, Reason: f.ConditionReason, Source: ConditionSourceRequest, By: f.By, At: f.At}); err != nil {
			return record.Envelope{}, err
		}
	}
	if f.InitialState != "" && f.InitialState != "in-queue" {
		if _, err := SetState(ctx, tx, id, f.InitialState, f.At); err != nil {
			return record.Envelope{}, err
		}
	}
	for _, alertID := range f.Alerts {
		if f.AlertsInSidecar {
			break
		}
		if err := watchlinks.LinkAlertItemInTx(tx, alertID, id, watchlinks.LinkRelationFiled, f.By, "", f.At); err != nil {
			if errors.Is(err, watchlinks.ErrAlertNotFound) {
				return record.Envelope{}, Rejectionf("alert-not-found", alertID, "no alert %q in this store", alertID)
			}
			return record.Envelope{}, Internalf("linking alert %s to item %s: %v", alertID, id, err)
		}
	}
	var answer map[string]any
	if err := json.Unmarshal(placed.Payload, &answer); err != nil {
		return record.Envelope{}, Internalf("reading the placement: %v", err)
	}
	answer["seat"], answer["workflow"], answer["allowed_paths"], answer["blocked_by"], answer["words_size"] = f.Seat, f.Workflow, f.Paths, f.BlockedBy, len(f.Words)
	if f.FiledBy != "" {
		answer["filed_by"] = f.FiledBy
	}
	if f.DedupKey != "" {
		answer["dedup_key"] = f.DedupKey
	}
	if f.IncidentClass != "" {
		answer["incident_class"] = f.IncidentClass
	}
	if len(f.Alerts) > 0 {
		answer["linked_alerts"] = f.Alerts
	}
	if len(f.Topics) > 0 {
		answer["topics"] = f.Topics
	}
	if len(f.WaitConditions) > 0 {
		answer["wait_conditions"] = f.WaitConditions
	}
	if f.DueAt != nil {
		answer["due_at"] = *f.DueAt
	}
	if f.RecurIntervalMs != nil {
		answer["recur_interval_ms"] = *f.RecurIntervalMs
	}
	return envelopeOf("item.request", id, f.At, answer)
}

// RequestWords answers a filed request's words, or nil for any other item. It also answers
// nil on a store that has never filed one.
func RequestWords(r *store.Reader, id string) ([]byte, error) {
	var present int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='request_words'`).Scan(&present); err != nil {
		return nil, Internalf("checking request words: %v", err)
	}
	if present == 0 {
		return nil, nil
	}
	var words []byte
	err := r.QueryRow(`SELECT words FROM request_words WHERE item_id=?`, id).Scan(&words)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, Internalf("reading item %s's request words: %v", id, err)
	}
	return words, nil
}

// RequestFiler answers who filed the item, or "" when nothing recorded it: the request's
// own filed_by, then the item row's, then the earliest non-empty placed_by on its
// item.update events (requests filed before the column). It lives in requestmeta so
// readers that must not register schema can share it.
func RequestFiler(r *store.Reader, itemID string) (string, error) {
	by, err := requestmeta.Filer(r, itemID)
	if err != nil {
		return "", Internalf("%v", err)
	}
	return by, nil
}

// RequestFilersForItems batch-reads the request filer for each filed request in itemIDs,
// matching RequestFiler's provenance order for items with request_words. Items without
// request_words or with no recorded filer are absent from the returned map.
func RequestFilersForItems(r *store.Reader, itemIDs []string) (map[string]string, error) {
	filers, err := requestmeta.FilersForRequests(r, itemIDs)
	if err != nil {
		return nil, Internalf("%v", err)
	}
	return filers, nil
}

// RequestSeatExplicit answers whether the filer named the item's seat, read-only: false
// for any other item, a request filed before the column, or a store with no requests.
func RequestSeatExplicit(r *store.Reader, itemID string) (bool, error) {
	ok, err := requestmeta.SeatExplicit(r, itemID)
	if err != nil {
		return false, Internalf("%v", err)
	}
	return ok, nil
}

// The words are kept apart from the item definition, which sync and placement may rewrite;
// a non-unique index on words_hash lets edited or re-filed open items keep their IDs without
// colliding with earlier or closed requests (OQ-RA2, §6.6).
func init() {
}
