package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// runBacktestCommand parses `backtest` and `backtest-aggregate`. Exit codes
// match the other trace commands: 2 for usage, 1 for runtime failures.
func runBacktestCommand(cmd string, args []string, storePath, loopDir string) int {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fail := func(err error) int {
		fmt.Fprintf(os.Stderr, "tillr-trace: error: %v\n", err)
		return 1
	}
	if cmd == "backtest-aggregate" {
		return runBacktestAggregateCommand(fs, args, fail)
	}
	var (
		candidates, runs, items         multiFlag
		o                               BacktestOpts
		since                           string
		timeout                         string
		out, jsonOut, sumOut, track2Out string
		rerunDir                        string
		adjudicateDir, adjudicatorSpec  string
	)
	fs.Var(&candidates, "candidate", "candidate model as [label=]provider/model[:thinking] (repeatable, required unless --rerun-timeouts)")
	fs.StringVar(&o.Seat, "seat", "", "seat whose completed nodes are replayed")
	fs.StringVar(&o.Node, "node", "", "workflow node to replay (default: any node of the seat)")
	fs.Var(&runs, "run", "replay only this run id (repeatable)")
	fs.Var(&items, "item", "replay only runs of this item id (repeatable)")
	fs.IntVar(&o.Limit, "limit", 0, "keep at most N cases (0 keeps all)")
	fs.BoolVar(&o.Balanced, "balanced", false, "interleave baseline-PASS and baseline-FAIL cases under --limit")
	fs.StringVar(&since, "since", "", "only runs started at or after this UTC time (RFC 3339)")
	fs.StringVar(&o.Repo, "repo", ".", "repository whose base_sha commits are checked out as shallow isolated checkouts")
	fs.IntVar(&o.Concurrency, "concurrency", 1, "candidate cells run at once")
	fs.StringVar(&timeout, "timeout", "10m", "per-cell timeout (Go duration)")
	fs.StringVar(&o.WorkRoot, "work-root", "", "directory for checkouts, prompts, artifacts and report.json (default: under $YOLO_DURABLE_DIR, else a temp dir)")
	fs.BoolVar(&o.DryRun, "dry-run", false, "select the cohort and print it; run no candidate")
	fs.StringVar(&o.RepoTag, "repo-tag", "", "opaque label for this repository in --summary-out (required with --summary-out)")
	fs.StringVar(&o.AccountingMode, "accounting", "auto", "telemetry accounting mode: auto, tokenbadger, or basic")
	fs.StringVar(&o.MPIProfile, "mpi-profile", "", "tokenbadger --mpi-profile override (default: designer for design/review, workhorse otherwise)")
	fs.StringVar(&sumOut, "summary-out", "", "write the sanitized summary JSON here")
	fs.StringVar(&out, "out", "", "write the Markdown report here instead of stdout")
	fs.StringVar(&jsonOut, "json-out", "", "write the JSON report here")
	fs.StringVar(&track2Out, "track2-out", "", "write the Track 2 (plan) blind dossiers, deterministic guardrails and scores here as JSON")
	fs.StringVar(&rerunDir, "rerun-timeouts", "", "cohort directory from an earlier run: replay only its timeout and error cells and splice them back")
	fs.StringVar(&adjudicateDir, "adjudicate", "", "cohort directory from an earlier run: classify its cases into ground-truth.json once, keep human overrides, and rescore it")
	fs.StringVar(&adjudicatorSpec, "adjudicator", "", "model that classes contested cases as [label=]provider/model[:thinking]; needed only for cases not yet in ground-truth.json")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		return dieUsage(fmt.Sprintf("unrecognized arguments: %s", strings.Join(fs.Args(), " ")))
	}
	if adjudicateDir != "" {
		if rerunDir != "" || len(candidates) > 0 || len(runs) > 0 || len(items) > 0 || o.Seat != "" ||
			o.Node != "" || o.Limit > 0 || o.Balanced || since != "" || o.DryRun {
			return dieUsage("--adjudicate takes its cohort and candidates from the directory; drop the selection flags")
		}
	} else if adjudicatorSpec != "" {
		return dieUsage("--adjudicator is only used with --adjudicate")
	}
	if rerunDir != "" && (len(candidates) > 0 || len(runs) > 0 || len(items) > 0 || o.Seat != "" ||
		o.Node != "" || o.Limit > 0 || o.Balanced || since != "" || o.DryRun) {
		return dieUsage("--rerun-timeouts takes its cohort and candidates from the directory; drop the selection flags")
	}
	if rerunDir == "" && adjudicateDir == "" && len(candidates) == 0 {
		return dieUsage("backtest requires at least one --candidate")
	}
	if sumOut != "" && o.RepoTag == "" {
		return dieUsage("--summary-out requires --repo-tag")
	}
	if o.Limit < 0 || o.Concurrency < 1 {
		return dieUsage("--limit must be 0 or more and --concurrency 1 or more")
	}
	d, err := time.ParseDuration(timeout)
	if err != nil || d <= 0 {
		return dieUsage(fmt.Sprintf("--timeout %q is not a positive Go duration", timeout))
	}
	o.Timeout = d
	if since != "" {
		t, err := time.Parse(time.RFC3339, since)
		if err != nil {
			return dieUsage(fmt.Sprintf("--since %q is not RFC 3339", since))
		}
		o.Since = t
	}
	for _, spec := range candidates {
		c, err := parseBacktestCandidate(spec)
		if err != nil {
			return dieUsage(err.Error())
		}
		o.Candidates = append(o.Candidates, c)
	}
	o.Now = time.Now()
	if _, err := resolveAccountingProvider(o.AccountingMode, nil); err != nil {
		return dieUsage(err.Error())
	}
	bin := os.Getenv("PI_HARNESS_BIN")
	runner := MultiHarnessRunner{Bins: map[string]string{"pi": bin}}
	if adjudicateDir != "" {
		return runBacktestAdjudicate(o, adjudicateDir, adjudicatorSpec, bin, jsonOut, sumOut, track2Out, out, fail)
	}
	if rerunDir != "" {
		report, err := loadBacktestReport(rerunDir)
		if err != nil {
			return fail(err)
		}
		o.WorkRoot = rerunDir
		report = rerunBacktestReport(o, runner, report)
		return emitBacktestReport(o, report, jsonOut, sumOut, track2Out, out, fail)
	}
	o.Runs, o.Items = runs, items
	o.StorePath = storePath
	o.LoopDir = loopDir
	if o.LoopDir == "" {
		o.LoopDir = filepath.Join(filepath.Dir(storePath), "loop")
	}
	if o.WorkRoot == "" {
		base := os.Getenv("YOLO_DURABLE_DIR")
		if base != "" {
			base = filepath.Join(base, "tillr-backtest")
			if err := os.MkdirAll(base, 0o755); err != nil {
				return fail(err)
			}
		}
		o.WorkRoot, err = os.MkdirTemp(base, "backtest-"+o.Now.UTC().Format("20060102T150405Z")+"-")
		if err != nil {
			return fail(err)
		}
	} else if err := os.MkdirAll(o.WorkRoot, 0o755); err != nil {
		return fail(err)
	}
	cases, skipped, err := selectBacktestCohort(o)
	if err != nil {
		return fail(err)
	}
	var cells []BacktestCell
	if !o.DryRun {
		cells = runBacktestCells(o, runner, cases)
	}
	report := buildBacktestReport(o, cases, skipped, cells)
	return emitBacktestReport(o, report, jsonOut, sumOut, track2Out, out, fail)
}

