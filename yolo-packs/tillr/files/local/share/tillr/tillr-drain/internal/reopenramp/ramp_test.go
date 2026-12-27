package reopenramp

import (
	"testing"
	"time"
)

func TestReopenRampCleanExitReleasesCapacity(t *testing.T) {
	var tr Tracker
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	tr.ObserveShut(map[string]bool{"b1": true}, t0)
	if snap := tr.Snapshot(); snap != nil {
		t.Fatalf("closed backend should not be in ramp snapshot: %v", snap)
	}

	tr.ObserveShut(map[string]bool{}, t0.Add(time.Second))
	snap := tr.Snapshot()
	if snap["b1"] != 1 {
		t.Fatalf("reopened backend should allow 1 probe, got %v", snap)
	}
	if !tr.AllowDispatch("b1", t0.Add(time.Second)) {
		t.Fatal("expected first probe dispatch to be allowed")
	}

	tr.RecordProbeStarted("b1", "run-1", t0.Add(time.Second))
	if tr.AllowDispatch("b1", t0.Add(10*time.Second)) {
		t.Fatal("expected second dispatch to be blocked while probe is running before cool-in")
	}
	if snap := tr.Snapshot(); snap["b1"] != 0 {
		t.Fatalf("expected 0 remaining probe slots while probe is running, got %v", snap)
	}

	// Unclean exit keeps gating active for a new probe.
	tr.ObserveProbeFinished("b1", "run-1", false)
	if snap := tr.Snapshot(); snap["b1"] != 1 {
		t.Fatalf("expected 1 probe slot after unclean exit, got %v", snap)
	}
	tr.RecordProbeStarted("b1", "run-2", t0.Add(15*time.Second))
	if tr.AllowDispatch("b1", t0.Add(20*time.Second)) {
		t.Fatal("expected second dispatch to be blocked while second probe is running")
	}

	// Clean exit releases full capacity.
	tr.ObserveProbeFinished("b1", "run-2", true)
	if snap := tr.Snapshot(); snap != nil {
		t.Fatalf("expected gating cleared after clean exit, got %v", snap)
	}
	if !tr.AllowDispatch("b1", t0.Add(21*time.Second)) {
		t.Fatal("expected full dispatch allowed after clean exit")
	}
}

func TestReopenRampCoolInReleasesCapacity(t *testing.T) {
	var tr Tracker
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	tr.ObserveShut(map[string]bool{"b1": true}, t0)
	tr.ObserveShut(map[string]bool{}, t0.Add(time.Second))
	tr.RecordProbeStarted("b1", "run-1", t0.Add(time.Second))

	exp := tr.NextCoolInExpiry()
	wantExp := t0.Add(time.Second + DefaultCoolIn)
	if !exp.Equal(wantExp) {
		t.Fatalf("NextCoolInExpiry = %v, want %v", exp, wantExp)
	}

	// Just before 60s cool-in: still gated.
	tr.ObserveShut(map[string]bool{}, t0.Add(60*time.Second))
	if tr.AllowDispatch("b1", t0.Add(60*time.Second)) {
		t.Fatal("expected dispatch blocked before 60s cool-in elapses")
	}

	// At 60s cool-in while probe is still running and healthy: released.
	tr.ObserveShut(map[string]bool{}, wantExp)
	if snap := tr.Snapshot(); snap != nil {
		t.Fatalf("expected gating cleared after cool-in, got %v", snap)
	}
	if !tr.AllowDispatch("b1", wantExp) {
		t.Fatal("expected dispatch allowed after 60s cool-in")
	}
}

func TestReopenRampReclosureClearsGating(t *testing.T) {
	var tr Tracker
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	tr.ObserveShut(map[string]bool{"b1": true}, t0)
	tr.ObserveShut(map[string]bool{}, t0.Add(time.Second))
	tr.RecordProbeStarted("b1", "run-1", t0.Add(time.Second))

	// Probe fails with another closure.
	tr.ObserveShut(map[string]bool{"b1": true}, t0.Add(5*time.Second))
	if snap := tr.Snapshot(); snap != nil {
		t.Fatalf("expected gating cleared when backend re-closes, got %v", snap)
	}

	// Reopening again starts a fresh 1-probe gate.
	tr.ObserveShut(map[string]bool{}, t0.Add(10*time.Second))
	if snap := tr.Snapshot(); snap["b1"] != 1 {
		t.Fatalf("expected fresh 1-probe gate on second reopen, got %v", snap)
	}
}

