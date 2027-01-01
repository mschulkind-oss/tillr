// Command tillr-drain computes one tick's dispatch decisions, and records them. It is the
// drain utility of the tillr suite: plan consumes a drain.pass, reads item, lane and run
// state, and writes one drain.decision record per item — and writes nothing else,
// anywhere; once does the same planning and then, in one write transaction, records the
// decisions in drain's own `dispatches` table and hands each dispatch decision's
// run.request to a caller-named runner; retry records one operator's authorization to
// re-dispatch a run the harness refused; boundary records the write boundary before and
// after a run and compares the pair. main keeps the flags, the exit codes and the process
// lifecycle, and the drain package keeps the kinds, the tick, the decision rules and the
// boundary snapshot.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/handaction"
	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/siblings"
	"github.com/mschulkind-oss/tillr/subprocenv"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/checkloop"
	"github.com/mschulkind-oss/tillr-drain/internal/ciwatch"
	"github.com/mschulkind-oss/tillr-drain/internal/liverun"
	"github.com/mschulkind-oss/tillr-drain/internal/loopmem"
	"github.com/mschulkind-oss/tillr-drain/internal/mechanic"
	"github.com/mschulkind-oss/tillr-drain/internal/pprofsock"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-drain/internal/scopelock"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/internal/workingmethods"
	"github.com/mschulkind-oss/tillr-drain/keep"
	"github.com/mschulkind-oss/tillr-drain/patchmoves"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr-gate/checkdecl"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-loop/loop"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/discovery"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/setupcheck"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/storepath"
	"github.com/mschulkind-oss/tillr/tlog"
)

// main flushes the SQLite trace on every route out of the process: before os.Exit,
// which skips defers, and through the deferred call when a panic unwinds this
// goroutine. Tracing off, each flush is one atomic load.
func main() {
	defer store.FlushSQLiteTraceAtExit()
	code := runMain(os.Args[1:])
	store.FlushSQLiteTraceAtExit()
	os.Exit(code)
}

func runMain(args []string) int {
	root := traceRepositoryRoot(args)
	cfg, _ := settings.Read(root)
	flush, _ := tlog.Init(tlog.Config{Levels: cfg.Logging.Levels, MaxBytes: cfg.Logging.MaxBytes, SegmentBytes: cfg.Logging.SegmentBytes, Binary: "tillr-drain", Root: root})
	defer flush()
	if os.Getenv("TILLR_DRAIN_EXEC_LOOP_ADAPTER") == "1" {
		_ = os.Unsetenv("TILLR_DRAIN_EXEC_LOOP_ADAPTER")
		return loop.Main(args, os.Stdin, os.Stdout, os.Stderr)
	}
	return dispatch(args)
}

func traceRepositoryRoot(args []string) string {
	root, _ := os.Getwd()
	for i, arg := range args {
		if arg == "--root" && i+1 < len(args) {
			root = args[i+1]
		} else if strings.HasPrefix(arg, "--root=") {
			root = strings.TrimPrefix(arg, "--root=")
		}
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	return root
}

// recordSinkName is the one runner this lane has, named for the caller and for the refusal
// that answers anything else.
const recordSinkName = "record-sink"

// dispatch runs one face and answers its exit code. It is not named run because the run
// package is, and one spelling per concept leaves the package the name.
func dispatch(args []string) int {
	return dispatchWithWriters(args, os.Stdout, os.Stderr)
}

func dispatchWithWriters(args []string, stdout, stderr io.Writer) int {
	if handled, code := discovery.HandleMeta(args, stdout, stderr, tillrDrainSchema); handled {
		return code
	}
	if len(args) == 0 {
		return fail(drain.Usagef("a face is required: %s", faceList))
	}
	if args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintf(stdout, helpText, faceList)
		return record.ExitOK
	}
	if args[0] == "--version" {
		fmt.Fprintln(stdout, drain.ReadBuildStamp().String())
		return record.ExitOK
	}
	face, rest := args[0], args[1:]
	switch face {
	case "probe-backend":
		return probeBackendFace(rest)
	case "workflow":
		return workflowFace(rest)
	case "context":
		return contextFace(rest, stdout, stderr)
	case "why":
		return whyFace(rest)
	case "workers":
		return workersFace(rest)
	case "policy":
		return policyFace(rest)
	case "profile":
		return profileFace(rest)
	case "pprof":
		return pprofFace(rest)
	case "report-perf":
		return reportPerfFace(rest)
	case "method":
		return methodFace(rest)
	case "plan":
		return planFace(rest)
	case "once":
		return onceFace(rest)
	case "split":
		return splitFace(rest)
	case "split-call":
		return splitCallFace(rest)
	case "clear-fault":
		return clearFaultFace(rest)
	case "accept-rewrite":
		return acceptRewriteFace(rest)
	case "rewrite-history":
		return rewriteHistoryFace(rest)
	case "acknowledge-patch-move":
		return acknowledgePatchMoveFace(rest)
	case "push":
		return pushFace(rest)
	case "ci-status":
		return ciStatusFace(rest)
	case "live-run":
		return liveRunFace(rest)
	case "sweep-refs":
		return sweepRefsFace(rest)
	case "gc":
		return gcFace(rest)
	case "dispose-ended":
		return disposeEndedFace(rest)
	case "acquit", "examine", "set-aside":
		return recoveryFace(face, rest)
	case "restage-lane":
		return restageLaneFace(rest)
	case "retry":
		return retryFace(rest)
	case "re-settle":
		return reSettleFace(rest)
	case "answer-condition":
		return answerConditionFace(rest)
	case "probe-conditions":
		return probeConditionsFace(rest)
	case "boundary":
		return boundaryFace(rest)
	case "resume":
		return resumeFace(rest)
	case "scale":
		return scaleFace(rest)
	case "alloc":
		return allocFace(rest)
	case "config":
		return configFace(rest)
	case "dispatch-scope":
		return dispatchScopeFace(rest)
	case "cutoff":
		return cutoffFace(rest)
	case "stop":
		return stopFace(rest)
	case "build-facts":
		return buildFactsFace(rest)
	case "roll-failed":
		return rollFailedFace(rest)
	case "scenario-admitted":
		return scenarioAdmittedFace(rest)
	case "loop":
		procgroup.ApplyPriorityToPID(os.Getpid(), procgroup.ResolvePriorityPolicy(15, []string{procgroup.SubprocessNiceEnv}, []string{procgroup.SubprocessIONiceEnv}))
		return loopFace(rest)
	case "restart":
		return restartFace(rest)
	case "mechanic-logs":
		return mechanicLogsFace(rest)
	case "mechanic-suite":
		return mechanicSuiteFace(rest)
	case "keep":
		procgroup.ApplyPriorityToPID(os.Getpid(), procgroup.ResolvePriorityPolicy(15, []string{procgroup.SubprocessNiceEnv}, []string{procgroup.SubprocessIONiceEnv}))
		return keep.Run(rest, os.Stdout, os.Stderr)
	case "loop-adapter":
		return loop.Main(rest, os.Stdin, os.Stdout, os.Stderr)
	case "status":
		return fail(drain.Usagef("unknown face %q: use `tillr-view status --store <path>` (or want %s)", face, faceList))
	default:
		return fail(drain.Usagef("unknown face %q: want %s", face, faceList))
	}
}

func acknowledgePatchMoveFace(args []string) int {
	fs := newFlagSet("acknowledge-patch-move")
	path := fs.String("store", "", "the store holding the observation (required)")
	seq := fs.Int64("observation", 0, "the boundary event sequence shown by waiting")
	fork := fs.String("fork", "", "the fork whose observed move was reviewed")
	by := fs.String("by", "", "who acknowledges the move (required)")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if err := storepath.Require(fs); err != nil {
		return fail(drain.Usagef("%v", err))
	}
	if *path == "" || *seq <= 0 || strings.TrimSpace(*fork) == "" || strings.TrimSpace(*by) == "" {
		return fail(drain.Usagef("acknowledge-patch-move needs --store <path>, --observation <sequence>, --fork <fork> and --by <owner>"))
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(openFailure(err))
	}
	ctx := context.Background()
	s, err := store.Open(ctx, *path, true)
	if err != nil {
		return fail(openFailure(err))
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := patchmoves.Acknowledge(tx, *seq, *fork, *by, time.Now().UTC()); err != nil {
			return drain.Usagef("%v", err)
		}
		return nil
	}); err != nil {
		return fail(err)
	}
	fmt.Printf("acknowledged patch/%s observation %d by %s\n", *fork, *seq, *by)
	revCmd := exec.CommandContext(ctx, "git", "-C", filepath.Dir(*path), "rev-parse", "--show-toplevel")
	subprocenv.Git(nil, "").Apply(revCmd)
	if raw, err := revCmd.Output(); err == nil {
		root := strings.TrimSpace(string(raw))
		if cfg, err := settings.Read(root); err == nil && drain.HasUnpublishedCommits(ctx, root, cfg.Push) {
			out, err := drain.PushOnce(ctx, root, *path)
			printPushOutcome(out, err, false)
		}
	}
	return record.ExitOK
}

func pushFace(args []string) int {
	fs := newFlagSet("push")
	root := fs.String("root", ".", "the repository to push")
	path := fs.String("store", "", "the store (default <root>/.tillr/state.db)")
	asJSON := fs.Bool("json", false, "emit the recorded push outcome as JSON")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if err := requireStore(fs, root); err != nil {
		return fail(err)
	}
	out, err := drain.PushOnce(context.Background(), *root, *path)
	return printPushOutcome(out, err, *asJSON)
}

func printPushOutcome(out drain.PushOutcome, err error, asJSON bool) int {
	if out.Kind == "" {
		return fail(err)
	}
	if asJSON {
		if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
			return fail(err)
		}
	} else {
		line := fmt.Sprintf("push %s (%s)", strings.TrimSpace(out.What+" "+out.Tip), out.Kind)
		if out.OK {
			fmt.Println(line)
		} else {
			fmt.Fprintf(os.Stderr, "%s: %s\n", line, out.Detail)
			if out.Mover != "" && !strings.Contains(out.Detail, out.Mover) {
				fmt.Fprintf(os.Stderr, "mover: %s\n", out.Mover)
			}
		}
	}
	if out.OK {
		return record.ExitOK
	}
	return drain.ExitCode(err)
}

func ciStatusFace(args []string) int {
	fs := newFlagSet("ci-status")
	root := fs.String("root", ".", "the repository root")
	path := fs.String("store", "", "the store (default <root>/.tillr/state.db)")
	target := fs.String("target", "", "check only the named [[ci.target]]")
	asJSON := fs.Bool("json", false, "emit the probe report as JSON")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	cfg, err := settings.Read(*root)
	if err != nil {
		return fail(drain.Usagef("%v", err))
	}
	report, err := ciwatch.CheckStatus(context.Background(), *root, *path, cfg.CI, *target, time.Now().UTC())
	if err != nil {
		if *target != "" && strings.Contains(err.Error(), "unknown ci target") {
			return fail(drain.Usagef("%v", err))
		}
		return fail(err)
	}
	if *asJSON {
		if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
			return fail(err)
		}
	} else if len(report.Targets) == 0 {
		fmt.Println("no ci targets configured")
	} else {
		for _, ts := range report.Targets {
			if ts.ProbeError != "" {
				fmt.Fprintf(os.Stderr, "%s (%s %s): probe-error: %s\n", ts.Target, ts.PublishedRef, ts.CommitSHA, ts.ProbeError)
				continue
			}
			if len(ts.Runs) == 0 {
				fmt.Printf("%s (%s %s): %s\n", ts.Target, ts.PublishedRef, ts.CommitSHA, ts.State)
				continue
			}
			for _, r := range ts.Runs {
				outcome := r.Status
				if r.Conclusion != "" {
					outcome = r.Conclusion
				}
				fmt.Printf("%s (%s %s): run=%s workflow=%s status=%s\n", ts.Target, ts.PublishedRef, ts.CommitSHA, r.RunID, r.Workflow, outcome)
			}
		}
	}
	for _, ts := range report.Targets {
		if ts.State == "probe-error" {
			return record.ExitExternal
		}
	}
	return record.ExitOK
}

func liveRunFace(args []string) int {
	fs := newFlagSet("live-run")
	root := fs.String("root", ".", "the repository root")
	path := fs.String("store", "", "the store (default <root>/.tillr/state.db)")
	env := fs.String("environment", "", "run owed live checks only for the named environment")
	checksDir := fs.String("checks", "", "override the gate checks directory")
	laneRoot := fs.String("lane-root", "", "override the lane root directory")
	asJSON := fs.Bool("json", false, "emit the live-run summary as JSON")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if err := requireStore(fs, root); err != nil {
		return fail(err)
	}
	sum, err := liverun.RunOnce(context.Background(), liverun.Config{
		Root:      *root,
		Store:     *path,
		LaneRoot:  *laneRoot,
		ChecksDir: *checksDir,
	}, *env)
	if err != nil {
		return fail(err)
	}
	if *asJSON {
		if err := json.NewEncoder(os.Stdout).Encode(sum); err != nil {
			return fail(err)
		}
		return record.ExitOK
	}
	if sum.Checked == 0 && sum.BusySkipped == 0 {
		fmt.Println("no owed live-run checks to execute")
		return record.ExitOK
	}
	fmt.Printf("live-run: checked=%d passed=%d failed=%d env_errors=%d preexisting=%d busy_skipped=%d\n",
		sum.Checked, sum.Passed, sum.Failed, sum.EnvErrors, sum.Preexisting, sum.BusySkipped)
	return record.ExitOK
}

func sweepRefsFace(args []string) int {
	fs := newFlagSet("sweep-refs")
	root := fs.String("root", "", "the repository whose refs should be cleaned up")
	path := fs.String("store", "", "the store (default <root>/.tillr/state.db)")
	dry := fs.Bool("dry-run", false, "report the plan without deleting refs")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *root == "" {
		return fail(drain.Usagef("sweep-refs needs --root <repository>"))
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(openFailure(err))
	}
	refs, err := drain.SweepRefs(context.Background(), drain.RefSweepRequest{Root: *root, Store: *path, DryRun: *dry})
	if err != nil {
		return fail(err)
	}
	for _, ref := range refs {
		action := "kept"
		if ref.Remove {
			action = "removed"
			if *dry {
				action = "would remove"
			}
		}
		fmt.Printf("%s %s (%s): %s\n", action, ref.Ref, ref.SHA, ref.Reason)
	}
	return record.ExitOK
}

