package item

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	pathpkg "path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/handaction"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// frozenStates are the legacy values that stay readable and are never written again.
// `in-progress` joined them because no transition writes it now; a legacy row stays
// readable, and it moves out through SetState like any other state.
var frozenStates = map[string]bool{"abandoned": true, "deleted": true, "in-progress": true}

// itemPayload is the item.record payload: design §5.3's field list, plus the two
// fields the store sets and the input never carries.
type itemPayload struct {
	ItemID          string     `json:"item_id"`
	Title           string     `json:"title"`
	Kind            string     `json:"kind,omitempty"`
	BodyRef         string     `json:"body_ref"`
	Task            string     `json:"task,omitempty"`
	State           string     `json:"state"`
	WaitingOn       *WaitingOn `json:"waiting_on,omitempty"`
	UnderlyingState string     `json:"underlying_state,omitempty"`
	CloseReason     string     `json:"close_reason,omitempty"`
	ClosedAt        string     `json:"closed_at,omitempty"`
	ClosedBy        string     `json:"closed_by,omitempty"`
	ClosedFrom      string     `json:"closed_from,omitempty"`
	LifecycleReason string     `json:"lifecycle_reason,omitempty"`
	LifecycleBy     string     `json:"lifecycle_by,omitempty"`
	ResolvesVia     string     `json:"resolves_via,omitempty"`
	// FiledBy names who filed the item. It rides only the item.add event that first writes
	// the item and is never stored on the row or carried to a later event.
	FiledBy string `json:"filed_by,omitempty"`
	// DedupKey is the idempotence key the filing carried. Like FiledBy it rides only the
	// item.add event that first writes the item.
	DedupKey string `json:"dedup_key,omitempty"`
	// IncidentClass names the incident class when supplied. Like FiledBy it rides only
	// the item.add event that first writes the item.
	IncidentClass string `json:"incident_class,omitempty"`
	// HandAction is the kind (1 to 7) of the operator hand action the event records. Like
	// FiledBy it describes the one event that carries it.
	HandAction int         `json:"hand_action,omitempty"`
	Finding    *Finding    `json:"finding,omitempty"`
	Criteria   []criterion `json:"criteria"`
	// CriterionEdited is set by storedItem when an in-place edit has changed the item's
	// criteria. Sync keeps an edited criterion instead of regenerating it. It is read from
	// item_edit_history and never written to an event or the item row.
	CriterionEdited bool     `json:"-"`
	BlockedBy       []string `json:"blocked_by"`
	After           []string `json:"after,omitempty"`
	DesignDoc       string   `json:"design_doc,omitempty"`
	// AllowedPaths is the item's fence: the repo-relative path prefixes a run's change
	// may include (design §3's Fence section). An item that names none has no fence, which
	// is legal to store — an item outlives any one run — and refused by staging, where a
	// brief needs one. A wildcard is refused here: `*` or `/` would make the fence admit
	// every path, which is the same as admitting none while reading as a guarantee.
	AllowedPaths []string `json:"allowed_paths"`
	// SharedPaths widens the item's drain [scope] owns to these repo-relative globs
	// (shared_paths.go). It is stored apart from AllowedPaths, which no longer fences.
	SharedPaths []string `json:"shared_paths,omitempty"`
	// Rank is the item's place in the queue's order: a sparse lexical string over
	// RankAlphabet (rank.go), compared as a plain string. Empty is unranked — an item the
	// queue sorts after every ranked one — and an edit replaces the value like every other
	// field, so a record that states no rank stores the item unranked.
	Rank        string `json:"rank"`
	RoadmapFile string `json:"roadmap_file,omitempty"`
	RankBefore  string `json:"rank_before,omitempty"`
	// Place is show's 1-based queue position, accepted on apply for round-trip
	// compatibility and ignored on write.
	Place int `json:"place,omitempty"`
	// RequestWords is show's read-through of request_words, accepted on apply for
	// round-trip compatibility and ignored on write.
	RequestWords string `json:"request_words,omitempty"`
	// Unblocks, Followups, and FollowupOrigins are show's read-through projections,
	// accepted on apply for round-trip compatibility and ignored on write.
	Unblocks        []string        `json:"unblocks,omitempty"`
	Followups       json.RawMessage `json:"followups,omitempty"`
	FollowupOrigins json.RawMessage `json:"followup_origins,omitempty"`
	Checklists      json.RawMessage `json:"checklists,omitempty"`
	EditRevision    int             `json:"edit_revision,omitempty"`
	EditHistory     json.RawMessage `json:"edit_history,omitempty"`
	// Seat is the role of the work the item asks for — one of the seats in seat.go — and
	// never a model id. The backend policy maps the seat to a backend, and that backend
	// names its model, so changing which model fills a seat is a policy edit and touches no
	// item. Empty means the item asks for no seat; the planner then uses the tick's default
	// backend.
	Seat string `json:"seat,omitempty"`
	// SeatOverride is set when an operator named the seat with tillr-item edit --seat. It is
	// stored state, not a definition the plan writes, so it never travels in JSON.
	SeatOverride bool `json:"-"`
	// Prose is the version of the prose guide recorded by the document author.
	Prose            string `json:"prose,omitempty"`
	Workflow         string `json:"workflow"`
	SelectedWorkflow string `json:"selected_workflow,omitempty"`
	WorkflowSource   string `json:"workflow_source,omitempty"`
	// WorkflowArgs are the arguments the item's own workflow is bound with, for a workflow
	// whose top-level args a containing stage would otherwise supply (doc-triage@v1's
	// documents). Only the store carries them: a document block has no attribute for them,
	// so an item that has them is declared by its record (StoreDeclared).
	WorkflowArgs map[string]any `json:"workflow_args,omitempty"`
	// Topics is set by document sync to replace inherited frontmatter tags. Other producers
	// leave it nil and manage explicitly filed topics alongside their request.
	Topics       *[]string `json:"topics,omitempty"`
	JudgeMode    string    `json:"judge_mode"`
	IntakeSource string    `json:"intake_source,omitempty"`
	// RepairKind is accepted only to restate the kind the item already has. A record never
	// sets one: the loop's filing code does (ApplyFiledAsRepair).
	RepairKind       string `json:"repair_kind,omitempty"`
	RoadmapMilestone string `json:"roadmap_milestone,omitempty"`
	Category         string `json:"category,omitempty"`
	Express          bool   `json:"express"`
	Exclusive        bool   `json:"exclusive"`
	TrunkRepair      bool   `json:"trunk_repair"`
	DueAt            *int64 `json:"due_at,omitempty"`
	RecurIntervalMs  *int64 `json:"recur_interval_ms,omitempty"`
	// TimeoutMS is the item's own wall timeout for its write stages; 0 means none.
	TimeoutMS int64  `json:"timeout_ms,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
	EventSeq  int64  `json:"event_seq,omitempty"`
	Warning   string `json:"warning,omitempty"`
	// Questions and QuestionsSource are show's read-through of the design document
	// the item points at. They are never stored: the document is the only copy.
	Questions       []Question `json:"questions,omitempty"`
	QuestionsSource string     `json:"questions_source,omitempty"`
	// QuestionsStatus is known only after a successful index read. Unknown carries
	// QuestionsReason and must not be interpreted as a design with no questions.
	QuestionsStatus string `json:"questions_status,omitempty"`
	QuestionsReason string `json:"questions_reason,omitempty"`
}

// criterion is one acceptance criterion of an item.
type criterion struct {
	CriterionID   string                  `json:"criterion_id"`
	Text          string                  `json:"text"`
	State         string                  `json:"state"`
	ClaimClass    string                  `json:"claim_class"`
	LiveCheck     string                  `json:"live_check,omitempty"`
	Supersessions []CriterionSupersession `json:"supersessions,omitempty"`
}

// Apply is item's one record→row mapping: it validates the record, writes the rows
// it describes, appends the transition's event in the same transaction, and answers
// the record as stored. The write face and document sync both call it, so a
// fixture cannot construct a state the write face would reject (lanes §1, OQ-L2).
func Apply(ctx context.Context, tx *store.Tx, env record.Envelope) (record.Envelope, error) {
	return ApplyWithReceipt(ctx, tx, env, MoveReceipt{})
}

// SyncFiler names document sync as the filer of an item it first writes.
const SyncFiler = "sync"

// ApplyFiledBy is Apply for a producer that files items: the item.add event it writes
// for a new item records `filed_by`, and an operator's filing records hand-action kind 7.
func ApplyFiledBy(ctx context.Context, tx *store.Tx, env record.Envelope, by string) (record.Envelope, error) {
	return ApplyWithReceipt(ctx, tx, env, MoveReceipt{FiledBy: by})
}

// ApplyFiledWithSource is ApplyFiledBy for a producer that also stamps the door on creation.
func ApplyFiledWithSource(ctx context.Context, tx *store.Tx, env record.Envelope, by, intakeSource string) (record.Envelope, error) {
	return ApplyWithReceipt(ctx, tx, env, MoveReceipt{FiledBy: by, IntakeSource: intakeSource})
}

// ApplyFiledAsRepair files one of the loop's own repairs: it stamps the generated door and
// the repair kind the filing code names (cutoffadmission.ValidRepairKind). The kind is written
// only by this call, never by a record, so a repair that passes a milestone cutoff passes
// on a stored fact rather than on its name.
func ApplyFiledAsRepair(ctx context.Context, tx *store.Tx, env record.Envelope, by, repairKind string) (record.Envelope, error) {
	return ApplyWithReceipt(ctx, tx, env, MoveReceipt{FiledBy: by, IntakeSource: IntakeSourceGenerated, RepairKind: repairKind})
}

// readStoredRepairKind answers the repair kind stored on an existing item (” when none).
func readStoredRepairKind(r *store.Reader, id string) (string, error) {
	var kind string
	if err := r.QueryRow(`SELECT COALESCE(repair_kind, '') FROM items WHERE item_id = ?`, id).Scan(&kind); err != nil {
		return "", Internalf("reading the repair kind of %q: %v", id, err)
	}
	return kind, nil
}

// ApplyWithReceipt records an authorized finished-state move with its reason and actor.
func ApplyWithReceipt(ctx context.Context, tx *store.Tx, env record.Envelope, receipt MoveReceipt) (record.Envelope, error) {
	var payload itemPayload
	// show answers read-only fields derived from the store; apply ignores them so a
	// show record can be widened and applied back unchanged.
	payloadRaw := stripShowDerivedFields(env.Payload)
	// Read the whole value to retain the item id even when an unknown field sorts
	// before item_id. Only unknown fields must refuse a replay: ordinary typed
	// decoding errors keep their existing behavior after a replay miss.
	payloadErr := json.Unmarshal(payloadRaw, &payload)
	if field, unknown := unknownPayloadField(payloadRaw, reflect.TypeOf(payload)); unknown {
		return record.Envelope{}, Rejectionf("unknown-field", payload.ItemID,
			"item payload carries unknown field %q: this field is not stored", field)
	}

	// A replayed request answers the original result and writes nothing: the key is
	// the caller's statement that this is the same request, and a second write would
	// make the log say the transition happened twice.
	if env.IdempotencyKey != "" {
		stored, found, err := replay(ctx, tx, env.IdempotencyKey)
		if err != nil {
			return record.Envelope{}, err
		}
		if found {
			return stored, nil
		}
	}

	if payloadErr != nil {
		return record.Envelope{}, Usagef("reading the item payload: %v", payloadErr)
	}
	payload.Place = 0
	payload.RequestWords = ""
	payload.Unblocks = nil
	payload.Followups = nil
	payload.FollowupOrigins = nil
	for i := range payload.Criteria {
		payload.Criteria[i].Supersessions = nil
	}
	rawChecklists := payload.Checklists
	payload.Checklists = nil
	if payload.ItemID == "" {
		return record.Envelope{}, Usagef("an item.record needs an item_id")
	}
	if payload.IntakeSource != "" && !ValidIntakeSource(payload.IntakeSource) {
		return record.Envelope{}, Rejectionf("invalid-intake-source", payload.ItemID,
			"intake_source %q is not one of the allowed doors", payload.IntakeSource)
	}
	if receipt.IntakeSource != "" && !ValidIntakeSource(receipt.IntakeSource) {
		return record.Envelope{}, Internalf("invalid caller intake_source %q", receipt.IntakeSource)
	}
	if receipt.RepairKind != "" && (!cutoffadmission.ValidRepairKind(receipt.RepairKind) || receipt.IntakeSource != IntakeSourceGenerated) {
		return record.Envelope{}, Internalf("repair kind %q needs a known kind and intake_source %q", receipt.RepairKind, IntakeSourceGenerated)
	}
	if payload.Category != "" && !ValidCategory(payload.Category) {
		return record.Envelope{}, Rejectionf("invalid-category", payload.ItemID,
			"category %q is not one of feature, fix, doc, maintenance", payload.Category)
	}
	d, err := itemDefinition(tx.Reader())
	if err != nil {
		return record.Envelope{}, err
	}
	existing, err := itemExists(ctx, tx.Reader(), payload.ItemID)
	if err != nil {
		return record.Envelope{}, err
	}
	// The CLI apply face may only create rows with its own door. Restating the door an
	// existing item already has (as show does) is not a claim, so it passes.
	if receipt.ReserveApplyIntakeSource && payload.IntakeSource != "" && payload.IntakeSource != IntakeSourceApply {
		restatesStored := false
		if existing {
			restatesStored, err = restatesStoredIntakeSource(tx.Reader(), payload.ItemID, payload.IntakeSource)
			if err != nil {
				return record.Envelope{}, err
			}
		}
		if !restatesStored {
			return record.Envelope{}, Rejectionf("intake-source-reserved", payload.ItemID,
				"CLI apply cannot claim intake_source %q; only %q is allowed", payload.IntakeSource, IntakeSourceApply)
		}
	}
	checklistNames, appliedInput, err := parsePayloadChecklists(rawChecklists)
	if err != nil {
		return record.Envelope{}, err
	}
	var newChecklistRows []checklistCriterionRow
	if len(checklistNames) > 0 {
		loaded := receipt.Checklists
		if len(loaded) == 0 && receipt.Root != "" {
			loaded, err = ReadChecklists(receipt.Root, checklistNames)
			if err != nil {
				return record.Envelope{}, err
			}
		}
		if existing {
			storedApplied, err := readAppliedChecklists(tx.Reader(), payload.ItemID)
			if err != nil {
				return record.Envelope{}, err
			}
			if !appliedChecklistsMatch(storedApplied, loaded, appliedInput) {
				return record.Envelope{}, Rejectionf("checklist-immutable", payload.ItemID,
					"item %q is already stored and its checklists cannot be changed", payload.ItemID)
			}
		} else {
			if len(loaded) == 0 {
				return record.Envelope{}, Usagef("item %q names checklists %v without loaded checklist definitions", payload.ItemID, checklistNames)
			}
			payload.Criteria, newChecklistRows, err = expandApplyChecklists(payload.Criteria, loaded)
			if err != nil {
				return record.Envelope{}, err
			}
		}
	}
	effectiveKind := payload.Kind
	if effectiveKind == "" && existing {
		if stored, _, readErr := readStoredItem(tx.Reader(), payload.ItemID); readErr == nil {
			effectiveKind = stored.Kind
		}
	}
	if defaultCriteria := d.DefaultCriteriaFor(effectiveKind); len(payload.Criteria) == 0 && len(defaultCriteria) > 0 {
		payload.Criteria = make([]criterion, len(defaultCriteria))
		for i, dc := range defaultCriteria {
			payload.Criteria[i] = criterion{
				CriterionID: dc.CriterionID,
				Text:        dc.Text,
				ClaimClass:  dc.ClaimClass,
			}
		}
	}
	if err := checkCriteria(payload.ItemID, payload.Criteria); err != nil {
		return record.Envelope{}, err
	}
	criteria, err := carryCriteria(tx.Reader(), payload.ItemID, payload.Criteria)
	if err != nil {
		return record.Envelope{}, err
	}
	payload.Criteria = criteria
	from := ""
	payload.CloseReason, payload.ClosedAt, payload.ClosedBy, payload.ClosedFrom = "", "", "", ""
	payload.LifecycleReason, payload.LifecycleBy, payload.ResolvesVia = "", "", ""
	payload.Finding = nil
	filedBy := strings.TrimSpace(receipt.FiledBy)
	if filedBy == "" {
		filedBy = strings.TrimSpace(payload.FiledBy)
	}
	dedupKey := strings.TrimSpace(receipt.DedupKey)
	if dedupKey == "" {
		dedupKey = strings.TrimSpace(payload.DedupKey)
	}
	incidentClass := strings.TrimSpace(receipt.IncidentClass)
	if incidentClass == "" {
		incidentClass = strings.TrimSpace(payload.IncidentClass)
	}
	payload.FiledBy, payload.HandAction, payload.DedupKey, payload.IncidentClass = "", 0, "", ""
	var storedAllowedPaths []string
	var storedDueAt, storedRecurIntervalMs *int64
	var storedItemPayload itemPayload
	var storedAt time.Time
	if existing {
		storedItemPayload, storedAt, err = readStoredItem(tx.Reader(), payload.ItemID)
		if err != nil {
			return record.Envelope{}, err
		}
		if payload.IntakeSource != "" {
			effectiveStoredSource := storedItemPayload.IntakeSource
			if effectiveStoredSource == "" {
				effectiveStoredSource, err = ResolveIntakeSource(tx.Reader(), payload.ItemID)
				if err != nil {
					return record.Envelope{}, err
				}
			}
			if payload.IntakeSource != effectiveStoredSource {
				return record.Envelope{}, Rejectionf("intake-source-immutable", payload.ItemID,
					"item %q already has intake_source %q and cannot be changed to %q", payload.ItemID, effectiveStoredSource, payload.IntakeSource)
			}
		}
		if payload.IntakeSource == "" || storedItemPayload.IntakeSource == "" {
			payload.IntakeSource = storedItemPayload.IntakeSource
		}
		storedAllowedPaths = storedItemPayload.AllowedPaths
		storedDueAt = storedItemPayload.DueAt
		storedRecurIntervalMs = storedItemPayload.RecurIntervalMs
		if !hasPayloadField(env.Payload, "rank") {
			payload.Rank = storedItemPayload.Rank
		}
		if !hasPayloadField(env.Payload, "roadmap_milestone") &&
			receipt.FiledBy != SyncFiler && receipt.By != "tillr-item/sync" &&
			receipt.IntakeSource != IntakeSourceSyncPlan && receipt.IntakeSource != IntakeSourceSyncDesign && receipt.IntakeSource != IntakeSourceSyncBlock {
			payload.RoadmapMilestone = storedItemPayload.RoadmapMilestone
		}
		if !hasPayloadField(env.Payload, "category") &&
			receipt.FiledBy != SyncFiler && receipt.By != "tillr-item/sync" &&
			receipt.IntakeSource != IntakeSourceSyncPlan && receipt.IntakeSource != IntakeSourceSyncDesign && receipt.IntakeSource != IntakeSourceSyncBlock {
			payload.Category = storedItemPayload.Category
		}
		if !hasPayloadField(env.Payload, "shared_paths") {
			payload.SharedPaths = storedItemPayload.SharedPaths
		}
		if !hasPayloadField(env.Payload, "due_at") {
			payload.DueAt = storedItemPayload.DueAt
		}
		if !hasPayloadField(env.Payload, "recur_interval_ms") {
			payload.RecurIntervalMs = storedItemPayload.RecurIntervalMs
		}
		if !hasPayloadField(env.Payload, "timeout_ms") {
			payload.TimeoutMS = storedItemPayload.TimeoutMS
		}
		from = storedItemPayload.State
		if err := checkSplitMove(d, payload.ItemID, storedItemPayload.WaitingOn, payload.State); err != nil {
			return record.Envelope{}, err
		}
		payload.CloseReason, payload.ClosedAt, payload.ClosedBy, payload.ClosedFrom = storedItemPayload.CloseReason, storedItemPayload.ClosedAt, storedItemPayload.ClosedBy, storedItemPayload.ClosedFrom
		payload.LifecycleReason, payload.LifecycleBy, payload.ResolvesVia = storedItemPayload.LifecycleReason, storedItemPayload.LifecycleBy, storedItemPayload.ResolvesVia
		payload.Finding = storedItemPayload.Finding
	} else {
		if payload.IntakeSource == "" && receipt.IntakeSource != "" {
			payload.IntakeSource = receipt.IntakeSource
		}
		if payload.IntakeSource != "" && !d.AllowsIntakeSource(payload.IntakeSource) {
			return record.Envelope{}, Rejectionf("intake-source-not-allowed", payload.ItemID,
				"charter %q does not allow creating items with intake_source %q (accepted commands: %s; allowed intake_sources: %s)",
				d.Name, payload.IntakeSource, acceptedIntakeCommands(d.IntakeSources), strings.Join(d.IntakeSources, ", "))
		}
	}
	// A record never sets a repair kind: it may restate the one the item already has. The
	// loop's filing code passes its kind beside the record (ApplyFiledAsRepair), and an
	// item keeps the kind it has, so a kind is written once.
	storedRepairKind := ""
	if existing {
		storedRepairKind, err = readStoredRepairKind(tx.Reader(), payload.ItemID)
		if err != nil {
			return record.Envelope{}, err
		}
	}
	if payload.RepairKind != "" && payload.RepairKind != storedRepairKind {
		return record.Envelope{}, Rejectionf("repair-kind-reserved", payload.ItemID,
			"only the loop's filing code sets repair_kind; item %q has repair kind %q and the record claims %q", payload.ItemID, storedRepairKind, payload.RepairKind)
	}
	payload.RepairKind = ""
	repairKindWrite := ""
	if receipt.RepairKind != "" {
		door := payload.IntakeSource
		if existing {
			door = storedItemPayload.IntakeSource
		}
		switch {
		case door == IntakeSourceGenerated:
			repairKindWrite = receipt.RepairKind
		case !existing:
			return record.Envelope{}, Internalf("repair kind %q needs intake_source %q, not %q", receipt.RepairKind, IntakeSourceGenerated, door)
		}
	}
	if len(d.Kinds) == 0 {
		if payload.Kind != "" {
			return record.Envelope{}, Rejectionf("kind-not-declared", payload.ItemID,
				"item %q cannot declare kind %q: definition %q declares no kinds", payload.ItemID, payload.Kind, d.Name)
		}
	} else {
		if existing && storedItemPayload.Kind != "" {
			if payload.Kind == "" {
				if hasPayloadField(env.Payload, "kind") {
					if d.DefaultKind != "" && d.DefaultKind != storedItemPayload.Kind {
						return record.Envelope{}, Rejectionf("kind-immutable", payload.ItemID,
							"item %q already has kind %q and cannot be changed to %q", payload.ItemID, storedItemPayload.Kind, d.DefaultKind)
					}
					if d.DefaultKind == "" {
						return record.Envelope{}, Rejectionf("kind-required", payload.ItemID,
							"item %q needs a kind for definition %q", payload.ItemID, d.Name)
					}
				}
				payload.Kind = storedItemPayload.Kind
			} else {
				if _, ok := d.LifecycleFor(payload.Kind); !ok {
					return record.Envelope{}, Rejectionf("kind-unknown", payload.ItemID,
						"item %q has unknown kind %q for definition %q", payload.ItemID, payload.Kind, d.Name)
				}
				if payload.Kind != storedItemPayload.Kind {
					return record.Envelope{}, Rejectionf("kind-immutable", payload.ItemID,
						"item %q already has kind %q and cannot be changed to %q", payload.ItemID, storedItemPayload.Kind, payload.Kind)
				}
			}
		} else {
			if payload.Kind == "" {
				if d.DefaultKind == "" {
					return record.Envelope{}, Rejectionf("kind-required", payload.ItemID,
						"item %q needs a kind for definition %q", payload.ItemID, d.Name)
				}
				payload.Kind = d.DefaultKind
			}
			if _, ok := d.LifecycleFor(payload.Kind); !ok {
				return record.Envelope{}, Rejectionf("kind-unknown", payload.ItemID,
					"item %q has unknown kind %q for definition %q", payload.ItemID, payload.Kind, d.Name)
			}
		}
	}
	lc, ok := d.LifecycleFor(payload.Kind)
	if !ok {
		return record.Envelope{}, Rejectionf("kind-unknown", payload.ItemID,
			"item %q has unknown kind %q for definition %q", payload.ItemID, payload.Kind, d.Name)
	}
	if existing {
		// carryCriteria runs first so its existing refusals keep their names,
		// including when a record also tries to reopen or rename the item.
		if lc.IsFinished(from) && from != lc.Closed && from == payload.State {
			comparison := payload
			if !sameTerminalDefinition(storedItemPayload, comparison) {
				return record.Envelope{}, terminalRejection(payload.ItemID, from)
			}
			if payload.Rank == storedItemPayload.Rank {
				return envelopeOf(RecordKind, "item-"+payload.ItemID, storedAt, storedItemPayload)
			}
		}
	}
	if err := checkAllowedPaths(payload.ItemID, payload.AllowedPaths); err != nil {
		return record.Envelope{}, err
	}
	if !existing || hasPayloadField(env.Payload, "shared_paths") {
		if err := checkSharedPaths(payload.ItemID, payload.SharedPaths, receipt.DenyList); err != nil {
			return record.Envelope{}, err
		}
	}
	pathsToCheck := payload.AllowedPaths
	if existing {
		pathsToCheck = addedAllowedPaths(storedAllowedPaths, payload.AllowedPaths)
	}
	if err := receipt.DenyList.CheckPaths(payload.ItemID, pathsToCheck); err != nil {
		return record.Envelope{}, err
	}
	if err := checkRank(payload.ItemID, payload.Rank); err != nil {
		return record.Envelope{}, err
	}
	if payload.JudgeMode != "" && payload.JudgeMode != "agent" {
		return record.Envelope{}, Rejectionf("invalid-judge", payload.ItemID, "judge mode must be agent or absent")
	}
	if err := checkSeat(payload.ItemID, payload.Seat); err != nil {
		return record.Envelope{}, err
	}
	if err := checkScheduleValues(payload.ItemID, payload.DueAt, payload.RecurIntervalMs); err != nil {
		return record.Envelope{}, err
	}
	if err := checkTimeoutMS(payload.ItemID, payload.TimeoutMS); err != nil {
		return record.Envelope{}, err
	}
	scheduleChanged := (!existing && (payload.DueAt != nil || payload.RecurIntervalMs != nil)) ||
		(existing && (!equalInt64Ptr(storedDueAt, payload.DueAt) || !equalInt64Ptr(storedRecurIntervalMs, payload.RecurIntervalMs)))
	if scheduleChanged && !isScheduleAuthority(receipt.By) {
		return record.Envelope{}, Rejectionf("schedule-authority", payload.ItemID,
			"only owner or whale may set, change, or clear schedule fields (got %q)", receipt.By)
	}
	workflowArgs, err := encodeWorkflowArgs(payload)
	if err != nil {
		return record.Envelope{}, err
	}
	if d.Name == definition.GitLeanName && lc.IsFinished(from) && from != lc.Closed && from != payload.State {
		// A record carries no receipt, so it never moves a finished item: the one listed
		// move out of landed (a reverted landing's return) goes through the state face.
		return record.Envelope{}, terminalRejection(payload.ItemID, from)
	}
	if err := checkState(d, lc, payload.ItemID, payload.State); err != nil {
		return record.Envelope{}, err
	}
	if d.Name != definition.GitLeanName {
		if err := checkMove(d, lc, payload.ItemID, from, payload.State, receipt); err != nil {
			return record.Envelope{}, err
		}
	}
	if err := checkClosedTransition(lc, payload.ItemID, from, payload.State, true); err != nil {
		return record.Envelope{}, err
	}
	if err := checkMove(d, lc, payload.ItemID, from, payload.State, receipt); err != nil {
		return record.Envelope{}, err
	}
	if d.Name == definition.GitLeanName && existing && from != payload.State && payload.State == "landed" {
		if err := checkLandedCriteria(payload.ItemID, payload.Criteria); err != nil {
			return record.Envelope{}, err
		}
	}
	if err := checkTerminalEvidence(tx.Reader(), d, payload.ItemID, from, payload.State, receipt); err != nil {
		return record.Envelope{}, err
	}
	if existing && from != payload.State && payload.State == "resolved-elsewhere" {
		if err := refuseClaimedLanding(tx.Reader(), payload.ItemID, payload.State); err != nil {
			return record.Envelope{}, err
		}
	}
	if existing && from != payload.State {
		if err := checkStateReceipt(tx.Reader(), lc, payload.ItemID, from, payload.State, receipt); err != nil {
			return record.Envelope{}, err
		}
		if lc.IsFinished(payload.State) {
			payload.LifecycleReason, payload.LifecycleBy, payload.ResolvesVia = receipt.Reason, receipt.By, receipt.ResolvesVia
		} else if lc.IsFinished(from) {
			payload.LifecycleReason, payload.LifecycleBy, payload.ResolvesVia = "", "", ""
		}
	}
	allowedPaths, err := encodeAllowedPaths(payload.AllowedPaths)
	if err != nil {
		return record.Envelope{}, err
	}
	sharedPaths, err := encodeSharedPaths(payload.SharedPaths)
	if err != nil {
		return record.Envelope{}, err
	}
	if payload.Category == "" {
		classifyPayload := payload
		classifyPayload.FiledBy = filedBy
		if classifyPayload.FiledBy == "" && existing {
			filer, err := RequestFiler(tx.Reader(), payload.ItemID)
			if err != nil {
				return record.Envelope{}, err
			}
			classifyPayload.FiledBy = filer
		}
		payload.Category = ClassifyCategory(classifyPayload)
	}
	if !existing {
		insertState := payload.State
		initialState := ""
		if len(lc.States) > 0 {
			initialState = lc.States[0]
		} else if lc.Ready != "" {
			initialState = lc.Ready
		}
		needsMove := insertState != initialState && insertState != lc.Ready
		if needsMove && initialState != "" {
			insertState = initialState
		}
		if _, err := tx.Exec(
			`INSERT INTO items (item_id, title, kind, body_ref, task, state, design_doc, updated_at, allowed_paths, shared_paths, rank, roadmap_file, rank_before, seat, prose, workflow, workflow_args, judge_mode, intake_source, roadmap_milestone, category, express, exclusive, trunk_repair, repair_kind, due_at, recur_interval_ms, timeout_ms)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			payload.ItemID, payload.Title, payload.Kind, payload.BodyRef, payload.Task, insertState, payload.DesignDoc, env.CreatedAt.UnixMilli(),
			allowedPaths, sharedPaths, payload.Rank, payload.RoadmapFile, payload.RankBefore, payload.Seat, payload.Prose, payload.Workflow, workflowArgs, payload.JudgeMode, payload.IntakeSource, payload.RoadmapMilestone, payload.Category, payload.Express, payload.Exclusive, payload.TrunkRepair,
			repairKindWrite, nullableInt64(payload.DueAt), nullableInt64(payload.RecurIntervalMs), payload.TimeoutMS,
		); err != nil {
			return record.Envelope{}, Internalf("writing the item: %v", err)
		}
		if needsMove {
			if _, err := tx.Exec(`UPDATE items SET state = ?, generation = generation + 1 WHERE item_id = ?`, payload.State, payload.ItemID); err != nil {
				return record.Envelope{}, Internalf("writing the item: %v", err)
			}
		}
	} else {
		if _, err := tx.Exec(
			`UPDATE items SET
			   title = ?, kind = ?, body_ref = ?, task = ?, state = ?,
			   design_doc = ?, updated_at = ?,
			   allowed_paths = ?, shared_paths = ?, rank = ?, roadmap_file = ?, rank_before = ?, seat = ?, prose = ?, workflow = ?, workflow_args = ?, judge_mode = ?, roadmap_milestone = ?, category = ?, express = ?, exclusive = ?, trunk_repair = ?,
			   repair_kind = CASE WHEN repair_kind = '' THEN ? ELSE repair_kind END,
			   due_at = ?, recur_interval_ms = ?, timeout_ms = ?,
			   waiting_on = CASE WHEN ? IN (?, ?) THEN waiting_on ELSE '' END,
			   underlying_state = CASE WHEN ? IN (?, ?) THEN underlying_state ELSE '' END,
			   lifecycle_reason = ?, lifecycle_by = ?, resolves_via = ?,
			   generation = CASE WHEN state IS NOT ? THEN generation + 1 ELSE generation END
			 WHERE item_id = ?`,
			payload.Title, payload.Kind, payload.BodyRef, payload.Task, payload.State,
			payload.DesignDoc, env.CreatedAt.UnixMilli(),
			allowedPaths, sharedPaths, payload.Rank, payload.RoadmapFile, payload.RankBefore, payload.Seat, payload.Prose, payload.Workflow, workflowArgs, payload.JudgeMode, payload.RoadmapMilestone, payload.Category, payload.Express, payload.Exclusive, payload.TrunkRepair,
			repairKindWrite, nullableInt64(payload.DueAt), nullableInt64(payload.RecurIntervalMs), payload.TimeoutMS,
			payload.State, lc.Blocked, lc.Closed,
			payload.State, lc.Blocked, lc.Closed,
			payload.LifecycleReason, payload.LifecycleBy, payload.ResolvesVia,
			payload.State,
			payload.ItemID,
		); err != nil {
			return record.Envelope{}, Internalf("writing the item: %v", err)
		}
	}
	if len(payload.After) > 0 {
		existingAfter := map[string]bool{}
		if existing {
			_, prevAfter, err := readEdges(tx.Reader(), payload.ItemID)
			if err != nil {
				return record.Envelope{}, err
			}
			for _, t := range prevAfter {
				existingAfter[t] = true
			}
		}
		for _, target := range payload.After {
			if !existingAfter[target] {
				return record.Envelope{}, Rejectionf("edge-after-retired", payload.ItemID,
					"item %q cannot add ordering-only after edge %q: after edges are retired; use blocked_by", payload.ItemID, target)
			}
		}
	}
	if err := replaceCriteria(ctx, tx, payload); err != nil {
		return record.Envelope{}, err
	}
	if payload.Topics != nil {
		topics, topicErr := NormalizeTopics(*payload.Topics)
		if topicErr != nil {
			return record.Envelope{}, topicErr
		}
		if err := ReplaceItemTopics(ctx, tx, payload.ItemID, topics); err != nil {
			return record.Envelope{}, err
		}
	}
	for _, row := range newChecklistRows {
		if _, err := tx.Exec(
			`INSERT INTO item_checklist_criteria (item_id, criterion_id, checklist_name, checklist_sha256, step_index, step_id) VALUES (?, ?, ?, ?, ?, ?)`,
			payload.ItemID, row.CriterionID, row.ChecklistName, row.ChecklistSHA256, row.StepIndex, row.StepID,
		); err != nil {
			return record.Envelope{}, Internalf("saving checklist provenance for %s %s: %v", payload.ItemID, row.CriterionID, err)
		}
	}
	if err := replaceEdges(ctx, tx, payload); err != nil {
		return record.Envelope{}, err
	}

	if payload.WaitingOn, payload.UnderlyingState, err = ReadWaitingOn(tx.Reader(), payload.ItemID); err != nil {
		return record.Envelope{}, err
	}
	payload.UpdatedAt = env.CreatedAt.UTC().Format(time.RFC3339)
	if !existing {
		payload.FiledBy = filedBy
		payload.DedupKey = dedupKey
		payload.IncidentClass = incidentClass
		payload.HandAction = int(handaction.For(filedBy, receipt.HandAction, handaction.FileReadyWork))
	}
	if existing && from != payload.State && lc.IsFinished(payload.State) {
		payload.HandAction = int(handaction.For(receipt.By, receipt.HandAction, FinishHandAction(payload.State, receipt)))
	}
	var eventPayload any = payload
	if from != payload.State && lc.IsFinished(from) {
		eventPayload = lifecycleEvent(payload, "state", receipt.Reason, receipt.By)
	}
	body, err := json.Marshal(eventPayload)
	if err != nil {
		return record.Envelope{}, Internalf("encoding the stored record: %v", err)
	}
	payload.FiledBy, payload.HandAction, payload.DedupKey, payload.IncidentClass = "", 0, "", ""
	kind := AddKind
	if existing {
		kind = UpdateKind
		if body, err = stripAllowedPathsFromUpdateJSON(body); err != nil {
			return record.Envelope{}, Internalf("compacting the %s event: %v", kind, err)
		}
	}
	seq, err := tx.Append(event.Event{
		Kind:       kind,
		ObjectType: "item",
		ObjectID:   &payload.ItemID,
		Payload:    body,
		At:         env.CreatedAt,
	})
	if err != nil {
		return record.Envelope{}, Internalf("appending the %s event: %v", kind, err)
	}
	// The row records the sequence of the event that last wrote it, so show answers the
	// echo's event_seq from the row rather than by reading the log.
	payload.EventSeq = seq
	if _, err := tx.Exec(`UPDATE items SET event_seq = ? WHERE item_id = ?`, seq, payload.ItemID); err != nil {
		return record.Envelope{}, Internalf("recording the event sequence: %v", err)
	}
	stored, err := json.Marshal(payload)
	if err != nil {
		return record.Envelope{}, Internalf("encoding the stored record: %v", err)
	}
	env.Payload = stored
	if env.IdempotencyKey != "" {
		// The ledger holds the whole echo, not just its payload: a replay answers the
		// record the first request produced, envelope included.
		recorded, err := json.Marshal(env)
		if err != nil {
			return record.Envelope{}, Internalf("encoding the replayed record: %v", err)
		}
		if _, err := tx.Exec(
			`INSERT INTO item_requests (idempotency_key, record) VALUES (?, ?)`,
			env.IdempotencyKey, string(recorded),
		); err != nil {
			return record.Envelope{}, Internalf("recording the idempotency key: %v", err)
		}
	}
	return env, nil
}

