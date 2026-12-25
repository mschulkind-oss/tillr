package waveshaper

import (
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// ReadItemText answers the title, request text and criteria of the named items, in three queries
// whatever the number of items. An unknown ID is simply absent from the answer.
func ReadItemText(r *store.Reader, ids []string) (map[string]SnapshotItem, error) {
	out := map[string]SnapshotItem{}
	if len(ids) == 0 {
		return out, nil
	}
	// A store that has never held an item has no items table, and so no items to answer.
	var tables int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='items'`).Scan(&tables); err != nil {
		return nil, fmt.Errorf("wave-shaper: checking items: %w", err)
	}
	if tables == 0 {
		return out, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := r.Query(`SELECT item_id, title, COALESCE(prose, '') FROM items WHERE item_id IN (`+marks+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("wave-shaper: reading items: %w", err)
	}
	for rows.Next() {
		var it SnapshotItem
		if err := rows.Scan(&it.ID, &it.Title, &it.RequestText); err != nil {
			rows.Close()
			return nil, fmt.Errorf("wave-shaper: reading an item: %w", err)
		}
		out[it.ID] = it
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("wave-shaper: reading items: %w", err)
	}

	crit, err := r.Query(`SELECT item_id, criterion_id, text FROM item_criteria WHERE item_id IN (`+marks+`) ORDER BY item_id, criterion_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("wave-shaper: reading criteria: %w", err)
	}
	for crit.Next() {
		var owner string
		var c SnapshotCriterion
		if err := crit.Scan(&owner, &c.ID, &c.Text); err != nil {
			crit.Close()
			return nil, fmt.Errorf("wave-shaper: reading a criterion: %w", err)
		}
		if it, ok := out[owner]; ok {
			it.Criteria = append(it.Criteria, c)
			out[owner] = it
		}
	}
	if err := crit.Close(); err != nil {
		return nil, fmt.Errorf("wave-shaper: reading criteria: %w", err)
	}

	// Request words are optional: a store that never filed one has no table for them.
	var present int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='request_words'`).Scan(&present); err != nil {
		return nil, fmt.Errorf("wave-shaper: checking request words: %w", err)
	}
	if present == 0 {
		return out, nil
	}
	words, err := r.Query(`SELECT item_id, words FROM request_words WHERE item_id IN (`+marks+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("wave-shaper: reading request words: %w", err)
	}
	for words.Next() {
		var owner string
		var text []byte
		if err := words.Scan(&owner, &text); err != nil {
			words.Close()
			return nil, fmt.Errorf("wave-shaper: reading request words: %w", err)
		}
		if it, ok := out[owner]; ok {
			it.RequestText = joinText(string(text), it.RequestText)
			out[owner] = it
		}
	}
	if err := words.Close(); err != nil {
		return nil, fmt.Errorf("wave-shaper: reading request words: %w", err)
	}
	return out, nil
}

// joinText puts the request words first and the stored prose after them, separated by a blank line.
func joinText(words, prose string) string {
	switch {
	case words == "":
		return prose
	case prose == "":
		return words
	default:
		return words + "\n\n" + prose
	}
}
