package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SlowUnreadable records a missing, unreadable, or corrupt sidecar encountered
// while assembling a slowness report.
type SlowUnreadable struct {
	RunID    string `json:"run_id,omitempty"`
	Artifact string `json:"artifact"`
	Path     string `json:"path,omitempty"`
	State    string `json:"state"`
	Detail   string `json:"detail"`
}

// SlowPhaseEntry is one ordered drain phase in a single run.
type SlowPhaseEntry struct {
	Phase        string  `json:"phase"`
	WallMS       int64   `json:"wall_ms"`
	SharePct     float64 `json:"share_pct"`
	ExitCode     *int    `json:"exit_code"`
	StartedAtMS  int64   `json:"started_at_ms,omitempty"`
	FinishedAtMS int64   `json:"finished_at_ms,omitempty"`
}

// SlowBudget mirrors the advisory budget block from gate.slowness-profile.json.
type SlowBudget struct {
	CPUBudgetMS      *int64 `json:"cpu_budget_ms,omitempty"`
	WallTargetMS     *int64 `json:"wall_target_ms,omitempty"`
	OverCPUBudgetMS  *int64 `json:"over_cpu_budget_ms,omitempty"`
	OverWallTargetMS *int64 `json:"over_wall_target_ms,omitempty"`
}

// SlowTestEntry mirrors one top_tests entry from gate.slowness-profile.json.
type SlowTestEntry struct {
	Package   string `json:"package"`
	Test      string `json:"test"`
	ElapsedMS int64  `json:"elapsed_ms"`
	Parallel  bool   `json:"parallel"`
	Cached    bool   `json:"cached"`
	Shard     *int   `json:"shard,omitempty"`
}

// SlowParallelism mirrors parallelism counts from gate.slowness-profile.json.
type SlowParallelism struct {
	TotalTests          int `json:"total_tests"`
	ParallelTests       int `json:"parallel_tests"`
	SerialTests         int `json:"serial_tests"`
	PauseEventsSeen     int `json:"pause_events_seen"`
	RunnerParallelLimit int `json:"runner_parallel_limit"`
}

// SlowSubprocessBuild mirrors test_subprocess_builds from gate.slowness-profile.json.
type SlowSubprocessBuild struct {
	File  string `json:"file"`
	Test  string `json:"test"`
	Count int    `json:"count"`
}

// SlowBuilds mirrors builds counts from gate.slowness-profile.json.
type SlowBuilds struct {
	GoBuildInvocations   int                   `json:"go_build_invocations"`
	CachedPackages       int                   `json:"cached_packages"`
	UncachedPackages     int                   `json:"uncached_packages"`
	TestSubprocessBuilds []SlowSubprocessBuild `json:"test_subprocess_builds"`
}

// SlowStructuralFinding mirrors structural_findings from gate.slowness-profile.json.
type SlowStructuralFinding struct {
	Rule     string `json:"rule"`
	File     string `json:"file"`
	Symbol   string `json:"symbol"`
	Severity string `json:"severity"`
	Detail   string `json:"detail"`
}

// SlowGateCheck is the joined per-check view in single-run mode.
type SlowGateCheck struct {
	CheckID             string                  `json:"check_id"`
	Execution           string                  `json:"execution"`
	Result              string                  `json:"result"`
	WallMS              int64                   `json:"wall_ms"`
	CPUTimeMS           int64                   `json:"cpu_time_ms"`
	CPUSource           string                  `json:"cpu_source"`
	CPUUtilizationRatio *float64                `json:"cpu_utilization_ratio,omitempty"`
	Budget              SlowBudget              `json:"budget"`
	TopTests            []SlowTestEntry         `json:"top_tests"`
	Parallelism         SlowParallelism         `json:"parallelism"`
	Builds              SlowBuilds              `json:"builds"`
	StructuralFindings  []SlowStructuralFinding `json:"structural_findings"`
}

// SlowBottleneck is one ranked slowness contributor in single-run mode.
type SlowBottleneck struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	CheckID   string `json:"check_id,omitempty"`
	Phase     string `json:"phase,omitempty"`
	WallMS    int64  `json:"wall_ms,omitempty"`
	CPUTimeMS *int64 `json:"cpu_time_ms,omitempty"`
	Count     int    `json:"count,omitempty"`
	Detail    string `json:"detail"`
}

