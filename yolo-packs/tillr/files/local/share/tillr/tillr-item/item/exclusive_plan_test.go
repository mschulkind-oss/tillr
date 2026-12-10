package item_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestCompanionPlanSyncPersistsAndValidatesExclusive(t *testing.T) {
	s := syncStore(t)
	idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
	tasksWithExclusive := `## Tasks

### Task t1: Run exclusive benchmark

- **Exclusive:** true
- **Criteria:**
  - **c1:** Benchmark runs solo.
`
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", companionRoadmap),
		doc("docs/design/foo.md", companionDesign),
		doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", tasksWithExclusive)),
	}
	report := syncWithIndex(t, s, idx, syncAt, docs...)
	if len(report.Findings) != 0 {
		t.Fatalf("findings: %+v", report.Findings)
	}
	if got := column(t, s, `SELECT exclusive FROM items WHERE item_id='item-foo-t1'`); got != "1" {
		t.Fatalf("exclusive = %q, want 1", got)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/design/foo.md"), []byte(companionDesign), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		env, err := item.ReadStored(r, "item-foo-t1", root)
		if err != nil || !strings.Contains(string(env.Payload), `"exclusive":true`) {
			t.Fatalf("ReadStored = (%s, %v), want exclusive:true", env.Payload, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Re-sync unchanged plan produces 0 updates; changing Exclusive: false updates the row.
	if report := syncWithIndex(t, s, idx, syncAt.Add(time.Minute), docs...); report.UpdatedCount != 0 {
		t.Fatalf("unchanged re-sync UpdatedCount = %d, want 0", report.UpdatedCount)
	}
	docs[2] = doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", strings.Replace(tasksWithExclusive, "true", "false", 1)))
	if report := syncWithIndex(t, s, idx, syncAt.Add(2*time.Minute), docs...); report.UpdatedCount != 1 {
		t.Fatalf("flipped Exclusive UpdatedCount = %d, want 1", report.UpdatedCount)
	}
	if got := column(t, s, `SELECT exclusive FROM items WHERE item_id='item-foo-t1'`); got != "0" {
		t.Fatalf("exclusive after flip = %q, want 0", got)
	}

	// Invalid Exclusive value emits a non-fatal plan-task-invalid warning and skips the plan.
	docs[2] = doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", strings.Replace(tasksWithExclusive, "true", "maybe", 1)))
	bad := syncWithIndex(t, s, idx, syncAt.Add(3*time.Minute), docs...)
	if len(bad.Findings) != 0 {
		t.Fatalf("invalid Exclusive findings = %+v, want empty (non-fatal warning)", bad.Findings)
	}
	if len(bad.Warnings) == 0 || bad.Warnings[0].Rule != "plan-task-invalid" || !strings.Contains(bad.Warnings[0].Message, "Exclusive must be true or false") {
		t.Fatalf("invalid Exclusive warnings = %+v, want plan-task-invalid 'Exclusive must be true or false'", bad.Warnings)
	}
}
