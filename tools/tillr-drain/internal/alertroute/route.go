package alertroute

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// MaxPerPass bounds how many items one pass files, so a burst of resolved alerts
// cannot flood the queue in one write; the rest follow on later passes.
const MaxPerPass = 10

// MaxEpisodesPerRule bounds the historical backfill: per rule, only the newest
// this many unrouted resolved episodes are considered on a pass, and all of them
// are linked to the rule's one investigation item. Older episodes stay unrouted.
const MaxEpisodesPerRule = 20

// DedupKey is the filing key for an alert's investigation item.
func DedupKey(alertID string) string { return "alert-investigate:" + alertID }

// Filed is one item filed (or found again by its dedup key) for an alert.
type Filed struct {
	AlertID string
	ItemID  string
}

// Options configures optional filtering for RouteWithOptions.
type Options struct {
	// SkipRules lists rule IDs to skip (for example, rules owned by a triage seat).
	SkipRules map[string]bool
	// ConsumerRepo reports whether the operated repository is a consumer
	// repository (not tillr's own source repository). Consumer repos fail
	// closed: only rules explicitly present in Rules that are not core or
	// shipped (i.e. defined in the repository's own config/tillr/watch/
	// and not core-scoped) are routed into the consumer's landing queue.
	ConsumerRepo bool
	// Rules holds the effective watch rules for the operated repository.
	Rules []watch.Rule
}

// Route files an investigation/fix item for every resolved uninvestigated alert
// without a linked item, skipping rules in skipRules (those a triage seat owns).
// Filing links the alert to the item, so the episode drops out of the next read;
// DedupKey makes a repeated filing return the same item.
func Route(ctx context.Context, s *store.Store, now time.Time, skipRules map[string]bool) ([]Filed, error) {
	return RouteWithOptions(ctx, s, now, Options{SkipRules: skipRules})
}

