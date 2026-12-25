package item_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
	_ "modernc.org/sqlite"
)

func TestTrunkRepairSchemaMigrationDefaultsExistingToFalse(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy.sqlite3")

	// Initialize a valid store, insert an item, then drop trunk_repair to simulate a pre-trunk_repair DB.
	initStore, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := initStore.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES ('item-legacy', 'Legacy', 'in-queue', 0)`)
		return err
	}); err != nil {
		initStore.Close()
		t.Fatal(err)
	}
	initStore.Close()

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// The current partial index references trunk_repair and did not exist in the legacy schema.
	if _, err := rawDB.Exec(`DROP INDEX items_plannable_terminal`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(`ALTER TABLE items DROP COLUMN trunk_repair`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	rawDB.Close()

	// Read-only open on pre-trunk_repair store defaults TrunkRepair to false without migrating.
	ro, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		env, err := item.ReadStored(r, "item-legacy", t.TempDir())
		if err != nil {
			return err
		}
		var got struct {
			TrunkRepair bool `json:"trunk_repair"`
		}
		if err := json.Unmarshal(env.Payload, &got); err != nil {
			return err
		}
		if got.TrunkRepair {
			t.Fatalf("legacy read-only TrunkRepair = true, want false")
		}
		return nil
	}); err != nil {
		ro.Close()
		t.Fatal(err)
	}
	ro.Close()

	// Read-write open runs RegisterColumn migration and defaults existing rows to 0.
	rw, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	if got := column(t, rw, `SELECT trunk_repair FROM items WHERE item_id='item-legacy'`); got != "0" {
		t.Fatalf("migrated trunk_repair = %q, want 0", got)
	}
}

func TestTrunkRepairSyncParsesAndPersistsBlockAttribute(t *testing.T) {
	s := syncStore(t)
	repairBlock := strings.Replace(goodBlock, `paths="tools/thing/"`, `paths="tools/thing/" trunk_repair="true"`, 1)
	runSync(t, s, "", doc("docs/a.md", repairBlock))
	if got := column(t, s, `SELECT trunk_repair FROM items`); got != "1" {
		t.Fatalf("trunk_repair after create = %q, want 1", got)
	}
	if report := runSync(t, s, "", doc("docs/a.md", repairBlock)); report.UpdatedCount != 0 {
		t.Fatalf("re-sync not idempotent: %+v", report)
	}
	if report := runSync(t, s, "", doc("docs/a.md", goodBlock)); report.UpdatedCount != 1 {
		t.Fatalf("removing trunk_repair did not update: %+v", report)
	}
	if got := column(t, s, `SELECT trunk_repair FROM items`); got != "0" {
		t.Fatalf("trunk_repair after removal = %q, want 0", got)
	}

	// Invalid trunk_repair value produces a finding.
	badBlock := strings.Replace(goodBlock, `paths="tools/thing/"`, `paths="tools/thing/" trunk_repair="yes"`, 1)
	badReport := runSync(t, s, "", doc("docs/a.md", badBlock))
	if len(badReport.Findings) == 0 || badReport.Findings[0].Rule != "invalid-trunk-repair" {
		t.Fatalf("invalid trunk_repair findings = %+v, want invalid-trunk-repair", badReport.Findings)
	}
}

func TestCompanionPlanSyncPersistsAndValidatesTrunkRepair(t *testing.T) {
	s := syncStore(t)
	idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
	tasksWithRepair := `## Tasks

### Task t1: Fix red trunk test

- **TrunkRepair:** true
- **Criteria:**
  - **c1:** Red test passes.
`
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", companionRoadmap),
		doc("docs/design/foo.md", companionDesign),
		doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", tasksWithRepair)),
	}
	report := syncWithIndex(t, s, idx, syncAt, docs...)
	if len(report.Findings) != 0 {
		t.Fatalf("findings: %+v", report.Findings)
	}
	if got := column(t, s, `SELECT trunk_repair FROM items WHERE item_id='item-foo-t1'`); got != "1" {
		t.Fatalf("trunk_repair = %q, want 1", got)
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
		if err != nil || !strings.Contains(string(env.Payload), `"trunk_repair":true`) {
			t.Fatalf("ReadStored = (%s, %v), want trunk_repair:true", env.Payload, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	docs[2] = doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", strings.Replace(tasksWithRepair, "true", "false", 1)))
	if report := syncWithIndex(t, s, idx, syncAt.Add(time.Minute), docs...); report.UpdatedCount != 1 {
		t.Fatalf("flipped TrunkRepair UpdatedCount = %d, want 1", report.UpdatedCount)
	}
	if got := column(t, s, `SELECT trunk_repair FROM items WHERE item_id='item-foo-t1'`); got != "0" {
		t.Fatalf("trunk_repair after flip = %q, want 0", got)
	}

	docs[2] = doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", strings.Replace(tasksWithRepair, "true", "maybe", 1)))
	bad := syncWithIndex(t, s, idx, syncAt.Add(2*time.Minute), docs...)
	if len(bad.Findings) != 0 {
		t.Fatalf("invalid TrunkRepair findings = %+v, want empty (non-fatal warning)", bad.Findings)
	}
	if len(bad.Warnings) == 0 || bad.Warnings[0].Rule != "plan-task-invalid" || !strings.Contains(bad.Warnings[0].Message, "TrunkRepair must be true or false") {
		t.Fatalf("invalid TrunkRepair warnings = %+v, want plan-task-invalid 'TrunkRepair must be true or false'", bad.Warnings)
	}
}
