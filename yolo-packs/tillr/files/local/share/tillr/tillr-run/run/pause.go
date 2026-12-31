package run

// Architecture and invariants: docs/reference/tillr-restart.md

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mschulkind-oss/tillr/procgroup"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// Pause kinds describe the adapter's stopping and continuation capabilities.
const (
	PauseAtGap         = "stops-at-a-gap"
	PauseWhereItStands = "stops-where-it-stands"
	PauseCannotResume  = "cannot-resume"
	PauseRequestKind   = "run.pause-request"
)

// InterruptedRestartNotice is the runner-authored line separating interrupted log segments.
const InterruptedRestartNotice = "The session was interrupted by a restart. Preserve existing work and continue the same attempt.\n"

// ReadPauseKind reads the declaration beside the adapter, never from policy.
func ReadPauseKind(backendsDir, adapter string) (string, error) {
	extractor := extractorFor(backendsDir, adapter)
	if extractor == "" {
		return "", Usagef("adapter %q has no directory for its pause-kind declaration", adapter)
	}
	path := filepath.Join(filepath.Dir(extractor), "pause-kind")
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", Usagef("reading adapter pause-kind at %s: %v", path, err)
	}
	kind := strings.TrimSuffix(string(raw), "\n")
	switch kind {
	case PauseAtGap, PauseWhereItStands, PauseCannotResume:
		return kind, nil
	}
	return "", Usagef("%s holds %q: want one line, stops-at-a-gap, stops-where-it-stands or cannot-resume", path, string(raw))
}

// pausePollInterval is how often a live run reads the store for a pause request. Each
// read takes a WAL shared-memory lock, so a short interval across many runs adds contention.
const (
	pausePollInterval  = time.Second
	repeatingExitGrace = time.Second
)

type pauseRequest struct {
	TimeoutMS int64 `json:"timeout_ms"`
}

// RequestPause records the operator's request for a live run. No item, verdict or
// retry state is changed. The executor consumes it before its next terminal write.
func RequestPause(ctx context.Context, s *store.Store, id string, bound time.Duration, at time.Time) error {
	if id == "" || bound <= 0 {
		return Usagef("pause needs a run id and a positive timeout")
	}
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		var live int
		if err := tx.Reader().QueryRow(`SELECT COUNT(*) FROM lanes WHERE run_id = ? AND state = ?`, id, LaneStateLeased).Scan(&live); err != nil {
			return Internalf("reading run lease: %v", err)
		}
		if live != 1 {
			return Usagef("run %q is not live: pause only requests a running session", id)
		}
		body, _ := json.Marshal(pauseRequest{TimeoutMS: bound.Milliseconds()})
		_, err := tx.Append(event.Event{Kind: PauseRequestKind, ObjectType: "run", ObjectID: &id, Payload: body, At: at.UTC()})
		return err
	})
}

// readPendingPause is the wait's read of the pause request; tests replace it to meet a busy store.
var readPendingPause = pendingPause

func pendingPause(ctx context.Context, s *store.Store, id string) (*pauseRequest, error) {
	var p *pauseRequest
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		var kind string
		var body []byte
		err := r.QueryRow(`SELECT kind, payload FROM events WHERE object_type = 'run' AND object_id = ? AND kind IN (?, ?, ?) ORDER BY seq DESC LIMIT 1`, id, PauseRequestKind, ResumeKind, FinishKind).Scan(&kind, &body)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		if kind == PauseRequestKind {
			var request pauseRequest
			if err := json.Unmarshal(body, &request); err != nil {
				return err
			}
			p = &request
		}
		return nil
	})
	return p, err
}

