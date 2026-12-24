package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr/discovery"
)

const mainUsage = `usage: tillr-trace [-h] [--trace-root TRACE_ROOT] [--store STORE] [--loop-dir LOOP_DIR]
                   {tick,audit,run,cost,discrepancies,refusals,slow,cpu,eval-mine,eval-run,eval-diff,benchmark,benchmark-aggregate,yardstick} ...

Answers over recorded run artifacts, read on demand. Never a source of truth,
and keeps nothing: every command reads the artifacts it needs and writes no file.

positional arguments:
  {tick,audit,run,cost,discrepancies,refusals,slow,cpu,eval-mine,eval-run,eval-diff,benchmark,benchmark-aggregate,yardstick}
    tick                one tick, in order
    audit               one run: asked, ran, changed, cost
    run                 one run's row, events and claims, as JSON (what tillr-view reads)
    cost                per lane, per model, per route
    discrepancies       claims the record does not support
    refusals            lane-shim refusals per (tool, rule) and every recorded bypass
    slow                phase- and check-level slowness profile (single run or rolling aggregate)
    cpu                 pre-gate vs. post-gate and per-lane CPU summaries
    eval-mine           mine a replayable task corpus from the store (read-only)
    eval-run            replay a corpus in isolated worktrees and write a provenance manifest
    eval-diff           compare two evaluation manifests
    benchmark           replay recorded nodes against candidate models, read-only over the store
    benchmark-aggregate combine sanitized benchmark summaries from several repos into one decision report
    yardstick           validate and score a Yardstick v1 paired-comparison case JSON

options:
  -h, --help            show this help message and exit
  --trace-root TRACE_ROOT
                        where the recorder's runs/<run-id>/ directories are (default: $TILLR_TRACE_ROOT or the state home)
  --store STORE
  --loop-dir LOOP_DIR   the drain's per-run record directory (default: the store's sibling loop)
`

func runsHelp() string {
	return fmt.Sprintf(
		"read the N most recent runs, by the store's start time (default %d; 0 reads every run, which parses every recorded artifact and takes minutes on a large corpus)",
		DefaultRuns,
	)
}

