package drain

import (
	"context"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr/store"
)

// startClosedProbeActor runs the closed-backend probes of D-BP1 beside the other
// housekeeping actors: serialized per backend, with no store write transaction
// open while a probe runs, and stopped by cancelling the loop's context.
func (l *Loop) startClosedProbeActor(ctx context.Context) func() {
	actorCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	l.actors.Ensure()
	l.mu.Lock()
	l.actors.ClosedProbe.Active = true
	timerFn := l.actors.ClosedProbe.Timer
	l.mu.Unlock()
	go func() {
		defer close(done)
		defer func() {
			l.mu.Lock()
			l.actors.ClosedProbe.Active = false
			l.mu.Unlock()
		}()
		if l.cfg.Root == "" || l.cfg.Store == "" {
			<-actorCtx.Done()
			return
		}
		session, err := l.ensureSessionID(l.cfg.Now())
		if err != nil {
			l.reportActorError(actorCtx, "closed-backend-probe", err)
			return
		}
		var outcomes bgactors.ClosedProbeOutcomes
		record := func(ctx context.Context, path string) error {
			outcomes.Mu.Lock()
			defer outcomes.Mu.Unlock()
			head, err := internalplanner.RecordBackendOutcomesAfter(ctx, path, outcomes.Seq)
			if err == nil {
				outcomes.Seq = head
			}
			return err
		}
		cfg := policy.ClosedProbeConfig{LoopSession: session, LoopDigest: l.build.Digest, Store: l.cfg.Store, Root: l.cfg.Root, Policy: l.currentPolicy, Now: l.cfg.Now,
			RecordOutcomes: record, ReadClosed: func(r *store.Reader) (map[string]backendOutcome, error) { return readInfrastructureClosedFrom(r, nil) },
			Reportf: l.reportf}
		for {
			if actorCtx.Err() != nil || l.isRestartReplaced() {
				return
			}
			l.actors.ClosedProbe.Runs.Add(1)
			next, err := policy.RunClosedBackendProbes(actorCtx, cfg)
			if err != nil {
				l.reportActorError(actorCtx, "closed-backend-probe", err)
			}
			var timer <-chan time.Time
			stop := func() {}
			if next > 0 {
				if timerFn != nil {
					timer, stop = timerFn(next)
				} else {
					t := time.NewTimer(next)
					timer, stop = t.C, func() { t.Stop() }
				}
			}
			select {
			case <-actorCtx.Done():
				stop()
				return
			case <-l.actors.ClosedProbeWakeChan():
			case <-timer:
			}
			stop()
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
