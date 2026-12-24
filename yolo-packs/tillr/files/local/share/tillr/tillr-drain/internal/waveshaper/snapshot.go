package waveshaper

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

// Snapshot is the frozen input of one session. The drain writes it before the session starts,
// so the session needs no store access.
type Snapshot struct {
	ID      string           `json:"snapshot_id"`
	Trunk   string           `json:"trunk"`
	TakenAt time.Time        `json:"taken_at"`
	Items   []SnapshotItem   `json:"items"`   // the first runnable items in queue order
	Running []SnapshotItem   `json:"running"` // context only; hints never name these
	Commits []SnapshotCommit `json:"commits"` // recent first-parent trunk commits, newest first
}

// SnapshotItem is one item as the session sees it.
type SnapshotItem struct {
	ID          string              `json:"item_id"`
	Title       string              `json:"title"`
	RequestText string              `json:"request_text"`
	Criteria    []SnapshotCriterion `json:"criteria"`
	Files       []string            `json:"files,omitempty"` // predicted files, context only
}

// SnapshotCriterion is one acceptance criterion of an item.
type SnapshotCriterion struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// SnapshotCommit is one recent trunk commit.
type SnapshotCommit struct {
	SHA     string   `json:"sha"`
	Message string   `json:"message,omitempty"`
	Files   []string `json:"files,omitempty"`
}

// Fingerprint is the edit check for one item: a SHA-256 over its title, its request text and
// each criterion's ID and text, in order. Criterion state is left out, because progress is not
// an edit. Every caller shares this function, so a hint and a live item always compare alike.
func Fingerprint(item SnapshotItem) string {
	parts := []string{item.Title, item.RequestText}
	for _, c := range item.Criteria {
		parts = append(parts, c.ID, c.Text)
	}
	raw, err := json.Marshal(parts)
	if err != nil {
		// Marshalling a slice of strings cannot fail; keep the function total anyway.
		raw = []byte(item.ID)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
