// Architecture and invariants: docs/reference/observatory-redesign.md
package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/hostedci"

	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr-drain/shadowpartition"
	"github.com/mschulkind-oss/tillr-drain/stop"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-item/requestmeta"
	"github.com/mschulkind-oss/tillr-item/workflowmeta"
	"github.com/mschulkind-oss/tillr-view/internal/frontmatter"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// The server's answer envelope: every response carries the cursor the moment it was read
// at (design §4.1), so a client can tell two responses apart and never renders one
// request's items beside another request's runs.
type serverSnapshot struct {
	WritesEnabled bool      `json:"writes_enabled"`
	StorePath     string    `json:"store_path"`
	SchemaVersion int       `json:"schema_version"`
	EventHeadSeq  int64     `json:"event_head_seq"`
	GeneratedAt   time.Time `json:"generated_at"`
	// Build is the program that answered. It is on every response, refusal included,
	// because "is this the tree I am reading" is a question a stale server is the least
	// likely one to answer any other way (build.go).
	Build buildStamp `json:"build"`
	// VantageBaseURL is the configured Vantage base URL, and absent when the operator
	// configured none — which is a board that draws the link and says it goes nowhere,
	// not a board that hides it (design §8.2).
	VantageBaseURL string `json:"vantage_base_url,omitempty"`
}

// apiResponse is one successful answer.
type apiResponse struct {
	Snapshot serverSnapshot `json:"snapshot"`
	Data     any            `json:"data"`
}

// apiFailure is a refusal: the same cursor, and an error a client can branch on. The body
// is the same shape whatever went wrong — `{"error": {"code", "message"}}` beside the
// cursor — so a client reads one body and switches on the code, which is where its
// remedy lives (apierror.go).
type apiFailure struct {
	Snapshot serverSnapshot `json:"snapshot"`
	Error    apiErrorBody   `json:"error"`
	// status is the HTTP status this refusal answers with. It is not serialized: the code
	// is what a client branches on, and this is its status's one implementation.
	status int
}

type apiErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// server is the read-only face of the store. It holds one read-only handle for its
// lifetime: opening per request would open a second reader of a live store on every
// refresh, and the handle cannot write. A run's recorded streams are read on demand, per
// request, by tillr-trace (traceReader), which writes nothing either.
type server struct {
	writeEnabled bool
	itemFlag     string
	writeMu      sync.Mutex
	// sockets are the open live channels, for a restart to close (servews.go).
	socketMu  sync.Mutex
	sockets   map[*websocket.Conn]struct{}
	draining  bool
	upgrading int
	openMu    sync.Mutex
	// admin caches the store's table shapes between schema changes (admin.go).
	admin     adminCache
	storePath string
	store     *store.Store
	schema    int
	// vantageBase is the configured base URL of the Vantage that serves this repository,
	// or empty when the operator configured none. It is on the response envelope rather
	// than in a document payload because the link belongs to the board, not to one route:
	// a second item that links into Vantage reads the same setting (design §8.2).
	vantageBase string
	// problem is the store's condition when it is not one this face can read, and nil
	// when it is. Every API route answers it rather than the route's own payload, so a
	// client is told which condition it is looking at instead of seeing an empty board.
	problem *storeVerdict
	obs     *observations
	// benchmarksDirs are the --benchmarks-dir roots; empty means default discovery (benchmarks.go).
	benchmarksDirs []string
	root           string
	// questionsCmd is the program that answers Vantage's index. The document route reads
	// the index through a fresh reader per request, so an answer written while the board
	// runs is seen on the next read rather than after a restart.
	questionsCmd []string
	policyRef    string
	offeredLanes string
	// plannerFlag is the `--tillr-drain` the caller named, or "" to resolve the planner
	// beside this executable (siblings.go). It is re-resolved per request, so a planner
	// built after the server started is found without a restart.
	plannerFlag string
	// web is the built front end, or nil when this binary carries none. It is served at
	// `/` and never at `/api/v1/`, so the API's route set stays closed.
	web fs.FS
	// devReloadDir is the `--web-dist` directory when the front end is served from disk. It
	// turns on the live-reload stream and the script injected into index.html (devreload.go);
	// empty for the embedded and headless builds, which get neither.
	devReloadDir string
	// bootToken names this process in the live-reload fingerprint: a browser reconnecting to
	// a restarted server sees a new token and reloads.
	bootToken string
	// build is this program's stamp, reported on every response (build.go).
	build buildStamp
	// checkout compares that build with the served checkout's HEAD (build.go).
	checkout *checkoutWatch
	// perf is the performance log (perflog.go), nil when it is off.
	perf *perfLog
	// vantage is the one cached walk of Vantage's index every question-reading route and
	// the planner share (vantagecache.go).
	vantage *vantageCache
	why     whyCache
	// The shared answers (shared.go): one build per store change for the routes whose answer
	// costs a second or more, and the push summary's git reads beside the snapshot's.
	snapshotShare, controlRoomShare, waitingShare, roadmapShare, lanesShare, lanesStoreShare, passesShare, pushShare sharedAnswers
	// Notification wake-hint subscription and fallback reconciliation (servews.go; D-SN5, D-SN6).
	fallbackPoll      time.Duration
	disconnectedPoll  time.Duration
	reconnectInitial  time.Duration
	reconnectMax      time.Duration
	noNotify          bool
	autoSpawnNotify   bool
	notifyIdleExit    time.Duration
	spawnWaitTimeout  time.Duration // overrides wsSpawnWaitTimeout in tests when > 0
	tillrFlag         string
	notifySpawnMu     sync.Mutex
	newWSTicker       func(time.Duration) wsTicker
	wsClients         atomic.Int32
	wsSubscribed      atomic.Int32
	wsPolls           atomic.Int64
	restartWatchScans atomic.Int64
	// now is the clock request handlers read; it defaults to time.Now and tests pin it
	// so seeded sessions and deadlines do not age out when the host is slow.
	now func() time.Time
	// detailHookTimeout overrides the 5-second detail hook timeout in tests when > 0.
	detailHookTimeout time.Duration
}

// openWebAssets answers the front end to serve: an explicit `--web-dist` directory wins,
// and otherwise the assets embedded under the observatory build tag. A directory that
// does not exist is refused rather than silently serving no UI, because the operator
// asked for it by name.
func openWebAssets(webDist, uiAt string) (fs.FS, string, int) {
	if webDist != "" {
		info, err := os.Stat(webDist)
		if err != nil {
			fmt.Fprintf(os.Stderr, "tillr-view: --web-dist %s: %v\n", webDist, err)
			return nil, "", record.ExitUsage
		}
		if !info.IsDir() {
			fmt.Fprintf(os.Stderr, "tillr-view: --web-dist %s is not a directory\n", webDist)
			return nil, "", record.ExitUsage
		}
		return os.DirFS(webDist), webDist, record.ExitOK
	}
	if embedded := webAssets(); embedded != nil {
		return embedded, "embedded in this binary", record.ExitOK
	}
	if uiAt != "" {
		// The UI is real and this process is not serving it: `just observatory-dev`'s Vite
		// server proxies every /api call here and serves the board itself. Answering "none"
		// would be true of this process and false of the board the reader is looking at.
		return nil, "ui served by " + uiAt, record.ExitOK
	}
	return nil, "none: build the front end and pass --web-dist, or build with -tags observatory", record.ExitOK
}

// frontEndLabel is the stamp's short spelling of where the UI came from: `none`, `embedded`
// or `dir:<path>`. The sentence openWebAssets returns is for a log line and a remedy, not a
// field: a stamp that repeats a whole remedy is a stamp nobody can compare.
func frontEndLabel(web fs.FS, note string) string {
	// The note outranks the handle: a `--ui-at` server deliberately holds no fs (its UI is
	// somebody else's process), so "no fs" is not the same answer as "no UI anywhere".
	if strings.HasPrefix(note, "ui served by ") {
		return strings.TrimPrefix(note, "ui served by ")
	}
	if web == nil {
		return "none"
	}
	if note == "embedded in this binary" {
		return "embedded"
	}
	return "dir:" + note
}

// serveFace is the HTTP API over one read-only store handle, with opt-in
// placement delegated to the item command.
func serveFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("serve")
	storePath := fs.String("store", "", "the store to serve (required)")
	loopDir := fs.String("loop-dir", "", "the loop's record directory (default: <store dir>/../loop)")
	laneRoot := fs.String("lane-root", "", "where the lane directories live: each run's stream log and lane-copied inputs (default: <store dir>/items, or <store dir>/lanes if it exists)")
	traceBin := fs.String("trace-bin", "", traceBinHelp)
	addr := fs.String("addr", "127.0.0.1:4318", "the address to listen on")
	root := fs.String("root", ".", "the directory a relative design_doc resolves against")
	vantageURL := fs.String("vantage-url", "", "the Vantage base URL the board's document link is built from (default: $TILLR_VANTAGE_BASE_URL)")
	webDist := fs.String("web-dist", "", "a directory of built front-end assets to serve (default: the assets embedded under the observatory build tag, if any)")
	uiAt := fs.String("ui-at", "", "this process serves the API only and another one has the UI; a short name for it, so the board can say where its own interface is (e.g. vite)")
	questionsCmd := fs.String("questions-cmd", "", questionsCmdHelp)
	policyRef := fs.String("policy", "", "the loop's policy file for /why; absent means no-policy")
	var benchDirs repeatedFlag
	fs.Var(&benchDirs, "benchmarks-dir", "a directory of benchmark runs to explore, repeatable (default: tillr-backtest and tillr-benchmark under $YOLO_DURABLE_DIR)")
	lanesArg := fs.String("lanes", "", "comma-separated lanes offered by the loop for /why (default: all store lanes)")
	perfDir := fs.String("perf-log", os.Getenv("TILLR_VIEW_PERF_LOG"), "a directory for the performance log: a JSON line per request, WebSocket window and browser report, a startup record and a periodic summary (`off` or empty: no log; default $TILLR_VIEW_PERF_LOG). `just observatory` names one under the checkout; `tillr-view perf-log` reads it")
	perfStartup := fs.String("perf-startup", os.Getenv("TILLR_VIEW_PERF_STARTUP"), "the recipe's startup phases for the log's startup record, as name=milliseconds pairs separated by commas; `recipe_start_ms=<unix ms>` dates the recipe's start, so the record can say how long the recipe took to listen")
	writeEnabled := fs.Bool("write", false, "allow idea saving and item placement through tillr-item; the server's store handle stays read-only")
	itemFlag := fs.String("tillr-item", "", "the item writer (default: beside this executable, then PATH)")
	check := fs.Bool("check", false, "parse the flags and open the store, then exit 0 without listening; any failure exits non-zero with one line")
	plannerFlag := fs.String("tillr-drain", "", "the tillr-drain whose `why` answers /why (default: the one beside this executable, then PATH); it must be this server's build")
	fallbackPoll := fs.Duration("fallback-poll", wsFallbackPollInterval, "how often a subscribed live socket re-reads the store when no notification arrives")
	noNotify := fs.Bool("no-notify", false, "disable local notification socket subscribe and relay auto-start, relying only on --fallback-poll")
	if code := parseStoreFlags(fs, args); code != record.ExitOK {
		return record.Envelope{}, code
	}
	if *storePath == "" {
		return record.Envelope{}, usagef("serve needs --store <path>")
	}
	if *fallbackPoll <= 0 {
		return record.Envelope{}, usagef("serve: --fallback-poll must be positive")
	}
	ctx := context.Background()
	// The snapshot folds the same few event kinds on every request; keep them between reads
	// so each costs the events committed since (store.CacheSelectedEvents), not the log.
	store.CacheSelectedEvents()
	srv := newServer(ctx, *storePath, *loopDir, *laneRoot, resolveTraceBin(*root, *traceBin), *root, vantageBaseURL(*vantageURL), commandFields(*questionsCmd))
	defer srv.close()
	srv.policyRef = *policyRef
	srv.offeredLanes = *lanesArg
	srv.benchmarksDirs = benchDirs
	srv.plannerFlag = *plannerFlag
	srv.writeEnabled = *writeEnabled
	srv.itemFlag = *itemFlag
	srv.fallbackPoll = *fallbackPoll
	srv.noNotify = *noNotify
	srv.autoSpawnNotify = !*noNotify
	// The check is startup without the listening: the store, the front end and the
	// planner are all read the way a launch reads them, because a binary that passes here
	// and then refuses to start would have cost the working server its place.
	web, webNote, code := openWebAssets(*webDist, *uiAt)
	if code != record.ExitOK {
		return record.Envelope{}, code
	}
	if *check {
		if srv.problem != nil {
			return record.Envelope{}, usagef("%s", srv.problem.note)
		}
		if _, err := resolvePlanner(srv.plannerFlag); err != nil {
			return record.Envelope{}, usagef("planner: %v", err)
		}
		fmt.Fprintln(os.Stderr, "tillr-view serve: check ok")
		return record.Envelope{}, record.ExitOK
	}
	srv.web = web
	if *webDist != "" {
		srv.devReloadDir = *webDist
	}
	srv.build = buildInfo(frontEndLabel(web, webNote))
	srv.perf = openPerfLog(*perfDir, srv.build.Revision, time.Now)
	defer srv.perf.close()
	fmt.Fprintf(os.Stderr, "tillr-view serve: ui: %s\n", webNote)
	fmt.Fprintf(os.Stderr, "tillr-view serve: build: %s\n", srv.build)
	if program, err := resolvePlanner(srv.plannerFlag); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-view serve: planner: %v\n", err)
	} else {
		fmt.Fprintf(os.Stderr, "tillr-view serve: planner: %s\n", program)
	}
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		if addrInUse(err) {
			// The holder is asked who it is, because "address already in use" is the line
			// that left an older process's board on the owner's screen (holder.go).
			verdict := describeHolder(ctx, *addr, srv.build, srv.storePath)
			fmt.Fprintf(os.Stderr, "tillr-view serve: %s\n", verdict.Message)
			if verdict.Kind == "same" {
				return record.Envelope{}, record.ExitOK
			}
			return record.Envelope{}, record.ExitUsage
		}
		fmt.Fprintf(os.Stderr, "tillr-view: %v\n", err)
		return record.Envelope{}, record.ExitInternal
	}
	// Printed once the port is this process's: before, a refused bind printed it too.
	boundAddr := listener.Addr().String()
	fmt.Fprintf(os.Stderr, "tillr-view serve: %s on http://%s/api/v1/snapshot\n", srv.storePath, boundAddr)
	if srv.perf != nil {
		srv.perf.emit("start", srv.startRecord(boundAddr, webNote, *perfStartup))
		fmt.Fprintf(os.Stderr, "tillr-view serve: perf log: %s (read it with `tillr-view perf-log %s`)\n", srv.perf.path(), srv.perf.dir)
	} else {
		fmt.Fprintf(os.Stderr, "tillr-view serve: perf log: off\n")
	}
	sv := &serving{srv: srv, addr: boundAddr}
	return record.Envelope{}, sv.run(ctx, listener)
}

// traceBinHelp is the flag text every face that reads a run's recorded streams shares.
var traceBinHelp = "the tillr-trace program that reads a run's recorded artifacts on demand (default: sibling tillr-trace, tillr-trace on PATH, then <root>/tools/tillr-trace/tillr-trace)"

// resolveTraceBin answers the tillr-trace program a run's streams are read with. A named
// program always wins, and one that does not exist is reported as absent rather than
// replaced by a fallback. Otherwise it checks for a sibling binary beside this
// executable (including the launcher's digest-suffixed cache), then tillr-trace on PATH,
// and finally <root>/tools/tillr-trace/tillr-trace.
func resolveTraceBin(root, named string) string {
	if named != "" {
		return named
	}
	if exe, err := os.Executable(); err == nil {
		for _, candidate := range siblingCandidates(exe, "tillr-trace") {
			if executableFile(candidate) == nil {
				return candidate
			}
		}
	}
	if path, err := exec.LookPath("tillr-trace"); err == nil {
		return path
	}
	candidate := filepath.Join(root, "tools", "tillr-trace", "tillr-trace")
	if executableFile(candidate) == nil {
		if abs, err := filepath.Abs(candidate); err == nil {
			return abs
		}
		return candidate
	}
	return ""
}

// newServer opens the store once successfully, retrying failed opens on API requests.
// The store is opened through store.OpenRead, so the
// process cannot write to it even if a handler tried: this whole face exists because a
// second writer of the store is the failure to prevent (design §3.3).
//
// A store it cannot read is a verdict the routes answer rather than a start-up refusal: the
// client's whole complaint about these states is that they look alike, and the only place
// they can be told apart is in an answer. The diagnosis is printed to stderr as well, so an
// operator who started the face by hand still reads which condition they named.
func newServer(ctx context.Context, storePath, loopDir, laneRoot, traceBin, root, vantageBase string, questionsCmd []string) *server {
	srv := &server{storePath: storePath, root: root, vantageBase: vantageBase, questionsCmd: questionsCmd,
		fallbackPoll: wsFallbackPollInterval, disconnectedPoll: wsDisconnectedPollInterval,
		reconnectInitial: wsReconnectInitial, reconnectMax: wsReconnectMax, notifyIdleExit: notify.DefaultIdleExit,
		checkout: &checkoutWatch{root: root, git: runGit, now: time.Now}, vantage: newVantageCache(root, questionsCmd),
		now: time.Now, bootToken: strconv.FormatInt(time.Now().UnixNano(), 36)}
	srv.openStore(ctx)
	if srv.problem != nil {
		fmt.Fprintf(os.Stderr, "tillr-view serve: %s; every API route answers %d %s\n",
			srv.problem.note, statusFor(srv.problem.code), srv.problem.code)
	}
	if loopDir == "" {
		loopDir = defaultLoopDir(storePath, "")
	}
	// The lane root defaults beside the store, exactly as the lanes and running faces
	// default it. Until 2026-11-17 serve alone defaulted it to "", so every lane's stream
	// log was opened at the empty path: the Lanes panel answered `open : no such file or
	// directory` and "action unrecorded" for a drain whose logs were all there. Both
	// defaults are relative to the store the caller named, so the same tree read from
	// another mount (the host's path for a container's `/workspace`) resolves the same files.
	if laneRoot == "" {
		laneRoot = defaultLaneRoot(filepath.Dir(storePath))
	}
	srv.obs = &observations{loopDir: loopDir, laneRoot: laneRoot, trace: newTraceReader(traceBin, storePath, loopDir)}
	if len(questionsCmd) == 0 && root != "" {
		srv.vantage.warmAsync()
	}
	return srv
}

func (s *server) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// currentBuild is the build stamp with its comparison against the served checkout.
func (s *server) currentBuild() buildStamp {
	b := s.build
	b.Checkout = s.checkout.read(s.build)
	return b
}

// readConnections is how many reads the server's store handle runs at once. Each answer is
// one read transaction on one connection, so the pool lets answers overlap, never split.
const readConnections = 6

// openStore is called at startup or under openMu exclusively. Only a successful
// read-only handle is retained; a refusal is re-measured on the next API request.
func (s *server) openStore(ctx context.Context) {
	r, err := store.OpenRead(ctx, s.storePath, store.WithReadConnections(readConnections))
	if err != nil {
		s.problem = storeVerdictFor(s.storePath, err)
		return
	}
	version, err := r.SchemaVersion()
	if err != nil {
		r.Close()
		s.problem = storeVerdictFor(s.storePath, err)
		return
	}
	if !schemaSupported(version) {
		r.Close()
		s.problem = schemaVerdict(version)
		return
	}
	s.store, s.schema, s.problem = r, version, nil
}

func (s *server) currentStore() *store.Store {
	s.openMu.Lock()
	st := s.store
	s.openMu.Unlock()
	return st
}

func (s *server) close() {
	if s.store != nil {
		s.store.Close()
	}
}

