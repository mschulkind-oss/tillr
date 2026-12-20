package workingmethods

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func openSettleStore(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	s.Close()
	return dbPath
}

func countRows(t *testing.T, dbPath, query string, args ...any) int {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, dbPath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.ReadTx(ctx, func(r *store.Reader) error { return r.QueryRow(query, args...).Scan(&n) }); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSettleLandedReportsDedupMalformedAndDefectRetirement(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	cfg := settings.WorkingMethods{WorkerActivation: item.WorkingMethodStateActive}
	dbPath := openSettleStore(t)

	e1 := item.WorkingMethodEntry{
		MethodKey: "pip/offline", Summary: "Offline pip", Commands: []string{"pip install"},
		Paths: []string{"python/"}, Recipe: "pip install --no-index -r requirements.txt", RetireWhen: "fixed",
	}
	if err := SettleLandedReports(ctx, dbPath, "item-a", "run-a", "sha1", []item.WorkingMethodEntry{e1}, "", "", cfg, now); err != nil {
		t.Fatal(err)
	}
	// Same method_key again, and the same (commands, recipe) under a new key.
	dup := e1
	dup.MethodKey = "pip/offline-copy"
	if err := SettleLandedReports(ctx, dbPath, "item-b", "run-b", "sha2", []item.WorkingMethodEntry{e1, dup}, "", "", cfg, now); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, dbPath, `SELECT count(*) FROM working_methods`); n != 1 {
		t.Fatalf("working_methods rows = %d, want 1 after dedup", n)
	}
	if n := countRows(t, dbPath, `SELECT count(*) FROM working_method_reports`); n < 2 {
		t.Fatalf("working_method_reports rows = %d, want provenance for both runs", n)
	}

	// Malformed footer entries are logged and do not fail settlement.
	if err := SettleLandedReports(ctx, dbPath, "item-c", "run-c", "sha3", nil, "bad entry", "{raw}", cfg, now); err != nil {
		t.Fatalf("malformed settle returned error: %v", err)
	}
	if n := countRows(t, dbPath, `SELECT count(*) FROM events WHERE kind = 'item.working-method-malformed'`); n != 1 {
		t.Fatalf("malformed events = %d, want 1", n)
	}

	// A landed defect-* repair retires the matching run-staged method.
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, body_ref, state, allowed_paths, updated_at) VALUES ('defect-abc123', 'make ` + "`" + `pip install -r requirements.txt` + "`" + ` work', '', 'in-queue', '["python/"]', 1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'defect-abc123'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	retired, err := RetireRunStagedForDefect(ctx, dbPath, "defect-abc123", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(retired) != 1 || retired[0] != "pip/offline" {
		t.Fatalf("retired = %v, want [pip/offline]", retired)
	}
	if n := countRows(t, dbPath, `SELECT count(*) FROM events WHERE kind = ?`, WorkingMethodRetiredKind); n != 1 {
		t.Fatalf("retired events = %d, want 1", n)
	}
}

func TestSettleLandedReportsFlaglessDefaultActivatesImmediately(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	dbPath := openSettleStore(t)

	e := item.WorkingMethodEntry{
		MethodKey: "pip/offline", Summary: "Offline pip", Commands: []string{"pip install"},
		Paths: []string{"python/"}, Recipe: "pip install --no-index -r requirements.txt", RetireWhen: "fixed",
	}
	// Zero-valued settings.WorkingMethods{} represents flagless defaults (OQ-WM1 Option B).
	if err := SettleLandedReports(ctx, dbPath, "item-a", "run-a", "sha1", []item.WorkingMethodEntry{e}, "", "", settings.WorkingMethods{}, now); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, dbPath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var origin, state string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT origin, state FROM working_methods WHERE method_key = ?`, e.MethodKey).Scan(&origin, &state)
	}); err != nil {
		t.Fatal(err)
	}
	if origin != item.WorkingMethodOriginRunStaged || state != item.WorkingMethodStateActive {
		t.Fatalf("origin/state = %q/%q, want run-staged/active", origin, state)
	}
}

func TestRetireRunStagedForDefectSelectsCriterionInNaturalOrder(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	cfg := settings.WorkingMethods{WorkerActivation: item.WorkingMethodStateActive}
	dbPath := openSettleStore(t)

	e := item.WorkingMethodEntry{
		MethodKey: "gotest/pkg-x", Summary: "Test pkg x", Commands: []string{"go test ./pkg/x"},
		Recipe: "go test ./pkg/x", RetireWhen: "fixed",
	}
	if err := SettleLandedReports(ctx, dbPath, "item-a", "run-a", "sha1", []item.WorkingMethodEntry{e}, "", "", cfg, now); err != nil {
		t.Fatal(err)
	}

	// The defect title has no backtick command, so the command comes from item_criteria.
	// Lexically "c10" sorts before "c2"; natural order must pick c2 (the matching command).
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, body_ref, state, allowed_paths, updated_at) VALUES ('defect-nat001', 'fix the pkg x tests', '', 'in-queue', '[]', 1)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_criteria (item_id, criterion_id, text, state) VALUES ('defect-nat001', 'c10', 'Command: ` + "`" + `go vet ./other` + "`" + `', '')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_criteria (item_id, criterion_id, text, state) VALUES ('defect-nat001', 'c2', 'Command: ` + "`" + `go test ./pkg/x` + "`" + `', '')`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'defect-nat001'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	retired, err := RetireRunStagedForDefect(ctx, dbPath, "defect-nat001", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(retired) != 1 || retired[0] != "gotest/pkg-x" {
		t.Fatalf("retired = %v, want [gotest/pkg-x]", retired)
	}
}
