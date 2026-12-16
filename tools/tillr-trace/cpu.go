package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/telemetry"
)

// GateCPUSummary compares load-invariant CPU time spent on pre-gates vs. post-gates.
type GateCPUSummary struct {
	PreGateCPUMS     int64    `json:"pre_gate_cpu_ms"`
	PostGateCPUMS    int64    `json:"post_gate_cpu_ms"`
	TotalGateCPUMS   int64    `json:"total_gate_cpu_ms"`
	PreGateRuns      int      `json:"pre_gate_runs"`
	PostGateRuns     int      `json:"post_gate_runs"`
	PreGateSharePct  *float64 `json:"pre_gate_share_pct"`
	PostGateSharePct *float64 `json:"post_gate_share_pct"`
	PreToPostRatio   *float64 `json:"pre_to_post_ratio"`
}

// LaneCPUSummaryRow holds per-lane CPU milliseconds broken down by activity category.
type LaneCPUSummaryRow struct {
	LaneID       string `json:"lane_id"`
	AgentMS      int64  `json:"agent_ms"`
	BuildMS      int64  `json:"build_ms"`
	PreGateMS    int64  `json:"pre_gate_ms"`
	PostGateMS   int64  `json:"post_gate_ms"`
	StagingGitMS int64  `json:"staging_git_ms"`
	TotalMS      int64  `json:"total_ms"`
}

// CPUReport is the JSON and table output for `tillr-trace cpu`.
type CPUReport struct {
	Since         string              `json:"since,omitempty"`
	RunsRequested int                 `json:"runs_requested"`
	GateCPU       GateCPUSummary      `json:"gate_cpu"`
	Lanes         []LaneCPUSummaryRow `json:"lanes"`
	LanesTotal    LaneCPUSummaryRow   `json:"lanes_total"`
	Sources       []string            `json:"sources"`
}

type laneCPUFactRecord struct {
	LaneID       string `json:"lane_id"`
	RunID        string `json:"run_id,omitempty"`
	ItemID       string `json:"item_id,omitempty"`
	Category     string `json:"category"`
	Step         string `json:"step"`
	CPUTimeMS    int64  `json:"cpu_time_ms"`
	CPUSource    string `json:"cpu_source"`
	FinishedAtMS int64  `json:"finished_at_ms,omitempty"`
}

func finalizeGateCPUSummary(g *GateCPUSummary) {
	g.TotalGateCPUMS = g.PreGateCPUMS + g.PostGateCPUMS
	if g.TotalGateCPUMS > 0 {
		prePct := 100.0 * float64(g.PreGateCPUMS) / float64(g.TotalGateCPUMS)
		postPct := 100.0 * float64(g.PostGateCPUMS) / float64(g.TotalGateCPUMS)
		g.PreGateSharePct = &prePct
		g.PostGateSharePct = &postPct
	}
	if g.PostGateCPUMS > 0 {
		ratio := float64(g.PreGateCPUMS) / float64(g.PostGateCPUMS)
		g.PreToPostRatio = &ratio
	}
}

func addLaneCPUFact(byLane map[string]*LaneCPUSummaryRow, fact laneCPUFactRecord) {
	lane := fact.LaneID
	if lane == "" {
		lane = "unknown"
	}
	row, ok := byLane[lane]
	if !ok {
		row = &LaneCPUSummaryRow{LaneID: lane}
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
	case "post-gate":
		row.PostGateMS += ms
	case "staging/git":
		row.StagingGitMS += ms
	}
	row.TotalMS += ms
}

func buildLaneCPURows(byLane map[string]*LaneCPUSummaryRow) ([]LaneCPUSummaryRow, LaneCPUSummaryRow) {
	rows := make([]LaneCPUSummaryRow, 0, len(byLane))
	total := LaneCPUSummaryRow{LaneID: "total"}
	for _, r := range byLane {
		rows = append(rows, *r)
		total.AgentMS += r.AgentMS
		total.BuildMS += r.BuildMS
		total.PreGateMS += r.PreGateMS
		total.PostGateMS += r.PostGateMS
		total.StagingGitMS += r.StagingGitMS
		total.TotalMS += r.TotalMS
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].LaneID < rows[j].LaneID })
	return rows, total
}

