package dutysched

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/loops"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// Scheduler evaluates every declared duty from one durable pass.
type Scheduler struct {
	Root      string
	StorePath string
	Now       func() time.Time
	Deliver   Deliver
}

// StepResult summarizes one unified pass. Next names the first outstanding
// action even if it is not due for delivery or the responder is detached.
type StepResult struct {
	Outputs   []Output
	Next      *Output
	NextDelay time.Duration
}

// Step reads durable evidence before recording one ranked decision for each
// responsibility. It never dispatches work.
func (s *Scheduler) Step(ctx context.Context) (StepResult, error) {
	configs, err := loops.LoadDir(filepath.Join(s.Root, "config", "tillr", "loops"))
	if err != nil {
		return StepResult{NextDelay: 5 * time.Minute}, fmt.Errorf("dutysched: load configs: %w", err)
	}
	ws, err := store.Open(ctx, s.StorePath, true)
	if err != nil {
		return StepResult{NextDelay: 5 * time.Minute}, fmt.Errorf("dutysched: open store: %w", err)
	}
	defer ws.Close()
	now := time.Now().UTC()
	if s.Now != nil {
		now = s.Now().UTC()
	}
	var result StepResult
	var duties []plannedDuty
	for _, cfg := range configs {
		if cfg.Responsibility == "" {
			continue
		}
		def, err := definitionFromConfig(cfg)
		if err != nil {
			return result, err
		}
		duties = append(duties, plannedDuty{input: Input{Definition: def, Now: now}})
		if cfg.Trigger.Interval != "" {
			interval, err := time.ParseDuration(cfg.Trigger.Interval)
			if err != nil {
				return result, fmt.Errorf("dutysched: trigger interval %s: %w", cfg.Trigger.Interval, err)
			}
			if result.NextDelay <= 0 || interval < result.NextDelay {
				result.NextDelay = interval
			}
		}
	}
	if err := planDuties(ctx, ws, s.Root, now, duties); err != nil {
		return result, err
	}
	orderDuties(duties)
	// Persist the whole briefing before offering the first action. Lower-priority
	// duties remain visible, but do not interrupt while this blocker is outstanding.
	for i := len(duties) - 1; i >= 0; i-- {
		deliver := Deliver(nil)
		if i == 0 {
			deliver = s.Deliver
		}
		if _, err := Evaluate(ctx, ws, duties[i].input, deliver); err != nil {
			return result, err
		}
	}
	for _, duty := range duties {
		result.Outputs = append(result.Outputs, duty.output)
	}
	if len(result.Outputs) > 0 && result.Outputs[0].Decision != Complete {
		result.Next = &result.Outputs[0]
	}
	if result.NextDelay <= 0 {
		result.NextDelay = 5 * time.Minute
	}
	return result, nil
}

func definitionFromConfig(cfg loops.Config) (Definition, error) {
	cadence, err := time.ParseDuration(cfg.Cadence)
	if err != nil {
		return Definition{}, fmt.Errorf("dutysched: cadence %s: %w", cfg.Cadence, err)
	}
	grace, err := time.ParseDuration(cfg.Grace)
	if err != nil {
		return Definition{}, fmt.Errorf("dutysched: grace %s: %w", cfg.Grace, err)
	}
	steps := make([]PressureStep, 0, len(cfg.PressureSteps))
	for _, configured := range cfg.PressureSteps {
		after, err := time.ParseDuration(configured.After)
		if err != nil {
			return Definition{}, fmt.Errorf("dutysched: pressure after %s: %w", configured.After, err)
		}
		steps = append(steps, PressureStep{After: after, Level: Decision(configured.Level)})
	}
	return Definition{Responsibility: cfg.Responsibility, Responder: cfg.Responder, Cadence: cadence, Grace: grace, PressureSteps: steps, Completion: cfg.Completion}, nil
}

