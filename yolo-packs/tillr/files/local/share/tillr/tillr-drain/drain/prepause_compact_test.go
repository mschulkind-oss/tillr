package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestPrePauseCompactDecisionThresholds(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name             string
		lastLLMTurnAt    time.Time
		expectedPause    time.Duration
		alreadyCompacted bool
		want             bool
	}{
		{
			name:          "warm hit just completed turn",
			lastLLMTurnAt: now,
			expectedPause: 5 * time.Minute,
			want:          true,
		},
		{
			name:          "warm hit mid window",
			lastLLMTurnAt: now.Add(-2 * time.Minute),
			expectedPause: 8 * time.Minute,
			want:          true,
		},
		{
			name:          "warm hit just under 4m30s boundary",
			lastLLMTurnAt: now.Add(-(4*time.Minute + 29*time.Second)),
			expectedPause: 5 * time.Minute,
			want:          true,
		},
		{
			name:          "cold cache at exact 4m30s boundary",
			lastLLMTurnAt: now.Add(-(4*time.Minute + 30*time.Second)),
			expectedPause: 10 * time.Minute,
			want:          false,
		},
		{
			name:          "cold cache past 5m TTL",
			lastLLMTurnAt: now.Add(-6 * time.Minute),
			expectedPause: 10 * time.Minute,
			want:          false,
		},
		{
			name:          "short pause just under 5m",
			lastLLMTurnAt: now.Add(-1 * time.Minute),
			expectedPause: 4*time.Minute + 59*time.Second,
			want:          false,
		},
		{
			name:          "short pause zero",
			lastLLMTurnAt: now.Add(-30 * time.Second),
			expectedPause: 0,
			want:          false,
		},
		{
			name:             "already compacted idempotent skip",
			lastLLMTurnAt:    now.Add(-1 * time.Minute),
			expectedPause:    10 * time.Minute,
			alreadyCompacted: true,
			want:             false,
		},
		{
			name:          "zero lastLLMTurnAt skip",
			lastLLMTurnAt: time.Time{},
			expectedPause: 10 * time.Minute,
			want:          false,
		},
		{
			name:          "future lastLLMTurnAt skip",
			lastLLMTurnAt: now.Add(10 * time.Second),
			expectedPause: 10 * time.Minute,
			want:          false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ShouldPrePauseCompact(tc.lastLLMTurnAt, now, tc.expectedPause, tc.alreadyCompacted)
			if got != tc.want {
				t.Fatalf("ShouldPrePauseCompact(age=%v, pause=%v, already=%v) = %v, want %v",
					now.Sub(tc.lastLLMTurnAt), tc.expectedPause, tc.alreadyCompacted, got, tc.want)
			}
		})
	}
}

func TestPrePauseCompactWarmHitAndTelemetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 5, 0, 0, time.UTC)

	before, after := 120000, 2400
	tokens := int64(3500)
	cost := 0.012
	var calls int
	var events []PrePauseCompactPayload
	var logs bytes.Buffer

	compactor := NewPrePauseCompactor(
		func(ctx context.Context, req PrePauseCompactRequest) (PrePauseCompactReceipt, error) {
			calls++
			return PrePauseCompactReceipt{
				TokensBefore: &before,
				TokensAfter:  &after,
				Tokens:       &tokens,
				CostUSD:      &cost,
				SummaryPath:  "/tmp/prepause-compaction.json",
			}, nil
		},
		func(ctx context.Context, p PrePauseCompactPayload, at time.Time) error {
			events = append(events, p)
			return nil
		},
		func() time.Time { return now },
		func(format string, args ...any) {
			logs.WriteString(strings.TrimSpace(format))
		},
	)

	req := PrePauseCompactRequest{
		RunID:         "run-warm-1",
		ItemID:        "item-1",
		LaneID:        "lane-1",
		SessionID:     "11111111-1111-4111-8111-111111111111",
		Reason:        PrePauseReasonGateWait,
		LastLLMTurnAt: now.Add(-2 * time.Minute),
		ExpectedPause: 6 * time.Minute,
	}

	triggered, receipt := compactor.MaybeCompact(ctx, req)
	if !triggered {
		t.Fatal("expected warm hit to trigger compaction")
	}
	if calls != 1 {
		t.Fatalf("compactor calls = %d, want 1", calls)
	}
	if receipt.TokensBefore == nil || *receipt.TokensBefore != before || receipt.TokensAfter == nil || *receipt.TokensAfter != after {
		t.Fatalf("unexpected receipt tokens: %+v", receipt)
	}
	if len(events) != 1 {
		t.Fatalf("telemetry events = %d, want 1", len(events))
	}
	ev := events[0]
	if ev.Status != "compacted" || ev.RunID != "run-warm-1" || ev.Reason != PrePauseReasonGateWait {
		t.Fatalf("unexpected telemetry event: %+v", ev)
	}
	if ev.CacheAgeMS != (2 * time.Minute).Milliseconds() {
		t.Fatalf("cache_age_ms = %d, want %d", ev.CacheAgeMS, (2 * time.Minute).Milliseconds())
	}
	if ev.ExpectedPauseMS != (6 * time.Minute).Milliseconds() {
		t.Fatalf("expected_pause_ms = %d, want %d", ev.ExpectedPauseMS, (6 * time.Minute).Milliseconds())
	}
}

