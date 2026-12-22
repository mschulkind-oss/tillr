package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mschulkind-oss/tillr-item/schema"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// A fixer whose workflow run was staged through the run writer, with progress
// observed, must project as started and active under the current runs schema.
// The run is staged by run.StageRunAndLease, the workflow's own run-row writer,
// not a hand-written runs row, so the projection is checked against the real writer.
func TestFixerProjectionWorkflowRunIsStartedAndActive(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	fixerID := "fixer-main-wfrun00000001"
	runID := "run-" + fixerID + "-a1-n1"
	activityAt := now.Add(-30 * time.Second)

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', ?)`,
			fixerID, fixerID, now.Add(-2*time.Hour).UnixMilli()); err != nil {
			return err
		}
		req := run.Request{RunID: runID, ItemID: fixerID, Backend: "pi", Seat: "build"}
		if _, _, err := run.StageRunAndLease(ctx, tx, req, "lane-"+fixerID, now.Add(-time.Minute)); err != nil {
			return err
		}
		payload, err := json.Marshal(map[string]any{"run_id": runID, "item_id": fixerID, "lane_id": "lane-" + fixerID})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, 'run.activity', 'run', ?, ?)`,
			activityAt.UnixMilli(), runID, string(payload))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var fixers []watch.ActiveFixerSummary
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		var err error
		fixers, err = watch.ProjectTrunkStatusFixers(rd, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var got *watch.ActiveFixerSummary
	for i := range fixers {
		if fixers[i].ItemID == fixerID {
			got = &fixers[i]
		}
	}
	if got == nil {
		t.Fatalf("fixer %s not projected: %+v", fixerID, fixers)
	}
	if !got.Started {
		t.Fatalf("workflow-created live run reported started=false: %+v", *got)
	}
	if got.Stalled {
		t.Fatalf("live progressing run reported stalled: %+v", *got)
	}
	if want := activityAt.UTC().Format(time.RFC3339); got.LastActivityAt != want {
		t.Fatalf("LastActivityAt = %q, want the run.activity time %q", got.LastActivityAt, want)
	}
}
