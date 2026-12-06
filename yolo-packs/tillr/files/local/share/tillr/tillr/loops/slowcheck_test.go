package loops

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func seedGateVerdictEvent(t *testing.T, s *store.Store, at time.Time, verdictID string, checks []map[string]any) {
	t.Helper()
	ctx := context.Background()
	payload, err := json.Marshal(map[string]any{
		"verdict_id": verdictID,
		"result":     "pass",
		"checks":     checks,
	})
	if err != nil {
		t.Fatalf("marshal verdict payload: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, ?, ?, ?)`,
			at.UnixMilli(), "gate.verdict", "gate_verdict", verdictID, string(payload),
		)
		return err
	}); err != nil {
		t.Fatalf("insert gate.verdict event: %v", err)
	}
}

func TestSlowCheckConfigValidation(t *testing.T) {
	t.Parallel()

	invalidCases := []struct {
		name string
		cfg  SlowCheckAuditConfig
	}{
		{
			name: "bad window",
			cfg:  SlowCheckAuditConfig{Window: "not-a-duration"},
		},
		{
			name: "non-positive baseline_window",
			cfg:  SlowCheckAuditConfig{BaselineWindow: "0s"},
		},
		{
			name: "negative fast_default_budget_ms",
			cfg:  SlowCheckAuditConfig{FastDefaultBudgetMS: -1},
		},
		{
			name: "invalid check_budgets tier",
			cfg: SlowCheckAuditConfig{
				CheckBudgets: map[string]CheckBudgetConfig{
					"documents": {Tier: "medium", BudgetMS: 1000},
				},
			},
		},
	}

	for _, tc := range invalidCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := tc.cfg.Validate(); err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}
}

