package watch

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// SidecarAlertsMissing answers the alert ids with no alert_episodes row in the sidecar
// watch.db beside storePath, in the order given. It reads only: the store and the sidecar
// are opened read-only and nothing is created.
func SidecarAlertsMissing(ctx context.Context, storePath string, alertIDs []string) ([]string, error) {
	st, s, err := OpenSidecarReadOnly(ctx, storePath)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	defer st.Close()
	var missing []string
	err = st.ReadState(ctx, func(rd StateReader) error {
		hasAlerts, err := tableExists(rd, "alert_episodes")
		if err != nil {
			return err
		}
		for _, id := range alertIDs {
			found := false
			if hasAlerts {
				var n int
				if err := rd.QueryRow(`SELECT count(*) FROM alert_episodes WHERE alert_id = ?`, id).Scan(&n); err != nil {
					return err
				}
				found = n > 0
			}
			if !found {
				missing = append(missing, id)
			}
		}
		return nil
	})
	return missing, err
}

// LinkRequestAlerts writes the filed link from each alert to itemID in the sidecar watch.db
// beside storePath, in one watch.db transaction: it appends watch.alert.item-linked and
// upserts alert_item_links with relation filed. Like LinkAlertItemInTx it never reopens,
// silences or settles an episode.
func LinkRequestAlerts(ctx context.Context, storePath, itemID, by string, alertIDs []string, at time.Time) error {
	if strings.TrimSpace(itemID) == "" {
		return fmt.Errorf("watch: item_id is required")
	}
	if at.IsZero() {
		at = time.Now()
	}
	st, s, err := OpenSidecar(ctx, storePath)
	if err != nil {
		return err
	}
	defer s.Close()
	defer st.Close()
	return st.WriteState(ctx, func(tx StateWriter) error {
		for _, id := range alertIDs {
			var ruleID, subjectKey, severity string
			if err := tx.QueryRow(`SELECT rule_id, subject_key, severity FROM alert_episodes WHERE alert_id = ?`, id).
				Scan(&ruleID, &subjectKey, &severity); err != nil {
				return fmt.Errorf("alert %s: %w", id, err)
			}
			body := map[string]any{
				"alert_id":    id,
				"rule_id":     ruleID,
				"subject_key": subjectKey,
				"severity":    severity,
				"item_id":     itemID,
				"relation":    LinkRelationFiled,
			}
			if by != "" {
				body["by"] = by
			}
			seq, err := appendAlertSeq(tx, id, itemLinkedKind, at, body)
			if err != nil {
				return err
			}
			if err := upsertAlertItemLink(tx, id, itemID, LinkRelationFiled, by, "", at.UnixMilli(), seq); err != nil {
				return err
			}
		}
		return nil
	})
}
