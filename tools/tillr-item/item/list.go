package item

import (
	"bytes"
	"database/sql"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// ListKind is the read-only record containing item summaries, not item definitions.
const ListKind = "item.list"

// ItemSummary is one stored item's summary fields for list output.
type ItemSummary struct {
	ItemID          string   `json:"item_id"`
	Title           string   `json:"title"`
	Kind            string   `json:"kind,omitempty"`
	State           string   `json:"state"`
	DesignDoc       string   `json:"design_doc,omitempty"`
	Seat            string   `json:"seat,omitempty"`
	BlockedBy       []string `json:"blocked_by"`
	After           []string `json:"after,omitempty"`
	DueAt           *int64   `json:"due_at,omitempty"`
	RecurIntervalMs *int64   `json:"recur_interval_ms,omitempty"`
	UpdatedAt       string   `json:"updated_at"`
}

type itemListPayload struct {
	Items []ItemSummary `json:"items"`
}

// ListSummaries reads every item, or the union of the requested states, ordered by id.
// It reads only stored summaries: missing body or design documents do not prevent
// a consumer from inspecting its queue. States are matched exactly, without a
// fixed vocabulary, so a consumer can also query states from its own definition.
func ListSummaries(r *store.Reader, states []string) ([]ItemSummary, error) {
	return ListSummariesForKinds(r, states, nil)
}

// ListSummariesForKinds reads every item matching the requested states and kinds, ordered by id.
func ListSummariesForKinds(r *store.Reader, states, kinds []string) ([]ItemSummary, error) {
	var hasSchedule, hasKind, hasSeat bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'due_at')`).Scan(&hasSchedule); err != nil {
		return nil, Internalf("checking schedule columns: %v", err)
	}
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'kind')`).Scan(&hasKind); err != nil {
		return nil, Internalf("checking kind column: %v", err)
	}
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'seat')`).Scan(&hasSeat); err != nil {
		return nil, Internalf("checking seat column: %v", err)
	}
	cols := "item_id, title, state, COALESCE(design_doc, ''), updated_at"
	if hasKind {
		cols += ", COALESCE(kind, '')"
	}
	if hasSeat {
		cols += ", COALESCE(seat, '')"
	}
	if hasSchedule {
		cols += ", due_at, recur_interval_ms"
	}
	query := `SELECT ` + cols + ` FROM items`
	var clauses []string
	var args []any
	if len(states) > 0 {
		clauses = append(clauses, `state IN (`+strings.TrimSuffix(strings.Repeat("?,", len(states)), ",")+`)`)
		for _, state := range states {
			args = append(args, state)
		}
	}
	if len(kinds) > 0 {
		if hasKind {
			clauses = append(clauses, `COALESCE(kind, '') IN (`+strings.TrimSuffix(strings.Repeat("?,", len(kinds)), ",")+`)`)
			for _, kind := range kinds {
				args = append(args, kind)
			}
		} else {
			clauses = append(clauses, `'' IN (`+strings.TrimSuffix(strings.Repeat("?,", len(kinds)), ",")+`)`)
			for _, kind := range kinds {
				args = append(args, kind)
			}
		}
	}
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, ` AND `)
	}
	query += ` ORDER BY item_id`
	rows, err := r.Query(query, args...)
	if err != nil {
		return nil, Internalf("listing items: %v", err)
	}
	defer rows.Close()
	items := []ItemSummary{}
	for rows.Next() {
		var summary ItemSummary
		var updatedAt int64
		var dueAt, recurIntervalMs sql.NullInt64
		dest := []any{&summary.ItemID, &summary.Title, &summary.State, &summary.DesignDoc, &updatedAt}
		if hasKind {
			dest = append(dest, &summary.Kind)
		}
		if hasSeat {
			dest = append(dest, &summary.Seat)
		}
		if hasSchedule {
			dest = append(dest, &dueAt, &recurIntervalMs)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, Internalf("reading an item summary: %v", err)
		}
		if hasSchedule {
			if dueAt.Valid {
				v := dueAt.Int64
				summary.DueAt = &v
			}
			if recurIntervalMs.Valid {
				v := recurIntervalMs.Int64
				summary.RecurIntervalMs = &v
			}
		}
		summary.UpdatedAt = time.UnixMilli(updatedAt).UTC().Format(time.RFC3339)
		items = append(items, summary)
	}
	if err := rows.Err(); err != nil {
		return nil, Internalf("listing items: %v", err)
	}
	// Release the item rows before reading edges on the same transaction.
	if err := rows.Close(); err != nil {
		return nil, Internalf("closing item summaries: %v", err)
	}
	for i := range items {
		items[i].BlockedBy, items[i].After, err = readEdges(r, items[i].ItemID)
		if err != nil {
			return nil, err
		}
	}
	return items, nil
}

// List returns the item.list record for every item, or the union of the requested states.
func List(r *store.Reader, states []string) (record.Envelope, error) {
	return ListForKinds(r, states, nil)
}

// ListForKinds returns the item.list record for items matching the requested states and kinds.
func ListForKinds(r *store.Reader, states, kinds []string) (record.Envelope, error) {
	items, err := ListSummariesForKinds(r, states, kinds)
	if err != nil {
		return record.Envelope{}, err
	}
	return envelopeOf(ListKind, "items", time.Now().UTC(), itemListPayload{Items: items})
}

// FormatListTable formats item summaries as a readable aligned table.
func FormatListTable(items []ItemSummary) string {
	var buf bytes.Buffer
	tw := tabwriter.NewWriter(&buf, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ITEM\tSTATE\tBLOCKED BY\tSCHEDULE\tUPDATED\tTITLE")
	for _, it := range items {
		blocked := "-"
		if len(it.BlockedBy) > 0 {
			blocked = strings.Join(it.BlockedBy, ",")
		}
		schedule := formatScheduleHint(it.DueAt, it.RecurIntervalMs)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", it.ItemID, it.State, blocked, schedule, it.UpdatedAt, it.Title)
	}
	_ = tw.Flush()
	return buf.String()
}
