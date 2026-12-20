package loops

import (
	"strings"
	"testing"
)

func TestLoadConfigDutyFields(t *testing.T) {
	cfg, err := LoadConfigBytes([]byte(`{
 "version":1,"id":"ticket-triage","kind":"meta-loop","charters":["*"],
 "trigger":{"type":"schedule","interval":"5m","events":["ticket.ingested"]},
 "responsibility":"ticket-triage","responder":"triage","cadence":"5m","grace":"1m",
 "pressure_steps":[{"after":"6m","level":"nudge"},{"after":"12m","level":"urgent"},{"after":"24m","level":"escalate"}],
 "completion":"no untriaged tickets",
 "prose":{"instructions":"triage"},
 "mechanical":{"preconditions":[],"evidence_required":[],"postconditions":[],"on_violation":"refuse-close"}
}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Responsibility != "ticket-triage" || len(cfg.PressureSteps) != 3 || len(cfg.Trigger.Events) != 1 {
		t.Fatalf("duty fields lost: %+v", cfg)
	}
}

func TestLoadConfigDutyWithoutResponderIsValid(t *testing.T) {
	_, err := LoadConfigBytes([]byte(`{"version":1,"id":"unattended","kind":"meta-loop","charters":["*"],"trigger":{"type":"schedule","interval":"5m"},"responsibility":"unattended","cadence":"5m","grace":"0s","completion":"done","prose":{"instructions":"observe"},"mechanical":{"preconditions":[],"evidence_required":[],"postconditions":[],"on_violation":"refuse-close"}}`))
	if err != nil {
		t.Fatal(err)
	}
}

func TestLoadConfigDutyRejectsInvalidPressure(t *testing.T) {
	_, err := LoadConfigBytes([]byte(`{"version":1,"id":"broken","kind":"meta-loop","charters":["*"],"trigger":{"type":"schedule"},"responsibility":"broken","responder":"x","cadence":"5m","grace":"0s","pressure_steps":[{"after":"5m","level":"urgent"},{"after":"4m","level":"escalate"}],"completion":"done","prose":{"instructions":"x"},"mechanical":{"preconditions":[],"evidence_required":[],"postconditions":[],"on_violation":"refuse-close"}}`))
	if err == nil || !strings.Contains(err.Error(), "must increase") {
		t.Fatalf("error = %v", err)
	}
}
