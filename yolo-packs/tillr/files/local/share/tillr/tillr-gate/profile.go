package main

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-gate/shards"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

const (
	SlownessProfileKind    = "gate.slowness-profile"
	SlownessProfileVersion = 1

	gateProfileOutEnv = "TILLR_GATE_PROFILE_OUT"
	checkProfileEnv   = shards.ProfileOutEnv
)

// SlownessProfile is the machine-readable per-gate slowness profile emitted
// alongside gate.verdict.json.
type SlownessProfile struct {
	RecordVersion int                    `json:"record_version"`
	Kind          string                 `json:"kind"`
	VerdictID     string                 `json:"verdict_id"`
	RunID         string                 `json:"run_id"`
	GeneratedAt   string                 `json:"generated_at"`
	Checks        []SlownessCheckProfile `json:"checks"`
}

// SlownessCheckProfile records slowness metrics for one check in a gate run.
type SlownessCheckProfile struct {
	CheckID             string                    `json:"check_id"`
	Execution           string                    `json:"execution"`
	Result              string                    `json:"result"`
	WallMS              int64                     `json:"wall_ms"`
	CPUTimeMS           int64                     `json:"cpu_time_ms"`
	CPUSource           string                    `json:"cpu_source"`
	CPUUtilizationRatio *float64                  `json:"cpu_utilization_ratio,omitempty"`
	Budget              SlownessBudget            `json:"budget"`
	TopTests            []shards.TestProfileEntry `json:"top_tests"`
	Parallelism         shards.ParallelismProfile `json:"parallelism"`
	Builds              shards.BuildsProfile      `json:"builds"`
	StructuralFindings  []StructuralFinding       `json:"structural_findings"`
}

// SlownessBudget holds advisory CPU and wall targets and overruns for a check.
type SlownessBudget struct {
	CPUBudgetMS      *int64 `json:"cpu_budget_ms,omitempty"`
	WallTargetMS     *int64 `json:"wall_target_ms,omitempty"`
	OverCPUBudgetMS  *int64 `json:"over_cpu_budget_ms,omitempty"`
	OverWallTargetMS *int64 `json:"over_wall_target_ms,omitempty"`
}

// StructuralFinding records a static structural slowness finding for a check.
type StructuralFinding struct {
	Rule     string `json:"rule"`
	File     string `json:"file"`
	Symbol   string `json:"symbol"`
	Severity string `json:"severity"`
	Detail   string `json:"detail"`
}

type slownessProfileCollector struct {
	mu     sync.Mutex
	checks map[string]shards.CheckProfile
}

func newSlownessProfileCollector() *slownessProfileCollector {
	return &slownessProfileCollector{
		checks: make(map[string]shards.CheckProfile),
	}
}

func (c *slownessProfileCollector) Set(checkID string, cp shards.CheckProfile) {
	if c == nil || checkID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.checks[checkID] = cp
}

func (c *slownessProfileCollector) Get(checkID string) (shards.CheckProfile, bool) {
	if c == nil || checkID == "" {
		return shards.CheckProfile{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	cp, ok := c.checks[checkID]
	return cp, ok
}

func readCheckProfileSidecar(path string) (shards.CheckProfile, bool) {
	body, err := os.ReadFile(path)
	if err != nil {
		return shards.CheckProfile{}, false
	}
	var cp shards.CheckProfile
	if err := json.Unmarshal(body, &cp); err != nil {
		return shards.CheckProfile{}, false
	}
	return cp, true
}

func checkExecutionForProfile(check VerdictCheck) string {
	if check.Execution != "" {
		return check.Execution
	}
	if check.Memory != "" {
		mem := classifyCheck(checkresult.Observation{
			Check:  check.CheckID,
			Source: checkresult.ResultWord,
			Word:   check.Memory,
		})
		if mem.Outcome == checkresult.Pass && mem.Detail == checkresult.DetailRemembered {
			return executionReused
		}
	}
	if check.LogRef != "" || check.StartUnixNano > 0 || check.DurationMS > 0 {
		return executionRan
	}
	return executionNotRun
}

func checkWallMSForProfile(check VerdictCheck) int64 {
	if check.WallMS != nil {
		return *check.WallMS
	}
	return check.DurationMS
}

// BuildSlownessProfile constructs a SlownessProfile from a completed verdict,
// optional test_budgets policy, and collected per-check sidecar profiles.
func BuildSlownessProfile(verdict VerdictPayload, runID string, policy testbudgets.Policy, collector *slownessProfileCollector, now time.Time) SlownessProfile {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	topLimit := policy.TopSlowestTests
	if topLimit <= 0 {
		topLimit = 10
	}
	checks := make([]SlownessCheckProfile, 0, len(verdict.Checks))
	for _, check := range verdict.Checks {
		execMode := checkExecutionForProfile(check)
		wall := checkWallMSForProfile(check)
		var cpuRatio *float64
		if wall > 0 {
			r := math.Round((float64(check.CPUTimeMS)/float64(wall))*10000) / 10000
			cpuRatio = &r
		}

		var budget SlownessBudget
		target := policy.ResolveCheck(check.CheckID)
		if target.CPUBudgetMS != nil {
			b := *target.CPUBudgetMS
			budget.CPUBudgetMS = &b
			over := check.CPUTimeMS - int64(b)
			if over < 0 {
				over = 0
			}
			budget.OverCPUBudgetMS = &over
		}
		if target.WallTargetMS != nil {
			w := *target.WallTargetMS
			budget.WallTargetMS = &w
			over := wall - int64(w)
			if over < 0 {
				over = 0
			}
			budget.OverWallTargetMS = &over
		}

		topTests := []shards.TestProfileEntry{}
		var parallelism shards.ParallelismProfile
		builds := shards.BuildsProfile{
			TestSubprocessBuilds: []shards.TestSubprocessBuild{},
		}
		if execMode == executionRan {
			if cp, ok := collector.Get(check.CheckID); ok {
				if len(cp.TopTests) > 0 {
					n := len(cp.TopTests)
					if n > topLimit {
						n = topLimit
					}
					topTests = append(topTests, cp.TopTests[:n]...)
				}
				parallelism = cp.Parallelism
				builds = cp.Builds
				if builds.TestSubprocessBuilds == nil {
					builds.TestSubprocessBuilds = []shards.TestSubprocessBuild{}
				}
			}
		}

		checks = append(checks, SlownessCheckProfile{
			CheckID:             check.CheckID,
			Execution:           execMode,
			Result:              check.Result,
			WallMS:              wall,
			CPUTimeMS:           check.CPUTimeMS,
			CPUSource:           check.CPUSource,
			CPUUtilizationRatio: cpuRatio,
			Budget:              budget,
			TopTests:            topTests,
			Parallelism:         parallelism,
			Builds:              builds,
			StructuralFindings:  []StructuralFinding{},
		})
	}
	return SlownessProfile{
		RecordVersion: SlownessProfileVersion,
		Kind:          SlownessProfileKind,
		VerdictID:     verdict.VerdictID,
		RunID:         runID,
		GeneratedAt:   now.UTC().Format(time.RFC3339),
		Checks:        checks,
	}
}

func writeSlownessProfileAtomic(path string, profile SlownessProfile) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(profile)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(dir, ".gate.slowness-profile-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_, werr := tmp.Write(raw)
	cerr := tmp.Close()
	if werr != nil {
		_ = os.Remove(tmpName)
		return werr
	}
	if cerr != nil {
		_ = os.Remove(tmpName)
		return cerr
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
