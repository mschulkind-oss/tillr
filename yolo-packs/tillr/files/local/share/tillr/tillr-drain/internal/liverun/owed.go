package liverun

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/store"
)

// OwedItem represents one landed item criterion that owes a live check run.
type OwedItem struct {
	ItemID      string
	CriterionID string
	LiveCheck   string
	LandedSHA   string
	LandedSeq   int64
}

// ReadOwedProofs returns all unproved live-run criteria on landed items that
// specify a non-empty live_check, ordered oldest-landed first (LandedSeq ASC).
func ReadOwedProofs(ctx context.Context, storePath string) ([]OwedItem, error) {
	if strings.TrimSpace(storePath) == "" {
		return nil, nil
	}
	st, err := store.Open(ctx, storePath, false)
	if err != nil {
		return nil, fmt.Errorf("opening store %q: %w", storePath, err)
	}
	defer st.Close()

	var out []OwedItem
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		out, err = ReadOwedProofsTx(r)
		return err
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// ReadOwedProofsTx is ReadOwedProofs over an open reader, so a planner that
// already holds a read transaction asks the same question without a second store.
func ReadOwedProofsTx(r *store.Reader) ([]OwedItem, error) {
	var out []OwedItem
	if err := func() error {
		hasLiveCheck, err := hasColumn(r, "item_criteria", "live_check")
		if err != nil || !hasLiveCheck {
			return err
		}
		hasLandings, err := hasTable(r, "landings")
		if err != nil || !hasLandings {
			return err
		}

		// Collect passing drain.live-run events so we don't re-run items already
		// proved by a passing live-run event after their landing watermark.
		livePasses, err := readLivePasses(r)
		if err != nil {
			return err
		}

		rows, err := r.Query(`
			SELECT c.item_id, c.criterion_id, c.text, c.live_check
			FROM item_criteria c
			JOIN items i ON i.item_id = c.item_id
			WHERE i.state = 'landed'
			  AND c.claim_class = 'live-run'
			  AND c.live_check != ''
			ORDER BY c.item_id, ` + itemmeta.CriterionOrderSQL("c.criterion_id"))
		if err != nil {
			return fmt.Errorf("querying owed live-run criteria: %w", err)
		}
		type critRow struct {
			itemID      string
			criterionID string
			text        string
			liveCheck   string
		}
		var crits []critRow
		for rows.Next() {
			var cr critRow
			if err := rows.Scan(&cr.itemID, &cr.criterionID, &cr.text, &cr.liveCheck); err != nil {
				rows.Close()
				return err
			}
			crits = append(crits, cr)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		for _, cr := range crits {
			var landedSeq int64
			var landedSHA string
			err := r.QueryRow(`
				SELECT event_seq, trunk_after
				FROM landings
				WHERE item_id = ? AND result = 'landed' AND trunk_after != ''
				ORDER BY event_seq DESC LIMIT 1`, cr.itemID).Scan(&landedSeq, &landedSHA)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("reading landing for %q: %w", cr.itemID, err)
			}
			var withdrawnSeq int64
			if err := r.QueryRow(
				`SELECT COALESCE(MAX(seq), 0) FROM events WHERE object_type = 'item' AND object_id = ? AND kind = 'item.verdicts-withdrawn'`,
				cr.itemID,
			).Scan(&withdrawnSeq); err != nil {
				return err
			}
			watermark := landedSeq
			if withdrawnSeq > watermark {
				watermark = withdrawnSeq
			}
			var proved bool
			if err := r.QueryRow(`
				SELECT EXISTS (
					SELECT 1 FROM events
					WHERE kind = 'item.verdict' AND object_type = 'item' AND object_id = ? AND seq > ?
					  AND json_extract(payload, '$.criterion_id') = ?
					  AND json_extract(payload, '$.criterion_hash') = ?
					  AND json_extract(payload, '$.verdict') = 'done'
				)`, cr.itemID, watermark, cr.criterionID, criterionHash(cr.text)).Scan(&proved); err != nil {
				return err
			}
			if proved {
				continue
			}
			if hasLivePassAfter(livePasses, cr.itemID, cr.liveCheck, watermark) {
				continue
			}
			out = append(out, OwedItem{
				ItemID:      cr.itemID,
				CriterionID: cr.criterionID,
				LiveCheck:   cr.liveCheck,
				LandedSHA:   landedSHA,
				LandedSeq:   landedSeq,
			})
		}
		return nil
	}(); err != nil {
		return nil, err
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].LandedSeq != out[j].LandedSeq {
			return out[i].LandedSeq < out[j].LandedSeq
		}
		if out[i].ItemID != out[j].ItemID {
			return out[i].ItemID < out[j].ItemID
		}
		return itemmeta.CompareCriterionID(out[i].CriterionID, out[j].CriterionID) < 0
	})
	return out, nil
}

type livePassRecord struct {
	seq     int64
	checkID string
	items   map[string]bool
}

func readLivePasses(r *store.Reader) ([]livePassRecord, error) {
	rows, err := r.Query(`SELECT seq, payload FROM events WHERE kind = ? ORDER BY seq`, storelog.LiveRunKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []livePassRecord
	for rows.Next() {
		var seq int64
		var raw string
		if err := rows.Scan(&seq, &raw); err != nil {
			return nil, err
		}
		var p storelog.LiveRunPayload
		if json.Unmarshal([]byte(raw), &p) != nil {
			continue
		}
		if drainmodel.ClassifyCheck(checkresult.Observation{Check: p.CheckID, Source: checkresult.ResultWord, Word: p.Result}).Outcome != checkresult.Pass {
			continue
		}
		items := make(map[string]bool, len(p.CoveredItems)+1)
		if p.ItemID != "" {
			items[p.ItemID] = true
		}
		for _, id := range p.CoveredItems {
			if id != "" {
				items[id] = true
			}
		}
		out = append(out, livePassRecord{seq: seq, checkID: p.CheckID, items: items})
	}
	return out, rows.Err()
}

func hasLivePassAfter(passes []livePassRecord, itemID, checkID string, watermark int64) bool {
	for _, p := range passes {
		if p.seq > watermark && p.checkID == checkID && p.items[itemID] {
			return true
		}
	}
	return false
}

func hasTable(r *store.Reader, name string) (bool, error) {
	var ok bool
	err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)`, name).Scan(&ok)
	return ok, err
}

func hasColumn(r *store.Reader, table, col string) (bool, error) {
	var ok bool
	err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info(?) WHERE name = ?)`, table, col).Scan(&ok)
	return ok, err
}

func criterionHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// OwedItemSet is the set of landed item ids that still owe a live-run proof.
func OwedItemSet(r *store.Reader) (map[string]bool, error) {
	owed, err := ReadOwedProofsTx(r)
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(owed))
	for _, o := range owed {
		set[o.ItemID] = true
	}
	return set, nil
}
