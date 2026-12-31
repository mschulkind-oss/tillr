package drain

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/aimd"
	"github.com/mschulkind-oss/tillr-run/run"
)

func TestHostPressureDisabledByDefault(t *testing.T) {
	t.Parallel()
	l := &Loop{
		cfg: LoopConfig{
			ReadHostPressure: func() aimd.HostPressure {
				return aimd.HostPressure{
					CPUAvg10:          99.0,
					CPUAvg10Available: true,
					LoadAvg1:          64.0,
					LoadAvgAvailable:  true,
					NumCPU:            4,
				}
			},
		},
	}

	ok, reason := l.checkHostPressureForDispatch(time.Now())
	if !ok || reason != "" {
		t.Fatalf("default LoopConfig should not throttle: got (%v, %q), want (true, \"\")", ok, reason)
	}
	if !l.hostPressureNextExpiry().IsZero() {
		t.Fatalf("expected zero hostPressureNextExpiry when disabled, got %v", l.hostPressureNextExpiry())
	}
}

func TestHostCPUPSIThrottleBackoffAndRecovery(t *testing.T) {
	t.Parallel()
	var logBuf bytes.Buffer
	pressure := aimd.HostPressure{
		CPUAvg10:          55.0,
		CPUAvg10Available: true,
		LoadAvg1:          1.0,
		LoadAvgAvailable:  true,
		NumCPU:            8,
	}
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	l := &Loop{
		cfg: LoopConfig{
			HostCPUPSIThreshold:    40.0,
			HostPSIThrottleBackoff: 5 * time.Second,
			Report:                 &logBuf,
			ReadHostPressure:       func() aimd.HostPressure { return pressure },
		},
	}

	// First check above threshold backs off for 5s.
	ok, reason := l.checkHostPressureForDispatch(base)
	if ok || !strings.Contains(reason, "cpu_psi_avg10=55.0%>40.0%") {
		t.Fatalf("got (%v, %q), want (false, cpu_psi_avg10>40.0%%)", ok, reason)
	}
	if got, want := l.hostPressureNextExpiry(), base.Add(5*time.Second); !got.Equal(want) {
		t.Fatalf("first expiry = %v, want %v", got, want)
	}

	// Within the backoff window, cached refusal returns immediately without extending.
	ok, _ = l.checkHostPressureForDispatch(base.Add(2 * time.Second))
	if ok {
		t.Fatal("expected dispatch to remain throttled within backoff window")
	}
	if got, want := l.hostPressureNextExpiry(), base.Add(5*time.Second); !got.Equal(want) {
		t.Fatalf("expiry changed inside backoff window: got %v, want %v", got, want)
	}

	// After 5s, pressure is still high -> exponential backoff doubles to 10s.
	t2 := base.Add(5 * time.Second)
	ok, _ = l.checkHostPressureForDispatch(t2)
	if ok {
		t.Fatal("expected dispatch to remain throttled on continued high CPU PSI")
	}
	if got, want := l.hostPressureNextExpiry(), t2.Add(10*time.Second); !got.Equal(want) {
		t.Fatalf("second expiry = %v, want %v", got, want)
	}

	// Once CPU PSI drops to <= 40%, dispatch resumes and streak clears.
	pressure.CPUAvg10 = 35.0
	t3 := t2.Add(10 * time.Second)
	ok, reason = l.checkHostPressureForDispatch(t3)
	if !ok || reason != "" {
		t.Fatalf("expected recovery, got (%v, %q)", ok, reason)
	}
	if !l.hostPressureNextExpiry().IsZero() {
		t.Fatalf("expected zero expiry after recovery, got %v", l.hostPressureNextExpiry())
	}
	if !strings.Contains(logBuf.String(), "host CPU pressure cleared; resuming lane launches") {
		t.Fatalf("expected recovery log, got %q", logBuf.String())
	}
}

