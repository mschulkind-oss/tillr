package policy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// SelfRepairSeats lists every seat required to triage and land a repair item (D-BP6).
var SelfRepairSeats = []string{
	item.SeatTriage,
	"plan",
	item.SeatBuild,
	"review",
	"verify",
}

// SelfRepairBlockedSeats reports which of SelfRepairSeats cannot run because
// their configured backend is closedBackend, another closed backend in otherClosed,
// or unmapped in p (D-BP6).
func SelfRepairBlockedSeats(p *Policy, closedBackend string, otherClosed map[string]bool) []string {
	if p == nil {
		out := make([]string, len(SelfRepairSeats))
		copy(out, SelfRepairSeats)
		return out
	}
	var blocked []string
	for _, seat := range SelfRepairSeats {
		list := p.SeatList(seat)
		if len(list) == 0 {
			blocked = append(blocked, seat)
			continue
		}
		backend := strings.TrimSpace(list[0])
		if backend == "" || backend == closedBackend || otherClosed[backend] {
			blocked = append(blocked, seat)
		}
	}
	return blocked
}

// FailedProbePacket carries every field required on an upward failed-probe
// escalation (§7.3 of tillr-closed-backend-probe.md).
type FailedProbePacket struct {
	ClosedBackend      string   `json:"closed_backend"`
	Route              string   `json:"route,omitempty"`
	AffectedSeats      []string `json:"affected_seats,omitempty"`
	HeldItems          []string `json:"held_items,omitempty"`
	ClosingRunID       string   `json:"closing_run_id,omitempty"`
	ClosingCause       string   `json:"closing_cause,omitempty"`
	ProbeTrigger       string   `json:"probe_trigger,omitempty"`
	ProbeDigest        string   `json:"probe_digest,omitempty"`
	ProbeExitCode      int      `json:"probe_exit_code"`
	ProbeDurationMS    int64    `json:"probe_duration_ms"`
	ProbeSummary       string   `json:"probe_summary,omitempty"`
	ProbeFailureClass  string   `json:"probe_failure_class,omitempty"`
	ProbeGuidance      string   `json:"probe_guidance,omitempty"`
	ProbeEvidencePath  string   `json:"probe_evidence_path,omitempty"`
	TriageRunID        string   `json:"triage_run_id,omitempty"`
	LinkedItemID       string   `json:"linked_item_id,omitempty"`
	BlockedRepairSeats []string `json:"blocked_repair_seats,omitempty"`
	ActionNeeded       string   `json:"action_needed,omitempty"`
	OwnerQuestion      string   `json:"owner_question,omitempty"`
}

// Format renders the complete §7.3 failed-probe escalation packet.
func (pkt FailedProbePacket) Format() string {
	joinOrNone := func(xs []string) string {
		if len(xs) == 0 {
			return "none"
		}
		return strings.Join(xs, ", ")
	}
	valOrNone := func(s string) string {
		if strings.TrimSpace(s) == "" {
			return "none"
		}
		return s
	}
	lines := []string{
		fmt.Sprintf("closed_backend=%s", valOrNone(pkt.ClosedBackend)),
		fmt.Sprintf("route=%s", valOrNone(pkt.Route)),
		fmt.Sprintf("affected_seats=[%s]", joinOrNone(pkt.AffectedSeats)),
		fmt.Sprintf("held_items=[%s]", joinOrNone(pkt.HeldItems)),
		fmt.Sprintf("closing_run_id=%s", valOrNone(pkt.ClosingRunID)),
		fmt.Sprintf("closing_cause=%s", valOrNone(pkt.ClosingCause)),
		fmt.Sprintf("probe_trigger=%s", valOrNone(pkt.ProbeTrigger)),
		fmt.Sprintf("probe_digest=%s", valOrNone(pkt.ProbeDigest)),
		fmt.Sprintf("probe_exit_code=%d", pkt.ProbeExitCode),
		fmt.Sprintf("probe_duration_ms=%d", pkt.ProbeDurationMS),
		fmt.Sprintf("probe_summary=%s", valOrNone(pkt.ProbeSummary)),
		fmt.Sprintf("probe_evidence_path=%s", valOrNone(pkt.ProbeEvidencePath)),
		fmt.Sprintf("triage_run_id=%s", valOrNone(pkt.TriageRunID)),
		fmt.Sprintf("linked_item_id=%s", valOrNone(pkt.LinkedItemID)),
		fmt.Sprintf("blocked_repair_seats=[%s]", joinOrNone(pkt.BlockedRepairSeats)),
	}
	if pkt.ProbeFailureClass != "" {
		lines = append(lines, fmt.Sprintf("probe_failure_class=%s", pkt.ProbeFailureClass))
	}
	if pkt.ProbeGuidance != "" {
		lines = append(lines, fmt.Sprintf("probe_guidance=%s", pkt.ProbeGuidance))
	}
	if strings.TrimSpace(pkt.ActionNeeded) != "" {
		lines = append(lines, fmt.Sprintf("action_needed=%s", pkt.ActionNeeded))
	}
	if strings.TrimSpace(pkt.OwnerQuestion) != "" {
		lines = append(lines, fmt.Sprintf("owner_question=%s", pkt.OwnerQuestion))
	}
	return strings.Join(lines, "; ")
}