// showDerivedFields are the top-level keys `show` adds to an item record from the store.
// None is a stored payload field, so apply drops them before checking for unknown fields.
var showDerivedFields = map[string]bool{
	"mechanic_readings":  true,
	"linked_alerts":      true,
	"node_outputs":       true,
	"graph_completed":    true,
	"dependency_notices": true,
	"amendments":         true,
	"rewrite_calls":      true,
	"filing_read":        true,
	"deferral_summary":   true,
	"deferred_from":      true,
	"amendment_gaps":     true,
	"left_undone":        true,
}

// stripShowDerivedFields returns raw without the top-level show-derived keys. It keeps
// every other member's bytes and every occurrence of a repeated key, so the unknown-field
// check still sees them. Anything that is not a JSON object is returned unchanged, for
// typed decoding to judge.
func stripShowDerivedFields(raw json.RawMessage) json.RawMessage {
	// Only a complete JSON value is stripped; malformed or trailing input is left for
	// the typed decoding to reject, as it was before show-derived fields were ignored.
	if !json.Valid(raw) {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return raw
	}
	var out bytes.Buffer
	out.WriteByte('{')
	kept, stripped := 0, false
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return raw
		}
		key, ok := token.(string)
		if !ok {
			return raw
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return raw
		}
		if showDerivedFields[key] {
			stripped = true
			continue
		}
		name, err := json.Marshal(key)
		if err != nil {
			return raw
		}
		if kept > 0 {
			out.WriteByte(',')
		}
		out.Write(name)
		out.WriteByte(':')
		out.Write(value)
		kept++
	}
	if !stripped {
		return raw
	}
	out.WriteByte('}')
	return out.Bytes()
}

