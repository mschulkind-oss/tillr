package alertroute

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// consumerItemRuleIDs names shipped core rules whose subject is an item the
// operated repository already owns. A consumer repository defers these to its own
// triage seat rather than refusing them under D-OD8, which covers only rules that
// point at tillr code.
var consumerItemRuleIDs = map[string]bool{
	"drain-item-fifth-attempt":         true,
	"drain-repeated-verifier-refusals": true,
	"fast-gate-run-slow":               true,
	"fast-gate-median-slow":            true,
}

var consumerCoreRulePathIDs = map[string]bool{
	"fast-gate-run-slow":    true,
	"fast-gate-median-slow": true,
}

// AutoItemDedupKey returns the canonical dedup_key for an auto-item watch alert.
func AutoItemDedupKey(ruleID, subjectKey string) string {
	return "watch:" + ruleID + ":" + subjectKey
}

// AutoItemOptions configures RouteAutoItems.
type AutoItemOptions struct {
	ConsumerRepo bool
	Rules        []watch.Rule
	Evaluator    *watch.Evaluator
}

// AutoItemResult summarizes one RouteAutoItems pass.
type AutoItemResult struct {
	Linked    []Filed
	Filed     []Filed
	Escalated []string
	Deferred  []string
}

// RouteAutoItems processes open unlinked auto-item episodes on a drain pass:
//   - Consumer-repo core/shipped rules are refused and promoted to Rung 2 escalate (D-OD8).
//   - Episodes matching an existing non-terminal item (by watch:<rule_id>:<subject_key>
//     or slow-check-<slug> for D-TB6 drift rules) link and append evidence without settling.
//   - Deterministic rules with a structured template file directly via item.FileRequest
//     with --dedup-key and link without settling (OQ-WO1, D-TW-AF2, D-TW-AF5).
//   - Diagnostic rules without a template are left open/unlinked for SeatTriage dispatch.
//   - Any store failure leaves the alert open and unlinked (never quiet or settled).
func RouteAutoItems(ctx context.Context, s *store.Store, now time.Time, opts AutoItemOptions) (AutoItemResult, error) {
	var res AutoItemResult
	if s == nil || ctx.Err() != nil {
		return res, ctx.Err()
	}

	rulesByID := make(map[string]watch.Rule)
	ruleIDs := make(map[string]bool)
	for _, r := range opts.Rules {
		if r.Enabled && r.Delivery.Remediation == watch.RemediationAutoItem {
			rulesByID[r.ID] = r
			ruleIDs[r.ID] = true
		}
	}
	if len(ruleIDs) == 0 {
		return res, nil
	}

	var eligible []watch.EligibleTriageEpisode
	unlinked := make(map[string]bool)
	readEpisodes := func(q watch.StateQuerier) error {
		var err error
		eligible, err = watch.ReadEligibleTriageEpisodes(q, ruleIDs)
		if err != nil {
			return err
		}
		for _, ep := range eligible {
			if ep.State != "open" || ep.TrackingItemID != "" {
				continue
			}
			links, lErr := watch.LinkedItemsForAlert(q, ep.AlertID)
			if lErr != nil {
				return lErr
			}
			hasFixLink := false
			for _, l := range links {
				if l.Relation == "filed" || l.Relation == "fix-fault" || l.Relation == "fix-rule" {
					hasFixLink = true
					break
				}
			}
			if !hasFixLink {
				unlinked[ep.AlertID] = true
			}
		}
		return nil
	}

	if watch.HasSidecar(s.Path()) {
		if err := watch.ReadSidecarOrStore(ctx, s.Path(), nil, readEpisodes); err != nil {
			return res, err
		}
	} else {
		if err := s.ReadTx(ctx, func(rd *store.Reader) error {
			return readEpisodes(rd)
		}); err != nil {
			return res, err
		}
	}

	var openUnlinked []watch.EligibleTriageEpisode
	for _, ep := range eligible {
		if unlinked[ep.AlertID] {
			openUnlinked = append(openUnlinked, ep)
		}
	}
	if len(openUnlinked) == 0 {
		return res, nil
	}

	var eval watch.Evaluator
	if opts.Evaluator != nil {
		eval = *opts.Evaluator
	} else if watch.HasSidecar(s.Path()) {
		st, sc, err := watch.OpenSidecar(ctx, s.Path())
		if err != nil {
			return res, err
		}
		defer st.Close()
		defer sc.Close()
		eval = watch.Evaluator{State: st, Store: s, Rules: opts.Rules, Clock: func() time.Time { return now }}
	} else {
		eval = watch.Evaluator{Store: s, Rules: opts.Rules, Clock: func() time.Time { return now }}
	}

	var firstErr error
	for _, ep := range openUnlinked {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		r := rulesByID[ep.RuleID]

		// 1. Reuse an existing non-terminal item matching dedup_key or slow-check-<slug>.
		dedupKey := AutoItemDedupKey(ep.RuleID, ep.SubjectKey)
		existingID, err := findOpenAutoItem(ctx, s, ep.RuleID, ep.SubjectKey, dedupKey)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		evidence := buildAutoItemEvidence(ep)
		if existingID != "" {
			if err := appendAutoItemEvidence(ctx, s, existingID, ep.AlertID, evidence); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if err := eval.LinkAutoItem(ctx, ep.AlertID, watch.AutoItemLinkOptions{
				ItemID:      existingID,
				LinkKind:    "linked",
				OutcomeKind: "fix-fault",
				By:          "tillr-drain",
				Finding:     evidence,
				Note:        evidence,
			}); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			res.Linked = append(res.Linked, Filed{AlertID: ep.AlertID, ItemID: existingID})
			continue
		}

		// 2. An alert on an item that is already waiting for another open item is
		// evidence for that blocker, not a request for another queue item.
		blockerID, err := findOpenEpisodeBlocker(ctx, s, ep)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if blockerID != "" {
			if err := appendAutoItemEvidence(ctx, s, blockerID, ep.AlertID, evidence); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if err := eval.LinkAutoItem(ctx, ep.AlertID, watch.AutoItemLinkOptions{
				ItemID:      blockerID,
				LinkKind:    "linked",
				OutcomeKind: "fix-fault",
				By:          "tillr-drain",
				Finding:     evidence,
				Note:        evidence,
			}); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			res.Linked = append(res.Linked, Filed{AlertID: ep.AlertID, ItemID: blockerID})
			continue
		}

		// 3. Consumer-repo guard (D-OD8): refuse to file unbuildable tillr code items.
		if opts.ConsumerRepo && isConsumerCoreRule(r) && !consumerItemRuleIDs[ep.RuleID] {
			remedyCmd := consumerRemedyCommand(ep, s.Path())
			reason := fmt.Sprintf("consumer repository lacks tillr source for core rule %s (%s); refusing to file unbuildable tillr code item (D-OD8)", ep.RuleID, ep.SubjectKey)
			if _, err := eval.PromoteAutoItemConsumerEscalation(ctx, ep.AlertID, reason, remedyCmd); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			res.Escalated = append(res.Escalated, ep.AlertID)
			continue
		}

		// 4. Deterministic rule with structured template: file directly via FileRequest.
		if r.Delivery.Template != nil {
			itemID, err := fileAutoItemFromTemplate(ctx, s, ep, r.Delivery.Template, dedupKey, now)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if err := eval.LinkAutoItem(ctx, ep.AlertID, watch.AutoItemLinkOptions{
				ItemID:      itemID,
				LinkKind:    "filed",
				OutcomeKind: "fix-fault",
				By:          "tillr-drain",
				Finding:     evidence,
				Note:        evidence,
			}); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			res.Filed = append(res.Filed, Filed{AlertID: ep.AlertID, ItemID: itemID})
			continue
		}

		// 4. Diagnostic rule without structured template: leave open/unlinked for SeatTriage.
		res.Deferred = append(res.Deferred, ep.AlertID)
	}
	return res, firstErr
}

