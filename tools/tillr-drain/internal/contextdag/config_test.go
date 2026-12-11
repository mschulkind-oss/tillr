package contextdag

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestConfigZeroFilesReturnsDefaults(t *testing.T) {
	root := t.TempDir()
	cfg, err := LoadConfig(root)
	if err != nil {
		t.Fatalf("LoadConfig(%q) unexpected error: %v", root, err)
	}
	if got := cfg.EffectiveSeatMaxBytes("classify"); got != DefaultSeatMaxBytes {
		t.Fatalf("classify EffectiveSeatMaxBytes = %d, want %d", got, DefaultSeatMaxBytes)
	}
	if got := cfg.EffectiveSeatMaxBytes("review"); got != DefaultReviewSeatMaxBytes {
		t.Fatalf("review EffectiveSeatMaxBytes = %d, want %d", got, DefaultReviewSeatMaxBytes)
	}
	if got := cfg.EffectiveSeatMaxBytes("unknown-seat"); got != DefaultSeatMaxBytes {
		t.Fatalf("unknown-seat EffectiveSeatMaxBytes = %d, want %d", got, DefaultSeatMaxBytes)
	}
	if !slices.Contains(cfg.SeatBudgets["classify"].AlwaysInclude, LeafBuildContract) {
		t.Fatalf("expected classify AlwaysInclude to include %q, got %v", LeafBuildContract, cfg.SeatBudgets["classify"].AlwaysInclude)
	}
}

func TestConfigLayeringPrecedence(t *testing.T) {
	root := t.TempDir()
	tillrDir := filepath.Join(root, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatalf("mkdir .tillr: %v", err)
	}

	trackedJSON := `{
  "default_max_bytes": 16384,
  "seat_budgets": {
    "classify": {
      "max_bytes": 12288,
      "exclude_nodes": ["seat:intake-rules"]
    },
    "triage": {
      "max_tokens": 1000
    }
  },
  "topic_rules": [
    {
      "tag": "statemap",
      "path_prefixes": ["tools/statemap/"],
      "nodes": ["topic:statemap-tracked"],
      "priority": 100
    },
    {
      "tag": "gate",
      "path_prefixes": ["tools/tillr-gate/"],
      "nodes": ["topic:gate"],
      "priority": 90
    }
  ],
  "nodes": {
    "docs:index": {
      "disabled": true,
      "max_bytes": 2048
    }
  }
}`
	if err := os.WriteFile(filepath.Join(tillrDir, "context-dag.json"), []byte(trackedJSON), 0o644); err != nil {
		t.Fatalf("write tracked config: %v", err)
	}

	localJSON := `{
  "seat_budgets": {
    "classify": {
      "max_bytes": 8192
    },
    "triage": {
      "max_bytes": 16384,
      "max_tokens": 500
    }
  },
  "topic_rules": [
    {
      "tag": "statemap",
      "path_prefixes": ["tools/statemap/"],
      "nodes": ["topic:statemap-local"],
      "priority": 200
    }
  ],
  "nodes": {
    "docs:index": {
      "disabled": false
    }
  }
}`
	if err := os.WriteFile(filepath.Join(tillrDir, "context-dag.local.json"), []byte(localJSON), 0o644); err != nil {
		t.Fatalf("write local config: %v", err)
	}

	cfg, err := LoadConfig(root)
	if err != nil {
		t.Fatalf("LoadConfig error: %v", err)
	}

	// Local overrides tracked (8192 < 12288 < 24576), while preserving built-in AlwaysInclude
	// and tracked ExcludeNodes.
	if got := cfg.EffectiveSeatMaxBytes("classify"); got != 8192 {
		t.Fatalf("classify EffectiveSeatMaxBytes = %d, want 8192", got)
	}
	if !slices.Contains(cfg.SeatBudgets["classify"].AlwaysInclude, LeafBuildContract) {
		t.Fatalf("expected classify AlwaysInclude to preserve %q", LeafBuildContract)
	}
	if !cfg.IsNodeDisabled("classify", LeafIntakeRules) {
		t.Fatalf("expected %q to be excluded for classify", LeafIntakeRules)
	}

	// MaxTokens (500 * 4 = 2000) is stricter than MaxBytes (16384).
	if got := cfg.EffectiveSeatMaxBytes("triage"); got != 2000 {
		t.Fatalf("triage EffectiveSeatMaxBytes = %d, want 2000", got)
	}

	// Local node override re-enables docs:index while preserving tracked max_bytes.
	if cfg.IsNodeDisabled("classify", LeafDocsIndex) {
		t.Fatalf("expected %q to be re-enabled by local override", LeafDocsIndex)
	}
	if got := cfg.EffectiveNodeMaxBytes(LeafDocsIndex); got != 2048 {
		t.Fatalf("docs:index EffectiveNodeMaxBytes = %d, want 2048", got)
	}

	// TopicRule for "statemap" replaced by local; "gate" preserved from tracked.
	var statemapRule, gateRule *TopicRule
	for i := range cfg.TopicRules {
		switch cfg.TopicRules[i].Tag {
		case "statemap":
			statemapRule = &cfg.TopicRules[i]
		case "gate":
			gateRule = &cfg.TopicRules[i]
		}
	}
	if statemapRule == nil || !slices.Equal(statemapRule.Nodes, []string{"topic:statemap-local"}) || statemapRule.Priority != 200 {
		t.Fatalf("unexpected statemap rule: %+v", statemapRule)
	}
	if gateRule == nil || !slices.Equal(gateRule.Nodes, []string{"topic:gate"}) {
		t.Fatalf("expected tracked gate rule to remain, got %+v", gateRule)
	}
}

func TestConfigInvalidJSONReturnsError(t *testing.T) {
	root := t.TempDir()
	tillrDir := filepath.Join(root, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatalf("mkdir .tillr: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tillrDir, "context-dag.json"), []byte("{invalid"), 0o644); err != nil {
		t.Fatalf("write invalid config: %v", err)
	}
	_, err := LoadConfig(root)
	if err == nil || !strings.Contains(err.Error(), "parse config") {
		t.Fatalf("expected parse config error, got %v", err)
	}
}
