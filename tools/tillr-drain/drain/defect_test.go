package drain

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestFileDefectItemDeduplicatesMultipleLanesByNormalizedCommand(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")

	obs1 := Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "just check-ci",
			"PATHS":    "tools/gate/checks/ci.json",
			"EVIDENCE": "open /tmp/tc-11111-1: no such file or directory",
		},
	}
	obs2 := Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "just  check-ci",
			"PATHS":    "tools/tillr-gate/run.go",
			"EVIDENCE": "open /tmp/tc-22222-3: no such file or directory",
		},
	}
	obs3 := Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "just check-ci",
			"PATHS":    "tools/tillr-drain/drain/defect.go",
			"EVIDENCE": "check-ci failed in /lanes/item-lane-3/worktree",
		},
	}

	id1, err := l.fileDefectItem(ctx, "item-lane-1", obs1)
	if err != nil {
		t.Fatalf("first fileDefectItem: %v", err)
	}
	id2, err := l.fileDefectItem(ctx, "item-lane-2", obs2)
	if err != nil {
		t.Fatalf("second fileDefectItem: %v", err)
	}
	id3, err := l.fileDefectItem(ctx, "item-lane-3", obs3)
	if err != nil {
		t.Fatalf("third fileDefectItem: %v", err)
	}
	if id2 != id1 || id3 != id1 {
		t.Fatalf("expected all lanes to attach to %s, got id2=%s id3=%s", id1, id2, id3)
	}

	// Verify only one defect-* item exists and allowed_paths was not widened (OQ-TSM1 / R-VO2).
	fixtureRead(t, f, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Fatalf("defect item count = %d, want 1", count)
		}
		var rawPaths string
		if err := r.QueryRow(`SELECT COALESCE(allowed_paths, '[]') FROM items WHERE item_id = ?`, id1).Scan(&rawPaths); err != nil {
			return err
		}
		var paths []string
		if err := json.Unmarshal([]byte(rawPaths), &paths); err != nil {
			return err
		}
		if len(paths) != 1 || paths[0] != "tools/gate/checks/ci.json" {
			t.Fatalf("allowed_paths = %v, want [tools/gate/checks/ci.json] (must not widen)", paths)
		}
		return nil
	})

	// A different normalized command with a different error files a distinct defect-* item.
	other := Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "just lint",
			"PATHS":    "tools/tillr-gate/run.go",
			"EVIDENCE": "golangci-lint failed: unused var",
		},
	}
	otherID, err := l.fileDefectItem(ctx, "item-lane-4", other)
	if err != nil {
		t.Fatalf("other command fileDefectItem: %v", err)
	}
	if otherID == id1 {
		t.Fatalf("expected different command to file distinct defect item, got %s", otherID)
	}

	// Once id1 is terminal (landed), a new report for the same command with different PATHS files a new defect item.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, id1)
		return err
	})
	afterLanded := Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "just check-ci",
			"PATHS":    "tools/tillr-drain/drain/other.go",
			"EVIDENCE": "open /tmp/tc-33333-1: no such file or directory",
		},
	}
	newID, err := l.fileDefectItem(ctx, "item-lane-5", afterLanded)
	if err != nil {
		t.Fatalf("post-landed fileDefectItem: %v", err)
	}
	if newID == id1 {
		t.Fatalf("expected new defect item after %s landed, got %s", id1, newID)
	}
}
