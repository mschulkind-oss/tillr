package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/aimd"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestGateTimingRecordsQueueWaitMS(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	storePath := gateTimingStore(t, root)
	s := ProcessSteps{Root: root, Store: storePath}

	exit := 0
	waitMS := int64(4200)
	s.recordGateTiming(ctx, Candidate{
		ItemID:          "item-wait",
		RunID:           "run-wait",
		GateQueueWaitMS: &waitMS,
	}, StepSpan{StartedAtMS: 1000, FinishedAtMS: 2500, ExitCode: &exit})

	zeroMS := int64(0)
	s.recordGateTiming(ctx, Candidate{
		ItemID:          "item-zero",
		RunID:           "run-zero",
		GateQueueWaitMS: &zeroMS,
	}, StepSpan{StartedAtMS: 3000, FinishedAtMS: 3500, ExitCode: &exit})

	var got []fastGateTimingPayload
	db, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? ORDER BY seq ASC`, FastGateTimingKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var p fastGateTimingPayload
			if err := json.Unmarshal([]byte(raw), &p); err != nil {
				return err
			}
			got = append(got, p)
		}
		return rows.Err()
	})
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 fast-gate-timing events, got %d", len(got))
	}
	if got[0].QueueWaitMS == nil || *got[0].QueueWaitMS != 4200 {
		t.Fatalf("event 0 queue_wait_ms = %v, want 4200", got[0].QueueWaitMS)
	}
	if got[1].QueueWaitMS == nil || *got[1].QueueWaitMS != 0 {
		t.Fatalf("event 1 queue_wait_ms = %v, want 0", got[1].QueueWaitMS)
	}
}

func TestReadAIMDGateSignals(t *testing.T) {
	ctx := context.Background()
	storePath := gateTimingStore(t, t.TempDir())
	db, err := store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	err = db.WriteTx(ctx, func(tx *store.Tx) error {
		for _, payload := range []string{
			`{"total_cpu_ms":50,"wall_ms":30000,"queue_wait_ms":100}`,
			`{"total_cpu_ms":2000,"wall_ms":8000,"queue_wait_ms":400}`,
		} {
			if _, err := tx.Exec(
				`INSERT INTO events (ts, kind, object_type, payload) VALUES (?, ?, 'run', ?)`,
				1000, FastGateTimingKind, payload,
			); err != nil {
				return err
			}
		}
		return nil
	})
	db.Close()
	if err != nil {
		t.Fatal(err)
	}

	reader, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var waitMS int64
	var stretch float64
	err = reader.ReadTx(ctx, func(r *store.Reader) error {
		waitMS, stretch = readAIMDGateSignals(r, 0)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if waitMS != 400 {
		t.Fatalf("readAIMDGateSignals queue wait = %d, want upper-median 400", waitMS)
	}
	if stretch != 4.0 {
		t.Fatalf("readAIMDGateSignals stretch = %.2f, want 4.0x; low-CPU sample must be filtered", stretch)
	}
}

func TestLoopGatePriorityLastLLMTurnAtAndQueueWaitPropagation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	storePath := gateTimingStore(t, root)

	turnAt := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	startFallbackAt := time.Date(2026, 12, 10, 11, 55, 0, 0, time.UTC)
	db, err := store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	err = db.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at, rank, express) VALUES ('item-turns', 'Turns', 'in-queue', 1, '001', 0), ('item-fallback', 'Fallback', 'in-queue', 1, '002', 0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-turns', 'item-turns', 'lane-1', 'fixture', 'exited', ?, 0), ('run-fallback', 'item-fallback', 'lane-2', 'fixture', 'exited', ?, 0)`,
			startFallbackAt.UnixMilli(), startFallbackAt.UnixMilli()); err != nil {
			return err
		}
		runID := "run-turns"
		payload, _ := json.Marshal(map[string]any{
			"usage": map[string]any{
				"details": map[string]any{
					"turns": []map[string]any{
						{"started_at_ms": float64(turnAt.Add(-time.Minute).UnixMilli()), "finished_at_ms": float64(turnAt.UnixMilli())},
					},
				},
			},
		})
		_, err := tx.Append(event.Event{
			Kind:       "run.finish",
			ObjectType: "run",
			ObjectID:   &runID,
			Payload:    payload,
			At:         turnAt,
		})
		return err
	})
	db.Close()
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	now := turnAt.Add(4 * time.Minute)
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	gateStarted := make(chan struct{}, 2)
	releaseFirst := make(chan struct{})
	var gotWaitMS []*int64
	var waitMu sync.Mutex

	steps := &gateConcurrencyStubSteps{
		onGate: func(ctx context.Context, c Candidate) (GateOutcome, error) {
			waitMu.Lock()
			gotWaitMS = append(gotWaitMS, c.GateQueueWaitMS)
			first := len(gotWaitMS) == 1
			waitMu.Unlock()
			gateStarted <- struct{}{}
			if first {
				<-releaseFirst
			}
			return GateOutcome{Outcome: GatePassed}, nil
		},
	}

	l := &Loop{
		cfg: LoopConfig{
			Root:  root,
			Store: storePath,
			Steps: steps,
		},
	}
	l.gateLand.GateSem = NewGateSemaphoreWithPools(1, 0, 0)
	l.gateLand.GateSem.SetClock(nowFn)

	// Verify gatePriority resolves LastLLMTurnAt from run.finish turns and falls back to runs.started_at.
	priTurns := l.gatePriority(ctx, Candidate{ItemID: "item-turns", RunID: "run-turns"}, false, false)
	if !priTurns.LastLLMTurnAt.Equal(turnAt) {
		t.Fatalf("priTurns.LastLLMTurnAt = %v, want %v", priTurns.LastLLMTurnAt, turnAt)
	}
	if !priTurns.IsKeepWarm(nowFn(), DefaultKeepWarmThreshold) {
		t.Fatalf("expected priTurns to be keep-warm after 4m")
	}

	priFallback := l.gatePriority(ctx, Candidate{ItemID: "item-fallback", RunID: "run-fallback"}, false, false)
	if !priFallback.LastLLMTurnAt.Equal(startFallbackAt) {
		t.Fatalf("priFallback.LastLLMTurnAt = %v, want %v", priFallback.LastLLMTurnAt, startFallbackAt)
	}

	// Verify runStepsGate propagates GatePermit.QueueWait onto Candidate.GateQueueWaitMS.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = l.runStepsGate(ctx, Candidate{ItemID: "item-turns", RunID: "run-turns"})
	}()
	<-gateStarted

	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = l.runStepsGate(ctx, Candidate{ItemID: "item-fallback", RunID: "run-fallback"})
	}()

	// Wait until the second caller is queued in the semaphore, then advance the fake clock by 5s.
	deadline := time.Now().Add(2 * time.Second)
	for l.gateLand.GateSem.Stats().Waiting < 1 {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for second gate caller to queue")
		}
		time.Sleep(5 * time.Millisecond)
	}
	advance(5 * time.Second)
	close(releaseFirst)
	wg.Wait()

	if len(gotWaitMS) != 2 {
		t.Fatalf("want 2 gate calls, got %d", len(gotWaitMS))
	}
	if gotWaitMS[0] == nil || *gotWaitMS[0] != 0 {
		t.Fatalf("first gate QueueWaitMS = %v, want 0", gotWaitMS[0])
	}
	if gotWaitMS[1] == nil || *gotWaitMS[1] != 5000 {
		t.Fatalf("second gate QueueWaitMS = %v, want 5000", gotWaitMS[1])
	}
}

