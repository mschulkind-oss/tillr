package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// backtestReportFile is the cohort report every backtest writes into its work
// root. --rerun-timeouts reads it back from that directory.
const backtestReportFile = "report.json"

// loadBacktestReport reads the cohort report in dir.
func loadBacktestReport(dir string) (BacktestReport, error) {
	var r BacktestReport
	path := filepath.Join(dir, backtestReportFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return r, fmt.Errorf("%s: %w", path, err)
	}
	if r.Kind != "backtest.report" || r.SchemaVersion != backtestSchemaVersion {
		return r, fmt.Errorf("%s: not a backtest.report schema_version %d document", path, backtestSchemaVersion)
	}
	return r, nil
}

// backtestRerunIndexes lists the cells that ended in a timeout or an error. Those
// are the only cells a rerun replays; every other cell is kept as it was.
func backtestRerunIndexes(cells []BacktestCell) []int {
	var idx []int
	for i, cell := range cells {
		if cell.Outcome.Status == "timeout" || cell.Outcome.Status == "error" {
			idx = append(idx, i)
		}
	}
	return idx
}

// rerunBacktestReport replays the timed-out and errored cells of report and
// splices the fresh cells back into their positions. The cohort, skipped list,
// seat, node and created_at stay as the original run recorded them.
func rerunBacktestReport(o BacktestOpts, runner BacktestRunner, report BacktestReport) BacktestReport {
	indexes := backtestRerunIndexes(report.Cells)
	pairs := make([]backtestCellPair, len(indexes))
	for k, i := range indexes {
		pairs[k] = backtestCellPair{Case: report.Cells[i].Case, Candidate: report.Cells[i].Candidate}
	}
	fresh := runBacktestPairs(o, runner, pairs)
	cells := append([]BacktestCell(nil), report.Cells...)
	for k, i := range indexes {
		cells[i] = fresh[k]
	}
	o.Seat, o.Node, o.DryRun = report.Seat, report.Node, report.DryRun
	o.Candidates = backtestCandidatesOf(cells)
	out := buildBacktestReport(o, report.Cohort, report.Skipped, cells)
	out.CreatedAt = report.CreatedAt
	return out
}

// backtestCandidatesOf returns the distinct candidates of cells, in first-seen order.
func backtestCandidatesOf(cells []BacktestCell) []BacktestCandidate {
	var out []BacktestCandidate
	seen := map[string]bool{}
	for _, cell := range cells {
		if !seen[cell.Candidate.Label] {
			seen[cell.Candidate.Label] = true
			out = append(out, cell.Candidate)
		}
	}
	return out
}
