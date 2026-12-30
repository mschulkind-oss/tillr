package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-run/tmpspill"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/goflags"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/siblings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tlog"
)

// Request is design §5.6's run.request payload. Command is an argv array, never a
// shell string: a request that carried a string would make the caller's quoting the
// utility's problem.

// StderrTailBytes bounds how much of a worker's standard error (stream.err) a
// non-zero terminal run record preserves.
const StderrTailBytes = 4096

// Backend is the adapter program that produces this run, named by staging: it is what
// lets a reader answer "which backend ran this" from the record instead of guessing it
// from Command[0], so a request without one is refused.
//
// ItemID is the item the run was dispatched for. It is copied onto the record and the
// runs row (D-UT19), and it is optional: a run dispatched for no item names none, and
// the record then carries no item_id rather than an empty string read as an id.
type Request struct {
	// ReadOnlyGroup shares one lane lease with sibling readers of the same item.
	ReadOnlyGroup string `json:"read_only_group,omitempty"`
	RunID         string `json:"run_id"`
	ItemID        string `json:"item_id"`
	// Attempt is the 1-based item attempt ordinal when the run executes an item
	// attempt; 0 omits it from run.request and run.allocate payloads.
	Attempt int `json:"attempt,omitempty"`
	// PostLandingAttempt is the 1-based attempt ordinal since the item's last
	// landed land.landing receipt (or equal to Attempt when no landing has
	// occurred); 0 omits it from run.request and run.allocate payloads.
	PostLandingAttempt int `json:"post_landing_attempt,omitempty"`
	// NodeID optionally identifies the node whose program this run executes.
	NodeID string `json:"node_id,omitempty"`
	Seat   string `json:"seat,omitempty"`
	// EndingContract is the node's resolved typed ending as a JSON object. The child receives
	// it as TILLR_NODE_ENDING_CONTRACT; empty means the node declares no ending.
	EndingContract string   `json:"ending_contract,omitempty"`
	Access         string   `json:"access,omitempty"`
	Workflow       string   `json:"workflow,omitempty"`
	Node           string   `json:"node,omitempty"`
	LaneID         string   `json:"lane_id"`
	Backend        string   `json:"backend"`
	Command        []string `json:"command"`
	WorkingDir     string   `json:"working_dir"`
	// TimeoutMS is the run's wall, and 0 means there is none: the run is bounded by the
	// operator's own stop and the lane's lease carries no expiry (`leased_until = NULL`,
	// design D-RW1). A negative value is refused rather than read as unbounded.
	TimeoutMS int      `json:"timeout_ms,omitempty"`
	MaxTurns  int      `json:"max_turns,omitempty"`
	MaxTokens int64    `json:"max_tokens,omitempty"`
	EnvRefs   []string `json:"env_refs"`
	// ScratchEnv defaults to true when omitted. False preserves the caller's scratch
	// environment; the run still creates and records its own scratch directory.
	ScratchEnv *bool `json:"scratch_env,omitempty"`
	// CorrelationID is the tick this request belongs to, in the tick's own spelling
	// (`tick-<stamp>-<run ids>`). Drain stamps it when it emits the request, RequestRecord
	// copies it onto the record envelope, and the run writes it into the run.allocate
	// event, so the first hop of a run is joinable by key rather than by a payload search.
	// It is empty for a request no tick emitted, which is a request with no timeline to join.
	CorrelationID string `json:"correlation_id,omitempty"`
	// Resume says this execution CONTINUES the run rather than starting it: the same run
	// id, the same lane, the same brief and fence, and the same harness session staging
	// pinned. It is a property of the execution and not of the work, which is why the run id
	// is unchanged: a resumed attempt is one attempt continued, not a second attempt.
	//
	// A resume is refused unless the lane carries a session id (session-id in the lane
	// directory), because a resume with no session to continue is a cold start wearing the
	// wrong name: it would pay for the whole transcript again and record itself as a
	// continuation.
	Resume bool `json:"resume,omitempty"`
	// SessionTurn starts a new run record in the session staging retained after
	// a refusal. Unlike Resume, it claims a new run and preserves both endings.
	SessionTurn bool `json:"session_turn,omitempty"`
	// ResumePrompt supplies a continuation-specific instruction. Empty uses the
	// restart notice or the default interrupted-session prompt. Only read on resume.
	ResumePrompt string `json:"resume_prompt,omitempty"`
	// FreshSession continues the attempt with a new harness session, for example
	// when quota forces it onto another backend or a failed launch collides with an
	// existing UUID. It also keeps that recovery visible on a newly dispatched run.
	FreshSession bool `json:"fresh_session,omitempty"`
}

type runContextMetrics struct {
	BytesInjected int `json:"context_bytes_injected"`
	DeltaCommits  int `json:"context_delta_commits"`
	DeltaBytes    int `json:"context_delta_bytes"`
	CacheHits     int `json:"context_cache_hits"`
	CacheMisses   int `json:"context_cache_misses"`
	CacheSkips    int `json:"context_cache_skips"`
}

func readRunContextMetrics(briefPath string) runContextMetrics {
	var metrics runContextMetrics
	if raw, err := os.ReadFile(filepath.Join(filepath.Dir(briefPath), "context-metrics.json")); err == nil && json.Unmarshal(raw, &metrics) == nil {
		return metrics
	}
	brief, err := os.ReadFile(briefPath)
	if err != nil {
		return metrics
	}
	for _, line := range strings.Split(string(brief), "\n") {
		var bytes, commits, deltaBytes, hits, misses, skips int
		if _, err := fmt.Sscanf(strings.TrimSpace(line), "<!-- tillr-context-metrics bytes=%d delta-commits=%d delta-bytes=%d cache-hits=%d cache-misses=%d cache-skips=%d -->", &bytes, &commits, &deltaBytes, &hits, &misses, &skips); err == nil {
			metrics.BytesInjected += bytes
			metrics.DeltaCommits += commits
			metrics.DeltaBytes += deltaBytes
			metrics.CacheHits += hits
			metrics.CacheMisses += misses
			metrics.CacheSkips += skips
		}
	}
	return metrics
}

func (r Request) effectiveNode() string {
	return r.Node
}

// ExecOptions is what the face supplies that the request does not: where the lane root
// is, where the backends' extractors live, and the clock.
//
// BackendsDir is how the run's spend is read: `run exec` runs the `extract-report` beside
// the adapter the request's `Command[0]` names over the run's log once the process is done,
// and copies the two spend keys of the report header onto the record. It is a directory and
// not a program because the adapter is what says which dialect the log is in, and the
// backend's name is not a directory: `pi-designer` is the same adapter on another model, so
// its extractor is `backends/pi/extract-report`. A relative adapter is resolved against this
// directory by its own last component (a policy names it relative to the repository root).
// An empty BackendsDir reads no spend: a fixture run needs no extractor, and the record then
// says the spend is unknown.
type ExecOptions struct {
	LaneRoot    string
	BackendsDir string
	// Now is the injected clock. It is the run's start for the claim, which happens
	// before there is a process to take one from, and it stamps the record only when the
	// run did not actually start a process.
	Now time.Time
	// PauseAfter is the injected straggler timer: once a pause is requested, the runner
	// waits on the channel it returns for the bound before it kills the harness. Nil is
	// time.After. A test supplies one to observe the bound the runner chose and to decide
	// when it elapses, so "the runner waited for the bound" is an ordering, not a duration.
	PauseAfter func(time.Duration) <-chan time.Time
	// PausePoll is how often a live run reads the store for a pause request. Zero is the
	// one-second default; a test shortens it to observe a pause without waiting a second.
	PausePoll time.Duration
	// SettledAfter supplies sample instants after a settled report is observed.
	// Nil uses time.After; natural immediate exits never arm it.
	SettledAfter func(time.Duration) <-chan time.Time
	// WallContext derives the run's bounded context when Request.TimeoutMS > 0. Nil is
	// context.WithTimeout. A test supplies one to expire the wall deterministically
	// without depending on machine speed.
	WallContext func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	// SilenceTimeout is the maximum duration the parent output stream (run.log) may
	// remain silent (0 new bytes observed) before the runner terminates the process
	// group and marked descendants. Zero uses DefaultSilenceTimeout; a negative value
	// disables the silence watchdog. New proc-exec.jsonl records count as activity, and
	// a walled run is not timed while a bash tool call is in flight. This is an
	// inactivity watchdog, not a total-run wall-clock timeout (D-RW1 remains unbounded when Request.TimeoutMS == 0).
	SilenceTimeout time.Duration
	// SilenceAfter supplies the timer channel for the silence watchdog. Nil uses
	// time.NewTimer. A test supplies one to trigger or observe silence bounds without
	// waiting on real wall time.
	SilenceAfter func(time.Duration) <-chan time.Time
	// MaxIdleTimeout opts agy runs into an idle-heartbeat watchdog. Zero disables
	// this additional watchdog; stream bytes and proc-exec.jsonl updates reset it.
	MaxIdleTimeout time.Duration
	// ToolCallStallThreshold is the number of consecutive identical or short-cycle
	// normalized tool calls before the runner terminates a stuck worker. Zero uses
	// DefaultToolCallStallThreshold (8); a negative value disables the detector.
	ToolCallStallThreshold int
}

// SessionIDFile is the lane layout's harness session handle: one UUID, in the lane directory
// beside the brief. Staging mints it, every adapter reads it (`run-pi` hands it to `pi
// --session-id`), and a resume reads it back to prove there is a session to continue.
//
// The name is stated here, in the utility that reads it back, and drain's own SessionIDFile
// aliases it: the lane layout has one writer (staging) and one reader (this), and a second
// spelling is how a lane ends up with a session id nothing continues.
const SessionIDFile = "session-id"

// sessionIDShape is the one form a session id may take: a UUID. The value is handed straight
// to a harness flag, so a truncated write or a shell word in the file is refused here rather
// than passed on.
var sessionIDShape = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ReadSessionID answers the session id a lane directory carries, or "" when it carries none.
func ReadSessionID(laneDir string) (string, error) {
	path := filepath.Join(laneDir, SessionIDFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", Externalf("reading the session id at %s: %v", path, err)
	}
	session := strings.TrimSpace(string(raw))
	if session == "" {
		return "", nil
	}
	if !IsSessionID(session) {
		return "", Externalf("%s holds %q, which is not a session id: a session id is a UUID, and every adapter hands this value to a harness flag", path, session)
	}
	return session, nil
}

// IsSessionID answers whether s is the one form a session id may take: a UUID. Every adapter
// hands the value to a harness flag that keys a session by it, so a truncated write or a
// shell word is refused rather than passed on.
func IsSessionID(s string) bool { return sessionIDShape.MatchString(s) }

// AccessFile is the staged metadata file recording whether a run has "read_only" or "write"
// access to its target worktree. Drain writes it at staging and Exec reads it to export
// TILLR_ACCESS for single-node and parallel stages alike.
const (
	AccessFile     = "access"
	AccessReadOnly = "read_only"
	AccessWrite    = "write"
)

// ReadAccess returns the staged access mode ("read_only" or "write") from dir, or "" if
// the file is absent or empty.
func ReadAccess(dir string) (string, error) {
	path := filepath.Join(dir, AccessFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", Externalf("reading access mode at %s: %v", path, err)
	}
	mode := strings.TrimSpace(string(raw))
	if mode == "" {
		return "", nil
	}
	if mode != AccessReadOnly && mode != AccessWrite {
		return "", Externalf("%s holds %q, which is not a valid access mode (want %q or %q)", path, mode, AccessReadOnly, AccessWrite)
	}
	return mode, nil
}

