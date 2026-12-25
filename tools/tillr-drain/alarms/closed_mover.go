package alarms

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// Mover phases of a closed backend, each projected from store events.
const (
	PhaseProbeOwed   = "probe-owed"
	PhaseBackoff     = "probe-backoff"
	PhaseTriage      = "triage-pending"
	PhaseRepair      = "repair-tracked"
	PhaseEscalated   = "escalated"
	probeActorDrain  = "drain"
	probeFalsified   = "falsified-by-repeat"
	closedWatchRule  = "drain-backend-closed"
	operatorSession  = "operator-session"
	ownerMover       = "owner"
	defaultOperator  = "inspect the failed probe, fix the reported cause, then tillr drain probe-backend --backend %s -- <smoke-check>"
	probeOwedCommand = "the loop's probe of the closed backend"
)

// ProbeFailureAuth is the failure_class of a probe that failed with positive
// authentication evidence.
const ProbeFailureAuth = "auth"

// The three authentication partitions union to exactly the former single
// authentication regex, so TransientSummary keeps its retry decisions on every input.
var (
	explicitLoginFailure = regexp.MustCompile(`(?i)(?:\bclaude\s+)?\bauth\s+login\b|not logged in`)
	quotaBillingFailure  = regexp.MustCompile(`(?i)billing|payment|subscription|quota`)
	rateLimitFailure     = regexp.MustCompile(`(?i)rate[ _-]*limit|\b429\b|too many requests`)
	generalAuthFailure   = regexp.MustCompile(`(?i)unauthori[sz]ed|forbidden|\b40[13]\b|credential|invalid[ _-]?(?:api[ _-]?)?key|expired|permission denied|login`)
	managedSettingsHint  = regexp.MustCompile(`(?i)remote managed settings|managed settings.{0,80}(?:could not be loaded|failed to load|requires?)`)
	claudeAuthLoginCmd   = regexp.MustCompile(`(?i)\bclaude\s+auth\s+login\b`)
	transientFailure     = regexp.MustCompile(`(?i)time(d)? ?out|deadline|connection (reset|refused|closed)|econn|\beof\b|network|unreachable|temporar|\b5\d\d\b|overloaded|rate.?limit|\b429\b|try again|dns|tls|no such host`)
)

// ProbeAuthClassification is the authentication reading of one failed probe summary.
// The zero value means the summary is not an authentication failure.
type ProbeAuthClassification struct {
	FailureClass    string
	ManagedSettings bool
	// LoginCommand is the static allowlisted "claude auth login" or empty. Text
	// from probe stdout is never echoed.
	LoginCommand string
}

// ClassifyProbeAuth reads a probe's already-redacted summary. Falsified-by-repeat
// probes ran no subprocess and are never authentication failures. Quota and billing
// text suppresses the general authentication match, but not an explicit login requirement.
func ClassifyProbeAuth(trigger, summary string) ProbeAuthClassification {
	if strings.TrimSpace(trigger) == probeFalsified {
		return ProbeAuthClassification{}
	}
	isAuth := explicitLoginFailure.MatchString(summary) ||
		(!quotaBillingFailure.MatchString(summary) && generalAuthFailure.MatchString(summary))
	if !isAuth {
		return ProbeAuthClassification{}
	}
	c := ProbeAuthClassification{FailureClass: ProbeFailureAuth, ManagedSettings: managedSettingsHint.MatchString(summary)}
	if claudeAuthLoginCmd.MatchString(summary) {
		c.LoginCommand = "claude auth login"
	}
	return c
}

// GuidanceForBackend is the one-sentence manual reauthentication action for an
// authentication failure. It is empty for every other failure class.
func (c ProbeAuthClassification) GuidanceForBackend(backend string) string {
	if c.FailureClass != ProbeFailureAuth {
		return ""
	}
	if strings.TrimSpace(backend) == "" {
		backend = "the closed backend"
	}
	closing := fmt.Sprintf("; keep %s closed without automatic login or model fallback until verified.", backend)
	switch {
	case c.ManagedSettings && c.LoginCommand != "":
		return fmt.Sprintf("Authentication failed (organization remote managed settings could not be loaded): reauthenticate backend %s manually (run `claude auth login` in the backend's environment)", backend) + closing
	case c.ManagedSettings:
		return fmt.Sprintf("Authentication failed (organization remote managed settings could not be loaded): reauthenticate backend %s manually in the backend's environment", backend) + closing
	case c.LoginCommand != "":
		return fmt.Sprintf("Authentication failed: reauthenticate backend %s manually (run `claude auth login` in the backend's environment)", backend) + closing
	}
	return fmt.Sprintf("Authentication failed: refresh credentials or reauthenticate backend %s manually in the backend's environment", backend) + closing
}