func planDuties(ctx context.Context, s *store.Store, root string, now time.Time, duties []plannedDuty) error {
	var admission watch.Observation
	for _, duty := range duties {
		if duty.input.Definition.Responsibility == "drain-health" {
			// The live planner writes its actual ready/held counts to the telemetry
			// tier. Read them through the same adapter as the cutoff watch rule.
			source := watch.NewTillrStoreSource(s)
			source.Clock = func() time.Time { return now }
			samples, _, _, err := source.ReadWindow(ctx, 0, []string{"drain.cutoff-stalled", "drain.cutoff-stalled-cleared"})
			if err != nil {
				return err
			}
			for _, sample := range samples {
				if sample.Seq > admission.Seq {
					admission = sample
				}
			}
			break
		}
	}
	return s.ReadTx(ctx, func(r *store.Reader) error {
		revision, err := r.EventHeadSeq()
		if err != nil {
			return err
		}
		attached, err := readResponderAttachment(r)
		if err != nil {
			return err
		}
		for i := range duties {
			in := &duties[i].input
			in.ResponderAttached = attached
			in.Evidence = &Evidence{PlanRevision: revision}
			facts, err := readFacts(ctx, r, root, in.Definition.Responsibility, admission, in.Evidence)
			if err != nil {
				return fmt.Errorf("dutysched: read %s facts: %w", in.Definition.Responsibility, err)
			}
			if err := readAdvances(r, in.Definition.Responsibility, now, facts); err != nil {
				return err
			}
			in.Facts = facts
			duties[i].output, err = Plan(*in)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func readFacts(ctx context.Context, r *store.Reader, root, responsibility string, admission watch.Observation, evidence *Evidence) ([]Fact, error) {
	switch responsibility {
	case "drain-health":
		return readStarvedAdmission(r, admission, evidence)
	case "trunk-roll", "trunk-proof":
		return readTrunk(ctx, r, root, evidence)
	case "ticket-triage":
		if !tableExists(r, "external_ticket_links") || !tableExists(r, "external_ticket_triage") {
			return nil, nil
		}
		return readSubjects(r, `SELECT l.bridge_name || ':' || l.external_id, MIN(l.created_at)
   FROM external_ticket_links l
   LEFT JOIN external_ticket_triage t ON t.bridge_name=l.bridge_name AND t.external_id=l.external_id
   WHERE l.active=1 AND l.direction='inbound' AND t.route IS NULL
   GROUP BY l.bridge_name, l.external_id`, "Triage the ticket and record its route")
	case "watch-alerts":
		if !tableExists(r, "alert_episodes") {
			return nil, nil
		}
		return readSubjects(r, `SELECT alert_id, COALESCE(unsettled_at, opened_at) FROM alert_episodes
   WHERE state <> 'resolved' AND settlement_state <> 'settled'`, "Investigate the alert and record its disposition")
	default:
		return nil, nil
	}
}

func readSubjects(r *store.Reader, query, action string) ([]Fact, error) {
	rows, err := r.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var facts []Fact
	for rows.Next() {
		var subject string
		var at int64
		if err := rows.Scan(&subject, &at); err != nil {
			return nil, err
		}
		facts = append(facts, Fact{Subject: subject, ActionableAt: time.UnixMilli(at), NextAction: action})
	}
	return facts, rows.Err()
}

func readStarvedAdmission(r *store.Reader, sample watch.Observation, evidence *Evidence) ([]Fact, error) {
	if !tableExists(r, "items") || !tableExists(r, "runs") {
		return nil, nil
	}
	var live int
	if err := r.QueryRow(`SELECT COUNT(DISTINCT item_id) FROM runs WHERE state IN ('running','starting','waiting')`).Scan(&live); err != nil {
		return nil, err
	}
	evidence.Live = &live
	evidence.AdmissionRevision = sample.Seq
	if sample.Kind != "drain.cutoff-stalled" {
		return nil, nil
	}
	number := func(field string) (int64, error) {
		n, _ := sample.Fields[field].(json.Number)
		return n.Int64()
	}
	ready, err := number("loop_ready")
	if err != nil {
		return nil, fmt.Errorf("invalid cutoff-stalled loop_ready: %w", err)
	}
	running, err := number("loop_running")
	if err != nil {
		return nil, fmt.Errorf("invalid cutoff-stalled loop_running: %w", err)
	}
	readyCount := int(ready)
	evidence.Ready = &readyCount
	if ready != 0 || running != 0 || live != 0 {
		return nil, nil
	}
	var cutoff heavy.CutoffState
	if err := heavy.ReadCutoffFromReader(r, &cutoff); err != nil {
		return nil, err
	}
	if cutoff.Cutoff == nil || cutoff.Cutoff.Rank == "" || cutoff.Cutoff.Target != sample.Fields["cutoff"] {
		return nil, nil
	}
	named := map[string]bool{}
	ids, _ := sample.Fields["stuck_held_ids"].([]any)
	for _, id := range ids {
		if name, ok := id.(string); ok {
			named[name] = true
		}
	}
	// The telemetry names only a few IDs. Include other currently recorded
	// holds above the cutoff so an omitted, higher-ranked blocker can lead.
	decisions, err := readiness.ReadLatestDecisions(r)
	if err != nil {
		return nil, err
	}
	rows, err := r.Query(`SELECT item_id, rank, state, express, roadmap_milestone FROM items
  WHERE state IN ('in-queue','in-progress','blocked')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var facts []Fact
	for rows.Next() {
		var id, rank, state, milestone string
		var express bool
		if err := rows.Scan(&id, &rank, &state, &express, &milestone); err != nil {
			return nil, err
		}
		d := decisions[id]
		if strings.HasPrefix(d.Reason, "intake-source-paused") || strings.HasPrefix(d.Reason, "held behind milestone cutoff") || d.Reason == "not-due" {
			continue
		}
		blockedFixer := state == "blocked" && strings.HasPrefix(id, fixer.TrunkFixerPrefix)
		c := cutoff.Cutoff
		above := (rank != "" && rank <= c.Rank) || (express && rank == "") ||
			(c.Kind == "milestone" && c.Milestone != "" && c.Milestone == milestone) || (c.Kind == "item" && id == c.ItemID)
		if !blockedFixer && !named[id] && !(above && actionableHold(d)) {
			continue
		}
		// Don't re-age an ongoing starvation episode on a rename, re-rank, or
		// repeated recording of the same hold.
		at := time.UnixMilli(sample.TS)
		action := "Inspect and settle the admitted hold under its recorded release rules"
		if d.Reason != "" {
			action += " (" + d.Reason + ")"
		}
		facts = append(facts, Fact{Subject: id, Rank: rank, ActionableAt: at, NextAction: action, priority: starvedAdmission})
	}
	return facts, rows.Err()
}

func actionableHold(d readiness.ItemDecision) bool {
	if d.Action != "hold" {
		return false
	}
	switch d.Reason {
	case "", "blocked", "agent-limit", "backend-capped", "seat-capped", "work-capped", "no-lane":
		return false
	}
	return true
}

type trunkEvent struct {
	seq, at                               int64
	kind, subject, phase, outcome, detail string
}

func latestTrunkEvent(r *store.Reader, kind, filter string) (trunkEvent, error) {
	var e trunkEvent
	e.kind = kind
	err := r.QueryRow(`SELECT seq, ts, COALESCE(NULLIF(json_extract(payload,'$.tip_sha'), ''), NULLIF(json_extract(payload,'$.commit'),''), NULLIF(object_id,''), kind),
  COALESCE(json_extract(payload,'$.phase'),''), COALESCE(json_extract(payload,'$.outcome'),''), COALESCE(json_extract(payload,'$.detail'),'')
  FROM events WHERE kind=? `+filter+` ORDER BY seq DESC LIMIT 1`, kind).Scan(&e.seq, &e.at, &e.subject, &e.phase, &e.outcome, &e.detail)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return e, err
}

func readTrunk(ctx context.Context, r *store.Reader, root string, evidence *Evidence) ([]Fact, error) {
	progress, err := latestTrunkEvent(r, "drain.heavy-progress", "")
	if err != nil {
		return nil, err
	}
	verdict, err := latestTrunkEvent(r, "drain.heavy-progress", `AND json_extract(payload,'$.phase')='ended' AND json_extract(payload,'$.outcome') IN ('red','green')`)
	if err != nil {
		return nil, err
	}
	fault, err := latestTrunkEvent(r, "drain.heavy-fault", "")
	if err != nil {
		return nil, err
	}
	cleared, err := latestTrunkEvent(r, "drain.heavy-fault-cleared", "")
	if err != nil {
		return nil, err
	}
	if progress.seq > 0 {
		evidence.ProofTip, evidence.ProofState = progress.subject, progress.outcome
		if progress.phase != "ended" {
			evidence.ProofState = "running"
		}
	}
	var facts []Fact
	switch {
	case fault.seq > max(verdict.seq, cleared.seq):
		if fault.seq > progress.seq {
			evidence.ProofTip, evidence.ProofState = fault.subject, "fault"
		}
		facts = append(facts, trunkRepair(fault))
	case verdict.seq > 0 && verdict.outcome == "red":
		facts = append(facts, trunkRepair(verdict))
	}
	if len(facts) != 0 {
		if err := nameTrunkFixer(r, &facts[0]); err != nil {
			return nil, err
		}
	}
	roll, err := readRoll(ctx, r, root)
	if err != nil {
		return nil, err
	}
	if roll != nil {
		if len(facts) == 0 || facts[0].Subject != roll.Subject {
			facts = append(facts, *roll)
		} else if higherBlocker(*roll, facts[0]) {
			facts[0] = *roll
		}
	}
	return facts, nil
}

func readRoll(ctx context.Context, r *store.Reader, root string) (*Fact, error) {
	var latest trunkEvent
	for _, signal := range []struct{ kind, filter string }{
		{"drain.roll-pending", ""}, {"drain.roll-failed", ""},
		{"drain.post-landing-action", `AND json_extract(payload,'$.action')='roll'`},
	} {
		e, err := latestTrunkEvent(r, signal.kind, signal.filter)
		if err != nil {
			return nil, err
		}
		if e.seq > latest.seq {
			latest = e
		}
	}
	if latest.seq == 0 || (latest.kind == "drain.post-landing-action" && latest.detail == "") {
		return nil, nil
	}
	var installed bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND seq>?
   AND json_extract(payload,'$.role')=? AND json_extract(payload,'$.revision')=?
   AND COALESCE(json_extract(payload,'$.modified'),0)=0)`, restart.BuildKind, latest.seq, restart.RoleDrain, latest.subject).Scan(&installed); err != nil || installed {
		return nil, err
	}
	f := Fact{Subject: latest.subject, ActionableAt: time.UnixMilli(latest.at), NextAction: "Verify the roll against this tip"}
	if latest.kind != "drain.roll-pending" {
		superseded, err := rollSuperseded(ctx, r, root, latest)
		if err != nil || superseded {
			return nil, err
		}
		f.priority = unownedTrunkRepair
		f.NextAction = "Diagnose the failed roll for this tip and repair the reported failure"
	}
	return &f, nil
}

func rollSuperseded(ctx context.Context, r *store.Reader, root string, failed trunkEvent) (bool, error) {
	if !fullCommitID(failed.subject) {
		return false, nil
	}
	// Scenario admission describes a candidate, not the running executable.
	// Match their commits, not their digests, in failure → admission → start order.
	rows, err := r.Query(`SELECT DISTINCT json_extract(b.payload,'$.revision')
   FROM events b WHERE b.kind=? AND b.seq>? AND json_extract(b.payload,'$.role')=?
   AND json_extract(b.payload,'$.modified')=0 AND json_extract(b.payload,'$.revision')<>?
   AND EXISTS(SELECT 1 FROM events a WHERE a.kind=? AND a.seq>? AND a.seq<b.seq
    AND json_extract(a.payload,'$.commit')=json_extract(b.payload,'$.revision')
    AND json_extract(a.payload,'$.digest')<>'' AND json_extract(a.payload,'$.scenario_run')<>'')`,
		restart.BuildKind, failed.seq, restart.RoleDrain, failed.subject, restart.ScenarioAdmittedKind, failed.seq)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var revision string
		if err := rows.Scan(&revision); err != nil {
			return false, err
		}
		// Unknown commits and unavailable Git history are not evidence of replacement.
		if fullCommitID(revision) && heavy.GitCommandContext(ctx, root, "merge-base", "--is-ancestor", "--", failed.subject, revision).Run() == nil {
			return true, nil
		}
	}
	return false, rows.Err()
}

func fullCommitID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func trunkRepair(e trunkEvent) Fact {
	return Fact{Subject: e.subject, ActionableAt: time.UnixMilli(e.at), NextAction: "Bind the failure to this tip and assign a trunk repair", priority: unownedTrunkRepair}
}

func nameTrunkFixer(r *store.Reader, fact *Fact) error {
	if !tableExists(r, "items") || !tableExists(r, "runs") {
		return nil
	}
	prefix := fixer.ScopedTrunkFixerID(fact.Subject, "", 1)
	rows, err := r.Query(`SELECT i.item_id, i.rank, i.state, EXISTS(SELECT 1 FROM runs r WHERE r.item_id=i.item_id AND r.state IN ('running','starting','waiting'))
  FROM items i WHERE (i.item_id=? OR i.item_id GLOB ?)
  AND i.state NOT IN ('landed','closed','resolved-elsewhere') ORDER BY i.rank='', i.rank, i.item_id`, prefix, prefix+"-*")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, rank, state string
		var live bool
		if err := rows.Scan(&id, &rank, &state, &live); err != nil {
			return err
		}
		if state == "blocked" || !live {
			fact.Subject, fact.Rank = id, rank
			fact.priority = unownedTrunkRepair
			fact.NextAction = "Diagnose what prevents this trunk fixer from advancing and settle that hold"
			return nil
		}
		if fact.priority == unownedTrunkRepair {
			fact.Subject, fact.Rank = id, rank
			fact.priority = routine
			fact.NextAction = "Check the active trunk fixer's next recorded advance"
		}
	}
	if strings.HasPrefix(fact.Subject, fixer.TrunkFixerPrefix) {
		fact.Actor = "drain"
	}
	return rows.Err()
}

func readAdvances(r *store.Reader, responsibility string, now time.Time, facts []Fact) error {
	if len(facts) == 0 || !tableExists(r, "whale_duty_progress") {
		return nil
	}
	rows, err := r.Query(`SELECT fact_subject, MAX(fact_at) FROM whale_duty_progress
  WHERE responsibility=? AND advances_completion=1 AND fact_at<=? GROUP BY fact_subject`, responsibility, now.UnixMilli())
	if err != nil {
		return err
	}
	defer rows.Close()
	advances := make(map[string]time.Time)
	for rows.Next() {
		var subject string
		var at int64
		if err := rows.Scan(&subject, &at); err != nil {
			return err
		}
		advances[subject] = time.UnixMilli(at).UTC()
	}
	for i := range facts {
		facts[i].LastAdvance = advances[facts[i].Subject]
	}
	return rows.Err()
}

func readResponderAttachment(r *store.Reader) (bool, error) {
	if !tableExists(r, "foreground_delivery") {
		return false, nil
	}
	var attached bool
	err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM foreground_delivery WHERE owner_handle IN ('operator-session','whale','foreground') AND waiting_since IS NOT NULL AND waiting_since > 0)`).Scan(&attached)
	return attached, err
}

func tableExists(r *store.Reader, name string) bool {
	var n int
	return r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n) == nil && n > 0
}