// routes is the closed route set of design §4.1. Everything else is a 404, and every
// route is a GET: this face has no write path to expose.
func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/snapshot", arrival(s.getPost(s.snapshotRead, s.snapshotPost)))
	mux.HandleFunc("GET /api/v1/control-room", arrival(s.vantage.prefetchAsync(s.getPost(s.controlRoomRead, s.controlRoomPost))))
	mux.HandleFunc("POST /api/v1/items/{id}/place", s.placeHandler)
	mux.HandleFunc("POST /api/v1/ideas", s.ideaHandler)
	mux.HandleFunc("POST /api/v1/items/{id}/question-wait", s.questionWaitHandler)
	mux.HandleFunc("GET /api/v1/roadmap", arrival(s.vantage.prefetchAsync(s.get(s.roadmapPayload))))
	// No index prefetch: a recorded pass needs none, and the planner fallback asks for it itself.
	mux.HandleFunc("GET /api/v1/why", s.getOutsideTx(s.whyPayload))
	mux.HandleFunc("GET /api/v1/waiting", arrival(s.vantage.prefetchAsync(s.getPost(s.waitingRead, s.waitingPost))))
	mux.HandleFunc("GET /api/v1/passes", arrival(s.get(s.passesPayload)))
	mux.HandleFunc("GET /api/v1/landings", s.get(s.landingsPayload))
	mux.HandleFunc("GET /api/v1/disabled-tests", s.getPost(s.disabledTestsRead, s.disabledTestsPost))
	mux.HandleFunc("GET /api/v1/lanes", arrival(s.get(s.lanesPayload)))
	mux.HandleFunc("GET /api/v1/benchmarks", arrival(s.getOutsideTx(s.benchListing)))
	mux.HandleFunc("GET /api/v1/benchmarks/{id}", arrival(s.getOutsideTx(s.benchDetail)))
	mux.HandleFunc("GET /api/v1/benchmarks/{id}/cells/{caseIndex}/{candidate}", arrival(s.getOutsideTx(s.benchCellDetail)))
	mux.HandleFunc("GET /api/v1/running-work", arrival(s.getPost(s.runningWorkRouteRead, s.runningWorkRoutePost)))
	mux.HandleFunc("GET /api/v1/landings/{id}", s.get(s.landingsPayload))
	mux.HandleFunc("GET /api/v1/perf/checks", s.get(s.performanceChecksPayload))
	mux.HandleFunc("GET /api/v1/perf/items", s.get(s.performanceItemsPayload))
	mux.HandleFunc("GET /api/v1/perf/cpu", s.get(s.performanceCPUPayload))
	mux.HandleFunc("GET /api/v1/checks/{id}", s.get(s.checkExecutionsPayload))
	mux.HandleFunc("GET /api/v1/items/{id}", s.vantage.prefetch(s.getPost(s.itemRead, s.itemPost)))
	mux.HandleFunc("GET /api/v1/alerts", s.get(s.alertsPayload))
	mux.HandleFunc("GET /api/v1/alerts/{id}", s.get(s.alertPayload))
	mux.HandleFunc("GET /api/v1/audits", s.get(s.auditsPayload))
	// The item's design document as metadata: its frontmatter, the count of open questions
	// a parse found, its path, and the section the item names. It carries no prose — the
	// board does not render the document, and Vantage owns that rendering (design §8.3).
	// It is a read of one file the store names, not a second source of truth.
	mux.HandleFunc("GET /api/v1/items/{id}/doc", s.vantage.prefetch(s.getPost(s.documentRead, s.documentPost)))
	mux.HandleFunc("GET /api/v1/items/{id}/detail", s.getOutsideTx(s.itemDetailPayload))
	// The board's one place for the questions waiting on the owner: every item whose design
	// document still asks something, with the question ids and the document each link is
	// built from. Vantage's index is reused only while the tree's Markdown is unchanged
	// (vantagecache.go), so an answer written there leaves the list on the next read rather
	// than after a restart.
	mux.HandleFunc("GET /api/v1/questions", s.vantage.prefetch(s.get(s.questionsPayload)))
	mux.HandleFunc("GET /api/v1/outside-work", s.get(s.outsideWorkPayload))
	mux.HandleFunc("GET /api/v1/designs", s.get(s.designsPayload))
	mux.HandleFunc("GET /api/v1/runs/{id}", s.get(s.runPayload))
	mux.HandleFunc("GET /api/v1/runs/{id}/exchanges", s.get(s.exchangesPayload))
	mux.HandleFunc("GET /api/v1/runs/{id}/timeline", s.getPost(s.timelineRead, s.timelinePost))
	mux.HandleFunc("GET /api/v1/runs/{id}/trace", s.getPost(s.traceRead, s.tracePost))
	mux.HandleFunc("GET /api/v1/runs/{id}/gate", s.get(s.gatePayload))
	mux.HandleFunc("GET /api/v1/runs/{id}/slow", s.getPost(s.slowRead, s.slowPost))
	// The transcript: what the run's own harness stream and subprocess record say it did,
	// paged. It is not in the snapshot for the same reason it is paged at all — a run's log
	// is megabytes — and the single-entry child answers one entry of it whole, which is what
	// a truncated body points at.
	mux.HandleFunc("GET /api/v1/runs/{id}/transcript", s.getPost(s.transcriptRead, s.transcriptPost))
	mux.HandleFunc("GET /api/v1/runs/{id}/transcript/{seq}", s.getPost(s.transcriptEntryRead, s.transcriptEntryPost))
	mux.HandleFunc("GET /api/v1/runs/{id}/artifacts/{kind}", s.getPost(s.artifactRead, s.artifactPost))
	// Trace & Cost: standalone item/run cost attribution, execution DAG, and turn/tool waterfall.
	mux.HandleFunc("GET /api/v1/trace/items", s.get(s.traceItemsPayload))
	mux.HandleFunc("GET /api/v1/trace/items/{id}", s.get(s.traceItemPayload))
	mux.HandleFunc("GET /api/v1/trace/runs/{runId}", s.getPost(s.traceRunRead, s.traceRunPost))
	// The admin browser: a read-only, schema-validated view of the store's own tables
	// (admin.go). It takes no SQL from the client.
	mux.HandleFunc("GET /api/v1/admin/tables", s.get(s.adminTablesPayload))
	mux.HandleFunc("GET /api/v1/admin/tables/{table}", s.get(s.adminTablePayload))
	mux.HandleFunc("GET /api/v1/admin/tables/{table}/rows/{rowid}", s.get(s.adminRowPayload))
	// The live channel: an upgrade, then an invalidation frame per change (design §4.2).
	// It reads through the same read-only handle as the routes above, so watching costs
	// the store nothing a refresh does not.
	mux.HandleFunc("GET /api/v1/ws", s.wsHandler())
	if s.devReloadDir != "" {
		mux.HandleFunc("GET "+devReloadPath, s.devReloadHandler)
	}
	// The browser's account of the page loads it timed (perfhttp.go). It is the one route
	// that is not a GET, and it writes only to the performance log, never to the store.
	mux.HandleFunc("POST "+clientTimingPath, s.clientTimingHandler)
	// An unknown `/api/v1/` path is a caller's mistake, and it must not fall through to
	// the index page: a client that receives HTML where it expected JSON would read a
	// routing bug as a data bug.
	mux.HandleFunc("GET /api/v1/", func(w http.ResponseWriter, req *http.Request) {
		f := failure(codeUnknownRoute, "This page needs a newer server; restart with just observatory.")
		f.Snapshot = serverSnapshot{StorePath: s.storePath, SchemaVersion: s.schema, GeneratedAt: time.Now().UTC(), Build: s.build, VantageBaseURL: s.vantageBase, WritesEnabled: s.writeEnabled}
		writeJSON(w, f.status, *f)
	})
	mux.Handle("GET /", s.webHandler())
	return s.instrument(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, "/api/v1/") && req.URL.Path != clientTimingPath && !s.writeEnabled {
			s.writeFailure(w, codeReadOnly, "This server is read-only; restart tillr-view serve with --write to save ideas or move items.")
			return
		}
		if (req.Method != http.MethodGet && req.Method != http.MethodHead) || !strings.HasPrefix(req.URL.Path, "/api/v1/") {
			mux.ServeHTTP(w, req)
			return
		}
		s.openMu.Lock()
		if s.store == nil {
			s.openStore(req.Context())
		}
		if s.problem != nil {
			s.storeProblem(w, req)
			s.openMu.Unlock()
			return
		}
		// A successful handle and its schema never change. Release the publication
		// lock before serving, especially before a long-lived WebSocket upgrade.
		s.openMu.Unlock()
		mux.ServeHTTP(w, req)
	}))
}

// storeProblem answers every API route while the store is not one this face can read.
func (s *server) storeProblem(w http.ResponseWriter, req *http.Request) {
	f := failure(s.problem.code, "%s", s.problem.note)
	f.Snapshot = serverSnapshot{StorePath: s.storePath, SchemaVersion: s.schema, GeneratedAt: time.Now().UTC(), Build: s.build, VantageBaseURL: s.vantageBase, WritesEnabled: s.writeEnabled}
	writeJSON(w, f.status, *f)
}

// noFrontEndNote is what this face answers when it has no UI to serve. It names both
// remedies and both recipes, because the failure it reports is almost always a binary
// built the other way rather than a missing file: `just observatory <port>` embeds the
// front end, `just tillr-build` embeds it too, and a view built with neither has none.
const noFrontEndNote = "this binary carries no built front end: " +
	"pass --web-dist <dir> pointing at a `npm run build` output, " +
	"or serve the embedded form with `just observatory <port>` " +
	"(a `-tags observatory` build), and note that `just tillr-build` embeds it only when " +
	"tools/tillr-view/web/dist already exists"

// noFrontEndNoteFor is noFrontEndNote plus the two facts that decide which remedy applies:
// the program answering, and the revision it was built from. The pack delivers `tillr-view`
// as Go source with no built front end, so a run from PATH answers this every time — the
// message is correct and the reader still cannot tell that from a checkout whose `dist/`
// was never built, which is what the executable and the build stamp are for.
func (s *server) noFrontEndNoteFor() string {
	if s.build.FrontEnd != "none" {
		return "this process serves the API only; the board's UI is served by " + s.build.FrontEnd +
			"\n\nserving: " + s.build.String()
	}
	return noFrontEndNote + "\n\nserving: " + s.build.String() +
		"\nthe pack-delivered `tillr-view` on PATH never carries a front end: the UI comes from `just observatory <port>` (or `just observatory-dev <port>`) in the checkout"
}

// webHandler serves the built front end. Every path it does not carry an asset for
// answers index.html, so a view URL (`/runs`, `/admin/runs?after=5`, `/item/<id>`) is a
// URL an operator can paste and reload; an asset path that
// genuinely does not exist is still a 404, because inventing HTML for a missing script is
// a build bug rendered as a page.
func (s *server) webHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if s.web == nil {
			http.Error(w, s.noFrontEndNoteFor(), http.StatusNotFound)
			return
		}
		// `/api/v1/` has its own handler. Anything else under `/api` is a caller's mistake
		// and stays a 404: answering it with the index page would read a routing bug as a
		// data bug now that view URLs are real paths.
		if req.URL.Path == "/api" || strings.HasPrefix(req.URL.Path, "/api/") {
			http.NotFound(w, req)
			return
		}
		files := http.FileServerFS(s.web)
		// Vite names every built asset by its content hash, so an asset URL never changes
		// meaning and the browser may keep it; the page that names them must be revalidated
		// on every load, or a rebuilt board would load the previous build's scripts.
		w.Header().Set("Cache-Control", "no-cache")
		if req.URL.Path == "/" {
			if s.devReloadDir != "" {
				s.writeIndex(w)
				return
			}
			files.ServeHTTP(w, req)
			return
		}
		if _, err := fs.Stat(s.web, strings.TrimPrefix(path.Clean(req.URL.Path), "/")); err == nil {
			if strings.HasPrefix(req.URL.Path, "/assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			files.ServeHTTP(w, req)
			return
		}
		if path.Ext(req.URL.Path) != "" {
			http.NotFound(w, req)
			return
		}
		s.writeIndex(w)
	})
}

// writeIndex answers the built index document. With --web-dist it carries the live-reload
// script (devreload.go); otherwise it is the file as built.
func (s *server) writeIndex(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	index, err := fs.ReadFile(s.web, "index.html")
	if err != nil {
		http.Error(w, s.noFrontEndNoteFor(), http.StatusNotFound)
		return
	}
	if s.devReloadDir != "" {
		index = injectDevReload(index)
	}
	_, _ = w.Write(index)
}

// statusClientClosed is the status the perf log records for a read its client abandoned
// (nginx's 499). Nobody receives it; it keeps the abort out of the 5xx lines.
const statusClientClosed = 499

// payloadFunc answers one route's data. It runs inside a single read transaction, and its
// answer is wrapped in the cursor that transaction was taken at.
type payloadFunc func(r *store.Reader, req *http.Request) (any, *apiFailure)

// postTxFunc enriches a route's read-only SQLite result after the request's ReadTx has
// closed, so git subprocesses, tillr-trace subprocesses, and slow filesystem reads never
// hold a SQLite read snapshot open and pin the WAL.
type postTxFunc func(data any, req *http.Request) (any, *apiFailure)

// get wraps one payload in the snapshot envelope: the read transaction, the cursor and
// the JSON. Pinning one ReadTx per request is what makes "the two items and their runs"
// one moment rather than two (design §3.3).
func (s *server) get(fn payloadFunc) http.HandlerFunc { return s.serveRead(fn, nil, false) }

// getPost runs readFn inside a short ReadTx, closes ReadTx immediately, and then runs
// postFn outside the transaction for git, subprocess, or slow filesystem work.
func (s *server) getPost(readFn payloadFunc, postFn postTxFunc) http.HandlerFunc {
	return s.serveRead(readFn, postFn, false)
}

// getOutsideTx is get for a route whose answer is not read through this server's
// transaction: /why, which the drain plans in its own process and its own pinned read. The
// wrapper's transaction reads only the cursor and is closed before fn runs, so the planner's
// few hundred milliseconds do not hold the server's one store connection (store.OpenRead)
// and every other pane's read does not wait for them. fn is handed a nil Reader.
func (s *server) getOutsideTx(fn payloadFunc) http.HandlerFunc { return s.serveRead(fn, nil, true) }

func (s *server) serveRead(fn payloadFunc, postFn postTxFunc, outside bool) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		ctx := req.Context()
		perfNow := time.Now
		if s.perf != nil {
			perfNow = s.perf.now
		}
		var (
			data   any
			cursor serverSnapshot
			fail   *apiFailure
		)
		start := perfNow()
		err := s.store.ReadTx(ctx, func(r *store.Reader) error {
			head, err := r.EventHeadSeq()
			if err != nil {
				return err
			}
			cursor = serverSnapshot{
				WritesEnabled:  s.writeEnabled,
				StorePath:      s.storePath,
				SchemaVersion:  s.schema,
				EventHeadSeq:   head,
				GeneratedAt:    time.Now().UTC(),
				VantageBaseURL: s.vantageBase,
			}
			if !outside {
				data, fail = fn(r, req)
			}
			return nil
		})
		// Populate checkout freshness (which may shell out to git) after ReadTx closes.
		cursor.Build = s.currentBuild()
		if outside && err == nil {
			data, fail = fn(nil, req)
		} else if postFn != nil && err == nil && fail == nil {
			data, fail = postFn(data, req)
		}
		// /why is planned in the drain process's own pinned read transaction.
		// Its cursor belongs to that answer, not this earlier wrapper read.
		if planned, ok := data.(whyPayloadData); ok {
			cursor.EventHeadSeq = planned.head
			data = planned.raw
		}
		// payload is the read transaction and everything the route assembled inside it,
		// which for /why includes the planner it waited on (its own phase says how long).
		phase(ctx, "payload_ms", msSince(perfNow, start))
		// A client that went away is not a store fault. The browser cancels a read when a
		// newer one replaces it, and the cancelled context then fails the read (queued for
		// the one connection, or mid-query); answering that as store-unreadable logged 503s
		// for reads nobody was waiting on. It is logged as the abort it is.
		if ctx.Err() != nil {
			w.WriteHeader(statusClientClosed)
			return
		}
		encodeStart := perfNow()
		defer func() { phase(ctx, "encode_ms", msSince(perfNow, encodeStart)) }()
		if err != nil {
			f := failure(codeStoreUnreadable, "the store could not be read: %v", err)
			f.Snapshot = cursor
			writeJSON(w, f.status, *f)
			return
		}
		if fail != nil {
			if fail.Snapshot.GeneratedAt.IsZero() {
				fail.Snapshot = cursor
			}
			writeJSON(w, fail.status, *fail)
			return
		}
		if doc, ok := data.(traceDocument); ok {
			// Downloads are standard trace documents, not the view's record envelope.
			writeJSON(w, http.StatusOK, doc.Body)
			return
		}
		writeJSON(w, http.StatusOK, apiResponse{Snapshot: cursor, Data: data})
	}
}

// writeJSON writes one answer. A failure to encode would be a bug in a struct this
// package defines, so it is answered as a 500 rather than a truncated body.
func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	clean, err := withoutPrices(body)
	if err != nil {
		http.Error(w, "encoding the response failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	if err := enc.Encode(clean); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-view: encoding the response: %v\n", err)
	}
}

// sourceState is one read source as this response found it.
type sourceState struct {
	Path  string `json:"path"`
	State string `json:"state"`
	Note  string `json:"note,omitempty"`
}

// sourceStates says which sources a response was assembled from, because "no runs" and
// "no reader for a run's recorded streams" are different answers.
type sourceStates struct {
	Store   sourceState `json:"store"`
	LoopDir sourceState `json:"loop_dir"`
	Trace   sourceState `json:"trace"`
}

func (s *server) sources() sourceStates {
	loop := sourceState{Path: s.obs.loopDir, State: "present"}
	if _, err := os.Stat(s.obs.loopDir); err != nil {
		loop.State = "absent"
		loop.Note = "no tick has written record files here"
	}
	trace := sourceState{Path: s.obs.trace.bin, State: s.obs.trace.state, Note: s.obs.trace.note}
	store := sourceState{Path: s.storePath, State: "present"}
	if s.problem != nil {
		// The store is the one source a response cannot be assembled without, so its
		// condition is the same verdict the API answers, spelled for a client that renders
		// a source panel rather than switching on an error code.
		store.State = s.problem.state
		store.Note = s.problem.note
	}
	return sourceStates{
		Store:   store,
		LoopDir: loop,
		Trace:   trace,
	}
}

// drainSummary is the drain's own account of itself.
type drainSummary struct {
	// Restarts is the answer to the latest answered restart request of each role, keyed
	// `drain` and `view`: the header's record of the last roll. A role never asked has no key.
	Restarts map[string]restart.Answer `json:"restarts,omitempty"`
	// RestartPending is the newest unanswered restart request of each role, keyed `drain`
	// and `view`: a restart asked for and not yet answered. A role with none has no key.
	RestartPending        map[string]restart.Request `json:"restart_pending,omitempty"`
	Active                bool                       `json:"active"`
	Session               *loopSession               `json:"session"`
	SessionState          string                     `json:"session_state,omitempty"`
	SessionNote           string                     `json:"session_note"`
	SessionGraceMS        int64                      `json:"session_grace_ms"`
	RunningRuns           int                        `json:"running_runs"`
	Ticks                 int                        `json:"ticks"`
	Dispatched            int                        `json:"dispatched"`
	Landed                int                        `json:"landed"`
	Rejected              int                        `json:"rejected"`
	InfraFailures         *int                       `json:"infra_failures"`
	TotalCostUSD          *float64                   `json:"total_cost_usd"`
	UnreportedRuns        int                        `json:"unreported_runs"`
	CostUnreportedRuns    int                        `json:"cost_unreported_runs"`
	LastStopReason        *string                    `json:"last_stop_reason"`
	Stop                  *stopExplanation           `json:"stop"`
	RepeatedStop          *repeatedStop              `json:"repeated_stop,omitempty"`
	Profile               *profileSummary            `json:"profile,omitempty"`
	Cutoff                *heavy.CutoffState         `json:"cutoff,omitempty"`
	DispatchIntakeSources []string                   `json:"dispatch_intake_sources,omitempty"`
	HeartbeatIntervalMS   int64                      `json:"heartbeat_interval_ms"`
	StopNote              string                     `json:"stop_note"`
	LastDecision          *dispatchView              `json:"last_decision"`
	// Build is the drain build that wrote the newest loop result, and BuildNote says why
	// there is none. A record written before the stamp existed is a build that cannot be
	// named, which the board draws as such rather than as a current build (build.go in
	// tillr-drain, and the same distinction the server's own build stamp makes).
	Build     *drainBuild `json:"build"`
	BuildNote string      `json:"build_note"`
	// GateMS is the most recent tick's gate wall time and GateBudgetMS the budget it was
	// measured against. They are pointers because a store that has measured no gate is a
	// different answer from a gate that took zero milliseconds, and the board says so in
	// words rather than drawing a zero-length bar.
	GateMS       *int64 `json:"gate_ms"`
	GateBudgetMS *int64 `json:"gate_budget_ms"`
	// GateTrend is the last few ticks' gate times, oldest first: "the gate got slower" as a
	// number with a date rather than an impression. It is the same table GateMS is read
	// from, bounded so one board request does not carry a month of ticks.
	GateTrend []gateTick `json:"gate_trend"`
}

// gateTick is one tick's gate time in the board's trend.
// stopExplanation is the account written by the drain, not UI-generated advice.
type stopExplanation = stop.Explanation

type gateTick struct {
	TickID     string `json:"tick_id"`
	AtMS       int64  `json:"at_ms"`
	GateMS     int64  `json:"gate_ms"`
	BudgetMS   int64  `json:"budget_ms"`
	OverBudget bool   `json:"over_budget"`
}

// gateTrendLimit bounds the trend the board carries. Twenty ticks is more than a screen of
// bars and less than a night's drain, and the whole table is still there for a reader who
// wants it: the board shows the recent shape, not the archive.
const gateTrendLimit = 20

// laneView preserves the lease state and separately reports active/settling work.
type laneView struct {
	WorkState     string `json:"work_state"`
	Group         string `json:"group,omitempty"`
	GroupNote     string `json:"group_note,omitempty"`
	HeldItemID    string `json:"held_item_id,omitempty"`
	LaneID        string `json:"lane_id"`
	State         string `json:"state"`
	RunID         string `json:"run_id"`
	LeasedUntilMS *int64 `json:"leased_until_ms"`
}

// dispatchView is one loop decision: what the tick chose and why.
type dispatchView struct {
	DecisionID   string `json:"decision_id"`
	ItemID       string `json:"item_id"`
	LaneID       string `json:"lane_id"`
	RunID        string `json:"run_id"`
	Action       string `json:"action"`
	Reason       string `json:"reason"`
	DispatchedMS int64  `json:"dispatched_at_ms"`
	PassID       string `json:"pass_id,omitempty"`
}

func dispatchViews(rows []storeDispatch) []dispatchView {
	out := make([]dispatchView, 0, len(rows))
	for _, d := range rows {
		out = append(out, dispatchView{d.DecisionID, d.ItemID, d.LaneID, d.RunID, d.Action, d.Reason, d.DispatchedMS, d.PassID})
	}
	return out
}

// runSummary is a run as the item list carries it: the row, and what the store knows of
// its spend.
type runSummary struct {
	RunID       string   `json:"run_id"`
	ItemID      string   `json:"item_id"`
	LaneID      string   `json:"lane_id"`
	Backend     string   `json:"backend"`
	Seat        string   `json:"seat,omitempty"`
	Workflow    string   `json:"workflow,omitempty"`
	Node        string   `json:"node,omitempty"`
	State       string   `json:"state"`
	ExitCode    *int     `json:"exit_code"`
	StartedMS   int64    `json:"started_at_ms"`
	FinishedMS  int64    `json:"finished_at_ms"`
	CostUSD     *float64 `json:"cost_usd"`
	UsageTokens *int64   `json:"usage_tokens"`
}

