package loops

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestRunEfficiencyConfigLoadsAndValidatesWindow(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "tillr", "loops", "run-efficiency-audit.json"))
	if err != nil {
		t.Fatalf("reading run-efficiency-audit.json: %v", err)
	}
	cfg, err := LoadConfigBytes(raw)
	if err != nil {
		t.Fatalf("LoadConfigBytes: %v", err)
	}
	if cfg.RunEfficiency == nil || cfg.RunEfficiency.RunWindow != 150 {
		t.Fatalf("run_efficiency_audit block not decoded: %+v", cfg.RunEfficiency)
	}
	for _, window := range []int{99, 201, 0} {
		bad := strings.Replace(string(raw), `"run_window": 150`, `"run_window": `+strconv.Itoa(window), 1)
		if _, err := LoadConfigBytes([]byte(bad)); err == nil || !strings.Contains(err.Error(), "run_window") {
			t.Fatalf("run_window %d: want rejection, got %v", window, err)
		}
	}
}

func TestRunEfficiencyConfigRejectsNonPositiveBudgets(t *testing.T) {
	base := RunEfficiencyConfig{RunWindow: 150, Scout: RunEfficiencyScoutCfg{MaxTurns: 25, MaxSpendUSD: 0.5, SoftWallBudget: "5m"}, SelfFileCap: 5}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	cases := map[string]RunEfficiencyConfig{
		"turns":    {RunWindow: 150, Scout: RunEfficiencyScoutCfg{MaxTurns: 0, MaxSpendUSD: 0.5, SoftWallBudget: "5m"}, SelfFileCap: 5},
		"spend":    {RunWindow: 150, Scout: RunEfficiencyScoutCfg{MaxTurns: 25, MaxSpendUSD: 0, SoftWallBudget: "5m"}, SelfFileCap: 5},
		"duration": {RunWindow: 150, Scout: RunEfficiencyScoutCfg{MaxTurns: 25, MaxSpendUSD: 0.5, SoftWallBudget: "soon"}, SelfFileCap: 5},
		"cap":      {RunWindow: 150, Scout: RunEfficiencyScoutCfg{MaxTurns: 25, MaxSpendUSD: 0.5, SoftWallBudget: "5m"}, SelfFileCap: 0},
	}
	for name, c := range cases {
		if err := c.Validate(); err == nil {
			t.Fatalf("%s: want rejection", name)
		}
	}
}
