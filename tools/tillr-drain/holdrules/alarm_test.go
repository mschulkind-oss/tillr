package holdrules

import (
	"strings"
	"testing"
)

func TestBackendAlarmRulesSortFirstAndNameDrain(t *testing.T) {
	if Classes[0] != "alarm" {
		t.Fatalf("first class = %q", Classes[0])
	}
	for _, reason := range []string{"backend-closed", "backend-window", "judge-backend-unavailable"} {
		r := For(reason)
		if r.Class != "alarm" || !strings.HasPrefix(r.Mover, "drain") {
			t.Errorf("%s: %+v", reason, r)
		}
	}
	// Every mover phase of a closed backend is named by the rule, not a fixed "operator".
	for _, phase := range []string{"drain while a probe is owed or running", "triage while triage is pending", "drain; <item_id>", "operator-session or owner"} {
		if m := For("backend-closed").Mover; !strings.Contains(m, phase) {
			t.Errorf("backend-closed mover %q lacks phase %q", m, phase)
		}
	}
	if strings.Contains(For("judge-backend-unavailable").Mover, "fail over") {
		t.Errorf("judge-backend-unavailable names failover as its mover: %q", For("judge-backend-unavailable").Mover)
	}
	if _, active := Rules["judge-grant-absent"]; active {
		t.Fatal("the legacy grant refusal must not have an active hold rule")
	}
}
