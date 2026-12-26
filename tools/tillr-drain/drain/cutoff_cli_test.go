package drain_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

func TestMilestoneCutoffCLIRoundTrip(t *testing.T) {
	t.Parallel()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var hasMilestone int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('items') WHERE name='roadmap_milestone'`).Scan(&hasMilestone); err == nil && hasMilestone == 0 {
			if _, err := tx.Exec(`ALTER TABLE items ADD COLUMN roadmap_milestone TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, rank, roadmap_milestone) VALUES
			('item-1', 'item-1', 'in-queue', 1, 'a', 'v0.9: Reliable local storage'),
			('item-2', 'item-2', 'in-queue', 1, 'am', 'v0.9: Reliable local storage'),
			('item-3', 'item-3', 'in-queue', 1, 'b', 'v1.0: Offline client'),
			('item-request', 'request', 'in-queue', 1, '', '')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	// Milestone prefix cutoff.
	drain.SeedMilestoneIDsForTest(t, storePath)
	code, out := invoke(t, "cutoff", "--store", storePath, "--stop-after", "v0.9", "--json")
	if code != 0 {
		t.Fatalf("stop-after milestone exit=%d out=%s", code, out)
	}
	var st heavy.CutoffState
	if err := json.Unmarshal(out, &st); err != nil || st.Cutoff == nil || st.Cutoff.Rank != "am" || st.Cutoff.ItemID != "item-2" {
		t.Fatalf("stop-after json=%s err=%v", out, err)
	}

	// Status surfaces cutoff and the exact admission breakdown.
	code, out = invoke(t, "cutoff", "--store", storePath, "--status")
	if code != 0 || !strings.Contains(string(out), "milestone cutoff v0.9") {
		t.Fatalf("status exit=%d out=%s", code, out)
	}
	if !strings.Contains(string(out), "admitted: 3 active (3 in-queue, 0 blocked; 2 roadmap, 1 requests) | behind cutoff: 1") {
		t.Fatalf("status missing admitted breakdown: %s", out)
	}

	// Why surfaces cutoff, always marks behind-cutoff rows, and can show only admitted work.
	code, out = invoke(t, "why", "--store", storePath, "--root", t.TempDir())
	if code != 0 || !strings.Contains(string(out), "milestone cutoff v0.9") {
		t.Fatalf("why exit=%d out=%s", code, out)
	}
	if !strings.Contains(string(out), "behind-cutoff") {
		t.Fatalf("why missing behind-cutoff marker: %s", out)
	}
	code, above := invoke(t, "why", "--store", storePath, "--root", t.TempDir(), "--above-cutoff")
	if code != 0 {
		t.Fatalf("why --above-cutoff exit=%d out=%s", code, above)
	}
	if strings.Contains(string(above), "item-3") || !strings.Contains(string(above), "item-2") {
		t.Fatalf("why --above-cutoff rows=%s", above)
	}
	if !strings.Contains(string(above), "above cutoff:") {
		t.Fatalf("why --above-cutoff missing one-line summary: %s", above)
	}

	// Clear cutoff.
	code, out = invoke(t, "cutoff", "--store", storePath, "--clear", "--json")
	if code != 0 {
		t.Fatalf("clear-cutoff exit=%d out=%s", code, out)
	}
	var cleared heavy.CutoffState
	if err := json.Unmarshal(out, &cleared); err != nil || cleared.Cutoff != nil {
		t.Fatalf("clear-cutoff json=%s err=%v", out, err)
	}

	// Mutual exclusion.
	code, _ = invoke(t, "cutoff", "--store", storePath, "--stop-after", "a", "--clear")
	if code == 0 {
		t.Fatal("expected error when combining --stop-after and --clear-cutoff")
	}
}

func TestCutoffRejectsRemovedReleaseModeFaceAndFlags(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "state.db")
	if s, err := store.Open(context.Background(), storePath, true); err == nil {
		s.Close()
	} else {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"release-mode", "--store", storePath, "--enable"}, {"cutoff", "--store", storePath, "--enable"}, {"cutoff", "--store", storePath, "--disable"}} {
		if code, _ := invoke(t, args...); code == 0 {
			t.Fatalf("invoke %v succeeded; want refusal", args)
		}
	}
}
