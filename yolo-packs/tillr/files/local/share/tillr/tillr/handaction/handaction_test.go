package handaction

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestForRecordsAKindOnlyForTheOperator(t *testing.T) {
	if got := For("operator", 0, ClearFault); got != ClearFault {
		t.Fatalf("operator default = %v", got)
	}
	if got := For("Operator", MoveBlocker, ClearFault); got != MoveBlocker {
		t.Fatalf("stated kind = %v", got)
	}
	if got := For("owner", MoveBlocker, ClearFault); got != 0 {
		t.Fatalf("owner = %v", got)
	}
}

func TestParseAcceptsOnlyTheSevenKinds(t *testing.T) {
	for _, ok := range []string{"", "1", "7"} {
		if _, err := Parse(ok); err != nil {
			t.Errorf("Parse(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{"0", "8", "x"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) accepted", bad)
		}
	}
}

func TestSummaryNamesEachKindWithACount(t *testing.T) {
	if got := (Counts{}).Summary(); got != "none" {
		t.Fatal(got)
	}
	if got := (Counts{ClearFault: 2, FileReadyWork: 1}).Summary(); got != "2 clear-fault (4), 1 file-ready-work (7)" {
		t.Fatal(got)
	}
}

func TestCountDayUsesEventsByKindIndexAndCountsDay(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	noon := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	itemID := "item-1"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		appendRaw := func(kind string, at time.Time, payload string) error {
			_, err := tx.Exec(
				`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES (?, ?, 'item', ?, ?)`,
				at.UnixMilli(), kind, itemID, payload,
			)
			return err
		}
		if err := appendRaw("drain.item-fault-cleared", noon, `{"by":"operator","hand_action":4}`); err != nil {
			return err
		}
		if err := appendRaw("item.update", noon.Add(time.Minute), `{"placed_by":"operator","hand_action":6}`); err != nil {
			return err
		}
		if err := appendRaw("drain.verify-triage.reset", noon.Add(2*time.Minute), `{"by":"operator","hand_action":1}`); err != nil {
			return err
		}
		if err := appendRaw("item.update", noon.Add(-13*time.Hour), `{"lifecycle_by":"operator","hand_action":2}`); err != nil {
			return err
		}
		// Flood unrelated events to ensure CountDay skips them via events_by_kind.
		for i := 0; i < 200; i++ {
			if err := appendRaw("run.child-session", noon.Add(time.Duration(i)*time.Second), `{"note":"bulk"}`); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed events: %v", err)
	}
	_ = s.Close()

	rs, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatalf("open read: %v", err)
	}
	defer rs.Close()

	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		start, end := DayBounds(noon)
		rows, err := r.Query(
			"EXPLAIN QUERY PLAN "+CountDayQuery,
			EventKinds[0], EventKinds[1], EventKinds[2], EventKinds[3], EventKinds[4],
			start.UnixMilli(), end.UnixMilli(),
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		var plan []string
		for rows.Next() {
			var id, parent, notUsed int
			var detail string
			if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
				return err
			}
			plan = append(plan, detail)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		joined := strings.Join(plan, "; ")
		if !strings.Contains(joined, "USING INDEX idx_events_kind_ts") && !strings.Contains(joined, "USING INDEX events_by_kind") {
			t.Fatalf("CountDay query plan did not use kind/ts index: %s", joined)
		}
		if strings.Contains(joined, "SCAN events") {
			t.Fatalf("CountDay query plan performed full table scan: %s", joined)
		}

		got, err := CountDay(r, noon)
		if err != nil {
			return err
		}
		if got[ClearFault] != 1 || got[MoveBlocker] != 1 || got[Answer] != 1 || got.Total() != 3 {
			t.Fatalf("CountDay = %+v, want ClearFault=1 MoveBlocker=1 Answer=1 (total 3)", got)
		}
		return nil
	}); err != nil {
		t.Fatalf("read tx: %v", err)
	}
}
