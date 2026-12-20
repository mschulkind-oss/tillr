package intake

import (
	"context"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// ReadTriageCandidates exposes current work to the read-only triage seat. It does
// not infer duplicate status; the semantic decision remains with the seat.
func ReadTriageCandidates(ctx context.Context, st *store.Store) ([]TriageCandidate, error) {
	var out []TriageCandidate
	err := st.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`
			SELECT i.item_id, i.title, COALESCE(CAST(rw.words AS TEXT), i.task, ''),
				i.kind, i.state, COALESCE(i.body_ref, ''), COALESCE(i.design_doc, ''), COALESCE(i.roadmap_file, ''),
				COALESCE(GROUP_CONCAT(DISTINCT l.bridge_name || ':' || l.external_id), '')
			FROM items i
			LEFT JOIN request_words rw ON rw.item_id = i.item_id
			LEFT JOIN external_ticket_links l ON l.item_id = i.item_id AND l.active = 1
			WHERE i.state NOT IN ('landed', 'closed', 'declined', 'abandoned')
			GROUP BY i.item_id
			ORDER BY i.rank, i.item_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var candidate TriageCandidate
			var bodyRef, designDoc, roadmapFile, externalRefs string
			if err := rows.Scan(
				&candidate.Reference, &candidate.Title, &candidate.Body,
				&candidate.ItemKind, &candidate.State, &bodyRef, &designDoc, &roadmapFile, &externalRefs,
			); err != nil {
				return err
			}
			for _, ref := range []string{bodyRef, designDoc, roadmapFile} {
				if ref != "" {
					candidate.SourceRefs = append(candidate.SourceRefs, ref)
				}
			}
			if externalRefs != "" {
				candidate.ExternalRefs = strings.Split(externalRefs, ",")
			}
			out = append(out, candidate)
		}
		return rows.Err()
	})
	return out, err
}
