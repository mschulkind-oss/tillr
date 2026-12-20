package loops

import "testing"

func TestBuiltinDutyConfigs(t *testing.T) {
	want := map[string]string{
		"bug-class-audit":      "bug-class-audit",
		"periodic-checkin":     "drain-health",
		"ticket-triage":        "ticket-triage",
		"trunk-roll":           "trunk-roll",
		"watch-alert-response": "watch-alerts",
	}
	for id, responsibility := range want {
		cfg := loadRepoLoopConfig(t, id)
		if cfg.Responsibility != responsibility || cfg.Completion == "" || cfg.Cadence == "" {
			t.Fatalf("%s duty incomplete: %+v", id, cfg)
		}
	}
}
