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
	backoffAttempts  = 3
	closedWatchRule  = "drain-backend-closed"
	operatorSession  = "operator-session"
	ownerMover       = "owner"
	defaultOperator  = "inspect the failed probe, fix the reported cause, then tillr drain probe-backend --backend %s -- <smoke-check>"
	probeOwedCommand = "the loop's probe of the closed backend"
)

var (
	authFailure      = regexp.MustCompile(`(?i)unauthori[sz]ed|forbidden|\b40[13]\b|credential|billing|payment|subscription|quota|invalid[ _-]?(api[ _-]?)?key|expired|permission denied|not logged in|login`)
	transientFailure = regexp.MustCompile(`(?i)time(d)? ?out|deadline|connection (reset|refused|closed)|econn|\beof\b|network|unreachable|temporar|\b5\d\d\b|overloaded|rate.?limit|\b429\b|try again|dns|tls|no such host`)
)

// TransientSummary reports whether a failed probe's redacted summary looks like an
// external, self-healing outage. Auth, quota and unrecognized failures are not transient.
func TransientSummary(summary string) bool {
	return !authFailure.MatchString(summary) && transientFailure.MatchString(summary)
}

// ProbeStatus is the latest drain.backend-probe recorded since a closure.
type ProbeStatus struct {
	Success bool   `json:"success"`
	Trigger string `json:"trigger,omitempty"`
	Actor   string `json:"actor,omitempty"`
	At      string `json:"at"`
	Summary string `json:"summary,omitempty"`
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
			Success bool   `json:"success"`
			Actor   string `json:"actor"`
			Trigger string `json:"trigger"`
			Digest  string `json:"inputs_digest"`
			Summary string `json:"summary"`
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
	if last.p.Trigger != probeFalsified && TransientSummary(last.p.Summary) {
		attempts := 0
		for i := len(facts) - 1; i >= 0; i-- {
			f := facts[i].p
			if f.Actor != probeActorDrain || f.Digest != last.p.Digest || f.Trigger == probeFalsified {
				break
			}
			attempts++
		}
		if attempts <= backoffAttempts {
			return PhaseBackoff, "drain", probeOwedCommand, probe, nil
		}
	}
	// A failed probe that will not retry on its own: read the closure's alert episode.
	var state, item, escalatedTo, action, question string
	err = watch.ReadSidecarOrStore(context.Background(), r.StorePath(), r, func(q watch.StateQuerier) error {
		return q.QueryRow(`SELECT COALESCE(NULLIF(triage_state,''),'untriaged'), COALESCE(tracking_item_id,''), COALESCE(escalated_to,''),
  COALESCE(triage_action_needed,''), COALESCE(triage_question,'') FROM alert_episodes
  WHERE rule_id=? AND subject_key=? AND state<>'resolved' ORDER BY episode_num DESC LIMIT 1`, closedWatchRule, backend).Scan(&state, &item, &escalatedTo, &action, &question)
	})
	switch {
	case err != nil && (missingTable(err, "alert_episodes") || strings.Contains(err.Error(), "no such column") || strings.Contains(err.Error(), "no rows")):
		return PhaseEscalated, operatorSession, fmt.Sprintf(defaultOperator, backend), probe, nil
	case err != nil:
		return "", "", "", nil, err
	}
	switch {
	case escalatedTo == ownerMover:
		if question == "" {
			question = "decide how to repair backend " + backend
		}
		return PhaseEscalated, ownerMover, question, probe, nil
	case escalatedTo != "":
		if action == "" {
			action = fmt.Sprintf(defaultOperator, backend)
		}
		return PhaseEscalated, operatorSession, action, probe, nil
	case item != "":
		return PhaseRepair, "drain; " + item, "the open repair item " + item + " to land", probe, nil
	case state == "untriaged" || state == "triaging":
		return PhaseTriage, "triage", "the alert triage seat to settle or escalate the closure", probe, nil
	}
	return PhaseEscalated, operatorSession, fmt.Sprintf(defaultOperator, backend), probe, nil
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
	out := fmt.Sprintf("%s %s (%s)", status, p.At, p.Trigger)
	if p.Summary != "" {
		out += ": " + p.Summary
	}
	return out
}
