// Package requestmeta reads a filed request's words and filer without registering any
// schema. Observatory readers must remain safe to link when opening legacy stores.
package requestmeta

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// Words answers a filed request's words, or nil for any other item or a store that has
// never filed one.
func Words(r *store.Reader, id string) ([]byte, error) {
	var present int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='request_words'`).Scan(&present); err != nil {
		return nil, fmt.Errorf("checking request words: %w", err)
	}
	if present == 0 {
		return nil, nil
	}
	var words []byte
	err := r.QueryRow(`SELECT words FROM request_words WHERE item_id=?`, id).Scan(&words)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading item %s's request words: %w", id, err)
	}
	return words, nil
}

// Filer answers who filed the item, or "" when nothing recorded it. It reads the request's
// own filed_by first (when the table has the column), then the item row's filed_by (when
// the items table has one), then the earliest non-empty placed_by on the item's item.update
// events, which is how requests filed before the column are attributed.
func Filer(r *store.Reader, itemID string) (string, error) {
	for _, source := range []struct{ table, column string }{{"request_words", "filed_by"}, {"items", "filed_by"}} {
		var ok bool
		if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('`+source.table+`') WHERE name = ?)`, source.column).Scan(&ok); err != nil {
			return "", fmt.Errorf("checking %s.%s: %w", source.table, source.column, err)
		}
		if !ok {
			continue
		}
		var by string
		err := r.QueryRow(`SELECT COALESCE(`+source.column+`, '') FROM `+source.table+` WHERE item_id = ?`, itemID).Scan(&by)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("reading %s filer of %q: %w", source.table, itemID, err)
		}
		if by = strings.TrimSpace(by); by != "" {
			return by, nil
		}
	}
	var by string
	err := r.QueryRow(`SELECT TRIM(json_extract(payload, '$.placed_by')) FROM events
		WHERE object_type='item' AND object_id=? AND kind='item.update'
		  AND TRIM(COALESCE(json_extract(payload, '$.placed_by'), '')) != ''
		ORDER BY seq LIMIT 1`, itemID).Scan(&by)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading placed_by of %q: %w", itemID, err)
	}
	return by, nil
}

// FilersForRequests batch-reads the filer for each filed request in itemIDs (items with
// non-empty request_words), matching Filer's provenance order. Items without request_words
// or with no recorded filer are absent from the returned map.
func FilersForRequests(r *store.Reader, itemIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	var present int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='request_words'`).Scan(&present); err != nil {
		return nil, fmt.Errorf("checking request_words: %w", err)
	}
	if present == 0 {
		return out, nil
	}
	seen := make(map[string]bool, len(itemIDs))
	ids := make([]string, 0, len(itemIDs))
	for _, id := range itemIDs {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	var hasReqFiledBy bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('request_words') WHERE name = 'filed_by')`).Scan(&hasReqFiledBy); err != nil {
		return nil, fmt.Errorf("checking request_words.filed_by: %w", err)
	}
	fbCol := `''`
	if hasReqFiledBy {
		fbCol = `COALESCE(filed_by, '')`
	}
	const chunk = 400
	var missing []string
	for start := 0; start < len(ids); start += chunk {
		end := min(start+chunk, len(ids))
		batch := ids[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT item_id, `+fbCol+` FROM request_words WHERE length(words) > 0 AND item_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("reading request filers: %w", err)
		}
		for rows.Next() {
			var id, by string
			if err := rows.Scan(&id, &by); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scanning request filer: %w", err)
			}
			if by = strings.TrimSpace(by); by != "" {
				out[id] = by
			} else {
				missing = append(missing, id)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("reading request filers: %w", err)
		}
		rows.Close()
	}
	if len(missing) == 0 {
		return out, nil
	}
	var hasItemsFiledBy bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'filed_by')`).Scan(&hasItemsFiledBy); err != nil {
		return nil, fmt.Errorf("checking items.filed_by: %w", err)
	}
	if hasItemsFiledBy {
		for start := 0; start < len(missing); start += chunk {
			end := min(start+chunk, len(missing))
			batch := missing[start:end]
			args := make([]any, len(batch))
			for i, id := range batch {
				args[i] = id
			}
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			rows, err := r.Query(`SELECT item_id, COALESCE(filed_by, '') FROM items WHERE item_id IN (`+placeholders+`) AND TRIM(COALESCE(filed_by, '')) != ''`, args...)
			if err != nil {
				return nil, fmt.Errorf("reading items filers: %w", err)
			}
			for rows.Next() {
				var id, by string
				if err := rows.Scan(&id, &by); err != nil {
					rows.Close()
					return nil, fmt.Errorf("scanning items filer: %w", err)
				}
				if by = strings.TrimSpace(by); by != "" {
					out[id] = by
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return nil, fmt.Errorf("reading items filers: %w", err)
			}
			rows.Close()
		}
		stillMissing := missing[:0]
		for _, id := range missing {
			if _, ok := out[id]; !ok {
				stillMissing = append(stillMissing, id)
			}
		}
		missing = stillMissing
	}
	if len(missing) == 0 {
		return out, nil
	}
	for start := 0; start < len(missing); start += chunk {
		end := min(start+chunk, len(missing))
		batch := missing[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT object_id, TRIM(json_extract(payload, '$.placed_by')) FROM events
			WHERE object_type='item' AND object_id IN (`+placeholders+`) AND kind='item.update'
			  AND TRIM(COALESCE(json_extract(payload, '$.placed_by'), '')) != ''
			ORDER BY seq ASC`, args...)
		if err != nil {
			return nil, fmt.Errorf("reading placed_by for requests: %w", err)
		}
		for rows.Next() {
			var id, by string
			if err := rows.Scan(&id, &by); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scanning placed_by for requests: %w", err)
			}
			if _, ok := out[id]; !ok && by != "" {
				out[id] = by
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("reading placed_by for requests: %w", err)
		}
		rows.Close()
	}
	return out, nil
}

// SeatExplicit answers whether the filer named the request's seat. It is false for any
// other item, for a store with no request_words table or no seat_explicit column, and for
// requests filed before the column. It registers nothing.
func SeatExplicit(r *store.Reader, itemID string) (bool, error) {
	var ok bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('request_words') WHERE name = 'seat_explicit')`).Scan(&ok); err != nil {
		return false, fmt.Errorf("checking request_words.seat_explicit: %w", err)
	}
	if !ok {
		return false, nil
	}
	var v int
	err := r.QueryRow(`SELECT seat_explicit FROM request_words WHERE item_id = ?`, itemID).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading seat_explicit of %q: %w", itemID, err)
	}
	return v != 0, nil
}
