package loops

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func seedRealClusters20261205(now time.Time) ScanInput {
	ts := now.Add(-12 * time.Hour).UnixMilli()
	return ScanInput{
		WindowStart:   now.Add(-7 * 24 * time.Hour).UnixMilli(),
		WindowEnd:     now.UnixMilli(),
		TotalSpendUSD: 100.0,
		TotalAttempts: 100,
		Incidents: []Incident{
			// Seed Cluster 1: 4 routing self-loops & terminal hijacks (2026-12-05).
			{
				ID:         "inc-loop-1",
				Source:     "item",
				Title:      "sync-design prepareOwnerQuestion self-loop",
				Summary:    "Repeatedly re-dispatches design seat with unchanged input_digest when owner question is already open.",
				OccurredAt: ts,
				SpendUSD:   2.5,
				Attempts:   4,
				Pointer:    "docs/reference/drain-transitions.md#83-unguarded--unbounded-self-loops-state-actor-input_digest-unchanged",
			},
			{
				ID:         "inc-loop-2",
				Source:     "item",
				Title:      "reopenedAfterRun checks retired StateInProgress",
				Summary:    "readItemStateHistory scans StateInProgress so reopenedAfterRun stays true forever, causing unbounded self-loop on failure.",
				OccurredAt: ts + 1000,
				SpendUSD:   3.0,
				Attempts:   5,
				Pointer:    "tools/tillr-drain/drain/plan.go:readItemStateHistory",
			},
			{
				ID:         "inc-loop-3",
				Source:     "item",
				Title:      "reopened design item replays frozen design seat on stale base",
				Summary:    "selectWorkflowFromStored reuses frozen workflow_selections graph on stale base after reopen.",
				OccurredAt: ts + 2000,
				SpendUSD:   2.0,
				Attempts:   3,
				Pointer:    "tools/tillr-drain/drain/workflow_defaults.go:selectWorkflowFromStored",
			},
			{
				ID:         "inc-loop-4",
				Source:     "alert",
				Title:      "triage-failed alert settlement hijack",
				Summary:    "Failed triage overwrote terminal alert settlement state without terminal immutability guard.",
				OccurredAt: ts + 3000,
				SpendUSD:   1.5,
				Attempts:   2,
				Pointer:    "tools/tillr-drain/drain/alert_triage.go",
			},

			// Seed Cluster 2: 3 pi-* subprocess env/PATH leaks.
			{
				ID:         "inc-env-1",
				Source:     "commit",
				Title:      "pi-compact missing TILLR_PI_BUILDS_DIR and harness env",
				Summary:    "Ad-hoc cmd.Env assembly dropped TILLR_PI_BUILDS_DIR when spawning pi-compact.",
				OccurredAt: ts + 4000,
				SpendUSD:   1.0,
				Attempts:   1,
				Pointer:    "bdb35617",
			},
			{
				ID:         "inc-env-2",
				Source:     "commit",
				Title:      "triage runs missing --no-session and TILLR_TRACE_DIR",
				Summary:    "Triage subprocess launcher omitted --no-session and TILLR_TRACE_DIR from cmd.Env.",
				OccurredAt: ts + 5000,
				SpendUSD:   1.0,
				Attempts:   1,
				Pointer:    "73bb1c64",
			},
			{
				ID:         "inc-env-3",
				Source:     "commit",
				Title:      "lane shim PATH and sibling-binary resolution leaks",
				Summary:    "Lane shim assembled PATH ad-hoc, breaking sibling-binary resolution across pi-* helpers.",
				OccurredAt: ts + 6000,
				SpendUSD:   1.0,
				Attempts:   1,
				Pointer:    "ca3577fd",
			},

			// Sub-threshold cluster: 2 concurrency-stampede incidents (<3 incidents and <15% spend/attempts).
			{
				ID:         "inc-sub-1",
				Source:     "alert",
				Title:      "Transient SQLITE_BUSY during burst",
				Summary:    "Brief lock contention under parallel pollers.",
				OccurredAt: ts + 7000,
				SpendUSD:   0.5,
				Attempts:   1,
				Pointer:    "alert:transient-busy-1",
			},
			{
				ID:         "inc-sub-2",
				Source:     "alert",
				Title:      "Second transient lock contention warning",
				Summary:    "SQLITE_BUSY cleared on retry.",
				OccurredAt: ts + 8000,
				SpendUSD:   0.5,
				Attempts:   1,
				Pointer:    "alert:transient-busy-2",
			},
		},
	}
}

