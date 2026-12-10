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
	clearedSeq := map[string]int64{}
	cRows, err := r.Query(`SELECT coalesce(object_id, ''), MAX(seq) FROM events WHERE kind IN (?, ?) GROUP BY coalesce(object_id, '')`, SideDutyClearedKind, runSideDutyClearedKind)
	if err != nil {
		return nil, err
	}
	for cRows.Next() {
		var duty string
		var seq int64
		if err := cRows.Scan(&duty, &seq); err != nil {
			cRows.Close()
			return nil, err
		}
		clearedSeq[duty] = seq
	}
	if err := cRows.Err(); err != nil {
		cRows.Close()
		return nil, err
	}
	cRows.Close()

	rows, err := r.Query(`SELECT coalesce(object_id, ''), MAX(seq) FROM events WHERE kind IN (?, ?) GROUP BY coalesce(object_id, '') ORDER BY MAX(seq) DESC`, SideDutyFailedKind, runSideDutyFailedKind)
	if err != nil {
		return nil, err
	}
	type candidate struct {
		duty string
		seq  int64
	}
	var active []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.duty, &c.seq); err != nil {
			rows.Close()
			return nil, err
		}
		if c.seq > clearedSeq[c.duty] {
			active = append(active, c)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	var out []Alarm
	for _, c := range active {
		var at int64
		var detail string
		if err := r.QueryRow(`SELECT ts, coalesce(json_extract(payload, '$.detail'), '') FROM events WHERE seq = ?`, c.seq).Scan(&at, &detail); err != nil {
			return nil, err
		}
		duty := c.duty
		if duty == "" {
			duty = "side-duty"
		}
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
	return out, nil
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