func TestHostLoadThrottleBackoffAndRecovery(t *testing.T) {
	t.Parallel()
	pressure := aimd.HostPressure{
		CPUAvg10:          10.0,
		CPUAvg10Available: true,
		LoadAvg1:          9.5,
		LoadAvgAvailable:  true,
		NumCPU:            8,
	}
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	l := &Loop{
		cfg: LoopConfig{
			HostLoadThrottle:       true,
			HostPSIThrottleBackoff: 5 * time.Second,
			Report:                 &bytes.Buffer{},
			ReadHostPressure:       func() aimd.HostPressure { return pressure },
		},
	}

	ok, reason := l.checkHostPressureForDispatch(base)
	if ok || !strings.Contains(reason, "loadavg=9.50>cpus=8") {
		t.Fatalf("got (%v, %q), want (false, loadavg=9.50>cpus=8)", ok, reason)
	}

	pressure.LoadAvg1 = 8.0
	ok, reason = l.checkHostPressureForDispatch(base.Add(5 * time.Second))
	if !ok || reason != "" {
		t.Fatalf("loadavg == NumCPU should allow dispatch: got (%v, %q)", ok, reason)
	}
}

func TestHasHostPressureHold(t *testing.T) {
	t.Parallel()
	if hasHostPressureHold([]Decision{{Action: ActionHold, Reason: ReasonAgentLimit, DeferredBy: "run-1"}}) {
		t.Fatal("non-host-pressure hold should return false")
	}
	if !hasHostPressureHold([]Decision{{Action: ActionHold, Reason: ReasonAgentLimit, DeferredBy: hostPressureDeferredBy}}) {
		t.Fatal("host-pressure hold should return true")
	}
}

func TestHostPressureFairShareFloorAndCommandExemption(t *testing.T) {
	t.Parallel()
	pressure := aimd.HostPressure{
		CPUAvg10:          75.0,
		CPUAvg10Available: true,
		LoadAvg1:          24.0,
		LoadAvgAvailable:  true,
		NumCPU:            12,
	}
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	l := &Loop{
		cfg: LoopConfig{
			HostCPUPSIThreshold:    40.0,
			HostLoadThrottle:       true,
			HostPSIThrottleBackoff: 5 * time.Second,
			Report:                 &bytes.Buffer{},
			ReadHostPressure:       func() aimd.HostPressure { return pressure },
		},
	}

	agentDecision := Decision{
		Action: ActionDispatch,
		RunRequest: &run.Request{
			RunID:   "run-agent-1",
			Backend: "codex",
		},
	}
	cmdDecision := Decision{
		Action: ActionDispatch,
		Workflow: &Workflow{
			Stages: []WorkflowStage{{ID: "2_objective_preflight", Kind: "command"}},
		},
		NodeIndex: 0,
		RunRequest: &run.Request{
			RunID:   "run-cmd-1",
			Backend: "command",
		},
	}

	// Idle drain (0 active workers) must not starve to 0 workers.
	passClaims := map[string]bool{}
	if ok, reason := l.allowDispatchUnderHostPressure(agentDecision, passClaims, base); !ok || reason != "" {
		t.Fatalf("idle drain should keep >=1 worker floor, got (%v, %q)", ok, reason)
	}
	if !l.hostPressureNextExpiry().IsZero() {
		t.Fatalf("idle floor dispatch should not arm hostPressureNextExpiry, got %v", l.hostPressureNextExpiry())
	}

	// Once 1 worker is active, a second agent dispatch is throttled.
	passClaims["run-agent-1"] = true
	if ok, reason := l.allowDispatchUnderHostPressure(agentDecision, passClaims, base); ok || reason == "" {
		t.Fatalf("second agent dispatch under high pressure should throttle, got (%v, %q)", ok, reason)
	}

	// Lightweight kind: "command" stages are exempt even while workers are active and pressure is high.
	if ok, reason := l.allowDispatchUnderHostPressure(cmdDecision, passClaims, base); !ok || reason != "" {
		t.Fatalf("command stage should be exempt from host pressure, got (%v, %q)", ok, reason)
	}
}

