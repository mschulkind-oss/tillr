// Command tillr-watch observes events and reports alert episodes without applying remedies.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	// Match tillr-store's producer registry. Linking the drain package registers
	// its event kinds; no drain command or loop runs in this process.
	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/discovery"
	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tlog"
	"github.com/mschulkind-oss/tillr/watch"
)

const help = `Usage:
  tillr-watch <command> [flags]

Daily commands, in task order:
  eval      evaluate the rules once against a store or state file
  status    show current alerts (--unsettled for the ones awaiting action)
  wait      block until a notice arrives, then print it
  ack       acknowledge an alert
  settle    close an alert with an outcome
  silence   mute a rule or alert for a while

Examples:
  tillr-watch status --store .tillr/state.db --unsettled
  tillr-watch wait --store .tillr/state.db
  tillr-watch ack ALERT_ID --store .tillr/state.db --by whale --note "looking"

Omitting --timeout blocks indefinitely on wait until a notice arrives; that is the
persistent watcher. Use --timeout only for a bounded probe; it remains for compatibility
with bounded scripts (exit 1 means quiet), not standing watchers.

Run tillr-watch <command> --help for one command's flags; see tools/tillr-watch/README.md
for recipes.

All command forms:
  tillr watch eval --once (--store PATH | --state PATH) [--rules DIR] [--root DIR] [--no-shipped-rules]
  tillr watch status (--store PATH | --state PATH) [--rules DIR] [--root DIR] [--no-shipped-rules] [--unsettled [--include-resolved]] [--recent DUR] [--json]
  tillr watch daemon (--store PATH | --state PATH) [--rules DIR] [--root DIR] [--no-shipped-rules]
  tillr watch subscribe (--store PATH | --state PATH) --consumer ID [--once] [--timeout DUR] [--fallback-poll DUR] [--no-notify]
  tillr watch wait (--store PATH | --state PATH) [--rules DIR] [--root DIR] [--no-shipped-rules] [--owner ID] [--follow] [--fallback-poll DUR] [--unsettled-remind-after DUR] [--no-reminders] [--no-notify] [--seen-through SEQ] [--timeout DUR]
  tillr watch seen (--store PATH | --state PATH) --through SEQ [--owner ID]
  tillr watch ack ID (--store PATH | --state PATH) --by ACTOR [--note TEXT]
  tillr watch investigate ID (--store PATH | --state PATH) --by ACTOR --cause TEXT --evidence TEXT
  tillr watch settle ID (--store PATH | --state PATH) --by ACTOR --outcome (fix-rule|fix-fault) --item ITEM_ID [--link-kind filed|linked] [--cause TEXT --evidence TEXT]
  tillr watch settle ID (--store PATH | --state PATH) --by ACTOR --outcome external-fix (--repo REPO --commit COMMIT | --ref TEXT) --reason TEXT [--cause TEXT --evidence TEXT]
  tillr watch settle ID (--store PATH | --state PATH) --by ACTOR --outcome no-change --cause TEXT --evidence TEXT
  tillr watch claim-triage ID --run RUN_ID --store PATH
  tillr watch record-triage ID --run RUN_ID --outcome (filed|linked|escalated) --finding TEXT [--outcome-kind (fix-fault|fix-rule)] [--item ITEM_ID] [--escalate-to (operator-session|owner)] [--action-needed TEXT] [--question TEXT] [--option TEXT]... --store PATH
  tillr watch silence ID (--store PATH | --state PATH) --by ACTOR --item ITEM_ID --reason TEXT (--until DUR_OR_TIME | --until-change) [--cause TEXT --evidence TEXT] [--rules DIR] [--root DIR] [--no-shipped-rules]
  tillr watch silence --rule ID [--var KEY=VAL ...] (--store PATH | --state PATH) [--rules DIR] [--root DIR] [--no-shipped-rules] --by ACTOR --item ITEM_ID --reason TEXT (--until DUR_OR_TIME | --until-change) --cause TEXT --evidence TEXT
  tillr watch silence list (--store PATH | --state PATH) [--all] [--json]
  tillr watch silence lift SILENCE_ID (--store PATH | --state PATH) --by ACTOR --reason TEXT
  tillr watch rule list (--store PATH | --state PATH) [--rules DIR] [--root DIR] [--no-shipped-rules]
  tillr watch rule show ID (--store PATH | --state PATH) [--rules DIR] [--root DIR] [--no-shipped-rules]
  tillr watch rule add FILE (--store PATH | --state PATH) [--rules DIR] [--root DIR] [--no-shipped-rules] --by ACTOR
  tillr watch rule tune ID (--store PATH | --state PATH) [--rules DIR] [--root DIR] [--no-shipped-rules] --by ACTOR --set KEY=TOML [--set KEY=TOML ...]
  tillr watch rule reset ID (--store PATH | --state PATH) [--rules DIR] [--root DIR] [--no-shipped-rules] --by ACTOR
  tillr watch rule export (--store PATH | --state PATH) [--rules DIR] [--root DIR] [--no-shipped-rules]
  tillr watch add --state PATH (--jsonl PATH | --log PATH [--matches REGEX] | --git-repo DIR | --pid N | --pid-file PATH | --lock-file PATH) [--id ID] [--where EXPR] [--clear-where EXPR] [--pattern PATTERN] [--window DUR] [--threshold N] [--group-by FIELD] [--once] [--owner ID] [--severity (info|warning|high)] [--note TEXT]
  tillr watch list --state PATH [--all] [--json]
  tillr watch edit ID --state PATH [--jsonl PATH | --log PATH [--matches REGEX] | --git-repo DIR | --pid N | --pid-file PATH | --lock-file PATH] [--where EXPR] [--clear-where EXPR] [--pattern PATTERN] [--window DUR] [--threshold N] [--group-by FIELD] [--once[=BOOL]] [--owner ID] [--severity (info|warning|high)] [--note TEXT]
  tillr watch drop ID --state PATH
  tillr watch lint [<repo-or-dir>] [--charter <path>] [--workflows <path>] [--policy <path>]... [--rules <path>] [--no-shipped-rules]

--store reads the tillr store; --state PATH keeps episodes, cursors and notices in a standalone
SQLite file and takes rules that each name a [rule.source] (shipped tillr rules are skipped).
--owner defaults to operator-session with --store and to default with --state. wait prints
TILLR_WATCH_NOTICE with --store and WATCH_NOTICE with --state. --store and --state are
mutually exclusive.
add records an ad-hoc watch in the --state file; wait, eval and status evaluate it beside --rules.
A --once watch retires only when its owner confirms the notice with seen --through SEQ (or
wait --seen-through SEQ), never when wait prints it. One --state file reads one source, so its
watches must name the same source.

Watch reports conditions from store events. It never executes guidance or dispatches a run.
`

