// Architecture and invariants: docs/reference/tillr-per-step-question-holds.md Section 1.2
package main

import (
	"github.com/mschulkind-oss/tillr/store"
)

// questionWait is one question a task waits on, as the effective wait list records it. It
// is this program's own read of tillr-item's `item_question_waits` and
// `item_question_overrides` tables: importing tillr-item's package would register its
// tables in every store this program opens, so the view decodes the rows itself (payloads.go).
type questionWait struct {
	Key            string
	DocPath        string
	QuestionID     string
	HeadingSlug    string
	QuotedQuestion string
	Reason         string
}

func (w questionWait) canonical() string {
	if w.QuestionID != "" {
		return w.DocPath + "#" + w.QuestionID
	}
	return w.DocPath + "#" + w.HeadingSlug
}

// readRecordedWaits is tillr-item's ReadQuestionWaits: plan rows plus `add` overrides minus
// `drop` overrides, where the `*` drop removes every plan row. An item that is present with
// no entries waits on nothing; an absent item is a legacy item. A store without the tables
// answers an empty map.
func readRecordedWaits(r *store.Reader) (map[string][]questionWait, error) {
	out := map[string][]questionWait{}
	var have int
	if err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('item_question_waits','item_question_overrides')`).Scan(&have); err != nil {
		return nil, err
	}
	if have < 2 {
		return out, nil
	}
	waits := map[string][]questionWait{}
	rows, err := r.Query(`SELECT item_id, ref_key, doc_path, question_id, heading_slug, quoted_question, reason FROM item_question_waits ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var q questionWait
		if err := rows.Scan(&id, &q.Key, &q.DocPath, &q.QuestionID, &q.HeadingSlug, &q.QuotedQuestion, &q.Reason); err != nil {
			rows.Close()
			return nil, err
		}
		out[id] = nil
		if q.Key != "" { // the empty key is the plan's "waits on nothing" sentinel
			waits[id] = append(waits[id], q)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	drops := map[string]map[string]bool{}
	adds := map[string][]questionWait{}
	orows, err := r.Query(`SELECT item_id, ref_key, op, doc_path, question_id, heading_slug, quoted_question, reason FROM item_question_overrides ORDER BY created_at, ref_key`)
	if err != nil {
		return nil, err
	}
	for orows.Next() {
		var id, op string
		var q questionWait
		if err := orows.Scan(&id, &q.Key, &op, &q.DocPath, &q.QuestionID, &q.HeadingSlug, &q.QuotedQuestion, &q.Reason); err != nil {
			orows.Close()
			return nil, err
		}
		out[id] = nil
		if op == "drop" {
			if drops[id] == nil {
				drops[id] = map[string]bool{}
			}
			drops[id][q.Key] = true
		} else {
			adds[id] = append(adds[id], q)
		}
	}
	if err := orows.Err(); err != nil {
		orows.Close()
		return nil, err
	}
	if err := orows.Close(); err != nil {
		return nil, err
	}
	for id := range out {
		seen := map[string]bool{}
		var refs []questionWait
		if !drops[id]["*"] {
			for _, q := range waits[id] {
				if !drops[id][q.Key] {
					refs = append(refs, q)
					seen[q.Key] = true
				}
			}
		}
		for _, q := range adds[id] {
			if !seen[q.Key] {
				refs = append(refs, q)
			}
		}
		out[id] = refs
	}
	return out, nil
}
