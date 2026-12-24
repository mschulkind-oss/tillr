package restart

// Package restart is the restart protocol both long-running roles share: a request is a
// store fact addressed to a role, an answer is another fact naming the request and both
// builds, and the newest request is the only one that is acted on.
// Architecture and invariants: docs/reference/tillr-restart.md
// It is a package of its own,
// with no dependency on the drain package, because the observatory server imports it and
// must not pull in the loop. The loop's own steps (what it stops starting, when it
// replaces itself) are in drain/restart.go.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

const owner = "drain"

const (
	// RequestKind and AnswerKind are the two events. Both are keyed by the
	// request's id, with object type "restart".
	RequestKind       = "drain.restart-request"
	AnswerKind        = "drain.restart-answer"
	restartObjectType = "restart"

	// RoleDrain and RoleView are the roles a request is addressed to.
	RoleDrain = "drain"
	RoleView  = "view"

	AnswerRestarted      = "restarted"
	AnswerAlreadyCurrent = "already-current"
	AnswerRefused        = "refused"
	AnswerSuperseded     = "superseded"

	// RequestEnv and FromEnv carry a restart across the in-place exec: the
	// replacement answers the request, because only it knows the build it now runs.
	RequestEnv = "TILLR_RESTART_REQUEST"
	// LauncherEnv names the pack launcher that started the process; LauncherResolveEnv
	// makes that launcher print its current binary instead of running it.
	LauncherEnv        = "TILLR_LAUNCHER"
	LauncherResolveEnv = "TILLR_LAUNCHER_RESOLVE"
	FromEnv            = "TILLR_RESTART_FROM"
	// ScenarioRunEnv carries the admitting scenario run ID across exec.
	ScenarioRunEnv = "TILLR_SCENARIO_RUN"
	// ScenarioAdmittedKind records that a drain binary digest passed the scenario suite.
	ScenarioAdmittedKind = "drain.scenario-admitted"
)

// Request is one request to replace a role's process.
type Request struct {
	ID   string    `json:"id"`
	Role string    `json:"role"`
	By   string    `json:"by,omitempty"`
	Why  string    `json:"why,omitempty"`
	At   time.Time `json:"at"`
	// RequestedBy, RunID, Reason and CandidateDigest are set by a mechanic request:
	// who asked, the mechanic run, the words, and the sha256 of the binary it wants run.
	RequestedBy     string `json:"requested_by,omitempty"`
	RunID           string `json:"run_id,omitempty"`
	Reason          string `json:"reason,omitempty"`
	CandidateDigest string `json:"candidate_binary_digest,omitempty"`
	// OldestPendingID is the oldest request still unanswered for Role when this request
	// was filed (this request's own ID when none was), so one stalled restart stretch
	// keeps one identity for the drain-restart-unanswered rule.
	OldestPendingID string `json:"oldest_pending_id"`
}

// Answer is the one event that settles a request.
type Answer struct {
	RequestID   string    `json:"request_id"`
	Role        string    `json:"role"`
	Answer      string    `json:"answer"`
	FromBuild   string    `json:"from_build"`
	ToBuild     string    `json:"to_build"`
	ToDigest    string    `json:"to_digest,omitempty"`
	ScenarioRun string    `json:"scenario_run,omitempty"`
	Detail      string    `json:"detail,omitempty"`
	At          time.Time `json:"at"`
	// OldestPendingID is the oldest request still unanswered for Role after this answer,
	// omitted when none remains.
	OldestPendingID string `json:"oldest_pending_id,omitempty"`
}

func init() {
	for _, kind := range []string{RequestKind, AnswerKind, BuildKind, ScenarioAdmittedKind} {
		if err := event.Register(kind, owner); err != nil {
			panic(err)
		}
	}
}

func validRole(role string) error {
	if role != RoleDrain && role != RoleView {
		return fmt.Errorf("a restart is addressed to %q or %q, not %q", RoleDrain, RoleView, role)
	}
	return nil
}

// File writes one request for role and returns it. It needs no running loop: the
// next process of that role answers it at startup.
func File(ctx context.Context, storePath, role string, at time.Time) (Request, error) {
	return FileWithOptions(ctx, storePath, role, at)
}

// FileWithOptions is File with optional store.OpenOption values (used by tests to
// control SQLite busy timeouts without changing production defaults).
func FileWithOptions(ctx context.Context, storePath, role string, at time.Time, opts ...store.OpenOption) (Request, error) {
	return FileWithReason(ctx, storePath, role, "", "", at, opts...)
}