// restatesStoredIntakeSource reports whether want is the door the stored item already has.
func restatesStoredIntakeSource(r *store.Reader, id, want string) (bool, error) {
	stored, _, err := readStoredItem(r, id)
	if err != nil {
		return false, err
	}
	effective := stored.IntakeSource
	if effective == "" {
		effective, err = ResolveIntakeSource(r, id)
		if err != nil {
			return false, err
		}
	}
	return want == effective, nil
}

// unknownPayloadField checks names independently of value types: a type error in a
// known field must not mask an unknown field later in the same replayed request.
// The JSON tags on the payload type are the vocabulary, including nested structs;
// a second hand-maintained field list would drift as producers gain fields.
func unknownPayloadField(raw json.RawMessage, shape reflect.Type) (string, bool) {
	for shape.Kind() == reflect.Pointer {
		shape = shape.Elem()
	}
	switch shape.Kind() {
	case reflect.Struct:
		dec := json.NewDecoder(bytes.NewReader(raw))
		if token, err := dec.Token(); err != nil || token != json.Delim('{') {
			return "", false // Typed decoding owns malformed values, after replay.
		}
		// Inspect every occurrence, not a map's last value for each key: a second
		// criteria array must not erase an unknown field in the first one.
		for dec.More() {
			token, err := dec.Token()
			if err != nil {
				return "", false
			}
			key, ok := token.(string)
			if !ok {
				return "", false
			}
			var value json.RawMessage
			if err := dec.Decode(&value); err != nil {
				return "", false
			}
			var fieldType reflect.Type
			for i := 0; i < shape.NumField(); i++ {
				field := shape.Field(i)
				name := strings.Split(field.Tag.Get("json"), ",")[0]
				if name == "" {
					name = field.Name
				}
				// Like encoding/json, accept case-insensitive spellings of known keys.
				if field.IsExported() && name != "-" && strings.EqualFold(key, name) {
					fieldType = field.Type
					break
				}
			}
			if fieldType == nil {
				return key, true
			}
			if name, unknown := unknownPayloadField(value, fieldType); unknown {
				return name, true
			}
		}
	case reflect.Slice, reflect.Array:
		var entries []json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			return "", false
		}
		for _, entry := range entries {
			if name, unknown := unknownPayloadField(entry, shape.Elem()); unknown {
				return name, true
			}
		}
	}
	return "", false
}

