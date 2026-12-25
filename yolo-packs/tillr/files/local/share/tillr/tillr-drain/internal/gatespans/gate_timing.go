package gatespans

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

const GateTimingFile = "gate.timing.jsonl"

// cpuSourceUnavailable marks a check whose accounted CPU time could not be measured; such a
// check contributes neither to total_cpu_ms nor to the slowest-CPU check.
const cpuSourceUnavailable = "unavailable"

const (
	GateExecutionRan    = "ran"
	GateExecutionReused = "reused"
	GateExecutionNotRun = "not-run"
)

// GateCheckMeasurement is an observation of the invocation, not a correctness verdict. In
// particular, a reused check's historic command duration is not its wall time here.
type GateCheckMeasurement struct {
	Execution    string          `json:"execution,omitempty"`
	WallMS       *int64          `json:"wall_ms,omitempty"`
	CPUTimeMS    *int64          `json:"cpu_time_ms,omitempty"`
	CPUSource    string          `json:"cpu_source,omitempty"`
	BudgetMS     *int            `json:"budget_ms,omitempty"`
	OverBudgetMS *int64          `json:"over_budget_ms,omitempty"`
	GoBuild      json.RawMessage `json:"go_build,omitempty"`
	// GoAffected carries go-affected's per-package and per-shard cached versus executed counts.
	GoAffected json.RawMessage `json:"go_affected,omitempty"`
	SelfSuite  json.RawMessage `json:"self_suite,omitempty"`
}

type FastGateTimingPayload struct {
	ItemID          string `json:"item_id"`
	RunID           string `json:"run_id"`
	WallMS          int64  `json:"wall_ms"`
	ExitCode        int    `json:"exit_code"`
	SlowestCheck    string `json:"slowest_check"`
	SlowestCheckMS  *int64 `json:"slowest_check_ms,omitempty"`
	TotalCPUMS      *int64 `json:"total_cpu_ms,omitempty"`
	SlowestCPUCheck string `json:"slowest_cpu_check,omitempty"`
	SlowestCPUMS    *int64 `json:"slowest_cpu_ms,omitempty"`
	Median20WallMS  *int64 `json:"median20_wall_ms,omitempty"`
	Median20CPUMS   *int64 `json:"median20_cpu_ms,omitempty"`
	QueueWaitMS     *int64 `json:"queue_wait_ms,omitempty"`
}

func RecordGateTiming(ctx context.Context, root, storePath, itemID, runID string, span drainmodel.StepSpan) {
	if root == "" || span.ExitCode == nil {
		return // no run directory or the program never started
	}
	dir := drainmodel.RunDir(root, runID)
	checks := ReadGateTimingChecks(dir, span)
	var totalCPUMS int64
	var hasCPU bool
	var slowestCheck = "unmeasured"
	var slowestCheckMS *int64
	var slowestCPUCheck string
	var slowestCPUMS *int64
	for id, m := range checks {
		if m.Execution != GateExecutionRan {
			continue
		}
		if m.WallMS != nil {
			if slowestCheckMS == nil || *m.WallMS > *slowestCheckMS ||
				(*m.WallMS == *slowestCheckMS && id < slowestCheck) {
				slowestCheck, slowestCheckMS = id, m.WallMS
			}
		}
		if m.CPUTimeMS != nil && *m.CPUTimeMS >= 0 && m.CPUSource != cpuSourceUnavailable {
			totalCPUMS += *m.CPUTimeMS
			hasCPU = true
			if slowestCPUMS == nil || *m.CPUTimeMS > *slowestCPUMS ||
				(*m.CPUTimeMS == *slowestCPUMS && id < slowestCPUCheck) {
				slowestCPUCheck, slowestCPUMS = id, m.CPUTimeMS
			}
		}
	}
	observation := struct {
		RunID       string                          `json:"run_id"`
		ExecutionID string                          `json:"gate_execution_id"`
		WallMS      *int64                          `json:"wall_ms,omitempty"`
		TotalCPUMS  *int64                          `json:"total_cpu_ms,omitempty"`
		QueueWaitMS *int64                          `json:"queue_wait_ms,omitempty"`
		ExitCode    int                             `json:"exit_code"`
		Checks      map[string]GateCheckMeasurement `json:"checks"`
	}{RunID: runID, ExecutionID: rand.Text(), QueueWaitMS: span.QueueWaitMS, ExitCode: *span.ExitCode, Checks: checks}
	if ms := span.FinishedAtMS - span.StartedAtMS; ms >= 0 {
		observation.WallMS = &ms
	}
	if hasCPU {
		observation.TotalCPUMS = &totalCPUMS
	}
	if err := drainmodel.AppendRunLine(root, runID, GateTimingFile, observation); err != nil {
		fmt.Fprintf(os.Stderr, "drain: could not record fast gate timing for %s: %v\n", runID, err)
		return
	}
	if observation.WallMS == nil || storePath == "" {
		return
	}
	p := FastGateTimingPayload{
		ItemID: itemID, RunID: runID, WallMS: *observation.WallMS, ExitCode: observation.ExitCode,
		SlowestCheck: slowestCheck, SlowestCheckMS: slowestCheckMS,
		TotalCPUMS: observation.TotalCPUMS, SlowestCPUCheck: slowestCPUCheck, SlowestCPUMS: slowestCPUMS,
		QueueWaitMS: span.QueueWaitMS,
	}
	if err := AppendFastGateTiming(ctx, storePath, p, time.UnixMilli(span.FinishedAtMS)); err != nil {
		// A measurement is not a judgment: keep the file and the gate outcome.
		fmt.Fprintf(os.Stderr, "drain: could not publish fast gate timing for %s: %v\n", runID, err)
		return
	}
	if policy, _, err := testbudgets.ReadRepo(root); err == nil && policy.Present && policy.Drift.FileMaintenanceItem {
		if _, derr := EvaluateSlowCheckDrift(ctx, root, storePath, runID, policy, time.UnixMilli(span.FinishedAtMS)); derr != nil {
			fmt.Fprintf(os.Stderr, "drain: could not evaluate slow-check drift for %s: %v\n", runID, derr)
		}
	}
}