func summarizeRun(r storeRun) runSummary {
	return runSummary{
		RunID:       r.RunID,
		ItemID:      r.ItemID,
		LaneID:      r.LaneID,
		Backend:     r.Backend,
		Seat:        r.Seat,
		Workflow:    r.Workflow,
		Node:        r.Node,
		State:       r.State,
		ExitCode:    r.ExitCode,
		StartedMS:   r.StartedAtMS,
		FinishedMS:  r.FinishedAtMS,
		CostUSD:     r.CostUSD,
		UsageTokens: r.UsageTokens,
	}
}

// itemView is one item as the snapshot lists it: the projected state an operator reads,
// with the machinery subordinated to the attempt history. Place is counted in the full order,
// carried beside the order it produced: a client told the order and not the token could
// not say where the next item goes.
type itemView struct {
	Kind             string               `json:"kind,omitempty"`
	ItemID           string               `json:"item_id"`
	Title            string               `json:"title"`
	Category         string               `json:"category,omitempty"`
	RoadmapMilestone string               `json:"roadmap_milestone,omitempty"`
	Place            int                  `json:"place,omitempty"`
	Projected        itemProjection       `json:"projected_state"`
	UpdatedAtMS      int64                `json:"updated_at_ms"`
	CostUSD          *float64             `json:"cost_usd"`
	LatestDecision   *dispatchView        `json:"latest_decision"`
	LatestRun        *runSummary          `json:"latest_run"`
	BlockedBy        []string             `json:"blocked_by"`
	SplitProgress    string               `json:"split_progress,omitempty"`
	SplitPart        *whySplitPart        `json:"split_part,omitempty"`
	DeferralSummary  *deferralSummaryView `json:"deferral_summary,omitempty"`
	DeferredFrom     *deferralOriginView  `json:"deferred_from,omitempty"`
	UnblocksCount    int                  `json:"unblocks_count,omitempty"`
	OwedProofs       []owedProof          `json:"owed_proofs,omitempty"`
	LiveProofFlags   []liveProofFlag      `json:"live_proof_flags,omitempty"`
}

// snapshotData is the two-item drain view: every item projected, with its runs and the
// stage each run reached.
type snapshotData struct {
	Charter         string                  `json:"charter,omitempty"`
	Completes       string                  `json:"completes,omitempty"`
	FinishedByState map[string]int          `json:"finished_by_state,omitempty"`
	Push            *pushSummary            `json:"push,omitempty"`
	Alarms          []alarms.Alarm          `json:"alarms,omitempty"`
	OwedProofs      []queueOwedProofSummary `json:"owed_proofs,omitempty"`

	// NeedsYou and Draining are the two top-level lists of the whole-life view.
	NeedsYou []lifeListRow `json:"needs_you"`
	Draining []lifeListRow `json:"draining"`

	Sources    sourceStates `json:"sources"`
	Counts     boardCounts  `json:"counts"`
	Drain      drainSummary `json:"drain_summary"`
	Lanes      []laneView   `json:"lanes"`
	Items      []itemView   `json:"items"`
	RecentRuns []runSummary `json:"recent_runs"`
}

// boardCounts is the header's numbers: the board's own tallies, computed once here so
// every client does not recount the same records per frame. ByState is keyed by the same
// seven spellings itemProjection.State answers; Dispatchable is an in-queue item with no
// unmet blocker, by the rule the drain planner decides on; Blocked is the items whose
// projected state is blocked; and RunsLive is the runs the store still calls running.
type boardCounts struct {
	ByState      map[string]int `json:"by_state"`
	Dispatchable int            `json:"dispatchable"`
	Blocked      int            `json:"blocked"`
	RunsLive     int            `json:"runs_live"`
	// QuestionHolds is the items whose latest decision is a question hold: the count the
	// header's Questions control shows. It is the planner's own answer, read from the store's
	// dispatch rows, so the header and the rail cannot disagree about what is waiting on a
	// ruling. The questions route answers the index's list; this count is the planner's.
	QuestionHolds int `json:"question_holds"`
	// OpenLandingCalls is the landing calls still parked on the worker: offered and neither
	// answered nor closed, including one landed with the proof pending.
	OpenLandingCalls int `json:"open_landing_calls"`
	// PendingOutsideWorkCount is the count of item_followups rows with disposition in ('pending-triage', 'held-at-limit').
	PendingOutsideWorkCount int `json:"pending_outside_work_count,omitempty"`
	// HeldOutsideWorkCount is kept as a compatibility alias for PendingOutsideWorkCount.
	HeldOutsideWorkCount    int `json:"held_outside_work_count,omitempty"`
	UnsharedWorkingMethods  int `json:"unshared_working_methods,omitempty"`
	CandidateWorkingMethods int `json:"candidate_working_methods,omitempty"`
	SuspectWorkingMethods   int `json:"suspect_working_methods,omitempty"`
}

// terminalItemStates are the states an item waits no longer on: an edge naming one of
// them is a met blocker, not an unmet one. They are the store's spellings, because the
// edge names an item and the projection is what reads it.
var terminalItemStates = map[string]bool{
	itemmeta.StateLanded: true, itemmeta.StateClosed: true, itemmeta.StateResolvedElsewhere: true,
}

// liveRunState is the projected state of a run whose lane is still leased. It is the
// `runs` state, not the lane's: a reader asking "which runs are live" is asking a question
// about runs, and `running` is the spelling every other read of that table uses.
const liveRunState = "running"

// laneStateLeased is `run.LaneStateLeased`, spelled here for the same reason
// allocateKind is: this module reads lanes, it does not lease them.
const laneStateLeased = "leased"

// liveRuns projects the runs the store holds a lease on but no terminal row for, oldest
// first. A lane with no run id, a lane that is not leased, and a run that already has a row
// are all skipped: the row is authoritative whenever it exists, because only the terminal
// write knows a run's exit code and finish time.
func liveRuns(lanes []storeLane, known []storeRun, allocations map[string]allocation) []storeRun {
	have := make(map[string]bool, len(known))
	for _, run := range known {
		have[run.RunID] = true
	}
	var out []storeRun
	for _, lane := range lanes {
		ids := lane.ActiveNodes
		if len(ids) == 0 {
			ids = []string{lane.RunID}
		}
		for _, id := range ids {
			if lane.State != laneStateLeased || id == "" {
				continue
			}
			if have[id] {
				// A continued group member, or a continued single run (a resume newer
				// than its row), has an earlier terminal segment on its same run row.
				// Keep one row and project its current lease.
				for i := range known {
					if known[i].RunID == id && (len(lane.ActiveNodes) > 0 || lane.ResumedSeq > known[i].EventSeq) {
						known[i].State = liveRunState
						known[i].FinishedAtMS = 0
						known[i].ExitCode = nil
					}
				}
				continue
			}
			allocated, ok := allocations[id]
			if !ok {
				// The lease exists and the allocation event does not: the item and the start
				// are unknown, so there is no run to project. The lane row still renders as
				// leased, which is the honest half of the answer.
				continue
			}
			out = append(out, storeRun{
				RunID:       id,
				ItemID:      allocated.ItemID,
				LaneID:      lane.LaneID,
				Backend:     allocated.Backend,
				Seat:        allocated.Seat,
				Workflow:    allocated.Workflow,
				Node:        allocated.Node,
				State:       liveRunState,
				StartedAtMS: allocated.StartedAtMS,
			})
		}
	}
	return out
}

// snapshotShared is what the snapshot's build keeps between requests: the board as of one
// store stamp, pre-cleaned JSON for the large invariant slices so polls do not re-strip or
// re-encode them, and the clock-independent alarms the quota alarms are added to.
type snapshotShared struct {
	data               snapshotData
	alarms             *alarms.Stored
	counts             json.RawMessage
	lanes              json.RawMessage
	items              json.RawMessage
	recentRuns         json.RawMessage
	runningWorkSummary runningWorkSummary
	runningWorkInUse   map[string]bool
}

type snapshotTxState struct {
	built          *snapshotShared
	drain          drainSummary
	activeAlarms   []alarms.Alarm
	pushStamp      storeStamp
	hasPushStamp   bool
	storedPush     *pushSummary
	storedHostedCI []hostedci.Target
}

// snapshotRead runs inside ReadTx to collect all SQLite state for /api/v1/snapshot
// without running git subprocesses or filesystem stats.
func (s *server) snapshotRead(r *store.Reader, req *http.Request) (any, *apiFailure) {
	now := s.clock().UTC()
	if req != nil {
		if rawNow := req.URL.Query().Get("now"); rawNow != "" {
			parsed, err := time.Parse(time.RFC3339, rawNow)
			if err != nil {
				return nil, failure(codeBadQuery, "now %q is not an RFC 3339 timestamp: %v", rawNow, err)
			}
			now = parsed.UTC()
		}
	}
	// Whether the loop is live is clock-derived (the heartbeat's age), so it is read per
	// request and is part of the key: the board is rebuilt when the loop goes quiet.
	session, active, sessionState, sessionNote, err := readLoopSessionState(r, now)
	if err != nil {
		return nil, unreadable(err)
	}
	var sessionLanes []string
	if session != nil {
		sessionLanes = session.Lanes
	}
	recovered := active && session != nil && session.EndedAtMS == nil && now.UnixMilli()-session.StartedAtMS >= repeatedStopRecoveryWindow.Milliseconds()
	key := fmt.Sprintf("active=%t state=%q note=%q recovered=%t lanes=%s", active, sessionState, sessionNote, recovered, strings.Join(sessionLanes, ","))
	answer, fail := s.snapshotShare.get(req.Context(), r, key, func() string { return loopResultsStamp(s.obs.loopDir) }, func() shareBuild {
		built, fail := s.snapshotBuild(r, req, session, active, sessionState, sessionNote)
		if fail != nil {
			return shareBuild{failure: fail}
		}
		return shareBuild{value: built}
	})
	if fail != nil {
		return nil, fail
	}
	built := answer.(*snapshotShared)
	drain := built.data.Drain
	drain.Session = session
	policy, err := alarms.ReadPolicy(s.root, s.policyRef)
	if err != nil {
		return nil, unreadable(err)
	}
	activeAlarms, err := built.alarms.At(r, now, policy)
	if err != nil {
		return nil, unreadable(err)
	}
	st := &snapshotTxState{
		built:        built,
		drain:        drain,
		activeAlarms: activeAlarms,
	}
	if built.data.Completes == "landing" {
		if stamp, serr := readStoreStamp(r); serr == nil {
			st.pushStamp = stamp
			st.hasPushStamp = true
		}
		st.storedPush = readPushSummaryStore(r)
	}
	st.storedHostedCI, err = readHostedCIStore(context.WithoutCancel(req.Context()), r)
	if err != nil {
		return nil, unreadable(err)
	}
	return st, nil
}

// snapshotPost finishes /api/v1/snapshot after ReadTx has closed, running git ref checks
// for push summary and hosted CI without pinning state.db-wal.
func (s *server) snapshotPost(raw any, req *http.Request) (any, *apiFailure) {
	st := raw.(*snapshotTxState)
	built := st.built
	sources := s.sources()
	var pushVal *pushSummary
	if built.data.Completes == "landing" {
		buildPush := func() shareBuild {
			// The git reads belong to the answer, not to the request that happened to build it.
			ctx := context.WithoutCancel(req.Context())
			summary := fillPushSummaryGit(ctx, s.root, st.storedPush)
			deps, ok := pushRefDeps(s.root, summary)
			return shareBuild{value: summary, deps: deps, uncached: !ok}
		}
		if st.hasPushStamp {
			pushed, fail := s.pushShare.getWithStamp(req.Context(), st.pushStamp, "push", nil, buildPush)
			if fail != nil {
				return nil, fail
			}
			pushVal = pushed.(*pushSummary)
		} else {
			out := buildPush()
			if out.failure != nil {
				return nil, out.failure
			}
			pushVal = out.value.(*pushSummary)
		}
	}
	hostedCI := enrichHostedCI(context.WithoutCancel(req.Context()), s.root, st.storedHostedCI)
	cleanDrain, err := marshalClean(st.drain)
	if err != nil {
		return nil, failure(codeStoreUnreadable, "encoding snapshot drain summary: %v", err)
	}
	cleanSources, err := marshalClean(sources)
	if err != nil {
		return nil, failure(codeStoreUnreadable, "encoding snapshot sources: %v", err)
	}
	cleanFinishedByState, err := marshalClean(built.data.FinishedByState)
	if err != nil {
		return nil, failure(codeStoreUnreadable, "encoding snapshot finished_by_state: %v", err)
	}
	rwPayload := runningWorkPayload{Summary: built.runningWorkSummary}
	if err := fillRunningWorkFS(&rwPayload, s.root, s.obs.laneRoot, built.runningWorkInUse, s.clock().UTC()); err != nil {
		return nil, unreadable(err)
	}
	cleanRunningWork, err := marshalClean(rwPayload.Summary)
	if err != nil {
		return nil, failure(codeStoreUnreadable, "encoding snapshot running_work: %v", err)
	}
	wire := map[string]any{
		"completes":         built.data.Completes,
		"counts":            built.counts,
		"drain_summary":     cleanDrain,
		"finished_by_state": cleanFinishedByState,
		"items":             built.items,
		"lanes":             built.lanes,
		"recent_runs":       built.recentRuns,
		"running_work":      cleanRunningWork,
		"sources":           cleanSources,
	}
	if built.data.Charter != "" {
		wire["charter"] = built.data.Charter
	}
	if wire["needs_you"], err = marshalClean(built.data.NeedsYou); err != nil {
		return nil, failure(codeStoreUnreadable, "encoding snapshot needs_you: %v", err)
	}
	if wire["draining"], err = marshalClean(built.data.Draining); err != nil {
		return nil, failure(codeStoreUnreadable, "encoding snapshot draining: %v", err)
	}
	if len(st.activeAlarms) > 0 {
		cleanAlarms, err := marshalClean(st.activeAlarms)
		if err != nil {
			return nil, failure(codeStoreUnreadable, "encoding snapshot alarms: %v", err)
		}
		wire["alarms"] = cleanAlarms
	}
	if len(built.data.OwedProofs) > 0 {
		cleanOwed, err := marshalClean(built.data.OwedProofs)
		if err != nil {
			return nil, failure(codeStoreUnreadable, "encoding snapshot owed_proofs: %v", err)
		}
		wire["owed_proofs"] = cleanOwed
	}
	if pushVal != nil {
		cleanPush, err := marshalClean(pushVal)
		if err != nil {
			return nil, failure(codeStoreUnreadable, "encoding snapshot push: %v", err)
		}
		wire["push"] = cleanPush
	}
	if len(hostedCI) > 0 {
		cleanHosted, err := marshalClean(hostedCI)
		if err != nil {
			return nil, failure(codeStoreUnreadable, "encoding snapshot hosted_ci: %v", err)
		}
		wire["hosted_ci"] = cleanHosted
	}
	if sysCPU, err := readLatestSystemCPU(req.Context(), s.storePath); err == nil && sysCPU != nil {
		cleanSysCPU, err := marshalClean(sysCPU)
		if err != nil {
			return nil, failure(codeStoreUnreadable, "encoding snapshot system_cpu: %v", err)
		}
		wire["system_cpu"] = cleanSysCPU
	}
	return precleaned{wire}, nil
}