// openRunLog opens the run's log: truncated for a fresh run, appended to for a resume. A
// resume that truncated would delete the killed segment's transcript, which is the evidence
// the resume continues and the report the run is classified from.
func openRunLog(path string, resume bool) (*os.File, error) {
	if resume {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, Internalf("opening the run log %q for a resume: %v", path, err)
		}
		return file, nil
	}
	file, err := os.Create(path)
	if err != nil {
		return nil, Internalf("creating the run log %q: %v", path, err)
	}
	return file, nil
}

// ScratchDir is the run's own scratch directory: <laneDir>/scratch/<run_id>. A run whose
// legacy <laneDir>/durable/<run_id> directory already exists and whose <laneDir>/scratch/<run_id>
// does not keeps using the legacy directory so an in-flight run finds its files across a
// restart. It is named once, here, because two places have to agree on the spelling: `exec`
// exports it as the child's YOLO_DURABLE_DIR, and staging states it in the brief so a worker
// knows where its scratch belongs. It sits outside the lane's worktree on purpose: the fence
// describes tracked paths, and a scratch directory inside the tree would be a change the fence
// has to admit.
func ScratchDir(laneDir, runID string) string {
	scratch := filepath.Join(laneDir, "scratch", runID)
	if info, err := os.Stat(scratch); err == nil && info.IsDir() {
		return scratch
	}
	legacy := filepath.Join(laneDir, "durable", runID)
	if info, err := os.Stat(legacy); err == nil && info.IsDir() {
		return legacy
	}
	return scratch
}

// DurableDir is an alias for ScratchDir, kept so every caller agrees on the run's scratch path.
func DurableDir(laneDir, runID string) string {
	return ScratchDir(laneDir, runID)
}

// NodeDir keeps a parallel node's brief, session, log and report apart from siblings.
func NodeDir(laneDir, runID string) string { return filepath.Join(laneDir, "nodes", runID) }

// Exec runs one request to a terminal state and records it.
//
// The lane root is the caller's: exec creates it and the run's lane directory under
// it, and the command runs with its working directory inside the lane directory. That
// is what makes a run's artifacts findable, and what lets §5.6's replay scenario run
// against a fixture lane root instead of the real checkout.
//
// now is the injected clock. It is the run's start for the claim, which happens before
// there is a process to take one from, and it stamps the record only when the run did not
// actually start a process: a run that started one takes its timestamps from the process,
// because a fabricated started_at would make the record a lie about what happened.
var runTmpSeq atomic.Uint64

func makeRunTmpDir() (string, func()) {
	root := tmpspill.RunRoot()
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", func() {}
	}
	// Built under a staging name the sweeper does not parse, locked, then renamed
	// to its tr- name, so the sweeper never sees the final name without the lock.
	seq := runTmpSeq.Add(1)
	return makeLockedTmpDir(root, fmt.Sprintf("tr-%d-%d", os.Getpid(), seq), fmt.Sprintf(".stage-tr-%d-%d", os.Getpid(), seq))
}