func TestBugClassAuditSeedClusters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	now := time.Date(2026, 12, 5, 14, 0, 0, 0, time.UTC)

	cfgPath := filepath.Join("..", "..", "..", "config", "tillr", "loops", "bug-class-audit.json")
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig(%s): %v", cfgPath, err)
	}

	input := seedRealClusters20261205(now)
	runRes, err := RunBugClassAudit(ctx, s, cfg, &input, "whale", now)
	if err != nil {
		t.Fatalf("RunBugClassAudit: %v", err)
	}
	if !runRes.Verify.OK || runRes.Cycle.State != CycleStateClosed {
		t.Fatalf("expected clean verified close, got state=%q verify=%+v", runRes.Cycle.State, runRes.Verify)
	}

	// Both seed clusters must trigger briefs; the 2-incident sub-threshold cluster must not.
	if len(runRes.EmitResult.Emitted) != 2 {
		t.Fatalf("emitted %d briefs, want 2: %+v", len(runRes.EmitResult.Emitted), runRes.EmitResult.Emitted)
	}
	byShape := map[string]BrainstormBrief{}
	for _, b := range runRes.EmitResult.Emitted {
		byShape[b.FailureShape] = b
		if err := ValidateBrief(b); err != nil {
			t.Errorf("ValidateBrief(%s): %v", b.FailureShape, err)
		}
		if len(b.Options) < 2 || len(b.Options) > 3 {
			t.Errorf("%s: got %d options, want 2-3", b.FailureShape, len(b.Options))
		}
		if !strings.Contains(b.Markdown, "## Structural options") || !strings.Contains(b.Markdown, "## Owner decision question") {
			t.Errorf("%s: markdown missing required sections:\n%s", b.FailureShape, b.Markdown)
		}
	}

	routingBrief, ok := byShape["routing-self-loop"]
	if !ok {
		t.Fatalf("missing routing-self-loop brief, got shapes %+v", byShape)
	}
	if len(routingBrief.Incidents) != 4 {
		t.Fatalf("routing-self-loop incident count = %d, want 4", len(routingBrief.Incidents))
	}

	envBrief, ok := byShape["subprocess-env-leak"]
	if !ok {
		t.Fatalf("missing subprocess-env-leak brief, got shapes %+v", byShape)
	}
	if len(envBrief.Incidents) != 3 {
		t.Fatalf("subprocess-env-leak incident count = %d, want 3", len(envBrief.Incidents))
	}

	// Sub-threshold cluster should be present in ClusterReport with ThresholdMet == false.
	var foundSub bool
	for _, c := range runRes.Report.Clusters {
		if c.FailureShape == "concurrency-stampede" {
			foundSub = true
			if c.ThresholdMet {
				t.Fatalf("concurrency-stampede (2 incidents, 1%% spend) should not cross threshold")
			}
		}
	}
	if !foundSub {
		t.Fatal("expected concurrency-stampede sub-threshold cluster in report")
	}

	// Second audit run while briefs are open must deduplicate both fingerprints and still close cleanly.
	runRes2, err := RunBugClassAudit(ctx, s, cfg, &input, "whale", now.Add(time.Hour))
	if err != nil {
		t.Fatalf("second RunBugClassAudit: %v", err)
	}
	if len(runRes2.EmitResult.Emitted) != 0 || len(runRes2.EmitResult.Deduplicated) != 2 {
		t.Fatalf("expected 0 emitted and 2 deduplicated on repeat scan, got emitted=%d dedup=%v",
			len(runRes2.EmitResult.Emitted), runRes2.EmitResult.Deduplicated)
	}
	if runRes2.Cycle.State != CycleStateClosed {
		t.Fatalf("second cycle state = %q, want closed", runRes2.Cycle.State)
	}
}

