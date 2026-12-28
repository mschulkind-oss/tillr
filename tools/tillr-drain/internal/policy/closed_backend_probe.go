package policy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// Automatic closed-backend probing (D-BP1, D-BP3 as amended by OQ-BP1, D-BP4).
const (
	// ProbeActorDrain is the actor recorded on a probe the loop ran itself.
	ProbeActorDrain = "drain"
	// ProbeTriggerClosingOutcome is the one immediate probe per closing outcome.
	ProbeTriggerClosingOutcome = "closing-outcome"
	// ProbeTriggerBackoff is a retry after a bounded delay.
	ProbeTriggerBackoff = "backoff"
	// ProbeTriggerLoopChange is the fast path after restart or binary replacement.
	ProbeTriggerLoopChange = "loop-change"
	// ProbeTriggerInputChange is the one probe per distinct inputs digest.
	ProbeTriggerInputChange = "input-change"
	// ProbeTriggerFalsified records that a probe-reopened backend closed again.
	ProbeTriggerFalsified = "falsified-by-repeat"
)

// ClosedProbeConfig is what one pass of automatic probing needs from its loop.
type ClosedProbeConfig struct {
	Store, Root             string
	LoopSession, LoopDigest string
	Policy                  func() *Policy
	Now                     func() time.Time
	// RecordOutcomes saves unsaved run endings first; it must not hold a write transaction.
	RecordOutcomes func(context.Context, string) error
	// ReadClosed is the loop's projection of infrastructure-closed backends.
	ReadClosed func(*store.Reader) (map[string]BackendOutcome, error)
	// Probe runs one smoke check; nil means ProbeBackendProvenance.
	Probe   func(ctx context.Context, argv []string, prov ProbeProvenance, backend string) error
	Reportf func(format string, args ...any)
}

type probeFact struct {
	At      time.Time
	Payload BackendProbePayload
}

type priorReopen struct {
	RunID, Digest string
	ClosingSeq    int64
}

type closedProbeFacts struct {
	Name    string
	Outcome BackendOutcome
	Probes  []probeFact
	Prior   *priorReopen
}

// TransientProbeFailure reports whether a failed probe looks like an external,
// self-healing outage. Auth, quota and anything unrecognized are not transient:
// they escalate rather than spin on backoff.
func TransientProbeFailure(p BackendProbePayload) bool {
	if p.Trigger == ProbeTriggerFalsified || p.Success {
		return false
	}
	return alarms.TransientSummary(p.Summary)
}

// decideClosedProbe says what the loop owes a closed backend now: a trigger to
// probe with, a falsified closure to record, or how long until backoff is due.
func decideClosedProbe(f closedProbeFacts, digest, session, loopDigest string, now time.Time) (trigger string, wait time.Duration) {
	if len(f.Probes) == 0 {
		if f.Prior != nil && f.Prior.Digest == digest {
			return ProbeTriggerFalsified, 0
		}
		return ProbeTriggerClosingOutcome, 0
	}
	last := f.Probes[len(f.Probes)-1]
	if last.Payload.Success || alarms.QuotaProbeFailure(last.Payload.Summary) {
		return "", 0
	}
	var seenInputs, seenLoop bool
	for _, p := range f.Probes {
		seenInputs = seenInputs || p.Payload.InputsDigest == digest
		seenLoop = seenLoop || p.Payload.Actor == ProbeActorDrain && p.Payload.LoopSession == session && p.Payload.LoopDigest == loopDigest
	}
	if (session != "" || loopDigest != "") && !seenLoop {
		return ProbeTriggerLoopChange, 0
	}
	if !seenInputs {
		return ProbeTriggerInputChange, 0
	}
	if attempts, ok := failuresAfterFalsified(f.Probes, digest); ok {
		due := last.At.Add(falsifiedRetryDelay(attempts))
		if now.Before(due) {
			return "", due.Sub(now)
		}
		return ProbeTriggerBackoff, 0
	}
	attempts := closedProbeFailures(f.Probes, digest)
	if attempts == 0 {
		return "", 0
	}
	due := last.At.Add(alarms.ClosedProbeRetryDelay(attempts))
	if now.Before(due) {
		return "", due.Sub(now)
	}
	return ProbeTriggerBackoff, 0
}

func closedProbeFailures(probes []probeFact, digest string) int {
	attempts := 0
	for i := len(probes) - 1; i >= 0; i-- {
		p := probes[i].Payload
		if p.Actor != ProbeActorDrain || p.InputsDigest != digest || p.Trigger == ProbeTriggerFalsified {
			break
		}
		attempts++
	}
	return attempts
}

