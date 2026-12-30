// Package alarms projects operator alarms from store facts without linking the drain writer.
package alarms

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/mschulkind-oss/tillr-drain/quota"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	Closed                  = "backend-closed"
	Window                  = "backend-window"
	Judge                   = "judge-backend-unavailable"
	DiskBudgetDeadlockAlarm = "disk-budget-deadlock-all-idle-pinned"
)

var eastern = func() *time.Location {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		panic(err)
	}
	return loc
}()

func easternTime(t time.Time) string { return t.In(eastern).Format("2006-01-02 15:04:05 MST") }

type Alarm struct {
	Kind    string   `json:"kind"`
	Backend string   `json:"backend"`
	Since   string   `json:"since"`
	Cause   string   `json:"cause"`
	Clears  string   `json:"clears"`
	Command string   `json:"command"`
	Items   []string `json:"items"`
	Lanes   []string `json:"lanes"`
	// Mover, Phase and Probe are set on backend-closed and judge-backend-unavailable alarms:
	// who moves next, projected from store events, and the latest recorded probe.
	Mover string       `json:"mover,omitempty"`
	Phase string       `json:"phase,omitempty"`
	Probe *ProbeStatus `json:"probe,omitempty"`
}

func (a Alarm) Key() string { return a.Kind + ":" + a.Backend }

func (a Alarm) String() string {
	mover := a.Mover
	if mover == "" {
		mover = "operator"
	}
	out := fmt.Sprintf("ALARM %s (%s), since %s: %s; %d item(s) [%s], %d lane(s) [%s]; clears: %s; %s: %s",
		a.Kind, a.Backend, a.Since, a.Cause, len(a.Items), strings.Join(a.Items, ", "), len(a.Lanes), strings.Join(a.Lanes, ", "), a.Clears, mover, a.Command)
	if a.Probe != nil {
		out += "; last probe " + a.Probe.String()
	}
	return out
}

func Print(w io.Writer, active []Alarm) error {
	for _, a := range active {
		if _, err := fmt.Fprintln(w, a); err != nil {
			return err
		}
	}
	return nil
}

// Policy describes only the quota readers selected in the active policy.
// With no policy, recorded readings themselves describe their command and reserve.
type Policy struct {
	Backends map[string]Backend `json:"backends"`
	Since    time.Time          `json:"-"`
}

type Backend struct {
	Quota   []string `json:"quota"`
	Reserve float64  `json:"reserve"`
}

func Read(r *store.Reader, now time.Time, policy *Policy, current ...Hold) ([]Alarm, error) {
	stored, err := ReadStored(r)
	if err != nil {
		return nil, err
	}
	return stored.At(r, now, policy, current...)
}

// Stored is the part of Read's answer that is a function of the store's contents alone:
// the infrastructure alarms, the store-roll alarm and the holds that attribute them. It
// is the expensive part (the infrastructure query joins the event log), and it does not
// change with the clock, so a caller that reads alarms repeatedly can keep one while the
// store is unchanged and ask At for the clock-dependent quota alarms on each read.
type Stored struct {
	infra, rolls, piSettledIdle, settingsDrift, gateStart, installedGateFault, trunkProof, unknownBackendState, sideDuty, diskDeadlock []Alarm
	unsettledWatch                                                                                                                     unsettledWatchSummary
	holds                                                                                                                              []Hold
	holdsErr                                                                                                                           error
}