func (s *server) snapshotBuild(r *store.Reader, req *http.Request, session *loopSession, active bool, sessionState, sessionNote string) (*snapshotShared, *apiFailure) {
	out := snapshotData{}
	declared, err := definition.ForReader(r)
	if err != nil {
		return nil, unreadable(err)
	}
	out.Charter = declared.Name
	out.Completes = declared.Parsed.Completes
	allStateCounts, err := readItemStateCounts(r)
	if err != nil {
		return nil, unreadable(err)
	}
	out.FinishedByState = finishedByStateFromCounts(declared.Parsed.AllFinished(), allStateCounts)
	stored, err := alarms.ReadStored(r)
	if err != nil {
		return nil, unreadable(err)
	}
	ideas, err := ideaIDs(r)
	if err != nil {
		return nil, unreadable(err)
	}
	dead, err := deadRunsReader(r, s.loopDir())()
	if err != nil {
		dead = map[string]bool{}
	}
	laneRows, err := readLanesWith(r, func() (map[string]bool, error) { return dead, nil })
	if err != nil {
		laneRows = nil
	}
	liveStoreRuns, _ := readLiveRuns(r)
	liveStoreRuns = reconcileDeadRuns(liveStoreRuns, dead)
	var extraItemIDs []string
	for _, run := range liveStoreRuns {
		if run.ItemID != "" {
			extraItemIDs = append(extraItemIDs, run.ItemID)
		}
	}
	items, err := readActiveItems(r, extraItemIDs)
	if err != nil {
		return nil, unreadable(err)
	}
	activeItemIDs := make([]string, len(items))
	for i, it := range items {
		activeItemIDs[i] = it.ItemID
	}
	itemRuns, _ := readRunsForItems(r, activeItemIDs)
	itemRuns = reconcileDeadRuns(itemRuns, dead)
	runs := make([]storeRun, 0, len(itemRuns)+len(liveStoreRuns))
	seenRunIDs := make(map[string]bool, len(itemRuns)+len(liveStoreRuns))
	for _, run := range itemRuns {
		if !seenRunIDs[run.RunID] {
			seenRunIDs[run.RunID] = true
			runs = append(runs, run)
		}
	}
	for _, run := range liveStoreRuns {
		if !seenRunIDs[run.RunID] {
			seenRunIDs[run.RunID] = true
			runs = append(runs, run)
		}
	}
	sort.Slice(runs, func(i, j int) bool {
		if runs[i].StartedAtMS != runs[j].StartedAtMS {
			return runs[i].StartedAtMS < runs[j].StartedAtMS
		}
		return runs[i].RunID < runs[j].RunID
	})
	// The attempt history is the planner's, and it is read from the table rather than from
	// the leases below: a retry is a second attempt at finished work, so a run a lease
	// projects is not evidence the item has run before. Scope to queued items so snapshot
	// cost scales O(active_items) instead of O(total_events).
	history, err := readiness.ReadForItems(r, readinessRuns(runs), queuedItemIDs(items))
	if err != nil {
		return nil, unreadable(err)
	}
	// A run that is still going has no `runs` row — the terminal write creates it — so the
	// board used to say "the store records no run" about a lane that was working at that
	// moment, and counted zero running. The lane's claim is the live record, and it is
	// already in hand; the run's start is the run.allocate event the same transaction
	// appended. Projecting one from the other is what makes the surface agree with the
	// lease. Measured 2026-11-14 during the first real drain: lane-1 `leased` on
	// run-item-obs-filter-20261114T063154Z, `runs_live: 0`, `running_runs: 0`.
	allocations, allocErr := readAllocationsFor(r, activeAllocationRunIDs(laneRows, runs))
	var projectedLiveRuns []storeRun
	if allocErr == nil {
		projectedLiveRuns = liveRuns(laneRows, runs, allocations)
		runs = append(runs, projectedLiveRuns...)
	}
	recentRuns, _ := readRecentRuns(r, 10)
	recentRuns = reconcileDeadRuns(recentRuns, dead)
	recentSeen := make(map[string]bool, len(recentRuns))
	for _, rr := range recentRuns {
		recentSeen[rr.RunID] = true
	}
	for _, lr := range projectedLiveRuns {
		if !recentSeen[lr.RunID] {
			recentRuns = append(recentRuns, lr)
		}
	}
	var missingSeatRunIDs []string
	seenMissingSeat := map[string]bool{}
	for i := range runs {
		if runs[i].Seat == "" && runs[i].RunID != "" && !seenMissingSeat[runs[i].RunID] {
			seenMissingSeat[runs[i].RunID] = true
			missingSeatRunIDs = append(missingSeatRunIDs, runs[i].RunID)
		}
	}
	for i := range recentRuns {
		if recentRuns[i].Seat == "" && recentRuns[i].RunID != "" && !seenMissingSeat[recentRuns[i].RunID] {
			seenMissingSeat[recentRuns[i].RunID] = true
			missingSeatRunIDs = append(missingSeatRunIDs, recentRuns[i].RunID)
		}
	}
	for id, a := range allocations {
		if a.Seat == "" && id != "" && !seenMissingSeat[id] {
			seenMissingSeat[id] = true
			missingSeatRunIDs = append(missingSeatRunIDs, id)
		}
	}
	dispatchedSeats := map[string]string{}
	if len(missingSeatRunIDs) > 0 {
		if fetchedSeats, seatsErr := dispatchSeatsFor(r, missingSeatRunIDs); seatsErr == nil {
			dispatchedSeats = fetchedSeats
			for i := range runs {
				if runs[i].Seat == "" {
					runs[i].Seat = dispatchedSeats[runs[i].RunID]
				}
			}
			for i := range recentRuns {
				if recentRuns[i].Seat == "" {
					recentRuns[i].Seat = dispatchedSeats[recentRuns[i].RunID]
				}
			}
		}
	}
	candidates, _ := readCandidatesForItems(r, activeItemIDs)
	candidateIDs := make([]string, len(candidates))
	for i, c := range candidates {
		candidateIDs[i] = c.CandidateID
	}
	attempts, _ := readAttemptsForCandidates(r, candidateIDs)
	dispatches, _ := readDispatchesForItems(r, activeItemIDs)
	byResult, _ := readAttemptResultCounts(r)
	actionCounts, _ := readDispatchActionCounts(r)
	lastDecisionRow, _ := readLastDispatch(r)

	runsByID := map[string]storeRun{}
	for _, run := range runs {
		runsByID[run.RunID] = run
	}
	var configured []string
	if session != nil {
		configured = session.Lanes
	}
	heldByLane, err := readHeldByLaneForOpenItems(r)
	if err != nil {
		return nil, unreadable(err)
	}
	laneRows = ensureConfiguredStoreLanes(laneRows, configured, heldByLane)
	configuredSet := make(map[string]bool, len(configured))
	configuredOrder := make(map[string]int, len(configured))
	for idx, id := range configured {
		if id != "" && !configuredSet[id] {
			configuredSet[id] = true
			configuredOrder[id] = idx
		}
	}
	out.Lanes = make([]laneView, 0, len(laneRows))
	for _, l := range laneRows {
		ws := laneWorkState(l, runsByID[l.RunID])
		group, groupNote := classifyLaneGroup(l.LaneID, ws, configuredSet, heldByLane)
		heldItem := ""
		if h, ok := heldByLane[l.LaneID]; ok {
			heldItem = h.ItemID
		}
		out.Lanes = append(out.Lanes, laneView{
			LaneID: l.LaneID, State: l.State, RunID: l.RunID, LeasedUntilMS: l.LeasedUntilMS,
			WorkState: ws, Group: group, GroupNote: groupNote, HeldItemID: heldItem,
		})
	}
	if len(configuredSet) > 0 {
		sort.SliceStable(out.Lanes, func(i, j int) bool {
			gi, gj := laneGroupOrder(out.Lanes[i].Group), laneGroupOrder(out.Lanes[j].Group)
			if gi != gj {
				return gi < gj
			}
			if out.Lanes[i].Group == laneGroupConfigured {
				return configuredOrder[out.Lanes[i].LaneID] < configuredOrder[out.Lanes[j].LaneID]
			}
			return naturalLaneLess(out.Lanes[i].LaneID, out.Lanes[j].LaneID)
		})
	}
	totalCost, costSeen, unreported, costUnreported, err := readGlobalSpendSummary(r)
	if err != nil {
		return nil, unreadable(err)
	}
	runsByItem := map[string][]storeRun{}
	for _, run := range runs {
		runsByItem[run.ItemID] = append(runsByItem[run.ItemID], run)
	}
	enqueued := enqueuedCandidates(candidates, attempts)
	lastDispatch := map[string]dispatchView{}
	for _, d := range dispatchViews(dispatches) {
		lastDispatch[d.ItemID] = d
	}
	// The loop's latest question hold per item. The store records the decision, so the
	// board can say "held for a ruling" without reading Vantage's index on every snapshot;
	// the index itself is the questions route's read, on demand.
	holds := questionHolds(dispatches)
	// The scheduling edges are what a blocked item waits on, so they are read here and
	// handed to the projection: an item shown as blocked with nothing it waits on would
	// be a state with no cause.
	edgesByItem, err := readEdgesForItems(r, activeItemIDs)
	if err != nil {
		return nil, unreadable(err)
	}

	// The store answers its rows by item_id; the board is ordered by the queue's rank.
	sort.SliceStable(items, func(i, j int) bool {
		return rankBefore(items[i].Rank, items[i].ItemID, items[j].Rank, items[j].ItemID)
	})
	states := itemStates(items)
	findings := itemFindings(items)
	var missingBlockerIDs []string
	seenMissingBlocker := map[string]bool{}
	for _, edges := range edgesByItem {
		for _, edge := range edges {
			if edge.BlockedBy != "" && states[edge.BlockedBy] == "" && !seenMissingBlocker[edge.BlockedBy] {
				seenMissingBlocker[edge.BlockedBy] = true
				missingBlockerIDs = append(missingBlockerIDs, edge.BlockedBy)
			}
		}
	}
	for _, it := range items {
		if depID, ok := strings.CutPrefix(it.Waiter, "item:"); ok && depID != "" && states[depID] == "" && !seenMissingBlocker[depID] {
			seenMissingBlocker[depID] = true
			missingBlockerIDs = append(missingBlockerIDs, depID)
		}
	}
	if len(missingBlockerIDs) > 0 {
		extraStates, extraFindings, err := readItemStatesAndFindingsByIDs(r, missingBlockerIDs)
		if err != nil {
			return nil, unreadable(err)
		}
		for id, st := range extraStates {
			states[id] = st
		}
		for id, f := range extraFindings {
			if f {
				findings[id] = true
			}
		}
	}
	part, partErr := shadowpartition.PartitionSnapshotForItems(r, activeItemIDs)
	if partErr != nil {
		part = shadowpartition.Partition{}
	}
	// The four figures are boardCountsOf's, not this loop's: the same function answers
	// `tillr view status --store`, so the two faces cannot disagree (§5.6).
	counts := boardCountsOfWithPartitionStates(part, items, runs, candidates, attempts, edgesByItem, holds, history, states, findings)
	// Add counts for terminal items omitted from the active-items query so counts.by_state
	// stays accurate without loading all terminal rows into Go.
	loadedTerminal := map[string]int{}
	for _, it := range items {
		if terminalItemStates[it.State] {
			loadedTerminal[it.State]++
		}
	}
	for rawState, projState := range map[string]string{
		"landed":             "landed",
		"closed":             "closed",
		"resolved-elsewhere": "resolved_elsewhere",
	} {
		if rem := allStateCounts[rawState] - loadedTerminal[rawState]; rem > 0 {
			counts.ByState[projState] += rem
		}
	}
	shadowStatePartitionForItems(r, activeItemIDs, logShadow)
	allCalls, err := readLandingCalls(r)
	if err != nil {
		return nil, unreadable(err)
	}
	counts.OpenLandingCalls = openLandingCalls(allCalls)
	heldOW, err := readHeldOutsideWorkCount(r)
	if err != nil {
		return nil, unreadable(err)
	}
	counts.PendingOutsideWorkCount = heldOW
	counts.HeldOutsideWorkCount = heldOW
	if wmCounts, err := readWorkingMethodCounts(r); err != nil {
		return nil, unreadable(err)
	} else if wmCounts != nil {
		counts.UnsharedWorkingMethods = wmCounts.Unshared
		counts.CandidateWorkingMethods = wmCounts.Candidate
		counts.SuspectWorkingMethods = wmCounts.Suspect
	}
	places := itemPlaces(items)
	unblocksCounts := unblocksCountsForItems(declared.Parsed, items, edgesByItem)
	splitProgress, splitParts, err := splitSnapshotDecorations(r, activeItemIDs)
	if err != nil {
		return nil, unreadable(err)
	}
	if len(splitParts) > 0 {
		existing := make(map[string]bool, len(items))
		for _, it := range items {
			existing[it.ItemID] = true
		}
		var missingSplitParts []string
		for pid := range splitParts {
			if !existing[pid] {
				missingSplitParts = append(missingSplitParts, pid)
			}
		}
		if len(missingSplitParts) > 0 {
			sort.Strings(missingSplitParts)
			extraParts, err := readItemsByIDs(r, missingSplitParts)
			if err != nil {
				return nil, unreadable(err)
			}
			if len(extraParts) > 0 {
				items = append(items, extraParts...)
				sort.SliceStable(items, func(i, j int) bool {
					return rankBefore(items[i].Rank, items[i].ItemID, items[j].Rank, items[j].ItemID)
				})
				for _, it := range extraParts {
					states[it.ItemID] = it.State
					if it.HasFinding {
						findings[it.ItemID] = true
					}
				}
			}
		}
	}
	deferralSummaries, deferralOrigins, err := readAllItemDeferrals(r)
	if err != nil {
		return nil, unreadable(err)
	}
	liveProofs, err := readLiveProofSnapshot(r, s.root, items, edgesByItem)
	if err != nil {
		return nil, unreadable(err)
	}
	if len(liveProofs.OwedByItem) > 0 {
		existing := make(map[string]bool, len(items))
		for _, it := range items {
			existing[it.ItemID] = true
		}
		var missingOwed []string
		for id := range liveProofs.OwedByItem {
			if !existing[id] {
				missingOwed = append(missingOwed, id)
			}
		}
		if len(missingOwed) > 0 {
			sort.Strings(missingOwed)
			extraOwed, err := readItemsByIDs(r, missingOwed)
			if err != nil {
				return nil, unreadable(err)
			}
			if len(extraOwed) > 0 {
				items = append(items, extraOwed...)
				sort.SliceStable(items, func(i, j int) bool {
					return rankBefore(items[i].Rank, items[i].ItemID, items[j].Rank, items[j].ItemID)
				})
				for _, it := range extraOwed {
					states[it.ItemID] = it.State
					if it.HasFinding {
						findings[it.ItemID] = true
					}
				}
			}
		}
	}
	out.OwedProofs = liveProofs.QueueOwed
	out.Items = make([]itemView, 0, len(items))
	for _, it := range items {
		itemRuns := runsByItem[it.ItemID]
		var active *storeRun
		var latest *storeRun
		var cost float64
		costSeenItem := false
		for i := range itemRuns {
			run := itemRuns[i]
			if run.State == "running" {
				active = &itemRuns[i]
			}
			latest = &itemRuns[i]
			if run.CostUSD != nil {
				cost += *run.CostUSD
				costSeenItem = true
			}
		}
		var enqueuedCandidate *storeCandidate
		if c, ok := enqueued[it.ItemID]; ok {
			enqueuedCandidate = &c
		}
		blockers := []string{}
		for _, edge := range edgesByItem[it.ItemID] {
			blockers = append(blockers, edge.BlockedBy)
		}
		waitingOn := waitingOnTargets(edgesByItem[it.ItemID], states)
		projected := ProjectItemStateFromPartition(part.Of(it.ItemID), it, enqueuedCandidate, active, waitingOn, holds[it.ItemID])
		projectClosedBlockers(&projected, closedBlockersFor(it, edgesByItem[it.ItemID], states, findings))
		view := itemView{
			BlockedBy:        blockers,
			ItemID:           it.ItemID,
			Title:            it.Title,
			Category:         it.Category,
			RoadmapMilestone: it.RoadmapMilestone,
			Place:            places[it.ItemID],
			UpdatedAtMS:      it.UpdatedAtMS,
			Projected:        projected,
			UnblocksCount:    unblocksCounts[it.ItemID],
		}
		if costSeenItem {
			view.CostUSD = &cost
		}
		if d, ok := lastDispatch[it.ItemID]; ok {
			view.LatestDecision = &d
		}
		if latest != nil {
			summary := summarizeRun(*latest)
			view.LatestRun = &summary
		}
		if it.Kind != "" {
			view.Kind = it.Kind
		} else if ideas[it.ItemID] {
			view.Kind = "idea"
		}
		if prog, ok := splitProgress[it.ItemID]; ok {
			view.SplitProgress = prog
		}
		if sp, ok := splitParts[it.ItemID]; ok {
			view.SplitPart = sp
		}
		if sum, ok := deferralSummaries[it.ItemID]; ok {
			view.DeferralSummary = sum
		}
		if orig, ok := deferralOrigins[it.ItemID]; ok {
			view.DeferredFrom = orig
		}
		if owed := liveProofs.OwedByItem[it.ItemID]; len(owed) > 0 {
			view.OwedProofs = owed
		}
		if flags := transitiveLiveProofFlags(edgesByItem, it.ItemID, liveProofs); len(flags) > 0 {
			view.LiveProofFlags = flags
		}
		out.Items = append(out.Items, view)
	}
	out.Counts = counts
	storedGraphs, err := readGraphstoreItemsFor(r, activeItemIDs)
	if err != nil {
		return nil, unreadable(err)
	}
	out.NeedsYou, out.Draining = splitTopLevel(lifeListRows(out.Items, storedGraphs))
	running := counts.RunsLive

	// The summary reports only counts the store actually holds. A tick is not a dispatch
	// row: one tick writes a row per item it considered, so a tick that held two items and
	// dispatched one wrote three. The stop reason is the loop's own result file beside those
	// records; a loop that has not written one answers an absence with a note, never a
	// guessed reason.
	loopResult := s.obs.newestLoopResult()
	snapNow := s.clock().UTC()
	if req != nil && req.URL != nil {
		if rawNow := req.URL.Query().Get("now"); rawNow != "" {
			if parsed, err := time.Parse(time.RFC3339, rawNow); err == nil {
				snapNow = parsed.UTC()
			}
		}
	}
	repeatedStop := repeatedStopIfUnrecovered(s.obs.repeatedLoopStop(), active, session, snapNow)
	stopReason, stopNote, loopBuild, buildNote := loopResult.Stop, loopResult.Note, loopResult.Build, loopResult.BuildNote
	stop := loopResult.Explanation
	tickCount, _ := countTicks(r)
	// A live loop's running build is what it published when it started or adopted a
	// restart; the terminal result names only the last loop that stopped. Also suppress
	// an older stop record when a newer un-ended loop session exists (its start or latest
	// heartbeat is newer than the stop record), so a previous session's stop never renders
	// as STOPPED above a newer session's heartbeat.
	stopOlderThanSession := false
	if session != nil && session.EndedAtMS == nil {
		sessionNewestMS := max(session.StartedAtMS, session.RefreshedAtMS)
		var stopMS int64
		if stop != nil && stop.AtMS > 0 {
			stopMS = stop.AtMS
		} else if !loopResult.Env.CreatedAt.IsZero() {
			stopMS = loopResult.Env.CreatedAt.UnixMilli()
		}
		if stopMS > 0 && sessionNewestMS > stopMS {
			stopOlderThanSession = true
		}
	}
	if active || stopOlderThanSession {
		stopReason, stopNote, stop = "", "", nil
	}
	if active {
		if fact, err := restart.ReadBuild(r, restart.RoleDrain); err != nil {
			return nil, unreadable(err)
		} else if fact != nil {
			loopBuild = &drainBuild{Revision: fact.Revision, Time: fact.Time, Modified: fact.Modified, Digest: fact.Digest, Executable: fact.Executable}
			buildNote = ""
		}
	}
	if !active && stopReason == "fault" && (sessionState == sessionStateStopped || sessionState == sessionStateNone) {
		sessionState = sessionStateFault
	}
	out.Drain = drainSummary{
		UnreportedRuns:      unreported,
		CostUnreportedRuns:  costUnreported,
		Active:              active,
		Session:             session,
		SessionState:        sessionState,
		SessionNote:         sessionNote,
		SessionGraceMS:      SessionGraceMS,
		RunningRuns:         running,
		Ticks:               tickCount,
		Dispatched:          actionCounts["dispatch"],
		Landed:              byResult["landed"],
		Rejected:            byResult["isolated"] + byResult["refused"],
		StopNote:            stopNote,
		Stop:                stop,
		RepeatedStop:        repeatedStop,
		HeartbeatIntervalMS: HeartbeatIntervalMS,
		Build:               loopBuild,
		BuildNote:           buildNote,
	}
	if prof, _, err := readProfileState(s.root); err == nil && prof != nil {
		out.Drain.Profile = prof
	}
	var rm heavy.CutoffState
	if err := heavy.ReadCutoffFromReader(r, &rm); err == nil && rm.Cutoff != nil {
		out.Drain.Cutoff = &rm
	}
	if ds, err := readDispatchIntakeSourcesFromReader(r); err == nil && len(ds) > 0 {
		out.Drain.DispatchIntakeSources = ds
	}
	for _, role := range []string{restart.RoleDrain, restart.RoleView} {
		state, err := restart.ReadState(r, role)
		if err != nil {
			return nil, unreadable(err)
		}
		if state.Latest != nil {
			if out.Drain.Restarts == nil {
				out.Drain.Restarts = map[string]restart.Answer{}
			}
			out.Drain.Restarts[role] = *state.Latest
		}
		if n := len(state.Pending); n > 0 {
			if out.Drain.RestartPending == nil {
				out.Drain.RestartPending = map[string]restart.Request{}
			}
			out.Drain.RestartPending[role] = state.Pending[n-1]
		}
	}
	if stopReason != "" {
		out.Drain.LastStopReason = &stopReason
	}
	if costSeen {
		out.Drain.TotalCostUSD = &totalCost
	}
	if lastDecisionRow != nil {
		last := dispatchViews([]storeDispatch{*lastDecisionRow})[0]
		out.Drain.LastDecision = &last
	}
	// The gate's own wall time, per tick and as a trend. A store written by a drain that had
	// no tick table answers no rows, and the board says the gate has not been measured rather
	// than drawing a zero.
	if ticks, err := readRecentDrainTicks(r, gateTrendLimit); err == nil {
		if gate := gateSummaryOf(ticks); gate != nil {
			out.Drain.GateMS = gate.LastMS
			out.Drain.GateBudgetMS = gate.BudgetMS
			out.Drain.GateTrend = gate.Trend
		}
	}

	out.RecentRuns = make([]runSummary, 0, len(recentRuns))
	start := 0
	if len(recentRuns) > 10 {
		start = len(recentRuns) - 10
	}
	for _, run := range recentRuns[start:] {
		out.RecentRuns = append(out.RecentRuns, summarizeRun(run))
	}
	countsRaw, err := marshalClean(out.Counts)
	if err != nil {
		return nil, unreadable(err)
	}
	lanesRaw, err := marshalClean(out.Lanes)
	if err != nil {
		return nil, unreadable(err)
	}
	itemsRaw, err := marshalClean(out.Items)
	if err != nil {
		return nil, unreadable(err)
	}
	recentRaw, err := marshalClean(out.RecentRuns)
	if err != nil {
		return nil, unreadable(err)
	}
	rwPayload, rwInUse, err := buildRunningWorkStore(r, s.root, s.obs.laneRoot, s.obs.loopDir, session, s.clock().UTC(), &runningWorkInputs{
		items:           items,
		laneRows:        laneRows,
		runs:            runs,
		allocations:     allocations,
		dispatchedSeats: dispatchedSeats,
		dead:            dead,
	})
	if err != nil {
		return nil, unreadable(err)
	}
	return &snapshotShared{
		data:               out,
		alarms:             stored,
		counts:             countsRaw,
		lanes:              lanesRaw,
		items:              itemsRaw,
		recentRuns:         recentRaw,
		runningWorkSummary: rwPayload.Summary,
		runningWorkInUse:   rwInUse,
	}, nil
}

// unreadable answers a store read that failed for a reason other than a missing subject:
// the section cannot be answered, and saying so is the answer. A table the store does not
// carry is its own code — a store written by a program that never linked that utility's
// package answers a question with an absence, and the remedy is a different writer, not a
// readable store.
func unreadable(err error) *apiFailure {
	if isMissingTable(err) {
		return failure(codeTableAbsent, "this store does not carry a table this route reads: %v", err)
	}
	return failure(codeStoreUnreadable, "the store could not be read: %v", err)
}

// documentData is one item's design document as metadata, never as text: the pane shows a
// frontmatter card, the count of open questions a parse found, the path and a link into
// Vantage, which owns the rendering (design §8.3, ledger `OQ-OBD2`). The document's prose
// is served by the tool that authored the dialect, so this face carries none of it.
type documentData struct {
	LastDesigner *designerView `json:"last_designer"`
	ItemID       string        `json:"item_id"`
	// Path is the document's path relative to the served root, slash-separated — the
	// spelling Vantage's `#/` route takes, and the one the pane shows. The resolved
	// absolute path is deliberately not the answer: a link built from it would be a path
	// the viewer cannot resolve, and two spellings of one path on one screen is how a
	// reader learns to distrust both.
	Path string `json:"path"`
	// Frontmatter is the document's metadata card, and null when the document opens with
	// no frontmatter block — a state the pane names rather than drawing as five blanks.
	Frontmatter *frontmatter.DocumentFrontmatter `json:"frontmatter"`
	// Anchor is the fragment of the item's body_ref — the section a reader is owed — and
	// empty when body_ref names some other document than the one answered here. An anchor
	// into a different file is a lie, and silence is the honest answer (design §8.3).
	Anchor string `json:"anchor"`
	// OpenQuestions is the count of open questions Vantage's index reports for the
	// document, and null when the index could not answer. It is a pointer so "unknown" is
	// a null rather than a zero a reader would read as a finished design (design §8.3).
	OpenQuestions *int `json:"open_questions"`
	// QuestionsState names which answer this is: questions-ok (the tool's list, possibly
	// empty), questions-unknown (the tool was absent, failed or timed out), or
	// design-doc-missing (the tree does not hold the file; the route refuses that case
	// above, so it is the status face's answer to make).
	QuestionsState string `json:"questions_state"`
	// Bytes is the document's size, so a reader can tell a stub from a document without
	// opening it.
	Bytes int `json:"bytes"`
}

// documentLinkPath answers the path a Vantage link spells: the document's path relative to
// the served root, with forward slashes because a link is a URL. A document outside the
// root — an absolute design_doc the operator configured, which this face takes as given —
// answers its absolute path, because there is no relative spelling of it to offer.
func documentLinkPath(root, resolved string) string {
	base, err := filepath.Abs(root)
	if err != nil {
		return filepath.ToSlash(resolved)
	}
	rel, err := filepath.Rel(base, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(resolved)
	}
	return filepath.ToSlash(rel)
}

// vantageBaseEnv is the user-scope setting the board's Vantage link is built from. It is an
// environment variable rather than a workspace file because one value serves every jail: the
// operator's Vantage runs once, on the host, and every board links to the same place
// (design §8.2).
const vantageBaseEnv = "TILLR_VANTAGE_BASE_URL"

// vantageBaseURL answers the configured base URL: the flag when it names one, and otherwise
// the user-scope environment setting. A trailing slash is removed so the link has one slash
// where the base and the path meet, and an unset value stays empty — the board draws the
// link and says it goes nowhere rather than guessing an address.
func vantageBaseURL(flagValue string) string {
	base := strings.TrimSpace(flagValue)
	if base == "" {
		base = strings.TrimSpace(os.Getenv(vantageBaseEnv))
	}
	return strings.TrimRight(base, "/")
}

// documentAnchor answers the fragment body_ref names, but only when body_ref and design_doc
// name the same file. Both references go through resolveDocument, so "the same document" here
// is the doc route's own answer to that question rather than a second, string-level guess:
// `./docs/design.md` and `docs/design.md` are one file, and an absolute reference that lands
// on it is too.
func documentAnchor(root, bodyRef, designDoc string) string {
	document, fragment, hasFragment := strings.Cut(bodyRef, "#")
	if !hasFragment || fragment == "" || document == "" || designDoc == "" {
		return ""
	}
	reference, err := resolveDocument(root, document)
	if err != nil {
		return ""
	}
	design, err := resolveDocument(root, designDoc)
	if err != nil {
		return ""
	}
	if reference != design {
		return ""
	}
	return fragment
}

type documentTxState struct {
	id       string
	item     storeItem
	designer *designerView
	linkPath string
}