func TestScanSlowChecksThresholdAndBaseline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	cfg := loadRepoLoopConfig(t, "slow-check-audit")

	checksDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(checksDir, "format.json"), []byte(`{"id":"format","tier":"fast","budget_ms":400}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checksDir, "go-affected.json"), []byte(`{"id":"go-affected","tier":"heavy"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	// Baseline verdicts (2-3 days ago).
	for i := 0; i < 3; i++ {
		seedGateVerdictEvent(t, s, now.Add(-time.Duration(48+i)*time.Hour), fmt.Sprintf("v-base-%d", i), []map[string]any{
			{"check_id": "format", "duration_ms": 150 + i*20, "cpu_time_ms": 100 + i*10, "execution": "ran"},
			{"check_id": "go-affected", "duration_ms": 20000 + i*1000, "cpu_time_ms": 60000, "execution": "ran"},
			{"check_id": "documents", "duration_ms": 800, "cpu_time_ms": 500, "execution": "ran"},
			{"check_id": "documents", "duration_ms": 0, "cpu_time_ms": 0, "execution": "not-run"},
		})
	}

	// Current window verdicts:
	// - format: fast check regresses past 400ms budget (p50=600, p95=900, baseline p50=170 -> delta=+430)
	// - go-affected: heavy check stays under 40000ms wall budget, but regresses past 120000ms CPU budget (cpu_p50=140000, cpu_p95=160000)
	// - documents: stays under 2000ms budget (plus reused 9999ms and not-run 0ms entries that must be ignored)
	// - skipped-check: only has 2 ran samples and 2 not-run 0ms entries -> must not reach min_samples=3
	current := []struct {
		fmtDur int
		gaDur  int
		gaCPU  int
		docDur int
		docEx  string
	}{
		{500, 30000, 130000, 900, "ran"},
		{600, 32000, 140000, 1000, "ran"},
		{900, 35000, 160000, 1100, "ran"},
		{0, 0, 0, 9999, "reused"},
	}
	for i, c := range current {
		checks := []map[string]any{
			{"check_id": "documents", "duration_ms": c.docDur, "execution": c.docEx},
			{"check_id": "format", "duration_ms": 0, "cpu_time_ms": 0, "execution": "not-run"},
			{"check_id": "go-affected", "duration_ms": 0, "cpu_time_ms": 0, "execution": "not-run"},
		}
		if i < 2 {
			checks = append(checks, map[string]any{"check_id": "skipped-check", "duration_ms": 5000, "execution": "ran"})
		} else {
			checks = append(checks, map[string]any{"check_id": "skipped-check", "duration_ms": 0, "execution": "not-run"})
		}
		if c.fmtDur > 0 {
			checks = append(checks, map[string]any{"check_id": "format", "duration_ms": c.fmtDur, "cpu_time_ms": 300, "execution": "ran"})
		}
		if c.gaDur > 0 {
			checks = append(checks, map[string]any{"check_id": "go-affected", "duration_ms": c.gaDur, "cpu_time_ms": c.gaCPU, "execution": "ran"})
		}
		seedGateVerdictEvent(t, s, now.Add(-time.Duration(4-i)*time.Hour), fmt.Sprintf("v-cur-%d", i), checks)
	}

	report, err := ScanSlowChecks(ctx, s, cfg, SlowCheckOptions{ChecksDir: checksDir}, now)
	if err != nil {
		t.Fatalf("ScanSlowChecks: %v", err)
	}
	if report.VerdictsScanned != 4 || report.BaselineVerdicts != 3 {
		t.Fatalf("verdicts=%d baseline=%d, want 4 and 3", report.VerdictsScanned, report.BaselineVerdicts)
	}
	if len(report.ChecksEvaluated) != 3 {
		t.Fatalf("expected 3 evaluated checks, got %d (%+v)", len(report.ChecksEvaluated), report.ChecksEvaluated)
	}
	if len(report.Regressions) != 2 {
		t.Fatalf("expected 2 regressions (format, go-affected), got %d (%+v)", len(report.Regressions), report.Regressions)
	}

	byID := map[string]SlowCheckRegression{}
	for _, r := range report.Regressions {
		byID[r.CheckID] = r
	}

	fmtReg, ok := byID["format"]
	if !ok {
		t.Fatalf("expected format regression, got %+v", report.Regressions)
	}
	if fmtReg.Tier != "fast" || fmtReg.BudgetMS != 400 || fmtReg.P50MS != 600 || fmtReg.P95MS != 900 || fmtReg.BaselineDeltaMS != 430 {
		t.Fatalf("unexpected format regression stats: %+v", fmtReg)
	}

	gaReg, ok := byID["go-affected"]
	if !ok {
		t.Fatalf("expected go-affected CPU regression, got %+v", report.Regressions)
	}
	if gaReg.Tier != "heavy" || gaReg.CPUP50MS != 140000 || gaReg.CPUP95MS != 160000 || gaReg.BaselineCPUDeltaMS != 80000 {
		t.Fatalf("unexpected go-affected regression stats: %+v", gaReg)
	}
}

func TestRunSlowCheckAuditDeduplicationAndVerification(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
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
		t.Fatal(err)
	}
	cfg := loadRepoLoopConfig(t, "slow-check-audit")
	now := time.Date(2026, 12, 6, 15, 0, 0, 0, time.UTC)

	for i := 0; i < 3; i++ {
		seedGateVerdictEvent(t, s, now.Add(-time.Duration(i+1)*time.Hour), fmt.Sprintf("v-slow-%d", i), []map[string]any{
			{"check_id": "documents", "duration_ms": 2500 + i*300, "execution": "ran"},
		})
	}

	// 1. Without AutoFileRegressions -> refuses close on regressions-tracked.
	res1, err := RunSlowCheckAudit(ctx, s, cfg, SlowCheckOptions{AutoFileRegressions: false}, "tillr-audit", now)
	assertRefusalContains(t, res1.Verify, err, "regressions-tracked")
	if res1.Cycle.State != CycleStateOpen {
		t.Fatalf("cycle state = %q, want open", res1.Cycle.State)
	}

	// 2. With AutoFileRegressions -> files a new item and closes cleanly.
	res2, err := RunSlowCheckAudit(ctx, s, cfg, SlowCheckOptions{AutoFileRegressions: true}, "tillr-audit", now.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("RunSlowCheckAudit auto-file: %v (failures=%+v)", err, res2.Verify.Failures)
	}
	if !res2.Verify.OK || res2.Cycle.State != CycleStateClosed {
		t.Fatalf("expected closed cycle, got ok=%v state=%q", res2.Verify.OK, res2.Cycle.State)
	}
	if len(res2.Report.Regressions) != 1 || res2.Report.Regressions[0].Resolution != "filed-new" || res2.Report.Regressions[0].ItemID == "" {
		t.Fatalf("expected 1 filed-new regression, got %+v", res2.Report.Regressions)
	}
	firstItemID := res2.Report.Regressions[0].ItemID

	// 3. Second run while item is still open -> links to the existing item without duplicating.
	res3, err := RunSlowCheckAudit(ctx, s, cfg, SlowCheckOptions{AutoFileRegressions: true}, "tillr-audit", now.Add(10*time.Minute))
	if err != nil {
		t.Fatalf("second RunSlowCheckAudit: %v", err)
	}
	if res3.Report.Regressions[0].Resolution != "linked-existing" || res3.Report.Regressions[0].ItemID != firstItemID {
		t.Fatalf("expected linked-existing to %s, got %+v", firstItemID, res3.Report.Regressions[0])
	}

	// 4. Close the tracked item -> next manual link to that closed item must be refused.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = ?`, firstItemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cycle4, err := StartCycle(ctx, s, cfg, json.RawMessage(`{}`), now.Add(15*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	scanPayload, _ := json.Marshal(SlowCheckScanReport{
		WindowStart:     now.Add(-24 * time.Hour).UnixMilli(),
		WindowEnd:       now.UnixMilli(),
		VerdictsScanned: 3,
		ChecksEvaluated: []CheckTimingStats{},
		Regressions: []SlowCheckRegression{
			{
				CheckID:         "documents",
				Tier:            "fast",
				Samples:         3,
				BudgetMS:        2000,
				P50MS:           2800,
				P95MS:           3100,
				BaselineDeltaMS: 500,
				Fingerprint:     "documents:fast",
				ItemID:          firstItemID,
			},
		},
	})
	if _, err := RecordEvidence(ctx, s, cycle4.CycleID, "slow_check_scan", scanPayload, now.Add(16*time.Minute)); err != nil {
		t.Fatal(err)
	}
	res4, err := CloseCycle(ctx, s, cycle4.CycleID, "tillr-audit", now.Add(17*time.Minute))
	assertRefusalContains(t, res4, err, "regressions-tracked")
}
