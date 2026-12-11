package drain

import (
	"context"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// pauseTimeoutSeconds is roll.pause_timeout_seconds, the bound on a session-pause request.
func (l *Loop) pauseTimeoutSeconds() int64 {
	pauseTimeout := l.postLandingSettings().Roll.PauseTimeoutSeconds
	if pauseTimeout <= 0 {
		if cfg, err := settings.Read(l.cfg.Root); err == nil {
			pauseTimeout = cfg.Roll.PauseTimeoutSeconds
		} else {
			pauseTimeout = 120
		}
	}
	return pauseTimeout
}

// Called in the refusal-window transaction, so every peer's reason survives a
// loop restart along with its pause request. Reserves/probe errors never call it.
func (l *Loop) pauseQuotaPeers(tx *store.Tx, backend, refusing string) error {
	pauseTimeout := l.pauseTimeoutSeconds()
	works, err := readPending(tx.Reader())
	if err != nil {
		return err
	}
	for _, work := range works {
		d := work.Decision
		if work.Done || !quotaSingleRun(d) || d.RunRequest.Backend != backend || d.RunRequest.RunID == refusing {
			continue
		}
		if err := policy.RecordQuotaPeerPause(tx, d.RunRequest.RunID, d.ItemID, d.LaneID, backend, pauseTimeout, l.cfg.Now()); err != nil {
			return err
		}
	}
	return nil
}

// resumeQuotaRun preserves the original attempt, lane, staged base and files.
// When the seat still maps to the paused backend, it waits for that backend's
// window and resumes the original session. When the active profile removed that
// backend or moved the seat to an open one, it continues on the seat's current
// backend in a fresh session and records a BackendMovedKind event.
func (l *Loop) resumeQuotaRun(ctx context.Context, d Decision, rec run.Record, tick string, at time.Time, result *LoopResult, watched []string) (run.Record, string, string, string, error) {
	req := *d.RunRequest
	if err := l.refreshQuotas(ctx); err != nil {
		return run.Record{}, "", "", "", err
	}
	pol := l.currentPolicy()
	if req.Backend != rec.Backend {
		// A profile switch re-planned the decision onto another backend after the run was
		// paused. The run stays recorded on its own backend: rebuild the request for it, and
		// let the step resolution below move it or hold it, instead of failing settlement.
		// A backend the policy dropped cannot be rebuilt for; the step resolution moves it.
		if rebuilt, ok := refreshRestartRequestForBackend(pol, d, &req, rec.Backend); ok {
			req = *rebuilt
		} else {
			req.Backend = rec.Backend
		}
	}
	openOld := false
	if pol != nil && policyHasBackend(pol, rec.Backend) {
		var err error
		openOld, err = l.recordedBackendOpen(ctx, rec.Backend)
		if err != nil {
			return run.Record{}, "", "", "", err
		}
	}
	shut := map[string]bool{rec.Backend: !openOld}
	target, move, ok := resolveStepBackend(pol, d.ItemID, d.Seat, rec.Backend, shut)
	if !ok {
		if err := l.holdQuotaRun(ctx, d, rec.Backend); err != nil {
			return run.Record{}, "", "", "", err
		}
		l.maybePrePauseCompactForDecision(ctx, d, PrePauseReasonQuota, l.expectedQuotaPause(ctx, rec.Backend, at))
		return run.Record{}, "", "", rec.Backend, nil
	}
	if move != nil {
		openNew, err := l.recordedBackendOpen(ctx, target)
		if err != nil {
			return run.Record{}, "", "", "", err
		}
		if !openNew {
			if err := l.holdQuotaRun(ctx, d, rec.Backend); err != nil {
				return run.Record{}, "", "", "", err
			}
			l.maybePrePauseCompactForDecision(ctx, d, PrePauseReasonQuota, l.expectedQuotaPause(ctx, target, at))
			return run.Record{}, "", "", target, nil
		}
		fresh, rebuilt := refreshRestartRequestForBackend(pol, d, &req, target)
		if !rebuilt {
			return run.Record{}, "", "", "", Externalf("quota-paused run %s cannot move to backend %s", rec.RunID, target)
		}
		move.RunID = rec.RunID
		move.NodeID = fresh.NodeID
		if err := recordBackendMove(ctx, l.cfg.Store, *move, l.cfg.Now().UTC()); err != nil {
			return run.Record{}, "", "", "", err
		}
		if err := l.clearQuotaPause(ctx, rec.RunID); err != nil {
			return run.Record{}, "", "", "", err
		}
		fresh.Resume = true
		fresh.FreshSession = true
		fresh.SessionTurn = false
		seatName := d.Seat
		if seatName == "" {
			seatName = "default"
		}
		fresh.ResumePrompt = fmt.Sprintf("The earlier session was paused for quota on %s, and the active profile moved seat %s to %s. Continue the same attempt in a fresh session, preserving existing work.", rec.Backend, seatName, target)
		resumed, log, stop, err := l.runContinuation(ctx, d.LaneID, *fresh, l.lanePath(d.LaneID), rec, tick, at, result, watched, "")
		if err == nil && stop == "" && resumed.RunID == "" && ctx.Err() == nil {
			err = Externalf("quota-paused run %s cannot continue on %s: its lane needs the staged brief", rec.RunID, target)
		}
		return resumed, log, stop, target, err
	}
	if err := l.holdQuotaRun(ctx, d, rec.Backend); err != nil {
		return run.Record{}, "", "", "", err
	}
	if !openOld {
		l.maybePrePauseCompactForDecision(ctx, d, PrePauseReasonQuota, l.expectedQuotaPause(ctx, rec.Backend, at))
		return run.Record{}, "", "", rec.Backend, nil
	}
	req.Resume = true
	req.FreshSession = false
	req.ResumePrompt = "The backend's quota reopened. Continue the same attempt from where you stopped, preserving existing work."
	resumed, log, stop, err := l.runContinuation(ctx, d.LaneID, req, l.lanePath(d.LaneID), rec, tick, at, result, watched, "")
	if err == nil && stop == "" && resumed.RunID == "" && ctx.Err() == nil {
		err = Externalf("quota-paused run %s cannot continue: its lane needs the staged brief and session-id", rec.RunID)
	}
	return resumed, log, stop, rec.Backend, err
}

func (l *Loop) expectedQuotaPause(ctx context.Context, backend string, at time.Time) time.Duration {
	if l != nil && l.cfg.Store != "" && backend != "" {
		var windows map[string]time.Time
		if err := l.readStore(ctx, func(r *store.Reader) error {
			var re error
			windows, re = readBackendWindows(r, at)
			return re
		}); err == nil {
			if until, ok := windows[backend]; ok && until.After(at) {
				return until.Sub(at)
			}
		}
	}
	return PrePauseMinDuration
}
