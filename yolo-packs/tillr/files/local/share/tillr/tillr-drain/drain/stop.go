package drain

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-drain/restart"
	drainstop "github.com/mschulkind-oss/tillr-drain/stop"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// StopRequestedKind records that drain.Stop flagged at least one live local loop session.
const StopRequestedKind = "drain.stop-requested"

func init() {
	if err := event.Register(StopRequestedKind, Utility); err != nil {
		panic(err)
	}
}

type stopRequested struct {
	ID         string    `json:"id"`
	SessionIDs []string  `json:"session_ids"`
	EndRuns    bool      `json:"end_runs"`
	At         time.Time `json:"at"`
}

// startRunFace serializes startup with the interruption record. EndRuns can
// discover an already started face from its inherited process environment even
// if the supervisor crashes immediately after Start, before any later writes.
//
// A continuation (req.Resume) is a deliberate later segment of the same run and is
// not refused: the interruption ended the segment that was in flight, and the
// continuation's run.resume event reopens the run for judgment.
func (s *ProcessSteps) startRunFace(cmd *exec.Cmd, req run.Request) error {
	return s.startRunFaceContext(context.Background(), cmd, req)
}

func (s *ProcessSteps) startRunFaceContext(ctx context.Context, cmd *exec.Cmd, req run.Request) error {
	start := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		loop, _ := ctx.Value(runStartAdmissionKey{}).(*Loop)
		if loop == nil {
			return cmd.Start()
		}
		if loop.cfg.Restart == nil {
			return cmd.Start()
		}
		// The deferred settlement may finish after we read the request. Keep
		// exec excluded until the child is either started or refused.
		loop.restartMechanical.RLock()
		defer loop.restartMechanical.RUnlock()
		if loop.restartReplaced.Load() {
			return errRestartPending
		}
		db, err := store.Open(ctx, s.Store, true)
		if err != nil {
			return err
		}
		defer db.Close()
		// File and handoff are ordered by the same store writer. Hold it only
		// through Start (not Wait); the child performs its own allocation later.
		return db.WriteTx(ctx, func(tx *store.Tx) error {
			state, err := restart.ReadState(tx.Reader(), restart.RoleDrain)
			if err != nil {
				return err
			}
			if len(state.Pending) > 0 && !loop.restartActionDeferred() {
				return errRestartPending
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			return cmd.Start()
		})
	}
	if req.Resume {
		return withRunStartLock(ctx, s.Store, start)
	}
	return s.startRunContext(ctx, req.RunID, start)
}

func withRunStartLock(ctx context.Context, path string, action func() error) error {
	identity, err := processStoreIdentity(path)
	if err != nil {
		return err
	}
	lock, err := os.OpenFile(identity+".drain-start.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EAGAIN {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	return action()
}

func (s *ProcessSteps) startRun(id string, start func() error) error {
	return s.startRunContext(context.Background(), id, start)
}

func (s *ProcessSteps) startRunContext(ctx context.Context, id string, start func() error) error {
	return withRunStartLock(ctx, s.Store, func() error {
		db, err := store.OpenRead(ctx, s.Store)
		if err != nil {
			return err
		}
		stopped := 0
		err = db.ReadTx(ctx, func(r *store.Reader) error {
			if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, loopOrphanedKind, id).Scan(&stopped); err != nil {
				return err
			}
			var member int
			if err := r.QueryRow(`SELECT COUNT(*) FROM read_only_runs WHERE run_id=?`, id).Scan(&member); err != nil {
				return err
			}
			if member == 0 {
				return nil
			}
			works, err := readPending(r)
			if err != nil {
				return err
			}
			for _, work := range works {
				for _, node := range parallelNodes(work.Decision) {
					if node.RunRequest != nil && node.RunRequest.RunID == id {
						if work.Orphaned || work.Done {
							stopped++
						}
						return nil
					}
				}
			}
			// An old member not in the current group may not launch after recovery.
			stopped++
			return nil
		})
		db.Close()
		if err != nil {
			return err
		}
		if stopped != 0 {
			return Externalf("run %s was ended by an explicit loop stop before startup", id)
		}
		// The OS lock covers launch, but no store transaction does: startup
		// must not hold off the child's migration or an unrelated writer.
		return start()
	})
}

