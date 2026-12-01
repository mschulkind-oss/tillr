package alarms

import (
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	UnknownBackendState            = "unknown-backend-state"
	UnknownBackendStateKind        = "drain.unknown-backend-state"
	UnknownBackendStateClearedKind = "drain.unknown-backend-state-cleared"
)

func init() {
	for _, kind := range []string{UnknownBackendStateKind, UnknownBackendStateClearedKind} {
		if err := event.Register(kind, "drain"); err != nil {
			panic(err)
		}
	}
}

func unknownBackendStateAlarms(r *store.Reader) ([]Alarm, error) {
	rows, err := r.Query(`SELECT coalesce(e.object_id, ''), e.ts,
 coalesce(json_extract(e.payload, '$.detail'), ''),
 coalesce(json_extract(e.payload, '$.run_id'), '')
FROM events e
WHERE e.kind = ?
 AND e.seq > COALESCE((
   SELECT MAX(c.seq) FROM events c
   WHERE c.kind = ? AND coalesce(c.object_id, '') = coalesce(e.object_id, '')
 ), 0)
ORDER BY e.seq DESC`, UnknownBackendStateKind, UnknownBackendStateClearedKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	var out []Alarm
	for rows.Next() {
		var backend, detail, runID string
		var at int64
		if err := rows.Scan(&backend, &at, &detail, &runID); err != nil {
			return nil, err
		}
		if seen[backend] {
			continue
		}
		seen[backend] = true
		if detail == "" {
			detail = "refused-run report could not be read"
			if runID != "" {
				detail = fmt.Sprintf("refused-run report for %s could not be read", runID)
			}
		}
		out = append(out, Alarm{
			Kind:    UnknownBackendState,
			Backend: backend,
			Since:   easternTime(time.UnixMilli(at)),
			Cause:   detail,
			Clears:  "a subsequent run produces a readable report or the fault is cleared",
			Command: "inspect the backend's run report and run tillr drain clear-fault",
		})
	}
	return out, rows.Err()
}
