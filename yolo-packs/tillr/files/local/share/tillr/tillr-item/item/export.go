package item

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// QueueExportKind is the record kind of a queue snapshot exported by tillr-item export.
	QueueExportKind = "item.queue-export"
	// QueueImportKind is the record kind returned by tillr-item import.
	QueueImportKind = "item.queue-import"
)

// ExportOptions configures Export.
type ExportOptions struct {
	IncludeFinished bool
	StoreDir        string
	At              time.Time
}

// ImportOptions configures Import.
type ImportOptions struct {
	StoreDir string
	At       time.Time
}

// ImportReport summarizes what Import wrote inside its single WriteTx.
type ImportReport struct {
	ItemsAdded        int `json:"items_added"`
	ItemsUpdated      int `json:"items_updated"`
	ItemsUnchanged    int `json:"items_unchanged"`
	DecisionsImported int `json:"decisions_imported"`
	MailImported      int `json:"mail_imported"`
}

// QueueExportPayload is the complete, deterministic, versioned queue snapshot.
type QueueExportPayload struct {
	IncludeFinished             bool                             `json:"include_finished"`
	Items                       []ExportItem                     `json:"items"`
	Edges                       []ExportEdge                     `json:"edges"`
	DesignWithoutItem           []ExportDesignWithoutItem        `json:"design_without_item"`
	RequestWords                []ExportRequestWords             `json:"request_words"`
	RequestRewriteCalls         []ExportRequestRewriteCall       `json:"request_rewrite_calls"`
	RequestAmendments           []ExportRequestAmendment         `json:"request_amendments"`
	ItemEditHistory             []ExportItemEditHistory          `json:"item_edit_history,omitempty"`
	CriterionSupersessions      []ExportCriterionSupersession    `json:"item_criterion_supersessions,omitempty"`
	RequestCriterionReplacement []ExportRequestCriterionReplace  `json:"request_criterion_replacements"`
	RequestLeftUndone           []ExportRequestLeftUndone        `json:"request_left_undone"`
	RequestAmendmentDeferrals   []ExportRequestAmendmentDeferral `json:"request_amendment_deferrals"`
	RequestAmendmentGaps        []ExportRequestAmendmentGap      `json:"request_amendment_gaps"`
	RequestDeferredReleases     []ExportRequestDeferredRelease   `json:"request_deferred_releases"`
	IdeaIntake                  []ExportIdeaIntake               `json:"idea_intake"`
	ItemSplits                  []ExportItemSplit                `json:"item_splits"`
	ItemSplitGaps               []ExportItemSplitGap             `json:"item_split_gaps"`
	SplitCalls                  []ExportSplitCall                `json:"split_calls"`
	CommentBatches              []ExportCommentBatch             `json:"comment_batches"`
	CommentTaken                []ExportCommentTaken             `json:"comment_taken"`
	CommentIntake               *ExportCommentIntake             `json:"comment_intake,omitempty"`
	CommentIntakeDocuments      []ExportCommentIntakeDocument    `json:"comment_intake_documents"`
	Followups                   []ExportFollowup                 `json:"item_followups"`
	DocumentDependencies        []ExportDocumentDependency       `json:"document_dependencies"`
	RoadmapLinks                []ExportRoadmapLink              `json:"roadmap_links"`
	DocumentChangeNotices       []ExportDocumentChangeNotice     `json:"document_change_notices"`
	QuestionWaits               []ExportQuestionWait             `json:"item_question_waits"`
	QuestionOverrides           []ExportQuestionOverride         `json:"item_question_overrides"`
	Holds                       []ExportHold                     `json:"holds"`
	SyncResidue                 *ExportSyncResidue               `json:"item_sync_residue,omitempty"`
	Decisions                   []ExportDecision                 `json:"decisions"`
	MailDeliveries              []ExportMailDelivery             `json:"mail_deliveries"`
	WorkflowSelections          []ExportWorkflowSelection        `json:"workflow_selections"`
}

type ExportItem struct {
	ItemID          string            `json:"item_id"`
	Title           string            `json:"title"`
	BodyRef         string            `json:"body_ref"`
	Task            string            `json:"task"`
	State           string            `json:"state"`
	DesignDoc       string            `json:"design_doc"`
	UpdatedAt       int64             `json:"updated_at"`
	EventSeq        int64             `json:"event_seq"`
	AllowedPaths    string            `json:"allowed_paths"`
	SharedPaths     string            `json:"shared_paths,omitempty"`
	Rank            string            `json:"rank"`
	RoadmapFile     string            `json:"roadmap_file,omitempty"`
	RankBefore      string            `json:"rank_before,omitempty"`
	Seat            string            `json:"seat"`
	Prose           string            `json:"prose"`
	Workflow        string            `json:"workflow"`
	WorkflowArgs    string            `json:"workflow_args"`
	JudgeMode       string            `json:"judge_mode"`
	Express         int               `json:"express"`
	Exclusive       int               `json:"exclusive"`
	WaitingOn       string            `json:"waiting_on"`
	UnderlyingState string            `json:"underlying_state"`
	CloseReason     string            `json:"close_reason"`
	ClosedAt        string            `json:"closed_at"`
	ClosedBy        string            `json:"closed_by"`
	ClosedFrom      string            `json:"closed_from"`
	LifecycleReason string            `json:"lifecycle_reason"`
	LifecycleBy     string            `json:"lifecycle_by"`
	ResolvesVia     string            `json:"resolves_via"`
	Finding         string            `json:"finding"`
	IntakeSource    string            `json:"intake_source"`
	EditRevision    int               `json:"edit_revision,omitempty"`
	DueAt           *int64            `json:"due_at,omitempty"`
	RecurIntervalMs *int64            `json:"recur_interval_ms,omitempty"`
	TimeoutMS       int64             `json:"timeout_ms,omitempty"`
	Criteria        []ExportCriterion `json:"criteria"`
}

type ExportCriterion struct {
	ItemID      string `json:"item_id"`
	CriterionID string `json:"criterion_id"`
	Text        string `json:"text"`
	State       string `json:"state"`
	ClaimClass  string `json:"claim_class"`
	LiveCheck   string `json:"live_check"`
}

type ExportEdge struct {
	ItemID    string `json:"item_id"`
	BlockedBy string `json:"blocked_by"`
	Kind      string `json:"kind"`
}

type ExportDesignWithoutItem struct {
	Document    string `json:"document"`
	Roadmap     string `json:"roadmap"`
	RoadmapLine int    `json:"roadmap_line"`
	FirstSeen   int64  `json:"first_seen"`
}

type ExportRequestWords struct {
	ItemID       string `json:"item_id"`
	WordsHash    string `json:"words_hash"`
	Words        []byte `json:"words"`
	InputHash    string `json:"input_hash"`
	FiledBy      string `json:"filed_by"`
	DedupKey     string `json:"dedup_key"`
	SeatExplicit int    `json:"seat_explicit"`
}

type ExportRequestRewriteCall struct {
	CallID         string `json:"call_id"`
	ItemID         string `json:"item_id"`
	Caller         string `json:"caller"`
	FlawsJSON      string `json:"flaws_json"`
	Evidence       string `json:"evidence"`
	Status         string `json:"status"`
	DesignRunID    string `json:"design_run_id"`
	AmendmentID    string `json:"amendment_id"`
	NoChangeReason string `json:"no_change_reason"`
	CreatedAt      string `json:"created_at"`
	AnsweredAt     string `json:"answered_at"`
}

type ExportRequestAmendment struct {
	AmendmentID   string `json:"amendment_id"`
	ItemID        string `json:"item_id"`
	Seq           int    `json:"seq"`
	DesignRunID   string `json:"design_run_id"`
	CallIDsJSON   string `json:"call_ids_json"`
	StatementJSON string `json:"statement_json"`
	ContentHash   string `json:"content_hash"`
	CreatedAt     string `json:"created_at"`
}

type ExportItemEditHistory struct {
	EditID         string `json:"edit_id"`
	ItemID         string `json:"item_id"`
	Revision       int    `json:"revision"`
	EditedBy       string `json:"edited_by"`
	Reason         string `json:"reason"`
	EditedAt       string `json:"edited_at"`
	BeforeJSON     string `json:"before_json"`
	AfterJSON      string `json:"after_json"`
	WordingChanged int    `json:"wording_changed"`
}

type ExportCriterionSupersession struct {
	ItemID      string `json:"item_id"`
	CriterionID string `json:"criterion_id"`
	Seq         int    `json:"seq"`
	PriorText   string `json:"prior_text"`
	PriorHash   string `json:"prior_hash"`
	NewText     string `json:"new_text"`
	NewHash     string `json:"new_hash"`
	Reason      string `json:"reason"`
	By          string `json:"by"`
	At          string `json:"at"`
}

type ExportRequestCriterionReplace struct {
	AmendmentID string `json:"amendment_id"`
	ItemID      string `json:"item_id"`
	CriterionID string `json:"criterion_id"`
	Action      string `json:"action"`
	OldText     string `json:"old_text"`
	NewText     string `json:"new_text"`
	FollowupID  string `json:"followup_id"`
	Reason      string `json:"reason"`
}

type ExportRequestLeftUndone struct {
	EntryID     string `json:"entry_id"`
	ItemID      string `json:"item_id"`
	RunID       string `json:"run_id"`
	HeadSHA     string `json:"head_sha"`
	Seq         int    `json:"seq"`
	Quote       string `json:"quote"`
	CriterionID string `json:"criterion_id"`
	Reason      string `json:"reason"`
	Evidence    string `json:"evidence"`
	Status      string `json:"status"`
	DesignRunID string `json:"design_run_id"`
	AmendmentID string `json:"amendment_id"`
	AnswerNote  string `json:"answer_note"`
	CreatedAt   string `json:"created_at"`
	AnsweredAt  string `json:"answered_at"`
}

type ExportRequestAmendmentDeferral struct {
	AmendmentID string `json:"amendment_id"`
	ItemID      string `json:"item_id"`
	Label       string `json:"label"`
	IsRemaining int    `json:"is_remaining"`
	CaseText    string `json:"case_text"`
	FollowupID  string `json:"followup_id"`
	Existing    int    `json:"existing"`
}

type ExportRequestAmendmentGap struct {
	GapID         string `json:"gap_id"`
	AmendmentID   string `json:"amendment_id"`
	ItemID        string `json:"item_id"`
	FollowupID    string `json:"followup_id"`
	FollowupLabel string `json:"followup_label"`
	CaseText      string `json:"case_text"`
	Evidence      string `json:"evidence"`
	EvaluatedHead string `json:"evaluated_head"`
	Actor         string `json:"actor"`
	RecordedAt    int64  `json:"recorded_at"`
}

type ExportRequestDeferredRelease struct {
	FollowupID string `json:"followup_id"`
	OwnerWords string `json:"owner_words"`
	ReleasedBy string `json:"released_by"`
	ReleasedAt string `json:"released_at"`
}

type ExportIdeaIntake struct {
	ItemID      string `json:"item_id"`
	WordsHash   string `json:"words_hash"`
	WordsSize   int    `json:"words_size"`
	WordsPath   string `json:"words_path"`
	IntakePath  string `json:"intake_path"`
	IntakeBytes []byte `json:"intake_bytes,omitempty"`
}

type ExportItemSplit struct {
	ParentID  string `json:"parent_id"`
	Statement []byte `json:"statement"`
}

type ExportItemSplitGap struct {
	GapID         string `json:"gap_id"`
	ParentID      string `json:"parent_id"`
	FromPartID    string `json:"from_part_id"`
	FromPartLabel string `json:"from_part_label"`
	SiblingID     string `json:"sibling_id"`
	SiblingLabel  string `json:"sibling_label"`
	CaseText      string `json:"case_text"`
	Paths         string `json:"paths"`
	Evidence      string `json:"evidence"`
	EvaluatedHead string `json:"evaluated_head"`
	Actor         string `json:"actor"`
	RecordedAt    int64  `json:"recorded_at"`
}

type ExportSplitCall struct {
	CallID              int64  `json:"call_id"`
	ItemID              string `json:"item_id"`
	Caller              string `json:"caller"`
	RunID               string `json:"run_id"`
	DonorRef            string `json:"donor_ref"`
	DonorSHA            string `json:"donor_sha"`
	BaseSHA             string `json:"base_sha"`
	Signals             []byte `json:"signals"`
	Status              string `json:"status"`
	DesignRunID         string `json:"design_run_id"`
	AmendmentID         string `json:"amendment_id"`
	NoSplitReason       string `json:"no_split_reason"`
	LastRejectionReason string `json:"last_rejection_reason"`
	CreatedAt           string `json:"created_at"`
	AnsweredAt          string `json:"answered_at"`
}

