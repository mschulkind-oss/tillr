package drain

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A candidate review node's brief shows the newest offer-check result recorded for the candidate tree
// (D-RVE2): matching item and tree only, the newest by store event order, and a plain "none recorded" line otherwise.
func TestReviewBriefShowsNewestRecordedOfferCheckForTheCandidateTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	storePath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const tree = "tree-candidate"
	// An older failure for this tree, then a newer pass for this tree, plus rows for another tree and item.
	insertPayload := func(payload string) {
		t.Helper()
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (1, ?, 'run', 'run-x', ?)`,
				run.OfferCheckKind, payload)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	insertPayload(`{"item_id":"item-a","tree_sha":"tree-candidate","base_sha":"b0","head_sha":"h0","result":"fail","checks":[{"id":"lint","result":"fail","duration_ms":3}]}`)
	insertPayload(`{"item_id":"item-a","tree_sha":"tree-candidate","base_sha":"b1","head_sha":"h1","result":"pass","checks":[{"id":"lint","result":"pass","duration_ms":7},{"id":"vet","result":"pass","duration_ms":11}]}`)
	insertPayload(`{"item_id":"item-a","tree_sha":"other-tree","base_sha":"b2","head_sha":"h2","result":"fail","checks":[]}`)
	insertPayload(`{"item_id":"item-other","tree_sha":"tree-candidate","base_sha":"b3","head_sha":"h3","result":"fail","checks":[]}`)

	stager := &LaneStager{Root: root, Store: storePath}
	spec := StageSpec{
		RunID:         "run-review-1",
		ItemID:        "item-a",
		Node:          &WorkflowStage{ID: "judge", Seat: "review", Access: "read_only"},
		candidateTree: tree,
	}
	brief, err := stager.workflowNodeBrief(spec, "", true, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"## Recorded verification",
		"Recorded offer-check for candidate tree " + tree + " (item item-a): `tillr-gate checks --offer --scope-to-change --base b1 --head h1`.",
		"Overall result: pass.",
		"- check lint: pass (7 ms)",
		"- check vet: pass (11 ms)",
		"Do not reject this candidate only because the build report is terse, such as a bare `RESULT: done`",
	} {
		if !strings.Contains(brief, want) {
			t.Fatalf("brief lacks %q:\n%s", want, brief)
		}
	}
	for _, unwanted := range []string{"h0", "b2", "b3", "- check lint: fail"} {
		if strings.Contains(brief, unwanted) {
			t.Fatalf("brief shows a non-matching or stale result %q:\n%s", unwanted, brief)
		}
	}

	// A tree with no recorded result says so.
	spec.candidateTree = "tree-unrecorded"
	brief, err = stager.workflowNodeBrief(spec, "", true, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(brief, "No offer-check result was recorded for the candidate tree.") || !strings.Contains(brief, "Do not reject this candidate only because the build report is terse") {
		t.Fatalf("unrecorded tree brief lacks the none line:\n%s", brief)
	}

	// A store that cannot be read fails staging rather than silently omitting the result.
	broken := &LaneStager{Root: root, Store: filepath.Join(t.TempDir(), "missing.db")}
	if _, err := broken.workflowNodeBrief(StageSpec{
		RunID: "run-review-2", ItemID: "item-a",
		Node:          &WorkflowStage{ID: "judge", Seat: "review", Access: "read_only"},
		candidateTree: tree,
	}, "", true, ""); err == nil {
		t.Fatal("an unreadable store must fail the review brief")
	}
}

// A conflict answer's check is not a candidate review node: its brief carries neither the section nor the terse-report rule.
func TestConflictAnswerCheckBriefHasNoRecordedVerificationSection(t *testing.T) {
	t.Parallel()
	spec := StageSpec{
		RunID:         "run-check-1",
		ItemID:        "item-a",
		Node:          &WorkflowStage{ID: "check", Seat: "review", Access: "read_only"},
		BlockConflict: &item.Conflict{},
		candidateTree: "tree-candidate",
	}
	if candidateReviewNode(spec) {
		t.Fatal("a conflict answer's check is classed as a candidate review node")
	}
	stager := &LaneStager{Root: t.TempDir(), Store: filepath.Join(t.TempDir(), "missing.db")}
	brief, err := stager.workflowNodeBrief(spec, "", true, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(brief, "## Recorded verification") || strings.Contains(brief, "terse") {
		t.Fatalf("conflict answer check brief carries the review section:\n%s", brief)
	}
}