// SlowProcSummary summarizes proc-exec.jsonl for a single run.
type SlowProcSummary struct {
	TotalProcs      int   `json:"total_procs"`
	TotalDurationMS int64 `json:"total_duration_ms"`
	GoBuilds        int   `json:"go_builds"`
}

// SlowRunReport is the JSON output for `tillr-trace slow --json <run_id>`.
type SlowRunReport struct {
	Mode          string           `json:"mode"`
	RunID         string           `json:"run_id"`
	CheckFilter   string           `json:"check_filter,omitempty"`
	TotalWallMS   int64            `json:"total_wall_ms"`
	UnaccountedMS int64            `json:"unaccounted_ms"`
	Phases        []SlowPhaseEntry `json:"phases"`
	GateChecks    []SlowGateCheck  `json:"gate_checks"`
	Bottlenecks   []SlowBottleneck `json:"bottlenecks"`
	ProcSummary   SlowProcSummary  `json:"proc_summary"`
	Unreadable    []SlowUnreadable `json:"unreadable"`
}

// SlowPhaseAggregate holds rolling p50/p95 wall_ms for one drain phase.
type SlowPhaseAggregate struct {
	Phase     string `json:"phase"`
	Count     int    `json:"count"`
	P50WallMS int64  `json:"p50_wall_ms"`
	P95WallMS int64  `json:"p95_wall_ms"`
	MaxWallMS int64  `json:"max_wall_ms"`
}

// SlowCheckAggregate holds rolling p50/p95 wall_ms and cpu_time_ms plus overrun counts.
type SlowCheckAggregate struct {
	CheckID            string `json:"check_id"`
	Runs               int    `json:"runs"`
	P50WallMS          int64  `json:"p50_wall_ms"`
	P95WallMS          int64  `json:"p95_wall_ms"`
	P50CPUTimeMS       int64  `json:"p50_cpu_time_ms"`
	P95CPUTimeMS       int64  `json:"p95_cpu_time_ms"`
	CPUBudgetOverruns  int    `json:"cpu_budget_overruns"`
	WallTargetOverruns int    `json:"wall_target_overruns"`
}

// SlowTestAggregate holds recurring slow test statistics across runs.
type SlowTestAggregate struct {
	CheckID      string `json:"check_id"`
	Package      string `json:"package"`
	Test         string `json:"test"`
	Occurrences  int    `json:"occurrences"`
	P50ElapsedMS int64  `json:"p50_elapsed_ms"`
	P95ElapsedMS int64  `json:"p95_elapsed_ms"`
	MaxElapsedMS int64  `json:"max_elapsed_ms"`
}

// SlowAggregateReport is the JSON output for `tillr-trace slow [--runs N] [--check CHECK_ID] --json`.
type SlowAggregateReport struct {
	Mode             string               `json:"mode"`
	RunsRequested    int                  `json:"runs_requested"`
	RunsScanned      int                  `json:"runs_scanned"`
	CheckFilter      string               `json:"check_filter,omitempty"`
	Phases           []SlowPhaseAggregate `json:"phases"`
	GateChecks       []SlowCheckAggregate `json:"gate_checks"`
	TopTests         []SlowTestAggregate  `json:"top_tests"`
	StructuralCounts map[string]int       `json:"structural_counts"`
	Unreadable       []SlowUnreadable     `json:"unreadable"`
}

type slowRunFiles struct {
	Steps           string
	GateTiming      string
	GateVerdict     string
	SlownessProfile string
	ProcExec        string
}

func (c *Corpus) slowFilesForRun(runID string) slowRunFiles {
	dirs := c.runDirs()[runID]
	loopDir := filepath.Join(c.LoopRoot, runID)
	resolve := func(name string) string {
		if p := runArtifact(dirs, name); p != "" {
			return p
		}
		return filepath.Join(loopDir, name)
	}
	return slowRunFiles{
		Steps:           resolve("steps.jsonl"),
		GateTiming:      resolve("gate.timing.jsonl"),
		GateVerdict:     resolve("gate.verdict.json"),
		SlownessProfile: resolve("gate.slowness-profile.json"),
		ProcExec:        resolve("proc-exec.jsonl"),
	}
}

