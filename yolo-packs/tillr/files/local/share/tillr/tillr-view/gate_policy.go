package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr/redcap"
	"github.com/mschulkind-oss/tillr/settings"
)

const defaultMaxConcurrentGates = 4

type heavyCadenceSummary struct {
	Enabled         bool  `json:"enabled"`
	IntervalMinutes int64 `json:"interval_minutes"`
	CommitThreshold int64 `json:"commit_threshold"`
	DecoupleTrunk   bool  `json:"decouple_trunk"`
}

type gatePolicySummary struct {
	Mode                    string              `json:"mode"`
	LandingStrategy         string              `json:"landing_strategy"`
	AutoRevert              bool                `json:"auto_revert"`
	BudgetMS                int64               `json:"budget_ms"`
	LaneBase                string              `json:"lane_base"`
	PreGateBudgetMS         int64               `json:"pre_gate_budget_ms,omitempty"`
	HeavyCadence            heavyCadenceSummary `json:"heavy_cadence"`
	ConcurrentGateCap       int                 `json:"concurrent_gate_cap"`
	ConcurrentGateCapSource string              `json:"concurrent_gate_cap_source"`
	Source                  string              `json:"source"`
	ChecksDir               string              `json:"checks_dir"`
	ChecksDirSource         string              `json:"checks_dir_source"`
	Refusal                 string              `json:"refusal,omitempty"`
}

// derivePolicyRootFromStore returns the repository root when storePath lives at
// <root>/.tillr/state.db, or "" otherwise.
func derivePolicyRootFromStore(storePath string) string {
	if storePath == "" {
		return ""
	}
	if filepath.Base(filepath.Dir(storePath)) == ".tillr" {
		return filepath.Dir(filepath.Dir(storePath))
	}
	return ""
}

// readGatePolicySummary reads the repository's effective gate policy, heavy cadence,
// concurrent gate cap, and active check policy source without mutating anything.
func readGatePolicySummary(root, loopDir string) *gatePolicySummary {
	if root == "" {
		return nil
	}
	gp, absent, err := redcap.ReadGatePolicy(root)
	if err != nil {
		return &gatePolicySummary{
			Source:  "config/tillr/gate-policy.json",
			Refusal: err.Error(),
		}
	}

	mode := "pre-gate"
	if gp.LandingStrategy == "after-merge" {
		mode = "post-gate"
	}
	source := "config/tillr/gate-policy.json"
	if absent {
		source = "built-in default"
	}

	checksDir := settings.DefaultChecksDir
	checksDirSource := "built-in default"
	if cfg, cfgErr := settings.Read(root); cfgErr == nil {
		checksDir = cfg.ChecksDir()
		if cfg.Gate.ChecksDir != "" {
			checksDirSource = ".tillr.toml ([gate] checks_dir)"
		}
	} else if dir, dirErr := settings.ReadChecksDir(root); dirErr == nil && dir != "" {
		checksDir = dir
		if dir != settings.DefaultChecksDir {
			checksDirSource = ".tillr.toml ([gate] checks_dir)"
		}
	}

	capVal, capSource := resolveConcurrentGateCap(loopDir)

	var preGateBudgetMS int64
	if gp.TestBudgets.PreGateBudgetMS != nil {
		preGateBudgetMS = *gp.TestBudgets.PreGateBudgetMS
	}

	return &gatePolicySummary{
		Mode:            mode,
		LandingStrategy: gp.LandingStrategy,
		AutoRevert:      gp.AutoRevert,
		BudgetMS:        gp.BudgetMS,
		LaneBase:        gp.LaneBase,
		PreGateBudgetMS: preGateBudgetMS,
		HeavyCadence: heavyCadenceSummary{
			Enabled:         gp.HeavyCadence.Enabled(),
			IntervalMinutes: gp.HeavyCadence.IntervalMinutes,
			CommitThreshold: gp.HeavyCadence.CommitThreshold,
			DecoupleTrunk:   gp.HeavyCadence.DecoupleTrunk,
		},
		ConcurrentGateCap:       capVal,
		ConcurrentGateCapSource: capSource,
		Source:                  source,
		ChecksDir:               checksDir,
		ChecksDirSource:         checksDirSource,
	}
}

func resolveConcurrentGateCap(loopDir string) (int, string) {
	capVal := defaultMaxConcurrentGates
	capSource := "built-in default"

	if raw, ok := os.LookupEnv("TILLR_DRAIN_MAX_CONCURRENT_GATES"); ok {
		if parsed, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && parsed >= 0 {
			capVal = parsed
			capSource = "environment variable (TILLR_DRAIN_MAX_CONCURRENT_GATES)"
		}
	}

	if loopDir == "" {
		return capVal, capSource
	}
	raw, err := os.ReadFile(filepath.Join(loopDir, "backend-policy.json"))
	if err != nil {
		return capVal, capSource
	}
	var state struct {
		StartOptions []struct {
			Name   string `json:"name"`
			Value  string `json:"value"`
			Source string `json:"source"`
			Detail string `json:"detail"`
		} `json:"start_options"`
	}
	if json.Unmarshal(raw, &state) != nil {
		return capVal, capSource
	}
	for _, opt := range state.StartOptions {
		if opt.Name != "max-concurrent-gates" {
			continue
		}
		if parsed, err := strconv.Atoi(strings.TrimSpace(opt.Value)); err == nil && parsed >= 0 {
			if opt.Source != "" && opt.Source != "built-in default" {
				src := opt.Source
				if opt.Detail != "" {
					src += " (" + opt.Detail + ")"
				}
				return parsed, src
			}
		}
		break
	}
	return capVal, capSource
}

func (gp *gatePolicySummary) isConfigured() bool {
	if gp == nil {
		return false
	}
	return gp.Refusal != "" ||
		gp.Source != "built-in default" ||
		gp.ConcurrentGateCapSource != "built-in default" ||
		gp.ChecksDirSource != "built-in default"
}

func formatCompactHeavyCadence(hc heavyCadenceSummary) string {
	if !hc.Enabled {
		return "off"
	}
	var parts []string
	if hc.IntervalMinutes > 0 {
		parts = append(parts, fmt.Sprintf("%dm", hc.IntervalMinutes))
	}
	if hc.CommitThreshold > 0 {
		parts = append(parts, fmt.Sprintf("%dc", hc.CommitThreshold))
	}
	return strings.Join(parts, "/")
}

func formatStatuslineGatePolicy(gp *gatePolicySummary) string {
	if !gp.isConfigured() {
		return ""
	}
	if gp.Refusal != "" {
		return "gate: invalid"
	}
	var parts []string
	parts = append(parts, gp.Mode)
	if gp.HeavyCadence.Enabled {
		parts = append(parts, formatCompactHeavyCadence(gp.HeavyCadence))
	}
	parts = append(parts, fmt.Sprintf("cap=%d", gp.ConcurrentGateCap))
	return "gate: " + strings.Join(parts, " ")
}

func gatePolicyLine(gp *gatePolicySummary) string {
	if gp == nil {
		return ""
	}
	if gp.Refusal != "" {
		return fmt.Sprintf("gate-policy: [invalid] source=%s (%s)", gp.Source, gp.Refusal)
	}
	return fmt.Sprintf(
		"gate-policy: %s (%s) · cadence %s · cap %d · source=%s · checks=%s",
		gp.Mode,
		gp.LandingStrategy,
		formatCompactHeavyCadence(gp.HeavyCadence),
		gp.ConcurrentGateCap,
		gp.Source,
		gp.ChecksDir,
	)
}