// hasPayloadField reports whether the top-level JSON object in raw declares key
// (matching encoding/json's case-insensitive key lookup).
func hasPayloadField(raw json.RawMessage, target string) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return false
		}
		key, ok := token.(string)
		if !ok {
			return false
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return false
		}
		if strings.EqualFold(key, target) {
			return true
		}
	}
	return false
}

// sameTerminalDefinition compares the fields Apply writes, not read-through questions or
// store-owned timestamps and lifecycle metadata. Criteria and blockers are stored
// by id, so presenting those lists in another order does not change the item.
func sameTerminalDefinition(a, b itemPayload) bool {
	ac, bc := slices.Clone(a.Criteria), slices.Clone(b.Criteria)
	slices.SortFunc(ac, func(a, b criterion) int { return strings.Compare(a.CriterionID, b.CriterionID) })
	slices.SortFunc(bc, func(a, b criterion) int { return strings.Compare(a.CriterionID, b.CriterionID) })
	ab, bb := slices.Clone(a.BlockedBy), slices.Clone(b.BlockedBy)
	slices.Sort(ab)
	slices.Sort(bb)
	aa, ba := slices.Clone(a.After), slices.Clone(b.After)
	slices.Sort(aa)
	slices.Sort(ba)
	return a.State == b.State && a.Title == b.Title && a.Kind == b.Kind && a.BodyRef == b.BodyRef && a.Task == b.Task &&
		a.DesignDoc == b.DesignDoc && a.Rank == b.Rank && a.Seat == b.Seat &&
		a.Prose == b.Prose && a.Workflow == b.Workflow && sameWorkflowArgs(a, b) && a.JudgeMode == b.JudgeMode && a.IntakeSource == b.IntakeSource && a.RoadmapMilestone == b.RoadmapMilestone && a.Category == b.Category && a.Express == b.Express && a.Exclusive == b.Exclusive && a.TrunkRepair == b.TrunkRepair &&
		a.TimeoutMS == b.TimeoutMS && equalInt64Ptr(a.DueAt, b.DueAt) && equalInt64Ptr(a.RecurIntervalMs, b.RecurIntervalMs) &&
		slices.EqualFunc(ac, bc, func(x, y criterion) bool {
			return x.CriterionID == y.CriterionID && x.Text == y.Text && x.State == y.State &&
				x.ClaimClass == y.ClaimClass && x.LiveCheck == y.LiveCheck && slices.Equal(x.Supersessions, y.Supersessions)
		}) &&
		slices.Equal(ab, bb) && slices.Equal(aa, ba) && slices.Equal(a.AllowedPaths, b.AllowedPaths) &&
		slices.Equal(a.SharedPaths, b.SharedPaths)
}

