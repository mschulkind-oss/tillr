package main

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"sort"
	"time"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/telemetry"
)

type gateCPUSummary struct {
	PreGateCPUMS     int64    `json:"pre_gate_cpu_ms"`
	PostGateCPUMS    int64    `json:"post_gate_cpu_ms"`
	TotalGateCPUMS   int64    `json:"total_gate_cpu_ms"`
	PreGateRuns      int      `json:"pre_gate_runs"`
	PostGateRuns     int      `json:"post_gate_runs"`
	PreGateSharePct  *float64 `json:"pre_gate_share_pct"`
	PostGateSharePct *float64 `json:"post_gate_share_pct"`
	PreToPostRatio   *float64 `json:"pre_to_post_ratio"`
}

type laneCPURow struct {
	LaneID       string `json:"lane_id"`
	AgentMS      int64  `json:"agent_ms"`
	BuildMS      int64  `json:"build_ms"`
	PreGateMS    int64  `json:"pre_gate_ms"`
	PostGateMS   int64  `json:"post_gate_ms"`
	StagingGitMS int64  `json:"staging_git_ms"`
	TotalMS      int64  `json:"total_ms"`
}

type cpuSummary struct {
	Gate       gateCPUSummary `json:"gate"`
	Lanes      []laneCPURow   `json:"lanes"`
	LanesTotal laneCPURow     `json:"lanes_total"`
}