// FileWithReason writes one request for role with who asked (by) and why, and returns it.
// It needs no running loop: the next process of that role answers it at startup.
func FileWithReason(ctx context.Context, storePath, role, by, why string, at time.Time, opts ...store.OpenOption) (Request, error) {
	return FileRequest(ctx, storePath, Request{Role: role, By: by, Why: why}, at, opts...)
}

// FileRequest writes template as one request: its ID and time are minted here, and its
// other fields are kept as given.
func FileRequest(ctx context.Context, storePath string, template Request, at time.Time, opts ...store.OpenOption) (Request, error) {
	role := template.Role
	if err := validRole(role); err != nil {
		return Request{}, err
	}
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return Request{}, fmt.Errorf("minting a restart id: %v", err)
	}
	request := template
	request.ID = fmt.Sprintf("restart-%s-%d-%x", role, at.UnixMilli(), suffix)
	request.At = at.UTC()
	// The caller can already be the replacement build, while the old loop is
	// still writing. Filing a request must never migrate its store.
	s, err := store.Open(ctx, storePath, false, opts...)
	if err != nil {
		return Request{}, err
	}
	defer s.Close()
	if err := checkSchemaVersion(s, storePath); err != nil {
		return Request{}, err
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		state, err := ReadState(tx.Reader(), role)
		if err != nil {
			return err
		}
		request.OldestPendingID = request.ID
		if len(state.Pending) > 0 {
			request.OldestPendingID = state.Pending[0].ID
		}
		body, err := json.Marshal(request)
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{Kind: RequestKind, ObjectType: restartObjectType, ObjectID: &request.ID, Payload: body, At: request.At})
		return err
	})
	if err != nil {
		return Request{}, fmt.Errorf("recording the restart request: %w", err)
	}
	return request, nil
}

// State is what the store says about one role's requests.
type State struct {
	// Pending are the role's unanswered requests, oldest first. The last is the newest.
	Pending []Request
	// Latest is the answer to the role's most recent answered request, nil before any.
	Latest *Answer
	// LatestRestarted is the most recent `restarted` answer: the roll this role's running
	// build may still owe work for (Restarter.Owing).
	LatestRestarted *Answer
}