func TestHostPressureIgnoresExaminingRunsAndHonorsMinLanes(t *testing.T) {
	t.Parallel()
	pressure := aimd.HostPressure{
		CPUAvg10:          80.0,
		CPUAvg10Available: true,
		LoadAvg1:          24.0,
		LoadAvgAvailable:  true,
		NumCPU:            12,
	}
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	l := &Loop{
		cfg: LoopConfig{
			HostCPUPSIThreshold:    40.0,
			HostLoadThrottle:       true,
			HostPSIThrottleBackoff: 5 * time.Second,
			Report:                 &bytes.Buffer{},
			ReadHostPressure:       func() aimd.HostPressure { return pressure },
		},
		examiningRuns: map[string]bool{"zombie-exam": true},
		activeItems:   map[string]string{"item-x": "stale-run"},
	}
	l.gateLand.Gate.Runs = map[string]bool{"gate-1": true}
	// Even inside an active backoff window, non-worker state must not block the floor.
	l.scale.hostPressureActive = true
	l.scale.hostPressureUntil = base.Add(time.Minute)
	l.scale.hostPressureLastReason = "loadavg=24.00>cpus=12"

	agentDecision := Decision{
		Action: ActionDispatch,
		RunRequest: &run.Request{
			RunID:   "run-agent-1",
			Backend: "codex",
		},
	}

	claimed := map[string]bool{}
	if ok, reason := l.allowDispatchUnderHostPressure(agentDecision, claimed, base.Add(10*time.Second)); !ok || reason != "" {
		t.Fatalf("non-worker state should not block >=1 floor, got (%v, %q)", ok, reason)
	}

	// Configuring min_lanes=2 allows 2 active workers under high pressure and throttles the 3rd.
	two := 2
	l.scale.minLanes.Store(&two)
	claimed["run-agent-1"] = true
	if ok, reason := l.allowDispatchUnderHostPressure(agentDecision, claimed, base.Add(10*time.Second)); !ok || reason != "" {
		t.Fatalf("min_lanes=2 should allow 2nd worker, got (%v, %q)", ok, reason)
	}
	claimed["run-agent-2"] = true
	if ok, reason := l.allowDispatchUnderHostPressure(agentDecision, claimed, base.Add(10*time.Second)); ok || reason == "" {
		t.Fatalf("min_lanes=2 should throttle 3rd worker, got (%v, %q)", ok, reason)
	}

	// Configuring min_lanes=0 allows throttling down to 0.
	zero := 0
	l.scale.minLanes.Store(&zero)
	if ok, reason := l.allowDispatchUnderHostPressure(agentDecision, map[string]bool{}, base.Add(10*time.Second)); ok || reason == "" {
		t.Fatalf("min_lanes=0 should allow throttling to 0, got (%v, %q)", ok, reason)
	}
}

func TestNewLoopInitializesMinLanesFloorFromConfig(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t)
	floor := 3
	l, err := NewLoop(LoopConfig{
		Root:                f.root,
		Store:               f.storePath,
		LaneRoot:            f.laneRoot,
		Policy:              &Policy{DefaultBackend: "fixture", Backends: map[string]Backend{"fixture": {Adapter: fixtureAdapterPath(t)}}},
		Lanes:               []string{"lane-1", "lane-2", "lane-3", "lane-4"},
		MinLanes:            &floor,
		HostCPUPSIThreshold: 40.0,
		HostLoadThrottle:    true,
		Steps:               &predispatchTestSteps{},
		Stage:               &predispatchSpyStager{},
		ReadHostPressure: func() aimd.HostPressure {
			return aimd.HostPressure{CPUAvg10: 85.0, CPUAvg10Available: true, LoadAvg1: 32.0, LoadAvgAvailable: true, NumCPU: 12}
		},
	})
	if err != nil {
		t.Fatalf("NewLoop: %v", err)
	}
	if got := l.hostPressureMinLanes(); got != 3 {
		t.Fatalf("hostPressureMinLanes = %d, want 3", got)
	}
	agentDecision := Decision{Action: ActionDispatch, RunRequest: &run.Request{RunID: "run-3", Backend: "codex"}}
	claimed := map[string]bool{"run-1": true, "run-2": true}
	if ok, reason := l.allowDispatchUnderHostPressure(agentDecision, claimed, time.Now()); !ok || reason != "" {
		t.Fatalf("min_lanes=3 from LoopConfig should allow 3rd worker, got (%v, %q)", ok, reason)
	}
}