type ExportCommentBatch struct {
	ItemID   string `json:"item_id"`
	Document string `json:"document"`
	Batch    string `json:"batch"`
}

type ExportCommentTaken struct {
	Document  string  `json:"document"`
	CommentID string  `json:"comment_id"`
	Turns     int     `json:"turns"`
	Changed   float64 `json:"changed"`
}

type ExportCommentIntake struct {
	ID          int    `json:"id"`
	FirstIntake string `json:"first_intake"`
	LastAnswer  string `json:"last_answer"`
	Unavailable int    `json:"unavailable"`
}

type ExportCommentIntakeDocument struct {
	Document string `json:"document"`
	Older    int    `json:"older"`
}

type ExportFollowup struct {
	FollowupLinkID string  `json:"followup_link_id"`
	SourceItemID   string  `json:"source_item_id"`
	SourceRunID    string  `json:"source_run_id"`
	OriginKind     string  `json:"origin_kind"`
	Mode           string  `json:"mode"`
	BlockReason    string  `json:"block_reason"`
	SavedRef       string  `json:"saved_ref"`
	EntrySeq       int     `json:"entry_seq"`
	EntryHash      string  `json:"entry_hash"`
	Title          string  `json:"title"`
	Words          []byte  `json:"words"`
	CriteriaJSON   string  `json:"criteria_json"`
	PathsJSON      string  `json:"paths_json"`
	Seat           string  `json:"seat"`
	DedupKey       string  `json:"dedup_key"`
	Disposition    string  `json:"disposition"`
	TargetItemID   *string `json:"target_item_id,omitempty"`
	LimitScope     string  `json:"limit_scope"`
	LimitValue     int64   `json:"limit_value"`
	DecidedBy      string  `json:"decided_by"`
	DecidedReason  string  `json:"decided_reason"`
	CreatedAt      string  `json:"created_at"`
	UpdatedAt      string  `json:"updated_at"`
}

type ExportRoadmapLink struct {
	ParentRoadmap string `json:"parent_roadmap"`
	ChildRoadmap  string `json:"child_roadmap"`
}

type ExportDocumentDependency struct {
	DependentDoc  string `json:"dependent_doc"`
	DependencyDoc string `json:"dependency_doc"`
	LastSeenBlob  string `json:"last_seen_blob"`
}

type ExportDocumentChangeNotice struct {
	NoticeID       string `json:"notice_id"`
	DependentDoc   string `json:"dependent_doc"`
	DependencyDoc  string `json:"dependency_doc"`
	TrunkSHA       string `json:"trunk_sha"`
	OldBlob        string `json:"old_blob"`
	NewBlob        string `json:"new_blob"`
	Summary        string `json:"summary"`
	CreatedAt      string `json:"created_at"`
	DeliveredRunID string `json:"delivered_run_id"`
	AcknowledgedAt string `json:"acknowledged_at"`
}

type ExportQuestionWait struct {
	ItemID         string `json:"item_id"`
	RefKey         string `json:"ref_key"`
	DocPath        string `json:"doc_path"`
	QuestionID     string `json:"question_id"`
	HeadingSlug    string `json:"heading_slug"`
	QuotedQuestion string `json:"quoted_question"`
	SectionSHA256  string `json:"section_sha256"`
	Reason         string `json:"reason"`
	Source         string `json:"source"`
}

type ExportQuestionOverride struct {
	ItemID         string `json:"item_id"`
	RefKey         string `json:"ref_key"`
	Op             string `json:"op"`
	DocPath        string `json:"doc_path"`
	QuestionID     string `json:"question_id"`
	HeadingSlug    string `json:"heading_slug"`
	QuotedQuestion string `json:"quoted_question"`
	SectionSHA256  string `json:"section_sha256"`
	Reason         string `json:"reason"`
	Actor          string `json:"actor"`
	CreatedAt      string `json:"created_at"`
}

type ExportHold struct {
	HoldID              string `json:"hold_id"`
	ItemID              string `json:"item_id"`
	State               string `json:"state"`
	Generation          int    `json:"generation"`
	Cause               string `json:"cause"`
	AuthorizedMover     string `json:"authorized_mover"`
	ReleasePredicate    string `json:"release_predicate"`
	ReleaseAfterAttempt int    `json:"release_after_attempt"`
	ReleaseTipSHA       string `json:"release_tip_sha"`
	InputDigest         string `json:"input_digest"`
	CreatedAt           int64  `json:"created_at"`
	UpdatedAt           int64  `json:"updated_at"`
}

type ExportSyncResidue struct {
	SyncedAt         string `json:"synced_at"`
	UnsharedOpenIDs  string `json:"unshared_open_ids"`
	UnsharedOpenOld  string `json:"unshared_open_oldest"`
	StaleDocBlockIDs string `json:"stale_doc_block_ids"`
}

type ExportDecision struct {
	DecisionID string `json:"decision_id"`
	Text       string `json:"text"`
	ScopeKind  string `json:"scope_kind"`
	ScopeRef   string `json:"scope_ref"`
	DecidedBy  string `json:"decided_by"`
	DecidedAt  int64  `json:"decided_at"`
	Status     string `json:"status"`
	Supersedes string `json:"supersedes"`
	SessionID  string `json:"session_id"`
}

type ExportMailDelivery struct {
	MailID      string  `json:"mail_id"`
	FromSession string  `json:"from_session"`
	ToTarget    string  `json:"to_target"`
	Subject     string  `json:"subject"`
	Body        string  `json:"body"`
	CreatedAt   int64   `json:"created_at"`
	AckedAt     *int64  `json:"acked_at,omitempty"`
	AckedBy     *string `json:"acked_by,omitempty"`
	Revision    int     `json:"revision"`
	Delivery    string  `json:"delivery"`
}

type ExportWorkflowSelection struct {
	ItemID       string `json:"item_id"`
	Workflow     string `json:"workflow"`
	Source       string `json:"source"`
	Graph        string `json:"graph"`
	JudgeGraph   string `json:"judge_graph"`
	JudgeAttempt int    `json:"judge_attempt"`
}