// makeLockedTmpDir makes root/final with its .tillr-live.lock held, building it as
// root/stage and renaming it into place once locked. It returns "" when it cannot
// be made.
func makeLockedTmpDir(root, final, stage string) (string, func()) {
	stagePath := filepath.Join(root, stage)
	if err := os.Mkdir(stagePath, 0o700); err != nil {
		return "", func() {}
	}
	lockFile, err := os.OpenFile(filepath.Join(stagePath, ".tillr-live.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		_ = os.RemoveAll(stagePath)
		return "", func() {}
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lockFile.Close()
		_ = os.RemoveAll(stagePath)
		return "", func() {}
	}
	dir := filepath.Join(root, final)
	if err := os.Rename(stagePath, dir); err != nil {
		_ = lockFile.Close()
		_ = os.RemoveAll(stagePath)
		return "", func() {}
	}
	return dir, func() {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
		removeOwnLock(lockFile, filepath.Join(dir, ".tillr-live.lock"))
	}
}

func resolveExecRepoRoot(laneRoot, workDir string, env []string, nonLanding bool) string {
	if v := lookupEnvValue(env, "TILLR_REPO_ROOT"); v != "" {
		if abs, err := filepath.Abs(v); err == nil {
			return abs
		}
		return v
	}
	if !nonLanding && workDir != "" {
		if commonDir := discoverGitCommonDir(workDir, env); commonDir != "" && filepath.Base(commonDir) == ".git" {
			return filepath.Dir(commonDir)
		}
	}
	return triageRepoRoot(laneRoot, env)
}

func Exec(ctx context.Context, s *store.Store, req Request, opts ExecOptions) (record.Envelope, error) {
	routeStart := time.Now()
	var routeOutcome = "ok"
	var routeReason = "routed"
	defer func() {
		model := ""
		adapter := ""
		if len(req.Command) > 0 {
			adapter = req.Command[0]
		}
		tlog.Event(ctx, tlog.RunRoute, tlog.Info, "run.route", tlog.Str("item_id", req.ItemID), tlog.Str("run_id", req.RunID), tlog.Str("lane_id", req.LaneID), tlog.Str("adapter", adapter), tlog.Str("backend", req.Backend), tlog.Str("model", model), tlog.Str("outcome", routeOutcome), tlog.Str("reason_code", routeReason), tlog.DurMS("dur_ms", time.Since(routeStart)))
	}()
	if err := checkRequest(req); err != nil {
		routeOutcome, routeReason = "refused", "invalid-request"
		return record.Envelope{}, err
	}
	// With no backend directory this package can execute a raw fixture command.
	// The CLI always supplies a directory and requires an adapter declaration.
	pauseKind := ""
	endingCapability := ""
	if opts.BackendsDir != "" && req.Backend != "command" {
		var err error
		pauseKind, err = ReadPauseKind(opts.BackendsDir, req.Command[0])
		if err != nil {
			return record.Envelope{}, err
		}
		endingCapability, _ = ReadEndingCapability(opts.BackendsDir, req.Command[0])
	}
	now := opts.Now
	laneID := req.LaneID
	if laneID == "" {
		// Deriving the lane from the run id rather than from a counter keeps a replayed
		// request producing the same lane, which is what makes §5.6's replay comparable.
		laneID = "lane_" + req.RunID
	}
	root, err := filepath.Abs(opts.LaneRoot)
	if err != nil {
		return record.Envelope{}, Internalf("resolving the lane root %q: %v", opts.LaneRoot, err)
	}
	laneDir := filepath.Join(root, laneID)
	workDir := filepath.Join(laneDir, req.WorkingDir)
	artifactDir := laneDir
	durableBaseDir := laneDir
	if strings.HasPrefix(req.WorkingDir, "nodes/") {
		nodeDir := filepath.Dir(workDir)
		artifactDir = nodeDir
		durableBaseDir = nodeDir
	} else if req.ReadOnlyGroup != "" {
		artifactDir = NodeDir(laneDir, req.RunID)
	}
	if err := os.MkdirAll(artifactDir, 0755); err != nil {
		return record.Envelope{}, err
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return record.Envelope{}, Internalf("creating the lane directory %q: %v", workDir, err)
	}
	// The run's scratch is its own and it exists before the process does, because a child
	// that has to create it races its sibling for the same tree and one of them loses.
	durableDir := ScratchDir(durableBaseDir, req.RunID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		return record.Envelope{}, Internalf("creating the run's scratch directory %q: %v", durableDir, err)
	}
	callerEnv := os.Environ()
	nonLanding := false
	if completes, err := s.Completes(ctx); err == nil && completes != "landing" {
		nonLanding = true
	}
	repoRoot := resolveExecRepoRoot(root, workDir, callerEnv, nonLanding)
	var protectedPaths []string
	var wholeSuite settings.LaneWholeSuite
	var laneEnvDecls map[string]string
	if repoRoot != "" {
		protectedPaths, err = settings.ReadLaneProtectedPaths(repoRoot)
		if err != nil {
			return record.Envelope{}, Externalf("reading lane protected paths: %v", err)
		}
		wholeSuite, err = settings.ReadLaneWholeSuite(repoRoot)
		if err != nil {
			return record.Envelope{}, Externalf("reading lane whole-suite settings: %v", err)
		}
		laneEnvDecls, err = settings.ReadLaneEnv(repoRoot)
		if err != nil {
			return record.Envelope{}, Externalf("reading lane env: %v", err)
		}
	}
	// A resumed run continues the session staging pinned, and a resume with no session to
	// continue is refused before anything is claimed: it would pay for the whole transcript
	// again while recording itself as a continuation.
	sessionID := ""
	if req.SessionTurn && !req.Resume {
		sessionID, err = ReadSessionID(artifactDir)
		if err != nil {
			return record.Envelope{}, err
		}
		if sessionID == "" {
			return record.Envelope{}, Usagef("run %q cannot continue a worker session: the lane has no session id", req.RunID)
		}
	}
	if req.Resume {
		sessionID, err = continuationSessionID(ctx, s, req, artifactDir)
		if err != nil {
			return record.Envelope{}, err
		}
		if sessionID == "" {
			return record.Envelope{}, Usagef("run %q cannot be resumed: %s carries no session id, so there is no session to continue and a resume would start cold", req.RunID, filepath.Join(artifactDir, SessionIDFile))
		}
	}
	contAccess, err := resolveRunAccess(req, artifactDir)
	if err != nil {
		return record.Envelope{}, err
	}
	contOutputs := ""
	if req.RunID != "" {
		contOutputs = filepath.Join(filepath.Dir(root), "loop", req.RunID, "artifacts")
	}
	// A valid resume session id is sufficient even when a paused run had not written
	// a log yet. Treating that legal state as a new session can reproduce the original
	// quota refusal and leave the attempt in a second continuation.
	priorConversation := req.Resume || req.SessionTurn
	mode, prompt, freshSession, resumeReason, err := prepareContinuationSession(req, pauseKind, artifactDir, workDir, durableDir, contAccess, contOutputs, priorConversation)
	if err != nil {
		return record.Envelope{}, err
	}
	pausePath := filepath.Join(durableDir, "pause-request")
	if err := os.Remove(pausePath); err != nil && !os.IsNotExist(err) {
		return record.Envelope{}, Internalf("clearing prior pause request: %v", err)
	}
	harnessPath := filepath.Join(durableDir, "harness")
	if err := os.Remove(harnessPath); err != nil && !os.IsNotExist(err) {
		return record.Envelope{}, Internalf("clearing prior harness record: %v", err)
	}
	// The new id exists only in memory until the handoff is durably claimed.
	freshReason := ""
	if freshSession != "" {
		sessionID = freshSession
		if pauseKind == PauseCannotResume {
			freshReason = PauseCannotResume
		} else if req.FreshSession {
			freshReason = "fresh-session"
		}
	}
	logPath := filepath.Join(artifactDir, req.RunID+".log")
	// A resume appends to the run's log instead of truncating it. The log is the run's record
	// of what its harness said, and a killed attempt's half of it is the evidence the resume
	// exists to keep: `os.Create` here would delete the transcript the second segment is
	// continuing, and the report the attempt is classified from along with it.
	logFile, err := openRunLog(logPath, req.Resume)
	if err != nil {
		return record.Envelope{}, err
	}

	cmdArgs, briefPath := resolveCommandBrief(artifactDir, workDir, req.Command)
	payload := Record{
		RunID:    req.RunID,
		ItemID:   req.ItemID,
		LaneID:   laneID,
		Backend:  req.Backend,
		Seat:     req.Seat,
		Workflow: req.Workflow,
		Node:     req.effectiveNode(),
		Resumed:  req.Resume,
		// The route is read from the argv this run is about to hand the adapter, not
		// drawn again: the request is the record's only source, so the record names the
		// model id that process received.
		Route: req.Route(),
		ArtifactRefs: []ArtifactRef{
			{Kind: "lane-root", Ref: laneDir},
			{Kind: "log", Ref: logPath},
			{Kind: "scratch", Ref: durableDir},
		},
	}
	if req.Backend == "command" {
		payload.Route = ""
	}
	metrics := readRunContextMetrics(briefPath)
	payload.ContextBytesInjected = metrics.BytesInjected
	payload.ContextDeltaCommits = metrics.DeltaCommits
	payload.ContextDeltaBytes = metrics.DeltaBytes
	payload.ContextCacheHits = metrics.CacheHits
	payload.ContextCacheMisses = metrics.CacheMisses
	payload.ContextCacheSkips = metrics.CacheSkips
	execID, err := newExecID()
	if err != nil {
		logFile.Close()
		return record.Envelope{}, err
	}
	isRootExec := os.Getenv(rootRunExecIDEnv) == ""
	runTmpDir := ""
	ownRunTmpDir := false
	if v := os.Getenv("TILLR_RUN_TMPDIR"); v != "" {
		runTmpDir = canonicalPath(v)
		_ = os.MkdirAll(runTmpDir, 0o700)
	} else if d, unlockTmp := makeRunTmpDir(); d != "" {
		runTmpDir = d
		ownRunTmpDir = true
		defer func() {
			_ = os.RemoveAll(runTmpDir)
			unlockTmp()
		}()
	}
	// Under /tmp pressure the Go build cache and tool temp files go to a spill directory in
	// the lane's own .tillr/tmp, removed when this run returns.
	spillDir, cleanupSpill, err := tmpspill.Spill(laneDir)
	if err != nil {
		logFile.Close()
		return record.Envelope{}, Internalf("spilling temp dir off /tmp: %v", err)
	}
	defer cleanupSpill()
	storeID := ""
	if s != nil && s.Path() != "" {
		if id, err := ProcessStoreIdentity(s.Path()); err == nil && id != "" {
			storeID = id
		}
	}
	// The lane is claimed before the process exists: the lease has to be held for as
	// long as the run can be doing anything, and it is the only thing that tells a
	// planner or a reaper the lane is taken (design §5.6). Its clock is the injected
	// one, because at claim time there is no process to take a start from; a run that
	// does start one records that process's own timestamps in the terminal record.
	predecessorRunID, err := claimLaneWithExec(ctx, s, req, laneID, sessionID, freshReason, resumeReason, now, execID, runTmpDir)
	if err != nil {
		logFile.Close()
		return record.Envelope{}, err
	}
	if req.Resume {
		if err := os.WriteFile(filepath.Join(artifactDir, SessionIDFile), []byte(sessionID+"\n"), 0600); err != nil {
			logFile.Close()
			return record.Envelope{}, Internalf("publishing claimed session: %v", err)
		}
	}

	// An earlier execution of this run (a resume) may have left processes behind when its
	// runner died before cleaning up; they are this run's, and the lane is about to be
	// worked again, so end them before the worker starts. This runs before the wall's clock
	// starts, so a scan of a busy process table never spends the run's own time.
	if sweep := newExecMark("", req.RunID, storeID, isRootExec); sweep.byRun() {
		if err := endRunProcessesMode(0, sweep, false, true); err != nil {
			logFile.Close()
			return record.Envelope{}, err
		}
	}

	// The run's identity and its scratch travel in the adapter's environment, because the
	// adapter is what names the run's record directory for the shells and git calls it
	// spawns (design §4.2). `env_refs` is the store-resolved spelling of the same
	// propagation and is SUB-2, refused above; the values exec already holds are the ones it
	// can honestly pass. A backend that ignores them records nothing and behaves exactly as
	// before.
	//
	// Replace inherited identities, including an optional node absent from this request:
	// a nested run must never claim its parent's item or node. Scratch is isolated by
	// default, but an explicit opt-out preserves the caller's assignment (or absence).
	//
	// Build the child environment and complete pre-launch setup (including git-guard
	// discovery and worker record initialization) before starting the wall clock, so
	// setup latency does not consume a short TimeoutMS before cmd.Start().
	env := append([]string(nil), callerEnv...)
	if len(laneEnvDecls) > 0 {
		resolvedLaneEnv := settings.ResolveLaneEnv(laneEnvDecls, func(k string) (string, bool) {
			return settings.LookupEnv(callerEnv, k)
		})
		for _, entry := range resolvedLaneEnv {
			env = withoutEnv(env, entry.Name)
			if !entry.SkippedUnset {
				env = append(env, entry.Name+"="+entry.Value)
			}
		}
	}
	for _, key := range []string{"TILLR_RUN_ID", "TILLR_ITEM_ID", "TILLR_NODE_ID", "TILLR_LANE_ID", "TILLR_BRIEF_PATH", "TILLR_NODE_ENDING_CONTRACT", "TILLR_SESSION_MODE", "TILLR_RESUME_PROMPT_FILE", "TILLR_PAUSE_REQUEST", "TILLR_PROGRESS_FILE", "TILLR_EVIDENCE_FILE", "TILLR_CHILD_SESSIONS_ROOT", "TILLR_CHILD_SESSIONS_MARKER", "TILLR_READ_ONLY_GROUP", "TILLR_ACCESS", "TILLR_SEAT", "TILLR_OUTPUTS_DIR", "TILLR_INPUTS_FILE", "TILLR_DEPLOYED_PI_AGENT_DIR", "TILLR_HARNESS_RECORD_FILE", "TILLR_RUN_EXEC_ID", "TILLR_LANE_EXEC_ID", "TILLR_NON_LANDING", "GOTMPDIR", "NODE_DISABLE_COMPILE_CACHE"} {
		env = withoutEnv(env, key)
	}
	if ownRunTmpDir {
		env = append(withoutEnv(env, "TMPDIR"),
			"TMPDIR="+runTmpDir,
		)
	}
	if spillDir != "" {
		env = tmpspill.Env(env, spillDir)
	}
	env = append(env, "NODE_DISABLE_COMPILE_CACHE=1")
	if nonLanding {
		env = append(env, "TILLR_NON_LANDING=1")
	}
	if req.ScratchEnv == nil || *req.ScratchEnv {
		env = append(withoutEnv(env, "YOLO_DURABLE_DIR"), "YOLO_DURABLE_DIR="+durableDir)
	}
	extSetPath := filepath.Join(durableDir, "extension-set")
	if err := os.Remove(extSetPath); err != nil && !os.IsNotExist(err) {
		logFile.Close()
		return record.Envelope{}, Internalf("clearing prior extension-set record: %v", err)
	}
	sideDutyDir := filepath.Join(durableDir, "side-duties")
	if err := os.RemoveAll(sideDutyDir); err != nil {
		logFile.Close()
		return record.Envelope{}, Internalf("clearing prior side-duty records: %v", err)
	}
	env = append(withoutEnv(env, "TILLR_EXTENSION_SET_RECORD_FILE"), "TILLR_EXTENSION_SET_RECORD_FILE="+extSetPath)
	// The deployed agent directory is the caller's own: stated by TILLR_DEPLOYED_PI_AGENT_DIR,
	// else the caller's PI_CODING_AGENT_DIR. Nothing here names $HOME/.pi/agent; with neither
	// set the variable stays unset and the pi adapter refuses naming it.
	if deployed := callerDeployedPiAgentDir(); deployed != "" {
		env = append(env, "TILLR_DEPLOYED_PI_AGENT_DIR="+deployed)
	}
	if req.NodeID != "" {
		env = append(env, "TILLR_NODE_ID="+req.NodeID)
	}
	if req.EndingContract != "" {
		if !json.Valid([]byte(req.EndingContract)) || !strings.HasPrefix(strings.TrimSpace(req.EndingContract), "{") {
			logFile.Close()
			return record.Envelope{}, Usagef("run %q has an ending_contract that is not a JSON object", req.RunID)
		}
		env = append(env, "TILLR_NODE_ENDING_CONTRACT="+req.EndingContract)
	}
	writeNodeStartHead(durableDir, workDir, req.EndingContract)
	access, err := resolveRunAccess(req, artifactDir)
	if err != nil {
		logFile.Close()
		return record.Envelope{}, err
	}
	// A read-only node is told it is one, so an adapter that keeps a writer going until it
	// has committed (backends/pi/keep-going.ts) leaves a reader to end when it is done.
	if req.ReadOnlyGroup != "" && access == AccessReadOnly {
		env = append(env, "TILLR_READ_ONLY_GROUP="+req.ReadOnlyGroup)
	}
	env = append(env, "TILLR_ACCESS="+access)
	if req.Seat != "" {
		env = append(env, "TILLR_SEAT="+req.Seat)
	}
	if req.RunID != "" {
		runLoopBase := filepath.Dir(root)
		if callerRepoRoot := lookupEnvValue(callerEnv, "TILLR_REPO_ROOT"); callerRepoRoot != "" {
			if abs, err := filepath.Abs(callerRepoRoot); err == nil {
				callerRepoRoot = abs
			}
			runLoopBase = filepath.Join(callerRepoRoot, ".tillr")
		}
		runLoopDir := filepath.Join(runLoopBase, "loop", req.RunID)
		env = append(env, "TILLR_OUTPUTS_DIR="+filepath.Join(runLoopDir, "artifacts"))
		if inputs := filepath.Join(runLoopDir, "inputs.json"); statIsFile(inputs) {
			env = append(env, "TILLR_INPUTS_FILE="+inputs)
		}
	}
	if exe, err := os.Executable(); err == nil && IsTillrRunExecutable(filepath.Base(exe)) {
		env = append(withoutEnv(env, "TILLR_RUN_BIN"), "TILLR_RUN_BIN="+exe)
	} else if os.Getenv("TILLR_RUN_BIN") == "" {
		exe, _ := os.Executable()
		if resolved := ResolveTillrRunBin(exe, lookupEnvValue(env, "PATH")); resolved != "" {
			env = append(withoutEnv(env, "TILLR_RUN_BIN"), "TILLR_RUN_BIN="+resolved)
		}
	}
	env = append(env,
		"TILLR_SESSION_MODE="+mode,
		"TILLR_BRIEF_PATH="+briefPath,
		"TILLR_RESUME_PROMPT_FILE="+prompt,
		"TILLR_PAUSE_REQUEST="+pausePath,
		"TILLR_HARNESS_RECORD_FILE="+harnessPath,
		"TILLR_SIDE_DUTY_DIR="+sideDutyDir,
		"TILLR_PROGRESS_FILE="+filepath.Join(durableDir, "progress"),
		"TILLR_CHILD_SESSIONS_ROOT="+filepath.Join(durableDir, "pi-subagents"),
		"TILLR_CHILD_SESSIONS_MARKER="+filepath.Join(durableDir, "child-sessions-recorded"),
		"TILLR_RUN_ID="+req.RunID,
		"TILLR_ITEM_ID="+req.ItemID,
		"TILLR_LANE_ID="+laneID,
		"TILLR_RUN_EXEC_ID="+execID,
		"TILLR_LANE_EXEC_ID="+execID,
	)
	if lookupEnvValue(env, "TILLR_LOOP_STORE") == "" && storeID != "" {
		env = append(env, "TILLR_LOOP_STORE="+storeID)
	}
	setRootEnvIfAbsent := func(key, val string) {
		if val == "" || lookupEnvValue(env, key) != "" {
			return
		}
		env = append(withoutEnv(env, key), key+"="+val)
	}
	setRootEnvIfAbsent(rootRunExecIDEnv, execID)
	setRootEnvIfAbsent(rootRunIDEnv, req.RunID)
	setRootEnvIfAbsent("TILLR_ROOT_LANE_ID", laneID)
	rootStore := storeID
	if rootStore == "" {
		rootStore = lookupEnvValue(env, "TILLR_LOOP_STORE")
	}
	setRootEnvIfAbsent(rootLoopStoreEnv, rootStore)
	setRootEnvIfAbsent("TILLR_RUN_TMPDIR", runTmpDir)
	if req.MaxTurns > 0 {
		env = append(withoutEnv(env, "TILLR_MAX_TURNS"), "TILLR_MAX_TURNS="+strconv.Itoa(req.MaxTurns))
	}
	if req.MaxTokens > 0 {
		env = append(withoutEnv(env, "TILLR_MAX_TOKENS"), "TILLR_MAX_TOKENS="+strconv.FormatInt(req.MaxTokens, 10))
	}
	// The snapshot is staged by the drain before the run starts or resumes (D-ER4); name it
	// only when it exists, so the variable never points at nothing.
	if evidence := filepath.Join(durableDir, "evidence.json"); statIsFile(evidence) {
		env = append(env, "TILLR_EVIDENCE_FILE="+evidence)
	}
	env = append(withoutEnv(env, "GIT_CEILING_DIRECTORIES"), "GIT_CEILING_DIRECTORIES="+filepath.Dir(root))
	// Automatic garbage collection after a commit would rewrite objects under the lane's
	// shared Git directory, including the read-only authority refs the lane is confined from.
	// Disabling it for the worker's environment keeps commits quiet without touching any
	// repository or worktree configuration.
	env, err = withGitConfigEntry(env, "gc.auto", "0")
	if err != nil {
		logFile.Close()
		return record.Envelope{}, err
	}
	env = goflags.EnsureTrimpathSlice(env)
	if lookupEnvValue(env, "GOMAXPROCS") == "" {
		env = append(env, "GOMAXPROCS=2")
	}
	if statIsFile(filepath.Join(workDir, "Cargo.toml")) && lookupEnvValue(env, "RUSTC_WRAPPER") == "" {
		if sccachePath, lookErr := exec.LookPath("sccache"); lookErr == nil && sccachePath != "" {
			env = append(env, "RUSTC_WRAPPER="+sccachePath)
			if lookupEnvValue(env, "SCCACHE_DIR") == "" {
				sccacheDir := filepath.Join(root, ".caches", "sccache")
				if mkErr := os.MkdirAll(sccacheDir, 0o755); mkErr == nil {
					env = append(env, "SCCACHE_DIR="+sccacheDir)
				}
			}
		}
	}
	if req.Seat == triageSeatName {
		if req.RunID != "" && lookupEnvValue(env, "TILLR_TRACE_DIR") == "" {
			if traceRepo := triageRepoRoot(root, env); traceRepo != "" {
				traceDir := filepath.Join(settings.EffectiveLoopDir(traceRepo), req.RunID)
				env = append(withoutEnv(env, "TILLR_TRACE_DIR"), "TILLR_TRACE_DIR="+traceDir)
			}
		}
		env, err = installTriageGuard(durableDir, env)
		if err != nil {
			logFile.Close()
			return record.Envelope{}, err
		}
	} else if nonLanding {
		for _, key := range gitRepoEnvKeys {
			env = withoutEnv(env, key)
		}
	} else {
		env, err = installGitGuard(workDir, durableDir, env)
		if err != nil {
			logFile.Close()
			return record.Envelope{}, err
		}
	}
	shimStore := ""
	if s != nil && s.Path() != "" {
		shimStore = filepath.Dir(s.Path())
	}
	if access == AccessReadOnly && req.Seat != triageSeatName {
		env = append(withoutEnv(env, "GIT_OPTIONAL_LOCKS"), "GIT_OPTIONAL_LOCKS=0")
	}
	// The run's own writable artifacts directory exists before the shims and the mount
	// namespace pin it, so a resumed read-only run can always write its verdict there.
	if outputsDir := lookupEnvValue(env, "TILLR_OUTPUTS_DIR"); outputsDir != "" {
		if err := os.MkdirAll(outputsDir, 0o755); err != nil {
			logFile.Close()
			return record.Envelope{}, Internalf("creating run artifacts directory %q: %v", outputsDir, err)
		}
	}
	// A pi run's child agents write their output files into their own pi-subagents directory
	// (D-LS14); no other adapter has one, so it is pinned empty for them.
	childOutputDir := ""
	if req.Backend == "pi" || (len(req.Command) > 0 && filepath.Base(req.Command[0]) == "run-pi") {
		childOutputDir = piChildOutputDir(callerDeployedPiAgentDir(), workDir)
	}
	env, err = InstallLaneShims(LaneShimSpec{
		DurableDir:            durableDir,
		RepoRoot:              repoRoot,
		LaneRoot:              root,
		TargetDir:             workDir,
		OutputDir:             lookupEnvValue(env, "TILLR_OUTPUTS_DIR"),
		StoreDir:              shimStore,
		ExecID:                execID,
		WorkDir:               workDir,
		LogDir:                filepath.Join(filepath.Dir(root), "loop", req.RunID),
		GitLanding:            !nonLanding,
		ProtectedPaths:        protectedPaths,
		ChildOutputDir:        childOutputDir,
		WholeSuiteTestCeiling: wholeSuite.TestCeiling,
		WholeSuiteModules:     wholeSuite.Modules,
		Access:                access,
		NodeID:                req.effectiveNode(),
		Seat:                  req.Seat,
	}, env)
	if err != nil {
		logFile.Close()
		return record.Envelope{}, err
	}
	// Adapter preflights create and remove temp files before launching the worker.
	// They must use this run's writable scratch, not a protected operator path.
	if scratch := lookupEnvValue(env, "TILLR_SCRATCH_DIR"); scratch != "" {
		for _, key := range []string{"TMPDIR", "GOTMPDIR"} {
			env = append(withoutEnv(env, key), key+"="+scratch)
		}
	}
	mark := newExecMark(execID, req.RunID, storeID, isRootExec)
	// The terminal write is the record a stop must not lose: the caller's context is
	// canceled exactly when the run is being stopped, so the write is detached from it. A
	// stop that left no row and no release would be the orphan the operator cannot see.
	writeCtx := context.WithoutCancel(ctx)

	streamOffset := int64(0)
	if req.Resume {
		info, err := logFile.Stat()
		if err != nil {
			logFile.Close()
			return record.Envelope{}, Internalf("stat stream log %q: %v", logPath, err)
		}
		streamOffset = info.Size()
	}
	workerRequest := req
	workerRequest.LaneID = laneID
	workerRecords, recordsErr := newWorkerRecords(writeCtx, s, workerRequest, durableDir, logPath)
	if recordsErr != nil {
		logFile.Close()
		return record.Envelope{}, recordsErr
	}
	workerRecords.timeoutOffset = streamOffset

	// A fault record left by an earlier segment of this scratch directory is not this run's.
	if err := os.Remove(filepath.Join(durableDir, AdapterFaultFile)); err != nil && !os.IsNotExist(err) {
		logFile.Close()
		return record.Envelope{}, Internalf("clearing a prior adapter fault: %v", err)
	}
	errPath := filepath.Join(filepath.Dir(briefPath), "stream.err")
	if err := os.Remove(errPath); err != nil && !os.IsNotExist(err) {
		logFile.Close()
		return record.Envelope{}, Internalf("clearing prior stream.err: %v", err)
	}
	adapterPath, resolveErr := resolveExecAdapter(opts.BackendsDir, req.Backend, req.Command[0])
	if resolveErr != nil {
		logFile.Close()
		payload.StartedAt = now.UTC().Format(time.RFC3339)
		payload.FinishedAt = payload.StartedAt
		payload.State = StateFailedToStart
		payload.EndCause = EndFailedToStart
		stored, writeErr := writeTerminal(writeCtx, s, payload, now, "")
		if writeErr != nil {
			return record.Envelope{}, writeErr
		}
		return stored, resolveErr
	}
	// A command run records what it is about to start before the process exists, so a
	// start that fails still has its launch on record. If the record cannot be written the
	// command does not start, and the run ends as a failed start.
	if req.Backend == "command" {
		launch, lerr := BuildLaunch(LaunchInput{
			Argv:        cmdArgs,
			WorkingDir:  workDir,
			TimeLimitMS: int64(req.TimeoutMS),
			Env:         env,
			Placeholders: Placeholders{
				RunID: req.RunID, LaneDir: laneDir, ScratchDir: durableDir, ArtifactDir: artifactDir,
				RunTmpDir: runTmpDir, SpillDir: spillDir, ExecID: execID,
			},
		})
		if lerr == nil {
			lerr = WriteLaunchRecord(filepath.Join(durableDir, LaunchRecordFile), launch)
		}
		if lerr != nil {
			logFile.Close()
			payload.StartedAt = now.UTC().Format(time.RFC3339)
			payload.FinishedAt = payload.StartedAt
			payload.State = StateFailedToStart
			payload.EndCause = EndFailedToStart
			stored, writeErr := writeTerminal(writeCtx, s, payload, now, "")
			if writeErr != nil {
				return record.Envelope{}, writeErr
			}
			return stored, lerr
		}
	}
	// A wall is a bound on total run duration, and it exists only when the request names
	// one: 0 is an unbounded run, whose lane lease carries no expiry either
	// (`leased_until = NULL`, design D-RW1). The context is still cancellable, because a
	// stop has to reach the process group whether or not a clock would have.
	runCtx, cancel := ctx, context.CancelFunc(func() {})
	var wall *pauseableWall
	if req.TimeoutMS > 0 {
		runCtx, cancel, wall = newExecWallContext(ctx, time.Duration(req.TimeoutMS)*time.Millisecond, endingCapability, opts.WallContext)
	}
	defer cancel()
	if wall != nil {
		defer wall.stop()
	}
	cmd := exec.CommandContext(runCtx, adapterPath, cmdArgs[1:]...)
	cmd.Dir = workDir
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = env
	adapterCtx, adapterSpan := tlog.Start(ctx, tlog.RunAdapter, tlog.Info, "adapter", tlog.Str("run_id", req.RunID), tlog.Str("backend", req.Backend))
	adapterOutcome := "spawn-failed"
	defer func() { adapterSpan.End(adapterOutcome) }()
	if childEnv := tlog.EnvForChild(adapterCtx); len(childEnv) > 0 {
		cmd.Env = append(cmd.Env, childEnv...)
	}
	// The child leads its own process group, and the bound kills the group plus any
	// detached sessions carrying this execution's marker.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if req.Seat == triageSeatName {
		repoRoot := triageRepoRoot(root, env)
		traceDir := lookupEnvValue(env, "TILLR_TRACE_DIR")
		if traceDir != "" && !filepath.IsAbs(traceDir) {
			if absTrace, err := filepath.Abs(traceDir); err == nil {
				traceDir = absTrace
			}
		}
		storeDir := ""
		if s != nil && s.Path() != "" {
			absStore, err := filepath.Abs(s.Path())
			if err != nil {
				logFile.Close()
				return record.Envelope{}, Internalf("resolving triage store path %q: %v", s.Path(), err)
			}
			storeDir = filepath.Dir(absStore)
		}
		if _, err := prepareTriageExecCmd(cmd, adapterPath, cmdArgs[1:], repoRoot, root, laneDir, workDir, durableDir, traceDir, storeDir, triageAllocatedTmpDirs(spillDir, runTmpDir, ownRunTmpDir)...); err != nil {
			logFile.Close()
			return record.Envelope{}, err
		}
	}
	var nsStatus laneStatusPipe
	if req.Seat != triageSeatName && !nonLanding {
		nsStatus = confineLaneRun(cmd, root, artifactDir, filepath.Dir(errPath), workDir, durableDir, env, req.RunID)
	}
	if err := setChildSubreaper(); err != nil {
		logFile.Close()
		return record.Envelope{}, Internalf("setting child subreaper: %v", err)
	}
	bufferedEnvelope := IsBufferedEnvelopeBackend(req.Backend, req.Command[0])
	var initialHead string
	if bufferedEnvelope {
		initialHead = readWorktreeHead(workDir)
	}
	mark.preExisting = snapshotSelfChildren()
	// Stop the pauseable timer before every startup return; waitForPause also stops it
	// during normal execution, but a failed start never reaches that path.
	releaseReaper, startErr := startSubreaperCmd(cmd, mark.preExisting)
	if startErr == nil && nsStatus != nil {
		if err := nsStatus.waitStart(); err != nil {
			if errors.Is(err, errNSStatusClosed) && runCtx.Err() != nil {
				// The context ended after the child began running and killed the supervisor
				// before its "ok" was read: the run started and was cancelled, so fall
				// through to the normal wait path and record the signalled end.
			} else {
				_ = cmd.Wait()
				releaseReaper()
				startErr = err
			}
		}
	}
	if startErr != nil {
		releaseReaper()
		if nsStatus != nil {
			nsStatus.close()
		}
		logFile.Close()
		// There was no process, so the injected clock is the only clock there is.
		payload.StartedAt = now.UTC().Format(time.RFC3339)
		payload.FinishedAt = payload.StartedAt
		if errors.Is(startErr, context.DeadlineExceeded) || errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			// A run whose time limit passed while starting is still a completed run
			// that hit its bound, not a launch failure. Keeping the wall over cmd.Start
			// preserves the total-duration bound while recording the limit honestly.
			payload.State = StateTimedOut
			payload.EndCause = EndTimeLimit
			stored, writeErr := writeTerminal(writeCtx, s, payload, now, "")
			if writeErr != nil {
				return record.Envelope{}, writeErr
			}
			return stored, nil
		}
		payload.State = StateFailedToStart
		payload.EndCause = EndFailedToStart
		stored, writeErr := writeTerminal(writeCtx, s, payload, now, "")
		if writeErr != nil {
			return record.Envelope{}, writeErr
		}
		return stored, Externalf("starting %q: %v", req.Command[0], startErr)
	}
	if nsStatus != nil {
		defer nsStatus.close()
	}
	defer releaseReaper()
	// The worker started cleanly: record the hand-off from the run that held the lane
	// before this one, so a lane's children refusal can clear once the next node runs.
	if err := recordWorkerStarted(writeCtx, workerRecords, workerStarted{RunID: req.RunID, ItemID: req.ItemID, LaneID: laneID, EndedRunID: predecessorRunID}); err != nil {
		logFile.Close()
		return record.Envelope{}, Internalf("recording the %s event for %q: %v", WorkerStartedKind, req.RunID, err)
	}
	var note string
	startedAt := time.Now().UTC()
	heartbeatPath := ""
	traceDir := lookupEnvValue(cmd.Env, "TILLR_TRACE_DIR")
	if bufferedEnvelope && traceDir == "" && req.RunID != "" && repoRoot != "" {
		traceDir = filepath.Join(settings.EffectiveLoopDir(repoRoot), req.RunID)
	}
	if traceDir != "" {
		heartbeatPath = filepath.Join(traceDir, "proc-exec.jsonl")
	}
	monitor := &settledMonitor{
		log:                 logPath,
		stderr:              errPath,
		backendDir:          opts.BackendsDir,
		heartbeatPath:       heartbeatPath,
		heartbeatSignature:  progressFileSignatureAt(heartbeatPath),
		streamFreshnessOnly: opts.MaxIdleTimeout > 0 && bufferedEnvelope,
		adapter:             req.Command[0],
		backend:             req.Backend,
		durable:             durableDir,
		endingCapability:    endingCapability,
		wall:                wall,
		workDir:             workDir,
		pid:                 cmd.Process.Pid,
		bufferedEnvelope:    bufferedEnvelope,
		walled:              req.TimeoutMS > 0,
		lastHead:            initialHead,
		after:               opts.SettledAfter,
	}
	monitor.initBufferedLiveness()
	if monitor.after == nil {
		monitor.after = time.After
	}
	if req.Backend == "command" {
		monitor.disabled = true
	}
	monitor.records = func() error { return workerRecords.sample(writeCtx, false) }
	monitorPID := cmd.Process.Pid
	monitor.recorder = newActivityRecorder(logPath, errPath, func() (string, error) {
		readCPU := monitor.cpu
		if readCPU == nil {
			readCPU = groupCPU
		}
		return readCPU(monitorPID)
	}, func(at time.Time) error {
		return workerRecords.appendAt(writeCtx, ActivityKind, at, map[string]any{"run_id": req.RunID, "item_id": req.ItemID, "lane_id": req.LaneID})
	})
	monitor.recorder.reportErr = func(message string) error {
		return workerRecords.append(writeCtx, "run.observation-error", map[string]string{"run_id": req.RunID, "item_id": req.ItemID, "lane_id": req.LaneID, "error": message})
	}
	monitor.offset = streamOffset
	monitor.startOffset = streamOffset
	silenceTimeout := opts.SilenceTimeout
	if bufferedEnvelope {
		// A buffered-envelope dialect writes nothing to run.log until the run ends, so
		// byte-stream silence says nothing about liveness. Its wall timeout bounds it;
		// only the explicit agy idle heartbeat (MaxIdleTimeout) may end it earlier.
		silenceTimeout = -1
		if opts.MaxIdleTimeout > 0 {
			silenceTimeout = opts.MaxIdleTimeout
		}
	}
	monitor.silence = newSilenceWatchdog(silenceTimeout, opts.SilenceAfter, 0)
	if req.Backend != "command" {
		monitor.stallDetector = newToolCallStallDetector(opts.ToolCallStallThreshold)
	}
	waitStarted := time.Now()
	waitErr, paused, interrupted, pauseErr := waitForPause(runCtx, s, cmd, req.RunID, mark, pauseKind, pausePath, opts.PauseAfter, monitor, opts.PausePoll)
	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	tlog.Event(adapterCtx, tlog.RunProcessResult, tlog.Info, "run.process.result", tlog.Int("exit_code", exitCode), tlog.Str("outcome", adapterOutcome), tlog.DurMS("dur_ms", time.Since(waitStarted)))
	adapterOutcome = "exited"
	if paused {
		adapterOutcome = "paused"
	}
	// Wait reaps the worker, not its background children or detached sessions. End all
	// remaining marked processes before releasing the lane in the terminal write.
	_, teardownSpan := tlog.Start(adapterCtx, tlog.RunTeardown, tlog.Info, "end-processes", tlog.Str("run_id", req.RunID))
	cleanupErr := endRunProcesses(cmd.Process.Pid, mark)
	teardownOutcome := "ok"
	if cleanupErr != nil {
		teardownOutcome = "error"
	}
	discovered, remaining := 0, 0
	teardownSpan.End(teardownOutcome, tlog.Int("discovered", discovered), tlog.Int("remaining", remaining), tlog.DurMS("dur_ms", time.Since(waitStarted)))
	tlog.Event(adapterCtx, tlog.RunTeardown, tlog.Info, "run.teardown.result", tlog.Int("discovered", discovered), tlog.Int("remaining", remaining), tlog.DurMS("dur_ms", time.Since(waitStarted)))
	if cleanupErr != nil {
		logFile.Close()
		return record.Envelope{}, cleanupErr
	}
	releaseReaper()
	finishedAt := time.Now().UTC()
	logFile.Close()
	// The adapter's last line can arrive after the final sample; read it now.
	monitor.observeFault()
	if obsErr := monitor.observe(); obsErr != nil {
		if appendErr := workerRecords.append(writeCtx, "run.observation-error", map[string]string{
			"run_id":  req.RunID,
			"item_id": req.ItemID,
			"lane_id": laneID,
			"error":   obsErr.Error(),
		}); appendErr != nil && pauseErr == nil {
			pauseErr = Internalf("recording ending observation error: %v", appendErr)
		}
	} else if monitor.harnessEnded != "" && !paused && !monitor.silenceTimedOut && runCtx.Err() == nil {
		payload.EndingException = monitor.harnessEnded
	}
	if err := workerRecords.sample(writeCtx, true); err != nil && pauseErr == nil {
		pauseErr = Internalf("recording worker progress and sessions: %v", err)
	}

	switch {
	case paused:
		payload.State = StatePaused
		payload.EndCause = EndRestart
		notice := "Continue the same attempt after the restart, from where you stopped.\n"
		if interrupted {
			notice = InterruptedRestartNotice
			if pauseKind == PauseAtGap {
				notice += "The command was interrupted by a restart and may be run again.\n"
			}
		}
		if err := os.WriteFile(filepath.Join(durableDir, "pause-notice"), []byte(notice), 0600); err != nil {
			return record.Envelope{}, Internalf("writing restart notice: %v", err)
		}
		log, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			return record.Envelope{}, Internalf("opening run log for restart notice: %v", err)
		}
		if _, err := log.WriteString("\n" + notice); err != nil {
			_ = log.Close()
			return record.Envelope{}, Internalf("recording restart notice: %v", err)
		}
		if err := log.Close(); err != nil {
			return record.Envelope{}, Internalf("closing run log after restart notice: %v", err)
		}
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		// A timed-out run is a completed run: the utility ran and observed the bound.
		payload.State = StateTimedOut
		payload.EndCause = EndTimeLimit
	case monitor.wallTimedOut:
		payload.State = StateTimedOut
		payload.EndCause = EndTimeLimit
	case monitor.silenceTimedOut:
		// The parent output stream remained silent past the silence watchdog threshold.
		payload.State = StateTimedOut
		payload.EndCause = EndStreamSilence
	case monitor.fault != nil:
		// The adapter wrote its fault record and the runner ended the session. The worker
		// is not at fault, so the cause names the adapter and the exit is never 0.
		code := 1
		payload.State = StateExited
		payload.ExitCode = &code
		payload.EndCause = EndAdapterFault
		if detail, _ := monitor.fault["detail"].(string); strings.TrimSpace(detail) != "" {
			payload.AdapterFault = strings.TrimSpace(detail)
		} else if kind, _ := monitor.fault["kind"].(string); strings.TrimSpace(kind) != "" {
			payload.AdapterFault = strings.TrimSpace(kind)
		}
		fault := map[string]any{"run_id": req.RunID}
		for k, v := range monitor.fault {
			fault[k] = v
		}
		for key, v := range map[string]string{"item_id": req.ItemID, "lane_id": laneID, "backend": req.Backend, "node": req.Node} {
			if v != "" {
				fault[key] = v
			}
		}
		if err := workerRecords.append(writeCtx, AdapterFaultKind, fault); err != nil {
			return record.Envelope{}, Internalf("recording the adapter fault: %v", err)
		}
	case monitor.repeating != nil:
		// The harness or native stream detector ended the session because the model
		// kept repeating identical or cyclic tool calls.
		if monitor.stall != nil {
			stallPayload := map[string]any{
				"run_id":      req.RunID,
				"tool":        monitor.stall.Tool,
				"args":        monitor.stall.Args,
				"args_digest": monitor.stall.ArgsDigest,
				"streak":      monitor.stall.Streak,
				"action":      monitor.stall.Action,
				"shape":       monitor.stall.Shape,
				"threshold":   monitor.stall.Threshold,
			}
			if monitor.stall.Period > 0 {
				stallPayload["period"] = monitor.stall.Period
				stallPayload["repetitions"] = monitor.stall.Repetitions
			}
			for key, v := range map[string]string{"item_id": req.ItemID, "lane_id": laneID, "backend": req.Backend, "node": req.Node} {
				if v != "" {
					stallPayload[key] = v
				}
			}
			if err := workerRecords.append(writeCtx, ToolCallStallKind, stallPayload); err != nil {
				return record.Envelope{}, Internalf("recording tool-call stall: %v", err)
			}
		}
		code := cmd.ProcessState.ExitCode()
		payload.State = StateExited
		payload.ExitCode = &code
		payload.EndCause = EndRepeatingCall
		payload.RepeatingCall = monitor.repeating
	case monitor.deferredDelivery:
		// The Claude subprocess was stopped after tillr captured its deferred land
		// offer. Preserve the adapter's deferred-delivery exit contract (exit 4).
		tlog.Event(adapterCtx, tlog.RunOffer, tlog.Info, "run.offer.result", tlog.Str("offer_id", req.RunID), tlog.Str("outcome", "delayed"), tlog.Str("reason_code", "deferred-delivery"), tlog.Int64("store_seq", 0), tlog.DurMS("dur_ms", time.Since(waitStarted)))
		code := 4
		payload.State = StateExited
		payload.ExitCode = &code
		payload.EndCause = EndNormalExit
	case monitor.end != nil:
		code := cmd.ProcessState.ExitCode()
		payload.State = StateExited
		payload.ExitCode = &code
		payload.EndCause = EndSettledIdle
		payload.SettledAt = monitor.end.settledAt
		payload.HarnessEndedAt = monitor.end.endedAt
	case waitErr != nil:
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			return record.Envelope{}, Internalf("waiting for %q: %v", req.Command[0], waitErr)
		}
		code := exitErr.ExitCode()
		status, hasStatus := exitErr.Sys().(syscall.WaitStatus)
		var sig syscall.Signal
		switch {
		case hasStatus && status.Signaled():
			sig = status.Signal()
		case nsStatus != nil:
			if nsSig, ok := nsStatus.waitSignal(); ok {
				sig = syscall.Signal(nsSig)
				code = -1
			}
		}
		if sig == 0 && code > 128 && code < 128+65 {
			// An adapter forwards its harness's death as 128 plus the signal number.
			sig = syscall.Signal(code - 128)
		}
		payload.State = StateExited
		payload.ExitCode = &code
		payload.EndCause = EndNormalExit
		name := SignalName(sig)
		payload.Signal = name
		// Only an external SIGTERM or SIGINT is an interruption. Every other signal,
		// crash or SIGKILL, keeps normal-exit so a broken backend still counts against
		// itself; the Signal field says which one it was.
		if payload.EndingException == "" && (sig == syscall.SIGTERM || sig == syscall.SIGINT ||
			errors.Is(runCtx.Err(), context.Canceled)) {
			payload.EndCause = EndSignal
		}
	default:
		code := 0
		payload.EndCause = EndNormalExit
		payload.State = StateExited
		payload.ExitCode = &code
	}
	if monitor.providerError != "" && !monitor.parked && payload.State == StateExited &&
		(payload.EndCause == EndNormalExit || payload.EndCause == EndSettledIdle) {
		// The provider refused the last model request: whatever the adapter's exit, the
		// run has no answer, and the message says why.
		payload.EndCause = EndProviderError
		payload.ProviderError = monitor.providerError
		payload.SettledAt, payload.HarnessEndedAt = "", ""
		if payload.ExitCode == nil || *payload.ExitCode == 0 {
			code := 1
			payload.ExitCode = &code
		}
	}
	if monitor.loopRecovery != nil {
		payload.LoopRecovery = monitor.loopRecovery
	}
	if payload.ExitCode != nil && *payload.ExitCode != 0 {
		payload.StderrTail = readStderrTail(errPath)
	}
	payload.StartedAt = startedAt.Format(time.RFC3339)
	payload.FinishedAt = finishedAt.Format(time.RFC3339)
	rawHarness, harnessErr := os.ReadFile(harnessPath)
	if harnessErr == nil {
		payload.Harness = strings.TrimSpace(string(rawHarness))
	}
	// The spend is read after the process is done and before the record is written, so
	// the record that says how the run ended also says what it cost. A failed extraction
	// leaves the usage unknown and travels as a note, never as a run failure: a run that
	// produced a candidate must not be reported as an infrastructure failure because a
	// report could not be parsed.
	reportPath := filepath.Join(durableDir, "report.md")
	if err := os.Remove(reportPath); err != nil && !os.IsNotExist(err) {
		return record.Envelope{}, Internalf("clearing the prior extracted report: %v", err)
	}
	// Final accounting must survive every cancellation of the face. readSpend still
	// applies its own bounded timeout to this detached context.
	payload.Usage, note = readSpend(context.WithoutCancel(ctx), opts.BackendsDir, req.Command[0], req.Backend, durableDir, logPath, payload.ExitCode, spendOutputsDir(access, env), true)
	if payload.Usage != nil && payload.Usage.Details != nil && payload.Usage.Details.ScoutFallback {
		payload.ScoutFallback = true
	} else if _, err := os.Stat(filepath.Join(laneDir, "scout-fallback")); err == nil {
		payload.ScoutFallback = true
	} else if _, err := os.Stat(filepath.Join(durableDir, "scout-fallback")); err == nil {
		payload.ScoutFallback = true
	}
	// The children's spend rolls into the run's totals once, here, from the same merged
	// records the run.child-session events carry.
	payload.Usage = RollChildren(payload.Usage, workerRecords.childRollup(), workerRecords.recorded)
	payload.SpendNote = note
	if payload.State == StateExited && (payload.EndCause == EndNormalExit || payload.EndCause == EndSettledIdle) {
		if req.MaxTokens > 0 && payload.Usage != nil && payload.Usage.Tokens != nil && *payload.Usage.Tokens > req.MaxTokens {
			payload.EndCause = EndBudgetExhausted
			payload.SettledAt, payload.HarnessEndedAt = "", ""
		} else if rawEnding, err := os.ReadFile(filepath.Join(durableDir, EndingRecordFile)); err == nil {
			var se StatedEnding
			if json.Unmarshal(rawEnding, &se) == nil && strings.TrimSpace(se.Cause) == EndBudgetExhausted {
				payload.EndCause = EndBudgetExhausted
				payload.SettledAt, payload.HarnessEndedAt = "", ""
			}
		}
	}
	// The extracted report is run evidence, not the reusable lane's latest output.
	// Keep a pinned copy beside the run's log (outside scratch so it survives scratch
	// deletion) for settlement and history, and the conventional copy the lane driver
	// reads. Never attach a report left by a previous extraction.
	reportBody, reportErr := os.ReadFile(reportPath)
	if reportErr == nil {
		pinnedReportPath := filepath.Join(artifactDir, req.RunID+".report.md")
		if err := os.WriteFile(pinnedReportPath, reportBody, 0o644); err != nil {
			return record.Envelope{}, Internalf("writing the run report: %v", err)
		}
		payload.ArtifactRefs = append(payload.ArtifactRefs, ArtifactRef{Kind: "report", Ref: pinnedReportPath})
		if err := os.WriteFile(filepath.Join(artifactDir, "report.md"), reportBody, 0o644); err != nil {
			return record.Envelope{}, Internalf("writing the lane report: %v", err)
		}
	}
	rawExtSet, extSetErr := os.ReadFile(extSetPath)
	if extSetErr == nil {
		payload.ExtensionSet = strings.TrimSpace(string(rawExtSet))
	}
	endingCap, _ := ReadEndingCapability(opts.BackendsDir, req.Command[0])
	payload.StatedEnding = ResolveStatedEnding(StatedEndingInput{
		Backend:       req.Backend,
		Capability:    endingCap,
		DurableDir:    durableDir,
		State:         payload.State,
		EndCause:      payload.EndCause,
		ExitCode:      payload.ExitCode,
		ProviderError: payload.ProviderError,
		AdapterFault:  payload.AdapterFault,
		ReportBody:    string(reportBody),
	})
	_ = WriteStatedEnding(durableDir, payload.StatedEnding)
	stored, terminalErr := writeTerminal(writeCtx, s, payload, finishedAt, note)
	if terminalErr != nil {
		return stored, terminalErr
	}
	if s != nil {
		refused := preflightRefused(sideDutyDir, payload.State, payload.EndCause, payload.ExitCode) ||
			sessionIDCollisionLaunch(payload.State, payload.EndCause, payload.ExitCode, payload.StderrTail) ||
			wallTimedOut(payload.State, payload.EndCause, payload.ExitCode)
		if len(req.Command) > 0 {
			recordRunSideDuties(writeCtx, s, finishedAt, req.Backend, payload.State, sideDutyDir, payload.Usage, note, reportBody, harnessErr, extSetErr, refused, req.Command[0])
		} else {
			recordRunSideDuties(writeCtx, s, finishedAt, req.Backend, payload.State, sideDutyDir, payload.Usage, note, reportBody, harnessErr, extSetErr, refused)
		}
	}
	return stored, pauseErr
}

