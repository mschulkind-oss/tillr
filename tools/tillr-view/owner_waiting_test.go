package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPublishedQuestionWaitingUsesConflictRecord(t *testing.T) {
	const ref = "docs/feature.md#OQ-1"
	c := waitingConflict{Status: "question", QuestionRef: ref}
	var row waitingRow
	decorateOwnerQuestionWaiting(&row, c, nil)
	if row.Class != "needs you" || row.Mover != "owner; answer "+ref || !strings.HasPrefix(row.Why, "question-open:") {
		t.Fatalf("open conflict with no index: %+v", row)
	}
	c.QuestionRemovedHead = "trunk-commit"
	decorateOwnerQuestionWaiting(&row, c, nil)
	if row.Class != "needs you" || row.Mover != "operator; restore "+ref+" under the item's block and land it" || row.Why != "question-removed: "+ref+": the question was removed without a ruling" {
		t.Fatalf("removed conflict with no index: %+v", row)
	}
}

func TestWaitingSummarySeparatesDocumentAnswersFromOtherNextActors(t *testing.T) {
	rows := []waitingRow{
		{ItemID: "item-question", Class: "needs you", Mover: "owner; answer docs/feature.md#OQ-1"},
		{ItemID: "item-design", Class: "waits on work", Mover: "design"},
		{ItemID: "item-drain", Class: "waits on work", Mover: "the next pass"},
		{ItemID: "item-operator", Class: "needs you", Mover: "owner"},
		{ItemID: "item-removed", Class: "needs you", Why: "question-removed", Mover: "drain; restore docs/feature.md#OQ-2 under the item's block and land it"},
	}
	for i := range rows {
		normalizeWaitingMover(&rows[i])
	}
	var out bytes.Buffer
	if err := printWaiting(&out, rows); err != nil {
		t.Fatal(err)
	}
	want := "summary: owner-waiting 1; parked 0; next [drain=3, design seat=1]"
	if !strings.Contains(out.String(), want) {
		t.Fatalf("summary absent: %s", out.String())
	}
	for _, row := range rows {
		if row.Mover == "owner" || row.Mover == "the owner" {
			t.Fatalf("owner without a document/question: %+v", row)
		}
	}
	if rows[0].Mover != "owner; answer docs/feature.md#OQ-1" {
		t.Fatalf("answer target lost: %+v", rows[0])
	}
}

func TestPilotOwner(t *testing.T) {
	for _, tc := range []struct {
		name, state, outcome string
		blocking             bool
	}{
		{"delivered", "delivered", "", true},
		{"failed delivery", "failed", "owner-delivery-failed", true},
		{"batched", "batched", "", false},
		{"settled", "cancelled", "owner-answered", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.db")
			ctx := t.Context()
			st, err := store.Open(ctx, path, true)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if err := event.Register("item.conflict", "item"); err != nil {
				t.Fatal(err)
			}
			if err := st.WriteTx(ctx, func(tx *store.Tx) error {
				for _, q := range []string{
					`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-a','Question','in-queue','a0',1)`,
					`CREATE TABLE IF NOT EXISTS recovery_episodes(episode_id TEXT PRIMARY KEY,root_id TEXT,item_id TEXT,slot TEXT,cause TEXT,state TEXT,outcome TEXT,created_at INTEGER,updated_at INTEGER,consumed_at INTEGER)`,
					`CREATE TABLE IF NOT EXISTS owner_notification_obligations(episode_id TEXT PRIMARY KEY,item_id TEXT,conflict_id TEXT,question_ref TEXT,blocking INTEGER,state TEXT,created_at INTEGER,updated_at INTEGER)`,
				} {
					if _, err := tx.Exec(q); err != nil {
						return err
					}
				}
				if _, err := tx.Exec(`INSERT INTO recovery_episodes(episode_id,root_id,item_id,slot,cause,state,outcome,created_at,updated_at,consumed_at) VALUES('episode','item-a','item-a','owner','owner-question','awaiting',?,1,1,0)`, tc.outcome); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO owner_notification_obligations(episode_id,item_id,conflict_id,question_ref,blocking,state,created_at,updated_at) VALUES('episode','item-a','conflict-a','doc.md#OQ-A',?,?,1,1)`, tc.blocking, tc.state); err != nil {
					return err
				}
				if tc.state == "batched" {
					return nil
				}
				id := "item-a"
				_, err := tx.Append(event.Event{Kind: "item.conflict", ObjectType: "item", ObjectID: &id, At: time.Now(), Payload: []byte(`{"item_id":"item-a","conflict_id":"conflict-a","question_ref":"doc.md#OQ-A","status":"question","waiting_on":"owner"}`)})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.ReadTx(ctx, func(r *store.Reader) error {
				if _, err := readRecordedWaits(r); err != nil {
					return err
				}
				rows, err := assembleWaitingRows(r, nil, path, time.Now())
				if err != nil {
					return err
				}
				for _, row := range rows {
					if row.ItemID == "item-a" {
						if row.EpisodeID != "episode" || row.EpisodeOutcome != tc.outcome || row.OwnerDeliveryState != tc.state || row.OwnerBlocking == nil || *row.OwnerBlocking != tc.blocking {
							t.Fatalf("wrong projection: %+v", row)
						}
						if tc.state == "failed" && !strings.Contains(row.Mover, "answer doc.md#OQ-A") {
							t.Fatalf("published question lost: %+v", row)
						}
						if tc.state == "batched" && (row.Class == "needs you" || row.Place == 0) {
							t.Fatalf("not ranked/batched: %+v", row)
						}
						return nil
					}
				}
				t.Fatalf("item not projected: %+v", rows)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