// Export reads the store read-only and returns a deterministic item.queue-export envelope.
func Export(ctx context.Context, r *store.Reader, opts ExportOptions) (record.Envelope, error) {
	d, err := itemDefinition(r)
	if err != nil {
		return record.Envelope{}, err
	}

	payload := QueueExportPayload{
		IncludeFinished:             opts.IncludeFinished,
		Items:                       []ExportItem{},
		Edges:                       []ExportEdge{},
		DesignWithoutItem:           []ExportDesignWithoutItem{},
		RequestWords:                []ExportRequestWords{},
		RequestRewriteCalls:         []ExportRequestRewriteCall{},
		RequestAmendments:           []ExportRequestAmendment{},
		ItemEditHistory:             []ExportItemEditHistory{},
		CriterionSupersessions:      []ExportCriterionSupersession{},
		RequestCriterionReplacement: []ExportRequestCriterionReplace{},
		RequestLeftUndone:           []ExportRequestLeftUndone{},
		RequestAmendmentDeferrals:   []ExportRequestAmendmentDeferral{},
		RequestAmendmentGaps:        []ExportRequestAmendmentGap{},
		RequestDeferredReleases:     []ExportRequestDeferredRelease{},
		IdeaIntake:                  []ExportIdeaIntake{},
		ItemSplits:                  []ExportItemSplit{},
		ItemSplitGaps:               []ExportItemSplitGap{},
		SplitCalls:                  []ExportSplitCall{},
		CommentBatches:              []ExportCommentBatch{},
		CommentTaken:                []ExportCommentTaken{},
		CommentIntakeDocuments:      []ExportCommentIntakeDocument{},
		Followups:                   []ExportFollowup{},
		DocumentDependencies:        []ExportDocumentDependency{},
		RoadmapLinks:                []ExportRoadmapLink{},
		DocumentChangeNotices:       []ExportDocumentChangeNotice{},
		QuestionWaits:               []ExportQuestionWait{},
		QuestionOverrides:           []ExportQuestionOverride{},
		Holds:                       []ExportHold{},
		Decisions:                   []ExportDecision{},
		MailDeliveries:              []ExportMailDelivery{},
		WorkflowSelections:          []ExportWorkflowSelection{},
	}

	timeoutCol, err := timeoutColumn(r)
	if err != nil {
		return record.Envelope{}, err
	}
	included := make(map[string]bool)
	rows, err := r.Query(`
		SELECT item_id, title, COALESCE(body_ref, ''), task, state, COALESCE(design_doc, ''),
		       updated_at, event_seq, allowed_paths, COALESCE(shared_paths, ''), rank, roadmap_file, rank_before, seat, prose, workflow, workflow_args,
		       judge_mode, express, exclusive, waiting_on, underlying_state, close_reason,
		       closed_at, closed_by, closed_from, lifecycle_reason, lifecycle_by, resolves_via,
		       finding, intake_source, COALESCE(edit_revision, 0), due_at, recur_interval_ms, ` + timeoutCol + `
		  FROM items
		 ORDER BY CASE WHEN rank = '' THEN 1 ELSE 0 END, rank ASC, item_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying items: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var it ExportItem
		var dueAt, recur sql.NullInt64
		if err := rows.Scan(
			&it.ItemID, &it.Title, &it.BodyRef, &it.Task, &it.State, &it.DesignDoc,
			&it.UpdatedAt, &it.EventSeq, &it.AllowedPaths, &it.SharedPaths, &it.Rank, &it.RoadmapFile, &it.RankBefore, &it.Seat, &it.Prose, &it.Workflow, &it.WorkflowArgs,
			&it.JudgeMode, &it.Express, &it.Exclusive, &it.WaitingOn, &it.UnderlyingState, &it.CloseReason,
			&it.ClosedAt, &it.ClosedBy, &it.ClosedFrom, &it.LifecycleReason, &it.LifecycleBy, &it.ResolvesVia,
			&it.Finding, &it.IntakeSource, &it.EditRevision, &dueAt, &recur, &it.TimeoutMS,
		); err != nil {
			return record.Envelope{}, Internalf("scanning item: %v", err)
		}
		if dueAt.Valid {
			v := dueAt.Int64
			it.DueAt = &v
		}
		if recur.Valid {
			v := recur.Int64
			it.RecurIntervalMs = &v
		}
		if !opts.IncludeFinished && d.IsFinished(it.State) {
			continue
		}
		it.Criteria = []ExportCriterion{}
		included[it.ItemID] = true
		payload.Items = append(payload.Items, it)
	}
	if err := rows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating items: %v", err)
	}

	// Criteria per item.
	critByItem := make(map[string][]ExportCriterion, len(payload.Items))
	cRows, err := r.Query(`SELECT item_id, criterion_id, text, state, claim_class, live_check FROM item_criteria ORDER BY item_id ASC, criterion_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying criteria: %v", err)
	}
	defer cRows.Close()
	for cRows.Next() {
		var c ExportCriterion
		if err := cRows.Scan(&c.ItemID, &c.CriterionID, &c.Text, &c.State, &c.ClaimClass, &c.LiveCheck); err != nil {
			return record.Envelope{}, Internalf("scanning criterion: %v", err)
		}
		if included[c.ItemID] {
			critByItem[c.ItemID] = append(critByItem[c.ItemID], c)
		}
	}
	if err := cRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating criteria: %v", err)
	}
	for i := range payload.Items {
		if list := critByItem[payload.Items[i].ItemID]; len(list) > 0 {
			payload.Items[i].Criteria = list
		}
	}

	// Edges.
	eRows, err := r.Query(`SELECT item_id, blocked_by, kind FROM item_edges ORDER BY item_id ASC, blocked_by ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying edges: %v", err)
	}
	defer eRows.Close()
	for eRows.Next() {
		var e ExportEdge
		if err := eRows.Scan(&e.ItemID, &e.BlockedBy, &e.Kind); err != nil {
			return record.Envelope{}, Internalf("scanning edge: %v", err)
		}
		if included[e.ItemID] && included[e.BlockedBy] {
			payload.Edges = append(payload.Edges, e)
		}
	}
	if err := eRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating edges: %v", err)
	}

	// design_without_item.
	dwRows, err := r.Query(`SELECT document, roadmap, roadmap_line, first_seen FROM design_without_item ORDER BY document ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying design_without_item: %v", err)
	}
	defer dwRows.Close()
	for dwRows.Next() {
		var dw ExportDesignWithoutItem
		if err := dwRows.Scan(&dw.Document, &dw.Roadmap, &dw.RoadmapLine, &dw.FirstSeen); err != nil {
			return record.Envelope{}, Internalf("scanning design_without_item: %v", err)
		}
		payload.DesignWithoutItem = append(payload.DesignWithoutItem, dw)
	}
	if err := dwRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating design_without_item: %v", err)
	}

	// request_words.
	rwRows, err := r.Query(`SELECT item_id, words_hash, words, input_hash, filed_by, dedup_key, seat_explicit FROM request_words ORDER BY item_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying request_words: %v", err)
	}
	defer rwRows.Close()
	for rwRows.Next() {
		var rw ExportRequestWords
		if err := rwRows.Scan(&rw.ItemID, &rw.WordsHash, &rw.Words, &rw.InputHash, &rw.FiledBy, &rw.DedupKey, &rw.SeatExplicit); err != nil {
			return record.Envelope{}, Internalf("scanning request_words: %v", err)
		}
		if included[rw.ItemID] {
			payload.RequestWords = append(payload.RequestWords, rw)
		}
	}
	if err := rwRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating request_words: %v", err)
	}

	// request_rewrite_calls.
	rrcRows, err := r.Query(`SELECT call_id, item_id, caller, flaws_json, evidence, status, design_run_id, amendment_id, no_change_reason, created_at, answered_at FROM request_rewrite_calls ORDER BY item_id ASC, call_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying request_rewrite_calls: %v", err)
	}
	defer rrcRows.Close()
	for rrcRows.Next() {
		var rrc ExportRequestRewriteCall
		if err := rrcRows.Scan(&rrc.CallID, &rrc.ItemID, &rrc.Caller, &rrc.FlawsJSON, &rrc.Evidence, &rrc.Status, &rrc.DesignRunID, &rrc.AmendmentID, &rrc.NoChangeReason, &rrc.CreatedAt, &rrc.AnsweredAt); err != nil {
			return record.Envelope{}, Internalf("scanning request_rewrite_calls: %v", err)
		}
		if included[rrc.ItemID] {
			payload.RequestRewriteCalls = append(payload.RequestRewriteCalls, rrc)
		}
	}
	if err := rrcRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating request_rewrite_calls: %v", err)
	}

	// item_edit_history.
	ehRows, err := r.Query(`SELECT edit_id, item_id, revision, edited_by, reason, edited_at, before_json, after_json, wording_changed FROM item_edit_history ORDER BY item_id ASC, revision ASC, edited_at ASC, edit_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying item_edit_history: %v", err)
	}
	for ehRows.Next() {
		var eh ExportItemEditHistory
		if err := ehRows.Scan(&eh.EditID, &eh.ItemID, &eh.Revision, &eh.EditedBy, &eh.Reason, &eh.EditedAt, &eh.BeforeJSON, &eh.AfterJSON, &eh.WordingChanged); err != nil {
			ehRows.Close()
			return record.Envelope{}, Internalf("scanning item_edit_history: %v", err)
		}
		payload.ItemEditHistory = append(payload.ItemEditHistory, eh)
	}
	if err := ehRows.Err(); err != nil {
		ehRows.Close()
		return record.Envelope{}, Internalf("iterating item_edit_history: %v", err)
	}
	ehRows.Close()

	// item_criterion_supersessions.
	csRows, err := r.Query(`SELECT item_id, criterion_id, seq, prior_text, prior_hash, new_text, new_hash, reason, "by", at FROM item_criterion_supersessions ORDER BY item_id ASC, criterion_id ASC, seq ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying item_criterion_supersessions: %v", err)
	}
	for csRows.Next() {
		var cs ExportCriterionSupersession
		if err := csRows.Scan(&cs.ItemID, &cs.CriterionID, &cs.Seq, &cs.PriorText, &cs.PriorHash, &cs.NewText, &cs.NewHash, &cs.Reason, &cs.By, &cs.At); err != nil {
			csRows.Close()
			return record.Envelope{}, Internalf("scanning item_criterion_supersessions: %v", err)
		}
		if included[cs.ItemID] {
			payload.CriterionSupersessions = append(payload.CriterionSupersessions, cs)
		}
	}
	if err := csRows.Err(); err != nil {
		csRows.Close()
		return record.Envelope{}, Internalf("iterating item_criterion_supersessions: %v", err)
	}
	csRows.Close()

	// request_amendments.
	raRows, err := r.Query(`SELECT amendment_id, item_id, seq, design_run_id, call_ids_json, statement_json, content_hash, created_at FROM request_amendments ORDER BY item_id ASC, seq ASC, amendment_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying request_amendments: %v", err)
	}
	defer raRows.Close()
	for raRows.Next() {
		var ra ExportRequestAmendment
		if err := raRows.Scan(&ra.AmendmentID, &ra.ItemID, &ra.Seq, &ra.DesignRunID, &ra.CallIDsJSON, &ra.StatementJSON, &ra.ContentHash, &ra.CreatedAt); err != nil {
			return record.Envelope{}, Internalf("scanning request_amendments: %v", err)
		}
		if included[ra.ItemID] {
			payload.RequestAmendments = append(payload.RequestAmendments, ra)
		}
	}
	if err := raRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating request_amendments: %v", err)
	}

	// request_criterion_replacements.
	rcrRows, err := r.Query(`SELECT amendment_id, item_id, criterion_id, action, old_text, new_text, followup_id, reason FROM request_criterion_replacements ORDER BY amendment_id ASC, criterion_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying request_criterion_replacements: %v", err)
	}
	defer rcrRows.Close()
	for rcrRows.Next() {
		var rcr ExportRequestCriterionReplace
		if err := rcrRows.Scan(&rcr.AmendmentID, &rcr.ItemID, &rcr.CriterionID, &rcr.Action, &rcr.OldText, &rcr.NewText, &rcr.FollowupID, &rcr.Reason); err != nil {
			return record.Envelope{}, Internalf("scanning request_criterion_replacements: %v", err)
		}
		if included[rcr.ItemID] {
			payload.RequestCriterionReplacement = append(payload.RequestCriterionReplacement, rcr)
		}
	}
	if err := rcrRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating request_criterion_replacements: %v", err)
	}

	// request_left_undone.
	rluRows, err := r.Query(`SELECT entry_id, item_id, run_id, head_sha, seq, quote, criterion_id, reason, evidence, status, design_run_id, amendment_id, answer_note, created_at, answered_at FROM request_left_undone ORDER BY item_id ASC, seq ASC, entry_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying request_left_undone: %v", err)
	}
	defer rluRows.Close()
	for rluRows.Next() {
		var rlu ExportRequestLeftUndone
		if err := rluRows.Scan(&rlu.EntryID, &rlu.ItemID, &rlu.RunID, &rlu.HeadSHA, &rlu.Seq, &rlu.Quote, &rlu.CriterionID, &rlu.Reason, &rlu.Evidence, &rlu.Status, &rlu.DesignRunID, &rlu.AmendmentID, &rlu.AnswerNote, &rlu.CreatedAt, &rlu.AnsweredAt); err != nil {
			return record.Envelope{}, Internalf("scanning request_left_undone: %v", err)
		}
		if included[rlu.ItemID] {
			payload.RequestLeftUndone = append(payload.RequestLeftUndone, rlu)
		}
	}
	if err := rluRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating request_left_undone: %v", err)
	}

	// request_amendment_deferrals & gaps & releases.
	exportedFollowupIDs := make(map[string]bool)
	radRows, err := r.Query(`SELECT amendment_id, item_id, label, is_remaining, case_text, followup_id, existing FROM request_amendment_deferrals ORDER BY amendment_id ASC, label ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying request_amendment_deferrals: %v", err)
	}
	defer radRows.Close()
	for radRows.Next() {
		var rad ExportRequestAmendmentDeferral
		if err := radRows.Scan(&rad.AmendmentID, &rad.ItemID, &rad.Label, &rad.IsRemaining, &rad.CaseText, &rad.FollowupID, &rad.Existing); err != nil {
			return record.Envelope{}, Internalf("scanning request_amendment_deferrals: %v", err)
		}
		if included[rad.ItemID] {
			exportedFollowupIDs[rad.FollowupID] = true
			payload.RequestAmendmentDeferrals = append(payload.RequestAmendmentDeferrals, rad)
		}
	}
	if err := radRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating request_amendment_deferrals: %v", err)
	}

	ragRows, err := r.Query(`SELECT gap_id, amendment_id, item_id, followup_id, followup_label, case_text, evidence, evaluated_head, actor, recorded_at FROM request_amendment_gaps ORDER BY item_id ASC, recorded_at ASC, gap_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying request_amendment_gaps: %v", err)
	}
	defer ragRows.Close()
	for ragRows.Next() {
		var rag ExportRequestAmendmentGap
		if err := ragRows.Scan(&rag.GapID, &rag.AmendmentID, &rag.ItemID, &rag.FollowupID, &rag.FollowupLabel, &rag.CaseText, &rag.Evidence, &rag.EvaluatedHead, &rag.Actor, &rag.RecordedAt); err != nil {
			return record.Envelope{}, Internalf("scanning request_amendment_gaps: %v", err)
		}
		if included[rag.ItemID] {
			exportedFollowupIDs[rag.FollowupID] = true
			payload.RequestAmendmentGaps = append(payload.RequestAmendmentGaps, rag)
		}
	}
	if err := ragRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating request_amendment_gaps: %v", err)
	}

	rdrRows, err := r.Query(`SELECT followup_id, owner_words, released_by, released_at FROM request_deferred_releases ORDER BY followup_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying request_deferred_releases: %v", err)
	}
	defer rdrRows.Close()
	for rdrRows.Next() {
		var rdr ExportRequestDeferredRelease
		if err := rdrRows.Scan(&rdr.FollowupID, &rdr.OwnerWords, &rdr.ReleasedBy, &rdr.ReleasedAt); err != nil {
			return record.Envelope{}, Internalf("scanning request_deferred_releases: %v", err)
		}
		if opts.IncludeFinished || exportedFollowupIDs[rdr.FollowupID] {
			payload.RequestDeferredReleases = append(payload.RequestDeferredReleases, rdr)
		}
	}
	if err := rdrRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating request_deferred_releases: %v", err)
	}

	// idea_intake + inline <store-dir>/intake/<id>.txt bytes.
	iiRows, err := r.Query(`SELECT item_id, words_hash, words_size, words_path, intake_path FROM idea_intake ORDER BY item_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying idea_intake: %v", err)
	}
	defer iiRows.Close()
	for iiRows.Next() {
		var ii ExportIdeaIntake
		if err := iiRows.Scan(&ii.ItemID, &ii.WordsHash, &ii.WordsSize, &ii.WordsPath, &ii.IntakePath); err != nil {
			return record.Envelope{}, Internalf("scanning idea_intake: %v", err)
		}
		if !included[ii.ItemID] {
			continue
		}
		var raw []byte
		if opts.StoreDir != "" {
			candidate := filepath.Join(opts.StoreDir, "intake", ii.ItemID+".txt")
			raw, err = os.ReadFile(candidate)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return record.Envelope{}, Internalf("reading intake file %s: %v", candidate, err)
			}
		}
		if len(raw) == 0 && ii.IntakePath != "" {
			raw, err = os.ReadFile(ii.IntakePath)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return record.Envelope{}, Internalf("reading intake file %s: %v", ii.IntakePath, err)
			}
		}
		ii.IntakeBytes = raw
		payload.IdeaIntake = append(payload.IdeaIntake, ii)
	}
	if err := iiRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating idea_intake: %v", err)
	}

	// item_splits.
	spRows, err := r.Query(`SELECT parent_id, statement FROM item_splits ORDER BY parent_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying item_splits: %v", err)
	}
	defer spRows.Close()
	for spRows.Next() {
		var sp ExportItemSplit
		if err := spRows.Scan(&sp.ParentID, &sp.Statement); err != nil {
			return record.Envelope{}, Internalf("scanning item_splits: %v", err)
		}
		if included[sp.ParentID] {
			payload.ItemSplits = append(payload.ItemSplits, sp)
		}
	}
	if err := spRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating item_splits: %v", err)
	}

	// item_split_gaps.
	sgRows, err := r.Query(`SELECT gap_id, parent_id, from_part_id, from_part_label, sibling_id, sibling_label, case_text, paths, evidence, evaluated_head, actor, recorded_at FROM item_split_gaps ORDER BY parent_id ASC, recorded_at ASC, gap_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying item_split_gaps: %v", err)
	}
	defer sgRows.Close()
	for sgRows.Next() {
		var sg ExportItemSplitGap
		if err := sgRows.Scan(&sg.GapID, &sg.ParentID, &sg.FromPartID, &sg.FromPartLabel, &sg.SiblingID, &sg.SiblingLabel, &sg.CaseText, &sg.Paths, &sg.Evidence, &sg.EvaluatedHead, &sg.Actor, &sg.RecordedAt); err != nil {
			return record.Envelope{}, Internalf("scanning item_split_gaps: %v", err)
		}
		if included[sg.ParentID] && included[sg.FromPartID] && included[sg.SiblingID] {
			payload.ItemSplitGaps = append(payload.ItemSplitGaps, sg)
		}
	}
	if err := sgRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating item_split_gaps: %v", err)
	}

	// split_calls.
	scRows, err := r.Query(`SELECT call_id, item_id, caller, run_id, donor_ref, donor_sha, base_sha, signals, status, design_run_id, amendment_id, no_split_reason, last_rejection_reason, created_at, answered_at FROM split_calls ORDER BY call_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying split_calls: %v", err)
	}
	defer scRows.Close()
	for scRows.Next() {
		var sc ExportSplitCall
		if err := scRows.Scan(&sc.CallID, &sc.ItemID, &sc.Caller, &sc.RunID, &sc.DonorRef, &sc.DonorSHA, &sc.BaseSHA, &sc.Signals, &sc.Status, &sc.DesignRunID, &sc.AmendmentID, &sc.NoSplitReason, &sc.LastRejectionReason, &sc.CreatedAt, &sc.AnsweredAt); err != nil {
			return record.Envelope{}, Internalf("scanning split_calls: %v", err)
		}
		if included[sc.ItemID] {
			payload.SplitCalls = append(payload.SplitCalls, sc)
		}
	}
	if err := scRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating split_calls: %v", err)
	}

	// comment_batches, comment_taken, comment_intake, comment_intake_documents.
	cbRows, err := r.Query(`SELECT item_id, document, batch FROM comment_batches ORDER BY item_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying comment_batches: %v", err)
	}
	defer cbRows.Close()
	for cbRows.Next() {
		var cb ExportCommentBatch
		if err := cbRows.Scan(&cb.ItemID, &cb.Document, &cb.Batch); err != nil {
			return record.Envelope{}, Internalf("scanning comment_batches: %v", err)
		}
		if included[cb.ItemID] {
			payload.CommentBatches = append(payload.CommentBatches, cb)
		}
	}
	if err := cbRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating comment_batches: %v", err)
	}

	ctRows, err := r.Query(`SELECT document, comment_id, turns, changed FROM comment_taken ORDER BY document ASC, comment_id ASC, turns ASC, changed ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying comment_taken: %v", err)
	}
	defer ctRows.Close()
	for ctRows.Next() {
		var ct ExportCommentTaken
		if err := ctRows.Scan(&ct.Document, &ct.CommentID, &ct.Turns, &ct.Changed); err != nil {
			return record.Envelope{}, Internalf("scanning comment_taken: %v", err)
		}
		payload.CommentTaken = append(payload.CommentTaken, ct)
	}
	if err := ctRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating comment_taken: %v", err)
	}

	var ci ExportCommentIntake
	err = r.QueryRow(`SELECT id, first_intake, last_answer, unavailable FROM comment_intake WHERE id = 1`).Scan(&ci.ID, &ci.FirstIntake, &ci.LastAnswer, &ci.Unavailable)
	if err == nil {
		payload.CommentIntake = &ci
	} else if !errors.Is(err, sql.ErrNoRows) {
		return record.Envelope{}, Internalf("querying comment_intake: %v", err)
	}

	cidRows, err := r.Query(`SELECT document, older FROM comment_intake_documents ORDER BY document ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying comment_intake_documents: %v", err)
	}
	defer cidRows.Close()
	for cidRows.Next() {
		var cid ExportCommentIntakeDocument
		if err := cidRows.Scan(&cid.Document, &cid.Older); err != nil {
			return record.Envelope{}, Internalf("scanning comment_intake_documents: %v", err)
		}
		payload.CommentIntakeDocuments = append(payload.CommentIntakeDocuments, cid)
	}
	if err := cidRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating comment_intake_documents: %v", err)
	}

	// item_followups.
	fRows, err := r.Query(`
		SELECT followup_link_id, source_item_id, source_run_id, origin_kind, mode, block_reason,
		       saved_ref, entry_seq, entry_hash, title, words, criteria_json, paths_json, seat,
		       dedup_key, disposition, target_item_id, limit_scope, limit_value,
		       decided_by, decided_reason, created_at, updated_at
		  FROM item_followups
		 ORDER BY source_item_id ASC, created_at ASC, entry_seq ASC, followup_link_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying item_followups: %v", err)
	}
	defer fRows.Close()
	for fRows.Next() {
		var f ExportFollowup
		var target sql.NullString
		if err := fRows.Scan(
			&f.FollowupLinkID, &f.SourceItemID, &f.SourceRunID, &f.OriginKind, &f.Mode, &f.BlockReason,
			&f.SavedRef, &f.EntrySeq, &f.EntryHash, &f.Title, &f.Words, &f.CriteriaJSON, &f.PathsJSON, &f.Seat,
			&f.DedupKey, &f.Disposition, &target, &f.LimitScope, &f.LimitValue,
			&f.DecidedBy, &f.DecidedReason, &f.CreatedAt, &f.UpdatedAt,
		); err != nil {
			return record.Envelope{}, Internalf("scanning item_followups: %v", err)
		}
		if !included[f.SourceItemID] {
			continue
		}
		if target.Valid && included[target.String] {
			v := target.String
			f.TargetItemID = &v
		}
		payload.Followups = append(payload.Followups, f)
	}
	if err := fRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating item_followups: %v", err)
	}

	// roadmap_links, when the store has the table.
	if hasRoadmapLinks, err := tableExists(r, "roadmap_links"); err != nil {
		return record.Envelope{}, err
	} else if hasRoadmapLinks {
		rlRows, err := r.Query(`SELECT parent_roadmap, child_roadmap FROM roadmap_links ORDER BY parent_roadmap ASC, child_roadmap ASC`)
		if err != nil {
			return record.Envelope{}, Internalf("querying roadmap_links: %v", err)
		}
		defer rlRows.Close()
		for rlRows.Next() {
			var rl ExportRoadmapLink
			if err := rlRows.Scan(&rl.ParentRoadmap, &rl.ChildRoadmap); err != nil {
				return record.Envelope{}, Internalf("scanning roadmap_links: %v", err)
			}
			payload.RoadmapLinks = append(payload.RoadmapLinks, rl)
		}
		if err := rlRows.Err(); err != nil {
			return record.Envelope{}, Internalf("iterating roadmap_links: %v", err)
		}
	}

	// document_dependencies & document_change_notices.
	ddRows, err := r.Query(`SELECT dependent_doc, dependency_doc, last_seen_blob FROM document_dependencies ORDER BY dependent_doc ASC, dependency_doc ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying document_dependencies: %v", err)
	}
	defer ddRows.Close()
	for ddRows.Next() {
		var dd ExportDocumentDependency
		if err := ddRows.Scan(&dd.DependentDoc, &dd.DependencyDoc, &dd.LastSeenBlob); err != nil {
			return record.Envelope{}, Internalf("scanning document_dependencies: %v", err)
		}
		payload.DocumentDependencies = append(payload.DocumentDependencies, dd)
	}
	if err := ddRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating document_dependencies: %v", err)
	}

	dcnRows, err := r.Query(`SELECT notice_id, dependent_doc, dependency_doc, trunk_sha, old_blob, new_blob, summary, created_at, delivered_run_id, acknowledged_at FROM document_change_notices ORDER BY dependent_doc ASC, dependency_doc ASC, new_blob ASC, notice_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying document_change_notices: %v", err)
	}
	defer dcnRows.Close()
	for dcnRows.Next() {
		var dcn ExportDocumentChangeNotice
		if err := dcnRows.Scan(&dcn.NoticeID, &dcn.DependentDoc, &dcn.DependencyDoc, &dcn.TrunkSHA, &dcn.OldBlob, &dcn.NewBlob, &dcn.Summary, &dcn.CreatedAt, &dcn.DeliveredRunID, &dcn.AcknowledgedAt); err != nil {
			return record.Envelope{}, Internalf("scanning document_change_notices: %v", err)
		}
		payload.DocumentChangeNotices = append(payload.DocumentChangeNotices, dcn)
	}
	if err := dcnRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating document_change_notices: %v", err)
	}

	// item_question_waits & item_question_overrides.
	qwRows, err := r.Query(`SELECT item_id, ref_key, doc_path, question_id, heading_slug, quoted_question, section_sha256, reason, source FROM item_question_waits ORDER BY item_id ASC, ref_key ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying item_question_waits: %v", err)
	}
	defer qwRows.Close()
	for qwRows.Next() {
		var qw ExportQuestionWait
		if err := qwRows.Scan(&qw.ItemID, &qw.RefKey, &qw.DocPath, &qw.QuestionID, &qw.HeadingSlug, &qw.QuotedQuestion, &qw.SectionSHA256, &qw.Reason, &qw.Source); err != nil {
			return record.Envelope{}, Internalf("scanning item_question_waits: %v", err)
		}
		if included[qw.ItemID] {
			payload.QuestionWaits = append(payload.QuestionWaits, qw)
		}
	}
	if err := qwRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating item_question_waits: %v", err)
	}

	qoRows, err := r.Query(`SELECT item_id, ref_key, op, doc_path, question_id, heading_slug, quoted_question, section_sha256, reason, actor, created_at FROM item_question_overrides ORDER BY item_id ASC, ref_key ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying item_question_overrides: %v", err)
	}
	defer qoRows.Close()
	for qoRows.Next() {
		var qo ExportQuestionOverride
		if err := qoRows.Scan(&qo.ItemID, &qo.RefKey, &qo.Op, &qo.DocPath, &qo.QuestionID, &qo.HeadingSlug, &qo.QuotedQuestion, &qo.SectionSHA256, &qo.Reason, &qo.Actor, &qo.CreatedAt); err != nil {
			return record.Envelope{}, Internalf("scanning item_question_overrides: %v", err)
		}
		if included[qo.ItemID] {
			payload.QuestionOverrides = append(payload.QuestionOverrides, qo)
		}
	}
	if err := qoRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating item_question_overrides: %v", err)
	}

	// holds.
	hRows, err := r.Query(`SELECT hold_id, item_id, state, generation, cause, authorized_mover, release_predicate, release_after_attempt, release_tip_sha, input_digest, created_at, updated_at FROM holds ORDER BY item_id ASC, hold_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying holds: %v", err)
	}
	defer hRows.Close()
	for hRows.Next() {
		var h ExportHold
		if err := hRows.Scan(&h.HoldID, &h.ItemID, &h.State, &h.Generation, &h.Cause, &h.AuthorizedMover, &h.ReleasePredicate, &h.ReleaseAfterAttempt, &h.ReleaseTipSHA, &h.InputDigest, &h.CreatedAt, &h.UpdatedAt); err != nil {
			return record.Envelope{}, Internalf("scanning holds: %v", err)
		}
		if included[h.ItemID] {
			payload.Holds = append(payload.Holds, h)
		}
	}
	if err := hRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating holds: %v", err)
	}

	// item_sync_residue.
	var sr ExportSyncResidue
	err = r.QueryRow(`SELECT synced_at, unshared_open_ids, unshared_open_oldest, stale_doc_block_ids FROM item_sync_residue WHERE singleton = 1`).Scan(&sr.SyncedAt, &sr.UnsharedOpenIDs, &sr.UnsharedOpenOld, &sr.StaleDocBlockIDs)
	if err == nil {
		payload.SyncResidue = &sr
	} else if !errors.Is(err, sql.ErrNoRows) {
		return record.Envelope{}, Internalf("querying item_sync_residue: %v", err)
	}

	// decisions.
	decRows, err := r.Query(`SELECT decision_id, text, scope_kind, scope_ref, decided_by, decided_at, status, COALESCE(supersedes, ''), session_id FROM decisions ORDER BY decided_at ASC, decision_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying decisions: %v", err)
	}
	defer decRows.Close()
	for decRows.Next() {
		var dec ExportDecision
		if err := decRows.Scan(&dec.DecisionID, &dec.Text, &dec.ScopeKind, &dec.ScopeRef, &dec.DecidedBy, &dec.DecidedAt, &dec.Status, &dec.Supersedes, &dec.SessionID); err != nil {
			return record.Envelope{}, Internalf("scanning decision: %v", err)
		}
		payload.Decisions = append(payload.Decisions, dec)
	}
	if err := decRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating decisions: %v", err)
	}

	// mail_deliveries.
	mRows, err := r.Query(`SELECT mail_id, from_session, to_target, subject, body, created_at, acked_at, acked_by, revision, delivery FROM mail_deliveries ORDER BY created_at ASC, mail_id ASC`)
	if err != nil {
		return record.Envelope{}, Internalf("querying mail_deliveries: %v", err)
	}
	defer mRows.Close()
	for mRows.Next() {
		var m ExportMailDelivery
		var ackedAt sql.NullInt64
		var ackedBy sql.NullString
		if err := mRows.Scan(&m.MailID, &m.FromSession, &m.ToTarget, &m.Subject, &m.Body, &m.CreatedAt, &ackedAt, &ackedBy, &m.Revision, &m.Delivery); err != nil {
			return record.Envelope{}, Internalf("scanning mail_deliveries: %v", err)
		}
		if ackedAt.Valid {
			v := ackedAt.Int64
			m.AckedAt = &v
		}
		if ackedBy.Valid {
			v := ackedBy.String
			m.AckedBy = &v
		}
		payload.MailDeliveries = append(payload.MailDeliveries, m)
	}
	if err := mRows.Err(); err != nil {
		return record.Envelope{}, Internalf("iterating mail_deliveries: %v", err)
	}

	// Conditional workflow_selections.
	hasWF, hasJudgeCols, err := inspectWorkflowSelectionsTable(ctx, r)
	if err != nil {
		return record.Envelope{}, err
	}
	if hasWF {
		q := `SELECT item_id, workflow, source, graph, '', 0 FROM workflow_selections ORDER BY item_id ASC`
		if hasJudgeCols {
			q = `SELECT item_id, workflow, source, graph, judge_graph, judge_attempt FROM workflow_selections ORDER BY item_id ASC`
		}
		wfRows, err := r.Query(q)
		if err != nil {
			return record.Envelope{}, Internalf("querying workflow_selections: %v", err)
		}
		defer wfRows.Close()
		for wfRows.Next() {
			var wf ExportWorkflowSelection
			if err := wfRows.Scan(&wf.ItemID, &wf.Workflow, &wf.Source, &wf.Graph, &wf.JudgeGraph, &wf.JudgeAttempt); err != nil {
				return record.Envelope{}, Internalf("scanning workflow_selections: %v", err)
			}
			if included[wf.ItemID] {
				payload.WorkflowSelections = append(payload.WorkflowSelections, wf)
			}
		}
		if err := wfRows.Err(); err != nil {
			return record.Envelope{}, Internalf("iterating workflow_selections: %v", err)
		}
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return record.Envelope{}, Internalf("encoding queue export payload: %v", err)
	}
	at := opts.At
	if at.IsZero() {
		at = time.Unix(0, 0).UTC()
	} else {
		at = at.UTC()
	}
	sum := sha256.Sum256(raw)
	return record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          QueueExportKind,
		ID:            fmt.Sprintf("queue-export-%x", sum[:8]),
		Producer: record.Producer{
			System:  record.System,
			Utility: Utility,
			Version: Version,
		},
		CreatedAt: at,
		Payload:   raw,
	}, nil
}

