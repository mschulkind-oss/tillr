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

func TestDocDriftAuditConfigLoadingAndValidation(t *testing.T) {
	t.Parallel()
	cfg := loadRepoLoopConfig(t, "doc-drift-audit")

	if cfg.ID != "doc-drift-audit" {
		t.Fatalf("id = %q, want doc-drift-audit", cfg.ID)
	}
	if cfg.Kind != KindMetaLoop {
		t.Fatalf("kind = %q, want %q", cfg.Kind, KindMetaLoop)
	}
	if !cfg.MatchesCharter(definition.GitLandingName) || cfg.MatchesCharter("compliance") {
		t.Fatalf("unexpected charter attachment: %v", cfg.Charters)
	}
	if cfg.DocDriftAudit == nil {
		t.Fatal("expected doc_drift_audit section to be populated")
	}
	if len(cfg.DocDriftAudit.Targets) == 0 || len(cfg.DocDriftAudit.GateChecks) == 0 {
		t.Fatalf("expected non-empty targets and gate_checks, got %+v", cfg.DocDriftAudit)
	}

	t.Run("rejects invalid doc_drift_audit fields", func(t *testing.T) {
		t.Parallel()
		bad := cfg
		bad.DocDriftAudit = &DocDriftAuditConfig{
			Targets:    []string{""},
			GateChecks: []string{"scratch"},
		}
		if err := bad.Validate(); err == nil {
			t.Fatal("expected error for empty target")
		}
		bad.DocDriftAudit = &DocDriftAuditConfig{
			Targets:    []string{"README.md"},
			GateChecks: []string{"unknown-check"},
		}
		if err := bad.Validate(); err == nil {
			t.Fatal("expected error for unknown gate_check")
		}
	})
}

