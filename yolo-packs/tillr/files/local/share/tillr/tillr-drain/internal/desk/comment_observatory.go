package desk

import (
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

const CommentReplyStateKind = "drain.comment-reply-state"

// RecordCommentArrivals records, once per item, how long after the designer's last
// request each staged comment arrived. designer is the row read when the session
// was chosen; reason is that choice's reason.
func RecordCommentArrivals(tx *store.Tx, itemID string, designer *LastDesigner, reason string) error {
	var staged bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM comment_arrivals WHERE item_id=?)", itemID).Scan(&staged); err != nil {
		return err
	}
	if staged {
		return nil
	}
	batch, err := item.ReadCommentBatch(tx.Reader(), itemID)
	if err != nil || batch == nil {
		return err
	}
	for _, c := range batch.Comments {
		session := ""
		var lifetime *int
		var seconds *float64
		if designer != nil {
			lifetime = designer.CacheLifetimeSeconds
		}
		if designer != nil && strings.HasPrefix(reason, "resumed-") {
			session = designer.SessionID
			if last, err := time.Parse(time.RFC3339Nano, designer.LastRequest); err == nil {
				changed := math.Max(c.CreatedAt, c.EditedAt)
				for _, raw := range c.Reactions {
					var turn struct {
						Actor     string  `json:"actor"`
						Timestamp float64 `json:"timestamp"`
						EditedAt  float64 `json:"edited_at"`
					}
					if err := json.Unmarshal(raw, &turn); err != nil {
						return err
					}
					if turn.Actor == "reviewer" {
						changed = math.Max(changed, math.Max(turn.Timestamp, turn.EditedAt))
					}
				}
				delta := math.Max(0, changed-float64(last.UnixNano())/1e9)
				seconds = &delta
			}
		}
		if _, err := tx.Exec("INSERT INTO comment_arrivals(item_id,comment_id,session_id,reason,cache_lifetime_seconds,seconds_since_request) VALUES(?,?,?,?,?,?) ON CONFLICT(item_id,comment_id) DO NOTHING", itemID, c.ID, session, reason, lifetime, seconds); err != nil {
			return err
		}
	}
	return nil
}
