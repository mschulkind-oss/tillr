package item

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// ExternalRef names one external ticket a filed item is linked to, as given by
// --external-ref <bridge>:<id>. The bridge is tracker-agnostic: this package never
// interprets the external ID.
type ExternalRef struct {
	Bridge string
	ID     string
}

var externalRefBridge = regexp.MustCompile(`^[a-z0-9-]+$`)

// ParseExternalRef reads one <bridge>:<id> value. The bridge is split at the first colon,
// so an external ID may itself contain colons.
func ParseExternalRef(raw string) (ExternalRef, error) {
	bridge, id, ok := strings.Cut(raw, ":")
	if !ok {
		return ExternalRef{}, Usagef("--external-ref %q must be <bridge>:<id>", raw)
	}
	if !externalRefBridge.MatchString(bridge) {
		return ExternalRef{}, Usagef("--external-ref %q: bridge %q must match [a-z0-9-]+", raw, bridge)
	}
	if id == "" || strings.TrimSpace(id) != id {
		return ExternalRef{}, Usagef("--external-ref %q: id must be non-empty with no surrounding whitespace", raw)
	}
	return ExternalRef{Bridge: bridge, ID: id}, nil
}

// ParseExternalRefs parses every --external-ref value in order, dropping repeats of the
// same bridge and id. A malformed value refuses the whole list.
func ParseExternalRefs(raws []string) ([]ExternalRef, error) {
	var refs []ExternalRef
	seen := map[ExternalRef]bool{}
	for _, raw := range raws {
		ref, err := ParseExternalRef(raw)
		if err != nil {
			return nil, err
		}
		if !seen[ref] {
			seen[ref] = true
			refs = append(refs, ref)
		}
	}
	return refs, nil
}

// ItemIDOf reads the item a filing envelope answers. The envelope's own id names the
// placement record, not the item.
func ItemIDOf(env record.Envelope) (string, error) {
	var answer struct {
		ItemID string `json:"item_id"`
	}
	if err := json.Unmarshal(env.Payload, &answer); err != nil {
		return "", Internalf("reading the filed item id: %v", err)
	}
	if answer.ItemID == "" {
		return "", Internalf("filing answered no item id")
	}
	return answer.ItemID, nil
}

// LinkExternalRefs inserts an active inbound external_ticket_links row for each ref against
// itemID, inside the caller's write transaction. A ref already actively linked to itemID is
// left alone (same-item replay). A ref actively linked to another item refuses the whole
// transaction with an external-ref-conflict rejection.
func LinkExternalRefs(tx *store.Tx, itemID string, refs []ExternalRef, at time.Time) error {
	r := tx.Reader()
	for _, ref := range refs {
		var owner string
		err := r.QueryRow(`SELECT item_id FROM external_ticket_links WHERE bridge_name = ? AND external_id = ? AND direction = 'inbound' AND active = 1`,
			ref.Bridge, ref.ID).Scan(&owner)
		if err == nil {
			if owner == itemID {
				continue
			}
			return Rejectionf("external-ref-conflict", itemID, "%s:%s is already actively linked to %s", ref.Bridge, ref.ID, owner)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return Internalf("reading external ticket link %s:%s: %v", ref.Bridge, ref.ID, err)
		}
		linkID := fmt.Sprintf("lnk-%s-%s-%s", ref.Bridge, ref.ID, itemID)
		res, err := tx.Exec(`UPDATE external_ticket_links SET active = 1, updated_at = ? WHERE link_id = ? AND item_id = ? AND bridge_name = ? AND external_id = ? AND direction = 'inbound'`,
			at.UnixMilli(), linkID, itemID, ref.Bridge, ref.ID)
		if err != nil {
			return Internalf("reactivating external ticket link %s: %v", linkID, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO external_ticket_links (link_id, item_id, bridge_name, direction, external_id, active, created_at, updated_at) VALUES (?, ?, ?, 'inbound', ?, 1, ?, ?)`,
			linkID, itemID, ref.Bridge, ref.ID, at.UnixMilli(), at.UnixMilli()); err != nil {
			return Internalf("inserting external ticket link %s: %v", linkID, err)
		}
	}
	return nil
}
