package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
)

// A saved-idea item staged for conflict-answer@v1 keeps the conflict-answer TASK, and its conflict
// record is staged where the fenced worker can read it.
func TestSavedIdeaConflictAnswerKeepsConflictTaskAndStagesRecordInDurableDir(t *testing.T) {
	// A filed request has no item block (no BodyRef); a document-backed conflict carries one.
	for _, bodyRef := range []string{"", "docs/design/example.md#item-request"} {
		t.Run("bodyRef="+bodyRef, func(t *testing.T) {
			stageSavedIdeaConflictAnswer(t, bodyRef)
		})
	}
}

func stageSavedIdeaConflictAnswer(t *testing.T, bodyRef string) {
	f, l := ideaTurnFixture(t)
	d := findTriagePlan(t, l, "item-request").decision
	s := &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	conflict := item.Conflict{ItemID: "item-request", ConflictID: "conflict-1", Status: "raised", WaitingOn: "design", BodyRef: bodyRef}
	spec := StageSpec{
		ItemID:        d.ItemID,
		LaneID:        d.LaneID,
		RunID:         d.RunRequest.RunID,
		Backend:       d.RunRequest.Backend,
		WorkingDir:    WorktreeDir,
		BaseSHA:       runGit(t, f.root, "rev-parse", TrunkRef),
		BlockConflict: &conflict,
	}
	if err := s.Stage(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	laneDir := filepath.Join(f.laneRoot, d.LaneID)
	raw, err := os.ReadFile(filepath.Join(laneDir, BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	brief := string(raw)
	if strings.Contains(brief, "Design the saved idea") || !strings.Contains(brief, "conflict-1") {
		t.Fatalf("saved-idea text overwrote the conflict-answer task:\n%s", brief)
	}
	durableDir := run.DurableDir(laneDir, spec.RunID)
	record, err := os.ReadFile(filepath.Join(durableDir, "conflict.json"))
	if err != nil {
		t.Fatalf("conflict.json not staged in durableDir: %v", err)
	}
	if !strings.Contains(string(record), "conflict-1") {
		t.Fatalf("staged conflict.json lacks the conflict:\n%s", record)
	}
	if strings.Contains(brief, filepath.Join(laneDir, "conflict.json")) || !strings.Contains(brief, filepath.Join(durableDir, "conflict.json")) {
		t.Fatalf("brief does not point at the durableDir conflict record:\n%s", brief)
	}
}
