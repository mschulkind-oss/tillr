package nodeanswer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// ConsumedKind is the event recorded for each consumed answer.
const ConsumedKind = "drain.node-answer-consumed"

// Consumed is ConsumedKind's payload.
type Consumed struct {
	ItemID  string `json:"item_id"`
	Attempt int    `json:"attempt"`
	NodeID  string `json:"node_id"`
	RunID   string `json:"run_id"`
	Footer  string `json:"footer"`
}

// Rules are the drain's own decisions about an item, supplied by the caller.
type Rules struct {
	// Finished reports whether the item is in any state its definition declares finished.
	Finished func(r *store.Reader, itemID string) (bool, error)
	// Hold returns the item's unread-answer hold, or "" when it has none.
	Hold func(r *store.Reader, itemID string) (string, error)
	// AuthorizeRetry records the retry that supersedes the item's latest finished run.
	AuthorizeRetry func(ctx context.Context, tx *store.Tx, itemID, runID string) error
}

// ConsumeUnread promotes each blocked node whose report already contains a readable done
// footer. The answer itself is final, so the next planning pass consumes it instead of
// requiring an operator retry. Finished items are left alone.
//
// An item that cannot be consumed is rolled back alone and passed to failed. The returned
// error is only for a failure that belongs to no single item: the candidates could not be
// listed, or ctx ended.
func ConsumeUnread(ctx context.Context, s *store.Store, now func() time.Time, rules Rules, failed func(itemID string, err error)) (int, error) {
	if s == nil {
		return 0, nil
	}
	items, err := readDoneAnswers(ctx, s)
	if err != nil {
		return 0, err
	}
	consumed := 0
	for _, answers := range items {
		itemID := answers[0].ItemID
		var ok bool
		err := s.WriteTx(ctx, func(tx *store.Tx) (err error) {
			ok, err = consumeItem(ctx, tx, itemID, answers, now().UTC(), rules)
			return err
		})
		if ctx.Err() != nil {
			return consumed, ctx.Err()
		}
		if err != nil {
			failed(itemID, err)
		} else if ok {
			consumed++
		}
	}
	return consumed, nil
}

// readDoneAnswers lists the blocked nodes of each item's latest attempt whose report reads
// done, grouped by item. Reports are read after the store snapshot is released.
func readDoneAnswers(ctx context.Context, s *store.Store) ([][]Consumed, error) {
	type candidate struct {
		answer Consumed
		refs   string
	}
	var candidates []candidate
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		candidates = nil
		rows, err := r.Query(`SELECT n.item_id,n.attempt,n.node_id,n.run_id,COALESCE(r.artifact_refs,'[]')
 FROM node_runs n JOIN runs r ON r.run_id=n.run_id JOIN items i ON i.item_id=n.item_id
 WHERE n.outcome='blocked'
   AND n.attempt=(SELECT MAX(attempt) FROM node_runs WHERE item_id=n.item_id)
 ORDER BY n.item_id,n.node_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c candidate
			if err := rows.Scan(&c.answer.ItemID, &c.answer.Attempt, &c.answer.NodeID, &c.answer.RunID, &c.refs); err != nil {
				return err
			}
			candidates = append(candidates, c)
		}
		return rows.Err()
	}); err != nil {
		return nil, err
	}
	var items [][]Consumed
	for _, c := range candidates {
		var artifacts []run.ArtifactRef
		if json.Unmarshal([]byte(c.refs), &artifacts) != nil {
			continue
		}
		if c.answer.Footer = policy.ReportFooterWord(policy.LogTail(artifacts)); c.answer.Footer != "done" {
			continue
		}
		if n := len(items); n > 0 && items[n-1][0].ItemID == c.answer.ItemID {
			items[n-1] = append(items[n-1], c.answer)
		} else {
			items = append(items, []Consumed{c.answer})
		}
	}
	return items, nil
}

// consumeItem consumes the one answer the item is held on, if any. It rereads the item's
// state and hold, which may have moved since the candidates were listed.
func consumeItem(ctx context.Context, tx *store.Tx, itemID string, answers []Consumed, at time.Time, rules Rules) (bool, error) {
	if finished, err := rules.Finished(tx.Reader(), itemID); err != nil || finished {
		return false, err
	}
	hold, err := rules.Hold(tx.Reader(), itemID)
	if err != nil {
		return false, err
	}
	for _, a := range answers {
		if hold != docintake.ReasonNodeAnswerUnread+": "+a.NodeID {
			continue
		}
		res, err := tx.Exec(`UPDATE node_runs SET outcome='passed' WHERE item_id=? AND attempt=? AND node_id=? AND run_id=? AND outcome='blocked'`, a.ItemID, a.Attempt, a.NodeID, a.RunID)
		if err != nil {
			return false, err
		}
		if changed, err := res.RowsAffected(); err != nil || changed == 0 {
			return false, err
		}
		if err := runhistory.AppendEffect(tx, ConsumedKind, a.RunID, a, at); err != nil {
			return false, err
		}
		return true, continueItem(ctx, tx, itemID, rules)
	}
	return false, nil
}

// continueItem authorizes the retry that carries the consumed answer forward, unless the
// item's pending work or an earlier authorization already does.
func continueItem(ctx context.Context, tx *store.Tx, itemID string, rules Rules) error {
	works, err := planner.ReadPending(tx.Reader())
	if err != nil {
		return err
	}
	if work := works[itemID]; work != nil && !work.Done {
		return nil
	}
	var latest string
	err = tx.QueryRow(`SELECT run_id FROM runs WHERE item_id=? AND state IN ('exited','failed-to-start','timed-out') ORDER BY started_at DESC,event_seq DESC,rowid DESC LIMIT 1`, itemID).Scan(&latest)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("item %q has no finished run to retry", itemID)
	}
	if err != nil {
		return err
	}
	var already bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM retries WHERE item_id=? AND supersedes_run_id=?)`, itemID, latest).Scan(&already); err != nil || already {
		return err
	}
	return rules.AuthorizeRetry(ctx, tx, itemID, latest)
}
