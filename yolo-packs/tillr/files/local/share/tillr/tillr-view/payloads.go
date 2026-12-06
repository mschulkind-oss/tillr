package main

import "github.com/mschulkind-oss/tillr-item/rollup"

// The payload shapes in this file are copies of shapes other utilities own. Design §5.9
// makes the record stream the only coupling between utilities — "no utility calls
// another in-process" — so tillr-view decodes what it needs with its own structs rather
// than importing tools/tillr-item/item, tools/tillr-land/land, tools/tillr-gate or
// tools/tillr-run/run. The duplication is the boundary, not an oversight: a change to
// one of those payloads is a change to the record contract, and this copy is where a
// reader sees that the change was not honoured here.
//
// Each struct names the utility that owns its input shape. Item presentation hides
// the legacy rank key and adds the computed place.

// itemRecord is the item.record payload, owned by tools/tillr-item/item (itemPayload):
// design §5.3's field list, plus the two fields the store sets and the input never
// carries.
type itemRecord struct {
	ItemID    string      `json:"item_id"`
	Title     string      `json:"title"`
	BodyRef   string      `json:"body_ref"`
	State     string      `json:"state"`
	Criteria  []criterion `json:"criteria"`
	BlockedBy []string    `json:"blocked_by"`
	// Rank is the item's place in the queue's order as the item record carries it: a
	// sparse lexical token over the store's rank alphabet, compared as a plain string,
	// and empty for an item the queue sorts after every ranked one. It is the same
	// spelling the store column has, because the two are the same fact.
	Rank             string `json:"rank"` // decoded from legacy records; hidden by MarshalJSON
	Place            int    `json:"place,omitempty"`
	DesignDoc        string `json:"design_doc,omitempty"`
	IntakeSource     string `json:"intake_source,omitempty"`
	Category         string `json:"category,omitempty"`
	RoadmapMilestone string `json:"roadmap_milestone,omitempty"`
	UpdatedAt        string `json:"updated_at,omitempty"`
	EventSeq         int64  `json:"event_seq,omitempty"`
	// Questions and QuestionsSource are the read-through of the design document the
	// item points at. They are never stored: the document is the only copy, so the
	// assembly overwrites whatever the record carried with what the document says now.
	Questions       []question `json:"questions,omitempty"`
	QuestionsSource string     `json:"questions_source,omitempty"`
	// QuestionsState is which of the three answers the index gave for the document:
	// questions-ok (the tool's list), questions-unknown (the tool was absent, failed or
	// timed out), or design-doc-missing (the tree does not hold the file). It is never
	// empty for an item that names a document, and the empty list above is only the
	// first of those.
	QuestionsState string `json:"questions_state,omitempty"`
	// QuestionRefs are the open questions a companion task waits on (title and dependency
	// reason included), and Rollup is the landed / draining / waiting count on a design's
	// own item; both come from the recorded waits and the question index, never the record.
	QuestionRefs      []rollup.Question         `json:"question_refs,omitempty"`
	DependencyNotices []rollup.DependencyNotice `json:"dependency_notices,omitempty"`
	Rollup            *rollup.Design            `json:"rollup,omitempty"`
}

type workingMethodCounts struct {
	Unshared  int `json:"unshared_working_methods"`
	Candidate int `json:"candidate"`
	Suspect   int `json:"suspect"`
}

// criterion is one acceptance criterion of an item.
type criterion struct {
	CriterionID string `json:"criterion_id"`
	Text        string `json:"text"`
	State       string `json:"state"`
	ClaimClass  string `json:"claim_class,omitempty"`
	LiveCheck   string `json:"live_check,omitempty"`
}

// owedProof is one unproved live-run criterion on a landed item, projected against
// the item's latest unreverted landing sequence watermark (docs/design/tillr-owed-live-proof.md Section 3.3).
type owedProof struct {
	CriterionID string `json:"criterion_id"`
	Text        string `json:"text"`
	LiveCheck   string `json:"live_check,omitempty"`
	Environment string `json:"environment,omitempty"`
	LandedSHA   string `json:"landed_sha"`
	LiveState   string `json:"live_state"`
	LiveRunID   string `json:"live_run_id,omitempty"`
	Mover       string `json:"mover"`
	Since       string `json:"since"`
}

// queueOwedProofSummary is one landed item's owed-proof summary on SnapshotData, ordered
// oldest-landed first.
type queueOwedProofSummary struct {
	ItemID         string   `json:"item_id"`
	Title          string   `json:"title"`
	LandedSHA      string   `json:"landed_sha"`
	LandedSeq      int64    `json:"landed_seq,omitempty"`
	CriterionIDs   []string `json:"criterion_ids"`
	CriterionID    string   `json:"criterion_id,omitempty"`
	LiveCheck      string   `json:"live_check,omitempty"`
	Environment    string   `json:"environment,omitempty"`
	LiveState      string   `json:"live_state"`
	Mover          string   `json:"mover"`
	Since          string   `json:"since"`
	DependentCount int      `json:"dependent_count"`
}

