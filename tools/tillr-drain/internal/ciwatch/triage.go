package ciwatch

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// RuleWatchUnavailable is the shipped watch rule opened on drain.ci-probe-error.
const RuleWatchUnavailable = "ci-watch-unavailable"

// TriageContext builds hosted-CI correlation context for SeatTriage briefs on
// ci-run-failed and ci-watch-unavailable episodes (OQ-CI2, OQ-CI3, D-CI6).
func TriageContext(r *store.Reader, ciCfg settings.CI, ruleID, subjectKey, alertID, storePath string) string {
	if r == nil {
		return ""
	}
	switch ruleID {
	case RuleRunFailed:
		return runFailedTriageContext(r, ciCfg, subjectKey, alertID, storePath)
	case RuleWatchUnavailable:
		return probeUnavailableTriageContext(r, subjectKey, alertID)
	default:
		return ""
	}
}

func runFailedTriageContext(r *store.Reader, ciCfg settings.CI, subjectKey, alertID, storePath string) string {
	parts := strings.Split(subjectKey, "/")
	if len(parts) != 3 {
		return ""
	}
	target := unescapeSubjectPart(parts[0])
	workflow := unescapeSubjectPart(parts[1])
	sig := unescapeSubjectPart(parts[2])

	p, err := newestFailure(r, target, func(c CIRunPayload) bool {
		return c.Workflow == workflow && c.FailureSignature == sig
	})
	if err != nil || p == nil {
		return ""
	}

	targetCfg := findTarget(ciCfg, target)
	deliveryRef := strings.TrimSpace(p.DeliveryRef)
	if deliveryRef == "" {
		deliveryRef = strings.TrimSpace(targetCfg.DeliveryRef)
	}
	repairPriority := targetCfg.EffectiveRepairPriority()
	dedupKey := DedupKey(target, workflow, sig)

	var b strings.Builder
	b.WriteString("### Hosted CI failure context\n\n")
	fmt.Fprintf(&b, "- **target:** %s\n", p.Target)
	fmt.Fprintf(&b, "- **workflow:** %s\n", p.Workflow)
	fmt.Fprintf(&b, "- **commit_sha:** %s\n", p.CommitSHA)
	fmt.Fprintf(&b, "- **run_id:** %s\n", p.RunID)
	fmt.Fprintf(&b, "- **conclusion:** %s\n", p.Conclusion)
	fmt.Fprintf(&b, "- **failure_signature:** %s\n", p.FailureSignature)
	if p.FailingJob != "" || p.FailingStep != "" {
		fmt.Fprintf(&b, "- **failing_job_step:** %s / %s\n", p.FailingJob, p.FailingStep)
	}
	if p.URL != "" {
		fmt.Fprintf(&b, "- **url:** %s\n", p.URL)
	}
	if p.LogPath != "" {
		fmt.Fprintf(&b, "- **log_path:** %s\n", p.LogPath)
	}
	if deliveryRef != "" {
		fmt.Fprintf(&b, "- **delivery_ref:** %s\n", deliveryRef)
	}
	fmt.Fprintf(&b, "- **repair_priority:** %s\n", repairPriority)
	if p.FailureSummary != "" {
		fmt.Fprintf(&b, "- **failure_summary:** %s\n", p.FailureSummary)
	}

	b.WriteString("\n### Hosted CI triage actions (OQ-CI1, OQ-CI2, OQ-CI3)\n\n")
	b.WriteString("- Inspect `log_path` above and compare the hosted environment with the local proof. Never revert the commit or hold `refs/tillr/green`, rolls, or pushes.\n")

	storeArg := ""
	if storePath != "" {
		storeArg = " --store " + storePath
	}
	priorityArg := ""
	if repairPriority == "ordinary" {
		priorityArg = " --ordinary"
	} else if repairPriority == "express" {
		priorityArg = " --express"
	}
	deliveryNote := ""
	if deliveryRef != "" {
		deliveryNote = fmt.Sprintf(" (include `delivery_ref=%s` in the request words so the repair targets that ref)", deliveryRef)
	}
	fmt.Fprintf(&b, "- For an in-repository code, test, workflow, or gate-parity defect: link an existing open item (`linked`) or file one deduplicated `fix-fault` request (`tillr item request%s --filed-by tillr-triage --alert %s --dedup-key %s%s`)%s and record `filed`.\n",
		storeArg, alertID, dedupKey, priorityArg, deliveryNote)
	b.WriteString("- For an external host, runner image, billing/quota, or credential fault: record `escalated` (`--escalate-to operator-session` or `owner`) rather than filing a code-repair item.\n")
	return b.String()
}

func probeUnavailableTriageContext(r *store.Reader, target, alertID string) string {
	rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? AND json_extract(payload,'$.target') = ? ORDER BY seq DESC LIMIT 1`, EventCIProbeError, target)
	if err != nil {
		return ""
	}
	defer rows.Close()
	if !rows.Next() {
		return ""
	}
	var raw string
	if err := rows.Scan(&raw); err != nil {
		return ""
	}
	var p CIProbeErrorPayload
	if json.Unmarshal([]byte(raw), &p) != nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("### Hosted CI probe-error context\n\n")
	fmt.Fprintf(&b, "- **target:** %s\n", p.Target)
	if p.CommitSHA != "" {
		fmt.Fprintf(&b, "- **commit_sha:** %s\n", p.CommitSHA)
	}
	fmt.Fprintf(&b, "- **exit_code:** %d\n", p.ExitCode)
	fmt.Fprintf(&b, "- **reason:** %s\n", p.Reason)
	if p.StderrExcerpt != "" {
		fmt.Fprintf(&b, "- **stderr_excerpt:** %s\n", p.StderrExcerpt)
	}
	b.WriteString("\n### Hosted CI probe-error triage actions\n\n")
	fmt.Fprintf(&b, "- For external network, host, or credential-broker failures: record `escalated` (`--escalate-to operator-session` or `owner`) for alert `%s`.\n", alertID)
	b.WriteString("- File a `fix-fault` request only if the repository's own probe adapter script is defective.\n")
	return b.String()
}

func findTarget(ciCfg settings.CI, name string) settings.CITarget {
	for _, t := range ciCfg.Targets {
		if t.Name == name {
			return t
		}
	}
	return settings.CITarget{Name: name}
}