func watchLogRoot(args []string) string {
	for i, a := range args {
		if (a == "--root" || a == "--store" || a == "--state") && i+1 < len(args) {
			p := args[i+1]
			if a == "--root" {
				return p
			}
			if abs, err := filepath.Abs(p); err == nil {
				p = abs
				for dir := filepath.Dir(p); ; dir = filepath.Dir(dir) {
					if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
						return dir
					}
					if filepath.Dir(dir) == dir {
						break
					}
				}
			}
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return "."
}

func main() {
	defer store.FlushSQLiteTraceAtExit()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	store.FlushSQLiteTraceAtExit()
	os.Exit(code)
}

func run(ctx context.Context, args []string, out, stderr io.Writer) int {
	return runWithTicks(ctx, args, out, stderr, nil)
}

// ticks overrides the fallback clock in tests; wait uses a 15-second fallback
// ticker and daemon uses a 60-second ticker.
func runWithTicks(ctx context.Context, args []string, out, stderr io.Writer, ticks <-chan time.Time) int {
	return runWithWaitHooks(ctx, args, out, stderr, ticks, nil)
}

func runWithWaitHooks(ctx context.Context, args []string, out, stderr io.Writer, ticks <-chan time.Time, hooks *waitTestHooks) (code int) {
	logRoot := watchLogRoot(args)
	closeLog, _ := tlog.Init(tlog.Config{Root: logRoot, Binary: "tillr-watch"})
	defer closeLog()
	// A panic is a bug, not an outcome: exit 5.
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(stderr, "tillr watch: internal error: %v\n", r)
			code = record.ExitInternal
		}
	}()
	fail := failer(stderr, scanBackend(args))
	if handled, code := discovery.HandleMeta(args, out, stderr, tillrWatchSchema); handled {
		return code
	}
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, help)
		return 0
	}
	if args[0] == "--version" {
		fmt.Fprintln(out, buildstamp.Read().String())
		return 0
	}
	face := args[0]
	switch face {
	case "ack", "investigate", "settle":
		if err := runEpisode(ctx, face, args[1:], out); err != nil {
			return fail(err)
		}
		return 0
	case "claim-triage":
		if err := runClaimTriage(ctx, args[1:], out); err != nil {
			return fail(err)
		}
		return 0
	case "record-triage":
		if err := runRecordTriage(ctx, args[1:], out); err != nil {
			return fail(err)
		}
		return 0
	case "silence":
		if err := runSilence(ctx, args[1:], out); err != nil {
			return fail(err)
		}
		return 0
	case "rule":
		if err := runRule(ctx, args[1:], out); err != nil {
			return fail(err)
		}
		return 0
	case "add", "list", "edit", "drop":
		if err := runAgentWatch(ctx, face, args[1:], out); err != nil {
			return fail(err)
		}
		return 0
	case "subscribe":
		if err := runSubscribe(ctx, args[1:], out, ticks); err != nil {
			return fail(err)
		}
		return 0
	case "lint":
		return runLint(ctx, args[1:], out, stderr)
	}
	f := flag.NewFlagSet(face, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	tgt := bindTarget(f)
	var dir, owner, root, recentStr string
	var timeout, fallbackPoll, unsettledRemindAfter, fixStallAfter, recent time.Duration
	var cursor int64
	var once, follow, noNotify, noReminders, verbose, asJSON, onlyUnsettled, includeResolved, noShipped bool
	switch face {
	case "eval", "wait", "status", "daemon":
		f.StringVar(&dir, "rules", "", "directory of TOML rules")
		f.StringVar(&root, "root", "", "repository for Git projections")
		f.BoolVar(&noShipped, "no-shipped-rules", false, "omit tillr's embedded shipped rules")
	case "seen":
	default:
		return fail(usagef("unknown face %q", face))
	}
	switch face {
	case "eval":
		f.BoolVar(&once, "once", false, "evaluate once")
	case "status":
		f.BoolVar(&asJSON, "json", false, "print the status report as JSON")
		f.BoolVar(&onlyUnsettled, "unsettled", false, "list live unsettled episodes (resolved ones with --include-resolved)")
		f.BoolVar(&includeResolved, "include-resolved", false, "with --unsettled, also list resolved (historical) unsettled episodes")
		f.StringVar(&recentStr, "recent", "", "list episodes opened, triaged, and resolved within this window")
	case "wait":
		f.StringVar(&owner, "owner", "", "delivery owner (foreground with --store, default with --state)")
		f.DurationVar(&timeout, "timeout", 0, "bounded probe only: exit 1 if no notice within this time (omit to block until a notice)")
		f.BoolVar(&follow, "follow", false, "remain attached after notices")
		f.DurationVar(&fallbackPoll, "fallback-poll", defaultFallbackPoll, "fallback poll interval")
		f.DurationVar(&unsettledRemindAfter, "unsettled-remind-after", watch.DefaultUnsettledRemindAfter, "re-emit unsettled alerts after this interval")
		f.DurationVar(&fixStallAfter, "fix-stall-after", watch.DefaultFixStallAfter, "wake quiet item-linked alerts after this idle duration")
		f.BoolVar(&noReminders, "no-reminders", false, "suppress UNSETTLED reminder wakes; wake only on new notices")
		f.BoolVar(&noNotify, "no-notify", false, "disable notification socket subscription")
		f.BoolVar(&verbose, "verbose", false, "print out-of-scope charter rule diagnostics")
		f.Int64Var(&cursor, "seen-through", -1, "confirm a previously shown cursor before evaluation")
	case "seen":
		f.StringVar(&owner, "owner", "", "delivery owner (foreground with --store, default with --state)")
		f.Int64Var(&cursor, "through", -1, "confirm a previously shown cursor")
	}
	if err := f.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			printCommandHelp(out, face)
			return 0
		}
		return fail(asUsage(err))
	}
	set := map[string]bool{}
	f.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if err := tgt.conflict(); err != nil {
		return fail(err)
	}
	stateMode := tgt.isState()
	dbPath := tgt.path()
	if !stateMode && !set["root"] && root == "" && dbPath != "" {
		if absStore, err := filepath.Abs(dbPath); err == nil && filepath.Base(filepath.Dir(absStore)) == ".tillr" {
			candidate := filepath.Dir(filepath.Dir(absStore))
			if _, statErr := os.Stat(filepath.Join(candidate, ".git")); statErr == nil {
				root = candidate
			}
		}
	}
	if !set["owner"] {
		owner = defaultStoreOwner
		if stateMode {
			owner = defaultStateOwner
		}
	}
	if f.NArg() != 0 || dbPath == "" || (face == "eval" && !once) || (face == "seen" && !set["through"]) {
		return fail(usagef("invalid arguments; see --help"))
	}
	if set["rules"] && dir == "" {
		return fail(usagef("--rules must not be empty"))
	}
	if (set["through"] || set["seen-through"]) && cursor < 0 {
		return fail(usagef("seen cursor must be nonnegative"))
	}
	if follow && set["timeout"] {
		return fail(usagef("--follow cannot be combined with --timeout"))
	}
	if set["timeout"] && timeout <= 0 {
		return fail(usagef("timeout must be positive"))
	}
	if set["fallback-poll"] && fallbackPoll <= 0 {
		return fail(usagef("fallback-poll must be positive"))
	}
	if set["unsettled-remind-after"] && unsettledRemindAfter <= 0 {
		return fail(usagef("unsettled-remind-after must be positive"))
	}
	if set["fix-stall-after"] && fixStallAfter <= 0 {
		return fail(usagef("fix-stall-after must be positive"))
	}
	if set["owner"] && owner == "" {
		return fail(usagef("owner must not be empty"))
	}
	if set["recent"] {
		recent = watch.ParseWindow(recentStr)
		if recent <= 0 {
			var parseErr error
			recent, parseErr = time.ParseDuration(recentStr)
			if parseErr != nil || recent <= 0 {
				return fail(usagef("recent must be a positive duration"))
			}
		}
	}
	var rules []watch.Rule
	if face != "seen" {
		var err error
		if stateMode {
			rules, err = loadStateRules(dir, root)
			if err != nil {
				return fail(ruleLoadFailure(err))
			}
			// A state file the watcher cannot read is a backend failure, not a rule fault.
			if rules, err = withAgentWatchRules(ctx, dbPath, rules); err != nil {
				return fail(err)
			}
		} else {
			rules, err = loadRuntimeCLIRules(dir, root, dbPath, noShipped)
		}
		if err != nil {
			return fail(ruleLoadFailure(err))
		}
	}
	if face == "daemon" && ctx.Err() != nil {
		return 0
	}
	if face == "wait" || face == "daemon" {
		procgroup.ApplyPriorityToPID(os.Getpid(), procgroup.ResolvePriorityPolicy(15, []string{procgroup.SubprocessNiceEnv}, []string{procgroup.SubprocessIONiceEnv}))
	}
	if stateMode {
		return runStateFace(ctx, stateFace{
			face: face, path: dbPath, rules: rules, rulesDir: dir, root: root, noShipped: noShipped,
			owner: owner, timeout: timeout, fallbackPoll: fallbackPoll, unsettledRemindAfter: unsettledRemindAfter,
			follow: follow, noNotify: noNotify, noReminders: noReminders, cursor: cursor, seenThrough: set["seen-through"] || set["through"],
			asJSON: asJSON, onlyUnsettled: onlyUnsettled, includeResolved: includeResolved, recent: recent,
		}, out, stderr, ticks, hooks)
	}
	var err error
	storePath := dbPath
	if face == "wait" || face == "status" || face == "daemon" {
		// Use the underlying store for WAL wakeups and attachment evidence,
		// even if one command uses a symlink. Keep the argument for re-arm.
		storePath, err = filepath.EvalSymlinks(storePath)
		if err != nil {
			return fail(err)
		}
	}
	if face == "status" {
		if err := printStatus(ctx, watch.Evaluator{Rules: rules, Root: root}, storePath, onlyUnsettled, includeResolved, recent, asJSON, out, stderr); err != nil {
			return fail(err)
		}
		return 0
	}
	if face == "wait" {
		waitOpts := waitOptions{
			owner:                owner,
			storePath:            dbPath,
			rulesPath:            dir,
			root:                 root,
			noShippedRules:       noShipped,
			timeout:              timeout,
			fallbackPoll:         fallbackPoll,
			unsettledRemindAfter: unsettledRemindAfter,
			fixStallAfter:        fixStallAfter,
			follow:               follow,
			noNotify:             noNotify,
			noReminders:          noReminders,
			verbose:              verbose,
			ticks:                ticks,
			hooks:                hooks,
		}
		if set["seen-through"] {
			waitOpts.seenThrough = cursor
			waitOpts.rearmThrough = cursor
		}
		var deadline <-chan time.Time
		if hooks != nil && hooks.deadline != nil {
			deadline = hooks.deadline
		} else if timeout > 0 {
			timer := time.NewTimer(timeout)
			defer timer.Stop()
			deadline = timer.C
		}
		waitOpts.deadline = deadline
		var openOpts []store.OpenOption
		var onBusy func(error)
		if hooks != nil {
			openOpts = hooks.openOpts
			onBusy = hooks.onBusy
		}
		failWaitStore := func(err error) int {
			code, wrapped := waitStoreFailure(ctx, err)
			fmt.Fprintln(stderr, "tillr watch:", wrapped)
			return code
		}
		var installedPath string
		code := func() int {
			var s *store.Store
			if timedOut, err := retryOnBusy(ctx, deadline, onBusy, func() error {
				var err error
				s, err = store.OpenMigrated(ctx, storePath, append(openOpts[:len(openOpts):len(openOpts)], store.WithPrivateConnections())...)
				return err
			}); timedOut {
				code, err := timeoutWait(out, waitOpts)
				if err != nil {
					return fail(err)
				}
				return code
			} else if err != nil {
				return failWaitStore(err)
			}
			defer s.Close()
			e := watch.Evaluator{Store: s, Rules: rules, Root: root, FixStallAfter: fixStallAfter}
			if hooks != nil && hooks.clock != nil {
				e.Clock = hooks.clock
			}
			if timedOut, err := retryOnBusy(ctx, deadline, onBusy, func() error {
				return e.CheckRules(ctx)
			}); timedOut {
				code, err := timeoutWait(out, waitOpts)
				if err != nil {
					return fail(err)
				}
				return code
			} else if err != nil {
				if strings.HasPrefix(err.Error(), "rule ") {
					return fail(asUsage(err))
				}
				return failWaitStore(err)
			}
			attachment, err := attach(storePath, owner)
			if err != nil {
				return fail(err)
			}
			defer attachment.Close()
			// Confirm before evaluating or printing any rule diagnostics.
			if set["seen-through"] {
				if timedOut, err := retryOnBusy(ctx, deadline, onBusy, func() error {
					return e.ConfirmWaitCursor(ctx, owner, cursor)
				}); timedOut {
					code, err := timeoutWait(out, waitOpts)
					if err != nil {
						return fail(err)
					}
					return code
				} else if err != nil {
					if strings.Contains(err.Error(), "seen cursor") {
						return fail(asUsage(err))
					}
					return failWaitStore(err)
				}
			}
			code, err := wait(ctx, e, waitOpts, out, stderr)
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
			code, err := reexecWait(installedPath, waitOpts, out)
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
	s, err := store.OpenMigrated(ctx, storePath, store.WithPrivateConnections())
	if err != nil {
		if face == "daemon" && ctx.Err() != nil {
			return 0
		}
		return fail(err)
	}
	defer s.Close()
	e := watch.Evaluator{Store: s, Rules: rules, Root: root}
	if hooks != nil && hooks.clock != nil {
		e.Clock = hooks.clock
	}
	// Confirm before evaluating or printing any rule diagnostics.
	if set["through"] {
		if err := e.Seen(ctx, owner, cursor); err != nil {
			return fail(seenFailure(err))
		}
	}
	switch face {
	case "eval":
		results, err := e.EvaluateRules(ctx)
		if err != nil {
			if strings.HasPrefix(err.Error(), "rule ") {
				return fail(asUsage(err))
			}
			return fail(err)
		}
		var diagnostics ruleDiagnostics
		diagnostics.report(stderr, results)
		reportSkipped(stderr, results, nil)
	case "daemon":
		if err := daemon(ctx, e, "", stderr, ticks); err != nil {
			return fail(err)
		}
	}
	return 0
}