func TestLoopAIMDEffectiveOrdinaryLaneLimit(t *testing.T) {
	t.Parallel()
	var logBuf bytes.Buffer
	psi := aimd.PSIReadings{Available: true, CPUAvg60: 65.0, MemAvg60: 0.0, IOAvg60: 0.0}

	l := &Loop{
		cfg: LoopConfig{
			Lanes:  []string{"lane-1", "lane-2", "lane-3", "lane-4", "express-1"},
			Report: &logBuf,
		},
	}
	l.scale.aimdReadPSI = func() aimd.PSIReadings { return psi }

	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// First call initializes the baseline timestamp without perturbing initial lanes.
	l.evaluateAIMD(nil, base)
	if got := l.effectiveOrdinaryLaneLimit(l.rotationLanes()); got != 4 {
		t.Fatalf("initial effectiveOrdinaryLaneLimit = %d, want 4", got)
	}

	// Moderate CPU oversubscription (cpu_psi=65%, mem_psi=0%, io_psi=0%) stays in
	// headroom and does NOT throttle ordinary lanes down.
	t1 := base.Add(aimdSampleInterval)
	l.evaluateAIMD(nil, t1)
	if got := l.effectiveOrdinaryLaneLimit(l.rotationLanes()); got != 4 {
		t.Fatalf("cpu_psi=65%% effectiveOrdinaryLaneLimit = %d, want 4", got)
	}

	// Extreme CPU PSI (>= 92%) steps 4 -> 3 and keeps express-1 intact.
	psi = aimd.PSIReadings{Available: true, CPUAvg60: 95.0}
	t2 := t1.Add(aimdSampleInterval)
	l.evaluateAIMD(nil, t2)
	if got := l.effectiveOrdinaryLaneLimit(l.rotationLanes()); got != 3 {
		t.Fatalf("cpu_psi=95%% effectiveOrdinaryLaneLimit = %d, want 3", got)
	}
	eff := l.effectiveRotationLanes()
	if ordinaryLaneCount(eff) != 3 {
		t.Fatalf("effectiveRotationLanes ordinary count = %d (%v), want 3", ordinaryLaneCount(eff), eff)
	}
	if !strings.Contains(logBuf.String(), "loop: aimd headroom -> congested (ordinary lanes 4 -> 3, ceiling 4;") {
		t.Fatalf("expected AIMD transition log, got %q", logBuf.String())
	}

	// After cooldown under moderate CPU PSI (65%) with healthy mem/io PSI,
	// AIMD climbs back 3 -> 4 (never exceeding ceiling).
	psi = aimd.PSIReadings{Available: true, CPUAvg60: 65.0, MemAvg60: 0.0, IOAvg60: 0.0}
	t3 := t2.Add(aimd.DefaultCooldown)
	l.evaluateAIMD(nil, t3)
	if got := l.effectiveOrdinaryLaneLimit(l.rotationLanes()); got != 4 {
		t.Fatalf("recovered effectiveOrdinaryLaneLimit = %d, want 4", got)
	}

	// High memory PSI (>= 15%) backs off cleanly even when CPU PSI is low.
	psi = aimd.PSIReadings{Available: true, CPUAvg60: 20.0, MemAvg60: 20.0, IOAvg60: 0.0}
	t4 := t3.Add(aimd.DefaultCooldown)
	l.evaluateAIMD(nil, t4)
	if got := l.effectiveOrdinaryLaneLimit(l.rotationLanes()); got != 3 {
		t.Fatalf("mem_psi=20%% effectiveOrdinaryLaneLimit = %d, want 3", got)
	}

	// High I/O PSI (>= 15%) continues backing off 3 -> 2 even when CPU and memory PSI are low.
	psi = aimd.PSIReadings{Available: true, CPUAvg60: 20.0, MemAvg60: 0.0, IOAvg60: 20.0}
	t5 := t4.Add(aimd.DefaultCooldown)
	l.evaluateAIMD(nil, t5)
	if got := l.effectiveOrdinaryLaneLimit(l.rotationLanes()); got != 2 {
		t.Fatalf("io_psi=20%% effectiveOrdinaryLaneLimit = %d, want 2", got)
	}
}
