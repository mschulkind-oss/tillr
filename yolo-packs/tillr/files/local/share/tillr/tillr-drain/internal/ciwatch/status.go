package ciwatch

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// StatusReport summarizes one `ci-status` probe pass across selected targets.
type StatusReport struct {
	Targets []TargetStatus `json:"targets"`
}

// TargetStatus summarizes the resolved commit and probe result for one target.
type TargetStatus struct {
	Target       string      `json:"target"`
	PublishedRef string      `json:"published_ref"`
	CommitSHA    string      `json:"commit_sha,omitempty"`
	State        string      `json:"state"`
	Runs         []RunStatus `json:"runs,omitempty"`
	ProbeError   string      `json:"probe_error,omitempty"`
}

// RunStatus summarizes one observed run in a target's probe pass.
type RunStatus struct {
	RunID            string   `json:"run_id,omitempty"`
	Workflow         string   `json:"workflow,omitempty"`
	Status           string   `json:"status"`
	Conclusion       string   `json:"conclusion,omitempty"`
	URL              string   `json:"url,omitempty"`
	LogPath          string   `json:"log_path,omitempty"`
	FailureSignature string   `json:"failure_signature,omitempty"`
	FailureKeys      []string `json:"failure_keys,omitempty"`
	Recorded         bool     `json:"recorded"`
}

// ResolvePublishedRef resolves target.PublishedRef to a full commit SHA, using
// target.GitDir when configured. Returns ("", false, nil) if the ref does not exist.
func ResolvePublishedRef(ctx context.Context, root string, target settings.CITarget) (string, bool, error) {
	dir := root
	if target.GitDir != "" {
		if filepath.IsAbs(target.GitDir) {
			dir = target.GitDir
		} else {
			dir = filepath.Join(root, target.GitDir)
		}
	}
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--verify", "--quiet", target.PublishedRef+"^{commit}")
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			return "", false, nil
		}
		return "", false, fmt.Errorf("resolving %s in %s: %w", target.PublishedRef, dir, err)
	}
	sha := strings.TrimSpace(string(out))
	if sha == "" {
		return "", false, nil
	}
	return sha, true, nil
}

// CheckStatus runs one probe pass across all configured targets (or the single
// target named by targetFilter), recording terminal drain.ci-run and
// probe-transition events idempotently into storePath.
func CheckStatus(ctx context.Context, root, storePath string, cfg settings.CI, targetFilter string, now time.Time) (StatusReport, error) {
	var selected []settings.CITarget
	for _, t := range cfg.Targets {
		if targetFilter == "" || t.Name == targetFilter {
			selected = append(selected, t)
		}
	}
	if targetFilter != "" && len(selected) == 0 {
		return StatusReport{}, fmt.Errorf("unknown ci target %q", targetFilter)
	}
	if len(selected) == 0 {
		return StatusReport{Targets: []TargetStatus{}}, nil
	}

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return StatusReport{}, fmt.Errorf("opening store %q: %w", storePath, err)
	}
	defer s.Close()

	report := StatusReport{Targets: make([]TargetStatus, 0, len(selected))}
	for _, target := range selected {
		ts, err := checkOneTarget(ctx, root, s, target, now)
		if err != nil {
			return StatusReport{}, err
		}
		report.Targets = append(report.Targets, ts)
	}
	return report, nil
}

