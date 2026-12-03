package itemmeta

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// CommentReceiptSummary is one comment's reply as the receipt records it.
type CommentReceiptSummary struct {
	ID      string `json:"id"`
	Round   int    `json:"round"`
	Summary string `json:"summary"`
}

// CommentReceipt is the canonical reply receipt the drain writes in the store for one
// comment run (reference docs/reference/tillr-review-comments.md Section 4.1). Delivered is
// false while the row waits on the save barrier; DeliveredAt and the origin sink exist
// only once it is true. LandedCommit is empty for a zero-diff `answered` run.
type CommentReceipt struct {
	ItemID       string                  `json:"item_id"`
	RunID        string                  `json:"run_id"`
	Document     string                  `json:"document"`
	Source       string                  `json:"source"`
	Delivered    bool                    `json:"delivered"`
	LandedCommit string                  `json:"landed_commit,omitempty"`
	DeliveredAt  string                  `json:"delivered_at,omitempty"`
	Touched      []string                `json:"touched_paths"`
	Summaries    []CommentReceiptSummary `json:"summaries"`
}

// ReadCommentReceipt returns the newest receipt row of a comment item, or nil when the
// store holds none. A store whose table predates the receipt columns still reads: the
// missing columns answer empty, and the summaries fall back to the stored reply body.
func ReadCommentReceipt(r *store.Reader, id string) (*CommentReceipt, error) {
	var have int
	if err := r.QueryRow("SELECT COUNT(*) FROM pragma_table_info('comment_deliveries')").Scan(&have); err != nil || have == 0 {
		return nil, err
	}
	cols := map[string]bool{}
	rows, err := r.Query("SELECT name FROM pragma_table_info('comment_deliveries')")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, err
		}
		cols[name] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	pick := func(col, none string) string {
		if cols[col] {
			return "COALESCE(" + col + "," + none + ")"
		}
		return none
	}
	var rec CommentReceipt
	var written int
	var touched, summaries, body string
	err = r.QueryRow("SELECT run_id,document,written,body,"+pick("source", "''")+","+pick("landed_commit", "''")+","+pick("delivered_at", "''")+","+pick("touched", "''")+","+pick("summaries", "''")+" FROM comment_deliveries WHERE item_id=? ORDER BY run_id DESC LIMIT 1", id).
		Scan(&rec.RunID, &rec.Document, &written, &body, &rec.Source, &rec.LandedCommit, &rec.DeliveredAt, &touched, &summaries)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec.ItemID, rec.Delivered = id, written != 0
	if rec.Source == "" {
		// Rows from before the receipt columns came only from Vantage.
		rec.Source = "vantage"
	}
	rec.Touched, rec.Summaries = []string{}, []CommentReceiptSummary{}
	if touched != "" {
		if err := json.Unmarshal([]byte(touched), &rec.Touched); err != nil {
			return nil, err
		}
	}
	if summaries != "" {
		if err := json.Unmarshal([]byte(summaries), &rec.Summaries); err != nil {
			return nil, err
		}
	} else {
		for _, line := range strings.Split(body, "\n") {
			var s CommentReceiptSummary
			if json.Unmarshal([]byte(line), &s) == nil && s.ID != "" {
				rec.Summaries = append(rec.Summaries, s)
			}
		}
	}
	return &rec, nil
}
