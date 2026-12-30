// running is the one-screen answer to "what is running right now": the loop's live
// session and lane leases, the runs a lane is working, and the last five runs that
// finished. It joins the store's sessions, leases and runs with stop result files:
//
//   - the lane rows and their `run.allocate` events, because `run.Exec` writes no `runs`
//     row until its terminal write and `run.Apply` clears `lanes.run_id` on release, so
//     a run that is going is a lease plus an allocation and nothing else;
//   - the terminal `runs` rows, because a lease is cleared the moment a run ends;
//   - the loop's session heartbeat, with `drain.loop` result files as stop evidence
//     only when no session is live.
//
// The view writes nothing: it opens the store through store.OpenRead, so pointing it at
// the live store while a drain writes is the intended use.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr-item/docshare"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// runningFinishedLimit is how many finished runs the face shows. Five is the design's
// number: enough to see the shape of the last few outcomes, small enough to read without
// paging.
const runningFinishedLimit = 5

// runningPayload is the view.running record: the loop and lane header, the live runs, and
// the last few finished runs. Every field is named for the block it belongs to, so a
// reader can tell a live run from a finished one without reading a state word.
type runningPayload struct {
	GeneratedAt       time.Time          `json:"generated_at"`
	Snapshot          snapshot           `json:"snapshot"`
	Lanes             runningLanes       `json:"lanes"`
	Loop              runningLoop        `json:"loop"`
	Profile           *profileSummary    `json:"profile,omitempty"`
	GatePolicy        *gatePolicySummary `json:"gate_policy,omitempty"`
	Active            []runningRun       `json:"active"`
	Orphaned          []runningRun       `json:"orphaned"`
	Finished          []finishedRun      `json:"finished"`
	MedianTurnsBySeat map[string]float64 `json:"median_turns_by_seat"`
	Throughput        *runningThroughput `json:"throughput,omitempty"`
	Examining         []examiningLane    `json:"examining"`
}

// runningLanes is the header's lane arithmetic: how many lanes hold a lease, out of how
// many are configured (or known in the store when no configured limit is recorded), and
// which ones are idle. The idle list is what makes "0 live runs" an answer rather than a
// blank.
type runningLanes struct {
	Leased       int             `json:"leased"`
	Total        int             `json:"total"`
	Configured   *int            `json:"configured,omitempty"`
	Idle         []string        `json:"idle"`
	Ordinary     runningLanePool `json:"ordinary"`
	Express      runningLanePool `json:"express"`
	Triage       runningLanePool `json:"triage"`
	Examinations int             `json:"examinations"`
	// Examining counts lanes held by an examining gate (lanes.retention_state
	// "examining"): the worker has exited and the lane is held while tillr-gate
	// examines the candidate. Occupied is Leased + Examining, what holds a lane.
	Examining int `json:"examining"`
	Occupied  int `json:"occupied"`
}

// laneRetentionExamining is lanes.retention_state for a lane whose candidate run is
// being examined by tillr-gate after its worker exited.
const laneRetentionExamining = "examining"

// examiningLane is one lane occupied by an examining gate. It is not a live worker run,
// so it stays apart from Active. Step is the open pipeline step when one is recorded.
type examiningLane struct {
	LaneID      string `json:"lane_id"`
	RunID       string `json:"run_id"`
	ItemID      string `json:"item_id"`
	ShortID     string `json:"short_id"`
	Title       string `json:"title"`
	Express     bool   `json:"express"`
	Place       int    `json:"place,omitempty"`
	Seat        string `json:"seat,omitempty"`
	Workflow    string `json:"workflow,omitempty"`
	Node        string `json:"node,omitempty"`
	Step        string `json:"step,omitempty"`
	StartedAtMS int64  `json:"started_at_ms,omitempty"`
	ElapsedMS   *int64 `json:"elapsed_ms"`
}

type runningLanePool struct {
	Leased int `json:"leased"`
	Total  int `json:"total"`
}

// runningLoop prefers the recorded live session over historical stop evidence.
// Stale describes a stop file followed by newer events, only when no session is live.
type runningLoop struct {
	Session                *loopSession  `json:"session"`
	Active                 bool          `json:"active"`
	SessionState           string        `json:"session_state"`
	SessionNote            string        `json:"session_note"`
	StopReason             string        `json:"stop_reason"`
	StopNote               string        `json:"stop_note"`
	RecordPath             string        `json:"record_path,omitempty"`
	RecordedAt             *time.Time    `json:"recorded_at,omitempty"`
	Stale                  bool          `json:"stale"`
	StaleSeq               int64         `json:"stale_seq,omitempty"`
	StaleNote              string        `json:"stale_note,omitempty"`
	RepeatedStop           *repeatedStop `json:"repeated_stop,omitempty"`
	RepeatedStopHistorical bool          `json:"repeated_stop_historical,omitempty"`
	RestartPending         bool          `json:"restart_pending,omitempty"`
	RestartPendingID       string        `json:"restart_pending_id,omitempty"`
}

// runningRun is one live run: the lane's lease, the run, the item it is for, and the two
// clocks (elapsed from the run's start, and the lease's own expiry). ElapsedMS and
// LeaseLeftMS are pointers because absent clocks differ from zero elapsed or expiry.
// LeaseNoExpiry distinguishes a leased lane with no expiration from a missing lease.
type runningRun struct {
	LaneID        string `json:"lane_id"`
	RunID         string `json:"run_id"`
	ItemID        string `json:"item_id"`
	ShortID       string `json:"short_id"`
	Express       bool   `json:"express"`
	Place         int    `json:"place,omitempty"`
	Title         string `json:"title"`
	Seat          string `json:"seat,omitempty"`
	Workflow      string `json:"workflow,omitempty"`
	Node          string `json:"node,omitempty"`
	StartedAtMS   int64  `json:"started_at_ms"`
	ElapsedMS     *int64 `json:"elapsed_ms"`
	LeasedUntilMS *int64 `json:"leased_until_ms"`
	LeaseLeftMS   *int64 `json:"lease_left_ms"`
	LeaseNoExpiry bool   `json:"lease_no_expiry"`
	LogPath       string `json:"log_path"`
	WorkerPID     *int   `json:"worker_pid"`
	WorkerLive    bool   `json:"worker_live"`
	// WorkerUnspawned is true for an active run with no recorded or visible worker process:
	// no runner PID has been recorded yet, so it has not spawned and is not dead.
	WorkerUnspawned bool   `json:"worker_unspawned,omitempty"`
	Step            string `json:"step,omitempty"`
	// Spend is what the run's own stream reports so far: its finished turns, tokens and
	// cost (liveSpend). The store holds a run's spend only once it has ended.
	Spend        liveSpend         `json:"spend"`
	LoopRecovery *loopRecoveryView `json:"loop_recovery,omitempty"`
}

// finishedRun is one terminal run with the outcome a person acts on: landed at a sha, a
// gate failure, an exit, or a wall. LandedSHA is filled only when the outcome is a
// landing, so a client never has to parse the outcome string to find the commit.
type finishedRun struct {
	RunID                string   `json:"run_id"`
	ItemID               string   `json:"item_id"`
	LaneID               string   `json:"lane_id"`
	Title                string   `json:"title"`
	Seat                 string   `json:"seat,omitempty"`
	Workflow             string   `json:"workflow,omitempty"`
	Node                 string   `json:"node,omitempty"`
	State                string   `json:"state"`
	ExitCode             *int     `json:"exit_code"`
	Outcome              string   `json:"outcome"`
	LandedSHA            string   `json:"landed_sha,omitempty"`
	StartedAtMS          int64    `json:"started_at_ms"`
	FinishedAtMS         int64    `json:"finished_at_ms"`
	DurationMS           int64    `json:"duration_ms"`
	CostUSD              *float64 `json:"cost_usd"`
	UsageTokens          *int64   `json:"usage_tokens"`
	ContextBytesInjected int      `json:"context_bytes_injected"`
	ContextDeltaCommits  int      `json:"context_delta_commits"`
	ContextDeltaBytes    int      `json:"context_delta_bytes"`
	ContextCacheHits     int      `json:"context_cache_hits"`
	ContextCacheMisses   int      `json:"context_cache_misses"`
	ContextCacheSkips    int      `json:"context_cache_skips"`
	// EndCause is the runner's recorded end cause, empty when the store has none.
	// RepeatingCall is the call pi ended a `repeating-call` session for.
	// LoopRecovery summarizes any in-run loop recoveries pi performed during the session.
	EndCause      string             `json:"end_cause,omitempty"`
	RepeatingCall *repeatingCallView `json:"repeating_call,omitempty"`
	LoopRecovery  *loopRecoveryView  `json:"loop_recovery,omitempty"`
}

