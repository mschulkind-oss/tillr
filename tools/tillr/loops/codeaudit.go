package loops

import (
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

const (
	// CodeAuditLoopID is the loop that audits each batch of landed trunk commits.
	CodeAuditLoopID = "code-audit"

	// CodeAuditFiled, CodeAuditDuplicate, and CodeAuditOverflow are the three
	// dispositions a routing receipt can give one code-audit finding.
	CodeAuditFiled     = "filed"
	CodeAuditDuplicate = "duplicate"
	CodeAuditOverflow  = "overflow"
)

// CodeAuditFindingFields are the fields every code-audit finding must carry.
var CodeAuditFindingFields = []string{"dedupe_key", "title", "failure_mode", "evidence", "affected_invariant", "acceptance"}

// CodeAuditConfig bounds one detached code-audit session.
type CodeAuditConfig struct {
	SelfFileCap int    `json:"self_file_cap"`
	WallBudget  string `json:"wall_budget"`
}

// Validate checks the filing cap and wall budget.
func (c CodeAuditConfig) Validate() error {
	if c.SelfFileCap <= 0 {
		return fmt.Errorf("self_file_cap must be positive, got %d", c.SelfFileCap)
	}
	d, err := time.ParseDuration(c.WallBudget)
	if err != nil {
		return fmt.Errorf("wall_budget %q: %w", c.WallBudget, err)
	}
	if d <= 0 {
		return fmt.Errorf("wall_budget must be positive, got %s", c.WallBudget)
	}
	return nil
}

// evalCodeAuditChecks refuses to close a code-audit cycle unless its evidence covers
// the range frozen at reservation and routes every finding within the filing cap.
func evalCodeAuditChecks(r *store.Reader, cycle Cycle, trigger map[string]any, latest map[string]map[string]any) []CheckpointFailure {
	var out []CheckpointFailure
	fail := func(id, reason, hint string) {
		out = append(out, CheckpointFailure{ID: "code-audit." + id, Kind: "postcondition", Reason: reason, Hint: hint})
	}
	audited, hasRange := latest["audit_range"]
	packet, hasPacket := latest["findings_packet"]
	routing, hasRouting := latest["routing_receipts"]
	if !hasRange || !hasPacket || !hasRouting {
		fail("evidence-missing", "audit_range, findings_packet, and routing_receipts must all be recorded",
			"record each code-audit evidence kind before close")
		return out
	}
	for _, field := range []string{"last_audited_sha", "target_sha"} {
		if want := receiptString(trigger, field); want == "" || receiptString(audited, field) != want {
			fail("range", fmt.Sprintf("audit_range.%s %q differs from the reserved %q", field, receiptString(audited, field), want),
				"audit exactly the range frozen when the cycle was reserved")
		}
	}
	findings, ok := packet["findings"].([]any)
	if !ok {
		fail("findings-shape", "findings_packet.findings must be an array", "record an empty array when there are no findings")
		return out
	}
	receipts, ok := routing["receipts"].([]any)
	if !ok {
		fail("receipts-shape", "routing_receipts.receipts must be an array", "record receipts as a JSON array")
		return out
	}
	prior, ok := nonNegativeInt(routing["prior_filed"])
	if !ok {
		fail("prior-filed", "routing_receipts.prior_filed must be a non-negative integer",
			"record how many items earlier attempts filed for this unaudited range")
		return out
	}

	outcome := receiptString(packet, "outcome")
	switch {
	case outcome != "findings-routed" && outcome != "no-change":
		fail("outcome", fmt.Sprintf("findings_packet.outcome %q must be findings-routed or no-change", outcome),
			"record one of the two outcomes")
	case outcome == "no-change" && len(findings) > 0:
		fail("no-change-findings", "outcome no-change must not carry findings", "route the findings or record an empty packet")
	case outcome == "no-change" && receiptString(packet, "no_change_reason") == "":
		fail("no-change-reason", "outcome no-change requires a non-empty no_change_reason", "say why the range has no actionable bug")
	case outcome == "findings-routed" && len(findings) == 0:
		fail("findings-empty", "outcome findings-routed requires at least one finding", "record outcome no-change with a reason")
	}

	byKey := map[string]map[string]any{}
	filed, overflow := 0, 0
	for _, rc := range asObjects(receipts) {
		key := receiptString(rc, "dedupe_key")
		if _, dup := byKey[key]; dup {
			fail("receipt-duplicate", fmt.Sprintf("dedupe_key %q has more than one receipt", key), "record one receipt per finding")
		}
		byKey[key] = rc
		switch action := receiptString(rc, "action"); action {
		case CodeAuditFiled:
			filed++
			id := receiptString(rc, "item_id")
			var n int
			if !tableExists(r, "items") || r.QueryRow(`SELECT count(*) FROM items WHERE item_id = ?`, id).Scan(&n) != nil || n == 0 {
				fail("receipt-item", fmt.Sprintf("receipt %q names item %q, which is not in the store", key, id), "file the finding with tillr-item request")
			}
		case CodeAuditDuplicate:
			if receiptString(rc, "duplicate_of") == "" {
				fail("receipt-duplicate-of", fmt.Sprintf("duplicate receipt %q names nothing it duplicates", key), "record the matching item or commit")
			}
		case CodeAuditOverflow:
			overflow++
		default:
			fail("receipt-action", fmt.Sprintf("receipt %q has invalid action %q", key, action), "use filed, duplicate, or overflow")
		}
	}
	limit := cycle.Config.CodeAudit.SelfFileCap
	if filed+prior > limit {
		fail("filing-cap", fmt.Sprintf("%d new items were filed for this range, over the cap of %d", filed+prior, limit), "record findings past the cap as overflow")
	}
	if overflow > 0 && filed+prior < limit {
		fail("overflow", fmt.Sprintf("%d findings overflowed with only %d of %d filings used", overflow, filed+prior, limit), "file findings until the cap is reached")
	}

	seen := map[string]bool{}
	for i, raw := range findings {
		finding, ok := raw.(map[string]any)
		if !ok {
			fail("finding-shape", fmt.Sprintf("findings[%d] is not an object", i), "record each finding as a JSON object")
			continue
		}
		if missing := missingEvidenceFields(finding, CodeAuditFindingFields); len(missing) > 0 {
			fail("finding-fields", fmt.Sprintf("findings[%d] missing field(s): %s", i, strings.Join(missing, ", ")), "record every required finding field")
			continue
		}
		key := receiptString(finding, "dedupe_key")
		if seen[key] {
			fail("finding-duplicate", fmt.Sprintf("findings repeat dedupe_key %q", key), "merge findings with one cause")
		}
		seen[key] = true
		if byKey[key] == nil {
			fail("receipt-missing", fmt.Sprintf("finding %q has no routing receipt", key), "record whether it was filed, a duplicate, or overflow")
		}
	}
	for key := range byKey {
		if !seen[key] {
			fail("receipt-orphan", fmt.Sprintf("receipt %q matches no finding", key), "record receipts only for reported findings")
		}
	}
	return out
}