// FormatForTriage renders the §7.3 packet plus D-BP7 / R-BP2 routing guidance
// for the triage brief's correlation context.
func (pkt FailedProbePacket) FormatForTriage(alertID, storePath, triageRunID string) string {
	pkt.TriageRunID = triageRunID
	var b strings.Builder
	b.WriteString("### Failed-probe escalation packet (§7.3)\n\n")
	b.WriteString(pkt.Format())
	b.WriteString("\n\n### Failed-probe routing (D-BP7, R-BP2)\n\n")
	b.WriteString("- In-repository adapter or configuration defect (self-repair is reachable): file or link one deduplicated express repair item (`tillr item request --filed-by tillr-triage --alert ")
	b.WriteString(alertID)
	b.WriteString(" --dedup-key drain-backend-closed:<cause_key>`, express by default) and record `filed` or `linked`. Landing the repair changes `inputs_digest` and triggers re-probing.\n")
	b.WriteString("- Host/process fault or `falsified-by-repeat` probe: record `escalated` (`--escalate-to operator-session`) with the complete failed-probe packet above in `--finding` and a concrete `--action-needed`.\n")
	b.WriteString("- Credential, billing, subscription, or policy-switch failure: record `escalated` (`--escalate-to owner`) with the complete failed-probe packet above in `--finding`, a concrete `--question`, and explicit `--option` choices; never fall back to another model (`R-BP2`).\n")
	if pkt.ProbeFailureClass == alarms.ProbeFailureAuth {
		b.WriteString("- Authentication failure (`probe_failure_class=auth`): escalate to `owner` under D-BP7 (`--escalate-to owner`) with the complete failed-probe packet above in `--finding` and the reauthentication guidance in `--question`; do not file an in-repository repair item. Guidance: ")
		b.WriteString(pkt.ProbeGuidance)
		b.WriteString("\n")
	}
	if storePath != "" {
		b.WriteString("- After any manual repair, reopen via `tillr drain probe-backend --store ")
		b.WriteString(storePath)
		b.WriteString(" --backend ")
		b.WriteString(pkt.ClosedBackend)
		b.WriteString("`.\n")
	}
	return b.String()
}

// ClosedBackendAlertPlan summarizes whether a drain-backend-closed alert should
// wait for pending backoff probes, bypass triage due to blocked self-repair
// seats (D-BP6), or dispatch triage with the §7.3 packet.
type ClosedBackendAlertPlan struct {
	WaitingBackoff     bool
	BlockedRepairSeats []string
	Packet             FailedProbePacket
}

