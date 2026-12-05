package loops

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func seedDeepDiveItemsTable(t *testing.T, s *store.Store) {
	t.Helper()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS items (
			item_id TEXT PRIMARY KEY,
			title TEXT NOT NULL,
			task TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL,
			finding TEXT NOT NULL DEFAULT '',
			intake_source TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL DEFAULT 0
		)`)
		return err
	}); err != nil {
		t.Fatalf("creating items table: %v", err)
	}
}

func insertDeepDiveItem(t *testing.T, s *store.Store, id, title, state, finding string) {
	t.Helper()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO items (item_id, title, state, finding, updated_at) VALUES (?, ?, ?, ?, ?)`,
			id, title, state, finding, time.Now().UTC().UnixMilli(),
		)
		return err
	}); err != nil {
		t.Fatalf("inserting item %s: %v", id, err)
	}
}

func TestDeepDiveAuditConfigAndPrecondition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := loadRepoLoopConfig(t, "deep-dive-audit")

	if cfg.ID != "deep-dive-audit" {
		t.Fatalf("id = %q, want deep-dive-audit", cfg.ID)
	}
	if !cfg.MatchesCharter(definition.GitLandingName) || cfg.MatchesCharter("compliance") {
		t.Fatalf("unexpected charter attachment: %v", cfg.Charters)
	}
	if cfg.DeepDiveAudit == nil || len(cfg.DeepDiveAudit.SMSpecs) == 0 {
		t.Fatalf("expected deep_dive_audit config with default sm_specs")
	}

	now := time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC)

	t.Run("populates default scope into trigger_payload when omitted", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		cycle, err := StartCycle(ctx, s, cfg, nil, now)
		if err != nil {
			t.Fatalf("StartCycle with default scope: %v", err)
		}
		var scope DeepDiveScope
		if err := json.Unmarshal(cycle.TriggerPayload, &scope); err != nil {
			t.Fatalf("decoding trigger_payload: %v", err)
		}
		if len(scope.Packages) == 0 || len(scope.ReferenceDocs) == 0 || len(scope.SMSpecs) == 0 {
			t.Fatalf("expected populated default scope, got %+v", scope)
		}
	})

	t.Run("refuses start when target scope is empty", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		noDefaults := cfg
		noDefaults.DeepDiveAudit = nil
		_, err := StartCycle(ctx, s, noDefaults, json.RawMessage(`{"packages":[],"reference_docs":[],"sm_specs":[]}`), now)
		if err == nil {
			t.Fatalf("expected refusal for empty scope, got nil")
		}
		var refusal *RefusalError
		if !errors.As(err, &refusal) {
			t.Fatalf("expected *RefusalError, got %T: %v", err, err)
		}
		if len(refusal.Failures) != 1 || refusal.Failures[0].ID != "scope-declared" {
			t.Fatalf("unexpected failures: %+v", refusal.Failures)
		}
	})
}

