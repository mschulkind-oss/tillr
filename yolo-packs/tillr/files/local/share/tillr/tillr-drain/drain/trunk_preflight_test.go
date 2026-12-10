package drain

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPreDispatchTrunkPreflightRetiresAlreadyBuiltDesignAndPlanItems(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newRefusalLoopFixture(t)

	if err := os.MkdirAll(filepath.Join(f.root, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs", "design", "already-built.md"),
		"---\ntitle: Already Built\nstatus: accepted\nstage: BUILT\n---\n# Already Built\n")
	writeForkFile(t, filepath.Join(f.root, "docs", "design", "still-open.md"),
		"---\ntitle: Still Open\nstatus: in-review\nstage: DESIGN\n---\n# Still Open\n")
	writeForkFile(t, filepath.Join(f.root, "docs", "design", "done-plan.md"),
		"---\ntitle: Done Plan\nstatus: accepted\nstage: BUILT\n---\n# Done Plan\n")
	runGit(t, f.root, "add", "docs")
	runGit(t, f.root, "commit", "-qm", "docs: add built and open designs")
	mainSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		rows := []struct {
			id, seat, designDoc, bodyRef string
		}{
			{"item-design-already-built", "plan", "docs/design/already-built.md", "docs/design/already-built.md"},
			{"item-done-task-1", "build", "docs/design/already-built.md", "docs/design/done-plan.md#task-t1"},
			{"item-design-still-open", "design", "docs/design/still-open.md", "docs/design/still-open.md"},
		}
		for _, r := range rows {
			if _, err := tx.Exec(
				`INSERT INTO items (item_id, state, title, seat, design_doc, body_ref, intake_source, updated_at)
				 VALUES (?, 'in-queue', ?, ?, ?, ?, 'sync-design', 1)`,
				r.id, r.id, r.seat, r.designDoc, r.bodyRef,
			); err != nil {
				return err
			}
		}
		return nil
	})

	spy := &predispatchSpyStager{}
	l := f.loop(t, &predispatchTestSteps{}, spy)
	var reportBuf bytes.Buffer
	l.cfg.Report = &reportBuf

	decisions := []Decision{
		{
			Action:     ActionDispatch,
			ItemID:     "item-design-already-built",
			Seat:       "plan",
			LaneID:     "lane-1",
			RunRequest: &run.Request{RunID: "run-built-a1", ItemID: "item-design-already-built", LaneID: "lane-1", Backend: "fixture", NodeID: "plan"},
		},
		{
			Action:     ActionDispatch,
			ItemID:     "item-done-task-1",
			Seat:       "build",
			LaneID:     "lane-2",
			RunRequest: &run.Request{RunID: "run-task-a1", ItemID: "item-done-task-1", LaneID: "lane-2", Backend: "fixture", NodeID: "build"},
		},
		{
			Action:     ActionDispatch,
			ItemID:     "item-design-still-open",
			Seat:       "design",
			LaneID:     "lane-1",
			RunRequest: &run.Request{RunID: "run-open-a1", ItemID: "item-design-still-open", LaneID: "lane-1", Backend: "fixture", NodeID: "design"},
		},
	}

	staged, err := l.stageDispatches(ctx, decisions, mainSHA, &LoopResult{})
	if reportBuf.Len() > 0 {
		t.Logf("report:\n%s", reportBuf.String())
	}
	if err != nil {
		t.Fatalf("stageDispatches: %v", err)
	}
	if len(staged) != 1 || staged[0].ItemID != "item-design-still-open" {
		t.Fatalf("staged = %+v, want only item-design-still-open", staged)
	}
	if len(spy.staged) != 1 || spy.staged[0].ItemID != "item-design-still-open" {
		t.Fatalf("spy.staged = %+v, want [item-design-still-open]", spy.staged)
	}

	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		for _, id := range []string{"item-design-already-built", "item-done-task-1"} {
			var state string
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, id).Scan(&state); err != nil {
				return err
			}
			if state != StateResolvedElsewhere {
				t.Errorf("%s state = %q, want %q", id, state, StateResolvedElsewhere)
			}
		}
		var openState string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id = 'item-design-still-open'`).Scan(&openState); err != nil {
			return err
		}
		if openState != StateInQueue {
			t.Errorf("item-design-still-open state = %q, want %q", openState, StateInQueue)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
