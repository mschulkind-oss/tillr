package alarms

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	SideDutyFailed      = "side-duty-failed"
	SideDutyFailedKind  = "drain.side-duty-failed"
	SideDutyClearedKind = "drain.side-duty-cleared"

	runSideDutyFailedKind  = "run.side-duty-failed"
	runSideDutyClearedKind = "run.side-duty-cleared"
)

func init() {
	for _, kind := range []string{SideDutyFailedKind, SideDutyClearedKind} {
		if err := event.Register(kind, "drain"); err != nil {
			panic(err)
		}
	}
}

func sideDutyAlarms(r *store.Reader) ([]Alarm, error) {
	rows, err := r.Query(`SELECT coalesce(e.object_id, ''), e.ts,
 coalesce(json_extract(e.payload, '$.detail'), '')
FROM events e
WHERE e.kind IN (?, ?)
 AND e.seq > COALESCE((
   SELECT MAX(c.seq) FROM events c
   WHERE c.kind IN (?, ?) AND coalesce(c.object_id, '') = coalesce(e.object_id, '')
 ), 0)
ORDER BY e.seq DESC`, SideDutyFailedKind, runSideDutyFailedKind, SideDutyClearedKind, runSideDutyClearedKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	var out []Alarm
	for rows.Next() {
		var duty, detail string
		var at int64
		if err := rows.Scan(&duty, &at, &detail); err != nil {
			return nil, err
		}
		if duty == "" {
			duty = "side-duty"
		}
		if seen[duty] {
			continue
		}
		seen[duty] = true
		if detail == "" {
			detail = fmt.Sprintf("side duty %s failed", duty)
		}
		out = append(out, Alarm{
			Kind:    SideDutyFailed,
			Backend: duty,
			Since:   easternTime(time.UnixMilli(at)),
			Cause:   detail,
			Clears:  fmt.Sprintf("the %s side duty next succeeds", duty),
			Command: fmt.Sprintf("inspect and repair the %s side-duty failure", duty),
		})
	}
	return out, rows.Err()
}

type sideDutyFallbackRecord struct {
	Duty   string `json:"duty"`
	Commit string `json:"commit"`
	Step   string `json:"step"`
	Detail string `json:"detail"`
	Error  string `json:"error"`
	Ts     int64  `json:"ts"`
}

func rollSideDutyFallbackPath(storePath string) string {
	return storePath + ".roll-side-duty-alarm.json"
}

// ReadSideDutyFallbacks reads file-backed side-duty alarms left when the store itself
// could not be written (for example by tillr-roll when recording a roll failure).
func ReadSideDutyFallbacks(storePath string) ([]Alarm, error) {
	if storePath == "" {
		return nil, nil
	}
	body, err := os.ReadFile(rollSideDutyFallbackPath(storePath))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec sideDutyFallbackRecord
	if err := json.Unmarshal(body, &rec); err != nil {
		return nil, err
	}
	duty := rec.Duty
	if duty == "" {
		duty = "roll-failure-record"
	}
	cause := rec.Error
	if rec.Detail != "" {
		if cause != "" {
			cause = fmt.Sprintf("could not record roll failure (%s, %.12s): %s (original: %s)", rec.Step, rec.Commit, cause, rec.Detail)
		} else {
			cause = rec.Detail
		}
	}
	if cause == "" {
		cause = fmt.Sprintf("side duty %s failed", duty)
	}
	return []Alarm{{
		Kind:    SideDutyFailed,
		Backend: duty,
		Since:   easternTime(time.UnixMilli(rec.Ts)),
		Cause:   cause,
		Clears:  fmt.Sprintf("the %s side duty next succeeds", duty),
		Command: fmt.Sprintf("inspect %s and repair the store write failure", filepath.Base(storePath)),
	}}, nil
}

// ClearRollSideDutyFallback removes the file-backed roll side-duty alarm if present.
func ClearRollSideDutyFallback(storePath string) error {
	if storePath == "" {
		return nil
	}
	err := os.Remove(rollSideDutyFallbackPath(storePath))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
