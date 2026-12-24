package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// runBacktestCommand parses `benchmark` and `benchmark-aggregate`, and their
// silent compatibility aliases `backtest` and `backtest-aggregate`. Exit codes
// match the other trace commands: 2 for usage, 1 for runtime failures.
func runBacktestCommand(cmd string, args []string, storePath, loopDir string) int {
	primary := cmd
	switch cmd {
	case "backtest":
		primary = "benchmark"
	case "backtest-aggregate":
		primary = "benchmark-aggregate"
	}
	fs := flag.NewFlagSet(primary, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fail := func(err error) int {
		fmt.Fprintf(os.Stderr, "tillr-trace: error: %v\n", err)
		return 1
	}
	if cmd == "benchmark-aggregate" || cmd == "backtest-aggregate" {
		return runBacktestAggregateCommand(fs, args, fail)
	}
	var (
		candidates, runs, items         multiFlag
		testGlobs, e2eGlobs             multiFlag
		o                               BacktestOpts
		since                           string
		timeout                         string
		out, jsonOut, sumOut, track2Out string
		crossGradeOut, loopCostOut      string
		crossGrade                      bool
		testCmd, compileCheckCmd        string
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
	fs.StringVar(&o.PPIShape, "ppi-shape", "", "tokenbadger --ppi-shape override (run|none, default: run)")
	fs.StringVar(&o.PPIShapeFile, "ppi-shape-file", "", "tokenbadger --ppi-shape-file path")
	fs.StringVar(&o.PPIAnchor, "ppi-anchor", "", "tokenbadger --ppi-anchor model")
	fs.StringVar(&o.CardVersion, "card-version", "", "tokenbadger --card-version override")
	fs.StringVar(&o.Gate, "gate", "none", "per-cell primary gate: none or tillr-gate")
	fs.BoolVar(&crossGrade, "cross-grade", false, "run Union-of-Tests Tier 1 + Tier 2 cross-grading over candidate diffs")
	fs.StringVar(&testCmd, "test-cmd", "", "test command for --cross-grade")
	fs.StringVar(&compileCheckCmd, "compile-check-cmd", "", "optional compile check command for --cross-grade")
	fs.Var(&testGlobs, "test-glob", "test file glob for --cross-grade (repeatable)")
	fs.Var(&e2eGlobs, "e2e-glob", "strict_e2e file glob for --cross-grade (repeatable)")
	fs.StringVar(&crossGradeOut, "cross-grade-out", "", "write Union-of-Tests cross-grade JSON here")
	fs.StringVar(&loopCostOut, "loop-cost-out", "", "write paired loop-cost JSON here")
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
		return dieUsage("benchmark requires at least one --candidate")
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
	if err := resolveGateFlag(o.Gate); err != nil {
		return dieUsage(err.Error())
	}
	if crossGrade && strings.TrimSpace(testCmd) == "" {
		return dieUsage("--cross-grade requires --test-cmd")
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
	if crossGrade && !o.DryRun {
		if err := writeBacktestCrossGrade(o, report, testCmd, compileCheckCmd, testGlobs, e2eGlobs, crossGradeOut); err != nil {
			return fail(err)
		}
	}
	if loopCostOut != "" && !o.DryRun {
		body, err := marshalBacktest(summarizePairedLoopCost(pairedEntriesFromCells(report.Cells)))
		if err != nil {
			return fail(err)
		}
		if err := os.WriteFile(loopCostOut, body, 0o644); err != nil {
			return fail(err)
		}
	}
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
	report.Candidates = summarizeBacktestCandidatesWithGroundTruth(backtestCandidatesOf(report.Cells), report.Cells, gt)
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
		return dieUsage("benchmark-aggregate requires one or more summary JSON paths")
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

func resolveGateFlag(gate string) error {
	switch strings.ToLower(strings.TrimSpace(gate)) {
	case "", "none", "tillr-gate":
		return nil
	default:
		return fmt.Errorf("unsupported --gate %q (want none or tillr-gate)", gate)
	}
}

func writeBacktestCrossGrade(o BacktestOpts, report BacktestReport, testCmd, compileCheckCmd string, testGlobs, e2eGlobs []string, outPath string) error {
	spec := CrossGradeTestSpec{
		TestGlobs:           testGlobs,
		E2EGlobs:            e2eGlobs,
		CompileCheckCommand: compileCheckCmd,
	}
	byCase := map[string][]CandidateDiffInput{}
	baseByCase := map[string]string{}
	for _, cell := range report.Cells {
		gatePassed := cell.Outcome.Status == "ok" && cell.Outcome.Verdict == "PASS"
		if cell.Gate != nil {
			gatePassed = gatePassed && cell.Gate.Passed
		}
		diffText := cell.GitDiff
		if cell.GitDiffFile != "" {
			if full, err := os.ReadFile(cell.GitDiffFile); err == nil {
				diffText = string(full)
			}
		}
		byCase[cell.Case.RunID] = append(byCase[cell.Case.RunID], CandidateDiffInput{
			CandidateID: cell.Candidate.Label,
			GatePassed:  gatePassed,
			DiffText:    diffText,
		})
		baseByCase[cell.Case.RunID] = cell.Case.BaseSHA
	}
	var results []CrossGradeResult
	for runID, inputs := range byCase {
		p := planCrossGrade(runID, spec, inputs)
		res, err := runCrossGrade(context.Background(), CrossGradeConfig{
			Repo:        o.Repo,
			BaseSHA:     baseByCase[runID],
			TestCommand: testCmd,
			Tests:       spec,
			WorkDir:     filepath.Join(o.WorkRoot, "crossgrade", runID),
			Timeout:     o.Timeout,
		}, p, nil)
		if err != nil {
			return err
		}
		results = append(results, res)
	}
	if outPath == "" {
		outPath = filepath.Join(o.WorkRoot, "cross-grade.json")
	}
	body, err := marshalBacktest(results)
	if err != nil {
		return err
	}
	return os.WriteFile(outPath, body, 0o644)
}
