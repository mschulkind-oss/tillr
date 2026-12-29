package alarms

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	RevertMachineryFailed      = "revert-machinery-failed"
	RevertMachineryFailedKind  = "drain.revert-machinery-failed"
	RevertMachineryClearedKind = "drain.revert-machinery-cleared"

	RollingUnknown            = "rolling-unknown"
	RollingUnknownKind        = "drain.rolling-unknown"
	RollingUnknownClearedKind = "drain.rolling-unknown-cleared"

	RollingRedUnfiled     = "rolling-red-unfiled"
	RollingRedUnfiledKind = "drain.rolling-red-unfiled"
	RollingRedFiledKind   = "drain.rolling-red-filed"

	HeavyFault            = "heavy-fault"
	HeavyFaultClearedKind = "drain.heavy-fault-cleared"

	BumpLandingsFailed      = "bump-landings-failed"
	BumpLandingsFailedKind  = "drain.bump-landings-failed"
	BumpLandingsClearedKind = "drain.bump-landings-cleared"

	TrunkReplayUnknown     = "trunk-replay-unknown"
	TrunkReplayUnknownKind = "drain.trunk-replay-unknown"
	TrunkReplayClearedKind = "drain.trunk-replay-cleared"
)

func init() {
	for _, kind := range []string{
		RevertMachineryFailedKind,
		RevertMachineryClearedKind,
		RollingUnknownKind,
		RollingUnknownClearedKind,
		RollingRedUnfiledKind,
		RollingRedFiledKind,
		HeavyFaultClearedKind,
		BumpLandingsFailedKind,
		BumpLandingsClearedKind,
		TrunkReplayUnknownKind,
		TrunkReplayClearedKind,
	} {
		if err := event.Register(kind, "drain"); err != nil {
			panic(err)
		}
	}
}

func trunkProofAlarms(r *store.Reader) ([]Alarm, error) {
	var out []Alarm
	for _, fn := range []func(*store.Reader) (*Alarm, error){
		revertMachineryAlarm,
		rollingUnknownAlarm,
		rollingRedUnfiledAlarm,
		ReadHeavyFault,
		bumpLandingsAlarm,
		trunkReplayUnknownAlarm,
	} {
		a, err := fn(r)
		if err != nil {
			return nil, err
		}
		if a != nil {
			out = append(out, *a)
		}
	}
	return out, nil
}

func eventAlarm(r *store.Reader, kind, backend, failedKind, clearedKind, defaultCause, clears, command string) (*Alarm, error) {
	var at int64
	var detail string
	err := r.QueryRow(`SELECT ts,
 coalesce(json_extract(payload,'$.detail'), '')
FROM events
WHERE kind = ?
 AND seq > COALESCE((SELECT seq FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1), 0)
ORDER BY seq DESC LIMIT 1`, failedKind, clearedKind).Scan(&at, &detail)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if detail == "" {
		detail = defaultCause
	}
	return &Alarm{
		Kind:    kind,
		Backend: backend,
		Since:   easternTime(time.UnixMilli(at)),
		Cause:   detail,
		Clears:  clears,
		Command: command,
	}, nil
}

func revertMachineryAlarm(r *store.Reader) (*Alarm, error) {
	return eventAlarm(r,
		RevertMachineryFailed, "revert",
		RevertMachineryFailedKind, RevertMachineryClearedKind,
		"automatic revert machinery failed",
		"a revert succeeds or is dropped",
		"repair the revert worktree or git state, then tillr drain clear-fault",
	)
}

func rollingUnknownAlarm(r *store.Reader) (*Alarm, error) {
	var runID, baseSHA, tipSHA, outcome string
	var at int64
	err := r.QueryRow(`SELECT run_id, base_sha, tip_sha, outcome, at FROM rolling_runs ORDER BY at DESC, rowid DESC LIMIT 1`).
		Scan(&runID, &baseSHA, &tipSHA, &outcome, &at)
	if missingTable(err, "rolling_runs") || errors.Is(err, sql.ErrNoRows) {
		return eventAlarm(r,
			RollingUnknown, "rolling",
			RollingUnknownKind, RollingUnknownClearedKind,
			"a rolling run could not judge the trunk",
			"a rolling run judges the trunk",
			"repair the rolling tier program so it produces a verdict",
		)
	}
	if err != nil {
		return nil, err
	}
	if outcome != "unknown" {
		return nil, nil
	}
	cause := fmt.Sprintf("rolling run %s (%s..%s) ended unknown without a verdict", runID, shortRev(baseSHA), shortRev(tipSHA))
	if ev, evErr := eventAlarm(r, RollingUnknown, "rolling", RollingUnknownKind, RollingUnknownClearedKind, "", "", ""); evErr == nil && ev != nil && ev.Cause != "" {
		cause = ev.Cause
	}
	return &Alarm{
		Kind:    RollingUnknown,
		Backend: "rolling",
		Since:   easternTime(time.UnixMilli(at)),
		Cause:   cause,
		Clears:  "a rolling run judges the trunk",
		Command: "repair the rolling tier program so it produces a verdict",
	}, nil
}