func AppendFastGateTiming(ctx context.Context, path string, p FastGateTimingPayload, at time.Time) error {
	median, err := medianFastGateTiming(ctx, path, p.WallMS)
	if err != nil {
		return err
	}
	p.Median20WallMS = median
	cpuMedian, err := medianFastGateCPU(ctx, path, p.TotalCPUMS)
	if err != nil {
		return err
	}
	p.Median20CPUMS = cpuMedian
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = telemetrydb.AppendSample(ctx, path, telemetrydb.Sample{
		TS:         at.UnixMilli(),
		Kind:       storelog.FastGateTimingKind,
		ObjectType: "run",
		ObjectID:   p.RunID,
		SubjectKey: p.RunID,
		Payload:    body,
	})
	return err
}

func medianFastGateTiming(ctx context.Context, path string, wallMS int64) (*int64, error) {
	r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(path))
	if err != nil {
		return nil, err
	}
	samples, err := r.ReadByKind(ctx, storelog.FastGateTimingKind)
	_ = r.Close()
	if err != nil {
		return nil, err
	}
	if len(samples) > 0 {
		return medianFastGateTimingWindow(wallMS, recentFastGateWalls(samples, 19)), nil
	}

	s, err := store.OpenRead(ctx, path)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var median *int64
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		median, err = medianFastGateTimingFromEvents(r, wallMS)
		return err
	}); err != nil {
		return nil, err
	}
	return median, nil
}

func recentFastGateWalls(samples []telemetrydb.Sample, limit int) []int64 {
	if len(samples) > limit {
		samples = samples[len(samples)-limit:]
	}
	walls := make([]int64, 0, len(samples))
	for i := len(samples) - 1; i >= 0; i-- {
		var p FastGateTimingPayload
		if json.Unmarshal(samples[i].Payload, &p) == nil {
			walls = append(walls, p.WallMS)
		}
	}
	return walls
}

func medianFastGateTimingWindow(wallMS int64, previous []int64) *int64 {
	window := make([]int64, 1, len(previous)+1)
	window[0] = wallMS
	window = append(window, previous...)
	if len(window) < 20 {
		return nil
	}
	slices.Sort(window)
	median := window[9] + (window[10]-window[9])/2
	return &median
}

func MedianFastGateTiming(tx *store.Tx, wallMS int64) (*int64, error) {
	return medianFastGateTimingFromEvents(tx.Reader(), wallMS)
}

