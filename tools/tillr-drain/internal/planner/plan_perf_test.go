package planner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/requestmeta"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestReadItemsByIDsMatchesFullReadAndScopesRows(t *testing.T) {
	st, _, _, _ := setupPerfStore(t, 500, 0, 0)
	ctx := context.Background()
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		def, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		all, err := readItems(r)
		if err != nil {
			return err
		}
		var expected ItemRow
		for _, row := range all {
			if row.ItemID == "item-queued-0250" {
				expected = row
				break
			}
		}
		got, err := readItemsByIDs(r, def.Parsed, "item-queued-0250", "missing", "")
		if err != nil {
			return err
		}
		if len(got) != 1 || !reflect.DeepEqual(got[0], expected) {
			t.Errorf("scoped read differs from full read: got %#v, want %#v", got, expected)
		}
		empty, err := readItemsByIDs(r, def.Parsed, "", "")
		if err != nil {
			return err
		}
		if len(empty) != 0 {
			t.Errorf("empty IDs returned %d rows", len(empty))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func setupPerfStore(tb testing.TB, queuedCount, blockedCount, landedCount int) (*store.Store, *policyPkg.Policy, string, time.Time) {
	tb.Helper()
	ctx := context.Background()
	root := tb.TempDir()
	storePath := filepath.Join(root, "tillr.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = st.Close() })

	adapterPath := filepath.Join(root, "bin", "pi")
	if err := os.MkdirAll(filepath.Dir(adapterPath), 0o755); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(adapterPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		tb.Fatal(err)
	}
	docPath := filepath.Join(root, "docs", "design", "perf.md")
	if err := os.MkdirAll(filepath.Dir(docPath), 0o755); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(docPath, []byte("# Perf Design\n\nNo open questions.\n"), 0o644); err != nil {
		tb.Fatal(err)
	}

	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		for _, lane := range []string{"lane-1", "lane-2", "lane-3", "lane-4"} {
			if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state) VALUES (?, 'free')`, lane); err != nil {
				return err
			}
		}
		for i := 0; i < landedCount; i++ {
			id := fmt.Sprintf("item-landed-%04d", i)
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, design_doc, updated_at) VALUES (?, ?, 'in-queue', 'build', ?, 'docs/design/perf.md', 1)`,
				id, id, fmt.Sprintf("a-%05d", i)); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, id); err != nil {
				return err
			}
			runID := fmt.Sprintf("run-%s-1", id)
			if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES (?, ?, 'lane-1', 'pi', 'landed', 1, 2)`,
				runID, id); err != nil {
				return err
			}
		}
		for i := 0; i < queuedCount; i++ {
			id := fmt.Sprintf("item-queued-%04d", i)
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, design_doc, updated_at) VALUES (?, ?, 'in-queue', 'build', ?, 'docs/design/perf.md', 1)`,
				id, id, fmt.Sprintf("r-%05d", i)); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO item_criteria (item_id, criterion_id, text, state) VALUES (?, 'c1', 'passes tests', 'open')`, id); err != nil {
				return err
			}
			if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", id, map[string]any{"item_id": id, "state": "in-queue"}, now); err != nil {
				return err
			}
			if i%2 == 0 {
				runID := fmt.Sprintf("run-%s-1", id)
				if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES (?, ?, 'lane-1', 'pi', 'failed', 1, 2)`,
					runID, id); err != nil {
					return err
				}
			}
		}
		for i := 0; i < blockedCount; i++ {
			id := fmt.Sprintf("item-blocked-%04d", i)
			waitJSON := `{"waiter":"owner","reason":"waiting on owner review"}`
			if i%3 == 0 && i < queuedCount {
				waitJSON = fmt.Sprintf(`{"waiter":"item:item-queued-%04d","reason":"depends on queued item"}`, i%queuedCount)
			}
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, design_doc, updated_at) VALUES (?, ?, 'in-queue', 'build', ?, 'docs/design/perf.md', 1)`,
				id, id, fmt.Sprintf("z-%05d", i)); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET state = 'blocked', waiting_on = ? WHERE item_id = ?`, waitJSON, id); err != nil {
				return err
			}
			if i < queuedCount {
				blocker := fmt.Sprintf("item-queued-%04d", i%queuedCount)
				if _, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES (?, ?, 'blocked_by')`, id, blocker); err != nil {
					return err
				}
			}
			if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", id, map[string]any{"item_id": id, "state": "blocked"}, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		tb.Fatal(err)
	}

	pol := &policyPkg.Policy{
		Root:     root,
		Backends: map[string]policyPkg.Backend{"pi": {Adapter: "bin/pi"}},
		Seats:    map[string]string{"build": "pi", "design": "pi", "plan": "pi"},
	}
	return st, pol, root, now
}

type staticPerfQuestions struct{}

func (staticPerfQuestions) Document(path string) (docintake.DocumentQuestions, error) {
	return docintake.DocumentQuestions{Present: true}, nil
}

func (staticPerfQuestions) DocumentPresence(path string) (docintake.DocumentQuestions, error) {
	return docintake.DocumentQuestions{Present: true}, nil
}

func TestPlanPerformanceSkipsTwoThousandInertTerminalItems(t *testing.T) {
	t.Parallel()
	_ = event.Register(item.AddKind, "tillr-item")
	st, pol, root, now := setupPerfStore(t, 250, 350, 2000)
	ctx := context.Background()

	var def definition.Definition
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		d, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		def = d.Parsed
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var baselineItems []ItemRow
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		all, err := readItems(r)
		if err != nil {
			return err
		}
		selected, states, _, err := readPlanningItems(r, def)
		if err != nil {
			return err
		}
		if len(selected) != 600 {
			t.Fatalf("hydrated items = %d, want 600 active rows", len(selected))
		}
		if len(states) != 600 {
			t.Fatalf("active state facts = %d, want 600", len(states))
		}
		for _, row := range all {
			if !docintake.FinishedState(def, row.State) {
				baselineItems = append(baselineItems, row)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	readTxCount := 0
	readTx := func(fn func(*store.Reader) error) error {
		readTxCount++
		return st.ReadTx(ctx, fn)
	}
	tick := Pass{
		Now:  now.Format(time.RFC3339Nano),
		Root: root,
	}

	start := time.Now()
	envs, err := planDefinitionWith(context.Background(), readTx, nil, tick, pol, staticPerfQuestions{}, def)
	elapsed := time.Since(start)
	optimizedReadTxCount := readTxCount
	if err != nil {
		t.Fatalf("planDefinitionWith: %v", err)
	}
	t.Logf("planDefinitionWith over 2600 items (250 queued, 350 blocked, 2000 inert landed): elapsed=%v, readTxCount=%d, decisions=%d", elapsed, readTxCount, len(envs))

	if len(envs) != 600 {
		t.Fatalf("decisions = %d, want 600 active-item decisions", len(envs))
	}
	baseline, err := planWithDetailsWith(context.Background(), readTx, nil, tick, pol, staticPerfQuestions{}, def, &planDetails{Items: baselineItems})
	if err != nil {
		t.Fatalf("baseline active-item plan: %v", err)
	}
	if len(baseline) != len(envs) {
		t.Fatalf("baseline decisions = %d, optimized decisions = %d", len(baseline), len(envs))
	}
	baselinePayloads, optimizedPayloads := map[string]Decision{}, map[string]Decision{}
	for _, env := range baseline {
		var d Decision
		if err := json.Unmarshal(env.Payload, &d); err != nil {
			t.Fatal(err)
		}
		baselinePayloads[d.ItemID] = d
	}
	for _, env := range envs {
		var d Decision
		if err := json.Unmarshal(env.Payload, &d); err != nil {
			t.Fatal(err)
		}
		optimizedPayloads[d.ItemID] = d
	}
	if !reflect.DeepEqual(optimizedPayloads, baselinePayloads) {
		t.Fatal("optimized planner decisions differ from baseline active-item decisions")
	}
	if optimizedReadTxCount > 25 {
		t.Fatalf("optimized readTxCount = %d, want <= 25 (no per-item SQLite transaction fanout)", optimizedReadTxCount)
	}
	// Active-only planning is enforced by the read-transaction count above and the
	// decision checks below. Elapsed time is logged, not asserted: a wall-clock
	// ceiling fails on a loaded machine without any planner regression.

	// Verify exact dispatch/hold semantics across queued, blocked, and landed items.
	var dispatches, queuedAgentLimit, queuedPriorHold, blockedWaits, landedNotReady int
	for _, env := range envs {
		var d Decision
		if err := json.Unmarshal(env.Payload, &d); err != nil {
			t.Fatal(err)
		}
		switch {
		case d.Action == drainmodel.ActionDispatch:
			dispatches++
		case d.Action == drainmodel.ActionHold && d.From == "landed" && d.Reason == drainmodel.ReasonNotReady:
			landedNotReady++
		case d.Action == drainmodel.ActionHold && d.Reason == drainmodel.ReasonAgentLimit:
			queuedAgentLimit++
		case d.Action == drainmodel.ActionHold && len(d.ItemID) >= len("item-queued-") && d.ItemID[:len("item-queued-")] == "item-queued-":
			queuedPriorHold++
		case d.Action == drainmodel.ActionHold && len(d.ItemID) >= len("item-blocked-") && d.ItemID[:len("item-blocked-")] == "item-blocked-":
			blockedWaits++
		default:
			t.Fatalf("unexpected decision for %s: action=%q from=%q reason=%q", d.ItemID, d.Action, d.From, d.Reason)
		}
	}
	if dispatches != 4 {
		t.Fatalf("dispatches = %d, want 4 (one per free lane)", dispatches)
	}
	if queuedAgentLimit+queuedPriorHold != 246 {
		t.Fatalf("queued holds = %d (agent-limit=%d, prior=%d), want 246", queuedAgentLimit+queuedPriorHold, queuedAgentLimit, queuedPriorHold)
	}
	if landedNotReady != 0 {
		t.Fatalf("inert landed items were evaluated: landed not-ready holds = %d", landedNotReady)
	}
	if blockedWaits != 350 {
		t.Fatalf("blocked wait holds = %d, want 350", blockedWaits)
	}
	// Verify batch helpers match single-item readers identically.
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		sampleIDs := []string{"item-queued-0000", "item-queued-0001", "item-blocked-0000", "item-blocked-0001"}
		batchWaits, err := readBlockedWaitingOnForItems(r, sampleIDs)
		if err != nil {
			return err
		}
		for _, id := range sampleIDs {
			w, _, err := item.ReadWaitingOn(r, id)
			if err != nil {
				return err
			}
			bw, ok := batchWaits[id]
			if (w != nil) != ok || (w != nil && !reflect.DeepEqual(*w, bw)) {
				return fmt.Errorf("waiting_on mismatch for %s: single=%+v batch=%+v (%v)", id, w, bw, ok)
			}
		}

		batchFields, err := readStoredBlockFieldsForItems(r, sampleIDs[:2])
		if err != nil {
			return err
		}
		build := ReadBuildStamp()
		buildHash, err := build.Hash()
		if err != nil {
			return err
		}
		rows := []ItemRow{
			{ItemID: "item-queued-0000", Seat: "build", DesignDoc: "docs/design/perf.md"},
			{ItemID: "item-queued-0001", Seat: "build", DesignDoc: "docs/design/perf.md"},
		}
		batchInputs, err := computeRunInputsBatch(ctx, rows, batchFields, pol, root, buildHash)
		if err != nil {
			return err
		}
		for _, row := range rows {
			singleFields, err := runhistory.ReadStoredBlockFields(r, row.ItemID)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(singleFields, batchFields[row.ItemID]) {
				return fmt.Errorf("stored block fields mismatch for %s: single=%+v batch=%+v", row.ItemID, singleFields, batchFields[row.ItemID])
			}
			singleIn, err := CurrentRunInputsFromStored(ctx, row, singleFields, pol, root, build)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(singleIn, batchInputs[row.ItemID]) {
				return fmt.Errorf("run inputs mismatch for %s: single=%+v batch=%+v", row.ItemID, singleIn, batchInputs[row.ItemID])
			}
		}

		batchSE, batchFiler, err := readRequestMetaForItems(r, sampleIDs)
		if err != nil {
			return err
		}
		for _, id := range sampleIDs {
			se, err := requestmeta.SeatExplicit(r, id)
			if err != nil {
				return err
			}
			fb, err := requestmeta.Filer(r, id)
			if err != nil {
				return err
			}
			if batchSE[id] != se || batchFiler[id] != fb {
				return fmt.Errorf("requestmeta mismatch for %s: single=(%v,%q) batch=(%v,%q)", id, se, fb, batchSE[id], batchFiler[id])
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadPlanningItemsKeepsTerminalWorkRecurrenceAndRepair(t *testing.T) {
	t.Parallel()
	st, _, _, _ := setupPerfStore(t, 0, 0, 4)
	ctx := context.Background()
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE runs SET state = 'running', finished_at = 0 WHERE item_id = 'item-landed-0000'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET recur_interval_ms = 60000 WHERE item_id = 'item-landed-0001'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET trunk_repair = 1 WHERE item_id = 'item-landed-0002'`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		items, states, _, err := readPlanningItems(r, declared.Parsed)
		if err != nil {
			return err
		}
		if len(states) != 3 || len(items) != 3 {
			t.Fatalf("states=%d hydrated=%d, want 3 plannable facts and rows", len(states), len(items))
		}
		for _, row := range items {
			if row.ItemID == "item-landed-0003" {
				t.Fatal("inert terminal item was hydrated")
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// scaleRounds is how many interleaved rounds each store runs in the scale-invariance test.
const scaleRounds = 20

// scaleBoundError fails when the fastest large-store sample exceeds the greater of
// 2x the fastest small-store sample and 5ms. Load can only add time to a run, so the
// fastest sample is the closest reading of what the pass costs. See
// docs/design/constant-time-critical-paths.md, "Wall-time sampling" (D-CT3).
func scaleBoundError(small, large []time.Duration) error {
	smallBest, largeBest := minDuration(small), minDuration(large)
	limit := max(2*smallBest, 5*time.Millisecond)
	if largeBest > limit {
		return fmt.Errorf("fastest large sample %v exceeds %v (2x fastest small %v, 5ms floor)", largeBest, limit, smallBest)
	}
	return nil
}

func TestScaleBoundErrorDirections(t *testing.T) {
	t.Parallel()
	ms := time.Millisecond
	cases := []struct {
		name         string
		small, large []time.Duration
		wantErr      bool
	}{
		{"undisturbed large sample among slow ones passes", []time.Duration{10 * ms, 11 * ms}, []time.Duration{90 * ms, 14 * ms, 80 * ms}, false},
		{"large list slow throughout fails", []time.Duration{10 * ms, 11 * ms}, []time.Duration{90 * ms, 70 * ms, 80 * ms}, true},
		{"floor keeps sub-millisecond small store from failing on jitter", []time.Duration{100_000}, []time.Duration{4 * ms}, false},
		{"growth past the floor and 2x fails", []time.Duration{1 * ms}, []time.Duration{6 * ms}, true},
		{"exactly 2x the small store passes", []time.Duration{10 * ms}, []time.Duration{20 * ms}, false},
	}
	for _, tc := range cases {
		err := scaleBoundError(tc.small, tc.large)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err=%v, wantErr=%v", tc.name, err, tc.wantErr)
		}
	}
}

func TestPrincipleZeroDrainHotPathScaleInvariance(t *testing.T) {
	_ = event.Register(item.AddKind, "tillr-item")
	ctx := context.Background()
	type scaleStore struct {
		st      *store.Store
		pol     *policyPkg.Policy
		root    string
		now     time.Time
		def     definition.Definition
		readTxs int
	}
	open := func(terminal int) *scaleStore {
		t.Helper()
		st, pol, root, now := setupPerfStore(t, 10, 10, terminal)
		s := &scaleStore{st: st, pol: pol, root: root, now: now}
		if err := st.ReadTx(ctx, func(r *store.Reader) error {
			d, err := definition.ForReader(r)
			if err == nil {
				s.def = d.Parsed
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var rows, states int
		if err := st.ReadTx(ctx, func(r *store.Reader) error {
			items, facts, _, err := readPlanningItems(r, s.def)
			if err != nil {
				return err
			}
			rows, states = len(items), len(facts)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if rows != 20 || states != 20 {
			t.Fatalf("terminal=%d hydrated rows=%d state facts=%d, want 20 active rows and facts", terminal, rows, states)
		}
		return s
	}
	// pass plans once and returns its wall time and the read transactions it used.
	pass := func(s *scaleStore, terminal int) (time.Duration, int) {
		t.Helper()
		before := s.readTxs
		countingReadTx := func(fn func(*store.Reader) error) error {
			s.readTxs++
			return s.st.ReadTx(ctx, fn)
		}
		tick := Pass{Now: s.now.Format(time.RFC3339Nano), Root: s.root}
		start := time.Now()
		envs, err := planDefinitionWith(context.Background(), countingReadTx, nil, tick, s.pol, staticPerfQuestions{}, s.def)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("terminal=%d Plan: %v", terminal, err)
		}
		if len(envs) != 20 {
			t.Fatalf("terminal=%d decisions=%d, want 20", terminal, len(envs))
		}
		return elapsed, s.readTxs - before
	}

	small := open(100)
	large := open(3000)
	smallSamples := make([]time.Duration, 0, scaleRounds)
	largeSamples := make([]time.Duration, 0, scaleRounds)
	// Every round runs each store once, so the samples for one store are spread across the run.
	for round := 0; round < scaleRounds; round++ {
		smallElapsed, smallReads := pass(small, 100)
		largeElapsed, largeReads := pass(large, 3000)
		if smallReads != largeReads {
			t.Fatalf("round %d: structural work changed with terminal growth: small readTx=%d large readTx=%d", round, smallReads, largeReads)
		}
		if smallReads > 25 {
			t.Fatalf("round %d: Plan read transactions=%d, want <= 25 per pass", round, smallReads)
		}
		smallSamples = append(smallSamples, smallElapsed)
		largeSamples = append(largeSamples, largeElapsed)
	}
	if err := scaleBoundError(smallSamples, largeSamples); err != nil {
		t.Fatalf("30x terminal growth: %v", err)
	}
	t.Logf("planner 20 active items over %d rounds: fastest terminal 100=%v, fastest terminal 3000=%v; readTx per pass=%d",
		scaleRounds, minDuration(smallSamples), minDuration(largeSamples), small.readTxs/scaleRounds)
}

func minDuration(samples []time.Duration) time.Duration {
	best := samples[0]
	for _, s := range samples[1:] {
		if s < best {
			best = s
		}
	}
	return best
}

func BenchmarkPlan600Items(b *testing.B) {
	_ = event.Register(item.AddKind, "tillr-item")
	st, pol, root, now := setupPerfStore(b, 250, 350, 200)
	ctx := context.Background()

	var def definition.Definition
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		d, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		def = d.Parsed
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	readTx := func(fn func(*store.Reader) error) error {
		return st.ReadTx(ctx, fn)
	}
	tick := Pass{
		Now:  now.Format(time.RFC3339Nano),
		Root: root,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		envs, err := planDefinitionWith(context.Background(), readTx, nil, tick, pol, staticPerfQuestions{}, def)
		if err != nil {
			b.Fatal(err)
		}
		if len(envs) != 600 {
			b.Fatalf("decisions = %d, want 600 active-item decisions", len(envs))
		}
	}
}