func subHelp(cmd string) string {
	switch cmd {
	case "tick":
		return "usage: tillr-trace tick [-h] [--last] [tick_id]\n\noptions:\n  -h, --help  show this help message and exit\n  --last      the tick named by the most recent run that names one\n"
	case "audit":
		return "usage: tillr-trace audit [-h] run_id\n\noptions:\n  -h, --help  show this help message and exit\n"
	case "run":
		return "usage: tillr-trace run [-h] [--json] run_id\n\nPrints the run as one JSON document, including shim_refusals and shim_bypasses read from the run's shim-refusals.jsonl.\n\noptions:\n  -h, --help  show this help message and exit\n  --json      accepted for symmetry; the run document is always JSON\n"
	case "refusals":
		return fmt.Sprintf("usage: tillr-trace refusals [-h] [--runs N] [--loop-dir LOOP_DIR] [--json]\n\nScans <loop-dir>/run-*/shim-refusals.jsonl on demand and reports refusal counts per (tool, rule) and every shim.bypass with its reason. Writes nothing.\n\noptions:\n  -h, --help           show this help message and exit\n  --runs N             %s\n  --loop-dir LOOP_DIR  the drain's per-run record directory (default: the store's sibling loop)\n  --json               print JSON instead of text\n", runsHelp())
	case "cost":
		return fmt.Sprintf("usage: tillr-trace cost [-h] [--runs N]\n\noptions:\n  -h, --help  show this help message and exit\n  --runs N    %s\n", runsHelp())
	case "discrepancies":
		return fmt.Sprintf("usage: tillr-trace discrepancies [-h] [--since SINCE] [--all] [--runs N]\n\noptions:\n  -h, --help     show this help message and exit\n  --since SINCE  only claims of runs that finished at or after this UTC time (ISO 8601, e.g. 2026-11-18T00:00:00Z)\n  --all          include unverified rows\n  --runs N       %s\n", runsHelp())
	case "slow":
		return fmt.Sprintf("usage: tillr-trace slow [-h] [--runs N] [--check CHECK_ID] [--json] [run_id]\n\nJoins steps.jsonl, gate.timing.jsonl, gate.verdict.json, gate.slowness-profile.json, and proc-exec.jsonl read-only. Writes nothing.\n\noptions:\n  -h, --help          show this help message and exit\n  --runs N            %s\n  --check CHECK_ID    filter gate checks to CHECK_ID\n  --json              print compact JSON instead of a text table\n", runsHelp())
	case "cpu":
		return "usage: tillr-trace cpu [-h] [--runs N] [--since SINCE] [--json]\n\nSummarizes pre-gate vs. post-gate CPU totals/ratios and per-lane activity-category CPU breakdowns from the store and loop artifacts.\n\noptions:\n  -h, --help       show this help message and exit\n  --runs N         limit run-scoped events to the N most recent runs (default 0 = all)\n  --since SINCE    only events at or after this UTC time (ISO 8601, e.g. 2026-12-03T00:00:00Z)\n  --json           print compact JSON instead of a text table\n"
	case "eval-mine":
		return "usage: tillr-trace eval-mine [--seat SEAT]... [--limit N] [--out FILE]\n\nSelects completed runs of the build, classify, review and triage seats (or the --seat values) from the store, read-only, each with its original base_sha, brief and baseline metrics. Output is deterministic: tasks are ordered by run id and carry a corpus_sha.\n"
	case "eval-run":
		return "usage: tillr-trace eval-run --corpus FILE --config NAME --out DIR --agent-cmd CMD [--repo DIR] [--provider P] [--model M] [--effort E] [--policy FILE] [--context-dag SHA] [--compaction-mode MODE] [--brief-template FILE] [--briefing FILE]... [--skill-dir DIR]... [--cache-state S] [--timeout D]\n\nOperator-invoked. Replays each task in a detached git worktree at its base_sha, runs CMD there (env EVAL_PROMPT_FILE, EVAL_WORKTREE, EVAL_METRICS_FILE, EVAL_TASK_ID, EVAL_SEAT, EVAL_CONFIG, EVAL_MODEL, EVAL_PROVIDER, EVAL_EFFORT, EVAL_CONTEXT_DAG, EVAL_COMPACTION_MODE), and writes DIR/manifest.json with the provenance. CMD may write EVAL_METRICS_FILE as JSON (turns, search_calls, bash_calls, tokens, cost_usd, outcome); wall time is always measured.\n"
	case "eval-diff":
		return "usage: tillr-trace eval-diff MANIFEST_A MANIFEST_B\n\nPrints provenance differences, per-task and aggregate deltas (b minus a) of turns, search/bash calls, wall time, tokens, cost and outcome. A directory argument means its manifest.json.\n"
	case "benchmark", "backtest":
		return "usage: tillr-trace benchmark [-h] --candidate SPEC... [--seat SEAT] [--node NODE] [--run RUN]... [--item ITEM]... [--limit N] [--balanced] [--since RFC3339] [--repo DIR] [--concurrency N] [--timeout D] [--work-root DIR] [--dry-run] [--repo-tag TAG] [--accounting MODE] [--ppi-shape SHAPE] [--ppi-shape-file FILE] [--ppi-anchor MODEL] [--card-version VER] [--gate MODE] [--cross-grade] [--test-cmd CMD] [--compile-check-cmd CMD] [--test-glob GLOB]... [--e2e-glob GLOB]... [--cross-grade-out FILE] [--loop-cost-out FILE] [--summary-out FILE] [--out FILE] [--json-out FILE] [--track2-out FILE] [--adjudicate DIR --adjudicator SPEC]\n\nReplays the recorded brief of each completed node of the seat against every candidate, in detached worktrees at the historical replay commit (the candidate for review/verify), and scores each candidate against the recorded RESULT footer. Opens the store read-only and never writes the checkout or the store. Default work root is under $YOLO_DURABLE_DIR, else a temp dir; each worktree is removed after its cell. --summary-out writes the sanitized summary (no paths, SHAs, ids or brief text) for benchmark-aggregate.\n"
	case "benchmark-aggregate", "backtest-aggregate":
		return "usage: tillr-trace benchmark-aggregate [-h] [--json] [--out FILE] SUMMARY...\n\nCombines one or more summary JSON files from benchmark --summary-out, one per repo, for the same seat and node. Prints weighted overall totals per candidate and a per-repo breakdown, as Markdown, or as JSON with --json. Refuses summaries of a different seat or node and repeated repo tags.\n"
	case "yardstick":
		return "usage: tillr-trace yardstick [-h] [--out FILE] CASE_JSON\n\nValidates one Yardstick v1 paired-comparison case JSON (or '-' for stdin) and emits canonical v1 comparison result JSON.\n"
	default:
		return mainUsage
	}
}

