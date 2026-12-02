package alarms

import (
	"database/sql"
	"errors"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	PiSettledIdle            = "pi-settled-idle"
	PiSettledIdleKind        = "drain.pi-settled-idle"
	PiSettledIdleClearedKind = "drain.pi-settled-idle-cleared"
)

func init() {
	if err := event.Register(PiSettledIdleKind, "drain"); err != nil {
		panic(err)
	}
	if err := event.Register(PiSettledIdleClearedKind, "drain"); err != nil {
		panic(err)
	}
}

func piSettledIdleAlarm(r *store.Reader) ([]Alarm, error) {
	var at int64
	var detail string
	err := r.QueryRow(`SELECT ts,
 coalesce(json_extract(payload,'$.detail'), '')
FROM events
WHERE kind = ?
 AND seq > COALESCE((SELECT seq FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1), 0)
ORDER BY seq DESC LIMIT 1`, PiSettledIdleKind, PiSettledIdleClearedKind).Scan(&at, &detail)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if detail == "" {
		detail = "pi settled or parked but failed to exit on its own"
	}
	return []Alarm{{
		Kind:    PiSettledIdle,
		Backend: "pi",
		Since:   easternTime(time.UnixMilli(at)),
		Cause:   detail,
		Clears:  "a pi run exits cleanly",
		Command: "inspect why pi did not exit after settling or parking, then fix the pi exit defect",
	}}, nil
}