type rawStepSpan struct {
	Step         string `json:"step"`
	StartedAtMS  int64  `json:"started_at_ms"`
	FinishedAtMS int64  `json:"finished_at_ms"`
	ExitCode     *int   `json:"exit_code"`
}

func readSlowSteps(path string) ([]rawStepSpan, *SlowUnreadable) {
	f, err := os.Open(path)
	if err != nil {
		state := "unreadable"
		if errors.Is(err, os.ErrNotExist) {
			state = "missing"
		}
		return nil, &SlowUnreadable{Artifact: "steps.jsonl", Path: path, State: state, Detail: err.Error()}
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var spans []rawStepSpan
	var nonEmpty, corrupt int
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		nonEmpty++
		var sp rawStepSpan
		if err := json.Unmarshal([]byte(line), &sp); err != nil || sp.Step == "" {
			corrupt++
			continue
		}
		spans = append(spans, sp)
	}
	if err := sc.Err(); err != nil {
		return spans, &SlowUnreadable{Artifact: "steps.jsonl", Path: path, State: "unreadable", Detail: err.Error()}
	}
	if nonEmpty == 0 {
		return nil, &SlowUnreadable{Artifact: "steps.jsonl", Path: path, State: "missing", Detail: "empty steps.jsonl"}
	}
	if corrupt > 0 {
		return spans, &SlowUnreadable{
			Artifact: "steps.jsonl", Path: path, State: "corrupt",
			Detail: fmt.Sprintf("%d corrupt line(s) in steps.jsonl", corrupt),
		}
	}
	return spans, nil
}

type rawGateTimingCheck struct {
	Execution    string `json:"execution"`
	WallMS       *int64 `json:"wall_ms"`
	CPUTimeMS    *int64 `json:"cpu_time_ms"`
	CPUSource    string `json:"cpu_source"`
	BudgetMS     *int   `json:"budget_ms"`
	OverBudgetMS *int64 `json:"over_budget_ms"`
}

type rawGateTimingLine struct {
	WallMS   *int64                        `json:"wall_ms"`
	ExitCode int                           `json:"exit_code"`
	Checks   map[string]rawGateTimingCheck `json:"checks"`
}

func readSlowGateTiming(path string) (map[string]rawGateTimingCheck, *SlowUnreadable) {
	f, err := os.Open(path)
	if err != nil {
		state := "unreadable"
		if errors.Is(err, os.ErrNotExist) {
			state = "missing"
		}
		return nil, &SlowUnreadable{Artifact: "gate.timing.jsonl", Path: path, State: state, Detail: err.Error()}
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	merged := make(map[string]rawGateTimingCheck)
	var nonEmpty, corrupt int
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		nonEmpty++
		var obs rawGateTimingLine
		if err := json.Unmarshal([]byte(line), &obs); err != nil || obs.Checks == nil {
			corrupt++
			continue
		}
		for k, v := range obs.Checks {
			merged[k] = v
		}
	}
	if err := sc.Err(); err != nil {
		return merged, &SlowUnreadable{Artifact: "gate.timing.jsonl", Path: path, State: "unreadable", Detail: err.Error()}
	}
	if nonEmpty == 0 {
		return nil, &SlowUnreadable{Artifact: "gate.timing.jsonl", Path: path, State: "missing", Detail: "empty gate.timing.jsonl"}
	}
	if corrupt > 0 {
		return merged, &SlowUnreadable{
			Artifact: "gate.timing.jsonl", Path: path, State: "corrupt",
			Detail: fmt.Sprintf("%d corrupt line(s) in gate.timing.jsonl", corrupt),
		}
	}
	return merged, nil
}

type rawVerdictCheck struct {
	CheckID    string `json:"check_id"`
	Result     string `json:"result"`
	DurationMS int64  `json:"duration_ms"`
	WallMS     *int64 `json:"wall_ms"`
	CPUTimeMS  *int64 `json:"cpu_time_ms"`
	CPUSource  string `json:"cpu_source"`
	Execution  string `json:"execution"`
}