// withoutEnv answers env with every assignment to key removed, so the value appended after
// it is the only one the child sees. A later assignment does not overwrite an earlier one in
// the child — the first match wins — so removal is the only way to replace an inherited
// value.
func withoutEnv(env []string, key string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env))
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// SpendExtractorTimeout bounds the extractor: it reads a file the run already wrote, so a
// minute is generous, and an extractor that hangs must not hold a finished run's record
// hostage.
const SpendExtractorTimeout = 60 * time.Second

// resolveRunAccess answers a run's access: the request's own, else the staged access, else
// read-only for a triage seat or a read-only group and write otherwise.
func resolveRunAccess(req Request, artifactDir string) (string, error) {
	access := strings.TrimSpace(req.Access)
	if access != "" && access != AccessReadOnly && access != AccessWrite {
		return "", Usagef("run %q has invalid access %q: want %q or %q", req.RunID, access, AccessReadOnly, AccessWrite)
	}
	if access != "" {
		return access, nil
	}
	if req.Seat == triageSeatName {
		return AccessReadOnly, nil
	}
	stagedAccess, err := ReadAccess(artifactDir)
	if err != nil {
		return "", err
	}
	switch {
	case stagedAccess != "":
		return stagedAccess, nil
	case req.ReadOnlyGroup != "":
		return AccessReadOnly, nil
	}
	return AccessWrite, nil
}

