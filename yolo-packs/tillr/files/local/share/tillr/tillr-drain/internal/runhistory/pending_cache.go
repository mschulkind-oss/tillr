package runhistory

import (
	"database/sql"
	"errors"
	"sync/atomic"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// PendingEventsFolded counts how many events foldPendingHistory actually processed.
// Tests and benchmarks use it to verify incremental caching avoids re-folding
// unchanged history on every pass.
var PendingEventsFolded atomic.Int64

type pendingHistoryReadOnlyProbeKey struct{}

// IsReadOnlyReader reports whether r belongs to a read-only ReadTx (which caches
// ReadOnce values for the transaction) rather than a writable Tx.Reader() (which
// always invokes ReadOnce's loader).
func IsReadOnlyReader(r *store.Reader) bool {
	calls := 0
	load := func() (any, error) {
		calls++
		return struct{}{}, nil
	}
	_, _ = r.ReadOnce(pendingHistoryReadOnlyProbeKey{}, load)
	_, _ = r.ReadOnce(pendingHistoryReadOnlyProbeKey{}, load)
	return calls < 2
}

// ReaderStorePath returns the file path of the main SQLite database backing r,
// or empty for in-memory / temporary databases.
func ReaderStorePath(r *store.Reader) (string, error) {
	if r == nil {
		return "", nil
	}
	rows, err := r.Query(`PRAGMA database_list`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int
		var name, file string
		if err := rows.Scan(&seq, &name, &file); err != nil {
			return "", err
		}
		if name == "main" {
			return file, nil
		}
	}
	return "", rows.Err()
}

func SamePendingAnchor(r *store.Reader, anchor event.Event) (bool, error) {
	var ts int64
	var kind, payload string
	var objectType, objectID sql.NullString
	err := r.QueryRow(`SELECT ts, kind, object_type, object_id, payload FROM events WHERE seq = ?`, anchor.Seq).Scan(&ts, &kind, &objectType, &objectID, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return ts == anchor.At.UnixMilli() && kind == anchor.Kind && payload == string(anchor.Payload) &&
		objectType.String == anchor.ObjectType && sameOptionalID(objectID, anchor.ObjectID), nil
}

// sameOptionalID compares a stored object id with an anchor's: two nils match, a nil
// against a value does not, and two values match when equal.
func sameOptionalID(stored sql.NullString, anchor *string) bool {
	if anchor == nil {
		return !stored.Valid
	}
	return stored.Valid && stored.String == *anchor
}
