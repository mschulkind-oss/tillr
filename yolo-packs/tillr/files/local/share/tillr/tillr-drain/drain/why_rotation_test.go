package drain

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestWhyNamesARefusedLaneAndTheExaminationHoldingTheOther(t *testing.T) {
	f, l := passFixture(t, "queued")
	ctx := context.Background()
	at := l.cfg.Now()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO lanes(lane_id,state,retention_state,run_id) VALUES ('lane-1','leased','leased','examining-run'), ('lane-4','idle','free',NULL)`)
		return err
	})
	const detail = "lane lane-4 holds uncommitted work (M file.go)"
	if err := appendLaneEvent(ctx, f.storePath, laneRefusedKind, "lane-4", laneRefusal{LaneID: "lane-4", Reason: ReasonLaneUncommittedWork, Detail: detail}, at); err != nil {
		t.Fatal(err)
	}
	lanes := []string{"lane-1", "lane-4"}
	read := func() WhyAnswer {
		t.Helper()
		var answer WhyAnswer
		fixtureRead(t, f, func(r *store.Reader) error {
			var err error
			answer, err = Why(r, Pass{AvailableLanes: &lanes, Now: at.Format(time.RFC3339Nano)}, l.cfg.Policy, nil)
			return err
		})
		if len(answer.Rows) != 1 {
			t.Fatalf("want one queue row, got %+v", answer.Rows)
		}
		return answer
	}
	answer := read()
	row := answer.Rows[0]
	if !slices.Equal(answer.Lanes, []string{"lane-1"}) || row.Reason != ReasonAgentLimit || row.TableReason() == ReasonAgentLimit ||
		!strings.Contains(row.Why, "out of rotation") || !strings.Contains(row.Why, detail) || !strings.Contains(row.Mover, "examining-run") {
		t.Fatalf("want a hold naming both the refusal and the holder, got %+v with lanes %v", row, answer.Lanes)
	}
	if err := appendLaneEvent(ctx, f.storePath, laneRestoredKind, "lane-4", struct{}{}, at); err != nil {
		t.Fatal(err)
	}
	answer = read()
	row = answer.Rows[0]
	if !slices.Equal(answer.Lanes, lanes) || row.Decision.Action != ActionDispatch || row.Decision.LaneID != "lane-4" {
		t.Fatalf("want the restored lane back in the plan, got %+v with lanes %v", row, answer.Lanes)
	}
}

func TestWhyNamesRefusedItemWorktreeWithFreeAgentSlots(t *testing.T) {
	const refusedItem = "item-a"
	const detail = "lane item-a holds uncommitted work (?? nested/worktree/)"
	f, l := passFixture(t, refusedItem, "item-b")
	ctx := context.Background()
	at := l.cfg.Now()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO lanes(lane_id,state,retention_state) VALUES ('item-a','idle','free')`)
		return err
	})
	if err := appendLaneEvent(ctx, f.storePath, laneRefusedKind, refusedItem, laneRefusal{
		LaneID: refusedItem, Reason: ReasonLaneUncommittedWork, Detail: detail,
	}, at); err != nil {
		t.Fatal(err)
	}
	lanes := []string{"lane-1", "lane-2"}
	read := func() WhyAnswer {
		t.Helper()
		var answer WhyAnswer
		fixtureRead(t, f, func(r *store.Reader) error {
			var err error
			answer, err = Why(r, Pass{AvailableLanes: &lanes, ItemWorktrees: true, Now: at.Format(time.RFC3339Nano)}, l.cfg.Policy, nil)
			return err
		})
		if len(answer.Rows) != 2 {
			t.Fatalf("want two queue rows, got %+v", answer.Rows)
		}
		return answer
	}
	for _, row := range read().Rows {
		if row.Decision.ItemID == refusedItem {
			wantWait := refusedItem + " out of rotation (" + ReasonLaneUncommittedWork + "): " + detail
			if row.Decision.Action != ActionHold || row.Reason != ReasonNoLane || !strings.Contains(row.Why, wantWait) || !slices.Equal(row.WaitingOn, []string{wantWait}) {
				t.Fatalf("want the hold to identify the refused worktree, got %+v", row)
			}
		} else if row.Decision.Action != ActionDispatch || row.Decision.LaneID != "item-b" {
			t.Fatalf("want unrelated item to dispatch on its own worktree, got %+v", row)
		}
	}
	if err := appendLaneEvent(ctx, f.storePath, laneRestoredKind, refusedItem, struct{}{}, at); err != nil {
		t.Fatal(err)
	}
	for _, row := range read().Rows {
		if row.Decision.ItemID == refusedItem && (row.Decision.Action != ActionDispatch || row.Decision.LaneID != refusedItem) {
			t.Fatalf("want the restored worktree back in the plan, got %+v", row)
		}
	}
}