// repeatingCallView is the identical call a `repeating-call` run kept making, as the
// runner recorded it from pi's `loop_detected` event.
type repeatingCallView struct {
	Tool   string `json:"tool"`
	Args   string `json:"args"`
	Streak int    `json:"streak"`
	Shape  string `json:"shape,omitempty"`
}

// gateVerdict is the gate's own answer for one run, joined to the landing attempt by the
// verdict id: the attempt names the verdict it evaluated, and the verdict event names the
// run it judged. That pair is what makes "landed" a fact about this run rather than about
// its item.
type gateVerdict struct {
	RunID     string
	VerdictID string
	Result    string
}

// runningFace is the view.running face.
func runningFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("running")
	storePath := fs.String("store", "", "the store to read (required)")
	root := fs.String("root", ".", "the directory a relative design_doc resolves against")
	loopDir := fs.String("loop-dir", "", "the loop's record directory (default: <store dir>/loop)")
	laneRoot := fs.String("lane-root", "", "where the lane directories live (default: <store dir>/items, or <store dir>/lanes if it exists)")
	watch := fs.Bool("watch", false, "keep rendering updates (table in a terminal, event-driven NDJSON with --json)")
	asJSON := fs.Bool("json", false, "emit the record envelope instead of the table")
	nowFlag := fs.String("now", "", "the clock elapsed and lease-left are measured against, RFC 3339 (default: now)")
	if code := parseStoreFlags(fs, args); code != record.ExitOK {
		return record.Envelope{}, code
	}
	rootExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "root" {
			rootExplicit = true
		}
	})
	if *storePath == "" {
		return record.Envelope{}, usagef("running needs --store <path>")
	}
	now := time.Now().UTC()
	if *nowFlag != "" {
		parsed, err := time.Parse(time.RFC3339, *nowFlag)
		if err != nil {
			return record.Envelope{}, usagef("--now %q is not an RFC 3339 timestamp: %v", *nowFlag, err)
		}
		now = parsed.UTC()
	}
	if *loopDir == "" {
		*loopDir = defaultLoopDir(*storePath, "")
		if *root != "" && filepath.Base(filepath.Dir(*storePath)) != ".tillr" {
			if _, err := os.Stat(*loopDir); errors.Is(err, os.ErrNotExist) {
				if rootLoop := settings.EffectiveLoopDir(*root); rootLoop != "" {
					if _, err := os.Stat(rootLoop); err == nil {
						*loopDir = rootLoop
					}
				}
			}
		}
	}
	if *laneRoot == "" {
		*laneRoot = defaultLaneRoot(filepath.Dir(*storePath))
	}

	render := func(at time.Time) (record.Envelope, int) {
		payload, err := readRunning(context.Background(), *storePath, *loopDir, *laneRoot, at)
		if err != nil {
			var mismatch schemaMismatch
			if errors.As(err, &mismatch) {
				fmt.Fprintf(os.Stderr, "tillr-view: %v\n", err)
				return envelope("view.running", refusal{
					GeneratedAt: at,
					Snapshot:    snapshot{SchemaVersion: mismatch.version, Source: sourceStore},
				}), record.ExitIncompatible
			}
			return record.Envelope{}, exitFor(err)
		}
		if rootExplicit {
			payload.GatePolicy = readGatePolicySummary(*root, *loopDir)
		}
		return envelope("view.running", payload), record.ExitOK
	}

	if *watch {
		if *asJSON {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			var clock func() time.Time
			if *nowFlag != "" {
				clock = func() time.Time { return now }
			}
			return record.Envelope{}, watchRunningJSON(ctx, runningWatchOptions{
				storePath:       *storePath,
				loopDir:         *loopDir,
				laneRoot:        *laneRoot,
				out:             os.Stdout,
				probeInterval:   runningWatchProbeInterval,
				activeHeartbeat: runningWatchActiveHeartbeat,
				now:             clock,
			})
		}
		return record.Envelope{}, watchRunning(time.Second, func() int {
			at := time.Now().UTC()
			if *nowFlag != "" {
				at = now
			}
			env, code := render(at)
			if code != record.ExitOK {
				return code
			}
			var payload runningPayload
			if err := json.Unmarshal(env.Payload, &payload); err != nil {
				fmt.Fprintf(os.Stderr, "tillr-view: reading the running payload: %v\n", err)
				return record.ExitInternal
			}
			renderRunning(os.Stdout, payload)
			return record.ExitOK
		})
	}

	env, code := render(now)
	if code != record.ExitOK || *asJSON {
		return env, code
	}
	var payload runningPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return record.Envelope{}, usagef("reading the running payload: %v", err)
	}
	renderRunning(os.Stdout, payload)
	return record.Envelope{}, record.ExitOK
}

