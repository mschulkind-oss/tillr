package contextdag

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRouterConventionTagDerivationZeroConfig(t *testing.T) {
	root := t.TempDir()

	// Create a synthetic go.mod module + subpackage.
	modDir := filepath.Join(root, "tools", "tillr-drain")
	if err := os.MkdirAll(filepath.Join(modDir, "internal", "contextdag"), 0o755); err != nil {
		t.Fatalf("mkdir module: %v", err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "go.mod"), []byte("module github.com/mschulkind-oss/tillr-drain\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}

	// Create a design doc pair with frontmatter tags on the main design doc.
	designDir := filepath.Join(root, "docs", "design")
	if err := os.MkdirAll(designDir, 0o755); err != nil {
		t.Fatalf("mkdir docs/design: %v", err)
	}
	designDoc := `---
title: "Sample Feature"
tags:
  - context
  - efficiency
---
# Sample Feature
`
	if err := os.WriteFile(filepath.Join(designDir, "sample-feature.md"), []byte(designDoc), 0o644); err != nil {
		t.Fatalf("write design doc: %v", err)
	}
	planDoc := `---
title: "Sample Feature Plan"
tags: [drain, routing]
---
# Plan
`
	if err := os.WriteFile(filepath.Join(designDir, "sample-feature-plan.md"), []byte(planDoc), 0o644); err != nil {
		t.Fatalf("write plan doc: %v", err)
	}

	// Zero config files exist under root/.tillr.
	cfg, err := LoadConfig(root)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	tags := DeriveTags(RouteInput{
		RepoRoot:     root,
		Seat:         "classify",
		Title:        "Wire router in tools/tillr-drain/internal/contextdag/router.go",
		Body:         "Implements docs/design/sample-feature-plan.md#task-1 and touches tools/tillr-gate/goaffected/edges.go",
		ExplicitTags: []string{"explicit-topic"},
		TouchedPaths: []string{"tools/tillr-drain/drain/stage.go"},
	}, cfg)

	wantTags := []string{
		"explicit-topic",
		"pkg:tillr-drain/drain",
		"pkg:tillr-drain/internal/contextdag",
		"docs:design-pair:sample-feature",
		"context",
		"efficiency",
		"drain",
		"routing",
		"pkg:tillr-gate/goaffected",
	}
	for _, want := range wantTags {
		if !slices.Contains(tags, want) {
			t.Fatalf("DeriveTags missing %q; got %v", want, tags)
		}
	}
}

func TestTopicsReachLaterSeatBundle(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `{"version":1,"seat_budgets":{"build":{"max_bytes":8192,"always_include":["repo:build-contract"]}},"topic_rules":[{"tag":"classify-topic","nodes":["docs:index"]}]}`
	if err := os.WriteFile(filepath.Join(root, ".tillr", "context-dag.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	withTopic := RouteInput{RepoRoot: root, Seat: "build", ExplicitTags: []string{"classify-topic"}}
	bundle := SeatBundle(context.Background(), "build", withTopic, "deadbeef", "deadbeef")
	if !slices.Contains(bundle.IncludedNodes, LeafDocsIndex) || !slices.Contains(bundle.IncludedNodes, LeafBuildContract) {
		t.Fatalf("topic-routed nodes = %v", bundle.IncludedNodes)
	}
	withoutTopic := withTopic
	withoutTopic.ExplicitTags = nil
	plain := SeatBundle(context.Background(), "build", withoutTopic, "deadbeef", "deadbeef")
	if slices.Contains(plain.IncludedNodes, LeafDocsIndex) || !slices.Contains(plain.IncludedNodes, LeafBuildContract) {
		t.Fatalf("untagged nodes = %v", plain.IncludedNodes)
	}
}

func TestRouterPlanNodesWithOverrides(t *testing.T) {
	cfg := LayerConfigs(DefaultConfig(), Config{
		SeatBudgets: map[string]SeatBudget{
			"classify": {
				ExcludeNodes: []string{LeafIntakeRules},
			},
		},
		TopicRules: []TopicRule{
			{
				Tag:      "statemap",
				Keywords: []string{"state machine"},
				Nodes:    []string{"topic:statemap"},
				Priority: 700,
			},
		},
	})

	planned := PlanNodes(RouteInput{
		Seat:         "classify",
		Title:        "Update state machine checks",
		Body:         "See docs/design/statemap-check-plan.md#step-1",
		TouchedPaths: []string{"tools/statemap/cmd/statemap/main.go"},
	}, cfg)

	var ids []string
	var hasDesignPair, hasPkg bool
	for _, pn := range planned {
		ids = append(ids, pn.NodeID)
		if pn.NodeID == LeafIntakeRules {
			t.Fatalf("excluded node %q should not be planned", LeafIntakeRules)
		}
		if pn.SourceTag == "docs:design-pair:statemap-check" {
			hasDesignPair = true
			if !slices.Equal(pn.WatchPaths, []string{"docs/design/statemap-check.md", "docs/design/statemap-check-plan.md"}) {
				t.Fatalf("unexpected design-pair watch_paths: %v", pn.WatchPaths)
			}
		}
		if pn.SourceTag == "pkg:statemap/cmd/statemap" {
			hasPkg = true
		}
	}

	if !slices.Contains(ids, LeafBuildContract) || !slices.Contains(ids, "topic:statemap") {
		t.Fatalf("expected built-in leaf and topic rule node, got %v", ids)
	}
	if !hasDesignPair || !hasPkg {
		t.Fatalf("expected both docs:design-pair and pkg topic-overview nodes, got %+v", planned)
	}
}

func TestBudgetTruncationRespectsPerSeatCaps(t *testing.T) {
	cfg := LayerConfigs(DefaultConfig(), Config{
		SeatBudgets: map[string]SeatBudget{
			"classify": {
				MaxBytes: 300,
			},
		},
	})

	entries := []BundleEntry{
		{
			NodeID:   "topic:low",
			Priority: 100,
			Required: false,
			Content:  strings.Repeat("low-priority ", 15),
		},
		{
			NodeID:   LeafBuildContract,
			Priority: 1000,
			Required: true,
			BaseSHA:  "abc1234",
			Content:  "taskfile: .justfile",
		},
		{
			NodeID:   "topic:high",
			Priority: 500,
			Required: false,
			Content:  "important topic digest",
		},
	}

	bundle := AssembleBundle("classify", cfg, entries)
	if bundle.BudgetBytes != 300 {
		t.Fatalf("BudgetBytes = %d, want 300", bundle.BudgetBytes)
	}
	if bundle.TotalBytes > bundle.BudgetBytes {
		t.Fatalf("TotalBytes = %d exceeds BudgetBytes %d", bundle.TotalBytes, bundle.BudgetBytes)
	}
	if !bundle.Truncated {
		t.Fatalf("expected Truncated=true")
	}
	if !slices.Contains(bundle.IncludedNodes, LeafBuildContract) {
		t.Fatalf("expected required node %q to be included, got %v", LeafBuildContract, bundle.IncludedNodes)
	}
	if !slices.Contains(bundle.IncludedNodes, "topic:high") {
		t.Fatalf("expected high-priority node to be included before low-priority, got %v", bundle.IncludedNodes)
	}
	if !slices.Contains(bundle.DroppedNodes, "topic:low") {
		t.Fatalf("expected low-priority node to be dropped, got %v", bundle.DroppedNodes)
	}
	if len(bundle.Warnings) == 0 {
		t.Fatalf("expected truncation warning to be recorded")
	}
}

func TestBudgetTruncatesOversizedRequiredEntry(t *testing.T) {
	cfg := LayerConfigs(DefaultConfig(), Config{
		SeatBudgets: map[string]SeatBudget{
			"triage": {
				MaxBytes: 120,
			},
		},
	})

	bundle := AssembleBundle("triage", cfg, []BundleEntry{
		{
			NodeID:   LeafBuildContract,
			Priority: 1000,
			Required: true,
			Content:  strings.Repeat("line of build contract\n", 20),
		},
	})

	if bundle.TotalBytes > 120 {
		t.Fatalf("TotalBytes = %d exceeds 120", bundle.TotalBytes)
	}
	if !bundle.Truncated {
		t.Fatalf("expected Truncated=true")
	}
	if !slices.Equal(bundle.TruncatedNodes, []string{LeafBuildContract}) {
		t.Fatalf("TruncatedNodes = %v, want [%s]", bundle.TruncatedNodes, LeafBuildContract)
	}
	if !strings.Contains(bundle.Rendered, "...[truncated]") {
		t.Fatalf("expected truncation marker in rendered bundle: %q", bundle.Rendered)
	}
}