// spendOutputsDir is the artifacts directory whose verdict.json the final spend extraction
// may read. Only a read-only run can settle on a judge verdict; a write run keeps its footer.
func spendOutputsDir(access string, env []string) string {
	if access != AccessReadOnly {
		return ""
	}
	return lookupEnvValue(env, "TILLR_OUTPUTS_DIR")
}

// readSpend runs the adapter's extractor over the run's log and answers the spend it
// reports, plus a note when the spend could not be read at all.
//
// The report header is the contract, and the extractor is the only thing that knows the
// adapter's stream dialect: `tokens` and `cost usd` are the two keys it copies. `unknown`
// in either is the report saying nobody measured it, which stays nil here — a zero would
// be a measurement this schema never made.
//
// The extractor is resolved from the adapter and not from the backend: a backend's name is a
// dispatch-time choice among invocations of one adapter (`pi-designer` runs the pi adapter
// on the design seat's model), so `<BackendsDir>/<backend>/extract-report` names a directory
// that does not exist and the spend would read unknown for every seated backend.
//
// The note is what makes a failed extraction visible without touching the run's outcome:
// the caller appends it as a run.usage event, so the log says the spend is missing and
// why, and the record says the spend is unknown. The extractor's own non-zero exit is not
// by itself a failure: exit 4 is "the report is incomplete", and an incomplete report
// still carries the header and still writes the file.
//
// outputsDir is the run's artifacts directory. The final extraction reads its verdict.json,
// so an exit-0 agy judge that omitted the RESULT footer still settles as submitted.
func readSpend(ctx context.Context, backendsDir, adapter, backend, laneDir, logPath string, exitCode *int, outputsDir string, final ...bool) (*Usage, string) {
	if backend == "command" {
		return nil, ""
	}
	if backendsDir == "" {
		return nil, "no backend extractor was configured"
	}
	extractor := extractorFor(backendsDir, adapter)
	if extractor == "" {
		return nil, "the adapter " + adapter + " names no directory to read a dialect from: the backend's spend is unknown"
	}
	if info, err := os.Stat(extractor); err != nil || info.IsDir() {
		return nil, "no extractor at " + extractor + ": the backend's spend is unknown"
	}
	// Give each extraction a fresh destination. A killed retry (or resume) whose
	// extractor writes nothing must not read the preceding attempt's lane report.
	reportDir, err := os.MkdirTemp(laneDir, "spend-")
	if err != nil {
		return nil, "creating a fresh spend report directory: " + err.Error()
	}
	reportPath := filepath.Join(reportDir, "report.md")
	exitText := "unknown"
	if exitCode != nil {
		exitText = strconv.Itoa(*exitCode)
	}
	extractCtx, cancel := context.WithTimeout(ctx, SpendExtractorTimeout)
	defer cancel()
	args := []string{"--backend", backend, "--exit-code", exitText, "--out", reportPath}
	// Only the final extraction reads the run-local offer; live probes still
	// determine whether the stream itself has ended.
	if len(final) != 0 && final[0] {
		offer := filepath.Join(laneDir, "landing-offer.json")
		if _, err := os.Stat(offer); err == nil || !os.IsNotExist(err) {
			args = append(args, "--landing-offer", offer)
		}
		if outputsDir != "" {
			args = append(args, "--verdict-file", filepath.Join(outputsDir, "verdict.json"))
		}
	}
	out, runErr := exec.CommandContext(extractCtx, extractor, append(args, logPath)...).CombinedOutput()
	body, readErr := os.ReadFile(reportPath)
	if readErr != nil {
		return nil, "the extractor wrote no report at " + reportPath + " (" + strings.TrimSpace(string(out)) + "): the backend's spend is unknown"
	}
	// Publish only this fresh extraction for the run's pinned report artifact.
	// Keep it even when spend parsing fails: the blocked result is independent
	// of whether the extractor measured usage.
	if err := os.WriteFile(filepath.Join(laneDir, "report.md"), body, 0o644); err != nil {
		return nil, "preserving the extracted report: " + err.Error()
	}
	usage, parseErr := parseSpend(string(body))
	if parseErr != nil {
		return nil, parseErr.Error()
	}
	if detailBody, err := os.ReadFile(reportPath + ".usage.json"); err == nil {
		var details *UsageDetails
		if err := json.Unmarshal(detailBody, &details); err != nil {
			return usage, "reading usage details: " + err.Error()
		}
		if details != nil {
			if usage == nil {
				usage = &Usage{}
			}
			usage.Details = details
			usage.ParentReadCalls = details.ParentReadCalls
			usage.ParentSearchBashCalls = details.ParentSearchBashCalls
		}
	} else if !os.IsNotExist(err) {
		return usage, "reading usage details: " + err.Error()
	}
	if runErr != nil && usage == nil {
		return nil, "the extractor answered " + runErr.Error() + " and its report carries no spend"
	}
	if usage == nil {
		return nil, "the backend report carries no spend measurement"
	}
	return usage, ""
}