// readRunningExpressLimit resolves the saved express target independently of the live
// express lease count. Both running and statusline use it so an idle configured pool still
// retains its target capacity in the footer.
func readRunningExpressLimit(r *store.Reader, session *loopSession) (*int, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil {
		return nil, err
	}
	if exists {
		var raw string
		err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key='express_lanes'`).Scan(&raw)
		if err == nil {
			if n, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && n >= 0 {
				return &n, nil
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if session != nil {
		express := 0
		for _, laneID := range session.Lanes {
			if strings.HasPrefix(laneID, "express-") {
				express++
			}
		}
		if express > 0 {
			return &express, nil
		}
	}
	return nil, nil
}

// readRunning reads the store and the loop's records into one payload. The store read is
// one transaction, so the lanes, the runs and the allocations describe the same moment.
func readRunning(ctx context.Context, storePath, loopDir, laneRoot string, now time.Time) (runningPayload, error) {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return runningPayload{}, err
	}
	defer s.Close()
	return readRunningFromStore(ctx, s, storePath, loopDir, laneRoot, now)
}

// readRunningFromStore reads the running payload using an already-open read-only store handle.
func readRunningFromStore(ctx context.Context, s *store.Store, storePath, loopDir, laneRoot string, now time.Time) (runningPayload, error) {
	obs := &observations{loopDir: loopDir}
	stop := obs.newestLoopResult()
	repeated := obs.repeatedLoopStop()

	var out runningPayload
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		version, err := r.SchemaVersion()
		if err != nil {
			return err
		}
		if !schemaSupported(version) {
			return schemaMismatch{version: version}
		}
		head, err := r.EventHeadSeq()
		if err != nil {
			return err
		}
		session, active, sessionState, note, err := readLoopSessionState(r, now)
		if err != nil {
			return err
		}
		domain, verdicts, err := readRunningDomain(r, loopDir, now)
		if err != nil {
			return err
		}
		// The stop record is stale when the newest event is newer than the file. The
		// first event after the file is the newer run's first record, and naming that
		// seq is what lets an operator go and read it. Skip completely when a live
		// session is active because out.Loop is reset below.
		staleSeq := int64(0)
		if !active && !stop.Env.CreatedAt.IsZero() {
			staleSeq = findStaleEventSeq(r, stop.Env.CreatedAt.UnixMilli())
		}
		out = buildRunningPayload(now, snapshot{
			SchemaVersion: version,
			EventHeadSeq:  head,
			Source:        sourceStore,
		}, domain, verdicts, stop, staleSeq, laneRoot)
		if active {
			out.Loop = runningLoop{}
		}
		out.Loop.Session = session
		out.Loop.Active = active
		out.Loop.SessionState = sessionState
		out.Loop.SessionNote = note
		out.Loop.RepeatedStop = repeatedStopIfUnrecovered(repeated, active, session, now)
		if repeated != nil && active && session != nil && session.StartedAtMS >= repeated.LastAtMS {
			out.Loop.RepeatedStop = repeated
			out.Loop.RepeatedStopHistorical = true
		}
		if !active && !out.Loop.Stale && out.Loop.StopReason == "fault" && (out.Loop.SessionState == sessionStateStopped || out.Loop.SessionState == sessionStateNone) {
			out.Loop.SessionState = sessionStateFault
		}
		// A live owner whose heartbeat stalled is a session fault, not the older stop
		// record: when an un-ended session is newer than that record, name the session.
		if !active && session != nil && session.EndedAtMS == nil && out.Loop.SessionState == sessionStateFault &&
			!stop.Env.CreatedAt.IsZero() && stop.Env.CreatedAt.UnixMilli() < max(session.StartedAtMS, session.RefreshedAtMS) {
			out.Loop.StopReason, out.Loop.StopNote, out.Loop.RecordedAt = "", "", nil
		}
		if rs, rsErr := restart.ReadState(r, restart.RoleDrain); rsErr == nil && len(rs.Pending) > 0 {
			out.Loop.RestartPending = true
			out.Loop.RestartPendingID = rs.Pending[len(rs.Pending)-1].ID
		}
		if err := reconcileRunningOrphans(&out, domain, storePath); err != nil {
			return err
		}
		configuredLanes, err := readRunningAgentLimit(r, session)
		if err != nil {
			return err
		}
		out.Lanes.Configured = configuredLanes
		if configuredLanes != nil {
			out.Lanes.Ordinary.Total = *configuredLanes
		}
		expressLanes, err := readRunningExpressLimit(r, session)
		if err != nil {
			return err
		}
		if expressLanes != nil {
			out.Lanes.Express.Total = *expressLanes
		}
		if err := readFinishedEndings(r, domain, out.Finished); err != nil {
			return err
		}
		throughput, err := readRunningThroughput(r, domain, verdicts, now)
		if err != nil {
			return err
		}
		out.Throughput = throughput
		medianTurns, err := readRecentMedianTurnsBySeat(r, now.Add(-runningThroughputWindow).UnixMilli())
		if err != nil {
			return err
		}
		out.MedianTurnsBySeat = medianTurns
		return nil
	})
	if err != nil {
		return runningPayload{}, err
	}
	if prof, _, err := readProfileStateFromLoopDir(loopDir); err == nil && prof != nil {
		out.Profile = prof
	}
	if policyRoot := derivePolicyRootFromStore(storePath); policyRoot != "" {
		out.GatePolicy = readGatePolicySummary(policyRoot, loopDir)
	}
	// The live runs' spend, in-run loop recoveries, and open pipeline step are in their logs/files, read after the store's transaction.
	var procPIDs map[string]int
	for i := range out.Active {
		row := &out.Active[i]
		row.Spend, row.LoopRecovery = readLiveRunStream(row.LogPath)
		row.Step = openPipelineStep(loopDir, row.RunID)
		// A run whose runs row has no runner_pid yet may already have its worker in /proc.
		if noWorkerPID(row.WorkerPID) {
			if procPIDs == nil {
				procPIDs, _ = liveRunProcessesOf(storePath)
			}
			if pid := procPIDs[row.RunID]; pid > 0 {
				row.WorkerPID = &pid
				row.WorkerLive = true
			}
		}
		row.WorkerUnspawned = noWorkerPID(row.WorkerPID)
	}
	for i := range out.Orphaned {
		out.Orphaned[i].Step = openPipelineStep(loopDir, out.Orphaned[i].RunID)
	}
	return out, nil
}

// readFinishedEndings fills each finished row's end cause, any recorded in-run loop
// recovery from its `run.finish` event, and for a `repeating-call` run the call it
// repeated, which replaces a bare "exited 0" outcome: such a run exits like any ended
// run, and its cause is what an operator needs to see. An older store without the column
// answers no cause.
func readFinishedEndings(r *store.Reader, domain *storeDomain, finished []finishedRun) error {
	seqs := map[string]int64{}
	if domain != nil {
		for _, run := range domain.runs {
			seqs[run.RunID] = run.EventSeq
		}
	}
	for i := range finished {
		var cause sql.NullString
		err := r.QueryRow(`SELECT end_cause FROM runs WHERE run_id = ?`, finished[i].RunID).Scan(&cause)
		if err != nil && !isMissingColumn(err) && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			finished[i].EndCause = cause.String
		}
		seq := seqs[finished[i].RunID]
		var payload string
		if seq > 0 {
			err = r.QueryRow(`SELECT payload FROM events WHERE seq = ? AND kind = 'run.finish'`, seq).Scan(&payload)
			if err != nil && !errors.Is(err, sql.ErrNoRows) && !isMissingTable(err) {
				return err
			}
		}
		if payload == "" {
			err = r.QueryRow(`SELECT payload FROM events WHERE object_type = 'run' AND object_id = ? AND kind = 'run.finish' ORDER BY seq DESC LIMIT 1`, finished[i].RunID).Scan(&payload)
			if err != nil && !errors.Is(err, sql.ErrNoRows) && !isMissingTable(err) {
				return err
			}
		}
		var body struct {
			RepeatingCall        *repeatingCallView `json:"repeating_call"`
			LoopRecovery         *loopRecoveryView  `json:"loop_recovery"`
			ContextBytesInjected int                `json:"context_bytes_injected"`
			ContextDeltaCommits  int                `json:"context_delta_commits"`
			ContextDeltaBytes    int                `json:"context_delta_bytes"`
			ContextCacheHits     int                `json:"context_cache_hits"`
			ContextCacheMisses   int                `json:"context_cache_misses"`
			ContextCacheSkips    int                `json:"context_cache_skips"`
		}
		if payload != "" && json.Unmarshal([]byte(payload), &body) == nil {
			finished[i].LoopRecovery = body.LoopRecovery
			finished[i].ContextBytesInjected = body.ContextBytesInjected
			finished[i].ContextDeltaCommits = body.ContextDeltaCommits
			finished[i].ContextDeltaBytes = body.ContextDeltaBytes
			finished[i].ContextCacheHits = body.ContextCacheHits
			finished[i].ContextCacheMisses = body.ContextCacheMisses
			finished[i].ContextCacheSkips = body.ContextCacheSkips
			if cause.String == repeatingCallCause {
				finished[i].RepeatingCall = body.RepeatingCall
			}
		}
		if cause.String == repeatingCallCause {
			if strings.HasPrefix(finished[i].Outcome, "exited") || finished[i].Outcome == finished[i].State {
				finished[i].Outcome = repeatingOutcome(finished[i].RepeatingCall)
			}
		}
	}
	return nil
}

// repeatingCallCause is tillr-run's end cause for a session pi ended because the model
// kept repeating one identical tool call.
const repeatingCallCause = "repeating-call"

func repeatingOutcome(call *repeatingCallView) string {
	if call == nil {
		return repeatingCallCause
	}
	name := call.Tool
	if name == "" {
		name = call.Shape
	}
	if name == "" {
		return repeatingCallCause
	}
	return fmt.Sprintf("%s: %s ×%d", repeatingCallCause, name, call.Streak)
}

func runningPoolForLane(lanes *runningLanes, laneID string) *runningLanePool {
	switch {
	case strings.HasPrefix(laneID, "triage-"):
		return &lanes.Triage
	case strings.HasPrefix(laneID, "express-"):
		return &lanes.Express
	default:
		return &lanes.Ordinary
	}
}

func runningPoolForRun(lanes *runningLanes, run runningRun) *runningLanePool {
	if strings.HasPrefix(run.LaneID, "triage-") {
		return &lanes.Triage
	}
	if strings.HasPrefix(run.LaneID, "express-") || run.Express {
		return &lanes.Express
	}
	return &lanes.Ordinary
}

// buildRunningPayload projects the store's rows and the loop's record into the view's
// three blocks. It is a pure function of its arguments so the projection can be tested
// without a database.
func buildRunningPayload(now time.Time, snap snapshot, domain *storeDomain, verdicts map[string]gateVerdict, stop loopResult, staleSeq int64, laneRoot string) runningPayload {
	out := runningPayload{
		GeneratedAt: now,
		Snapshot:    snap,
		Active:      []runningRun{},
		Orphaned:    []runningRun{},
		Finished:    []finishedRun{},
		Lanes:       runningLanes{Idle: []string{}},
	}
	if domain == nil {
		out.Loop.SessionState = sessionStateNone
		return out
	}
	places := itemPlaces(domain.items)
	items := map[string]storeItem{}
	for _, it := range domain.items {
		items[it.ItemID] = it
	}
	runsByID := map[string]storeRun{}
	for _, run := range domain.runs {
		runsByID[run.RunID] = run
	}
	leasedLaneIDs := map[string]bool{}
	countedLaneIDs := map[string]bool{}
	for _, lane := range domain.lanes {
		out.Lanes.Total++
		pool := runningPoolForLane(&out.Lanes, lane.LaneID)
		pool.Total++
		if lane.RetentionState == laneRetentionExamining {
			// Counted as examining by reconcileRunningOrphans, not as leased or idle.
			continue
		}
		if lane.State == laneStateLeased {
			out.Lanes.Leased++
			leasedLaneIDs[lane.LaneID] = true
			// An ordinary lease without expiry is an examination until an active
			// worker is independently observed on that lane.
			if pool != &out.Lanes.Ordinary || lane.LeasedUntilMS != nil {
				pool.Leased++
				countedLaneIDs[lane.LaneID] = true
			}
			continue
		}
		out.Lanes.Idle = append(out.Lanes.Idle, lane.LaneID)
	}

	// liveRuns answers the leases no row describes yet, and marks in place a row whose run
	// a lease is continuing (a resumed run keeps its earlier row): both are live.
	live := liveRuns(domain.lanes, domain.runs, domain.allocations)
	for _, run := range domain.runs {
		if isLiveRunState(run.State) {
			live = append(live, run)
		}
	}
	seenActive := map[string]bool{}
	for _, live := range live {
		if seenActive[live.RunID] {
			continue
		}
		seenActive[live.RunID] = true
		item := items[live.ItemID]
		row := runningRun{
			LaneID:      live.LaneID,
			RunID:       live.RunID,
			ItemID:      live.ItemID,
			Express:     isExpressRun(item, live.LaneID, live.ItemID),
			Place:       places[item.ItemID],
			Title:       item.Title,
			Seat:        live.Seat,
			Workflow:    live.Workflow,
			Node:        live.Node,
			StartedAtMS: live.StartedAtMS,
			LogPath:     resolveRunningLogPath(laneRoot, domain.loopDir, live.LaneID, live.RunID),
			WorkerPID:   live.RunnerPID,
			WorkerLive:  workerProcessLive(live.RunnerPID, live.RunnerStart),
		}
		if live.StartedAtMS > 0 {
			elapsed := now.UnixMilli() - live.StartedAtMS
			if elapsed < 0 {
				elapsed = 0
			}
			row.ElapsedMS = &elapsed
		}
		for _, lane := range domain.lanes {
			if lane.LaneID != live.LaneID || lane.State != laneStateLeased || lane.RunID != live.RunID {
				continue
			}
			row.LeaseNoExpiry = lane.LeasedUntilMS == nil
			row.LeasedUntilMS = lane.LeasedUntilMS
			if lane.LeasedUntilMS != nil {
				left := *lane.LeasedUntilMS - now.UnixMilli()
				row.LeaseLeftMS = &left
			}
		}
		out.Active = append(out.Active, row)
	}
	for _, run := range out.Active {
		if run.LaneID == "" || countedLaneIDs[run.LaneID] {
			continue
		}
		countedLaneIDs[run.LaneID] = true
		runningPoolForRun(&out.Lanes, run).Leased++
		if !leasedLaneIDs[run.LaneID] {
			leasedLaneIDs[run.LaneID] = true
			out.Lanes.Leased++
		}
	}
	for _, lane := range domain.lanes {
		if lane.State != laneStateLeased || lane.LeasedUntilMS != nil || lane.RetentionState == laneRetentionExamining {
			continue
		}
		if strings.HasPrefix(lane.LaneID, "express-") || strings.HasPrefix(lane.LaneID, "triage-") || seenActive[lane.RunID] {
			continue
		}
		out.Lanes.Examinations++
	}

	// Preserve dead leased runs that readLanesWith already cleared from lane.RunID as
	// explicit orphaned entries with null ticking clocks (TILLR-56).
	seenOrphaned := map[string]bool{}
	for _, lane := range domain.lanes {
		if lane.DeadRunID == "" || seenActive[lane.DeadRunID] || seenOrphaned[lane.DeadRunID] {
			continue
		}
		seenOrphaned[lane.DeadRunID] = true
		row := orphanedRunForLane(lane, domain.allocations, runsByID, items, places, laneRoot)
		if terminalItemStates[items[row.ItemID].State] {
			continue
		}
		out.Orphaned = append(out.Orphaned, row)
	}

	candidates := map[string]storeCandidate{}
	for _, c := range domain.candidates {
		candidates[c.CandidateID] = c
	}
	landed := map[string]storeAttempt{}
	for _, attempts := range domain.attempts {
		for _, a := range attempts {
			if a.Result == "landed" {
				landed[a.VerdictID] = a
			}
		}
	}

	finished := make([]storeRun, 0, len(domain.runs))
	for _, run := range domain.runs {
		if isLiveRunState(run.State) || run.FinishedAtMS == 0 {
			continue
		}
		finished = append(finished, run)
	}
	sort.SliceStable(finished, func(i, j int) bool {
		if finished[i].FinishedAtMS != finished[j].FinishedAtMS {
			return finished[i].FinishedAtMS > finished[j].FinishedAtMS
		}
		return finished[i].RunID > finished[j].RunID
	})
	for _, run := range finished {
		if len(out.Finished) >= runningFinishedLimit {
			break
		}
		item := items[run.ItemID]
		outcome, sha := runOutcome(run, verdicts, landed, candidates)
		duration := run.FinishedAtMS - run.StartedAtMS
		if duration < 0 {
			duration = 0
		}
		out.Finished = append(out.Finished, finishedRun{
			RunID:        run.RunID,
			ItemID:       run.ItemID,
			LaneID:       run.LaneID,
			Title:        item.Title,
			Seat:         run.Seat,
			Workflow:     run.Workflow,
			Node:         run.Node,
			State:        run.State,
			ExitCode:     run.ExitCode,
			Outcome:      outcome,
			LandedSHA:    sha,
			StartedAtMS:  run.StartedAtMS,
			FinishedAtMS: run.FinishedAtMS,
			DurationMS:   duration,
			CostUSD:      run.CostUSD,
			UsageTokens:  run.UsageTokens,
			EndCause:     run.EndCause,
		})
	}

	out.Loop = runningLoop{
		SessionState: sessionStateNone,
		StopReason:   stop.Stop,
		StopNote:     stop.Note,
		RecordPath:   stop.Path,
	}
	if !stop.Env.CreatedAt.IsZero() {
		at := stop.Env.CreatedAt
		out.Loop.RecordedAt = &at
	}
	if staleSeq > 0 {
		out.Loop.Stale = true
		out.Loop.StaleSeq = staleSeq
		out.Loop.StaleNote = fmt.Sprintf("stale stop record — newer run exists at seq %d", staleSeq)
	}
	if !out.Loop.Stale && stop.Stop == "fault" {
		out.Loop.SessionState = sessionStateFault
	}
	assignShortIDs(out.Active, out.Orphaned)
	return out
}

// runOutcome answers what a person needs to know about a finished run: whether the tree
// it produced landed and where, whether the gate judged it and said no, or how it ended.
// The gate event is keyed by run and the landing attempt by verdict, so the join is the
// verdict id and never the item: a run whose item landed later does not borrow that
// landing.
func isTimedOutEndCause(cause string) bool {
	return cause == "time-limit" || cause == "stream-silence" || cause == "lease-reclaimed"
}

func runOutcome(run storeRun, verdicts map[string]gateVerdict, landed map[string]storeAttempt, candidates map[string]storeCandidate) (string, string) {
	switch {
	case run.State == "timed-out" || (run.State == "interrupted" && isTimedOutEndCause(run.EndCause)):
		return "timed-out", ""
	case run.State == "failed-to-start" || (run.State == "failed" && run.EndCause == "failed-to-start"):
		return "failed-to-start", ""
	}
	if verdict, ok := verdicts[run.RunID]; ok {
		switch verdict.Result {
		case "fail":
			return "gate-failed", ""
		case "pass":
			if attempt, ok := landed[verdict.VerdictID]; ok {
				sha := attempt.TrunkAfter
				if sha == "" {
					sha = candidates[attempt.CandidateID].HeadSHA
				}
				if sha == "" {
					return "landed", ""
				}
				return "landed " + sha, sha
			}
		}
	}
	if run.ExitCode != nil {
		return fmt.Sprintf("exited %d", *run.ExitCode), ""
	}
	if run.State != "" {
		return run.State, ""
	}
	return "exited", ""
}

// readGateVerdicts answers the gate's own answer per run from the event log. A store with
// no events table answers none rather than failing: the gate's judgment is the join's
// evidence, and its absence is an outcome the view names.
func readGateVerdicts(r *store.Reader) (map[string]gateVerdict, error) {
	rows, err := r.Query(`SELECT COALESCE(object_id, ''), payload FROM events WHERE kind IN (?, ?) AND object_type = 'run' ORDER BY seq`, "gate.verdict", "drain.gate-verdict")
	if err != nil {
		if isMissingTable(err) {
			return map[string]gateVerdict{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := map[string]gateVerdict{}
	for rows.Next() {
		var runID, payload string
		if err := rows.Scan(&runID, &payload); err != nil {
			return nil, err
		}
		var body struct {
			RunID     string `json:"run_id"`
			VerdictID string `json:"verdict_id"`
			Result    string `json:"result"`
		}
		if err := json.Unmarshal([]byte(payload), &body); err != nil {
			continue
		}
		if runID == "" {
			runID = body.RunID
		}
		if runID == "" {
			continue
		}
		out[runID] = gateVerdict{RunID: runID, VerdictID: body.VerdictID, Result: body.Result}
	}
	return out, rows.Err()
}

// renderRunning writes the three blocks. The header is one line because it is the line an
// operator reads first; the stale sentence is beside it because a stop record that is no
// longer the newest record is the failure this view exists to make visible.
func renderRunning(w io.Writer, p runningPayload) {
	if p.Lanes.Express.Leased > 0 || p.Lanes.Express.Total > 0 || p.Lanes.Triage.Leased > 0 || p.Lanes.Triage.Total > 0 || p.Lanes.Examinations > 0 {
		if p.Lanes.Express.Leased == 0 && p.Lanes.Triage.Leased == 0 && p.Lanes.Examinations == 0 {
			fmt.Fprintf(w, "lanes leased: %d/%d · capacity: %s · %s\n", p.Lanes.Ordinary.Leased, p.Lanes.Ordinary.Total, runningCapacityLine(p.Lanes), loopLine(p))
		} else {
			fmt.Fprintf(w, "capacity: %s · %s\n", runningCapacityLine(p.Lanes), loopLine(p))
		}
	} else {
		laneTotal := p.Lanes.Ordinary.Total
		if laneTotal == 0 {
			laneTotal = p.Lanes.Total
		}
		leased := p.Lanes.Ordinary.Leased
		if leased == 0 && p.Lanes.Leased > 0 && p.Lanes.Express.Leased == 0 && p.Lanes.Triage.Leased == 0 {
			leased = p.Lanes.Leased
		}
		fmt.Fprintf(w, "lanes leased: %d/%d · %s\n", leased, laneTotal, loopLine(p))
	}
	if p.Lanes.Examining > 0 {
		fmt.Fprintf(w, "lanes occupied: %d/%d (%d leased, %d examining)\n", p.Lanes.Occupied, p.Lanes.Total, p.Lanes.Leased, p.Lanes.Examining)
	}
	if line := profileLine(p.Profile); line != "" {
		fmt.Fprintf(w, "%s\n", line)
	}
	if line := gatePolicyLine(p.GatePolicy); line != "" {
		fmt.Fprintf(w, "%s\n", line)
	}
	if p.Loop.Stale {
		fmt.Fprintf(w, "%s\n", p.Loop.StaleNote)
	}
	if p.Loop.RepeatedStop != nil {
		fmt.Fprintf(w, "%s\n", repeatedStopLine(p.Loop.Active, p.Loop.RepeatedStopHistorical, p.Loop.RepeatedStop))
	}
	fmt.Fprintln(w)

	if len(p.Active) == 0 {
		fmt.Fprintf(w, "0 live runs; %s\n", idleLine(p.Lanes.Idle))
	} else {
		fmt.Fprintf(w, "LIVE RUNS (%d)\n", len(p.Active))
		tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "LANE\tITEM\t#\tTITLE\tSEAT\tWORKER\tSTEP\tELAPSED\tTURNS\tSPENT\tRECOVERIES\tLEASE LEFT\tLOG")
		for _, run := range p.Active {
			lease := leaseLeftText(run.LeaseLeftMS)
			if run.LeaseNoExpiry {
				lease = "lease has no expiry"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
				orDash(run.LaneID), orDash(run.ItemID), placeText(run.Place), orDash(run.Title), orDash(run.Seat),
				workerText(run.WorkerPID, run.WorkerLive, run.WorkerUnspawned), stepText(run.Step),
				elapsedText(run.ElapsedMS), turnsText(run.Spend.Turns), costText(run.Spend.CostUSD), loopRecoveryText(run.LoopRecovery), lease, orDash(run.LogPath))
		}
		tw.Flush()
	}
	if len(p.Orphaned) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintf(w, "ORPHANED (%d)\n", len(p.Orphaned))
		tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "LANE\tITEM\t#\tTITLE\tSEAT\tWORKER\tSTEP\tLOG")
		for _, run := range p.Orphaned {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
				orDash(run.LaneID), orDash(run.ItemID), placeText(run.Place), orDash(run.Title), orDash(run.Seat),
				workerText(run.WorkerPID, run.WorkerLive, false), stepText(run.Step), orDash(run.LogPath))
		}
		tw.Flush()
	}
	fmt.Fprintln(w)

	fmt.Fprintf(w, "FINISHED (last %d)\n", runningFinishedLimit)
	if len(p.Finished) == 0 {
		fmt.Fprintln(w, "no finished runs in the store")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "RUN\tITEM\tSEAT\tOUTCOME\tRECOVERIES\tDURATION\tCOST")
	for _, run := range p.Finished {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			orDash(run.RunID), orDash(run.ItemID), orDash(run.Seat), run.Outcome, loopRecoveryText(run.LoopRecovery),
			spanText(run.DurationMS), costText(run.CostUSD))
	}
	tw.Flush()
}

func runningCapacityLine(lanes runningLanes) string {
	ordinaryLeased := lanes.Ordinary.Leased
	ordinaryTotal := lanes.Ordinary.Total
	if ordinaryLeased == 0 && ordinaryTotal == 0 && lanes.Express.Total == 0 && lanes.Triage.Total == 0 {
		ordinaryLeased = lanes.Leased
		ordinaryTotal = lanes.Total
	}
	parts := []string{fmt.Sprintf("ordinary %d/%d", ordinaryLeased, ordinaryTotal)}
	if lanes.Express.Total > 0 {
		parts = append(parts, fmt.Sprintf("express %d/%d", lanes.Express.Leased, lanes.Express.Total))
	} else if lanes.Express.Leased > 0 {
		parts = append(parts, fmt.Sprintf("express %d active", lanes.Express.Leased))
	}
	if lanes.Triage.Total > 0 {
		parts = append(parts, fmt.Sprintf("triage %d/%d", lanes.Triage.Leased, lanes.Triage.Total))
	} else if lanes.Triage.Leased > 0 {
		parts = append(parts, fmt.Sprintf("triage %d active", lanes.Triage.Leased))
	}
	parts = append(parts, fmt.Sprintf("examinations %d", lanes.Examinations))
	return strings.Join(parts, " · ")
}

func profileLine(prof *profileSummary) string {
	if prof == nil {
		return ""
	}
	var parts []string
	if active := prof.activeName(); active != "" {
		parts = append(parts, active)
	}
	if len(prof.Profiles) > 0 {
		parts = append(parts, fmt.Sprintf("(%d/%d of [%s])", prof.ProfileIndex+1, len(prof.Profiles), strings.Join(prof.Profiles, ", ")))
	}
	if prof.isFallback() {
		if preferred := prof.preferredName(); preferred != "" {
			parts = append(parts, "fallback from "+preferred)
		} else {
			parts = append(parts, "fallback")
		}
		if resetAt := prof.primaryResetAt(); resetAt != nil {
			parts = append(parts, "resets "+resetAt.UTC().Format(time.RFC3339))
		}
	}
	if prof.Source != "" {
		parts = append(parts, "source="+prof.Source)
	}
	if prof.Refusal != "" {
		parts = append(parts, "[reload refused]")
	}
	if len(parts) == 0 {
		return ""
	}
	return "profile: " + strings.Join(parts, " ")
}

func loopRecoveryText(r *loopRecoveryView) string {
	if r == nil || r.Count <= 0 {
		return "—"
	}
	if r.Shape != "" {
		return fmt.Sprintf("%d× (%s, %d→%d tok)", r.Count, r.Shape, r.TokensBefore, r.TokensAfter)
	}
	return fmt.Sprintf("%d× (%d→%d tok)", r.Count, r.TokensBefore, r.TokensAfter)
}

// loopLine names the live session's clocks, or the historical stop evidence.
func loopLine(p runningPayload) string {
	if p.Loop.RestartPending {
		return fmt.Sprintf("loop: restarting (draining %d active runs)", len(p.Active))
	}
	if p.Loop.Active && p.Loop.Session != nil {
		s := p.Loop.Session
		return fmt.Sprintf("loop: live session %s (started %s, last heartbeat %s)", s.SessionID,
			time.UnixMilli(s.StartedAtMS).UTC().Format(time.RFC3339Nano),
			time.UnixMilli(s.RefreshedAtMS).UTC().Format(time.RFC3339Nano))
	}
	if p.Loop.SessionState == sessionStateOwnerDead && p.Loop.SessionNote != "" {
		return "loop: " + p.Loop.SessionNote
	}
	if p.Loop.SessionState == sessionStateFault && p.Loop.StopReason == "" && p.Loop.SessionNote != "" {
		return "loop: " + p.Loop.SessionNote
	}
	if p.Loop.StopReason != "" {
		if p.Loop.RecordedAt != nil {
			return fmt.Sprintf("loop: %s (at %s)", p.Loop.StopReason, p.Loop.RecordedAt.UTC().Format(time.RFC3339))
		}
		return "loop: " + p.Loop.StopReason
	}
	if p.Loop.StopNote != "" {
		return "loop: " + p.Loop.StopNote
	}
	return "loop: no stop record"
}

func repeatedStopLine(active, historical bool, rs *repeatedStop) string {
	cause := rs.Reason
	if rs.Detail != "" && rs.Detail != rs.Reason {
		cause += ": " + rs.Detail
	}
	firstAt := time.UnixMilli(rs.FirstAtMS).UTC().Format(time.RFC3339)
	lastAt := time.UnixMilli(rs.LastAtMS).UTC().Format(time.RFC3339)
	prefix := "stuck drain"
	if historical {
		prefix = "historical loop exits (current session healthy)"
	} else if active {
		prefix = "stuck drain (restarted after repeated exits)"
	}
	if historical {
		return fmt.Sprintf("%s: loop exited %d times in a row (%s, %s..%s); current session is healthy",
			prefix, rs.Count, cause, firstAt, lastAt)
	}
	return fmt.Sprintf("%s: loop exited %d times in a row (%s, %s..%s). Next: %s",
		prefix, rs.Count, cause, firstAt, lastAt, rs.Next)
}

// idleLine names the lanes a stopped board is not using. The lane list is the answer to
// "then what is idle", and an empty one says no lane is.
func idleLine(idle []string) string {
	if len(idle) == 0 {
		return "no lane is idle"
	}
	return "lanes idle: " + joinComma(idle)
}

func joinComma(values []string) string {
	out := ""
	for i, value := range values {
		if i > 0 {
			out += ", "
		}
		out += value
	}
	return out
}

func orDash(value string) string {
	if value == "" {
		return "—"
	}
	return value
}

// processStartOf is presence.ProcessStart, a package-level hook so tests can inspect
// worker PID liveness deterministically.
var processStartOf = presence.ProcessStart

func workerProcessLive(pid *int, start string) bool {
	if pid == nil || *pid <= 0 {
		return false
	}
	cur, err := processStartOf(*pid)
	if err != nil || cur == "" {
		return false
	}
	if start != "" && cur != start {
		return false
	}
	return true
}

func openPipelineStep(loopDir, runID string) string {
	if loopDir == "" || runID == "" {
		return ""
	}
	steps, note := readLanePipelineFile(filepath.Join(loopDir, runID, "pipeline.jsonl"), nil)
	if note != "" || len(steps) == 0 {
		return ""
	}
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].FinishedAtMS == nil && steps[i].Step != "" {
			return steps[i].Step
		}
	}
	return ""
}

func workerText(pid *int, live, unspawned bool) string {
	if noWorkerPID(pid) {
		if unspawned {
			return "pid=- unspawned"
		}
		return "pid=- dead"
	}
	state := "dead"
	if live {
		state = "live"
	}
	return fmt.Sprintf("pid=%d %s", *pid, state)
}

func stepText(step string) string {
	if step == "" {
		return "—"
	}
	return "step=" + step
}

// elapsedText is the viewer's clock reading for a run that has not finished, or the
// absence when the store recorded no start.
func elapsedText(ms *int64) string {
	if ms == nil {
		return "no start recorded"
	}
	return spanText(*ms)
}

// turnsText is a live run's finished turns, or the absence when its log was not read.
func turnsText(turns *int) string {
	if turns == nil {
		return "—"
	}
	return strconv.Itoa(*turns)
}

// leaseLeftText is the lease's own clock: left, expired, or not recorded.
func leaseLeftText(ms *int64) string {
	if ms == nil {
		return "lease not recorded"
	}
	if *ms < 0 {
		return "expired " + spanText(-*ms) + " ago"
	}
	return spanText(*ms) + " left"
}

// spanText is the design's duration format: `12s`, `4m07s`, `1h12m`.
func spanText(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	total := ms / 1000
	if total < 60 {
		return strconv.FormatInt(total, 10) + "s"
	}
	minutes := total / 60
	if minutes < 60 {
		return fmt.Sprintf("%dm%02ds", minutes, total%60)
	}
	hours := minutes / 60
	return fmt.Sprintf("%dh%02dm", hours, minutes%60)
}

// costText is a run's reported cost, or the absence: a backend that reports no price is
// not a run that was free.
func costText(cost *float64) string {
	if cost == nil {
		return "—"
	}
	return fmt.Sprintf("$%.2f", *cost)
}

// watchRunning re-renders until render answers a non-OK code or the process is signalled.
// It clears a terminal between renders and never clears a pipe: a watch written to a file
// is a sequence of renders, not a screen.
func watchRunning(interval time.Duration, render func() int) int {
	if code := render(); code != record.ExitOK {
		return code
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	terminal := isCharDevice(os.Stdout)
	for {
		select {
		case <-signals:
			return record.ExitOK
		case <-ticker.C:
			if terminal {
				// Cursor home plus clear: the same two escapes a pager uses, so a
				// redirected run keeps every render instead of overwriting its own log.
				fmt.Fprint(os.Stdout, "\033[H\033[2J")
			}
			if code := render(); code != record.ExitOK {
				return code
			}
		}
	}
}

// isCharDevice answers whether f is a terminal. The watch loop's clear is a screen
// operation, and a pipe is not a screen.
func isCharDevice(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

const (
	// runningWatchProbeInterval is how often `running --json --watch` cheaply checks
	// SQLite PRAGMA data_version / event head and loopDir mtime when no notify wake arrives.
	runningWatchProbeInterval = 200 * time.Millisecond
	// runningWatchActiveHeartbeat is how often `running --json --watch` emits a fresh
	// snapshot while at least one run is active so elapsed/lease clocks and live spend stay current.
	runningWatchActiveHeartbeat = time.Second
)

type runningWatchOptions struct {
	storePath       string
	loopDir         string
	laneRoot        string
	out             io.Writer
	probeInterval   time.Duration
	activeHeartbeat time.Duration
	now             func() time.Time
}

type runningWatchProbe struct {
	dataVersion int64
	eventHead   int64
	loopDirMod  time.Time
}

func probeRunningStore(ctx context.Context, s *store.Store, loopDir string) (runningWatchProbe, error) {
	var p runningWatchProbe
	if loopDir != "" {
		if info, err := os.Stat(loopDir); err == nil {
			p.loopDirMod = info.ModTime()
		}
	}
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		dv, err := r.DataVersion()
		if err != nil {
			return err
		}
		head, err := r.EventHeadSeq()
		if err != nil {
			return err
		}
		p.dataVersion = dv
		p.eventHead = head
		return nil
	})
	return p, err
}

// runningWatchFingerprint hashes the meaningful fields of runningPayload while excluding
// wall-clock fields that tick without any underlying state change (generated_at, active
// elapsed/lease-left clocks, and loop session heartbeat timestamps).
func runningWatchFingerprint(p runningPayload) string {
	norm := p
	norm.GeneratedAt = time.Time{}
	if norm.Loop.Session != nil {
		sess := *norm.Loop.Session
		sess.RefreshedAtMS = 0
		sess.NextPassAtMS = 0
		norm.Loop.Session = &sess
	}
	if len(norm.Active) > 0 {
		active := make([]runningRun, len(norm.Active))
		copy(active, norm.Active)
		for i := range active {
			active[i].ElapsedMS = nil
			active[i].LeaseLeftMS = nil
		}
		norm.Active = active
	}
	raw, _ := json.Marshal(norm)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func writeRunningJSONLine(w io.Writer, env record.Envelope) error {
	raw, err := record.Encode(env)
	if err != nil {
		return err
	}
	line := make([]byte, len(raw)+1)
	copy(line, raw)
	line[len(raw)] = '\n'
	if _, err := w.Write(line); err != nil {
		return err
	}
	if flusher, ok := w.(interface{ Flush() error }); ok {
		return flusher.Flush()
	}
	return nil
}

func readRunningEnvelope(ctx context.Context, s *store.Store, storePath, loopDir, laneRoot string, at time.Time) (runningPayload, record.Envelope, int) {
	payload, err := readRunningFromStore(ctx, s, storePath, loopDir, laneRoot, at)
	if err != nil {
		var mismatch schemaMismatch
		if errors.As(err, &mismatch) {
			fmt.Fprintf(os.Stderr, "tillr-view: %v\n", err)
			return runningPayload{}, envelope("view.running", refusal{
				GeneratedAt: at,
				Snapshot:    snapshot{SchemaVersion: mismatch.version, Source: sourceStore},
			}), record.ExitIncompatible
		}
		return runningPayload{}, record.Envelope{}, exitFor(err)
	}
	return payload, envelope("view.running", payload), record.ExitOK
}

// watchRunningJSON streams compact NDJSON `view.running` envelopes without ANSI escapes.
// It emits the initial snapshot immediately, then wakes via the local notify relay (if
// running) and a cheap PRAGMA data_version / event_head_seq probe, emitting only when the
// snapshot meaningfully changes or when at least one run is active and the heartbeat elapses.
func watchRunningJSON(ctx context.Context, opts runningWatchOptions) int {
	out := opts.out
	if out == nil {
		out = os.Stdout
	}
	probeInterval := opts.probeInterval
	if probeInterval <= 0 {
		probeInterval = runningWatchProbeInterval
	}
	activeHeartbeat := opts.activeHeartbeat
	if activeHeartbeat <= 0 {
		activeHeartbeat = runningWatchActiveHeartbeat
	}
	snapshotNow := opts.now
	if snapshotNow == nil {
		snapshotNow = func() time.Time { return time.Now().UTC() }
	}

	s, err := store.OpenRead(ctx, opts.storePath)
	if err != nil {
		return exitFor(err)
	}
	defer s.Close()

	// Probe before the initial read so any commit landing between the probe and the read
	// is guaranteed to move data_version on the next check. If probing fails (for example
	// on an incompatible schema), let readRunningEnvelope produce the canonical refusal.
	lastProbe, _ := probeRunningStore(ctx, s, opts.loopDir)

	lastPayload, env, code := readRunningEnvelope(ctx, s, opts.storePath, opts.loopDir, opts.laneRoot, snapshotNow())
	if code != record.ExitOK {
		if ctx.Err() != nil {
			return record.ExitOK
		}
		return code
	}
	if err := writeRunningJSONLine(out, env); err != nil {
		if errors.Is(err, syscall.EPIPE) {
			return record.ExitOK
		}
		fmt.Fprintf(os.Stderr, "tillr-view: %v\n", err)
		return record.ExitInternal
	}
	lastFingerprint := runningWatchFingerprint(lastPayload)
	lastEmitAt := time.Now()

	wake := make(chan struct{}, 1)
	if sub, err := notify.Subscribe(ctx, opts.storePath); err == nil {
		go func() {
			defer sub.Close()
			for {
				if _, err := sub.Next(ctx); err != nil {
					return
				}
				select {
				case wake <- struct{}{}:
				default:
				}
			}
		}()
	}

	ticker := time.NewTicker(probeInterval)
	defer ticker.Stop()

	check := func(forced bool) int {
		at := snapshotNow()
		nowMono := time.Now()
		activeDue := len(lastPayload.Active) > 0 && nowMono.Sub(lastEmitAt) >= activeHeartbeat
		sessionExpired := lastPayload.Loop.Active &&
			lastPayload.Loop.Session != nil &&
			at.UnixMilli() > lastPayload.Loop.Session.NextPassAtMS+SessionGraceMS

		probe, err := probeRunningStore(ctx, s, opts.loopDir)
		if err != nil {
			if ctx.Err() != nil {
				return record.ExitOK
			}
			return exitFor(err)
		}
		if !forced && probe == lastProbe && !activeDue && !sessionExpired {
			return record.ExitOK
		}

		payload, env, code := readRunningEnvelope(ctx, s, opts.storePath, opts.loopDir, opts.laneRoot, at)
		if code != record.ExitOK {
			if ctx.Err() != nil {
				return record.ExitOK
			}
			return code
		}
		lastProbe = probe
		fp := runningWatchFingerprint(payload)
		changed := fp != lastFingerprint
		lastPayload = payload
		if !changed && !activeDue {
			return record.ExitOK
		}
		if err := writeRunningJSONLine(out, env); err != nil {
			if errors.Is(err, syscall.EPIPE) {
				return record.ExitOK
			}
			fmt.Fprintf(os.Stderr, "tillr-view: %v\n", err)
			return record.ExitInternal
		}
		lastFingerprint = fp
		lastEmitAt = nowMono
		return record.ExitOK
	}

	for {
		select {
		case <-ctx.Done():
			return record.ExitOK
		case <-wake:
			if code := check(true); code != record.ExitOK {
				return code
			}
		case <-ticker.C:
			if code := check(false); code != record.ExitOK {
				return code
			}
		}
	}
}

func isExpressRun(item storeItem, laneID, itemID string) bool {
	return item.Express || strings.HasPrefix(laneID, "express-") || docshare.IsCommentItem(itemID)
}

func orphanedRunForLane(lane storeLane, allocations map[string]allocation, runsByID map[string]storeRun, items map[string]storeItem, places map[string]int, laneRoot string) runningRun {
	runID := lane.DeadRunID
	row := runningRun{
		LaneID:  lane.LaneID,
		RunID:   runID,
		LogPath: runLogPath(laneRoot, lane.LaneID, runID),
	}
	if alloc, ok := allocations[runID]; ok {
		row.ItemID = alloc.ItemID
		row.Seat = alloc.Seat
		row.Workflow = alloc.Workflow
		row.Node = alloc.Node
		row.StartedAtMS = alloc.StartedAtMS
	}
	if run, ok := runsByID[runID]; ok {
		if row.ItemID == "" {
			row.ItemID = run.ItemID
		}
		if row.Seat == "" {
			row.Seat = run.Seat
		}
		if row.Workflow == "" {
			row.Workflow = run.Workflow
		}
		if row.Node == "" {
			row.Node = run.Node
		}
		if row.StartedAtMS == 0 {
			row.StartedAtMS = run.StartedAtMS
		}
		row.WorkerPID = run.RunnerPID
		row.WorkerLive = workerProcessLive(run.RunnerPID, run.RunnerStart)
	}
	item := items[row.ItemID]
	row.Express = isExpressRun(item, row.LaneID, row.ItemID)
	row.Place = places[row.ItemID]
	row.Title = item.Title
	return row
}

// liveRunProcessesOf is a package-level hook so tests can override OS process inspection.
var liveRunProcessesOf = liveRunProcesses

// noWorkerPID is true when a run has no recorded worker process: runner_pid is null or not
// a process ID.
func noWorkerPID(pid *int) bool {
	return pid == nil || *pid <= 0
}

// liveRunProcesses scans /proc for live worker processes carrying TILLR_RUN_ID and
// TILLR_LOOP_STORE matching storePath. It maps each run to the lowest PID visible for it.
func liveRunProcesses(storePath string) (map[string]int, error) {
	if storePath == "" {
		return map[string]int{}, nil
	}
	abs, err := filepath.Abs(storePath)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		resolved = abs
	}
	entries, err := os.ReadDir("/proc")
	if errors.Is(err, os.ErrNotExist) {
		return map[string]int{}, nil
	}
	if err != nil {
		return nil, err
	}
	uid := uint32(os.Geteuid())
	self := os.Getpid()
	live := map[string]int{}
	wantStore := "TILLR_LOOP_STORE=" + resolved
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == self {
			continue
		}
		dir := filepath.Join("/proc", entry.Name())
		info, err := os.Stat(dir)
		if err != nil {
			continue
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != uid {
			continue
		}
		env, err := os.ReadFile(filepath.Join(dir, "environ"))
		if err != nil {
			continue
		}
		runID, hasStore := "", false
		for _, v := range bytes.Split(env, []byte{0}) {
			s := string(v)
			if id, ok := strings.CutPrefix(s, "TILLR_RUN_ID="); ok {
				runID = id
			}
			if s == wantStore {
				hasStore = true
			}
		}
		if hasStore && runID != "" {
			if prev, ok := live[runID]; !ok || pid < prev {
				live[runID] = pid
			}
		}
	}
	return live, nil
}

// reconcileRunningOrphans separates dead or orphaned DB worker rows out of Active into
// Orphaned (with null ticking fields) and reconciles Lanes.Leased and Lanes.Idle so they
// agree with the returned Active list (TILLR-55, TILLR-56).
func reconcileRunningOrphans(out *runningPayload, domain *storeDomain, storePath string) error {
	if domain == nil {
		return nil
	}
	var dead map[string]bool
	if domain.deadRuns != nil {
		var err error
		dead, err = domain.deadRuns()
		if err != nil && !isMissingTable(err) {
			return err
		}
	}
	loopInactive := out.Loop.SessionState == sessionStateOwnerDead ||
		out.Loop.SessionState == sessionStateStopped ||
		out.Loop.SessionState == sessionStateFault

	hasLeased := false
	for _, lane := range domain.lanes {
		if lane.State == laneStateLeased {
			hasLeased = true
			break
		}
	}
	var liveProcs map[string]int
	if loopInactive && (len(out.Active) > 0 || hasLeased) {
		if procs, err := liveRunProcessesOf(storePath); err == nil {
			liveProcs = procs
		}
	}

	terminalItems := make(map[string]bool, len(domain.items))
	for _, it := range domain.items {
		if terminalItemStates[it.State] {
			terminalItems[it.ItemID] = true
		}
	}

	seenOrphaned := make(map[string]bool, len(out.Orphaned))
	filteredOrphaned := make([]runningRun, 0, len(out.Orphaned))
	for _, r := range out.Orphaned {
		seenOrphaned[r.RunID] = true
		if !terminalItems[r.ItemID] {
			filteredOrphaned = append(filteredOrphaned, r)
		}
	}
	out.Orphaned = filteredOrphaned

	kept := make([]runningRun, 0, len(out.Active))
	for _, r := range out.Active {
		orphaned := dead[r.RunID] || (loopInactive && liveProcs != nil && liveProcs[r.RunID] <= 0)
		if orphaned {
			r.ElapsedMS = nil
			r.LeaseLeftMS = nil
			r.LeasedUntilMS = nil
			r.LeaseNoExpiry = false
			if !seenOrphaned[r.RunID] {
				seenOrphaned[r.RunID] = true
				if !terminalItems[r.ItemID] {
					out.Orphaned = append(out.Orphaned, r)
				}
			}
			continue
		}
		kept = append(kept, r)
	}
	out.Active = kept

	activeLanes := make(map[string]runningRun, len(out.Active))
	for _, r := range out.Active {
		if r.LaneID != "" {
			activeLanes[r.LaneID] = r
		}
	}

	out.Lanes.Leased = 0
	out.Lanes.Ordinary.Leased = 0
	out.Lanes.Express.Leased = 0
	out.Lanes.Triage.Leased = 0
	out.Lanes.Examinations = 0
	out.Lanes.Examining = 0
	out.Lanes.Idle = []string{}
	out.Examining = []examiningLane{}
	countedLanes := map[string]bool{}
	for _, lane := range domain.lanes {
		if _, live := activeLanes[lane.LaneID]; lane.RetentionState == laneRetentionExamining && !live &&
			!(seenOrphaned[lane.RunID] || dead[lane.RunID]) {
			out.Examining = append(out.Examining, examiningOf(lane, domain, out.GeneratedAt))
			out.Lanes.Examining++
			countedLanes[lane.LaneID] = true
			continue
		}
		if lane.State != laneStateLeased {
			out.Lanes.Idle = append(out.Lanes.Idle, lane.LaneID)
			continue
		}
		if active, ok := activeLanes[lane.LaneID]; ok {
			out.Lanes.Leased++
			runningPoolForRun(&out.Lanes, active).Leased++
			countedLanes[lane.LaneID] = true
			continue
		}
		laneOrphaned := seenOrphaned[lane.RunID] || dead[lane.RunID]
		if !laneOrphaned && len(lane.ActiveNodes) > 0 {
			allDead := true
			for _, id := range lane.ActiveNodes {
				if !seenOrphaned[id] && !dead[id] {
					allDead = false
					break
				}
			}
			laneOrphaned = allDead
		}
		if !laneOrphaned && loopInactive && liveProcs != nil && lane.RunID != "" && liveProcs[lane.RunID] <= 0 {
			laneOrphaned = true
		}
		if laneOrphaned {
			out.Lanes.Idle = append(out.Lanes.Idle, lane.LaneID)
			continue
		}
		out.Lanes.Leased++
		pool := runningPoolForLane(&out.Lanes, lane.LaneID)
		if pool == &out.Lanes.Ordinary && lane.LeasedUntilMS == nil {
			out.Lanes.Examinations++
		} else {
			pool.Leased++
		}
		countedLanes[lane.LaneID] = true
	}
	for _, run := range out.Active {
		if run.LaneID == "" || countedLanes[run.LaneID] {
			continue
		}
		out.Lanes.Leased++
		runningPoolForRun(&out.Lanes, run).Leased++
	}

	assignShortIDs(out.Active, out.Orphaned)
	out.Lanes.Occupied = out.Lanes.Leased + out.Lanes.Examining
	return nil
}

// examiningOf projects one examining lane: its candidate run, item and open pipeline step.
func examiningOf(lane storeLane, domain *storeDomain, now time.Time) examiningLane {
	row := examiningLane{LaneID: lane.LaneID, RunID: lane.RunID}
	for _, run := range domain.runs {
		if run.RunID != lane.RunID {
			continue
		}
		row.ItemID, row.Seat, row.Workflow, row.Node = run.ItemID, run.Seat, run.Workflow, run.Node
		row.StartedAtMS = run.StartedAtMS
		break
	}
	if alloc, ok := domain.allocations[lane.RunID]; ok {
		if row.ItemID == "" {
			row.ItemID = alloc.ItemID
		}
		if row.Seat == "" {
			row.Seat = alloc.Seat
		}
		if row.Workflow == "" {
			row.Workflow = alloc.Workflow
		}
		if row.Node == "" {
			row.Node = alloc.Node
		}
		if row.StartedAtMS == 0 {
			row.StartedAtMS = alloc.StartedAtMS
		}
	}
	var item storeItem
	for _, it := range domain.items {
		if it.ItemID == row.ItemID {
			item = it
			break
		}
	}
	row.Title = item.Title
	row.Place = itemPlaces(domain.items)[row.ItemID]
	row.Express = isExpressRun(item, lane.LaneID, row.ItemID)
	row.Step = openPipelineStep(domain.loopDir, lane.RunID)
	if row.StartedAtMS > 0 {
		elapsed := now.UnixMilli() - row.StartedAtMS
		if elapsed < 0 {
			elapsed = 0
		}
		row.ElapsedMS = &elapsed
	}
	return row
}

// assignShortIDs computes a deterministic, unique 6-12 character display ref for each
// run's ItemID (falling back to RunID when ItemID is empty) across all provided slices.
func assignShortIDs(groups ...[]runningRun) {
	var ids []string
	for _, g := range groups {
		for _, r := range g {
			id := r.ItemID
			if id == "" {
				id = r.RunID
			}
			if id != "" {
				ids = append(ids, id)
			}
		}
	}
	short := shortItemIDs(ids)
	for _, g := range groups {
		for i := range g {
			id := g[i].ItemID
			if id == "" {
				id = g[i].RunID
			}
			g[i].ShortID = short[id]
		}
	}
}

func shortItemIDPrefix(id string) (prefix, rest string) {
	switch {
	case strings.HasPrefix(id, "item-part-"):
		return "part-", strings.TrimPrefix(id, "item-part-")
	case strings.HasPrefix(id, "item-request-"):
		return "req-", strings.TrimPrefix(id, "item-request-")
	case strings.HasPrefix(id, "item-idea-"):
		return "idea-", strings.TrimPrefix(id, "item-idea-")
	case strings.HasPrefix(id, "item-comments-"):
		return "cmt-", strings.TrimPrefix(id, "item-comments-")
	case strings.HasPrefix(id, "sync-remote-"):
		return "sync-", strings.TrimPrefix(id, "sync-remote-")
	case strings.HasPrefix(id, "item-"):
		return "", strings.TrimPrefix(id, "item-")
	default:
		return "", id
	}
}

func trimShortTail(s string) string {
	trimmed := strings.TrimRight(s, "-_")
	if len(trimmed) >= 6 {
		return trimmed
	}
	return s
}

func shortItemCandidate(id string, extended bool) string {
	if len(id) <= 12 {
		return id
	}
	prefix, rest := shortItemIDPrefix(id)
	if prefix != "" {
		take := 6
		if extended {
			take = 12 - len(prefix)
		}
		if len(rest) > take {
			rest = rest[:take]
		}
		return prefix + rest
	}
	limit := 10
	if extended {
		limit = 12
	}
	if len(rest) <= limit {
		return rest
	}
	return trimShortTail(rest[:limit])
}

func shortItemHash(id string, full bool) string {
	sum := sha256.Sum256([]byte(id))
	h := hex.EncodeToString(sum[:])
	if full {
		return h[:12]
	}
	prefix, _ := shortItemIDPrefix(id)
	if prefix != "" && len(prefix) <= 6 {
		return prefix + h[:6]
	}
	return h[:10]
}

// shortItemIDs maps each unique non-empty ID to a concise, deterministic, collision-free
// 6-12 character display ref (TILLR-53).
func shortItemIDs(ids []string) map[string]string {
	unique := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	out := make(map[string]string, len(unique))
	for _, id := range unique {
		out[id] = shortItemCandidate(id, false)
	}
	resolve := func(next func(string) string) {
		counts := make(map[string]int, len(out))
		for _, v := range out {
			counts[v]++
		}
		var collided []string
		for _, id := range unique {
			if counts[out[id]] > 1 {
				collided = append(collided, id)
			}
		}
		for _, id := range collided {
			out[id] = next(id)
		}
	}
	resolve(func(id string) string { return shortItemCandidate(id, true) })
	resolve(func(id string) string { return shortItemHash(id, false) })
	resolve(func(id string) string { return shortItemHash(id, true) })
	return out
}

// resolveRunningLogPath returns the lane log path when it exists, or the run's existing
// artifact under loopDir (proc-exec.jsonl, run.stderr, or the run directory) when the
// lane log is absent, falling back to runLogPath otherwise.
func resolveRunningLogPath(laneRoot, loopDir, laneID, runID string) string {
	p := runLogPath(laneRoot, laneID, runID)
	if p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if loopDir != "" && runID != "" {
		for _, candidate := range []string{
			filepath.Join(loopDir, runID, "proc-exec.jsonl"),
			filepath.Join(loopDir, runID, "run.stderr"),
			filepath.Join(loopDir, runID),
		} {
			if _, err := os.Stat(candidate); err == nil {
				return candidate
			}
		}
	}
	return p
}