// replay answers the record a request with this key already produced, and false when
// the key is new.
func replay(ctx context.Context, tx *store.Tx, key string) (record.Envelope, bool, error) {
	var stored string
	err := tx.Reader().QueryRow(`SELECT record FROM item_requests WHERE idempotency_key = ?`, key).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return record.Envelope{}, false, nil
	}
	if err != nil {
		return record.Envelope{}, false, Internalf("reading the idempotency key: %v", err)
	}
	var env record.Envelope
	if err := json.Unmarshal([]byte(stored), &env); err != nil {
		return record.Envelope{}, false, Internalf("reading the stored record: %v", err)
	}
	return env, true, nil
}

// carryCriteria answers the criteria as this record will store them. An edit replaces
// an item's criteria wholesale (replaceCriteria), so the rows the store already holds
// are the only record of what was presented before; this is where an edit is compared
// with them, before any row is written.
//
// Two freezes ride that one comparison, and both answer "may this edit move something a
// judge has already been shown":
//
//   - state: criterion state moves only on an item.verdict (docs/reference/board-utilities.md;
//     D-UT16), so an edit
//     that presents a different state is refused by name rather than overwriting it. A
//     record that states no state is asking for the text alone, and the stored state
//     stands.
//   - text: a criterion that has been presented is frozen as to its text and may not be
//     dropped. It may be kept as it stands, or appended after; rewriting it would make a
//     verdict that names its text stop meaning what it said (D-UT16: frozen criterion
//     text "cannot be rewritten through `item apply` (append only)").
//
// "Presented" is read from the state column, because that is the only per-criterion fact
// this store holds besides the text: the row has no presented-at column, and no event
// marks a criterion's first store. The event log's item.verdict understates presentation
// — a criterion written already carrying a state (the seed materializer and the test
// fixtures do exactly that) has no verdict event while its text is the text a judge will
// read. A non-empty state says the criterion arrived carrying a judgement or can acquire
// one, and it cannot lie as a freeze signal, because nothing in this utility writes a
// stored state back to empty: this function only ever carries a non-empty stored state
// forward, and RecordVerdict only writes one of the four verdicts. The freeze is
// therefore monotone — no edit can clear a state in order to unfreeze the text. A
// criterion stored with an empty state was never presented with one, so there is nothing
// to free and its text stays editable.
func carryCriteria(r *store.Reader, itemID string, criteria []criterion) ([]criterion, error) {
	stored, err := readCriteria(r, itemID)
	if err != nil {
		return nil, err
	}
	if err := checkClaimMoves(itemID, stored, criteria); err != nil {
		return nil, err
	}
	presented := make(map[string]criterion, len(stored))
	for _, c := range stored {
		presented[c.CriterionID] = c
	}
	kept := make(map[string]bool, len(criteria))
	for _, c := range criteria {
		kept[c.CriterionID] = true
	}
	// A criterion the store holds and this record omits is not an edit of it at all:
	// replaceCriteria would delete the row a verdict was recorded against.
	for _, c := range stored {
		if c.State == "" || kept[c.CriterionID] {
			continue
		}
		return nil, Rejectionf("criterion-frozen", itemID,
			"criterion %q of item %q is frozen and this edit omits it: a presented criterion stays on the item, so keep it as the store holds it and record the change as a new criterion appended after it",
			c.CriterionID, itemID)
	}
	carried := make([]criterion, len(criteria))
	for i, c := range criteria {
		held, known := presented[c.CriterionID]
		if !known {
			carried[i] = c
			continue
		}
		// A record that states no criterion state is asking for the text alone, so the
		// stored state stands; a record that states a different one is asking for a
		// state change this writer does not make.
		if c.State != "" && c.State != held.State {
			return nil, Rejectionf("criterion-state", itemID,
				"criterion %q is %q in the store and this edit presents %q: a criterion's state moves only on an item.verdict",
				c.CriterionID, held.State, c.State)
		}
		if held.State != "" && c.Text != held.Text {
			return nil, Rejectionf("criterion-frozen", itemID,
				"criterion %q of item %q is frozen as %q and this edit presents %q: a presented criterion's text does not move, so keep it as the store holds it and record the change as a new criterion appended after it",
				c.CriterionID, itemID, held.Text, c.Text)
		}
		c.State = held.State
		carried[i] = c
	}
	return carried, nil
}

