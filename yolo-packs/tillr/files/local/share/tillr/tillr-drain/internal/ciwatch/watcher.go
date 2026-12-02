package ciwatch

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const maxProbeBackoff = 300 * time.Second

type inFlightCommit struct {
	commitSHA          string
	firstSeenAt        time.Time
	nextPollAt         time.Time
	consecutiveErrors  int
	supersededByCommit string
	completedRuns      map[string]bool
}

type targetState struct {
	config     settings.CITarget
	lastTipSHA string
	inFlight   []*inFlightCommit
}

// Watcher maintains bounded per-target in-flight commit sets and polls
// unsettled published_ref tips without polling when idle or when [ci] is absent.
type Watcher struct {
	root      string
	storePath string
	now       func() time.Time

	mu      sync.Mutex
	targets map[string]*targetState
}

// NewWatcher constructs a CI Watcher rooted at root writing to storePath.
func NewWatcher(root, storePath string, now func() time.Time) *Watcher {
	if now == nil {
		now = time.Now
	}
	return &Watcher{
		root:      root,
		storePath: storePath,
		now:       now,
		targets:   make(map[string]*targetState),
	}
}

// InFlightCount returns the number of unsettled commits currently tracked for targetName.
func (w *Watcher) InFlightCount(targetName string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	ts := w.targets[targetName]
	if ts == nil {
		return 0
	}
	return len(ts.inFlight)
}

// Step refreshes published_ref tips from cfg, polls any due in-flight commits,
// and returns the delay until the next due poll (0 when nothing is in flight).
func (w *Watcher) Step(ctx context.Context, cfg settings.CI) (time.Duration, error) {
	if err := w.SyncTargets(ctx, cfg); err != nil {
		return 0, err
	}
	return w.PollDue(ctx)
}

