package storelog

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDiagnosisSchemaAndEventsRegistered(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{
		FailureObservedKind,
		DiagnosisTicketOpenedKind,
		DiagnosisTicketUpdatedKind,
		DiagnosisTicketClosedKind,
	} {
		if _, err := event.Lookup(kind); err != nil {
			t.Fatalf("%q not registered in event registry: %v", kind, err)
		}
	}

	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	checkCols := func(table string, want []string) {
		t.Helper()
		var cols []string
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			rows, err := r.Query(`PRAGMA table_info(` + table + `)`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var cid int
				var name, ctype string
				var notnull, pk int
				var dflt *string
				if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
					return err
				}
				cols = append(cols, name)
			}
			return rows.Err()
		}); err != nil {
			t.Fatalf("pragma table_info(%s): %v", table, err)
		}
		if !slices.Equal(cols, want) {
			t.Fatalf("%s columns = %v, want %v", table, cols, want)
		}
	}

	checkCols("failure_observations", []string{
		"observation_id",
		"run_id",
		"item_id",
		"drain_session_id",
		"failing_stage",
		"quoted_error_lines",
		"exit_code",
		"duration_ms",
		"candidate_produced",
		"inputs_hash",
		"fingerprint",
		"tier",
		"recorded_at",
	})
	checkCols("diagnosis_tickets", []string{
		"fingerprint",
		"status",
		"cause",
		"quoted_evidence",
		"implicated_inputs",
		"clearing_condition",
		"remedy",
		"inputs_hash",
		"suspended_inputs_hash",
		"diagnosis_run_id",
		"opened_at",
		"updated_at",
		"closed_at",
	})
}