// checkSeat refuses a seat outside the item model's vocabulary (seat.go). An empty seat is
// legal: it is the item asking for no seat, and the planner then uses the tick's default
// backend. Apply checks only the name's shape; the planner checks the backend policy.
func checkSeat(itemID, seat string) error {
	if seat == "" || ValidSeatName(seat) {
		return nil
	}
	return Usagef("item %q: "+invalidSeatName, itemID, seat)
}

// checkCriteria refuses a criterion id that appears twice: the table's primary key
// would refuse it too, but as a write failure rather than as the rule it breaks.
func checkCriteria(itemID string, criteria []criterion) error {
	seen := make(map[string]bool, len(criteria))
	for i := range criteria {
		c := &criteria[i]
		if c.ClaimClass == "" {
			c.ClaimClass = ClaimVerification
		}
		if err := validateClaimClass(c.ClaimClass, itemID); err != nil {
			return err
		}
		if c.ClaimClass == ClaimVerification && ownerCriterion.MatchString(c.Text) {
			return Rejectionf("owner-criterion-untyped", itemID,
				"criterion %q records an owner decision but is verification-only: declare its claim class", c.CriterionID)
		}
		if c.CriterionID == "" {
			return Usagef("a criterion needs a criterion_id")
		}
		if seen[c.CriterionID] {
			return Rejectionf("criterion-duplicate", itemID, "criterion %q appears twice", c.CriterionID)
		}
		seen[c.CriterionID] = true
	}
	return nil
}

