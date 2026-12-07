package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/diagnosis"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDiagnosisPlanPreAdmissionProbeCachesUnseenInputsHash(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	l.sessionID = "sess-probe-cache"
	l.cfg.Policy.Backends = map[string]Backend{
		"fixture": {Adapter: "/bin/true", Model: "model-v1"},
	}

	probeCalls := 0
	l.cfg.DiagnosisProbe = func(spec DiagnosisProbeSpec) DiagnosisProbeResult {
		probeCalls++
		return diagnosis.RunProbe(spec)
	}

	plans := mustPlan(t, l)
	if probeCalls != 1 {
		t.Fatalf("first pass with two items sharing inputs_hash: probeCalls = %d, want 1", probeCalls)
	}
	for _, id := range []string{"item-a", "item-b"} {
		d := diagDecisionFor(t, plans, id)
		if d.Action != ActionDispatch {
			t.Fatalf("%s: got action=%q reason=%q, want dispatch", id, d.Action, d.Reason)
		}
	}

	// A second pass with the same inputs_hash uses the cached probe result.
	mustPlan(t, l)
	if probeCalls != 1 {
		t.Fatalf("second pass with cached inputs_hash: probeCalls = %d, want 1", probeCalls)
	}

	// Changing the model changes inputs_hash, triggering one new probe.
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: "/bin/true", Model: "model-v2"}
	mustPlan(t, l)
	if probeCalls != 2 {
		t.Fatalf("pass after inputs_hash change: probeCalls = %d, want 2", probeCalls)
	}
	_ = f
}

func TestDiagnosisPlanPreAdmissionProbeFailureWritesTicketWithZeroRun(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.sessionID = "sess-probe-fail"
	l.cfg.Policy.Backends = map[string]Backend{
		"fixture": {Adapter: "/bin/true", Model: "anthropic/claude-sonnet-4"},
	}
	// Simulate missing ANTHROPIC_API_KEY in child environment.
	l.cfg.GetEnv = func(string) string { return "" }
	l.cfg.DiagnosisProbe = diagnosis.RunProbe

	held := recordHolds(t, f, l)
	d, ok := held["item-a"]
	if !ok {
		t.Fatal("expected item-a to be held on failed pre-admission probe")
	}
	if d.Action != ActionHold || d.Reason != ReasonDiagnosisTicketHeld || d.DeferredBy == "" {
		t.Fatalf("held decision = %+v, want ActionHold / ReasonDiagnosisTicketHeld", d)
	}
	if d.RunRequest != nil {
		t.Fatalf("expected zero run request on failed probe, got %+v", d.RunRequest)
	}

	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var status, cause, evidence, implicatedJSON, clearing, remedy, ih string
		if err := r.QueryRow(
			`SELECT status, cause, quoted_evidence, implicated_inputs, clearing_condition, remedy, inputs_hash FROM diagnosis_tickets WHERE fingerprint = ?`,
			d.DeferredBy,
		).Scan(&status, &cause, &evidence, &implicatedJSON, &clearing, &remedy, &ih); err != nil {
			return err
		}
		if status != "open" || !strings.Contains(cause, "ANTHROPIC_API_KEY") || evidence == "" || clearing == "" || remedy == "" || ih == "" {
			t.Fatalf("incomplete probe ticket: status=%q cause=%q evidence=%q clearing=%q remedy=%q ih=%q", status, cause, evidence, clearing, remedy, ih)
		}
		var implicated []string
		if err := json.Unmarshal([]byte(implicatedJSON), &implicated); err != nil || len(implicated) == 0 {
			t.Fatalf("implicated_inputs = %q (err=%v), want non-empty JSON array", implicatedJSON, err)
		}
		var runCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&runCount); err != nil {
			return err
		}
		if runCount != 0 {
			t.Fatalf("runs = %d, want 0", runCount)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDiagnosisPlanT3TripReprobesCachedInputsHash(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b", "item-c", "item-d")
	l.sessionID = "sess-t3-reprobe"
	toolDir := t.TempDir()
	toolPath := filepath.Join(toolDir, "lane-tool")
	if err := os.WriteFile(toolPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(toolDir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l.cfg.Policy.Backends = map[string]Backend{
		"fixture": {Adapter: toolPath, Model: "model-x"},
	}

	probeCalls := 0
	l.cfg.DiagnosisProbe = func(spec DiagnosisProbeSpec) DiagnosisProbeResult {
		probeCalls++
		return diagnosis.RunProbe(spec)
	}

	// First pass: unseen inputs_hash is probed once and passes.
	mustPlan(t, l)
	if probeCalls != 1 {
		t.Fatalf("initial probeCalls = %d, want 1", probeCalls)
	}

	// Now 3 distinct items fail in this session under that inputs_hash, tripping T3,
	// and the lane tool disappears before the next pass.
	baseTip := runGit(t, f.root, "rev-parse", TrunkRef)
	buildHash, err := l.build.Hash()
	if err != nil {
		t.Fatal(err)
	}
	ih := diagnosisInputsHash(DiagnosisInputs{
		Model:        "model-x",
		Provider:     toolPath,
		BaseTip:      baseTip,
		GateIdentity: buildHash,
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at) VALUES ('sess-t3-reprobe', 1, 1, 1)`); err != nil {
			return err
		}
		for i, id := range []string{"item-a", "item-b", "item-c"} {
			if _, err := tx.Exec(
				`INSERT INTO failure_observations(run_id,item_id,drain_session_id,failing_stage,quoted_error_lines,exit_code,duration_ms,inputs_hash,fingerprint,recorded_at) VALUES (?, ?, 'sess-t3-reprobe', 'build', '["boom"]', 1, 10, ?, 'fp-t3-trip', ?)`,
				"run-"+id, id, ih, int64(100+i),
			); err != nil {
				return err
			}
		}
		return nil
	})
	if err := os.Remove(toolPath); err != nil {
		t.Fatal(err)
	}

	// On T3 trip, item-d triggers a re-probe (probeCalls == 2) which fails and writes a ticket.
	held := recordHolds(t, f, l)
	if probeCalls != 2 {
		t.Fatalf("T3 re-probe probeCalls = %d, want 2", probeCalls)
	}
	d := held["item-d"]
	if d.Action != ActionHold || d.Reason != ReasonDiagnosisTicketHeld || d.DeferredBy == "" {
		t.Fatalf("item-d after failed T3 re-probe: %+v", d)
	}
	if n := countRows(t, f, `SELECT COUNT(*) FROM diagnosis_tickets WHERE fingerprint = ? AND status = 'open' AND cause != ''`, d.DeferredBy); n != 1 {
		t.Fatalf("expected 1 open complete probe ticket for %q, got %d", d.DeferredBy, n)
	}

	// Subsequent pass does not re-probe again for the same T3 trip.
	mustPlan(t, l)
	if probeCalls != 2 {
		t.Fatalf("repeat pass after T3 re-probe: probeCalls = %d, want 2", probeCalls)
	}
}
