package item_test

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

// TestPrincipleZeroFeatureRequestRoadmapAttachmentAndDBClearResync verifies that:
//  1. An unmilestoned implementation/feature request is detected by Principle Zero.
//  2. When the promoted design node places it on the roadmap under a milestone with a
//     design doc and companion plan, tillr-item sync populates items.roadmap_milestone.
//  3. Clearing .tillr/state.db and re-running sync recovers the active implementation work
//     and its milestone membership cleanly.
func TestPrincipleZeroFeatureRequestRoadmapAttachmentAndDBClearResync(t *testing.T) {
	ctx := context.Background()
	s1 := syncStore(t)

	// 1. File an unmilestoned implementation/feature request.
	var reqID string
	if err := s1.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Add a new milestone export endpoint.\n"),
			Title:       "Add milestone export endpoint",
			Destination: item.Destination{To: "last"},
			At:          time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC),
			By:          "owner",
			Via:         "cli",
		})
		reqID = env.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Verify Principle Zero detects it as a misfiled feature request.
	promote, reason := itemmeta.ShouldPromoteFeatureRequest(itemmeta.PrincipleZeroInput{
		ItemID:       reqID,
		Title:        "Add milestone export endpoint",
		Category:     itemmeta.CategoryFeature,
		Seat:         "build",
		IntakeSource: item.IntakeSourceRequest,
		WritePaths:   []string{"tools/tillr-view/serve.go"},
	})
	if !promote {
		t.Fatalf("expected Principle Zero to promote feature request, got promote=false (reason=%q)", reason)
	}

	// 2. Promoted design node attaches it to a roadmap milestone + design doc + companion plan.
	const milestone = "M2: Control Room Exports"
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", "# Roadmap\n\n## "+milestone+"\n\n1. [Milestone export endpoint](design/milestone-export.md) ([build plan](design/milestone-export-plan.md))\n"),
		doc("docs/design/milestone-export.md", "---\nstatus: accepted\nstage: DECIDED\n---\n# Milestone Export Endpoint\n\nExport milestone summaries.\n"),
		doc("docs/design/milestone-export-plan.md", "---\nstatus: accepted\nstage: DECIDED\nplanning-actions: none\ndepends-on:\n  - milestone-export.md\n---\n# Milestone Export Plan\n\n## Tasks\n\n### Task me1: Implement milestone export handler\n\nWhy paragraph.\n\n- **After:** none\n- **Verify:** `go test ./...`\n- **Criteria:**\n  - **c1:** Add `/api/v1/milestones/export` handler and unit test.\n"),
	}
	idx := companionIndex(map[string]string{
		"docs/design/milestone-export.md":      "DECIDED",
		"docs/design/milestone-export-plan.md": "DECIDED",
	})

	syncWithIndex(t, s1, idx, syncAt, docs...)

	assertMilestone := func(s *store.Store, label string) {
		var gotMilestone, gotState string
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT roadmap_milestone, state FROM items WHERE item_id = 'item-milestone-export-me1'`).Scan(&gotMilestone, &gotState)
		}); err != nil {
			t.Fatalf("%s: query synced task: %v", label, err)
		}
		if gotMilestone != milestone {
			t.Fatalf("%s: roadmap_milestone = %q, want %q", label, gotMilestone, milestone)
		}
		if gotState != "in-queue" {
			t.Fatalf("%s: state = %q, want in-queue", label, gotState)
		}
	}

	assertMilestone(s1, "initial sync")

	// 3. Simulate clearing .tillr/state.db and re-running sync on a fresh store.
	s2 := syncStore(t)
	syncWithIndex(t, s2, idx, syncAt, docs...)
	assertMilestone(s2, "after DB clear + resync")
}
