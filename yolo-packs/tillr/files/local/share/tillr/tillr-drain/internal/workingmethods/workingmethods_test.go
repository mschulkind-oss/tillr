package workingmethods

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func openTestStore(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	s.Close()
	return dbPath
}

func TestWorkingMethodsTrackedSyncAndRetirement(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	t.Run("validate_entry_rejections", func(t *testing.T) {
		bad := []item.WorkingMethodEntry{
			{MethodKey: "BadKey", Summary: "s", Commands: []string{"cmd"}, Recipe: "r", RetireWhen: "w"},
			{MethodKey: "ok/key", Summary: strings.Repeat("s", 121), Commands: []string{"cmd"}, Recipe: "r", RetireWhen: "w"},
			{MethodKey: "ok/key", Summary: "s", Commands: []string{"cmd"}, Recipe: strings.Repeat("r", 601), RetireWhen: "w"},
			{MethodKey: "ok/key", Summary: "s", Commands: []string{"cmd"}, Recipe: strings.Repeat("x\n", 8) + "x", RetireWhen: "w"},
			{MethodKey: "ok/key", Summary: "for item-abc-1", Commands: []string{"cmd"}, Recipe: "r", RetireWhen: "w"},
			{MethodKey: "ok/key", Summary: "s", Commands: []string{"cmd"}, Recipe: "cat $YOLO_DURABLE_DIR/x", RetireWhen: "w"},
		}
		for i, e := range bad {
			if err := item.ValidateEntry(e); err == nil {
				t.Fatalf("case %d: expected ValidateEntry error, got nil", i)
			}
		}
	})

	t.Run("over_budget_summarizes_and_records_event", func(t *testing.T) {
		dbPath := openTestStore(t)
		cfg := settings.WorkingMethods{WorkerActivation: item.WorkingMethodStateActive, BriefScope: settings.BriefScopeAll}
		var entries []item.WorkingMethodEntry
		for i := 0; i < 6; i++ {
			entries = append(entries, item.WorkingMethodEntry{
				MethodKey:  fmt.Sprintf("tool/m-%02d", i),
				Summary:    fmt.Sprintf("Summary for method %02d", i),
				Commands:   []string{"tool"},
				Recipe:     fmt.Sprintf("tool --mode=%02d ", i) + strings.Repeat("--flag=value ", 20),
				RetireWhen: "never",
			})
		}
		for i := 0; i < 2; i++ {
			chunk := entries[i*3 : (i+1)*3]
			if err := SettleLandedReports(ctx, dbPath, "item-seed", fmt.Sprintf("run-seed-%d", i), "sha1", chunk, "", "", cfg, now); err != nil {
				t.Fatalf("SettleLandedReports: %v", err)
			}
		}
		rendered, res, err := StageMethodText(ctx, dbPath, StageContext{ItemID: "item-next", RunID: "run-next"}, settings.BriefScopeAll)
		if err != nil {
			t.Fatalf("StageMethodText: %v", err)
		}
		if !res.OverBudget || len(res.OverflowKeys) == 0 {
			t.Fatalf("expected OverBudget=true with overflow keys, got %+v", res)
		}
		if len(strings.TrimPrefix(rendered, "\n\n")) > MaxBriefMethodsBytes {
			t.Fatalf("rendered bytes = %d > %d", len(rendered), MaxBriefMethodsBytes)
		}
		if err := RecordBriefDeliveries(ctx, dbPath, "run-next", "item-next", res, now); err != nil {
			t.Fatalf("RecordBriefDeliveries: %v", err)
		}
		s, _ := store.Open(ctx, dbPath, false)
		defer s.Close()
		var overEvents int
		_ = s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, WorkingMethodsOverBudgetKind).Scan(&overEvents)
		})
		if overEvents != 1 {
			t.Fatalf("over-budget events = %d, want 1", overEvents)
		}
	})

	t.Run("tracked_deletion_sync_retirement", func(t *testing.T) {
		root := t.TempDir()
		dbPath := openTestStore(t)
		file := filepath.Join(root, settings.DefaultWorkingMethodsFile)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		entry := item.WorkingMethodEntry{
			MethodKey:  "pip/offline-wheelhouse",
			Summary:    "Install from local wheelhouse",
			Commands:   []string{"pip install"},
			Recipe:     "pip install --no-index --find-links /opt/wheelhouse -r requirements.txt",
			RetireWhen: "justfile wraps pip",
		}
		if err := os.WriteFile(file, []byte(item.RenderWorkingMethods([]item.WorkingMethodEntry{entry})), 0o644); err != nil {
			t.Fatal(err)
		}
		s, err := store.Open(ctx, dbPath, true)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.Sync(ctx, tx.Reader(), tx, item.SyncInput{Root: root, At: now})
			return err
		}); err != nil {
			t.Fatalf("Sync 1: %v", err)
		}
		// Delete section from tracked file and re-sync.
		if err := os.WriteFile(file, []byte("# Working methods\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.Sync(ctx, tx.Reader(), tx, item.SyncInput{Root: root, At: now.Add(time.Minute)})
			return err
		}); err != nil {
			t.Fatalf("Sync 2: %v", err)
		}
		var state, reason string
		_ = s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT state, retired_reason FROM working_methods WHERE method_key = ?`, entry.MethodKey).Scan(&state, &reason)
		})
		if state != item.WorkingMethodStateRetired || reason != item.WorkingMethodRemovedReason {
			t.Fatalf("state/reason = %q/%q, want retired/%q", state, reason, item.WorkingMethodRemovedReason)
		}
	})

	t.Run("defect_landing_and_explicit_retirement", func(t *testing.T) {
		root := t.TempDir()
		dbPath := openTestStore(t)
		cfg := settings.WorkingMethods{WorkerActivation: item.WorkingMethodStateActive}
		e1 := item.WorkingMethodEntry{
			MethodKey:  "pip/offline",
			Summary:    "Offline pip",
			Commands:   []string{"pip install"},
			Paths:      []string{"python/"},
			Recipe:     "pip install --no-index -r requirements.txt",
			RetireWhen: "fixed",
		}
		e2 := item.WorkingMethodEntry{
			MethodKey:  "go/vendor",
			Summary:    "Vendor build",
			Commands:   []string{"go build"},
			Recipe:     "go build -mod=vendor ./...",
			RetireWhen: "never",
		}
		if err := SettleLandedReports(ctx, dbPath, "item-a", "run-a", "sha1", []item.WorkingMethodEntry{e1, e2}, "", "", cfg, now); err != nil {
			t.Fatal(err)
		}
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
			t.Fatalf("RetireRunStagedForDefect: %v", err)
		}
		if len(retired) != 1 || retired[0] != "pip/offline" {
			t.Fatalf("retired = %v, want [pip/offline]", retired)
		}

		// Explicit retire on go/vendor.
		if err := RetireMethod(ctx, root, dbPath, "go/vendor", "operator", "no longer needed", false, now); err != nil {
			t.Fatalf("RetireMethod: %v", err)
		}
		s2, _ := store.Open(ctx, dbPath, false)
		defer s2.Close()
		var activeCount, retiredEvents int
		_ = s2.ReadTx(ctx, func(r *store.Reader) error {
			_ = r.QueryRow(`SELECT count(*) FROM working_methods WHERE state <> ?`, item.WorkingMethodStateRetired).Scan(&activeCount)
			return r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, WorkingMethodRetiredKind).Scan(&retiredEvents)
		})
		if activeCount != 0 || retiredEvents != 2 {
			t.Fatalf("activeCount=%d retiredEvents=%d, want 0 and 2", activeCount, retiredEvents)
		}
	})

	t.Run("informed_failure_flagless_demotion_and_contested_tracked", func(t *testing.T) {
		root := t.TempDir()
		dbPath := openTestStore(t)

		// 1. Unpromoted run-staged method settled with flagless defaults enters active;
		//    informed repeat OBSTACLE: tooling demotes it immediately to suspect (OQ-WM3 Option A).
		rsEntry := item.WorkingMethodEntry{
			MethodKey:  "go/offline-cache",
			Summary:    "Use local go cache",
			Commands:   []string{"go test"},
			Recipe:     "GOPROXY=off go test ./...",
			RetireWhen: "proxy fixed",
		}
		if err := SettleLandedReports(ctx, dbPath, "item-seed", "run-seed", "sha1", []item.WorkingMethodEntry{rsEntry}, "", "", settings.WorkingMethods{}, now); err != nil {
			t.Fatalf("SettleLandedReports: %v", err)
		}
		_, resRS, err := StageMethodText(ctx, dbPath, StageContext{ItemID: "item-rs", RunID: "run-rs"}, "")
		if err != nil {
			t.Fatalf("StageMethodText run-staged: %v", err)
		}
		if err := RecordBriefDeliveries(ctx, dbPath, "run-rs", "item-rs", resRS, now); err != nil {
			t.Fatalf("RecordBriefDeliveries run-staged: %v", err)
		}
		obsRS, err := CheckToolingObstacle(ctx, dbPath, "item-rs", "run-rs", "go test ./...", nil, "proxy error", settings.WorkingMethods{}, now)
		if err != nil {
			t.Fatalf("CheckToolingObstacle run-staged: %v", err)
		}
		if !obsRS.Matched || obsRS.AnswerInPlace || obsRS.ContestedTracked {
			t.Fatalf("unexpected run-staged obstacle result: %+v", obsRS)
		}
		s, _ := store.Open(ctx, dbPath, false)
		var rsState string
		_ = s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT state FROM working_methods WHERE method_key = ?`, rsEntry.MethodKey).Scan(&rsState)
		})
		s.Close()
		if rsState != item.WorkingMethodStateSuspect {
			t.Fatalf("run-staged state after informed failure = %q, want %q", rsState, item.WorkingMethodStateSuspect)
		}

		// 2. Tracked method stays active with a contested warning until the tracked file is updated.
		file := filepath.Join(root, settings.DefaultWorkingMethodsFile)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		trEntry := item.WorkingMethodEntry{
			MethodKey:  "pip/offline-wheelhouse",
			Summary:    "Install from local wheelhouse",
			Commands:   []string{"pip install"},
			Recipe:     "pip install --no-index --find-links /opt/wheelhouse -r requirements.txt",
			RetireWhen: "justfile wraps pip",
		}
		if err := os.WriteFile(file, []byte(item.RenderWorkingMethods([]item.WorkingMethodEntry{trEntry})), 0o644); err != nil {
			t.Fatal(err)
		}
		s2, err := store.Open(ctx, dbPath, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s2.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.Sync(ctx, tx.Reader(), tx, item.SyncInput{Root: root, At: now})
			return err
		}); err != nil {
			t.Fatalf("Sync tracked: %v", err)
		}
		s2.Close()

		_, resTr, err := StageMethodText(ctx, dbPath, StageContext{ItemID: "item-tr", RunID: "run-tr"}, "")
		if err != nil {
			t.Fatalf("StageMethodText tracked: %v", err)
		}
		if err := RecordBriefDeliveries(ctx, dbPath, "run-tr", "item-tr", resTr, now); err != nil {
			t.Fatalf("RecordBriefDeliveries tracked: %v", err)
		}
		obsTr, err := CheckToolingObstacle(ctx, dbPath, "item-tr", "run-tr", "pip install -r requirements.txt", nil, "Temporary failure", settings.WorkingMethods{}, now)
		if err != nil {
			t.Fatalf("CheckToolingObstacle tracked: %v", err)
		}
		if !obsTr.Matched || obsTr.AnswerInPlace || !obsTr.ContestedTracked {
			t.Fatalf("unexpected tracked obstacle result: %+v", obsTr)
		}
		renderedContested, _, err := StageMethodText(ctx, dbPath, StageContext{ItemID: "item-next", RunID: "run-next"}, "")
		if err != nil {
			t.Fatalf("StageMethodText contested: %v", err)
		}
		if !strings.Contains(renderedContested, "pip/offline-wheelhouse") || !strings.Contains(renderedContested, "**contested**") {
			t.Fatalf("expected active tracked method with contested warning:\n%s", renderedContested)
		}

		// Updating the tracked Markdown file advances content_hash and clears the contested warning.
		trEntry.Recipe = "pip install --no-index --find-links /opt/wheelhouse-v2 -r requirements.txt"
		if err := os.WriteFile(file, []byte(item.RenderWorkingMethods([]item.WorkingMethodEntry{trEntry})), 0o644); err != nil {
			t.Fatal(err)
		}
		s3, _ := store.Open(ctx, dbPath, true)
		if err := s3.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.Sync(ctx, tx.Reader(), tx, item.SyncInput{Root: root, At: now.Add(time.Minute)})
			return err
		}); err != nil {
			t.Fatalf("Sync updated tracked: %v", err)
		}
		s3.Close()
		renderedCleared, _, err := StageMethodText(ctx, dbPath, StageContext{ItemID: "item-after", RunID: "run-after"}, "")
		if err != nil {
			t.Fatalf("StageMethodText after update: %v", err)
		}
		if !strings.Contains(renderedCleared, "pip/offline-wheelhouse") || strings.Contains(renderedCleared, "contested") {
			t.Fatalf("expected contested warning cleared after tracked update:\n%s", renderedCleared)
		}
	})
}
