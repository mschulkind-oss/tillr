package amendment_test

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/amendment"
	"github.com/mschulkind-oss/tillr-item/item"
)

func TestLeftUndoneParsersAndFormatters(t *testing.T) {
	t.Parallel()
	t.Run("ParseLeftUndoneBlock inline and fenced", func(t *testing.T) {
		inline := "LEFT-UNDONE: [{\"quote\":\"Mark slice built.\",\"reason\":\"other-seat\",\"evidence\":\"design owns it\"}]\nRESULT: done\n"
		entries, found, err := amendment.ParseLeftUndoneBlock(inline)
		if !found || err != nil || len(entries) != 1 || entries[0].Reason != "other-seat" {
			t.Fatalf("inline got (%+v, %v, %v)", entries, found, err)
		}

		fenced := "Did the rest.\nLEFT-UNDONE:\n```json\n[{\"criterion_id\":\"c5\",\"reason\":\"tree-does-not-establish\",\"evidence\":\"missing\"}]\n```\nRESULT: done\n"
		entries, found, err = amendment.ParseLeftUndoneBlock(fenced)
		if !found || err != nil || len(entries) != 1 || entries[0].CriterionID != "c5" {
			t.Fatalf("fenced got (%+v, %v, %v)", entries, found, err)
		}

		_, found, err = amendment.ParseLeftUndoneBlock("RESULT: done\n")
		if found || err != nil {
			t.Fatalf("absent got (%v, %v)", found, err)
		}
	})

	t.Run("ParseLeftUndoneDesignAnswer covers stands, rejected, owner, malformed", func(t *testing.T) {
		pending := []item.LeftUndoneEntry{
			{EntryID: "lu-1", RunID: "r1", HeadSHA: "h1", CriterionID: "c5", Reason: "other-seat", Evidence: "ev1"},
			{EntryID: "lu-2", RunID: "r1", HeadSHA: "h1", Quote: "q2", Reason: "tree-contradicts", Evidence: "ev2"},
		}
		amendRaw := []byte(`{"reasons":[{"flaw":"F1","evidence":"ev"}]}`)

		res := amendment.ParseLeftUndoneDesignAnswer(nil, amendRaw, pending, "")
		if res.Kind != amendment.LeftUndoneSettleStands || len(res.Answers) != 2 {
			t.Fatalf("amendment-only got %+v", res)
		}

		rejRaw := []byte(`{"entries":[{"entry_id":"lu-1","status":"stands"},{"entry_id":"lu-2","status":"rejected","note":"actually present"}]}`)
		res = amendment.ParseLeftUndoneDesignAnswer(rejRaw, amendRaw, pending, "")
		if res.Kind != amendment.LeftUndoneSettleRejected {
			t.Fatalf("rejected got %+v", res)
		}

		ownRaw := []byte(`{"entries":[{"entry_id":"lu-1","status":"owner"},{"entry_id":"lu-2","status":"stands"}],"owner_question":"Which?"}`)
		res = amendment.ParseLeftUndoneDesignAnswer(ownRaw, nil, pending, "")
		if res.Kind != amendment.LeftUndoneSettleOwner || res.OwnerQuestion != "Which?" {
			t.Fatalf("owner got %+v", res)
		}

		res = amendment.ParseLeftUndoneDesignAnswer([]byte(`{"entries":[{"entry_id":"lu-1","status":"stands"}]}`), nil, pending, "")
		if res.Kind != amendment.LeftUndoneSettleMalformed {
			t.Fatalf("missing entry got %+v", res)
		}

		splitRaw := []byte(`{"parts":[{"label":"p1","title":"Part 1","case_text":"Do part 1"}]}`)
		res = amendment.ParseLeftUndoneDesignAnswerWithSplit(nil, nil, splitRaw, pending, "")
		if res.Kind != amendment.LeftUndoneSettleSplit || string(res.SplitRaw) != string(splitRaw) {
			t.Fatalf("split-only got %+v", res)
		}
		res = amendment.ParseLeftUndoneDesignAnswerWithSplit(nil, amendRaw, splitRaw, pending, "")
		if res.Kind != amendment.LeftUndoneSettleMalformed {
			t.Fatalf("split+amend conflict got %+v", res)
		}
	})

	t.Run("AmendmentClaimsUnlandedDocsEdit guards unlanded docs claims", func(t *testing.T) {
		pendingDocs := []item.LeftUndoneEntry{
			{EntryID: "lu-1", CriterionID: "c5", Reason: item.LeftUndoneReasonOtherSeat, Evidence: "requires docs/design/spec.md"},
		}
		withSections := []byte(`{"reasons":[{"flaw":"F1","evidence":"docs/design/spec.md"}],"design_sections":["docs/design/spec.md#s1"]}`)
		if got := amendment.AmendmentClaimsUnlandedDocsEdit(withSections, pendingDocs, false); got == "" {
			t.Fatal("expected refusal when design_sections is set without a docs/ commit")
		}
		if got := amendment.AmendmentClaimsUnlandedDocsEdit(withSections, pendingDocs, true); got != "" {
			t.Fatalf("expected allowed when docsCommitted=true, got %q", got)
		}

		withDefer := []byte(`{"reasons":[{"flaw":"F1","evidence":"docs/design/spec.md"}],"deferred_cases":[{"label":"d1","title":"Update design","case_text":"Update docs/design/spec.md"}],"remaining_followup":{"label":"rem","title":"Remaining","case_text":"Remaining"}}`)
		if got := amendment.AmendmentClaimsUnlandedDocsEdit(withDefer, pendingDocs, false); got != "" {
			t.Fatalf("expected allowed when deferred_cases is set, got %q", got)
		}

		otherSeatNoDocsCommit := []byte(`{"reasons":[{"flaw":"F1","evidence":"docs/design/spec.md"}],"readings":[{"quote":"q","reading":"design owns it","share_seat":"design"}]}`)
		if got := amendment.AmendmentClaimsUnlandedDocsEdit(otherSeatNoDocsCommit, pendingDocs, false); got == "" {
			t.Fatal("expected refusal when other-seat docs/design/ is claimed without a docs/ commit or deferral")
		}

		boilerplateShare := []byte(`{"reasons":[{"flaw":"F1","evidence":"slice table is design seat share"}],"readings":[{"quote":"update the slice table.","reading":"design seat marks slice","share_seat":"design"}]}`)
		if got := amendment.AmendmentClaimsUnlandedDocsEdit(boilerplateShare, nil, false); got != "" {
			t.Fatalf("expected allowed when the statement never names docs/, got %q", got)
		}
	})

	t.Run("FormatVerifierLeftUndoneSection renders entry and answer", func(t *testing.T) {
		out := amendment.FormatVerifierLeftUndoneSection([]item.LeftUndoneEntry{
			{
				EntryID: "lu-1", RunID: "run-w1", HeadSHA: "abc", CriterionID: "c5",
				Reason: "other-seat", Evidence: "design owns it", Status: "stands",
				DesignRunID: "run-d1", AmendmentID: "amend-1", AnswerNote: "F1 accepted",
			},
		})
		for _, want := range []string{"## Left-undone lists and design-seat answers", "lu-1", "status stands", "run-d1", "amendment amend-1", "F1 accepted"} {
			if !contains(out, want) {
				t.Fatalf("missing %q in:\n%s", want, out)
			}
		}
	})
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexString(s, sub) >= 0)
}

