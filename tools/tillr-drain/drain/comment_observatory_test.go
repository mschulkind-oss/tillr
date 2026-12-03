package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestFirstStagingRecordsCommentArrivals(t *testing.T) {
	f, l, _ := commentFixture(t, "")
	ctx := context.Background()
	last := time.Unix(1000, 0).UTC()
	lifetime := 60
	prior := &lastDesigner{SessionID: "11111111-1111-4111-8111-111111111111", LastRequest: last.Format(time.RFC3339Nano), CacheLifetimeSeconds: &lifetime}
	var ids []string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for i, ts := range []float64{1020, 1100, 900, 1020} {
			doc := "docs/design/example.md"
			if i > 0 {
				doc = fmt.Sprintf("docs/design/example%d.md", i)
				writeForkFile(t, filepath.Join(f.root, doc), "# Example\n")
			}
			comment := item.ReviewComment{ID: fmt.Sprint(i), Comment: "Why?", CreatedAt: ts}
			if i == 0 {
				comment.CreatedAt = 900
				comment.EditedAt = 1010
				comment.Reactions = []json.RawMessage{json.RawMessage(`{"actor":"reviewer","kind":"needs_clarification","timestamp":1015,"edited_at":1020}`), json.RawMessage(`{"actor":"agent","kind":"noted","timestamp":1200}`)}
			}
			if i == 1 {
				comment.CreatedAt = 900
				comment.EditedAt = 1100
			}
			id, err := item.TakeComments(ctx, tx, f.root, doc, []item.ReviewComment{comment}, last)
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return nil
	})
	for i, id := range ids {
		d := Decision{ItemID: id, LaneID: "desk", DesignerReason: "resumed-warm", DesignerSessionID: prior.SessionID, Designer: prior}
		if i == 3 {
			d.Designer = nil
			d.DesignerSessionID = ""
			d.DesignerReason = "no-designer"
		}
		d.RunRequest = l.cfg.Policy.Request(id, "desk", fmt.Sprintf("r%d", i), "fixture")
		spec := StageSpec{}
		if err := l.stageComment(ctx, &d, &spec); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			d.RunRequest.RunID = "retry"
			d.Designer = nil
			d.DesignerReason = "transcript-missing"
			if err := l.stageComment(ctx, &d, &spec); err != nil {
				t.Fatal(err)
			}
		}
	}
	st, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	err = st.ReadTx(ctx, func(r *store.Reader) error {
		var total, inside, after, absent int
		if err := r.QueryRow(`SELECT count(*),sum(CASE WHEN seconds_since_request<=cache_lifetime_seconds THEN 1 ELSE 0 END),sum(CASE WHEN seconds_since_request>cache_lifetime_seconds THEN 1 ELSE 0 END),sum(CASE WHEN session_id='' THEN 1 ELSE 0 END) FROM comment_arrivals`).Scan(&total, &inside, &after, &absent); err != nil {
			return err
		}
		if total != 4 || inside != 2 || after != 1 || absent != 1 {
			t.Errorf("counts %d %d %d %d", total, inside, after, absent)
		}
		var first float64
		if err := r.QueryRow("SELECT seconds_since_request FROM comment_arrivals WHERE item_id=?", ids[0]).Scan(&first); err != nil {
			return err
		}
		if first != 20 {
			t.Errorf("last reviewer edit: %v", first)
		}
		var seconds float64
		var session, reason string
		var cache int
		if err := r.QueryRow("SELECT seconds_since_request,session_id,reason,cache_lifetime_seconds FROM comment_arrivals WHERE item_id=?", ids[2]).Scan(&seconds, &session, &reason, &cache); err != nil {
			return err
		}
		if seconds != 0 || session != prior.SessionID || reason != "resumed-warm" || cache != 60 {
			t.Errorf("arrival %v %s %s %d", seconds, session, reason, cache)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
