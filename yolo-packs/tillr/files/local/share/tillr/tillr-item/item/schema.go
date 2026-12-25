// Package item is the item utility's contract: its tables, its event kinds and its one
// record→row mapping. It is a package rather than part of main because a main package
// cannot be imported, and a materializer registered only from main would be
// unreachable from any test process — which is the whole of OQ-L2's one-mapping claim.
package item

import (
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-item/schema"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

// The record kinds and event kinds item owns. The record kinds are stdout records and
// are deliberately not registered as events: a rejection asserts no state transition,
// and registering it as appendable would claim one.
const (
	// RecordKind is the record apply emits and the seed materializer consumes.
	RecordKind = "item.record"
	// RejectionKind is the record a negative decision carries.
	RejectionKind = "item.rejection"
	// AddKind is the event appended in the transaction that first writes an item.
	AddKind = schema.AddKind
	// UpdateKind is the event appended in the transaction that rewrites an item.
	UpdateKind = schema.UpdateKind
	// DecisionRecordKind is the record a decision face emits, and the event appended
	// in the transaction that writes a decision row.
	DecisionRecordKind = "decision.record"
	// DecisionRevokeKind is the event appended in the transaction that revokes one.
	DecisionRevokeKind = "decision.revoke"
	// MailRecordKind is the record a mail face emits.
	MailRecordKind = "mail.delivery"
	// MailSendKind is the event appended in the transaction that records a delivery.
	MailSendKind = "mail.send"
	// MailAckKind is the event appended in the transaction that acknowledges one.
	MailAckKind = "mail.ack"
	// VerdictRecordKind is the record the verdict face emits, and the event appended in
	// the transaction that moves a criterion's state: the verdict is the one writer of
	// that state, so the record and the event that records it are one kind.
	VerdictRecordKind = "item.verdict"
	// GrantRecordKind registers historical grant events for reading only.
	GrantRecordKind = "item.grant"
	// DepKind is the event appended when an actor links waiters to a blocker
	// (`tillr item dep --add --by <actor>`); it carries added_by.
	DepKind = "item.dep"
	// DependencyNoticeKind is the event appended when a substantive change to a
	// whole-document dependency is recorded in document_change_notices.
	DependencyNoticeKind = "item.dependency-notice"
	// CriterionSupersededKind is the event appended when a frozen criterion's text is
	// superseded with replacement text, reason, and actor.
	CriterionSupersededKind = "item.criterion-superseded"
)

// Utility is the producer name every record this utility emits carries.
const Utility = "item"

// Edge kinds stored in item_edges.kind.
const (
	EdgeKindBlockedBy   = "blocked_by"
	EdgeKindAfter       = "after"
	EdgeKindDerivedFrom = "derived_from"
)

// Closed set of intake_source values recording which door created an item (D-IN2).
const (
	IntakeSourceSyncDesign  = "sync-design"
	IntakeSourceSyncPlan    = "sync-plan"
	IntakeSourceSyncBlock   = "sync-block"
	IntakeSourceIdea        = "idea"
	IntakeSourceComment     = "comment"
	IntakeSourceRequest     = "request"
	IntakeSourceDocTriage   = "doc-triage"
	IntakeSourceSplit       = "split"
	IntakeSourceGenerated   = "generated"
	IntakeSourceApply       = "apply"
	IntakeSourceAlertTriage = "alert-triage"
)

var validIntakeSources = map[string]bool{
	IntakeSourceSyncDesign:  true,
	IntakeSourceSyncPlan:    true,
	IntakeSourceSyncBlock:   true,
	IntakeSourceIdea:        true,
	IntakeSourceComment:     true,
	IntakeSourceRequest:     true,
	IntakeSourceDocTriage:   true,
	IntakeSourceSplit:       true,
	IntakeSourceGenerated:   true,
	IntakeSourceApply:       true,
	IntakeSourceAlertTriage: true,
}

// IntakeSources returns the closed set of intake_source values in canonical order.
func IntakeSources() []string {
	return []string{
		IntakeSourceSyncDesign,
		IntakeSourceSyncPlan,
		IntakeSourceSyncBlock,
		IntakeSourceIdea,
		IntakeSourceComment,
		IntakeSourceRequest,
		IntakeSourceDocTriage,
		IntakeSourceSplit,
		IntakeSourceGenerated,
		IntakeSourceApply,
		IntakeSourceAlertTriage,
	}
}

// ValidIntakeSource reports whether v is one of the closed intake_source values.
func ValidIntakeSource(v string) bool {
	return validIntakeSources[v]
}

// Closed set of item category values (docs/design/observatory-control-room.md §5.1).
const (
	CategoryFeature     = itemmeta.CategoryFeature
	CategoryFix         = itemmeta.CategoryFix
	CategoryDoc         = itemmeta.CategoryDoc
	CategoryMaintenance = itemmeta.CategoryMaintenance
)

// Categories returns the closed set of category values in canonical order.
func Categories() []string {
	return itemmeta.Categories()
}

// ValidCategory reports whether v is one of the four closed category values.
func ValidCategory(v string) bool {
	return itemmeta.ValidCategory(v)
}

// ClassifyCategory deterministically classifies an item's category from its attributes.
func ClassifyCategory(p itemPayload) string {
	return itemmeta.ClassifyCategory(itemmeta.CategoryInput{
		ItemID:       p.ItemID,
		Title:        p.Title,
		Seat:         p.Seat,
		Workflow:     p.Workflow,
		IntakeSource: p.IntakeSource,
		FiledBy:      p.FiledBy,
		TrunkRepair:  p.TrunkRepair,
		AllowedPaths: p.AllowedPaths,
	})
}

// Version is this utility's producer version. The version set is released together
// (design §11), so this moves with the set rather than on its own.
const Version = "0.1.0"

// Item's tables and columns are registered by the leaf schema package, which this package
// links so every process that links item has them.
//
// init registers item's event kinds and its one record→row mapping.
//
// item.record is registered as a materializer and NOT as an event kind: the mapping
// appends item.add or item.update itself, and registering the record kind as appendable
// would claim a transition that does not exist. item.rejection is registered as
// neither: a rejection asserts no state transition and writes no row.
func init() {
	d, err := definition.GitLean()
	if err != nil {
		panic(err)
	}
	if err := statemachine.RegisterMachine("item", "item", DeclaredItemMachine(d)); err != nil {
		panic(err)
	}
	definition.RegisterSetHook(reinstallItemTriggersIfActivated)
	for _, kind := range []string{
		AddKind, UpdateKind, DecisionRecordKind, DecisionRevokeKind, MailSendKind, MailAckKind,
		VerdictRecordKind, GrantRecordKind, VerdictsWithdrawnKind, DependencyNoticeKind,
		CriterionSupersededKind, DepKind,
	} {
		if err := event.Register(kind, "item"); err != nil {
			panic(err)
		}
	}
	if err := store.RegisterMaterializer(RecordKind, "item", Apply); err != nil {
		panic(err)
	}
}
