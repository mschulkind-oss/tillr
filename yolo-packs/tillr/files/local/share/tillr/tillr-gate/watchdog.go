package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/stallwatch"
)

// The stall rule (sampling cadence, silence threshold, progress signals, platform
// samplers) has one definition in the shared stallwatch package; the gate's watchdog
// is that rule with the gate's verdict and exit-code glue added here.
const ExitStalled = 6

const WatchdogSampleInterval = stallwatch.SampleInterval
const WatchdogSilentSamples = stallwatch.SilentSamples

const (
	StallDetectorProcessAccounting = stallwatch.DetectorProcessAccounting
	StallDetectorTaskClock         = stallwatch.DetectorTaskClock
	StallDetectorCgroupV2          = stallwatch.DetectorCgroupV2
	DefaultStallDetector           = stallwatch.DefaultDetector
	stallDetectorEnv               = stallwatch.DetectorEnv
)

type watchSources = stallwatch.Sources
type watchSample = stallwatch.Sample
type watchdogState = stallwatch.State

// resolveStallDetector keeps the gate's usage exit code for a bad detector name.
func resolveStallDetector(explicit string) (string, error) {
	resolved, err := stallwatch.ResolveDetector(explicit)
	if err != nil {
		return "", usagef("%s", err.Error())
	}
	return resolved, nil
}

var watchCommand = stallwatch.Watch
var startAccountedCommand = stallwatch.StartAccountedCommand
var accountingContinuity = stallwatch.AccountingContinuity

func readFastVerdict(path string) (VerdictPayload, error) {
	var record struct {
		Payload VerdictPayload `json:"payload"`
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return VerdictPayload{}, err
	}
	if err := json.Unmarshal(body, &record); err != nil {
		return VerdictPayload{}, err
	}
	for _, check := range record.Payload.Checks {
		if check.CheckID == "" || check.SilentSamples != WatchdogSilentSamples {
			continue
		}
		res := classifyCheck(checkresult.Observation{
			Check:  check.CheckID,
			Commit: record.Payload.TreeSHA,
			Source: checkresult.ResultWord,
			Word:   check.Result,
		})
		if res.Outcome == checkresult.Unknown && res.Detail == checkresult.DetailStalled {
			return record.Payload, nil
		}
	}
	return VerdictPayload{}, fmt.Errorf("no stalled check with sample observations in %s", path)
}
func stallNote(check VerdictCheck) string {
	return fmt.Sprintf("%s: stalled after %d ms; last output %q; group CPU %d ms; %d silent samples", check.CheckID, check.DurationMS, check.LastOutputLine, check.CPUTimeMS, check.SilentSamples)
}

var clockSampler = stallwatch.ClockSampler
var sampleOutput = stallwatch.SampleOutput
var realWatchSources = stallwatch.RealWatchSources
var sourcesFor = stallwatch.SourcesFor
