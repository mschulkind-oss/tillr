package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func seedWhyHistoryStore(t testing.TB, finishedCount int) string {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), fmt.Sprintf("board-%d.sqlite3", finishedCount))
	s, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatalf("init fixture: %v", err)
	}
	defer s.Close()

	baseAt := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		// Seed offered lanes.
		for _, lane := range []string{"lane-1", "lane-2"} {
			if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state) VALUES (?, 'idle')`, lane); err != nil {
				return err
			}
		}

		// Seed finished history (landed and closed items with runs, node_runs, landings, backend_outcomes, and events).
		for i := 0; i < finishedCount; i++ {
			itemID := fmt.Sprintf("item-done-%04d", i)
			runID := fmt.Sprintf("run-done-%04d", i)
			laneID := fmt.Sprintf("item-%s", itemID)
			state := StateLanded
			closeReason := ""
			if i%5 == 0 {
				state = "closed"
				closeReason = "superseded"
			}
			at := baseAt.Add(time.Duration(i) * time.Minute)
			if _, err := tx.Exec(
				`INSERT INTO items(item_id, title, state, updated_at, close_reason) VALUES (?, ?, 'in-queue', ?, ?)`,
				itemID, "Finished "+itemID, at.UnixMilli(), closeReason,
			); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, itemID); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO runs(run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at) VALUES (?, ?, ?, 'fixture', 'exited', 0, ?, ?)`,
				runID, itemID, laneID, at.UnixMilli(), at.Add(30*time.Second).UnixMilli(),
			); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome, seat) VALUES (?, 1, 'build', ?, 'pass', 'build')`,
				itemID, runID,
			); err != nil {
				return err
			}
			if state == StateLanded {
				if _, err := tx.Exec(
					`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after) VALUES (?, ?, ?, ?, 'landed', 'aaa', 'bbb', 'ccc', 'ddd')`,
					"land-"+runID, itemID, runID, "verdict-"+runID,
				); err != nil {
					return err
				}
			}

			// Events across all kinds that previously caused full-history scans.
			if _, err := tx.Append(event.Event{
				Kind: item.UpdateKind, ObjectType: "item", ObjectID: &itemID, At: at,
				Payload: []byte(`{"state":"in-progress"}`),
			}); err != nil {
				return err
			}
			startPayload, _ := json.Marshal(pendingWork{
				Decision: Decision{
					ItemID: itemID, LaneID: laneID, Action: ActionDispatch, Attempt: 1,
					RunRequest: &run.Request{RunID: runID, ItemID: itemID, LaneID: laneID, Backend: "fixture"},
				},
			})
			if _, err := tx.Append(event.Event{
				Kind: dispatchStartedKind, ObjectType: "run", ObjectID: &runID, At: at, Payload: startPayload,
			}); err != nil {
				return err
			}
			allocPayload, _ := json.Marshal(map[string]string{
				"run_id": runID, "item_id": itemID, "lane_id": laneID, "backend": "fixture", "started_at": at.Format(time.RFC3339),
			})
			if _, err := tx.Append(event.Event{
				Kind: run.AllocateKind, ObjectType: "run", ObjectID: &runID, At: at, Payload: allocPayload,
			}); err != nil {
				return err
			}
			finPayload, _ := json.Marshal(run.Record{
				RunID: runID, ItemID: itemID, LaneID: laneID, Backend: "fixture", State: run.StateExited,
				StartedAt: at.Format(time.RFC3339), FinishedAt: at.Add(30 * time.Second).Format(time.RFC3339),
			})
			finSeq, err := tx.Append(event.Event{
				Kind: run.FinishKind, ObjectType: "run", ObjectID: &runID, At: at.Add(30 * time.Second), Payload: finPayload,
			})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO backend_outcomes(terminal_seq, class, closes) VALUES (?, 'answered', 0)`, finSeq); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind: GateVerdictKind, ObjectType: "run", ObjectID: &runID, At: at.Add(35 * time.Second),
				Payload: []byte(`{"result":"pass"}`),
			}); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind: RefusalKind, ObjectType: "run", ObjectID: &runID, At: at.Add(20 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"item_id":%q,"step":"verify-not-done"}`, itemID)),
			}); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind: item.ConflictKind, ObjectType: "item", ObjectID: &itemID, At: at.Add(25 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"conflict_id":"c-%d","item_id":%q,"run_id":%q,"text":"done","waiting_on":"build","status":"answered","answer_head":"abc"}`, i, itemID, runID)),
			}); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind: obstacles.HeldKind, ObjectType: "item", ObjectID: &itemID, At: at.Add(26 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"item_id":%q,"run_id":%q,"kind":"owner"}`, itemID, runID)),
			}); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind: itemFaultKind, ObjectType: "item", ObjectID: &itemID, At: at.Add(27 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"item_id":%q,"run_id":%q,"reason":"stage-failed","detail":"old"}`, itemID, runID)),
			}); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind: itemFaultClearedKind, ObjectType: "item", ObjectID: &itemID, At: at.Add(28 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"item_id":%q,"reason":"stage-failed"}`, itemID)),
			}); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind: laneRefusedKind, ObjectType: "lane", ObjectID: &laneID, At: at.Add(29 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"lane_id":%q,"reason":"lane-holds-unlanded-change","detail":"old","remedy":"reset"}`, laneID)),
			}); err != nil {
				return err
			}
			callID := fmt.Sprintf("call-%d", i)
			if _, err := tx.Append(event.Event{
				Kind: callOffered, ObjectType: "call", ObjectID: &callID, At: at.Add(31 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"call_id":%q,"run_id":%q,"item_id":%q,"tool":"land"}`, callID, runID, itemID)),
			}); err != nil {
				return err
			}
			// A terminal item alone does not settle its dispatch claim.
			if err := appendEffect(tx, examinationDoneKind, runID, struct{}{}, at.Add(36*time.Second)); err != nil {
				return err
			}
			// Additional event kinds that previously triggered full-table scans in Plan/Why.
			if _, err := tx.Append(event.Event{
				Kind: "drain.breaker-triage", ObjectType: "item", ObjectID: &itemID, At: at.Add(37 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"run_id":%q,"attempt":1,"disposition":"retry_with_brief","diagnosis":"old"}`, runID)),
			}); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind: "drain.breaker-triage-invalid", ObjectType: "item", ObjectID: &itemID, At: at.Add(38 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"run_id":%q,"environment":{"digest":"old"}}`, runID)),
			}); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind: auxiliaryAttemptKind, ObjectType: "item", ObjectID: &itemID, At: at.Add(39 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"family":"split-call","fingerprint":"fp","outcome":"ok","run_id":%q}`, runID)),
			}); err != nil {
				return err
			}
			if state == StateLanded {
				if _, err := tx.Append(event.Event{
					Kind: "land.landing", ObjectType: "item", ObjectID: &itemID, At: at.Add(40 * time.Second),
					Payload: []byte(fmt.Sprintf(`{"item_id":%q,"run_id":%q,"result":"landed"}`, itemID, runID)),
				}); err != nil {
					return err
				}
			}
			judgeRunID := "judge-" + runID
			if _, err := tx.Append(event.Event{
				Kind: judgeRequestKind, ObjectType: "run", ObjectID: &judgeRunID, At: at.Add(41 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"item_id":%q,"writer_run_id":%q}`, itemID, runID)),
			}); err != nil {
				return err
			}
		}

		// Seed 3 identical open items (ready, blocked, and held).
		openAt := baseAt.Add(24 * time.Hour)
		if _, err := tx.Exec(
			`INSERT INTO items(item_id, title, state, updated_at, rank) VALUES
			 ('open-ready', 'Open Ready', 'in-queue', ?, '001'),
			 ('open-blocked', 'Open Blocked', 'in-queue', ?, '002'),
			 ('open-held', 'Open Held', 'in-queue', ?, '003')`,
			openAt.UnixMilli(), openAt.UnixMilli(), openAt.UnixMilli(),
		); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='blocked', waiting_on='{"waiter":"owner","reason":"owner review"}' WHERE item_id='open-blocked'`); err != nil {
			return err
		}
		heldID := "open-held"
		if _, err := tx.Append(event.Event{
			Kind: itemFaultKind, ObjectType: "item", ObjectID: &heldID, At: openAt,
			Payload: []byte(`{"item_id":"open-held","reason":"stage-failed","detail":"worktree error"}`),
		}); err != nil {
			return err
		}
		_, err := tx.Exec(`ANALYZE`)
		return err
	}); err != nil {
		t.Fatalf("seed write: %v", err)
	}
	return path
}

