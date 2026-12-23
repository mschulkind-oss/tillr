package drain

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-item/item"
)

// fakeQuestionState answers the question source the classifier reads: each document's
// presence and questions, its stage role, and its unanswered questions (own and fragments).
type fakeQuestionState struct {
	docs       map[string]docintake.DocumentQuestions
	role       map[string]string
	unanswered map[string][]docintake.Question
}

func (f fakeQuestionState) Document(p string) (docintake.DocumentQuestions, error) {
	return f.docs[p], nil
}

func (f fakeQuestionState) StageRole(p string) (string, error) {
	return f.role[p], nil
}

func (f fakeQuestionState) DesignUnansweredQuestions(p string) ([]docintake.Question, error) {
	return f.unanswered[p], nil
}

const staleTestDoc = "docs/design/settled.md"

func decidedDoc(questions ...docintake.Question) fakeQuestionState {
	var open []docintake.Question
	for _, q := range questions {
		if q.State != docintake.QuestionAnswered {
			open = append(open, q)
		}
	}
	return fakeQuestionState{
		docs: map[string]docintake.DocumentQuestions{
			staleTestDoc: {Present: true, Questions: questions},
		},
		role:       map[string]string{staleTestDoc: docintake.StageRoleReady},
		unanswered: map[string][]docintake.Question{staleTestDoc: open},
	}
}

func openQuestionState(questions ...docintake.Question) fakeQuestionState {
	state := decidedDoc(questions...)
	state.role[staleTestDoc] = "design"
	return state
}

func ownerHold(source string) *item.WaitingOn {
	return &item.WaitingOn{Waiter: "owner", Reason: "open-questions: OQ-1", Source: source}
}

func classifyHold(src QuestionSource, it itemRow, d Decision, waiting *item.WaitingOn) WhyRow {
	row := WhyRow{Reason: d.Reason, Class: "needs you"}
	applyQuestionHoldState(src, nil, it, d, waiting, &row)
	return row
}

func TestQuestionHoldLiveOpenOQOnQuestionOpen(t *testing.T) {
	t.Parallel()
	src := openQuestionState(docintake.Question{ID: "OQ-1", State: "open"})
	it := itemRow{ItemID: "item-live", DesignDoc: staleTestDoc}
	d := Decision{Action: ActionHold, Reason: ReasonQuestionOpen, QuestionID: "OQ-1"}
	row := classifyHold(src, it, d, nil)
	if row.QuestionHoldState != QuestionHoldLiveOpenOQ {
		t.Fatalf("state = %q, want %q", row.QuestionHoldState, QuestionHoldLiveOpenOQ)
	}
	if row.Reason != ReasonQuestionOpen || row.Class != "needs you" {
		t.Fatalf("reason/class changed: %q / %q", row.Reason, row.Class)
	}
}

func TestQuestionHoldLiveOpenOQOnPersistedOwnerHold(t *testing.T) {
	t.Parallel()
	src := openQuestionState(docintake.Question{ID: "OQ-1", State: "open"})
	it := itemRow{ItemID: "item-live", DesignDoc: staleTestDoc}
	d := Decision{Action: ActionHold, Reason: ReasonBlocked}
	row := classifyHold(src, it, d, ownerHold(item.DesignAuditWaitSource))
	if row.QuestionHoldState != QuestionHoldLiveOpenOQ {
		t.Fatalf("state = %q, want %q", row.QuestionHoldState, QuestionHoldLiveOpenOQ)
	}
	if !strings.HasSuffix(row.TableReason(), "[live open OQ]") {
		t.Fatalf("table reason = %q, want [live open OQ] suffix", row.TableReason())
	}
}

func TestQuestionHoldStaleDecidedOwnerHoldBothSources(t *testing.T) {
	t.Parallel()
	src := decidedDoc(docintake.Question{ID: "OQ-1", State: docintake.QuestionAnswered})
	it := itemRow{ItemID: "item-stale", DesignDoc: staleTestDoc}
	d := Decision{Action: ActionHold, Reason: ReasonBlocked}
	cases := []struct {
		source     string
		wantMover  string
		wantSuffix string
	}{
		{item.DesignAuditWaitSource, "owner (stale hold: run tillr-item sync to release)", "[stale hold: DECIDED, OQs settled]"},
		{"state", "owner (stale hold: doc is DECIDED with settled OQs; clear with tillr-item state item-stale in-queue)", "[stale hold: DECIDED, OQs settled]"},
		{"", "owner (stale hold: doc is DECIDED with settled OQs; clear with tillr-item state item-stale in-queue)", "[stale hold: DECIDED, OQs settled]"},
	}
	for _, tc := range cases {
		row := classifyHold(src, it, d, ownerHold(tc.source))
		if row.QuestionHoldState != QuestionHoldStaleDecided {
			t.Fatalf("source %q: state = %q, want %q", tc.source, row.QuestionHoldState, QuestionHoldStaleDecided)
		}
		if row.Reason != ReasonBlocked || row.Class != "needs you" {
			t.Fatalf("source %q: reason/class changed: %q / %q", tc.source, row.Reason, row.Class)
		}
		if row.Mover != tc.wantMover {
			t.Fatalf("source %q: mover = %q, want %q", tc.source, row.Mover, tc.wantMover)
		}
		if !strings.HasSuffix(row.TableReason(), tc.wantSuffix) {
			t.Fatalf("source %q: table reason = %q", tc.source, row.TableReason())
		}
		if !strings.Contains(row.Why, "(stale hold: design doc is DECIDED with all OQs settled)") {
			t.Fatalf("source %q: why = %q", tc.source, row.Why)
		}
	}
}