// acceptRewriteFace accepts a trunk rewrite that preserved the content, clearing the
// trunk-rewritten hold. drain.AcceptRewrite holds the condition; anything else is refused.
func acceptRewriteFace(args []string) int {
	fs := newFlagSet("accept-rewrite")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage:")
		fmt.Fprintln(fs.Output(), "  tillr-drain accept-rewrite --root DIR --lost SHA --current SHA --by ACTOR --why REASON --now RFC3339 [--store PATH]")
		fmt.Fprintln(fs.Output(), "\nAccept a trunk history rewrite that kept the content, clearing the trunk-rewritten hold.")
		fmt.Fprintln(fs.Output(), "Use it when the loop holds `trunk-rewritten: <lost> -> <current>` because someone rebased or")
		fmt.Fprintln(fs.Output(), "amended trunk: --lost is the lost tip the hold names, --current the commit that replaces it.")
		fmt.Fprintln(fs.Output(), "A rewrite that changed content is refused. If the rewrite scrubbed or re-rooted commits, use")
		fmt.Fprintln(fs.Output(), "`tillr-drain rewrite-history --root DIR --commit-map PATH` instead. Stop the loop first.")
		fmt.Fprintln(fs.Output(), "\nFlags:")
		fs.PrintDefaults()
		fmt.Fprintln(fs.Output(), "\nExample (the loop held trunk-rewritten after a rebase onto origin/main):")
		fmt.Fprintln(fs.Output(), "  tillr-drain accept-rewrite --root ~/src/tillr --lost 4b1c9d2 --current 8e07a53 --by owner \\")
		fmt.Fprintln(fs.Output(), "    --why \"rebased onto origin/main\" --now 2026-11-20T01:36:20Z")
	}
	root := fs.String("root", "", "the repository whose trunk was rewritten")
	path := fs.String("store", "", "the store holding the trunk history (default <root>/.tillr/state.db)")
	lost := fs.String("lost", "", "the lost tip the hold names (trunk-rewritten: <lost> -> <current>)")
	current := fs.String("current", "", "the commit on the trunk that replaces the lost tip")
	by := fs.String("by", "", "who accepts the rewrite")
	why := fs.String("why", "", "why the rewrite was made")
	now := fs.String("now", "", "the injected clock, RFC 3339")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *root == "" || *lost == "" || *current == "" || *by == "" || *why == "" || *now == "" {
		return fail(drain.Usagef("accept-rewrite needs --root <repository>, --lost <sha>, --current <sha>, --by <who>, --why <reason> and --now <RFC3339>"))
	}
	at, err := time.Parse(time.RFC3339, *now)
	if err != nil {
		return fail(drain.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(openFailure(err))
	}
	a, err := drain.AcceptRewrite(context.Background(), drain.AcceptRewriteRequest{
		Root: *root, Store: *path, Lost: *lost, Current: *current, By: *by, Why: *why, At: at.UTC(),
	})
	if err != nil {
		return fail(err)
	}
	if a.Landing {
		fmt.Printf("accepted the landing rewrite %s -> %s: same stable patch id, current tree %s; lost landing pinned at %s\n", a.Lost, a.Current, a.Tree, a.Pin)
	} else if a.Rebased {
		fmt.Printf("accepted the rewrite %s -> %s: rebase onto a moved base, %d lost commits matched by patch, current tree %s; lost tip pinned at %s\n", a.Lost, a.Current, a.Commits, a.Tree, a.Pin)
	} else {
		fmt.Printf("accepted the rewrite %s -> %s: same tree %s, %d commits replaced one for one; lost tip pinned at %s\n", a.Lost, a.Current, a.Tree, a.Commits, a.Pin)
	}
	if a.GreenTo != "" {
		fmt.Printf("moved %s from %s to the commit that replaced it, %s (same tree)\n", drain.GreenRef, a.GreenFrom, a.GreenTo)
	}
	return record.ExitOK
}

// planFace computes one tick's decisions and writes them to the file the caller named.
// The store is opened read-only and never migrated; only --output is written,
// after every decision is computed.
func planFace(args []string) int {
	fs := newFlagSet("plan")
	path := fs.String("store", "", "the store to read")
	input := fs.String("input", "", "the drain.pass to plan")
	output := fs.String("output", "", "the file the drain.decision records are written to")
	profileOutput := fs.String("profile-output", "", "optional JSON planner attribution profile")
	root := fs.String("root", ".", questionsRootHelp)
	questionsCmd := fs.String("questions-cmd", "", questionsCmdHelp)
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if err := storepath.Require(fs); err != nil {
		return fail(drain.Usagef("%v", err))
	}
	if *path == "" || *input == "" || *output == "" {
		return fail(drain.Usagef("plan needs --store <path>, --input <tick.json> and --output <decisions.json>"))
	}

	tick, err := readPass(*input)
	if err != nil {
		return fail(err)
	}
	repositorySettings, err := settings.Read(*root)
	if err != nil {
		return fail(drain.Usagef("%v", err))
	}
	tick.WorkflowDefaults = repositorySettings.WorkflowDefaults
	if tick.DefaultNodeTimeoutMS == 0 {
		tick.DefaultNodeTimeoutMS = drain.DefaultNodeTimeoutMS
	}
	tick.Comments = repositorySettings.Comments
	tick.ItemWorktrees = true
	tick.DerivedPaths = drain.ReadPassDerivedPathInputs(context.Background(), *root, repositorySettings.Land)
	// The policy is loaded before the store is read, so a tick naming an unreadable
	// policy is refused as malformed input rather than silently holding every item with
	// `no-policy`.
	policy, err := readPolicy(*root, tick.PolicyRef)
	if err != nil {
		return fail(err)
	}
	if policy != nil {
		policy.Root = *root
	}

	ctx := context.Background()
	// The index is read lazily, on the first item that names a design document. An absent
	// tool is not a failure of the face — it is `questions-unknown` for the items whose
	// documents are in the tree, which is the hold rather than the guess.
	var questions drain.QuestionSource
	if cmdFields := commandFields(*questionsCmd); len(cmdFields) > 0 {
		questions = &drain.VantageQuestions{Root: *root, Command: cmdFields, Context: ctx}
	} else {
		questions = docquestions.NewTreeQuestions(*root)
	}
	s, err := store.OpenRead(ctx, *path)
	if err != nil {
		return fail(openFailure(err))
	}
	defer s.Close()
	if err := checkStoreSchemaVersion(s, *path); err != nil {
		return fail(err)
	}

	profile := &drain.PlanProfile{}
	if *profileOutput != "" {
		tick.Profile = profile
	}
	var decisions []record.Envelope
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		decisions, err = drain.Plan(r, tick, policy, questions)
		return err
	}); err != nil {
		return fail(err)
	}
	if err := writeDecisions(*output, decisions); err != nil {
		return fail(err)
	}
	if *profileOutput != "" {
		raw, err := json.MarshalIndent(profile, "", "  ")
		if err != nil {
			return fail(err)
		}
		if err := os.WriteFile(*profileOutput, append(raw, '\n'), 0o644); err != nil {
			return fail(err)
		}
	}
	return record.ExitOK
}

// onceFace makes one tick's decisions real: the same planning plan does, then one write
// transaction that records every decision in `dispatches` and hands the dispatch
// decisions' run requests to the runner the caller named.
//
// The store is opened the way every write face in the suite opens one: created if it is
// not there, and migrated with the DDL this process registered. That is not a convenience —
// drain links item's and run's packages, so a store another utility created gains the
// tables drain reads and writes, and a store drain created gains theirs. Nothing is
// printed: the rows are the answer, and a caller that wants the decisions reads them
// through `plan`.
//
// A tick that dispatches nothing is a successful tick with zero dispatches — exit 0, an
// empty set of requests handed over — because the face made no negative decision.
func onceFace(args []string) int {
	fs := newFlagSet("once")
	path := fs.String("store", "", "the store to record the decisions in")
	input := fs.String("input", "", "the drain.pass to plan and record")
	name := fs.String("runner", "", "where to hand each dispatch's run.request: record-sink")
	sink := fs.String("runner-output", "", "the file a record-sink runner captures the requests to")
	root := fs.String("root", ".", questionsRootHelp)
	questionsCmd := fs.String("questions-cmd", "", questionsCmdHelp)
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if err := storepath.Require(fs); err != nil {
		return fail(drain.Usagef("%v", err))
	}
	if *path == "" || *input == "" || *name == "" {
		return fail(drain.Usagef("once needs --store <path>, --input <tick.json> and --runner <name>"))
	}
	runner, err := newRunner(*name, *sink)
	if err != nil {
		return fail(err)
	}

	tick, err := readPass(*input)
	if err != nil {
		return fail(err)
	}
	repositorySettings, err := settings.Read(*root)
	if err != nil {
		return fail(drain.Usagef("%v", err))
	}
	tick.WorkflowDefaults = repositorySettings.WorkflowDefaults
	if tick.DefaultNodeTimeoutMS == 0 {
		tick.DefaultNodeTimeoutMS = drain.DefaultNodeTimeoutMS
	}
	tick.Comments = repositorySettings.Comments
	tick.ItemWorktrees = true
	tick.DerivedPaths = drain.ReadPassDerivedPathInputs(context.Background(), *root, repositorySettings.Land)
	policy, err := readPolicy(*root, tick.PolicyRef)
	if err != nil {
		return fail(err)
	}
	if policy != nil {
		policy.Root = *root
	}

	ctx := context.Background()
	var questions drain.QuestionSource
	if cmdFields := commandFields(*questionsCmd); len(cmdFields) > 0 {
		questions = &drain.VantageQuestions{Root: *root, Command: cmdFields, Context: ctx}
	} else {
		questions = docquestions.NewTreeQuestions(*root)
	}
	s, err := store.Open(ctx, *path, true)
	if err != nil {
		return fail(openFailure(err))
	}
	defer s.Close()
	if err := drain.Once(ctx, s, tick, policy, questions, runner); err != nil {
		return fail(err)
	}
	return record.ExitOK
}

// retryFace records one operator's authorization to re-dispatch a run the harness refused,
// or to raise an item's conflict again for one more design run, and echoes it as a
// drain.retry (or drain.retry.design) record. It is the one write a retry needs: `plan` reads the
// authorization and decides, and AuthorizeRetry is where the claim's structural and
// judgment checks live, so the face itself adds no rule of its own.
//
// The store is opened write-capable and migrated, the way every write face in the suite
// opens one, but a path that does not exist is refused before the store is opened: a retry
// names an item and a run in a store that already exists, and creating one to hold a claim
// about nothing is the shape this refusal removes.
// retryHelp is the retry face's own help, ahead of its flags.
const retryHelp = `Usage: tillr drain retry [--store <path>] --item <id> --run <id> --by <who> --why <reason> [--now <RFC3339>] [--acknowledge gate-failed|unjudged] [--reset-attempts] [--raise-token-ceiling <tokens>] [--re-gate] [--root <repository>] [--lane-root <path>]

Records one operator's authorization, with who asked and why. Three forms, chosen by the run or --re-gate:

  A build retry names the item's latest finished run. The plan re-dispatches the item,
  superseding that run. A run the gate judged needs --acknowledge gate-failed, and a run
  a wall cut short needs --acknowledge unjudged.

  A design retry names the design run whose objection holds the item's conflict for the
  owner (conflict-owner). It raises the item's conflict again for one more design run,
  and records a drain.retry.design event; it writes no build retry. That design run is
  settled like any other: the conflict returns to the owner only if it objects naming
  the owner. A design run the conflict no longer names is refused, naming the current one.

  With --re-gate, the command gates a gate-refused candidate's same head again without a
  worker run, keeping the earlier failing verdict and refusing when the lane no longer
  holds that head.

An explicit retry always starts a fresh attempt generation. --reset-attempts states that
intent in the command. --raise-token-ceiling persists a higher cumulative-token ceiling
for this item instead of silently reusing the default 15M ceiling.

Every refusal names the exact command it would accept, or says that none exists and who
moves instead.

`

func retryFace(args []string) int {
	fs := newFlagSet("retry")
	path := fs.String("store", "", "the store to record the authorization in (default <root>/.tillr/state.db)")
	itemID := fs.String("item", "", "the item whose run is retried")
	runID := fs.String("run", "", "the run the retry supersedes, or the design run whose objection the owner holds")
	by := fs.String("by", "", "who asked for the retry")
	why := fs.String("why", "", "why the retry is authorized")
	handAction := fs.String("hand-action", "", "the operator hand-action kind, 1 to 7, recorded when --by is operator (default: inferred)")
	acknowledge := fs.String("acknowledge", "", "the outcome the retry acknowledges: gate-failed or unjudged (default: neither)")
	resetAttempts := fs.Bool("reset-attempts", false, "explicitly start a fresh retry-attempt generation (the default for every retry)")
	raiseTokenCeiling := fs.Int64("raise-token-ceiling", 0, "persist a per-item cumulative-token ceiling greater than the default 15000000")
	fromNode := fs.String("from-node", "", "retry starting from a specific workflow stage while preserving verified upstream node outputs and lane HEAD")
	reGate := fs.Bool("re-gate", false, "gate the refused candidate's same head again without a worker run")
	root := fs.String("root", ".", "the repository holding the store and lane")
	laneRoot := fs.String("lane-root", "", "the lanes directory (used with --re-gate; default <root>/.tillr/items, or <root>/.tillr/lanes if it exists)")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: current time)")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), retryHelp)
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *itemID == "" || *runID == "" || *by == "" || *why == "" {
		return fail(drain.Usagef("retry needs --store <path> (or --root <repository>), --item <id>, --run <id>, --by <who> and --why <reason>"))
	}
	if err := requireStore(fs, root); err != nil {
		return fail(err)
	}
	if *raiseTokenCeiling < 0 {
		return fail(drain.Usagef("--raise-token-ceiling must be greater than zero"))
	}
	if *reGate && (*resetAttempts || *raiseTokenCeiling > 0 || *fromNode != "") {
		return fail(drain.Usagef("--re-gate cannot be combined with --reset-attempts, --raise-token-ceiling, or --from-node"))
	}
	kind, err := handaction.Parse(*handAction)
	if err != nil {
		return fail(drain.Usagef("--hand-action: %v", err))
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return fail(drain.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(drain.Incompatiblef("the store %s: %v", *path, err))
	}
	ctx := context.Background()
	s, err := store.Open(ctx, *path, true)
	if err != nil {
		return fail(openFailure(err))
	}
	defer s.Close()
	if !*reGate {
		var releaseTarget string
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			faults, err := drain.ReadItemFaults(r)
			if err != nil {
				return err
			}
			if f, ok := faults[*itemID]; ok && f.Reason == drain.ReasonRunReleaseFailed {
				releaseTarget = f.RunID
				if releaseTarget == "" {
					releaseTarget = *runID
				}
			}
			return nil
		}); err != nil {
			return fail(err)
		}
		if releaseTarget != "" {
			resolvedLaneRoot, _ := resolveLaneRoot(*root, *laneRoot)
			if err := drain.ReleaseRunForRetry(ctx, *path, *root, resolvedLaneRoot, *itemID, releaseTarget, at.UTC()); err != nil {
				return fail(err)
			}
		}
	}
	if *reGate {
		if *acknowledge != "" && *acknowledge != drain.RetryAckGateFailed {
			return fail(drain.Usagef("--re-gate does not accept --acknowledge %q", *acknowledge))
		}
		resolvedLaneRoot, _ := resolveLaneRoot(*root, *laneRoot)
		var regate drain.Regate
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			regate, err = drain.AuthorizeRegate(ctx, tx, drain.RegateRequest{
				StorePath: *path, Root: *root, LaneRoot: resolvedLaneRoot,
				ItemID: *itemID, RunID: *runID, By: *by, Why: *why, At: at.UTC(),
				HandAction: int(kind),
			})
			return err
		}); err != nil {
			return fail(err)
		}
		env, err := drain.RegateEnvelope(regate)
		if err != nil {
			return fail(err)
		}
		raw, err := record.Encode(env)
		if err != nil {
			return fail(drain.Internalf("encoding the re-gate record: %v", err))
		}
		fmt.Println(string(raw))
		return record.ExitOK
	}
	var retry drain.Retry
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		retry, err = drain.AuthorizeRetry(ctx, tx, drain.RetryRequest{
			StorePath: *path, Root: *root, ItemID: *itemID, RunID: *runID, By: *by, Why: *why, At: at.UTC(),
			Acknowledge: *acknowledge, FromNode: *fromNode, HandAction: int(kind),
			ResetAttempts: *resetAttempts, RaiseTokenCeiling: *raiseTokenCeiling,
		})
		return err
	}); err != nil {
		return fail(err)
	}
	env, err := drain.RetryEnvelope(retry)
	if err != nil {
		return fail(err)
	}
	raw, err := record.Encode(env)
	if err != nil {
		return fail(drain.Internalf("encoding the retry record: %v", err))
	}
	fmt.Println(string(raw))
	return record.ExitOK
}