func measureWhy(t *testing.T, storePath string) (WhyAnswer, int64, int64, int64) {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatalf("open read: %v", err)
	}
	defer s.Close()

	qBefore := store.SQLQueriesIssued()
	rBefore := store.SQLRowsRead()
	evBefore := store.EventRowsRead()
	evCallsBefore := store.EventLogReads()

	var answer WhyAnswer
	lanes := []string{"lane-1", "lane-2"}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		answer, err = Why(r, Pass{
			Now:            "2026-11-27T00:00:00Z",
			AvailableLanes: &lanes,
		}, nil, nil)
		return err
	}); err != nil {
		t.Fatalf("Why: %v", err)
	}
	t.Logf("why %s: eventLogReads=%d openItems=%d", storePath, store.EventLogReads()-evCallsBefore, len(answer.Rows))
	return answer, store.SQLQueriesIssued() - qBefore, store.SQLRowsRead() - rBefore, store.EventRowsRead() - evBefore
}

func TestHotItemQueriesUseStateIndex(t *testing.T) {
	path := seedWhyHistoryStore(t, 100)
	s, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		queries := []struct {
			name, sql string
			args      []any
			index     string
		}{
			{
				name: "why active states",
				sql: `SELECT item_id, rank, state FROM items
					WHERE state IN ('not-started', 'blocked', 'in-queue', 'in-progress')
					ORDER BY CASE WHEN rank='' THEN 1 ELSE 0 END, rank, item_id`,
				index: "items_state",
			},
			{
				name: "open items with extra ID",
				sql: `SELECT item_id, rank, state FROM items
					WHERE (state IN ('not-started', 'blocked', 'in-queue', 'in-progress') OR item_id IN (?))
					ORDER BY CASE WHEN rank='' THEN 1 ELSE 0 END, rank, item_id`,
				args: []any{"open-held"}, index: "items_state",
			},
			{
				name: "prune terminal done works",
				sql:  `SELECT item_id FROM items WHERE item_id IN (?, ?, ?) AND state IN ('landed', 'closed', 'resolved-elsewhere', 'completed')`,
				args: []any{"item-done-0000", "item-done-0001", "item-done-0002"},
			},
		}
		for _, tc := range queries {
			rows, err := r.Query(`EXPLAIN QUERY PLAN `+tc.sql, tc.args...)
			if err != nil {
				return fmt.Errorf("explain %s: %w", tc.name, err)
			}
			var details []string
			for rows.Next() {
				var id, parent, notUsed int
				var detail string
				if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
					rows.Close()
					return err
				}
				details = append(details, detail)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			plan := strings.Join(details, " | ")
			if !strings.Contains(plan, "SEARCH items") || strings.Contains(plan, "SCAN items") || (tc.index != "" && !strings.Contains(plan, tc.index)) {
				return fmt.Errorf("%s query plan = %q, want indexed lookup without SCAN items", tc.name, plan)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWhyDoesNotScaleWithFinishedHistory(t *testing.T) {
	smallPath := seedWhyHistoryStore(t, 5)
	largePath := seedWhyHistoryStore(t, 100)

	smallAns, smallQ, smallRows, smallEv := measureWhy(t, smallPath)
	largeAns, largeQ, largeRows, largeEv := measureWhy(t, largePath)

	if len(smallAns.Rows) != 3 || len(largeAns.Rows) != 3 {
		t.Fatalf("rows len: small=%d large=%d, want 3", len(smallAns.Rows), len(largeAns.Rows))
	}
	for i := range smallAns.Rows {
		sRow, lRow := smallAns.Rows[i], largeAns.Rows[i]
		// clear-fault embeds the fault's event seq, which shifts with prior history.
		if sRow.ItemID == "open-held" {
			sRow.Mover, lRow.Mover = "", ""
		}
		if !reflect.DeepEqual(sRow, lRow) {
			t.Fatalf("Why row %d differs between small and large history:\nsmall: %+v\nlarge: %+v", i, smallAns.Rows[i], largeAns.Rows[i])
		}
	}
	t.Logf("why small(5 finished): queries=%d sqlRows=%d eventRows=%d", smallQ, smallRows, smallEv)
	t.Logf("why large(100 finished): queries=%d sqlRows=%d eventRows=%d", largeQ, largeRows, largeEv)

	if largeQ > smallQ {
		t.Errorf("SQLQueriesIssued grew with finished history: small=%d large=%d", smallQ, largeQ)
	}
	if largeRows > smallRows {
		t.Errorf("SQLRowsRead grew with finished history: small=%d large=%d", smallRows, largeRows)
	}
	if largeEv > smallEv {
		t.Errorf("EventRowsRead grew with finished history: small=%d large=%d", smallEv, largeEv)
	}
}

func TestWhyBoundedSubsecondOnLargeEventHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("large-history scaling test skipped in -short")
	}
	largePath := seedWhyHistoryStore(t, 1000)
	start := time.Now()
	ans, q, rows, ev := measureWhy(t, largePath)
	elapsed := time.Since(start)
	t.Logf("why large(1000 finished, ~19k events): elapsed=%s queries=%d sqlRows=%d eventRows=%d open=%d", elapsed, q, rows, ev, len(ans.Rows))
	if len(ans.Rows) != 3 {
		t.Fatalf("rows len = %d, want 3", len(ans.Rows))
	}
	if elapsed > time.Second {
		t.Errorf("Why took %s on 1000 finished items, want < 1s", elapsed)
	}
}

func seedWhyOpenRequestsStore(t *testing.T, count int) string {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), fmt.Sprintf("open-req-%d.sqlite3", count))
	s, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatalf("init fixture: %v", err)
	}
	defer s.Close()

	baseAt := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, lane := range []string{"lane-1", "lane-2"} {
			if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state) VALUES (?, 'idle')`, lane); err != nil {
				return err
			}
		}
		for i := 0; i < count; i++ {
			if _, err := item.FileRequest(ctx, tx, item.RequestFiling{
				Words:       []byte(fmt.Sprintf("Do request %d", i)),
				Title:       fmt.Sprintf("Request title %d", i),
				Destination: item.Destination{To: "last"},
				FiledBy:     fmt.Sprintf("filer-%d", i%3),
				At:          baseAt.Add(time.Duration(i) * time.Second),
				By:          fmt.Sprintf("filer-%d", i%3),
				Via:         "cli",
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed open requests: %v", err)
	}
	return path
}

func measureRequestFilersQueries(t *testing.T, storePath string, itemIDs []string) (map[string]string, int64) {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatalf("open read: %v", err)
	}
	defer s.Close()

	qBefore := store.SQLQueriesIssued()
	var got map[string]string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = item.RequestFilersForItems(r, itemIDs)
		return err
	}); err != nil {
		t.Fatalf("RequestFilersForItems: %v", err)
	}
	return got, store.SQLQueriesIssued() - qBefore
}

func TestWhyDoesNotAddQueryPerRow(t *testing.T) {
	fewPath := seedWhyOpenRequestsStore(t, 2)
	manyPath := seedWhyOpenRequestsStore(t, 20)

	fewAns, _, _, _ := measureWhy(t, fewPath)
	manyAns, _, _, _ := measureWhy(t, manyPath)

	if len(fewAns.Rows) != 2 || len(manyAns.Rows) != 20 {
		t.Fatalf("rows len: few=%d many=%d, want 2 and 20", len(fewAns.Rows), len(manyAns.Rows))
	}
	fewIDs := make([]string, len(fewAns.Rows))
	for i, r := range fewAns.Rows {
		fewIDs[i] = r.ItemID
	}
	manyIDs := make([]string, len(manyAns.Rows))
	for i, r := range manyAns.Rows {
		manyIDs[i] = r.ItemID
		if r.Title == "" || r.FiledBy == "" {
			t.Fatalf("row %q missing title=%q or filed_by=%q", r.ItemID, r.Title, r.FiledBy)
		}
	}
	fewFilers, fewQ := measureRequestFilersQueries(t, fewPath, fewIDs)
	manyFilers, manyQ := measureRequestFilersQueries(t, manyPath, manyIDs)
	if len(fewFilers) != 2 || len(manyFilers) != 20 {
		t.Fatalf("filers len: few=%d many=%d, want 2 and 20", len(fewFilers), len(manyFilers))
	}
	if manyQ != fewQ {
		t.Errorf("SQLQueriesIssued for RequestFilersForItems grew with row count: 2 rows=%d, 20 rows=%d (added query per row)", fewQ, manyQ)
	}
}
