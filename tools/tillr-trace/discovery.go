package main

import (
	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/discovery"
)

func tillrTraceSchema() discovery.Schema {
	return discovery.Schema{
		SchemaVersion:        discovery.SchemaVersion,
		Name:                 "tillr-trace",
		Version:              buildstamp.Read().String(),
		Description:          "Read-only answers over recorded tillr run artifacts",
		ReservedMetaCommands: []string{discovery.MetaSchema},
		Commands: []discovery.Command{
			{
				Name:    "tick",
				Group:   "Inspect",
				Short:   "Inspect one drain tick, in order",
				Usage:   "tillr-trace tick [--last] [tick_id]",
				Example: "tillr-trace tick --last",
			},
			{
				Name:    "audit",
				Group:   "Inspect",
				Short:   "Summarize one run: asked, ran, changed, cost",
				Usage:   "tillr-trace audit <run_id>",
				Example: "tillr-trace audit run-123",
			},
			{
				Name:    "run",
				Group:   "Inspect",
				Short:   "Print one run's row, events, claims, and shim refusals as JSON",
				Usage:   "tillr-trace run [--json] <run_id>",
				Example: "tillr-trace run run-123",
			},
			{
				Name:    "cost",
				Group:   "Aggregate",
				Short:   "Summarize cost per lane, per model, and per route",
				Usage:   "tillr-trace cost [--runs N]",
				Example: "tillr-trace cost --runs 50",
			},
			{
				Name:    "discrepancies",
				Group:   "Aggregate",
				Short:   "Report claims the recorded artifacts do not support",
				Usage:   "tillr-trace discrepancies [--since RFC3339] [--all] [--runs N]",
				Example: "tillr-trace discrepancies --runs 50",
			},
			{
				Name:    "refusals",
				Group:   "Aggregate",
				Short:   "Report lane-shim refusals per (tool, rule) and recorded bypasses",
				Usage:   "tillr-trace refusals [--runs N] [--loop-dir DIR] [--json]",
				Example: "tillr-trace refusals --runs 50 --json",
			},
			{
				Name:    "slow",
				Group:   "Profile",
				Short:   "Show phase- and check-level slowness profile",
				Usage:   "tillr-trace slow [--runs N] [--check CHECK_ID] [--json] [run_id]",
				Example: "tillr-trace slow --runs 20 --json",
			},
			{
				Name:    "cpu",
				Group:   "Profile",
				Short:   "Summarize pre-gate vs. post-gate and per-lane CPU usage",
				Usage:   "tillr-trace cpu [--runs N] [--since RFC3339] [--json]",
				Example: "tillr-trace cpu --runs 50 --json",
			},
			{
				Name:    "eval-mine",
				Group:   "Evaluate",
				Short:   "Mine a replayable task corpus from past runs, read-only",
				Usage:   "tillr-trace eval-mine [--seat SEAT]... [--limit N] [--out FILE]",
				Example: "tillr-trace eval-mine --limit 20 --out corpus.json",
			},
			{
				Name:    "eval-run",
				Group:   "Evaluate",
				Short:   "Replay a corpus in isolated worktrees and write a provenance manifest",
				Usage:   "tillr-trace eval-run --corpus FILE --config NAME --out DIR --agent-cmd CMD [--compaction-mode MODE] [--brief-template FILE]",
				Example: "tillr-trace eval-run --corpus corpus.json --config baseline --out evals/base --agent-cmd ./replay.sh",
			},
			{
				Name:    "eval-diff",
				Group:   "Evaluate",
				Short:   "Compare two evaluation manifests",
				Usage:   "tillr-trace eval-diff MANIFEST_A MANIFEST_B",
				Example: "tillr-trace eval-diff evals/base evals/cand",
			},
			{
				Name:    "benchmark",
				Group:   "Evaluate",
				Short:   "Replay recorded nodes against candidate models, read-only",
				Usage:   "tillr-trace benchmark --candidate SPEC... [--seat SEAT] [--node NODE] [--limit N] [--dry-run]",
				Example: "tillr-trace benchmark --seat review --candidate cheap=github-copilot/claude-haiku-5.5 --limit 20",
			},
			{
				Name:    "benchmark-aggregate",
				Group:   "Evaluate",
				Short:   "Combine per-repo benchmark summaries into one decision report",
				Usage:   "tillr-trace benchmark-aggregate [--json] [--out FILE] SUMMARY...",
				Example: "tillr-trace benchmark-aggregate --json repo-a.json repo-b.json",
			},
			{
				Name:    "yardstick",
				Group:   "Evaluate",
				Short:   "Validate and score a Yardstick v1 paired-comparison case JSON",
				Usage:   "tillr-trace yardstick [--out FILE] CASE_JSON",
				Example: "tillr-trace yardstick tools/tillr-trace/yardstick/v1/examples/savings.case.json",
			},
		},
	}
}
