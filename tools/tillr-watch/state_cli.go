package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/watch"
)

// defaultStateOwner is the delivery owner in --state mode; --store mode uses
// "operator-session" so drain alerts routed to operator-session and foreground are delivered.
const (
	defaultStateOwner = "default"
	defaultStoreOwner = "operator-session"
)

// target is the backend a command names: a tillr store (--store) or a
// standalone watch state file (--state). The two are mutually exclusive.
type target struct{ store, state string }

func bindTarget(f *flag.FlagSet) *target {
	t := &target{}
	f.StringVar(&t.store, "store", "", "path to the tillr state database")
	f.StringVar(&t.state, "state", "", "path to a standalone watch state file")
	return t
}

// conflict refuses naming both backends.
func (t *target) conflict() error {
	if t.store != "" && t.state != "" {
		return usagef("--store and --state are mutually exclusive")
	}
	return nil
}

func (t *target) isState() bool { return t.state != "" }

func (t *target) backendFlag() string {
	if t.state != "" {
		return "--state " + shellWord(t.state)
	}
	return "--store " + shellWord(t.store)
}

// path answers the named backend's path, empty when neither is named.
func (t *target) path() string {
	if t.state != "" {
		return t.state
	}
	return t.store
}

// loadStateRules loads the repository rules a --state command runs: shipped
// tillr rules are skipped, a rule without [rule.source] is refused naming it,
// and event kinds no tillr producer registered are allowed.
func loadStateRules(rulesPath, root string) ([]watch.Rule, error) {
	repoDir, err := repoRulesDir(rulesPath, root, "")
	if err != nil {
		return nil, err
	}
	opts := watch.RuleLoadOptions{AllowUnregisteredKinds: true, NoTillrStore: true}
	key := compiledRuleKey{
		noShipped: true,
		repoDir:   canonicalRuleDir(repoDir),
		opts:      opts,
	}
	return ruleLayerCache.load(key, nil, repoDir)
}

// openExistingState opens a state file for writing without creating it.
func openExistingState(ctx context.Context, path string) (*watch.SQLiteState, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("state %s: %w", path, err)
	}
	return watch.OpenSQLiteState(ctx, path)
}

// resolveStatePath follows a symlinked state path when the file exists, so
// every command names one attachment directory.
func resolveStatePath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

func runStateRule(ctx context.Context, path, command, arg string, files []watch.Rule, sets []string, by string, writes bool, out io.Writer) error {
	if writes {
		var data []byte
		if command == "add" {
			var err error
			if data, err = os.ReadFile(arg); err != nil {
				return err
			}
			if _, err := watch.LoadStandaloneRuleDocument(arg, data); err != nil {
				return err
			}
		}
		st, err := openExistingState(ctx, resolveStatePath(path))
		if err != nil {
			return err
		}
		defer st.Close()
		changes := watch.RuleStore{State: st, FileRules: files}
		switch command {
		case "add":
			return changes.Add(ctx, arg, data, by)
		case "tune":
			return changes.Tune(ctx, arg, sets, by)
		default: // reset
			return changes.Reset(ctx, arg, by)
		}
	}
	st, err := watch.OpenSQLiteStateReadOnly(ctx, resolveStatePath(path))
	if err != nil {
		return err
	}
	defer st.Close()
	var buf bytes.Buffer
	if err := st.ReadState(ctx, func(rd watch.StateReader) error {
		if command == "export" {
			stored, err := watch.ReadStoredRules(rd)
			if err != nil {
				return err
			}
			return printRuleTOML(&buf, stored)
		}
		effective, err := watch.EffectiveRules(rd, files)
		if err != nil {
			return err
		}
		return reportRules(effective, command, arg, &buf)
	}); err != nil {
		return err
	}
	_, err = out.Write(buf.Bytes())
	return err
}

// sourceFactory builds the observation source a rule's [rule.source] table
// names, from its validated configuration.
type sourceFactory func(root string, cfg map[string]any) (watch.ObservationSource, error)

