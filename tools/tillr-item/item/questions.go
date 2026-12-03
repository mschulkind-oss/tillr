// Architecture and invariants: docs/reference/tillr-queue-persistence.md
package item

// Blocker is the structured representation of a vantage.Blocker on an item's question.
type Blocker struct {
	Kind     string `json:"kind"`
	Target   string `json:"target,omitempty"`
	Fragment string `json:"fragment,omitempty"`
	Name     string `json:"name,omitempty"`
	Display  string `json:"display"`
}

// Question is one unanswered question from Vantage's index. The identifier and title
// keep the item record's existing field names; State preserves the index's answer.
type Question struct {
	QuestionID string    `json:"question_id"`
	Text       string    `json:"text"`
	State      string    `json:"state"`
	BlockedOn  []Blocker `json:"blocked_on,omitempty"`
}