// liveProofFlag marks a direct or transitive dependent whose upstream blocker owes or
// failed a live-run proof.
type liveProofFlag struct {
	BlockerID   string `json:"blocker_id"`
	CriterionID string `json:"criterion_id"`
	LiveCheck   string `json:"live_check,omitempty"`
	LandedSHA   string `json:"landed_sha"`
	Status      string `json:"status"`
}

// liveRunView summarizes one recorded drain.live-run event for ItemDetailPane.
type liveRunView struct {
	LiveRunID       string `json:"live_run_id"`
	CheckID         string `json:"check_id"`
	Environment     string `json:"environment,omitempty"`
	Result          string `json:"result"`
	EvaluatedCommit string `json:"evaluated_commit"`
	LogPath         string `json:"log_path,omitempty"`
	RecordedAt      string `json:"recorded_at,omitempty"`
}

// candidate is one candidates-table row as the status report carries it. It is not a
// record: no utility writes a land.candidate record.
type candidate struct {
	CandidateID string `json:"candidate_id"`
	ItemID      string `json:"item_id"`
	BaseRef     string `json:"base_ref"`
	BaseSHA     string `json:"base_sha"`
	HeadSHA     string `json:"head_sha"`
	TreeSHA     string `json:"tree_sha"`
	State       string `json:"state"`
	EnqueuedAt  string `json:"enqueued_at"`
}

// attempt is one attempts-table row as the status report carries it. It is not a
// record: no utility writes a land.attempt record. Result is one of landed, isolated or
// refused, and Reason is empty on a landed attempt.
type attempt struct {
	AttemptID   string `json:"attempt_id"`
	CandidateID string `json:"candidate_id"`
	VerdictID   string `json:"verdict_id"`
	Result      string `json:"result"`
	Reason      string `json:"reason"`
	TrunkBefore string `json:"trunk_before"`
	TrunkAfter  string `json:"trunk_after"`
}

// verdict is the gate.verdict payload, owned by tools/tillr-gate (contract/verdict/):
// the contract's top-level fields, with the inherited failures. It binds a tree, not a
// candidate id.
type verdict struct {
	VerdictID      string         `json:"verdict_id"`
	PlanID         string         `json:"plan_id"`
	RegistryDigest string         `json:"registry_digest"`
	BaseSHA        string         `json:"base_sha"`
	TreeSHA        string         `json:"tree_sha"`
	Result         string         `json:"result"`
	Checks         []verdictCheck `json:"checks"`
	// InheritedFailures are the checks that failed on the candidate and on the trunk tip.
	InheritedFailures []inheritedFailure `json:"inherited_failures,omitempty"`
}

// inheritedFailure is one check that failed on both the candidate and the trunk tip.
type inheritedFailure struct {
	CheckID string `json:"check_id"`
	TipSHA  string `json:"tip_sha,omitempty"`
	LogRef  string `json:"log_ref,omitempty"`
	Output  string `json:"output,omitempty"`
}

// verdictCheck is one check's outcome as the verdict carries it.
type verdictCheck struct {
	CheckID    string `json:"check_id"`
	Result     string `json:"result"`
	DurationMS int64  `json:"duration_ms"`
	LogRef     string `json:"log_ref"`
}

// runRecord is the run.record payload, owned by tools/tillr-run/run (Record): design
// §5.6's field list, field for field. ExitCode is a pointer because "the process ran
// and exited 0" and "there was no process to have a code" are different answers.
// ItemID is the item the run was dispatched for, and it is absent when the run named
// none (D-UT19): the field is optional, so an absent one is an absence rather than an
// empty id.
type runRecord struct {
	RunID        string        `json:"run_id"`
	ItemID       string        `json:"item_id,omitempty"`
	LaneID       string        `json:"lane_id"`
	Backend      string        `json:"backend"`
	Seat         string        `json:"seat,omitempty"`
	Workflow     string        `json:"workflow,omitempty"`
	Node         string        `json:"node,omitempty"`
	State        string        `json:"state"`
	ExitCode     *int          `json:"exit_code,omitempty"`
	StartedAt    string        `json:"started_at"`
	FinishedAt   string        `json:"finished_at"`
	EventSeq     int64         `json:"event_seq"`
	ArtifactRefs []artifactRef `json:"artifact_refs"`
}

// artifactRef is one artifact a run produced, as the record carries it.
type artifactRef struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
}

// runRequest is the run.request payload, owned by tools/tillr-run/run (Request). Only
// the two fields the run join needs are read: it is the one record in the stream that
// names both the item a run was dispatched for and the lane it ran on.
type runRequest struct {
	RunID  string `json:"run_id"`
	ItemID string `json:"item_id"`
	LaneID string `json:"lane_id"`
}
