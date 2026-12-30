package drain

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWhyUnblockCommandNamesOneExactActionPerObservedHold(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq)
			VALUES('run-held','item-breaker','lane-1','test',?,1000,2000,'[]',1)`, run.StateExited)
		if err != nil {
			return err
		}
		id := "item-conflict"
		_, err = tx.Append(event.Event{Kind: item.ConflictKind, ObjectType: "item", ObjectID: &id,
			Payload: []byte(`{"item_id":"item-conflict","conflict_id":"conflict-1","run_id":"run-build","design_run_id":"run-design","status":"whale"}`),
			At:      time.UnixMilli(1000).UTC()})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		tests := []struct {
			name     string
			row      WhyRow
			answered int
			want     []string
		}{
			{
				name: "retained unlanded lane",
				row:  WhyRow{ItemID: "item-lane", Reason: "lane-holds-unlanded-change"},
				want: []string{"tillr drain set-aside", "--item 'item-lane'", "--why 'preserve unlanded candidate and reset lane'"},
			},
			{
				name:     "answered obstacles",
				row:      WhyRow{ItemID: "item-blocked", State: StateBlocked, Reason: ReasonBlocked},
				answered: 1,
				want:     []string{"tillr item state", "--item 'item-blocked'", "--state in-queue"},
			},
			{
				name: "conflict whale",
				row:  WhyRow{ItemID: "item-conflict", Reason: ReasonConflictWhale, ConflictRunID: "run-design"},
				want: []string{"tillr drain retry", "--run run-design", "--by operator"},
			},
			{
				name: "token circuit breaker",
				row: WhyRow{ItemID: "item-breaker", Reason: ReasonRetryCircuitBreaker,
					Why: "retry-circuit-breaker: 15000000 tokens in generation"},
				want: []string{"--run run-held", "--reset-attempts", "--raise-token-ceiling 30000000"},
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				got := whyUnblockCommand(r, tc.row, path, tc.answered)
				if got == "" {
					t.Fatal("no unblock command")
				}
				if strings.Contains(got, "<") || strings.Contains(got, ">") {
					t.Fatalf("not runnable as-is: %q", got)
				}
				for _, want := range tc.want {
					if !strings.Contains(got, want) {
						t.Errorf("command %q missing %q", got, want)
					}
				}
			})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWhySurfacesWaitingOnAlongsideFaultHold(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-both")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?, waiting_on = ? WHERE item_id = ?`,
			StateBlocked, `{"waiter":"design","reason":"docs/design/song-identity.md has open OQ-1","source":"conflict:c1"}`, "item-both")
		return err
	})
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-both", RunID: "run-1", LaneID: "lane-1"}, ReasonSettleFailed, "settle failed"); err != nil {
		t.Fatal(err)
	}
	var ans WhyAnswer
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		ans, err = WhyForItem(r, Pass{StorePath: f.storePath}, nil, nil, "item-both")
		return err
	})
	var row WhyRow
	found := false
	for _, r := range ans.Rows {
		if r.ItemID == "item-both" {
			row = r
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("item-both not found in rows: %+v", ans.Rows)
	}
	if !strings.Contains(row.Why, "also blocked on design: docs/design/song-identity.md has open OQ-1") {
		t.Fatalf("why = %q, want waiting_on surfaced alongside fault", row.Why)
	}
	if !slices.Contains(row.WaitingOn, "design") {
		t.Fatalf("waiting_on = %v, want design included", row.WaitingOn)
	}
}