// Stop stops the registered supervisors. For --end-runs it ends current workers
// immediately, then repeats after the supervisors close or die, covering a
// dispatch racing the request and a supervisor dying before acknowledgment.
//
// StopConfig names the store and the clock; StopReport lists what was left alone.
type StopConfig struct {
	Store   string
	EndRuns bool
	// Now is the clock a session heartbeat is judged against (default time.Now).
	Now func() time.Time
}

// StopReport says what a stop could not act on, one line per session or run.
type StopReport struct {
	Skipped []string
}

func Stop(ctx context.Context, cfg StopConfig) (StopReport, error) {
	var report StopReport
	err := stop(ctx, cfg, &report)
	return report, err
}

// SessionGrace is how long past its recorded next pass a session still counts as
// live. It matches the observatory's allowance (tillr-view SessionGraceMS), so the
// stop face and the waiting face agree about which loop is running.
const SessionGrace = drainstop.SessionGrace

func stop(ctx context.Context, cfg StopConfig, report *StopReport) error {
	path, endRuns, now := cfg.Store, cfg.EndRuns, cfg.Now
	if now == nil {
		now = time.Now
	}
	db, err := store.Open(ctx, path, true)
	if err != nil {
		return err
	}
	defer db.Close()
	here, err := currentLoopOwner()
	if err != nil {
		return err
	}
	type session struct {
		id         string
		owner      *LoopOwner
		nextPassAt int64
	}
	// Read the open sessions, judge them with no transaction open, then flag the
	// local live ones in a short write that re-checks each is still open.
	var observed []session
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT session_id, loop_owner, next_pass_at FROM drain_sessions WHERE ended_at IS NULL AND loop_owner IS NOT NULL`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var raw []byte
			var next int64
			if err := rows.Scan(&id, &raw, &next); err != nil {
				return err
			}
			var owner LoopOwner
			if err := json.Unmarshal(raw, &owner); err != nil {
				return err
			}
			observed = append(observed, session{id, &owner, next})
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	var sessions []session
	var foreignLive []string
	at := now()
	for _, s := range observed {
		if s.owner.Domain != here.Domain || s.owner.UID != here.UID {
			// This domain can neither see nor signal that process. Its heartbeat is
			// the only evidence: a stale one is a loop that died without ending its
			// session (a jail relaunch, a reboot, SIGKILL); a current one is live.
			if at.UnixMilli() > s.nextPassAt+SessionGrace.Milliseconds() {
				report.Skipped = append(report.Skipped, fmt.Sprintf("session %s: another process domain, heartbeat stale since %s; treated as dead", s.id, time.UnixMilli(s.nextPassAt).UTC().Format(time.RFC3339)))
			} else {
				foreignLive = append(foreignLive, s.id)
				report.Skipped = append(report.Skipped, fmt.Sprintf("session %s: a live loop in another process domain; stop it there", s.id))
			}
			continue
		}
		dead, err := ownerDead(s.owner, here)
		if err != nil {
			return err
		}
		if dead {
			report.Skipped = append(report.Skipped, fmt.Sprintf("session %s: its loop process is gone", s.id))
			continue
		}
		sessions = append(sessions, s)
	}
	if len(sessions) > 0 {
		flag := 1
		if endRuns {
			flag = 2
		}
		if err := db.WriteTx(ctx, func(tx *store.Tx) error {
			var stoppedIDs []string
			for _, s := range sessions {
				res, err := tx.Exec(`UPDATE drain_sessions SET stop_requested = MAX(COALESCE(stop_requested,0), ?) WHERE session_id = ? AND ended_at IS NULL`, flag, s.id)
				if err != nil {
					return err
				}
				affected, err := res.RowsAffected()
				if err != nil {
					return err
				}
				if affected > 0 {
					stoppedIDs = append(stoppedIDs, s.id)
				}
			}
			if len(stoppedIDs) > 0 {
				var suffix [4]byte
				if _, err := rand.Read(suffix[:]); err != nil {
					return fmt.Errorf("minting a stop id: %v", err)
				}
				utcAt := at.UTC()
				id := fmt.Sprintf("stop-drain-%d-%x", utcAt.UnixMilli(), suffix)
				body, err := json.Marshal(stopRequested{
					ID:         id,
					SessionIDs: stoppedIDs,
					EndRuns:    endRuns,
					At:         utcAt,
				})
				if err != nil {
					return err
				}
				if _, err := tx.Append(event.Event{
					Kind:       StopRequestedKind,
					ObjectType: "session",
					ObjectID:   &id,
					Payload:    body,
					At:         utcAt,
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	for _, s := range sessions {
		dead, err := ownerDead(s.owner, here)
		if err != nil {
			return err
		}
		if dead {
			continue
		}
		if err := syscall.Kill(s.owner.PID, syscall.SIGTERM); err != nil && !processGone(err) {
			return err
		}
	}
	if endRuns {
		skipped, err := EndRuns(ctx, path)
		report.Skipped = append(report.Skipped, skipped...)
		if err != nil {
			return err
		}
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for _, s := range sessions {
		for {
			dead, err := ownerDead(s.owner, here)
			if err != nil {
				return err
			}
			if dead {
				break
			}
			// An ended session is a bookkeeping receipt, not process exit.
			// The old supervisor may still own its descriptors during teardown.
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
		}
	}
	if endRuns && len(sessions) > 0 {
		// Again, after the supervisors are gone: a dispatch racing the request.
		skipped, err := EndRuns(ctx, path)
		report.Skipped = append(report.Skipped, skipped...)
		if err != nil {
			return err
		}
	}
	if len(foreignLive) > 0 {
		return Externalf("loop %s belongs to another process domain and is live; stop it there", strings.Join(foreignLive, ", "))
	}
	stoppedGates, err := stopDetachedGatesForStore(ctx, db, path, at)
	if err != nil {
		return err
	}
	if len(sessions) == 0 && stoppedGates == 0 && !endRuns {
		return Usagef("no live loop is registered in %s; surviving runs were left alone", path)
	}
	return nil
}

func stopDetachedGatesForStore(ctx context.Context, db *store.Store, storePath string, at time.Time) (int, error) {
	var candidates []Candidate
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		for _, w := range works {
			if w == nil || w.Done || w.Candidate == nil || w.Decision.RunRequest == nil {
				continue
			}
			c := *w.Candidate
			if c.RunID == "" {
				c.RunID = w.Decision.RunRequest.RunID
			}
			candidates = append(candidates, c)
		}
		return nil
	}); err != nil {
		return 0, err
	}
	steps := &ProcessSteps{
		Store: storePath,
		Now:   func() time.Time { return at },
	}
	stopped := 0
	for _, c := range candidates {
		for _, dir := range candidateGateDirsForStore(storePath, c) {
			face, ok := readDetachedGateFace(dir)
			if !ok || face.RunID != c.RunID {
				continue
			}
			running, err := heavySupervisorRunning(face.PID, face.StartTicks)
			if err != nil || !running {
				continue
			}
			steps.stopDetachedGate(detachedGateHandle{dir: dir, face: face})
			steps.recordGateStopped(ctx, c, "loop-stopped")
			stopped++
		}
	}
	return stopped, nil
}

func candidateGateDirsForStore(storePath string, c Candidate) []string {
	var dirs []string
	add := func(p string) {
		if p == "" {
			return
		}
		p = filepath.Clean(p)
		for _, existing := range dirs {
			if existing == p {
				return
			}
		}
		dirs = append(dirs, p)
	}
	if storePath != "" && filepath.Base(filepath.Dir(storePath)) == TillrDir {
		add(RunDir(filepath.Dir(filepath.Dir(storePath)), c.RunID))
	}
	if c.Worktree != "" {
		if raw, err := os.ReadFile(filepath.Join(c.Worktree, ".git")); err == nil {
			line := strings.TrimSpace(string(raw))
			if strings.HasPrefix(line, "gitdir:") {
				gitdir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
				if !filepath.IsAbs(gitdir) {
					gitdir = filepath.Join(c.Worktree, gitdir)
				}
				gitdir = filepath.Clean(gitdir)
				if filepath.Base(filepath.Dir(gitdir)) == "worktrees" && filepath.Base(filepath.Dir(filepath.Dir(gitdir))) == ".git" {
					add(RunDir(filepath.Dir(filepath.Dir(filepath.Dir(gitdir))), c.RunID))
				}
			}
		}
		add(filepath.Join(c.Worktree, ".git", "tillr-gate", c.RunID))
	}
	if storePath != "" {
		add(filepath.Join(filepath.Dir(storePath), "gate-runs", c.RunID))
	}
	return dirs
}

func (l *Loop) endRequestedRuns() error {
	if l.sessionID == "" {
		return nil
	}
	db, err := store.OpenRead(context.Background(), l.cfg.Store)
	if err != nil {
		return err
	}
	defer db.Close()
	flag := 0
	if err := db.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COALESCE(stop_requested,0) FROM drain_sessions WHERE session_id = ?`, l.sessionID).Scan(&flag)
	}); err != nil {
		return err
	}
	if flag == 2 {
		skipped, err := EndRuns(context.Background(), l.cfg.Store)
		for _, line := range skipped {
			l.reportf("loop: end-runs: %s\n", line)
		}
		return err
	}
	return nil
}