func TestBugClassAuditSanitizesScratchPathsAndDeduplicates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	now := time.Date(2026, 12, 5, 14, 0, 0, 0, time.UTC)

	cfgPath := filepath.Join("..", "..", "..", "config", "tillr", "loops", "bug-class-audit.json")
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig(%s): %v", cfgPath, err)
	}

	input := ScanInput{
		WindowStart:   now.Add(-7 * 24 * time.Hour).UnixMilli(),
		WindowEnd:     now.UnixMilli(),
		TotalSpendUSD: 30,
		TotalAttempts: 30,
		Incidents: []Incident{
			{ID: "item-scratch-1", Source: "item", Title: "routing self-loop with $YOLO_DURABLE_DIR/manual-waves/fix", Summary: "Triage replay cited $YOLO_DURABLE_DIR/manual-waves/fix-bugclass", OccurredAt: now.Add(-3 * time.Hour).UnixMilli(), SpendUSD: 10, Attempts: 10, Pointer: "item:scratch-1"},
			{ID: "item-scratch-2", Source: "item", Title: "reopened routing loop", Summary: "Diagnostic artifact at .yolo/durable/manual-waves/fix-bugclass-audit-evidence/keeper.log", OccurredAt: now.Add(-2 * time.Hour).UnixMilli(), SpendUSD: 10, Attempts: 10, Pointer: "item:scratch-2"},
			{ID: "commit-scratch-3", Source: "commit", Title: "terminal hijack fix", Summary: "Both scratch forms appeared: $YOLO_DURABLE_DIR/output and .yolo/durable/manual-waves/result", OccurredAt: now.Add(-time.Hour).UnixMilli(), SpendUSD: 10, Attempts: 10, Pointer: "abc1234"},
		},
	}

	first, err := RunBugClassAudit(ctx, s, cfg, &input, "whale", now)
	if err != nil {
		t.Fatalf("RunBugClassAudit: %v", err)
	}
	if first.Cycle.State != CycleStateClosed || !first.Verify.OK {
		t.Fatalf("expected clean verified close, got state=%q verify=%+v", first.Cycle.State, first.Verify)
	}

	var evidence []Evidence
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		evidence, err = loadEvidenceTx(r, first.Cycle.CycleID)
		return err
	}); err != nil {
		t.Fatalf("loadEvidenceTx: %v", err)
	}
	var allPayload strings.Builder
	for _, ev := range evidence {
		allPayload.WriteString(string(ev.Payload))
		allPayload.WriteByte('\n')
	}
	recorded := allPayload.String()
	for _, prohibited := range []string{"$YOLO_DURABLE_DIR", ".yolo/durable/"} {
		if strings.Contains(recorded, prohibited) {
			t.Fatalf("recorded evidence contains prohibited scratch path %q: %s", prohibited, recorded)
		}
	}
	for _, stableID := range []string{"item-scratch-1", "item-scratch-2", "commit-scratch-3", "abc1234", "item:scratch-1", "item:scratch-2"} {
		if !strings.Contains(recorded, stableID) {
			t.Errorf("recorded evidence lost stable source ID %q: %s", stableID, recorded)
		}
	}

	second, err := RunBugClassAudit(ctx, s, cfg, &input, "whale", now.Add(time.Hour))
	if err != nil {
		t.Fatalf("retry RunBugClassAudit: %v", err)
	}
	if second.Cycle.State != CycleStateClosed {
		t.Fatalf("retry cycle state = %q, want closed", second.Cycle.State)
	}
	if len(second.EmitResult.Emitted) != 0 || len(second.EmitResult.Deduplicated) != 1 {
		t.Fatalf("retry should deduplicate one brief, got emitted=%d deduplicated=%v", len(second.EmitResult.Emitted), second.EmitResult.Deduplicated)
	}
	openBriefs, err := ListBrainstormBriefs(ctx, s, BriefStateOpen, 50)
	if err != nil {
		t.Fatalf("ListBrainstormBriefs: %v", err)
	}
	if len(openBriefs) != 1 {
		t.Fatalf("open briefs = %d, want 1 after retry", len(openBriefs))
	}
}