// documentRead reads the item and its last designer inside ReadTx without touching the
// design doc file or Vantage index.
func (s *server) documentRead(r *store.Reader, req *http.Request) (any, *apiFailure) {
	id := req.PathValue("id")
	it, found, err := readItem(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	if !found {
		return nil, itemNotFound(id)
	}
	if it.DesignDoc == "" {
		return nil, failure(codeNoDesignDoc,
			"item %q names no design document: its criteria are the whole commitment", id)
	}
	linkPath := documentLinkPath(s.root, filepath.Join(s.root, it.DesignDoc))
	if filepath.IsAbs(it.DesignDoc) {
		linkPath = documentLinkPath(s.root, it.DesignDoc)
	}
	designer, err := readLastDesigner(r, linkPath)
	if err != nil {
		return nil, unreadable(err)
	}
	return &documentTxState{id: id, item: it, designer: designer, linkPath: linkPath}, nil
}

// documentPost reads the design document and Vantage questions outside ReadTx.
func (s *server) documentPost(rawState any, req *http.Request) (any, *apiFailure) {
	st := rawState.(*documentTxState)
	raw, path, err := readDocument(s.root, st.item.DesignDoc)
	if err != nil {
		code := codeDesignDocUnreadable
		switch {
		case errors.Is(err, errDocumentOutsideRoot):
			code = codeDesignDocOutsideRoot
		case errors.Is(err, errDesignDocMissing):
			code = codeDesignDocMissing
		}
		return nil, failure(code, "%s", err.Error())
	}
	// The index is reused only while the tree's Markdown is unchanged (vantagecache.go), so
	// a question answered in Vantage while the board runs leaves the count on the next read
	// rather than after a restart.
	answer := readQuestions(s.vantage.source(req.Context()), st.item.DesignDoc)
	return documentData{
		LastDesigner:   st.designer,
		ItemID:         st.id,
		Path:           documentLinkPath(s.root, path),
		Frontmatter:    frontmatter.ParseFrontmatter(string(raw)),
		Anchor:         documentAnchor(s.root, st.item.BodyRef, st.item.DesignDoc),
		OpenQuestions:  openQuestionCount(answer),
		QuestionsState: answer.State,
		Bytes:          len(raw),
	}, nil
}

type itemDetailHookResponse struct {
	Status  string          `json:"status"`
	Payload json.RawMessage `json:"payload,omitempty"`
	Detail  string          `json:"detail,omitempty"`
}

func withoutEnvKey(env []string, key string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env))
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			out = append(out, entry)
		}
	}
	return out
}

// itemDetailPayload is `GET /api/v1/items/{id}/detail`. It reads `body_ref` and
// the canonical `store.charter` declaration (or its legacy `store.definition` alias) in a short ReadTx and closes the SQLite reader before spawning the
// charter's `detail` hook subprocess.
func (s *server) itemDetailPayload(_ *store.Reader, req *http.Request) (any, *apiFailure) {
	id := req.PathValue("id")
	var (
		it       storeItem
		found    bool
		declared definition.Record
	)
	if err := s.store.ReadTx(req.Context(), func(r *store.Reader) error {
		var err error
		it, found, err = readItem(r, id)
		if err != nil || !found {
			return err
		}
		declared, err = definition.ForReader(r)
		return err
	}); err != nil {
		return nil, unreadable(err)
	}
	if !found {
		return nil, itemNotFound(id)
	}
	if it.BodyRef == "" || declared.Parsed.Hooks == nil || len(declared.Parsed.Hooks.Argv) == 0 || !slices.Contains(declared.Parsed.Hooks.Names, "detail") {
		return itemDetailHookResponse{Status: "absent"}, nil
	}
	timeout := s.detailHookTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	hookCtx, cancel := context.WithTimeout(req.Context(), timeout)
	defer cancel()

	argv := declared.Parsed.Hooks.Argv
	args := append(append([]string{}, argv[1:]...), "detail", "--body-ref", it.BodyRef, "--root", s.root)
	cmd := exec.CommandContext(hookCtx, argv[0], args...)
	if declared.Parsed.Completes != "landing" && s.root != "" {
		if absRoot, err := filepath.Abs(s.root); err == nil {
			cmd.Env = append(withoutEnvKey(os.Environ(), "GIT_CEILING_DIRECTORIES"), "GIT_CEILING_DIRECTORIES="+filepath.Dir(absRoot))
		}
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if errors.Is(hookCtx.Err(), context.DeadlineExceeded) && req.Context().Err() == nil {
		return itemDetailHookResponse{Status: "fault", Detail: fmt.Sprintf("detail hook timed out after %s", timeout)}, nil
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return itemDetailHookResponse{Status: "none"}, nil
		}
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return itemDetailHookResponse{Status: "fault", Detail: fmt.Sprintf("%v: %s", err, msg)}, nil
		}
		return itemDetailHookResponse{Status: "fault", Detail: err.Error()}, nil
	}
	env, err := record.Decode(stdout.Bytes())
	if err != nil {
		return itemDetailHookResponse{Status: "fault", Detail: fmt.Sprintf("malformed detail hook output: %v", err)}, nil
	}
	if env.Kind != "item.detail" {
		return itemDetailHookResponse{Status: "fault", Detail: fmt.Sprintf("unexpected detail hook record kind %q", env.Kind)}, nil
	}
	if len(bytes.TrimSpace(env.Payload)) == 0 {
		return itemDetailHookResponse{Status: "fault", Detail: "detail hook record omitted payload"}, nil
	}
	return itemDetailHookResponse{Status: "ok", Payload: env.Payload}, nil
}

// itemData is one item's dossier, including the open questions read from its design
// document when the item names one.
type itemData struct {
	Progress       []progressClaim     `json:"progress"`
	Idea           *ideaWords          `json:"idea,omitempty"`
	GraphRevisions []graphRevisionView `json:"graph_revisions"`
	GraphAttempts  []itemGraphAttempt  `json:"graph_attempts"`
	// Life is the whole-life graph: the stored item graph, or one node when none is stored.
	Life     itemLife         `json:"life"`
	Usage    usageSum         `json:"usage"`
	Comments *commentItemView `json:"comments,omitempty"`
	Item     itemDetail       `json:"item"`
	// PreservedWork and EndedWork are the item's saved edits: refs/tillr/preserved/<run> and
	// the unpruned refs/tillr/ended/<run>.
	PreservedWork  []preserved.PreservedWork `json:"preserved_work,omitempty"`
	EndedWork      []endedWorkView           `json:"ended_work,omitempty"`
	Criteria       []criterionView           `json:"criteria"`
	BlockedBy      []string                  `json:"blocked_by"`
	Unblocks       []string                  `json:"unblocks"`
	Decisions      []dispatchView            `json:"decisions"`
	Attempts       []attemptView             `json:"attempts"`
	Verdicts       []verdictView             `json:"verdicts"`
	ClosedBlockers []string                  `json:"closed_blockers"`
	Runs           []itemRunView             `json:"runs"`
	NextCursor     string                    `json:"next_cursor"`
	OwnerDecisions []ownerDecisionView       `json:"owner_decisions"`
	// LandingCalls are the item's landing calls, each with its derived state; ParkedOnCall is
	// true while its session is suspended on an unanswered one.
	LandingCalls []landingCallView `json:"landing_calls"`
	ParkedOnCall bool              `json:"parked_on_call"`
	// EarlyLandings are the item's early landings (cuts of its design documents that reached the
	// trunk ahead of its final landing) and EarlyCutRepairs the cut repairs waiting on a running writer.
	EarlyLandings   []earlyLandingView   `json:"early_landings"`
	EarlyCutRepairs []earlyCutRepairView `json:"early_cut_repairs"`
	// FinalLanding is the item's latest final landing, read from the landings table.
	FinalLanding *earlyLandingView `json:"final_landing"`
	// ItemFault is the item's active fault with its clearing fact; absent when none is active.
	ItemFault            *itemFaultView            `json:"item_fault,omitempty"`
	StateMoves           []stateMoveView           `json:"state_moves"`
	ReadyStepHold        *readyStepHoldView        `json:"ready_step_hold,omitempty"`
	ReadyStepTransitions []readyStepTransitionView `json:"ready_step_transitions,omitempty"`
	VerifyRefusals       []verifyRefusalView       `json:"verify_refusals"`
	LinkedAlerts         []watch.LinkedAlert       `json:"linked_alerts"`
	WorkSummary          string                    `json:"work_summary"`
	Split                *itemSplitView            `json:"split,omitempty"`
	// RequestWords and FiledBy are a filed request's own words and who filed it; a
	// document-backed item carries neither.
	RequestWords     string                 `json:"request_words,omitempty"`
	FiledBy          string                 `json:"filed_by,omitempty"`
	CitedDecisions   []waitingCitedDecision `json:"cited_decisions,omitempty"`
	Mover            string                 `json:"mover,omitempty"`
	ConflictRunID    string                 `json:"conflict_run_id,omitempty"`
	ConflictEvidence string                 `json:"conflict_evidence,omitempty"`
	Amendments       []amendmentView        `json:"amendments,omitempty"`
	RewriteCalls     []rewriteCallView      `json:"rewrite_calls,omitempty"`
	EditRevision     int                    `json:"edit_revision,omitempty"`
	EditHistory      []EditHistoryEntry     `json:"edit_history,omitempty"`
	FilingRead       *filingReadView        `json:"filing_read,omitempty"`
	DeferralSummary  *deferralSummaryView   `json:"deferral_summary,omitempty"`
	DeferredFrom     *deferralOriginView    `json:"deferred_from,omitempty"`
	AmendmentGaps    []amendmentGapView     `json:"amendment_gaps,omitempty"`
	LeftUndone       []leftUndoneView       `json:"left_undone,omitempty"`
	Followups        []outsideWorkView      `json:"followups,omitempty"`
	FollowupOrigins  []outsideWorkView      `json:"followup_origins,omitempty"`
	// Questions, QuestionsSource, and QuestionsState are the read-through of the design
	// document the item points at (status_store.go). Omitted when the item names no
	// design document.
	Questions       []question      `json:"questions,omitempty"`
	QuestionsSource string          `json:"questions_source,omitempty"`
	QuestionsState  string          `json:"questions_state,omitempty"`
	OwedProofs      []owedProof     `json:"owed_proofs,omitempty"`
	LiveProofFlags  []liveProofFlag `json:"live_proof_flags,omitempty"`
	LiveRuns        []liveRunView   `json:"live_runs,omitempty"`
}

// verdictView preserves each recorded judgment, not just the criterion's current state.
type verdictView struct {
	CriterionID         string                   `json:"criterion_id"`
	Verdict             string                   `json:"verdict"`
	Actor               string                   `json:"actor"`
	ActorKind           string                   `json:"actor_kind"`
	ClaimClass          string                   `json:"claim_class"`
	RecordedAt          string                   `json:"recorded_at"`
	Reason              string                   `json:"reason"`
	Evidence            []string                 `json:"evidence"`
	Findings            []verdictFindingView     `json:"findings,omitempty"`
	EarlierFindingFates []earlierFindingFateView `json:"earlier_finding_fates,omitempty"`
	Examined            *verdictExaminedView     `json:"examined,omitempty"`
}

// verdictFindingView mirrors the finding recorded in an item.verdict event.
type verdictFindingView struct {
	Kind  string   `json:"kind"`
	Case  string   `json:"case"`
	Paths []string `json:"paths"`
}

type itemDetail struct {
	SelectedWorkflow string   `json:"selected_workflow,omitempty"`
	WorkflowSource   string   `json:"workflow_source,omitempty"`
	ItemID           string   `json:"item_id"`
	Kind             string   `json:"kind,omitempty"`
	Title            string   `json:"title"`
	BodyRef          string   `json:"body_ref"`
	DesignDoc        string   `json:"design_doc"`
	IntakeSource     string   `json:"intake_source,omitempty"`
	Category         string   `json:"category,omitempty"`
	RoadmapMilestone string   `json:"roadmap_milestone,omitempty"`
	AllowedPaths     []string `json:"allowed_paths"`
	// Place is counted in the full order, just as in the snapshot.
	Rank       string         `json:"rank,omitempty"`
	AgeSeconds *int64         `json:"age_seconds"`
	Place      int            `json:"place,omitempty"`
	Projected  itemProjection `json:"projected_state"`
}

type criterionSupersessionView struct {
	Seq       int    `json:"seq"`
	PriorText string `json:"prior_text"`
	PriorHash string `json:"prior_hash,omitempty"`
	NewText   string `json:"new_text"`
	NewHash   string `json:"new_hash,omitempty"`
	Reason    string `json:"reason"`
	By        string `json:"by"`
	At        string `json:"at"`
}

type criterionView struct {
	CriterionID   string                      `json:"criterion_id"`
	Text          string                      `json:"text"`
	State         string                      `json:"state"`
	ClaimClass    string                      `json:"claim_class,omitempty"`
	LiveCheck     string                      `json:"live_check,omitempty"`
	Supersessions []criterionSupersessionView `json:"supersessions,omitempty"`
}

// attemptView is one candidate with everything that judged it.
type attemptView struct {
	Candidate  storeCandidate   `json:"candidate"`
	Landings   []landingView    `json:"landings"`
	GateRecord *artifactPayload `json:"gate_record"`
	Verdicts   *artifactPayload `json:"item_verdicts"`
}

type landingView struct {
	AttemptID   string `json:"attempt_id"`
	VerdictID   string `json:"verdict_id"`
	Result      string `json:"result"`
	Reason      string `json:"reason"`
	TrunkBefore string `json:"trunk_before"`
	TrunkAfter  string `json:"trunk_after"`
}

type itemTxState struct {
	out           itemData
	designDoc     string
	ideaSpec      *ideaWordsSpec
	attemptRunIDs []string
}