func TestReopenRampReserveMarkAndCancel(t *testing.T) {
	var tr Tracker
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	tr.ObserveShut(map[string]bool{"b1": true}, t0)
	tr.ObserveShut(map[string]bool{}, t0.Add(time.Second))

	// Reserve while staging: blocks a second probe, but does not start cool-in.
	tr.ReserveProbe("b1", "run-1")
	if snap := tr.Snapshot(); snap["b1"] != 0 {
		t.Fatalf("expected 0 probe slots while reserved, got %v", snap)
	}
	if !tr.NextCoolInExpiry().IsZero() {
		t.Fatalf("expected zero NextCoolInExpiry while only reserved, got %v", tr.NextCoolInExpiry())
	}
	later := t0.Add(10 * time.Minute)
	tr.ObserveShut(map[string]bool{}, later)
	if tr.AllowDispatch("b1", later) {
		t.Fatal("reserved-but-unstarted probe must not expire cool-in")
	}

	// Canceling staging releases the probe slot so another probe can be tried.
	tr.CancelProbe("b1", "run-1")
	if snap := tr.Snapshot(); snap["b1"] != 1 {
		t.Fatalf("expected 1 probe slot after CancelProbe, got %v", snap)
	}
	if !tr.AllowDispatch("b1", later) {
		t.Fatal("expected probe slot available after CancelProbe")
	}

	// Reserving and then marking running starts the cool-in window.
	tr.ReserveProbe("b1", "run-2")
	runStart := t0.Add(11 * time.Minute)
	tr.MarkProbeRunning("b1", "run-2", runStart)
	wantExp := runStart.Add(DefaultCoolIn)
	if got := tr.NextCoolInExpiry(); !got.Equal(wantExp) {
		t.Fatalf("NextCoolInExpiry = %v, want %v", got, wantExp)
	}
	if tr.AllowDispatch("b1", wantExp.Add(-time.Second)) {
		t.Fatal("expected dispatch blocked before cool-in elapses")
	}
	if !tr.AllowDispatch("b1", wantExp) {
		t.Fatal("expected dispatch allowed once cool-in elapses")
	}
}

func TestReopenRampAllowParallelDispatchAndBlockedBackends(t *testing.T) {
	var tr Tracker
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	tr.ObserveShut(map[string]bool{"b1": true}, t0)
	tr.ObserveShut(map[string]bool{}, t0.Add(time.Second))

	// Two parallel nodes on the same reopened backend must be rejected even when 1 probe slot is open.
	if b, ok := tr.AllowParallelDispatch([]string{"b1", "b1"}, t0.Add(2*time.Second)); ok || b != "b1" {
		t.Fatalf("expected 2 parallel nodes on b1 to be blocked, got b=%q ok=%t", b, ok)
	}
	// One node on b1 and one on open backend b2 is allowed.
	if b, ok := tr.AllowParallelDispatch([]string{"b2", "b1"}, t0.Add(2*time.Second)); !ok || b != "" {
		t.Fatalf("expected single b1 node with b2 to be allowed, got b=%q ok=%t", b, ok)
	}
	if blocked := tr.BlockedBackends(t0.Add(2 * time.Second)); len(blocked) != 0 {
		t.Fatalf("expected no blocked backends before probe reserved, got %v", blocked)
	}

	tr.ReserveProbe("b1", "run-1")
	if blocked := tr.BlockedBackends(t0.Add(2 * time.Second)); !blocked["b1"] || len(blocked) != 1 {
		t.Fatalf("expected b1 in BlockedBackends while probe active, got %v", blocked)
	}
	if b, ok := tr.AllowParallelDispatch([]string{"b2", "b1"}, t0.Add(2*time.Second)); ok || b != "b1" {
		t.Fatalf("expected b1 in parallel node 1 to be blocked while probe active, got b=%q ok=%t", b, ok)
	}
}

func TestReopenRampReconcileProbes(t *testing.T) {
	var tr Tracker
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	tr.ObserveShut(map[string]bool{"b1": true, "b2": true, "b3": true, "b4": true}, t0)
	tr.ObserveShut(map[string]bool{}, t0.Add(time.Second))

	tr.ReserveProbe("b1", "phantom-1")
	tr.ReserveProbe("b2", "clean-2")
	tr.ReserveProbe("b3", "inflight-3")
	tr.ReserveProbe("b4", "old-4")

	tr.ReconcileProbes(func(backend, runID string) ProbeStatus {
		switch backend {
		case "b1":
			return ProbeMissingOrFailed
		case "b2":
			return ProbeSucceeded
		case "b3":
			return ProbeInFlight
		case "b4":
			// Simulate concurrent replacement of probeRunID while check runs.
			tr.CancelProbe("b4", "old-4")
			tr.ReserveProbe("b4", "new-4")
			return ProbeMissingOrFailed
		default:
			return ProbeInFlight
		}
	})

	snap := tr.Snapshot()
	if snap["b1"] != 1 {
		t.Fatalf("expected b1 slot restored to 1 after ProbeMissingOrFailed, got %v", snap)
	}
	if _, gated := snap["b2"]; gated {
		t.Fatalf("expected b2 gate lifted after ProbeSucceeded, got %v", snap)
	}
	if snap["b3"] != 0 {
		t.Fatalf("expected b3 slot still 0 after ProbeInFlight, got %v", snap)
	}
	if snap["b4"] != 0 {
		t.Fatalf("expected b4 new-4 reservation not clobbered by stale check, got %v", snap)
	}
}