func checkOneTarget(ctx context.Context, root string, s *store.Store, target settings.CITarget, now time.Time) (TargetStatus, error) {
	ts := TargetStatus{
		Target:       target.Name,
		PublishedRef: target.PublishedRef,
	}
	commitSHA, ok, err := ResolvePublishedRef(ctx, root, target)
	if err != nil {
		return TargetStatus{}, err
	}
	if !ok {
		ts.State = "unpublished"
		return ts, nil
	}
	ts.CommitSHA = commitSHA

	out, pErr := RunProbe(ctx, root, target, commitSHA)
	if pErr != nil {
		ts.State = "probe-error"
		ts.ProbeError = pErr.Error()
		if err := recordProbeErrorTransition(ctx, s, target.Name, commitSHA, pErr, now); err != nil {
			return TargetStatus{}, err
		}
		return ts, nil
	}

	// Prepare any failure logs and payloads before taking the store write tx.
	type preparedRun struct {
		status  RunStatus
		payload *CIRunPayload
	}
	var prepared []preparedRun
	var anyInFlight bool
	if len(out.Runs) == 0 {
		if target.RegistrationGraceSeconds == 0 {
			p := CIRunPayload{
				Subject:      target.Name,
				Target:       target.Name,
				PublishedRef: target.PublishedRef,
				DeliveryRef:  target.DeliveryRef,
				CommitSHA:    commitSHA,
				RunID:        "",
				ObservedAt:   now.UTC().Format(time.RFC3339),
				Conclusion:   "no-run",
			}
			prepared = append(prepared, preparedRun{
				status:  RunStatus{Status: "completed", Conclusion: "no-run"},
				payload: &p,
			})
		} else {
			ts.State = "pending-registration"
		}
	} else {
		for _, r := range out.Runs {
			if r.Status != "completed" {
				anyInFlight = true
				prepared = append(prepared, preparedRun{
					status: RunStatus{
						RunID:    r.RunID,
						Workflow: r.Workflow,
						Status:   r.Status,
						URL:      ScrubSecrets(r.URL),
					},
				})
				continue
			}

			var logPath, sig string
			var keys []string
			if isFailureConclusion(r.Conclusion) {
				rawLog := r.Log
				if rawLog == "" && len(target.LogCommand) > 0 {
					fetched, logErr := FetchRunLog(ctx, root, target, commitSHA, r)
					if logErr != nil {
						ts.State = "probe-error"
						ts.ProbeError = logErr.Error()
						if err := recordProbeErrorTransition(ctx, s, target.Name, commitSHA, logErr, now); err != nil {
							return TargetStatus{}, err
						}
						return ts, nil
					}
					rawLog = fetched
				}
				if rawLog != "" {
					var err error
					logPath, err = WriteScrubbedLog(root, target.Name, commitSHA, r.RunID, rawLog, target.MaxLogBytes)
					if err != nil {
						return TargetStatus{}, err
					}
				}
				sig, keys = ExtractFailureSignature(r.Workflow, r.FailingJob, r.FailingStep, r.Conclusion, r.FailingJobs, ScrubSecrets(rawLog))
			}

			scrubbedJobs := make([]FailingJob, len(r.FailingJobs))
			for i, fj := range r.FailingJobs {
				fj.URL = ScrubSecrets(fj.URL)
				scrubbedJobs[i] = fj
			}

			p := CIRunPayload{
				Subject:          target.Name,
				Target:           target.Name,
				PublishedRef:     target.PublishedRef,
				DeliveryRef:      target.DeliveryRef,
				CommitSHA:        commitSHA,
				RunID:            r.RunID,
				Workflow:         r.Workflow,
				URL:              ScrubSecrets(r.URL),
				StartedAt:        r.StartedAt,
				CompletedAt:      r.CompletedAt,
				ObservedAt:       now.UTC().Format(time.RFC3339),
				Conclusion:       r.Conclusion,
				FailingJob:       r.FailingJob,
				FailingStep:      r.FailingStep,
				FailingJobs:      scrubbedJobs,
				FailureSummary:   ScrubSecrets(r.FailureSummary),
				LogPath:          logPath,
				FailureSignature: sig,
				FailureKeys:      keys,
			}
			prepared = append(prepared, preparedRun{
				status: RunStatus{
					RunID:            r.RunID,
					Workflow:         r.Workflow,
					Status:           r.Status,
					Conclusion:       r.Conclusion,
					URL:              p.URL,
					LogPath:          logPath,
					FailureSignature: sig,
					FailureKeys:      keys,
				},
				payload: &p,
			})
		}
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		events, err := tx.Reader().EventsForObjects(0, []string{target.Name}, EventCIRun, EventCIProbeError, EventCIProbeOK)
		if err != nil {
			return err
		}
		if err := maybeAppendProbeOK(tx, events, target.Name, commitSHA, now); err != nil {
			return err
		}
		recordedKeys := existingRunKeys(events)
		for i := range prepared {
			if prepared[i].payload == nil {
				continue
			}
			key := runRecordKey(prepared[i].payload.Target, prepared[i].payload.CommitSHA, prepared[i].payload.RunID)
			if recordedKeys[key] {
				continue
			}
			rawPayload, err := json.Marshal(prepared[i].payload)
			if err != nil {
				return err
			}
			objID := target.Name
			if _, err := tx.Append(event.Event{
				Kind:       EventCIRun,
				ObjectType: "ci-target",
				ObjectID:   &objID,
				Payload:    rawPayload,
				At:         now,
			}); err != nil {
				return err
			}
			recordedKeys[key] = true
			prepared[i].status.Recorded = true
		}
		return nil
	}); err != nil {
		return TargetStatus{}, err
	}

	for _, pr := range prepared {
		ts.Runs = append(ts.Runs, pr.status)
	}
	if ts.State == "" {
		if anyInFlight {
			ts.State = "in-progress"
		} else {
			ts.State = "settled"
		}
	}
	return ts, nil
}

