package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
)

func TestRunningJSONContextMetricsAndMedianTurnsPerSeat(t *testing.T) {
	h := newRunningHarness(t)
	h.addEvent(h.now.Add(-6*time.Minute), "run.finish", "run-done", `{"seat":"pc12-build","context_bytes_injected":321,"context_delta_commits":4,"context_delta_bytes":55,"context_cache_hits":2,"context_cache_misses":1,"context_cache_skips":1,"usage":{"details":{"turns":[{},{},{}]}}}`)
	h.addEvent(h.now.Add(-5*time.Minute), "run.finish", "context-build-2", `{"seat":"pc12-build","usage":{"details":{"turns":[{}]}}}`)
	h.addEvent(h.now.Add(-4*time.Minute), "run.finish", "context-build-3", `{"seat":"pc12-build","usage":{"details":{"turns":[{},{},{},{},{},{},{},{}]}}}`)
	h.addEvent(h.now.Add(-3*time.Minute), "run.finish", "context-review-1", `{"seat":"pc12-review","usage":{"details":{"turns":[{},{}]}}}`)
	h.addEvent(h.now.Add(-2*time.Minute), "run.finish", "context-review-2", `{"seat":"pc12-review","usage":{"details":{"turns":[{},{},{},{}]}}}`)

	payload, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatal(err)
	}
	if payload.MedianTurnsBySeat["pc12-build"] != 3 || payload.MedianTurnsBySeat["pc12-review"] != 3 {
		t.Fatalf("median turns by seat = %+v, want build=3 review=3", payload.MedianTurnsBySeat)
	}
	var found bool
	for _, run := range payload.Finished {
		if run.RunID == "run-done" {
			found = true
			if run.ContextBytesInjected != 321 || run.ContextDeltaCommits != 4 || run.ContextDeltaBytes != 55 || run.ContextCacheHits != 2 || run.ContextCacheMisses != 1 || run.ContextCacheSkips != 1 {
				t.Fatalf("finished context metrics = %+v", run)
			}
		}
	}
	if !found {
		t.Fatal("run-done missing from running finished rows")
	}
}

func TestRunningJSONOmitsThroughputWhenNoRecentRuns(t *testing.T) {
	h := newRunningHarness(t)
	// Move the viewer clock 3 hours after run-done finished so no runs fall in the trailing 2h window.
	later := h.now.Add(3 * time.Hour)
	env, code := runningFace([]string{
		"--store", h.store,
		"--loop-dir", h.loopDir,
		"--lane-root", h.laneRoot,
		"--now", later.Format(time.RFC3339),
		"--json",
	})
	if code != record.ExitOK {
		t.Fatalf("running --json exited %d, want 0", code)
	}
	var raw map[string]any
	if err := json.Unmarshal(env.Payload, &raw); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if _, exists := raw["throughput"]; exists {
		t.Fatalf("expected throughput to be omitted when no recent runs exist, got %v", raw["throughput"])
	}
}

