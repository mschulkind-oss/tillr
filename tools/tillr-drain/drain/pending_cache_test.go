package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func seedPendingHistoryFixture(tb testing.TB, path string, items int) {
	tb.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, path, true)
	if err != nil {
		tb.Fatal(err)
	}
	defer s.Close()
	now := time.Now().UTC()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		for i := range items {
			itemID := fmt.Sprintf("item-hist-%04d", i)
			runID := fmt.Sprintf("run-hist-%04d-a1", i)
			work := pendingWork{
				Decision: Decision{
					ItemID: itemID,
					LaneID: fmt.Sprintf("lane-%d", (i%10)+1),
					RunRequest: &run.Request{
						RunID:  runID,
						ItemID: itemID,
						LaneID: fmt.Sprintf("lane-%d", (i%10)+1),
					},
				},
				BaseSHA: "0123456789abcdef0123456789abcdef01234567",
			}
			if err := appendEffect(tx, dispatchStartedKind, runID, work, now); err != nil {
				return err
			}
			cand := Candidate{
				RunID:   runID,
				ItemID:  itemID,
				LaneID:  work.Decision.LaneID,
				HeadSHA: "fedcba9876543210fedcba9876543210fedcba98",
			}
			if err := appendEffect(tx, candidateReadyKind, runID, cand, now); err != nil {
				return err
			}
			if err := appendEffect(tx, candidateGatedKind, runID, cand, now); err != nil {
				return err
			}
			if i < items-1 {
				if err := appendEffect(tx, examinationDoneKind, runID, map[string]bool{"done": true}, now); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		tb.Fatal(err)
	}
}