func readCPUSummary(r *store.Reader, bounds performanceRange) (*cpuSummary, bool, error) {
	since := time.UnixMilli(0)
	until := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	if bounds.FromMS != nil {
		since = time.UnixMilli(*bounds.FromMS)
	}
	if bounds.ToMS != nil {
		until = time.UnixMilli(*bounds.ToMS)
	}
	telemetryPath := filepath.Join(filepath.Dir(r.StorePath()), "telemetry.db")
	laneCPUSamples, err := telemetry.ReadTelemetryWindow(context.Background(), telemetryPath, since, until, "drain.lane-cpu")
	if err != nil {
		return nil, false, err
	}
	fastGateSamples, err := telemetry.ReadTelemetryWindow(context.Background(), telemetryPath, since, until, "drain.fast-gate-timing")
	if err != nil {
		return nil, false, err
	}
	clause, args := bounds.predicate("ts", "ts")
	query := `SELECT kind, payload FROM events WHERE kind IN ('drain.fast-gate-timing', 'drain.heavy-progress', 'drain.lane-cpu')` + clause + ` ORDER BY seq ASC`
	rows, err := r.Query(query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	summary := &cpuSummary{
		Lanes:      []laneCPURow{},
		LanesTotal: laneCPURow{LaneID: "total"},
	}
	byLane := map[string]*laneCPURow{}
	var (
		preGateLaneMS    int64
		preGateLaneRuns  int
		postGateLaneMS   int64
		postGateLaneRuns int
		hasData          bool
	)

	for rows.Next() {
		var kind, raw string
		if err := rows.Scan(&kind, &raw); err != nil {
			return nil, false, err
		}
		switch kind {
		case "drain.fast-gate-timing":
			if len(fastGateSamples) > 0 {
				continue
			}
			var p struct {
				TotalCPUMS *int64 `json:"total_cpu_ms"`
			}
			if json.Unmarshal([]byte(raw), &p) == nil && p.TotalCPUMS != nil {
				summary.Gate.PreGateCPUMS += *p.TotalCPUMS
				summary.Gate.PreGateRuns++
				hasData = true
			}
		case "drain.heavy-progress":
			var p struct {
				Phase      string `json:"phase"`
				TotalCPUMS *int64 `json:"total_cpu_ms"`
			}
			if json.Unmarshal([]byte(raw), &p) == nil && p.Phase == "ended" && p.TotalCPUMS != nil {
				summary.Gate.PostGateCPUMS += *p.TotalCPUMS
				summary.Gate.PostGateRuns++
				hasData = true
			}
		case "drain.lane-cpu":
			if len(laneCPUSamples) > 0 {
				continue
			}
			var fact struct {
				LaneID    string `json:"lane_id"`
				Category  string `json:"category"`
				CPUTimeMS int64  `json:"cpu_time_ms"`
			}
			if json.Unmarshal([]byte(raw), &fact) != nil {
				continue
			}
			lane := fact.LaneID
			if lane == "" {
				lane = "unknown"
			}
			row, ok := byLane[lane]
			if !ok {
				row = &laneCPURow{LaneID: lane}
				byLane[lane] = row
			}
			ms := fact.CPUTimeMS
			if ms < 0 {
				ms = 0
			}
			switch fact.Category {
			case "agent":
				row.AgentMS += ms
			case "build":
				row.BuildMS += ms
			case "pre-gate":
				row.PreGateMS += ms
				preGateLaneMS += ms
				preGateLaneRuns++
			case "post-gate":
				row.PostGateMS += ms
				postGateLaneMS += ms
				postGateLaneRuns++
			case "staging/git":
				row.StagingGitMS += ms
			}
			row.TotalMS += ms
			hasData = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	for _, sample := range fastGateSamples {
		var p struct {
			TotalCPUMS *int64 `json:"total_cpu_ms"`
		}
		if json.Unmarshal([]byte(sample.Payload), &p) == nil && p.TotalCPUMS != nil {
			summary.Gate.PreGateCPUMS += *p.TotalCPUMS
			summary.Gate.PreGateRuns++
			hasData = true
		}
	}
	for _, sample := range laneCPUSamples {
		var fact struct {
			LaneID    string `json:"lane_id"`
			Category  string `json:"category"`
			CPUTimeMS int64  `json:"cpu_time_ms"`
		}
		if json.Unmarshal([]byte(sample.Payload), &fact) != nil {
			continue
		}
		lane := fact.LaneID
		if lane == "" {
			lane = "unknown"
		}
		row, ok := byLane[lane]
		if !ok {
			row = &laneCPURow{LaneID: lane}
			byLane[lane] = row
		}
		ms := fact.CPUTimeMS
		if ms < 0 {
			ms = 0
		}
		switch fact.Category {
		case "agent":
			row.AgentMS += ms
		case "build":
			row.BuildMS += ms
		case "pre-gate":
			row.PreGateMS += ms
			preGateLaneMS += ms
			preGateLaneRuns++
		case "post-gate":
			row.PostGateMS += ms
			postGateLaneMS += ms
			postGateLaneRuns++
		case "staging/git":
			row.StagingGitMS += ms
		}
		row.TotalMS += ms
		hasData = true
	}

	if summary.Gate.PreGateRuns == 0 && preGateLaneRuns > 0 {
		summary.Gate.PreGateCPUMS = preGateLaneMS
		summary.Gate.PreGateRuns = preGateLaneRuns
	}
	if summary.Gate.PostGateRuns == 0 && postGateLaneRuns > 0 {
		summary.Gate.PostGateCPUMS = postGateLaneMS
		summary.Gate.PostGateRuns = postGateLaneRuns
	}
	summary.Gate.TotalGateCPUMS = summary.Gate.PreGateCPUMS + summary.Gate.PostGateCPUMS
	if summary.Gate.TotalGateCPUMS > 0 {
		prePct := 100.0 * float64(summary.Gate.PreGateCPUMS) / float64(summary.Gate.TotalGateCPUMS)
		postPct := 100.0 * float64(summary.Gate.PostGateCPUMS) / float64(summary.Gate.TotalGateCPUMS)
		summary.Gate.PreGateSharePct = &prePct
		summary.Gate.PostGateSharePct = &postPct
	}
	if summary.Gate.PostGateCPUMS > 0 {
		ratio := float64(summary.Gate.PreGateCPUMS) / float64(summary.Gate.PostGateCPUMS)
		summary.Gate.PreToPostRatio = &ratio
	}

	lanes := make([]laneCPURow, 0, len(byLane))
	for _, row := range byLane {
		lanes = append(lanes, *row)
		summary.LanesTotal.AgentMS += row.AgentMS
		summary.LanesTotal.BuildMS += row.BuildMS
		summary.LanesTotal.PreGateMS += row.PreGateMS
		summary.LanesTotal.PostGateMS += row.PostGateMS
		summary.LanesTotal.StagingGitMS += row.StagingGitMS
		summary.LanesTotal.TotalMS += row.TotalMS
	}
	sort.Slice(lanes, func(i, j int) bool { return lanes[i].LaneID < lanes[j].LaneID })
	summary.Lanes = lanes
	return summary, hasData, nil
}

func (s *server) performanceCPUPayload(r *store.Reader, req *http.Request) (any, *apiFailure) {
	bounds, fail := parsePerformanceRange(req)
	if fail != nil {
		return nil, fail
	}
	summary, _, err := readCPUSummary(r, bounds)
	if err != nil {
		if isMissingTable(err) {
			return nil, failure(codeTableAbsent, "the store has no events table: no CPU measurements were recorded by this store's writer")
		}
		return nil, unreadable(err)
	}
	sysCPU, _ := readLatestSystemCPU(req.Context(), s.storePath)
	return struct {
		Range      performanceRange  `json:"range"`
		Gate       gateCPUSummary    `json:"gate"`
		Lanes      []laneCPURow      `json:"lanes"`
		LanesTotal laneCPURow        `json:"lanes_total"`
		SystemCPU  *systemCPUSummary `json:"system_cpu,omitempty"`
	}{bounds, summary.Gate, summary.Lanes, summary.LanesTotal, sysCPU}, nil
}
