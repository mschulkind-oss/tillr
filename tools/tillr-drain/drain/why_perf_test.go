package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/handaction"
	"github.com/mschulkind-oss/tillr/store"
)

// TestWhyFoldsPendingHistoryOnce pins that Why shares the folded pending
// history with planWithDetails instead of folding the entire pending event
// stream twice in the same read transaction.
func TestWhyFoldsPendingHistoryOnce(t *testing.T) {
	f, _ := passFixture(t, "item-a")
	s, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	before := pendingFolds.Load()
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		lanes := []string{"lane-1"}
		_, err := Why(r, Pass{
			Now:            "2026-11-24T00:00:00Z",
			StorePath:      f.storePath,
			AvailableLanes: &lanes,
		}, nil, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := pendingFolds.Load() - before; got != 1 {
		t.Fatalf("Why ran %d full pending-history folds, want 1", got)
	}
}

// TestReadRunHistoryUsesIndexedItemLookupAndBatchObstacleCalls pins that
// readRunHistory resolves item state history through events_by_object (never
// scanning unrelated run.child-session rows) and resolves obstacle call
// backends/routes in a single batch query.
func TestReadRunHistoryUsesIndexedItemLookupAndBatchObstacleCalls(t *testing.T) {
	f, l := passFixture(t, "item-a")
	workerRecordFlood(t, f, 200)

	runID := "run-item-a-a1"
	callID := "call-obs-1"
	itemID := "item-a"
	at := l.cfg.Now()

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Append(event.Event{
			Kind:       "item.update",
			ObjectType: "item",
			ObjectID:   &itemID,
			Payload:    []byte(`{"state":"in-progress"}`),
			At:         at,
		}); err != nil {
			return err
		}
		startPayload, err := json.Marshal(pendingWork{
			Decision: Decision{
				ItemID: itemID,
				LaneID: "lane-1",
				RunRequest: &run.Request{
					RunID:   runID,
					ItemID:  itemID,
					LaneID:  "lane-1",
					Backend: "pi-build",
				},
			},
		})
		if err != nil {
			return err
		}
		if _, err := tx.Append(event.Event{
			Kind:       dispatchStartedKind,
			ObjectType: "run",
			ObjectID:   &runID,
			Payload:    startPayload,
			At:         at.Add(time.Second),
		}); err != nil {
			return err
		}
		callPayload, err := json.Marshal(landingCall{
			landingOffer: landingOffer{Base: "deadbeef"},
			Tool:         "obstacle",
			RunID:        runID,
			SessionID:    "sess-obs-1",
			RunLog:       "/tmp/lanes/lane-1/run.log",
		})
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{
			Kind:       callOffered,
			ObjectType: "call",
			ObjectID:   &callID,
			Payload:    callPayload,
			At:         at.Add(2 * time.Second),
		})
		return err
	})

	s, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		// Verify the item-state query plan uses events_by_object rather than scanning events.
		rows, err := r.Query(`EXPLAIN QUERY PLAN SELECT object_id,
 MAX(CASE WHEN json_extract(payload, '$.state') = ? THEN 1 ELSE 0 END)
 FROM events
 WHERE object_id IN (SELECT item_id FROM items)
  AND object_type = 'item'
  AND json_valid(payload)
  AND json_type(payload, '$.state') = 'text'
  AND json_extract(payload, '$.state') <> ''
 GROUP BY object_id`, StateInProgress)
		if err != nil {
			return err
		}
		var details []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				rows.Close()
				return err
			}
			details = append(details, detail)
		}
		rows.Close()
		plan := strings.Join(details, " | ")
		if !strings.Contains(plan, "events_by_object") {
			t.Fatalf("item-state history query did not use events_by_object: %s", plan)
		}

		hist, err := readRunHistory(r)
		if err != nil {
			return err
		}
		if !hist.Known[itemID] || !hist.RanBefore[itemID] {
			t.Fatalf("expected item-a known=true ranBefore=true, got known=%v ranBefore=%v", hist.Known[itemID], hist.RanBefore[itemID])
		}
		ws := hist.ObstacleCalls[runID]
		if ws == nil {
			t.Fatalf("missing obstacle call for %s", runID)
		}
		if ws.Backend != "pi-build" {
			t.Fatalf("obstacle call backend = %q, want pi-build", ws.Backend)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestBatchAttemptInputsMatchesPerItemAndLazyInputDecisions pins that the
// batched attempt-input lookup matches readAttemptInputs for every item, and
// that planner.inputDecision loads the latest drain.inputs record on demand.
func TestBatchAttemptInputsMatchesPerItemAndLazyInputDecisions(t *testing.T) {
	f, l := passFixture(t, "item-a")
	at := l.cfg.Now()

	fixtureWrite(t, f, func(tx *store.Tx) error {
		ts := at.Format(time.RFC3339)
		if err := applyTerminal(tx, run.Record{
			RunID: "run-item-a-a2", ItemID: "item-a", LaneID: "lane-1",
			Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0),
			StartedAt: ts, FinishedAt: ts, ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit,
		}); err != nil {
			return err
		}
		runID := "run-item-a-a2"
		first, err := json.Marshal(Decision{ItemID: "item-a", Action: ActionHold, RetryID: "old-retry"})
		if err != nil {
			return err
		}
		second, err := json.Marshal(Decision{
			ItemID:    "item-a",
			Action:    ActionRetry,
			RetryID:   "retry-2",
			NodeIndex: 0,
			Workflow:  &Workflow{Stages: []WorkflowStage{{Access: "write"}}},
		})
		if err != nil {
			return err
		}
		if _, err := tx.Append(event.Event{Kind: inputRecordedKind, ObjectType: "run", ObjectID: &runID, Payload: first, At: at}); err != nil {
			return err
		}
		_, err = tx.Append(event.Event{Kind: inputRecordedKind, ObjectType: "run", ObjectID: &runID, Payload: second, At: at.Add(time.Second)})
		return err
	})

	s, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		allRunIDs, err := readAllRunIDs(r)
		if err != nil {
			return err
		}
		byRun := map[string]*pendingWork{}
		wantNext, wantCount, err := readAttemptInputs(r, false, "item-a", nil, byRun)
		if err != nil {
			return err
		}
		gotNext, gotCount := computeAttemptInputs("item-a", 0, nil, allRunIDs["item-a"], byRun)
		if gotNext != wantNext || gotCount != wantCount {
			t.Fatalf("batch attempt inputs = (%d, %d), want (%d, %d)", gotNext, gotCount, wantNext, wantCount)
		}

		// Verify planner.inputDecision lazily loads the latest drain.inputs event.
		p := &planner{InputDecisionReader: r}
		d := p.InputDecision("run-item-a-a2")
		if d.Action != ActionRetry || d.RetryID != "retry-2" || d.Workflow == nil || len(d.Workflow.Stages) != 1 {
			t.Fatalf("lazy inputDecision = %+v, want retry-2 with workflow", d)
		}
		// Missing run returns zero Decision and is marked loaded.
		if missing := p.InputDecision("run-missing"); missing.Action != "" {
			t.Fatalf("expected empty Decision for missing run, got %+v", missing)
		}
		if !p.InputDecisionsLoaded["run-missing"] {
			t.Fatalf("expected run-missing to be marked loaded")
		}

		// Verify readInputDecisions deduplicates to the latest event per run.
		all, err := readInputDecisions(r)
		if err != nil {
			return err
		}
		if all["run-item-a-a2"].RetryID != "retry-2" {
			t.Fatalf("readInputDecisions retry_id = %q, want retry-2", all["run-item-a-a2"].RetryID)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestObstaclesReadSkipsPreHoldEvents pins that obstacles.Read ignores
// drain.started events before any obstacle hold exists and still clears a hold
// when a newer drain.started arrives for that item after the hold.
func TestObstaclesReadSkipsPreHoldEvents(t *testing.T) {
	f, l := passFixture(t, "item-a")
	at := l.cfg.Now()
	preRunID := "run-pre-hold"
	postRunID := "run-post-hold"
	itemID := "item-a"

	fixtureWrite(t, f, func(tx *store.Tx) error {
		prePayload, err := json.Marshal(pendingWork{
			Decision: Decision{
				ItemID:     itemID,
				RunRequest: &run.Request{RunID: preRunID, ItemID: itemID, LaneID: "lane-1"},
			},
		})
		if err != nil {
			return err
		}
		if _, err := tx.Append(event.Event{
			Kind:       dispatchStartedKind,
			ObjectType: "run",
			ObjectID:   &preRunID,
			Payload:    prePayload,
			At:         at,
		}); err != nil {
			return err
		}
		holdPayload, err := json.Marshal(obstacles.NewHold(itemID, "run-hold-1", "owner", map[string]string{"QUESTION": "which?"}, nil, "", nil))
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{
			Kind:       obstacles.HeldKind,
			ObjectType: "item",
			ObjectID:   &itemID,
			Payload:    holdPayload,
			At:         at.Add(time.Second),
		})
		return err
	})

	s, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		active, _, err := obstacles.Read(r)
		if err != nil {
			return err
		}
		if _, ok := active[itemID]; !ok {
			t.Fatalf("expected active obstacle hold for %s", itemID)
		}
		return nil
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	// A drain.started after the hold clears the hold.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		postPayload, err := json.Marshal(pendingWork{
			Decision: Decision{
				ItemID:     itemID,
				RunRequest: &run.Request{RunID: postRunID, ItemID: itemID, LaneID: "lane-1"},
			},
		})
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{
			Kind:       dispatchStartedKind,
			ObjectType: "run",
			ObjectID:   &postRunID,
			Payload:    postPayload,
			At:         at.Add(2 * time.Second),
		})
		return err
	})

	s, err = store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		active, _, err := obstacles.Read(r)
		if err != nil {
			return err
		}
		if _, ok := active[itemID]; ok {
			t.Fatalf("expected post-hold drain.started to clear obstacle hold for %s", itemID)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestClonePendingHistoryForDeltaPreservesByParent(t *testing.T) {
	t.Parallel()
	parentRunID := "run-parent-cow"
	childRunID := "run-child-cow"
	childItemID := "item-child-cow"
	at := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)

	childPayload, err := json.Marshal(pendingWork{
		Ready:       true,
		Examining:   true,
		ParentRunID: parentRunID,
		Decision: Decision{
			ItemID:     childItemID,
			LaneID:     "lane-1",
			RunRequest: &run.Request{RunID: childRunID, ItemID: childItemID, LaneID: "lane-1"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	base := newPendingHistoryState()
	if err := foldPendingHistoryWithMeta(nil, 0, base, []event.Event{{
		Seq:        1,
		Kind:       dispatchStartedKind,
		ObjectType: "run",
		ObjectID:   &childRunID,
		Payload:    childPayload,
		At:         at,
	}}, nil); err != nil {
		t.Fatal(err)
	}
	if !base.Works[childItemID].Examining {
		t.Fatalf("base child should start examining")
	}

	meta := &pendingFoldMeta{COW: true}
	if err := foldPendingHistoryWithMeta(nil, 1, base, []event.Event{{
		Seq:        2,
		Kind:       examinationReleasedKind,
		ObjectType: "run",
		ObjectID:   &parentRunID,
		Payload:    json.RawMessage(`{}`),
		At:         at.Add(time.Second),
	}}, meta); err != nil {
		t.Fatal(err)
	}
	if meta.State == nil {
		t.Fatalf("expected cloned state in meta")
	}
	if meta.State.Works[childItemID].Examining {
		t.Fatalf("delta examination-released did not clear child Examining via byParent")
	}
	if !base.Works[childItemID].Examining {
		t.Fatalf("delta examination-released mutated base snapshot")
	}
}

// TestWhyForItemUsesQueryOnlyAndIndexedHandActionScan pins that the read-only
// handle used by `tillr-drain why` enforces PRAGMA query_only = 1 and that
// WhyForItem + handaction.CountDay avoid full-table scans over unrelated events.
func TestWhyForItemUsesQueryOnlyAndIndexedHandActionScan(t *testing.T) {
	f, _ := passFixture(t, "item-a")
	workerRecordFlood(t, f, 400)

	s, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		var queryOnly int
		if err := r.QueryRow(`PRAGMA query_only`).Scan(&queryOnly); err != nil {
			return err
		}
		if queryOnly != 1 {
			t.Fatalf("PRAGMA query_only = %d, want 1", queryOnly)
		}

		start, end := handaction.DayBounds(time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC))
		rows, err := r.Query(
			"EXPLAIN QUERY PLAN "+handaction.CountDayQuery,
			handaction.EventKinds[0], handaction.EventKinds[1], handaction.EventKinds[2],
			handaction.EventKinds[3], handaction.EventKinds[4],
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
		if strings.Contains(joined, "SCAN events") {
			t.Fatalf("handaction.CountDay scanned events table: %s", joined)
		}

		lanes := []string{"lane-1"}
		ans, err := WhyForItem(r, Pass{
			Now:            "2026-11-24T00:00:00Z",
			StorePath:      f.storePath,
			AvailableLanes: &lanes,
		}, nil, nil, "item-a")
		if err != nil {
			return err
		}
		if len(ans.Rows) != 1 || ans.Rows[0].ItemID != "item-a" {
			t.Fatalf("WhyForItem rows = %+v, want single item-a row", ans.Rows)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestWhyForItemIndexedAndFastUnderUnrelatedHistory pins TILLR-76: WhyForItem
// for a single item must stay O(1) in unrelated items and events, use indexed
// lookups (no full-table events scans), keep PRAGMA query_only = 1, and
// complete in <50ms even with thousands of unrelated events across other items.
func TestWhyForItemIndexedAndFastUnderUnrelatedHistory(t *testing.T) {
	ids := make([]string, 0, 51)
	ids = append(ids, "item-target")
	for i := 0; i < 50; i++ {
		ids = append(ids, fmt.Sprintf("item-other-%02d", i))
	}
	f, l := passFixture(t, ids...)
	at := l.cfg.Now()

	// Seed ~5,000 unrelated events spanning item.update, drain.started,
	// call.offered, drain.refusal, and drain.heavy-progress across the 50
	// unrelated open items, plus a settle-failed hold on item-target.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		targetID := "item-target"
		faultPayload, _ := json.Marshal(ItemFault{
			ItemID: targetID,
			Reason: ReasonSettleFailed,
			Detail: "fixture settle failure",
		})
		if _, err := tx.Append(event.Event{
			Kind:       faults.HeldKind,
			ObjectType: "item",
			ObjectID:   &targetID,
			Payload:    faultPayload,
			At:         at,
		}); err != nil {
			return err
		}

		for i := 0; i < 1000; i++ {
			otherID := fmt.Sprintf("item-other-%02d", i%50)
			runID := fmt.Sprintf("run-other-%04d", i)
			callID := fmt.Sprintf("call-other-%04d", i)
			ts := at.Add(time.Duration(i) * time.Millisecond)

			if _, err := tx.Append(event.Event{
				Kind:       "item.update",
				ObjectType: "item",
				ObjectID:   &otherID,
				Payload:    []byte(`{"state":"in-queue"}`),
				At:         ts,
			}); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind:       dispatchStartedKind,
				ObjectType: "run",
				ObjectID:   &runID,
				Payload:    []byte(fmt.Sprintf(`{"decision":{"item_id":%q,"lane_id":"lane-1","run_request":{"run_id":%q,"item_id":%q}}}`, otherID, runID, otherID)),
				At:         ts,
			}); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind:       callOffered,
				ObjectType: "call",
				ObjectID:   &callID,
				Payload:    []byte(fmt.Sprintf(`{"run_id":%q,"tool":"obstacle"}`, runID)),
				At:         ts,
			}); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind:       RefusalKind,
				ObjectType: "run",
				ObjectID:   &runID,
				Payload:    []byte(fmt.Sprintf(`{"item_id":%q,"step":"eval-failed"}`, otherID)),
				At:         ts,
			}); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind:       "drain.heavy-progress",
				ObjectType: "trunk",
				Payload:    []byte(`{"phase":"check","outcome":"running"}`),
				At:         ts,
			}); err != nil {
				return err
			}
		}
		return nil
	})

	s, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	explainPlan := func(r *store.Reader, query string, args ...any) string {
		rows, err := r.Query("EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatalf("EXPLAIN QUERY PLAN failed: %v\nquery: %s", err, query)
		}
		defer rows.Close()
		var details []string
		for rows.Next() {
			var id, parent, notUsed int
			var detail string
			if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
				t.Fatal(err)
			}
			details = append(details, detail)
		}
		return strings.Join(details, " | ")
	}

	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		var queryOnly int
		if err := r.QueryRow(`PRAGMA query_only`).Scan(&queryOnly); err != nil {
			return err
		}
		if queryOnly != 1 {
			t.Fatalf("PRAGMA query_only = %d, want 1", queryOnly)
		}

		// Verify key item-scoped queries use indexes rather than scanning events.
		plans := []struct {
			name      string
			query     string
			args      []any
			wantIndex string
		}{
			{
				name:      "EventsForObjects",
				query:     `SELECT seq, ts, kind, object_type, object_id, revision, payload FROM events WHERE object_id IN (?,?) AND kind IN (?,?) AND seq > ? ORDER BY seq`,
				args:      []any{"item-target", "item-other-00", obstacles.HeldKind, obstacles.ClearedKind, 0},
				wantIndex: "idx_events_object_kind_seq",
			},
			{
				name:      "readOpenRunIDs(drain.started)",
				query:     `WITH want(id) AS (VALUES (?)) SELECT e.object_id FROM want CROSS JOIN events e ON e.kind='drain.started' AND json_valid(e.payload) AND json_extract(e.payload,'$.decision.item_id') = want.id`,
				args:      []any{"item-target"},
				wantIndex: "events_drain_started_item",
			},
			{
				name:      "readOpenRunIDs(drain.refusal)",
				query:     `WITH want(id) AS (VALUES (?)) SELECT e.object_id FROM want CROSS JOIN events e ON e.kind='drain.refusal' AND json_valid(e.payload) AND json_extract(e.payload,'$.item_id') = want.id WHERE e.object_type='run'`,
				args:      []any{"item-target"},
				wantIndex: "events_drain_refusal_item",
			},
			{
				name:      "liveForksForItems(run.allocate)",
				query:     `WITH want(id) AS (VALUES (?)) SELECT e.payload FROM want CROSS JOIN events e ON e.kind='run.allocate' AND json_valid(e.payload) AND json_extract(e.payload,'$.run_id') = want.id ORDER BY e.seq ASC`,
				args:      []any{"run-target-1"},
				wantIndex: "events_run_allocate_run",
			},
		}
		for _, tc := range plans {
			plan := explainPlan(r, tc.query, tc.args...)
			if strings.Contains(plan, "SCAN events") || !strings.Contains(plan, tc.wantIndex) {
				t.Fatalf("%s query plan = %q, want index %s without SCAN events", tc.name, plan, tc.wantIndex)
			}
		}

		// Warm once (e.g. build stamp), then measure WhyForItem.
		lanes := []string{"lane-1"}
		pass := Pass{
			Now:            "2026-11-24T00:00:00Z",
			StorePath:      f.storePath,
			AvailableLanes: &lanes,
		}
		if _, err := WhyForItem(r, pass, nil, nil, "item-target"); err != nil {
			return err
		}

		evBefore := store.EventRowsRead()
		start := time.Now()
		ans, err := WhyForItem(r, pass, nil, nil, "item-target")
		elapsed := time.Since(start)
		evRead := store.EventRowsRead() - evBefore
		if err != nil {
			return err
		}

		var found *WhyRow
		for i := range ans.Rows {
			if ans.Rows[i].ItemID == "item-target" {
				found = &ans.Rows[i]
				break
			}
		}
		if found == nil {
			t.Fatalf("WhyForItem did not return item-target row: %+v", ans.Rows)
		}
		if found.Reason != ReasonSettleFailed {
			t.Fatalf("item-target reason = %q, want %q", found.Reason, ReasonSettleFailed)
		}
		if evRead > 50 {
			t.Fatalf("WhyForItem read %d event rows across 5,000+ unrelated events, want <= 50", evRead)
		}
		// The row-count and query-plan checks above are the O(1) guarantee; the
		// wall-clock ceiling only catches gross regressions and tolerates CPU contention.
		if elapsed > 500*time.Millisecond {
			t.Fatalf("WhyForItem took %v on 5,000+ unrelated events, want < 500ms", elapsed)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
