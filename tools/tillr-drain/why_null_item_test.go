package main_test

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// A leased lane whose run row has a NULL item_id must not break the item-scoped why
// read: the NULL run attributes to no item, and the normal item row still resolves.
func TestWhyScopedReadAcceptsNullRunItemID(t *testing.T) {
	path := fixture(t)
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		stmts := []string{
			`INSERT INTO items(item_id,title,state,updated_at) VALUES('item-ok','item-ok','in-queue',1)`,
			`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES('run-ok','item-ok','lane-ok','pi','running',1,2)`,
			`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES('run-null',NULL,'lane-null','pi','running',1,2)`,
			`INSERT INTO lanes(lane_id,state,retention_state,lease_epoch,run_id,leased_until) VALUES('lane-ok','leased','leased',0,'run-ok',NULL)`,
			`INSERT INTO lanes(lane_id,state,retention_state,lease_epoch,run_id,leased_until) VALUES('lane-null','leased','leased',0,'run-null',NULL)`,
		}
		for _, q := range stmts {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	code, out := invoke(t, "why", "item-ok", "--store", path)
	if code != 0 {
		t.Fatalf("why item-ok: exit %d\n%s", code, out)
	}
	if strings.Contains(string(out), "Scan error") {
		t.Fatalf("why item-ok scan error:\n%s", out)
	}
	if !strings.Contains(string(out), "item-ok") {
		t.Fatalf("why item-ok output lacks the item:\n%s", out)
	}
}