// EndRuns is the drain's only run-signaling function. It was built against a tree with
// no `tillr run pause`, so each live run face gets SIGTERM after its interruption is
// committed, and no later item has changed that to a pause request. A live
// continuation counts even when its earlier segment has a terminal record.
//
// The process scan happens outside every store transaction: the write transaction
// only re-reads the pending work and appends the interruptions. The start lock is
// held throughout, so no run face can start between the scan and the record.
func EndRuns(ctx context.Context, path string) ([]string, error) {
	return endRunsWithLocator(ctx, path, nil, defaultRunOutputFiles(path))
}

func defaultRunOutputFiles(storePath string) func(string) []string {
	if storePath == "" {
		return nil
	}
	storeDir := filepath.Dir(storePath)
	if filepath.Base(storeDir) != ".tillr" {
		return nil
	}
	root := filepath.Dir(storeDir)
	return func(runID string) []string {
		dir := RunDir(root, runID)
		return []string{filepath.Join(dir, RunRecordFile), filepath.Join(dir, RunStderrFile)}
	}
}

// A non-nil selection restricts the stop to the items the current plan found
// closed or explicitly finished. Check the disposition again under the start lock.
func endRuns(ctx context.Context, path string, finishItems map[string]bool) ([]string, error) {
	return endRunsWithLocator(ctx, path, finishItems, defaultRunOutputFiles(path))
}

