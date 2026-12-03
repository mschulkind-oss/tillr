package designsettle

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/vantage"
)

func testIndexJSON(docs []map[string]any) vantage.VantageIndex {
	raw, _ := json.Marshal(map[string]any{
		"index": map[string]any{
			"config": map[string]any{
				"stages": map[string]string{
					"SKETCH":     "open",
					"DESIGN":     "open",
					"DECIDED":    "ready",
					"BUILT":      "built",
					"SUPERSEDED": "done",
				},
			},
			"documents": docs,
		},
	})
	return vantage.ParseIndex(raw, "fixture")
}

func TestValidateCommentSettlementOutcome1Movers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	docPath := "docs/design/feat.md"
	fullDoc := filepath.Join(dir, docPath)
	if err := os.MkdirAll(filepath.Dir(fullDoc), 0755); err != nil {
		t.Fatal(err)
	}

	t.Run("owner on doc", func(t *testing.T) {
		doc := "---\nstatus: in-review\nstage: DESIGN\n---\n\n# Feature\n\n1. 💬 **OQ-1: Choose A or B?**\n"
		if err := os.WriteFile(fullDoc, []byte(doc), 0644); err != nil {
			t.Fatal(err)
		}
		idx := testIndexJSON([]map[string]any{{
			"path":      docPath,
			"stage":     "DESIGN",
			"status":    "in-review",
			"questions": []map[string]any{{"id": "OQ-1", "state": "open", "text": "Choose?"}},
		}})
		out, detail, err := ValidateCommentSettlement(ctx, dir, docPath, "", []CommentReplySummary{{ID: "c1", Summary: "OQ-1 remains open for owner decision; nothing is built."}}, "", nil, &idx, nil)
		if err != nil || detail != "" {
			t.Fatalf("unexpected error=%v detail=%q", err, detail)
		}
		if out.Outcome != 1 || out.Mover != "owner" || out.MoverTarget != docPath {
			t.Fatalf("got %+v", out)
		}
	})

	t.Run("owner on dep-doc#OQ-*", func(t *testing.T) {
		doc := "---\nstatus: in-review\nstage: DESIGN\ndepends-on:\n  - upstream.md#OQ-UP1\n---\n\n# Feature\n\n1. 🔒 **OQ-1: Blocked on upstream.**\n"
		if err := os.WriteFile(fullDoc, []byte(doc), 0644); err != nil {
			t.Fatal(err)
		}
		idx := testIndexJSON([]map[string]any{
			{
				"path":      docPath,
				"stage":     "DESIGN",
				"status":    "in-review",
				"dependsOn": []map[string]any{{"raw": "upstream.md#OQ-UP1", "target": "docs/design/upstream.md", "fragment": "OQ-UP1"}},
				"questions": []map[string]any{{"id": "OQ-1", "state": "open", "text": "Blocked?"}},
			},
			{
				"path":      "docs/design/upstream.md",
				"stage":     "DESIGN",
				"status":    "in-review",
				"questions": []map[string]any{{"id": "OQ-UP1", "state": "open", "text": "Upstream?"}},
			},
		})
		out, detail, err := ValidateCommentSettlement(ctx, dir, docPath, "", []CommentReplySummary{{ID: "c1", Summary: "OQ-1 and OQ-UP1 remain open; nothing is built."}}, "", nil, &idx, nil)
		if err != nil || detail != "" {
			t.Fatalf("unexpected error=%v detail=%q", err, detail)
		}
		if out.Outcome != 1 || out.Mover != "owner" || out.MoverTarget != "docs/design/upstream.md#OQ-UP1" {
			t.Fatalf("got %+v", out)
		}
	})

	t.Run("drain via needs_help.json", func(t *testing.T) {
		doc := "---\nstatus: in-review\nstage: DESIGN\n---\n\n# Feature\n\n1. 🔒 **OQ-1: Benchmark needed.**\n"
		if err := os.WriteFile(fullDoc, []byte(doc), 0644); err != nil {
			t.Fatal(err)
		}
		durable := t.TempDir()
		nh := `{"kind":"investigation","question_id":"OQ-1","title":"Benchmark parser","prompt":"Measure parser throughput"}`
		if err := os.WriteFile(filepath.Join(durable, NeedsHelpFile), []byte(nh), 0644); err != nil {
			t.Fatal(err)
		}
		idx := testIndexJSON([]map[string]any{{
			"path":      docPath,
			"stage":     "DESIGN",
			"status":    "in-review",
			"questions": []map[string]any{{"id": "OQ-1", "state": "open", "text": "Benchmark?"}},
		}})
		out, detail, err := ValidateCommentSettlement(ctx, dir, docPath, "", []CommentReplySummary{{ID: "c1", Summary: "OQ-1 needs benchmark investigation; nothing is built."}}, durable, nil, &idx, nil)
		if err != nil || detail != "" {
			t.Fatalf("unexpected error=%v detail=%q", err, detail)
		}
		if out.Outcome != 1 || out.Mover != "drain" || out.NeedsHelp == nil || out.NeedsHelp.Kind != "investigation" {
			t.Fatalf("got %+v", out)
		}
	})

	t.Run("refuses missing reply disclosure or wrong stage", func(t *testing.T) {
		doc := "---\nstatus: draft\nstage: SKETCH\n---\n\n# Feature\n\n1. 💬 **OQ-1: Choose?**\n"
		if err := os.WriteFile(fullDoc, []byte(doc), 0644); err != nil {
			t.Fatal(err)
		}
		idx := testIndexJSON([]map[string]any{{
			"path":      docPath,
			"stage":     "SKETCH",
			"status":    "draft",
			"questions": []map[string]any{{"id": "OQ-1", "state": "open", "text": "Choose?"}},
		}})
		_, detail, err := ValidateCommentSettlement(ctx, dir, docPath, "", []CommentReplySummary{{ID: "c1", Summary: "OQ-1 open; nothing is built."}}, "", nil, &idx, nil)
		if err != nil || !strings.Contains(detail, "Outcome 1 requires status: in-review and stage: DESIGN") {
			t.Fatalf("got err=%v detail=%q", err, detail)
		}
	})
}