func TestPrePauseCompactIdempotency(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 10, 0, 0, time.UTC)

	var calls atomic.Int32
	compactor := NewPrePauseCompactor(
		func(ctx context.Context, req PrePauseCompactRequest) (PrePauseCompactReceipt, error) {
			calls.Add(1)
			return PrePauseCompactReceipt{SummaryPath: "ok"}, nil
		},
		nil,
		func() time.Time { return now },
		nil,
	)

	turn1 := now.Add(-90 * time.Second)
	req := PrePauseCompactRequest{
		RunID:         "run-idem-1",
		ItemID:        "item-idem",
		Reason:        PrePauseReasonQuota,
		LastLLMTurnAt: turn1,
		ExpectedPause: 7 * time.Minute,
	}

	// Concurrent triggers for the same turn must run at most once.
	var wg sync.WaitGroup
	var triggeredCount atomic.Int32
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, _ := compactor.MaybeCompact(ctx, req); ok {
				triggeredCount.Add(1)
			}
		}()
	}
	wg.Wait()

	if got := calls.Load(); got != 1 {
		t.Fatalf("concurrent calls = %d, want 1", got)
	}
	if got := triggeredCount.Load(); got != 1 {
		t.Fatalf("concurrent triggered = %d, want 1", got)
	}
	if !compactor.AlreadyCompacted("run-idem-1", turn1) {
		t.Fatal("expected AlreadyCompacted to report true for turn1")
	}

	// A new LLM turn on the same run is eligible again for a later pause.
	req.LastLLMTurnAt = now.Add(-30 * time.Second)
	if ok, _ := compactor.MaybeCompact(ctx, req); !ok {
		t.Fatal("expected new LLM turn to trigger compaction again")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("calls after new turn = %d, want 2", got)
	}

	// Forget clears state so the same turn would be treated as fresh.
	compactor.Forget("run-idem-1")
	if compactor.AlreadyCompacted("run-idem-1", req.LastLLMTurnAt) {
		t.Fatal("expected AlreadyCompacted to be false after Forget")
	}
}

func TestPrePauseCompactGracefulDegradationOnError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 15, 0, 0, time.UTC)

	var calls int
	var events []PrePauseCompactPayload
	var logBuf bytes.Buffer

	compactor := NewPrePauseCompactor(
		func(ctx context.Context, req PrePauseCompactRequest) (PrePauseCompactReceipt, error) {
			calls++
			return PrePauseCompactReceipt{}, errors.New("backend temporarily unavailable")
		},
		func(ctx context.Context, p PrePauseCompactPayload, at time.Time) error {
			events = append(events, p)
			return nil
		},
		func() time.Time { return now },
		func(format string, args ...any) {
			logBuf.WriteString(format)
		},
	)

	req := PrePauseCompactRequest{
		RunID:         "run-err-1",
		ItemID:        "item-err",
		Reason:        PrePauseReasonScale,
		LastLLMTurnAt: now.Add(-1 * time.Minute),
		ExpectedPause: 10 * time.Minute,
	}

	triggered, receipt := compactor.MaybeCompact(ctx, req)
	if triggered {
		t.Fatal("expected triggered=false on compactor error")
	}
	if receipt != (PrePauseCompactReceipt{}) {
		t.Fatalf("expected empty receipt on error, got %+v", receipt)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	if len(events) != 1 || events[0].Status != "error" || !strings.Contains(events[0].Error, "backend temporarily unavailable") {
		t.Fatalf("expected error telemetry event, got %+v", events)
	}
	if logBuf.Len() == 0 {
		t.Fatal("expected error to be logged")
	}

	// Second call for the same turn must not retry-loop.
	if ok, _ := compactor.MaybeCompact(ctx, req); ok || calls != 1 {
		t.Fatalf("expected idempotent skip after error, got ok=%v calls=%d", ok, calls)
	}
}