func medianFastGateTimingFromEvents(r *store.Reader, wallMS int64) (*int64, error) {
	rows, err := r.Query(`SELECT json_extract(payload, '$.wall_ms')
		FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 19`, storelog.FastGateTimingKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var walls []int64
	for rows.Next() {
		var ms int64
		if err := rows.Scan(&ms); err != nil {
			return nil, err
		}
		walls = append(walls, ms)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return medianFastGateTimingWindow(wallMS, walls), nil
}

// medianFastGateCPU returns the floored middle-pair median over the current run's accounted
// total_cpu_ms and the newest 19 prior CPU-measured runs. A current run without a nonnegative
// measurement, or fewer than 19 prior measured runs, yields nil; unmeasured prior runs are
// skipped, never substituted with wall time or zero.
func medianFastGateCPU(ctx context.Context, path string, totalCPUMS *int64) (*int64, error) {
	if totalCPUMS == nil || *totalCPUMS < 0 {
		return nil, nil
	}
	r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(path))
	if err != nil {
		return nil, err
	}
	samples, err := r.ReadByKind(ctx, storelog.FastGateTimingKind)
	_ = r.Close()
	if err != nil {
		return nil, err
	}
	if len(samples) > 0 {
		return medianFastGateTimingWindow(*totalCPUMS, recentFastGateCPUs(samples, 19)), nil
	}

	s, err := store.OpenRead(ctx, path)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var median *int64
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		median, err = medianFastGateCPUFromEvents(r, *totalCPUMS)
		return err
	}); err != nil {
		return nil, err
	}
	return median, nil
}

func recentFastGateCPUs(samples []telemetrydb.Sample, limit int) []int64 {
	cpus := make([]int64, 0, limit)
	for i := len(samples) - 1; i >= 0 && len(cpus) < limit; i-- {
		var p FastGateTimingPayload
		if json.Unmarshal(samples[i].Payload, &p) != nil || p.TotalCPUMS == nil || *p.TotalCPUMS < 0 {
			continue
		}
		cpus = append(cpus, *p.TotalCPUMS)
	}
	return cpus
}

