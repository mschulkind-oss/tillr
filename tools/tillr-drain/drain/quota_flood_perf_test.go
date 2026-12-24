package drain

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestMeasureExaminationEventFloodPlanRead(t *testing.T) {
	ctx := context.Background()
	f, _ := passFixture(t, "item-open-1")
	s, err := store.Open(ctx, f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)

	const numClaims = 21770
	const numReleases = 21773
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		// Add 2000 historical closed items + runs so openItemIDs/openRunIDs has >4000 IDs
		// (10+ batches of 400 in EventsForObjects).
		for i := 0; i < 2000; i++ {
			itemID := fmt.Sprintf("item-closed-%04d", i)
			runID := fmt.Sprintf("run-closed-%04d", i)
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, event_seq) VALUES(?, ?, 'in-queue', ?, 1)`,
				itemID, itemID, at.UnixMilli()); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, itemID); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES(?, ?, ?, 'pi', 'exited', ?, ?)`,
				runID, itemID, itemID, at.UnixMilli(), at.UnixMilli()); err != nil {
				return err
			}
		}
		runID := "run-item-open-1-1"
		if err := appendEffect(tx, dispatchStartedKind, runID, pendingWork{
			Decision: Decision{
				ItemID: "item-open-1",
				LaneID: "item-open-1",
				RunRequest: &run.Request{
					RunID:   runID,
					ItemID:  "item-open-1",
					Backend: "claude",
				},
			},
			BaseSHA: "abc",
		}, at); err != nil {
			return err
		}
		for i := 0; i < numClaims; i++ {
			if err := appendEffect(tx, examinationClaimedKind, runID, LoopOwner{PID: 1234}, at.Add(time.Duration(i)*time.Millisecond)); err != nil {
				return err
			}
			if err := appendEffect(tx, examinationReleasedKind, runID, struct{}{}, at.Add(time.Duration(i)*time.Millisecond)); err != nil {
				return err
			}
		}
		for i := numClaims; i < numReleases; i++ {
			if err := appendEffect(tx, examinationReleasedKind, runID, struct{}{}, at.Add(time.Duration(i)*time.Millisecond)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	sr, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer sr.Close()

	var itemIDs = []string{"item-open-1"}
	var runIDs = []string{"run-item-open-1-1"}
	if err := sr.ReadTx(ctx, func(r *store.Reader) error {
		t0 := time.Now()
		evs, err := r.EventsForObjects(0, append(append([]string(nil), itemIDs...), runIDs...), pendingHistoryKinds...)
		if err != nil {
			return err
		}
		t.Logf("EventsForObjects(0, 2 ids, %d kinds) -> %d events in %v", len(pendingHistoryKinds), len(evs), time.Since(t0))

		t1 := time.Now()
		_, _, err = readPendingHistoryForItems(r, itemIDs, runIDs)
		if err != nil {
			return err
		}
		t.Logf("readPendingHistoryForItems -> %v", time.Since(t1))

		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		t2 := time.Now()
		_, err = planDefinition(r, Pass{Now: at.Add(time.Hour).Format(time.RFC3339)}, nil, nil, declared.Parsed)
		if err != nil {
			return err
		}
		t.Logf("planDefinition -> %v", time.Since(t2))

		t3 := time.Now()
		_, _, err = readPendingHistory(r)
		if err != nil {
			return err
		}
		t.Logf("readPendingHistory (cold) -> %v", time.Since(t3))

		t4 := time.Now()
		_, _, err = readPendingHistory(r)
		if err != nil {
			return err
		}
		t.Logf("readPendingHistory (warm ReadOnce) -> %v", time.Since(t4))

		beforeFolds := pendingHistoryCacheFor(f.storePath).Folds.Load()
		t5 := time.Now()
		_, err = planDefinition(r, Pass{Now: at.Add(time.Hour).Format(time.RFC3339)}, nil, nil, declared.Parsed)
		if err != nil {
			return err
		}
		warmPlan := time.Since(t5)
		t.Logf("planDefinition (warm cache) -> %v", warmPlan)
		if gotFolds := pendingHistoryCacheFor(f.storePath).Folds.Load() - beforeFolds; gotFolds != 0 {
			t.Errorf("warm planDefinition triggered %d pending-history folds, want 0", gotFolds)
		}

		rows, err := r.Query(fmt.Sprintf(`EXPLAIN QUERY PLAN SELECT seq, ts, kind, object_type, object_id, revision, payload FROM events WHERE object_id IN (?, ?) AND seq > ? AND +kind IN ('a','b') ORDER BY seq`), "item-open-1", "run-item-open-1-1", 0)
		if err != nil {
			return err
		}
		defer rows.Close()
		var eqp []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			_ = rows.Scan(&id, &parent, &notused, &detail)
			eqp = append(eqp, detail)
			t.Logf("EQP: %d %d %d %s", id, parent, notused, detail)
		}
		if !strings.Contains(strings.Join(eqp, "; "), "USING INDEX events_by_object") {
			t.Errorf("EventsForObjects query plan did not use events_by_object: %v", eqp)
		}
		_ = event.Event{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestClosedQuotaWindowDoesNotFloodExaminationEvents(t *testing.T) {
	ctx := context.Background()
	f, l, _, c := prepareJudgeCandidate(t, "pass")
	wf := &Workflow{
		Name:    "review-only",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "build", Kind: "agent", Seat: "work", Access: "write"},
		},
	}
	d := Decision{
		ItemID:           c.ItemID,
		LaneID:           c.LaneID,
		RunRequest:       c.Request,
		Action:           ActionDispatch,
		Reason:           ReasonReady,
		Attempt:          1,
		From:             "queued",
		To:               "running",
		Workflow:         wf,
		SelectedWorkflow: "review-only@v1",
		Seat:             "work",
	}
	identifyDecision(&d)
	// Simulate a candidate whose initial judge run hit a quota refusal
	// (Judge != nil, Raw empty, terminal record with quota report) while
	// reviewer's quota window is closed.
	jRunID := judgeRunID(c.RunID)
	quotaReport := filepath.Join(f.root, "judge-quota.report")
	writeForkFile(t, quotaReport, fmt.Sprintf("# run report\nrate limit kind: weekly\nfraction: 1\nstatus: rejected\nreset: %d\n---\n", l.cfg.Now().Add(time.Hour).Unix()))
	c.Judge = &JudgeReceipt{
		Request: *l.cfg.Policy.Request(c.ItemID, c.LaneID, jRunID, "reviewer"),
		Options: item.JudgeOptions{ItemID: c.ItemID, Head: c.HeadSHA},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, run.Record{
			RunID:        jRunID,
			ItemID:       c.ItemID,
			LaneID:       c.LaneID,
			Backend:      "reviewer",
			State:        run.StateExited,
			ExitCode:     code(1),
			StartedAt:    l.cfg.Now().Format(time.RFC3339),
			FinishedAt:   l.cfg.Now().Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: quotaReport}},
		}); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, c.RunID, &pendingWork{Decision: d, BaseSHA: c.BaseSHA}, l.cfg.Now()); err != nil {
			return err
		}
		if err := appendEffect(tx, candidateReadyKind, c.RunID, c, l.cfg.Now()); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO backend_windows(backend,kind,fraction,status,reset_at,run_id) VALUES('reviewer','quota',1,'rejected',?,'refused')`,
			l.cfg.Now().Add(time.Hour).UnixMilli())
		return err
	})

	result := &LoopResult{}
	for i := 0; i < 6; i++ {
		graphPass(t, l, result)
	}

	// Gate coordinator must also skip and refuse to claim while the review window is closed.
	gateables, err := l.findGateableCandidates(ctx)
	if err != nil {
		t.Fatalf("findGateableCandidates: %v", err)
	}
	if len(gateables) != 0 {
		t.Fatalf("findGateableCandidates = %+v, want empty while window closed", gateables)
	}
	claim, err := l.claimCandidateGate(ctx, c.ItemID, c.RunID, l.cfg.Now().UTC())
	if err != nil {
		t.Fatalf("claimCandidateGate: %v", err)
	}
	if claim.claimed {
		t.Fatal("claimCandidateGate claimed candidate while review window closed")
	}

	var claimed, released, holdRows int
	fixtureRead(t, f, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, examinationClaimedKind).Scan(&claimed); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, examinationReleasedKind).Scan(&released); err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM dispatches WHERE item_id = ? AND action = ? AND reason = ?`,
			c.ItemID, ActionHold, ReasonBackendWindow).Scan(&holdRows)
	})
	t.Logf("after 6 ticks: claimed=%d released=%d holdRows=%d", claimed, released, holdRows)
	if claimed > 1 || released > 1 {
		t.Fatalf("examination events grew with ticks: claimed=%d released=%d", claimed, released)
	}
	if holdRows != 1 {
		var rows []string
		fixtureRead(t, f, func(r *store.Reader) error {
			q, _ := r.Query(`SELECT item_id, action, reason FROM dispatches`)
			if q != nil {
				for q.Next() {
					var id, a, re string
					_ = q.Scan(&id, &a, &re)
					rows = append(rows, id+":"+a+":"+re)
				}
				q.Close()
			}
			return nil
		})
		t.Fatalf("dispatches hold/backend-window rows = %d, want 1; plan=%+v dispatches=%v", holdRows, planFor(t, l, c.ItemID), rows)
	}

	// Once the quota window resets, the wait ends and the audit trail records the transition.
	at := l.cfg.Now()
	l.cfg.Now = func() time.Time { return at.Add(2 * time.Hour) }
	for i := 0; i < 4 && result.Landed == 0; i++ {
		graphPass(t, l, result)
	}
	if result.Landed != 1 {
		t.Fatalf("expected item to land after quota reset, got result=%+v", result)
	}
	var judgeRows int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM dispatches WHERE item_id = ? AND action = ?`,
			c.ItemID, ActionJudge).Scan(&judgeRows)
	})
	if judgeRows < 1 {
		t.Fatalf("dispatches judge rows after wait ended = %d, want >= 1", judgeRows)
	}
}
