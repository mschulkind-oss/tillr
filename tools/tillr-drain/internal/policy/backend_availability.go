package policy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

const BackendProbeKind = "drain.backend-probe"

func init() {
	if err := event.Register(BackendProbeKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

func (s *BackendOutcomesState) InfrastructureClosed(r *store.Reader, prev map[string]BackendOutcome) (map[string]BackendOutcome, error) {
	return ResolveInfrastructureClosed(r, s.Entries, s.Probes, prev)
}

func QueryBackendProbes(r *store.Reader, afterSeq int64) (map[string]int64, error) {
	rows, err := r.Query(`SELECT object_id,MAX(seq) FROM events WHERE kind=? AND seq>? AND json_extract(payload,'$.success')=1 GROUP BY object_id`, BackendProbeKind, afterSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var backend string
		var seq int64
		if err := rows.Scan(&backend, &seq); err != nil {
			return nil, err
		}
		out[backend] = seq
	}
	return out, rows.Err()
}

func ResolveInfrastructureClosed(r *store.Reader, outcomes []BackendOutcome, probes map[string]int64, prev map[string]BackendOutcome) (map[string]BackendOutcome, error) {
	closed := map[string]BackendOutcome{}
	sequences := map[string]int64{}
	for _, o := range outcomes {
		if o.Class == AttemptInterrupted || (o.Class == AttemptInfrastructure && !o.Closes) {
			continue
		}
		name := o.Rec.Backend
		if _, seen := sequences[name]; seen {
			continue
		}
		// The latest ending decides. A saved ending keeps its saved fact; an
		// unsaved one was classified by the read above, which saves nothing.
		sequences[name] = o.Seq
		if o.Closes && probes[name] <= o.Seq {
			closed[name] = o
		}
	}
	if err := PopulateClosedBackendRecords(r, closed, prev); err != nil {
		return nil, err
	}
	return closed, nil
}

func PopulateClosedBackendRecords(r *store.Reader, closed, prev map[string]BackendOutcome) error {
	for name, o := range closed {
		if !o.Saved {
			continue
		}
		if cached, ok := prev[name]; ok && cached.Seq == o.Seq && cached.Rec.State != "" {
			o.Rec = cached.Rec
			closed[name] = o
			continue
		}
		var raw string
		if err := r.QueryRow(`SELECT payload FROM events WHERE seq=? AND kind=?`, o.Seq, run.FinishKind).Scan(&raw); err != nil {
			return err
		}
		BackendOutcomeUnmarshals.Add(1)
		if err := json.Unmarshal([]byte(raw), &o.Rec); err != nil {
			return err
		}
		closed[name] = o
	}
	return nil
}

// ProbeBackendWith runs an operator-chosen smoke check as a manual probe.
func ProbeBackendWith(ctx context.Context, path, root, backend string, argv []string, recordOutcomes func(context.Context, string) error) error {
	return ProbeBackendProvenance(ctx, path, root, backend, argv, ManualProbeProvenance(argv), recordOutcomes)
}

// ProbeBackendProvenance runs a smoke check, not a quota reading or a timer. Its
// result is recorded even on failure; only exit zero reopens a backend. Combined
// output is captured up to 64 KiB, redacted, and kept only as a one-line summary
// and, on failure, an owner-only evidence file.
func ProbeBackendProvenance(ctx context.Context, path, root, backend string, argv []string, prov ProbeProvenance, recordOutcomes func(context.Context, string) error) error {
	return probeBackendProvenance(ctx, path, root, backend, argv, prov, recordOutcomes, true)
}

// probeBackendProvenance runs the smoke check. reopenOnSuccess false records the
// result but leaves the window row closed, so a quota-configured backend is
// reopened only by its fresh quota reading (D-QPS4).
func probeBackendProvenance(ctx context.Context, path, root, backend string, argv []string, prov ProbeProvenance, recordOutcomes func(context.Context, string) error, reopenOnSuccess bool) error {
	if strings.TrimSpace(backend) == "" || backend == "command" || len(argv) == 0 || argv[0] == "" {
		return drainmodel.Usagef("probe-backend needs --store, --backend and a smoke-check command after --")
	}
	if recordOutcomes != nil {
		if err := recordOutcomes(ctx, path); err != nil {
			return err
		}
	}
	s, err := store.Open(ctx, path, true)
	if err != nil {
		return err
	}
	defer s.Close()
	var observedGen int64
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var state string
		var resetAt int64
		scanErr := r.QueryRow(`SELECT closure_state, window_gen, reset_at FROM backend_windows WHERE backend=?`, backend).Scan(&state, &observedGen, &resetAt)
		if errors.Is(scanErr, sql.ErrNoRows) || (scanErr == nil && (state != BackendClosureClosed || resetAt <= time.Now().UTC().UnixMilli())) {
			observedGen = 0
			return nil
		}
		return scanErr
	}); err != nil {
		return err
	}
	probeCtx := ctx
	if prov.Actor == ProbeActorDrain {
		var cancel context.CancelFunc
		probeCtx, cancel = context.WithTimeout(ctx, time.Minute)
		defer cancel()
	}
	cmd := exec.CommandContext(probeCtx, argv[0], argv[1:]...)
	cmd.Dir = root
	subprocenv.WorkerIsolated(nil).Apply(cmd)
	var out limitedBuffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	started := time.Now()
	probeErr := heavyrun.RunCheckGroupStarted(cmd, nil)
	p := BackendProbePayload{Success: probeErr == nil, Actor: prov.Actor, Trigger: prov.Trigger, InputsDigest: prov.InputsDigest, Route: prov.Route,
		DurationMS: time.Since(started).Milliseconds(), LoopSession: prov.LoopSession, LoopDigest: prov.LoopDigest}
	if cmd.ProcessState != nil {
		p.ExitCode = cmd.ProcessState.ExitCode()
	} else if probeErr != nil {
		p.ExitCode = -1
	}
	if probeErr != nil && prov.Actor == ProbeActorDrain && ctx.Err() != nil {
		// Loop shutdown ended the probe; that says nothing about the backend.
		return ctx.Err()
	}
	text := out.buf.String()
	if probeErr != nil && strings.TrimSpace(text) == "" {
		text = probeErr.Error()
	}
	p.Summary = ProbeSummary(text)
	if probeErr != nil {
		// Classify only the redacted summary, so guidance never carries a secret.
		if c := alarms.ClassifyProbeAuth(p.Trigger, p.Summary); c.FailureClass == alarms.ProbeFailureAuth {
			p.FailureClass = c.FailureClass
			p.Guidance = c.GuidanceForBackend(backend)
		}
	}
	at := time.Now().UTC()
	if probeErr != nil {
		if p.EvidencePath, err = WriteProbeEvidence(root, backend, at, out.buf.Bytes()); err != nil {
			return err
		}
	}
	if prov.now != nil {
		at = prov.now().UTC()
	}
	if recordOutcomes != nil && prov.ExpectClosingSeq != 0 {
		// Classify and save any run.finish appended while the smoke check ran so
		// closingOutcome sees interrupted and non-closing infrastructure endings as saved
		// instead of treating them as unsaved non-closing rows that discard the probe.
		if err := recordOutcomes(ctx, path); err != nil {
			if p.EvidencePath != "" {
				_ = os.Remove(p.EvidencePath)
			}
			return err
		}
	}
	superseded := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		superseded = false
		if p.ClosingOutcomeSeq, p.ClosingRunID, err = closingOutcome(tx, backend); err != nil {
			return err
		}
		if prov.ExpectClosingSeq != 0 {
			// Infrastructure probes never lift quota windows, including one that
			// closed while the smoke check was running.
			var quotaClosed bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM backend_windows WHERE backend=? AND closure_state=? AND reset_at>?)`,
				backend, BackendClosureClosed, at.UnixMilli()).Scan(&quotaClosed); err != nil {
				return err
			}
			if p.ClosingOutcomeSeq != prov.ExpectClosingSeq || quotaClosed {
				superseded = true
				return nil
			}
		}
		payload, err := json.Marshal(p)
		if err != nil {
			return err
		}
		seq, err := tx.Append(event.Event{Kind: BackendProbeKind, ObjectType: "run", ObjectID: &backend, Payload: payload, At: at})
		if err != nil || probeErr != nil || !reopenOnSuccess || prov.ExpectClosingSeq != 0 {
			return err
		}
		if observedGen > 0 {
			return ReopenBackendWindowWithGen(tx, backend, observedGen, seq, at)
		}
		return ReopenBackendWindow(tx, backend, seq, at)
	})
	if err != nil {
		return err
	}
	if superseded {
		if p.EvidencePath != "" {
			_ = os.Remove(p.EvidencePath)
		}
		return nil
	}
	if probeErr != nil {
		return drainmodel.Externalf("backend %s probe failed: %v; backend remains closed (evidence %s)", backend, probeErr, p.EvidencePath)
	}
	return nil
}

// DescribeQuotaHold describes the same quota facts that admission reads; a missing
// or stale observation is itself a refusal to admit work, not a provider outage.
func DescribeQuotaHold(r *store.Reader, name string, p *Policy, at time.Time) (cause, mover string, err error) {
	windows, err := ReadBackendWindows(r, at)
	if err != nil {
		return "", "", err
	}
	if reset, ok := windows[name]; ok {
		var kind, runID string
		if err := r.QueryRow(`SELECT kind, run_id FROM backend_windows WHERE backend=?`, name).Scan(&kind, &runID); err != nil {
			return "", "", err
		}
		return fmt.Sprintf("%s quota refusal recorded by run %s", kind, runID),
			"provider quota resets at " + reset.Format(time.RFC3339) + "; after an early reset, record a successful probe-backend",
			nil
	}
	b := p.Backends[name]
	statuses, err := ReadQuotaStatuses(r)
	if err != nil {
		return "", "", err
	}
	cause, mover = DescribeQuotaHoldFromStatuses(b, name, statuses, at)
	return cause, mover, nil
}

func DescribeQuotaHoldFromStatuses(b Backend, name string, statuses []QuotaStatus, at time.Time) (cause, mover string) {
	cause = "no quota reading recorded"
	mover = "quota probe: record a fresh, successful reading that admits the backend"
	for _, q := range statuses {
		if q.Backend != name {
			continue
		}
		command, _ := json.Marshal(b.Quota)
		switch {
		case q.Command != string(command):
			cause = "no current quota reading (last observed " + q.ObservedAt.Format(time.RFC3339) + ")"
		case q.Error != "":
			cause = q.Error
			mover = "operator: repair the quota probe so it records a successful reading"
		case !QuotaFresh(q, string(command), at):
			cause = "no current quota reading (last observed " + q.ObservedAt.Format(time.RFC3339) + ")"
		default:
			var causes []string
			for _, w := range q.Windows {
				if w.Fraction >= 1-b.Reserve {
					c := fmt.Sprintf("%s quota usage %g reached the admission limit %g", w.Kind, w.Fraction, 1-b.Reserve)
					if w.ResetAt != nil {
						c += " (reset " + w.ResetAt.Format(time.RFC3339) + ")"
					}
					causes = append(causes, c)
				}
			}
			cause = strings.Join(causes, "; ")
		}
		break
	}
	return cause, mover
}
