package watch

import (
	"context"
	"database/sql"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// autoSettleInvestigated plans the evaluator's settlement of resolved episodes
// that were investigated and whose governing fix item has landed (D-TW-AF5).
// Episodes that are not investigated, have no linked fix item, or whose item
// is not in landed or resolved-elsewhere are never touched (R-AW1, OQ-TWAF2).
func (changes *episodeChanges) autoSettleInvestigated(rd StateQuerier, storeRd *store.Reader, now time.Time) error {
	hasSettle, err := hasSettlementColumns(rd)
	if err != nil || !hasSettle {
		return err
	}
	hasTracking, err := alertEpisodesHasColumn(rd, "tracking_item_id")
	if err != nil {
		return err
	}
	hasLinks, err := tableExists(rd, "alert_item_links")
	if err != nil {
		return err
	}
	trackExpr := `''`
	if hasTracking {
		trackExpr = `COALESCE(tracking_item_id, '')`
	}
	rows, err := rd.Query(`SELECT alert_id, rule_id, subject_key, severity, last_observed_seq, ` + trackExpr + ` FROM alert_episodes WHERE state='resolved' AND settlement_state='investigated'`)
	if err != nil {
		return err
	}
	type cand struct {
		id, ruleID, key, severity, tracking string
		lastObs                             int64
	}
	var cands []cand
	for rows.Next() {
		var c cand
		if err := rows.Scan(&c.id, &c.ruleID, &c.key, &c.severity, &c.lastObs, &c.tracking); err != nil {
			rows.Close()
			return err
		}
		cands = append(cands, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	type governed struct {
		cand
		itemID, relation string
	}
	var gov []governed
	var ids []string
	for _, c := range cands {
		itemID, relation := c.tracking, ""
		if hasLinks {
			if itemID != "" {
				_ = rd.QueryRow(`SELECT relation FROM alert_item_links WHERE alert_id=? AND item_id=?`, c.id, itemID).Scan(&relation)
			} else {
				err := rd.QueryRow(`SELECT item_id, relation FROM alert_item_links WHERE alert_id=? AND relation IN ('filed','fix-fault','fix-rule') ORDER BY linked_at DESC, event_seq DESC LIMIT 1`, c.id).Scan(&itemID, &relation)
				if err != nil && err != sql.ErrNoRows {
					return err
				}
			}
		}
		if itemID == "" {
			continue
		}
		gov = append(gov, governed{c, itemID, relation})
		ids = append(ids, itemID)
	}
	if len(gov) == 0 {
		return nil
	}
	lookup, err := newStoreItemTerminal(storeRd, nil, ids)
	if err != nil || !lookup.ready {
		return err
	}
	for _, g := range gov {
		c, itemID, relation := g.cand, g.itemID, g.relation
		state, ok, err := lookup.stateOf(itemID)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		outcome := "fix-fault"
		if state == "resolved-elsewhere" {
			outcome = OutcomeExternalFix
		} else if relation == "fix-rule" {
			outcome = "fix-rule"
		}
		settleRes, stepErr := Step(context.Background(), StateResolved, EventSettle, SettleInput{
			AlertID:         c.id,
			By:              "evaluator",
			Outcome:         outcome,
			ItemID:          itemID,
			ItemState:       state,
			SettlementState: "investigated",
			AutoSettle:      true,
		}, episodeHandlers{})
		if stepErr != nil {
			continue
		}
		settleOut := settleRes.Output.(SettleOutput)
		settledSeq := max(c.lastObs, lookup.seqOf(itemID))
		receiver := "foreground"
		_ = rd.QueryRow(`SELECT COALESCE(json_extract(payload, '$.receiver'), '') FROM `+noticeTables(rd).Events+` WHERE kind = ? AND object_id = ? ORDER BY seq DESC LIMIT 1`, openedKind, c.id).Scan(&receiver)
		if receiver == "" {
			receiver = "foreground"
		}
		r := Rule{ID: c.ruleID, Severity: c.severity, Delivery: Delivery{Receiver: receiver}}
		body := map[string]any{
			"by":          "evaluator",
			"outcome":     settleOut.Outcome,
			"item_id":     itemID,
			"item_state":  state,
			"settled_seq": settledSeq,
		}
		id := c.id
		nowMS := now.UnixMilli()
		if err := changes.transition(r, c.key, id, settledKind, now, body, func(tx StateWriter) error {
			_, err := tx.Exec(`UPDATE alert_episodes SET settlement_state=?,outcome=?,settled_by='evaluator',settled_at=?,settled_seq=? WHERE alert_id=? AND state='resolved' AND settlement_state='investigated'`, settleOut.SettlementState, settleOut.Outcome, nowMS, settledSeq, id)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}