// SyncTargets reconciles configured targets, resolves their published_ref tips,
// detects non-fast-forward lineage shifts, seeds unsettled commits, and evicts
// overflow commits beyond max_in_flight.
func (w *Watcher) SyncTargets(ctx context.Context, cfg settings.CI) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if !cfg.Enabled() {
		clear(w.targets)
		return nil
	}

	activeNames := make(map[string]bool, len(cfg.Targets))
	for _, t := range cfg.Targets {
		activeNames[t.Name] = true
		ts := w.targets[t.Name]
		if ts == nil {
			ts = &targetState{config: t}
			w.targets[t.Name] = ts
		} else {
			ts.config = t
		}
	}
	for name := range w.targets {
		if !activeNames[name] {
			delete(w.targets, name)
		}
	}

	now := w.now()
	for _, t := range cfg.Targets {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		ts := w.targets[t.Name]
		tipSHA, ok, err := ResolvePublishedRef(ctx, w.root, t)
		if err != nil {
			return err
		}
		if !ok || tipSHA == "" {
			ts.lastTipSHA = ""
			continue
		}

		if ts.lastTipSHA != "" && ts.lastTipSHA != tipSHA {
			gitDir := targetGitDir(w.root, t)
			fastForward, err := isAncestor(ctx, gitDir, ts.lastTipSHA, tipSHA)
			if err != nil {
				return err
			}
			if !fastForward {
				for _, c := range ts.inFlight {
					if c.commitSHA == tipSHA {
						continue
					}
					anc, err := isAncestor(ctx, gitDir, c.commitSHA, tipSHA)
					if err != nil {
						return err
					}
					if !anc && c.supersededByCommit == "" {
						c.supersededByCommit = tipSHA
					}
				}
			}
		}
		ts.lastTipSHA = tipSHA

		if hasInFlight(ts.inFlight, tipSHA) {
			continue
		}

		settled, err := w.isCommitSettled(ctx, t.Name, tipSHA)
		if err != nil {
			return err
		}
		if settled {
			continue
		}

		ts.inFlight = append(ts.inFlight, &inFlightCommit{
			commitSHA:     tipSHA,
			firstSeenAt:   now,
			nextPollAt:    now,
			completedRuns: make(map[string]bool),
		})

		maxInFlight := int(t.MaxInFlight)
		if maxInFlight <= 0 {
			maxInFlight = int(settings.DefaultCIMaxInFlight)
		}
		for len(ts.inFlight) > maxInFlight {
			evicted := ts.inFlight[0]
			ts.inFlight = ts.inFlight[1:]
			if err := w.recordSupersededUnobserved(ctx, t, evicted.commitSHA, tipSHA, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// PollDue probes every in-flight commit whose nextPollAt <= now and returns the
// duration until the next due poll (0 if no commits remain in flight).
func (w *Watcher) PollDue(ctx context.Context) (time.Duration, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if len(w.targets) == 0 {
		return 0, nil
	}

	now := w.now()
	for _, ts := range w.targets {
		remaining := ts.inFlight[:0]
		for _, c := range ts.inFlight {
			if ctx.Err() != nil {
				remaining = append(remaining, c)
				continue
			}
			if c.nextPollAt.After(now) {
				remaining = append(remaining, c)
				continue
			}
			done, err := w.pollCommit(ctx, ts, c, now)
			if err != nil {
				remaining = append(remaining, c)
				// Preserve remaining unprocessed items on error/cancel.
				idx := findCommitIndex(ts.inFlight, c.commitSHA)
				if idx >= 0 && idx+1 < len(ts.inFlight) {
					remaining = append(remaining, ts.inFlight[idx+1:]...)
				}
				ts.inFlight = remaining
				return w.nextPollDelayLocked(now), err
			}
			if !done {
				remaining = append(remaining, c)
			}
		}
		ts.inFlight = remaining
	}

	return w.nextPollDelayLocked(w.now()), nil
}

func (w *Watcher) nextPollDelayLocked(now time.Time) time.Duration {
	var earliest time.Time
	hasAny := false
	for _, ts := range w.targets {
		for _, c := range ts.inFlight {
			if !hasAny || c.nextPollAt.Before(earliest) {
				earliest = c.nextPollAt
				hasAny = true
			}
		}
	}
	if !hasAny {
		return 0
	}
	d := earliest.Sub(now)
	if d < time.Millisecond {
		return time.Millisecond
	}
	return d
}

func (w *Watcher) pollCommit(ctx context.Context, ts *targetState, c *inFlightCommit, now time.Time) (bool, error) {
	t := ts.config
	out, pErr := RunProbe(ctx, w.root, t, c.commitSHA)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if pErr != nil {
		if err := w.recordProbeError(ctx, t.Name, c.commitSHA, pErr, now); err != nil {
			return false, err
		}
		c.consecutiveErrors++
		c.nextPollAt = now.Add(probeBackoffDelay(t, c.consecutiveErrors))
		return false, nil
	}
	c.consecutiveErrors = 0

	if len(out.Runs) == 0 {
		if err := w.recordProbeOKIfInError(ctx, t.Name, c.commitSHA, now); err != nil {
			return false, err
		}
		grace := time.Duration(t.RegistrationGraceSeconds) * time.Second
		if now.Sub(c.firstSeenAt) >= grace {
			if err := w.recordTerminalPayload(ctx, t, CIRunPayload{
				Subject:            t.Name,
				Target:             t.Name,
				PublishedRef:       t.PublishedRef,
				DeliveryRef:        t.DeliveryRef,
				CommitSHA:          c.commitSHA,
				ObservedAt:         now.UTC().Format(time.RFC3339),
				Conclusion:         "no-run",
				SupersededByCommit: c.supersededByCommit,
			}, now); err != nil {
				return false, err
			}
			return true, nil
		}
		c.nextPollAt = now.Add(pollIntervalDuration(t))
		return false, nil
	}

	runTimeout := time.Duration(t.RunTimeoutSeconds) * time.Second
	if runTimeout <= 0 {
		runTimeout = time.Duration(settings.DefaultCIRunTimeoutSeconds) * time.Second
	}

	anyInFlight := false
	for _, r := range out.Runs {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if r.Status != "completed" {
			if now.Sub(c.firstSeenAt) < runTimeout {
				anyInFlight = true
				continue
			}
			// Host-stalled beyond run_timeout_seconds: record timed_out.
			r.Status = "completed"
			r.Conclusion = "timed_out"
		}
		if c.completedRuns[r.RunID] {
			continue
		}

		var logPath, sig string
		var keys []string
		if isFailureConclusion(r.Conclusion) {
			rawLog := r.Log
			if rawLog == "" && len(t.LogCommand) > 0 {
				fetched, logErr := FetchRunLog(ctx, w.root, t, c.commitSHA, r)
				if ctx.Err() != nil {
					return false, ctx.Err()
				}
				if logErr != nil {
					if err := w.recordProbeError(ctx, t.Name, c.commitSHA, logErr, now); err != nil {
						return false, err
					}
					c.consecutiveErrors++
					c.nextPollAt = now.Add(probeBackoffDelay(t, c.consecutiveErrors))
					return false, nil
				}
				rawLog = fetched
			}
			if rawLog != "" {
				var err error
				logPath, err = WriteScrubbedLog(w.root, t.Name, c.commitSHA, r.RunID, rawLog, t.MaxLogBytes)
				if err != nil {
					return false, err
				}
			}
			sig, keys = ExtractFailureSignature(r.Workflow, r.FailingJob, r.FailingStep, r.Conclusion, r.FailingJobs, ScrubSecrets(rawLog))
		}

		scrubbedJobs := make([]FailingJob, len(r.FailingJobs))
		for i, fj := range r.FailingJobs {
			fj.URL = ScrubSecrets(fj.URL)
			scrubbedJobs[i] = fj
		}

		if err := w.recordCompletedRun(ctx, ts, c, r, logPath, sig, keys, scrubbedJobs, now); err != nil {
			return false, err
		}
		c.completedRuns[r.RunID] = true
	}

	if err := w.recordProbeOKIfInError(ctx, t.Name, c.commitSHA, now); err != nil {
		return false, err
	}
	if !anyInFlight {
		return true, nil
	}
	c.nextPollAt = now.Add(pollIntervalDuration(t))
	return false, nil
}

func (w *Watcher) recordCompletedRun(
	ctx context.Context,
	ts *targetState,
	c *inFlightCommit,
	r ProbeRun,
	logPath, sig string,
	keys []string,
	scrubbedJobs []FailingJob,
	now time.Time,
) error {
	t := ts.config
	priorRuns, linkedLandings, err := w.loadAncestryInputs(ctx, t.Name, r.Workflow, sig)
	if err != nil {
		return err
	}

	gitDir := targetGitDir(w.root, t)
	ancRes, err := evaluateRunAncestry(
		ctx,
		gitDir,
		c.commitSHA,
		r.Conclusion,
		r.Workflow,
		sig,
		c.supersededByCommit,
		ts.lastTipSHA,
		priorRuns,
		linkedLandings,
	)
	if err != nil {
		return err
	}

	p := CIRunPayload{
		Subject:            t.Name,
		Target:             t.Name,
		PublishedRef:       t.PublishedRef,
		DeliveryRef:        t.DeliveryRef,
		CommitSHA:          c.commitSHA,
		RunID:              r.RunID,
		Workflow:           r.Workflow,
		URL:                ScrubSecrets(r.URL),
		StartedAt:          r.StartedAt,
		CompletedAt:        r.CompletedAt,
		ObservedAt:         now.UTC().Format(time.RFC3339),
		Conclusion:         r.Conclusion,
		FailingJob:         r.FailingJob,
		FailingStep:        r.FailingStep,
		FailingJobs:        scrubbedJobs,
		FailureSummary:     ScrubSecrets(r.FailureSummary),
		LogPath:            logPath,
		FailureSignature:   sig,
		FailureKeys:        keys,
		RepeatOfUnfixed:    ancRes.RepeatOfUnfixed,
		SupersededByCommit: ancRes.SupersededByCommit,
		SupersededByGreen:  ancRes.SupersededByGreen,
		SupersedesFailure:  ancRes.SupersedesFailure,
		RecurredAfterItem:  ancRes.RecurredAfterItem,
	}
	return w.recordTerminalPayload(ctx, t, p, now)
}

func (w *Watcher) loadAncestryInputs(ctx context.Context, targetName, workflow, sig string) ([]CIRunPayload, []linkedItemLanding, error) {
	s, err := store.Open(ctx, w.storePath, false)
	if err != nil {
		return nil, nil, fmt.Errorf("opening store %q: %w", w.storePath, err)
	}
	defer s.Close()

	var priorRuns []CIRunPayload
	var linkedLandings []linkedItemLanding
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		events, err := r.EventsForObjects(0, []string{targetName}, EventCIRun)
		if err != nil {
			return err
		}
		priorRuns = decodeCIRunPayloads(events)
		if sig != "" {
			dedupKey := "ci:" + targetName + ":" + workflow + ":" + sig
			linkedLandings, err = queryLinkedItemLandings(r, dedupKey)
			if err != nil {
				return err
			}
		}
		return nil
	})
	return priorRuns, linkedLandings, err
}

func (w *Watcher) isCommitSettled(ctx context.Context, targetName, commitSHA string) (bool, error) {
	s, err := store.Open(ctx, w.storePath, false)
	if err != nil {
		return false, fmt.Errorf("opening store %q: %w", w.storePath, err)
	}
	defer s.Close()

	var settled bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		events, err := r.EventsForObjects(0, []string{targetName}, EventCIRun)
		if err != nil {
			return err
		}
		for _, p := range decodeCIRunPayloads(events) {
			if p.Target == targetName && p.CommitSHA == commitSHA {
				settled = true
				return nil
			}
		}
		return nil
	})
	return settled, err
}