// extractorFor answers the `extract-report` program for a run's adapter: the file beside the
// adapter, because the dialect belongs to the adapter and not to the backend's name.
//
// An absolute adapter carries its directory. A relative one is how a policy names it, from
// the repository root; the backends directory is the same tree's, so the adapter's own
// directory is the last component of the path it was named by — `tools/tillr-run/backends/pi`
// under `<repo>/tools/tillr-run/backends` is `<BackendsDir>/pi`. A backend's name never
// becomes a directory name, which is what makes `pi-designer` find the pi extractor.
//
// A bare adapter name answers "", because PATH is where that program is and no directory
// beside it is known; guessing one would be the same defect this function replaces.
func extractorFor(backendsDir, adapter string) string {
	dir := filepath.Dir(adapter)
	if !filepath.IsAbs(dir) {
		if dir == "." {
			return ""
		}
		dir = filepath.Join(backendsDir, filepath.Base(dir))
	}
	return filepath.Join(dir, "extract-report")
}

func resolveExecAdapter(backendsDir, backend, adapter string) (string, error) {
	if backendsDir == "" || backend == "command" || adapter == "" || filepath.IsAbs(adapter) || !strings.ContainsRune(adapter, filepath.Separator) {
		return adapter, nil
	}
	extractor := extractorFor(backendsDir, adapter)
	if extractor == "" {
		return adapter, nil
	}
	candidate := filepath.Join(filepath.Dir(extractor), filepath.Base(adapter))
	if abs, err := filepath.Abs(candidate); err == nil {
		candidate = abs
	}
	info, err := os.Stat(candidate)
	if err != nil {
		return "", Externalf("resolved adapter %q is missing: %v", candidate, err)
	}
	if info.IsDir() {
		return "", Externalf("resolved adapter %q is a directory", candidate)
	}
	return candidate, nil
}