// TransientSummary reports whether a failed probe's redacted summary looks like an
// external, self-healing outage. Auth, quota and unrecognized failures are not transient.
func TransientSummary(summary string) bool {
	nonTransient := ClassifyProbeAuth("", summary).FailureClass == ProbeFailureAuth || quotaBillingFailure.MatchString(summary)
	return !nonTransient && transientFailure.MatchString(summary)
}

// QuotaProbeFailure identifies quota or rate-limit refusals, which the smoke
// probe scheduler must not retry independently of quota admission.
func QuotaProbeFailure(summary string) bool {
	return quotaBillingFailure.MatchString(summary) || rateLimitFailure.MatchString(summary)
}

// ClosedProbeRetryDelay returns the delay after the given number of failures.
func ClosedProbeRetryDelay(failures int) time.Duration {
	delays := [...]time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}
	return delays[min(failures, len(delays))-1]
}

// ProbeStatus is the latest drain.backend-probe recorded since a closure. FailureClass
// and Guidance are set only on failed authentication probes.
type ProbeStatus struct {
	Success      bool   `json:"success"`
	Trigger      string `json:"trigger,omitempty"`
	Actor        string `json:"actor,omitempty"`
	At           string `json:"at"`
	Summary      string `json:"summary,omitempty"`
	FailureClass string `json:"failure_class,omitempty"`
	Guidance     string `json:"guidance,omitempty"`
}

// fallbackOperatorCommand is the operator command used when no alert episode supplies one.
func fallbackOperatorCommand(backend string, probe *ProbeStatus) string {
	if probe != nil && probe.FailureClass == ProbeFailureAuth && probe.Guidance != "" {
		return probe.Guidance + " Then verify recovery with tillr drain probe-backend --backend " + backend
	}
	return fmt.Sprintf(defaultOperator, backend)
}

