package drain

import (
	"context"
	"encoding/json"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

const nodeAnswerConsumedKind = "drain.node-answer-consumed"

type consumedNodeAnswer struct {
	ItemID  string `json:"item_id"`
	Attempt int    `json:"attempt"`
	NodeID  string `json:"node_id"`
	RunID   string `json:"run_id"`
	Footer  string `json:"footer"`
}

// consumeUnreadNodeAnswers promotes a legacy blocked row whose durable report already
// contains a readable done footer. Older settlement versions could record the row as
// blocked before footer parsing learned Markdown emphasis; the answer itself is final,
// so the next planning pass consumes it instead of requiring an operator retry.
func (l *Loop) consumeUnreadNodeAnswers(ctx context.Context, s *store.Store) (int, error) {
	var consumed int
	if s == nil {
		return 0, nil
	}
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT n.item_id,n.attempt,n.node_id,n.run_id,COALESCE(r.artifact_refs,'[]')
 FROM node_runs n JOIN runs r ON r.run_id=n.run_id JOIN items i ON i.item_id=n.item_id
 WHERE n.outcome='blocked' AND i.state != 'landed'
   AND n.attempt=(SELECT MAX(attempt) FROM node_runs WHERE item_id=n.item_id)
 ORDER BY n.item_id,n.node_id`)
		if err != nil {
			return err
		}
		var answers []struct {
			answer consumedNodeAnswer
			report string
		}
		for rows.Next() {
			var a consumedNodeAnswer
			var refs string
			if err := rows.Scan(&a.ItemID, &a.Attempt, &a.NodeID, &a.RunID, &refs); err != nil {
				rows.Close()
				return err
			}
			var artifacts []run.ArtifactRef
			if refs == "" || json.Unmarshal([]byte(refs), &artifacts) != nil {
				continue
			}
			answers = append(answers, struct {
				answer consumedNodeAnswer
				report string
			}{answer: a, report: logTail(artifacts)})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		consumedItems := map[string]bool{}
		unreadHolds := map[string]string{}
		for _, candidate := range answers {
			a := candidate.answer
			if _, checked := unreadHolds[a.ItemID]; !checked {
				hold, err := unreadAnswerHold(tx.Reader(), a.ItemID)
				if err != nil {
					return err
				}
				unreadHolds[a.ItemID] = hold
			}
			a.Footer = reportFooter(candidate.report)
			if a.Footer != "done" || unreadHolds[a.ItemID] != ReasonNodeAnswerUnread+": "+a.NodeID {
				continue
			}
			res, err := tx.Exec(`UPDATE node_runs SET outcome='passed' WHERE item_id=? AND attempt=? AND node_id=? AND run_id=? AND outcome='blocked'`, a.ItemID, a.Attempt, a.NodeID, a.RunID)
			if err != nil {
				return err
			}
			changed, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if changed == 0 {
				continue
			}
			if err := appendEffect(tx, nodeAnswerConsumedKind, a.RunID, a, l.cfg.Now().UTC()); err != nil {
				return err
			}
			consumed++
			consumedItems[a.ItemID] = true
		}
		works, err := readPending(tx.Reader())
		if err != nil {
			return err
		}
		for itemID := range consumedItems {
			if work := works[itemID]; work != nil && !work.Done {
				continue
			}
			var latest string
			if err := tx.QueryRow(`SELECT run_id FROM runs WHERE item_id=? AND state IN ('exited','failed-to-start','timed-out') ORDER BY started_at DESC,event_seq DESC,rowid DESC LIMIT 1`, itemID).Scan(&latest); err != nil {
				return err
			}
			var already bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM retries WHERE item_id=? AND supersedes_run_id=?)`, itemID, latest).Scan(&already); err != nil {
				return err
			}
			if already {
				continue
			}
			if _, err := AuthorizeRetry(ctx, tx, RetryRequest{
				ItemID: itemID, RunID: latest, By: "drain:auto-node-answer",
				Why: "automatic consumption of a recorded node answer", At: l.cfg.Now(),
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return consumed, err
}