func TestValidateCommentSettlementOutcome2(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	docPath := "docs/design/feat.md"
	fullDoc := filepath.Join(dir, docPath)
	if err := os.MkdirAll(filepath.Dir(fullDoc), 0755); err != nil {
		t.Fatal(err)
	}
	doc := "---\nstatus: accepted\nstage: DECIDED\n---\n\n# Feature\n\nAll decided.\n"
	if err := os.WriteFile(fullDoc, []byte(doc), 0644); err != nil {
		t.Fatal(err)
	}
	idx := testIndexJSON([]map[string]any{{
		"path":      docPath,
		"stage":     "DECIDED",
		"status":    "accepted",
		"questions": []map[string]any{},
	}})
	out, detail, err := ValidateCommentSettlement(ctx, dir, docPath, "", []CommentReplySummary{{ID: "c1", Summary: "Updated section. Zero open questions remain; moved to planning; code is not built yet."}}, "", nil, &idx, nil)
	if err != nil || detail != "" {
		t.Fatalf("unexpected error=%v detail=%q", err, detail)
	}
	if out.Outcome != 2 || out.PlanCurrent {
		t.Fatalf("got %+v", out)
	}

	// A DECIDED companion plan is current without a Design stamped at blob SHA.
	planPath := filepath.Join(dir, "docs/design/feat-plan.md")
	if err := os.WriteFile(planPath, []byte("---\nstatus: accepted\nstage: DECIDED\n---\n\n# Plan\n"), 0644); err != nil {
		t.Fatal(err)
	}
	out, detail, err = ValidateCommentSettlement(ctx, dir, docPath, "", []CommentReplySummary{{ID: "c1", Summary: "Updated section. Zero open questions remain; moved to planning; code is not built yet."}}, "", nil, &idx, nil)
	if err != nil || detail != "" {
		t.Fatalf("unexpected error=%v detail=%q", err, detail)
	}
	if out.Outcome != 2 || !out.PlanCurrent || !strings.EqualFold(out.PlanStage, "DECIDED") {
		t.Fatalf("expected DECIDED companion plan to be current without blob stamp, got %+v", out)
	}

	// Missing "not built" disclosure is refused.
	_, detail, err = ValidateCommentSettlement(ctx, dir, docPath, "", []CommentReplySummary{{ID: "c1", Summary: "Zero open questions remain; moved to planning."}}, "", nil, &idx, nil)
	if err != nil || !strings.Contains(detail, "not built yet") {
		t.Fatalf("expected refusal, got err=%v detail=%q", err, detail)
	}
}