func rollingRedUnfiledAlarm(r *store.Reader) (*Alarm, error) {
	var tipSHA, outcome string
	var at int64
	err := r.QueryRow(`SELECT last_tip_sha, last_outcome, last_run_at FROM rolling_state WHERE id = 1`).
		Scan(&tipSHA, &outcome, &at)
	if missingTable(err, "rolling_state") || errors.Is(err, sql.ErrNoRows) {
		return eventAlarm(r,
			RollingRedUnfiled, "rolling",
			RollingRedUnfiledKind, RollingRedFiledKind,
			"rolling tier found trunk red but filing the fixer failed",
			"the trunk fixer is filed or the trunk becomes green",
			"inspect the fixer filing error and file or repair the trunk fixer",
		)
	}
	if err != nil {
		return nil, err
	}
	if outcome != "red-unfiled" {
		return nil, nil
	}
	cause := fmt.Sprintf("rolling run on %s was red, but filing the trunk fixer failed", shortRev(tipSHA))
	if ev, evErr := eventAlarm(r, RollingRedUnfiled, "rolling", RollingRedUnfiledKind, RollingRedFiledKind, "", "", ""); evErr == nil && ev != nil && ev.Cause != "" {
		cause = ev.Cause
	}
	return &Alarm{
		Kind:    RollingRedUnfiled,
		Backend: "rolling",
		Since:   easternTime(time.UnixMilli(at)),
		Cause:   cause,
		Clears:  "the trunk fixer is filed or the trunk becomes green",
		Command: "inspect the fixer filing error and file or repair the trunk fixer",
	}, nil
}

// ReadHeavyFault reads only the fault that controls heavy-proof admission.
func ReadHeavyFault(r *store.Reader) (*Alarm, error) {
	var faultSeq, at int64
	var tip, detail string
	err := r.QueryRow(`SELECT seq, ts,
 coalesce(json_extract(payload,'$.tip_sha'), json_extract(payload,'$.tip'), ''),
 coalesce(json_extract(payload,'$.detail'), json_extract(payload,'$.error'), '')
FROM events
WHERE kind = 'drain.heavy-fault'
ORDER BY seq DESC LIMIT 1`).Scan(&faultSeq, &at, &tip, &detail)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cleared bool
	if err := r.QueryRow(`SELECT EXISTS (
  SELECT 1 FROM events WHERE kind = ? AND seq > ?
) OR EXISTS (
  SELECT 1 FROM events
  WHERE kind = 'drain.heavy-progress' AND seq > ?
    AND json_extract(payload,'$.phase') = 'ended'
    AND json_extract(payload,'$.outcome') IN ('green', 'red')
)`, HeavyFaultClearedKind, faultSeq, faultSeq).Scan(&cleared); err != nil {
		return nil, err
	}
	if cleared {
		return nil, nil
	}
	cause := detail
	if cause == "" {
		cause = "after-merge heavy proof faulted"
	} else if tip != "" {
		cause = fmt.Sprintf("after-merge heavy proof at %s faulted: %s", shortRev(tip), detail)
	}
	return &Alarm{
		Kind:    HeavyFault,
		Backend: "heavy",
		Since:   easternTime(time.UnixMilli(at)),
		Cause:   cause,
		Clears:  "an after-merge heavy proof completes",
		Command: "repair the after-merge heavy runner or supervisor fault",
	}, nil
}

func bumpLandingsAlarm(r *store.Reader) (*Alarm, error) {
	return eventAlarm(r,
		BumpLandingsFailed, "rolling",
		BumpLandingsFailedKind, BumpLandingsClearedKind,
		"recording the landing count failed; the trunk proof trigger may be lost",
		"the next landing count write succeeds",
		"repair the store write failure so landings trigger the trunk proof",
	)
}

func trunkReplayUnknownAlarm(r *store.Reader) (*Alarm, error) {
	a, err := eventAlarm(r,
		TrunkReplayUnknown, "replay",
		TrunkReplayUnknownKind, TrunkReplayClearedKind,
		"trunk replay could not judge",
		"a base replay produces a verdict or an after-merge heavy proof is green",
		"repair the replay program so base checks can be judged",
	)
	if a == nil || err != nil {
		return a, err
	}
	// Under after-merge gate policy no pre-dispatch base replay runs, so a green
	// after-merge heavy proof is the only verdict that can retire the alarm.
	green, err := greenHeavyProofAfterActiveTrunkReplayUnknown(r)
	if err != nil || green {
		return nil, err
	}
	return a, nil
}

// greenHeavyProofAfterActiveTrunkReplayUnknown reports whether an after-merge heavy proof
// ended green after the newest unresolved trunk-replay-unknown event.
func greenHeavyProofAfterActiveTrunkReplayUnknown(r *store.Reader) (bool, error) {
	var green bool
	err := r.QueryRow(`SELECT EXISTS (
  SELECT 1 FROM events
  WHERE kind = 'drain.heavy-progress'
    AND seq > (
      SELECT seq FROM events
      WHERE kind = ? AND seq > COALESCE((SELECT seq FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1), 0)
      ORDER BY seq DESC LIMIT 1)
    AND json_extract(payload,'$.phase') = 'ended'
    AND json_extract(payload,'$.outcome') = 'green'
)`, TrunkReplayUnknownKind, TrunkReplayClearedKind).Scan(&green)
	return green, err
}

func shortRev(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	if sha == "" {
		return "unknown"
	}
	return sha
}