// failuresAfterFalsified starts a slow, bounded retry ladder after a repeat
// closure. Ordinary probe failures then lengthen the interval without turning
// a transient provider outage into a rapid retry loop.
func failuresAfterFalsified(probes []probeFact, digest string) (int, bool) {
	failures := 0
	for i := len(probes) - 1; i >= 0; i-- {
		p := probes[i].Payload
		if p.Actor != ProbeActorDrain || p.InputsDigest != digest {
			return 0, false
		}
		if p.Trigger == ProbeTriggerFalsified {
			return failures, true
		}
		failures++
	}
	return 0, false
}

func falsifiedRetryDelay(failures int) time.Duration {
	delays := [...]time.Duration{time.Hour, 2 * time.Hour, 4 * time.Hour, 6 * time.Hour}
	return delays[min(failures, len(delays)-1)]
}

// RunClosedBackendProbes probes every closed backend that is owed a probe and
// returns how long until the soonest backoff probe is due (zero: none pending).
// Reads happen in a read transaction; the subprocess runs with no transaction open.
func RunClosedBackendProbes(ctx context.Context, cfg ClosedProbeConfig) (time.Duration, error) {
	if cfg.Store == "" || cfg.Policy == nil {
		return 0, nil
	}
	p := cfg.Policy()
	if p == nil {
		return 0, nil
	}
	if cfg.RecordOutcomes != nil {
		if err := cfg.RecordOutcomes(ctx, cfg.Store); err != nil {
			if ctx.Err() != nil {
				return 0, nil
			}
			return 0, err
		}
	}
	now := time.Now().UTC()
	if cfg.Now != nil {
		now = cfg.Now().UTC()
	}
	facts, err := readClosedProbeFacts(ctx, cfg, p, now)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil
		}
		return 0, err
	}
	if len(facts) == 0 {
		return 0, nil
	}
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		next     time.Duration
		firstErr error
	)
	for _, f := range facts {
		wg.Add(1)
		go func(f closedProbeFacts) {
			defer wg.Done()
			wait, err := runClosedProbe(ctx, cfg, p, f, now)
			mu.Lock()
			defer mu.Unlock()
			if wait > 0 && (next == 0 || wait < next) {
				next = wait
			}
			if err != nil && ctx.Err() == nil && firstErr == nil {
				firstErr = err
			}
		}(f)
	}
	wg.Wait()
	return next, firstErr
}

func runClosedProbe(ctx context.Context, cfg ClosedProbeConfig, p *Policy, f closedProbeFacts, now time.Time) (time.Duration, error) {
	argv, prov, err := DeriveProbePlan(ctx, cfg.Store, cfg.Root, f.Name, "", p)
	if err != nil {
		return 0, fmt.Errorf("closed backend %s: %w", f.Name, err)
	}
	trigger, wait := decideClosedProbe(f, prov.InputsDigest, cfg.LoopSession, cfg.LoopDigest, now)
	if trigger == "" {
		return wait, nil
	}
	prov.Actor, prov.Trigger, prov.ExpectClosingSeq = ProbeActorDrain, trigger, f.Outcome.Seq
	prov.LoopSession, prov.LoopDigest, prov.now = cfg.LoopSession, cfg.LoopDigest, cfg.Now
	if trigger == ProbeTriggerFalsified {
		if err := recordFalsifiedProbe(ctx, cfg, f, prov, now); err != nil {
			return 0, err
		}
		return falsifiedRetryDelay(0), nil
	}
	probe := cfg.Probe
	if probe == nil {
		probe = func(ctx context.Context, argv []string, prov ProbeProvenance, backend string) error {
			return ProbeBackendProvenance(ctx, cfg.Store, cfg.Root, backend, argv, prov, cfg.RecordOutcomes)
		}
	}
	// A failed probe is recorded by the probe itself; the failure is not the loop's fault.
	if err := probe(ctx, argv, prov, f.Name); err != nil && ctx.Err() != nil {
		return 0, ctx.Err()
	}
	// Re-read so a failed probe schedules its backoff without waiting for a wake.
	return nextBackoff(ctx, cfg, p, f.Name)
}

func nextBackoff(ctx context.Context, cfg ClosedProbeConfig, p *Policy, name string) (time.Duration, error) {
	at := time.Now().UTC()
	if cfg.Now != nil {
		at = cfg.Now().UTC()
	}
	facts, err := readClosedProbeFacts(ctx, cfg, p, at)
	if err != nil || len(facts) == 0 {
		return 0, err
	}
	for _, f := range facts {
		if f.Name != name {
			continue
		}
		digest := ""
		if n := len(f.Probes); n > 0 {
			digest = f.Probes[n-1].Payload.InputsDigest
		}
		if trig, wait := decideClosedProbe(f, digest, cfg.LoopSession, cfg.LoopDigest, at); trig == "" {
			return wait, nil
		}
	}
	return 0, nil
}

