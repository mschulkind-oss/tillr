package dutysched

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestSchedulerTicketIngestedWakesWithoutTimer(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "config", "tillr", "loops")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `{"version":1,"id":"ticket-triage","kind":"meta-loop","charters":["*"],"responsibility":"ticket-triage","responder":"triage","cadence":"5m","grace":"0s","pressure_steps":[{"after":"5m","level":"nudge"}],"completion":"none left","trigger":{"type":"schedule","interval":"5m","events":["ticket.ingested"]},"prose":{"instructions":"triage"},"mechanical":{"preconditions":[],"evidence_required":[],"postconditions":[],"on_violation":"refuse-close"}}`
	if err := os.WriteFile(filepath.Join(dir, "ticket-triage.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	db := filepath.Join(root, "state.db")
	s, err := store.Open(ctx, db, true)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE external_ticket_links (link_id TEXT, bridge_name TEXT, external_id TEXT, direction TEXT, active INTEGER, created_at INTEGER);`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE external_ticket_triage (bridge_name TEXT, external_id TEXT, route TEXT);`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS foreground_delivery (owner_handle TEXT PRIMARY KEY, waiting_since INTEGER);`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO foreground_delivery (owner_handle, waiting_since) VALUES ('operator-session', ?)`, now.UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO external_ticket_links VALUES ('l1','fb','T-1','inbound',1,?)`, now.Add(-5*time.Minute).UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	deliveries := 0
	sched := Scheduler{Root: root, StorePath: db, Now: func() time.Time { return now }, Deliver: func(context.Context, Output) error { deliveries++; return nil }}
	res, err := sched.Step(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Outputs) != 1 || res.Outputs[0].Decision != Nudge || deliveries != 1 {
		t.Fatalf("ticket wake pass = %+v deliveries=%d", res, deliveries)
	}
}