func reSettleFace(args []string) int {
	fs := newFlagSet("re-settle")
	path := fs.String("store", "", "the store to record the re-settlement in (default <root>/.tillr/state.db)")
	root := fs.String("root", ".", "the repository holding the store and run outputs")
	runID := fs.String("run", "", "the passed workflow node run id whose declared outputs should be indexed")
	by := fs.String("by", "", "who authorized the re-settlement (required)")
	why := fs.String("why", "", "why the re-settlement is needed (required)")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: current time)")
	jsonOut := fs.Bool("json", false, "emit JSON result")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *runID == "" || strings.TrimSpace(*by) == "" || strings.TrimSpace(*why) == "" {
		return fail(drain.Usagef("re-settle needs --run <id>, --by <who>, and --why <reason>"))
	}
	if err := requireStore(fs, root); err != nil {
		return fail(err)
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return fail(drain.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	res, err := drain.ReSettleNode(context.Background(), drain.ReSettleRequest{
		StorePath: *path, Root: *root, RunID: *runID, By: *by, Why: *why, At: at,
	})
	if err != nil {
		return fail(err)
	}
	if *jsonOut {
		raw, err := json.Marshal(res)
		if err != nil {
			return fail(drain.Internalf("encoding re-settle result: %v", err))
		}
		fmt.Println(string(raw))
		return record.ExitOK
	}
	fmt.Printf("re-settled %s (%s.%s attempt=%d artifacts=%d cleared_fault=%t already_synced=%t)\n",
		res.RunID, res.ItemID, res.NodeID, res.Attempt, len(res.Artifacts), res.ClearedFault, res.AlreadySynced)
	return record.ExitOK
}

// resolveResumeRunBin applies the same sibling and partial-bundle rules as loop startup
// before a resume continues with the run face.
func resolveResumeRunBin(runBin string) (string, error) {
	self, _ := selfExecutable()
	found, err := siblings.Resolve(runBin, self, "tillr-run", lookPath)
	var partial *siblings.Error
	if errors.As(err, &partial) {
		return "", drain.Externalf("--run-bin: %s", partial.Msg)
	}
	if err != nil {
		return runBin, nil
	}
	return found, nil
}

// resumeFace continues one run that died without a verdict, from its own harness session.
//
// It is a face of its own rather than a plan decision because a resume is not a dispatch: the
// run id, the lane, the brief and the fence are the ones the run already had, and taking them
// through the planner would have to re-derive the lane and would spend an attempt. The face
// re-takes the boundary bracket and re-derives the fence before it continues (drain.Resume),
// and it answers the resumed record, so a caller reads what the continuation did.
//
// It exits with the run's own code, like `run exec`: a resumed segment that failed is a run
// that failed, and the record printed beside the code says which.
func resumeFace(args []string) int {
	fs := newFlagSet("resume")
	root := fs.String("root", "", "the repository the run's boundary bracket covers")
	path := fs.String("store", "", "the store holding the run, its item and the bracket's event")
	laneRoot := fs.String("lane-root", "", "the directory the lanes live under (default <root>/.tillr/items, or <root>/.tillr/lanes if it exists)")
	runID := fs.String("run", "", "the run whose session is continued: its id, lane, brief and fence are reused")
	requestPath := fs.String("request", "", "the run.request to re-execute (default <lane-root>/.requests/<run-id>.request.json, where the dispatch wrote it)")
	runBin := fs.String("run-bin", "tillr-run", "the tillr-run binary the resume executes")
	backendsDir := fs.String("backends-dir", "", "the directory the backend's extract-report lives in (default: the run face's own)")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: the wall clock, once)")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *root == "" || *runID == "" {
		return fail(drain.Usagef("resume needs --root <repository> and --run <id>: the run is the thing continued, and the root is the boundary it is held to"))
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	*laneRoot, _ = resolveLaneRoot(*root, *laneRoot)
	at := time.Now
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return fail(drain.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = func() time.Time { return parsed }
	}
	// A resume judges nothing, so the step set is the run face alone: an item-state or gate
	// binary here would be a step this face never calls.
	if *runBin == "tillr-run" {
		resolved, err := resolveResumeRunBin(*runBin)
		if err != nil {
			return fail(err)
		}
		*runBin = resolved
	}
	propagateRunBinEnv(*runBin)
	steps := &drain.ProcessSteps{
		RunBin: *runBin, Store: *path, LaneRoot: *laneRoot, Root: *root,
		BackendsDir: *backendsDir, Now: at,
	}
	spec := drain.ResumeSpec{RunID: *runID}
	if *requestPath != "" {
		request, err := readRequestRecord(*requestPath)
		if err != nil {
			return fail(err)
		}
		spec.Request = request
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result, err := drain.Resume(ctx, drain.ResumeConfig{
		Root: *root, Store: *path, LaneRoot: *laneRoot,
		Steps: steps, Now: at,
	}, spec)
	if err != nil {
		return fail(err)
	}
	// The sibling lanes are the ones this store knows, not a count: a resume names them to
	// the bracket so another run's write into one is a violation.
	for _, violation := range result.Violations {
		fmt.Fprintf(os.Stderr, "resume: %s\n", violation.String())
	}
	body, err := json.Marshal(result.Run)
	if err != nil {
		return fail(drain.Internalf("encoding the resumed record: %v", err))
	}
	env := record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          "run.record",
		ID:            "run-record-" + result.Run.RunID,
		Producer:      record.Producer{System: record.System, Utility: run.Utility, Version: run.Version},
		Subject:       &record.Subject{Kind: "run", ID: result.Run.RunID},
		CreatedAt:     at().UTC(),
		Payload:       body,
	}
	raw, err := record.Encode(env)
	if err != nil {
		return fail(drain.Internalf("encoding the resume record: %v", err))
	}
	fmt.Println(string(raw))
	if len(result.Violations) > 0 {
		// A change outside the bracket is a completed negative decision, the same class the
		// loop's own boundary stop answers with.
		return record.ExitNegative
	}
	if result.Run.State == "exited" && result.Run.ExitCode != nil && *result.Run.ExitCode != 0 {
		return *result.Run.ExitCode
	}
	return record.ExitOK
}

// readRequestRecord reads the run.request a resume re-executes from a file: the record the
// dispatch wrote, decoded the way `run exec` decodes it.
func readRequestRecord(path string) (*run.Request, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, drain.Usagef("reading the request %s: %v", path, err)
	}
	env, err := record.Decode(raw)
	if err != nil {
		return nil, drain.Usagef("reading %s: %v", path, err)
	}
	if env.Kind != run.RequestKind {
		return nil, drain.Usagef("%s holds a %q record, want %s", path, env.Kind, run.RequestKind)
	}
	var req run.Request
	if err := json.Unmarshal(env.Payload, &req); err != nil {
		return nil, drain.Usagef("reading the %s payload in %s: %v", run.RequestKind, path, err)
	}
	return &req, nil
}

// newRunner answers the runner the caller named. This lane has one: a record sink that
// captures the requests to a file instead of launching anything. A subprocess runner is a
// separate decision about how tillr-run is invoked, so the refusal says so rather than
// guessing.
func newRunner(name, output string) (drain.Runner, error) {
	switch name {
	case recordSinkName:
		if output == "" {
			return nil, drain.Usagef("the %s runner needs --runner-output <file>: it captures the requests to a file", recordSinkName)
		}
		return &recordSink{path: output}, nil
	default:
		return nil, drain.Usagef("unknown runner %q: this face has one runner, %s, and a runner that launches a process is a later lane",
			name, recordSinkName)
	}
}

// recordSink is the fixture runner design §5.5 names: it writes the tick's run.request
// records to one file, as a JSON array in decision order, and launches nothing.
//
// Each element is the whole record, not its payload, because step 3 of §5.9 carries a
// record: `run exec` reads a run.request record, so what the sink captures is exactly what
// it is handed to.
type recordSink struct {
	path string
}

// HandOver writes the requests the tick dispatched, and nothing else. A tick that
// dispatched nothing writes an empty array, which is the answer "no requests", not a
// missing file.
func (s *recordSink) HandOver(requests []record.Envelope) error {
	raw, err := json.MarshalIndent(requests, "", "  ")
	if err != nil {
		return drain.Internalf("encoding the run requests for %s: %v", s.path, err)
	}
	if err := os.WriteFile(s.path, append(raw, '\n'), 0o644); err != nil {
		return drain.Externalf("the record sink could not write %s: %v", s.path, err)
	}
	return nil
}

// readPass reads the drain.pass record the caller named. A record of another kind is
// malformed input for this face, not a decision.
func readPass(path string) (drain.Pass, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return drain.Pass{}, drain.Usagef("reading %s: %v", path, err)
	}
	env, err := record.Decode(raw)
	if err != nil {
		return drain.Pass{}, drain.Usagef("%v", err)
	}
	if env.Kind != drain.PassKind {
		return drain.Pass{}, drain.Usagef("plan consumes %s, not %q", drain.PassKind, env.Kind)
	}
	var tick drain.Pass
	if err := json.Unmarshal(env.Payload, &tick); err != nil {
		return drain.Pass{}, drain.Usagef("reading the %s payload: %v", drain.PassKind, err)
	}
	if tick.Now == "" {
		tick.Now = env.CreatedAt.Format(time.RFC3339)
	}
	return tick, nil
}

// readPolicy reads the policy document the tick names, and answers nil for a tick that
// names none: a tick without a policy is not an error, it is a tick that can dispatch
// nothing, and every otherwise-dispatchable item holds with reason `no-policy`.
func readPolicy(root, ref string) (*drain.Policy, error) {
	return drain.LoadPolicyAt(root, ref)
}

// The two flags the question hold is configured by. They are shared because the root and
// the index command mean the same thing on every face that plans: a document reference
// resolves against the root, and the program that answers the index is one tool.
const (
	questionsRootHelp = "the repository the items' design_doc references resolve against"
	questionsCmdHelp  = "the program that answers Vantage's index, as one command line (default: " +
		"uvx vantage-check index --format json). An explicit override replaces the default. " +
		"A program that is not there holds the affected items with " +
		drain.ReasonQuestionsUnknown + " rather than dispatching them"
)

// commandFields turns one command line into the argv the reader runs. A blank value is no
// program named at all, which the reader answers by running its default.
func commandFields(line string) []string { return strings.Fields(line) }

// writeDecisions writes the tick's decisions as one JSON array of records, indented so
// two ticks diff cleanly. The file is created only here, after every decision is
// computed.
func writeDecisions(path string, decisions []record.Envelope) error {
	raw, err := json.MarshalIndent(decisions, "", "  ")
	if err != nil {
		return drain.Internalf("encoding the decisions: %v", err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		return drain.Internalf("writing %s: %v", path, err)
	}
	return nil
}

// openFailure classifies a store that would not open. A store that is not there is the
// caller's path, not a defect in this binary.
func openFailure(err error) error {
	return drain.Incompatiblef("%v", err)
}

// fail prints one diagnostic on stderr and answers the code the error was made with. A
// face that answered `--help` already wrote its flags to stdout, so it answers 0 and
// prints nothing.
func fail(err error) int {
	if errors.Is(err, errHelp) {
		return record.ExitOK
	}
	fmt.Fprintln(os.Stderr, err)
	return drain.ExitCode(err)
}

// failLoopStartup answers a loop that cannot start: it writes the terminal record under the
// root the caller named, then fails the way every face does. The record is the point — a
// loop that printed four lines to stderr and exited left nothing under <root>/.tillr/loop, so
// "why did the night never start" was answerable only from the terminal of whoever launched
// it, and only until they closed it.
func failLoopStartup(root string, at time.Time, err error) int {
	if root != "" {
		drain.RecordStartupFault(root, at, err, os.Stderr)
	}
	return fail(err)
}

// helpText is the `--help` page; its one verb is the full face list.
const helpText = `Usage:
  tillr-drain <face> [flags]

Daily commands (in task order):
  plan       Compute one dispatch pass and write drain.decision records (read-only)
  once       Plan one pass, record dispatches, and hand requests to a runner
  loop       Run the unattended drain loop on Linux to stage, run, gate, and land items
  why        Explain every item's queue position, hold, and mover
  retry      Authorize re-dispatch of a held or refused run
  boundary   Snapshot and check the write boundary around a run

Examples:
  tillr-drain why --store .tillr/state.db
  tillr-drain plan --store .tillr/state.db --input tick.json --output decisions.json
  tillr-drain loop --help

All faces: %s

Run ` + "`tillr-drain <face> --help`" + ` for any face's flags (every face answers it).
See tools/tillr-drain/README.md for standalone invocation notes.
`

// faceList is this binary's faces, in the order the usage lines print them. One home,
// so the refusal, the unknown-face line and `--help` cannot disagree.
const faceList = "probe-backend, workflow, context, why, workers, policy, profile, pprof, report-perf, method, plan, once, split, split-call, retry, re-settle, answer-condition, probe-conditions, clear-fault, accept-rewrite, rewrite-history, acknowledge-patch-move, push, ci-status, live-run, sweep-refs, gc, dispose-ended, acquit, examine, set-aside, restage-lane, boundary, resume, scale, alloc, config, dispatch-scope, cutoff, stop, build-facts, roll-failed, scenario-admitted, restart, mechanic-logs, mechanic-suite, keep, loop-adapter or loop"

func scaleFace(args []string) int {
	fs := newFlagSet("scale")
	root := fs.String("root", "", "the repository whose machine-local lane targets should change (default store: <root>/.tillr/state.db)")
	path := fs.String("store", "", "the loop's store for machine-local targets (default: <root>/.tillr/state.db)")
	maxAgents := fs.Int("max-agents", -1, "machine-local running-agent limit; saved in the selected store's drain_runtime_config (0 stops new ordinary starts)")
	lanes := fs.Int("lanes", -1, "alias for --max-agents; machine-local and saved in drain_runtime_config")
	minLanes := fs.Int("min-lanes", -1, "machine-local AIMD floor for ordinary lanes (default floor 1; 0 allows backoff to zero; -1 leaves it unchanged; capped by --max-agents)")
	express := fs.Int("express", -1, "machine-local express-agent limit; saved in drain_runtime_config (0 stops new express starts)")
	pause := fs.Bool("pause", false, "pause the newest running workers above a lowered limit and hold them until there is room")
	wait := fs.Bool("wait", false, "block until a running loop acknowledges the target on its next pass (not supported with --min-lanes)")
	waitTimeout := fs.Duration("wait-timeout", time.Minute, "how long --wait blocks before giving up (the saved target is kept)")
	asJSON := fs.Bool("json", false, "emit the result as JSON")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if err := requireStore(fs, root); err != nil {
		return fail(err)
	}
	setFlags := map[string]bool{}
	fs.Visit(func(set *flag.Flag) { setFlags[set.Name] = true })
	target, hasOrdinary, err := resolveAgentLimit(setFlags, *maxAgents, *lanes, -1)
	if err != nil {
		return fail(err)
	}
	if *wait && setFlags["min-lanes"] {
		return fail(drain.Usagef("scale --wait is not supported with --min-lanes"))
	}
	if *minLanes < -1 {
		return fail(drain.Usagef("scale --min-lanes must be zero or more, or -1 to leave it unchanged"))
	}
	if !hasOrdinary && !setFlags["express"] && *minLanes == -1 {
		return fail(drain.Usagef("scale needs --max-agents N (or --lanes N), --express M, or --min-lanes N"))
	}
	if (hasOrdinary && target < 0) || (setFlags["express"] && *express < 0) {
		return fail(drain.Usagef("scale counts must be zero or more"))
	}
	req := drain.ScaleRequest{Pause: *pause}
	if hasOrdinary {
		req.Ordinary = &target
	}
	if setFlags["express"] {
		req.Express = express
	}
	if *minLanes >= 0 {
		req.MinLanes = minLanes
	}
	ctx := context.Background()
	res, err := drain.ScaleTargets(ctx, *path, req)
	if err != nil {
		return fail(err)
	}
	out := struct {
		drain.ScaleResult
		Store        string `json:"store"`
		Waited       bool   `json:"waited"`
		Acknowledged bool   `json:"acknowledged"`
		TimedOut     bool   `json:"timed_out"`
	}{ScaleResult: res, Store: *path}
	if *wait {
		out.Waited = res.LoopPresent
		ok, err := drain.WaitScale(ctx, *path, res, *waitTimeout, 250*time.Millisecond)
		if err != nil {
			return fail(err)
		}
		out.Acknowledged = ok && res.LoopPresent
		out.TimedOut = !ok
	}
	if *asJSON {
		if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
			return fail(err)
		}
	} else {
		if req.Ordinary != nil {
			fmt.Printf("loop: saved machine-local ordinary lane target %d in %s (drain_runtime_config); takes effect on the next pass or start\n", *req.Ordinary, *path)
			if *root != "" {
				if cfg, err := settings.Read(*root); err == nil && cfg.Comments != nil && cfg.Comments.MaxRunning > int64(*req.Ordinary) {
					fmt.Printf("loop: comments.max_running %d exceeds ordinary lane target %d; comment desks are clamped to %d and share the ordinary lanes\n", cfg.Comments.MaxRunning, *req.Ordinary, *req.Ordinary)
				}
			}
		}
		if req.MinLanes != nil {
			fmt.Printf("loop: saved machine-local ordinary AIMD floor %d in %s (drain_runtime_config); takes effect on the next pass or start\n", *req.MinLanes, *path)
		}
		if req.Express != nil {
			fmt.Printf("loop: saved machine-local express lane target %d in %s (drain_runtime_config); takes effect on the next pass or start\n", *req.Express, *path)
		}
		if res.PauseQueued {
			fmt.Println("loop: workers above a lowered target will be paused on the next pass and held until there is room")
		} else if *pause && !res.LoopPresent {
			fmt.Println("loop: no loop is running, so --pause has no workers to pause")
		}
		switch {
		case out.Acknowledged:
			fmt.Println("loop: acknowledged by the running loop")
		case out.TimedOut:
			fmt.Printf("loop: no acknowledgement within %s; the saved target is kept and applies on the next pass\n", *waitTimeout)
		case *wait:
			fmt.Println("loop: no loop is running; the target applies at the next start")
		}
	}
	if out.TimedOut {
		return record.ExitNegative
	}
	return record.ExitOK
}