// sourceFactories maps a [rule.source] type to its adapter. Each source
// adapter registers itself here; a type with no adapter is refused by name.
var sourceFactories = map[string]sourceFactory{
	watch.RuleSourceTypeJSONL: func(root string, cfg map[string]any) (watch.ObservationSource, error) {
		return watch.NewJSONLSource(root, cfg)
	},
	watch.RuleSourceTypeLog: func(root string, cfg map[string]any) (watch.ObservationSource, error) {
		return watch.NewLogSource(root, cfg)
	},
	watch.RuleSourceTypeGit: func(root string, cfg map[string]any) (watch.ObservationSource, error) {
		return watch.NewGitSource(root, cfg)
	},
	watch.RuleSourceTypeProcess: func(root string, cfg map[string]any) (watch.ObservationSource, error) {
		return watch.NewProcessSource(root, cfg)
	},
}

// emptySource is the source of a state with no rules: it observes nothing.
type emptySource struct{}

func (emptySource) ReadWindow(context.Context, int64, []string) ([]watch.Observation, watch.SourceCursor, watch.SkippedLines, error) {
	return nil, watch.SourceCursor{}, 0, nil
}

func (emptySource) Project(context.Context, []string) (map[string]any, error) { return nil, nil }

func (emptySource) WatchTargets() ([]string, time.Duration) { return nil, 0 }

// stateSource builds the one observation source the rules read. An evaluator
// reads a single source, so rules naming different sources are refused.
func stateSource(rules []watch.Rule, root string) (watch.ObservationSource, error) {
	type key struct{ typ, cfg string }
	chosen := map[key]watch.Rule{}
	for _, r := range rules {
		raw, err := json.Marshal(r.Source.Config)
		if err != nil {
			return nil, fmt.Errorf("rule %s: [rule.source]: %w", r.ID, err)
		}
		chosen[key{r.Source.Type, string(raw)}] = r
	}
	switch len(chosen) {
	case 0:
		return emptySource{}, nil
	case 1:
		for k, r := range chosen {
			factory, ok := sourceFactories[k.typ]
			if !ok {
				return nil, fmt.Errorf("rule %s: [rule.source] type %q has no source adapter in --state mode", r.ID, k.typ)
			}
			return factory(root, r.Source.Config)
		}
	}
	ids := make([]string, 0, len(chosen))
	for _, r := range chosen {
		ids = append(ids, r.ID)
	}
	sort.Strings(ids)
	return nil, fmt.Errorf("rules %v name different [rule.source] tables; one --state run reads one source", ids)
}

// stateWake wakes on writes to the state file's directory entries and on a
// fallback ticker. It watches the parent directory, not the file, because
// SQLite may unlink and recreate -wal.
type stateWake struct {
	watcher *fsnotify.Watcher
	db, wal string
	sources map[string]bool // source files whose directory entries also wake
	dirs    map[string]bool // source directories (trailing slash) where any entry wakes
	ticks   <-chan time.Time
	ticker  *time.Ticker
}

func newStateWake(path string, poll time.Duration, ticks <-chan time.Time, sourceFiles ...string) (*stateWake, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	db := filepath.Clean(path)
	if err := w.Add(filepath.Dir(db)); err != nil {
		w.Close()
		return nil, err
	}
	s := &stateWake{watcher: w, db: db, wal: db + "-wal", ticks: ticks, sources: map[string]bool{}, dirs: map[string]bool{}}
	// A source file is watched through its parent directory so that creating
	// it, not only appending to it, wakes the loop.
	added := map[string]bool{filepath.Dir(db): true}
	for _, f := range sourceFiles {
		if strings.HasSuffix(f, string(filepath.Separator)) {
			dir := filepath.Clean(f)
			s.dirs[dir] = true
			if !added[dir] {
				added[dir] = true
				if err := w.Add(dir); err != nil && !os.IsNotExist(err) {
					w.Close()
					return nil, err
				}
			}
			continue
		}
		f = filepath.Clean(f)
		s.sources[f] = true
		if dir := filepath.Dir(f); !added[dir] {
			added[dir] = true
			if err := w.Add(dir); err != nil && !os.IsNotExist(err) {
				w.Close()
				return nil, err
			}
		}
	}
	if ticks == nil {
		if poll <= 0 {
			poll = defaultFallbackPoll
		}
		s.ticker = time.NewTicker(poll)
		s.ticks = s.ticker.C
	}
	return s, nil
}

func (s *stateWake) close() {
	if s.ticker != nil {
		s.ticker.Stop()
	}
	s.watcher.Close()
}

func (s *stateWake) coalesceArmed() bool { return false }

// beginPass discards directory events that precede the pass about to read the
// state, so only a write after the read wakes the next sleep.
func (s *stateWake) beginPass() {
	for {
		select {
		case <-s.watcher.Events:
		case <-s.watcher.Errors:
		default:
			return
		}
	}
}