func medianFastGateCPUFromEvents(r *store.Reader, totalCPUMS int64) (*int64, error) {
	rows, err := r.Query(`SELECT json_extract(payload, '$.total_cpu_ms')
		FROM events WHERE kind = ? AND json_extract(payload, '$.total_cpu_ms') IS NOT NULL
		AND json_extract(payload, '$.total_cpu_ms') >= 0 ORDER BY seq DESC LIMIT 19`, storelog.FastGateTimingKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cpus []int64
	for rows.Next() {
		var ms int64
		if err := rows.Scan(&ms); err != nil {
			return nil, err
		}
		cpus = append(cpus, ms)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return medianFastGateTimingWindow(totalCPUMS, cpus), nil
}

// ReadGateTimingChecks reads per-check execution and wall timing from gate handoffs.
// The outer final verdict is accepted only when it was written during this invocation;
// wrapper-only IDs remain excluded from the per-check measurements.
func ReadGateTimingChecks(dir string, gateSpans ...drainmodel.StepSpan) map[string]GateCheckMeasurement {
	return ReadGateTimingChecksWith(dir, nil, gateSpans...)
}

// ReadGateTimingChecksWith is ReadGateTimingChecks using classify when non-nil.
func ReadGateTimingChecksWith(dir string, classify func(checkresult.Observation) checkresult.Result, gateSpans ...drainmodel.StepSpan) map[string]GateCheckMeasurement {
	if classify == nil {
		classify = drainmodel.ClassifyCheck
	}
	var gateSpan drainmodel.StepSpan
	if len(gateSpans) > 0 {
		gateSpan = gateSpans[0]
	}
	unfinishedWallMS := func(startedAtMS int64) *int64 {
		if startedAtMS <= 0 || gateSpan.FinishedAtMS <= 0 || gateSpan.FinishedAtMS < gateSpan.StartedAtMS {
			return nil
		}
		if gateSpan.StartedAtMS > 0 && startedAtMS < gateSpan.StartedAtMS {
			return nil
		}
		ms := gateSpan.FinishedAtMS - startedAtMS
		if ms < 0 {
			ms = 0
		}
		return &ms
	}
	checks := map[string]GateCheckMeasurement{}
	add := func(id string, m GateCheckMeasurement) {
		if id == "" || id == "plan" || strings.HasPrefix(id, "gate:") {
			return
		}
		prev, seen := checks[id]
		// A skip in one phase must not mask execution or reuse in the other.
		if !seen || (prev.Execution == "" && m.Execution != "") ||
			(prev.Execution == GateExecutionNotRun && (m.Execution == GateExecutionRan || m.Execution == GateExecutionReused)) {
			checks[id] = m
		} else if prev.Execution == m.Execution {
			if prev.WallMS == nil {
				prev.WallMS = m.WallMS
			}
			if prev.CPUTimeMS == nil {
				prev.CPUTimeMS = m.CPUTimeMS
			}
			if prev.CPUSource == "" {
				prev.CPUSource = m.CPUSource
			}
			if prev.BudgetMS == nil {
				prev.BudgetMS = m.BudgetMS
			}
			if prev.OverBudgetMS == nil {
				prev.OverBudgetMS = m.OverBudgetMS
			}
			if len(prev.GoBuild) == 0 {
				prev.GoBuild = m.GoBuild
			}
			if len(prev.GoAffected) == 0 {
				prev.GoAffected = m.GoAffected
			}
			if len(prev.SelfSuite) == 0 {
				prev.SelfSuite = m.SelfSuite
			}
			checks[id] = prev
		}
	}
	type check struct {
		ID string `json:"check_id"`
		GateCheckMeasurement
		Result        string          `json:"result"`
		Memory        string          `json:"memory"`
		WallMSJSON    json.RawMessage `json:"wall_ms"`
		DurationMS    *int64          `json:"duration_ms"`
		StartUnixNano int64           `json:"start_unix_nano"`
		EndUnixNano   int64           `json:"end_unix_nano"`
	}
	readVerdictChecks := func(name string, requireFresh, fillOnly bool) {
		path := filepath.Join(dir, name)
		if requireFresh {
			if gateSpan.StartedAtMS <= 0 || gateSpan.FinishedAtMS < gateSpan.StartedAtMS {
				return
			}
			info, err := os.Stat(path)
			if err != nil || info.ModTime().UnixMilli() < gateSpan.StartedAtMS || info.ModTime().UnixMilli() > gateSpan.FinishedAtMS {
				return
			}
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return
		}
		var verdict struct {
			Payload struct {
				Checks     []check `json:"checks"`
				FastTiming struct {
					Checks []check `json:"checks"`
				} `json:"fast_timing"`
			} `json:"payload"`
		}
		if json.Unmarshal(body, &verdict) != nil {
			return
		}
		// A landing-tier stall can replace the fast verdict with a bare
		// payload envelope and attach the original phase under fast_timing.
		for _, group := range [][]check{verdict.Payload.FastTiming.Checks, verdict.Payload.Checks} {
			for _, c := range group {
				if fillOnly {
					if _, exists := checks[c.ID]; exists {
						continue
					}
				}
				m := c.GateCheckMeasurement
				if len(c.WallMSJSON) > 0 && string(c.WallMSJSON) != "null" {
					var wallMS int64
					if json.Unmarshal(c.WallMSJSON, &wallMS) == nil {
						m.WallMS = &wallMS
					}
				}
				if m.Execution == "" {
					memRes := classify(checkresult.Observation{
						Check:  c.ID,
						Source: checkresult.ResultWord,
						Word:   c.Memory,
					})
					res := classify(checkresult.Observation{
						Check:  c.ID,
						Source: checkresult.ResultWord,
						Word:   c.Result,
					})
					switch {
					case (memRes.Outcome == checkresult.Pass && memRes.Detail == checkresult.DetailRemembered) ||
						(res.Outcome == checkresult.Pass && res.Detail == checkresult.DetailRemembered):
						m.Execution = GateExecutionReused
					case res.Outcome == checkresult.Unavailable && res.Detail == checkresult.DetailSkipped:
						m.Execution = GateExecutionNotRun
					case (res.Outcome == checkresult.Pass && res.Detail == checkresult.DetailPassed) || res.Outcome == checkresult.Fail:
						m.Execution = GateExecutionRan
					case c.StartUnixNano > 0 && c.EndUnixNano <= 0:
						m.Execution = GateExecutionRan
					}
				}
				if m.Execution == GateExecutionRan && m.WallMS == nil {
					switch {
					case c.StartUnixNano > 0 && c.EndUnixNano <= 0:
						m.WallMS = unfinishedWallMS(c.StartUnixNano / int64(time.Millisecond))
					case len(c.WallMSJSON) == 0 && c.DurationMS != nil && *c.DurationMS >= 0 &&
						!(c.StartUnixNano > 0 && c.EndUnixNano < c.StartUnixNano):
						ms := *c.DurationMS
						m.WallMS = &ms
					}
				}
				if m.Execution != GateExecutionRan {
					m.CPUTimeMS = nil
					m.CPUSource = ""
					m.BudgetMS = nil
					m.OverBudgetMS = nil
				}
				add(c.ID, m)
			}
		}
	}
	readVerdictChecks(GateFastVerdictFile, false, false)
	var spans GateSpansFile
	if body, err := os.ReadFile(filepath.Join(dir, GateSpansFileName)); err == nil && json.Unmarshal(body, &spans) == nil {
		for _, span := range spans.CheckSpans {
			attrs := struct {
				GateCheckMeasurement
				Cached bool `json:"cached"`
			}{}
			var hasWallMS bool
			if span.AttributesJSON != "" {
				if json.Unmarshal([]byte(span.AttributesJSON), &attrs) != nil {
					continue
				}
				var raw map[string]json.RawMessage
				if json.Unmarshal([]byte(span.AttributesJSON), &raw) == nil {
					_, hasWallMS = raw["wall_ms"]
				}
			}
			if attrs.Execution == "" {
				res := classify(checkresult.Observation{
					Check:  span.CheckID,
					Source: checkresult.CheckSpan,
					Word:   span.Status,
				})
				switch {
				case attrs.Cached || (res.Outcome == checkresult.Pass && res.Detail == checkresult.DetailCached):
					attrs.Execution = GateExecutionReused
				case res.Outcome == checkresult.Unknown && res.Detail == checkresult.DetailNotRun:
					attrs.Execution = GateExecutionNotRun
				case span.StartNS > 0:
					attrs.Execution = GateExecutionRan
				}
			}
			// Only fall back to span timestamps when wall_ms was not emitted at all
			// (for example, a judging program that reports no wall time) and the
			// span actually advanced past its start; an unfinished span can have its
			// end copied from its start, which is not a measured zero.
			if attrs.WallMS == nil && !hasWallMS && attrs.Execution == GateExecutionRan && span.StartNS > 0 {
				if span.EndNS > span.StartNS {
					ms := (span.EndNS - span.StartNS) / int64(time.Millisecond)
					attrs.WallMS = &ms
				} else if span.EndNS <= 0 {
					attrs.WallMS = unfinishedWallMS(span.StartNS / int64(time.Millisecond))
				}
			}
			if attrs.Execution != GateExecutionRan {
				attrs.CPUTimeMS = nil
				attrs.CPUSource = ""
				attrs.BudgetMS = nil
				attrs.OverBudgetMS = nil
			}
			add(span.CheckID, attrs.GateCheckMeasurement)
		}
		for _, id := range spans.ReusedChecks {
			add(id, GateCheckMeasurement{Execution: "reused", WallMS: spans.ReusedWallMS[id]})
		}
		for _, id := range spans.NotRunChecks {
			add(id, GateCheckMeasurement{Execution: "not-run"})
		}
		for _, skip := range spans.SkippedChecks {
			if ran := skip.ExecutedCheck; ran != nil {
				add(ran.CheckID, ran.GateCheckMeasurement)
			} else {
				add(skip.CheckID, GateCheckMeasurement{Execution: "not-run"})
			}
		}
	}

	type checkTimingLine struct {
		CheckID      string `json:"check_id"`
		StartedAtMS  int64  `json:"started_at_ms"`
		FinishedAtMS *int64 `json:"finished_at_ms"`
	}
	for _, rel := range []string{filepath.Join("change-logs", GateChecksFile), GateChecksFile} {
		raw, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			continue
		}
		type partialCheck struct {
			startedAtMS  int64
			finishedAtMS *int64
		}
		var order []string
		byID := map[string]partialCheck{}
		for _, line := range bytes.Split(raw, []byte("\n")) {
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			var entry checkTimingLine
			if json.Unmarshal(line, &entry) != nil || entry.CheckID == "" {
				continue
			}
			p, seen := byID[entry.CheckID]
			if !seen {
				order = append(order, entry.CheckID)
			}
			if entry.StartedAtMS > 0 && (p.startedAtMS == 0 || entry.StartedAtMS < p.startedAtMS) {
				p.startedAtMS = entry.StartedAtMS
			}
			if entry.FinishedAtMS != nil && (p.finishedAtMS == nil || *entry.FinishedAtMS >= *p.finishedAtMS) {
				fin := *entry.FinishedAtMS
				p.finishedAtMS = &fin
			}
			byID[entry.CheckID] = p
		}
		for _, id := range order {
			p := byID[id]
			if p.startedAtMS <= 0 {
				continue
			}
			var wallMS *int64
			if p.finishedAtMS != nil {
				if ms := *p.finishedAtMS - p.startedAtMS; ms >= 0 {
					wallMS = &ms
				}
			} else {
				wallMS = unfinishedWallMS(p.startedAtMS)
			}
			add(id, GateCheckMeasurement{Execution: GateExecutionRan, WallMS: wallMS})
		}
	}
	// Custom gate programs may emit only the final verdict. Dedicated timing handoffs
	// take precedence; the final verdict fills only checks that those handoffs omitted.
	readVerdictChecks(storelog.GateVerdictRecord, true, true)
	return checks
}
