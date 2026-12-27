package policy

import (
	"testing"
	"time"
)

func failedProbe(trigger, digest, summary string, at time.Time) probeFact {
	return probeFact{At: at, Payload: BackendProbePayload{Actor: ProbeActorDrain, Trigger: trigger, InputsDigest: digest, Summary: summary}}
}

func TestDecideClosedProbeTriggers(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		facts   closedProbeFacts
		digest  string
		trigger string
		wait    time.Duration
	}{
		{"closing outcome once", closedProbeFacts{}, "d1", ProbeTriggerClosingOutcome, 0},
		{"falsified by repeat", closedProbeFacts{Prior: &priorReopen{RunID: "r0", Digest: "d1"}}, "d1", ProbeTriggerFalsified, 0},
		{"prior reopen under other inputs is not a repeat", closedProbeFacts{Prior: &priorReopen{RunID: "r0", Digest: "d0"}}, "d1", ProbeTriggerClosingOutcome, 0},
		{"auth failure still waits for backoff", closedProbeFacts{Probes: []probeFact{failedProbe(ProbeTriggerClosingOutcome, "d1", "403 forbidden", now)}}, "d1", "", time.Minute},
		{"input change", closedProbeFacts{Probes: []probeFact{failedProbe(ProbeTriggerClosingOutcome, "d1", "403 forbidden", now)}}, "d2", ProbeTriggerInputChange, 0},
		{"falsified closure waits one hour", closedProbeFacts{Probes: []probeFact{failedProbe(ProbeTriggerFalsified, "d1", "", now)}}, "d1", "", time.Hour},
		{"falsified retry due", closedProbeFacts{Probes: []probeFact{failedProbe(ProbeTriggerFalsified, "d1", "", now.Add(-time.Hour))}}, "d1", ProbeTriggerBackoff, 0},
		{"falsified retries double", closedProbeFacts{Probes: []probeFact{
			failedProbe(ProbeTriggerFalsified, "d1", "", now.Add(-time.Hour)),
			failedProbe(ProbeTriggerBackoff, "d1", "timeout", now.Add(-time.Minute))}}, "d1", "", 2*time.Hour - time.Minute},
		{"transient waits out first backoff", closedProbeFacts{Probes: []probeFact{failedProbe(ProbeTriggerClosingOutcome, "d1", "connection reset", now)}}, "d1", "", time.Minute},
		{"transient backoff due", closedProbeFacts{Probes: []probeFact{failedProbe(ProbeTriggerClosingOutcome, "d1", "503 service unavailable", now.Add(-time.Minute))}}, "d1", ProbeTriggerBackoff, 0},
		{"second backoff is 5m", closedProbeFacts{Probes: []probeFact{
			failedProbe(ProbeTriggerClosingOutcome, "d1", "timeout", now.Add(-2*time.Minute)),
			failedProbe(ProbeTriggerBackoff, "d1", "timeout", now.Add(-10*time.Second))}}, "d1", "", 5*time.Minute - 10*time.Second},
		{"backoff is bounded", closedProbeFacts{Probes: []probeFact{
			failedProbe(ProbeTriggerClosingOutcome, "d1", "timeout", now.Add(-time.Hour)),
			failedProbe(ProbeTriggerBackoff, "d1", "timeout", now.Add(-time.Hour)),
			failedProbe(ProbeTriggerBackoff, "d1", "timeout", now.Add(-time.Hour)),
			failedProbe(ProbeTriggerBackoff, "d1", "timeout", now.Add(-time.Hour))}}, "d1", ProbeTriggerBackoff, 0},
		{"falsified retry caps at six hours", closedProbeFacts{Probes: []probeFact{
			failedProbe(ProbeTriggerFalsified, "d1", "", now.Add(-10*time.Hour)),
			failedProbe(ProbeTriggerBackoff, "d1", "timeout", now.Add(-10*time.Hour)),
			failedProbe(ProbeTriggerBackoff, "d1", "timeout", now.Add(-10*time.Hour)),
			failedProbe(ProbeTriggerBackoff, "d1", "timeout", now)}}, "d1", "", 6 * time.Hour},
	}
	for _, c := range cases {
		trigger, wait := decideClosedProbe(c.facts, c.digest, "", "", now)
		if trigger != c.trigger || wait != c.wait {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", c.name, trigger, wait, c.trigger, c.wait)
		}
	}
}

func TestTransientProbeFailureClassification(t *testing.T) {
	t.Parallel()
	for summary, want := range map[string]bool{
		"connection reset by peer": true,
		"502 bad gateway":          true,
		"rate limit, try again":    true,
		"401 unauthorized":         false,
		"quota exceeded: timeout":  false,
		"invalid api key":          false,
		"something unrecognized":   false,
		"":                         false,
	} {
		if got := TransientProbeFailure(BackendProbePayload{Summary: summary}); got != want {
			t.Errorf("%q transient = %v, want %v", summary, got, want)
		}
	}
	if TransientProbeFailure(BackendProbePayload{Trigger: ProbeTriggerFalsified, Summary: "timeout"}) {
		t.Error("a falsified closure is never transient")
	}
}