// closedMover projects who moves a closed backend next from the probe, alert and
// repair-item events recorded since the closing outcome at closeSeq.
func closedMover(r *store.Reader, backend string, closeSeq int64) (phase, mover, command string, probe *ProbeStatus, err error) {
	rows, err := r.Query(`SELECT ts, payload FROM events WHERE kind='drain.backend-probe' AND object_id=? AND seq>? ORDER BY seq`, backend, closeSeq)
	if err != nil {
		return "", "", "", nil, err
	}
	type fact struct {
		at time.Time
		p  struct {
			Success      bool   `json:"success"`
			Actor        string `json:"actor"`
			Trigger      string `json:"trigger"`
			Digest       string `json:"inputs_digest"`
			Summary      string `json:"summary"`
			FailureClass string `json:"failure_class"`
			Guidance     string `json:"guidance"`
		}
	}
	var facts []fact
	for rows.Next() {
		var ts int64
		var raw []byte
		if err := rows.Scan(&ts, &raw); err != nil {
			rows.Close()
			return "", "", "", nil, err
		}
		f := fact{at: time.UnixMilli(ts)}
		if json.Unmarshal(raw, &f.p) == nil {
			facts = append(facts, f)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", "", "", nil, err
	}
	if len(facts) == 0 {
		return PhaseProbeOwed, "drain", probeOwedCommand, nil, nil
	}
	last := facts[len(facts)-1]
	probe = &ProbeStatus{Success: last.p.Success, Trigger: last.p.Trigger, Actor: last.p.Actor, At: easternTime(last.at), Summary: last.p.Summary}
	if !last.p.Success {
		if last.p.FailureClass == ProbeFailureAuth {
			probe.FailureClass = ProbeFailureAuth
			probe.Guidance = last.p.Guidance
		} else if last.p.FailureClass == "" && ClassifyProbeAuth(last.p.Trigger, last.p.Summary).FailureClass == ProbeFailureAuth {
			probe.FailureClass = ProbeFailureAuth
		}
		if probe.FailureClass == ProbeFailureAuth && probe.Guidance == "" {
			probe.Guidance = ClassifyProbeAuth(last.p.Trigger, last.p.Summary).GuidanceForBackend(backend)
		}
	}
	if !last.p.Success && last.p.Actor == probeActorDrain && last.p.Trigger != probeFalsified && !QuotaProbeFailure(last.p.Summary) {
		attempts := 0
		for i := len(facts) - 1; i >= 0; i-- {
			f := facts[i].p
			if f.Actor != probeActorDrain || f.Digest != last.p.Digest || f.Trigger == probeFalsified {
				break
			}
			attempts++
		}
		next := "the loop will probe again at " + easternTime(last.at.Add(ClosedProbeRetryDelay(attempts)))
		if TransientSummary(last.p.Summary) {
			return PhaseBackoff, "drain", next, probe, nil
		}
		// A retry does not replace triage and escalation for non-transient faults.
		defer func() { command += "; " + next }()
	}
	// Read the closure's alert episode for faults that need repair or escalation.
	var state, item, escalatedTo, action, question string
	err = watch.ReadSidecarOrStore(context.Background(), r.StorePath(), r, func(q watch.StateQuerier) error {
		return q.QueryRow(`SELECT COALESCE(NULLIF(triage_state,''),'untriaged'), COALESCE(tracking_item_id,''), COALESCE(escalated_to,''),
  COALESCE(triage_action_needed,''), COALESCE(triage_question,'') FROM alert_episodes
  WHERE rule_id=? AND subject_key=? AND state<>'resolved' ORDER BY episode_num DESC LIMIT 1`, closedWatchRule, backend).Scan(&state, &item, &escalatedTo, &action, &question)
	})
	switch {
	case err != nil && (missingTable(err, "alert_episodes") || strings.Contains(err.Error(), "no such column") || strings.Contains(err.Error(), "no rows")):
		return PhaseEscalated, operatorSession, fallbackOperatorCommand(backend, probe), probe, nil
	case err != nil:
		return "", "", "", nil, err
	}
	switch {
	case escalatedTo == ownerMover:
		if question == "" {
			question = "decide how to repair backend " + backend
			if probe != nil && probe.FailureClass == ProbeFailureAuth && probe.Guidance != "" {
				question = "decide how to reauthenticate backend " + backend + ": " + probe.Guidance
			}
		}
		return PhaseEscalated, ownerMover, question, probe, nil
	case escalatedTo != "":
		if action == "" {
			action = fallbackOperatorCommand(backend, probe)
		}
		return PhaseEscalated, operatorSession, action, probe, nil
	case item != "":
		return PhaseRepair, "drain; " + item, "the open repair item " + item + " to land", probe, nil
	case state == "untriaged" || state == "triaging":
		return PhaseTriage, "triage", "the alert triage seat to settle or escalate the closure", probe, nil
	}
	return PhaseEscalated, operatorSession, fallbackOperatorCommand(backend, probe), probe, nil
}

// ClosedMover is the projected mover for a backend closed at closeSeq, as one
// "<mover>; <action>" line plus the latest probe status.
func ClosedMover(r *store.Reader, backend string, closeSeq int64) (string, *ProbeStatus, error) {
	_, mover, command, probe, err := closedMover(r, backend, closeSeq)
	if err != nil {
		return "", nil, err
	}
	return mover + "; " + command, probe, nil
}

// String is the one-line probe status shown beside a closed backend.
func (p ProbeStatus) String() string {
	status := "failed"
	if p.Success {
		status = "succeeded"
	}
	if !p.Success && p.FailureClass != "" {
		paren := p.FailureClass
		if p.Trigger != "" {
			paren = p.Trigger + ", " + p.FailureClass
		}
		out := fmt.Sprintf("%s %s (%s)", status, p.At, paren)
		if p.Summary != "" {
			out += ": " + p.Summary
		}
		if p.Guidance != "" {
			out += "; guidance: " + p.Guidance
		}
		return out
	}
	out := fmt.Sprintf("%s %s (%s)", status, p.At, p.Trigger)
	if p.Summary != "" {
		out += ": " + p.Summary
	}
	return out
}