// PrepareClosedBackendAlert inspects the store and policy to build the §7.3
// failed-probe packet and check D-BP6 self-repair reachability.
func PrepareClosedBackendAlert(
	ctx context.Context,
	r *store.Reader,
	p *Policy,
	closedBackend, alertID, trackingItemID string,
	shut map[string]bool,
	now time.Time,
) (ClosedBackendAlertPlan, error) {
	var plan ClosedBackendAlertPlan
	pkt := FailedProbePacket{
		ClosedBackend: closedBackend,
		LinkedItemID:  strings.TrimSpace(trackingItemID),
	}

	if p != nil {
		for _, seat := range p.SeatNames() {
			if list := p.SeatList(seat); len(list) > 0 && list[0] == closedBackend {
				pkt.AffectedSeats = append(pkt.AffectedSeats, seat)
			}
		}
		sort.Strings(pkt.AffectedSeats)
	}

	if r != nil {
		var closeSeq int64
		var closeRunID, closeCause string
		err := r.QueryRow(`SELECT e.seq, COALESCE(json_extract(e.payload,'$.run_id'),'')
			FROM events e JOIN backend_outcomes o ON o.terminal_seq=e.seq
			WHERE e.kind=? AND json_extract(e.payload,'$.backend')=? AND o.closes=1
			ORDER BY e.seq DESC LIMIT 1`, run.FinishKind, closedBackend).Scan(&closeSeq, &closeRunID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return plan, err
		}
		pkt.ClosingRunID = closeRunID
		if closeSeq > 0 {
			_ = r.QueryRow(`SELECT COALESCE(json_extract(payload,'$.cause'),'')
				FROM events WHERE kind=? AND object_id=? AND json_extract(payload,'$.terminal_seq')=?
				ORDER BY seq DESC LIMIT 1`, BackendOutcomeKind, closedBackend, closeSeq).Scan(&closeCause)
		}
		pkt.ClosingCause = closeCause

		var probes []probeFact
		if closeSeq > 0 {
			probes, err = readProbesAfter(r, closedBackend, closeSeq)
			if err != nil {
				return plan, err
			}
			if len(probes) == 0 {
				plan.WaitingBackoff = true
			} else {
				last := probes[len(probes)-1].Payload
				if !last.Success && TransientProbeFailure(last) {
					attempts := 0
					for i := len(probes) - 1; i >= 0; i-- {
						pr := probes[i].Payload
						if pr.Actor != ProbeActorDrain || pr.InputsDigest != last.InputsDigest || pr.Trigger == ProbeTriggerFalsified {
							break
						}
						attempts++
					}
					if attempts > 0 && attempts <= len(ClosedProbeBackoff) {
						plan.WaitingBackoff = true
					}
				}
			}
		} else {
			var ts int64
			var raw string
			err := r.QueryRow(`SELECT ts, payload FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`,
				BackendProbeKind, closedBackend).Scan(&ts, &raw)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return plan, err
			}
			if err == nil {
				var payload BackendProbePayload
				if json.Unmarshal([]byte(raw), &payload) == nil {
					probes = append(probes, probeFact{At: time.UnixMilli(ts).UTC(), Payload: payload})
				}
			}
		}

		if len(probes) > 0 {
			last := probes[len(probes)-1].Payload
			if last.ClosingRunID != "" {
				pkt.ClosingRunID = last.ClosingRunID
			}
			if pkt.ClosingCause == "" && last.ClosingOutcomeSeq > 0 {
				var cause string
				if qErr := r.QueryRow(`SELECT COALESCE(json_extract(payload,'$.cause'),'') FROM events WHERE kind=? AND object_id=? AND json_extract(payload,'$.terminal_seq')=? ORDER BY seq DESC LIMIT 1`,
					BackendOutcomeKind, closedBackend, last.ClosingOutcomeSeq).Scan(&cause); qErr == nil && cause != "" {
					pkt.ClosingCause = cause
				}
			}
			if pkt.ClosingCause == "" && pkt.ClosingRunID != "" {
				var cause string
				if qErr := r.QueryRow(`SELECT COALESCE(json_extract(e.payload,'$.cause'),'') FROM events e WHERE e.kind=? AND json_extract(e.payload,'$.run_id')=? ORDER BY e.seq DESC LIMIT 1`,
					run.FinishKind, pkt.ClosingRunID).Scan(&cause); qErr == nil && cause != "" {
					pkt.ClosingCause = cause
				}
			}
			pkt.Route = last.Route
			pkt.ProbeTrigger = last.Trigger
			pkt.ProbeDigest = last.InputsDigest
			pkt.ProbeExitCode = last.ExitCode
			pkt.ProbeDurationMS = last.DurationMS
			pkt.ProbeSummary = last.Summary
			pkt.ProbeEvidencePath = last.EvidencePath
			if !last.Success {
				if last.FailureClass == alarms.ProbeFailureAuth {
					pkt.ProbeFailureClass = alarms.ProbeFailureAuth
					pkt.ProbeGuidance = last.Guidance
				} else if last.FailureClass == "" && alarms.ClassifyProbeAuth(last.Trigger, last.Summary).FailureClass == alarms.ProbeFailureAuth {
					pkt.ProbeFailureClass = alarms.ProbeFailureAuth
				}
				if pkt.ProbeFailureClass == alarms.ProbeFailureAuth && pkt.ProbeGuidance == "" {
					pkt.ProbeGuidance = alarms.ClassifyProbeAuth(last.Trigger, last.Summary).GuidanceForBackend(closedBackend)
				}
			}
		}

		if activeAlarms, err := alarms.Read(r, now, nil); err == nil {
			seenItems := map[string]bool{}
			for _, a := range activeAlarms {
				if a.Backend != closedBackend {
					continue
				}
				for _, it := range a.Items {
					if it != "" && !seenItems[it] {
						seenItems[it] = true
						pkt.HeldItems = append(pkt.HeldItems, it)
					}
				}
				if pkt.ClosingCause == "" && a.Cause != "" {
					pkt.ClosingCause = a.Cause
				}
			}
			sort.Strings(pkt.HeldItems)
		}

		if pkt.LinkedItemID == "" && alertID != "" {
			if watch.HasSidecar(r.StorePath()) {
				_ = watch.ReadSidecarOrStore(context.Background(), r.StorePath(), nil, func(q watch.StateQuerier) error {
					rows, qErr := q.Query(`SELECT item_id FROM alert_item_links WHERE alert_id = ? ORDER BY rowid DESC`, alertID)
					if qErr != nil {
						return qErr
					}
					defer rows.Close()
					for rows.Next() {
						var cand string
						if err := rows.Scan(&cand); err != nil {
							return err
						}
						var state string
						if err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, cand).Scan(&state); err == nil {
							switch state {
							case "landed", "closed", "abandoned", "deleted", "resolved-elsewhere":
							default:
								pkt.LinkedItemID = cand
								return nil
							}
						}
					}
					return rows.Err()
				})
			} else {
				var linked string
				if qErr := r.QueryRow(`SELECT l.item_id FROM alert_item_links l JOIN items i ON i.item_id = l.item_id
					WHERE l.alert_id = ? AND i.state NOT IN ('landed','closed','abandoned','deleted','resolved-elsewhere')
					ORDER BY l.rowid DESC LIMIT 1`, alertID).Scan(&linked); qErr == nil {
					pkt.LinkedItemID = linked
				}
			}
		}
	}

	blocked := SelfRepairBlockedSeats(p, closedBackend, shut)
	pkt.BlockedRepairSeats = blocked
	plan.BlockedRepairSeats = blocked
	if len(blocked) > 0 {
		detail := pkt.ProbeEvidencePath
		if detail == "" {
			detail = pkt.ProbeSummary
		}
		if detail == "" {
			detail = pkt.ClosingCause
		}
		if detail == "" {
			detail = "failed probe"
		}
		pkt.ActionNeeded = fmt.Sprintf(
			"self-repair on closed backend %s is blocked (seats: %s); inspect %s and reopen with tillr drain probe-backend --backend %s",
			closedBackend, strings.Join(blocked, ", "), detail, closedBackend,
		)
		if pkt.ProbeFailureClass == alarms.ProbeFailureAuth && pkt.ProbeGuidance != "" {
			pkt.ActionNeeded = pkt.ProbeGuidance + " " + pkt.ActionNeeded
		}
	}
	plan.Packet = pkt
	return plan, nil
}
