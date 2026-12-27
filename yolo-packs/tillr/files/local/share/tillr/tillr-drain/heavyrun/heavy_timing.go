package heavyrun

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

const HeavyTimingFile = "heavy.timing.jsonl"

type HeavyTimingCheck struct {
	Result     string `json:"result"`
	DurationMS int64  `json:"duration_ms"`
	CPUTimeMS  *int64 `json:"cpu_time_ms,omitempty"`
	CPUSource  string `json:"cpu_source,omitempty"`
	Reused     bool   `json:"reused,omitempty"`
}

type HeavyTimingObservation struct {
	BaseSHA      string                      `json:"base_sha,omitempty"`
	TipSHA       string                      `json:"tip_sha"`
	Result       string                      `json:"result"`
	StartedAtMS  int64                       `json:"started_at_ms"`
	FinishedAtMS int64                       `json:"finished_at_ms"`
	DurationMS   int64                       `json:"duration_ms"`
	TotalCPUMS   *int64                      `json:"total_cpu_ms,omitempty"`
	Checks       map[string]HeavyTimingCheck `json:"checks"`
}

func heavyRunTotalCPUMS(run HeavyRun) *int64 {
	reused := make(map[string]bool, len(run.ReusedChecks))
	for _, id := range run.ReusedChecks {
		reused[id] = true
	}
	var total int64
	var hasCPU bool
	for _, check := range run.Checks {
		if check.CarriedRedFrom != "" || reused[check.CheckID] {
			continue
		}
		if check.CPUSource != "" || check.CPUTimeMS > 0 {
			total += check.CPUTimeMS
			hasCPU = true
		}
	}
	if !hasCPU {
		return nil
	}
	return &total
}

func recordHeavyTiming(dir string, run HeavyRun, started, finished time.Time) error {
	if dir == "" {
		return nil
	}
	reused := make(map[string]bool, len(run.ReusedChecks))
	for _, id := range run.ReusedChecks {
		reused[id] = true
	}
	checks := make(map[string]HeavyTimingCheck, len(run.Checks))
	for _, check := range run.Checks {
		if check.CheckID == "" || check.CarriedRedFrom != "" {
			continue
		}
		entry := HeavyTimingCheck{
			Result:     check.Result,
			DurationMS: check.DurationMS,
			Reused:     reused[check.CheckID],
		}
		if !entry.Reused && (check.CPUSource != "" || check.CPUTimeMS > 0) {
			cpu := check.CPUTimeMS
			entry.CPUTimeMS = &cpu
			entry.CPUSource = check.CPUSource
		}
		checks[check.CheckID] = entry
	}
	obs := HeavyTimingObservation{
		BaseSHA:      run.BaseSHA,
		TipSHA:       run.TipSHA,
		Result:       run.Result,
		StartedAtMS:  started.UTC().UnixMilli(),
		FinishedAtMS: finished.UTC().UnixMilli(),
		DurationMS:   run.DurationMS,
		TotalCPUMS:   run.TotalCPUMS,
		Checks:       checks,
	}
	raw, err := json.Marshal(obs)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, HeavyTimingFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(raw, '\n'))
	return err
}