func (w *Watcher) recordSupersededUnobserved(ctx context.Context, t settings.CITarget, evictedSHA, newestSHA string, now time.Time) error {
	return w.recordTerminalPayload(ctx, t, CIRunPayload{
		Subject:            t.Name,
		Target:             t.Name,
		PublishedRef:       t.PublishedRef,
		DeliveryRef:        t.DeliveryRef,
		CommitSHA:          evictedSHA,
		ObservedAt:         now.UTC().Format(time.RFC3339),
		Conclusion:         "superseded-unobserved",
		SupersededByCommit: newestSHA,
	}, now)
}

func (w *Watcher) recordTerminalPayload(ctx context.Context, t settings.CITarget, p CIRunPayload, now time.Time) error {
	s, err := store.Open(ctx, w.storePath, true)
	if err != nil {
		return fmt.Errorf("opening store %q: %w", w.storePath, err)
	}
	defer s.Close()

	return s.WriteTx(ctx, func(tx *store.Tx) error {
		events, err := tx.Reader().EventsForObjects(0, []string{t.Name}, EventCIRun, EventCIProbeError, EventCIProbeOK)
		if err != nil {
			return err
		}
		if err := maybeAppendProbeOK(tx, events, t.Name, p.CommitSHA, now); err != nil {
			return err
		}
		recordedKeys := existingRunKeys(events)
		key := runRecordKey(p.Target, p.CommitSHA, p.RunID)
		if recordedKeys[key] {
			return nil
		}
		raw, err := json.Marshal(p)
		if err != nil {
			return err
		}
		objID := t.Name
		_, err = tx.Append(event.Event{
			Kind:       EventCIRun,
			ObjectType: "ci-target",
			ObjectID:   &objID,
			Payload:    raw,
			At:         now,
		})
		return err
	})
}