func TestBugClassAuditSpendThreshold(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 14, 0, 0, 0, time.UTC)
	input := ScanInput{
		WindowStart:   now.Add(-7 * 24 * time.Hour).UnixMilli(),
		WindowEnd:     now.UnixMilli(),
		TotalSpendUSD: 100.0,
		TotalAttempts: 50,
		Incidents: []Incident{
			{
				ID:         "spend-1",
				Source:     "item",
				Title:      "Repeated spec-vs-code drift in router",
				Summary:    "statemap drift caused expensive rework.",
				OccurredAt: now.Add(-time.Hour).UnixMilli(),
				SpendUSD:   12.0,
				Attempts:   2,
				Pointer:    "item:spend-1",
			},
			{
				ID:         "spend-2",
				Source:     "item",
				Title:      "Second doc-vs-code drift incident",
				Summary:    "schema drift broke gate runs.",
				OccurredAt: now.Add(-30 * time.Minute).UnixMilli(),
				SpendUSD:   8.0,
				Attempts:   2,
				Pointer:    "item:spend-2",
			},
		},
	}

	report := ClusterIncidents(input, DefaultBugClassAuditConfig())
	if len(report.Clusters) != 1 {
		t.Fatalf("got %d clusters, want 1", len(report.Clusters))
	}
	c := report.Clusters[0]
	if c.FailureShape != "spec-vs-code-drift" {
		t.Fatalf("shape = %q, want spec-vs-code-drift", c.FailureShape)
	}
	if !c.ThresholdMet {
		t.Fatalf("expected 20%% spend share to trigger threshold even with 2 incidents: %+v", c)
	}
}

func TestBugClassAuditAllFiveShapes(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	input := ScanInput{
		Incidents: []Incident{
			{ID: "1", Source: "item", Title: "routing loop in planner", OccurredAt: now.UnixMilli(), Pointer: "item:1"},
			{ID: "2", Source: "item", Title: "pi-compact cmd.Env PATH leak", OccurredAt: now.UnixMilli(), Pointer: "item:2"},
			{ID: "3", Source: "item", Title: "reader checks retired field legacy column", OccurredAt: now.UnixMilli(), Pointer: "item:3"},
			{ID: "4", Source: "item", Title: "concurrency stampede SQLITE_BUSY", OccurredAt: now.UnixMilli(), Pointer: "item:4"},
			{ID: "5", Source: "item", Title: "spec-vs-code drift with reference mismatch", OccurredAt: now.UnixMilli(), Pointer: "item:5"},
		},
	}
	report := ClusterIncidents(input, DefaultBugClassAuditConfig())
	got := map[string]bool{}
	for _, c := range report.Clusters {
		got[c.FailureShape] = true
	}
	for _, want := range []string{
		"routing-self-loop",
		"subprocess-env-leak",
		"stale-field-read",
		"concurrency-stampede",
		"spec-vs-code-drift",
	} {
		if !got[want] {
			t.Errorf("expected shape %q in clusters, got %+v", want, got)
		}
	}
}

