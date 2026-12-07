package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// The ticket hold is read from the store: an open ticket for the item's last
// fingerprint holds it, and a T3-suspended inputs_hash holds a lane under it.
func TestDiagnosisAdmissionTicketHoldAndFleetTrip(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	in := &RunInputs{ItemBlock: "b", BackendPolicy: "p1", TillrBuild: "t"}
	laneIn := DiagnosisInputs{Model: "m1", Provider: "p1", BaseTip: "tip1", GateIdentity: "t"}
	hash := diagnosisHold(diagnosisState{}, "x", in, laneIn, time.Now(), nil)
	if !hash.Admit {
		t.Fatalf("empty state must admit, got %+v", hash)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, q := range []string{
			`INSERT INTO failure_observations(run_id,item_id,failing_stage,quoted_error_lines,exit_code,duration_ms,inputs_hash,fingerprint,recorded_at) VALUES ('r1','item-a','build','[]',1,1,'h','fp-a',100)`,
			`INSERT INTO diagnosis_tickets(fingerprint,status,clearing_condition,opened_at,updated_at) VALUES ('fp-a','open','field:backend_policy@p1',100,100)`,
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var st diagnosisState
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		st, err = diagnosisLoad(r, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := diagnosisHold(st, "item-a", in, laneIn, time.Now(), nil); got.Admit || got.Reason != ReasonDiagnosisTicketHeld || got.TicketRef != "fp-a" {
		t.Fatalf("unchanged field must hold by ticket, got %+v", got)
	}
	changed := &RunInputs{ItemBlock: "b", BackendPolicy: "p2", TillrBuild: "t"}
	if got := diagnosisHold(st, "item-a", changed, laneIn, time.Now(), nil); !got.Admit {
		t.Fatalf("named field change must admit, got %+v", got)
	}
	if got := diagnosisHold(st, "item-a", nil, laneIn, time.Now(), nil); got.Admit {
		t.Fatalf("missing inputs must not read as a change, got %+v", got)
	}
	if got := diagnosisHold(st, "other", in, laneIn, time.Now(), nil); !got.Admit {
		t.Fatalf("an item with no failure must admit, got %+v", got)
	}
}

func TestDiagnosisPlanItemsT3FleetTripSuspendsFreshLane(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b", "item-c", "item-d")
	l.sessionID = "sess-t3"
	l.cfg.Policy.Backends = map[string]Backend{
		"fixture": {Adapter: "fixture", Model: "model-x"},
	}
	baseTip := runGit(t, f.root, "rev-parse", TrunkRef)
	buildHash, err := l.build.Hash()
	if err != nil {
		t.Fatal(err)
	}
	ih := diagnosisInputsHash(DiagnosisInputs{
		Model:        "model-x",
		Provider:     "fixture",
		BaseTip:      baseTip,
		GateIdentity: buildHash,
	})
	const fp = "fp-fleet-t3"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at) VALUES ('sess-t3', 1, 1, 1)`); err != nil {
			return err
		}
		for i, id := range []string{"item-a", "item-b", "item-c"} {
			if _, err := tx.Exec(
				`INSERT INTO failure_observations(run_id,item_id,drain_session_id,failing_stage,quoted_error_lines,exit_code,duration_ms,inputs_hash,fingerprint,recorded_at) VALUES (?, ?, 'sess-t3', 'build', '["boom"]', 1, 10, ?, ?, ?)`,
				"run-"+id, id, ih, fp, int64(100+i),
			); err != nil {
				return err
			}
		}
		return nil
	})

	plans := mustPlan(t, l)
	var fresh Decision
	for _, p := range plans {
		if p.decision.ItemID == "item-d" {
			fresh = p.decision
		}
	}
	if fresh.Action != ActionHold || fresh.Reason != ReasonDiagnosisFleetSuspended || fresh.DeferredBy != fp {
		t.Fatalf("item-d under T3-tripped inputs_hash: got action=%q reason=%q deferred_by=%q", fresh.Action, fresh.Reason, fresh.DeferredBy)
	}

	// Verify why table-mode fields (TableReason and Mover) include the ticket reference.
	s, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var ans WhyAnswer
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		ans, err = Why(r, Pass{Root: f.root, Now: l.cfg.Now().Format(time.RFC3339Nano), Build: l.plannerBuild()}, l.cfg.Policy, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var foundRow *WhyRow
	for i := range ans.Rows {
		if ans.Rows[i].ItemID == "item-d" {
			foundRow = &ans.Rows[i]
			break
		}
	}
	if foundRow == nil {
		t.Fatal("missing item-d in WhyAnswer")
	}
	if !strings.Contains(foundRow.TableReason(), fp) {
		t.Fatalf("WhyRow.TableReason() = %q, want ticket ref %q", foundRow.TableReason(), fp)
	}
	if !strings.Contains(foundRow.Mover, fp) {
		t.Fatalf("WhyRow.Mover = %q, want ticket ref %q", foundRow.Mover, fp)
	}
}

func TestDiagnosisPlanItemsMigratesLegacyTimestampHold(t *testing.T) {
	f, l := passFixture(t, "item-legacy")
	logPath := filepath.Join(t.TempDir(), "run-legacy.log")
	if err := os.WriteFile(logPath, []byte("2026-12-03T01:02:03Z fatal: disk full\nno space left on device\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	refsJSON, err := json.Marshal([]run.ArtifactRef{{Kind: "log", Ref: logPath}})
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(
			`INSERT INTO runs(run_id, item_id, lane_id, backend, node, state, exit_code, started_at, finished_at, artifact_refs, event_seq) VALUES ('run-legacy', 'item-legacy', 'lane-1', 'fixture', 'build', 'exited', 1, 10, 20, ?, 1)`,
			string(refsJSON),
		); err != nil {
			return err
		}
		_, err := tx.Exec(
			`INSERT INTO holds(hold_id, item_id, state, generation, cause, authorized_mover, release_predicate, created_at, updated_at) VALUES ('hold-legacy-1', 'item-legacy', 'active', 1, 'cooldown', 'drain', '2099-01-01T00:00:00Z', 10, 10)`,
		)
		return err
	})

	plans := mustPlan(t, l)
	if len(plans) != 1 {
		t.Fatalf("got %d plans, want 1", len(plans))
	}
	d := plans[0].decision
	wantFP := diagnosisFingerprint("build", []string{"2026-12-03T01:02:03Z fatal: disk full", "no space left on device"})
	if d.Action != ActionHold || d.Reason != ReasonDiagnosisTicketHeld || d.DeferredBy != wantFP {
		t.Fatalf("migrated item decision: got action=%q reason=%q deferred_by=%q (want %q)", d.Action, d.Reason, d.DeferredBy, wantFP)
	}

	s, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var holdState, ticketStatus string
	var obsCount int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT state FROM holds WHERE hold_id = 'hold-legacy-1'`).Scan(&holdState); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT status FROM diagnosis_tickets WHERE fingerprint = ?`, wantFP).Scan(&ticketStatus); err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM failure_observations WHERE item_id = 'item-legacy' AND fingerprint = ?`, wantFP).Scan(&obsCount)
	}); err != nil {
		t.Fatal(err)
	}
	if holdState != "cleared" {
		t.Fatalf("legacy hold state = %q, want cleared", holdState)
	}
	if ticketStatus != "open" || obsCount != 1 {
		t.Fatalf("ticketStatus=%q obsCount=%d, want open and 1", ticketStatus, obsCount)
	}
}