// checkAllowedPaths refuses a fence that fences nothing. An item naming no paths has no
// fence and is stored as such: staging is where a run needs one, so the absence is staged
// against rather than forbidden here. A wildcard, an absolute path or a path leaving the
// repository is refused in the store instead of at staging, because a stored `*` reads
// like a fence every later reader would trust.
func checkAllowedPaths(itemID string, paths []string) error {
	for _, path := range paths {
		switch {
		case path == "":
			return Rejectionf("fence-wildcard", itemID, "allowed_paths carries an empty entry: a fence is a list of repo-relative path prefixes, and an empty one is not a path")
		case strings.Contains(path, "*") || strings.Contains(path, "?"):
			return Rejectionf("fence-wildcard", itemID, "allowed_paths carries %q: a wildcard makes the fence admit paths it does not name, so a fence is spelled as path prefixes and never as a pattern", path)
		case path == "/" || path == "." || path == "..":
			return Rejectionf("fence-wildcard", itemID, "allowed_paths carries %q: it names the whole tree (or its parent) instead of a fence", path)
		case strings.HasPrefix(path, "/"):
			return Rejectionf("fence-wildcard", itemID, "allowed_paths carries the absolute path %q: a fence is repo-relative, so it means the same thing in every worktree", path)
		case strings.HasPrefix(path, "../") || strings.HasPrefix(path, "./"):
			return Rejectionf("fence-wildcard", itemID, "allowed_paths carries %q: a fence path is a plain repo-relative prefix, not a traversal", path)
		}
		cleaned := pathpkg.Clean(filepath.ToSlash(path))
		if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
			return Rejectionf("fence-wildcard", itemID, "allowed_paths carries %q: a fence path is a plain repo-relative prefix, not a traversal", path)
		}
	}
	return nil
}

// encodeAllowedPaths is the column's value: the list as JSON text, so a path containing a
// space or a comma survives the round trip that a delimiter-separated string would not.
// The empty list and the absent list are the same value, which is what makes them the same
// refusal at staging.
func encodeAllowedPaths(paths []string) (string, error) {
	if len(paths) == 0 {
		return "", nil
	}
	body, err := json.Marshal(paths)
	if err != nil {
		return "", Internalf("encoding allowed_paths: %v", err)
	}
	return string(body), nil
}

// decodeAllowedPaths reads the column back. An empty value is no fence, not a malformed
// one: that is every item stored before the column existed.
func decodeAllowedPaths(stored string) ([]string, error) {
	if stored == "" {
		return nil, nil
	}
	var paths []string
	if err := json.Unmarshal([]byte(stored), &paths); err != nil {
		return nil, Internalf("reading allowed_paths: %v", err)
	}
	return paths, nil
}

// itemExists reports whether the store holds this item.
// ItemExists reports whether the store holds an item with this ID, in any state.
func ItemExists(ctx context.Context, r *store.Reader, id string) (bool, error) {
	return itemExists(ctx, r, id)
}

func itemExists(ctx context.Context, r *store.Reader, id string) (bool, error) {
	var found int
	if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id = ?`, id).Scan(&found); err != nil {
		return false, Internalf("reading item %q: %v", id, err)
	}
	return found > 0, nil
}

// replaceCriteria writes the item's criteria as the record states them, preserving
// checklist provenance rows for any criterion_id that remains on the item.
func replaceCriteria(ctx context.Context, tx *store.Tx, payload itemPayload) error {
	var saved []checklistCriterionRow
	hasTable, err := hasChecklistCriteriaTable(tx.Reader())
	if err != nil {
		return err
	}
	if hasTable {
		rows, err := tx.Query(
			`SELECT criterion_id, checklist_name, checklist_sha256, step_index, step_id FROM item_checklist_criteria WHERE item_id = ?`,
			payload.ItemID,
		)
		if err != nil {
			return Internalf("reading checklist provenance: %v", err)
		}
		for rows.Next() {
			var row checklistCriterionRow
			if err := rows.Scan(&row.CriterionID, &row.ChecklistName, &row.ChecklistSHA256, &row.StepIndex, &row.StepID); err != nil {
				rows.Close()
				return Internalf("scanning checklist provenance: %v", err)
			}
			saved = append(saved, row)
		}
		if err := rows.Close(); err != nil {
			return Internalf("reading checklist provenance: %v", err)
		}
	}
	if _, err := tx.Exec(`DELETE FROM item_criteria WHERE item_id = ?`, payload.ItemID); err != nil {
		return Internalf("clearing the criteria: %v", err)
	}
	present := make(map[string]bool, len(payload.Criteria))
	for _, c := range payload.Criteria {
		present[c.CriterionID] = true
		if _, err := tx.Exec(
			`INSERT INTO item_criteria (item_id, criterion_id, text, state, claim_class, live_check) VALUES (?, ?, ?, ?, ?, ?)`,
			payload.ItemID, c.CriterionID, c.Text, c.State, c.ClaimClass, c.LiveCheck,
		); err != nil {
			return Internalf("writing a criterion: %v", err)
		}
	}
	for _, row := range saved {
		if !present[row.CriterionID] {
			continue
		}
		if _, err := tx.Exec(
			`INSERT INTO item_checklist_criteria (item_id, criterion_id, checklist_name, checklist_sha256, step_index, step_id) VALUES (?, ?, ?, ?, ?, ?)`,
			payload.ItemID, row.CriterionID, row.ChecklistName, row.ChecklistSHA256, row.StepIndex, row.StepID,
		); err != nil {
			return Internalf("restoring checklist provenance: %v", err)
		}
	}
	return nil
}

type checklistCriterionRow struct {
	CriterionID     string
	ChecklistName   string
	ChecklistSHA256 string
	StepIndex       int
	StepID          string
}

// ExtractRecordChecklists reads any checklist names declared on an item.record payload
// so CLI callers can load and validate them before opening the store transaction.
func ExtractRecordChecklists(raw json.RawMessage) ([]string, error) {
	var envelope struct {
		Checklists json.RawMessage `json:"checklists"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, nil
	}
	names, _, err := parsePayloadChecklists(envelope.Checklists)
	return names, err
}

func parsePayloadChecklists(raw json.RawMessage) ([]string, []AppliedChecklist, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil, nil
	}
	var names []string
	if err := json.Unmarshal(trimmed, &names); err == nil {
		return names, nil, nil
	}
	var applied []AppliedChecklist
	if err := json.Unmarshal(trimmed, &applied); err == nil {
		out := make([]string, 0, len(applied))
		for _, ac := range applied {
			out = append(out, ac.Name)
		}
		return out, applied, nil
	}
	return nil, nil, Rejectionf("checklist-invalid", "", "item.record checklists must be an array of checklist names")
}