func readSlowGateVerdict(path string) ([]rawVerdictCheck, *SlowUnreadable) {
	raw, err := os.ReadFile(path)
	if err != nil {
		state := "unreadable"
		if errors.Is(err, os.ErrNotExist) {
			state = "missing"
		}
		return nil, &SlowUnreadable{Artifact: "gate.verdict.json", Path: path, State: state, Detail: err.Error()}
	}
	var env struct {
		Payload *struct {
			Checks []rawVerdictCheck `json:"checks"`
		} `json:"payload"`
		Checks []rawVerdictCheck `json:"checks"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, &SlowUnreadable{Artifact: "gate.verdict.json", Path: path, State: "corrupt", Detail: err.Error()}
	}
	if env.Payload != nil {
		return env.Payload.Checks, nil
	}
	if env.Checks != nil {
		return env.Checks, nil
	}
	return nil, &SlowUnreadable{Artifact: "gate.verdict.json", Path: path, State: "corrupt", Detail: "missing checks in gate.verdict.json"}
}

type rawSlownessProfile struct {
	RecordVersion int             `json:"record_version"`
	Kind          string          `json:"kind"`
	Checks        []SlowGateCheck `json:"checks"`
}

func readSlownessProfile(path string) ([]SlowGateCheck, *SlowUnreadable) {
	raw, err := os.ReadFile(path)
	if err != nil {
		state := "unreadable"
		if errors.Is(err, os.ErrNotExist) {
			state = "missing"
		}
		return nil, &SlowUnreadable{Artifact: "gate.slowness-profile.json", Path: path, State: state, Detail: err.Error()}
	}
	var prof rawSlownessProfile
	if err := json.Unmarshal(raw, &prof); err != nil || prof.Checks == nil {
		detail := "missing checks in gate.slowness-profile.json"
		if err != nil {
			detail = err.Error()
		}
		return nil, &SlowUnreadable{Artifact: "gate.slowness-profile.json", Path: path, State: "corrupt", Detail: detail}
	}
	return prof.Checks, nil
}

func readSlowProcExec(path string) (SlowProcSummary, *SlowUnreadable) {
	var sum SlowProcSummary
	f, err := os.Open(path)
	if err != nil {
		state := "unreadable"
		if errors.Is(err, os.ErrNotExist) {
			state = "missing"
		}
		return sum, &SlowUnreadable{Artifact: "proc-exec.jsonl", Path: path, State: state, Detail: err.Error()}
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var nonEmpty, corrupt int
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		nonEmpty++
		var row struct {
			Argv       []string `json:"argv"`
			Cmd        string   `json:"cmd"`
			DurationMS *int64   `json:"duration_ms"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			corrupt++
			continue
		}
		sum.TotalProcs++
		if row.DurationMS != nil && *row.DurationMS > 0 {
			sum.TotalDurationMS += *row.DurationMS
		}
		if isGoBuildCommand(row.Argv, row.Cmd) {
			sum.GoBuilds++
		}
	}
	if err := sc.Err(); err != nil {
		return sum, &SlowUnreadable{Artifact: "proc-exec.jsonl", Path: path, State: "unreadable", Detail: err.Error()}
	}
	if nonEmpty == 0 {
		return sum, &SlowUnreadable{Artifact: "proc-exec.jsonl", Path: path, State: "missing", Detail: "empty proc-exec.jsonl"}
	}
	if corrupt > 0 {
		return sum, &SlowUnreadable{
			Artifact: "proc-exec.jsonl", Path: path, State: "corrupt",
			Detail: fmt.Sprintf("%d corrupt line(s) in proc-exec.jsonl", corrupt),
		}
	}
	return sum, nil
}

func isGoBuildCommand(argv []string, cmd string) bool {
	if len(argv) >= 2 && filepath.Base(argv[0]) == "go" && (argv[1] == "build" || (argv[1] == "test" && containsWord(argv[2:], "-c"))) {
		return true
	}
	if cmd != "" && (strings.Contains(cmd, "go build") || strings.Contains(cmd, "go test -c")) {
		return true
	}
	return false
}