func (s *stateWake) next(ctx context.Context, deadline <-chan time.Time) (wakeReason, error) {
	if ctx.Err() != nil {
		return walWake, ctx.Err()
	}
	for {
		select {
		case <-ctx.Done():
			return walWake, ctx.Err()
		case <-deadline:
			return deadlineWake, nil
		case <-s.ticks:
			return timerWake, nil
		case ev, ok := <-s.watcher.Events:
			if !ok {
				return walWake, errors.New("state watcher closed")
			}
			if (ev.Name == s.db || ev.Name == s.wal || s.sources[ev.Name] || s.dirs[filepath.Dir(ev.Name)]) && ev.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Remove|fsnotify.Rename) != 0 {
				return walWake, nil
			}
		case err, ok := <-s.watcher.Errors:
			if !ok {
				return walWake, errors.New("state watcher closed")
			}
			return walWake, err
		}
	}
}

// stateDaemonWake adapts stateWake to the daemon's wake contract.
type stateDaemonWake struct{ *stateWake }

func (s stateDaemonWake) beginPass(context.Context) error {
	s.stateWake.beginPass()
	return nil
}

// stateFace is a parsed eval, status, seen, daemon or wait command that keeps
// its state in a --state file.
type stateFace struct {
	face, path                             string
	rules                                  []watch.Rule
	rulesDir, root                         string
	noShipped                              bool
	owner                                  string
	timeout, fallbackPoll                  time.Duration
	unsettledRemindAfter                   time.Duration
	follow, noNotify, noReminders          bool
	cursor                                 int64
	seenThrough                            bool
	asJSON, onlyUnsettled, includeResolved bool
	recent                                 time.Duration
}

// runStateFace runs one of the main faces over a --state file with no tillr
// store: the observation source comes from the rules' [rule.source] tables.
func runStateFace(ctx context.Context, p stateFace, out, stderr io.Writer, ticks <-chan time.Time, hooks *waitTestHooks) int {
	fail := failer(stderr, backend{path: p.path, state: true})
	if p.face == "daemon" && ctx.Err() != nil {
		return 0
	}
	var src watch.ObservationSource = emptySource{}
	if p.face != "seen" {
		var err error
		if src, err = stateSource(p.rules, p.root); err != nil {
			return fail(err)
		}
		if gs, ok := src.(*watch.GitSource); ok {
			p.root = gs.Root() // git_refs and lag_behind read the source's repository
		}
		if ns, ok := src.(watch.NoticeSource); ok {
			ns.SetNoticeSink(func(msg string) { fmt.Fprintln(stderr, msg) })
		}
	}
	var clock func() time.Time
	if hooks != nil {
		clock = hooks.clock
	}
	if p.face == "status" {
		st, err := watch.OpenSQLiteStateReadOnly(ctx, p.path)
		if err != nil {
			return fail(err)
		}
		defer st.Close()
		statePath := resolveStatePath(p.path)
		e := watch.Evaluator{State: st, Source: src, Rules: p.rules, Root: p.root, Clock: clock}
		s, err := e.ReadStatusWithOptions(ctx, func(owner string) (bool, error) { return isAttached(statePath, owner) },
			watch.StatusOptions{OnlyUnsettled: p.onlyUnsettled, IncludeResolved: p.includeResolved, Recent: p.recent})
		if err != nil {
			return fail(err)
		}
		if err := renderStatus(s, p.onlyUnsettled, p.includeResolved, p.recent, p.asJSON, out, stderr); err != nil {
			return fail(err)
		}
		return 0
	}
	if p.face == "wait" {
		return runStateWait(ctx, p, src, out, stderr, ticks, hooks)
	}
	st, err := watch.OpenSQLiteState(ctx, p.path)
	if err != nil {
		if p.face == "daemon" && ctx.Err() != nil {
			return 0
		}
		return fail(err)
	}
	defer st.Close()
	e := watch.Evaluator{State: st, Source: src, Rules: p.rules, Root: p.root, Clock: clock}
	if p.face == "seen" {
		if err := e.Seen(ctx, p.owner, p.cursor); err != nil {
			return fail(seenFailure(err))
		}
		return 0
	}
	switch p.face {
	case "eval":
		results, err := e.EvaluateRules(ctx)
		if err != nil {
			return fail(err)
		}
		var diagnostics ruleDiagnostics
		diagnostics.report(stderr, results)
		reportSkipped(stderr, results, nil)
	case "daemon":
		if err := daemon(ctx, e, resolveStatePath(p.path), stderr, ticks); err != nil {
			return fail(err)
		}
	}
	return 0
}

