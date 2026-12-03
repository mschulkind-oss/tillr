package drain

import (
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

const commentReplyStateKind = "drain.comment-reply-state"

func recordCommentArrivals(tx *store.Tx, d Decision) error {
	var staged bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM comment_arrivals WHERE item_id=?)", d.ItemID).Scan(&staged); err != nil {
		return err
	}
	if staged {
		return nil
	}
	batch, err := item.ReadCommentBatch(tx.Reader(), d.ItemID)
	if err != nil || batch == nil {
		return err
	}
	for _, c := range batch.Comments {
		session := ""
		var lifetime *int
		var seconds *float64
		if d.Designer != nil {
			lifetime = d.Designer.CacheLifetimeSeconds
		}
		if d.Designer != nil && strings.HasPrefix(d.DesignerReason, "resumed-") {
			session = d.Designer.SessionID
			if last, err := time.Parse(time.RFC3339Nano, d.Designer.LastRequest); err == nil {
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
		if _, err := tx.Exec("INSERT INTO comment_arrivals(item_id,comment_id,session_id,reason,cache_lifetime_seconds,seconds_since_request) VALUES(?,?,?,?,?,?) ON CONFLICT(item_id,comment_id) DO NOTHING", d.ItemID, c.ID, session, d.DesignerReason, lifetime, seconds); err != nil {
			return err
		}
	}
	return nil
}