// ReadStored reads the clock-independent part of the alarms.
func ReadStored(r *store.Reader) (*Stored, error) {
	infra, err := infrastructure(r)
	if err != nil {
		return nil, err
	}
	rolls, err := storeRollAlarm(r)
	if err != nil {
		return nil, err
	}
	piSettledIdle, err := piSettledIdleAlarm(r)
	if err != nil {
		return nil, err
	}
	settingsDrift, err := settingsDriftAlarm(r)
	if err != nil {
		return nil, err
	}
	gateStart, err := gateStartAlarm(r)
	if err != nil {
		return nil, err
	}
	installedGateFault, err := installedGateFaultAlarm(r)
	if err != nil {
		return nil, err
	}
	trunkProof, err := trunkProofAlarms(r)
	if err != nil {
		return nil, err
	}
	unknownBackendState, err := unknownBackendStateAlarms(r)
	if err != nil {
		return nil, err
	}
	sideDuty, err := sideDutyAlarms(r)
	if err != nil {
		return nil, err
	}
	diskDeadlock, err := diskBudgetDeadlockAlarms(r)
	if err != nil {
		return nil, err
	}
	unsettledWatch, err := readUnsettledWatchAlerts(r)
	if err != nil {
		return nil, err
	}
	s := &Stored{infra: infra, rolls: rolls, piSettledIdle: piSettledIdle, settingsDrift: settingsDrift, gateStart: gateStart, installedGateFault: installedGateFault, trunkProof: trunkProof, unknownBackendState: unknownBackendState, sideDuty: sideDuty, diskDeadlock: diskDeadlock, unsettledWatch: unsettledWatch}
	// Read holds only for the cases Read read them in: when nothing is active before the
	// quota alarms, At needs them only if a quota alarm appears, so the read is kept either
	// way and its error is reported only when At needs the holds.
	s.holds, s.holdsErr = readHolds(r, time.Time{})
	return s, nil
}

// At is Read's answer for the clock now: the stored alarms plus the quota alarms the
// policy and the clock make active. r answers the quota readings, which are cheap.
func (s *Stored) At(r *store.Reader, now time.Time, policy *Policy, current ...Hold) ([]Alarm, error) {
	windows, err := quotaAlarms(r, now, policy)
	if err != nil {
		return nil, err
	}
	var active []Alarm
	for _, a := range s.infra {
		if policy != nil && a.Kind == Closed {
			if _, ok := policy.Backends[a.Backend]; !ok {
				continue
			}
		}
		active = append(active, a)
	}
	active = append(active, windows...)
	active = append(active, s.rolls...)
	active = append(active, s.piSettledIdle...)
	active = append(active, s.settingsDrift...)
	active = append(active, s.gateStart...)
	active = append(active, s.installedGateFault...)
	active = append(active, s.trunkProof...)
	active = append(active, s.unknownBackendState...)
	active = append(active, s.sideDuty...)
	active = append(active, s.diskDeadlock...)
	unsettled, err := s.unsettledWatch.alarm(r, now)
	if err != nil {
		return nil, err
	}
	if unsettled != nil {
		active = append(active, *unsettled)
	}
	if len(active) == 0 {
		return active, nil
	}
	if s.holdsErr != nil {
		return nil, s.holdsErr
	}
	holds := make([]Hold, 0, len(s.holds))
	for _, hold := range s.holds {
		if hold.ResetAt == 0 || hold.ResetAt > now.UnixMilli() {
			holds = append(holds, hold)
		}
	}
	return attribute(active, append(holds, current...)), nil
}