// parseSpend reads the two spend keys of the report header, and nothing else: the header
// ends at the `---` rule, so a body that happens to say `tokens:` is not read as a header.
func parseSpend(report string) (*Usage, error) {
	head, _, _ := strings.Cut(report, "\n---\n")
	var (
		usage     *Usage
		sawTokens bool
		sawCost   bool
	)
	usage = &Usage{}
	for _, line := range strings.Split(head, "\n") {
		key, value, ok := strings.Cut(line, ": ")
		if !ok {
			continue
		}
		switch key {
		case "tokens":
			if value == "unknown" {
				continue
			}
			numText := strings.TrimSuffix(value, " (partial)")
			parsed, err := strconv.ParseInt(numText, 10, 64)
			if err != nil {
				return nil, Internalf("the report's token total %q is not a number: %v", value, err)
			}
			usage.Tokens, sawTokens = &parsed, true
		case "cost usd":
			if value == "unknown" {
				continue
			}
			parsed, err := strconv.ParseFloat(value, 64)
			if err != nil {
				return nil, Internalf("the report's cost %q is not a number: %v", value, err)
			}
			usage.CostUSD, sawCost = &parsed, true
		}
	}
	if !sawTokens && !sawCost {
		return nil, nil
	}
	return usage, nil
}

// checkRequest refuses a request the face cannot honour, before anything is created or
// written: a refused request leaves no lane directory, no row and no event.
func checkRequest(req Request) error {
	if req.RunID == "" {
		return Usagef("a run.request needs a run_id")
	}
	if req.ReadOnlyGroup != "" && (req.ItemID == "" || req.NodeID == "" || req.RunID == "." || req.RunID == ".." || strings.ContainsAny(req.RunID, "/\\")) {
		return Usagef("a read-only group needs an item, node and safe run id")
	}
	if req.Backend == "" {
		return Usagef("a run.request needs a backend: the adapter program that produced the run, named by staging rather than guessed from argv")
	}
	if len(req.Command) == 0 {
		return Usagef("a run.request needs a command: an argv array, never a shell string")
	}
	if filepath.IsAbs(req.WorkingDir) {
		return Usagef("working_dir %q is absolute: a run's working directory is relative to its lane directory, because a run that can write anywhere is not confined to a lane root", req.WorkingDir)
	}
	if req.TimeoutMS < 0 {
		// A wall of zero is a choice — the run is unbounded and its lane lease carries no
		// expiry (design D-RW1) — but a negative wall is only ever a mistake in staging.
		return Usagef("a run.request names timeout_ms %d: a wall is zero or more milliseconds, and 0 is an unbounded run", req.TimeoutMS)
	}
	if req.MaxTurns < 0 {
		return Usagef("a run.request names max_turns %d: max_turns must be zero or more", req.MaxTurns)
	}
	if req.MaxTokens < 0 {
		return Usagef("a run.request names max_tokens %d: max_tokens must be zero or more", req.MaxTokens)
	}
	if req.Attempt < 0 {
		return Usagef("a run.request names attempt %d: attempt must be zero (omitted) or a positive integer", req.Attempt)
	}
	if req.PostLandingAttempt < 0 {
		return Usagef("a run.request names post_landing_attempt %d: post_landing_attempt must be zero (omitted) or a positive integer", req.PostLandingAttempt)
	}
	if len(req.EnvRefs) > 0 {
		return Usagef("env_refs %v cannot be resolved: the substrate config loader that resolves them is SUB-2 (tools/tillr/config) and has not landed, and resolving them from this process's environment would be a silent divergence from design §5.6", req.EnvRefs)
	}
	return nil
}

// recordWorkerStarted appends run.worker-started once the worker has started cleanly. It waits
// out a busy store as the other startup and terminal writes do (waitBusy): a transient writer
// burst must not fail a worker that already started, which would hold the item on settle-failed.
func recordWorkerStarted(ctx context.Context, w *workerRecords, started workerStarted) error {
	return waitBusy(ctx, func() error { return appendWorkerStarted(ctx, w, started) })
}

// appendWorkerStarted is the single write of run.worker-started; tests replace it to meet a busy store.
var appendWorkerStarted = func(ctx context.Context, w *workerRecords, started workerStarted) error {
	return w.append(ctx, WorkerStartedKind, started)
}

// waitBusy retries op while the store is locked (SQLITE_BUSY / SQLITE_PROTOCOL),
// with no fixed number of tries, until op succeeds, returns a non-busy error, or ctx
// is cancelled.
func waitBusy(ctx context.Context, op func() error) error {
	wait := 50 * time.Millisecond
	const maxWait = 500 * time.Millisecond
	retries := 0
	for {
		err := op()
		if err == nil || !store.IsBusy(err) || ctx.Err() != nil {
			if retries > 0 {
				tlog.Event(ctx, tlog.Store, tlog.Info, "busy-retry-done", tlog.Int("retries", retries), tlog.ErrKind("err", err))
			}
			return err
		}
		retries++
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			tlog.Event(ctx, tlog.Store, tlog.Info, "busy-retry-cancelled", tlog.Int("retries", retries))
			return err
		case <-timer.C:
		}
		if wait < maxWait {
			wait *= 2
			if wait > maxWait {
				wait = maxWait
			}
		}
	}
}

// claimLane takes the lane for this run in one transaction, before the process exists.
//
// The transaction is the point: the lease and the record of the run's start commit
// together, so a lane is never leased by a run whose start nobody can read, and a
// refused claim leaves neither.
func claimLane(ctx context.Context, s *store.Store, req Request, laneID, sessionID string, startedAt time.Time) error {
	_, err := claimLaneWithExec(ctx, s, req, laneID, sessionID, "", "", startedAt, "", "")
	return err
}

