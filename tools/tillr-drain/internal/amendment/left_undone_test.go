package amendment_test

import (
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
