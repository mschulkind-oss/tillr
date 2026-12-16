package item_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestConflictReleasesOnlyItsOwnWait(t *testing.T) {
	for _, mode := range []string{"conflict", "legacy conflict", "operator"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, err := store.Open(ctx, filepath.Join(scratch(t), "state.db"), true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			at := time.UnixMilli(1000)
			err = s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec("INSERT INTO items(item_id,title,state,updated_at) VALUES('item-a','Work','in-queue',1)"); err != nil {
					return err
				}
				c := item.Conflict{ConflictID: "conflict-a", ItemID: "item-a", RunID: "run-a", Text: "needs approval", WaitingOn: "owner", Status: "owner"}
				if err := item.RecordConflict(tx, c, at); err != nil {
					return err
				}
				switch mode {
				case "legacy conflict":
					if _, err := tx.Exec(`UPDATE items SET waiting_on='{"waiter":"owner","reason":"needs approval"}' WHERE item_id='item-a'`); err != nil {
						return err
					}
				case "operator":
					// Even identical text and waiter do not give the conflict ownership.
					if _, err := item.SetState(ctx, tx, c.ItemID, "blocked", at, item.WaitingOn{Waiter: c.WaitingOn, Reason: c.Text}); err != nil {
						return err
					}
				}
				c.Status, c.WaitingOn = "answered", "build"
				if err := item.RecordConflict(tx, c, at); err != nil {
					return err
				}
				var state string
				if err := tx.QueryRow("SELECT state FROM items WHERE item_id=?", c.ItemID).Scan(&state); err != nil {
					return err
				}
				waiting, _, err := item.ReadWaitingOn(tx.Reader(), c.ItemID)
				if err != nil {
					return err
				}
				if mode == "operator" {
					if state != "blocked" || waiting == nil || waiting.Waiter != "owner" || waiting.Reason != c.Text {
						t.Fatalf("operator's wait was changed: state=%s wait=%+v", state, waiting)
					}
				} else if state != "in-queue" || waiting != nil {
					t.Fatalf("conflict's wait still stands: state=%s wait=%+v", state, waiting)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestConflictRecordsOnlyChangedTransitions(t *testing.T) {
	for _, change := range []string{"identical", "evidence", "body", "criteria", "waiter", "status", "design", "answer", "new identity"} {
		t.Run(change, func(t *testing.T) {
			ctx := context.Background()
			s, err := store.Open(ctx, filepath.Join(scratch(t), "state.db"), true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			c := item.Conflict{ConflictID: "conflict-a", ItemID: "item-a", RunID: "run-a", BodyRef: "docs/work.md#work", Text: "first report", BlockedCriteria: []string{"c1"}, WaitingOn: "design", Status: "raised"}
			err = s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec("INSERT INTO items(item_id,title,state,updated_at) VALUES('item-a','Work','in-queue',1)"); err != nil {
					return err
				}
				if err := item.RecordConflict(tx, c, time.UnixMilli(1000)); err != nil {
					return err
				}
				// A no-op must compare against the last record, including inside this transaction.
				switch change {
				case "evidence":
					c.Text += "\nsecond report"
					c.RunID = "run-b"
				case "body":
					c.BodyRef = "docs/other.md#work"
				case "criteria":
					c.BlockedCriteria = []string{"c2"}
				case "waiter":
					c.WaitingOn = "owner"
				case "status":
					c.Status = "awaiting"
				case "design":
					c.DesignRunID = "design-a"
				case "answer":
					c.AnswerHead = "answer-a"
				case "new identity":
					c.ConflictID = "conflict-b"
				}
				return item.RecordConflict(tx, c, time.UnixMilli(2000))
			})
			if err != nil {
				t.Fatal(err)
			}
			err = s.WriteTx(ctx, func(tx *store.Tx) error {
				return item.RecordConflict(tx, c, time.UnixMilli(3000))
			})
			if err != nil {
				t.Fatal(err)
			}
			err = s.ReadTx(ctx, func(r *store.Reader) error {
				var count int
				if err := r.QueryRow("SELECT count(*) FROM events WHERE kind=?", item.ConflictKind).Scan(&count); err != nil {
					return err
				}
				want := 2
				if change == "identical" {
					want = 1
				}
				if count != want {
					t.Errorf("conflict events=%d, want %d", count, want)
				}
				var raw []byte
				if err := r.QueryRow("SELECT payload FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1", item.ConflictKind).Scan(&raw); err != nil {
					return err
				}
				var last item.Conflict
				if err := json.Unmarshal(raw, &last); err != nil {
					return err
				}
				if last.Text != c.Text || last.RunID != c.RunID {
					t.Errorf("lost evidence: %+v", last)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestConflictProvenanceRoundTripsAlongsideHistoricalPayload(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(scratch(t), "state.db")
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.UnixMilli(1000)
	want := item.Conflict{
		ConflictID: "conflict-new", ItemID: "item-new", RunID: "run-new", Text: "breaks R-OD1", WaitingOn: "owner", Status: "owner",
		ObstacleKind: "definition", Mover: "operator", FiledBy: "operator",
		CitedDecisionIDs:    []string{"R-OD1"},
		CitedDecisions:      []item.CitedDecision{{ID: "R-OD1", Authority: "owner", Source: "docs/x.md#decision-ledger", Summary: "s", NamedInRequest: true}},
		UnverifiedDecisions: []string{"OQ-9"},
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, id := range []string{"item-new", "item-old"} {
			if _, err := tx.Exec("INSERT INTO items(item_id,title,state,updated_at) VALUES(?,'Work','in-queue',1)", id); err != nil {
				return err
			}
		}
		if err := item.RecordConflict(tx, want, at); err != nil {
			return err
		}
		// A historical payload carries none of the new keys.
		old := `{"conflict_id":"conflict-old","item_id":"item-old","run_id":"r","body_ref":"","text":"t","blocked_criteria":[],"waiting_on":"design","status":"raised"}`
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(1,'item.conflict','item','item-old',?)`, old)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	r, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var got map[string]item.Conflict
	if err := r.ReadTx(ctx, func(rd *store.Reader) (err error) {
		got, err = item.ReadConflicts(rd)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(got["item-new"])
	b, _ := json.Marshal(want)
	if string(a) != string(b) {
		t.Fatalf("round trip:\n got %s\nwant %s", a, b)
	}
	old := got["item-old"]
	if old.ObstacleKind != "" || old.Mover != "" || old.FiledBy != "" || old.CitedDecisions != nil || old.UnverifiedDecisions != nil || old.WaitingOn != "design" {
		t.Fatalf("historical payload gained fields: %+v", old)
	}
}

func TestRecordConflictWhaleBlocksAndOwnsItsWait(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(scratch(t), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.UnixMilli(1000)
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec("INSERT INTO items(item_id,title,state,updated_at) VALUES('item-w','Work','in-queue',1)"); err != nil {
			return err
		}
		c := item.Conflict{ConflictID: "conflict-w", ItemID: "item-w", RunID: "run-w", Text: "needs a whale", WaitingOn: "whale", Status: "whale", Mover: "whale"}
		if err := item.RecordConflict(tx, c, at); err != nil {
			return err
		}
		var state string
		if err := tx.QueryRow("SELECT state FROM items WHERE item_id=?", c.ItemID).Scan(&state); err != nil {
			return err
		}
		waiting, _, err := item.ReadWaitingOn(tx.Reader(), c.ItemID)
		if err != nil {
			return err
		}
		if state != "blocked" || waiting == nil || waiting.Waiter != "whale" {
			t.Fatalf("whale conflict: state=%s wait=%+v", state, waiting)
		}
		// The whale's wait is the conflict's own, so promotion to the owner replaces it.
		c.Status, c.WaitingOn, c.Mover = "owner", "owner", "owner"
		if err := item.RecordConflict(tx, c, at.Add(time.Minute)); err != nil {
			return err
		}
		waiting, _, err = item.ReadWaitingOn(tx.Reader(), c.ItemID)
		if err != nil {
			return err
		}
		if waiting == nil || waiting.Waiter != "owner" {
			t.Fatalf("promoted wait = %+v", waiting)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// An operator's owner hold over a raised design conflict is released by a direct move to
// in-queue: the raised conflict already answers the unanswered design run, and the design
// seat's dispatch is what the hold stops.
func TestOwnerHoldReleasesOverRaisedDesignConflict(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(scratch(t), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.UnixMilli(1000)
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec("INSERT INTO items(item_id,title,state,updated_at) VALUES('item-a','Work','in-queue',1)"); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT NOT NULL, backend TEXT NOT NULL, state TEXT NOT NULL, exit_code INTEGER, end_cause TEXT, started_at INTEGER NOT NULL, finished_at INTEGER NOT NULL, event_seq INTEGER NOT NULL DEFAULT 0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,exit_code,started_at,finished_at) VALUES('run-item-a-a14-n1','item-a','lane-1','pi','exited',0,1000,2000)`); err != nil {
			return err
		}
		c := item.Conflict{ConflictID: "conflict-run-item-a-a10-n1", ItemID: "item-a", RunID: "run-item-a-a10-n1", Text: "design objection", WaitingOn: "design", Status: "raised"}
		if err := item.RecordConflict(tx, c, at); err != nil {
			return err
		}
		if _, err := item.SetState(ctx, tx, "item-a", "blocked", at, item.WaitingOn{Waiter: "owner", Reason: "operator hold"}); err != nil {
			return err
		}
		if _, err := item.SetStateWithReceipt(ctx, tx, "item-a", "in-queue", at, item.MoveReceipt{Reason: "release operator hold", By: "operator"}); err != nil {
			t.Fatalf("releasing the owner hold over the raised design conflict was refused: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