func runStateWait(ctx context.Context, p stateFace, src watch.ObservationSource, out, stderr io.Writer, ticks <-chan time.Time, hooks *waitTestHooks) int {
	fail := failer(stderr, backend{path: p.path, state: true})
	opts := waitOptions{
		owner: p.owner, storePath: p.path, rulesPath: p.rulesDir, root: p.root, noShippedRules: p.noShipped,
		stateMode: true, timeout: p.timeout, fallbackPoll: p.fallbackPoll, unsettledRemindAfter: p.unsettledRemindAfter,
		follow: p.follow, noNotify: p.noNotify, noReminders: p.noReminders, ticks: ticks, hooks: hooks,
	}
	if p.seenThrough {
		opts.seenThrough = p.cursor
		opts.rearmThrough = p.cursor
	}
	var deadline <-chan time.Time
	if hooks != nil && hooks.deadline != nil {
		deadline = hooks.deadline
	} else if p.timeout > 0 {
		timer := time.NewTimer(p.timeout)
		defer timer.Stop()
		deadline = timer.C
	}
	opts.deadline = deadline
	var onBusy func(error)
	if hooks != nil {
		onBusy = hooks.onBusy
	}
	timedOut := func() int {
		code, err := timeoutWait(out, opts)
		if err != nil {
			return fail(err)
		}
		return code
	}
	failWait := func(err error) int {
		code, wrapped := waitStoreFailure(ctx, err)
		fmt.Fprintln(stderr, "tillr watch:", wrapped)
		return code
	}
	var installedPath string
	code := func() int {
		var st *watch.SQLiteState
		if expired, err := retryOnBusy(ctx, deadline, onBusy, func() error {
			var err error
			st, err = watch.OpenSQLiteState(ctx, p.path)
			return err
		}); expired {
			return timedOut()
		} else if err != nil {
			return failWait(err)
		}
		defer st.Close()
		opts.watchPath = resolveStatePath(p.path)
		e := watch.Evaluator{State: st, Source: src, Rules: p.rules, Root: p.root}
		if hooks != nil && hooks.clock != nil {
			e.Clock = hooks.clock
		}
		if expired, err := retryOnBusy(ctx, deadline, onBusy, func() error { return e.CheckRules(ctx) }); expired {
			return timedOut()
		} else if err != nil {
			return fail(err)
		}
		attachment, err := attach(opts.watchPath, p.owner)
		if err != nil {
			return fail(err)
		}
		defer attachment.Close()
		if p.seenThrough {
			if expired, err := retryOnBusy(ctx, deadline, onBusy, func() error { return e.ConfirmWaitCursor(ctx, p.owner, p.cursor) }); expired {
				return timedOut()
			} else if err != nil {
				return fail(seenFailure(err))
			}
			// The confirmation may have retired a --once watch, which no later
			// evaluation in this run may read.
			if e.Rules, err = withAgentWatchRules(ctx, p.path, e.Rules); err != nil {
				return fail(err)
			}
		}
		code, err := wait(ctx, e, opts, out, stderr)
		var reexec *reexecBuildError
		if errors.As(err, &reexec) {
			installedPath = reexec.installedPath
			return 0
		}
		if err != nil {
			fmt.Fprintln(stderr, "tillr watch:", err)
			if code != 0 {
				return code
			}
			return record.ExitInternal
		}
		return code
	}()
	if installedPath != "" {
		code, err := reexecWait(installedPath, opts, out)
		if err != nil {
			fmt.Fprintln(stderr, "tillr watch:", err)
			if code != 0 {
				return code
			}
			return record.ExitInternal
		}
		return code
	}
	return code
}

// sourcePoll is the interval a source asks to be polled at, or 0.
func sourcePoll(src watch.ObservationSource) time.Duration {
	if src == nil {
		return 0
	}
	_, every := src.WatchTargets()
	return every
}

// sourceFiles lists the files a source asks the wake loop to watch.
func sourceFiles(src watch.ObservationSource) []string {
	if src == nil {
		return nil
	}
	paths, _ := src.WatchTargets()
	return paths
}