func containsWord(words []string, target string) bool {
	for _, w := range words {
		if w == target {
			return true
		}
	}
	return false
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func buildSlowPhases(spans []rawStepSpan) ([]SlowPhaseEntry, int64, int64) {
	if len(spans) == 0 {
		return []SlowPhaseEntry{}, 0, 0
	}
	ordered := make([]rawStepSpan, len(spans))
	copy(ordered, spans)
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].StartedAtMS < ordered[j].StartedAtMS
	})

	minStart := ordered[0].StartedAtMS
	maxEnd := ordered[0].FinishedAtMS
	var sumWall int64
	phases := make([]SlowPhaseEntry, 0, len(ordered)+1)
	for _, sp := range ordered {
		if sp.StartedAtMS < minStart {
			minStart = sp.StartedAtMS
		}
		if sp.FinishedAtMS > maxEnd {
			maxEnd = sp.FinishedAtMS
		}
		wall := sp.FinishedAtMS - sp.StartedAtMS
		if wall < 0 {
			wall = 0
		}
		sumWall += wall
		phases = append(phases, SlowPhaseEntry{
			Phase:        sp.Step,
			WallMS:       wall,
			ExitCode:     sp.ExitCode,
			StartedAtMS:  sp.StartedAtMS,
			FinishedAtMS: sp.FinishedAtMS,
		})
	}
	totalWall := maxEnd - minStart
	if totalWall < sumWall {
		totalWall = sumWall
	}
	unaccounted := totalWall - sumWall
	if unaccounted < 0 {
		unaccounted = 0
	}
	denom := totalWall
	if denom == 0 {
		denom = sumWall
	}
	if denom > 0 {
		for i := range phases {
			phases[i].SharePct = round2(float64(phases[i].WallMS) * 100 / float64(denom))
		}
	}
	if unaccounted > 0 {
		share := 0.0
		if denom > 0 {
			share = round2(float64(unaccounted) * 100 / float64(denom))
		}
		phases = append(phases, SlowPhaseEntry{
			Phase:    "unaccounted",
			WallMS:   unaccounted,
			SharePct: share,
		})
	}
	return phases, totalWall, unaccounted
}

func normalizeSlowGateCheck(c SlowGateCheck) SlowGateCheck {
	if c.TopTests == nil {
		c.TopTests = []SlowTestEntry{}
	}
	if c.Builds.TestSubprocessBuilds == nil {
		c.Builds.TestSubprocessBuilds = []SlowSubprocessBuild{}
	}
	if c.StructuralFindings == nil {
		c.StructuralFindings = []SlowStructuralFinding{}
	}
	return c
}

func joinSlowGateChecks(profileChecks []SlowGateCheck, verdictChecks []rawVerdictCheck, timingChecks map[string]rawGateTimingCheck, checkFilter string) []SlowGateCheck {
	byID := make(map[string]SlowGateCheck)
	var order []string
	ensure := func(id string) SlowGateCheck {
		if existing, ok := byID[id]; ok {
			return existing
		}
		order = append(order, id)
		return normalizeSlowGateCheck(SlowGateCheck{CheckID: id})
	}

	for _, pc := range profileChecks {
		if pc.CheckID == "" {
			continue
		}
		if _, ok := byID[pc.CheckID]; !ok {
			order = append(order, pc.CheckID)
		}
		byID[pc.CheckID] = normalizeSlowGateCheck(pc)
	}

	for _, vc := range verdictChecks {
		if vc.CheckID == "" {
			continue
		}
		c := ensure(vc.CheckID)
		if c.Execution == "" {
			c.Execution = vc.Execution
		}
		if c.Result == "" {
			c.Result = vc.Result
		}
		if c.WallMS == 0 {
			if vc.WallMS != nil {
				c.WallMS = *vc.WallMS
			} else if vc.DurationMS > 0 {
				c.WallMS = vc.DurationMS
			}
		}
		if c.CPUTimeMS == 0 && vc.CPUTimeMS != nil {
			c.CPUTimeMS = *vc.CPUTimeMS
		}
		if c.CPUSource == "" {
			c.CPUSource = vc.CPUSource
		}
		byID[vc.CheckID] = c
	}

	var timingIDs []string
	for id := range timingChecks {
		timingIDs = append(timingIDs, id)
	}
	sort.Strings(timingIDs)
	for _, id := range timingIDs {
		tc := timingChecks[id]
		c := ensure(id)
		if c.Execution == "" {
			c.Execution = tc.Execution
		}
		if c.WallMS == 0 && tc.WallMS != nil {
			c.WallMS = *tc.WallMS
		}
		if c.CPUTimeMS == 0 && tc.CPUTimeMS != nil {
			c.CPUTimeMS = *tc.CPUTimeMS
		}
		if c.CPUSource == "" {
			c.CPUSource = tc.CPUSource
		}
		if c.Budget.CPUBudgetMS == nil && tc.BudgetMS != nil {
			v := int64(*tc.BudgetMS)
			c.Budget.CPUBudgetMS = &v
		}
		if c.Budget.OverCPUBudgetMS == nil && tc.OverBudgetMS != nil {
			v := *tc.OverBudgetMS
			c.Budget.OverCPUBudgetMS = &v
		}
		byID[id] = c
	}

	out := make([]SlowGateCheck, 0, len(order))
	for _, id := range order {
		if checkFilter != "" && id != checkFilter {
			continue
		}
		out = append(out, normalizeSlowGateCheck(byID[id]))
	}
	return out
}

