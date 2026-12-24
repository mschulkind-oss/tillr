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

	findingConfirmedDefect = "confirmed_defect"
	findingFactuallyWrong  = "factually_wrong"
	findingNitOrProcess    = "nit_or_process"
	findingUnresolved      = "unresolved"
)

var truthClasses = map[string]bool{
	truthRealDefect: true, truthProcessObjection: true, truthFalseAlarm: true, truthClean: true,
}

var findingClasses = map[string]bool{
	findingConfirmedDefect: true, findingFactuallyWrong: true,
	findingNitOrProcess: true, findingUnresolved: true,
}

// GroundTruthFinding is one deduplicated issue from the blinded union. Sources
// name the anonymous source IDs shown to the adjudicator, never model labels.
type GroundTruthFinding struct {
	IssueID        string   `json:"issue_id"`
	Classification string   `json:"classification"`
	Severity       string   `json:"severity,omitempty"`
	Summary        string   `json:"summary"`
	Sources        []string `json:"sources,omitempty"`
	Provisional    bool     `json:"provisional,omitempty"`
}

// GroundTruthSource resolves a blind pool source back to a candidate only in
// the local cohort artifact. It is never included in the adjudicator prompt.
type GroundTruthSource struct {
	ID        string `json:"id"`
	Candidate string `json:"candidate"`
}

// GroundTruthCase is one adjudicated case. Class is the adjudicator's (or the
// unanimous verdict's) call; Override, when set, replaces it and OverriddenBy
// names the human who set it. Both survive every later write.
type GroundTruthCase struct {
	CaseIndex    int                  `json:"case_index"`
	Class        string               `json:"class"`
	Reason       string               `json:"reason"`
	Override     string               `json:"override,omitempty"`
	OverriddenBy string               `json:"overridden_by,omitempty"`
	Provisional  bool                 `json:"provisional,omitempty"`
	Sources      []GroundTruthSource  `json:"sources,omitempty"`
	Findings     []GroundTruthFinding `json:"findings,omitempty"`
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
		if err := validateGroundTruthFindings(c.Findings, c.Sources); err != nil {
			return gt, fmt.Errorf("%s: case %d: %w", path, c.CaseIndex, err)
		}
	}
	return gt, nil
}

func validateGroundTruthFindings(findings []GroundTruthFinding, sources []GroundTruthSource) error {
	knownSources := make(map[string]bool, len(sources))
	for _, source := range sources {
		knownSources[source.ID] = true
	}
	seenIssues := make(map[string]bool)
	for _, finding := range findings {
		if strings.TrimSpace(finding.IssueID) == "" || seenIssues[finding.IssueID] {
			return fmt.Errorf("empty or duplicate issue_id %q", finding.IssueID)
		}
		seenIssues[finding.IssueID] = true
		if !findingClasses[finding.Classification] {
			return fmt.Errorf("issue %q has classification %q", finding.IssueID, finding.Classification)
		}
		for _, source := range finding.Sources {
			if len(knownSources) > 0 && !knownSources[source] {
				return fmt.Errorf("issue %q names unknown source %q", finding.IssueID, source)
			}
		}
	}
	return nil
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
	Sources   []GroundTruthSource
}

// AdjudicationResult is one class with the adjudicator's stated reason.
type AdjudicationResult struct {
	Class       string               `json:"class"`
	Reason      string               `json:"reason,omitempty"`
	Provisional bool                 `json:"provisional,omitempty"`
	Findings    []GroundTruthFinding `json:"findings,omitempty"`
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
var adjudicationJSONFooter = regexp.MustCompile(`(?m)^ADJUDICATION_JSON:\s*(\{.*\})\s*$`)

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
	res, ok := parseAdjudicationResult(stream.finalText)
	if !ok {
		return AdjudicationResult{}, fmt.Errorf("adjudicate case %d: no ADJUDICATION footer", job.CaseIndex)
	}
	res.Provisional = true
	if res.Reason == "" {
		res.Reason = truncateBacktestText(strings.TrimSpace(stream.finalText), 1024)
	}
	for i := range res.Findings {
		res.Findings[i].Provisional = true
	}
	return res, nil
}

// parseAdjudicationFooter returns the class of the last ADJUDICATION footer.
func parseAdjudicationFooter(text string) (string, bool) {
	m := adjudicationFooter.FindAllStringSubmatch(text, -1)
	if len(m) == 0 {
		return "", false
	}
	return m[len(m)-1][1], true
}

// parseAdjudicationResult accepts the structured union-of-findings footer and
// retains the simple footer for older adjudicator runs.
func parseAdjudicationResult(text string) (AdjudicationResult, bool) {
	m := adjudicationJSONFooter.FindAllStringSubmatch(text, -1)
	if len(m) > 0 {
		var res AdjudicationResult
		if json.Unmarshal([]byte(m[len(m)-1][1]), &res) == nil && truthClasses[res.Class] {
			for _, f := range res.Findings {
				if f.IssueID == "" || !findingClasses[f.Classification] {
					return AdjudicationResult{}, false
				}
			}
			return res, true
		}
	}
	class, ok := parseAdjudicationFooter(text)
	return AdjudicationResult{Class: class}, ok
}