func cutoffFace(args []string) int {
	fs := newFlagSet("cutoff")
	root := fs.String("root", "", "the repository whose milestone cutoff should be read or changed")
	path := fs.String("store", "", "the loop's store (default: <root>/.tillr/state.db)")
	stopAfter := fs.String("stop-after", "", "hold work after this item, rank, or synced milestone")
	clear := fs.Bool("clear", false, "clear the active milestone cutoff")
	clearAlias := fs.Bool("clear-cutoff", false, "alias for --clear")
	status := fs.Bool("status", false, "print the current milestone cutoff")
	asJSON := fs.Bool("json", false, "emit state as JSON")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	clearing := *clear || *clearAlias
	if *stopAfter != "" && clearing {
		return fail(drain.Usagef("cutoff: --stop-after and --clear are mutually exclusive"))
	}
	if *clear && *clearAlias {
		return fail(drain.Usagef("cutoff: pass --clear or its --clear-cutoff alias, not both"))
	}
	if *status && (*stopAfter != "" || clearing) {
		return fail(drain.Usagef("cutoff: --status cannot be combined with --stop-after or --clear"))
	}
	if err := requireStore(fs, root); err != nil {
		return fail(err)
	}
	ctx := context.Background()
	if *stopAfter != "" {
		if _, _, err := drain.SetCutoff(ctx, *path, *stopAfter); err != nil {
			return fail(err)
		}
	}
	if clearing {
		if _, err := drain.ClearCutoff(ctx, *path); err != nil {
			return fail(err)
		}
	}
	st, err := drain.ReadCutoff(ctx, *path)
	if err != nil {
		return fail(err)
	}
	if *asJSON {
		raw, err := json.Marshal(st)
		if err != nil {
			return fail(err)
		}
		fmt.Println(string(raw))
		return record.ExitOK
	}
	if st.Cutoff == nil {
		fmt.Println("loop: milestone cutoff inactive")
		return record.ExitOK
	}
	line := fmt.Sprintf("loop: milestone cutoff %s (kind=%s rank=%s", st.Cutoff.Target, st.Cutoff.Kind, st.Cutoff.Rank)
	if st.Cutoff.ItemID != "" {
		line += " item=" + st.Cutoff.ItemID
	}
	if st.Cutoff.Milestone != "" {
		line += fmt.Sprintf(" milestone=%q", st.Cutoff.Milestone)
	}
	line += ")"
	if st.Cutoff.UpdatedAt != "" {
		line += fmt.Sprintf(" (updated_at=%s updated_by=%s)", st.Cutoff.UpdatedAt, st.Cutoff.UpdatedBy)
	}
	if breakdown, err := cutoffAdmissionBreakdown(ctx, *path, st.Cutoff.Rank); err != nil {
		return fail(err)
	} else {
		line += " " + breakdown
	}
	fmt.Println(line)
	return record.ExitOK
}

type cutoffAdmissionCounts struct {
	active, inQueue, blocked int
	roadmap, requests        int
	behind                   int
}

func (c cutoffAdmissionCounts) String() string {
	return fmt.Sprintf("admitted: %d active (%d in-queue, %d blocked; %d roadmap, %d requests) | behind cutoff: %d",
		c.active, c.inQueue, c.blocked, c.roadmap, c.requests, c.behind)
}