func buildSlowBottlenecks(phases []SlowPhaseEntry, checks []SlowGateCheck) []SlowBottleneck {
	out := make([]SlowBottleneck, 0)
	for _, ph := range phases {
		if ph.Phase == "unaccounted" || ph.WallMS <= 0 {
			continue
		}
		out = append(out, SlowBottleneck{
			Kind:   "phase",
			Name:   ph.Phase,
			Phase:  ph.Phase,
			WallMS: ph.WallMS,
			Detail: fmt.Sprintf("drain phase %s took %dms (%.1f%%)", ph.Phase, ph.WallMS, ph.SharePct),
		})
	}
	for _, ch := range checks {
		if ch.Execution == "ran" || ch.WallMS > 0 || ch.CPUTimeMS > 0 {
			cpu := ch.CPUTimeMS
			out = append(out, SlowBottleneck{
				Kind:      "check",
				Name:      ch.CheckID,
				CheckID:   ch.CheckID,
				WallMS:    ch.WallMS,
				CPUTimeMS: &cpu,
				Detail:    fmt.Sprintf("check %s wall=%dms cpu=%dms (%s)", ch.CheckID, ch.WallMS, ch.CPUTimeMS, ch.Execution),
			})
		}
		for _, tt := range ch.TopTests {
			if tt.ElapsedMS <= 0 {
				continue
			}
			name := tt.Test
			if tt.Package != "" {
				name = tt.Package + "." + tt.Test
			}
			out = append(out, SlowBottleneck{
				Kind:    "test",
				Name:    name,
				CheckID: ch.CheckID,
				WallMS:  tt.ElapsedMS,
				Detail:  fmt.Sprintf("test %s in %s took %dms (parallel=%t)", name, ch.CheckID, tt.ElapsedMS, tt.Parallel),
			})
		}
		for _, sb := range ch.Builds.TestSubprocessBuilds {
			if sb.Count <= 0 {
				continue
			}
			out = append(out, SlowBottleneck{
				Kind:    "redundant_build",
				Name:    sb.Test,
				CheckID: ch.CheckID,
				Count:   sb.Count,
				Detail:  fmt.Sprintf("%s (%s) ran %d go build subprocess(es)", sb.Test, sb.File, sb.Count),
			})
		}
		hasSerialFinding := false
		for _, sf := range ch.StructuralFindings {
			kind := sf.Rule
			switch sf.Rule {
			case "forbid_explicit_sleep":
				kind = "explicit_sleep"
			case "forbid_redundant_builds":
				kind = "redundant_build"
			case "require_parallel_tests":
				kind = "serial_tests"
				hasSerialFinding = true
			}
			out = append(out, SlowBottleneck{
				Kind:    kind,
				Name:    sf.Symbol,
				CheckID: ch.CheckID,
				Count:   1,
				Detail:  fmt.Sprintf("%s in %s (%s): %s", sf.Rule, sf.File, sf.Symbol, sf.Detail),
			})
		}
		if !hasSerialFinding && ch.Parallelism.TotalTests > 0 && ch.Parallelism.ParallelTests == 0 && ch.Parallelism.SerialTests > 0 {
			out = append(out, SlowBottleneck{
				Kind:    "serial_tests",
				Name:    ch.CheckID,
				CheckID: ch.CheckID,
				Count:   ch.Parallelism.SerialTests,
				Detail:  fmt.Sprintf("%s ran %d serial test(s) with 0 parallel tests", ch.CheckID, ch.Parallelism.SerialTests),
			})
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].WallMS != out[j].WallMS {
			return out[i].WallMS > out[j].WallMS
		}
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > 20 {
		out = out[:20]
	}
	return out
}

func qSlowRun(c *Corpus, runID, checkFilter string) (SlowRunReport, error) {
	if _, err := c.storeRuns(); err != nil {
		return SlowRunReport{}, err
	}
	files := c.slowFilesForRun(runID)
	unreadable := []SlowUnreadable{}

	steps, uSteps := readSlowSteps(files.Steps)
	if uSteps != nil {
		unreadable = append(unreadable, *uSteps)
	}
	timingChecks, uTiming := readSlowGateTiming(files.GateTiming)
	if uTiming != nil {
		unreadable = append(unreadable, *uTiming)
	}
	verdictChecks, uVerdict := readSlowGateVerdict(files.GateVerdict)
	if uVerdict != nil {
		unreadable = append(unreadable, *uVerdict)
	}
	profileChecks, uProfile := readSlownessProfile(files.SlownessProfile)
	if uProfile != nil {
		unreadable = append(unreadable, *uProfile)
	}
	procSummary, uProc := readSlowProcExec(files.ProcExec)
	if uProc != nil {
		unreadable = append(unreadable, *uProc)
	}

	phases, totalWall, unaccounted := buildSlowPhases(steps)
	gateChecks := joinSlowGateChecks(profileChecks, verdictChecks, timingChecks, checkFilter)
	bottlenecks := buildSlowBottlenecks(phases, gateChecks)

	return SlowRunReport{
		Mode:          "single",
		RunID:         runID,
		CheckFilter:   checkFilter,
		TotalWallMS:   totalWall,
		UnaccountedMS: unaccounted,
		Phases:        phases,
		GateChecks:    gateChecks,
		Bottlenecks:   bottlenecks,
		ProcSummary:   procSummary,
		Unreadable:    unreadable,
	}, nil
}

func percentileInt64(sorted []int64, pct float64) int64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	idx := int(math.Ceil(pct*float64(n))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	return sorted[idx]
}

func qSlowAggregate(c *Corpus, runsN int, checkFilter string) (SlowAggregateReport, error) {
	runIDs, err := c.runIDs(runsN)
	if err != nil {
		return SlowAggregateReport{}, err
	}

	phaseSamples := make(map[string][]int64)
	type checkAcc struct {
		walls        []int64
		cpus         []int64
		cpuOverruns  int
		wallOverruns int
	}
	checkSamples := make(map[string]*checkAcc)
	type testKey struct {
		checkID string
		pkg     string
		test    string
	}
	testSamples := make(map[testKey][]int64)
	structuralCounts := make(map[string]int)
	unreadable := []SlowUnreadable{}

	addUnreadableIfCorrupt := func(runID string, u *SlowUnreadable) {
		if u == nil || u.State == "missing" {
			return
		}
		u.RunID = runID
		unreadable = append(unreadable, *u)
	}

	for _, runID := range runIDs {
		files := c.slowFilesForRun(runID)

		steps, uSteps := readSlowSteps(files.Steps)
		addUnreadableIfCorrupt(runID, uSteps)
		for _, sp := range steps {
			w := sp.FinishedAtMS - sp.StartedAtMS
			if w < 0 {
				w = 0
			}
			phaseSamples[sp.Step] = append(phaseSamples[sp.Step], w)
		}

		timingChecks, uTiming := readSlowGateTiming(files.GateTiming)
		addUnreadableIfCorrupt(runID, uTiming)
		verdictChecks, uVerdict := readSlowGateVerdict(files.GateVerdict)
		addUnreadableIfCorrupt(runID, uVerdict)
		profileChecks, uProfile := readSlownessProfile(files.SlownessProfile)
		addUnreadableIfCorrupt(runID, uProfile)

		joined := joinSlowGateChecks(profileChecks, verdictChecks, timingChecks, checkFilter)
		for _, ch := range joined {
			if ch.Execution != "ran" && !(ch.Execution == "" && (ch.WallMS > 0 || ch.CPUTimeMS > 0)) {
				continue
			}
			acc := checkSamples[ch.CheckID]
			if acc == nil {
				acc = &checkAcc{}
				checkSamples[ch.CheckID] = acc
			}
			acc.walls = append(acc.walls, ch.WallMS)
			acc.cpus = append(acc.cpus, ch.CPUTimeMS)
			if ch.Budget.OverCPUBudgetMS != nil && *ch.Budget.OverCPUBudgetMS > 0 {
				acc.cpuOverruns++
			}
			if ch.Budget.OverWallTargetMS != nil && *ch.Budget.OverWallTargetMS > 0 {
				acc.wallOverruns++
			}
			for _, tt := range ch.TopTests {
				k := testKey{checkID: ch.CheckID, pkg: tt.Package, test: tt.Test}
				testSamples[k] = append(testSamples[k], tt.ElapsedMS)
			}
			for _, sf := range ch.StructuralFindings {
				structuralCounts[sf.Rule]++
			}
		}
	}

	phases := make([]SlowPhaseAggregate, 0, len(phaseSamples))
	for phase, vals := range phaseSamples {
		sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
		phases = append(phases, SlowPhaseAggregate{
			Phase:     phase,
			Count:     len(vals),
			P50WallMS: percentileInt64(vals, 0.50),
			P95WallMS: percentileInt64(vals, 0.95),
			MaxWallMS: vals[len(vals)-1],
		})
	}
	sort.Slice(phases, func(i, j int) bool {
		if phases[i].P95WallMS != phases[j].P95WallMS {
			return phases[i].P95WallMS > phases[j].P95WallMS
		}
		return phases[i].Phase < phases[j].Phase
	})

	gateChecks := make([]SlowCheckAggregate, 0, len(checkSamples))
	for id, acc := range checkSamples {
		sort.Slice(acc.walls, func(i, j int) bool { return acc.walls[i] < acc.walls[j] })
		sort.Slice(acc.cpus, func(i, j int) bool { return acc.cpus[i] < acc.cpus[j] })
		gateChecks = append(gateChecks, SlowCheckAggregate{
			CheckID:            id,
			Runs:               len(acc.walls),
			P50WallMS:          percentileInt64(acc.walls, 0.50),
			P95WallMS:          percentileInt64(acc.walls, 0.95),
			P50CPUTimeMS:       percentileInt64(acc.cpus, 0.50),
			P95CPUTimeMS:       percentileInt64(acc.cpus, 0.95),
			CPUBudgetOverruns:  acc.cpuOverruns,
			WallTargetOverruns: acc.wallOverruns,
		})
	}
	sort.Slice(gateChecks, func(i, j int) bool {
		if gateChecks[i].P95WallMS != gateChecks[j].P95WallMS {
			return gateChecks[i].P95WallMS > gateChecks[j].P95WallMS
		}
		return gateChecks[i].CheckID < gateChecks[j].CheckID
	})

	topTests := make([]SlowTestAggregate, 0, len(testSamples))
	for k, vals := range testSamples {
		sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
		topTests = append(topTests, SlowTestAggregate{
			CheckID:      k.checkID,
			Package:      k.pkg,
			Test:         k.test,
			Occurrences:  len(vals),
			P50ElapsedMS: percentileInt64(vals, 0.50),
			P95ElapsedMS: percentileInt64(vals, 0.95),
			MaxElapsedMS: vals[len(vals)-1],
		})
	}
	sort.Slice(topTests, func(i, j int) bool {
		if topTests[i].Occurrences != topTests[j].Occurrences {
			return topTests[i].Occurrences > topTests[j].Occurrences
		}
		if topTests[i].P95ElapsedMS != topTests[j].P95ElapsedMS {
			return topTests[i].P95ElapsedMS > topTests[j].P95ElapsedMS
		}
		return topTests[i].Test < topTests[j].Test
	})
	if len(topTests) > 20 {
		topTests = topTests[:20]
	}

	return SlowAggregateReport{
		Mode:             "aggregate",
		RunsRequested:    runsN,
		RunsScanned:      len(runIDs),
		CheckFilter:      checkFilter,
		Phases:           phases,
		GateChecks:       gateChecks,
		TopTests:         topTests,
		StructuralCounts: structuralCounts,
		Unreadable:       unreadable,
	}, nil
}
