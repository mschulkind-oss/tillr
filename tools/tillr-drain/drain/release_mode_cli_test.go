package drain_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

func TestReleaseModeCLIRoundTrip(t *testing.T) {
	t.Parallel()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	code, out := invoke(t, "release-mode", "--store", storePath, "--enable", "--json")
	if code != 0 {
		t.Fatalf("enable exit=%d out=%s", code, out)
	}
	var st heavy.ReleaseModeState
	if err := json.Unmarshal(out, &st); err != nil || !st.Enabled {
		t.Fatalf("enable json=%s err=%v", out, err)
	}

	code, out = invoke(t, "release-mode", "--store", storePath, "--status")
	if code != 0 || !strings.Contains(string(out), "release mode enabled") {
		t.Fatalf("status exit=%d out=%s", code, out)
	}

	code, out = invoke(t, "release-mode", "--store", storePath, "--disable", "--json")
	if code != 0 {
		t.Fatalf("disable exit=%d out=%s", code, out)
	}
	if err := json.Unmarshal(out, &st); err != nil || st.Enabled {
		t.Fatalf("disable json=%s err=%v", out, err)
	}
}

func TestReleaseCutoffCLIRoundTrip(t *testing.T) {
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
			('item-3', 'item-3', 'in-queue', 1, 'b', 'v1.0: Offline client')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	// Milestone prefix cutoff.
	code, out := invoke(t, "release-mode", "--store", storePath, "--stop-after", "v0.9", "--json")
	if code != 0 {
		t.Fatalf("stop-after milestone exit=%d out=%s", code, out)
	}
	var st heavy.ReleaseModeState
	if err := json.Unmarshal(out, &st); err != nil || st.Cutoff == nil || st.Cutoff.Rank != "am" || st.Cutoff.ItemID != "item-2" || st.Enabled {
		t.Fatalf("stop-after json=%s err=%v", out, err)
	}

	// Status surfaces cutoff.
	code, out = invoke(t, "release-mode", "--store", storePath, "--status")
	if code != 0 || !strings.Contains(string(out), "cutoff=v0.9") {
		t.Fatalf("status exit=%d out=%s", code, out)
	}

	// Why surfaces cutoff.
	code, out = invoke(t, "why", "--store", storePath)
	if code != 0 || !strings.Contains(string(out), "release mode: cutoff=v0.9") {
		t.Fatalf("why exit=%d out=%s", code, out)
	}

	// Clear cutoff.
	code, out = invoke(t, "release-mode", "--store", storePath, "--clear-cutoff", "--json")
	if code != 0 {
		t.Fatalf("clear-cutoff exit=%d out=%s", code, out)
	}
	var cleared heavy.ReleaseModeState
	if err := json.Unmarshal(out, &cleared); err != nil || cleared.Cutoff != nil {
		t.Fatalf("clear-cutoff json=%s err=%v", out, err)
	}

	// Mutual exclusion.
	code, _ = invoke(t, "release-mode", "--store", storePath, "--stop-after", "a", "--clear-cutoff")
	if code == 0 {
		t.Fatal("expected error when combining --stop-after and --clear-cutoff")
	}
}