func inspectWorkflowSelectionsTable(ctx context.Context, r *store.Reader) (exists bool, hasJudgeCols bool, err error) {
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='workflow_selections')`).Scan(&exists); err != nil {
		return false, false, Internalf("checking workflow_selections table: %v", err)
	}
	if !exists {
		return false, false, nil
	}
	rows, err := r.Query(`PRAGMA table_info(workflow_selections)`)
	if err != nil {
		return true, false, Internalf("inspecting workflow_selections columns: %v", err)
	}
	defer rows.Close()
	hasGraph, hasAttempt := false, false
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return true, false, Internalf("scanning workflow_selections pragma: %v", err)
		}
		switch name {
		case "judge_graph":
			hasGraph = true
		case "judge_attempt":
			hasAttempt = true
		}
	}
	return true, hasGraph && hasAttempt, rows.Err()
}

// Import validates hashes and foreign keys, then idempotently restores the queue snapshot
// inside one WriteTx, resetting leased items to in-queue and stripping unmapped commit pins.
func Import(ctx context.Context, tx *store.Tx, env record.Envelope, opts ImportOptions) (ImportReport, error) {
	var report ImportReport
	if env.RecordVersion != record.SupportedVersion {
		return report, Rejectionf("unsupported-version", env.ID, "unsupported record_version %d", env.RecordVersion)
	}
	if env.Producer.System != record.System {
		return report, Rejectionf("foreign-system", env.ID, "foreign producer system %q", env.Producer.System)
	}
	if env.Kind != QueueExportKind {
		return report, Rejectionf("wrong-kind", env.ID, "expected kind %q, got %q", QueueExportKind, env.Kind)
	}
	var payload QueueExportPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return report, Usagef("decoding queue export payload: %v", err)
	}

	if err := validateQueueExport(ctx, tx.Reader(), payload); err != nil {
		return report, err
	}

	at := opts.At
	if at.IsZero() {
		at = time.Now().UTC()
	} else {
		at = at.UTC()
	}

	d, err := itemDefinition(tx.Reader())
	if err != nil {
		return report, err
	}

	// Normalize leased items to in-queue.
	for i := range payload.Items {
		if payload.Items[i].State == "leased" {
			payload.Items[i].State = d.Ready
		}
	}

	// Restore items and criteria.
	for _, it := range payload.Items {
		exists, err := itemExists(ctx, tx.Reader(), it.ItemID)
		if err != nil {
			return report, err
		}
		if !exists {
			if err := insertExportedItem(ctx, tx, d, it, at); err != nil {
				return report, err
			}
			report.ItemsAdded++
			continue
		}
		changed, err := updateExportedItemIfNeeded(ctx, tx, d, it, at)
		if err != nil {
			return report, err
		}
		if changed {
			report.ItemsUpdated++
		} else {
			report.ItemsUnchanged++
		}
	}

	// Restore item_edges after all items exist.
	edgesByItem := make(map[string][]ExportEdge)
	for _, e := range payload.Edges {
		edgesByItem[e.ItemID] = append(edgesByItem[e.ItemID], e)
	}
	for _, it := range payload.Items {
		want := edgesByItem[it.ItemID]
		slices.SortFunc(want, func(a, b ExportEdge) int {
			return strings.Compare(a.BlockedBy, b.BlockedBy)
		})
		have, err := readAllEdgesRaw(ctx, tx.Reader(), it.ItemID)
		if err != nil {
			return report, err
		}
		if slices.Equal(have, want) {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM item_edges WHERE item_id = ?`, it.ItemID); err != nil {
			return report, Internalf("clearing edges for %s: %v", it.ItemID, err)
		}
		for _, e := range want {
			kind := e.Kind
			if kind == "" {
				kind = EdgeKindBlockedBy
			}
			if _, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES (?, ?, ?)`, e.ItemID, e.BlockedBy, kind); err != nil {
				return report, Internalf("inserting edge %s -> %s: %v", e.ItemID, e.BlockedBy, err)
			}
		}
	}

	// Restore idea_intake and <store-dir>/intake/<id>.txt.
	for _, ii := range payload.IdeaIntake {
		intakePath := ii.IntakePath
		if opts.StoreDir != "" && len(ii.IntakeBytes) > 0 {
			written, err := PreserveIdea(filepath.Join(opts.StoreDir, "intake"), ii.ItemID, ii.IntakeBytes)
			if err != nil {
				return report, Internalf("writing intake file for %s: %v", ii.ItemID, err)
			}
			intakePath = written
		}
		if _, err := tx.Exec(
			`INSERT INTO idea_intake (item_id, words_hash, words_size, words_path, intake_path)
			 VALUES (?, ?, ?, ?, ?)
			 ON CONFLICT(item_id) DO NOTHING`,
			ii.ItemID, ii.WordsHash, ii.WordsSize, ii.WordsPath, intakePath,
		); err != nil {
			return report, Internalf("inserting idea_intake for %s: %v", ii.ItemID, err)
		}
	}

	// Restore remaining tables idempotently, stripping unmapped pre-rewrite commit pins.
	if err := restoreSecondaryTables(ctx, tx, payload, at, &report); err != nil {
		return report, err
	}

	return report, nil
}

func validateQueueExport(ctx context.Context, r *store.Reader, payload QueueExportPayload) error {
	knownItems := make(map[string]bool)
	rows, err := r.Query(`SELECT item_id FROM items`)
	if err != nil {
		return Internalf("reading existing items: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return Internalf("scanning existing item id: %v", err)
		}
		knownItems[id] = true
	}
	if err := rows.Err(); err != nil {
		return Internalf("iterating existing item ids: %v", err)
	}

	seenExport := make(map[string]bool, len(payload.Items))
	for _, it := range payload.Items {
		if it.ItemID == "" {
			return Rejectionf("invalid-item", "", "exported item has empty item_id")
		}
		if seenExport[it.ItemID] {
			return Rejectionf("duplicate-item", it.ItemID, "duplicate item_id %q in export", it.ItemID)
		}
		seenExport[it.ItemID] = true
		knownItems[it.ItemID] = true
	}

	// Hash validation.
	for _, rw := range payload.RequestWords {
		if !knownItems[rw.ItemID] {
			return Rejectionf("foreign-key", rw.ItemID, "request_words references unknown item %q", rw.ItemID)
		}
		sum := fmt.Sprintf("%x", sha256.Sum256(rw.Words))
		if sum != rw.WordsHash {
			return Rejectionf("hash-mismatch", rw.ItemID, "request_words hash mismatch for %q: got %s, want %s", rw.ItemID, sum, rw.WordsHash)
		}
	}
	for _, ii := range payload.IdeaIntake {
		if !knownItems[ii.ItemID] {
			return Rejectionf("foreign-key", ii.ItemID, "idea_intake references unknown item %q", ii.ItemID)
		}
		if len(ii.IntakeBytes) > 0 {
			if len(ii.IntakeBytes) != ii.WordsSize {
				return Rejectionf("hash-mismatch", ii.ItemID, "idea_intake size mismatch for %q: got %d, want %d", ii.ItemID, len(ii.IntakeBytes), ii.WordsSize)
			}
			sum := fmt.Sprintf("%x", sha256.Sum256(ii.IntakeBytes))
			if sum != ii.WordsHash {
				return Rejectionf("hash-mismatch", ii.ItemID, "idea_intake hash mismatch for %q: got %s, want %s", ii.ItemID, sum, ii.WordsHash)
			}
		}
	}

	// Foreign key validation.
	for _, e := range payload.Edges {
		if e.ItemID == e.BlockedBy {
			return Rejectionf("edge-self", e.ItemID, "item %q cannot block itself", e.ItemID)
		}
		if !knownItems[e.ItemID] {
			return Rejectionf("foreign-key", e.ItemID, "item_edges references unknown item %q", e.ItemID)
		}
		if !knownItems[e.BlockedBy] {
			return Rejectionf("foreign-key", e.ItemID, "item_edges references unknown blocker %q", e.BlockedBy)
		}
	}
	for _, sp := range payload.ItemSplits {
		if !knownItems[sp.ParentID] {
			return Rejectionf("foreign-key", sp.ParentID, "item_splits references unknown parent %q", sp.ParentID)
		}
	}
	for _, sg := range payload.ItemSplitGaps {
		if !knownItems[sg.ParentID] || !knownItems[sg.FromPartID] || !knownItems[sg.SiblingID] {
			return Rejectionf("foreign-key", sg.ParentID, "item_split_gaps %q references unknown item", sg.GapID)
		}
	}
	for _, sc := range payload.SplitCalls {
		if !knownItems[sc.ItemID] {
			return Rejectionf("foreign-key", sc.ItemID, "split_calls references unknown item %q", sc.ItemID)
		}
	}
	for _, cb := range payload.CommentBatches {
		if !knownItems[cb.ItemID] {
			return Rejectionf("foreign-key", cb.ItemID, "comment_batches references unknown item %q", cb.ItemID)
		}
	}
	for _, f := range payload.Followups {
		if !knownItems[f.SourceItemID] {
			return Rejectionf("foreign-key", f.SourceItemID, "item_followups references unknown source item %q", f.SourceItemID)
		}
		if f.TargetItemID != nil && *f.TargetItemID != "" && !knownItems[*f.TargetItemID] {
			return Rejectionf("foreign-key", f.SourceItemID, "item_followups references unknown target item %q", *f.TargetItemID)
		}
	}
	for _, qw := range payload.QuestionWaits {
		if !knownItems[qw.ItemID] {
			return Rejectionf("foreign-key", qw.ItemID, "item_question_waits references unknown item %q", qw.ItemID)
		}
	}
	for _, qo := range payload.QuestionOverrides {
		if !knownItems[qo.ItemID] {
			return Rejectionf("foreign-key", qo.ItemID, "item_question_overrides references unknown item %q", qo.ItemID)
		}
	}
	for _, h := range payload.Holds {
		if !knownItems[h.ItemID] {
			return Rejectionf("foreign-key", h.ItemID, "holds references unknown item %q", h.ItemID)
		}
	}
	for _, rrc := range payload.RequestRewriteCalls {
		if !knownItems[rrc.ItemID] {
			return Rejectionf("foreign-key", rrc.ItemID, "request_rewrite_calls references unknown item %q", rrc.ItemID)
		}
	}
	for _, eh := range payload.ItemEditHistory {
		if !knownItems[eh.ItemID] {
			return Rejectionf("foreign-key", eh.ItemID, "item_edit_history references unknown item %q", eh.ItemID)
		}
	}
	for _, cs := range payload.CriterionSupersessions {
		if !knownItems[cs.ItemID] {
			return Rejectionf("foreign-key", cs.ItemID, "item_criterion_supersessions references unknown item %q", cs.ItemID)
		}
	}
	for _, ra := range payload.RequestAmendments {
		if !knownItems[ra.ItemID] {
			return Rejectionf("foreign-key", ra.ItemID, "request_amendments references unknown item %q", ra.ItemID)
		}
	}
	for _, rcr := range payload.RequestCriterionReplacement {
		if !knownItems[rcr.ItemID] {
			return Rejectionf("foreign-key", rcr.ItemID, "request_criterion_replacements references unknown item %q", rcr.ItemID)
		}
	}
	for _, rlu := range payload.RequestLeftUndone {
		if !knownItems[rlu.ItemID] {
			return Rejectionf("foreign-key", rlu.ItemID, "request_left_undone references unknown item %q", rlu.ItemID)
		}
	}
	for _, rad := range payload.RequestAmendmentDeferrals {
		if !knownItems[rad.ItemID] {
			return Rejectionf("foreign-key", rad.ItemID, "request_amendment_deferrals references unknown item %q", rad.ItemID)
		}
	}
	for _, rag := range payload.RequestAmendmentGaps {
		if !knownItems[rag.ItemID] {
			return Rejectionf("foreign-key", rag.ItemID, "request_amendment_gaps references unknown item %q", rag.ItemID)
		}
	}
	for _, wf := range payload.WorkflowSelections {
		if !knownItems[wf.ItemID] {
			return Rejectionf("foreign-key", wf.ItemID, "workflow_selections references unknown item %q", wf.ItemID)
		}
	}

	knownDecisions := make(map[string]bool)
	dRows, err := r.Query(`SELECT decision_id FROM decisions`)
	if err != nil {
		return Internalf("reading existing decisions: %v", err)
	}
	defer dRows.Close()
	for dRows.Next() {
		var id string
		if err := dRows.Scan(&id); err != nil {
			return Internalf("scanning existing decision id: %v", err)
		}
		knownDecisions[id] = true
	}
	if err := dRows.Err(); err != nil {
		return Internalf("iterating existing decision ids: %v", err)
	}
	for _, dec := range payload.Decisions {
		knownDecisions[dec.DecisionID] = true
	}
	for _, dec := range payload.Decisions {
		if dec.Supersedes != "" {
			if dec.Supersedes == dec.DecisionID {
				return Rejectionf("foreign-key", dec.DecisionID, "decision %q cannot supersede itself", dec.DecisionID)
			}
			if !knownDecisions[dec.Supersedes] {
				return Rejectionf("foreign-key", dec.DecisionID, "decision %q supersedes unknown decision %q", dec.DecisionID, dec.Supersedes)
			}
		}
	}
	return nil
}

func insertExportedItem(ctx context.Context, tx *store.Tx, d definition.Definition, it ExportItem, at time.Time) error {
	initialState := it.State
	if initialState != d.Ready && initialState != "not-started" {
		initialState = d.Ready
	}
	payload, err := exportItemToPayload(it, initialState)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return Internalf("encoding item %s: %v", it.ItemID, err)
	}
	env := record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          RecordKind,
		ID:            "import-" + it.ItemID,
		Producer: record.Producer{
			System:  record.System,
			Utility: Utility,
			Version: Version,
		},
		CreatedAt: at,
		Payload:   raw,
	}
	if _, err := ApplyWithReceipt(ctx, tx, env, MoveReceipt{
		FiledBy:      "import",
		By:           "owner",
		IntakeSource: it.IntakeSource,
	}); err != nil {
		return err
	}

	needsExtraUpdate := it.State != initialState ||
		it.WaitingOn != "" || it.UnderlyingState != "" ||
		it.CloseReason != "" || it.ClosedAt != "" || it.ClosedBy != "" || it.ClosedFrom != "" ||
		it.LifecycleReason != "" || it.LifecycleBy != "" || it.ResolvesVia != "" || it.Finding != "" ||
		it.EditRevision != 0
	if needsExtraUpdate {
		if _, err := tx.Exec(
			`UPDATE items
			    SET state = ?, waiting_on = ?, underlying_state = ?,
			        close_reason = ?, closed_at = ?, closed_by = ?, closed_from = ?,
			        lifecycle_reason = ?, lifecycle_by = ?, resolves_via = ?, finding = ?,
			        edit_revision = ?
			  WHERE item_id = ?`,
			it.State, it.WaitingOn, it.UnderlyingState,
			it.CloseReason, it.ClosedAt, it.ClosedBy, it.ClosedFrom,
			it.LifecycleReason, it.LifecycleBy, it.ResolvesVia, it.Finding,
			it.EditRevision,
			it.ItemID,
		); err != nil {
			return Internalf("restoring runtime fields for %s: %v", it.ItemID, err)
		}
		if it.State != initialState {
			if err := appendExportedItemUpdateEvent(tx, it, at); err != nil {
				return err
			}
		}
	}
	return nil
}

func updateExportedItemIfNeeded(ctx context.Context, tx *store.Tx, _ definition.Definition, it ExportItem, at time.Time) (bool, error) {
	stored, err := readExportItem(ctx, tx.Reader(), it.ItemID)
	if err != nil {
		return false, err
	}
	// Compare all fields except updated_at and event_seq (which are local write metadata).
	storedCmp := stored
	storedCmp.UpdatedAt = it.UpdatedAt
	storedCmp.EventSeq = it.EventSeq
	if itemsEqual(storedCmp, it) {
		return false, nil
	}
	if _, err := tx.Exec(
		`UPDATE items
		    SET title = ?, body_ref = ?, task = ?, state = ?, design_doc = ?,
		        updated_at = ?, allowed_paths = ?, shared_paths = ?, rank = ?, roadmap_file = ?, rank_before = ?, seat = ?, prose = ?,
		        workflow = ?, workflow_args = ?, judge_mode = ?, express = ?, exclusive = ?,
		        waiting_on = ?, underlying_state = ?, close_reason = ?, closed_at = ?,
		        closed_by = ?, closed_from = ?, lifecycle_reason = ?, lifecycle_by = ?,
		        resolves_via = ?, finding = ?, intake_source = ?, due_at = ?, recur_interval_ms = ?, timeout_ms = ?
		  WHERE item_id = ?`,
		it.Title, nullText(it.BodyRef), it.Task, it.State, nullText(it.DesignDoc),
		at.UnixMilli(), it.AllowedPaths, it.SharedPaths, it.Rank, it.RoadmapFile, it.RankBefore, it.Seat, it.Prose,
		it.Workflow, it.WorkflowArgs, it.JudgeMode, it.Express, it.Exclusive,
		it.WaitingOn, it.UnderlyingState, it.CloseReason, it.ClosedAt,
		it.ClosedBy, it.ClosedFrom, it.LifecycleReason, it.LifecycleBy,
		it.ResolvesVia, it.Finding, it.IntakeSource, nullableInt64(it.DueAt), nullableInt64(it.RecurIntervalMs), it.TimeoutMS,
		it.ItemID,
	); err != nil {
		return false, Internalf("updating item %s: %v", it.ItemID, err)
	}
	if _, err := tx.Exec(`DELETE FROM item_criteria WHERE item_id = ?`, it.ItemID); err != nil {
		return false, Internalf("clearing criteria for %s: %v", it.ItemID, err)
	}
	for _, c := range it.Criteria {
		if _, err := tx.Exec(
			`INSERT INTO item_criteria (item_id, criterion_id, text, state, claim_class, live_check) VALUES (?, ?, ?, ?, ?, ?)`,
			it.ItemID, c.CriterionID, c.Text, c.State, c.ClaimClass, c.LiveCheck,
		); err != nil {
			return false, Internalf("writing criterion %s/%s: %v", it.ItemID, c.CriterionID, err)
		}
	}
	if err := appendExportedItemUpdateEvent(tx, it, at); err != nil {
		return false, err
	}
	return true, nil
}

func appendExportedItemUpdateEvent(tx *store.Tx, it ExportItem, at time.Time) error {
	payload, err := exportItemToPayload(it, it.State)
	if err != nil {
		return err
	}
	payload.UpdatedAt = at.UTC().Format(time.RFC3339)
	body, err := marshalItemUpdatePayload(payload)
	if err != nil {
		return Internalf("encoding update event for %s: %v", it.ItemID, err)
	}
	seq, err := tx.Append(event.Event{
		Kind:       UpdateKind,
		ObjectType: "item",
		ObjectID:   &it.ItemID,
		Payload:    body,
		At:         at,
	})
	if err != nil {
		return Internalf("appending update event for %s: %v", it.ItemID, err)
	}
	if _, err := tx.Exec(`UPDATE items SET event_seq = ? WHERE item_id = ?`, seq, it.ItemID); err != nil {
		return Internalf("recording event_seq for %s: %v", it.ItemID, err)
	}
	return nil
}

func exportItemToPayload(it ExportItem, state string) (itemPayload, error) {
	var allowed []string
	if it.AllowedPaths != "" {
		if err := json.Unmarshal([]byte(it.AllowedPaths), &allowed); err != nil {
			return itemPayload{}, Internalf("decoding allowed_paths for %s: %v", it.ItemID, err)
		}
	}
	shared, err := decodeSharedPaths(it.SharedPaths)
	if err != nil {
		return itemPayload{}, err
	}
	var wfArgs map[string]any
	if it.WorkflowArgs != "" {
		if err := json.Unmarshal([]byte(it.WorkflowArgs), &wfArgs); err != nil {
			return itemPayload{}, Internalf("decoding workflow_args for %s: %v", it.ItemID, err)
		}
	}
	criteria := make([]criterion, len(it.Criteria))
	for i, c := range it.Criteria {
		criteria[i] = criterion{
			CriterionID: c.CriterionID,
			Text:        c.Text,
			State:       c.State,
			ClaimClass:  c.ClaimClass,
			LiveCheck:   c.LiveCheck,
		}
	}
	return itemPayload{
		ItemID:          it.ItemID,
		Title:           it.Title,
		BodyRef:         it.BodyRef,
		Task:            it.Task,
		State:           state,
		DesignDoc:       it.DesignDoc,
		AllowedPaths:    allowed,
		SharedPaths:     shared,
		Rank:            it.Rank,
		RoadmapFile:     it.RoadmapFile,
		RankBefore:      it.RankBefore,
		Seat:            it.Seat,
		Prose:           it.Prose,
		Workflow:        it.Workflow,
		WorkflowArgs:    wfArgs,
		JudgeMode:       it.JudgeMode,
		IntakeSource:    it.IntakeSource,
		Express:         it.Express != 0,
		Exclusive:       it.Exclusive != 0,
		DueAt:           it.DueAt,
		RecurIntervalMs: it.RecurIntervalMs,
		TimeoutMS:       it.TimeoutMS,
		Criteria:        criteria,
	}, nil
}

func readExportItem(ctx context.Context, r *store.Reader, itemID string) (ExportItem, error) {
	var it ExportItem
	var dueAt, recur sql.NullInt64
	timeoutCol, err := timeoutColumn(r)
	if err != nil {
		return ExportItem{}, err
	}
	err = r.QueryRow(`
		SELECT item_id, title, COALESCE(body_ref, ''), task, state, COALESCE(design_doc, ''),
		       updated_at, event_seq, allowed_paths, COALESCE(shared_paths, ''), rank, roadmap_file, rank_before, seat, prose, workflow, workflow_args,
		       judge_mode, express, exclusive, waiting_on, underlying_state, close_reason,
		       closed_at, closed_by, closed_from, lifecycle_reason, lifecycle_by, resolves_via,
		       finding, intake_source, COALESCE(edit_revision, 0), due_at, recur_interval_ms, `+timeoutCol+`
		  FROM items WHERE item_id = ?`, itemID).Scan(
		&it.ItemID, &it.Title, &it.BodyRef, &it.Task, &it.State, &it.DesignDoc,
		&it.UpdatedAt, &it.EventSeq, &it.AllowedPaths, &it.SharedPaths, &it.Rank, &it.RoadmapFile, &it.RankBefore, &it.Seat, &it.Prose, &it.Workflow, &it.WorkflowArgs,
		&it.JudgeMode, &it.Express, &it.Exclusive, &it.WaitingOn, &it.UnderlyingState, &it.CloseReason,
		&it.ClosedAt, &it.ClosedBy, &it.ClosedFrom, &it.LifecycleReason, &it.LifecycleBy, &it.ResolvesVia,
		&it.Finding, &it.IntakeSource, &it.EditRevision, &dueAt, &recur, &it.TimeoutMS,
	)
	if err != nil {
		return ExportItem{}, Internalf("reading item %s: %v", itemID, err)
	}
	if dueAt.Valid {
		v := dueAt.Int64
		it.DueAt = &v
	}
	if recur.Valid {
		v := recur.Int64
		it.RecurIntervalMs = &v
	}
	it.Criteria = []ExportCriterion{}
	rows, err := r.Query(`SELECT item_id, criterion_id, text, state, claim_class, live_check FROM item_criteria WHERE item_id = ? ORDER BY criterion_id ASC`, itemID)
	if err != nil {
		return ExportItem{}, Internalf("reading criteria for %s: %v", itemID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var c ExportCriterion
		if err := rows.Scan(&c.ItemID, &c.CriterionID, &c.Text, &c.State, &c.ClaimClass, &c.LiveCheck); err != nil {
			return ExportItem{}, Internalf("scanning criterion for %s: %v", itemID, err)
		}
		it.Criteria = append(it.Criteria, c)
	}
	return it, rows.Err()
}

func itemsEqual(a, b ExportItem) bool {
	if !equalInt64Ptr(a.DueAt, b.DueAt) || !equalInt64Ptr(a.RecurIntervalMs, b.RecurIntervalMs) {
		return false
	}
	if !slices.Equal(a.Criteria, b.Criteria) {
		return false
	}
	return a.ItemID == b.ItemID &&
		a.Title == b.Title &&
		a.BodyRef == b.BodyRef &&
		a.Task == b.Task &&
		a.State == b.State &&
		a.DesignDoc == b.DesignDoc &&
		a.AllowedPaths == b.AllowedPaths &&
		a.SharedPaths == b.SharedPaths &&
		a.Rank == b.Rank &&
		a.RoadmapFile == b.RoadmapFile &&
		a.RankBefore == b.RankBefore &&
		a.Seat == b.Seat &&
		a.Prose == b.Prose &&
		a.Workflow == b.Workflow &&
		a.WorkflowArgs == b.WorkflowArgs &&
		a.JudgeMode == b.JudgeMode &&
		a.Express == b.Express &&
		a.Exclusive == b.Exclusive &&
		a.TimeoutMS == b.TimeoutMS &&
		a.WaitingOn == b.WaitingOn &&
		a.UnderlyingState == b.UnderlyingState &&
		a.CloseReason == b.CloseReason &&
		a.ClosedAt == b.ClosedAt &&
		a.ClosedBy == b.ClosedBy &&
		a.ClosedFrom == b.ClosedFrom &&
		a.LifecycleReason == b.LifecycleReason &&
		a.LifecycleBy == b.LifecycleBy &&
		a.ResolvesVia == b.ResolvesVia &&
		a.Finding == b.Finding &&
		a.IntakeSource == b.IntakeSource &&
		a.EditRevision == b.EditRevision
}

func readAllEdgesRaw(ctx context.Context, r *store.Reader, itemID string) ([]ExportEdge, error) {
	rows, err := r.Query(`SELECT item_id, blocked_by, kind FROM item_edges WHERE item_id = ? ORDER BY blocked_by ASC`, itemID)
	if err != nil {
		return nil, Internalf("reading edges for %s: %v", itemID, err)
	}
	defer rows.Close()
	var out []ExportEdge
	for rows.Next() {
		var e ExportEdge
		if err := rows.Scan(&e.ItemID, &e.BlockedBy, &e.Kind); err != nil {
			return nil, Internalf("scanning edge for %s: %v", itemID, err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func restoreSecondaryTables(ctx context.Context, tx *store.Tx, payload QueueExportPayload, at time.Time, report *ImportReport) error {
	for _, dw := range payload.DesignWithoutItem {
		if _, err := tx.Exec(`INSERT INTO design_without_item (document, roadmap, roadmap_line, first_seen) VALUES (?, ?, ?, ?) ON CONFLICT(document) DO NOTHING`,
			dw.Document, dw.Roadmap, dw.RoadmapLine, dw.FirstSeen); err != nil {
			return Internalf("inserting design_without_item %s: %v", dw.Document, err)
		}
	}
	if err := ensureRequestWordsNonUnique(ctx, tx); err != nil {
		return err
	}
	for _, rw := range payload.RequestWords {
		if _, err := tx.Exec(`INSERT INTO request_words (item_id, words_hash, words, input_hash, filed_by, dedup_key, seat_explicit) VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(item_id) DO NOTHING`,
			rw.ItemID, rw.WordsHash, rw.Words, rw.InputHash, rw.FiledBy, rw.DedupKey, rw.SeatExplicit); err != nil {
			return Internalf("inserting request_words %s: %v", rw.ItemID, err)
		}
	}
	for _, rrc := range payload.RequestRewriteCalls {
		if _, err := tx.Exec(`INSERT INTO request_rewrite_calls (call_id, item_id, caller, flaws_json, evidence, status, design_run_id, amendment_id, no_change_reason, created_at, answered_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(call_id) DO NOTHING`,
			rrc.CallID, rrc.ItemID, rrc.Caller, rrc.FlawsJSON, rrc.Evidence, rrc.Status, rrc.DesignRunID, rrc.AmendmentID, rrc.NoChangeReason, rrc.CreatedAt, rrc.AnsweredAt); err != nil {
			return Internalf("inserting request_rewrite_calls %s: %v", rrc.CallID, err)
		}
	}
	for _, eh := range payload.ItemEditHistory {
		if _, err := tx.Exec(`INSERT INTO item_edit_history (edit_id, item_id, revision, edited_by, reason, edited_at, before_json, after_json, wording_changed) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(edit_id) DO NOTHING`,
			eh.EditID, eh.ItemID, eh.Revision, eh.EditedBy, eh.Reason, eh.EditedAt, eh.BeforeJSON, eh.AfterJSON, eh.WordingChanged); err != nil {
			return Internalf("inserting item_edit_history %s: %v", eh.EditID, err)
		}
	}
	for _, cs := range payload.CriterionSupersessions {
		if _, err := tx.Exec(`INSERT INTO item_criterion_supersessions (item_id, criterion_id, seq, prior_text, prior_hash, new_text, new_hash, reason, "by", at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(item_id, criterion_id, seq) DO NOTHING`,
			cs.ItemID, cs.CriterionID, cs.Seq, cs.PriorText, cs.PriorHash, cs.NewText, cs.NewHash, cs.Reason, cs.By, cs.At); err != nil {
			return Internalf("inserting item_criterion_supersessions %s/%s#%d: %v", cs.ItemID, cs.CriterionID, cs.Seq, err)
		}
	}
	for _, ra := range payload.RequestAmendments {
		if _, err := tx.Exec(`INSERT INTO request_amendments (amendment_id, item_id, seq, design_run_id, call_ids_json, statement_json, content_hash, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(amendment_id) DO NOTHING`,
			ra.AmendmentID, ra.ItemID, ra.Seq, ra.DesignRunID, ra.CallIDsJSON, ra.StatementJSON, ra.ContentHash, ra.CreatedAt); err != nil {
			return Internalf("inserting request_amendments %s: %v", ra.AmendmentID, err)
		}
	}
	for _, rcr := range payload.RequestCriterionReplacement {
		if _, err := tx.Exec(`INSERT INTO request_criterion_replacements (amendment_id, item_id, criterion_id, action, old_text, new_text, followup_id, reason) VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(amendment_id, criterion_id) DO NOTHING`,
			rcr.AmendmentID, rcr.ItemID, rcr.CriterionID, rcr.Action, rcr.OldText, rcr.NewText, rcr.FollowupID, rcr.Reason); err != nil {
			return Internalf("inserting request_criterion_replacements %s/%s: %v", rcr.AmendmentID, rcr.CriterionID, err)
		}
	}
	for _, rlu := range payload.RequestLeftUndone {
		// Strip unmapped pre-rewrite head_sha.
		if _, err := tx.Exec(`INSERT INTO request_left_undone (entry_id, item_id, run_id, head_sha, seq, quote, criterion_id, reason, evidence, status, design_run_id, amendment_id, answer_note, created_at, answered_at) VALUES (?, ?, ?, '', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(entry_id) DO NOTHING`,
			rlu.EntryID, rlu.ItemID, rlu.RunID, rlu.Seq, rlu.Quote, rlu.CriterionID, rlu.Reason, rlu.Evidence, rlu.Status, rlu.DesignRunID, rlu.AmendmentID, rlu.AnswerNote, rlu.CreatedAt, rlu.AnsweredAt); err != nil {
			return Internalf("inserting request_left_undone %s: %v", rlu.EntryID, err)
		}
	}
	for _, rad := range payload.RequestAmendmentDeferrals {
		if _, err := tx.Exec(`INSERT INTO request_amendment_deferrals (amendment_id, item_id, label, is_remaining, case_text, followup_id, existing) VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(amendment_id, label) DO NOTHING`,
			rad.AmendmentID, rad.ItemID, rad.Label, rad.IsRemaining, rad.CaseText, rad.FollowupID, rad.Existing); err != nil {
			return Internalf("inserting request_amendment_deferrals %s/%s: %v", rad.AmendmentID, rad.Label, err)
		}
	}
	for _, rag := range payload.RequestAmendmentGaps {
		// Strip unmapped pre-rewrite evaluated_head.
		if _, err := tx.Exec(`INSERT INTO request_amendment_gaps (gap_id, amendment_id, item_id, followup_id, followup_label, case_text, evidence, evaluated_head, actor, recorded_at) VALUES (?, ?, ?, ?, ?, ?, ?, '', ?, ?) ON CONFLICT(gap_id) DO NOTHING`,
			rag.GapID, rag.AmendmentID, rag.ItemID, rag.FollowupID, rag.FollowupLabel, rag.CaseText, rag.Evidence, rag.Actor, rag.RecordedAt); err != nil {
			return Internalf("inserting request_amendment_gaps %s: %v", rag.GapID, err)
		}
	}
	for _, rdr := range payload.RequestDeferredReleases {
		if _, err := tx.Exec(`INSERT INTO request_deferred_releases (followup_id, owner_words, released_by, released_at) VALUES (?, ?, ?, ?) ON CONFLICT(followup_id) DO NOTHING`,
			rdr.FollowupID, rdr.OwnerWords, rdr.ReleasedBy, rdr.ReleasedAt); err != nil {
			return Internalf("inserting request_deferred_releases %s: %v", rdr.FollowupID, err)
		}
	}
	for _, sp := range payload.ItemSplits {
		if _, err := tx.Exec(`INSERT INTO item_splits (parent_id, statement) VALUES (?, ?) ON CONFLICT(parent_id) DO NOTHING`,
			sp.ParentID, sp.Statement); err != nil {
			return Internalf("inserting item_splits %s: %v", sp.ParentID, err)
		}
	}
	for _, sg := range payload.ItemSplitGaps {
		// Strip unmapped pre-rewrite evaluated_head.
		if _, err := tx.Exec(`INSERT INTO item_split_gaps (gap_id, parent_id, from_part_id, from_part_label, sibling_id, sibling_label, case_text, paths, evidence, evaluated_head, actor, recorded_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?) ON CONFLICT(gap_id) DO NOTHING`,
			sg.GapID, sg.ParentID, sg.FromPartID, sg.FromPartLabel, sg.SiblingID, sg.SiblingLabel, sg.CaseText, sg.Paths, sg.Evidence, sg.Actor, sg.RecordedAt); err != nil {
			return Internalf("inserting item_split_gaps %s: %v", sg.GapID, err)
		}
	}
	for _, sc := range payload.SplitCalls {
		// Strip unmapped pre-rewrite donor_ref, donor_sha, base_sha commit pins.
		if _, err := tx.Exec(`INSERT INTO split_calls (call_id, item_id, caller, run_id, donor_ref, donor_sha, base_sha, signals, status, design_run_id, amendment_id, no_split_reason, last_rejection_reason, created_at, answered_at) VALUES (?, ?, ?, ?, '', '', '', ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(call_id) DO NOTHING`,
			sc.CallID, sc.ItemID, sc.Caller, sc.RunID, sc.Signals, sc.Status, sc.DesignRunID, sc.AmendmentID, sc.NoSplitReason, sc.LastRejectionReason, sc.CreatedAt, sc.AnsweredAt); err != nil {
			return Internalf("inserting split_calls %d: %v", sc.CallID, err)
		}
	}
	for _, cb := range payload.CommentBatches {
		if _, err := tx.Exec(`INSERT INTO comment_batches (item_id, document, batch) VALUES (?, ?, ?) ON CONFLICT(item_id) DO NOTHING`,
			cb.ItemID, cb.Document, cb.Batch); err != nil {
			return Internalf("inserting comment_batches %s: %v", cb.ItemID, err)
		}
	}
	for _, ct := range payload.CommentTaken {
		if _, err := tx.Exec(`INSERT INTO comment_taken (document, comment_id, turns, changed) VALUES (?, ?, ?, ?) ON CONFLICT(document, comment_id, turns, changed) DO NOTHING`,
			ct.Document, ct.CommentID, ct.Turns, ct.Changed); err != nil {
			return Internalf("inserting comment_taken %s/%s: %v", ct.Document, ct.CommentID, err)
		}
	}
	if payload.CommentIntake != nil {
		if _, err := tx.Exec(`INSERT INTO comment_intake (id, first_intake, last_answer, unavailable) VALUES (?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
			payload.CommentIntake.ID, payload.CommentIntake.FirstIntake, payload.CommentIntake.LastAnswer, payload.CommentIntake.Unavailable); err != nil {
			return Internalf("inserting comment_intake: %v", err)
		}
	}
	for _, cid := range payload.CommentIntakeDocuments {
		if _, err := tx.Exec(`INSERT INTO comment_intake_documents (document, older) VALUES (?, ?) ON CONFLICT(document) DO NOTHING`,
			cid.Document, cid.Older); err != nil {
			return Internalf("inserting comment_intake_documents %s: %v", cid.Document, err)
		}
	}
	for _, f := range payload.Followups {
		var target any
		if f.TargetItemID != nil && *f.TargetItemID != "" {
			target = *f.TargetItemID
		}
		if _, err := tx.Exec(`
			INSERT INTO item_followups (
				followup_link_id, source_item_id, source_run_id, origin_kind, mode, block_reason,
				saved_ref, entry_seq, entry_hash, title, words, criteria_json, paths_json, seat,
				dedup_key, disposition, target_item_id, limit_scope, limit_value,
				decided_by, decided_reason, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(followup_link_id) DO NOTHING`,
			f.FollowupLinkID, f.SourceItemID, f.SourceRunID, f.OriginKind, f.Mode, f.BlockReason,
			f.SavedRef, f.EntrySeq, f.EntryHash, f.Title, f.Words, f.CriteriaJSON, f.PathsJSON, f.Seat,
			f.DedupKey, f.Disposition, target, f.LimitScope, f.LimitValue,
			f.DecidedBy, f.DecidedReason, f.CreatedAt, f.UpdatedAt,
		); err != nil {
			return Internalf("inserting item_followups %s: %v", f.FollowupLinkID, err)
		}
	}
	for _, dd := range payload.DocumentDependencies {
		if _, err := tx.Exec(`INSERT INTO document_dependencies (dependent_doc, dependency_doc, last_seen_blob) VALUES (?, ?, ?) ON CONFLICT(dependent_doc, dependency_doc) DO NOTHING`,
			dd.DependentDoc, dd.DependencyDoc, dd.LastSeenBlob); err != nil {
			return Internalf("inserting document_dependencies %s->%s: %v", dd.DependentDoc, dd.DependencyDoc, err)
		}
	}
	for _, rl := range payload.RoadmapLinks {
		if _, err := tx.Exec(`INSERT INTO roadmap_links (parent_roadmap, child_roadmap) VALUES (?, ?) ON CONFLICT(parent_roadmap, child_roadmap) DO NOTHING`,
			rl.ParentRoadmap, rl.ChildRoadmap); err != nil {
			return Internalf("inserting roadmap_links %s->%s: %v", rl.ParentRoadmap, rl.ChildRoadmap, err)
		}
	}
	for _, dcn := range payload.DocumentChangeNotices {
		// Strip unmapped pre-rewrite trunk_sha.
		if _, err := tx.Exec(`INSERT INTO document_change_notices (notice_id, dependent_doc, dependency_doc, trunk_sha, old_blob, new_blob, summary, created_at, delivered_run_id, acknowledged_at) VALUES (?, ?, ?, '', ?, ?, ?, ?, ?, ?) ON CONFLICT(notice_id) DO NOTHING`,
			dcn.NoticeID, dcn.DependentDoc, dcn.DependencyDoc, dcn.OldBlob, dcn.NewBlob, dcn.Summary, dcn.CreatedAt, dcn.DeliveredRunID, dcn.AcknowledgedAt); err != nil {
			return Internalf("inserting document_change_notices %s: %v", dcn.NoticeID, err)
		}
	}
	for _, qw := range payload.QuestionWaits {
		if _, err := tx.Exec(`INSERT INTO item_question_waits (item_id, ref_key, doc_path, question_id, heading_slug, quoted_question, section_sha256, reason, source) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(item_id, ref_key) DO NOTHING`,
			qw.ItemID, qw.RefKey, qw.DocPath, qw.QuestionID, qw.HeadingSlug, qw.QuotedQuestion, qw.SectionSHA256, qw.Reason, qw.Source); err != nil {
			return Internalf("inserting item_question_waits %s/%s: %v", qw.ItemID, qw.RefKey, err)
		}
	}
	for _, qo := range payload.QuestionOverrides {
		if _, err := tx.Exec(`INSERT INTO item_question_overrides (item_id, ref_key, op, doc_path, question_id, heading_slug, quoted_question, section_sha256, reason, actor, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(item_id, ref_key) DO NOTHING`,
			qo.ItemID, qo.RefKey, qo.Op, qo.DocPath, qo.QuestionID, qo.HeadingSlug, qo.QuotedQuestion, qo.SectionSHA256, qo.Reason, qo.Actor, qo.CreatedAt); err != nil {
			return Internalf("inserting item_question_overrides %s/%s: %v", qo.ItemID, qo.RefKey, err)
		}
	}
	for _, h := range payload.Holds {
		// Strip unmapped pre-rewrite release_tip_sha.
		if _, err := tx.Exec(`INSERT INTO holds (hold_id, item_id, state, generation, cause, authorized_mover, release_predicate, release_after_attempt, release_tip_sha, input_digest, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?) ON CONFLICT(hold_id) DO NOTHING`,
			h.HoldID, h.ItemID, h.State, h.Generation, h.Cause, h.AuthorizedMover, h.ReleasePredicate, h.ReleaseAfterAttempt, h.InputDigest, h.CreatedAt, h.UpdatedAt); err != nil {
			return Internalf("inserting holds %s: %v", h.HoldID, err)
		}
	}
	if payload.SyncResidue != nil {
		if _, err := tx.Exec(`INSERT INTO item_sync_residue (singleton, synced_at, unshared_open_ids, unshared_open_oldest, stale_doc_block_ids) VALUES (1, ?, ?, ?, ?) ON CONFLICT(singleton) DO NOTHING`,
			payload.SyncResidue.SyncedAt, payload.SyncResidue.UnsharedOpenIDs, payload.SyncResidue.UnsharedOpenOld, payload.SyncResidue.StaleDocBlockIDs); err != nil {
			return Internalf("inserting item_sync_residue: %v", err)
		}
	}

	// Decisions: topological order by supersedes so FK succeeds.
	orderedDecisions := orderDecisionsForImport(payload.Decisions)
	for _, dec := range orderedDecisions {
		var exists bool
		if err := tx.Reader().QueryRow(`SELECT EXISTS(SELECT 1 FROM decisions WHERE decision_id = ?)`, dec.DecisionID).Scan(&exists); err != nil {
			return Internalf("checking decision %s: %v", dec.DecisionID, err)
		}
		if exists {
			continue
		}
		if _, err := tx.Exec(
			`INSERT INTO decisions (decision_id, text, scope_kind, scope_ref, decided_by, decided_at, status, supersedes, session_id)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			dec.DecisionID, dec.Text, dec.ScopeKind, dec.ScopeRef, dec.DecidedBy, dec.DecidedAt, dec.Status, nullText(dec.Supersedes), dec.SessionID,
		); err != nil {
			return Internalf("inserting decision %s: %v", dec.DecisionID, err)
		}
		dp := decisionPayload{
			DecisionID: dec.DecisionID,
			Text:       dec.Text,
			Scope:      decisionScope{Kind: dec.ScopeKind, Ref: dec.ScopeRef},
			DecidedBy:  dec.DecidedBy,
			DecidedAt:  time.UnixMilli(dec.DecidedAt).UTC().Format(time.RFC3339),
			Status:     dec.Status,
			Supersedes: dec.Supersedes,
			SessionID:  dec.SessionID,
		}
		if err := appendDecisionEvent(ctx, tx, DecisionRecordKind, dec.DecisionID, dp, time.UnixMilli(dec.DecidedAt).UTC()); err != nil {
			return err
		}
		report.DecisionsImported++
	}

	// Mail deliveries.
	for _, m := range payload.MailDeliveries {
		var exists bool
		if err := tx.Reader().QueryRow(`SELECT EXISTS(SELECT 1 FROM mail_deliveries WHERE mail_id = ?)`, m.MailID).Scan(&exists); err != nil {
			return Internalf("checking mail %s: %v", m.MailID, err)
		}
		if exists {
			continue
		}
		if _, err := tx.Exec(
			`INSERT INTO mail_deliveries (mail_id, from_session, to_target, subject, body, created_at, acked_at, acked_by, revision, delivery)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			m.MailID, m.FromSession, m.ToTarget, m.Subject, m.Body, m.CreatedAt, nullableInt64(m.AckedAt), nullableString(m.AckedBy), m.Revision, m.Delivery,
		); err != nil {
			return Internalf("inserting mail %s: %v", m.MailID, err)
		}
		mp := mailPayload{
			MailID:      m.MailID,
			FromSession: m.FromSession,
			ToTarget:    m.ToTarget,
			Subject:     m.Subject,
			Body:        m.Body,
			CreatedAt:   time.UnixMilli(m.CreatedAt).UTC().Format(time.RFC3339),
			Revision:    m.Revision,
			Delivery:    m.Delivery,
		}
		if m.AckedAt != nil {
			mp.AckedAt = time.UnixMilli(*m.AckedAt).UTC().Format(time.RFC3339)
		}
		if m.AckedBy != nil {
			mp.AckedBy = *m.AckedBy
		}
		if err := appendMailEvent(ctx, tx, MailSendKind, m.MailID, mp, time.UnixMilli(m.CreatedAt).UTC()); err != nil {
			return err
		}
		if m.AckedAt != nil {
			if err := appendMailEvent(ctx, tx, MailAckKind, m.MailID, mp, time.UnixMilli(*m.AckedAt).UTC()); err != nil {
				return err
			}
		}
		report.MailImported++
	}

	// Conditional workflow_selections.
	if len(payload.WorkflowSelections) > 0 {
		hasWF, hasJudgeCols, err := inspectWorkflowSelectionsTable(ctx, tx.Reader())
		if err != nil {
			return err
		}
		if hasWF {
			for _, wf := range payload.WorkflowSelections {
				if hasJudgeCols {
					if _, err := tx.Exec(
						`INSERT INTO workflow_selections (item_id, workflow, source, graph, judge_graph, judge_attempt)
						 VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(item_id) DO NOTHING`,
						wf.ItemID, wf.Workflow, wf.Source, wf.Graph, wf.JudgeGraph, wf.JudgeAttempt,
					); err != nil {
						return Internalf("inserting workflow_selections %s: %v", wf.ItemID, err)
					}
				} else {
					if _, err := tx.Exec(
						`INSERT INTO workflow_selections (item_id, workflow, source, graph)
						 VALUES (?, ?, ?, ?) ON CONFLICT(item_id) DO NOTHING`,
						wf.ItemID, wf.Workflow, wf.Source, wf.Graph,
					); err != nil {
						return Internalf("inserting workflow_selections %s: %v", wf.ItemID, err)
					}
				}
			}
		}
	}
	_ = at
	return nil
}

func orderDecisionsForImport(in []ExportDecision) []ExportDecision {
	if len(in) <= 1 {
		return in
	}
	byID := make(map[string]ExportDecision, len(in))
	for _, d := range in {
		byID[d.DecisionID] = d
	}
	visited := make(map[string]bool, len(in))
	out := make([]ExportDecision, 0, len(in))
	var visit func(id string)
	visit = func(id string) {
		if visited[id] {
			return
		}
		visited[id] = true
		d, ok := byID[id]
		if !ok {
			return
		}
		if d.Supersedes != "" {
			visit(d.Supersedes)
		}
		out = append(out, d)
	}
	for _, d := range in {
		visit(d.DecisionID)
	}
	return out
}

func nullableString(v *string) any {
	if v == nil {
		return nil
	}
	return *v
}