func TestBrainstormBriefValidationAndRefusal(t *testing.T) {
	t.Parallel()
	valid := BrainstormBrief{
		BriefID:          "brief-1",
		Fingerprint:      "shape:routing-self-loop",
		FailureShape:     "routing-self-loop",
		Title:            "Routing self-loops",
		Incidents:        []Incident{{ID: "i1", Pointer: "item:i1"}},
		EvidencePointers: []string{"item:i1"},
		SharedShape:      "Scattered transitions without progress witness.",
		Options: []BriefOption{
			{Label: "Option A", Title: "statemap", BlastRadius: "Med", Cost: "Med", Reversibility: "High"},
			{Label: "Option B", Title: "wrapper", BlastRadius: "Low", Cost: "Low", Reversibility: "High"},
		},
		Recommendation:   "Option A",
		DecisionQuestion: "Should we adopt Option A or Option B?",
	}
	if err := ValidateBrief(valid); err != nil {
		t.Fatalf("ValidateBrief(valid): %v", err)
	}

	badOpt := valid
	badOpt.Options = valid.Options[:1]
	if err := ValidateBrief(badOpt); err == nil {
		t.Fatal("expected ValidateBrief to reject <2 options")
	}

	badCmd := valid
	badCmd.DecisionQuestion = "Please run go test ./... to check?"
	if err := ValidateBrief(badCmd); err == nil {
		t.Fatal("expected ValidateBrief to reject 'please run' command question")
	}

	// Verify that closing a bug-class-audit cycle with a flagged cluster and NO emitted brief refuses close.
	ctx := context.Background()
	s := openTestStore(t)
	cfgPath := filepath.Join("..", "..", "..", "config", "tillr", "loops", "bug-class-audit.json")
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)
	cycle, err := StartCycle(ctx, s, cfg, nil, now)
	if err != nil {
		t.Fatalf("StartCycle: %v", err)
	}
	report := ClusterIncidents(seedRealClusters20261205(now), *cfg.BugClassAudit)
	rawReport, _ := json.Marshal(report)
	if _, err := RecordEvidence(ctx, s, cycle.CycleID, "cluster_scan", rawReport, now); err != nil {
		t.Fatalf("RecordEvidence(cluster_scan): %v", err)
	}
	res, err := CloseCycle(ctx, s, cycle.CycleID, "whale", now.Add(time.Minute))
	if err == nil || res.OK {
		t.Fatalf("expected CloseCycle refusal when flagged clusters lack briefs, got err=%v res=%+v", err, res)
	}
}

func TestScanStoreIncidents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	now := time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC)

	// Seed minimal items and runs tables directly to test store scanning.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS items (
			item_id TEXT PRIMARY KEY, title TEXT NOT NULL, task TEXT NOT NULL DEFAULT '',
			finding TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL
		)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS runs (
			run_id TEXT PRIMARY KEY, item_id TEXT, usage_cost_usd REAL, started_at INTEGER NOT NULL
		)`); err != nil {
			return err
		}
		ts := now.Add(-time.Hour).UnixMilli()
		for _, row := range []struct{ id, title string }{
			{"item-a", "pi-compact missing TILLR_PI_BUILDS_DIR"},
			{"item-b", "triage cmd.Env missing TILLR_TRACE_DIR"},
			{"item-c", "lane shim PATH leak on sibling-binary"},
		} {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, updated_at) VALUES (?, ?, ?)`, row.id, row.title, ts); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, usage_cost_usd, started_at) VALUES (?, ?, ?, ?)`, "run-"+row.id, row.id, 2.0, ts); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seeding store: %v", err)
	}

	in, err := ScanStoreIncidents(ctx, s, now.Add(-24*time.Hour), now)
	if err != nil {
		t.Fatalf("ScanStoreIncidents: %v", err)
	}
	if len(in.Incidents) != 3 || in.TotalAttempts != 3 || in.TotalSpendUSD != 6.0 {
		t.Fatalf("unexpected scan input: %+v", in)
	}
	rep := ClusterIncidents(in, DefaultBugClassAuditConfig())
	if len(rep.Clusters) != 1 || rep.Clusters[0].FailureShape != "subprocess-env-leak" || !rep.Clusters[0].ThresholdMet {
		t.Fatalf("unexpected store clusters: %+v", rep.Clusters)
	}
}
