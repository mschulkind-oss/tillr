// Architecture and invariants: docs/reference/tillr-per-step-question-holds.md Section 4
package main

import (
	"strings"

	"github.com/mschulkind-oss/tillr-item/rollup"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

// questionRollups is what the views show of a partly built design: for each companion task,
// the open questions it waits on right now, and for each design its landed / draining /
// waiting counts. Nothing here is stored: it is recomputed from the item rows, the recorded
// waits (tillr-item's `wait-question` tables) and Vantage's question index on every read.
type questionRollups struct {
	// tasks maps a task's item id to the open questions it waits on, in the task's order.
	tasks map[string][]rollup.Question
	// designs maps a design document to its roll-up, for designs that have companion tasks.
	designs map[string]rollup.Design
	// designOf maps an item id to the design document it names.
	designOf map[string]string
}

// readQuestionRollups reads the items and recorded waits from the store.
func readQuestionRollups(r *store.Reader, source vantage.QuestionSource) (questionRollups, error) {
	waits, err := readRecordedWaits(r)
	if err != nil && !isMissingTable(err) {
		return questionRollups{}, err
	}
	if len(waits) == 0 {
		// No task recorded a wait: every item is a legacy item and there is nothing to
		// roll up, so the finished history is not read for it.
		return buildQuestionRollups(nil, waits, source), nil
	}
	items, err := readItems(r)
	if err != nil && !isMissingTable(err) {
		return questionRollups{}, err
	}
	return buildQuestionRollups(items, waits, source), nil
}

// buildQuestionRollups is the pure part. An item with no recorded waits is a legacy item
// and keeps the whole-document hold, so it shows no per-task questions here.
func buildQuestionRollups(items []storeItem, waits map[string][]questionWait, source vantage.QuestionSource) questionRollups {
	out := questionRollups{tasks: map[string][]rollup.Question{}, designs: map[string]rollup.Design{}, designOf: map[string]string{}}
	docs := map[string]*vantage.DocumentQuestions{}
	lookup := func(doc string) *vantage.DocumentQuestions {
		if got, ok := docs[doc]; ok {
			return got
		}
		var answer *vantage.DocumentQuestions
		if source != nil {
			if a, err := source.Document(doc); err == nil && a.Present {
				answer = &a
			}
		}
		docs[doc] = answer
		return answer
	}
	open := func(it rollup.Item) []rollup.Question {
		var qs []rollup.Question
		for _, ref := range waits[it.ItemID] {
			q := rollup.Question{Ref: ref.canonical(), Reason: ref.Reason}
			if ref.QuestionID == "" {
				q.Title = ref.QuotedQuestion
				qs = append(qs, q)
				continue
			}
			doc := lookup(ref.DocPath)
			if doc == nil {
				// The index cannot say: unknown is never read as answered.
				qs = append(qs, q)
				continue
			}
			for _, indexed := range doc.Questions {
				if indexed.ID == ref.QuestionID && indexed.State != vantage.QuestionAnswered {
					q.Title = questionText(indexed)
					qs = append(qs, q)
				}
			}
		}
		return qs
	}
	rollItems := make([]rollup.Item, 0, len(items))
	designs := map[string]bool{}
	for _, it := range items {
		out.designOf[it.ItemID] = it.DesignDoc
		rollItems = append(rollItems, rollup.Item{ItemID: it.ItemID, State: it.State, DesignDoc: it.DesignDoc})
		if it.DesignDoc != "" && strings.HasPrefix(it.ItemID, "item-design-") {
			designs[it.DesignDoc] = true
		}
	}
	for _, it := range items {
		if it.DesignDoc != "" && !strings.HasPrefix(it.ItemID, "item-design-") {
			designs[it.DesignDoc] = true
		}
	}
	for design := range designs {
		roll := rollup.Up(design, rollItems, open)
		if roll.Total == 0 {
			continue
		}
		out.designs[design] = roll
		for _, t := range roll.Tasks {
			if len(t.Questions) > 0 {
				out.tasks[t.ItemID] = t.Questions
			}
		}
	}
	return out
}

// questionRefsText is the `<doc>#<id> ("title")` list a task's why line carries.
func questionRefsText(qs []rollup.Question) string {
	parts := make([]string, 0, len(qs))
	for _, q := range qs {
		text := q.Ref
		if q.Title != "" {
			text += ` ("` + q.Title + `")`
		}
		if q.Reason != "" {
			text += " — " + q.Reason
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, "; ")
}

func questionRefIDs(qs []rollup.Question) string {
	refs := make([]string, 0, len(qs))
	for _, q := range qs {
		refs = append(refs, q.Ref)
	}
	return strings.Join(refs, ", ")
}

// decorateWaitingRollups names, on each question-held companion task, exactly the open
// questions it waits on, and on each design's `item-design-*` row the roll-up. It is
// idempotent: a row that already carries its roll-up is left as it is.
func decorateWaitingRollups(rows []waitingRow, rollups questionRollups) {
	for i := range rows {
		row := &rows[i]
		if qs := rollups.tasks[row.ItemID]; len(qs) > 0 && row.QuestionRefs == nil {
			row.QuestionRefs = qs
			if strings.HasPrefix(row.Why, "question-open") {
				row.Class = "needs you"
				row.Why = "question-open: waits on " + questionRefsText(qs)
				row.Mover = "owner; answer " + questionRefIDs(qs)
			}
		}
		if !strings.HasPrefix(row.ItemID, "item-design-") || row.Rollup != nil {
			continue
		}
		roll, ok := rollups.designs[rollups.designOf[row.ItemID]]
		if !ok || !roll.Partly() {
			continue
		}
		row.Rollup = &roll
		switch {
		case strings.HasPrefix(row.Why, "waits-on-pieces"):
			row.Why = "waits-on-pieces: " + roll.Summary()
		case strings.HasPrefix(row.Why, "question-open"):
			var pending []rollup.Question
			for _, t := range roll.Tasks {
				pending = append(pending, t.Questions...)
			}
			row.Why = "question-open: partly built (" + roll.Summary() + ")"
			if len(pending) > 0 {
				row.Mover = "owner; answer " + questionRefIDs(pending)
			}
		}
	}
}
