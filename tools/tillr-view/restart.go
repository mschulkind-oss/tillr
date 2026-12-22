package main

// `tillr view restart`, and the server's side of it: the same request the loop answers
// (Architecture and invariants: docs/reference/tillr-restart.md), with no steps to protect.
// The server finishes the HTTP requests it is serving and replaces itself in place; a
// browser's live channel reconnects.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/storepath"
)

// restartPoll is how often `tillr-view restart --wait` polls for an answer.
const restartPoll = 250 * time.Millisecond

// restartWatchPoll is how often a running server checks for a new restart request.
// Checks reuse the server's read-only store handle with an O(1) indexed MAX(seq) probe
// so an idle server with zero clients never opens fresh SQLite connections or scans the
// event log four times a second.
const restartWatchPoll = 2 * time.Second

// restartFace files one request for the observatory server and prints its id; with --wait
// it prints the answer too.
func restartFace(args []string) int {
	fs := newFlagSet("restart")
	storePath := fs.String("store", "", "the store the server reads")
	root := fs.String("root", "", "the repository whose store is read (default store: <root>/.tillr/state.db)")
	wait := fs.Bool("wait", false, "block until the server answers the request, then print the answer")
	asJSON := fs.Bool("json", false, "with --wait, print the answer as one JSON record and not the request id and the answer line")
	if code := parseFlags(fs, args); code != record.ExitOK {
		if code == helpExit {
			return record.ExitOK
		}
		return code
	}
	if *storePath == "" && *root == "" {
		if err := storepath.Require(fs); err != nil {
			return usagef("%v", err)
		}
	}
	if *storePath == "" && *root != "" {
		*storePath = filepath.Join(*root, ".tillr", "state.db")
	}
	if *storePath == "" {
		return usagef("restart needs --store <path> or --root <repository>")
	}
	if _, err := os.Stat(*storePath); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-view: %v\n", err)
		return record.ExitExternal
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	request, err := restart.File(ctx, *storePath, restart.RoleView, time.Now())
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-view: %v\n", err)
		return record.ExitInternal
	}
	if !*asJSON || !*wait {
		fmt.Println(request.ID)
	}
	if !*wait {
		return record.ExitOK
	}
	answer, err := restart.AwaitAnswer(ctx, *storePath, request.ID, restartPoll)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-view: %v\n", err)
		return record.ExitInternal
	}
	if *asJSON {
		body, err := json.Marshal(answer)
		if err != nil {
			fmt.Fprintf(os.Stderr, "tillr-view: %v\n", err)
			return record.ExitInternal
		}
		fmt.Println(string(body))
	} else {
		fmt.Println(answer)
	}
	if answer.Answer == restart.AnswerRefused {
		return 1
	}
	return record.ExitOK
}

// restartShutdownBound is how long a replacement waits for finite HTTP requests in flight.
// It is a variable so a test can name a short one.
var restartShutdownBound = 30 * time.Second

// serving owns the listener and the HTTP server, so a restart that cannot complete can
// bring both back: a refused or failed replacement must leave the old server serving.
type serving struct {
	srv   *server
	addr  string
	mu    sync.Mutex
	http  *http.Server
	fatal chan error
	// handler, exec, args, and watchPoll are seams: the routes, syscall.Exec, os.Args, and
	// restart watch cadence in production.
	handler   func() http.Handler
	exec      func(string, []string, []string) error
	args      []string
	watchPoll time.Duration
	// reqMu guards reqs, the finite requests being served by any generation of the HTTP
	// server: a refused restart reopens a new server, and the old one's requests still count.
	reqMu sync.Mutex
	reqs  int
}

// track counts a finite request until it returns. The live channel is excluded: it is long
// by design and is closed by the sweep, not waited for.
func (sv *serving) track(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/ws" {
			next.ServeHTTP(w, r)
			return
		}
		sv.reqMu.Lock()
		sv.reqs++
		sv.reqMu.Unlock()
		defer func() {
			sv.reqMu.Lock()
			sv.reqs--
			sv.reqMu.Unlock()
		}()
		next.ServeHTTP(w, r)
	})
}

