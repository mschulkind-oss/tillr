package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
)

// PairedLoopEntry represents one paired (work, judge) evaluation for a candidate on a case.
type PairedLoopEntry struct {
	CaseID        string  `json:"case_id"`
	Candidate     string  `json:"candidate"`
	WorkCostUSD   float64 `json:"work_cost_usd"`
	JudgeCostUSD  float64 `json:"judge_cost_usd"`
	WorkTokens    int64   `json:"work_tokens"`
	JudgeTokens   int64   `json:"judge_tokens"`
	TrulyAccepted bool    `json:"truly_accepted"`
}

// PairedLoopCandidateCost summarizes paired (work, judge) loop cost for one candidate.
type PairedLoopCandidateCost struct {
	Candidate               string   `json:"candidate"`
	Cases                   int      `json:"cases"`
	TrulyAccepted           int      `json:"truly_accepted"`
	WorkUSD                 float64  `json:"work_usd"`
	JudgeUSD                float64  `json:"judge_usd"`
	TotalUSD                float64  `json:"total_usd"`
	WorkTokens              int64    `json:"work_tokens"`
	JudgeTokens             int64    `json:"judge_tokens"`
	TotalTokens             int64    `json:"total_tokens"`
	CostPerTrulyAcceptedUSD *float64 `json:"cost_per_truly_accepted_usd"`
}

// PairedLoopCostReport summarizes paired (work, judge) loop cost across candidates.
type PairedLoopCostReport struct {
	SchemaVersion int                       `json:"schema_version"`
	Kind          string                    `json:"kind"`
	Candidates    []PairedLoopCandidateCost `json:"candidates"`
}

// summarizePairedLoopCost computes work + judge cost per truly accepted outcome.
// When truly_accepted == 0, cost_per_truly_accepted_usd is nil (never divided by zero).
func summarizePairedLoopCost(entries []PairedLoopEntry) PairedLoopCostReport {
	byCand := map[string]*PairedLoopCandidateCost{}
	for _, e := range entries {
		c := byCand[e.Candidate]
		if c == nil {
			c = &PairedLoopCandidateCost{Candidate: e.Candidate}
			byCand[e.Candidate] = c
		}
		c.Cases++
		c.WorkUSD += e.WorkCostUSD
		c.JudgeUSD += e.JudgeCostUSD
		c.TotalUSD += e.WorkCostUSD + e.JudgeCostUSD
		c.WorkTokens += e.WorkTokens
		c.JudgeTokens += e.JudgeTokens
		c.TotalTokens += e.WorkTokens + e.JudgeTokens
		if e.TrulyAccepted {
			c.TrulyAccepted++
		}
	}
	out := PairedLoopCostReport{
		SchemaVersion: backtestSchemaVersion,
		Kind:          "backtest.loop_cost",
		Candidates:    make([]PairedLoopCandidateCost, 0, len(byCand)),
	}
	for _, c := range byCand {
		if c.TrulyAccepted > 0 {
			v := c.TotalUSD / float64(c.TrulyAccepted)
			c.CostPerTrulyAcceptedUSD = &v
		}
		out.Candidates = append(out.Candidates, *c)
	}
	sort.Slice(out.Candidates, func(i, j int) bool {
		return out.Candidates[i].Candidate < out.Candidates[j].Candidate
	})
	return out
}

// pairedEntriesFromCells builds PairedLoopEntry items from BacktestCell results.
// A cell is truly accepted when Outcome.Status == "ok", Verdict == "PASS", and (if gated) Gate.Passed.
func pairedEntriesFromCells(cells []BacktestCell) []PairedLoopEntry {
	entries := make([]PairedLoopEntry, 0, len(cells))
	for _, cell := range cells {
		workUSD := cell.Outcome.CostUSD
		if cell.Telemetry != nil && cell.Telemetry.ActualUSD != nil {
			workUSD = *cell.Telemetry.ActualUSD
		}
		accepted := cell.Outcome.Status == "ok" && cell.Outcome.Verdict == "PASS"
		if cell.Gate != nil && !cell.Gate.Passed {
			accepted = false
		}
		entries = append(entries, PairedLoopEntry{
			CaseID:        cell.Case.RunID,
			Candidate:     cell.Candidate.Label,
			WorkCostUSD:   workUSD,
			WorkTokens:    cell.Outcome.Tokens,
			TrulyAccepted: accepted,
		})
	}
	return entries
}

// buildYardstickCaseFromCells builds a Yardstick v1 case JSON payload comparing
// baselineCell and treatmentCell on the same BacktestCase.
func buildYardstickCaseFromCells(caseID, pairID, revision string, baselineCell, treatmentCell BacktestCell) ([]byte, error) {
	inputHash := fmt.Sprintf("%x", sha256.Sum256([]byte(baselineCell.Case.Prompt)))
	treatHash := fmt.Sprintf("%x", sha256.Sum256([]byte(treatmentCell.Case.Prompt)))

	decisionOf := func(cell BacktestCell) *string {
		if cell.Outcome.Status != "ok" || cell.Outcome.Verdict == "" {
			return nil
		}
		v := cell.Outcome.Verdict
		return &v
	}
	usageOf := func(cell BacktestCell) map[string]int64 {
		u := map[string]int64{
			"tokens":      max(0, cell.Outcome.Tokens),
			"cost_micros": max(0, int64(cell.Outcome.CostUSD*1_000_000)),
		}
		return u
	}

	payload := map[string]any{
		"version":  "1",
		"case_id":  caseID,
		"pair_id":  pairID,
		"revision": revision,
		"units":    "measured",
		"settings": map[string]string{
			"model":   treatmentCell.Candidate.Model,
			"backend": treatmentCell.Candidate.Harness,
			"effort":  nonEmptyOr(treatmentCell.Candidate.Effort, "default"),
			"tools":   "tillr-trace",
			"policy":  "backtest",
		},
		"expected": baselineCell.Case.BaselineVerdict,
		"attempts": []map[string]any{
			{
				"id":           "base-" + baselineCell.Case.RunID,
				"pair_id":      pairID,
				"arm":          "baseline",
				"input_sha256": inputHash,
				"decision":     decisionOf(baselineCell),
				"usage":        usageOf(baselineCell),
			},
			{
				"id":           "treat-" + treatmentCell.Case.RunID,
				"pair_id":      pairID,
				"arm":          "treatment",
				"input_sha256": treatHash,
				"decision":     decisionOf(treatmentCell),
				"usage":        usageOf(treatmentCell),
			},
		},
	}
	return json.Marshal(payload)
}

func nonEmptyOr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}