// runBacktestAdjudicate classes the cohort in dir into its ground-truth.json and
// writes the rescored report. The ground truth is saved even when an adjudicator
// call fails, so a rerun does not classify the finished cases again.
func runBacktestAdjudicate(o BacktestOpts, dir, spec, bin, jsonOut, sumOut, track2Out, out string, fail func(error) int) int {
	report, err := loadBacktestReport(dir)
	if err != nil {
		return fail(err)
	}
	gt, err := loadBacktestGroundTruth(dir)
	if err != nil {
		return fail(err)
	}
	var adj Adjudicator
	if spec != "" {
		c, err := parseBacktestCandidate(spec)
		if err != nil {
			return dieUsage(err.Error())
		}
		adj = PiAdjudicator{Bin: bin, Model: c, Repo: o.Repo}
		gt.Adjudicator = spec
	}
	o.WorkRoot = dir
	adjErr := adjudicateBacktestCohort(adj, o.Timeout, report, &gt)
	if err := writeBacktestGroundTruth(dir, gt); err != nil {
		return fail(err)
	}
	if adjErr != nil {
		return fail(adjErr)
	}
	return emitBacktestReport(o, report, jsonOut, sumOut, track2Out, out, fail)
}

// emitBacktestReport scores the report against the ground truth in its work root
// (none, when the file is absent), then writes the cohort report into that root,
// then the optional JSON, summary, Track 2 and Markdown outputs.
func emitBacktestReport(o BacktestOpts, report BacktestReport, jsonOut, sumOut, track2Out, out string, fail func(error) int) int {
	gt, err := loadBacktestGroundTruth(o.WorkRoot)
	if err != nil {
		return fail(err)
	}
	report.Candidates = summarizeBacktestCandidates(backtestCandidatesOf(report.Cells), report.Cells, gt.truthByCase())
	body, err := marshalBacktest(report)
	if err != nil {
		return fail(err)
	}
	if err := os.WriteFile(filepath.Join(o.WorkRoot, backtestReportFile), body, 0o644); err != nil {
		return fail(err)
	}
	if jsonOut != "" {
		if err := os.WriteFile(jsonOut, body, 0o644); err != nil {
			return fail(err)
		}
	}
	if sumOut != "" {
		body, err := marshalBacktest(buildBacktestSummary(o, report))
		if err != nil {
			return fail(err)
		}
		if err := os.WriteFile(sumOut, body, 0o644); err != nil {
			return fail(err)
		}
	}
	if track2Out != "" {
		rep, err := buildTrack2Report(o.Repo, report.Cells)
		if err != nil {
			return fail(err)
		}
		body, err := marshalBacktest(rep)
		if err != nil {
			return fail(err)
		}
		if err := os.WriteFile(track2Out, body, 0o644); err != nil {
			return fail(err)
		}
	}
	if err := writeBacktestOutput(out, []byte(renderBacktestReport(report))); err != nil {
		return fail(err)
	}
	return 0
}

func runBacktestAggregateCommand(fs *flag.FlagSet, args []string, fail func(error) int) int {
	var out string
	asJSON := fs.Bool("json", false, "write the aggregate as JSON instead of Markdown")
	fs.StringVar(&out, "out", "", "write the report here instead of stdout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() == 0 {
		return dieUsage("backtest-aggregate requires one or more summary JSON paths")
	}
	var sums []BacktestSummary
	for _, path := range fs.Args() {
		s, err := readBacktestSummary(path)
		if err != nil {
			return fail(err)
		}
		sums = append(sums, s)
	}
	agg, err := buildBacktestAggregate(sums)
	if err != nil {
		return fail(err)
	}
	body := []byte(renderBacktestAggregate(agg))
	if *asJSON {
		body, err = marshalBacktest(agg)
		if err != nil {
			return fail(err)
		}
	}
	if err := writeBacktestOutput(out, body); err != nil {
		return fail(err)
	}
	return 0
}