func TestPendingHistoryCacheSkipsFoldForUnchangedProjectionEvents(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "board.sqlite3")
	seedPendingHistoryFixture(t, path, 8)

	ro, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		_, err := readPendingHistoryState(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var foldChecks atomic.Int64
	internalplanner.PendingDeltaFoldHook = func() { foldChecks.Add(1) }
	t.Cleanup(func() { internalplanner.PendingDeltaFoldHook = nil })

	rw, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	for i := range 8 {
		if err := rw.WriteTx(ctx, func(tx *store.Tx) error {
			id := fmt.Sprintf("session-%d", i)
			_, err := tx.Append(event.Event{
				Kind: LoopPassKind, ObjectType: "session", ObjectID: &id,
				Payload: []byte(`{}`), At: time.Now().UTC(),
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := ro.ReadTx(ctx, func(r *store.Reader) error {
			_, err := readPendingHistoryState(r)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if got := foldChecks.Load(); got != 0 {
		t.Fatalf("unrelated idle events triggered %d pending-history fold checks, want 0", got)
	}
}

func TestPendingHistoryCacheSkipsUnchangedHistoryAndExtendsIncrementally(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "board.sqlite3")
	const itemCount = 200
	seedPendingHistoryFixture(t, path, itemCount)
	lastRunID := fmt.Sprintf("run-hist-%04d-a1", itemCount-1)
	lastItemID := fmt.Sprintf("item-hist-%04d", itemCount-1)

	ro, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	eventsFolded := &pendingHistoryCacheFor(path).EventsFolded

	// 1. Cold read folds the seeded pending-history events once.
	before := eventsFolded.Load()
	var snap1 *pendingHistoryState
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		snap1, err = readPendingHistoryState(r)
		if err != nil {
			return err
		}
		// Second call inside the same ReadTx reuses ReadOnce.
		snap1b, err := readPendingHistoryState(r)
		if err != nil {
			return err
		}
		if snap1b != snap1 {
			t.Fatalf("second call in same ReadTx returned different pointer")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	coldFolded := eventsFolded.Load() - before
	if want := int64(itemCount*4 - 1); coldFolded != want {
		t.Fatalf("cold fold processed %d events, want %d", coldFolded, want)
	}
	if snap1.ByRun[lastRunID].Done {
		t.Fatalf("expected %s to be pending before completion", lastRunID)
	}

	// 2. Subsequent ReadTxs with unchanged history fold zero events.
	before = eventsFolded.Load()
	for range 10 {
		if err := ro.ReadTx(ctx, func(r *store.Reader) error {
			got, err := readPendingHistoryState(r)
			if err != nil {
				return err
			}
			if got != snap1 {
				t.Fatalf("unchanged ReadTx rebuilt cached state")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if folded := eventsFolded.Load() - before; folded != 0 {
		t.Fatalf("10 unchanged ReadTxs folded %d events, want 0", folded)
	}

	// 3. A non-pending event advances EventHeadSeq without rebuilding state.
	rw, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	if err := rw.WriteTx(ctx, func(tx *store.Tx) error {
		obj := lastRunID
		_, err := tx.Append(event.Event{
			At:         time.Now().UTC(),
			Kind:       "run.progress",
			ObjectType: "run",
			ObjectID:   &obj,
			Payload:    json.RawMessage(`{"phase":"running"}`),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	before = eventsFolded.Load()
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		got, err := readPendingHistoryState(r)
		if err != nil {
			return err
		}
		if got != snap1 {
			t.Fatalf("non-pending event rebuilt cached state")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if folded := eventsFolded.Load() - before; folded != 0 {
		t.Fatalf("read after non-pending event folded %d events, want 0", folded)
	}

	// 4. An uncommitted WriteTx that rolls back must see its own event without
	//    polluting the committed cache.
	rollbackErr := fmt.Errorf("rollback")
	if err := rw.WriteTx(ctx, func(tx *store.Tx) error {
		if err := appendEffect(tx, examinationDoneKind, lastRunID, map[string]bool{"done": true}, time.Now().UTC()); err != nil {
			return err
		}
		got, err := readPendingHistoryState(tx.Reader())
		if err != nil {
			return err
		}
		if !got.ByRun[lastRunID].Done {
			t.Fatalf("WriteTx reader did not observe its own uncommitted event")
		}
		return rollbackErr
	}); err != rollbackErr {
		t.Fatalf("WriteTx err = %v, want rollbackErr", err)
	}
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		got, err := readPendingHistoryState(r)
		if err != nil {
			return err
		}
		if got.ByRun[lastRunID].Done {
			t.Fatalf("rolled-back event leaked into committed cache")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 5. Committing one new pending-history event folds only that 1 event via COW,
	//    leaving snap1 completely untouched for any concurrent reader.
	if err := rw.WriteTx(ctx, func(tx *store.Tx) error {
		return appendEffect(tx, examinationDoneKind, lastRunID, map[string]bool{"done": true}, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	before = eventsFolded.Load()
	var snap2 *pendingHistoryState
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		snap2, err = readPendingHistoryState(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if folded := eventsFolded.Load() - before; folded != 1 {
		t.Fatalf("incremental update folded %d events, want 1", folded)
	}
	if !snap2.ByRun[lastRunID].Done || !snap2.Works[lastItemID].Done {
		t.Fatalf("incremental update did not mark %s done", lastRunID)
	}
	if snap1.ByRun[lastRunID].Done || snap1.Works[lastItemID].Done {
		t.Fatalf("incremental update mutated prior immutable snapshot")
	}

	// 6. Concurrent readers during incremental updates must remain race-free.
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for range 10 {
				_ = ro.ReadTx(ctx, func(r *store.Reader) error {
					st, err := readPendingHistoryState(r)
					if err != nil {
						return err
					}
					_ = len(st.Works)
					_ = st.ByRun[lastRunID].Done
					return nil
				})
			}
		}(g)
	}
	for i := range 5 {
		if err := rw.WriteTx(ctx, func(tx *store.Tx) error {
			runID := fmt.Sprintf("run-conc-%d", i)
			itemID := fmt.Sprintf("item-conc-%d", i)
			work := pendingWork{
				Decision: Decision{
					ItemID:     itemID,
					LaneID:     "lane-1",
					RunRequest: &run.Request{RunID: runID, ItemID: itemID, LaneID: "lane-1"},
				},
			}
			return appendEffect(tx, dispatchStartedKind, runID, work, time.Now().UTC())
		}); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()

	// 7. Replacing the database file at the same path invalidates the cache.
	ro.Close()
	rw.Close()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(path + suffix)
	}
	seedPendingHistoryFixture(t, path, 3)
	ro2, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro2.Close()
	if err := ro2.ReadTx(ctx, func(r *store.Reader) error {
		got, err := readPendingHistoryState(r)
		if err != nil {
			return err
		}
		if len(got.Works) != 3 {
			t.Fatalf("replaced store had %d works, want 3", len(got.Works))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkReadPendingHistoryState(b *testing.B) {
	ctx := context.Background()
	path := filepath.Join(b.TempDir(), "bench.sqlite3")
	seedPendingHistoryFixture(b, path, 1000)

	ro, err := store.OpenRead(ctx, path)
	if err != nil {
		b.Fatal(err)
	}
	defer ro.Close()

	// Warm the cache once before benchmarking steady-state reads.
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		_, err := readPendingHistoryState(r)
		return err
	}); err != nil {
		b.Fatal(err)
	}

	b.Run("uncached_full_fold", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := ro.ReadTx(ctx, func(r *store.Reader) error {
				return foldPendingHistory(r, 0, newPendingHistoryState(), nil)
			}); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("cached_steady_readtx", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := ro.ReadTx(ctx, func(r *store.Reader) error {
				_, err := readPendingHistoryState(r)
				return err
			}); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestPendingHistoryCompactsDoneWorksAndRehydratesOnReopen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "compact.sqlite3")
	rw, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()

	largePrompt := strings.Repeat("Build the requested change carefully and verify every criterion. ", 40)
	largeReport := strings.Repeat("Previous report detail line.\n", 200)
	largeRefusal := strings.Repeat("Refusal failure output line.\n", 200)
	wf := &flowgraph.Workflow{
		Name:    "test-wf",
		Version: 1,
		Stages: []flowgraph.WorkflowStage{
			{ID: "work", Kind: "agent", Seat: "build", Access: "write", Prompt: largePrompt},
		},
	}
	now := time.Now().UTC()
	runID := "run-compact-done-a1"
	itemID := "item-compact-done"

	if err := rw.WriteTx(ctx, func(tx *store.Tx) error {
		work := pendingWork{
			Decision: Decision{
				ItemID:         itemID,
				LaneID:         "lane-1",
				Attempt:        1,
				Workflow:       wf,
				PreviousReport: largeReport,
				Returned:       &ReturnedEnding{RunID: "run-prev", Cause: "gate-failed", Detail: largeRefusal},
				Inputs:         &runhistory.RunInputs{ItemBlock: "h1", AllowedPaths: "h2"},
				RunRequest: &run.Request{
					RunID:        runID,
					ItemID:       itemID,
					LaneID:       "lane-1",
					Backend:      "pi",
					ResumePrompt: strings.Repeat("resume ", 100),
				},
			},
			BaseSHA: "0123456789abcdef0123456789abcdef01234567",
		}
		compact, err := internalplanner.CompactEventPayloadForStore(tx, &work)
		if err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, runID, compact, now); err != nil {
			return err
		}
		cand := Candidate{
			RunID:         runID,
			ItemID:        itemID,
			LaneID:        "lane-1",
			HeadSHA:       "fedcba9876543210fedcba9876543210fedcba98",
			RefusalDetail: largeRefusal,
		}
		if err := appendEffect(tx, candidateReadyKind, runID, cand, now.Add(time.Second)); err != nil {
			return err
		}
		resumePayload, err := json.Marshal(map[string]any{
			"run_id":     runID,
			"item_id":    itemID,
			"lane_id":    "lane-1",
			"backend":    "pi",
			"session_id": "sess-1234567890",
			"resumed_at": now.Add(2 * time.Second).Format(time.RFC3339),
			"padding":    strings.Repeat("z", 4096),
		})
		if err != nil {
			return err
		}
		if _, err := tx.Append(event.Event{
			Kind:       run.ResumeKind,
			ObjectType: "run",
			ObjectID:   &runID,
			Payload:    resumePayload,
			At:         now.Add(2 * time.Second),
		}); err != nil {
			return err
		}
		return appendEffect(tx, examinationDoneKind, runID, map[string]bool{"done": true}, now.Add(3*time.Second))
	}); err != nil {
		t.Fatal(err)
	}

	ro, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	// 1. Cold fold on a Done work compacts heavy fields and does NOT hydrate its workflow prompt.
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		st, err := readPendingHistoryState(r)
		if err != nil {
			return err
		}
		w := st.Works[itemID]
		if w == nil || !w.Done {
			t.Fatalf("expected Done work for %s, got %+v", itemID, w)
		}
		if w.Decision.PreviousReport != "" || w.Decision.Returned != nil || w.Decision.Inputs != nil {
			t.Fatalf("Done work retained heavy decision fields: prevReport=%d returned=%v inputs=%v",
				len(w.Decision.PreviousReport), w.Decision.Returned != nil, w.Decision.Inputs != nil)
		}
		if w.Decision.RunRequest == nil || w.Decision.RunRequest.ResumePrompt != "" {
			t.Fatalf("Done work retained ResumePrompt")
		}
		if w.Candidate == nil || w.Candidate.RefusalDetail != "" {
			t.Fatalf("Done work retained Candidate.RefusalDetail")
		}
		if w.Decision.Workflow == nil || len(w.Decision.Workflow.Stages) != 1 {
			t.Fatalf("Done work lost workflow structure")
		}
		if stg := w.Decision.Workflow.Stages[0]; stg.Prompt != "" || stg.PromptSHA256 == "" {
			t.Fatalf("Done work hydrated prompt instead of keeping SHA256 ref: len(Prompt)=%d sha=%q", len(stg.Prompt), stg.PromptSHA256)
		}
		if len(st.Segments) != 1 {
			t.Fatalf("Segments count = %d, want 1", len(st.Segments))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Reopening via CandidateRegateKind losslessly re-hydrates workflow prompts.
	if err := rw.WriteTx(ctx, func(tx *store.Tx) error {
		return appendEffect(tx, storelog.CandidateRegateKind, runID, map[string]string{"reason": "regate"}, now.Add(4*time.Second))
	}); err != nil {
		t.Fatal(err)
	}
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		st, err := readPendingHistoryState(r)
		if err != nil {
			return err
		}
		w := st.Works[itemID]
		if w == nil || w.Done {
			t.Fatalf("expected reopened !Done work for %s", itemID)
		}
		if got := w.Decision.Workflow.Stages[0].Prompt; got != largePrompt {
			t.Fatalf("reopened work did not re-hydrate workflow prompt: got len %d, want %d", len(got), len(largePrompt))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPendingHistoryCacheOmitsColdTerminalDoneWorksAndSharesUntouchedCOWMaps(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "prune.sqlite3")
	t.Cleanup(internalplanner.SetPendingHistoryPruneThresholds(30, 10))

	rw, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()

	now := time.Now().UTC()
	const terminalCount = 60
	const activeCount = 5
	if err := rw.WriteTx(ctx, func(tx *store.Tx) error {
		for i := range terminalCount + activeCount {
			itemID := fmt.Sprintf("item-prune-%04d", i)
			runID := fmt.Sprintf("run-prune-%04d-a1", i)
			state := "landed"
			if i >= terminalCount {
				state = "in-queue"
			}
			if _, err := tx.Exec(
				`INSERT INTO items (item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', ?)`,
				itemID, itemID, now.Unix(),
			); err != nil {
				return err
			}
			if state != "in-queue" {
				if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, itemID); err != nil {
					return err
				}
			}
			work := pendingWork{
				Decision: Decision{
					ItemID: itemID,
					LaneID: fmt.Sprintf("lane-%d", (i%5)+1),
					RunRequest: &run.Request{
						RunID:  runID,
						ItemID: itemID,
						LaneID: fmt.Sprintf("lane-%d", (i%5)+1),
					},
				},
				BaseSHA: "0123456789abcdef0123456789abcdef01234567",
			}
			if err := appendEffect(tx, dispatchStartedKind, runID, work, now); err != nil {
				return err
			}
			if i < terminalCount {
				if err := appendEffect(tx, examinationDoneKind, runID, map[string]bool{"done": true}, now); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	ro, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	var snap1 *pendingHistoryState
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		snap1, err = readPendingHistoryState(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// A cold fold never loads settled terminal work, even when warm pruning would retain it.
	if len(snap1.Works) != activeCount || len(snap1.ByRun) != activeCount {
		t.Fatalf("cold fold: len(Works)=%d len(ByRun)=%d, want %d", len(snap1.Works), len(snap1.ByRun), activeCount)
	}
	for i := terminalCount; i < terminalCount+activeCount; i++ {
		id := fmt.Sprintf("item-prune-%04d", i)
		if w := snap1.Works[id]; w == nil || w.Done {
			t.Fatalf("active open item %s missing or marked Done after prune", id)
		}
	}

	// A gate.verdict delta on a run with no GateStall must share Works/ByRun/Segments/Discarded maps read-only.
	activeRunID := fmt.Sprintf("run-prune-%04d-a1", terminalCount)
	if err := rw.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind:       storelog.GateVerdictKind,
			ObjectType: "run",
			ObjectID:   &activeRunID,
			Payload:    []byte(`{"result":"pass"}`),
			At:         now.Add(time.Second),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var snap2 *pendingHistoryState
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		snap2, err = readPendingHistoryState(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !snap2.Judged[activeRunID] || snap1.Judged[activeRunID] {
		t.Fatalf("COW delta did not isolate Judged: snap1=%v snap2=%v", snap1.Judged[activeRunID], snap2.Judged[activeRunID])
	}
	if reflect.ValueOf(snap1.Works).Pointer() != reflect.ValueOf(snap2.Works).Pointer() {
		t.Fatalf("gate.verdict delta unnecessarily cloned Works map")
	}
	if reflect.ValueOf(snap1.ByRun).Pointer() != reflect.ValueOf(snap2.ByRun).Pointer() {
		t.Fatalf("gate.verdict delta unnecessarily cloned ByRun map")
	}
	if reflect.ValueOf(snap1.Segments).Pointer() != reflect.ValueOf(snap2.Segments).Pointer() {
		t.Fatalf("gate.verdict delta unnecessarily cloned Segments map")
	}
}
