package item

import (
	"encoding/json"
)

// AnswerKey is the identity of one conflict answer, the fields D-MC11 compares. Two
// answered item.conflict events carry the same answer when their keys are equal. Commit
// fields such as objector_head_sha are left out: they move when the drain moves or drops
// a commit, not when someone answers.
type AnswerKey struct {
	ConflictID        string
	DesignRunID       string
	DesignAnswerRunID string
	DesignAnswer      string
	AnswerDetail      string
}

// AnswerKeyOf returns the answer identity of c.
func AnswerKeyOf(c Conflict) AnswerKey {
	return AnswerKey{
		ConflictID:        c.ConflictID,
		DesignRunID:       c.DesignRunID,
		DesignAnswerRunID: c.DesignAnswerRunID,
		DesignAnswer:      c.DesignAnswer,
		AnswerDetail:      c.AnswerDetail,
	}
}

// AnswerEpochs decides which answered item.conflict events start a convergence epoch
// (D-MC11). An answered event starts one only the first time its answer is recorded for
// the item: a repeat of an answer already seen, including one written after a closed
// event, does not. Feed the item's events in seq order; both the drain's refusal count and
// tillr item show use this one rule.
type AnswerEpochs struct {
	seen map[AnswerKey]bool
}

// Starts reports whether the item.conflict event with this payload starts a new epoch,
// and records its answer as seen. Events that are not answered never start one.
func (a *AnswerEpochs) Starts(payload []byte) bool {
	var c Conflict
	if json.Unmarshal(payload, &c) != nil || c.Status != "answered" {
		return false
	}
	key := AnswerKeyOf(c)
	if a.seen == nil {
		a.seen = map[AnswerKey]bool{}
	}
	if a.seen[key] {
		return false
	}
	a.seen[key] = true
	return true
}