func indexString(s, sub string) int {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestLeftUndoneAnswerSchemaGuidance(t *testing.T) {
	t.Parallel()
	pending := []item.LeftUndoneEntry{
		{EntryID: "lu-1", RunID: "r1", HeadSHA: "h1", CriterionID: "c5", Reason: "other-seat", Evidence: "ev1"},
	}
	schema := amendment.LeftUndoneAnswerSchema()
	for _, want := range []string{`"entries"`, `"entry_id"`, `"status":"stands"|"rejected"|"owner"`, `"note"`, `"owner_question"`} {
		if !strings.Contains(schema, want) {
			t.Fatalf("schema %q missing %s", schema, want)
		}
	}

	t.Run("brief prints the exact schema", func(t *testing.T) {
		brief := amendment.LeftUndoneBriefTask(amendment.LeftUndoneBriefContext{
			ItemID:     "item-x",
			Entries:    pending,
			DurableDir: t.TempDir(),
		})
		if !strings.Contains(brief, schema) {
			t.Fatalf("brief does not print the schema %q:\n%s", schema, brief)
		}
	})

	cases := map[string]struct {
		answer string
		want   string
	}{
		"invalid status": {
			answer: `{"entries":[{"entry_id":"lu-1","status":"maybe"}]}`,
			want:   `invalid left-undone status "maybe" for lu-1`,
		},
		"missing entries": {
			answer: `{"owner_question":"?"}`,
			want:   "must include entries",
		},
		"malformed JSON": {
			answer: `{"entries":[`,
			want:   "malformed left-undone-answer.json",
		},
		"missing pending answer": {
			answer: `{"entries":[{"entry_id":"other","status":"stands"}]}`,
			want:   "missing an answer for pending entry lu-1",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			res := amendment.ParseLeftUndoneDesignAnswer([]byte(tc.answer), nil, pending, "")
			if res.Kind != amendment.LeftUndoneSettleMalformed {
				t.Fatalf("kind = %q, want malformed", res.Kind)
			}
			if !strings.Contains(res.ErrorReason, tc.want) {
				t.Fatalf("ErrorReason %q missing %q", res.ErrorReason, tc.want)
			}
			if !strings.Contains(res.ErrorReason, schema) {
				t.Fatalf("ErrorReason %q does not carry the schema %q", res.ErrorReason, schema)
			}
		})
	}
}
