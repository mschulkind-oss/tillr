package drain

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/admission"
	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestDrainCreationStampsIntakeSourceGenerated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	// 1. defect.go: fileDefectItem stamps intake_source = "generated".
	l := &Loop{cfg: LoopConfig{
		Store:  storePath,
		Report: io.Discard,
		Now:    func() time.Time { return time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) },
	}}
	defectID, err := l.fileDefectItem(ctx, "item-reporter", Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "just test-tool",
			"PATHS":    "tools/tillr-gate/",
			"EVIDENCE": "tool broke",
		},
	})
	if err != nil {
		t.Fatalf("fileDefectItem: %v", err)
	}

	// 2. internal/invariants/file.go: invariants.File stamps intake_source = "generated".
	filed, err := invariants.File(ctx, invariants.Filing{
		Store:      storePath,
		Prefix:     DefectItemPrefix,
		Utility:    Utility,
		Version:    Version,
		Seat:       TrunkFixerSeat,
		Rank:       TrunkFixerRank,
		Now:        time.Date(2026, 12, 2, 0, 1, 0, 0, time.UTC),
		RepairKind: cutoffadmission.RepairDefect,
	}, []invariants.Violation{{
		Kind:    "test-invariant",
		Subject: "subject-1",
	}})
	if err != nil {
		t.Fatalf("invariants.File: %v", err)
	}
	if len(filed) != 1 {
		t.Fatalf("filed=%d want 1", len(filed))
	}

	rs, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		for _, id := range []string{defectID, filed[0].ItemID} {
			var got, kind string
			if err := r.QueryRow(`SELECT intake_source, repair_kind FROM items WHERE item_id = ?`, id).Scan(&got, &kind); err != nil {
				t.Fatalf("read intake_source and repair_kind for %s: %v", id, err)
			}
			if got != item.IntakeSourceGenerated {
				t.Errorf("%s intake_source=%q want %q", id, got, item.IntakeSourceGenerated)
			}
			// Both are defects the loop filed, so each carries the defect kind that admits it.
			if kind != cutoffadmission.RepairDefect {
				t.Errorf("%s repair_kind=%q want %q", id, kind, cutoffadmission.RepairDefect)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDrainCreationStampsIntakeSourceAlertTriage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "tools", "tillr-drain"), 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC)
	l := &Loop{cfg: LoopConfig{
		Root:   root,
		Store:  storePath,
		Report: io.Discard,
		Now:    func() time.Time { return now },
		// A consumer repo routes only the rules it loaded: custom-rule is a local rule.
		WatchRules: []watch.Rule{{ID: "custom-rule"}},
	}}

	// 1. alert_triage.go: fileTriageDefect stamps intake_source = "alert-triage".
	triageDefectID := l.fileTriageDefect(ctx, s, "alrt-1", "", "", "triage-infra:alrt-1", "Fix triage infra", "Triage infra broke.")
	if triageDefectID == "" {
		t.Fatal("fileTriageDefect returned empty item_id")
	}

	// 2. item_fault.go: fileInvestigationTx stamps intake_source = "alert-triage".
	var holdDefectID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		fault := ItemFault{
			ItemID: "item-fault-1",
			RunID:  "run-fault-1",
			LaneID: "lane-1",
			Reason: ReasonStageFailed,
			Detail: "stage failed",
		}
		key := "drain-hold:" + fault.Reason + routineHoldCauseSuffix(fault.Detail)
		id, err := l.fileInvestigationTx(tx, fault, key, admission.Route{Seat: admission.SeatBuild})
		holdDefectID = id
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if holdDefectID == "" {
		t.Fatal("fileInvestigationTx returned empty item_id")
	}

	// 3. alert_triage.go: routeResolvedAlerts stamps intake_source = "alert-triage".
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json, settlement_state)
			VALUES ('alrt-route-1', 'custom-rule', 'global', 1, 'resolved', 'warning', 'fp', 1, 1, 1, 1, '{}', 'uninvestigated')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	l.routeResolvedAlerts(ctx)

	rs, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		var routedID string
		if err := r.QueryRow(`SELECT item_id FROM alert_item_links WHERE alert_id='alrt-route-1' AND relation='filed'`).Scan(&routedID); err != nil {
			t.Fatalf("read routed item_id: %v", err)
		}
		for _, id := range []string{triageDefectID, holdDefectID, routedID} {
			var got string
			if err := r.QueryRow(`SELECT intake_source FROM items WHERE item_id = ?`, id).Scan(&got); err != nil {
				t.Fatalf("read intake_source for %s: %v", id, err)
			}
			if got != item.IntakeSourceAlertTriage {
				t.Errorf("%s intake_source=%q want %q", id, got, item.IntakeSourceAlertTriage)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