func dieUsage(msg string) int {
	fmt.Fprintf(os.Stderr, "tillr-trace: error: %s\n", msg)
	return 2
}

func splitFlagEq(arg string) (string, string, bool) {
	if strings.HasPrefix(arg, "--") {
		if idx := strings.IndexByte(arg, '='); idx != -1 {
			return arg[:idx], arg[idx+1:], true
		}
	}
	return arg, "", false
}

func runCLI(args []string) int {
	if handled, code := discovery.HandleMeta(args, os.Stdout, os.Stderr, tillrTraceSchema); handled {
		return code
	}
	traceRoot := traceRootDefault()
	storePath := ".tillr/state.db"
	loopDir := ""

	i := 0
	for i < len(args) {
		arg := args[i]
		if arg == "-h" || arg == "--help" {
			fmt.Print(mainUsage)
			return 0
		}
		if !strings.HasPrefix(arg, "-") {
			break
		}
		name, val, hasEq := splitFlagEq(arg)
		needVal := func() (string, bool) {
			if hasEq {
				return val, true
			}
			if i+1 >= len(args) {
				return "", false
			}
			i++
			return args[i], true
		}
		switch name {
		case "--trace-root":
			v, ok := needVal()
			if !ok {
				return dieUsage("argument --trace-root: expected one argument")
			}
			traceRoot = v
		case "--store":
			v, ok := needVal()
			if !ok {
				return dieUsage("argument --store: expected one argument")
			}
			storePath = v
		case "--loop-dir":
			v, ok := needVal()
			if !ok {
				return dieUsage("argument --loop-dir: expected one argument")
			}
			loopDir = v
		default:
			return dieUsage(fmt.Sprintf("unrecognized arguments: %s", arg))
		}
		i++
	}

	if i >= len(args) {
		return dieUsage("the following arguments are required: command")
	}

	cmd := args[i]
	rest := args[i+1:]

	switch cmd {
	case "eval-mine", "eval-run", "eval-diff", "benchmark", "benchmark-aggregate", "backtest", "backtest-aggregate", "yardstick":
		for _, a := range rest {
			if a == "-h" || a == "--help" {
				fmt.Print(subHelp(cmd))
				return 0
			}
		}
		if cmd == "eval-mine" || cmd == "eval-run" || cmd == "eval-diff" {
			return runEvalCommand(cmd, rest, storePath, loopDir)
		}
		if cmd == "yardstick" {
			return runYardstickCommand(rest)
		}
		return runBacktestCommand(cmd, rest, storePath, loopDir)
	case "tick", "audit", "run", "cost", "discrepancies", "refusals", "slow", "cpu":
	default:
		return dieUsage(fmt.Sprintf("argument command: invalid choice: '%s' (choose from 'tick', 'audit', 'run', 'cost', 'discrepancies', 'refusals', 'slow', 'cpu', 'eval-mine', 'eval-run', 'eval-diff', 'benchmark', 'benchmark-aggregate', 'yardstick')", cmd))
	}

	// Parse subcommand arguments.
	var (
		tickLast  bool
		tickID    string
		runID     string
		runsN     = DefaultRuns
		since     string
		allClaims bool
		asJSON    bool
		checkID   string
	)

	if cmd == "cpu" {
		runsN = 0
	}

	var pos []string
	for j := 0; j < len(rest); j++ {
		arg := rest[j]
		if arg == "-h" || arg == "--help" {
			fmt.Print(subHelp(cmd))
			return 0
		}
		if !strings.HasPrefix(arg, "-") {
			pos = append(pos, arg)
			continue
		}
		name, val, hasEq := splitFlagEq(arg)
		needVal := func(flagName string) (string, bool) {
			if hasEq {
				return val, true
			}
			if j+1 >= len(rest) {
				return "", false
			}
			j++
			return rest[j], true
		}
		switch cmd {
		case "tick":
			if name == "--last" && !hasEq {
				tickLast = true
			} else {
				return dieUsage(fmt.Sprintf("unrecognized arguments: %s", arg))
			}
		case "run":
			if name == "--json" && !hasEq {
				asJSON = true
			} else {
				return dieUsage(fmt.Sprintf("unrecognized arguments: %s", arg))
			}
		case "refusals":
			switch name {
			case "--json":
				if hasEq {
					return dieUsage(fmt.Sprintf("unrecognized arguments: %s", arg))
				}
				asJSON = true
			case "--loop-dir":
				v, ok := needVal("--loop-dir")
				if !ok {
					return dieUsage("argument --loop-dir: expected one argument")
				}
				loopDir = v
			case "--runs":
				v, ok := needVal("--runs")
				if !ok {
					return dieUsage("argument --runs: expected one argument")
				}
				n, err := strconv.Atoi(v)
				if err != nil {
					return dieUsage(fmt.Sprintf("argument --runs: invalid int value: '%s'", v))
				}
				runsN = n
			default:
				return dieUsage(fmt.Sprintf("unrecognized arguments: %s", arg))
			}
		case "cost":
			if name == "--runs" {
				v, ok := needVal("--runs")
				if !ok {
					return dieUsage("argument --runs: expected one argument")
				}
				n, err := strconv.Atoi(v)
				if err != nil {
					return dieUsage(fmt.Sprintf("argument --runs: invalid int value: '%s'", v))
				}
				runsN = n
			} else {
				return dieUsage(fmt.Sprintf("unrecognized arguments: %s", arg))
			}
		case "discrepancies":
			switch name {
			case "--since":
				v, ok := needVal("--since")
				if !ok {
					return dieUsage("argument --since: expected one argument")
				}
				since = v
			case "--all":
				if hasEq {
					return dieUsage(fmt.Sprintf("unrecognized arguments: %s", arg))
				}
				allClaims = true
			case "--runs":
				v, ok := needVal("--runs")
				if !ok {
					return dieUsage("argument --runs: expected one argument")
				}
				n, err := strconv.Atoi(v)
				if err != nil {
					return dieUsage(fmt.Sprintf("argument --runs: invalid int value: '%s'", v))
				}
				runsN = n
			default:
				return dieUsage(fmt.Sprintf("unrecognized arguments: %s", arg))
			}
		case "slow":
			switch name {
			case "--json":
				if hasEq {
					return dieUsage(fmt.Sprintf("unrecognized arguments: %s", arg))
				}
				asJSON = true
			case "--runs":
				v, ok := needVal("--runs")
				if !ok {
					return dieUsage("argument --runs: expected one argument")
				}
				n, err := strconv.Atoi(v)
				if err != nil || n < 0 {
					return dieUsage(fmt.Sprintf("argument --runs: invalid non-negative int value: '%s'", v))
				}
				runsN = n
			case "--check":
				v, ok := needVal("--check")
				if !ok {
					return dieUsage("argument --check: expected one argument")
				}
				checkID = v
			default:
				return dieUsage(fmt.Sprintf("unrecognized arguments: %s", arg))
			}
		case "cpu":
			switch name {
			case "--json":
				if hasEq {
					return dieUsage(fmt.Sprintf("unrecognized arguments: %s", arg))
				}
				asJSON = true
			case "--since":
				v, ok := needVal("--since")
				if !ok {
					return dieUsage("argument --since: expected one argument")
				}
				since = v
			case "--runs":
				v, ok := needVal("--runs")
				if !ok {
					return dieUsage("argument --runs: expected one argument")
				}
				n, err := strconv.Atoi(v)
				if err != nil || n < 0 {
					return dieUsage(fmt.Sprintf("argument --runs: invalid non-negative int value: '%s'", v))
				}
				runsN = n
			default:
				return dieUsage(fmt.Sprintf("unrecognized arguments: %s", arg))
			}
		default:
			return dieUsage(fmt.Sprintf("unrecognized arguments: %s", arg))
		}
	}

	switch cmd {
	case "tick":
		if len(pos) > 1 {
			return dieUsage(fmt.Sprintf("unrecognized arguments: %s", strings.Join(pos[1:], " ")))
		}
		if len(pos) == 1 {
			tickID = pos[0]
		}
	case "audit", "run":
		if len(pos) == 0 {
			return dieUsage("the following arguments are required: run_id")
		}
		if len(pos) > 1 {
			return dieUsage(fmt.Sprintf("unrecognized arguments: %s", strings.Join(pos[1:], " ")))
		}
		runID = pos[0]
	case "slow":
		if len(pos) > 1 {
			return dieUsage(fmt.Sprintf("unrecognized arguments: %s", strings.Join(pos[1:], " ")))
		}
		if len(pos) == 1 {
			runID = pos[0]
		}
	case "cost", "discrepancies", "refusals", "cpu":
		if len(pos) > 0 {
			return dieUsage(fmt.Sprintf("unrecognized arguments: %s", strings.Join(pos, " ")))
		}
	}

	_ = asJSON
	if cmd == "refusals" {
		dir := loopDir
		if dir == "" {
			dir = filepath.Join(filepath.Dir(storePath), "loop")
		}
		report := qRefusals(dir, runsN)
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(report); err != nil {
				fmt.Fprintf(os.Stderr, "tillr-trace: error: %v\n", err)
				return 1
			}
		} else {
			fmt.Println(renderRefusals(report))
		}
		return 0
	}
	if cmd == "cpu" {
		report, err := qCPU(storePath, loopDir, runsN, since)
		if err != nil {
			fmt.Fprintf(os.Stderr, "tillr-trace: error: %v\n", err)
			return 1
		}
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(report); err != nil {
				fmt.Fprintf(os.Stderr, "tillr-trace: error: %v\n", err)
				return 1
			}
		} else {
			fmt.Println(renderCPU(report))
		}
		return 0
	}

	corpus, err := newCorpus(traceRoot, storePath, loopDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-trace: error: %v\n", err)
		return 1
	}
	defer corpus.Close()

	fail := func(err error) int {
		fmt.Fprintf(os.Stderr, "tillr-trace: error: %v\n", err)
		return 1
	}

	switch cmd {
	case "tick":
		_ = tickLast
		if _, err := corpus.runIDs(0); err != nil {
			return fail(err)
		}
		if err := corpus.load(nil, nil, false); err != nil {
			return fail(err)
		}
		fmt.Println(renderTick(qTick(corpus.DB, tickID)))
	case "audit":
		known, err := corpus.known(runID)
		if err != nil {
			return fail(err)
		}
		if known {
			if err := corpus.load([]string{runID}, nil, true); err != nil {
				return fail(err)
			}
		}
		audit := renderAudit(qAudit(corpus.DB, runID))
		if refs, byps := runShimRecords(runID, corpus.runDirs()[runID]); len(refs)+len(byps) > 0 {
			audit += "\n" + strings.Join(renderShimLines(refs, byps), "\n")
		}
		fmt.Println(audit)
	case "run":
		known, err := corpus.known(runID)
		if err != nil {
			return fail(err)
		}
		if known {
			if err := corpus.load([]string{runID}, nil, true); err != nil {
				return fail(err)
			}
		}
		doc := qRun(corpus.DB, runID)
		doc.ShimRefusals, doc.ShimBypasses = runShimRecords(runID, corpus.runDirs()[runID])
		if err := writeRun(doc, os.Stdout); err != nil {
			return fail(err)
		}
	case "cost":
		runIDs, err := corpus.runIDs(runsN)
		if err != nil {
			return fail(err)
		}
		if err := corpus.load(runIDs, map[string]bool{"llm.turn": true}, false); err != nil {
			return fail(err)
		}
		fmt.Println(renderCost(qCost(corpus.DB)))
	case "discrepancies":
		runIDs, err := corpus.runIDs(runsN)
		if err != nil {
			return fail(err)
		}
		if err := corpus.load(runIDs, map[string]bool{}, true); err != nil {
			return fail(err)
		}
		fmt.Println(renderDiscrepancies(qDiscrepancies(corpus.DB, since, allClaims), allClaims))
	case "slow":
		if runID != "" {
			report, err := qSlowRun(corpus, runID, checkID)
			if err != nil {
				return fail(err)
			}
			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetEscapeHTML(false)
				if err := enc.Encode(report); err != nil {
					return fail(err)
				}
			} else {
				fmt.Println(renderSlowRun(report))
			}
		} else {
			report, err := qSlowAggregate(corpus, runsN, checkID)
			if err != nil {
				return fail(err)
			}
			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetEscapeHTML(false)
				if err := enc.Encode(report); err != nil {
					return fail(err)
				}
			} else {
				fmt.Println(renderSlowAggregate(report))
			}
		}
	}
	return 0
}

func main() {
	os.Exit(runCLI(os.Args[1:]))
}
