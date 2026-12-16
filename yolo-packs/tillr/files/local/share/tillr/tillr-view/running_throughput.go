package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"time"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/telemetry"
)

const (
	runningThroughputWindow      = 2 * time.Hour
	runningThroughputEventLimit  = 200
	promptCacheTTLGapThresholdMS = 270_000 // 270s (approaching 5m / 300s prompt-cache TTL)

	congestionHeadroom  = "headroom"
	congestionSteady    = "steady"
	congestionCongested = "congested"
)

// runningThroughput is the compact Time Goodput & Congestion telemetry block
// emitted on `tillr-view running --json` (DOTFILES-16 / Operating Ruling 3.8).
type runningThroughput struct {
	TimeGoodputPct       float64 `json:"time_goodput_pct"`
	GateQueueWaitP50MS   int64   `json:"gate_queue_wait_p50_ms"`
	WallCPUStretch       float64 `json:"wall_cpu_stretch"`
	CacheHitPct          float64 `json:"cache_hit_pct"`
	PromptCacheTTLMisses int     `json:"prompt_cache_ttl_misses"`
	CongestionState      string  `json:"congestion_state"`
}

// readRunningThroughput computes trailing 2h Time Goodput and congestion metrics
// using the already-loaded storeDomain runs plus two bounded indexed lookups on
// events(kind, ts). Returns nil when no runs finished in the trailing window.
func readRunningThroughput(r *store.Reader, domain *storeDomain, verdicts map[string]gateVerdict, now time.Time) (*runningThroughput, error) {
	if domain == nil {
		return nil, nil
	}
	cutoffMS := now.Add(-runningThroughputWindow).UnixMilli()

	var recentRuns []storeRun
	for _, run := range domain.runs {
		if isLiveRunState(run.State) || run.FinishedAtMS <= 0 || run.FinishedAtMS < cutoffMS {
			continue
		}
		recentRuns = append(recentRuns, run)
	}
	if len(recentRuns) == 0 {
		return nil, nil
	}

	candidates := make(map[string]storeCandidate, len(domain.candidates))
	for _, c := range domain.candidates {
		candidates[c.CandidateID] = c
	}
	landed := map[string]storeAttempt{}
	for _, attempts := range domain.attempts {
		for _, a := range attempts {
			if a.Result == "landed" {
				landed[a.VerdictID] = a
			}
		}
	}

	var landedWallMS, totalWallMS int64
	for _, run := range recentRuns {
		dur := run.FinishedAtMS - run.StartedAtMS
		if dur < 0 {
			dur = 0
		}
		totalWallMS += dur
		if _, sha := runOutcome(run, verdicts, landed, candidates); sha != "" {
			landedWallMS += dur
		}
	}
	var timeGoodputPct float64
	if totalWallMS > 0 {
		timeGoodputPct = 100.0 * float64(landedWallMS) / float64(totalWallMS)
	}

	gateQueueWaitP50MS, wallCPUStretch, err := readRecentGateStretch(r, cutoffMS)
	if err != nil {
		return nil, err
	}
	cacheHitPct, ttlMisses, err := readRecentCacheTelemetry(r, cutoffMS)
	if err != nil {
		return nil, err
	}

	return &runningThroughput{
		TimeGoodputPct:       timeGoodputPct,
		GateQueueWaitP50MS:   gateQueueWaitP50MS,
		WallCPUStretch:       wallCPUStretch,
		CacheHitPct:          cacheHitPct,
		PromptCacheTTLMisses: ttlMisses,
		CongestionState:      classifyCongestionState(wallCPUStretch, gateQueueWaitP50MS, ttlMisses),
	}, nil
}

func readRecentGateStretch(r *store.Reader, cutoffMS int64) (int64, float64, error) {
	samples, err := telemetry.ReadTelemetryWindow(context.Background(), filepath.Join(filepath.Dir(r.StorePath()), "telemetry.db"), time.UnixMilli(cutoffMS), time.UnixMilli(1<<62), "drain.fast-gate-timing")
	if err != nil {
		return 0, 0, err
	}
	if len(samples) > 0 {
		if len(samples) > runningThroughputEventLimit {
			samples = samples[len(samples)-runningThroughputEventLimit:]
		}
		return recentGateStretchPayloads(func() [][]byte {
			payloads := make([][]byte, 0, len(samples))
			for _, sample := range samples {
				payloads = append(payloads, []byte(sample.Payload))
			}
			return payloads
		}())
	}
	rows, err := r.Query(
		`SELECT payload FROM events WHERE kind = 'drain.fast-gate-timing' AND ts >= ? ORDER BY ts DESC LIMIT ?`,
		cutoffMS, runningThroughputEventLimit,
	)
	if err != nil {
		if isMissingTable(err) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	defer rows.Close()

	var payloads [][]byte
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return 0, 0, err
		}
		payloads = append(payloads, []byte(raw))
	}
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	return recentGateStretchPayloads(payloads)
}

func recentGateStretchPayloads(payloads [][]byte) (int64, float64, error) {
	var queueWaits []int64
	var stretches []float64
	for _, raw := range payloads {
		var p struct {
			WallMS      *int64 `json:"wall_ms"`
			TotalCPUMS  *int64 `json:"total_cpu_ms"`
			QueueWaitMS *int64 `json:"queue_wait_ms"`
		}
		if json.Unmarshal(raw, &p) != nil {
			continue
		}
		if p.QueueWaitMS != nil && *p.QueueWaitMS >= 0 {
			queueWaits = append(queueWaits, *p.QueueWaitMS)
		}
		if p.WallMS != nil && *p.WallMS > 0 && p.TotalCPUMS != nil && *p.TotalCPUMS > 0 {
			stretches = append(stretches, float64(*p.WallMS)/float64(*p.TotalCPUMS))
		}
	}
	return medianInt64(queueWaits), medianFloat64(stretches), nil
}