// claimLaneWithExec claims the lane in one transaction and answers the run that held it
// straight before this one on a clean hand-off, or "" (see predecessorRunID).
func claimLaneWithExec(ctx context.Context, s *store.Store, req Request, laneID, sessionID, freshReason, resumeReason string, startedAt time.Time, execID, runTmpDir string) (string, error) {
	runnerPID := os.Getpid()
	runnerStart, _ := ProcessStart(runnerPID)
	route := req.Route()
	if req.Backend == "command" {
		route = ""
	}
	var predecessor string
	err := waitBusy(ctx, func() error {
		return s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			if _, predecessor, err = claimLeaseWithExec(ctx, tx, req, laneID, startedAt, execID, runTmpDir); err != nil {
				return err
			}
			if req.Resume {
				if _, err := tx.Exec(`DELETE FROM quota_pauses WHERE run_id = ?`, req.RunID); err != nil {
					return err
				}
				if err := appendResume(ctx, tx, req, laneID, sessionID, freshReason, resumeReason, startedAt); err != nil {
					return err
				}
			}
			var pidArg, startArg any
			if runnerStart != "" {
				pidArg, startArg = runnerPID, runnerStart
			}
			if _, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, route, seat, workflow, node, state, started_at, finished_at, artifact_refs, event_seq, runner_pid, runner_start)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, '[]', 0, ?, ?)
				 ON CONFLICT(run_id) DO UPDATE SET
				   item_id = excluded.item_id,
				   lane_id = excluded.lane_id,
				   backend = excluded.backend,
				   route = excluded.route,
				   seat = excluded.seat,
				   workflow = excluded.workflow,
				   node = excluded.node,
				   state = excluded.state,
				   exit_code = NULL,
				   end_cause = NULL,
				   started_at = excluded.started_at,
				   finished_at = 0,
				   event_seq = 0,
				   runner_pid = excluded.runner_pid,
				   runner_start = excluded.runner_start`,
				req.RunID, nullableText(req.ItemID), laneID, req.Backend, nullableText(route),
				nullableText(req.Seat), nullableText(req.Workflow), nullableText(req.effectiveNode()),
				StateRunning, startedAt.UnixMilli(), pidArg, startArg,
			); err != nil {
				return Internalf("recording running state for %q: %v", req.RunID, err)
			}
			return nil
		})
	})
	return predecessor, err
}

// resume is the run.resume event's payload: which run was continued, on which lane and
// backend, from which harness session, and when. It is the resume's own record — a new span
// on the same run rather than a new runs row — because a resumed attempt is one attempt
// continued: the run's row stays one row, and this event says the run has a second segment.
//
// It is appended in the claim's transaction, before the process exists, so a resume that is
// itself killed is still a recorded resume: the row would otherwise be the only evidence, and
// a row rewritten twice cannot say it was resumed at all.
type resume struct {
	// Request records a backend handoff so a replacement loop continues the current
	// command, not the command of the original segment.
	Request      *Request `json:"request,omitempty"`
	RunID        string   `json:"run_id"`
	ItemID       string   `json:"item_id,omitempty"`
	LaneID       string   `json:"lane_id"`
	Backend      string   `json:"backend"`
	SessionID    string   `json:"session_id"`
	FreshReason  string   `json:"fresh_reason,omitempty"`
	ResumeReason string   `json:"resume_reason,omitempty"`
	ResumedAt    string   `json:"resumed_at"`
}

// appendResume writes one run.resume event on the run it continues.
// Keep subsecond precision in the payload: readers distinguish executions from
// event replay even when the store's millisecond timestamps are identical.
func appendResume(ctx context.Context, tx *store.Tx, req Request, laneID, sessionID, freshReason, resumeReason string, at time.Time) error {
	body, err := json.Marshal(resume{
		Request:      &req,
		RunID:        req.RunID,
		ItemID:       req.ItemID,
		LaneID:       laneID,
		Backend:      req.Backend,
		SessionID:    sessionID,
		FreshReason:  freshReason,
		ResumeReason: resumeReason,
		ResumedAt:    at.UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		return Internalf("encoding the %s event for %q: %v", ResumeKind, req.RunID, err)
	}
	if _, err := tx.Append(event.Event{
		Kind:       ResumeKind,
		ObjectType: "run",
		ObjectID:   &req.RunID,
		Payload:    body,
		At:         at.UTC(),
	}); err != nil {
		return Internalf("appending the %s event for %q: %v", ResumeKind, req.RunID, err)
	}
	return nil
}

// writeTerminal records the terminal state in one transaction: the lane and run rows and
// the finish event commit together, so a reader never sees a run row without the events
// that describe it. The lane's release is part of that transaction (Apply writes it), so
// the record that says a run finished is the record that frees its lane.
func writeTerminal(ctx context.Context, s *store.Store, payload Record, at time.Time, usageNote string) (record.Envelope, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return record.Envelope{}, Internalf("encoding the run record: %v", err)
	}
	env := record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          RecordKind,
		ID:            "run-record-" + payload.RunID,
		Producer:      record.Producer{System: record.System, Utility: Utility, Version: Version},
		CreatedAt:     at.UTC(),
		Subject:       &record.Subject{Kind: "run", ID: payload.RunID},
		Payload:       body,
	}
	var stored record.Envelope
	err = waitBusy(ctx, func() error {
		return s.WriteTx(ctx, func(tx *store.Tx) error {
			// The usage event is appended first, so the row's event_seq still names the event
			// that last wrote it: Apply's finish event is the final write.
			if usageNote != "" {
				body, err := json.Marshal(map[string]string{"run_id": payload.RunID, "backend": payload.Backend, "error": usageNote})
				if err != nil {
					return Internalf("encoding the usage note for %q: %v", payload.RunID, err)
				}
				if _, err := tx.Append(event.Event{
					Kind:       UsageKind,
					ObjectType: "run",
					ObjectID:   &payload.RunID,
					Payload:    body,
					At:         at.UTC(),
				}); err != nil {
					return Internalf("appending the %s event: %v", UsageKind, err)
				}
			}
			var err error
			stored, err = Apply(ctx, tx, env)
			return err
		})
	})
	if err != nil {
		return record.Envelope{}, err
	}
	return stored, nil
}

// resolveCommandBrief resolves any relative `--brief` argument in command against
// workDir lexically (so `../brief.md` resolves to `<laneDir>/brief.md` even when
// workDir is a symlink to a warm-pool slot) and returns the effective command argv
// together with the absolute brief path. When command carries no `--brief`, the
// brief path defaults to `<artifactDir>/brief.md`.
func resolveCommandBrief(artifactDir, workDir string, command []string) ([]string, string) {
	for i := 1; i < len(command); i++ {
		arg := command[i]
		if arg == "--" {
			break
		}
		switch {
		case arg == "--brief" && i+1 < len(command):
			brief := command[i+1]
			if brief == "" {
				continue
			}
			if !filepath.IsAbs(brief) {
				brief = filepath.Join(workDir, brief)
				resolved := append([]string(nil), command...)
				resolved[i+1] = brief
				return resolved, brief
			}
			return command, brief
		case strings.HasPrefix(arg, "--brief="):
			brief := strings.TrimPrefix(arg, "--brief=")
			if brief == "" {
				continue
			}
			if !filepath.IsAbs(brief) {
				brief = filepath.Join(workDir, brief)
				resolved := append([]string(nil), command...)
				resolved[i] = "--brief=" + brief
				return resolved, brief
			}
			return command, brief
		}
	}
	return command, filepath.Join(artifactDir, "brief.md")
}

// streamErrPath answers where the adapter writes its harness's stderr (`stream.err`
// beside the brief). When the command passes `--brief`, that brief's directory owns
// `stream.err`; otherwise it sits in artifactDir.
func streamErrPath(artifactDir, workDir string, command []string) string {
	_, brief := resolveCommandBrief(artifactDir, workDir, command)
	return filepath.Join(filepath.Dir(brief), "stream.err")
}

// readStderrTail returns the last StderrTailBytes of path, trimmed to whole lines when
// truncated. A missing or empty file answers "".
func readStderrTail(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return ""
	}
	truncated := false
	if offset := info.Size() - StderrTailBytes; offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return ""
		}
		truncated = true
	}
	body, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	text := strings.ToValidUTF8(string(body), "")
	if truncated {
		if i := strings.IndexByte(text, '\n'); i >= 0 && i+1 < len(text) {
			text = text[i+1:]
		}
	}
	return strings.TrimSpace(text)
}

func statIsFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// callerDeployedPiAgentDir returns the deployed pi agent directory the caller states, or ""
// when it states none. It is read from the caller's environment only.
func callerDeployedPiAgentDir() string {
	if dir := os.Getenv("TILLR_DEPLOYED_PI_AGENT_DIR"); dir != "" {
		return dir
	}
	return os.Getenv("PI_CODING_AGENT_DIR")
}

// IsTillrRunExecutable reports whether base names a tillr-run binary, including
// content-hashed pack cache binaries (`tillr-run-<hash>` and `current-tillr-run-<hash>`).
func IsTillrRunExecutable(base string) bool {
	if base == "tillr-run" {
		return true
	}
	if strings.HasSuffix(base, ".test") {
		return false
	}
	if strings.HasPrefix(base, "tillr-run-") {
		return isHexDigest(strings.TrimPrefix(base, "tillr-run-"))
	}
	if strings.HasPrefix(base, "current-tillr-run-") {
		return isHexDigest(strings.TrimPrefix(base, "current-tillr-run-"))
	}
	return false
}

// ResolveTillrRunBin resolves the real tillr-run binary when TILLR_RUN_BIN is unset,
// checking exe itself, content-hashed or plain siblings beside exe, and PATH excluding
// any lane shim bin directory.
func ResolveTillrRunBin(exe, pathEnv string) string {
	if exe != "" {
		if IsTillrRunExecutable(filepath.Base(exe)) {
			return exe
		}
		if real, err := filepath.EvalSymlinks(exe); err == nil && IsTillrRunExecutable(filepath.Base(real)) {
			return real
		}
	}
	resolved, err := siblings.Resolve("", exe, "tillr-run", func(name string) (string, error) {
		return lookPathExcludingShims(name, pathEnv)
	})
	if err == nil && resolved != "" {
		return resolved
	}
	return ""
}

func lookPathExcludingShims(name, pathEnv string) (string, error) {
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" || isLaneShimBinDir(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}

func isLaneShimBinDir(dir string) bool {
	clean := filepath.Clean(dir)
	if filepath.Base(clean) != laneShimsBinName {
		return false
	}
	parent := filepath.Dir(clean)
	return filepath.Base(parent) == laneShimsDirName || statIsFile(filepath.Join(parent, laneShimsConfig))
}

func isHexDigest(s string) bool {
	if len(s) < 8 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// removeOwnLock unlinks the lock file at path only while the path still names the
// inode held through lockFile. A directory replaced mid-run may carry a lock of its
// own at the same path; that file is not ours to remove.
func removeOwnLock(lockFile *os.File, path string) {
	held, err := lockFile.Stat()
	if err != nil {
		return
	}
	if at, err := os.Lstat(path); err == nil && os.SameFile(held, at) {
		_ = os.Remove(path)
	}
}

// triageAllocatedTmpDirs lists the temp dirs this run allocated itself: its spill dir, and its run
// temp dir only when this run created that dir. An inherited TILLR_RUN_TMPDIR was not allocated by
// this run, so it never earns a writable carve-out inside a triage namespace.
func triageAllocatedTmpDirs(spillDir, runTmpDir string, ownRunTmpDir bool) []string {
	var out []string
	if spillDir != "" {
		out = append(out, spillDir)
	}
	if ownRunTmpDir && runTmpDir != "" {
		out = append(out, runTmpDir)
	}
	return out
}