// RouteWithOptions files an investigation/fix item for every resolved uninvestigated
// alert without a linked item, applying opts.
func RouteWithOptions(ctx context.Context, s *store.Store, now time.Time, opts Options) ([]Filed, error) {
	skipRules := opts.SkipRules
	var allowedConsumerRules map[string]bool
	if opts.ConsumerRepo {
		skipRules = ConsumerCoreSkipRules(opts.Rules, skipRules)
		allowedConsumerRules = make(map[string]bool, len(opts.Rules))
		for _, r := range opts.Rules {
			if !isConsumerCoreRule(r) {
				allowedConsumerRules[r.ID] = true
			}
		}
	}
	var eps []watch.UnroutedEpisode
	if watch.HasSidecar(s.Path()) {
		if err := watch.ReadSidecarOrStore(ctx, s.Path(), nil, func(q watch.StateQuerier) error {
			var err error
			eps, err = watch.ReadUnroutedResolvedEpisodes(q)
			return err
		}); err != nil {
			return nil, err
		}
	} else if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		var err error
		eps, err = watch.ReadUnroutedResolvedEpisodes(rd)
		return err
	}); err != nil {
		return nil, err
	}
	// Group by rule, oldest first within a rule; keep rule order of first appearance.
	var order []string
	byRule := map[string][]watch.UnroutedEpisode{}
	for _, ep := range eps {
		if skipRules[ep.RuleID] {
			continue
		}
		if opts.ConsumerRepo && !allowedConsumerRules[ep.RuleID] {
			continue
		}
		if _, ok := byRule[ep.RuleID]; !ok {
			order = append(order, ep.RuleID)
		}
		byRule[ep.RuleID] = append(byRule[ep.RuleID], ep)
	}
	var out []Filed
	for _, rule := range order {
		if len(out) >= MaxPerPass {
			break
		}
		group := byRule[rule]
		if len(group) > MaxEpisodesPerRule {
			group = group[len(group)-MaxEpisodesPerRule:]
		}
		blocked, err := ruleHasBlockingItem(ctx, s, rule)
		if err != nil {
			return out, err
		}
		if blocked {
			continue
		}
		ep := group[len(group)-1]
		alerts := make([]string, len(group))
		for i, g := range group {
			alerts[i] = g.AlertID
		}
		var itemID string
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			topics, err := AlertTopics(tx.Reader(), ep.SubjectKey, ep.RuleID)
			if err != nil {
				return err
			}
			env, err := item.FileRequest(ctx, tx, item.RequestFiling{
				Words:        []byte(Words(ep)),
				Title:        fmt.Sprintf("Investigate resolved watch alert from rule %s", ep.RuleID),
				Seat:         item.SeatBuild,
				Workflow:     item.SingleWorkerWorkflow,
				Alerts:       alerts,
				Topics:       topics,
				FiledBy:      "tillr-alert-route",
				DedupKey:     DedupKey(ep.AlertID),
				IntakeSource: item.IntakeSourceAlertTriage,
				Ordinary:     true,
				Destination:  item.Destination{To: "last"},
				At:           now.UTC(),
				By:           "tillr-alert-route",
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
		if err != nil {
			return out, fmt.Errorf("alertroute: file item for alert %s: %w", ep.AlertID, err)
		}
		out = append(out, Filed{AlertID: ep.AlertID, ItemID: itemID})
	}
	return out, nil
}

// AlertTopics combines an alert subject item's stored tags with the alert rule family.
// A run subject is resolved to its item first; non-item subjects carry only the rule.
func AlertTopics(r *store.Reader, subject, ruleID string) ([]string, error) {
	itemID := subject
	if strings.HasPrefix(subject, "item-") {
		// Subject is already an item id.
	} else if subject != "" {
		_ = r.QueryRow(`SELECT COALESCE(item_id,'') FROM runs WHERE run_id = ?`, subject).Scan(&itemID)
	}
	var topics []string
	if strings.HasPrefix(itemID, "item-") {
		var err error
		topics, err = item.ItemTopics(r, itemID)
		if err != nil {
			return nil, err
		}
	}
	if ruleID != "" {
		topics = append(topics, ruleID)
	}
	return item.NormalizeTopics(topics)
}

// ConsumerCoreSkipRules returns a copy of base augmented with every rule ID in
// rules that is a tillr core or shipped rule not defined in the operated
// repository's config/tillr/watch/.
func ConsumerCoreSkipRules(rules []watch.Rule, base map[string]bool) map[string]bool {
	var out map[string]bool
	for k, v := range base {
		if v {
			if out == nil {
				out = make(map[string]bool, len(base))
			}
			out[k] = true
		}
	}
	for _, r := range rules {
		if isConsumerCoreRule(r) {
			if out == nil {
				out = make(map[string]bool)
			}
			out[r.ID] = true
		}
	}
	return out
}

func isConsumerCoreRule(r watch.Rule) bool {
	return (r.Origin() == watch.RuleSourceShipped || r.Scope == "core") && !consumerCoreRulePathIDs[r.ID]
}

// Words is the filed item's body. It asks the worker to find why the alert fired
// and fix the fault or the rule without touching the store (which is deny-listed
// in lane worktrees).
func Words(ep watch.UnroutedEpisode) string {
	return fmt.Sprintf(`Watch alert %s (rule %s, subject %s, severity %s) resolved without anyone investigating it.

Find why it fired, fix the fault or the rule if one is at fault, and record your root-cause finding and evidence in your final report. Do not touch .tillr/ or modify store state from the lane; the alert settles outside the lane once this item lands.
`, ep.AlertID, ep.RuleID, ep.SubjectKey, ep.Severity)
}

// ruleHasBlockingItem reports whether an item linked to any episode of the rule
// as filed or fix work blocks auto-filing: either an open item (at most one open
// investigation item per rule at a time) or an item explicitly closed by an
// operator, owner, or whale (do not immediately re-file after explicit closure).
func ruleHasBlockingItem(ctx context.Context, s *store.Store, rule string) (bool, error) {
	if watch.HasSidecar(s.Path()) {
		var itemIDs []string
		if err := watch.ReadSidecarOrStore(ctx, s.Path(), nil, func(q watch.StateQuerier) error {
			rows, err := q.Query(`SELECT DISTINCT l.item_id FROM alert_item_links l
				JOIN alert_episodes e ON e.alert_id = l.alert_id
				WHERE e.rule_id = ? AND l.relation IN ('filed', 'fix-fault', 'fix-rule')`, rule)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					return err
				}
				itemIDs = append(itemIDs, id)
			}
			return rows.Err()
		}); err != nil {
			return false, err
		}
		if len(itemIDs) == 0 {
			return false, nil
		}
		var blocked bool
		err := s.ReadTx(ctx, func(rd *store.Reader) error {
			for _, id := range itemIDs {
				var state, closedBy string
				if err := rd.QueryRow(`SELECT state, COALESCE(closed_by, '') FROM items WHERE item_id = ?`, id).Scan(&state, &closedBy); err == nil {
					if (state != "landed" && state != "closed" && state != "resolved-elsewhere") ||
						(state == "closed" && (strings.EqualFold(closedBy, "operator") || strings.EqualFold(closedBy, "operator-session") || strings.EqualFold(closedBy, "owner") || strings.EqualFold(closedBy, "whale"))) {
						blocked = true
						return nil
					}
				}
			}
			return nil
		})
		return blocked, err
	}
	var n int
	err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COUNT(*) FROM alert_item_links l
			JOIN alert_episodes e ON e.alert_id = l.alert_id
			JOIN items i ON i.item_id = l.item_id
			WHERE e.rule_id = ? AND l.relation IN ('filed', 'fix-fault', 'fix-rule')
			AND (
				i.state NOT IN ('landed', 'closed', 'resolved-elsewhere')
				OR (i.state = 'closed' AND LOWER(i.closed_by) IN ('operator', 'operator-session', 'owner', 'whale'))
			)`, rule).Scan(&n)
	})
	return n > 0, err
}