func TestQuestionHoldStaleSavedIndexOnSettledDecidedDoc(t *testing.T) {
	t.Parallel()
	// The saved index still reports OQ-1 open, but the live tree is DECIDED with it settled.
	live := decidedDoc(docintake.Question{ID: "OQ-1", State: docintake.QuestionAnswered})
	it := itemRow{ItemID: "item-stale", DesignDoc: staleTestDoc}
	d := Decision{Action: ActionHold, Reason: ReasonQuestionOpen, QuestionID: "OQ-1"}
	row := classifyHold(live, it, d, nil)
	if row.QuestionHoldState != QuestionHoldStaleDecided {
		t.Fatalf("state = %q, want %q", row.QuestionHoldState, QuestionHoldStaleDecided)
	}
	if row.Mover != "" {
		t.Fatalf("question-open mover must stay unchanged, got %q", row.Mover)
	}
}

func TestQuestionHoldDependencyFragmentStaysLive(t *testing.T) {
	t.Parallel()
	// Zero own OQs, but a dependency fragment still has an unanswered #OQ-* question.
	src := decidedDoc()
	src.unanswered[staleTestDoc] = []docintake.Question{{ID: "OQ-9", State: "open", SourceDoc: "docs/design/dep.md"}}
	it := itemRow{ItemID: "item-frag", DesignDoc: staleTestDoc}
	d := Decision{Action: ActionHold, Reason: ReasonBlocked}
	row := classifyHold(src, it, d, ownerHold(item.DesignAuditWaitSource))
	if row.QuestionHoldState != QuestionHoldLiveOpenOQ {
		t.Fatalf("state = %q, want %q", row.QuestionHoldState, QuestionHoldLiveOpenOQ)
	}
}

func TestQuestionHoldIceboxAndUnclassifiedStayEmpty(t *testing.T) {
	t.Parallel()
	src := decidedDoc()
	it := itemRow{ItemID: "item-icebox", DesignDoc: staleTestDoc}
	icebox := &item.WaitingOn{Waiter: "owner", Reason: ReasonIcebox, Source: item.DesignAuditWaitSource}
	if row := classifyHold(src, it, Decision{Action: ActionHold, Reason: ReasonBlocked}, icebox); row.QuestionHoldState != "" {
		t.Fatalf("icebox state = %q, want empty", row.QuestionHoldState)
	}
	if row := classifyHold(src, it, Decision{Action: ActionHold, Reason: ReasonIcebox}, nil); row.QuestionHoldState != "" {
		t.Fatalf("icebox decision state = %q, want empty", row.QuestionHoldState)
	}
	if row := classifyHold(src, it, Decision{Action: ActionHold, Reason: ReasonDesignDocMissing}, nil); row.QuestionHoldState != "" {
		t.Fatalf("diagnostic hold state = %q, want empty", row.QuestionHoldState)
	}
}

func TestQuestionHoldUnrelatedAndReadyRowsStayEmpty(t *testing.T) {
	t.Parallel()
	src := decidedDoc()
	it := itemRow{ItemID: "item-ready", DesignDoc: staleTestDoc}
	if row := classifyHold(src, it, Decision{Action: ActionDispatch, Reason: ReasonQuestionOpen}, nil); row.QuestionHoldState != "" {
		t.Fatalf("ready row state = %q, want empty", row.QuestionHoldState)
	}
	// An unmarked prose wait is never a stale Vantage OQ hold (OQ-PSH1).
	waits := &item.QuestionWaits{Refs: []item.QuestionRef{{DocPath: staleTestDoc, HeadingSlug: "prose-section"}}}
	prose := Decision{Action: ActionHold, Reason: ReasonQuestionOpen, QuestionRefs: []string{staleTestDoc + "#prose-section"}}
	taskRow := itemRow{ItemID: "item-prose", DesignDoc: staleTestDoc, QuestionWaits: waits}
	if row := classifyHold(src, taskRow, prose, nil); row.QuestionHoldState != "" {
		t.Fatalf("prose wait state = %q, want empty", row.QuestionHoldState)
	}
}