// itemRead collects all SQLite rows for `GET /api/v1/items/:id` inside ReadTx
// without spawning git or reading files from disk.
func (s *server) itemRead(r *store.Reader, req *http.Request) (any, *apiFailure) {
	archive, fail := parseArchiveQuery(req)
	if fail != nil {
		return nil, fail
	}
	id := req.PathValue("id")
	it, found, err := readItem(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	if !found {
		return nil, itemNotFound(id)
	}
	items, err := readItems(r)
	if err != nil {
		return nil, unreadable(err)
	}
	places := itemPlaces(items)
	out := itemData{
		Item: itemDetail{ItemID: it.ItemID, Kind: it.Kind, Title: it.Title, BodyRef: it.BodyRef,
			DesignDoc: it.DesignDoc, IntakeSource: it.IntakeSource, Category: it.Category, RoadmapMilestone: it.RoadmapMilestone, AllowedPaths: it.AllowedPaths, Place: places[it.ItemID], Rank: it.Rank},
		Criteria:       []criterionView{},
		BlockedBy:      []string{},
		Decisions:      []dispatchView{},
		Attempts:       []attemptView{},
		ClosedBlockers: []string{},
	}
	var filedAt sql.NullInt64
	if err := r.QueryRow(`SELECT MIN(ts) FROM events WHERE object_type='item' AND object_id=? AND kind=?`, id, item.RecordKind).Scan(&filedAt); err != nil {
		return nil, unreadable(err)
	}
	if filedAt.Valid {
		seconds := max(int64(0), (s.clock().UnixMilli()-filedAt.Int64)/1000)
		out.Item.AgeSeconds = &seconds
	}
	var children map[string]childrenView
	out.Progress, children, err = readWorkerRecords(r, "", id)
	if err != nil {
		return nil, unreadable(err)
	}
	ideaSpec, err := readIdeaWordsStore(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	if words, err := requestmeta.Words(r, id); err != nil {
		return nil, unreadable(err)
	} else if len(words) > 0 {
		out.RequestWords = strings.ToValidUTF8(string(words), "\uFFFD")
		if out.FiledBy, err = requestmeta.Filer(r, id); err != nil {
			return nil, unreadable(err)
		}
	}
	if conflicts, err := waitingConflictsForItems(r, []string{id}); err != nil {
		return nil, unreadable(err)
	} else if c, ok := conflicts[id]; ok && c.Status != "closed" && c.Status != "answered" {
		if len(c.CitedDecisions) > 0 {
			out.CitedDecisions = c.CitedDecisions
			out.Mover = c.Mover
			out.ConflictRunID = c.RunID
			out.ConflictEvidence = conflictEvidenceText(c.Text)
			if out.FiledBy == "" {
				out.FiledBy = c.FiledBy
			}
		} else if c.Mover != "" {
			out.Mover = c.Mover
		}
	}
	var graph string
	out.Item.SelectedWorkflow, out.Item.WorkflowSource, graph, err = workflowmeta.ReadSelection(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	out.Comments, err = readCommentItem(r, id, s.vantageBase)
	if err != nil {
		return nil, unreadable(err)
	}
	out.Amendments, out.RewriteCalls, err = readItemAmendmentsAndCalls(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	out.EditRevision, err = readItemEditRevision(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	out.EditHistory, err = readItemEditHistory(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	out.FilingRead, err = readItemFilingRead(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	out.DeferralSummary, out.DeferredFrom, err = readItemDeferrals(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	out.AmendmentGaps, err = readItemAmendmentGaps(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	out.LeftUndone, err = readItemLeftUndone(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	out.Verdicts, err = readItemVerdicts(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	out.ClosedBlockers, err = readClosedBlockers(r, id, it.Waiter)
	if err != nil {
		return nil, unreadable(err)
	}
	out.Followups, out.FollowupOrigins, err = readItemFollowups(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	criteria, _ := readCriteria(r, id)
	supersessions, err := readCriterionSupersessions(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	for _, c := range criteria {
		cv := criterionView{
			CriterionID: c.CriterionID,
			Text:        c.Text,
			State:       c.State,
			ClaimClass:  c.ClaimClass,
			LiveCheck:   c.LiveCheck,
		}
		for _, cs := range supersessions[c.CriterionID] {
			cv.Supersessions = append(cv.Supersessions, criterionSupersessionView{
				Seq:       cs.Seq,
				PriorText: cs.PriorText,
				PriorHash: cs.PriorHash,
				NewText:   cs.NewText,
				NewHash:   cs.NewHash,
				Reason:    cs.Reason,
				By:        cs.By,
				At:        cs.At,
			})
		}
		out.Criteria = append(out.Criteria, cv)
	}
	if allEdges, edgeAllErr := readAllEdges(r); edgeAllErr == nil {
		if liveProofs, lpErr := readLiveProofSnapshot(r, s.root, items, allEdges); lpErr == nil {
			if owed := liveProofs.OwedByItem[id]; len(owed) > 0 {
				out.OwedProofs = owed
			}
			if flags := transitiveLiveProofFlags(allEdges, id, liveProofs); len(flags) > 0 {
				out.LiveProofFlags = flags
			}
		}
	}
	if liveRuns, lrErr := readItemLiveRuns(r, id); lrErr == nil && len(liveRuns) > 0 {
		out.LiveRuns = liveRuns
	}
	edges, _ := readEdges(r, id)
	for _, e := range edges {
		out.BlockedBy = append(out.BlockedBy, e.BlockedBy)
	}
	out.Unblocks = []string{}
	unblockQuery := `SELECT item_id FROM item_edges WHERE blocked_by = ? ORDER BY item_id`
	if hasKind, err := hasItemEdgesKindColumn(r); err == nil && hasKind {
		unblockQuery = `SELECT item_id FROM item_edges WHERE blocked_by = ? AND COALESCE(NULLIF(kind, ''), '` + edgeKindBlockedBy + `') != '` + edgeKindDerivedFrom + `' ORDER BY item_id`
	}
	rows, edgeErr := r.Query(unblockQuery, id)
	if edgeErr != nil && !isMissingTable(edgeErr) {
		return nil, unreadable(edgeErr)
	}
	if edgeErr == nil {
		for rows.Next() {
			var dependent string
			if err := rows.Scan(&dependent); err != nil {
				rows.Close()
				return nil, unreadable(err)
			}
			out.Unblocks = append(out.Unblocks, dependent)
		}
		err := rows.Err()
		rows.Close()
		if err != nil {
			return nil, unreadable(err)
		}
	}
	dispatchRows, _ := readItemDispatches(r, id)
	out.Decisions = dispatchViews(dispatchRows)
	hold := questionHoldOf(dispatchRows)
	candidates, _ := readItemCandidates(r, id)
	attemptRunIDs := make([]string, 0, len(candidates))
	for _, c := range candidates {
		attempt := attemptView{Candidate: c, Landings: []landingView{}}
		landings, _ := readAttempts(r, c.CandidateID)
		for _, l := range landings {
			attempt.Landings = append(attempt.Landings, landingView{l.AttemptID, l.VerdictID, l.Result,
				l.Reason, l.TrunkBefore, l.TrunkAfter})
		}
		runID := ""
		if rows := dispatchRows; len(rows) > 0 {
			runID = rows[len(rows)-1].RunID
		}
		attemptRunIDs = append(attemptRunIDs, runID)
		out.Attempts = append(out.Attempts, attempt)
	}
	out.OwnerDecisions, err = readOwnerDecisions(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	itemCalls, err := readLandingCalls(r)
	if err != nil {
		return nil, unreadable(err)
	}
	out.LandingCalls = callsForItem(itemCalls, id)
	out.ParkedOnCall = parkedOnCall(out.LandingCalls)
	if out.EarlyLandings, out.EarlyCutRepairs, err = readItemEarlyStore(r, id); err != nil {
		return nil, unreadable(err)
	}
	if out.FinalLanding, err = readFinalLanding(r, id); err != nil {
		return nil, unreadable(err)
	}
	out.ItemFault, err = readItemFaultView(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	out.GraphRevisions, err = readGraphRevisions(r, id)
	if err != nil {
		return nil, failure(codeStoreUnreadable, "graph revisions could not read the store: %v", err)
	}
	out.StateMoves, err = readStateMoves(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	out.ReadyStepHold, err = readReadyStepHold(r, id, s.clock().UTC())
	if err != nil {
		return nil, unreadable(err)
	}
	out.ReadyStepTransitions, err = readReadyStepTransitions(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	progress, err := readItemProgress(r)
	if err != nil {
		return nil, unreadable(err)
	}
	out.WorkSummary = progress[id].Text()
	out.VerifyRefusals, err = readVerifyRefusals(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	linkedAlerts, err := watch.LinkedAlertsForItem(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	if linkedAlerts == nil {
		linkedAlerts = []watch.LinkedAlert{}
	}
	out.LinkedAlerts = linkedAlerts
	var active *storeRun
	itemRuns, runsNextCursor, err := readItemRunsPage(r, id, archive)
	if err != nil && !isMissingTable(err) {
		return nil, unreadable(err)
	}
	out.NextCursor = runsNextCursor
	dead, deadErr := deadRunsReader(r, s.loopDir())()
	if deadErr != nil {
		dead = map[string]bool{}
	}
	itemRuns = reconcileDeadRuns(itemRuns, dead)
	lanes, err := readLanesWith(r, func() (map[string]bool, error) { return dead, nil })
	if err != nil && !isMissingTable(err) {
		return nil, unreadable(err)
	}
	allocations, err := readAllocations(r)
	if err != nil {
		return nil, unreadable(err)
	}
	if archive.before == nil {
		for _, run := range liveRuns(lanes, itemRuns, allocations) {
			if run.ItemID == id {
				itemRuns = append(itemRuns, run)
			}
		}
	}
	// Preserve the usage summary's unfinished allocations, including lost leases.
	known := make(map[string]bool, len(itemRuns))
	for _, run := range itemRuns {
		known[run.RunID] = true
	}
	for runID, a := range allocations {
		if archive.before == nil && a.ItemID == id && !known[runID] {
			itemRuns = append(itemRuns, storeRun{RunID: runID, ItemID: id, LaneID: a.LaneID,
				Backend: a.Backend, Seat: a.Seat, Workflow: a.Workflow, Node: a.Node, StartedAtMS: a.StartedAtMS})
		}
	}
	out.Usage, err = sumUsage(r, itemRuns)
	if err != nil {
		return nil, unreadable(err)
	}
	sort.SliceStable(itemRuns, func(i, j int) bool {
		if itemRuns[i].StartedAtMS != itemRuns[j].StartedAtMS {
			return itemRuns[i].StartedAtMS < itemRuns[j].StartedAtMS
		}
		return itemRuns[i].RunID < itemRuns[j].RunID
	})
	out.Runs, err = readItemRunHistory(r, itemRuns)
	if err != nil {
		return nil, unreadable(err)
	}
	if out.EndedWork, err = readEndedWorkFor(r, func(e preserved.EndedWorkSaved) bool { return e.ItemID == id }); err != nil {
		return nil, unreadable(err)
	}
	if out.PreservedWork, err = readPreservedWorkFor(r, id); err != nil {
		return nil, unreadable(err)
	}
	out.GraphAttempts, err = readItemGraphIn(r, id, graph, itemRuns, children, s.loopDir())
	if err != nil {
		return nil, unreadable(err)
	}
	enrichItemGraphExecutions(r, out.GraphAttempts, itemRuns, lanes, s.obs.laneRoot)
	for i := range itemRuns {
		if itemRuns[i].State == "running" {
			active = &itemRuns[i]
		}
	}
	var enqueuedCandidate *storeCandidate
	for i := range candidates {
		if candidates[i].State == "enqueued" {
			enqueuedCandidate = &candidates[i]
		}
	}
	part, partErr := shadowpartition.PartitionSnapshot(r)
	if partErr != nil {
		part = shadowpartition.Partition{}
	}
	waitingOn := waitingOnTargets(edges, itemStates(items))
	out.Item.Projected = ProjectItemStateFromPartition(part.Of(it.ItemID), it, enqueuedCandidate, active, waitingOn, hold)
	projectClosedBlockers(&out.Item.Projected, out.ClosedBlockers)
	out.Split, err = readItemSplitView(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	if out.Life, err = readItemLife(r, id, out); err != nil {
		return nil, unreadable(err)
	}
	return &itemTxState{
		out:           out,
		designDoc:     it.DesignDoc,
		ideaSpec:      ideaSpec,
		attemptRunIDs: attemptRunIDs,
	}, nil
}

// itemPost finishes `GET /api/v1/items/:id` after ReadTx closes, running git
// (early-landing cut paths, committed idea words), live log reads, artifact reads,
// and Vantage lookups without holding a SQLite read snapshot.
func (s *server) itemPost(raw any, req *http.Request) (any, *apiFailure) {
	st := raw.(*itemTxState)
	out := st.out
	if st.designDoc != "" {
		answer := readQuestions(s.vantage.source(req.Context()), st.designDoc)
		out.Questions = answer.Questions
		out.QuestionsSource = st.designDoc
		out.QuestionsState = answer.State
	}
	if st.ideaSpec != nil {
		idea, err := s.fillIdeaWords(st.ideaSpec)
		if err != nil {
			return nil, unreadable(err)
		}
		out.Idea = idea
	}
	fillCutPaths(s.root, out.EarlyLandings, runGit)
	for i, runID := range st.attemptRunIDs {
		if runID == "" || i >= len(out.Attempts) {
			continue
		}
		gate := s.obs.readRunArtifact(runID, "gate.verdict", storeRun{}, false)
		out.Attempts[i].GateRecord = &gate
		verdicts := s.obs.readVerdictArtifacts(runID)
		out.Attempts[i].Verdicts = &verdicts
	}
	enrichItemGraphLiveSpend(out.GraphAttempts, s.obs.laneRoot)
	return out, nil
}

// stageView is one step of the seven-stage pipeline (design §4.1).
type stageView struct {
	Stage          string  `json:"stage"`
	Status         string  `json:"status"`
	StartedAtMS    *int64  `json:"started_at_ms"`
	FinishedAtMS   *int64  `json:"finished_at_ms"`
	EpistemicState string  `json:"epistemic_state"`
	Summary        string  `json:"summary"`
	RecordRef      *string `json:"record_ref"`
}

// runData is one run's header, its pipeline, its claims and its spend.
type runData struct {
	Run           runDetail                 `json:"run"`
	Stages        []stageView               `json:"stages"`
	ClaimChecks   []claimView               `json:"claim_checks"`
	Cost          costView                  `json:"-"`
	Usage         runUsage                  `json:"usage"`
	Completeness  completenessView          `json:"completeness"`
	PreservedWork []preserved.PreservedWork `json:"preserved_work,omitempty"`
	EndedWork     []endedWorkView           `json:"ended_work,omitempty"`
	// Timing is where the run's wall time went, and Schedule is the drain's own decisions
	// about the run, oldest first.
	Timing   runTiming       `json:"timing"`
	Schedule []scheduleEntry `json:"schedule"`
	// ShimRefusals and ShimBypasses are the lane shims' records for this run, read through tillr-trace.
	// They appear on Run Detail only, never on status or Home (OQ-LS4).
	ShimRefusals       []shimRecord      `json:"shim_refusals"`
	ShimBypasses       []shimRecord      `json:"shim_bypasses"`
	OutsideWork        []outsideWorkView `json:"outside_work,omitempty"`
	OutsideWorkSummary string            `json:"outside_work_summary,omitempty"`
}

type runDetail struct {
	RunID       string   `json:"run_id"`
	ItemID      string   `json:"item_id"`
	LaneID      string   `json:"lane_id"`
	Backend     string   `json:"backend"`
	Seat        string   `json:"seat,omitempty"`
	Workflow    string   `json:"workflow,omitempty"`
	Node        string   `json:"node,omitempty"`
	State       string   `json:"state"`
	ExitCode    *int     `json:"exit_code"`
	StartedMS   int64    `json:"started_at_ms"`
	FinishedMS  int64    `json:"finished_at_ms"`
	UsageTokens *int64   `json:"usage_tokens"`
	CostUSD     *float64 `json:"cost_usd"`
}

type claimView struct {
	Claim          string `json:"claim"`
	Status         string `json:"status"`
	Reason         string `json:"reason,omitempty"`
	EpistemicState string `json:"epistemic_state"`
	ObservedAt     string `json:"observed_at"`
}

// costView is a run's spend. Each field is a pointer because a number the source did not
// report is absent, not zero.
type costView struct {
	Turns        *int     `json:"turns"`
	Tokens       *int64   `json:"tokens"`
	CostTotalUSD *float64 `json:"cost_total_usd"`
	Note         string   `json:"note"`
}

// completenessView says which of the run's four evidence streams exist. A missing stream
// is a named gap, so a client cannot render it as "nothing happened".
type completenessView struct {
	LogState   string `json:"log_state"`
	ProcState  string `json:"proc_state"`
	GitState   string `json:"git_state"`
	BriefState string `json:"brief_state"`
	Note       string `json:"note"`
}

// runPayload is `GET /api/v1/runs/:id`.
func (s *server) runPayload(r *store.Reader, req *http.Request) (any, *apiFailure) {
	id := req.PathValue("id")
	run, found, err := readRunOrLiveIn(r, id, s.loopDir())
	if err != nil {
		return nil, unreadable(err)
	}
	if !found {
		return nil, runNotFound(id)
	}
	seat := run.Seat
	if seat == "" {
		dispatched, err := dispatchSeats(r)
		if err != nil {
			return nil, unreadable(err)
		}
		seat = dispatched[run.RunID]
	}
	out := runData{
		Run: runDetail{
			RunID:       run.RunID,
			ItemID:      run.ItemID,
			LaneID:      run.LaneID,
			Backend:     run.Backend,
			Seat:        seat,
			Workflow:    run.Workflow,
			Node:        run.Node,
			State:       run.State,
			ExitCode:    run.ExitCode,
			StartedMS:   run.StartedAtMS,
			FinishedMS:  run.FinishedAtMS,
			UsageTokens: run.UsageTokens,
			CostUSD:     run.CostUSD,
		},
		ClaimChecks:  []claimView{},
		ShimRefusals: []shimRecord{},
		ShimBypasses: []shimRecord{},
	}
	saved, err := preserved.ReadPreservedWork(r)
	if err != nil {
		return nil, unreadable(err)
	}
	for _, p := range saved {
		if p.RunID == id {
			out.PreservedWork = append(out.PreservedWork, p)
		}
	}
	if out.EndedWork, err = readEndedWorkFor(r, func(e preserved.EndedWorkSaved) bool { return e.RunID == id }); err != nil {
		return nil, unreadable(err)
	}
	out.Usage, err = readUsage(r, run)
	if err != nil {
		return nil, unreadable(err)
	}
	out.Stages = s.stages(r, run)
	// One read of the run's artifacts answers the timing proc fallback, the claims, the turn
	// count and the stream states: each read parses them again.
	read, readErr := s.obs.trace.run(id)
	out.Timing = computeRunTiming(run, out.Usage, s.obs.laneRoot, s.obs.loopDir, s.clock().UnixMilli(), procTimingFromTrace(read, readErr))
	if out.Schedule, err = readRunSchedule(r, run, s.obs.loopDir); err != nil {
		return nil, unreadable(err)
	}
	if out.OutsideWork, out.OutsideWorkSummary, err = readRunOutsideWork(r, id); err != nil {
		return nil, unreadable(err)
	}
	for _, c := range read.Claims {
		state := stateObserved
		if c.ObservedStatus == "unverified" {
			state = stateUnobservedSeam
		}
		out.ClaimChecks = append(out.ClaimChecks, claimView{c.ClaimText, c.ObservedStatus,
			c.DiscrepancyReason, state, c.ObservedAt})
	}
	if len(read.ShimRefusals) > 0 {
		out.ShimRefusals = read.ShimRefusals
	}
	if len(read.ShimBypasses) > 0 {
		out.ShimBypasses = read.ShimBypasses
	}
	out.Cost = costView{Tokens: run.UsageTokens, CostTotalUSD: run.CostUSD,
		Note: "the store holds the run's total tokens and cost; a turn count comes from the run's own log"}
	if readErr == nil && read.Found {
		turns := 0
		for _, e := range read.Events {
			if e.Kind == "llm.turn" {
				turns++
			}
		}
		out.Cost.Turns = &turns
	}
	out.Completeness = completenessView{LogState: "unread", ProcState: "unread",
		GitState: "unread", BriefState: "absent",
		Note: "the run's recorded streams were not read: its log, subprocess and git streams are unobserved, not empty"}
	switch {
	case !s.obs.trace.available():
		out.Completeness.Note += "; " + s.obs.trace.note
	case readErr != nil:
		out.Completeness.Note += "; " + readErr.Error()
	case read.Found:
		out.Completeness = completenessView{LogState: read.Row.LogState, ProcState: read.Row.ProcState,
			GitState: read.Row.GitState, BriefState: "absent",
			Note: "stream states are what tillr-trace read from this run's artifacts just now"}
	}
	brief := s.obs.readRunArtifact(id, "brief", run, false)
	if brief.Present {
		out.Completeness.BriefState = brief.EpistemicState
		if brief.ClobberWarning != nil {
			out.Completeness.BriefState = "lane_copy"
		}
	}
	return out, nil
}

// stages answers the seven-stage pipeline. A stage with no record is a gap that names
// itself: `absent` and `unobserved`, never a pass.
func (s *server) stages(r *store.Reader, run storeRun) []stageView {
	stages := []stageView{}
	add := func(stage, status, state, summary string, start, end *int64, ref *string) {
		stages = append(stages, stageView{Stage: stage, Status: status, StartedAtMS: start,
			FinishedAtMS: end, EpistemicState: state, Summary: summary, RecordRef: ref})
	}
	brief := s.obs.readRunArtifact(run.RunID, "brief", run, false)
	fence := s.obs.readRunArtifact(run.RunID, "fence", run, false)
	base := s.obs.readRunArtifact(run.RunID, "base_sha", run, false)
	stageSummary, stageState := "the run's staging inputs are not preserved", "absent"
	if brief.Present && fence.Present && base.Present {
		stageSummary, stageState = "brief, fence and base_sha are preserved for this run", brief.EpistemicState
	} else if brief.Present || fence.Present || base.Present {
		stageSummary, stageState = "some of the run's staging inputs are preserved", brief.EpistemicState
		if brief.ClobberWarning != nil {
			stageSummary = "the staging inputs are the lane's copies, which the next tick overwrites"
		}
	}
	add("stage", stageState, stageState, stageSummary, nil, nil, nil)

	add("run", run.State, stateObserved, "the store's run row", &run.StartedAtMS, &run.FinishedAtMS, nil)

	// The boundary and the fence have no per-run record yet: the loop checks them around
	// a tick and writes no file a run can be read from.
	add("boundary", "unobserved", stateUnobservedSeam,
		"the loop's boundary check is a tick-level bracket, and no per-run record of it is written", nil, nil, nil)
	fenceStatus := fence.EpistemicState
	add("fence", fenceStatus, fenceStatus, summaryOf(fence, "the run's fence"), nil, nil, pathRef(fence))

	gate := s.obs.readRunArtifact(run.RunID, "gate.verdict", run, false)
	gateSummary := "no gate record for this run"
	if gate.Present {
		gateSummary = "gate.verdict.json is there; its result is in the artifact body"
	}
	add("gate", presenceOr(gate, "recorded", "absent"), gate.EpistemicState, gateSummary, nil, nil, pathRef(gate))

	candidates, _ := readItemCandidates(r, run.ItemID)
	var landed *landingView
	for i := range candidates {
		attempts, _ := readAttempts(r, candidates[i].CandidateID)
		if len(attempts) > 0 {
			last := attempts[len(attempts)-1]
			landed = &landingView{last.AttemptID, last.VerdictID, last.Result, last.Reason,
				last.TrunkBefore, last.TrunkAfter}
		}
	}
	if landed != nil {
		add("land", landed.Result, stateObserved, "landing attempt "+landed.AttemptID, nil, nil, nil)
	} else {
		add("land", "absent", "absent", "no landing attempt names this item's candidates", nil, nil, nil)
	}

	verdicts := s.obs.readVerdictArtifacts(run.RunID)
	add("verdict", presenceOr(verdicts, "recorded", "absent"), verdicts.EpistemicState,
		"the item verdict records this run wrote", nil, nil, pathRef(verdicts))
	return stages
}

func summaryOf(p artifactPayload, fallback string) string {
	if p.Present {
		if p.Note != "" {
			return p.Note
		}
		return fallback + " is there"
	}
	if p.Note != "" {
		return p.Note
	}
	return fallback + " is absent"
}

func presenceOr(p artifactPayload, yes, no string) string {
	if p.Present {
		return yes
	}
	return no
}

func pathRef(p artifactPayload) *string {
	if p.Path == "" {
		return nil
	}
	path := p.Path
	return &path
}

// exchangesData is the inter-tool record list of one run.
type exchangesData struct {
	Run       string       `json:"run"`
	Exchanges []exchange   `json:"exchanges"`
	Sources   sourceStates `json:"sources"`
	Note      string       `json:"note,omitempty"`
}

// exchangesPayload is `GET /api/v1/runs/:id/exchanges`.
func (s *server) exchangesPayload(r *store.Reader, req *http.Request) (any, *apiFailure) {
	id := req.PathValue("id")
	if _, found, err := readRun(r, id); err != nil {
		return nil, unreadable(err)
	} else if !found {
		return nil, runNotFound(id)
	}
	out := exchangesData{Run: id, Exchanges: s.obs.exchanges(id), Sources: s.sources()}
	if !s.obs.trace.available() {
		out.Note = "only the supervisor's layer is observable: " + s.obs.trace.note
	}
	return out, nil
}

// timelineData is the waterfall of one run.
type timelineData struct {
	Run     string       `json:"run"`
	Spans   []span       `json:"spans"`
	Sources sourceStates `json:"sources"`
	Note    string       `json:"note,omitempty"`
}

type timelineTxState struct {
	id    string
	run   storeRun
	gates []storeGateSpan
	usage runUsage
}

// timelineRead collects the run, gate spans, and usage from SQLite inside ReadTx.
func (s *server) timelineRead(r *store.Reader, req *http.Request) (any, *apiFailure) {
	id := req.PathValue("id")
	run, found, err := readRun(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	if !found {
		return nil, runNotFound(id)
	}
	gates, err := readGateSpans(r, run.RunID)
	if err != nil {
		return nil, unreadable(err)
	}
	usage, err := readUsage(r, run)
	if err != nil {
		return nil, unreadable(err)
	}
	return &timelineTxState{id: id, run: run, gates: gates, usage: usage}, nil
}

// timelinePost runs tillr-trace and builds the timeline response outside ReadTx.
func (s *server) timelinePost(raw any, req *http.Request) (any, *apiFailure) {
	st := raw.(*timelineTxState)
	spans := s.buildRunSpans(st.run, st.gates)
	if len(st.usage.Turns) > 0 {
		kept := spans[:0]
		for _, sp := range spans {
			if sp.Category != "llm_turn" {
				kept = append(kept, sp)
			}
		}
		spans = kept
		parent := st.id + "/run"
		for i, turn := range st.usage.Turns {
			spans = append(spans, span{SpanID: fmt.Sprintf("%s/usage-turn/%d", st.id, i+1), ParentSpanID: &parent,
				LaneID: st.run.LaneID, Category: "llm_turn", Label: "turn " + turn.ID,
				StartedAtMS: usageClock(turn.StartedMS), FinishedAtMS: usageClock(turn.FinishedMS),
				TSSource: "harness_stream", EpistemicState: stateObserved, Status: "recorded",
				FirstOutputMS: turn.FirstOutputMS, OutputTPS: turn.OutputTPS, Model: turn.Model, Backend: st.run.Backend})
		}
	}
	out := timelineData{Run: st.id, Spans: spans, Sources: s.sources()}
	if !s.obs.trace.available() {
		out.Note = "the timeline is the store's run row plus the tick's record files; " + s.obs.trace.note
	}
	return out, nil
}

// gateSpanView is one bar of the Gate Check Waterfall. The nanosecond bounds cross the
// wire as decimal STRINGS: a Unix nanosecond value around 1.79e18 is above JavaScript's
// `Number.MAX_SAFE_INTEGER` (~9.007e15), and a JSON number that large silently loses its
// low digits in the browser. `started_at_ms` and `finished_at_ms` are the same instants
// as computed floats, which is all the bar's geometry needs — the exact value is beside
// them, and a test pins the round trip.
type gateSpanView struct {
	SpanID         string   `json:"span_id"`
	TraceID        string   `json:"trace_id"`
	ParentSpanID   string   `json:"parent_span_id"`
	CheckID        string   `json:"check_id"`
	Kind           string   `json:"kind"`
	Label          string   `json:"label"`
	Status         string   `json:"status"`
	StartUnixNano  string   `json:"start_unix_nano"`
	EndUnixNano    string   `json:"end_unix_nano"`
	StartedAtMS    *float64 `json:"started_at_ms"`
	FinishedAtMS   *float64 `json:"finished_at_ms"`
	WaitedMSJSON   string   `json:"waited_ms_json"`
	AttributesJSON string   `json:"attributes_json"`
	EpistemicState string   `json:"epistemic_state"`
}

// gateSkipView is one step the gate did not put a verdict on. It stays in the file rather
// than in the table: a landed gate skips ~22 steps, and one row per skip would make
// `gate_spans` mostly silence.
type gateSkipView struct {
	CheckID string `json:"check_id"`
	Kind    string `json:"kind"`
	Label   string `json:"label"`
	Reason  string `json:"reason"`
	Planned bool   `json:"planned"`
	Owed    bool   `json:"owed"`
}

// gateData is the Gate Check Waterfall of one run: the plan's own span, one span per
// executed check, and the steps the run did not ask.
type gateData struct {
	Run       string         `json:"run"`
	VerdictID string         `json:"verdict_id"`
	PlanSpan  *gateSpanView  `json:"plan_span"`
	Spans     []gateSpanView `json:"spans"`
	Skipped   []gateSkipView `json:"skipped_checks"`
	Summary   map[string]any `json:"summary,omitempty"`
	// Reused and Executed count the checks the evidence registry already held a pass for
	// and the checks the run ran, read from the run's gate.spans.json on demand.
	Reused   int          `json:"reused"`
	Executed int          `json:"executed"`
	Sources  sourceStates `json:"sources"`
	Note     string       `json:"note,omitempty"`
}

// gatePayload is `GET /api/v1/runs/:id/gate`. The executed spans come from the store's
// `gate_spans` table; the skipped steps come from the run's `gate.spans.json`, because
// they are the file's account of what the run did not ask and not rows in the table.
func (s *server) gatePayload(r *store.Reader, req *http.Request) (any, *apiFailure) {
	id := req.PathValue("id")
	if _, found, err := readRun(r, id); err != nil {
		return nil, unreadable(err)
	} else if !found {
		return nil, runNotFound(id)
	}
	rows, err := readGateSpans(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	out := gateData{Run: id, Spans: []gateSpanView{}, Skipped: []gateSkipView{}, Sources: s.sources()}
	for _, row := range rows {
		view := gateSpanViewOf(row)
		if row.CheckID == "plan" {
			out.PlanSpan = &view
			if out.VerdictID == "" {
				out.VerdictID = row.VerdictID
			}
			continue
		}
		out.Spans = append(out.Spans, view)
		if out.VerdictID == "" {
			out.VerdictID = row.VerdictID
		}
	}
	skipped, summary, note := s.readGateSpansFile(id)
	out.Reused, out.Executed = gateReuseCounts(s.obs.runDir(id), len(out.Spans))
	out.Skipped = skipped
	out.Summary = summary
	out.Note = note
	if len(rows) == 0 && out.Note == "" {
		out.Note = "the store holds no gate spans for this run: the gate wrote none, or the spans predate the table"
	}
	return out, nil
}

// slowRead verifies the run exists inside ReadTx without invoking tillr-trace.
func (s *server) slowRead(r *store.Reader, req *http.Request) (any, *apiFailure) {
	id := req.PathValue("id")
	if _, found, err := readRun(r, id); err != nil {
		return nil, unreadable(err)
	} else if !found {
		return nil, runNotFound(id)
	}
	return id, nil
}

// slowPost delegates to `tillr-trace slow <run_id> --json` outside ReadTx.
func (s *server) slowPost(raw any, req *http.Request) (any, *apiFailure) {
	id := raw.(string)
	if s.obs.trace == nil || !s.obs.trace.availableSlow() {
		note := "tillr-trace is unavailable"
		if s.obs.trace != nil && s.obs.trace.note != "" {
			note = s.obs.trace.note
		}
		return nil, failure(codeTraceUnavailable, "%s (ensure tillr-trace is on PATH or pass --tillr-trace)", note)
	}
	payload, err := s.obs.trace.slow(id)
	if err != nil {
		return nil, unreadable(err)
	}
	return payload, nil
}

// gateReuseCounts reads the reused and executed check counts from a run's gate.spans.json.
// Reused is the file's reused_checks list; executed is the summary's count when the gate
// wrote one, else the executed spans. A missing or unreadable file counts nothing reused.
func gateReuseCounts(runDir string, spans int) (reused, executed int) {
	executed = spans
	body, err := os.ReadFile(filepath.Join(runDir, "gate.spans.json"))
	if err != nil {
		return 0, executed
	}
	var file struct {
		ReusedChecks []string `json:"reused_checks"`
		Summary      struct {
			Executed *int `json:"executed"`
		} `json:"summary"`
	}
	if json.Unmarshal(body, &file) != nil {
		return 0, executed
	}
	if file.Summary.Executed != nil {
		executed = *file.Summary.Executed
	}
	return len(file.ReusedChecks), executed
}

// gateSpanViewOf converts one stored row to the wire shape, in one place so the string and
// float forms of the same instant cannot disagree.
func gateSpanViewOf(row storeGateSpan) gateSpanView {
	return gateSpanView{
		SpanID: row.SpanID, TraceID: row.TraceID, ParentSpanID: row.ParentSpanID,
		CheckID: row.CheckID, Kind: row.Kind, Label: row.Label, Status: row.Status,
		StartUnixNano: strconv.FormatInt(row.StartUnixNano, 10),
		EndUnixNano:   strconv.FormatInt(row.EndUnixNano, 10),
		StartedAtMS:   epochNSMillis(row.StartUnixNano),
		FinishedAtMS:  epochNSMillis(row.EndUnixNano),
		WaitedMSJSON:  row.WaitedMSJSON, AttributesJSON: row.AttributesJSON,
		EpistemicState: stateObserved,
	}
}

// epochNSMillis converts a Unix nanosecond instant to a millisecond float, and answers nil
// for a span that recorded no clock at all. A zero is not an instant 1970-01-01 here: it
// is the gate's "no clock", and the waterfall draws no bar for it (the same refusal
// `TimelineWaterfall` applies to a null).
func epochNSMillis(ns int64) *float64 {
	if ns == 0 {
		return nil
	}
	value := float64(ns) / 1e6
	return &value
}

// readGateSpansFile reads the skipped checks and summary from the run's own
// `gate.spans.json`. A missing file is not a refusal: the table's rows are the waterfall,
// and the file only adds the steps that did not run.
func (s *server) readGateSpansFile(runID string) ([]gateSkipView, map[string]any, string) {
	path := filepath.Join(s.obs.runDir(runID), "gate.spans.json")
	body, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []gateSkipView{}, nil, ""
		}
		return []gateSkipView{}, nil, "the gate spans file could not be read: " + err.Error()
	}
	var file struct {
		SkippedChecks []gateSkipView `json:"skipped_checks"`
		Summary       map[string]any `json:"summary"`
	}
	if err := json.Unmarshal(body, &file); err != nil {
		return []gateSkipView{}, nil, "the gate spans file is not JSON: " + err.Error()
	}
	if file.SkippedChecks == nil {
		file.SkippedChecks = []gateSkipView{}
	}
	return file.SkippedChecks, file.Summary, ""
}

// transcriptPayload is `GET /api/v1/runs/:id/transcript`: one page of the run's own
// record of what the agent did. A run a lane is still holding has no `runs` row yet, and the
// transcript is exactly the read that must answer while it works, so the run is resolved
// from the store's row or from the lease that holds it. With no cursor it answers the tail — the page a reader
// starts from while the run is still working — and `before`/`after` walk back and forward
// from there. The page is bounded twice (entries and bytes), so the cost of reading a run's
// transcript does not grow with the run's log.
type transcriptTxState struct {
	run   storeRun
	query transcriptQuery
}

// transcriptRead reads the run row inside ReadTx; the log scan runs in transcriptPost.
func (s *server) transcriptRead(r *store.Reader, req *http.Request) (any, *apiFailure) {
	id := req.PathValue("id")
	run, found, err := readRunOrLiveIn(r, id, s.loopDir())
	if err != nil {
		return nil, unreadable(err)
	}
	if !found {
		return nil, runNotFound(id)
	}
	query, fail := parseTranscriptQuery(req)
	if fail != nil {
		return nil, fail
	}
	return &transcriptTxState{run: run, query: query}, nil
}

func (s *server) transcriptPost(raw any, req *http.Request) (any, *apiFailure) {
	st := raw.(*transcriptTxState)
	return s.obs.transcript(st.run, st.query), nil
}

// transcriptEntryData is one entry of a run's transcript, answered whole.
type transcriptEntryData struct {
	Run     string            `json:"run"`
	Entries []transcriptEntry `json:"entries"`
	Sources transcriptSources `json:"sources"`
	// EpistemicState is the entry's own: observed, derived_clock, unreadable.
	EpistemicState string `json:"epistemic_state"`
	Note           string `json:"note,omitempty"`
}

type transcriptEntryTxState struct {
	id  string
	run storeRun
	seq int
}

// transcriptEntryRead reads the run row and validates seq inside ReadTx.
func (s *server) transcriptEntryRead(r *store.Reader, req *http.Request) (any, *apiFailure) {
	id := req.PathValue("id")
	run, found, err := readRunOrLiveIn(r, id, s.loopDir())
	if err != nil {
		return nil, unreadable(err)
	}
	if !found {
		return nil, runNotFound(id)
	}
	seq, err := strconv.Atoi(req.PathValue("seq"))
	if err != nil || seq < 0 {
		return nil, failure(codeBadQuery, "%q is not an entry of this run's transcript: ask for the entry's seq, a non-negative integer",
			req.PathValue("seq"))
	}
	return &transcriptEntryTxState{id: id, run: run, seq: seq}, nil
}

func (s *server) transcriptEntryPost(raw any, req *http.Request) (any, *apiFailure) {
	st := raw.(*transcriptEntryTxState)
	page := s.obs.transcript(st.run, transcriptQuery{Entry: &st.seq, EntryID: req.URL.Query().Get("identity"), Untruncated: true, Limit: 1})
	if len(page.Entries) == 0 {
		return nil, failure(codeEntryNotFound,
			"run %q has no transcript entry %d: read /api/v1/runs/%s/transcript for the entries it does have",
			st.id, st.seq, st.id)
	}
	entry := page.Entries[0]
	return transcriptEntryData{Run: page.Run, Entries: page.Entries, Sources: page.Sources,
		EpistemicState: entry.EpistemicState, Note: page.Note}, nil
}

// parseTranscriptQuery reads the page parameters. A parameter outside the closed set this
// face accepts is answered as a bad query rather than ignored: a client that asked for a
// page and silently received another would page forever.
func parseTranscriptQuery(req *http.Request) (transcriptQuery, *apiFailure) {
	query := transcriptQuery{Limit: transcriptPageLimit}
	values := req.URL.Query()
	if raw := values.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > transcriptPageMax {
			return query, failure(codeBadQuery, "limit is 1..%d, and %q is not", transcriptPageMax, raw)
		}
		query.Limit = n
	}
	before, fail := transcriptCursorParam(values, "before")
	if fail != nil {
		return query, fail
	}
	after, fail := transcriptCursorParam(values, "after")
	if fail != nil {
		return query, fail
	}
	if before != nil && after != nil {
		return query, failure(codeBadQuery, "before and after name two different pages: ask for one of them")
	}
	query.Before, query.After = before, after
	return query, nil
}

// transcriptCursorParam reads one cursor parameter.
func transcriptCursorParam(values url.Values, name string) (*transcriptCursor, *apiFailure) {
	raw := values.Get(name)
	if raw == "" {
		return nil, nil
	}
	cursor, ok := decodeTranscriptCursor(raw)
	if !ok {
		return nil, failure(codeBadQuery, "%s=%q is not a cursor this face issued: pass back the cursor a page answered with", name, raw)
	}
	return &cursor, nil
}

// artifactData is one artifact's answer, wrapped so the kind is always present.
type artifactData struct {
	Run      string          `json:"run"`
	Artifact artifactPayload `json:"artifact"`
}

type artifactTxState struct {
	id   string
	kind string
	run  storeRun
}

// artifactRead validates the run and artifact kind inside ReadTx; disk and tillr-trace
// reads execute afterward in artifactPost.
func (s *server) artifactRead(r *store.Reader, req *http.Request) (any, *apiFailure) {
	id := req.PathValue("id")
	kind := req.PathValue("kind")
	run, found, err := readRun(r, id)
	if err != nil {
		return nil, unreadable(err)
	}
	if !found {
		return nil, runNotFound(id)
	}
	if kind != "diff" && kind != "turn" && kind != "tool" && kind != "item.verdict" && kind != "gate.log" {
		if _, known := artifactKinds[kind]; !known {
			return nil, failure(codeUnknownKind, "%q is not one of the artifact kinds this face serves", kind)
		}
	}
	return &artifactTxState{id: id, kind: kind, run: run}, nil
}

func (s *server) artifactPost(raw any, req *http.Request) (any, *apiFailure) {
	st := raw.(*artifactTxState)
	return artifactData{Run: st.id, Artifact: s.obs.readRunArtifact(st.id, st.kind, st.run, true)}, nil
}

// loopDir is the loop's record directory, or "" when the server has none.
func (s *server) loopDir() string {
	if s == nil || s.obs == nil {
		return ""
	}
	return s.obs.loopDir
}

type amendmentReasonView struct {
	Flaw     string `json:"flaw"`
	Evidence string `json:"evidence"`
}

type amendmentReadingView struct {
	Quote     string `json:"quote"`
	Reading   string `json:"reading"`
	ShareSeat string `json:"share_seat,omitempty"`
}

type amendmentCriterionView struct {
	Action   string `json:"action"`
	NewText  string `json:"new_text,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Followup string `json:"followup,omitempty"`
}

type amendmentDeferredCaseView struct {
	Label          string `json:"label"`
	Title          string `json:"title,omitempty"`
	CaseText       string `json:"case_text"`
	ExistingItemID string `json:"existing_item_id,omitempty"`
}

type amendmentRemainingView struct {
	Label    string `json:"label"`
	Title    string `json:"title"`
	CaseText string `json:"case_text"`
}

type amendmentStatementView struct {
	Reasons           []amendmentReasonView             `json:"reasons"`
	Readings          []amendmentReadingView            `json:"readings,omitempty"`
	Scope             []string                          `json:"scope,omitempty"`
	Criteria          map[string]amendmentCriterionView `json:"criteria,omitempty"`
	DesignSections    []string                          `json:"design_sections,omitempty"`
	DeferredCases     []amendmentDeferredCaseView       `json:"deferred_cases,omitempty"`
	RemainingFollowup *amendmentRemainingView           `json:"remaining_followup,omitempty"`
}

type criterionReplacementView struct {
	CriterionID string `json:"criterion_id"`
	Action      string `json:"action"`
	OldText     string `json:"old_text"`
	NewText     string `json:"new_text"`
	FollowupID  string `json:"followup_id,omitempty"`
	Reason      string `json:"reason"`
}

type deferredCaseStatusView struct {
	AmendmentID string `json:"amendment_id"`
	Label       string `json:"label"`
	IsRemaining bool   `json:"is_remaining,omitempty"`
	CaseText    string `json:"case_text"`
	FollowupID  string `json:"followup_id"`
	Existing    bool   `json:"existing,omitempty"`
	State       string `json:"state"`
	Landed      bool   `json:"landed,omitempty"`
	Closed      bool   `json:"closed,omitempty"`
	Released    bool   `json:"released,omitempty"`
	OwnerWords  string `json:"owner_words,omitempty"`
	ReleasedBy  string `json:"released_by,omitempty"`
	ReleasedAt  string `json:"released_at,omitempty"`
	NeedsOwner  bool   `json:"needs_owner,omitempty"`
}

type deferralSummaryView struct {
	Total      int                      `json:"total"`
	Landed     int                      `json:"landed"`
	Released   int                      `json:"released"`
	NeedsOwner bool                     `json:"needs_owner,omitempty"`
	Summary    string                   `json:"summary,omitempty"`
	Cases      []deferredCaseStatusView `json:"cases"`
}

type deferralOriginView struct {
	OriginItemID string `json:"origin_item_id"`
	OriginTitle  string `json:"origin_title"`
	AmendmentID  string `json:"amendment_id"`
	Label        string `json:"label"`
	IsRemaining  bool   `json:"is_remaining,omitempty"`
	CaseText     string `json:"case_text"`
	State        string `json:"state"`
	Released     bool   `json:"released,omitempty"`
	OwnerWords   string `json:"owner_words,omitempty"`
	ReleasedBy   string `json:"released_by,omitempty"`
	ReleasedAt   string `json:"released_at,omitempty"`
	NeedsOwner   bool   `json:"needs_owner,omitempty"`
}

type amendmentGapView struct {
	GapID         string   `json:"gap_id"`
	AmendmentID   string   `json:"amendment_id"`
	ItemID        string   `json:"item_id"`
	FollowupID    string   `json:"followup_id"`
	FollowupLabel string   `json:"followup_label"`
	Case          string   `json:"case"`
	Evidence      []string `json:"evidence"`
	EvaluatedHead string   `json:"evaluated_head"`
	Actor         string   `json:"actor"`
	RecordedAt    int64    `json:"recorded_at"`
}

type amendmentView struct {
	AmendmentID      string                     `json:"amendment_id"`
	Seq              int                        `json:"seq"`
	DesignRunID      string                     `json:"design_run_id"`
	CallIDs          []string                   `json:"call_ids"`
	Callers          []string                   `json:"callers,omitempty"`
	CreatedAt        string                     `json:"created_at"`
	Statement        amendmentStatementView     `json:"statement"`
	ReplacedCriteria []criterionReplacementView `json:"replaced_criteria"`
}

type rewriteCallView struct {
	CallID         string   `json:"call_id"`
	ItemID         string   `json:"item_id"`
	Caller         string   `json:"caller"`
	Flaws          []string `json:"flaws"`
	Evidence       string   `json:"evidence"`
	Status         string   `json:"status"`
	DesignRunID    string   `json:"design_run_id,omitempty"`
	AmendmentID    string   `json:"amendment_id,omitempty"`
	NoChangeReason string   `json:"no_change_reason,omitempty"`
	CreatedAt      string   `json:"created_at"`
	AnsweredAt     string   `json:"answered_at,omitempty"`
}

type filingReadView struct {
	RunID  string `json:"run_id"`
	Clean  bool   `json:"clean"`
	CallID string `json:"call_id,omitempty"`
	ReadAt string `json:"read_at"`
}

func readItemFilingRead(r *store.Reader, itemID string) (*filingReadView, error) {
	var hasTable bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='request_filing_reads')`).Scan(&hasTable); err != nil || !hasTable {
		return nil, err
	}
	var out filingReadView
	var cleanInt int
	err := r.QueryRow(`SELECT run_id, clean, call_id, read_at FROM request_filing_reads WHERE item_id=?`, itemID).Scan(&out.RunID, &cleanInt, &out.CallID, &out.ReadAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out.Clean = cleanInt != 0
	return &out, nil
}

func readItemAmendmentsAndCalls(r *store.Reader, itemID string) ([]amendmentView, []rewriteCallView, error) {
	var hasCalls, hasAmendments, hasReplacements bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='request_rewrite_calls')`).Scan(&hasCalls); err != nil {
		return nil, nil, err
	}
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='request_amendments')`).Scan(&hasAmendments); err != nil {
		return nil, nil, err
	}
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='request_criterion_replacements')`).Scan(&hasReplacements); err != nil {
		return nil, nil, err
	}

	var calls []rewriteCallView
	callerByCallID := map[string]string{}
	if hasCalls {
		rows, err := r.Query(
			`SELECT call_id, item_id, caller, flaws_json, evidence, status, design_run_id, amendment_id, no_change_reason, created_at, answered_at
			 FROM request_rewrite_calls WHERE item_id=? ORDER BY created_at, call_id`, itemID,
		)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var c rewriteCallView
			var rawFlaws string
			if err := rows.Scan(&c.CallID, &c.ItemID, &c.Caller, &rawFlaws, &c.Evidence, &c.Status, &c.DesignRunID, &c.AmendmentID, &c.NoChangeReason, &c.CreatedAt, &c.AnsweredAt); err != nil {
				rows.Close()
				return nil, nil, err
			}
			_ = json.Unmarshal([]byte(rawFlaws), &c.Flaws)
			callerByCallID[c.CallID] = c.Caller
			calls = append(calls, c)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, nil, err
		}
		rows.Close()
	}

	if !hasAmendments {
		return nil, calls, nil
	}
	repsByAmendment := map[string][]criterionReplacementView{}
	if hasReplacements {
		rows, err := r.Query(
			`SELECT amendment_id, criterion_id, action, old_text, new_text, followup_id, reason
			 FROM request_criterion_replacements WHERE item_id=? ORDER BY `+itemmeta.CriterionOrderSQL("criterion_id"), itemID,
		)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var aid string
			var cr criterionReplacementView
			if err := rows.Scan(&aid, &cr.CriterionID, &cr.Action, &cr.OldText, &cr.NewText, &cr.FollowupID, &cr.Reason); err != nil {
				rows.Close()
				return nil, nil, err
			}
			repsByAmendment[aid] = append(repsByAmendment[aid], cr)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, nil, err
		}
		rows.Close()
	}

	rows, err := r.Query(
		`SELECT amendment_id, seq, design_run_id, call_ids_json, statement_json, created_at
		 FROM request_amendments WHERE item_id=? ORDER BY seq DESC`, itemID,
	)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var amendments []amendmentView
	for rows.Next() {
		var a amendmentView
		var rawCalls, rawStatement string
		if err := rows.Scan(&a.AmendmentID, &a.Seq, &a.DesignRunID, &rawCalls, &rawStatement, &a.CreatedAt); err != nil {
			return nil, nil, err
		}
		_ = json.Unmarshal([]byte(rawCalls), &a.CallIDs)
		_ = json.Unmarshal([]byte(rawStatement), &a.Statement)
		a.ReplacedCriteria = repsByAmendment[a.AmendmentID]
		if a.ReplacedCriteria == nil {
			a.ReplacedCriteria = []criterionReplacementView{}
		}
		seenCallers := map[string]bool{}
		for _, cid := range a.CallIDs {
			if caller := callerByCallID[cid]; caller != "" && !seenCallers[caller] {
				seenCallers[caller] = true
				a.Callers = append(a.Callers, caller)
			}
		}
		amendments = append(amendments, a)
	}
	return amendments, calls, rows.Err()
}

func readAllItemDeferrals(r *store.Reader) (map[string]*deferralSummaryView, map[string]*deferralOriginView, error) {
	summaries := map[string]*deferralSummaryView{}
	origins := map[string]*deferralOriginView{}
	var hasDeferrals, hasAmendments, hasReleases bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='request_amendment_deferrals')`).Scan(&hasDeferrals); err != nil {
		return summaries, origins, err
	}
	if !hasDeferrals {
		return summaries, origins, nil
	}
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='request_amendments')`).Scan(&hasAmendments); err != nil {
		return summaries, origins, err
	}
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='request_deferred_releases')`).Scan(&hasReleases); err != nil {
		return summaries, origins, err
	}

	type releaseInfo struct {
		ownerWords, releasedBy, releasedAt string
	}
	releases := map[string]releaseInfo{}
	if hasReleases {
		relRows, err := r.Query(`SELECT followup_id, owner_words, released_by, released_at FROM request_deferred_releases`)
		if err != nil {
			return summaries, origins, err
		}
		for relRows.Next() {
			var fid string
			var ri releaseInfo
			if err := relRows.Scan(&fid, &ri.ownerWords, &ri.releasedBy, &ri.releasedAt); err != nil {
				relRows.Close()
				return summaries, origins, err
			}
			releases[fid] = ri
		}
		if err := relRows.Err(); err != nil {
			relRows.Close()
			return summaries, origins, err
		}
		relRows.Close()
	}

	if hasAmendments {
		rows, err := r.Query(`
			WITH latest AS (
				SELECT item_id, amendment_id, ROW_NUMBER() OVER (PARTITION BY item_id ORDER BY seq DESC) AS rn
				FROM request_amendments
			)
			SELECT l.item_id, COALESCE(p.state, ''), d.amendment_id, d.label, d.is_remaining, d.case_text, d.followup_id, d.existing, COALESCE(i.state, '')
			FROM latest l
			JOIN request_amendment_deferrals d ON d.amendment_id = l.amendment_id
			LEFT JOIN items p ON p.item_id = l.item_id
			LEFT JOIN items i ON i.item_id = d.followup_id
			WHERE l.rn = 1
			ORDER BY l.item_id, d.is_remaining, d.label`)
		if err != nil {
			return summaries, origins, err
		}
		parentStates := map[string]string{}
		for rows.Next() {
			var itemID, itemState string
			var cs deferredCaseStatusView
			var isRem, ex int
			if err := rows.Scan(&itemID, &itemState, &cs.AmendmentID, &cs.Label, &isRem, &cs.CaseText, &cs.FollowupID, &ex, &cs.State); err != nil {
				rows.Close()
				return summaries, origins, err
			}
			cs.IsRemaining = isRem != 0
			cs.Existing = ex != 0
			cs.Landed = cs.State == "landed"
			cs.Closed = cs.State == "closed"
			if ri, ok := releases[cs.FollowupID]; ok {
				cs.Released = true
				cs.OwnerWords = ri.ownerWords
				cs.ReleasedBy = ri.releasedBy
				cs.ReleasedAt = ri.releasedAt
			}
			sum := summaries[itemID]
			if sum == nil {
				sum = &deferralSummaryView{}
				summaries[itemID] = sum
				parentStates[itemID] = itemState
			}
			sum.Total++
			if cs.Landed {
				sum.Landed++
			} else if cs.Closed {
				if cs.Released {
					sum.Released++
				} else {
					cs.NeedsOwner = true
					sum.NeedsOwner = true
				}
			}
			sum.Cases = append(sum.Cases, cs)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return summaries, origins, err
		}
		rows.Close()
		for itemID, sum := range summaries {
			if parentStates[itemID] == "landed" && sum.Total > 0 && sum.Landed+sum.Released < sum.Total {
				sum.Summary = fmt.Sprintf("landed; %d of %d deferred cases landed", sum.Landed, sum.Total)
			}
		}
	}

	origRows, err := r.Query(`
		SELECT d.followup_id, d.item_id, COALESCE(orig.title, ''), d.amendment_id, d.label, d.is_remaining, d.case_text, COALESCE(f.state, '')
		FROM request_amendment_deferrals d
		LEFT JOIN items orig ON orig.item_id = d.item_id
		LEFT JOIN items f ON f.item_id = d.followup_id
		ORDER BY d.followup_id, d.amendment_id DESC`)
	if err != nil {
		return summaries, origins, err
	}
	for origRows.Next() {
		var fid string
		var o deferralOriginView
		var isRem int
		if err := origRows.Scan(&fid, &o.OriginItemID, &o.OriginTitle, &o.AmendmentID, &o.Label, &isRem, &o.CaseText, &o.State); err != nil {
			origRows.Close()
			return summaries, origins, err
		}
		if _, seen := origins[fid]; seen {
			continue
		}
		o.IsRemaining = isRem != 0
		if ri, ok := releases[fid]; ok {
			o.Released = true
			o.OwnerWords = ri.ownerWords
			o.ReleasedBy = ri.releasedBy
			o.ReleasedAt = ri.releasedAt
		}
		if o.State == "closed" && !o.Released {
			o.NeedsOwner = true
		}
		oCopy := o
		origins[fid] = &oCopy
	}
	if err := origRows.Err(); err != nil {
		origRows.Close()
		return summaries, origins, err
	}
	origRows.Close()
	return summaries, origins, nil
}

func readItemDeferrals(r *store.Reader, itemID string) (*deferralSummaryView, *deferralOriginView, error) {
	var hasDeferrals, hasAmendments, hasReleases bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='request_amendment_deferrals')`).Scan(&hasDeferrals); err != nil {
		return nil, nil, err
	}
	if !hasDeferrals {
		return nil, nil, nil
	}
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='request_amendments')`).Scan(&hasAmendments); err != nil {
		return nil, nil, err
	}
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='request_deferred_releases')`).Scan(&hasReleases); err != nil {
		return nil, nil, err
	}

	var sum *deferralSummaryView
	if hasAmendments {
		var latestID string
		err := r.QueryRow(`SELECT amendment_id FROM request_amendments WHERE item_id=? ORDER BY seq DESC LIMIT 1`, itemID).Scan(&latestID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, nil, err
		}
		if latestID != "" {
			var itemState string
			_ = r.QueryRow(`SELECT state FROM items WHERE item_id=?`, itemID).Scan(&itemState)
			rows, err := r.Query(
				`SELECT d.amendment_id, d.label, d.is_remaining, d.case_text, d.followup_id, d.existing, COALESCE(i.state, '')
				 FROM request_amendment_deferrals d
				 LEFT JOIN items i ON i.item_id = d.followup_id
				 WHERE d.amendment_id=?
				 ORDER BY d.is_remaining, d.label`, latestID,
			)
			if err != nil {
				return nil, nil, err
			}
			var cases []deferredCaseStatusView
			for rows.Next() {
				var cs deferredCaseStatusView
				var isRem, ex int
				if err := rows.Scan(&cs.AmendmentID, &cs.Label, &isRem, &cs.CaseText, &cs.FollowupID, &ex, &cs.State); err != nil {
					rows.Close()
					return nil, nil, err
				}
				cs.IsRemaining = isRem != 0
				cs.Existing = ex != 0
				cs.Landed = cs.State == "landed"
				cs.Closed = cs.State == "closed"
				cases = append(cases, cs)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return nil, nil, err
			}
			rows.Close()
			if len(cases) > 0 {
				sum = &deferralSummaryView{Total: len(cases)}
				for i := range cases {
					c := &cases[i]
					if hasReleases {
						var ow, rb, ra string
						if err := r.QueryRow(`SELECT owner_words, released_by, released_at FROM request_deferred_releases WHERE followup_id=?`, c.FollowupID).Scan(&ow, &rb, &ra); err == nil {
							c.Released = true
							c.OwnerWords = ow
							c.ReleasedBy = rb
							c.ReleasedAt = ra
						} else if !errors.Is(err, sql.ErrNoRows) {
							return nil, nil, err
						}
					}
					if c.Landed {
						sum.Landed++
					} else if c.Closed {
						if c.Released {
							sum.Released++
						} else {
							c.NeedsOwner = true
							sum.NeedsOwner = true
						}
					}
				}
				sum.Cases = cases
				if itemState == "landed" && sum.Total > 0 && sum.Landed+sum.Released < sum.Total {
					sum.Summary = fmt.Sprintf("landed; %d of %d deferred cases landed", sum.Landed, sum.Total)
				}
			}
		}
	}

	var origin *deferralOriginView
	var o deferralOriginView
	var isRem int
	err := r.QueryRow(
		`SELECT d.item_id, COALESCE(orig.title, ''), d.amendment_id, d.label, d.is_remaining, d.case_text, COALESCE(f.state, '')
		 FROM request_amendment_deferrals d
		 LEFT JOIN items orig ON orig.item_id = d.item_id
		 LEFT JOIN items f ON f.item_id = d.followup_id
		 WHERE d.followup_id=?
		 ORDER BY d.amendment_id DESC LIMIT 1`, itemID,
	).Scan(&o.OriginItemID, &o.OriginTitle, &o.AmendmentID, &o.Label, &isRem, &o.CaseText, &o.State)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}
	if err == nil {
		o.IsRemaining = isRem != 0
		if hasReleases {
			var ow, rb, ra string
			if rerr := r.QueryRow(`SELECT owner_words, released_by, released_at FROM request_deferred_releases WHERE followup_id=?`, itemID).Scan(&ow, &rb, &ra); rerr == nil {
				o.Released = true
				o.OwnerWords = ow
				o.ReleasedBy = rb
				o.ReleasedAt = ra
			} else if !errors.Is(rerr, sql.ErrNoRows) {
				return nil, nil, rerr
			}
		}
		if o.State == "closed" && !o.Released {
			o.NeedsOwner = true
		}
		origin = &o
	}
	return sum, origin, nil
}

func readItemAmendmentGaps(r *store.Reader, followupID string) ([]amendmentGapView, error) {
	var hasGaps bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='request_amendment_gaps')`).Scan(&hasGaps); err != nil {
		return nil, err
	}
	if !hasGaps {
		return nil, nil
	}
	rows, err := r.Query(
		`SELECT gap_id, amendment_id, item_id, followup_id, followup_label, case_text, evidence, evaluated_head, actor, recorded_at
		 FROM request_amendment_gaps WHERE followup_id=? ORDER BY recorded_at, gap_id`, followupID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []amendmentGapView
	for rows.Next() {
		var g amendmentGapView
		var evRaw string
		if err := rows.Scan(&g.GapID, &g.AmendmentID, &g.ItemID, &g.FollowupID, &g.FollowupLabel, &g.Case, &evRaw, &g.EvaluatedHead, &g.Actor, &g.RecordedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(evRaw), &g.Evidence)
		out = append(out, g)
	}
	return out, rows.Err()
}

type leftUndoneView struct {
	EntryID     string `json:"entry_id"`
	ItemID      string `json:"item_id"`
	RunID       string `json:"run_id"`
	HeadSHA     string `json:"head_sha"`
	Seq         int    `json:"seq"`
	Quote       string `json:"quote,omitempty"`
	CriterionID string `json:"criterion_id,omitempty"`
	Reason      string `json:"reason"`
	Evidence    string `json:"evidence"`
	Status      string `json:"status"`
	DesignRunID string `json:"design_run_id,omitempty"`
	AmendmentID string `json:"amendment_id,omitempty"`
	AnswerNote  string `json:"answer_note,omitempty"`
	CreatedAt   string `json:"created_at"`
	AnsweredAt  string `json:"answered_at,omitempty"`
}

func readItemLeftUndone(r *store.Reader, itemID string) ([]leftUndoneView, error) {
	var hasTable bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='request_left_undone')`).Scan(&hasTable); err != nil {
		return nil, err
	}
	if !hasTable {
		return nil, nil
	}
	rows, err := r.Query(
		`SELECT entry_id, item_id, run_id, head_sha, seq, quote, criterion_id, reason, evidence, status, design_run_id, amendment_id, answer_note, created_at, answered_at
		 FROM request_left_undone WHERE item_id=? ORDER BY created_at, seq`, itemID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []leftUndoneView
	for rows.Next() {
		var e leftUndoneView
		if err := rows.Scan(&e.EntryID, &e.ItemID, &e.RunID, &e.HeadSHA, &e.Seq, &e.Quote, &e.CriterionID, &e.Reason, &e.Evidence, &e.Status, &e.DesignRunID, &e.AmendmentID, &e.AnswerNote, &e.CreatedAt, &e.AnsweredAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// EditCriterion mirrors item.EditCriterion in /api/v1/items/{id} edit_history snapshots.
type EditCriterion struct {
	CriterionID string `json:"criterion_id"`
	Text        string `json:"text"`
	ClaimClass  string `json:"claim_class,omitempty"`
}

// EditSnapshot mirrors item.EditSnapshot in /api/v1/items/{id} edit_history entries.
type EditSnapshot struct {
	RequestWords string          `json:"request_words,omitempty"`
	Title        string          `json:"title"`
	Task         string          `json:"task,omitempty"`
	Criteria     []EditCriterion `json:"criteria"`
	Seat         string          `json:"seat,omitempty"`
	AllowedPaths []string        `json:"allowed_paths,omitempty"`
	Workflow     string          `json:"workflow,omitempty"`
	Express      bool            `json:"express"`
}

// EditHistoryEntry is one immutable row from item_edit_history exposed on GET /api/v1/items/{id}.
type EditHistoryEntry struct {
	EditID         string       `json:"edit_id"`
	ItemID         string       `json:"item_id,omitempty"`
	Revision       int          `json:"revision"`
	EditedBy       string       `json:"edited_by"`
	Reason         string       `json:"reason,omitempty"`
	EditedAt       string       `json:"edited_at"`
	WordingChanged bool         `json:"wording_changed"`
	Before         EditSnapshot `json:"before"`
	After          EditSnapshot `json:"after"`
}

func readItemEditRevision(r *store.Reader, itemID string) (int, error) {
	var hasCol bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('items') WHERE name='edit_revision')`).Scan(&hasCol); err != nil {
		return 0, err
	}
	if !hasCol {
		return 0, nil
	}
	var rev int
	err := r.QueryRow(`SELECT COALESCE(edit_revision, 0) FROM items WHERE item_id=?`, itemID).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return rev, err
}

func readItemEditHistory(r *store.Reader, itemID string) ([]EditHistoryEntry, error) {
	var hasTable bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='item_edit_history')`).Scan(&hasTable); err != nil {
		return nil, err
	}
	if !hasTable {
		return nil, nil
	}
	rows, err := r.Query(
		`SELECT edit_id, item_id, revision, edited_by, reason, edited_at, before_json, after_json, wording_changed
		 FROM item_edit_history WHERE item_id=? ORDER BY edited_at DESC, rowid DESC`,
		itemID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EditHistoryEntry
	for rows.Next() {
		var (
			entry      EditHistoryEntry
			beforeJSON string
			afterJSON  string
			wordingInt int
		)
		if err := rows.Scan(&entry.EditID, &entry.ItemID, &entry.Revision, &entry.EditedBy, &entry.Reason, &entry.EditedAt, &beforeJSON, &afterJSON, &wordingInt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(beforeJSON), &entry.Before); err != nil {
			return nil, fmt.Errorf("decoding before_json for %s: %w", entry.EditID, err)
		}
		if err := json.Unmarshal([]byte(afterJSON), &entry.After); err != nil {
			return nil, fmt.Errorf("decoding after_json for %s: %w", entry.EditID, err)
		}
		entry.WordingChanged = wordingInt != 0
		out = append(out, entry)
	}
	return out, rows.Err()
}

type outsideWorkView struct {
	FollowupLinkID string   `json:"followup_link_id"`
	SourceItemID   string   `json:"source_item_id"`
	SourceRunID    string   `json:"source_run_id"`
	OriginKind     string   `json:"origin_kind"`
	Mode           string   `json:"mode"`
	BlockReason    string   `json:"block_reason,omitempty"`
	SavedRef       string   `json:"saved_ref,omitempty"`
	EntrySeq       int      `json:"entry_seq"`
	Title          string   `json:"title"`
	Words          string   `json:"words"`
	Criteria       []string `json:"criteria,omitempty"`
	Paths          []string `json:"paths,omitempty"`
	Seat           string   `json:"seat"`
	DedupKey       string   `json:"dedup_key,omitempty"`
	Disposition    string   `json:"disposition"`
	TargetItemID   string   `json:"target_item_id,omitempty"`
	TriageRunID    string   `json:"triage_run_id,omitempty"`
	LimitScope     string   `json:"limit_scope,omitempty"`
	LimitValue     int64    `json:"limit_value,omitempty"`
	DecidedBy      string   `json:"decided_by,omitempty"`
	DecidedReason  string   `json:"decided_reason,omitempty"`
	CreatedAt      string   `json:"created_at"`
	UpdatedAt      string   `json:"updated_at"`
}

func itemFollowupsTableExists(r *store.Reader) (bool, error) {
	var hasTable bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='item_followups')`).Scan(&hasTable); err != nil {
		return false, err
	}
	return hasTable, nil
}

func readHeldOutsideWorkCount(r *store.Reader) (int, error) {
	ok, err := itemFollowupsTableExists(r)
	if err != nil || !ok {
		return 0, err
	}
	var count int
	err = r.QueryRow(`SELECT count(*) FROM item_followups WHERE disposition IN ('pending-triage', 'held-at-limit')`).Scan(&count)
	return count, err
}

func itemFollowupsHasTriageRunID(r *store.Reader) bool {
	var has bool
	_ = r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('item_followups') WHERE name = 'triage_run_id')`).Scan(&has)
	return has
}

func listOutsideWork(r *store.Reader, disposition, mode, sourceItemID, targetItemID, sourceRunID string) ([]outsideWorkView, error) {
	ok, err := itemFollowupsTableExists(r)
	if err != nil || !ok {
		return []outsideWorkView{}, err
	}
	var clauses []string
	var args []any
	if disposition == "pending-triage" {
		clauses = append(clauses, "disposition IN ('pending-triage', 'held-at-limit')")
	} else if disposition != "" {
		clauses = append(clauses, "disposition = ?")
		args = append(args, disposition)
	}
	if mode != "" {
		if mode != "continue" && mode != "block" {
			return nil, fmt.Errorf("invalid outside-work mode %q", mode)
		}
		clauses = append(clauses, "mode = ?")
		args = append(args, mode)
	}
	if sourceItemID != "" {
		clauses = append(clauses, "source_item_id = ?")
		args = append(args, sourceItemID)
	}
	if targetItemID != "" {
		clauses = append(clauses, "target_item_id = ?")
		args = append(args, targetItemID)
	}
	if sourceRunID != "" {
		clauses = append(clauses, "source_run_id = ?")
		args = append(args, sourceRunID)
	}
	triageCol := "''"
	if itemFollowupsHasTriageRunID(r) {
		triageCol = "triage_run_id"
	}
	query := fmt.Sprintf(`SELECT followup_link_id, source_item_id, source_run_id, origin_kind, mode, block_reason, saved_ref,
		entry_seq, title, words, criteria_json, paths_json, seat, dedup_key, disposition,
		COALESCE(target_item_id, ''), %s, limit_scope, limit_value, decided_by, decided_reason,
		created_at, updated_at
		FROM item_followups`, triageCol)
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY created_at, entry_seq, followup_link_id"
	rows, err := r.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := []outsideWorkView{}
	for rows.Next() {
		var rec outsideWorkView
		var words []byte
		var criteriaRaw, pathsRaw string
		if err := rows.Scan(
			&rec.FollowupLinkID, &rec.SourceItemID, &rec.SourceRunID, &rec.OriginKind, &rec.Mode, &rec.BlockReason, &rec.SavedRef,
			&rec.EntrySeq, &rec.Title, &words, &criteriaRaw, &pathsRaw, &rec.Seat, &rec.DedupKey, &rec.Disposition,
			&rec.TargetItemID, &rec.TriageRunID, &rec.LimitScope, &rec.LimitValue, &rec.DecidedBy, &rec.DecidedReason,
			&rec.CreatedAt, &rec.UpdatedAt,
		); err != nil {
			return nil, err
		}
		rec.Words = string(words)
		_ = json.Unmarshal([]byte(criteriaRaw), &rec.Criteria)
		_ = json.Unmarshal([]byte(pathsRaw), &rec.Paths)
		records = append(records, rec)
	}
	return records, rows.Err()
}

func readItemFollowups(r *store.Reader, itemID string) (followups, origins []outsideWorkView, err error) {
	ok, err := itemFollowupsTableExists(r)
	if err != nil || !ok {
		return nil, nil, err
	}
	followups, err = listOutsideWork(r, "", "", itemID, "", "")
	if err != nil {
		return nil, nil, err
	}
	origins, err = listOutsideWork(r, "", "", "", itemID, "")
	if err != nil {
		return nil, nil, err
	}
	return followups, origins, nil
}

func readRunOutsideWork(r *store.Reader, runID string) ([]outsideWorkView, string, error) {
	records, err := listOutsideWork(r, "", "", "", "", runID)
	if err != nil || len(records) == 0 {
		return nil, "", err
	}
	var filed, dedup, pending, blocked int
	for _, rec := range records {
		switch rec.Disposition {
		case "filed":
			filed++
		case "deduplicated":
			dedup++
		case "pending-triage", "held-at-limit":
			pending++
		}
		if rec.Mode == "block" {
			blocked++
		}
	}
	summary := fmt.Sprintf("outside_work: %d filed, %d deduplicated, %d pending-triage, %d blocked-self", filed, dedup, pending, blocked)
	return records, summary, nil
}

func unblocksCountsForItems(def definition.Definition, items []storeItem, edgesByItem map[string][]storeEdge) map[string]int {
	counts := make(map[string]int)
	for _, it := range items {
		lc := lifecycleFor(def, it.Kind)
		if lc.IsFinished(it.State) || isClosedState(def, it.Kind, it.State) || it.State == "abandoned" || it.State == "deleted" {
			continue
		}
		seen := make(map[string]bool)
		for _, e := range edgesByItem[it.ItemID] {
			if e.BlockedBy != "" && !seen[e.BlockedBy] {
				seen[e.BlockedBy] = true
				counts[e.BlockedBy]++
			}
		}
		if dep, ok := strings.CutPrefix(it.Waiter, "item:"); ok && dep != "" && !seen[dep] {
			counts[dep]++
		}
	}
	return counts
}

func (s *server) outsideWorkPayload(r *store.Reader, req *http.Request) (any, *apiFailure) {
	ok, err := itemFollowupsTableExists(r)
	if err != nil {
		return nil, unreadable(err)
	}
	if !ok {
		return map[string]any{"records": []outsideWorkView{}, "held_count": 0}, nil
	}
	q := req.URL.Query()
	records, err := listOutsideWork(r, q.Get("disposition"), q.Get("mode"), q.Get("source_item_id"), q.Get("target_item_id"), "")
	if err != nil {
		return nil, failure(codeBadQuery, "%v", err)
	}
	heldCount, err := readHeldOutsideWorkCount(r)
	if err != nil {
		return nil, unreadable(err)
	}
	return map[string]any{"records": records, "held_count": heldCount}, nil
}