func isSlowCheckDriftRule(ruleID string) bool {
	return ruleID == "fast-gate-run-slow" || ruleID == "fast-gate-median-slow"
}

func slowCheckBaseID(checkID string) string {
	slug := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '.', r == '-', r == '_':
			return r
		default:
			return '-'
		}
	}, strings.TrimSpace(checkID))
	slug = strings.Trim(slug, "-")
	if slug == "" {
		slug = "check"
	}
	return "slow-check-" + slug
}

func episodeItemIDs(ep watch.EligibleTriageEpisode) []string {
	var ids []string
	add := func(raw string) {
		id := strings.TrimSpace(raw)
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	add(ep.TrackingItemID)
	add(ep.SubjectKey)
	if strings.TrimSpace(ep.VariablesJSON) != "" && ep.VariablesJSON != "{}" {
		var vars map[string]any
		if json.Unmarshal([]byte(ep.VariablesJSON), &vars) == nil {
			for _, key := range []string{"item_id", "tracking_item_id", "subject"} {
				if value, ok := vars[key].(string); ok {
					add(value)
				}
			}
		}
	}
	return ids
}

func findOpenEpisodeBlocker(ctx context.Context, s *store.Store, ep watch.EligibleTriageEpisode) (string, error) {
	var blockerID string
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		for _, subjectID := range episodeItemIDs(ep) {
			var exists bool
			if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM items WHERE item_id = ?)`, subjectID).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				continue
			}
			waiting, _, err := item.ReadWaitingOn(r, subjectID)
			if err != nil {
				return err
			}
			if waiting == nil || !strings.HasPrefix(waiting.Waiter, "item:") {
				continue
			}
			candidate := strings.TrimSpace(strings.TrimPrefix(waiting.Waiter, "item:"))
			if candidate == "" || candidate == subjectID {
				continue
			}
			var state string
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, candidate).Scan(&state); err == sql.ErrNoRows {
				continue
			} else if err != nil {
				return err
			}
			if !declared.Parsed.IsFinished(state) {
				blockerID = candidate
				return nil
			}
		}
		return nil
	})
	return blockerID, err
}

func findOpenAutoItem(ctx context.Context, s *store.Store, ruleID, subjectKey, dedupKey string) (string, error) {
	var foundID string
	err := s.ReadTx(ctx, func(rd *store.Reader) error {
		declared, err := definition.ForReader(rd)
		if err != nil {
			return err
		}
		rows, err := rd.Query(`SELECT rw.item_id, i.state FROM request_words rw JOIN items i USING(item_id) WHERE rw.dedup_key = ? ORDER BY i.updated_at ASC, rw.item_id ASC`, dedupKey)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, state string
			if err := rows.Scan(&id, &state); err != nil {
				rows.Close()
				return err
			}
			if !declared.Parsed.IsFinished(state) {
				foundID = id
				rows.Close()
				return nil
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		if isSlowCheckDriftRule(ruleID) {
			baseID := slowCheckBaseID(subjectKey)
			sRows, err := rd.Query(`SELECT item_id, state FROM items WHERE item_id = ? OR item_id GLOB ? ORDER BY item_id ASC`,
				baseID, baseID+"-[0-9]*")
			if err != nil {
				return err
			}
			defer sRows.Close()
			for sRows.Next() {
				var id, state string
				if err := sRows.Scan(&id, &state); err != nil {
					return err
				}
				if !declared.Parsed.IsFinished(state) {
					foundID = id
					return nil
				}
			}
			return sRows.Err()
		}
		return nil
	})
	return foundID, err
}

func appendAutoItemEvidence(ctx context.Context, s *store.Store, itemID, alertID, evidence string) error {
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		var words string
		err := tx.Reader().QueryRow(`SELECT words FROM request_words WHERE item_id = ?`, itemID).Scan(&words)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		if strings.Contains(words, alertID) {
			return nil
		}
		updated := strings.TrimRight(words, "\n") + "\n\n--- Watch alert evidence (" + alertID + ") ---\n" + evidence + "\n"
		_, err = tx.Exec(`UPDATE request_words SET words = ? WHERE item_id = ?`, updated, itemID)
		return err
	})
}

func fileAutoItemFromTemplate(ctx context.Context, s *store.Store, ep watch.EligibleTriageEpisode, tmpl *watch.AutoItemTemplate, dedupKey string, now time.Time) (string, error) {
	title, words, criteria := expandAutoItemTemplate(tmpl, ep)
	seat := strings.TrimSpace(tmpl.Seat)
	if seat == "" {
		seat = item.SeatBuild
	}
	workflow := strings.TrimSpace(tmpl.Workflow)
	if workflow == "" {
		workflow = item.SingleWorkerWorkflow
	}
	ordinary := true
	if tmpl.Ordinary != nil {
		ordinary = *tmpl.Ordinary
	}
	var itemID string
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		topics, err := AlertTopics(tx.Reader(), ep.SubjectKey, ep.RuleID)
		if err != nil {
			return err
		}
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:        []byte(words),
			Title:        title,
			Seat:         seat,
			Workflow:     workflow,
			Paths:        tmpl.Paths,
			Topics:       topics,
			Criteria:     criteria,
			FiledBy:      "tillr-drain",
			DedupKey:     dedupKey,
			IntakeSource: item.IntakeSourceAlertTriage,
			Ordinary:     ordinary,
			Destination:  item.Destination{To: "last"},
			At:           now.UTC(),
			By:           "tillr-drain",
			Via:          "tillr-drain",
		})
		if err != nil {
			return err
		}
		var payload struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return err
		}
		itemID = payload.ItemID
		return nil
	})
	return itemID, err
}

func expandAutoItemTemplate(tmpl *watch.AutoItemTemplate, ep watch.EligibleTriageEpisode) (string, string, []string) {
	var b watch.Bundle
	if ep.BundleJSON != "" {
		_ = json.Unmarshal([]byte(ep.BundleJSON), &b)
	}
	repl := strings.NewReplacer(
		"{{alert_id}}", ep.AlertID,
		"{{rule_id}}", ep.RuleID,
		"{{subject}}", ep.SubjectKey,
		"{{severity}}", ep.Severity,
		"{{summary}}", strings.TrimSpace(b.Guidance.Summary),
	)
	title := repl.Replace(tmpl.Title)
	words := repl.Replace(tmpl.Words)
	var criteria []string
	if len(tmpl.Criteria) > 0 {
		criteria = make([]string, len(tmpl.Criteria))
		for i, c := range tmpl.Criteria {
			criteria[i] = repl.Replace(c)
		}
	}
	return title, words, criteria
}

func buildAutoItemEvidence(ep watch.EligibleTriageEpisode) string {
	var b watch.Bundle
	if ep.BundleJSON != "" {
		_ = json.Unmarshal([]byte(ep.BundleJSON), &b)
	}
	summary := strings.TrimSpace(b.Guidance.Summary)
	if summary != "" {
		return fmt.Sprintf("alert %s (rule %s, subject %s, severity %s, observations %d): %s",
			ep.AlertID, ep.RuleID, ep.SubjectKey, ep.Severity, ep.ObservationCount, summary)
	}
	return fmt.Sprintf("alert %s (rule %s, subject %s, severity %s, observations %d)",
		ep.AlertID, ep.RuleID, ep.SubjectKey, ep.Severity, ep.ObservationCount)
}

func consumerRemedyCommand(ep watch.EligibleTriageEpisode, storePath string) string {
	if ep.VariablesJSON != "" && ep.VariablesJSON != "{}" {
		var vars map[string]string
		if json.Unmarshal([]byte(ep.VariablesJSON), &vars) == nil {
			if cmd := strings.TrimSpace(vars["remedy"]); cmd != "" {
				return cmd
			}
		}
	}
	var b watch.Bundle
	if ep.BundleJSON != "" {
		_ = json.Unmarshal([]byte(ep.BundleJSON), &b)
		if len(b.Guidance.Do) > 0 {
			if cmd := strings.TrimSpace(b.Guidance.Do[0]); cmd != "" && strings.HasPrefix(cmd, "tillr ") {
				return cmd
			}
		}
	}
	if storePath == "" {
		storePath = ".tillr/state.db"
	}
	return fmt.Sprintf("tillr watch status --store %s --unsettled && tillr operator brief --json --store %s", storePath, storePath)
}
