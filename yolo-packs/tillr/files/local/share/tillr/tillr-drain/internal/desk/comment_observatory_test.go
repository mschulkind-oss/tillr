package desk

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestFirstStagingRecordsCommentArrivals(t *testing.T) {
	root := t.TempDir()
	storePath := filepath.Join(root, "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error { _, e := tx.Exec(storelog.RollingDDL); return e }); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	last := time.Unix(1000, 0).UTC()
	lifetime := 60
	prior := &LastDesigner{SessionID: "11111111-1111-4111-8111-111111111111", LastRequest: last.Format(time.RFC3339Nano), CacheLifetimeSeconds: &lifetime}
	var ids []string
	if err := os.MkdirAll(filepath.Join(root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/design/example.md"), []byte("# Example\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for i, ts := range []float64{1020, 1100, 900, 1020} {
			doc := "docs/design/example.md"
			if i > 0 {
				doc = fmt.Sprintf("docs/design/example%d.md", i)
				if err := os.WriteFile(filepath.Join(root, doc), []byte("# Example\n"), 0o644); err != nil {
					return err
				}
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
			id, err := item.TakeComments(ctx, tx, root, doc, []item.ReviewComment{comment}, last)
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	record := func(id string, designer *LastDesigner, reason string) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error { return RecordCommentArrivals(tx, id, designer, reason) }); err != nil {
			t.Fatal(err)
		}
	}
	for i, id := range ids {
		designer, reason := prior, "resumed-warm"
		if i == 3 {
			designer, reason = nil, "no-designer"
		}
		record(id, designer, reason)
		if i == 0 {
			record(id, nil, "transcript-missing")
		}
	}
	st, err := store.OpenRead(ctx, storePath)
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