func readRecentCacheTelemetry(r *store.Reader, cutoffMS int64) (float64, int, error) {
	rows, err := r.Query(
		`SELECT payload FROM events WHERE kind = 'run.finish' AND ts >= ? ORDER BY ts DESC LIMIT ?`,
		cutoffMS, runningThroughputEventLimit,
	)
	if err != nil {
		if isMissingTable(err) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	defer rows.Close()

	var cacheReadTokens, totalInputTokens int64
	var ttlMisses int
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return 0, 0, err
		}
		var finish struct {
			Usage *struct {
				Details *struct {
					Models []struct {
						Input      *int64 `json:"input"`
						CacheRead  *int64 `json:"cache_read"`
						CacheWrite *int64 `json:"cache_write"`
					} `json:"models"`
					Turns []struct {
						Input      *int64   `json:"input"`
						CacheRead  *int64   `json:"cache_read"`
						CacheWrite *int64   `json:"cache_write"`
						StartedMS  *float64 `json:"started_at_ms"`
						FinishedMS *float64 `json:"finished_at_ms"`
					} `json:"turns"`
				} `json:"details"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(raw), &finish) != nil || finish.Usage == nil || finish.Usage.Details == nil {
			continue
		}
		d := finish.Usage.Details
		if len(d.Models) > 0 {
			for _, m := range d.Models {
				cacheReadTokens, totalInputTokens = accumulateInputCacheTokens(cacheReadTokens, totalInputTokens, m.Input, m.CacheRead, m.CacheWrite)
			}
		} else {
			for _, t := range d.Turns {
				cacheReadTokens, totalInputTokens = accumulateInputCacheTokens(cacheReadTokens, totalInputTokens, t.Input, t.CacheRead, t.CacheWrite)
			}
		}
		for i := 1; i < len(d.Turns); i++ {
			prevEnd := d.Turns[i-1].FinishedMS
			if prevEnd == nil {
				prevEnd = d.Turns[i-1].StartedMS
			}
			curStart := d.Turns[i].StartedMS
			if curStart == nil {
				curStart = d.Turns[i].FinishedMS
			}
			if prevEnd != nil && curStart != nil && (*curStart-*prevEnd) > promptCacheTTLGapThresholdMS {
				ttlMisses++
			}
		}
	}
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	var cacheHitPct float64
	if totalInputTokens > 0 {
		cacheHitPct = 100.0 * float64(cacheReadTokens) / float64(totalInputTokens)
	}
	return cacheHitPct, ttlMisses, nil
}

func readRecentMedianTurnsBySeat(r *store.Reader, cutoffMS int64) (map[string]float64, error) {
	rows, err := r.Query(`SELECT payload FROM events WHERE kind = 'run.finish' AND ts >= ? ORDER BY ts DESC LIMIT ?`, cutoffMS, runningThroughputEventLimit)
	if err != nil {
		if isMissingTable(err) {
			return map[string]float64{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	bySeat := make(map[string][]float64)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var finish struct {
			Seat  string `json:"seat"`
			Usage *struct {
				Details *struct {
					Turns []json.RawMessage `json:"turns"`
				} `json:"details"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(raw), &finish) != nil || finish.Seat == "" || finish.Usage == nil || finish.Usage.Details == nil {
			continue
		}
		bySeat[finish.Seat] = append(bySeat[finish.Seat], float64(len(finish.Usage.Details.Turns)))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make(map[string]float64, len(bySeat))
	for seat, turns := range bySeat {
		out[seat] = medianFloat64(turns)
	}
	return out, nil
}

func accumulateInputCacheTokens(cacheRead, totalInput int64, input, read, write *int64) (int64, int64) {
	if input != nil && *input > 0 {
		totalInput += *input
	}
	if read != nil && *read > 0 {
		cacheRead += *read
		totalInput += *read
	}
	if write != nil && *write > 0 {
		totalInput += *write
	}
	return cacheRead, totalInput
}

func classifyCongestionState(wallCPUStretch float64, gateQueueWaitP50MS int64, promptCacheTTLMisses int) string {
	if wallCPUStretch >= 2.0 || gateQueueWaitP50MS >= 30_000 || promptCacheTTLMisses >= 3 {
		return congestionCongested
	}
	if wallCPUStretch >= 1.3 || gateQueueWaitP50MS >= 5_000 || promptCacheTTLMisses >= 1 {
		return congestionSteady
	}
	return congestionHeadroom
}

func medianInt64(vals []int64) int64 {
	n := len(vals)
	if n == 0 {
		return 0
	}
	slices.Sort(vals)
	if n%2 == 1 {
		return vals[n/2]
	}
	return (vals[n/2-1] + vals[n/2]) / 2
}

func medianFloat64(vals []float64) float64 {
	n := len(vals)
	if n == 0 {
		return 0
	}
	slices.Sort(vals)
	if n%2 == 1 {
		return vals[n/2]
	}
	return (vals[n/2-1] + vals[n/2]) / 2
}
