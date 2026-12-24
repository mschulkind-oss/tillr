package main

import (
	"bufio"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
)

// Track 2 (plan and design) blind evaluation. A plan or design has no test
// suite to pass, so a judge reads what the candidate changed and what its
// objective checks printed. The dossier carries only that evidence: the full
// diff from base_sha, the check outputs, and a normalized outcome tag. The
// candidate's final prose is read for the tag and then dropped, so a verbose
// summary cannot sway a judge against a terse RESULT: done. The guardrails are
// pure Go and make no model call. They check that the diff cites real repository
// paths and that the claimed outcome is backed by a non-empty diff and passing
// checks. NO_FOOTER is reported apart from the quality score.

const track2Kind = "backtest.track2"

// Track2 score weights. A candidate scores 100 when its diff is non-empty, at
// least one objective check ran and none failed, and every path it cites exists.
const (
	track2DiffPoints     = 40
	track2ChecksPoints   = 40
	track2GroundedPoints = 20
)

var (
	track2OutcomeResult   = regexp.MustCompile(`RESULT: ([a-z_-]+)`)
	track2OutcomeObstacle = regexp.MustCompile(`OBSTACLE: ([a-z_-]+)`)
	// track2PathRef is a repo-relative path with a directory part and an
	// extension, preceded by the start of the line or a delimiter. The
	// delimiter keeps URL path segments such as github.com/x/y.md out.
	track2PathRef = regexp.MustCompile("(?:^|[\\s`'\"(\\[])((?:[A-Za-z0-9_.-]+/)+[A-Za-z0-9_.-]+\\.[A-Za-z0-9]+)")
	// track2DiffTarget is the new-side path of a `+++ b/<path>` diff header.
	track2DiffTarget = regexp.MustCompile(`^\+\+\+ b/(.+)$`)
)

// Track2Dossier is everything a blind judge may read about one candidate run.
// It has no candidate label and no prose.
type Track2Dossier struct {
	Blind        string                `json:"blind"`
	Outcome      string                `json:"outcome"`
	Committed    bool                  `json:"committed"`
	GitDiff      string                `json:"git_diff"`
	CheckOutputs []BacktestCheckOutput `json:"check_outputs"`
}

// Track2Guardrails are the deterministic findings for one dossier.
type Track2Guardrails struct {
	HallucinatedPaths []string `json:"hallucinated_paths"`
	EmptyDoneClaim    bool     `json:"empty_done_claim"`
	FailedChecks      []string `json:"failed_checks"`
}

// Track2Row is one scored candidate run. Candidate is the label the dossier
// omits, kept here so the report can group rows.
type Track2Row struct {
	Candidate  string           `json:"candidate"`
	Case       string           `json:"case"`
	Dossier    Track2Dossier    `json:"dossier"`
	Guardrails Track2Guardrails `json:"guardrails"`
	Score      int              `json:"score"`
	NoFooter   bool             `json:"no_footer"`
	CostUSD    float64          `json:"cost_usd"`
}

// Track2CandidateSummary totals one candidate. Cost is real USD from the
// stream's usage, not a request count.
type Track2CandidateSummary struct {
	Candidate    string  `json:"candidate"`
	Runs         int     `json:"runs"`
	TotalCostUSD float64 `json:"total_cost_usd"`
	AvgCostUSD   float64 `json:"avg_cost_usd"`
	NoFooter     int     `json:"no_footer"`
	AvgScore     float64 `json:"avg_score"`
}

// Track2Report is the document `--track2-out` writes.
type Track2Report struct {
	Kind          string                   `json:"kind"`
	SchemaVersion int                      `json:"schema_version"`
	Rows          []Track2Row              `json:"rows"`
	Candidates    []Track2CandidateSummary `json:"candidates"`
}

// track2OutcomeTag normalizes a run to one tag: TIMEOUT, ERROR, OBSTACLE: <kind>,
// RESULT: <value>, or NO_FOOTER. A RESULT: done footer wins over an OBSTACLE
// line in the same text.
func track2OutcomeTag(status, finalText string) string {
	switch status {
	case "timeout":
		return "TIMEOUT"
	case "error", "failed":
		return "ERROR"
	}
	results := track2OutcomeResult.FindAllStringSubmatch(finalText, -1)
	if len(results) > 0 {
		last := results[len(results)-1][1]
		if last == "done" {
			return "RESULT: done"
		}
	}
	if obstacles := track2OutcomeObstacle.FindAllStringSubmatch(finalText, -1); len(obstacles) > 0 {
		return "OBSTACLE: " + obstacles[len(obstacles)-1][1]
	}
	if len(results) > 0 {
		return "RESULT: " + results[len(results)-1][1]
	}
	return "NO_FOOTER"
}

// buildTrack2Dossier assembles the blind dossier for one cell. finalText is the
// candidate's last assistant text; it feeds the outcome tag and is not kept.
// The full diff comes from the diff file, not the 64 KiB inline copy.
func buildTrack2Dossier(cell BacktestCell, blind, finalText string) (Track2Dossier, error) {
	diff := cell.GitDiff
	if cell.GitDiffFile != "" {
		raw, err := os.ReadFile(cell.GitDiffFile)
		if err != nil {
			return Track2Dossier{}, err
		}
		diff = string(raw)
	}
	return Track2Dossier{
		Blind:        blind,
		Outcome:      track2OutcomeTag(cell.Outcome.Status, finalText),
		Committed:    cell.Committed,
		GitDiff:      diff,
		CheckOutputs: cell.CheckOutputs,
	}, nil
}

