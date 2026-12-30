package planner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func seedPlanEventHistoryStore(t testing.TB, finishedCount int) (string, *policyPkg.Policy, string, time.Time) {
	t.Helper()
	for _, k := range []string{AuxiliaryAttemptKind, "land.landing", judgeRequestKind, "drain.refusal", item.AddKind} {
		_ = event.Register(k, "tillr-drain")
	}
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, fmt.Sprintf("plan-history-%d.db", finishedCount))
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	adapterPath := filepath.Join(root, "bin", "pi")
	if err := os.MkdirAll(filepath.Dir(adapterPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adapterPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	docPath := filepath.Join(root, "docs", "design", "perf.md")
	if err := os.MkdirAll(filepath.Dir(docPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(docPath, []byte("# Perf Design\n\nNo open questions.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	baseAt := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, lane := range []string{"lane-1", "lane-2"} {
			if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state) VALUES (?, 'free')`, lane); err != nil {
				return err
			}
		}
		for i := 0; i < finishedCount; i++ {
			itemID := fmt.Sprintf("item-done-%04d", i)
			runID := fmt.Sprintf("run-%s-a1", itemID)
			judgeRunID := "judge-" + runID
			at := baseAt.Add(time.Duration(i) * time.Minute)
			if _, err := tx.Exec(
				`INSERT INTO items(item_id, title, state, seat, rank, design_doc, updated_at) VALUES (?, ?, 'in-queue', 'build', ?, 'docs/design/perf.md', ?)`,
				itemID, "Done "+itemID, fmt.Sprintf("a-%05d", i), at.UnixMilli(),
			); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, itemID); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO runs(run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at) VALUES (?, ?, 'lane-1', 'pi', 'exited', 0, ?, ?)`,
				runID, itemID, at.UnixMilli(), at.Add(30*time.Second).UnixMilli(),
			); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after) VALUES (?, ?, ?, ?, 'landed', 'aaa', 'bbb', 'ccc', 'ddd')`,
				"land-"+runID, itemID, runID, "verdict-"+runID,
			); err != nil {
				return err
			}
			finPayload, _ := json.Marshal(run.Record{
				RunID: runID, ItemID: itemID, LaneID: "lane-1", Backend: "pi", State: run.StateExited,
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
				Kind: BreakerTriageKind, ObjectType: "item", ObjectID: &itemID, At: at.Add(31 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"run_id":%q,"attempt":1,"disposition":"retry_with_brief","diagnosis":"old"}`, runID)),
			}); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind: BreakerTriageInvalidKind, ObjectType: "item", ObjectID: &itemID, At: at.Add(32 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"run_id":%q,"environment":{"digest":"old"}}`, runID)),
			}); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind: AuxiliaryAttemptKind, ObjectType: "item", ObjectID: &itemID, At: at.Add(33 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"family":"split-call","fingerprint":"fp","outcome":"ok","run_id":%q}`, runID)),
			}); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind: "land.landing", ObjectType: "item", ObjectID: &itemID, At: at.Add(34 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"item_id":%q,"run_id":%q,"result":"landed"}`, itemID, runID)),
			}); err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind: judgeRequestKind, ObjectType: "run", ObjectID: &judgeRunID, At: at.Add(35 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"item_id":%q,"writer_run_id":%q}`, itemID, runID)),
			}); err != nil {
				return err
			}
			refusalRunID := "ref-" + runID
			if _, err := tx.Append(event.Event{
				Kind: "drain.refusal", ObjectType: "run", ObjectID: &refusalRunID, At: at.Add(36 * time.Second),
				Payload: []byte(fmt.Sprintf(`{"writer_run_id":%q,"step":"gate"}`, runID)),
			}); err != nil {
				return err
			}
		}

		openAt := baseAt.Add(24 * time.Hour)
		for _, id := range []string{"open-ready-1", "open-ready-2"} {
			if _, err := tx.Exec(
				`INSERT INTO items(item_id, title, state, seat, rank, design_doc, updated_at) VALUES (?, ?, 'in-queue', 'build', 'z-001', 'docs/design/perf.md', ?)`,
				id, id, openAt.UnixMilli(),
			); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES (?, 'c1', 'passes tests', 'open')`, id); err != nil {
				return err
			}
			itemID := id
			if _, err := tx.Append(event.Event{
				Kind: item.AddKind, ObjectType: "item", ObjectID: &itemID, At: openAt,
				Payload: []byte(fmt.Sprintf(`{"item_id":%q,"state":"in-queue"}`, itemID)),
			}); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`ANALYZE`)
		return err
	}); err != nil {
		t.Fatalf("seed plan history store: %v", err)
	}

	policy := &policyPkg.Policy{
		Root:     root,
		Backends: map[string]policyPkg.Backend{"pi": {Adapter: "bin/pi"}},
		Seats:    map[string]string{"build": "pi", "design": "pi", "plan": "pi"},
	}
	return path, policy, root, baseAt.Add(25 * time.Hour)
}

func measurePlanOnStore(t *testing.T, path string, policy *policyPkg.Policy, root string, now time.Time) (int, int64, int64, int64, time.Duration) {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatalf("open read: %v", err)
	}
	defer s.Close()

	lanes := []string{"lane-1", "lane-2"}
	var questions docintake.QuestionSource = staticPerfQuestions{}
	qBefore := store.SQLQueriesIssued()
	rBefore := store.SQLRowsRead()
	evBefore := store.EventRowsRead()
	start := time.Now()
	var envCount int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		envs, err := Plan(r, Pass{
			Now:            now.Format(time.RFC3339),
			Root:           root,
			AvailableLanes: &lanes,
		}, policy, questions)
		envCount = len(envs)
		return err
	}); err != nil {
		t.Fatalf("Plan: %v", err)
	}
	elapsed := time.Since(start)
	return envCount, store.SQLQueriesIssued() - qBefore, store.SQLRowsRead() - rBefore, store.EventRowsRead() - evBefore, elapsed
}

func TestPlanDoesNotScaleWithEventHistory(t *testing.T) {
	smallPath, smallPolicy, smallRoot, now := seedPlanEventHistoryStore(t, 5)
	largePath, largePolicy, largeRoot, _ := seedPlanEventHistoryStore(t, 100)

	smallN, smallQ, smallRows, smallEv, smallDur := measurePlanOnStore(t, smallPath, smallPolicy, smallRoot, now)
	largeN, largeQ, largeRows, largeEv, largeDur := measurePlanOnStore(t, largePath, largePolicy, largeRoot, now)

	t.Logf("plan small(5 finished): decisions=%d elapsed=%s queries=%d sqlRows=%d eventRows=%d", smallN, smallDur, smallQ, smallRows, smallEv)
	t.Logf("plan large(100 finished): decisions=%d elapsed=%s queries=%d sqlRows=%d eventRows=%d", largeN, largeDur, largeQ, largeRows, largeEv)

	if smallN != largeN || smallN == 0 {
		t.Fatalf("decisions mismatch: small=%d large=%d", smallN, largeN)
	}
	if largeQ > smallQ {
		t.Errorf("SQLQueriesIssued grew with finished event history: small=%d large=%d", smallQ, largeQ)
	}
	if largeRows > smallRows {
		t.Errorf("SQLRowsRead grew with finished event history: small=%d large=%d", smallRows, largeRows)
	}
	if largeEv > smallEv {
		t.Errorf("EventRowsRead grew with finished event history: small=%d large=%d", smallEv, largeEv)
	}
}

func TestPlanBoundedSubsecondOnLargeEventHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("large-history scaling test skipped in -short")
	}
	largePath, policy, root, now := seedPlanEventHistoryStore(t, 1000)
	n, q, rows, ev, elapsed := measurePlanOnStore(t, largePath, policy, root, now)
	t.Logf("plan large(1000 finished, ~7k events): decisions=%d elapsed=%s queries=%d sqlRows=%d eventRows=%d", n, elapsed, q, rows, ev)
	if n == 0 {
		t.Fatalf("expected non-zero plan decisions")
	}
	if elapsed > time.Second {
		t.Errorf("Plan took %s on 1000 finished items, want < 1s", elapsed)
	}
}