func cutoffAdmissionBreakdown(ctx context.Context, storePath, rank string) (string, error) {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", err
	}
	defer s.Close()
	var counts cutoffAdmissionCounts
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		finished := map[string]bool{}
		for _, state := range declared.Parsed.AllFinished() {
			finished[state] = true
		}
		var hasMilestone bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('items') WHERE name='roadmap_milestone')`).Scan(&hasMilestone); err != nil {
			return err
		}
		milestone := "''"
		if hasMilestone {
			milestone = `COALESCE(roadmap_milestone, '')`
		}
		rows, err := r.Query(`SELECT COALESCE(rank, ''), state, ` + milestone + ` FROM items`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var itemRank, state, roadmapMilestone string
			if err := rows.Scan(&itemRank, &state, &roadmapMilestone); err != nil {
				return err
			}
			if state == "" || finished[state] {
				continue
			}
			if itemRank != "" && itemRank > rank {
				counts.behind++
				continue
			}
			counts.active++
			if state == "blocked" {
				counts.blocked++
			} else {
				counts.inQueue++
			}
			if roadmapMilestone != "" {
				counts.roadmap++
			} else {
				counts.requests++
			}
		}
		return rows.Err()
	})
	if err != nil {
		return "", err
	}
	return counts.String(), nil
}

// resolveAgentLimit reconciles --max-agents and its alias --lanes. Both set the
// same running-agent limit (D-VO9); passing both with different values is a usage error.
func resolveAgentLimit(set map[string]bool, maxAgents, lanes, defaultVal int) (int, bool, error) {
	hasMax := set["max-agents"]
	hasLanes := set["lanes"]
	if hasMax && hasLanes {
		if maxAgents != lanes {
			return 0, false, drain.Usagef("--max-agents (%d) and --lanes (%d) disagree; pass one", maxAgents, lanes)
		}
		return maxAgents, true, nil
	}
	if hasMax {
		return maxAgents, true, nil
	}
	if hasLanes {
		return lanes, true, nil
	}
	return defaultVal, false, nil
}

func stopFace(args []string) int {
	fs := newFlagSet("stop")
	root := fs.String("root", "", "the repository whose loop should stop")
	path := fs.String("store", "", "the loop's store (default: <root>/.tillr/state.db)")
	endRuns := fs.Bool("end-runs", false, "also end every in-flight run without spending an item attempt")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *root == "" {
		return fail(drain.Usagef("stop needs --root <repository>"))
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(openFailure(err))
	}
	report, err := drain.Stop(context.Background(), drain.StopConfig{Store: *path, EndRuns: *endRuns})
	for _, line := range report.Skipped {
		fmt.Fprintf(os.Stderr, "loop: stop left alone: %s\n", line)
	}
	if err != nil {
		return fail(err)
	}
	if *endRuns {
		fmt.Println("loop: stopped; in-flight runs were ended without an attempt outcome")
	} else {
		fmt.Println("loop: stopped; in-flight runs were left alone")
	}
	return record.ExitOK
}

// errHelp is what parseFlags answers for a `--help`. A face's flags are the layer-1
// surface (docs/reference/tillr-distribution.md, "Documentation split"), so a help request is an answer
// and not a usage error: fail turns it into exit 0 and prints nothing.
var errHelp = errors.New("help requested")

func newFlagSet(face string) *flag.FlagSet {
	fs := flag.NewFlagSet("tillr-drain "+face, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// parseFlags turns a flag error into the usage exit, with the diagnostic on stderr.
func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printHelp(fs)
			return errHelp
		}
		return drain.Usagef("%v", err)
	}
	if err := storepath.Default(fs); err != nil {
		return drain.Usagef("%v", err)
	}
	if fs.NArg() > 0 {
		return drain.Usagef("unexpected argument %q", fs.Arg(0))
	}
	return nil
}

// printHelp writes one face's flags to stdout, under the face's own name: a reader
// learns a flag from the binary and never from a document.
func printHelp(fs *flag.FlagSet) {
	fs.SetOutput(os.Stdout)
	fs.Usage()
}

// loopFace is `drain loop`: the unattended supervisor. It runs ticks while work is
// dispatchable and waits otherwise by default, until an operator stops it or a fault it
// cannot route around. It answers that condition's exit status with a reason on stdout.
// There is no tick, spend or
// token budget: the pile is the only throttle (docs/design/momentum-principle.md).
//
// The four programs it drives are the caller's, because three of them judge work this
// utility does not: `tillr run exec` executes a run, and the gate, land and verdict
// programs turn a candidate into landed work. The loop owns the order, the boundary between
// the steps and the stopping conditions — never a step's judgment.
func loopFace(args []string) int {
	fs := newFlagSet("loop")
	checkJSON := fs.Bool("json", false, "with --check, print one JSON record {\"schema_migration_required\": bool} instead of the schema-migration line")
	check := fs.Bool("check", false, "validate flags, settings, policies, step programs and any required store migration without committing it or starting a pass")
	migrateOwner := fs.Bool("migrate-owner-questions", false, "convert existing owner decision reports into gated document questions, print each conversion or skipped report, then exit")
	exitWhenDrained := fs.Bool("exit-when-drained", false, "exit with queue-drained when nothing is dispatchable and no run is in flight; the loop is a daemon by default")
	exitOnStalled := fs.Bool("exit-on-stalled", false, "exit with queue-stalled (exit 1) when nothing is dispatchable, no run is in flight, and admitted work remains held/stalled; the loop is a daemon by default")
	root := fs.String("root", "", "the repository the loop stages lanes from and lands onto (loop requires Linux)")
	path := fs.String("store", "", "the store to reap and plan from (default <root>/.tillr/state.db)")
	maxAgents := fs.Int("max-agents", 2, "machine-local running-agent limit on a fresh start (replaces any saved target; use `tillr-drain scale` to persist it in <root>/.tillr/state.db; express work runs outside the limit)")
	laneCount := fs.Int("lanes", 2, "alias for --max-agents; lane counts are machine-local, not repository .tillr.toml settings (persist with `tillr-drain scale`)")
	minLanes := fs.Int("min-lanes", -1, "machine-local AIMD and host-pressure floor for ordinary lanes (-1 uses saved drain_runtime_config or built-in default 1; 0 allows backoff to zero)")
	worktreeCount := fs.Int("worktree-count", 0, "worktree count bound (deprecated and ignored: worktrees are bounded by the disk budget only)")
	worktreeDiskBudget := fs.Int64("worktree-disk-budget", 0, "worktree and scratch disk budget in bytes (0 uses .tillr.toml or 4 GiB * running-agent limit)")
	maxConcurrentTriage := fs.Int("max-concurrent-triage", 2, "maximum concurrent alert triage runs dispatched outside build lanes (max_concurrent_triage)")
	maxConcurrentGates := fs.Int("max-concurrent-gates", drain.DefaultMaxConcurrentGates, "maximum concurrent ordinary heavy candidate gates (fast/docs-only gates use a dedicated fast pool; express and trunk-repair gates also have dedicated reserved slots)")
	laneRoot := fs.String("lane-root", "", "where the lanes' worktrees live (default <root>/.tillr/items, or <root>/.tillr/lanes if it exists)")
	backoffBase := fs.Duration("backoff-base", drain.DefaultBackoffBase, "the wait before the next attempt after the first consecutive infrastructure failure; each further one doubles it, up to 5m. It is a wait and not a stop: the loop reports the failure and keeps trying, because the pile still holds work")
	fallbackPoll := fs.Duration("fallback-poll", drain.DefaultFallbackPollInterval, "fallback store reconciliation poll interval when no relayed notification arrives (D-SN6)")
	hostCPUPSIThreshold := fs.Float64("host-cpu-psi-threshold", drain.DefaultHostCPUPSIThreshold, "pause/back off new lane launches when /proc/pressure/cpu some avg10 exceeds this percentage (0 disables)")
	hostLoadThrottle := fs.Bool("host-load-throttle", true, "pause/back off new lane launches when 1-minute host loadavg exceeds host CPU count")
	defaultNodeTimeout := fs.Duration("default-node-timeout", time.Duration(drain.DefaultNodeTimeoutMS)*time.Millisecond, "default wall timeout for build, design, and evaluation (verify, review, docs, plan) workflow nodes without an explicit timeout_ms (must be positive; 0 is refused because every run holds a finite lease)")
	classifyUnanchored := fs.Bool("classify-unanchored", true, "classify write_paths for an unanchored repository request before a lane is allocated, even when no fork catalog file is present")
	noNotify := fs.Bool("no-notify", false, "disable local notification relay subscription and rely on fallback polling only (D-SN7)")
	policyPath := fs.String("policy", "", "the backend policy (default <root>/config/tillr/backend-policy.json)")
	profileName := fs.String("profile", "", "the named seat profile from the user's tillr configuration directory (backend-policy.<name>.json); --policy wins when both are given")
	profileList := fs.String("profiles", "", "comma-separated ordered list of named seat profiles from the user's tillr configuration directory (highest preference first); mutually exclusive with --profile; --policy wins when both are given")
	runBin := fs.String("run-bin", "tillr-run", "the tillr-run binary the run step executes")
	itemBin := fs.String("item-bin", "tillr-item", "the tillr-item binary the item-state step executes: a landed candidate's item is 'landed', and a run that reports 'blocked' leaves its item 'blocked'")
	briefTemplate := fs.String("brief-template", "", "the brief template staging renders each run's brief from (default: [brief] template in .tillr.toml, or the installed tillr-run template)")
	charterFlag := fs.String("charter", "", "charter name or bundle directory/definition path (overrides .tillr.toml [charter])")
	workflowsDirFlag := fs.String("workflows-dir", "", "directory containing workflow *.json files (overrides charter and default workflows)")
	gate := fs.String("gate", "", "the gate program: exit 0 pass, 1 fail, anything else could not judge")
	land := fs.String("land", "", "the land program: exit 0 landed, 1 not landed")
	verdict := fs.String("verdict", "", "the verdict program: records the item's verdict, named by --verdict")
	replay := fs.String("replay", drain.DefaultReplayProgram, "the program that re-runs a red gate's failing checks on the base, so a trunk-red failure acquits the item instead of convicting it; {only} is the comma-separated failing check ids. Empty disables the acquittal")
	heavyGate := fs.String("heavy-gate", "tillr-gate", "the declaration judge for after-merge heavy runs")
	rolling := fs.String("rolling", drain.DefaultRollingProgram, "the program that runs the rolling tier over the trunk range; {since} is '--since <watermark>' or '--all'. Empty disables the rolling tier")
	fixerGate := fs.String("fixer-gate", drain.DefaultFixerGateProgram, "the named-check judge a trunk fixer runs after --gate; receives the candidate flags and --only <proof selector>")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: the wall clock, once per tick)")
	questionsCmd := fs.String("questions-cmd", "", questionsCmdHelp)
	questionsIndex := fs.String("questions-index", "", "saved Vantage index JSON for the advisory start view (default <store>.questions-index.json on landing loops)")
	toolName := fs.String("tool", "", "the [tools.<name>] profile from .tillr.toml whose roadmaps, design_dirs and owns the drain uses; an unknown name refuses startup")
	scopeLockDirFlag := fs.String("scope-lock-dir", "", "the directory of cooperative [scope] owns leases (default <git-common-dir>/tillr-scope-locks)")
	dispatchScopeFlag := fs.String("dispatch-scope", "", "initial dispatch scope to persist before the first pass: all, requests, interrupt, none, only:<id,...>, or sources:<door,...> (empty keeps the store's existing scope; fresh stores default to all)")
	if err := parseFlags(fs, args); err != nil {
		if err.Error() == "flag provided but not defined: -stay" {
			return fail(drain.Usagef("--stay was removed: the loop is a daemon by default; use --exit-when-drained to exit instead of waiting"))
		}
		return fail(err)
	}
	if *root == "" {
		// Nowhere to write the record: the root is what names it.
		return fail(drain.Usagef("loop needs --root <repository>"))
	}
	// Even --check constructs a loop and needs its process identity. Refuse
	// before checkout authorization or startup fault recording can write state.
	if runtime.GOOS != "linux" {
		return fail(drain.Externalf("tillr-drain loop: process ownership and recovery are unsupported on %s; run the loop on a Linux host or in a Linux VM", runtime.GOOS))
	}
	absRoot, err := filepath.Abs(*root)
	if err != nil {
		return fail(drain.Usagef("resolving --root %q: %v", *root, err))
	}
	*root = absRoot
	if !*check {
		if err := drain.AuthorizeCheckoutRoot(*root); err != nil {
			return fail(err)
		}
	}
	// The loop folds the same selected event kinds many times a second, often inside a
	// write transaction; with the narrow cache, each selected read is a tail read for its
	// keys without holding the whole log (mostly unselected run.child-session worker
	// records) in memory (store.CacheSelectedEvents).
	store.CacheSelectedEvents()
	failStartup := func(err error) int {
		if *check {
			return fail(err)
		}
		return failLoopStartup(*root, time.Now(), err)
	}
	explicitSteps := map[string]bool{}
	fs.Visit(func(set *flag.Flag) { explicitSteps[set.Name] = true })

	// Compile all declared workflows before opening store state or launching a worker.
	if err := checkloop.CompileRoot(*root); err != nil {
		return failStartup(drain.Usagef("declared workflow: %v", err))
	}
	// Compile and validate EffectivePolicy before opening any SQLite transaction
	// or reading store state.
	compiledDomainPolicy, err := drain.CompileDomainPolicy(*root)
	if err != nil {
		return failStartup(drain.Usagef("domain policy: %v", err))
	}

	// A missing store must not mask invalid repository settings, including
	// when --check is run before the first loop startup.
	repositorySettings, err := settings.Read(*root)
	if err != nil {
		return failStartup(drain.Usagef("%v", err))
	}
	repositorySettings, err = repositorySettings.ResolveTool(*toolName)
	if err != nil {
		return failStartup(drain.Usagef("--tool: %v", err))
	}

	var startOpts []drain.StartOption
	recordOpt := func(name, val, src, detail string) {
		startOpts = append(startOpts, drain.StartOption{Name: name, Value: val, Source: src, Detail: detail})
	}
	var parsedDispatchScope *loopDispatchScopeSpec
	if explicitSteps["dispatch-scope"] || strings.TrimSpace(*dispatchScopeFlag) != "" {
		spec, parseErr := parseLoopDispatchScopeSpec(*dispatchScopeFlag)
		if parseErr != nil {
			return failStartup(drain.Usagef("--dispatch-scope: %v", parseErr))
		}
		parsedDispatchScope = &spec
		recordOpt("dispatch-scope", strings.TrimSpace(*dispatchScopeFlag), "option", "--dispatch-scope")
	}

	exitWhenDrainedVal, exitWhenDrainedSrc, exitWhenDrainedDetail, err := resolveBoolOption(
		"exit-when-drained", explicitSteps, *exitWhenDrained,
		repositorySettings.Drain.ExitWhenDrainedSet, repositorySettings.Drain.ExitWhenDrained,
		false, "drain.exit_when_drained",
	)
	if err != nil {
		return failStartup(err)
	}
	*exitWhenDrained = exitWhenDrainedVal

	exitOnStalledVal, exitOnStalledSrc, exitOnStalledDetail, err := resolveBoolOption(
		"exit-on-stalled", explicitSteps, *exitOnStalled,
		false, false, false, "",
	)
	if err != nil {
		return failStartup(err)
	}
	*exitOnStalled = exitOnStalledVal

	defaultStore := filepath.Join(*root, ".tillr", "state.db")
	tomlStore := ""
	if repositorySettings.Drain.StoreSet {
		tomlStore = filepath.Join(*root, filepath.FromSlash(repositorySettings.Drain.Store))
	}
	storeVal, storeSrc, storeDetail, err := resolveStringOption(
		"store", explicitSteps, *path,
		repositorySettings.Drain.StoreSet, tomlStore, defaultStore, "drain.store", false,
	)
	if err != nil {
		return failStartup(err)
	}
	*path = storeVal
	absStore, err := filepath.Abs(*path)
	if err != nil {
		return failStartup(drain.Usagef("resolving --store %q: %v", *path, err))
	}
	*path = absStore

	agentLimit, explicitLimit, lanesSrc, lanesDetail, err := resolveLaneLimitOptions(explicitSteps, *maxAgents, *laneCount, repositorySettings)
	if err != nil {
		return failStartup(err)
	}
	if *minLanes < -1 {
		return failStartup(drain.Usagef("loop needs --min-lanes N (N >= 0)"))
	}
	var minLanesPtr *int
	if explicitSteps["min-lanes"] && *minLanes >= 0 {
		v := *minLanes
		minLanesPtr = &v
		recordOpt("min-lanes", strconv.Itoa(v), sourceOption, "--min-lanes")
	}
	expressDefault, expressSet, expressSrc, expressDetail, err := resolveExpressLaneOption(repositorySettings)
	if err != nil {
		return failStartup(err)
	}
	lanesSourceLabel := ""
	if lanesSrc == sourceSettings {
		lanesSourceLabel = ".tillr.toml"
	} else if lanesSrc == sourceEnv {
		lanesSourceLabel = "environment variable " + lanesDetail
	}

	wtCountTomlSet := repositorySettings.Drain.WorktreeCountSet || repositorySettings.Worktrees.MaxCountSet
	wtCountTomlVal := repositorySettings.Drain.WorktreeCount
	wtCountTomlKey := "drain.worktree_count"
	if !repositorySettings.Drain.WorktreeCountSet && repositorySettings.Worktrees.MaxCountSet {
		wtCountTomlVal = repositorySettings.Worktrees.MaxCount
		wtCountTomlKey = "worktrees.max_count"
	}
	wtCountVal, wtCountSrc, wtCountDetail, err := resolveNonnegIntOption(
		"worktree-count", explicitSteps, *worktreeCount,
		wtCountTomlSet, wtCountTomlVal, 0, wtCountTomlKey,
	)
	if err != nil {
		return failStartup(err)
	}
	*worktreeCount = wtCountVal

	wtBudgetTomlSet := repositorySettings.Drain.WorktreeDiskBudgetSet || repositorySettings.Worktrees.DiskBudgetSet
	wtBudgetTomlVal := repositorySettings.Drain.WorktreeDiskBudget
	wtBudgetTomlKey := "drain.worktree_disk_budget"
	if !repositorySettings.Drain.WorktreeDiskBudgetSet && repositorySettings.Worktrees.DiskBudgetSet {
		wtBudgetTomlVal = repositorySettings.Worktrees.DiskBudgetBytes
		wtBudgetTomlKey = "worktrees.disk_budget_bytes"
	}
	wtBudgetVal, wtBudgetSrc, wtBudgetDetail, err := resolveNonnegInt64Option(
		"worktree-disk-budget", explicitSteps, *worktreeDiskBudget,
		wtBudgetTomlSet, wtBudgetTomlVal, 0, wtBudgetTomlKey,
	)
	if err != nil {
		return failStartup(err)
	}
	*worktreeDiskBudget = wtBudgetVal

	triageVal, triageSrc, triageDetail, err := resolveNonnegIntOption(
		"max-concurrent-triage", explicitSteps, *maxConcurrentTriage,
		repositorySettings.Drain.MaxConcurrentTriageSet, repositorySettings.Drain.MaxConcurrentTriage, 2, "drain.max_concurrent_triage",
	)
	if err != nil {
		return failStartup(err)
	}
	*maxConcurrentTriage = triageVal

	gatesVal, gatesSrc, gatesDetail, err := resolveNonnegIntOption(
		"max-concurrent-gates", explicitSteps, *maxConcurrentGates,
		false, 0, drain.DefaultMaxConcurrentGates, "",
	)
	if err != nil {
		return failStartup(err)
	}
	*maxConcurrentGates = gatesVal

	tomlLaneRoot := ""
	if repositorySettings.Drain.LaneRootSet {
		tomlLaneRoot = filepath.Join(*root, filepath.FromSlash(repositorySettings.Drain.LaneRoot))
	}
	laneRootVal, laneRootSrc, laneRootDetail, err := resolveStringOption(
		"lane-root", explicitSteps, *laneRoot,
		repositorySettings.Drain.LaneRootSet, tomlLaneRoot, "", "drain.lane_root", false,
	)
	if err != nil {
		return failStartup(err)
	}
	*laneRoot = laneRootVal
	if *laneRoot != "" {
		absLaneRoot, err := filepath.Abs(*laneRoot)
		if err != nil {
			return failStartup(drain.Usagef("resolving --lane-root %q: %v", *laneRoot, err))
		}
		*laneRoot = absLaneRoot
	}

	backoffVal, backoffSrc, backoffDetail, err := resolveDurationOption(
		"backoff-base", explicitSteps, *backoffBase,
		repositorySettings.Drain.BackoffBaseSet, repositorySettings.Drain.BackoffBase, drain.DefaultBackoffBase, "drain.backoff_base",
	)
	if err != nil {
		return failStartup(err)
	}
	*backoffBase = backoffVal

	fallbackVal, fallbackSrc, fallbackDetail, err := resolveDurationOption(
		"fallback-poll", explicitSteps, *fallbackPoll,
		repositorySettings.Drain.FallbackPollSet, repositorySettings.Drain.FallbackPoll, drain.DefaultFallbackPollInterval, "drain.fallback_poll",
	)
	if err != nil {
		return failStartup(err)
	}
	*fallbackPoll = fallbackVal

	noNotifyVal, noNotifySrc, noNotifyDetail, err := resolveBoolOption(
		"no-notify", explicitSteps, *noNotify,
		repositorySettings.Drain.NoNotifySet, repositorySettings.Drain.NoNotify, false, "drain.no_notify",
	)
	if err != nil {
		return failStartup(err)
	}
	*noNotify = noNotifyVal

	if err := validateDefaultNodeTimeout(*defaultNodeTimeout); err != nil {
		return failStartup(err)
	}
	gatePolicy, absent, err := drain.ReadGatePolicy(*root)
	if err != nil {
		return failStartup(err)
	}
	// Check's failure must be one diagnostic, not startup chatter followed by a
	// refusal. Normal startup reports settings as soon as they have been read.
	if !*check {
		fmt.Fprintln(os.Stderr, repositorySettings.StartupLine())
		if repositorySettings.Push.What != settings.PushNone {
			if remote, ref, pushErr := drain.CheckPushTarget(context.Background(), *root, repositorySettings.Push); pushErr != nil {
				fmt.Fprintf(os.Stderr, "loop: warning: push.what=%s but %v\n", repositorySettings.Push.What, pushErr)
			} else if repositorySettings.Push.Remote == "" || repositorySettings.Push.Ref == "" {
				fmt.Fprintf(os.Stderr, "loop: push target (from trunk upstream): remote=%q ref=%q\n", remote, ref)
			}
		}
		fmt.Fprintln(os.Stderr, gatePolicy.StartupLine(absent))
	}

	inPlaceRestart := os.Getenv(restart.RequestEnv) != ""
	resolvedPolicyRef, resolvedProfileNames, resolvedProfileRefs, policySrc, policyDetail, policySkipped, err := resolvePolicyAndProfileOptionsWithStore(*root, *path, inPlaceRestart, explicitSteps, *policyPath, *profileName, *profileList, repositorySettings)
	if err != nil {
		return failStartup(err)
	}
	*policyPath = resolvedPolicyRef
	resolvedProfileName := ""
	if len(resolvedProfileNames) > 0 {
		resolvedProfileName = resolvedProfileNames[0]
	}

	runBinVal, runBinSrc, runBinDetail, err := resolveProgramOption(
		"run-bin", explicitSteps, *runBin,
		repositorySettings.Drain.RunBinSet, repositorySettings.Drain.RunBin, "tillr-run", "drain.run_bin",
	)
	if err != nil {
		return failStartup(err)
	}
	*runBin = runBinVal
	propagateRunBinEnv(*runBin)

	itemBinVal, itemBinSrc, itemBinDetail, err := resolveProgramOption(
		"item-bin", explicitSteps, *itemBin,
		repositorySettings.Drain.ItemBinSet, repositorySettings.Drain.ItemBin, "tillr-item", "drain.item_bin",
	)
	if err != nil {
		return failStartup(err)
	}
	*itemBin = itemBinVal

	briefTomlSet := repositorySettings.Drain.BriefTemplateSet || repositorySettings.Brief.Template != ""
	briefTomlVal := ""
	briefTomlKey := "drain.brief_template"
	if repositorySettings.Drain.BriefTemplateSet {
		briefTomlVal = filepath.Join(*root, filepath.FromSlash(repositorySettings.Drain.BriefTemplate))
	} else if repositorySettings.Brief.Template != "" {
		briefTomlVal = filepath.Join(*root, filepath.FromSlash(repositorySettings.Brief.Template))
		briefTomlKey = "brief.template"
	}
	briefVal, briefSrc, briefDetail, err := resolveStringOption(
		"brief-template", explicitSteps, *briefTemplate,
		briefTomlSet, briefTomlVal, "", briefTomlKey, false,
	)
	if err != nil {
		return failStartup(err)
	}
	*briefTemplate = briefVal

	gateVal, gateSrc, gateDetail, err := resolveStringOption(
		"gate", explicitSteps, *gate,
		repositorySettings.Drain.GateSet, repositorySettings.Drain.Gate, "", "drain.gate", true,
	)
	if err != nil {
		return failStartup(err)
	}
	*gate = gateVal

	landVal, landSrc, landDetail, err := resolveStringOption(
		"land", explicitSteps, *land,
		repositorySettings.Drain.LandSet, repositorySettings.Drain.Land, "", "drain.land", true,
	)
	if err != nil {
		return failStartup(err)
	}
	*land = landVal

	verdictVal, verdictSrc, verdictDetail, err := resolveStringOption(
		"verdict", explicitSteps, *verdict,
		repositorySettings.Drain.VerdictSet, repositorySettings.Drain.Verdict, "", "drain.verdict", true,
	)
	if err != nil {
		return failStartup(err)
	}
	*verdict = verdictVal

	replayVal, replaySrc, replayDetail, err := resolveStringOption(
		"replay", explicitSteps, *replay,
		repositorySettings.Drain.ReplaySet, repositorySettings.Drain.Replay, drain.DefaultReplayProgram, "drain.replay", true,
	)
	if err != nil {
		return failStartup(err)
	}
	*replay = replayVal

	heavyGateVal, heavyGateSrc, heavyGateDetail, err := resolveProgramOption(
		"heavy-gate", explicitSteps, *heavyGate,
		repositorySettings.Drain.HeavyGateSet, repositorySettings.Drain.HeavyGate, "tillr-gate", "drain.heavy_gate",
	)
	if err != nil {
		return failStartup(err)
	}
	*heavyGate = heavyGateVal

	rollingVal, rollingSrc, rollingDetail, err := resolveStringOption(
		"rolling", explicitSteps, *rolling,
		repositorySettings.Drain.RollingSet, repositorySettings.Drain.Rolling, drain.DefaultRollingProgram, "drain.rolling", true,
	)
	if err != nil {
		return failStartup(err)
	}
	*rolling = rollingVal

	fixerGateVal, fixerGateSrc, fixerGateDetail, err := resolveStringOption(
		"fixer-gate", explicitSteps, *fixerGate,
		repositorySettings.Drain.FixerGateSet, repositorySettings.Drain.FixerGate, drain.DefaultFixerGateProgram, "drain.fixer_gate", false,
	)
	if err != nil {
		return failStartup(err)
	}
	*fixerGate = fixerGateVal

	questionsCmdVal, questionsCmdSrc, questionsCmdDetail, err := resolveStringOption(
		"questions-cmd", explicitSteps, *questionsCmd,
		repositorySettings.Drain.QuestionsCmdSet, repositorySettings.Drain.QuestionsCmd, "", "drain.questions_cmd", true,
	)
	if err != nil {
		return failStartup(err)
	}
	*questionsCmd = questionsCmdVal

	tomlQuestionsIdx := ""
	if repositorySettings.Drain.QuestionsIndexSet {
		tomlQuestionsIdx = filepath.Join(*root, filepath.FromSlash(repositorySettings.Drain.QuestionsIndex))
	}
	questionsIdxVal, questionsIdxSrc, questionsIdxDetail, err := resolveStringOption(
		"questions-index", explicitSteps, *questionsIndex,
		repositorySettings.Drain.QuestionsIndexSet, tomlQuestionsIdx, "", "drain.questions_index", false,
	)
	if err != nil {
		return failStartup(err)
	}
	*questionsIndex = questionsIdxVal

	configuredSteps := map[string]bool{}
	for k, v := range explicitSteps {
		configuredSteps[k] = v
	}
	if gateSrc != sourceBuiltinDefault {
		configuredSteps["gate"] = true
	}
	if landSrc != sourceBuiltinDefault {
		configuredSteps["land"] = true
	}
	if verdictSrc != sourceBuiltinDefault {
		configuredSteps["verdict"] = true
	}
	if replaySrc != sourceBuiltinDefault {
		configuredSteps["replay"] = true
	}
	if rollingSrc != sourceBuiltinDefault {
		configuredSteps["rolling"] = true
	}
	if fixerGateSrc != sourceBuiltinDefault {
		configuredSteps["fixer-gate"] = true
	}

	var checkVersion int
	if *check {
		var err error
		checkVersion, err = loopCheckVersion(context.Background(), *path)
		if err != nil {
			return fail(err)
		}
	}
	hooks, graphPolicyFixtures, nonLanding, defName, err := storeHooks(context.Background(), *path)
	if err != nil {
		return failStartup(err)
	}
	restoreCharter := setupcheck.RegisterCharterOverride(*root, setupcheck.CharterOverride{
		CharterRef:      *charterFlag,
		WorkflowsDir:    *workflowsDirFlag,
		FallbackCharter: defName,
	})
	defer restoreCharter()
	resolvedCharter, charterErr := setupcheck.ResolveCharter(*root, repositorySettings)
	if charterErr != nil {
		return failStartup(drain.Usagef("charter: %v", charterErr))
	}
	hooks = setupcheck.ResolveHookArgv(resolvedCharter.CharterDir, hooks)
	if hooks == nil {
		detail := "tillr-loop adapter default"
		if defName == definition.GitLeanName {
			detail = "git-lean default"
		}
		if *gate == "" && !explicitSteps["gate"] {
			*gate = "tillr-loop gate"
			gateSrc = sourceBuiltinDefault
			gateDetail = detail
		}
		if *land == "" && !explicitSteps["land"] {
			*land = "tillr-loop land"
			landSrc = sourceBuiltinDefault
			landDetail = detail
		}
		if *verdict == "" && !explicitSteps["verdict"] {
			*verdict = "tillr-loop verdict"
			verdictSrc = sourceBuiltinDefault
			verdictDetail = detail
		}
	}
	if hooks == nil && (*gate == "" || *land == "" || *verdict == "") {
		return failStartup(drain.Usagef("loop needs --gate, --land and --verdict: the three programs that judge a candidate, and the loop judges nothing itself"))
	}
	if !nonLanding && hooks == nil {
		checksDir := filepath.Join(*root, filepath.FromSlash(repositorySettings.ChecksDir()))
		_, statErr := os.Stat(checksDir)
		if repositorySettings.Gate.ChecksDir != "" || statErr == nil {
			if _, err := checkdecl.ValidateDirectory(checksDir); err != nil {
				return failStartup(drain.Usagef("gate checks: %v", err))
			}
		} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return failStartup(drain.Usagef("gate checks: %s: %v", checksDir, statErr))
		}
	}
	var laneRootReason string
	*laneRoot, laneRootReason = resolveLaneRoot(*root, *laneRoot)
	if !*check {
		fmt.Fprintf(os.Stderr, "loop: lane-root %s (%s)\n", *laneRoot, laneRootReason)
	}
	briefFromInstall := false
	if *briefTemplate == "" {
		if resolved, ok, err := setupcheck.ResolveCharterBriefTemplate(*root, repositorySettings); ok {
			if err != nil {
				return failStartup(err)
			}
			*briefTemplate = resolved
		} else if storeTpl, ok, err := resolveStoreBuiltinBriefTemplate(context.Background(), *path); ok {
			if err != nil {
				return failStartup(err)
			}
			*briefTemplate = storeTpl
		} else {
			briefFromInstall = true
			resolved, err := run.ResolveBriefTemplate()
			if err != nil {
				return failStartup(formatInstallSupportError(err))
			}
			*briefTemplate = resolved
		}
	}
	var policy *drain.Policy
	adaptersFromInstall := false
	if len(resolvedProfileRefs) > 0 {
		wrapProfileErr := func(i int, ref string, err error) error {
			msg := err.Error()
			if len(resolvedProfileNames) > 1 {
				msg = fmt.Sprintf("profile %q (index %d of %d): %s", resolvedProfileNames[i], i, len(resolvedProfileNames), msg)
			}
			val := strings.Join(resolvedProfileNames, ",")
			if policySrc == sourceEnv {
				return drain.Usagef("environment variable %s=%q: %s", policyDetail, val, msg)
			}
			if policySrc == sourceSettings {
				return drain.Usagef(".tillr.toml %s=%q: %s", policyDetail, val, msg)
			}
			if len(resolvedProfileNames) > 1 {
				return drain.Usagef("%s", msg)
			}
			return err
		}
		loadedPolicies := make([]*drain.Policy, 0, len(resolvedProfileRefs))
		for i, ref := range resolvedProfileRefs {
			p, err := readPolicy(*root, ref)
			if err != nil {
				return failStartup(wrapProfileErr(i, ref, err))
			}
			if p == nil {
				return failStartup(wrapProfileErr(i, ref, drain.Usagef("loop needs a policy: %s names none", ref)))
			}
			fromInstall, err := p.CheckAdaptersWithOrigin(*root)
			if err != nil {
				return failStartup(wrapProfileErr(i, ref, formatInstallSupportError(err)))
			}
			if fromInstall {
				adaptersFromInstall = true
			}
			if err := p.RefuseDispatch(fmt.Sprintf("profile %q", resolvedProfileNames[i])); err != nil {
				return failStartup(wrapProfileErr(i, ref, err))
			}
			loadedPolicies = append(loadedPolicies, p)
			if i == 0 {
				policy = p
			}
		}
		if err := drain.CheckQuotaGroups(loadedPolicies...); err != nil {
			return failStartup(err)
		}
	} else if *policyPath != "" {
		var err error
		policy, err = readPolicy(*root, *policyPath)
		if err != nil {
			if policySrc == sourceEnv {
				return failStartup(drain.Usagef("environment variable %s=%q: %v", policyDetail, *policyPath, err))
			}
			if policySrc == sourceSettings {
				return failStartup(drain.Usagef(".tillr.toml %s=%q: %v", policyDetail, *policyPath, err))
			}
			return failStartup(err)
		}
		if policy == nil {
			if policySrc == sourceEnv {
				return failStartup(drain.Usagef("environment variable %s=%q: loop needs a policy: %s names none", policyDetail, *policyPath, *policyPath))
			}
			if policySrc == sourceSettings {
				return failStartup(drain.Usagef(".tillr.toml %s=%q: loop needs a policy: %s names none", policyDetail, *policyPath, *policyPath))
			}
			return failStartup(drain.Usagef("loop needs a policy: %s names none", *policyPath))
		}
		if err := policy.RefuseDispatch("policy " + *policyPath); err != nil {
			return failStartup(err)
		}
		adaptersFromInstall, err = policy.CheckAdaptersWithOrigin(*root)
		if err != nil {
			if policySrc == sourceEnv {
				return failStartup(drain.Usagef("environment variable %s=%q: %v", policyDetail, *policyPath, formatInstallSupportError(err)))
			}
			if policySrc == sourceSettings {
				return failStartup(drain.Usagef(".tillr.toml %s=%q: %v", policyDetail, *policyPath, formatInstallSupportError(err)))
			}
			return failStartup(formatInstallSupportError(err))
		}
	}

	policyLine := ""
	if *policyPath != "" {
		policyLine = policyStartLine(*policyPath, policySrc, policyDetail, policySkipped)
	}
	if !*check && policyLine != "" {
		fmt.Fprintln(os.Stderr, policyLine)
	}
	recordOpt("exit-when-drained", strconv.FormatBool(*exitWhenDrained), exitWhenDrainedSrc, exitWhenDrainedDetail)
	recordOpt("exit-on-stalled", strconv.FormatBool(*exitOnStalled), exitOnStalledSrc, exitOnStalledDetail)
	recordOpt("store", *path, storeSrc, storeDetail)
	recordOpt("lanes", strconv.Itoa(agentLimit), lanesSrc, lanesDetail)
	if expressSet {
		recordOpt("express-lanes", strconv.Itoa(expressDefault), expressSrc, expressDetail)
	}
	recordOpt("worktree-count", strconv.Itoa(*worktreeCount), wtCountSrc, wtCountDetail)
	recordOpt("worktree-disk-budget", strconv.FormatInt(*worktreeDiskBudget, 10), wtBudgetSrc, wtBudgetDetail)
	recordOpt("max-concurrent-triage", strconv.Itoa(*maxConcurrentTriage), triageSrc, triageDetail)
	recordOpt("max-concurrent-gates", strconv.Itoa(*maxConcurrentGates), gatesSrc, gatesDetail)
	recordOpt("lane-root", *laneRoot, laneRootSrc, laneRootDetail)
	recordOpt("backoff-base", backoffBase.String(), backoffSrc, backoffDetail)
	recordOpt("fallback-poll", fallbackPoll.String(), fallbackSrc, fallbackDetail)
	recordOpt("no-notify", strconv.FormatBool(*noNotify), noNotifySrc, noNotifyDetail)
	if len(resolvedProfileNames) > 1 || policyDetail == "--profiles" || policyDetail == "drain.profiles" || policyDetail == "TILLR_DRAIN_PROFILES" {
		recordOpt("profiles", strings.Join(resolvedProfileNames, ","), policySrc, policyDetail)
	} else if resolvedProfileName != "" {
		recordOpt("profile", resolvedProfileName, policySrc, policyDetail)
	}
	recordOpt("policy", *policyPath, policySrc, policyDetail)
	recordOpt("run-bin", *runBin, runBinSrc, runBinDetail)
	recordOpt("item-bin", *itemBin, itemBinSrc, itemBinDetail)
	recordOpt("brief-template", *briefTemplate, briefSrc, briefDetail)
	recordOpt("gate", *gate, gateSrc, gateDetail)
	recordOpt("land", *land, landSrc, landDetail)
	recordOpt("verdict", *verdict, verdictSrc, verdictDetail)
	recordOpt("replay", *replay, replaySrc, replayDetail)
	recordOpt("heavy-gate", *heavyGate, heavyGateSrc, heavyGateDetail)
	recordOpt("rolling", *rolling, rollingSrc, rollingDetail)
	recordOpt("fixer-gate", *fixerGate, fixerGateSrc, fixerGateDetail)
	recordOpt("questions-cmd", *questionsCmd, questionsCmdSrc, questionsCmdDetail)
	recordOpt("questions-index", *questionsIndex, questionsIdxSrc, questionsIdxDetail)

	at := time.Now
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return failStartup(drain.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = func() time.Time { return parsed }
	}
	steps := &drain.ProcessSteps{
		RunBin: *runBin, HeavyGateBin: *heavyGate, ItemBin: *itemBin, Store: *path, LaneRoot: *laneRoot, Root: *root, Now: at,
		GateProgram: *gate, LandProgram: *land, VerdictProgram: *verdict,
		ReplayProgram: *replay, RollingProgram: *rolling, FixerGateProgram: *fixerGate,
		SyncRoadmaps: repositorySettings.Sync.Roadmaps,
		ScopeOwns:    repositorySettings.Scope.Owns,
		QuestionsCmd: commandFields(*questionsCmd),
		TrunkRef:     repositorySettings.TrunkBranch(),
		CharterDir:   resolvedCharter.CharterDir,
	}
	steps.ConfigureHooks(hooks, configuredSteps)
	steps.GraphPolicyFixtures = graphPolicyFixtures
	var explicitLanes *int
	if explicitLimit {
		n := agentLimit
		explicitLanes = &n
	}
	stager := &drain.LaneStager{
		Root: *root, LaneRoot: *laneRoot, Store: *path, Template: *briefTemplate, Now: at,
		TrunkRef:   repositorySettings.TrunkBranch(),
		ContextDAG: repositorySettings.ContextDAG,
		CharterDir: resolvedCharter.CharterDir,
		Questions: func(ctx context.Context) drain.QuestionSource {
			if cmdFields := commandFields(*questionsCmd); len(cmdFields) > 0 {
				return &drain.VantageQuestions{Root: *root, Command: cmdFields, Context: ctx}
			}
			return docquestions.NewTreeQuestions(*root)
		},
	}
	// A --check run names the loop's shape and must not hold a lease a live drain needs.
	// A non-landing definition skips Git unless the operator configures scope owns or --scope-lock-dir.
	var scopeLock *scopelock.Lock
	if !*check && (!nonLanding || *scopeLockDirFlag != "" || len(repositorySettings.Scope.Owns) > 0) {
		lockDir, err := scopeLockDir(context.Background(), *root, *scopeLockDirFlag)
		switch {
		case err != nil && (len(repositorySettings.Scope.Owns) > 0 || *scopeLockDirFlag != ""):
			return failStartup(err)
		case err != nil:
			// A non-Git root with no [scope] owns and no --scope-lock-dir holds no lease to find.
		default:
			scopeLock, err = scopelock.Acquire(lockDir, *root, *toolName, repositorySettings.Scope.Owns)
			if err != nil {
				return failStartup(err)
			}
			defer scopeLock.Close()
		}
	}
	var expressDefaultPtr *int
	if expressSet && expressSrc != sourceSettings {
		n := expressDefault
		expressDefaultPtr = &n
	}
	resolveLowerPolicy := func() (drain.LowerPolicySelection, error) {
		ref, names, _, source, detail, _, err := resolvePolicyAndProfileOptionsWithStore(*root, "", false, map[string]bool{}, "", "", "", repositorySettings)
		if err != nil {
			return drain.LowerPolicySelection{}, err
		}
		sel := drain.SeatProfileSelection{}
		switch len(names) {
		case 0:
			if ref != "" {
				sel.Path, err = filepath.Abs(ref)
			}
		case 1:
			sel.Profile = names[0]
		default:
			sel.Profiles = append([]string(nil), names...)
		}
		return drain.LowerPolicySelection{Selection: sel, Source: source, Detail: detail}, err
	}
	restartCfg := restartConfig()
	loop, err := drain.NewLoop(drain.LoopConfig{
		Root: *root, Store: *path, LaneRoot: *laneRoot, MigrateOwnerQuestions: *migrateOwner, DomainPolicy: compiledDomainPolicy, ExpressDefault: expressDefaultPtr,
		Lanes: laneIDs(agentLimit), ItemWorktrees: true, ClassifyUnanchored: *classifyUnanchored, WorktreeCountOverride: *worktreeCount, WorktreeDiskBudgetOverride: *worktreeDiskBudget, LiveScale: true, ExplicitLanes: explicitLanes, MinLanes: minLanesPtr, LanesSource: lanesSourceLabel, BackoffBase: *backoffBase, MaxConcurrentTriage: *maxConcurrentTriage, MaxConcurrentGates: *maxConcurrentGates, StorePollInterval: *fallbackPoll, HostCPUPSIThreshold: *hostCPUPSIThreshold, HostLoadThrottle: *hostLoadThrottle, NoNotify: *noNotify, ExitWhenDrained: *exitWhenDrained, ExitOnStalled: *exitOnStalled,
		Policy: policy, PolicyRef: *policyPath, PolicySource: policySrc, PolicyProfile: resolvedProfileName, PolicyProfiles: resolvedProfileNames, PolicyProfileRefs: resolvedProfileRefs, ResolveLowerPolicy: resolveLowerPolicy, StartOptions: startOpts, QuestionsCmd: commandFields(*questionsCmd), QuestionsIndex: *questionsIndex,
		Steps: steps, Stage: stager, Now: at, Report: os.Stderr, ToolName: *toolName, ScopeLock: scopeLock,
		Comments: repositorySettings.Comments, WorkflowDefaults: repositorySettings.WorkflowDefaults,
		DefaultNodeTimeoutMS: int(defaultNodeTimeout.Milliseconds()),
		CandidateSizeLimits:  &repositorySettings.CandidateSize,
		Restart:              restartCfg, PostLanding: repositorySettings,
		TrunkBranch: repositorySettings.TrunkBranch(), ContextDAG: repositorySettings.ContextDAG,
	})
	if err != nil {
		return failStartup(err)
	}
	if err := checkLoopPrograms(steps, loop.StagedSchemaPrograms()); err != nil {
		return failStartup(err)
	}
	if err := verifyInstallSupport(*root, briefFromInstall, adaptersFromInstall, steps, configuredSteps, repositorySettings.WorkflowDefaults); err != nil {
		return failStartup(err)
	}
	if *check {
		if err := checkProfileAuth(policy); err != nil {
			return failStartup(err)
		}
		if checkVersion < store.SchemaVersion {
			if err := store.CheckMigration(context.Background(), *path); err != nil {
				return fail(drain.Incompatiblef("the store %s: checking migration from schema %d to %d: %v", *path, checkVersion, store.SchemaVersion, err))
			}
			// The roller keeps the other binaries staged until this drain activates them.
			if !*checkJSON {
				fmt.Fprintln(os.Stdout, drain.SchemaRollCheckLine)
			}
		}
		if *checkJSON {
			fmt.Fprintf(os.Stdout, "{\"schema_migration_required\":%t}\n", checkVersion < store.SchemaVersion)
		}
		fmt.Fprintln(os.Stderr, repositorySettings.StartupLine())
		if repositorySettings.Push.What != settings.PushNone {
			if remote, ref, pushErr := drain.CheckPushTarget(context.Background(), *root, repositorySettings.Push); pushErr != nil {
				fmt.Fprintf(os.Stderr, "loop: warning: push.what=%s but %v\n", repositorySettings.Push.What, pushErr)
			} else if repositorySettings.Push.Remote == "" || repositorySettings.Push.Ref == "" {
				fmt.Fprintf(os.Stderr, "loop: push target (from trunk upstream): remote=%q ref=%q\n", remote, ref)
			}
		}
		if policyLine != "" {
			fmt.Fprintln(os.Stderr, policyLine)
		}
		if line := loop.ProfileStartLine(); line != "" {
			fmt.Fprintln(os.Stderr, line)
		}
		if warn := precommitHookWarning(*root); warn != "" {
			fmt.Fprintln(os.Stderr, warn)
		}
		return record.ExitOK
	}
	if parsedDispatchScope != nil {
		if err := applyLoopDispatchScope(context.Background(), *path, *parsedDispatchScope, at()); err != nil {
			return failStartup(err)
		}
	}
	// Signals stop supervision only. Detached run faces retain their own lifetime;
	// the explicit stop --end-runs request is the only drain path that ends them.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	loopmem.Start(ctx.Done(), 0)
	pprofServer, pprofErr := pprofsock.Start(*root)
	if pprofErr != nil {
		fmt.Fprintf(os.Stderr, "warning: pprof socket unavailable: %v\n", pprofErr)
	} else {
		defer func() {
			if err := pprofServer.Close(); err != nil {
				fmt.Fprintf(os.Stderr, "warning: closing pprof socket: %v\n", err)
			}
		}()
		if restartCfg != nil {
			restartCfg.Exec = pprofServer.Exec
		}
		// Deferred after the server close, so the recorder is joined before the socket closes.
		recorderStore := *path
		recorder := pprofsock.StartRecorder(ctx, *root, pprofsock.Client(pprofServer.Path()), pprofsock.RecorderConfig{
			WALPath:          filepath.Join(*root, ".tillr", "state.db-wal"),
			ActivitySnapshot: loop.ActivitySnapshotProvider(),
			OnPressure: func(breach *pprofsock.PressureBreach) {
				if err := storelog.RecordPerfPressure(context.WithoutCancel(ctx), recorderStore, breach, time.Now().UTC()); err != nil {
					fmt.Fprintf(os.Stderr, "warning: could not record perf pressure event: %v\n", err)
				}
			},
		}, func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) })
		defer recorder.Close()
	}
	result, err := loop.Run(ctx)
	if err != nil {
		return fail(err)
	}
	fmt.Printf("loop: stopped after %d tick(s): %s — %s\n", result.Ticks, result.Stop, result.Detail)
	fmt.Printf("loop: dispatched %d, landed %d, rejected %d, infra failures %d\n",
		result.Dispatched, result.Landed, result.Rejected, result.InfraFailures)
	if result.TrunkAcquitted > 0 || result.RollingGreen > 0 || result.RollingRed > 0 {
		fmt.Printf("loop: trunk acquitted %d, rolling green %d, rolling red %d\n",
			result.TrunkAcquitted, result.RollingGreen, result.RollingRed)
	}
	// A drain that has landed nothing and refused every run it produced is a fact about
	// the loop's judging, not N unlucky items: it is named beside the totals rather than
	// left for the operator to infer from a rejection count.
	if result.RepeatedRefusal != nil {
		fmt.Printf("loop: repeated-refusal: %s\n", drain.RepeatedRefusalLine(result))
	}
	// The spend line always prints: the loop has no budget to compare it against — the
	// pile is the only throttle (docs/design/momentum-principle.md) — but an operator still
	// wants to know what the night cost, and that is a different thing from refusing to
	// spend it.
	fmt.Println(spendLine(result))
	if result.Stop == drain.StopOperatorStop {
		fmt.Println("loop: stopped by the operator")
	}
	return drain.StopExitCode(result.Stop)
}

// Check the staged tools with the successor's CLI. They are not on the old
// loop's live PATH yet, including when its pre-exec check launches this image.
func checkLoopPrograms(steps *drain.ProcessSteps, staged string) error {
	if info, err := os.Stat(staged); err == nil && info.IsDir() {
		path, set := os.LookupEnv("PATH")
		if err := os.Setenv("PATH", staged+string(os.PathListSeparator)+path); err != nil {
			return err
		}
		defer func() {
			if set {
				os.Setenv("PATH", path)
			} else {
				os.Unsetenv("PATH")
			}
		}()
	}
	return steps.CheckPrograms(context.Background(), os.Stderr)
}

func binaryBuildLabel() string {
	stamp := drain.ReadBuildStamp()
	sr := stamp.SupportRevision
	if sr == "" {
		sr = "unknown"
	}
	return fmt.Sprintf("binary %s (build %s, support-revision %s)", stamp.Executable, stamp.String(), sr)
}

func installRootLabel() string {
	root, err := setupcheck.ResolveInstallRoot()
	if err != nil {
		return "unresolved (" + err.Error() + ")"
	}
	return root
}

func formatInstallSupportError(err error) error {
	return drain.Usagef("%s against install root %s: %v", binaryBuildLabel(), installRootLabel(), err)
}

func verifyInstallSupport(root string, briefFromInstall, adaptersFromInstall bool, steps *drain.ProcessSteps, explicitSteps map[string]bool, workflows map[string]string) error {
	usedInstall := briefFromInstall || adaptersFromInstall
	binaryDesc := binaryBuildLabel()

	if len(workflows) > 0 {
		seats := make([]string, 0, len(workflows))
		for seat := range workflows {
			seats = append(seats, seat)
		}
		sort.Strings(seats)
		for _, seat := range seats {
			ref := workflows[seat]
			if ref == "" || ref == "single-worker@v1" {
				continue
			}
			_, fromRepo, err := setupcheck.ResolveWorkflowFile(root, ref)
			if err != nil {
				return drain.Usagef("%s against install root %s: workflow %s: %v", binaryDesc, installRootLabel(), ref, err)
			}
			if !fromRepo {
				usedInstall = true
			}
		}
	}

	if !usedInstall {
		return nil
	}

	installRoot, err := setupcheck.ResolveInstallRoot()
	if err != nil {
		return drain.Usagef("%s: %v", binaryDesc, err)
	}
	installedRev, revPath, revErr := setupcheck.ReadInstallSupportRevision(installRoot)
	if revErr != nil {
		return drain.Usagef("%s does not match install root %s: installed support-revision is unrecorded (missing %s)", binaryDesc, installRoot, revPath)
	}
	stamp := drain.ReadBuildStamp()
	if installedRev != stamp.SupportRevision {
		return drain.Usagef("%s does not match install root %s: binary support-revision %s != install-root support-revision %s (%s)", binaryDesc, installRoot, stamp.SupportRevision, installedRev, revPath)
	}
	return nil
}

func checkStoreSchemaVersion(s *store.Store, path string) error {
	version, err := s.SchemaVersion()
	if err != nil {
		return drain.Incompatiblef("the store %s: %v", path, err)
	}
	if version < store.SchemaVersion {
		return drain.Incompatiblef("the store %s: schema version %d is older than binary schema version %d", path, version, store.SchemaVersion)
	}
	if version > store.SchemaVersion {
		return drain.Incompatiblef("the store %s: schema version %d; expected %d", path, version, store.SchemaVersion)
	}
	return nil
}

// loopCheckVersion rejects unknown or newer schemas before checking store hooks.
func loopCheckVersion(ctx context.Context, path string) (int, error) {
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		return 0, openFailure(err)
	}
	defer s.Close()
	version, err := s.SchemaVersion()
	if err != nil {
		return 0, drain.Incompatiblef("the store %s: %v", path, err)
	}
	if version < 1 || version > store.SchemaVersion {
		return 0, drain.Incompatiblef("the store %s: schema version %d; expected %d", path, version, store.SchemaVersion)
	}
	return version, nil
}

// storeHooks reads the declaration without migrating or creating a store. The
// reader and its transaction are closed before any hook process is started.
func storeHooks(ctx context.Context, path string) (*definition.Hooks, []definition.GraphPolicyFixture, bool, string, error) {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil, nil, false, "", nil // An absent store uses the embedded, hook-free definition.
	} else if err != nil {
		return nil, nil, false, "", openFailure(err)
	}
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		return nil, nil, false, "", openFailure(err)
	}
	defer s.Close()
	declaration, err := definition.ForStore(ctx, s)
	if err != nil {
		return nil, nil, false, "", drain.Usagef("store definition: %v", err)
	}
	return declaration.Parsed.Hooks, declaration.Parsed.GraphPolicyFixtures, declaration.Parsed.Completes != "landing", declaration.Name, nil
}

// resolveStoreBuiltinBriefTemplate returns the materialized built-in brief template
// when the store records a built-in charter that bundles one (such as git-lean).
func resolveStoreBuiltinBriefTemplate(ctx context.Context, path string) (string, bool, error) {
	if _, err := os.Stat(path); err != nil {
		return "", false, nil
	}
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		return "", false, nil
	}
	defer s.Close()
	declaration, err := definition.ForStore(ctx, s)
	if err != nil {
		return "", false, nil
	}
	return definition.BuiltinBriefTemplateFile(declaration.Name)
}

// spendLine reports the spend accumulated during the loop. It is a measurement and never a budget:
// there is no ceiling here to compare against, because a ceiling that stops good work is
// the wall docs/design/momentum-principle.md rules out. A run whose report carried no
// number is named rather than dropped: a total that omits it and says nothing reads as
// complete.
func spendLine(result drain.LoopResult) string {
	line := fmt.Sprintf("loop: spend $%f, %d tokens; %d unreported run(s)", result.SpendUSD, result.Tokens, result.StartedSpend.Unreported+result.CarriedSpend.Unreported)
	if result.SpendUnknown > 0 || result.CostUnknown > 0 {
		line += "; lower bound"
	}
	if result.SpendUnknown > 0 {
		line += fmt.Sprintf("; %d run(s) reported no token usage (first: %s)", result.SpendUnknown, result.SpendUnknownExample)
	}
	if result.CostUnknown > 0 {
		line += fmt.Sprintf("; %d run(s) reported no cost (first: %s)", result.CostUnknown, result.CostUnknownExample)
	}
	return line + "\nloop: spend started in this loop: " + result.StartedSpend.String() +
		"\nloop: spend carried over from earlier loops: " + result.CarriedSpend.String()
}

// laneIDs answers the lane ids a loop with n lanes offers: lane-1 .. lane-n, in that order,
// because the tick's lane preference is the caller's list order.
func laneIDs(n int) []string {
	if n <= 0 {
		return []string{}
	}
	lanes := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		lanes = append(lanes, fmt.Sprintf("lane-%d", i))
	}
	return lanes
}

// restartFace files one request to replace the loop's process and prints its id. With
// --wait it then blocks until a loop answers and prints the answer. A request filed while
// no loop runs is answered by the next loop that starts.
func restartFace(args []string) int {
	fs := newFlagSet("restart")
	root := fs.String("root", "", "the repository whose loop should restart")
	path := fs.String("store", "", "the loop's store (default: <root>/.tillr/state.db)")
	wait := fs.Bool("wait", false, "block until the loop answers the request, then print the answer")
	asJSON := fs.Bool("json", false, "with --wait, print the answer as one JSON record and not the request id and the answer line")
	role := fs.String("role", restart.RoleDrain, "the role to restart (only drain)")
	by := fs.String("by", "", "who asks: empty for the operator, or mechanic (digest-guarded)")
	reason := fs.String("reason", "", "why the restart is requested (required with --by mechanic)")
	mechRunID := fs.String("mechanic-run-id", "", "mechanic run id with --by mechanic (default: $TILLR_RUN_ID)")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *by != "" && *by != "mechanic" {
		return fail(drain.Usagef("restart --by takes mechanic or nothing"))
	}
	if *by == "" && *role != restart.RoleDrain {
		return fail(drain.Usagef("restart --role takes drain"))
	}
	if err := requireStore(fs, root); err != nil {
		return fail(err)
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(openFailure(err))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var request restart.Request
	var err error
	if *by == "mechanic" {
		exe, _ := os.Executable()
		request, err = mechanic.RequestRestart(ctx, mechanic.RestartOptions{
			StorePath: *path, Role: *role, Reason: *reason, MechanicRunID: *mechRunID,
			Candidate: restart.LauncherCandidate(strings.TrimSuffix(exe, " (deleted)")),
		})
	} else {
		request, err = restart.File(ctx, *path, restart.RoleDrain, time.Now())
	}
	if err != nil {
		return fail(err)
	}
	if !*asJSON || !*wait {
		fmt.Println(request.ID)
	}
	if !*wait {
		return record.ExitOK
	}
	answer, err := restart.AwaitAnswer(ctx, *path, request.ID, 100*time.Millisecond)
	if err != nil {
		return fail(err)
	}
	if *asJSON {
		body, err := json.Marshal(answer)
		if err != nil {
			return fail(err)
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

// restartConfig is what lets this loop replace itself: the binary it was started from, as
// it is on disk now, and the arguments it was started with.
func restartConfig() *drain.RestartConfig {
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	exe = strings.TrimSuffix(exe, " (deleted)")
	exe = restart.InvokedExecutable(os.Args[0], exe, exec.LookPath)
	return &drain.RestartConfig{
		Executable: exe,
		Argv:       append([]string(nil), os.Args...),
		Check:      checkBinary(os.Args[1:]),
	}
}

// checkBinary runs a binary with the loop's own arguments and --check. Its failure is the
// last line the check printed, which is the one line a refusal records.
func checkBinary(args []string) func(context.Context, string) error {
	return func(ctx context.Context, executable string) error {
		checkCmd := exec.CommandContext(ctx, executable, append(append([]string(nil), args...), "--check")...)
		subprocenv.Tool(nil).Apply(checkCmd)
		out, err := checkCmd.CombinedOutput()
		if err == nil {
			return nil
		}
		detail := strings.TrimSpace(string(out))
		if detail == "" {
			return err
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == record.ExitIncompatible {
			return drain.Incompatiblef("%s", detail)
		}
		return errors.New(detail)
	}
}

// validateDefaultNodeTimeout refuses a --default-node-timeout that is not positive. Zero is
// not an unlimited override: every run holds a finite lease expiry, and a zero used to be
// treated as unset, silently emitting the 45-minute default into the run requests.
func validateDefaultNodeTimeout(d time.Duration) error {
	if d > 0 {
		return nil
	}
	return drain.Usagef("--default-node-timeout must be a positive duration, got %s: 0 and negative values are refused because every run holds a finite lease; omit the flag to use the default of %s", d, time.Duration(drain.DefaultNodeTimeoutMS)*time.Millisecond)
}

// resolveLaneRoot returns the effective lane root and a human-readable reason for the choice.
// An explicit --lane-root always wins; otherwise an existing <root>/.tillr/lanes is kept
// so live or held runs are not stranded, and fresh checkouts default to <root>/.tillr/items.
func resolveLaneRoot(root, explicit string) (path, reason string) {
	if explicit != "" {
		return explicit, "--lane-root given explicitly"
	}
	legacy := filepath.Join(root, ".tillr", "lanes")
	if _, err := os.Stat(legacy); err == nil {
		return legacy, fmt.Sprintf("%s already exists", legacy)
	}
	return filepath.Join(root, ".tillr", "items"), "default"
}

func propagateRunBinEnv(runBin string) {
	if os.Getenv("TILLR_RUN_BIN") != "" {
		return
	}
	runBin = strings.TrimSpace(runBin)
	if runBin == "" {
		return
	}
	if strings.ContainsRune(runBin, filepath.Separator) {
		if abs, err := filepath.Abs(runBin); err == nil {
			runBin = abs
		}
		_ = os.Setenv("TILLR_RUN_BIN", runBin)
		return
	}
	if resolved, err := lookPath(runBin); err == nil && resolved != "" {
		_ = os.Setenv("TILLR_RUN_BIN", resolved)
	}
}

func methodFace(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Println("tillr-drain method: list | record | promote | retire")
		return record.ExitOK
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		fs := newFlagSet("method list")
		root := fs.String("root", "", "repository root")
		dbPath := fs.String("store", "", "store path (default: <root>/.tillr/state.db)")
		stateFilter := fs.String("state", "", "optional state filter (active, candidate, suspect, retired)")
		asJSON := fs.Bool("json", false, "emit JSON")
		if err := parseFlags(fs, rest); err != nil {
			return fail(err)
		}
		if err := requireStore(fs, root); err != nil {
			return fail(err)
		}
		storePath := *dbPath
		s, err := store.Open(context.Background(), storePath, false)
		if err != nil {
			return fail(err)
		}
		defer s.Close()
		var list []workingmethods.Method
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			var rErr error
			list, rErr = workingmethods.ListMethods(r, *stateFilter)
			return rErr
		}); err != nil {
			return fail(err)
		}
		if *asJSON {
			raw, _ := json.MarshalIndent(list, "", "  ")
			fmt.Println(string(raw))
			return record.ExitOK
		}
		for _, m := range list {
			fmt.Printf("%s\t%s\t%s\t%s\n", m.MethodKey, m.Origin, m.State, m.Summary)
		}
		return record.ExitOK
	case "record":
		fs := newFlagSet("method record")
		root := fs.String("root", "", "repository root")
		dbPath := fs.String("store", "", "store path (default: <root>/.tillr/state.db)")
		key := fs.String("key", "", "working method key")
		summary := fs.String("summary", "", "one-line summary")
		commands := fs.String("commands", "", "comma-separated command prefixes")
		paths := fs.String("paths", "", "optional comma-separated repo-relative path prefixes")
		symptom := fs.String("symptom", "", "optional error symptom")
		recipe := fs.String("recipe", "", "command/environment recipe")
		retireWhen := fs.String("retire-when", "", "condition when note becomes obsolete")
		tracked := fs.Bool("tracked", false, "write into the configured tracked Markdown file")
		asJSON := fs.Bool("json", false, "emit JSON")
		if err := parseFlags(fs, rest); err != nil {
			return fail(err)
		}
		if !*tracked {
			if err := requireStore(fs, root); err != nil {
				return fail(err)
			}
		}
		storePath := resolveMethodStore(*root, *dbPath)
		entry := item.WorkingMethodEntry{
			MethodKey:  *key,
			Summary:    *summary,
			Commands:   splitCommaList(*commands),
			Paths:      splitCommaList(*paths),
			Symptom:    *symptom,
			Recipe:     *recipe,
			RetireWhen: *retireWhen,
		}
		m, err := workingmethods.RecordMethod(context.Background(), *root, storePath, entry, *tracked, time.Now().UTC())
		if err != nil {
			return fail(err)
		}
		if *asJSON {
			raw, _ := json.MarshalIndent(m, "", "  ")
			fmt.Println(string(raw))
			return record.ExitOK
		}
		fmt.Printf("recorded %s (%s, %s)\n", m.MethodKey, m.Origin, m.State)
		return record.ExitOK
	case "promote":
		fs := newFlagSet("method promote")
		root := fs.String("root", "", "repository root")
		dbPath := fs.String("store", "", "store path (default: <root>/.tillr/state.db)")
		asJSON := fs.Bool("json", false, "emit JSON")
		if err := parseFlags(fs, rest); err != nil {
			return fail(err)
		}
		if fs.NArg() != 1 {
			return fail(drain.Usagef("method promote requires <method_key>"))
		}
		storePath := resolveMethodStore(*root, *dbPath)
		file, err := workingmethods.PromoteMethod(context.Background(), *root, storePath, fs.Arg(0), time.Now().UTC())
		if err != nil {
			return fail(err)
		}
		if *asJSON {
			raw, _ := json.MarshalIndent(map[string]string{"method_key": fs.Arg(0), "file": file}, "", "  ")
			fmt.Println(string(raw))
			return record.ExitOK
		}
		fmt.Printf("promoted %s to %s\n", fs.Arg(0), file)
		return record.ExitOK
	case "retire":
		fs := newFlagSet("method retire")
		root := fs.String("root", "", "repository root")
		dbPath := fs.String("store", "", "store path (default: <root>/.tillr/state.db)")
		by := fs.String("by", "", "actor retiring the method")
		reason := fs.String("reason", "", "retirement reason")
		writeTracked := fs.Bool("write-tracked", false, "remove the section from the tracked Markdown file")
		asJSON := fs.Bool("json", false, "emit JSON")
		if err := parseFlags(fs, rest); err != nil {
			return fail(err)
		}
		if fs.NArg() != 1 {
			return fail(drain.Usagef("method retire requires <method_key>"))
		}
		storePath := resolveMethodStore(*root, *dbPath)
		if err := workingmethods.RetireMethod(context.Background(), *root, storePath, fs.Arg(0), *by, *reason, *writeTracked, time.Now().UTC()); err != nil {
			return fail(err)
		}
		if *asJSON {
			raw, _ := json.MarshalIndent(map[string]any{"method_key": fs.Arg(0), "retired": true, "write_tracked": *writeTracked}, "", "  ")
			fmt.Println(string(raw))
			return record.ExitOK
		}
		fmt.Printf("retired %s\n", fs.Arg(0))
		return record.ExitOK
	default:
		return fail(drain.Usagef("unknown method subcommand %q: expected list, record, promote, or retire", sub))
	}
}

func resolveMethodStore(root, explicit string) string {
	if explicit != "" {
		return explicit
	}
	if root != "" {
		return filepath.Join(root, ".tillr", "state.db")
	}
	return ""
}

func splitCommaList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	var out []string
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

type loopDispatchScopeSpec struct {
	clearAll   bool
	sources    []string
	setOnlyIDs bool
	onlyIDs    []string
	rules      *runtimeconfig.DispatchScopeRulesConfig
	resetRules bool
}

func parseLoopDispatchScopeSpec(raw string) (loopDispatchScopeSpec, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return loopDispatchScopeSpec{}, fmt.Errorf("empty spec (expected all, requests, interrupt, none, only:<id,...>, or sources:<door,...>)")
	}
	lower := strings.ToLower(trimmed)
	switch lower {
	case "all":
		return loopDispatchScopeSpec{clearAll: true}, nil
	case "requests":
		return loopDispatchScopeSpec{
			sources:    append([]string(nil), runtimeconfig.RequestIntakeSources...),
			resetRules: true,
		}, nil
	case "interrupt":
		return loopDispatchScopeSpec{
			sources:    append([]string(nil), runtimeconfig.InterruptIntakeSources...),
			resetRules: true,
		}, nil
	case "none":
		fl := false
		return loopDispatchScopeSpec{
			sources: []string{},
			rules: &runtimeconfig.DispatchScopeRulesConfig{
				SafetyRepairs: &fl,
				UpstreamDeps:  &fl,
				SplitChildren: &fl,
				Followups:     &fl,
			},
		}, nil
	}
	if strings.HasPrefix(lower, "only:") {
		ids := splitCommaList(trimmed[len("only:"):])
		if len(ids) == 0 {
			return loopDispatchScopeSpec{}, fmt.Errorf("only:<id,...> requires at least one item or alert triage ID")
		}
		fl := false
		return loopDispatchScopeSpec{
			sources:    []string{},
			setOnlyIDs: true,
			onlyIDs:    ids,
			rules: &runtimeconfig.DispatchScopeRulesConfig{
				SafetyRepairs: &fl,
				UpstreamDeps:  &fl,
				SplitChildren: &fl,
				Followups:     &fl,
			},
		}, nil
	}
	if strings.HasPrefix(lower, "sources:") {
		doors := splitCommaList(trimmed[len("sources:"):])
		if len(doors) == 0 {
			return loopDispatchScopeSpec{}, fmt.Errorf("sources:<door,...> requires at least one intake_source name or 'none'")
		}
		if len(doors) == 1 && strings.EqualFold(doors[0], "none") {
			fl := false
			return loopDispatchScopeSpec{
				sources: []string{},
				rules: &runtimeconfig.DispatchScopeRulesConfig{
					SafetyRepairs: &fl,
					UpstreamDeps:  &fl,
					SplitChildren: &fl,
					Followups:     &fl,
				},
			}, nil
		}
		for _, door := range doors {
			if strings.EqualFold(door, "none") {
				return loopDispatchScopeSpec{}, fmt.Errorf("'none' cannot be combined with other intake_source names")
			}
			if !definition.ValidIntakeSource(door) {
				return loopDispatchScopeSpec{}, fmt.Errorf("unknown intake_source %q", door)
			}
		}
		return loopDispatchScopeSpec{
			sources:    doors,
			resetRules: true,
		}, nil
	}
	return loopDispatchScopeSpec{}, fmt.Errorf("unknown spec %q (expected all, requests, interrupt, none, only:<id,...>, or sources:<door,...>)", trimmed)
}

func applyLoopDispatchScope(ctx context.Context, storePath string, spec loopDispatchScopeSpec, at time.Time) error {
	operator, err := user.Current()
	if err != nil {
		return err
	}
	actor := operator.Username
	if spec.clearAll {
		if _, err := runtimeconfig.Reset(ctx, storePath, runtimeconfig.Groups["dispatch"], actor, at, false); err != nil {
			return err
		}
		return nil
	}
	if spec.setOnlyIDs {
		if _, err := runtimeconfig.SetDispatchScopeUnpaused(ctx, storePath, spec.onlyIDs, actor, at, false); err != nil {
			return err
		}
		if _, err := runtimeconfig.Reset(ctx, storePath, []string{runtimeconfig.DispatchRoadmapFocus}, actor, at, false); err != nil {
			return err
		}
	}
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchIntakeSources, spec.sources, actor, at, false); err != nil {
		return err
	}
	if spec.rules != nil {
		if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchScopeRules, spec.rules, actor, at, false); err != nil {
			return err
		}
	} else if spec.resetRules {
		if _, err := runtimeconfig.Reset(ctx, storePath, []string{runtimeconfig.DispatchScopeRules}, actor, at, false); err != nil {
			return err
		}
	}
	return nil
}