func TestDocDriftAuditPreconditionsAndPostconditions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := loadRepoLoopConfig(t, "doc-drift-audit")
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	t.Run("refuses StartCycle on mismatched charter", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		mismatch := cfg
		mismatch.Charters = []string{"compliance"}
		_, err := StartCycle(ctx, s, mismatch, json.RawMessage(`{}`), now)
		var refusal *RefusalError
		if !errors.As(err, &refusal) {
			t.Fatalf("expected *RefusalError, got %T: %v", err, err)
		}
	})

	t.Run("closes cleanly when doc_drift_scan has zero findings", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		cycle, err := StartCycle(ctx, s, cfg, json.RawMessage(`{}`), now)
		if err != nil {
			t.Fatalf("StartCycle: %v", err)
		}
		payload, _ := json.Marshal(DocDriftScanReport{
			ScannedAt:      now.UnixMilli(),
			TargetsChecked: []string{"README.md", "docs"},
			ChecksRun: []DocDriftCheckResult{
				{CheckID: "vantage-check", Status: "ok"},
				{CheckID: "scratch", Status: "ok"},
			},
			Findings: []DocDriftFinding{},
		})
		if _, err := RecordEvidence(ctx, s, cycle.CycleID, "doc_drift_scan", payload, now.Add(time.Second)); err != nil {
			t.Fatalf("RecordEvidence: %v", err)
		}
		res, err := CloseCycle(ctx, s, cycle.CycleID, "tillr-audit", now.Add(2*time.Second))
		if err != nil {
			t.Fatalf("CloseCycle: %v (failures=%+v)", err, res.Failures)
		}
		if !res.OK || res.State != CycleStateClosed {
			t.Fatalf("got ok=%v state=%q, want ok=true state=closed", res.OK, res.State)
		}
	})

	t.Run("refuses close when doc_drift_scan is missing or malformed or untracked", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		seedDeepDiveItemsTable(t, s)
		cycle, err := StartCycle(ctx, s, cfg, json.RawMessage(`{}`), now)
		if err != nil {
			t.Fatalf("StartCycle: %v", err)
		}
		res, err := CloseCycle(ctx, s, cycle.CycleID, "tillr-audit", now.Add(time.Second))
		assertRefusalContains(t, res, err, "evidence.doc_drift_scan")

		// Malformed finding (missing fingerprint).
		badPayload := json.RawMessage(`{
			"scanned_at": 1700000000000,
			"targets_checked": ["README.md"],
			"checks_run": [],
			"findings": [{"kind": "vantage-check", "title": "broken link"}]
		}`)
		if _, err := RecordEvidence(ctx, s, cycle.CycleID, "doc_drift_scan", badPayload, now.Add(2*time.Second)); err != nil {
			t.Fatalf("RecordEvidence: %v", err)
		}
		res, err = CloseCycle(ctx, s, cycle.CycleID, "tillr-audit", now.Add(3*time.Second))
		assertRefusalContains(t, res, err, "doc-drift-evidence-valid")

		// Valid finding without linked item_id -> refused on findings-tracked.
		untrackedPayload := json.RawMessage(`{
			"scanned_at": 1700000000000,
			"targets_checked": ["README.md"],
			"checks_run": [],
			"findings": [{"kind": "vantage-check", "title": "broken link", "summary": "missing #foo", "fingerprint": "abc123"}]
		}`)
		if _, err := RecordEvidence(ctx, s, cycle.CycleID, "doc_drift_scan", untrackedPayload, now.Add(4*time.Second)); err != nil {
			t.Fatalf("RecordEvidence: %v", err)
		}
		res, err = CloseCycle(ctx, s, cycle.CycleID, "tillr-audit", now.Add(5*time.Second))
		assertRefusalContains(t, res, err, "findings-tracked")

		// Link via doc_drift_links to a real open item -> closes cleanly.
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO items (item_id, title, state) VALUES (?, ?, ?)`, "item-doc-open", "Fix broken link", "in-queue")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := RecordEvidence(ctx, s, cycle.CycleID, "doc_drift_links", json.RawMessage(`{"links":{"abc123":"item-doc-open"}}`), now.Add(6*time.Second)); err != nil {
			t.Fatalf("RecordEvidence(doc_drift_links): %v", err)
		}
		res, err = CloseCycle(ctx, s, cycle.CycleID, "tillr-audit", now.Add(7*time.Second))
		if err != nil {
			t.Fatalf("CloseCycle after linking: %v (failures=%+v)", err, res.Failures)
		}
	})
}

func TestRunDocDriftAuditEndToEndAndDeduplication(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := loadRepoLoopConfig(t, "doc-drift-audit")
	now := time.Date(2026, 12, 7, 10, 30, 0, 0, time.UTC)

	repoRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(repoRoot, "README.md"), []byte("# README\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoRoot, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Run("clean run closes cycle with zero findings", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		cleanRunner := func(_ context.Context, _ string, name string, args ...string) (string, error) {
			if name == "uvx" || strings.HasSuffix(name, "vantage-check") {
				return `{"tool":"vantage-check","version":"0.12.0","findings":[],"failures":[]}`, nil
			}
			if name == "git" {
				return "deadbeef\n", nil
			}
			return "", nil
		}
		res, err := RunDocDriftAudit(ctx, s, cfg, DocDriftOptions{
			RepoRoot: repoRoot,
			RunCmd:   cleanRunner,
		}, "tillr-audit", now)
		if err != nil {
			t.Fatalf("RunDocDriftAudit clean: %v (failures=%+v)", err, res.Verify.Failures)
		}
		if !res.Verify.OK || res.Cycle.State != CycleStateClosed {
			t.Fatalf("got ok=%v state=%q", res.Verify.OK, res.Cycle.State)
		}
		if len(res.Report.Findings) != 0 {
			t.Fatalf("expected 0 findings, got %+v", res.Report.Findings)
		}
		if len(res.Report.ChecksRun) != 4 {
			t.Fatalf("expected 4 checks (vantage-check + 3 gate checks), got %d", len(res.Report.ChecksRun))
		}
	})

	t.Run("surfaces drift, refuses without auto-file, files and deduplicates with auto-file", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		seedDeepDiveItemsTable(t, s)
		driftRunner := func(_ context.Context, _ string, name string, args ...string) (string, error) {
			if name == "uvx" || strings.HasSuffix(name, "vantage-check") {
				return `{"tool":"vantage-check","version":"0.12.0","findings":[{"file":"docs/a.md","line":12,"severity":"error","rule":"broken-anchor","message":"missing #sec"}],"failures":[]}`, errors.New("exit status 1")
			}
			if name == "git" {
				return "deadbeef\n", nil
			}
			if len(args) > 0 {
				switch args[0] {
				case "scratch":
					return "docs/b.md:4: cites .yolo/durable/foo\n", errors.New("exit status 1")
				case "design-citations":
					return "docs/c.md: roadmap status drift\n", errors.New("exit status 1")
				case "citations":
					return "docs/d.md:8: unreachable commit abc1234\n", errors.New("exit status 1")
				}
			}
			return "", nil
		}

		// 1. Without AutoFileFindings -> refuses close on findings-tracked.
		refusedRes, err := RunDocDriftAudit(ctx, s, cfg, DocDriftOptions{
			RepoRoot:         repoRoot,
			AutoFileFindings: false,
			RunCmd:           driftRunner,
		}, "tillr-audit", now)
		assertRefusalContains(t, refusedRes.Verify, err, "findings-tracked")
		if len(refusedRes.Report.Findings) != 4 {
			t.Fatalf("expected 4 findings (vantage-check, scratch, design-citations, citations), got %d", len(refusedRes.Report.Findings))
		}

		// 2. With AutoFileFindings -> files 4 deduplicated items and closes cycle.
		filedRes, err := RunDocDriftAudit(ctx, s, cfg, DocDriftOptions{
			RepoRoot:         repoRoot,
			AutoFileFindings: true,
			RunCmd:           driftRunner,
		}, "tillr-audit", now.Add(time.Minute))
		if err != nil {
			t.Fatalf("RunDocDriftAudit auto-file: %v (failures=%+v)", err, filedRes.Verify.Failures)
		}
		if !filedRes.Verify.OK || filedRes.Cycle.State != CycleStateClosed {
			t.Fatalf("expected closed cycle, got ok=%v state=%q", filedRes.Verify.OK, filedRes.Cycle.State)
		}
		for _, f := range filedRes.Report.Findings {
			if f.ItemID == "" || f.Resolution != "filed-new" {
				t.Fatalf("expected filed-new item_id, got %+v", f)
			}
		}

		// 3. Re-running links existing open items instead of filing duplicates.
		relinkedRes, err := RunDocDriftAudit(ctx, s, cfg, DocDriftOptions{
			RepoRoot:         repoRoot,
			AutoFileFindings: true,
			RunCmd:           driftRunner,
		}, "tillr-audit", now.Add(2*time.Minute))
		if err != nil {
			t.Fatalf("RunDocDriftAudit relink: %v (failures=%+v)", err, relinkedRes.Verify.Failures)
		}
		for i, f := range relinkedRes.Report.Findings {
			if f.Resolution != "linked-existing" || f.ItemID != filedRes.Report.Findings[i].ItemID {
				t.Fatalf("expected linked-existing %q, got %+v", filedRes.Report.Findings[i].ItemID, f)
			}
		}
	})

	t.Run("sanitizes durable scratch paths in binary commands and outputs", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		seedDeepDiveItemsTable(t, s)
		durableBase := filepath.Join(t.TempDir(), ".yolo", "durable", "shard-work")
		durableRepo := filepath.Join(durableBase, "repo")
		if err := os.MkdirAll(filepath.Join(durableRepo, "docs"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(durableRepo, "README.md"), []byte("# README\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		vantageBin := filepath.Join(durableBase, "bin", "vantage-check")
		repoGateBin := filepath.Join(durableBase, "bin", "repo-gate")

		runner := func(ctx context.Context, dir, bin string, args ...string) (string, error) {
			if bin == vantageBin {
				return `{"tool":"vantage-check","version":"0.12.0","findings":[{"file":"docs/a.md","line":3,"severity":"error","rule":"broken-link","message":"missing target"}],"failures":[]}`, errors.New("exit status 1")
			}
			return "ok\n", nil
		}

		res, err := RunDocDriftAudit(ctx, s, cfg, DocDriftOptions{
			RepoRoot:         durableRepo,
			VantageBin:       vantageBin,
			RepoGatePath:     repoGateBin,
			CitationBase:     "HEAD",
			AutoFileFindings: false,
			RunCmd:           runner,
		}, "tillr-audit", now.Add(3*time.Minute))
		var refusal *RefusalError
		if !errors.As(err, &refusal) {
			t.Fatalf("expected RefusalError (not scratch-citation rejection), got err=%v", err)
		}
		if len(res.Verify.Failures) == 0 || res.Verify.Failures[0].ID != "findings-tracked" {
			t.Fatalf("expected findings-tracked refusal, got %+v", res.Verify)
		}
		for _, chk := range res.Report.ChecksRun {
			if hasScratchCitation(chk.Command) || hasScratchCitation(chk.Output) {
				t.Fatalf("unsanitized scratch path leaked into check %q: command=%q output=%q", chk.CheckID, chk.Command, chk.Output)
			}
		}
	})
}