func readClosedProbeFacts(ctx context.Context, cfg ClosedProbeConfig, p *Policy, now time.Time) ([]closedProbeFacts, error) {
	s, err := store.Open(ctx, cfg.Store, false)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var out []closedProbeFacts
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		closed, err := cfg.ReadClosed(r)
		if err != nil || len(closed) == 0 {
			return err
		}
		quotaShut, err := ReadQuotaOnlyShut(r, now, p)
		if err != nil {
			return err
		}
		names := make([]string, 0, len(closed))
		for name := range closed {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if quotaShut[name] || name == "command" {
				continue
			}
			if _, ok := p.Backends[name]; !ok {
				continue
			}
			f := closedProbeFacts{Name: name, Outcome: closed[name]}
			if f.Probes, err = readProbesAfter(r, name, f.Outcome.Seq); err != nil {
				return err
			}
			if f.Prior, err = readPriorReopen(r, name, f.Outcome.Seq); err != nil {
				return err
			}
			out = append(out, f)
		}
		return nil
	})
	return out, err
}

func readProbesAfter(r *store.Reader, backend string, after int64) ([]probeFact, error) {
	rows, err := r.Query(`SELECT ts, payload FROM events WHERE kind=? AND object_id=? AND seq>? ORDER BY seq`, BackendProbeKind, backend, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []probeFact
	for rows.Next() {
		var ts int64
		var raw string
		var f probeFact
		if err := rows.Scan(&ts, &raw); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(raw), &f.Payload) != nil {
			continue
		}
		f.At = time.UnixMilli(ts).UTC()
		out = append(out, f)
	}
	return out, rows.Err()
}

// readPriorReopen finds the back-to-back pattern's first half: the backend's
// previous non-interrupted ending also closed it and an automatic probe then
// reopened it. Being the immediately preceding ending, nothing outside
// infrastructure ended in between.
func readPriorReopen(r *store.Reader, backend string, before int64) (*priorReopen, error) {
	var seq int64
	var runID string
	var closes bool
	err := r.QueryRow(`SELECT e.seq, COALESCE(json_extract(e.payload,'$.run_id'),''), COALESCE(o.closes,0)
		FROM events e LEFT JOIN backend_outcomes o ON o.terminal_seq=e.seq
		WHERE e.kind=? AND json_extract(e.payload,'$.backend')=? AND e.seq<?
		  AND NOT (COALESCE(o.closes,0)=0 AND COALESCE(o.class,'') IN (?, ?))
		ORDER BY e.seq DESC LIMIT 1`, run.FinishKind, backend, before, string(AttemptInterrupted), string(AttemptInfrastructure)).Scan(&seq, &runID, &closes)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !closes {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var raw string
	err = r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? AND seq>? AND seq<?
		AND json_extract(payload,'$.success')=1 AND json_extract(payload,'$.actor')=?
		ORDER BY seq DESC LIMIT 1`, BackendProbeKind, backend, seq, before, ProbeActorDrain).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p BackendProbePayload
	if json.Unmarshal([]byte(raw), &p) != nil || p.ClosingOutcomeSeq != seq {
		return nil, nil
	}
	return &priorReopen{RunID: runID, ClosingSeq: seq, Digest: p.InputsDigest}, nil
}

// recordFalsifiedProbe records the D-BP4 verdict without running a subprocess.
func recordFalsifiedProbe(ctx context.Context, cfg ClosedProbeConfig, f closedProbeFacts, prov ProbeProvenance, now time.Time) error {
	s, err := store.Open(ctx, cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		seq, runID, err := closingOutcome(tx, f.Name)
		if err != nil || seq != f.Outcome.Seq {
			return err // newer or reopened since; nothing to say about this closure
		}
		p := BackendProbePayload{
			Actor: ProbeActorDrain, Trigger: ProbeTriggerFalsified, ClosingOutcomeSeq: seq, ClosingRunID: runID,
			InputsDigest: prov.InputsDigest, Route: prov.Route, LoopSession: prov.LoopSession, LoopDigest: prov.LoopDigest,
			PreviousRunID: f.Prior.RunID, PreviousOutcomeSeq: f.Prior.ClosingSeq,
			Summary: ProbeSummary(fmt.Sprintf("falsified by repeat: run %s closed backend %s again after an automatic probe reopened it following run %s under the same inputs; no non-infrastructure ending in between",
				runID, f.Name, f.Prior.RunID)),
		}
		payload, err := json.Marshal(p)
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{Kind: BackendProbeKind, ObjectType: "run", ObjectID: &f.Name, Payload: payload, At: now})
		return err
	})
}
