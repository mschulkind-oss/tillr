package item

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// CriterionSupersession records an append-only replacement of a frozen criterion's text.
type CriterionSupersession struct {
	ItemID      string `json:"item_id"`
	CriterionID string `json:"criterion_id"`
	Seq         int    `json:"seq"`
	PriorText   string `json:"prior_text"`
	PriorHash   string `json:"prior_hash"`
	NewText     string `json:"new_text"`
	NewHash     string `json:"new_hash"`
	Reason      string `json:"reason"`
	By          string `json:"by"`
	At          string `json:"at"`
}

// SupersedeCriterion replaces a frozen criterion's text with standing replacement text,
// records an append-only supersession row and item.criterion-superseded event, and resets
// the criterion's state to ” so it can be judged afresh against the new text.
func SupersedeCriterion(ctx context.Context, tx *store.Tx, id, criterionID, newText, reason, by string, at time.Time) (record.Envelope, error) {
	if strings.TrimSpace(id) == "" {
		return record.Envelope{}, Usagef("tillr item supersede needs --item <id>")
	}
	if strings.TrimSpace(criterionID) == "" {
		return record.Envelope{}, Usagef("tillr item supersede needs --criterion <cid>")
	}
	if strings.TrimSpace(newText) == "" {
		return record.Envelope{}, Rejectionf("criterion-text", id, "tillr item supersede needs non-empty --text")
	}
	if strings.TrimSpace(reason) == "" {
		return record.Envelope{}, Rejectionf("criterion-reason", id, "tillr item supersede needs a non-empty --reason")
	}
	if strings.TrimSpace(by) == "" {
		return record.Envelope{}, Usagef("tillr item supersede needs --by <who>")
	}
	p, _, err := readStoredItem(tx.Reader(), id)
	if err != nil {
		return record.Envelope{}, err
	}
	if err := refuseClaimedLanding(tx.Reader(), id, "superseded"); err != nil {
		return record.Envelope{}, err
	}
	d, err := itemDefinition(tx.Reader())
	if err != nil {
		return record.Envelope{}, err
	}
	lc, ok := d.LifecycleFor(p.Kind)
	if !ok {
		return record.Envelope{}, Rejectionf("kind-unknown", id, "item %q has unknown kind %q for definition %q", id, p.Kind, d.Name)
	}
	if p.State == lc.Closed {
		return record.Envelope{}, Rejectionf("closed-use-reopen", id, "item %q is closed; use tillr item reopen --item %s --reason <text> --by <who>", id, id)
	}
	if lc.IsFinished(p.State) || p.State == "abandoned" || p.State == "deleted" {
		return record.Envelope{}, Rejectionf("state-terminal", id, "item %q is %q; terminal items cannot supersede criteria", id, p.State)
	}
	idx := -1
	for i := range p.Criteria {
		if p.Criteria[i].CriterionID == criterionID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return record.Envelope{}, Rejectionf("criterion-missing", id, "item %q has no criterion %q", id, criterionID)
	}
	held := p.Criteria[idx]
	if held.State == "" {
		return record.Envelope{}, Rejectionf("criterion-not-frozen", id, "criterion %q of item %q is not frozen", criterionID, id)
	}
	if newText == held.Text {
		return record.Envelope{}, Rejectionf("criterion-unchanged", id, "new text of criterion %q equals the current text: keep it instead", criterionID)
	}
	var seq int
	if err := tx.Reader().QueryRow(
		`SELECT COALESCE(MAX(seq), 0) + 1 FROM item_criterion_supersessions WHERE item_id = ? AND criterion_id = ?`,
		id, criterionID,
	).Scan(&seq); err != nil {
		return record.Envelope{}, Internalf("computing criterion supersession sequence: %v", err)
	}
	atStr := at.UTC().Format(time.RFC3339)
	rec := CriterionSupersession{
		ItemID:      id,
		CriterionID: criterionID,
		Seq:         seq,
		PriorText:   held.Text,
		PriorHash:   CriterionHash(held.Text),
		NewText:     newText,
		NewHash:     CriterionHash(newText),
		Reason:      reason,
		By:          by,
		At:          atStr,
	}
	if _, err := tx.Exec(
		`INSERT INTO item_criterion_supersessions (item_id, criterion_id, seq, prior_text, prior_hash, new_text, new_hash, reason, "by", at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.ItemID, rec.CriterionID, rec.Seq, rec.PriorText, rec.PriorHash, rec.NewText, rec.NewHash, rec.Reason, rec.By, rec.At,
	); err != nil {
		return record.Envelope{}, Internalf("recording criterion supersession: %v", err)
	}
	if _, err := tx.Exec(
		`UPDATE item_criteria SET text = ?, state = '' WHERE item_id = ? AND criterion_id = ?`,
		newText, id, criterionID,
	); err != nil {
		return record.Envelope{}, Internalf("updating superseded criterion: %v", err)
	}
	body, err := json.Marshal(rec)
	if err != nil {
		return record.Envelope{}, Internalf("encoding criterion supersession event: %v", err)
	}
	evSeq, err := tx.Append(event.Event{Kind: CriterionSupersededKind, ObjectType: "item", ObjectID: &id, Payload: body, At: at})
	if err != nil {
		return record.Envelope{}, Internalf("appending criterion supersession event: %v", err)
	}
	if _, err := tx.Exec(`UPDATE items SET event_seq = ?, updated_at = ? WHERE item_id = ?`, evSeq, at.UnixMilli(), id); err != nil {
		return record.Envelope{}, Internalf("recording criterion supersession sequence: %v", err)
	}
	p.Criteria[idx].Text = newText
	p.Criteria[idx].State = ""
	p.Criteria[idx].Supersessions = append(p.Criteria[idx].Supersessions, rec)
	p.EventSeq = evSeq
	p.UpdatedAt = atStr
	return envelopeOf(RecordKind, "item-"+id, at, p)
}

func readCriterionSupersessions(r *store.Reader, itemID string) (map[string][]CriterionSupersession, error) {
	var hasTable bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'item_criterion_supersessions')`).Scan(&hasTable); err != nil {
		return nil, Internalf("checking item_criterion_supersessions schema: %v", err)
	}
	if !hasTable {
		return nil, nil
	}
	rows, err := r.Query(
		`SELECT item_id, criterion_id, seq, prior_text, prior_hash, new_text, new_hash, reason, "by", at FROM item_criterion_supersessions WHERE item_id = ? ORDER BY criterion_id ASC, seq ASC`,
		itemID,
	)
	if err != nil {
		return nil, Internalf("reading criterion supersessions of %q: %v", itemID, err)
	}
	defer rows.Close()
	out := make(map[string][]CriterionSupersession)
	for rows.Next() {
		var cs CriterionSupersession
		if err := rows.Scan(&cs.ItemID, &cs.CriterionID, &cs.Seq, &cs.PriorText, &cs.PriorHash, &cs.NewText, &cs.NewHash, &cs.Reason, &cs.By, &cs.At); err != nil {
			return nil, Internalf("scanning criterion supersession of %q: %v", itemID, err)
		}
		out[cs.CriterionID] = append(out[cs.CriterionID], cs)
	}
	if err := rows.Err(); err != nil {
		return nil, Internalf("reading criterion supersessions of %q: %v", itemID, err)
	}
	return out, nil
}

// CriterionSupersessionsOf answers an item's criterion supersessions by criterion id, oldest first.
func CriterionSupersessionsOf(r *store.Reader, itemID string) (map[string][]CriterionSupersession, error) {
	return readCriterionSupersessions(r, itemID)
}