func adjudicationPrompt(job AdjudicationJob) string {
	return fmt.Sprintf(`You adjudicate one contested backtest case. The pooled sources are anonymous; infer nothing from source order, and do not prefer any model family.

Blind union of reviewer findings (source IDs are opaque):
%s

Frozen diff from the base commit (may be empty):
%s

Deduplicate equivalent issues into canonical issue_ids. Inspect repository files when the diff needs context. Classify each pooled finding as confirmed_defect, factually_wrong, nit_or_process, or unresolved. List every source ID that reported the canonical finding. Also classify the case as real_defect, process_objection, false_alarm, or clean.

End with exactly one JSON line, with no model labels:
ADJUDICATION_JSON: {"class":"real_defect","reason":"short evidence-based reason","findings":[{"issue_id":"issue-001","classification":"confirmed_defect","severity":"major","summary":"short canonical issue","sources":["source-001"]}]}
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
		findings, sources := blindUnionFindings(c.BaselineVerdict, cells)
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		res, err := adj.Adjudicate(ctx, AdjudicationJob{CaseIndex: c.Index,
			Findings: findings, Diff: firstDiff(cells), Sources: sources})
		cancel()
		if err != nil {
			return err
		}
		if !truthClasses[res.Class] {
			return fmt.Errorf("case %d: adjudicator returned class %q", c.Index, res.Class)
		}
		if err := validateGroundTruthFindings(res.Findings, sources); err != nil {
			return fmt.Errorf("case %d: %w", c.Index, err)
		}
		gt.Cases = append(gt.Cases, GroundTruthCase{CaseIndex: c.Index, Class: res.Class, Reason: res.Reason,
			Provisional: res.Provisional, Sources: sources, Findings: res.Findings})
	}
	return nil
}

// okVerdicts are the verdicts of the cells that produced one.
func okVerdicts(cells []BacktestCell) []string {
	var out []string
	for _, cell := range cells {
		if backtestOutcomeScorable(cell.Outcome) {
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

// blindUnionFindings lists the full substantive response and failed checks from
// every candidate behind opaque source IDs. Model labels and harnesses never
// enter the adjudicator prompt. The source map is retained only in the local
// ground-truth artifact so issue recall can be attributed later.
func blindUnionFindings(baseline string, cells []BacktestCell) (string, []GroundTruthSource) {
	var b strings.Builder
	fmt.Fprintf(&b, "- recorded reviewer outcome: %s\n", baseline)
	ids := make(map[string]string)
	var sources []GroundTruthSource
	for _, cell := range cells {
		id := ids[cell.Candidate.Label]
		if id == "" {
			id = fmt.Sprintf("source-%03d", len(ids)+1)
			ids[cell.Candidate.Label] = id
			sources = append(sources, GroundTruthSource{ID: id, Candidate: cell.Candidate.Label})
		}
		v := cell.Outcome.Verdict
		if v == "" {
			v = "no substantive verdict"
		}
		fmt.Fprintf(&b, "\n### %s\nOutcome: %s (%s)\n", id, v, cell.Outcome.Status)
		if text := backtestCellFindingText(cell); text != "" {
			for _, identity := range []string{cell.Candidate.Label, cell.Candidate.Model, cell.Candidate.Harness} {
				if strings.TrimSpace(identity) != "" {
					text = strings.ReplaceAll(text, identity, "[redacted]")
				}
			}
			fmt.Fprintf(&b, "Response:\n%s\n", truncateBacktestText(text, 16000))
		}
		for _, check := range cell.CheckOutputs {
			if check.IsError || (check.ExitCode != nil && *check.ExitCode != 0) {
				fmt.Fprintf(&b, "Failed check %q:\n%s\n", check.Command, truncateBacktestText(check.Output, 8000))
			}
		}
	}
	return b.String(), sources
}

func unionFindings(baseline string, cells []BacktestCell) string {
	text, _ := blindUnionFindings(baseline, cells)
	return text
}

func backtestCellFindingText(cell BacktestCell) string {
	if cell.Artifact == "" {
		return cell.Outcome.VerdictNote
	}
	raw, err := os.ReadFile(cell.Artifact)
	if err != nil {
		return cell.Outcome.VerdictNote
	}
	var stream backtestStream
	switch strings.ToLower(cell.Candidate.Harness) {
	case "claude", "agy":
		stream = parseBacktestStreamJSON(raw)
	case "codex":
		stream = parseBacktestCodexJSONL(raw)
	default:
		stream = parseBacktestStream(raw)
	}
	if text := strings.TrimSpace(stream.finalText); text != "" {
		return text
	}
	return cell.Outcome.VerdictNote
}

func firstDiff(cells []BacktestCell) string {
	for _, cell := range cells {
		if cell.GitDiff != "" {
			return cell.GitDiff
		}
	}
	return ""
}