// waitIdle waits until no generation is serving a finite request, or the deadline passes.
func (sv *serving) waitIdle(deadline time.Time) error {
	for {
		sv.reqMu.Lock()
		n := sv.reqs
		sv.reqMu.Unlock()
		if n == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%d request(s) were still being served", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (sv *serving) start(listener net.Listener) {
	handler := sv.srv.routes
	if sv.handler != nil {
		handler = sv.handler
	}
	h := &http.Server{Handler: sv.track(handler()), ReadHeaderTimeout: 5 * time.Second}
	sv.mu.Lock()
	sv.http = h
	sv.mu.Unlock()
	go func() {
		// ErrServerClosed is this process shutting a server down on purpose, for a stop or
		// for a restart that may yet fail and reopen.
		if err := h.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			sv.fatal <- err
		}
	}()
}

func (sv *serving) current() *http.Server {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	return sv.http
}

// reopen binds the address again and serves with a fresh HTTP server.
func (sv *serving) reopen() error {
	var err error
	for attempt := 0; attempt < 50; attempt++ {
		var listener net.Listener
		if listener, err = net.Listen("tcp", sv.addr); err == nil {
			sv.start(listener)
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}

// run serves until a signal or a fatal error and returns the exit code.
func (sv *serving) run(ctx context.Context, listener net.Listener) int {
	sv.fatal = make(chan error, 4)
	sv.start(listener)
	watchCtx, watchCancel := context.WithCancel(ctx)
	defer watchCancel()
	go sv.watch(watchCtx)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	select {
	case <-signals:
		stop, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		sv.srv.closeSockets()
		_ = sv.current().Shutdown(stop)
		return record.ExitOK
	case err := <-sv.fatal:
		fmt.Fprintf(os.Stderr, "tillr-view: %v\n", err)
		return record.ExitInternal
	}
}

// watch answers the request this process was exec'd for, then polls for new ones.
func (sv *serving) watch(ctx context.Context) {
	srv := sv.srv
	exe, err := os.Executable()
	if err != nil {
		return
	}
	exe = strings.TrimSuffix(exe, " (deleted)")
	exe = restart.InvokedExecutable(os.Args[0], exe, exec.LookPath)
	build := srv.build
	rs, err := restart.NewRestarter(restart.Restarter{
		Store: srv.storePath, Role: restart.RoleView,
		Running:    restart.Build{Line: build.String(), Digest: build.Digest},
		Executable: exe, Disk: restart.FileDigest, Candidate: restart.LauncherCandidate(exe),
		Check: func(ctx context.Context, executable string) error {
			args := append(append([]string(nil), os.Args[1:]...), "--check")
			out, err := exec.CommandContext(ctx, executable, args...).CombinedOutput()
			if err == nil {
				return nil
			}
			if strings.TrimSpace(string(out)) == "" {
				return err
			}
			return errors.New(strings.TrimSpace(string(out)))
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-view serve: %v\n", err)
		return
	}
	if adopted, err := rs.Adopt(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-view serve: recording the restart answer: %v\n", err)
	} else if adopted {
		fmt.Fprintf(os.Stderr, "tillr-view serve: restarted in place onto build %s\n", build)
	}
	if err := restart.PublishBuild(ctx, srv.storePath, restart.BuildFact{Role: restart.RoleView, Revision: build.Revision, Time: build.Time, Modified: build.Modified, Digest: build.Digest, Executable: build.Executable, PID: os.Getpid()}); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-view serve: publishing the running build: %v\n", err)
	}
	pollInterval := sv.watchPoll
	if pollInterval <= 0 {
		pollInterval = restartWatchPoll
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	lastReqSeq := int64(-1)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		pending, err := srv.hasPendingRestart(ctx, rs, &lastReqSeq)
		if err != nil || !pending {
			continue
		}
		request, replace, err := rs.Settle(ctx)
		if err != nil || !replace {
			continue
		}
		fmt.Fprintf(os.Stderr, "tillr-view serve: restart %s: finishing requests in flight, then replacing build %s in place\n", request.ID, build)
		if err := sv.replace(ctx, rs, request); err != nil {
			fmt.Fprintf(os.Stderr, "tillr-view serve: restart %s refused: %v; still serving\n", request.ID, err)
			if errors.Is(err, restart.ErrSuperseded) {
				continue
			}
			if recordErr := rs.Refuse(ctx, request, err.Error()); recordErr != nil {
				fmt.Fprintf(os.Stderr, "tillr-view serve: recording the refusal: %v\n", recordErr)
			}
		}
	}
}

// hasPendingRestart checks whether a new restart request has arrived for this server using
// the server's existing read-only store pool and an O(1) indexed MAX(seq) probe on
// `drain.restart-requested`, avoiding repeated fresh SQLite opens and full restart-event
// scans while idle. It falls back to rs.Pending only when the server has no open store handle.
func (s *server) hasPendingRestart(ctx context.Context, rs *restart.Restarter, lastReqSeq *int64) (bool, error) {
	st := s.currentStore()
	if st == nil {
		if rs == nil {
			return false, nil
		}
		return rs.Pending(ctx)
	}
	var pending bool
	err := st.ReadTx(ctx, func(r *store.Reader) error {
		var maxReqSeq int64
		if err := r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events WHERE kind = ?`, restart.RequestKind).Scan(&maxReqSeq); err != nil {
			return err
		}
		if *lastReqSeq >= 0 && maxReqSeq == *lastReqSeq {
			return nil
		}
		s.restartWatchScans.Add(1)
		state, err := restart.ReadState(r, restart.RoleView)
		if err != nil {
			return err
		}
		if len(state.Pending) == 0 {
			*lastReqSeq = maxReqSeq
			return nil
		}
		pending = true
		return nil
	})
	return pending, err
}

// replace stops accepting, closes the live channel (browsers reconnect), waits for every
// finite request to finish and only then execs. A request that does not finish within the
// bound, or an exec that fails, leaves the server serving again on the same address.
func (sv *serving) replace(ctx context.Context, rs *restart.Restarter, request restart.Request) error {
	sv.srv.closeSockets()
	deadline := time.Now().Add(restartShutdownBound)
	shutdown, cancel := context.WithDeadline(context.Background(), deadline)
	err := sv.current().Shutdown(shutdown)
	cancel()
	if err == nil {
		// The server just shut down finished its own requests, but an earlier generation,
		// kept alive by an earlier refusal, may still be serving one.
		err = sv.waitIdle(deadline)
	}
	if err != nil {
		sv.recover()
		return fmt.Errorf("requests were still in flight after %s: %v", restartShutdownBound, err)
	}
	args := sv.args
	if args == nil {
		args = os.Args
	}
	err = rs.Replace(ctx, request, replaceArgs(args, sv.addr), sv.exec)
	sv.recover()
	if err != nil {
		if errors.Is(err, restart.ErrSuperseded) {
			return err
		}
		return fmt.Errorf("exec: %w", err)
	}
	return nil
}

// replaceArgs rewrites an ephemeral --addr (port 0) in args to the listener's bound
// address so an in-place exec rebinds the same port.
func replaceArgs(args []string, addr string) []string {
	out := append([]string(nil), args...)
	if addr == "" {
		return out
	}
	for i := 0; i < len(out); i++ {
		arg := out[i]
		if arg == "--" {
			break
		}
		if (arg == "--addr" || arg == "-addr") && i+1 < len(out) {
			if isEphemeralAddr(out[i+1]) {
				out[i+1] = addr
			}
			i++
			continue
		}
		for _, prefix := range []string{"--addr=", "-addr="} {
			if strings.HasPrefix(arg, prefix) {
				if isEphemeralAddr(strings.TrimPrefix(arg, prefix)) {
					out[i] = prefix + addr
				}
				break
			}
		}
	}
	return out
}

func isEphemeralAddr(addr string) bool {
	_, port, err := net.SplitHostPort(addr)
	return err == nil && port == "0"
}

// recover brings the server back after a restart that did not replace the process.
func (sv *serving) recover() {
	if err := sv.reopen(); err != nil {
		sv.fatal <- err
	}
	sv.srv.openUpgrades()
}
