package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Adjudication (TILLR-226 follow-up). A backtest cohort has no ground truth of
// its own: the recorded verdict is one reviewer's word. `backtest --adjudicate`
// reads an earlier cohort directory, classifies each case once, and persists
// the result as ground-truth.json beside report.json. Cases the candidates all
// agree on are classed without a model call; contested cases go to an
// Adjudicator. A human writes `override` in that file, and every later
// scoring uses the override without adjudicating again.

const (
	backtestGroundTruthFile = "ground-truth.json"
	backtestGroundTruthKind = "backtest.ground_truth"

	truthRealDefect       = "real_defect"
	truthProcessObjection = "process_objection"
	truthFalseAlarm       = "false_alarm"
	truthClean            = "clean"
)

var truthClasses = map[string]bool{
	truthRealDefect: true, truthProcessObjection: true, truthFalseAlarm: true, truthClean: true,
}

// GroundTruthCase is one adjudicated case. Class is the adjudicator's (or the
// unanimous verdict's) call; Override, when set, replaces it and OverriddenBy
// names the human who set it. Both survive every later write.
type GroundTruthCase struct {
	CaseIndex    int    `json:"case_index"`
	Class        string `json:"class"`
	Reason       string `json:"reason"`
	Override     string `json:"override,omitempty"`
	OverriddenBy string `json:"overridden_by,omitempty"`
}

// Effective is the class scoring uses: the override when a human set one.
func (g GroundTruthCase) Effective() string {
	if g.Override != "" {
		return g.Override
	}
	return g.Class
}

// BacktestGroundTruth is the ground-truth.json document.
type BacktestGroundTruth struct {
	SchemaVersion int               `json:"schema_version"`
	Kind          string            `json:"kind"`
	Adjudicator   string            `json:"adjudicator,omitempty"`
	Cases         []GroundTruthCase `json:"cases"`
}

// truthByCase maps each case index to its effective class.
func (gt BacktestGroundTruth) truthByCase() map[int]string {
	out := map[int]string{}
	for _, c := range gt.Cases {
		out[c.CaseIndex] = c.Effective()
	}
	return out
}

func (gt BacktestGroundTruth) has(index int) bool {
	for _, c := range gt.Cases {
		if c.CaseIndex == index {
			return true
		}
	}
	return false
}

// loadBacktestGroundTruth reads dir's ground-truth.json. A missing file is an
// empty ground truth, so an unadjudicated cohort still scores.
func loadBacktestGroundTruth(dir string) (BacktestGroundTruth, error) {
	gt := BacktestGroundTruth{SchemaVersion: backtestSchemaVersion, Kind: backtestGroundTruthKind, Cases: []GroundTruthCase{}}
	path := filepath.Join(dir, backtestGroundTruthFile)
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return gt, nil
	}
	if err != nil {
		return gt, err
	}
	if err := json.Unmarshal(raw, &gt); err != nil {
		return gt, fmt.Errorf("%s: %w", path, err)
	}
	if gt.Kind != backtestGroundTruthKind || gt.SchemaVersion != backtestSchemaVersion {
		return gt, fmt.Errorf("%s: not a %s schema_version %d document", path, backtestGroundTruthKind, backtestSchemaVersion)
	}
	for _, c := range gt.Cases {
		if !truthClasses[c.Class] {
			return gt, fmt.Errorf("%s: case %d has class %q", path, c.CaseIndex, c.Class)
		}
		if c.Override != "" && !truthClasses[c.Override] {
			return gt, fmt.Errorf("%s: case %d has override %q", path, c.CaseIndex, c.Override)
		}
	}
	return gt, nil
}

// writeBacktestGroundTruth writes ground-truth.json in dir, cases sorted by index.
func writeBacktestGroundTruth(dir string, gt BacktestGroundTruth) error {
	sort.Slice(gt.Cases, func(i, j int) bool { return gt.Cases[i].CaseIndex < gt.Cases[j].CaseIndex })
	body, err := marshalBacktest(gt)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, backtestGroundTruthFile), body, 0o644)
}

// AdjudicationJob is one contested case: the union of what the candidates said
// and the diffs and failed checks behind it.
type AdjudicationJob struct {
	CaseIndex int
	Findings  string
	Diff      string
}

// AdjudicationResult is one class with the adjudicator's stated reason.
type AdjudicationResult struct {
	Class  string
	Reason string
}

// Adjudicator classifies one contested case. The default is PiAdjudicator; tests
// inject a fake so no live model is called.
type Adjudicator interface {
	Adjudicate(ctx context.Context, job AdjudicationJob) (AdjudicationResult, error)
}

// PiAdjudicator asks one model, through `pi --print`, for the class. It runs in
// Repo, so the model can read repository files the diff touches.
type PiAdjudicator struct {
	Bin   string
	Model BacktestCandidate
	Repo  string
}

var adjudicationFooter = regexp.MustCompile(`ADJUDICATION:\s*(real_defect|process_objection|false_alarm|clean)\b`)

