package amendment

import (
	"github.com/mschulkind-oss/tillr-item/item"
)

const (
	// ReasonRewriteCallDesign holds or dispatches an item with a pending rewrite call
	// on the design seat.
	ReasonRewriteCallDesign = "rewrite-call-design"

	// AmendmentStatementFile is the output filename for a design seat's amendment.
	AmendmentStatementFile = "amendment-statement.json"

	// SplitStatementFile is the output filename when the design seat answers F5 with a split.
	SplitStatementFile = "split-statement.json"

	// RewriteCallRejectedKind records a malformed or rejected amendment/split statement
	// on a pending rewrite call so the next design run sees why it was refused.
	RewriteCallRejectedKind = "drain.rewrite_call.rejected"
)

// Criterion is one item criterion shown in a brief.
type Criterion struct {
	CriterionID string
	Text        string
	State       string
}

// BriefContext carries everything the design seat needs to answer a pending rewrite call.
type BriefContext struct {
	Call                item.RewriteCall
	RequestWords        string
	Criteria            []Criterion
	EarlierAmendments   []item.Amendment
	Flaws               []item.Flaw
	CandidateDiff       string
	LastRejectionReason string
	DurableDir          string
}

// SettleOutcomeKind identifies which of the four design-seat answers was returned.
type SettleOutcomeKind string

const (
	SettleAmended    SettleOutcomeKind = "amended"
	SettleSplit      SettleOutcomeKind = "split"
	SettleNoChange   SettleOutcomeKind = "no-change"
	SettleOwner      SettleOutcomeKind = "owner"
	SettleMalformed  SettleOutcomeKind = "malformed"
	SettleUnanswered SettleOutcomeKind = "unanswered"
)

// Answer is the parsed result of a design-seat run for a rewrite call.
type Answer struct {
	Kind           SettleOutcomeKind
	Raw            []byte
	NoChangeReason string
	OwnerObstacle  string
	ErrorReason    string
}
