package questionwhy

import (
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/openquestions"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/rollup"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

// Holds names each open question ref with the title Vantage's index gives it and the
// planner's recorded dependency reason for the task. refs are canonical `<doc>#<id>` or
// `<doc>#<heading-slug>` strings; waits may be nil.
func Holds(src openquestions.Source, refs []string, waits *item.QuestionWaits) []rollup.Question {
	reasons := map[string]item.QuestionRef{}
	if waits != nil {
		for _, w := range waits.Refs {
			reasons[w.Canonical()] = w
		}
	}
	docs := map[string]vantage.DocumentQuestions{}
	var out []rollup.Question
	for _, ref := range refs {
		hold := rollup.Question{Ref: ref}
		if w, ok := reasons[ref]; ok {
			hold.Reason = w.Reason
			hold.Title = strings.TrimSpace(w.QuotedQuestion)
		}
		doc, id, _ := strings.Cut(ref, "#")
		if src != nil {
			answer, seen := docs[doc]
			if !seen {
				if got, err := src.Document(doc); err == nil {
					answer = got
				}
				docs[doc] = answer
			}
			for _, q := range answer.Questions {
				if q.ID == id && strings.TrimSpace(q.Title) != "" {
					hold.Title = strings.TrimSpace(q.Title)
				}
				if q.ID == id && len(q.BlockedOn) > 0 {
					for _, b := range q.BlockedOn {
						hold.BlockedOn = append(hold.BlockedOn, rollup.BlockerDetail{
							Kind:     string(b.Kind),
							Target:   b.Target,
							Fragment: b.Fragment,
							Name:     b.Name,
							Display:  b.Display(),
						})
					}
				}
			}
		}
		out = append(out, hold)
	}
	return out
}

func describe(h rollup.Question) string {
	s := h.Ref
	if h.Title != "" {
		s += fmt.Sprintf(" (%q)", h.Title)
	}
	if h.Reason != "" {
		s += " — " + h.Reason
	}
	return s
}

// Task is the `why` text and mover of one task held on open questions, and the refs it
// waits on. It lists every question, not only the first.
func Task(holds []rollup.Question) (waitingOn []string, why, mover string) {
	var told []string
	for _, h := range holds {
		waitingOn = append(waitingOn, h.Ref)
		told = append(told, describe(h))
	}
	return waitingOn, "waits on " + strings.Join(told, "; "), "owner; answer " + strings.Join(waitingOn, ", ")
}

// Parent is the waiting_on entries and why text of a design item whose tasks are partly built.
func Parent(r rollup.Design) (waitingOn []string, why string) {
	landed := []string{}
	var told []string
	for _, t := range r.Tasks {
		if t.State == "landed" {
			landed = append(landed, r.ShortTask(t.ItemID))
			continue
		}
		for _, q := range t.Questions {
			waitingOn = append(waitingOn, t.ItemID+" -> "+q.Ref)
			told = append(told, t.ItemID+" waits on "+q.Ref)
		}
	}
	why = fmt.Sprintf("partly built (%d/%d tasks landed", r.Landed, r.Total)
	if len(landed) > 0 {
		why += ": " + strings.Join(landed, ", ")
	}
	why += "); " + r.Summary()
	if len(told) > 0 {
		why += "; " + strings.Join(told, "; ")
	}
	return waitingOn, why
}

// ReadRollup rolls a design's companion tasks up from the store: every item naming the
// design, with the open questions each unfinished one still waits on, read from its
// recorded waits and the questions index. A task with no recorded waits waits on nothing.
func ReadRollup(r *store.Reader, src openquestions.Source, design string) (rollup.Design, error) {
	rows, err := r.Query(`SELECT item_id, state FROM items WHERE design_doc = ? ORDER BY item_id`, design)
	if err != nil {
		return rollup.Design{}, err
	}
	var items []rollup.Item
	for rows.Next() {
		it := rollup.Item{DesignDoc: design}
		if err := rows.Scan(&it.ItemID, &it.State); err != nil {
			rows.Close()
			return rollup.Design{}, err
		}
		items = append(items, it)
	}
	if err := rows.Close(); err != nil {
		return rollup.Design{}, err
	}
	waits, err := item.ReadQuestionWaits(r)
	if err != nil {
		return rollup.Design{}, err
	}
	docs := map[string]vantage.DocumentQuestions{}
	open := func(it rollup.Item) []rollup.Question {
		w, ok := waits[it.ItemID]
		if !ok {
			return nil
		}
		var refs []string
		for _, ref := range w.Refs {
			if ref.QuestionID != "" {
				doc, seen := docs[ref.DocPath]
				if !seen && src != nil {
					if got, err := src.Document(ref.DocPath); err == nil {
						doc = got
					}
					docs[ref.DocPath] = doc
				}
				if !isOpen(doc, ref.QuestionID) {
					continue
				}
			}
			refs = append(refs, ref.Canonical())
		}
		return Holds(src, refs, &w)
	}
	return rollup.Up(design, items, open), nil
}

func isOpen(doc vantage.DocumentQuestions, id string) bool {
	for _, q := range doc.Questions {
		if q.ID == id {
			return q.State != vantage.QuestionAnswered
		}
	}
	return false
}