func TestPrePauseCompactLoopGateWaitIntegration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	storePath := gateTimingStore(t, root)
	now := time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC)

	// Build a GateSemaphore with one active slot and a recorded 6m queue wait
	// sample so estimatedGateQueueWait reports >= 5m.
	var mu sync.Mutex
	clock := now.Add(-6 * time.Minute)
	sem := NewGateSemaphoreWithPools(1, 0, 0)
	sem.SetClock(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	})
	// Occupy the single slot, queue a second waiter, advance clock 6m, then release
	// the first slot so the semaphore records a 6m QueueWait sample while keeping
	// the second slot active.
	firstPermit, err := sem.Acquire(ctx, GatePriority{Tier: GateTierOrdinary})
	if err != nil {
		t.Fatal(err)
	}
	secondCh := make(chan GatePermit, 1)
	go func() {
		p, err := sem.Acquire(ctx, GatePriority{Tier: GateTierOrdinary})
		if err == nil {
			secondCh <- p
		}
	}()
	// Wait until the second waiter is queued.
	for sem.Stats().Waiting == 0 {
		time.Sleep(time.Millisecond)
	}
	mu.Lock()
	clock = now
	mu.Unlock()
	firstPermit.Release()
	secondPermit := <-secondCh
	defer secondPermit.Release()

	// Release secondPermit shortly after acquireGateSlot blocks so acquireGateSlot succeeds.
	var reportBuf bytes.Buffer
	loop := &Loop{
		cfg: LoopConfig{
			Root:   root,
			Store:  storePath,
			Now:    func() time.Time { return now },
			Report: &reportBuf,
		},
	}
	loop.gateLand.GateSem = sem

	// 1. Warm candidate triggers default pre-pause resume brief and records telemetry.
	warmCand := Candidate{
		ItemID:        "item-warm-gate",
		RunID:         "run-warm-gate",
		LaneID:        "lane-1",
		LastLLMTurnAt: now.Add(-2 * time.Minute),
	}
	// Release secondPermit in background once warmCand enters Acquire.
	releaseAfterQueued := func() {
		go func() {
			for sem.Stats().Waiting == 0 {
				time.Sleep(time.Millisecond)
			}
			secondPermit.Release()
		}()
	}
	releaseAfterQueued()
	warmPermit, err := loop.acquireGateSlot(ctx, warmCand, true)
	if err != nil {
		t.Fatalf("acquireGateSlot(warm): %v", err)
	}

	// Verify resume brief file was written in RunDir.
	briefPath := filepath.Join(RunDir(root, "run-warm-gate"), "prepause-resume-brief.json")
	if _, err := os.Stat(briefPath); err != nil {
		t.Fatalf("expected prepause-resume-brief.json to be written: %v", err)
	}

	// 2. Cold candidate skips compaction and still acquires gate slot.
	coldCand := Candidate{
		ItemID:        "item-cold-gate",
		RunID:         "run-cold-gate",
		LaneID:        "lane-2",
		LastLLMTurnAt: now.Add(-6 * time.Minute),
	}
	go func() {
		for sem.Stats().Waiting == 0 {
			time.Sleep(time.Millisecond)
		}
		warmPermit.Release()
	}()
	coldPermit, err := loop.acquireGateSlot(ctx, coldCand, true)
	if err != nil {
		t.Fatalf("acquireGateSlot(cold): %v", err)
	}

	// 3. Failing compactor never faults acquireGateSlot.
	loop.SetPrePauseCompactor(NewPrePauseCompactor(
		func(ctx context.Context, req PrePauseCompactRequest) (PrePauseCompactReceipt, error) {
			return PrePauseCompactReceipt{}, errors.New("simulated pi-compact failure")
		},
		loop.recordPrePauseCompactEvent,
		func() time.Time { return now },
		loop.reportf,
	))
	errCand := Candidate{
		ItemID:        "item-err-gate",
		RunID:         "run-err-gate",
		LaneID:        "lane-3",
		LastLLMTurnAt: now.Add(-1 * time.Minute),
	}
	go func() {
		for sem.Stats().Waiting == 0 {
			time.Sleep(time.Millisecond)
		}
		coldPermit.Release()
	}()
	errPermit, err := loop.acquireGateSlot(ctx, errCand, true)
	if err != nil {
		t.Fatalf("acquireGateSlot(compactor-error) should not fail, got: %v", err)
	}
	errPermit.Release()

	// Inspect recorded drain.prepause-compact telemetry events in store.
	var got []PrePauseCompactPayload
	db, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? ORDER BY seq ASC`, PrePauseCompactKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var p PrePauseCompactPayload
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
		t.Fatalf("expected 2 drain.prepause-compact events (warm + error, not cold), got %d: %+v", len(got), got)
	}
	if got[0].RunID != "run-warm-gate" || got[0].Status != "compacted" || got[0].Reason != PrePauseReasonGateWait {
		t.Fatalf("event[0] = %+v, want compacted run-warm-gate gate-wait", got[0])
	}
	if got[1].RunID != "run-err-gate" || got[1].Status != "error" || !strings.Contains(got[1].Error, "simulated pi-compact failure") {
		t.Fatalf("event[1] = %+v, want error run-err-gate", got[1])
	}
}