// The saved closes bit is the measured availability fact, not an inference from
// a nonzero exit code. A later ending or successful probe supersedes it in event order.
func infrastructure(r *store.Reader) ([]Alarm, error) {
	rows, err := r.Query(`SELECT o.terminal_seq, e.ts, e.payload
  FROM backend_outcomes o JOIN events e ON e.seq=o.terminal_seq
  WHERE o.closes=1
  ORDER BY o.terminal_seq DESC`)
	if missingTable(err, "backend_outcomes") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	type closedCandidate struct {
		seq        int64
		ts         int64
		backend    string
		runID      string
		state      string
		exit       string
		stderrTail string
	}
	newestByBackend := map[string]closedCandidate{}
	var order []string
	for rows.Next() {
		var seq, ts int64
		var raw []byte
		if err := rows.Scan(&seq, &ts, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		var rec struct {
			Backend    string `json:"backend"`
			RunID      string `json:"run_id"`
			State      string `json:"state"`
			ExitCode   *int   `json:"exit_code"`
			StderrTail string `json:"stderr_tail"`
		}
		if err := json.Unmarshal(raw, &rec); err != nil {
			rows.Close()
			return nil, err
		}
		if rec.Backend == "" || rec.Backend == "command" {
			continue
		}
		if _, seen := newestByBackend[rec.Backend]; seen {
			continue
		}
		exit := "no exit code"
		if rec.ExitCode != nil {
			exit = fmt.Sprintf("exit %d", *rec.ExitCode)
		}
		newestByBackend[rec.Backend] = closedCandidate{
			seq:        seq,
			ts:         ts,
			backend:    rec.Backend,
			runID:      rec.RunID,
			state:      rec.State,
			exit:       exit,
			stderrTail: rec.StderrTail,
		}
		order = append(order, rec.Backend)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(order) == 0 {
		return nil, nil
	}
	sort.Strings(order)
	var out []Alarm
	for _, name := range order {
		c := newestByBackend[name]
		var superseded bool
		if err := r.QueryRow(`SELECT EXISTS (
  SELECT 1 FROM events p
  WHERE p.kind='drain.backend-probe' AND p.object_id=? AND p.seq>?
    AND json_extract(p.payload,'$.success')=1
)`, name, c.seq).Scan(&superseded); err != nil {
			return nil, err
		}
		if !superseded && c.runID != "" {
			if err := r.QueryRow(`SELECT EXISTS (
  SELECT 1 FROM events p
  WHERE p.kind='call.offered' AND json_valid(p.payload)
    AND json_extract(p.payload,'$.run_id')=?
    AND json_extract(p.payload,'$.terminal_seq')=?
)`, c.runID, c.seq).Scan(&superseded); err != nil {
				return nil, err
			}
		} else if !superseded {
			if err := r.QueryRow(`SELECT EXISTS (
  SELECT 1 FROM events p
  WHERE p.kind='call.offered' AND json_extract(p.payload,'$.terminal_seq')=?
)`, c.seq).Scan(&superseded); err != nil {
				return nil, err
			}
		}
		if !superseded {
			var one int
			err := r.QueryRow(`SELECT 1 FROM events e JOIN backend_outcomes o ON o.terminal_seq=e.seq
  WHERE e.kind='run.finish' AND e.seq>? AND o.closes=0 AND o.class NOT IN ('interrupted', 'infrastructure')
    AND json_extract(e.payload,'$.backend')=?
  ORDER BY e.seq ASC LIMIT 1`, c.seq, name).Scan(&one)
			if err == nil {
				superseded = true
			} else if !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
		if superseded {
			continue
		}
		var cause string
		_ = r.QueryRow(`SELECT COALESCE(json_extract(payload,'$.cause'), '') FROM events
  WHERE kind='drain.backend-outcome' AND object_id=? AND json_extract(payload,'$.terminal_seq')=?
  ORDER BY seq DESC LIMIT 1`, name, c.seq).Scan(&cause)
		if cause == "" {
			cause = fmt.Sprintf("infrastructure failure: run %s (%s, %s)", c.runID, c.state, c.exit)
			if tail := strings.TrimSpace(c.stderrTail); tail != "" {
				cause += ": " + strings.ReplaceAll(tail, "\n", " | ")
			}
		}
		phase, mover, command, probe, err := closedMover(r, name, c.seq)
		if err != nil {
			return nil, err
		}
		out = append(out, Alarm{Kind: Closed, Backend: name, Since: easternTime(time.UnixMilli(c.ts)),
			Cause:   cause,
			Clears:  "a successful probe or a later non-infrastructure ending",
			Command: command, Mover: mover, Phase: phase, Probe: probe})
	}
	return out, nil
}

func diskBudgetDeadlockAlarms(r *store.Reader) ([]Alarm, error) {
	var seq, ts int64
	var raw []byte
	err := r.QueryRow(`SELECT seq, ts, payload FROM events WHERE kind='drain.worktree-budget-overshoot' ORDER BY seq DESC LIMIT 1`).Scan(&seq, &ts, &raw)
	if errors.Is(err, sql.ErrNoRows) || missingTable(err, "events") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cleared int
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind='drain.worktree-budget-overshoot-cleared' AND seq>?)`, seq).Scan(&cleared); err != nil {
		return nil, err
	}
	if cleared == 1 {
		return nil, nil
	}
	var p struct {
		TotalBytes          int64 `json:"total_bytes"`
		DiskBudgetBytes     int64 `json:"disk_budget_bytes"`
		HoldingNewWorktrees bool  `json:"holding_new_worktrees"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || !p.HoldingNewWorktrees {
		return nil, nil
	}
	return []Alarm{{
		Kind:    DiskBudgetDeadlockAlarm,
		Backend: "worktrees",
		Since:   easternTime(time.UnixMilli(ts)),
		Cause:   fmt.Sprintf("worktree disk budget overshoot (%d bytes > %d budget) with no unpinned idle worktrees to evict", p.TotalBytes, p.DiskBudgetBytes),
		Clears:  "freeing or unpinning worktrees below the disk budget",
		Command: "tillr-drain dispose-ended --root .",
		Mover:   "operator",
	}}, nil
}

func quotaAlarms(r *store.Reader, now time.Time, policy *Policy) ([]Alarm, error) {
	statuses, err := quota.ReadStatuses(r)
	if err != nil {
		return nil, err
	}
	byBackend := map[string]quota.QuotaStatus{}
	for _, q := range statuses {
		byBackend[q.Backend] = q
	}
	active, err := refusalWindows(r, now)
	if err != nil {
		return nil, err
	}
	if policy != nil {
		for name := range active {
			if _, ok := policy.Backends[name]; !ok {
				delete(active, name)
			}
		}
	}
	configured := map[string]Backend{}
	if policy != nil {
		configured = policy.Backends
	} else {
		for name, q := range byBackend {
			configured[name] = Backend{Reserve: q.Reserve}
		}
	}
	for name, b := range configured {
		if policy != nil && len(b.Quota) == 0 {
			continue
		}
		q, found := byBackend[name]
		command, _ := json.Marshal(b.Quota)
		cause := ""
		since := q.ObservedAt
		var reset time.Time
		switch {
		case !found:
			cause = "no quota reading recorded"
			since = policy.Since
		case policy != nil && q.Command != string(command):
			cause = "no reading for the active quota command"
		case q.Error != "":
			cause = "quota probe failed: " + q.Error
		case now.Before(q.ObservedAt.Truncate(time.Second)) || now.Sub(q.ObservedAt) > quota.ProbeInterval:
			cause = "quota reading is stale"
		default:
			var limits []string
			for _, w := range q.Windows {
				if w.ResetAt != nil && !w.ResetAt.After(now) {
					cause = "quota reading predates the provider reset"
					break
				}
				if w.Fraction >= 1-b.Reserve {
					limits = append(limits, fmt.Sprintf("%s quota usage %g reached the admission limit %g", w.Kind, w.Fraction, 1-b.Reserve))
					if w.ResetAt != nil && w.ResetAt.After(reset) {
						reset = *w.ResetAt
					}
				}
			}
			if cause == "" {
				cause = strings.Join(limits, "; ")
			} else {
				reset = time.Time{}
			}
		}
		if cause == "" {
			continue
		}
		clears := "a fresh successful quota reading below the reserve limit"
		if !reset.IsZero() {
			clears += "; provider reset " + easternTime(reset)
		}
		if old, ok := active[name]; ok {
			old.Cause += "; " + cause
			old.Clears += " and " + clears
			active[name] = old
			continue
		}
		sinceText := "not recorded"
		if !since.IsZero() {
			sinceText = easternTime(since)
		}
		active[name] = Alarm{Kind: Window, Backend: name, Since: sinceText, Cause: cause, Clears: clears, Command: quotaMove}
	}
	if policy != nil {
		for name, q := range byBackend {
			if _, ok := policy.Backends[name]; ok || q.Error == "" {
				continue
			}
			sinceText := "not recorded"
			if !q.ObservedAt.IsZero() {
				sinceText = easternTime(q.ObservedAt)
			}
			active[name] = Alarm{
				Kind:    Window,
				Backend: name,
				Since:   sinceText,
				Cause:   "quota probe failed: " + q.Error,
				Clears:  "a fresh successful quota reading below the reserve limit",
				Command: quotaMove,
			}
		}
	}
	out := make([]Alarm, 0, len(active))
	for _, a := range active {
		out = append(out, a)
	}
	return out, nil
}

const quotaMove = "wait for the provider reset or repair the quota probe; inspect with tillr view waiting --store <store>, or deliberately edit the backend policy"

func refusalWindows(r *store.Reader, now time.Time) (map[string]Alarm, error) {
	out := map[string]Alarm{}
	query := `SELECT w.backend,w.kind,w.run_id,w.reset_at,
  (SELECT max(e.ts) FROM events e WHERE e.kind='run.finish' AND e.object_id=w.run_id)
  FROM backend_windows w WHERE w.reset_at>?`
	if hasClosureState, err := hasBackendClosureColumn(r); err == nil && hasClosureState {
		query = `SELECT w.backend,w.kind,w.run_id,w.reset_at,
  (SELECT max(e.ts) FROM events e WHERE e.kind='run.finish' AND e.object_id=w.run_id)
  FROM backend_windows w WHERE w.closure_state='closed' AND w.reset_at>?`
	}
	rows, err := r.Query(query, now.UnixMilli())
	if missingTable(err, "backend_windows") {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, kind, runID string
		var reset int64
		var since *int64
		if err := rows.Scan(&name, &kind, &runID, &reset, &since); err != nil {
			return nil, err
		}
		stamp := "not recorded"
		if since != nil {
			stamp = easternTime(time.UnixMilli(*since))
		}
		out[name] = Alarm{Kind: Window, Backend: name, Since: stamp, Cause: fmt.Sprintf("%s quota refusal recorded by run %s", kind, runID),
			Clears: "provider reset " + easternTime(time.UnixMilli(reset)), Command: quotaMove}
	}
	return out, rows.Err()
}

func hasBackendClosureColumn(r *store.Reader) (bool, error) {
	rows, err := r.Query(`PRAGMA table_info(backend_windows)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == "closure_state" {
			return true, nil
		}
	}
	return false, rows.Err()
}

func missingTable(err error, name string) bool {
	return err != nil && strings.Contains(err.Error(), "no such table: "+name)
}

// Hold is an observed item decision used only to attribute an active alarm.
type Hold struct {
	Item, Lane, Reason, Backends string
	Judge                        bool
	ResetAt                      int64
}

func readHolds(r *store.Reader, now time.Time) ([]Hold, error) {
	// Old stores may lack dispatch metadata. Those stores cannot attribute a
	// backend hold, but can still surface measured backend facts.
	rows, err := r.Query(`WITH latest AS (
  SELECT *,row_number() OVER (PARTITION BY item_id ORDER BY dispatched_at DESC,rowid DESC) AS newest
  FROM dispatches
  WHERE item_id IN (SELECT item_id FROM items WHERE state IN ('in-queue','in-progress','blocked'))
 ) SELECT d.item_id,coalesce(d.lane_id,''),d.reason,coalesce(d.deferred_by,''),
 coalesce(d.seat='review' AND EXISTS (SELECT 1 FROM events c WHERE c.object_id=d.run_id
  AND c.kind IN ('drain.candidate','drain.prepared-candidate')),0)
 FROM latest d
 WHERE newest=1 AND action='hold' AND reason IN ('backend-closed','backend-window')`)
	var out []Hold
	if err == nil {
		for rows.Next() {
			var h Hold
			if err := rows.Scan(&h.Item, &h.Lane, &h.Reason, &h.Backends, &h.Judge); err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, h)
		}
		err = rows.Err()
		rows.Close()
	}
	if err != nil && !missingTable(err, "dispatches") && !missingTable(err, "items") && !strings.Contains(err.Error(), "no such column: d.") {
		return nil, err
	}
	// Judge is set for a review-seat hold on the judge's own run. Post-gate readers
	// journal their requests with a seat, so both kinds of run are attributed here.
	rows, err = r.Query(`WITH jr AS MATERIALIZED (
  SELECT object_id,payload FROM events WHERE kind='drain.judge.request' AND json_valid(payload)
 ) SELECT p.item_id,coalesce(l.lane_id,''),p.backend,
  EXISTS(SELECT 1 FROM jr j WHERE j.object_id=p.run_id
    AND json_extract(j.payload,'$.seat')='review')
  FROM quota_pauses p
  JOIN items i ON i.item_id=p.item_id AND i.state IN ('in-queue','in-progress','blocked')
  LEFT JOIN lanes l ON l.lane_id=p.lane_id AND l.run_id=p.run_id WHERE p.state='waiting'`)
	if err != nil && !missingTable(err, "quota_pauses") && !missingTable(err, "items") {
		return nil, err
	}
	if err == nil {
		for rows.Next() {
			h := Hold{Reason: Window}
			if err := rows.Scan(&h.Item, &h.Lane, &h.Backends, &h.Judge); err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, h)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	hasClosure, err := hasBackendClosureColumn(r)
	if err != nil || !hasClosure {
		if missingTable(err, "backend_windows") {
			return out, nil
		}
		return out, err
	}
	rows, err = r.Query(`WITH jr AS MATERIALIZED (
  SELECT object_id,payload FROM events WHERE kind='drain.judge.request' AND json_valid(payload)
 ) SELECT coalesce(json_extract(j.payload,'$.item_id'),''),
  coalesce(json_extract(j.payload,'$.request.lane_id'),''),b.backend,
  json_extract(j.payload,'$.seat')='review',b.reset_at
  FROM backend_windows b JOIN jr j ON j.object_id=b.run_id
  JOIN items i ON i.item_id=json_extract(j.payload,'$.item_id') AND i.state IN ('in-queue','in-progress','blocked')
  WHERE b.closure_state='closed'
    AND json_extract(j.payload,'$.seat') IN ('review','compliance')`)
	if missingTable(err, "backend_windows") || missingTable(err, "items") {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		h := Hold{Reason: Window}
		if err := rows.Scan(&h.Item, &h.Lane, &h.Backends, &h.Judge, &h.ResetAt); err != nil {
			return nil, err
		}
		if now.IsZero() || h.ResetAt > now.UnixMilli() {
			out = append(out, h)
		}
	}
	return out, rows.Err()
}

func attribute(active []Alarm, holds []Hold) []Alarm {
	judges := map[string]Alarm{}
	for i, a := range active {
		items, lanes := map[string]bool{}, map[string]bool{}
		for _, h := range holds {
			if h.Reason != a.Kind {
				continue
			}
			matched := false
			for _, name := range strings.Split(h.Backends, ",") {
				matched = matched || strings.TrimSpace(name) == a.Backend
			}
			if !matched {
				continue
			}
			items[h.Item] = true
			if h.Lane != "" {
				lanes[h.Lane] = true
			}
			if h.Judge {
				j, ok := judges[a.Backend]
				if !ok {
					j = a
					j.Kind = Judge
					j.Cause = "review seat: " + a.Cause
				}
				if ok && !strings.Contains(j.Cause, a.Cause) {
					j.Cause += "; " + a.Cause
					j.Clears += "; " + a.Clears
					j.Command += "; " + a.Command
				}
				j.Items = appendUnique(j.Items, h.Item)
				if h.Lane != "" {
					j.Lanes = appendUnique(j.Lanes, h.Lane)
				}
				judges[a.Backend] = j
			}
		}
		a.Items, a.Lanes = sorted(items), sorted(lanes)
		active[i] = a
	}
	for _, j := range judges {
		sort.Strings(j.Items)
		if j.Lanes == nil {
			j.Lanes = []string{}
		}
		sort.Strings(j.Lanes)
		active = append(active, j)
	}
	sort.Slice(active, func(i, j int) bool { return active[i].Key() < active[j].Key() })
	return active
}

func appendUnique(xs []string, x string) []string {
	for _, s := range xs {
		if x == s {
			return xs
		}
	}
	return append(xs, x)
}
func sorted(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for x := range set {
		out = append(out, x)
	}
	sort.Strings(out)
	return out
}
