package alarms

import (
	"database/sql"
	"errors"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	InstalledGateFault            = "installed-gate-fault"
	InstalledGateFaultKind        = "drain.installed-gate-fault"
	InstalledGateFaultClearedKind = "drain.installed-gate-fault-cleared"
)

func init() {
	if err := event.Register(InstalledGateFaultKind, "drain"); err != nil {
		panic(err)
	}
	if err := event.Register(InstalledGateFaultClearedKind, "drain"); err != nil {
		panic(err)
	}
}

func installedGateFaultAlarm(r *store.Reader) ([]Alarm, error) {
	var at int64
	var message string
	err := r.QueryRow(`SELECT ts,
 coalesce(json_extract(payload,'$.message'), '')
FROM events
WHERE kind = ?
 AND seq > COALESCE((SELECT seq FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1), 0)
ORDER BY seq DESC LIMIT 1`, InstalledGateFaultKind, InstalledGateFaultClearedKind).Scan(&at, &message)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if message == "" {
		message = "the fault is in the installed tillr build"
	}
	return []Alarm{{
		Kind:    InstalledGateFault,
		Backend: "gate",
		Since:   easternTime(time.UnixMilli(at)),
		Cause:   message,
		Clears:  "a later gate on the held candidate reaches a verdict or the installed tillr-gate digest advances",
		Command: "install a repaired build or fix the consumer's check declaration",
	}}, nil
}