// ReadState reads one role's requests and answers from the event log.
func ReadState(r *store.Reader, role string) (State, error) {
	rows, err := r.Query(`SELECT kind, payload FROM events WHERE kind IN (?, ?) ORDER BY seq`, RequestKind, AnswerKind)
	if err != nil {
		return State{}, err
	}
	defer rows.Close()
	state := State{}
	var requests []Request
	answered := map[string]bool{}
	for rows.Next() {
		var kind string
		var payload []byte
		if err := rows.Scan(&kind, &payload); err != nil {
			return State{}, err
		}
		switch kind {
		case RequestKind:
			var request Request
			if err := json.Unmarshal(payload, &request); err != nil {
				return State{}, err
			}
			if request.Role == role {
				requests = append(requests, request)
			}
		case AnswerKind:
			var answer Answer
			if err := json.Unmarshal(payload, &answer); err != nil {
				return State{}, err
			}
			if answer.Role == role {
				answered[answer.RequestID] = true
				a := answer
				state.Latest = &a
				if answer.Answer == AnswerRestarted {
					state.LatestRestarted = &a
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return State{}, err
	}
	for _, request := range requests {
		if !answered[request.ID] {
			state.Pending = append(state.Pending, request)
		}
	}
	return state, nil
}

// PendingAfterBuild returns the newest unanswered restart request for role filed after the
// latest drain.build-started event for role (or after seq 0 when no build has been published).
func PendingAfterBuild(r *store.Reader, role string) (Request, bool, error) {
	var lastBuildSeq int64
	if err := r.QueryRow(
		`SELECT COALESCE(MAX(seq), 0) FROM events WHERE kind = ? AND json_extract(payload, '$.role') = ?`,
		BuildKind, role,
	).Scan(&lastBuildSeq); err != nil {
		return Request{}, false, err
	}
	rows, err := r.Query(`SELECT seq, kind, payload FROM events WHERE kind IN (?, ?) ORDER BY seq`, RequestKind, AnswerKind)
	if err != nil {
		return Request{}, false, err
	}
	defer rows.Close()
	type seqRequest struct {
		seq int64
		req Request
	}
	var requests []seqRequest
	answered := map[string]bool{}
	for rows.Next() {
		var seq int64
		var kind string
		var payload []byte
		if err := rows.Scan(&seq, &kind, &payload); err != nil {
			return Request{}, false, err
		}
		switch kind {
		case RequestKind:
			var req Request
			if err := json.Unmarshal(payload, &req); err != nil {
				return Request{}, false, err
			}
			if req.Role == role && seq > lastBuildSeq {
				requests = append(requests, seqRequest{seq: seq, req: req})
			}
		case AnswerKind:
			var ans Answer
			if err := json.Unmarshal(payload, &ans); err != nil {
				return Request{}, false, err
			}
			if ans.Role == role {
				answered[ans.RequestID] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return Request{}, false, err
	}
	for i := len(requests) - 1; i >= 0; i-- {
		if !answered[requests[i].req.ID] {
			return requests[i].req, true, nil
		}
	}
	return Request{}, false, nil
}

// checkSchemaVersion permits an events-only restart handoff against a store the
// running older binary has not migrated yet. These paths must never migrate it;
// the replacement loop does that at startup.
func checkSchemaVersion(s *store.Store, path string) error {
	version, err := s.SchemaVersion()
	if err != nil {
		return fmt.Errorf("the store %s: %w", path, err)
	}
	if version < 1 {
		return fmt.Errorf("the store %s: schema version %d is older than supported schema version 1", path, version)
	}
	if version > store.SchemaVersion {
		return fmt.Errorf("the store %s: schema version %d is newer than binary schema version %d", path, version, store.SchemaVersion)
	}
	return nil
}

// ReadAnswers answers the latest answer of each role that has one.
func ReadAnswers(ctx context.Context, storePath string) (map[string]Answer, error) {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	if err := checkSchemaVersion(s, storePath); err != nil {
		return nil, err
	}
	out := map[string]Answer{}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		for _, role := range []string{RoleDrain, RoleView} {
			state, err := ReadState(r, role)
			if err != nil {
				return err
			}
			if state.Latest != nil {
				out[role] = *state.Latest
			}
		}
		return nil
	})
	return out, err
}

// AwaitAnswer blocks until request id is answered and returns the answer.
func AwaitAnswer(ctx context.Context, storePath, id string, poll time.Duration) (Answer, error) {
	for {
		answer, err := readAnswer(ctx, storePath, id)
		if err != nil || answer != nil {
			if answer == nil {
				return Answer{}, err
			}
			return *answer, err
		}
		select {
		case <-ctx.Done():
			return Answer{}, ctx.Err()
		case <-time.After(poll):
		}
	}
}

func readAnswer(ctx context.Context, storePath, id string) (*Answer, error) {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	if err := checkSchemaVersion(s, storePath); err != nil {
		return nil, err
	}
	var found *Answer
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var payload []byte
		err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_id = ? ORDER BY seq DESC LIMIT 1`, AnswerKind, id).Scan(&payload)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var answer Answer
		if err := json.Unmarshal(payload, &answer); err != nil {
			return err
		}
		found = &answer
		return nil
	})
	return found, err
}

// String is the line `--wait` prints.
func (a Answer) String() string {
	line := fmt.Sprintf("%s: %s from %s to %s", a.RequestID, a.Answer, a.FromBuild, a.ToBuild)
	if a.Detail != "" {
		line += ": " + a.Detail
	}
	return line
}

// Build names the build a process runs: the one line it prints and the digest that tells
// two builds apart.
type Build struct {
	Line   string
	Digest string
}

// Restarter is one role's side of the protocol. The loop and the observatory server each
// build one around their own running build and their own binary on disk.
type Restarter struct {
	Store string
	Role  string
	// Running is the build this process runs; Executable is where its binary lives now.
	Running    Build
	Executable string
	// Disk reads the digest of the binary at a path.
	Disk func(path string) string
	// Candidate names the binary a restart would run now. A program started by a pack
	// launcher runs from an immutable cache file that can never name its successor, so the
	// launcher, the stable entry point, is asked (LauncherCandidate). Nil means Executable.
	Candidate          func(ctx context.Context) (string, error)
	pinned             string
	checkedDigest      string
	checkedScenarioRun string
	// Check runs the binary on disk with the process's own arguments and --check. Its error
	// message is the one line a refusal records.
	Check func(ctx context.Context, executable string) error
	// ScenarioCheck, when non-nil, verifies or runs the scenario suite for a candidate
	// binary that does not yet have a recorded admission in the store, returning the
	// admitting scenario run ID on success.
	ScenarioCheck func(ctx context.Context, executable, digest string) (string, error)
	Now           func() time.Time
	// GetEnv reads the carried restart request and origin build; nil reads the process
	// environment. Unsetenv clears them after adoption; with a non-nil GetEnv it is the only
	// clearing done, so the process environment is never touched.
	GetEnv   func(string) string
	Unsetenv func(string) error
}

// NewRestarter constructs a Restarter, refusing to build one without a Check callback.
func NewRestarter(rs Restarter) (*Restarter, error) {
	if rs.Check == nil {
		return nil, errors.New("restarter requires a Check callback")
	}
	copy := rs
	return &copy, nil
}

func (rs *Restarter) now() time.Time {
	if rs.Now != nil {
		return rs.Now().UTC()
	}
	return time.Now().UTC()
}

// Pending reports whether this role has an unanswered request.
func (rs *Restarter) Pending(ctx context.Context) (bool, error) {
	s, err := store.OpenRead(ctx, rs.Store)
	if err != nil {
		return false, err
	}
	defer s.Close()
	pending := false
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		state, err := ReadState(r, rs.Role)
		pending = len(state.Pending) > 0
		return err
	})
	return pending, err
}

// Record writes one answer; the roll's own steps and tests use it.
func (rs *Restarter) Record(ctx context.Context, answer Answer) error { return rs.record(ctx, answer) }

func (rs *Restarter) record(ctx context.Context, answer Answer) error {
	answer.Role = rs.Role
	answer.At = rs.now()
	// A refusal may be reporting a migration that could not commit.
	s, err := store.Open(ctx, rs.Store, false)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		// The oldest request still unanswered once this answer lands, read in the same
		// write transaction so concurrent writers cannot reorder it.
		state, err := ReadState(tx.Reader(), rs.Role)
		if err != nil {
			return err
		}
		answer.OldestPendingID = ""
		for _, p := range state.Pending {
			if p.ID != answer.RequestID {
				answer.OldestPendingID = p.ID
				break
			}
		}
		body, err := json.Marshal(answer)
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{Kind: AnswerKind, ObjectType: restartObjectType, ObjectID: &answer.RequestID, Payload: body, At: answer.At})
		return err
	})
}

// Settle answers every pending request that does not need the process replaced and reports
// the newest one that does. Older requests are answered `superseded`; a binary identical to
// the running one answers `already-current`; a binary that fails its check answers
// `refused` with the check's message. The caller replaces itself only when replace is true,
// and the replacement answers `restarted` (Adopt), so a failed exec leaves nothing wrongly
// answered.
func (rs *Restarter) Settle(ctx context.Context) (request Request, replace bool, err error) {
	if rs.Check == nil {
		return Request{}, false, errors.New("restarter requires a Check callback")
	}
	for {
		state, err := rs.state(ctx)
		if err != nil || len(state.Pending) == 0 {
			return Request{}, false, err
		}
		from := rs.Running.Line
		newest := state.Pending[len(state.Pending)-1]
		for _, older := range state.Pending[:len(state.Pending)-1] {
			if err := rs.record(ctx, Answer{RequestID: older.ID, Answer: AnswerSuperseded, FromBuild: from, ToBuild: from, Detail: "superseded by " + newest.ID}); err != nil {
				return Request{}, false, err
			}
		}
		candidate := rs.Executable
		if rs.Candidate != nil {
			var cerr error
			if candidate, cerr = rs.Candidate(ctx); cerr != nil {
				return newest, false, rs.record(ctx, Answer{RequestID: newest.ID, Answer: AnswerRefused, FromBuild: from, ToBuild: "unresolved", Detail: oneLine(cerr.Error())})
			}
		}
		resolved, resolveErr := filepath.EvalSymlinks(candidate)
		if resolveErr != nil {
			return newest, false, rs.Refuse(ctx, newest, resolveErr.Error())
		}
		candidate = resolved
		rs.pinned = candidate
		disk := rs.Disk(candidate)
		rs.checkedDigest = disk
		var answer *Answer
		switch {
		case disk == "":
			answer = &Answer{RequestID: newest.ID, Answer: AnswerRefused, FromBuild: from, ToBuild: "unreadable", Detail: "cannot read the binary at " + candidate}
		case disk == rs.Running.Digest:
			answer = &Answer{RequestID: newest.ID, Answer: AnswerAlreadyCurrent, FromBuild: from, ToBuild: from}
		default:
			if checkErr := rs.Check(ctx, candidate); checkErr != nil {
				answer = &Answer{RequestID: newest.ID, Answer: AnswerRefused, FromBuild: from, ToBuild: "digest " + shortDigest(disk), Detail: oneLine(checkErr.Error())}
			} else if scenRun, admErr := rs.admitScenario(ctx, candidate, disk); admErr != nil {
				answer = &Answer{RequestID: newest.ID, Answer: AnswerRefused, FromBuild: from, ToBuild: "digest " + shortDigest(disk), Detail: oneLine(admErr.Error())}
			} else {
				rs.checkedScenarioRun = scenRun
			}
		}
		// A newer request that arrived while the binary was being read or checked makes
		// this selection stale: it is answered superseded, and the newest is judged afresh.
		if latest, err := rs.newest(ctx); err != nil {
			return Request{}, false, err
		} else if latest.ID != newest.ID {
			continue
		}
		if answer != nil {
			return newest, false, rs.record(ctx, *answer)
		}
		return newest, true, nil
	}
}

func (rs *Restarter) state(ctx context.Context) (State, error) {
	s, err := store.OpenRead(ctx, rs.Store)
	if err != nil {
		return State{}, err
	}
	defer s.Close()
	var state State
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		state, err = ReadState(r, rs.Role)
		return err
	})
	return state, err
}

// newest is the newest unanswered request, or the zero Request when none is pending.
func (rs *Restarter) newest(ctx context.Context) (Request, error) {
	state, err := rs.state(ctx)
	if err != nil || len(state.Pending) == 0 {
		return Request{}, err
	}
	return state.Pending[len(state.Pending)-1], nil
}

// ErrSuperseded is what Replace answers when a newer request arrived after Settle chose
// the one being replaced for: the caller settles again instead of executing.
var ErrSuperseded = fmt.Errorf("a newer restart request arrived")

// Owing reports whether this process is the build of the role's latest accepted restart.
// A roll's obligations (pausing every run from an older build) are then recoverable from
// the request and answer facts alone, so a supervisor that died before asking for them
// all, and was started again, still owes them. Nothing restarts because of it.
func (rs *Restarter) Owing(ctx context.Context) (bool, error) {
	state, err := rs.state(ctx)
	if err != nil {
		return false, err
	}
	if state.LatestRestarted == nil {
		return false, nil
	}
	if state.LatestRestarted.ToDigest == "" {
		return false, fmt.Errorf("restart answer %s has no to_digest", state.LatestRestarted.RequestID)
	}
	return state.LatestRestarted.ToDigest == rs.Running.Digest, nil
}

// Refuse answers a request refused after Settle said to replace, when the exec itself failed.
func (rs *Restarter) Refuse(ctx context.Context, request Request, detail string) error {
	return rs.record(ctx, Answer{RequestID: request.ID, Answer: AnswerRefused, FromBuild: rs.Running.Line, ToBuild: "digest " + shortDigest(rs.Disk(rs.pinnedPath())), Detail: oneLine(detail)})
}

// Adopt is the replacement's first act: when the environment names a request this process
// was started to answer, it records `restarted` naming both builds and clears the
// environment so nothing it launches inherits the request. It reports whether it adopted.
func (rs *Restarter) Adopt(ctx context.Context) (bool, error) {
	getenv := os.Getenv
	unset := os.Unsetenv
	if rs.GetEnv != nil {
		getenv, unset = rs.GetEnv, rs.Unsetenv
	}
	id := getenv(RequestEnv)
	if id == "" {
		return false, nil
	}
	from := getenv(FromEnv)
	scenarioRun := getenv(ScenarioRunEnv)
	if unset != nil {
		unset(RequestEnv)
		unset(FromEnv)
		unset(ScenarioRunEnv)
	}
	return true, rs.record(ctx, Answer{RequestID: id, Answer: AnswerRestarted, FromBuild: from, ToBuild: rs.Running.Line, ToDigest: rs.Running.Digest, ScenarioRun: scenarioRun})
}

func (rs *Restarter) pinnedPath() string {
	if rs.pinned != "" {
		return rs.pinned
	}
	return rs.Executable
}

// Replace execs the pinned binary over this process: the same process id and arguments.
// It refuses with ErrSuperseded when a newer request has arrived since Settle chose.
func (rs *Restarter) Replace(ctx context.Context, request Request, argv []string, exec func(string, []string, []string) error) error {
	if rs.Check == nil {
		return errors.New("restarter requires a Check callback")
	}
	if exec == nil {
		exec = syscall.Exec
	}
	if latest, err := rs.newest(ctx); err != nil {
		return err
	} else if latest.ID != request.ID {
		return ErrSuperseded
	}
	// A rename after --check invalidates the check, even at an immutable-looking path.
	for rs.Disk(rs.pinnedPath()) != rs.checkedDigest {
		rs.checkedDigest = rs.Disk(rs.pinnedPath())
		if rs.checkedDigest == "" {
			return fmt.Errorf("cannot read the binary at %s", rs.pinnedPath())
		}
		if err := rs.Check(ctx, rs.pinnedPath()); err != nil {
			return err
		}
		if scenRun, err := rs.admitScenario(ctx, rs.pinnedPath(), rs.checkedDigest); err != nil {
			return err
		} else {
			rs.checkedScenarioRun = scenRun
		}
		if latest, err := rs.newest(ctx); err != nil {
			return err
		} else if latest.ID != request.ID {
			return ErrSuperseded
		}
	}
	env := subprocenv.FromHost().WithStrip(RequestEnv, FromEnv, ScenarioRunEnv).
		WithSet(RequestEnv, request.ID).WithSet(FromEnv, rs.Running.Line)
	if rs.checkedScenarioRun != "" {
		env = env.WithSet(ScenarioRunEnv, rs.checkedScenarioRun)
	}
	return exec(rs.pinnedPath(), argv, env.Build())
}

func shortDigest(d string) string {
	if len(d) > 12 {
		return d[:12]
	}
	return d
}

func oneLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return "check failed"
}

// FileDigest is the SHA-256 of one file, empty when it cannot be read: the identity two
// builds of one program are told apart by when no launcher names them.
func FileDigest(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return ""
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// InvokedExecutable returns the path this process was invoked by, un-dereferenced, when it
// names the same file as selfExe (the symlink-resolved path the kernel reports); otherwise
// selfExe. A <prefix>/bin/tillr-drain symlink into Cellar/tillr/<ver>/bin is repointed by an
// upgrade, so restarting from the invoked path finds the new build where selfExe would pin
// the old one. args0 is made absolute with filepath.Abs, or found with lookPath when it has
// no separator; call it once at startup, before the working directory can change.
func InvokedExecutable(args0, selfExe string, lookPath func(string) (string, error)) string {
	if args0 == "" || selfExe == "" {
		return selfExe
	}
	invoked := args0
	if !strings.ContainsRune(args0, filepath.Separator) {
		if lookPath == nil {
			return selfExe
		}
		found, err := lookPath(args0)
		if err != nil {
			return selfExe
		}
		invoked = found
	}
	invoked, err := filepath.Abs(invoked)
	if err != nil {
		return selfExe
	}
	got, err := filepath.EvalSymlinks(invoked)
	if err != nil {
		return selfExe
	}
	want, err := filepath.EvalSymlinks(selfExe)
	if err != nil || got != want {
		return selfExe
	}
	return invoked
}

// LauncherCandidate resolves the binary a restart would run now. When the process was
// started by a pack launcher (TILLR_LAUNCHER) the launcher is asked, with
// TILLR_LAUNCHER_RESOLVE=1, which cached binary is current; otherwise the fallback path
// is the candidate. A launcher that cannot answer is an error, never a silent fallback to
// the immutable file this process runs from.
func LauncherCandidate(fallback string) func(ctx context.Context) (string, error) {
	return LauncherCandidateWith(fallback, nil)
}

// LauncherCandidateWith is LauncherCandidate reading TILLR_LAUNCHER through getEnv; nil
// reads the process environment.
func LauncherCandidateWith(fallback string, getEnv func(string) string) func(ctx context.Context) (string, error) {
	if getEnv == nil {
		getEnv = os.Getenv
	}
	return func(ctx context.Context) (string, error) {
		launcher := getEnv(LauncherEnv)
		if launcher == "" {
			return fallback, nil
		}
		cmd := exec.CommandContext(ctx, launcher)
		subprocenv.FromHost().WithStrip(LauncherResolveEnv).WithSet(LauncherResolveEnv, "1").Apply(cmd)
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("the launcher %s could not name the current build: %v", launcher, err)
		}
		path := oneLine(string(out))
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", fmt.Errorf("the launcher %s named %s: %v", launcher, path, err)
		}
		return resolved, nil
	}
}

// PathCandidateWith is the candidate a drain restart runs when it is settled: the
// tillr-drain that lookPath finds on PATH at that moment. A successful PATH lookup is
// authoritative, so a build installed ahead on PATH after this process started (for example
// ~/.yolo/bin/live/tillr-drain after a yolo pack upgrade) is the one adopted, even when
// TILLR_LAUNCHER names the running build. Only when PATH has no tillr-drain does the restart
// fall back to the launcher (LauncherCandidateWith) and then to fallback, the running
// executable. A nil lookPath uses exec.LookPath.
func PathCandidateWith(fallback string, lookPath func(string) (string, error), getEnv func(string) string) func(ctx context.Context) (string, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return func(ctx context.Context) (string, error) {
		if found, err := lookPath("tillr-drain"); err == nil && found != "" {
			if abs, err := filepath.Abs(found); err == nil {
				return abs, nil
			}
		}
		return LauncherCandidateWith(fallback, getEnv)(ctx)
	}
}

// BuildKind is the event a long-running process writes when it starts or adopts a restart:
// the build it is running, keyed by role. It is what the observatory's header reads for the
// running build of a role, because a terminal loop result exists only after the process
// stops, and an exec'd loop never writes the one its predecessor would have.
const BuildKind = "drain.build-started"

// BuildFact is the payload of BuildKind.
type BuildFact struct {
	Role       string    `json:"role"`
	Revision   string    `json:"revision"`
	Time       string    `json:"time"`
	Modified   bool      `json:"modified"`
	Digest     string    `json:"digest"`
	Executable string    `json:"executable"`
	PID        int       `json:"pid"`
	At         time.Time `json:"at"`
	// RestartRequest is the ID carried across an in-place drain restart.
	RestartRequest string `json:"restart_request,omitempty"`
	// StopRequest is the ID of the stop request that ended the preceding drain loop.
	StopRequest string `json:"stop_request,omitempty"`
	// Initial is true on the first drain start in a store with no prior drain build or session.
	Initial bool `json:"initial,omitempty"`
	// SessionID is the drain loop's session identifier, minted at startup.
	SessionID string `json:"session_id,omitempty"`
	// LoopOwner identifies the process and process domain of the loop that started.
	LoopOwner *presence.Owner `json:"loop_owner,omitempty"`
	// SessionRelaunch is true when this cold drain start follows a dead prior foreign-domain
	// loop that ended without a recorded loop fault, stop request, or in-place restart request.
	SessionRelaunch bool `json:"session_relaunch,omitempty"`
	// PriorDomain is the prior loop's process domain when SessionRelaunch is true.
	PriorDomain string `json:"prior_domain,omitempty"`
	// PriorOperatorStop is true when startup selects a prior drain.build-started
	// (no carried restart request and no newer drain.stop-requested) whose session
	// ended cleanly with a matching drain.loop-ended carrying stop == "operator-stop"
	// and no vetoing stop == "fault" exit (D-TW-OS1).
	PriorOperatorStop bool `json:"prior_operator_stop,omitempty"`
	// ScenarioRun is the admitting scenario run ID for this build.
	ScenarioRun string `json:"scenario_run,omitempty"`
}

// ScenarioAdmission is the payload of ScenarioAdmittedKind.
type ScenarioAdmission struct {
	Commit      string `json:"commit"`
	Digest      string `json:"digest"`
	ScenarioRun string `json:"scenario_run"`
}

// RecordScenarioAdmission records that digest passed the scenario suite under scenarioRun.
func RecordScenarioAdmission(ctx context.Context, storePath, digest, commit, scenarioRun string, opts ...store.OpenOption) error {
	if storePath == "" || digest == "" || scenarioRun == "" {
		return nil
	}
	body, err := json.Marshal(ScenarioAdmission{
		Commit:      commit,
		Digest:      digest,
		ScenarioRun: scenarioRun,
	})
	if err != nil {
		return err
	}
	s, err := store.Open(ctx, storePath, true, opts...)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: ScenarioAdmittedKind, ObjectType: "build", ObjectID: &digest, Payload: body, At: time.Now().UTC()})
		return err
	})
}

// ReadScenarioAdmission returns the latest scenario admission for digest, if any.
func ReadScenarioAdmission(r *store.Reader, digest string) (ScenarioAdmission, bool, error) {
	if digest == "" {
		return ScenarioAdmission{}, false, nil
	}
	var payload []byte
	err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_id = ? ORDER BY seq DESC LIMIT 1`, ScenarioAdmittedKind, digest).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return ScenarioAdmission{}, false, nil
	}
	if err != nil {
		return ScenarioAdmission{}, false, err
	}
	var adm ScenarioAdmission
	if err := json.Unmarshal(payload, &adm); err != nil {
		return ScenarioAdmission{}, false, err
	}
	return adm, adm.ScenarioRun != "", nil
}

func (rs *Restarter) admitScenario(ctx context.Context, candidate, digest string) (string, error) {
	if rs.Store != "" {
		s, err := store.OpenRead(ctx, rs.Store)
		if err != nil {
			return "", err
		}
		var adm ScenarioAdmission
		var ok bool
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			var rErr error
			adm, ok, rErr = ReadScenarioAdmission(r, digest)
			return rErr
		})
		s.Close()
		if err != nil {
			return "", err
		}
		if ok {
			return adm.ScenarioRun, nil
		}
	}
	if rs.ScenarioCheck != nil {
		scenRun, err := rs.ScenarioCheck(ctx, candidate, digest)
		if err != nil {
			return "", err
		}
		if scenRun != "" && rs.Store != "" {
			_ = RecordScenarioAdmission(ctx, rs.Store, digest, "", scenRun)
		}
		return scenRun, nil
	}
	return "", nil
}