func isFailureConclusion(conclusion string) bool {
	return conclusion == "failure" || conclusion == "timed_out" || conclusion == "action_required"
}

func runRecordKey(target, commitSHA, runID string) string {
	return target + "\x00" + commitSHA + "\x00" + runID
}

func existingRunKeys(events []event.Event) map[string]bool {
	keys := make(map[string]bool)
	for _, ev := range events {
		if ev.Kind != EventCIRun {
			continue
		}
		var p struct {
			Target    string `json:"target"`
			CommitSHA string `json:"commit_sha"`
			RunID     string `json:"run_id"`
		}
		if err := json.Unmarshal(ev.Payload, &p); err == nil {
			keys[runRecordKey(p.Target, p.CommitSHA, p.RunID)] = true
		}
	}
	return keys
}

func inProbeErrorState(events []event.Event) bool {
	inErr := false
	for _, ev := range events {
		switch ev.Kind {
		case EventCIProbeError:
			inErr = true
		case EventCIProbeOK:
			inErr = false
		}
	}
	return inErr
}

func recordProbeErrorTransition(ctx context.Context, s *store.Store, target, commitSHA string, pErr *ProbeError, now time.Time) error {
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		events, err := tx.Reader().EventsForObjects(0, []string{target}, EventCIProbeError, EventCIProbeOK)
		if err != nil {
			return err
		}
		if inProbeErrorState(events) {
			return nil
		}
		raw, err := json.Marshal(CIProbeErrorPayload{
			Subject:       target,
			Target:        target,
			CommitSHA:     commitSHA,
			ExitCode:      pErr.ExitCode,
			Reason:        pErr.Reason,
			StderrExcerpt: pErr.StderrExcerpt,
			ObservedAt:    now.UTC().Format(time.RFC3339),
		})
		if err != nil {
			return err
		}
		objID := target
		_, err = tx.Append(event.Event{
			Kind:       EventCIProbeError,
			ObjectType: "ci-target",
			ObjectID:   &objID,
			Payload:    raw,
			At:         now,
		})
		return err
	})
}

func maybeAppendProbeOK(tx *store.Tx, events []event.Event, target, commitSHA string, now time.Time) error {
	if !inProbeErrorState(events) {
		return nil
	}
	raw, err := json.Marshal(CIProbeOKPayload{
		Subject:    target,
		Target:     target,
		CommitSHA:  commitSHA,
		ObservedAt: now.UTC().Format(time.RFC3339),
	})
	if err != nil {
		return err
	}
	objID := target
	_, err = tx.Append(event.Event{
		Kind:       EventCIProbeOK,
		ObjectType: "ci-target",
		ObjectID:   &objID,
		Payload:    raw,
		At:         now,
	})
	return err
}