// track2AddedPaths lists the repo-relative paths cited on added diff lines, and
// the paths the diff itself creates or edits, which may not exist at base_sha.
func track2AddedPaths(diff string) (cited, touched []string) {
	citedSet := map[string]bool{}
	touchedSet := map[string]bool{}
	scanner := bufio.NewScanner(strings.NewReader(diff))
	scanner.Buffer(make([]byte, 0, 64<<10), 64<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if m := track2DiffTarget.FindStringSubmatch(line); m != nil {
			touchedSet[m[1]] = true
			continue
		}
		if !strings.HasPrefix(line, "+") || strings.HasPrefix(line, "+++") {
			continue
		}
		for _, m := range track2PathRef.FindAllStringSubmatch(line[1:], -1) {
			citedSet[m[1]] = true
		}
	}
	return sortedKeys(citedSet), sortedKeys(touchedSet)
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// runTrack2Guardrails checks a dossier against the repository at base. A cited
// path counts as real when base's tree has it or the diff touches it. One
// `git ls-tree` at base is the only git call, so no model and no per-path call.
func runTrack2Guardrails(repo, base string, d Track2Dossier) (Track2Guardrails, error) {
	var g Track2Guardrails
	cited, touched := track2AddedPaths(d.GitDiff)
	if len(cited) > 0 {
		raw, err := backtestGit(repo, "ls-tree", "-r", "--name-only", base)
		if err != nil {
			return g, err
		}
		tree := map[string]bool{}
		for _, p := range strings.Split(string(raw), "\n") {
			tree[p] = true
		}
		created := map[string]bool{}
		for _, p := range touched {
			created[p] = true
		}
		for _, p := range cited {
			if !tree[p] && !created[p] {
				g.HallucinatedPaths = append(g.HallucinatedPaths, p)
			}
		}
	}
	g.EmptyDoneClaim = d.Outcome == "RESULT: done" && d.GitDiff == ""
	for _, c := range d.CheckOutputs {
		if (c.ExitCode != nil && *c.ExitCode != 0) || (c.ExitCode == nil && c.IsError) {
			g.FailedChecks = append(g.FailedChecks, c.Command)
		}
	}
	return g, nil
}

// scoreTrack2 is the blind rubric score, 0 to 100. NO_FOOTER and the outcome tag
// do not enter it, so a run without a footer keeps its diff and guardrail score.
func scoreTrack2(d Track2Dossier, g Track2Guardrails) int {
	score := 0
	if d.GitDiff != "" {
		score += track2DiffPoints
	}
	if len(d.CheckOutputs) > 0 && len(g.FailedChecks) == 0 {
		score += track2ChecksPoints
	}
	if len(g.HallucinatedPaths) == 0 && !g.EmptyDoneClaim {
		score += track2GroundedPoints
	}
	return score
}

// buildTrack2Report scores every cell. The dossier takes each cell's final text
// only for its outcome tag, read from the cell's artifact.
func buildTrack2Report(repo string, cells []BacktestCell) (Track2Report, error) {
	rep := Track2Report{Kind: track2Kind, SchemaVersion: backtestSchemaVersion}
	for i, cell := range cells {
		d, err := buildTrack2Dossier(cell, track2Blind(i), track2FinalText(cell.Artifact))
		if err != nil {
			return rep, err
		}
		g, err := runTrack2Guardrails(repo, cell.Case.BaseSHA, d)
		if err != nil {
			return rep, err
		}
		rep.Rows = append(rep.Rows, Track2Row{
			Candidate:  cell.Candidate.Label,
			Case:       cell.Case.RunID,
			Dossier:    d,
			Guardrails: g,
			Score:      scoreTrack2(d, g),
			NoFooter:   d.Outcome == "NO_FOOTER",
			CostUSD:    backtestCellCostUSD(cell),
		})
	}
	rep.Candidates = summarizeTrack2(rep.Rows)
	return rep, nil
}

func track2Blind(index int) string {
	return fmt.Sprintf("cell-%03d", index)
}

// track2FinalText is the last assistant text of a candidate's stream. A missing
// or unreadable artifact has no text, so its outcome is NO_FOOTER.
func track2FinalText(artifact string) string {
	raw, err := os.ReadFile(artifact)
	if err != nil {
		return ""
	}
	return parseBacktestStream(raw).finalText
}

// summarizeTrack2 totals each candidate in first-seen order.
func summarizeTrack2(rows []Track2Row) []Track2CandidateSummary {
	var order []string
	byLabel := map[string]*Track2CandidateSummary{}
	scores := map[string]int{}
	for _, r := range rows {
		s, ok := byLabel[r.Candidate]
		if !ok {
			s = &Track2CandidateSummary{Candidate: r.Candidate}
			byLabel[r.Candidate] = s
			order = append(order, r.Candidate)
		}
		s.Runs++
		s.TotalCostUSD += r.CostUSD
		scores[r.Candidate] += r.Score
		if r.NoFooter {
			s.NoFooter++
		}
	}
	out := make([]Track2CandidateSummary, 0, len(order))
	for _, label := range order {
		s := byLabel[label]
		s.AvgCostUSD = s.TotalCostUSD / float64(s.Runs)
		s.AvgScore = float64(scores[label]) / float64(s.Runs)
		out = append(out, *s)
	}
	return out
}