func (a PiAdjudicator) Adjudicate(ctx context.Context, job AdjudicationJob) (AdjudicationResult, error) {
	bin := a.Bin
	if bin == "" {
		bin = "pi"
	}
	cmd := exec.CommandContext(ctx, bin, piPrintArgs(a.Model, nil)...)
	cmd.Dir = a.Repo
	cmd.Env = piRunnerEnv(os.Environ())
	cmd.Stdin = strings.NewReader(adjudicationPrompt(job))
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return AdjudicationResult{}, fmt.Errorf("adjudicate case %d: %w", job.CaseIndex, err)
	}
	stream := parseBacktestStream(stdout.Bytes())
	if stream.Error != "" {
		return AdjudicationResult{}, fmt.Errorf("adjudicate case %d: %s", job.CaseIndex, stream.Error)
	}
	class, ok := parseAdjudicationFooter(stream.finalText)
	if !ok {
		return AdjudicationResult{}, fmt.Errorf("adjudicate case %d: no ADJUDICATION footer", job.CaseIndex)
	}
	return AdjudicationResult{Class: class, Reason: truncateBacktestText(strings.TrimSpace(stream.finalText), 1024)}, nil
}

// parseAdjudicationFooter returns the class of the last ADJUDICATION footer.
func parseAdjudicationFooter(text string) (string, bool) {
	m := adjudicationFooter.FindAllStringSubmatch(text, -1)
	if len(m) == 0 {
		return "", false
	}
	return m[len(m)-1][1], true
}

func adjudicationPrompt(job AdjudicationJob) string {
	return fmt.Sprintf(`You adjudicate one contested backtest case: candidate models disagreed about one historical change.

Candidate findings (verdict or failure per candidate):
%s

Diff the candidates produced from the base commit (may be empty):
%s

Classify the case with exactly one class:
- real_defect: the change has a defect a reviewer must block.
- process_objection: the reviewer objects to process or scope, not to the change.
- false_alarm: a FAIL on this change would be wrong; the change is acceptable.
- clean: the change is acceptable and nothing is wrong with it.

Read repository files only when the diff needs them. End with one line: ADJUDICATION: <class>
`, job.Findings, job.Diff)
}

// adjudicateBacktestCohort adds every case of report that gt does not yet hold.
// Existing entries are never rewritten, so a human override and its adjudication
// are kept. Each adjudicator call gets timeout. It stops at the first adjudicator
// error; the entries so far are kept.
func adjudicateBacktestCohort(adj Adjudicator, timeout time.Duration, report BacktestReport, gt *BacktestGroundTruth) error {
	byCase := map[int][]BacktestCell{}
	for _, cell := range report.Cells {
		byCase[cell.Case.Index] = append(byCase[cell.Case.Index], cell)
	}
	for _, c := range report.Cohort {
		if gt.has(c.Index) {
			continue
		}
		cells := byCase[c.Index]
		verdicts := okVerdicts(cells)
		if len(verdicts) == 0 {
			continue
		}
		if unanimousWith(verdicts, c.BaselineVerdict) {
			class := truthClean
			if c.BaselineVerdict == "FAIL" {
				class = truthRealDefect
			}
			gt.Cases = append(gt.Cases, GroundTruthCase{CaseIndex: c.Index, Class: class,
				Reason: "every candidate agreed with the recorded verdict"})
			continue
		}
		if adj == nil {
			return fmt.Errorf("case %d is contested and needs an adjudicator", c.Index)
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		res, err := adj.Adjudicate(ctx, AdjudicationJob{CaseIndex: c.Index,
			Findings: unionFindings(c.BaselineVerdict, cells), Diff: firstDiff(cells)})
		cancel()
		if err != nil {
			return err
		}
		if !truthClasses[res.Class] {
			return fmt.Errorf("case %d: adjudicator returned class %q", c.Index, res.Class)
		}
		gt.Cases = append(gt.Cases, GroundTruthCase{CaseIndex: c.Index, Class: res.Class, Reason: res.Reason})
	}
	return nil
}

// okVerdicts are the verdicts of the cells that produced one.
func okVerdicts(cells []BacktestCell) []string {
	var out []string
	for _, cell := range cells {
		if cell.Outcome.Status == "ok" {
			out = append(out, cell.Outcome.Verdict)
		}
	}
	return out
}

func unanimousWith(verdicts []string, baseline string) bool {
	for _, v := range verdicts {
		if v != baseline {
			return false
		}
	}
	return true
}

// unionFindings lists the recorded verdict and every candidate's outcome, with
// the checks that failed. Each candidate's line is its own finding.
func unionFindings(baseline string, cells []BacktestCell) string {
	var b strings.Builder
	fmt.Fprintf(&b, "- recorded verdict: %s\n", baseline)
	for _, cell := range cells {
		v := cell.Outcome.Verdict
		if v == "" {
			v = "-"
		}
		fmt.Fprintf(&b, "- candidate %s: %s (%s)\n", cell.Candidate.Label, v, cell.Outcome.Status)
		for _, check := range cell.CheckOutputs {
			if check.IsError || (check.ExitCode != nil && *check.ExitCode != 0) {
				fmt.Fprintf(&b, "  failed check %q: %s\n", check.Command, check.Output)
			}
		}
	}
	return b.String()
}

func firstDiff(cells []BacktestCell) string {
	for _, cell := range cells {
		if cell.GitDiff != "" {
			return cell.GitDiff
		}
	}
	return ""
}