func appliedChecklistsMatch(stored []AppliedChecklist, loaded []Checklist, appliedInput []AppliedChecklist) bool {
	if len(appliedInput) > 0 {
		if len(stored) != len(appliedInput) {
			return false
		}
		for i := range stored {
			if stored[i].Name != appliedInput[i].Name || stored[i].SHA256 != appliedInput[i].SHA256 {
				return false
			}
		}
		return true
	}
	if len(stored) != len(loaded) {
		return false
	}
	for i := range stored {
		if stored[i].Name != loaded[i].Checklist || stored[i].SHA256 != loaded[i].SHA256 {
			return false
		}
	}
	return true
}

func expandApplyChecklists(base []criterion, checklists []Checklist) ([]criterion, []checklistCriterionRow, error) {
	out := slices.Clone(base)
	byText := make(map[string]int, len(out))
	maxNum := 0
	for i, c := range out {
		byText[strings.TrimSpace(c.Text)] = i
		if n, ok := parseCriterionNum(c.CriterionID); ok && n > maxNum {
			maxNum = n
		}
	}
	var rows []checklistCriterionRow
	for _, cl := range checklists {
		for stepIdx, st := range cl.Steps {
			cc := st.ClaimClass
			if cc == "" {
				cc = ClaimVerification
			}
			if idx, ok := byText[st.Text]; ok {
				merged, compat := stricterClaimClass(out[idx].ClaimClass, cc)
				if !compat {
					return nil, nil, Rejectionf("checklist-claim-conflict", "", "criterion %q has incomparable claim classes %q and %q", st.Text, out[idx].ClaimClass, cc)
				}
				out[idx].ClaimClass = merged
				continue
			}
			maxNum++
			cid := fmt.Sprintf("c%d", maxNum)
			byText[st.Text] = len(out)
			out = append(out, criterion{
				CriterionID: cid,
				Text:        st.Text,
				ClaimClass:  cc,
			})
			rows = append(rows, checklistCriterionRow{
				CriterionID:     cid,
				ChecklistName:   cl.Checklist,
				ChecklistSHA256: cl.SHA256,
				StepIndex:       stepIdx,
				StepID:          st.ID,
			})
		}
	}
	return out, rows, nil
}

// replaceEdges writes the item's scheduling edges (blocked_by and after), refusing
// self-edges, missing targets, cross-kind overlap, and cycles across the combined DAG.
// The item's old edges are cleared first, so the cycle walk sees the graph as it will be
// rather than as it was: an item that drops an edge and adds the reverse of it is not a cycle.
func replaceEdges(ctx context.Context, tx *store.Tx, payload itemPayload) error {
	if _, err := tx.Exec(`DELETE FROM item_edges WHERE item_id = ? AND kind != ?`, payload.ItemID, EdgeKindDerivedFrom); err != nil {
		return Internalf("clearing the edges: %v", err)
	}
	blockedSet := make(map[string]bool, len(payload.BlockedBy))
	for _, target := range payload.BlockedBy {
		blockedSet[target] = true
	}
	for _, target := range payload.After {
		if blockedSet[target] {
			return Rejectionf("edge-overlap", payload.ItemID,
				"item %q cannot have both blocked_by and after edges to %q", payload.ItemID, target)
		}
	}
	type edgeSpec struct {
		target string
		kind   string
	}
	var edges []edgeSpec
	seen := make(map[string]bool, len(payload.BlockedBy)+len(payload.After))
	for _, target := range payload.BlockedBy {
		if !seen[target] {
			seen[target] = true
			edges = append(edges, edgeSpec{target: target, kind: EdgeKindBlockedBy})
		}
	}
	for _, target := range payload.After {
		if !seen[target] {
			seen[target] = true
			edges = append(edges, edgeSpec{target: target, kind: EdgeKindAfter})
		}
	}
	for _, edge := range edges {
		if edge.target == payload.ItemID {
			if edge.kind == EdgeKindAfter {
				return Rejectionf("edge-self", payload.ItemID, "item %q cannot run after itself", payload.ItemID)
			}
			return Rejectionf("edge-self", payload.ItemID, "item %q cannot be blocked by itself", payload.ItemID)
		}
		exists, err := itemExists(ctx, tx.Reader(), edge.target)
		if err != nil {
			return err
		}
		if !exists {
			if edge.kind == EdgeKindAfter {
				return Rejectionf("edge-target-missing", payload.ItemID,
					"item %q runs after %q, which does not exist", payload.ItemID, edge.target)
			}
			return Rejectionf("edge-target-missing", payload.ItemID,
				"item %q is blocked by %q, which does not exist", payload.ItemID, edge.target)
		}
		reaches, err := reachesItem(ctx, tx.Reader(), edge.target, payload.ItemID)
		if err != nil {
			return err
		}
		if reaches {
			if edge.kind == EdgeKindAfter {
				return Rejectionf("edge-cycle", payload.ItemID,
					"item %q after %q closes a cycle", payload.ItemID, edge.target)
			}
			return Rejectionf("edge-cycle", payload.ItemID,
				"item %q blocked by %q closes a cycle", payload.ItemID, edge.target)
		}
		// The edge is written as it is validated, so a later edge in the same record is
		// checked against the graph this record is building and not only the stored one.
		if _, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES (?, ?, ?)`, payload.ItemID, edge.target, edge.kind); err != nil {
			return Internalf("writing an edge: %v", err)
		}
	}
	return nil
}

// reachesItem reports whether target is reachable from start by following scheduling
// edges (blocked_by and after), which is what makes a new edge a cycle. The walk is
// breadth-first over the item's own table, so it terminates on a graph that is already
// acyclic and does not recurse on a deep chain.
func reachesItem(ctx context.Context, r *store.Reader, start, target string) (bool, error) {
	seen := map[string]bool{start: true}
	queue := []string{start}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if current == target {
			return true, nil
		}
		rows, err := r.Query(`SELECT blocked_by FROM item_edges WHERE item_id = ? AND kind != ?`, current, EdgeKindDerivedFrom)
		if err != nil {
			return false, Internalf("reading the edges of %q: %v", current, err)
		}
		for rows.Next() {
			var next string
			if err := rows.Scan(&next); err != nil {
				rows.Close()
				return false, Internalf("reading an edge of %q: %v", current, err)
			}
			if !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return false, Internalf("reading the edges of %q: %v", current, err)
		}
		rows.Close()
	}
	return false, nil
}

// encodeWorkflowArgs answers the column's value: empty when the item supplies no arguments,
// otherwise the arguments as canonical JSON (object keys sorted). Arguments with no workflow
// to bind them are refused: nothing would read them, and the item would read as declared.
func encodeWorkflowArgs(p itemPayload) (string, error) {
	if len(p.WorkflowArgs) == 0 {
		return "", nil
	}
	if !WorkflowRefValid(p.Workflow) {
		return "", Rejectionf("workflow-args-without-workflow", p.ItemID, "workflow_args needs a workflow of the form <name>@v<N> to bind them")
	}
	raw, err := json.Marshal(p.WorkflowArgs)
	if err != nil {
		return "", Rejectionf("workflow-args-without-workflow", p.ItemID, "workflow_args cannot be encoded: %v", err)
	}
	return string(raw), nil
}

func sameWorkflowArgs(a, b itemPayload) bool {
	ra, _ := json.Marshal(a.WorkflowArgs)
	rb, _ := json.Marshal(b.WorkflowArgs)
	return len(a.WorkflowArgs) == len(b.WorkflowArgs) && string(ra) == string(rb)
}

// decodeWorkflowArgs reads the column back; empty is an item that supplies none.
func decodeWorkflowArgs(id, stored string) (map[string]any, error) {
	if stored == "" {
		return nil, nil
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(stored), &args); err != nil {
		return nil, Internalf("reading item %q's workflow_args %q: %v", id, stored, err)
	}
	return args, nil
}

// stripAllowedPathsFromUpdateJSON omits allowed_paths from item.update event payloads;
// items.allowed_paths in the items table remains authoritative.
func stripAllowedPathsFromUpdateJSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var fields map[string]any
	if err := dec.Decode(&fields); err != nil {
		return nil, err
	}
	delete(fields, "allowed_paths")
	return json.Marshal(fields)
}

func marshalItemUpdatePayload(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return stripAllowedPathsFromUpdateJSON(raw)
}