func TestDeepDiveAuditCleanPassAndStatemapNA(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := loadRepoLoopConfig(t, "deep-dive-audit")
	now := time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC)

	t.Run("clean pass with statemap check, export --md --check, gen --go --check, and code anchors", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		seedDeepDiveItemsTable(t, s)

		repoRoot := t.TempDir()
		specPath := filepath.Join(repoRoot, "pkg", "router", "router.sm")
		docPath := filepath.Join(repoRoot, "docs", "reference", "router-transitions.md")
		goPath := filepath.Join(repoRoot, "pkg", "router", "router.go")
		if err := os.MkdirAll(filepath.Dir(specPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(docPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(specPath, []byte("machine router\n  package router\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(docPath, []byte("---\nupdated: 2026-12-04\n---\n# router\nUses handleTransition.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goPath, []byte("package router\nfunc handleTransition() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		var invoked []string
		fakeRunner := func(ctx context.Context, dir, name string, args ...string) (string, error) {
			invoked = append(invoked, name+" "+strings.Join(args, " "))
			return `{"ok": true}`, nil
		}

		res, err := RunDeepDiveAudit(ctx, s, cfg, DeepDiveOptions{
			RepoRoot:      repoRoot,
			Packages:      []string{"pkg/router"},
			ReferenceDocs: []string{"docs/reference/router-transitions.md"},
			SMSpecs: []SMSpecTarget{
				{
					Spec:    "pkg/router/router.sm",
					Package: "router",
					GoOut:   "pkg/router/zz_generated_transitions.go",
					MdOut:   "docs/reference/router-transitions.md",
				},
			},
			CodeAnchors: []CodeAnchorCheck{
				{
					ID:      "router-handler",
					Doc:     "docs/reference/router-transitions.md",
					File:    "pkg/router/router.go",
					Symbols: []string{"handleTransition"},
				},
			},
			MaxDocAgeDays: 30,
			StatemapBin:   "statemap",
			CommandRunner: fakeRunner,
		}, "auditor", now)
		if err != nil {
			t.Fatalf("RunDeepDiveAudit clean pass failed: %v (failures=%+v)", err, res.Verify.Failures)
		}
		if !res.Verify.OK || res.Cycle.State != CycleStateClosed {
			t.Fatalf("got ok=%v state=%q, want ok=true state=closed", res.Verify.OK, res.Cycle.State)
		}
		if res.Statemap.Status != "ok" || res.Statemap.SpecsChecked != 1 {
			t.Fatalf("unexpected statemap result: %+v", res.Statemap)
		}
		if len(invoked) != 3 {
			t.Fatalf("expected 3 statemap commands (check, export, gen), got %d: %v", len(invoked), invoked)
		}
		if len(res.ReferenceAudit.Findings) != 0 {
			t.Fatalf("expected 0 findings, got %+v", res.ReferenceAudit.Findings)
		}
	})

	t.Run("explicit N/A when no .sm specs exist for target packages", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		seedDeepDiveItemsTable(t, s)

		repoRoot := t.TempDir()
		docPath := filepath.Join(repoRoot, "docs", "reference", "plain.md")
		if err := os.MkdirAll(filepath.Dir(docPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(docPath, []byte("# plain\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		res, err := RunDeepDiveAudit(ctx, s, cfg, DeepDiveOptions{
			RepoRoot:      repoRoot,
			Packages:      []string{"pkg/plain"},
			ReferenceDocs: []string{"docs/reference/plain.md"},
			SMSpecs:       []SMSpecTarget{},
			CodeAnchors:   []CodeAnchorCheck{},
		}, "auditor", now)
		if err != nil {
			t.Fatalf("RunDeepDiveAudit N/A failed: %v (failures=%+v)", err, res.Verify.Failures)
		}
		if res.Statemap.Status != "na" || res.Statemap.NAReason == "" {
			t.Fatalf("expected statemap status=na with na_reason, got %+v", res.Statemap)
		}
		if !res.Verify.OK || res.Cycle.State != CycleStateClosed {
			t.Fatalf("expected closed cycle, got ok=%v state=%q", res.Verify.OK, res.Cycle.State)
		}
	})

	t.Run("refuses statemap N/A when .sm specs were declared in scope", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		cycle, err := StartCycle(ctx, s, cfg, json.RawMessage(`{
			"packages": ["pkg/router"],
			"reference_docs": ["docs/reference/router-transitions.md"],
			"sm_specs": ["pkg/router/router.sm"]
		}`), now)
		if err != nil {
			t.Fatalf("StartCycle: %v", err)
		}
		if _, err := RecordEvidence(ctx, s, cycle.CycleID, "audit_scope", cycle.TriggerPayload, now); err != nil {
			t.Fatal(err)
		}
		if _, err := RecordEvidence(ctx, s, cycle.CycleID, "statemap_results", json.RawMessage(`{
			"status": "na",
			"na_reason": "skipped",
			"specs_checked": 0,
			"results": []
		}`), now); err != nil {
			t.Fatal(err)
		}
		if _, err := RecordEvidence(ctx, s, cycle.CycleID, "reference_audit", json.RawMessage(`{
			"docs_checked": [],
			"anchors_checked": [],
			"findings": []
		}`), now); err != nil {
			t.Fatal(err)
		}
		res, err := CloseCycle(ctx, s, cycle.CycleID, "auditor", now)
		assertRefusalContains(t, res, err, "statemap-verified")
	})
}

func TestDeepDiveAuditFindingsRefusalAndTracking(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := loadRepoLoopConfig(t, "deep-dive-audit")
	now := time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC)

	setupDriftedRepo := func(t *testing.T) string {
		t.Helper()
		repoRoot := t.TempDir()
		docPath := filepath.Join(repoRoot, "docs", "reference", "router-transitions.md")
		goPath := filepath.Join(repoRoot, "pkg", "router", "router.go")
		if err := os.MkdirAll(filepath.Dir(docPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(goPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(docPath, []byte("---\nupdated: 2026-10-01\n---\n# router\nReferences oldHandler.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goPath, []byte("package router\nfunc renamedHandler() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return repoRoot
	}

	t.Run("unlinked finding blocks close and linking an open item allows clean close", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		seedDeepDiveItemsTable(t, s)
		insertDeepDiveItem(t, s, "item-closed-1", "Old closed item", "closed", "")
		insertDeepDiveItem(t, s, "item-open-1", "Track router drift", "in-queue", "")

		repoRoot := setupDriftedRepo(t)
		res, err := RunDeepDiveAudit(ctx, s, cfg, DeepDiveOptions{
			RepoRoot:      repoRoot,
			Packages:      []string{"pkg/router"},
			ReferenceDocs: []string{"docs/reference/router-transitions.md"},
			SMSpecs:       []SMSpecTarget{},
			CodeAnchors: []CodeAnchorCheck{
				{
					ID:      "router-handler",
					Doc:     "docs/reference/router-transitions.md",
					File:    "pkg/router/router.go",
					Symbols: []string{"oldHandler"},
				},
			},
			MaxDocAgeDays:    0,
			AutoFileFindings: false,
		}, "auditor", now)
		assertRefusalContains(t, res.Verify, err, "findings-tracked")
		if res.Cycle.State != CycleStateOpen {
			t.Fatalf("expected cycle to remain open on refusal, got %q", res.Cycle.State)
		}
		if len(res.ReferenceAudit.Findings) != 1 {
			t.Fatalf("expected 1 finding, got %+v", res.ReferenceAudit.Findings)
		}
		fid := res.ReferenceAudit.Findings[0].ID

		// Linking to a closed item must still be refused.
		linkClosed, _ := json.Marshal(map[string]any{
			"links": map[string]string{fid: "item-closed-1"},
		})
		if _, err := RecordEvidence(ctx, s, res.Cycle.CycleID, "finding_links", linkClosed, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		res2, err2 := CloseCycle(ctx, s, res.Cycle.CycleID, "auditor", now.Add(time.Minute))
		assertRefusalContains(t, res2, err2, "findings-tracked")

		// Linking to an existing open item allows clean closure.
		linkOpen, _ := json.Marshal(map[string]any{
			"links": map[string]string{fid: "item-open-1"},
		})
		if _, err := RecordEvidence(ctx, s, res.Cycle.CycleID, "finding_links", linkOpen, now.Add(2*time.Minute)); err != nil {
			t.Fatal(err)
		}
		res3, err3 := CloseCycle(ctx, s, res.Cycle.CycleID, "auditor", now.Add(2*time.Minute))
		if err3 != nil {
			t.Fatalf("CloseCycle after linking open item failed: %v (failures=%+v)", err3, res3.Failures)
		}
		if !res3.OK || res3.State != CycleStateClosed {
			t.Fatalf("got ok=%v state=%q, want ok=true state=closed", res3.OK, res3.State)
		}
	})

	t.Run("auto-filing creates deduplicated open items and reuses them on repeat runs", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		seedDeepDiveItemsTable(t, s)
		repoRoot := setupDriftedRepo(t)

		opts := DeepDiveOptions{
			RepoRoot:      repoRoot,
			Packages:      []string{"pkg/router"},
			ReferenceDocs: []string{"docs/reference/router-transitions.md"},
			SMSpecs:       []SMSpecTarget{},
			CodeAnchors: []CodeAnchorCheck{
				{
					ID:      "router-handler",
					Doc:     "docs/reference/router-transitions.md",
					File:    "pkg/router/router.go",
					Symbols: []string{"oldHandler"},
				},
			},
			MaxDocAgeDays:    30,
			AutoFileFindings: true,
		}

		res1, err := RunDeepDiveAudit(ctx, s, cfg, opts, "auditor", now)
		if err != nil {
			t.Fatalf("first RunDeepDiveAudit with AutoFileFindings failed: %v", err)
		}
		if len(res1.ReferenceAudit.Findings) != 2 {
			t.Fatalf("expected 2 findings (stale doc + code anchor), got %+v", res1.ReferenceAudit.Findings)
		}
		for _, f := range res1.ReferenceAudit.Findings {
			if f.ItemID == "" || f.Resolution != "filed-new" {
				t.Fatalf("expected filed-new with item_id, got %+v", f)
			}
		}

		// Second run with identical findings must deduplicate against the open items.
		res2, err := RunDeepDiveAudit(ctx, s, cfg, opts, "auditor", now.Add(time.Hour))
		if err != nil {
			t.Fatalf("second RunDeepDiveAudit failed: %v", err)
		}
		for i, f := range res2.ReferenceAudit.Findings {
			if f.Resolution != "linked-existing" {
				t.Fatalf("finding %d resolution = %q, want linked-existing", i, f.Resolution)
			}
			if f.ItemID != res1.ReferenceAudit.Findings[i].ItemID {
				t.Fatalf("finding %d item_id = %q, want deduplicated %q", i, f.ItemID, res1.ReferenceAudit.Findings[i].ItemID)
			}
		}

		// Confirm only 2 rows exist in items (no duplicates).
		var count int
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&count)
		}); err != nil {
			t.Fatal(err)
		}
		if count != 2 {
			t.Fatalf("items count = %d, want 2", count)
		}
	})
}