// waitForPause observes natural exits, durable pause requests and settled idle
// sessions. At-gap adapters watch TILLR_PAUSE_REQUEST and exit at a tool-call gap;
// the runner enforces the straggler bound. Other adapters receive TERM immediately.
func waitForPause(ctx context.Context, s *store.Store, cmd *exec.Cmd, id string, mark execMark, kind, path string, after func(time.Duration) <-chan time.Time, monitor *settledMonitor, poll time.Duration) (error, bool, bool, error) {
	if poll <= 0 {
		poll = pausePollInterval
	}
	if after == nil {
		after = time.After
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	defer monitor.silence.stop()
	if monitor.wall != nil {
		defer monitor.wall.stop()
	}
	var sample <-chan time.Time
	var repeatingTimer *time.Timer
	var repeatingKill <-chan time.Time
	defer func() {
		if repeatingTimer != nil {
			repeatingTimer.Stop()
		}
	}()
	for {
		monitor.updateBlockingPause()
		monitor.updateOfferCheckPause()
		// Prefer a natural exit to a pending observation.
		select {
		case err := <-done:
			return err, false, false, nil
		default:
		}
		var silenceCh <-chan time.Time
		var wallCh <-chan time.Time
		if monitor.wall != nil {
			wallCh = monitor.wall.ch
		}
		if monitor.silence != nil {
			silenceCh = monitor.silence.ch
		}
		select {
		case err := <-done:
			return err, false, false, nil
		case <-silenceCh:
			blocked := monitor.updateBlockingPause()
			offer := monitor.updateOfferCheckPause()
			if blocked || offer {
				continue
			}
			select {
			case err := <-done:
				return err, false, false, nil
			default:
			}
			obsErr := monitor.observe()
			livenessSampled := monitor.observeSilenceLiveness()
			if !livenessSampled {
				// /proc can be temporarily unreadable while a process exits, starts,
				// or crosses an access boundary. Failure to prove liveness is not
				// proof of idleness; re-arm and take another sample.
				monitor.silence.reset()
				continue
			}
			if obsErr == nil && monitor.silence.noteProgress(monitor.silenceRevision()) {
				continue
			}
			if ctx.Err() == nil {
				monitor.silence.timedOut = true
				monitor.silenceTimedOut = true
				cleanupErr := endRunProcessesNoReap(cmd.Process.Pid, mark)
				return <-done, false, false, cleanupErr
			}
		case <-repeatingKill:
			select {
			case err := <-done:
				return err, false, false, nil
			default:
			}
			if ctx.Err() == nil {
				// The harness recorded a detected loop as ended and did not exit within
				// the grace window; end the group rather than letting an in-session hook
				// prompt it again.
				killErr := procgroup.Kill(cmd.Process.Pid)
				waitErr := <-done
				if cleanupErr := endRunProcesses(cmd.Process.Pid, mark); cleanupErr != nil {
					return waitErr, false, false, cleanupErr
				}
				_ = killErr
				return waitErr, false, false, nil
			}
		case at := <-sample:
			if monitor.updateBlockingPause() {
				sample = monitor.after(SettledSampleInterval)
				continue
			}
			if monitor.sample(ctx, cmd.Process.Pid) {
				select {
				case err := <-done:
					return err, false, false, nil
				default:
				}
				if ctx.Err() == nil {
					killErr := procgroup.Signal(cmd.Process.Pid, syscall.SIGKILL)
					if killErr != nil && killErr != syscall.ESRCH {
						// A failed signal is not evidence of termination.
						monitor.idle = 0
						sample = monitor.after(SettledSampleInterval)
						continue
					}
					waitErr := <-done
					if cleanupErr := endRunProcesses(cmd.Process.Pid, mark); cleanupErr != nil {
						return waitErr, false, false, cleanupErr
					}
					// The parent can exit naturally between the channel check and
					// the signal. Preserve that exit rather than claiming we ended it.
					if exitErr, ok := waitErr.(*exec.ExitError); ok && killErr == nil {
						if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() && status.Signal() == syscall.SIGKILL {
							monitor.end = &settledEnd{monitor.settledAt, at.UTC().Format(time.RFC3339Nano)}
						}
					}
					return waitErr, false, false, nil
				}
			}
			sample = monitor.after(SettledSampleInterval)
		case <-ticker.C:
			monitor.initSilenceLiveness()
			blockingPaused := monitor.updateBlockingPause()
			monitor.updateOfferCheckPause()
			if monitor.records != nil {
				if err := monitor.records(); err != nil && !store.IsBusy(err) {
					_ = endRunProcessesNoReap(cmd.Process.Pid, mark)
					return <-done, false, false, Internalf("recording worker progress and sessions: %v", err)
				}
			}
			monitor.observeActivity(time.Now())
			if monitor.observeFault() && ctx.Err() == nil {
				// The adapter says it failed; the worker has nothing to repeat. End the group.
				killErr := procgroup.Kill(cmd.Process.Pid)
				waitErr := <-done
				if cleanupErr := endRunProcesses(cmd.Process.Pid, mark); cleanupErr != nil {
					return waitErr, false, false, cleanupErr
				}
				_ = killErr
				return waitErr, false, false, nil
			}
			obsErr := monitor.observe()
			monitor.observeSilenceLiveness()
			if !monitor.deferredDelivery && monitor.hasDeferredLandOffer() && ctx.Err() == nil {
				// A captured Claude land call is already the run's ending. Stop the harness
				// before background notifications can prompt an extra turn; this is a normal
				// deferred delivery, not an external interruption or adapter fault.
				monitor.deferredDelivery = true
				monitor.parked = true
				if cleanupErr := endRunProcesses(cmd.Process.Pid, mark); cleanupErr != nil {
					return <-done, false, false, cleanupErr
				}
				return <-done, false, false, nil
			}
			if obsErr == nil {
				monitor.silence.noteProgress(monitor.silenceRevision())
			}
			if obsErr == nil && monitor.repeating != nil && ctx.Err() == nil && !blockingPaused {
				select {
				case err := <-done:
					return err, false, false, nil
				default:
				}
				if monitor.stall != nil {
					// The native stall detector ended a stuck worker; end the group now.
					killErr := procgroup.Kill(cmd.Process.Pid)
					waitErr := <-done
					if cleanupErr := endRunProcesses(cmd.Process.Pid, mark); cleanupErr != nil {
						return waitErr, false, false, cleanupErr
					}
					_ = killErr
					return waitErr, false, false, nil
				}
				// The harness recorded a detected loop as ended and is usually about to
				// exit 0. Give it a brief grace window to exit cleanly before killing
				// the group (in case an in-session hook prompts it again).
				if repeatingKill == nil {
					repeatingTimer = time.NewTimer(repeatingExitGrace)
					repeatingKill = repeatingTimer.C
				}
			}
			if sample == nil && obsErr == nil && monitor.reportReady(ctx) {
				monitor.sample(ctx, cmd.Process.Pid) // Baseline, not an idle sample.
				sample = monitor.after(SettledSampleInterval)
			}
			request, err := readPendingPause(ctx, s, id)
			if err != nil && store.IsBusy(err) && ctx.Err() == nil {
				// A busy store is the store's fault, not the worker's: skip this check and
				// look again at the next tick. A live worker is never ended for it.
				continue
			}
			if err != nil {
				if ctx.Err() != nil {
					if cleanupErr := endRunProcessesNoReap(cmd.Process.Pid, mark); cleanupErr != nil {
						return <-done, false, false, cleanupErr
					}
					return <-done, false, false, nil
				}
				_ = endRunProcessesNoReap(cmd.Process.Pid, mark)
				return <-done, false, false, Internalf("reading pause request: %v", err)
			}
			if request == nil {
				continue
			}
			if err := os.WriteFile(path, []byte("pause\n"), 0600); err != nil {
				_ = endRunProcessesNoReap(cmd.Process.Pid, mark)
				return <-done, false, false, Internalf("handing pause request to adapter: %v", err)
			}
			// A request with no timeout_ms (the loop's build migration) has no straggler
			// bound for an at-gap adapter: it stops at its next gap or ends on its own, and
			// nothing is killed. Only a bounded request, the operator's, ends a straggler.
			bound := time.Duration(request.TimeoutMS) * time.Millisecond
			if kind != PauseAtGap {
				bound = 10 * time.Second
				_ = signalRunProcesses(cmd.Process.Pid, mark, syscall.SIGTERM)
			}
			var elapsed <-chan time.Time
			if bound > 0 {
				elapsed = after(bound)
			}
			for {
				select {
				case err := <-done:
					// A harness may exit while its shell is still running. Pausing must not
					// leave that shell writing concurrently with the next session.
					if cleanupErr := endRunProcesses(cmd.Process.Pid, mark); cleanupErr != nil {
						return err, true, kind != PauseAtGap, cleanupErr
					}
					return err, true, kind != PauseAtGap, nil
				case <-elapsed:
					cleanupErr := endRunProcessesNoReap(cmd.Process.Pid, mark)
					return <-done, true, true, cleanupErr
				case <-wallCh:
					select {
					case err := <-done:
						cleanupErr := endRunProcesses(cmd.Process.Pid, mark)
						return err, true, kind != PauseAtGap, cleanupErr
					default:
					}
					blocked := monitor.updateBlockingPause()
					offer := monitor.updateOfferCheckPause()
					if blocked || offer {
						wallCh = monitor.wall.ch
						continue
					}
					if ctx.Err() == nil {
						monitor.wallTimedOut = true
						monitor.wall.cancel()
					}
					cleanupErr := endRunProcessesNoReap(cmd.Process.Pid, mark)
					return <-done, false, false, cleanupErr
				case <-ctx.Done():
					cleanupErr := endRunProcessesNoReap(cmd.Process.Pid, mark)
					return <-done, false, false, cleanupErr
				}
			}
		case <-wallCh:
			select {
			case err := <-done:
				return err, false, false, nil
			default:
			}
			blocked := monitor.updateBlockingPause()
			offer := monitor.updateOfferCheckPause()
			if blocked || offer {
				continue
			}
			if ctx.Err() == nil {
				monitor.wallTimedOut = true
				monitor.wall.cancel()
			}
			cleanupErr := endRunProcessesNoReap(cmd.Process.Pid, mark)
			return <-done, false, false, cleanupErr
		case <-ctx.Done():
			cleanupErr := endRunProcessesNoReap(cmd.Process.Pid, mark)
			return <-done, false, false, cleanupErr
		}
	}
}

// continuationSessionID recovers the durably claimed session even if the executor
// died after its claim committed but before publishing the lane's session-id file.
func continuationSessionID(ctx context.Context, s *store.Store, req Request, lane string) (string, error) {
	// The staged session file remains a required part of the lane. Recover a
	// stale id, not an unstaged lane whose session file was deliberately removed.
	staged, err := ReadSessionID(lane)
	if err != nil || staged == "" {
		return staged, err
	}
	var claimed *resume
	err = waitBusy(ctx, func() error {
		return s.ReadTx(ctx, func(r *store.Reader) error {
			var body []byte
			err := r.QueryRow(`SELECT payload FROM events WHERE object_type='run' AND object_id=? AND kind=? ORDER BY seq DESC LIMIT 1`, req.RunID, ResumeKind).Scan(&body)
			if err == sql.ErrNoRows {
				return nil
			}
			if err != nil {
				return err
			}
			var segment resume
			if err := json.Unmarshal(body, &segment); err != nil {
				return err
			}
			if segment.RunID == req.RunID && segment.ItemID == req.ItemID && segment.LaneID == req.LaneID && segment.Backend == req.Backend {
				if !IsSessionID(segment.SessionID) {
					return Internalf("run %s has an invalid claimed session id", req.RunID)
				}
				claimed = &segment
			}
			return nil
		})
	})
	if err != nil {
		return "", err
	}
	if claimed != nil {
		return claimed.SessionID, nil
	}
	return staged, nil
}

// prepareContinuation supplies the adapter's first prompt without replacing the
// staged brief. A non-resumable adapter gets a new UUID, but the run and lane stay.
func prepareContinuation(req Request, kind, lane, worktree, durable string) (string, string, error) {
	mode, prompt, _, _, err := prepareContinuationSession(req, kind, lane, worktree, durable, "", "", req.Resume || req.SessionTurn)
	return mode, prompt, err
}

// Mint in memory. Publishing session-id before the resume claim would lose the
// original session if the executor died before claiming a backend handoff.
//
// access and outputsDir name the run's access and its own writable artifacts directory. A
// read-only continuation is told to write only there: a resumed session keeps the prior
// run's absolute artifacts path in its context, and that directory is read-only.
func prepareContinuationSession(req Request, kind, lane, worktree, durable, access, outputsDir string, hasPriorConversation bool) (string, string, string, string, error) {
	mode, session, resumeReason := "new", "", ""
	if (!req.Resume && !req.SessionTurn) || !hasPriorConversation {
		return mode, "", "", "", nil
	}
	mode = "resume"
	noticePath := filepath.Join(durable, "pause-notice")
	notice, err := os.ReadFile(noticePath)
	if err != nil && !os.IsNotExist(err) {
		return "", "", "", "", Internalf("reading pause notice: %v", err)
	}
	restarting := len(notice) > 0
	if req.ResumePrompt != "" {
		notice = []byte(req.ResumePrompt + "\n")
		resumeReason = "resume-prompt"
	} else if restarting {
		resumeReason = "pause-notice"
	}
	readOnly := access == AccessReadOnly
	if len(notice) == 0 {
		resumeReason = "interrupted-and-continued"
		if readOnly {
			notice = []byte("Interrupted-and-continued: no pause notice or resume prompt was recorded; continuing the recorded session.\nContinue the same attempt from where you stopped. This run is read-only: do not modify the worktree or commit; write declared outputs only under the current run's artifacts directory.\n")
		} else {
			notice = []byte("Interrupted-and-continued: no pause notice or resume prompt was recorded; continuing the recorded session in the preserved worktree.\nContinue the same attempt from where you stopped. The session was interrupted; keep existing work and make only the one requested commit.\n")
		}
	}
	if req.SessionTurn {
		if readOnly {
			notice = append(notice, []byte("\nThis is a new run record in your existing session. Use the continuation delta above, inspect the current checkout without modifying it, and write declared outputs only under the current run's artifacts directory.\n")...)
		} else {
			notice = append(notice, []byte("\nThis is a new run record in your existing session. Use the continuation delta above, inspect the current checkout, and make only the newly requested change.\n")...)
		}
	}
	if outputsDir != "" && !strings.Contains(string(notice), outputsDir) && !strings.Contains(req.ResumePrompt, "Fix the verdict file and rewrite ") {
		notice = append(notice, []byte("\nThe current run's writable artifacts directory (TILLR_OUTPUTS_DIR) is "+outputsDir+". Write every declared output there. Any earlier run's .tillr/loop/<prior-run-id>/artifacts directory is read-only and must not be written to.\n")...)
	}
	if req.FreshSession || kind == PauseCannotResume {
		mode = "new"
		resumeReason = ""
		var uuid [16]byte
		if _, err := rand.Read(uuid[:]); err != nil {
			return "", "", "", "", Internalf("minting fresh session: %v", err)
		}
		uuid[6] = (uuid[6] & 15) | 64
		uuid[8] = (uuid[8] & 63) | 128
		session = fmt.Sprintf("%x-%x-%x-%x-%x", uuid[:4], uuid[4:6], uuid[6:8], uuid[8:10], uuid[10:])
		reason := "The earlier session was cut short."
		if kind == PauseCannotResume {
			reason = "The adapter declares cannot-resume."
		}
		if restarting {
			reason = "The earlier session was stopped for a restart and was interrupted by a restart."
		}
		if req.ResumePrompt != "" {
			reason = req.ResumePrompt
		}
		notice = []byte(fmt.Sprintf("%s Continue the same attempt in a fresh session, preserving the worktree and its uncommitted changes. Transcript: %s. Worktree: %s.\n", reason, filepath.Join(lane, req.RunID+".log"), worktree))
		report := filepath.Join(durable, "report.md")
		if _, err := os.Stat(report); err == nil {
			notice = append(notice, []byte("Report: "+report+".\n")...)
		}
		brief, err := os.ReadFile(filepath.Join(lane, "brief.md"))
		if err != nil {
			return "", "", "", "", Usagef("reading the fresh session's brief: %v", err)
		}
		notice = append(notice, brief...)
	}
	prompt := filepath.Join(durable, "resume-prompt")
	if err := os.WriteFile(prompt, notice, 0600); err != nil {
		return "", "", "", "", Internalf("writing continuation prompt: %v", err)
	}
	if err := os.Remove(noticePath); err != nil && !os.IsNotExist(err) {
		return "", "", "", "", Internalf("consuming restart notice: %v", err)
	}
	return mode, prompt, session, resumeReason, nil
}