func qCPU(storePath, loopDir string, runsN int, since string) (CPUReport, error) {
	report := CPUReport{
		Since:         since,
		RunsRequested: runsN,
		Lanes:         []LaneCPUSummaryRow{},
		LanesTotal:    LaneCPUSummaryRow{LaneID: "total"},
		Sources:       []string{},
	}

	var sinceMS *int64
	if since != "" {
		t, err := time.Parse(time.RFC3339Nano, since)
		if err != nil {
			t, err = time.Parse(time.RFC3339, since)
			if err != nil {
				return report, fmt.Errorf("invalid --since timestamp %q: %w", since, err)
			}
		}
		ms := t.UTC().UnixMilli()
		sinceMS = &ms
	}

	if loopDir == "" && storePath != "" {
		loopDir = filepath.Join(filepath.Dir(storePath), "loop")
	}

	byLane := map[string]*LaneCPUSummaryRow{}
	telemetrySince := time.UnixMilli(0)
	if sinceMS != nil {
		telemetrySince = time.UnixMilli(*sinceMS)
	}
	var laneCPUSamples, fastGateSamples []telemetry.Sample
	if storePath != "" {
		var err error
		telemetryPath := filepath.Join(filepath.Dir(storePath), "telemetry.db")
		laneCPUSamples, err = telemetry.ReadTelemetryWindow(context.Background(), telemetryPath, telemetrySince, time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC), "drain.lane-cpu")
		if err != nil {
			return report, err
		}
		fastGateSamples, err = telemetry.ReadTelemetryWindow(context.Background(), telemetryPath, telemetrySince, time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC), "drain.fast-gate-timing")
		if err != nil {
			return report, err
		}
	}
	var (
		preGateLaneMS    int64
		preGateLaneRuns  int
		postGateLaneMS   int64
		postGateLaneRuns int
		usedStore        bool
	)

	st := openStore(storePath)
	defer st.Close()
	if st.DB != nil && st.Tables["events"] {
		var allowedRuns map[string]bool
		if runsN > 0 && st.Tables["runs"] {
			allowedRuns = map[string]bool{}
			rRows, err := st.DB.Query(`SELECT run_id FROM runs ORDER BY COALESCE(started_at, 0) DESC, run_id DESC LIMIT ?`, runsN)
			if err == nil {
				for rRows.Next() {
					var rid string
					if rRows.Scan(&rid) == nil && rid != "" {
						allowedRuns[rid] = true
					}
				}
				rRows.Close()
			}
		}

		query := `SELECT kind, ts, payload FROM events WHERE kind IN ('drain.fast-gate-timing', 'drain.heavy-progress', 'drain.lane-cpu')`
		var args []any
		if sinceMS != nil {
			query += ` AND ts >= ?`
			args = append(args, *sinceMS)
		}
		query += ` ORDER BY seq ASC`

		rows, err := st.DB.Query(query, args...)
		if err != nil {
			return report, err
		}
		defer rows.Close()

		for rows.Next() {
			var kind string
			var ts int64
			var raw string
			if err := rows.Scan(&kind, &ts, &raw); err != nil {
				return report, err
			}
			switch kind {
			case "drain.fast-gate-timing":
				if len(fastGateSamples) > 0 {
					continue
				}
				var p struct {
					RunID      string `json:"run_id"`
					TotalCPUMS *int64 `json:"total_cpu_ms"`
				}
				if json.Unmarshal([]byte(raw), &p) != nil {
					continue
				}
				if allowedRuns != nil && p.RunID != "" && !allowedRuns[p.RunID] {
					continue
				}
				if p.TotalCPUMS != nil {
					report.GateCPU.PreGateCPUMS += *p.TotalCPUMS
					report.GateCPU.PreGateRuns++
					usedStore = true
				}
			case "drain.heavy-progress":
				var p struct {
					Phase      string `json:"phase"`
					TotalCPUMS *int64 `json:"total_cpu_ms"`
				}
				if json.Unmarshal([]byte(raw), &p) != nil || p.Phase != "ended" {
					continue
				}
				if p.TotalCPUMS != nil {
					report.GateCPU.PostGateCPUMS += *p.TotalCPUMS
					report.GateCPU.PostGateRuns++
					usedStore = true
				}
			case "drain.lane-cpu":
				if len(laneCPUSamples) > 0 {
					continue
				}
				var fact laneCPUFactRecord
				if json.Unmarshal([]byte(raw), &fact) != nil {
					continue
				}
				if allowedRuns != nil && fact.RunID != "" && !allowedRuns[fact.RunID] {
					continue
				}
				addLaneCPUFact(byLane, fact)
				if fact.Category == "pre-gate" {
					preGateLaneMS += fact.CPUTimeMS
					preGateLaneRuns++
				} else if fact.Category == "post-gate" {
					postGateLaneMS += fact.CPUTimeMS
					postGateLaneRuns++
				}
				usedStore = true
			}
		}
		if err := rows.Err(); err != nil {
			return report, err
		}
		for _, sample := range fastGateSamples {
			var p struct {
				RunID      string `json:"run_id"`
				TotalCPUMS *int64 `json:"total_cpu_ms"`
			}
			if json.Unmarshal([]byte(sample.Payload), &p) != nil {
				continue
			}
			if allowedRuns != nil && p.RunID != "" && !allowedRuns[p.RunID] {
				continue
			}
			if p.TotalCPUMS != nil {
				report.GateCPU.PreGateCPUMS += *p.TotalCPUMS
				report.GateCPU.PreGateRuns++
				usedStore = true
			}
		}
		for _, sample := range laneCPUSamples {
			var fact laneCPUFactRecord
			if json.Unmarshal([]byte(sample.Payload), &fact) != nil {
				continue
			}
			if allowedRuns != nil && fact.RunID != "" && !allowedRuns[fact.RunID] {
				continue
			}
			addLaneCPUFact(byLane, fact)
			if fact.Category == "pre-gate" {
				preGateLaneMS += fact.CPUTimeMS
				preGateLaneRuns++
			} else if fact.Category == "post-gate" {
				postGateLaneMS += fact.CPUTimeMS
				postGateLaneRuns++
			}
			usedStore = true
		}
		if usedStore {
			report.Sources = append(report.Sources, "store")
		}
	}

	if !usedStore && loopDir != "" {
		if entries, err := os.ReadDir(loopDir); err == nil {
			var runDirs []string
			for _, e := range entries {
				if e.IsDir() && strings.HasPrefix(e.Name(), "run-") {
					runDirs = append(runDirs, filepath.Join(loopDir, e.Name()))
				}
			}
			sort.Sort(sort.Reverse(sort.StringSlice(runDirs)))
			if runsN > 0 && len(runDirs) > runsN {
				runDirs = runDirs[:runsN]
			}
			usedArtifacts := false
			for _, dir := range runDirs {
				if scanGateTimingCPU(filepath.Join(dir, "gate.timing.jsonl"), &report.GateCPU) {
					usedArtifacts = true
				}
				if scanLaneCPUFile(filepath.Join(dir, "lane.cpu.jsonl"), sinceMS, byLane, &preGateLaneMS, &preGateLaneRuns, &postGateLaneMS, &postGateLaneRuns) {
					usedArtifacts = true
				}
			}
			if usedArtifacts {
				report.Sources = append(report.Sources, "loop_artifacts")
			}
		}
	}

	if report.GateCPU.PreGateRuns == 0 && preGateLaneRuns > 0 {
		report.GateCPU.PreGateCPUMS = preGateLaneMS
		report.GateCPU.PreGateRuns = preGateLaneRuns
	}
	if report.GateCPU.PostGateRuns == 0 && postGateLaneRuns > 0 {
		report.GateCPU.PostGateCPUMS = postGateLaneMS
		report.GateCPU.PostGateRuns = postGateLaneRuns
	}
	finalizeGateCPUSummary(&report.GateCPU)
	report.Lanes, report.LanesTotal = buildLaneCPURows(byLane)
	return report, nil
}

func scanGateTimingCPU(path string, gate *GateCPUSummary) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	used := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var obs struct {
			TotalCPUMS *int64 `json:"total_cpu_ms"`
		}
		if json.Unmarshal([]byte(line), &obs) == nil && obs.TotalCPUMS != nil {
			gate.PreGateCPUMS += *obs.TotalCPUMS
			gate.PreGateRuns++
			used = true
		}
	}
	return used
}

func scanLaneCPUFile(path string, sinceMS *int64, byLane map[string]*LaneCPUSummaryRow, preMS *int64, preRuns *int, postMS *int64, postRuns *int) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	used := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var fact laneCPUFactRecord
		if json.Unmarshal([]byte(line), &fact) != nil {
			continue
		}
		if sinceMS != nil && fact.FinishedAtMS > 0 && fact.FinishedAtMS < *sinceMS {
			continue
		}
		addLaneCPUFact(byLane, fact)
		if fact.Category == "pre-gate" {
			*preMS += fact.CPUTimeMS
			*preRuns++
		} else if fact.Category == "post-gate" {
			*postMS += fact.CPUTimeMS
			*postRuns++
		}
		used = true
	}
	return used
}