func TestRunningJSONEmitsThroughputAndCongestionStates(t *testing.T) {
	cases := []struct {
		name            string
		gateEvents      []string
		runFinishEvents []string
		wantGoodputPct  float64
		wantQueueWaitMS int64
		wantStretch     float64
		wantCacheHitPct float64
		wantTTLMisses   int
		wantState       string
	}{
		{
			name: "headroom-low-stretch-and-zero-ttl-misses",
			gateEvents: []string{
				`{"item_id":"item-done","run_id":"run-done","wall_ms":1000,"total_cpu_ms":1000,"queue_wait_ms":100}`,
				`{"item_id":"item-done","run_id":"run-failed","wall_ms":1200,"total_cpu_ms":1000,"queue_wait_ms":300}`,
				`{"item_id":"item-done","run_id":"run-done","wall_ms":1100,"total_cpu_ms":1000,"queue_wait_ms":200}`,
			},
			runFinishEvents: []string{
				`{"usage":{"details":{"models":[{"model":"m","input":200,"cache_read":700,"cache_write":100}],"turns":[{"id":"t1","started_at_ms":1000,"finished_at_ms":5000},{"id":"t2","started_at_ms":20000,"finished_at_ms":25000}]}}}`,
			},
			wantGoodputPct:  75.0, // landed run-done (300s) / (300s + 100s)
			wantQueueWaitMS: 200,
			wantStretch:     1.1,
			wantCacheHitPct: 70.0, // 700 / (200 + 700 + 100)
			wantTTLMisses:   0,
			wantState:       congestionHeadroom,
		},
		{
			name: "steady-moderate-stretch-and-one-ttl-miss",
			gateEvents: []string{
				`{"item_id":"item-done","run_id":"run-done","wall_ms":1500,"total_cpu_ms":1000,"queue_wait_ms":6000}`,
			},
			runFinishEvents: []string{
				// Inter-turn gap: 280_000ms (> 270_000ms) -> 1 TTL miss.
				`{"usage":{"details":{"models":[{"model":"m","input":500,"cache_read":500,"cache_write":0}],"turns":[{"id":"t1","started_at_ms":1000,"finished_at_ms":5000},{"id":"t2","started_at_ms":285000,"finished_at_ms":290000}]}}}`,
			},
			wantGoodputPct:  75.0,
			wantQueueWaitMS: 6000,
			wantStretch:     1.5,
			wantCacheHitPct: 50.0,
			wantTTLMisses:   1,
			wantState:       congestionSteady,
		},
		{
			name: "congested-high-stretch-and-high-queue-wait",
			gateEvents: []string{
				`{"item_id":"item-done","run_id":"run-done","wall_ms":2500,"total_cpu_ms":1000,"queue_wait_ms":35000}`,
			},
			runFinishEvents: []string{
				// 3 inter-turn gaps > 270s -> 3 TTL misses.
				`{"usage":{"details":{"models":[{"model":"m","input":800,"cache_read":200,"cache_write":0}],"turns":[{"id":"t1","started_at_ms":0,"finished_at_ms":1000},{"id":"t2","started_at_ms":300000,"finished_at_ms":301000},{"id":"t3","started_at_ms":600000,"finished_at_ms":601000},{"id":"t4","started_at_ms":900000,"finished_at_ms":901000}]}}}`,
			},
			wantGoodputPct:  75.0,
			wantQueueWaitMS: 35000,
			wantStretch:     2.5,
			wantCacheHitPct: 20.0,
			wantTTLMisses:   3,
			wantState:       congestionCongested,
		},
		{
			name:            "unavailable-gate-cpu-yields-zero-stretch-and-headroom",
			gateEvents:      nil,
			runFinishEvents: nil,
			wantGoodputPct:  75.0,
			wantQueueWaitMS: 0,
			wantStretch:     0,
			wantCacheHitPct: 0,
			wantTTLMisses:   0,
			wantState:       congestionHeadroom,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newRunningHarness(t)
			db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()

			// Set run-done to 300s (landed) and add run-failed of 100s (not landed) within the 2h window.
			// Also add run-old finished 3h ago (500s, not landed) to verify it is excluded from the 2h window.
			doneStart := h.now.Add(-20 * time.Minute).UnixMilli()
			doneEnd := h.now.Add(-15 * time.Minute).UnixMilli() // 300s landed
			failStart := h.now.Add(-10 * time.Minute).UnixMilli()
			failEnd := failStart + 100_000 // 100s failed
			oldStart := h.now.Add(-4 * time.Hour).UnixMilli()
			oldEnd := oldStart + 500_000 // outside 2h window

			if _, err := db.Exec(`UPDATE runs SET started_at = ?, finished_at = ? WHERE run_id = 'run-done'`, doneStart, doneEnd); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, event_seq)
				 VALUES ('run-failed', 'item-live', 'lane-2', 'pi', 'failed', 1, ?, ?, 0),
				        ('run-old', 'item-live', 'lane-2', 'pi', 'failed', 1, ?, ?, 0)`,
				failStart, failEnd, oldStart, oldEnd,
			); err != nil {
				t.Fatal(err)
			}

			for i, payload := range tc.gateEvents {
				h.addEvent(h.now.Add(-time.Duration(5-i)*time.Minute), "drain.fast-gate-timing", "run-done", payload)
			}
			for i, payload := range tc.runFinishEvents {
				h.addEvent(h.now.Add(-time.Duration(10-i)*time.Minute), "run.finish", "run-done", payload)
			}

			env, code := runningFace([]string{
				"--store", h.store,
				"--loop-dir", h.loopDir,
				"--lane-root", h.laneRoot,
				"--now", h.now.Format(time.RFC3339),
				"--json",
			})
			if code != record.ExitOK {
				t.Fatalf("running --json exited %d, want 0", code)
			}

			var payload runningPayload
			if err := json.Unmarshal(env.Payload, &payload); err != nil {
				t.Fatalf("unmarshal running payload: %v", err)
			}
			if payload.Throughput == nil {
				t.Fatalf("expected non-nil throughput payload")
			}
			got := payload.Throughput
			if math.Abs(got.TimeGoodputPct-tc.wantGoodputPct) > 0.01 {
				t.Errorf("time_goodput_pct = %v, want %v", got.TimeGoodputPct, tc.wantGoodputPct)
			}
			if got.GateQueueWaitP50MS != tc.wantQueueWaitMS {
				t.Errorf("gate_queue_wait_p50_ms = %d, want %d", got.GateQueueWaitP50MS, tc.wantQueueWaitMS)
			}
			if math.Abs(got.WallCPUStretch-tc.wantStretch) > 0.01 {
				t.Errorf("wall_cpu_stretch = %v, want %v", got.WallCPUStretch, tc.wantStretch)
			}
			if math.Abs(got.CacheHitPct-tc.wantCacheHitPct) > 0.01 {
				t.Errorf("cache_hit_pct = %v, want %v", got.CacheHitPct, tc.wantCacheHitPct)
			}
			if got.PromptCacheTTLMisses != tc.wantTTLMisses {
				t.Errorf("prompt_cache_ttl_misses = %d, want %d", got.PromptCacheTTLMisses, tc.wantTTLMisses)
			}
			if got.CongestionState != tc.wantState {
				t.Errorf("congestion_state = %q, want %q", got.CongestionState, tc.wantState)
			}
		})
	}
}