func (w *Watcher) recordProbeError(ctx context.Context, targetName, commitSHA string, pErr *ProbeError, now time.Time) error {
	s, err := store.Open(ctx, w.storePath, true)
	if err != nil {
		return fmt.Errorf("opening store %q: %w", w.storePath, err)
	}
	defer s.Close()
	return recordProbeErrorTransition(ctx, s, targetName, commitSHA, pErr, now)
}

func (w *Watcher) recordProbeOKIfInError(ctx context.Context, targetName, commitSHA string, now time.Time) error {
	s, err := store.Open(ctx, w.storePath, false)
	if err != nil {
		return fmt.Errorf("opening store %q: %w", w.storePath, err)
	}
	var inErr bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		events, err := r.EventsForObjects(0, []string{targetName}, EventCIProbeError, EventCIProbeOK)
		if err != nil {
			return err
		}
		inErr = inProbeErrorState(events)
		return nil
	})
	s.Close()
	if err != nil || !inErr {
		return err
	}

	ws, err := store.Open(ctx, w.storePath, true)
	if err != nil {
		return fmt.Errorf("opening store %q: %w", w.storePath, err)
	}
	defer ws.Close()
	return ws.WriteTx(ctx, func(tx *store.Tx) error {
		events, err := tx.Reader().EventsForObjects(0, []string{targetName}, EventCIProbeError, EventCIProbeOK)
		if err != nil {
			return err
		}
		return maybeAppendProbeOK(tx, events, targetName, commitSHA, now)
	})
}

func pollIntervalDuration(t settings.CITarget) time.Duration {
	if t.PollIntervalSeconds > 0 {
		return time.Duration(t.PollIntervalSeconds) * time.Second
	}
	return time.Duration(settings.DefaultCIPollIntervalSeconds) * time.Second
}

func probeBackoffDelay(t settings.CITarget, consecutiveErrors int) time.Duration {
	base := pollIntervalDuration(t)
	if consecutiveErrors <= 1 {
		return base
	}
	shift := consecutiveErrors - 1
	if shift > 10 {
		shift = 10
	}
	d := base << shift
	if d > maxProbeBackoff || d <= 0 {
		return maxProbeBackoff
	}
	return d
}

func hasInFlight(list []*inFlightCommit, sha string) bool {
	for _, c := range list {
		if c.commitSHA == sha {
			return true
		}
	}
	return false
}

func findCommitIndex(list []*inFlightCommit, sha string) int {
	for i, c := range list {
		if c.commitSHA == sha {
			return i
		}
	}
	return -1
}