// PublishBuildTx records the running build of one role inside an open write transaction.
func PublishBuildTx(tx *store.Tx, fact BuildFact) error {
	if fact.At.IsZero() {
		fact.At = time.Now().UTC()
	}
	body, err := json.Marshal(fact)
	if err != nil {
		return err
	}
	id := fmt.Sprintf("%s-%d", fact.Role, fact.PID)
	_, err = tx.Append(event.Event{Kind: BuildKind, ObjectType: "build", ObjectID: &id, Payload: body, At: fact.At})
	return err
}

// PublishBuild records the running build of one role.
func PublishBuild(ctx context.Context, storePath string, fact BuildFact) error {
	if fact.At.IsZero() {
		fact.At = time.Now().UTC()
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		return PublishBuildTx(tx, fact)
	})
}

// ReadBuild answers the latest published build of a role, nil when none was published.
func ReadBuild(r *store.Reader, role string) (*BuildFact, error) {
	rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? ORDER BY seq DESC`, BuildKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		var fact BuildFact
		if err := json.Unmarshal(payload, &fact); err != nil {
			return nil, err
		}
		if fact.Role == role {
			return &fact, nil
		}
	}
	return nil, rows.Err()
}

// BuildRow is the newest BuildKind event of one role with its sequence number: the
// answer of the `build-facts` face.
type BuildRow struct {
	Seq      int64  `json:"seq"`
	Role     string `json:"role"`
	Revision string `json:"revision"`
	Digest   string `json:"digest"`
	Modified bool   `json:"modified"`
}

// LatestBuilds answers the newest published build of every role, ordered by role.
func LatestBuilds(r *store.Reader) ([]BuildRow, error) {
	rows, err := r.Query(`SELECT seq, payload FROM events WHERE kind = ? ORDER BY seq DESC`, BuildKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	out := []BuildRow{}
	for rows.Next() {
		var seq int64
		var payload []byte
		if err := rows.Scan(&seq, &payload); err != nil {
			return nil, err
		}
		var fact BuildFact
		if err := json.Unmarshal(payload, &fact); err != nil {
			return nil, err
		}
		if seen[fact.Role] {
			continue
		}
		seen[fact.Role] = true
		out = append(out, BuildRow{Seq: seq, Role: fact.Role, Revision: fact.Revision, Digest: fact.Digest, Modified: fact.Modified})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Role < out[j].Role })
	return out, nil
}
