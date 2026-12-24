package drain_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The quoted managed-settings login error keeps the backend closed, records
// failure_class and redacted guidance on the failed probe only, never schedules a
// backoff, and a later passing probe reopens the backend.
func TestClosedBackendProbeAuthFailureRecordsGuidanceWithoutBackoff(t *testing.T) {
	t.Parallel()
	e := newClosedProbeEnv(t, brokenRun("broken"))
	e.setMode("Your organization requires remote managed settings to load, but they could not be loaded. Run claude auth login. api_key=sk-secret123456")
	cfg := e.cfg()
	if next := e.step(cfg); next != 0 {
		t.Fatalf("authentication failure scheduled a backoff: %v", next)
	}
	probes := e.probes()
	if len(probes) != 1 {
		t.Fatalf("want one probe event, got %d", len(probes))
	}
	got := probes[0]
	if got["failure_class"] != "auth" {
		t.Fatalf("failure_class = %v; want auth", got["failure_class"])
	}
	guidance, _ := got["guidance"].(string)
	if !strings.Contains(guidance, "claude auth login") || !strings.Contains(guidance, "without automatic login or model fallback") {
		t.Fatalf("guidance = %q", guidance)
	}
	if raw, _ := json.Marshal(got); strings.Contains(string(raw), "sk-secret123456") {
		t.Fatalf("secret leaked into probe event: %s", raw)
	}
	if len(e.closed()) == 0 {
		t.Fatal("an authentication failure must keep the backend closed")
	}
	e.clock.Store(int64(time.Hour / time.Millisecond))
	e.step(cfg)
	e.wantTriggers("closing-outcome")

	// Credentials repaired externally, and the inputs digest changes so the loop probes again.
	e.pol = e.loadPolicy("route-beta")
	e.setMode("ok")
	e.step(cfg)
	e.wantTriggers("closing-outcome", "input-change")
	if len(e.closed()) != 0 {
		t.Fatal("a passing probe should reopen the backend")
	}
	if _, ok := e.probes()[len(e.probes())-1]["failure_class"]; ok {
		t.Fatal("a passing probe must not carry failure_class")
	}
}