func endRunsWithLocator(ctx context.Context, path string, finishItems map[string]bool, locate func(string) []string) ([]string, error) {
	var skipped []string
	err := withRunStartLock(ctx, path, func() error {
		db, err := store.Open(ctx, path, true)
		if err != nil {
			return err
		}
		defer db.Close()
		here, err := currentLoopOwner()
		if err != nil {
			return err
		}
		type candidate struct {
			work        *pendingWork
			rec         *run.Record
			settled     bool
			control     string
			closedState string
		}
		var candidates []candidate
		var endedSessions map[LoopOwner]bool
		var staleForeignSessions map[LoopOwner]bool
		hasForeign := false
		if err := db.ReadTx(ctx, func(r *store.Reader) error {
			works, err := readPending(r)
			if err != nil {
				return err
			}
			for _, work := range works {
				if work.Done || work.Decision.RunRequest == nil {
					continue
				}
				var closedStateName string
				if finishItems != nil {
					if !finishItems[work.Decision.ItemID] {
						continue
					}
					closed, state, err := itemClosedInStore(r, work.Decision.ItemID)
					if err != nil {
						return err
					}
					if closed {
						closedStateName = state
					} else {
						finished, err := operatorFinishedLanding(r, work.Decision.ItemID)
						if err != nil {
							return err
						}
						if !finished {
							continue
						}
					}
				}
				if fromOtherDomain(work.Owner, here) {
					hasForeign = true
				}
				for _, node := range parallelNodes(work.Decision) {
					id := node.RunRequest.RunID
					rec, err := terminalRecord(r, id)
					if err != nil {
						return err
					}
					if rec != nil && rec.Resumed {
						continue
					}
					settled := false
					if rec == nil && work.Orphaned {
						var runningCount, leasedCount int
						if err := r.QueryRow(`SELECT COUNT(*) FROM runs WHERE run_id = ? AND state = ?`, id, run.StateRunning).Scan(&runningCount); err != nil {
							return err
						}
						if runningCount == 0 {
							if err := r.QueryRow(`SELECT COUNT(*) FROM lanes WHERE state = ? AND run_id IN (?, ?, ?)`,
								run.LaneStateLeased, id, work.Decision.RunRequest.RunID, node.RunRequest.ReadOnlyGroup).Scan(&leasedCount); err != nil {
								return err
							}
							settled = leasedCount == 0
						}
					}
					copy := *work
					copy.Decision = node
					candidates = append(candidates, candidate{&copy, rec, settled, work.Decision.RunRequest.RunID, closedStateName})
				}
			}
			if hasForeign {
				endedSessions, err = endedSessionOwners(r)
				if err != nil {
					return err
				}
				staleForeignSessions, err = staleForeignSessionOwners(r, time.Now().UTC())
				if err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		identity := ""
		if hasForeign {
			identity, err = processStoreIdentity(path)
			if err != nil {
				return err
			}
		}
		type closedEndMeta struct {
			itemID string
			laneID string
			state  string
		}
		var owners []*runFaceOwner
		var ended []string
		var releaseIDs []string
		var reclaimForeign []candidate
		ending := map[string]bool{}
		releasing := map[string]bool{}
		addReleaseID := func(rid string) {
			if rid == "" || releasing[rid] {
				return
			}
			releasing[rid] = true
			releaseIDs = append(releaseIDs, rid)
		}
		closedRuns := map[string]closedEndMeta{}
		for _, c := range candidates {
			work, id := c.work, c.work.Decision.RunRequest.RunID
			faces, err := liveRunFaces(path, id, here)
			if err != nil {
				return fmt.Errorf("locating run face %s: %w", id, err)
			}
			continuation := false
			if c.rec != nil || c.settled {
				for _, face := range faces {
					continuation = continuation || face.Resume
				}
				// A face can still be exiting after writing its terminal record, or the
				// run was already orphaned and has no running row or lane lease. Only a
				// continuation whose terminal segment is not recorded is in flight.
				if !continuation {
					continue
				}
			}
			// A continuation's run.resume event clears the dispatch owner. Its face,
			// found in this process namespace under this user with this store's
			// identity, is then the evidence that the run belongs to this domain.
			ownerless := work.Owner == nil && !continuation
			foreign := work.Owner != nil && (work.Owner.Domain != here.Domain || work.Owner.UID != here.UID)
			deadForeign := false
			if foreign && fromOtherDomain(work.Owner, here) {
				ownerGone := foreignOwnerGone(identity, *work.Owner, *here, endedSessions)
				if !ownerGone && staleForeignSessions[*work.Owner] {
					state, sErr := procguard.OpenForWriting(loopPresencePath(identity, *work.Owner))
					if sErr == nil && state != procguard.StreamWritten {
						ownerGone = true
					}
				}
				if ownerGone && !procguard.ForeignRunLive(locate, id, work.Owner.Domain, here.Domain) {
					deadForeign = true
				}
			}
			if ownerless || (foreign && !deadForeign) {
				// Another live domain's run, or one with no owner to prove otherwise, is
				// left exactly as it is; the rest are still ended.
				skipped = append(skipped, fmt.Sprintf("run %s: its loop process domain is not this one", id))
				continue
			}
			if deadForeign {
				if c.rec == nil {
					reclaimForeign = append(reclaimForeign, c)
				}
				if c.closedState != "" {
					if _, seen := closedRuns[c.control]; !seen {
						closedRuns[c.control] = closedEndMeta{
							itemID: work.Decision.ItemID,
							laneID: work.Decision.LaneID,
							state:  c.closedState,
						}
					}
				}
				if !work.Orphaned && !ending[c.control] {
					ended = append(ended, c.control)
					ending[c.control] = true
				}
				addReleaseID(id)
				addReleaseID(c.control)
				addReleaseID(work.Decision.RunRequest.ReadOnlyGroup)
				continue
			}
			if len(faces) == 0 {
				// The run face is gone but its adapter may survive in its own
				// process group. Same markers, same user, same store: end it, after
				// the interruption is recorded, like a face.
				workers, err := liveRunWorkers(path, id, here)
				if err != nil {
					return fmt.Errorf("locating workers of run %s: %w", id, err)
				}
				faces = workers
			}
			owners = append(owners, faces...)
			if c.closedState != "" && len(faces) > 0 {
				if _, seen := closedRuns[c.control]; !seen {
					closedRuns[c.control] = closedEndMeta{
						itemID: work.Decision.ItemID,
						laneID: work.Decision.LaneID,
						state:  c.closedState,
					}
				}
			}
			if !work.Orphaned && !ending[c.control] {
				ended = append(ended, c.control)
				ending[c.control] = true
			}
			addReleaseID(id)
			addReleaseID(c.control)
			addReleaseID(work.Decision.RunRequest.ReadOnlyGroup)
		}
		if len(ended) > 0 || len(reclaimForeign) > 0 {
			if err := db.WriteTx(ctx, func(tx *store.Tx) error {
				works, err := readPending(tx.Reader())
				if err != nil {
					return err
				}
				open := map[string]bool{}
				for _, work := range works {
					if !work.Done && !work.Orphaned && work.Decision.RunRequest != nil {
						open[work.Decision.RunRequest.RunID] = true
					}
				}
				at := time.Now().UTC()
				if len(reclaimForeign) > 0 {
					var hasNodeRuns, hasReadOnlyRuns int
					if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='node_runs'`).Scan(&hasNodeRuns); err != nil {
						return err
					}
					if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='read_only_runs'`).Scan(&hasReadOnlyRuns); err != nil {
						return err
					}
					for _, c := range reclaimForeign {
						req := c.work.Decision.RunRequest
						id := req.RunID
						var terminal int
						if err := tx.QueryRow(`SELECT COUNT(*) FROM runs WHERE run_id = ? AND (state != ? OR machine_state IN (?, ?, ?, ?))`,
							id, run.StateRunning, run.RunMachineSucceeded, run.RunMachineFailed, run.RunMachineInterrupted, run.RunMachineCancelled).Scan(&terminal); err != nil {
							return err
						}
						if terminal == 0 {
							var laneID, backend, seat, workflow, node string
							var startedAtMS int64
							err := tx.QueryRow(`SELECT COALESCE(lane_id,''), COALESCE(backend,''), COALESCE(seat,''), COALESCE(workflow,''), COALESCE(node,''), COALESCE(started_at,0) FROM runs WHERE run_id = ?`, id).
								Scan(&laneID, &backend, &seat, &workflow, &node, &startedAtMS)
							if err != nil && !errors.Is(err, sql.ErrNoRows) {
								return err
							}
							stamped := *req
							stampDecisionRequest(c.work.Decision, &stamped)
							if laneID == "" {
								laneID = c.work.Decision.LaneID
							}
							if backend == "" {
								backend = stamped.Backend
							}
							if seat == "" {
								seat = stamped.Seat
							}
							if workflow == "" {
								workflow = stamped.Workflow
							}
							if node == "" {
								node = stamped.Node
							}
							if laneID != "" && backend != "" {
								startedAt := at
								if startedAtMS > 0 {
									startedAt = time.UnixMilli(startedAtMS).UTC()
								}
								rec := run.Record{
									RunID:        id,
									ItemID:       c.work.Decision.ItemID,
									LaneID:       laneID,
									Backend:      backend,
									Seat:         seat,
									Workflow:     workflow,
									Node:         node,
									State:        run.StateTimedOut,
									EndCause:     run.EndLeaseReclaimed,
									StartedAt:    startedAt.Format(time.RFC3339),
									FinishedAt:   at.Format(time.RFC3339),
									ArtifactRefs: []run.ArtifactRef{},
								}
								body, mErr := json.Marshal(rec)
								if mErr != nil {
									return mErr
								}
								if _, aErr := run.Apply(ctx, tx, record.Envelope{
									RecordVersion: record.SupportedVersion,
									Kind:          run.RecordKind,
									ID:            "run-record-" + id + "-reap",
									Producer:      record.Producer{System: record.System, Utility: drainmodel.Utility, Version: drainmodel.Version},
									CreatedAt:     at,
									Subject:       &record.Subject{Kind: "run", ID: id},
									Payload:       body,
								}); aErr != nil {
									return aErr
								}
							} else {
								if uErr := run.TimeOutLeaseReclaimedRun(tx, id, at); uErr != nil {
									return uErr
								}
							}
						}
						if hasNodeRuns > 0 {
							if _, nErr := tx.Exec(`UPDATE node_runs SET outcome = 'interrupted' WHERE run_id = ? AND outcome = 'running'`, id); nErr != nil {
								return nErr
							}
						}
						if hasReadOnlyRuns > 0 {
							if sErr := run.SettleReadOnlyRun(tx, id); sErr != nil {
								return sErr
							}
						}
					}
				}
				for _, id := range ended {
					// A run examined or already marked since the scan is not
					// interrupted again.
					if !open[id] {
						continue
					}
					if err := appendEffect(tx, loopOrphanedKind, id, struct{}{}, at); err != nil {
						return err
					}
					if meta, ok := closedRuns[id]; ok {
						detail := fmt.Sprintf("ended live run %s because %s was closed", id, meta.itemID)
						if meta.laneID != "" {
							detail = fmt.Sprintf("ended live run %s on %s because %s was closed", id, meta.laneID, meta.itemID)
						}
						if err := appendEffect(tx, runEndedItemClosedKind, id, runEndedItemClosed{
							ItemID:    meta.itemID,
							RunID:     id,
							LaneID:    meta.laneID,
							ItemState: meta.state,
							Reason:    "item-closed",
							Detail:    detail,
						}, at); err != nil {
							return err
						}
					}
				}
				return nil
			}); err != nil {
				return err
			}
		}
		for _, owner := range owners {
			dead, err := ownerDead(&owner.LoopOwner, here)
			if err != nil {
				return err
			}
			if dead {
				continue
			}
			if err := syscall.Kill(owner.PID, syscall.SIGTERM); err != nil && !processGone(err) {
				return err
			}
		}
		if len(owners) > 0 {
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			deadline := time.Now().Add(2 * time.Second)
		waitOwners:
			for _, owner := range owners {
				for {
					dead, err := ownerDead(&owner.LoopOwner, here)
					if err != nil {
						return err
					}
					if dead {
						break
					}
					if time.Now().After(deadline) {
						break waitOwners
					}
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-ticker.C:
					}
				}
			}
		}
		if len(releaseIDs) > 0 {
			if err := db.WriteTx(ctx, func(tx *store.Tx) error {
				at := time.Now().UTC()
				for _, id := range releaseIDs {
					rows, err := tx.Query(`SELECT lane_id FROM lanes WHERE run_id = ? AND state = ?`, id, run.LaneStateLeased)
					if err != nil {
						return err
					}
					var laneIDs []string
					for rows.Next() {
						var laneID string
						if err := rows.Scan(&laneID); err != nil {
							rows.Close()
							return err
						}
						laneIDs = append(laneIDs, laneID)
					}
					if err := rows.Err(); err != nil {
						rows.Close()
						return err
					}
					rows.Close()
					if len(laneIDs) == 0 {
						continue
					}
					if err := run.ReleaseAllLanesForRun(tx, id, at); err != nil {
						return err
					}
					for _, laneID := range laneIDs {
						if err := appendEffect(tx, laneReleasedKind, id, laneReleased{LaneID: laneID, Cause: laneReleaseEnded}, at); err != nil {
							return err
						}
					}
				}
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return skipped, err
}

// staleForeignSessionOwners answers, for each loop owner recorded in drain_sessions,
// whether its latest session is un-ended and its heartbeat has expired past SessionGrace.
func staleForeignSessionOwners(r *store.Reader, at time.Time) (map[LoopOwner]bool, error) {
	rows, err := r.Query(`SELECT loop_owner, ended_at IS NOT NULL, COALESCE(next_pass_at, 0) FROM drain_sessions WHERE loop_owner IS NOT NULL ORDER BY started_at ASC, rowid ASC`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") || strings.Contains(err.Error(), "no such column") {
			return map[LoopOwner]bool{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	stale := map[LoopOwner]bool{}
	cutoff := at.UnixMilli()
	graceMS := SessionGrace.Milliseconds()
	for rows.Next() {
		var raw []byte
		var done bool
		var nextPassAt int64
		if err := rows.Scan(&raw, &done, &nextPassAt); err != nil {
			return nil, err
		}
		var owner LoopOwner
		if err := json.Unmarshal(raw, &owner); err != nil {
			return nil, err
		}
		stale[owner] = !done && nextPassAt > 0 && cutoff > nextPassAt+graceMS
	}
	return stale, rows.Err()
}
