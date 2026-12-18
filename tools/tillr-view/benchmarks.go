package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// The benchmark explorer answers from run directories that tillr-trace's backtest wrote.
// Handlers read them outside any store transaction and write nothing. Every response is
// built from the allowlisted types below: a decoded tillr-trace report is never re-serialized,
// so a dollar field the producer records has no route into a response.
// See docs/design/observatory-benchmark-explorer.md, sections 2.1-2.4.

const (
	benchReportFile      = "report.json"
	benchGroundTruth     = "ground-truth.json"
	benchCalibration     = "calibration.json"
	benchGroundTruthKind = "backtest.ground_truth"
	benchTrack2Kind      = "backtest.track2"
	benchReportLimit     = 64 << 20
	benchSidecarLimit    = 8 << 20
	benchDiffLimit       = 64 << 10
	benchReasonLimit     = 64 << 10
	benchStreamLimit     = 16 << 20
)

// repeatedFlag is a string flag that may be given more than once.
type repeatedFlag []string

func (r *repeatedFlag) String() string     { return strings.Join(*r, ",") }
func (r *repeatedFlag) Set(v string) error { *r = append(*r, v); return nil }

// benchRun is one discovered run directory. Report is nil when report.json is unreadable.
type benchRun struct {
	ID     string
	Dir    string
	Report *benchReport
	Err    string
}

// The decoding types read tillr-trace's report by Go field name. Decoding is
// case-insensitive, so "Index" and "RunID" match the untagged fields. Price fields are not
// declared here, so they are never decoded.
type benchReport struct {
	Kind       string           `json:"kind"`
	Seat       string           `json:"seat"`
	Node       string           `json:"node"`
	CreatedAt  string           `json:"created_at"`
	DryRun     bool             `json:"dry_run"`
	Cohort     []benchCase      `json:"cohort"`
	Candidates []benchCandidate `json:"candidates"`
	Cells      []benchCell      `json:"cells"`
}

// benchCase mirrors BacktestCase, whose fields are untagged in the producer.
type benchCase struct {
	Index           int
	RunID           string
	ItemID          string
	BaselineVerdict string
	BaselineModel   string
}

// benchCandidate is CandidateSummary with its embedded CandidateScore flattened.
type benchCandidate struct {
	Label            string   `json:"label"`
	Cases            int      `json:"cases"`
	AvgWallMS        int64    `json:"avg_wall_ms"`
	Agree            int      `json:"agree"`
	FalsePass        int      `json:"false_pass"`
	FalseReject      int      `json:"false_reject"`
	Timeouts         int      `json:"timeouts"`
	NoFooter         int      `json:"no_footer"`
	Blocked          int      `json:"blocked"`
	Valid            int      `json:"valid"`
	Errors           int      `json:"errors"`
	RealDefectRecall *float64 `json:"real_defect_recall"`
	FalseAlarmRate   *float64 `json:"false_alarm_rate"`
}

// benchCell mirrors BacktestCell. Only non-price fields are declared.
type benchCell struct {
	Case      benchCase `json:"case"`
	Candidate struct {
		Label    string `json:"label"`
		Harness  string `json:"harness"`
		Model    string `json:"model"`
		Thinking string `json:"thinking"`
	} `json:"candidate"`
	// Outcome mirrors BacktestOutcome, whose fields are untagged in the producer.
	Outcome struct {
		Status      string
		Verdict     string
		VerdictNote string
		Error       string
		Tokens      int64
		WallMS      int64
	} `json:"outcome"`
	Artifact     string `json:"artifact"`
	Error        string `json:"error"`
	Committed    bool   `json:"committed"`
	GitDiffFile  string `json:"git_diff_file"`
	CheckOutputs []struct {
		Command  string `json:"command"`
		ExitCode *int   `json:"exit_code"`
		IsError  bool   `json:"is_error"`
		Output   string `json:"output"`
	} `json:"check_outputs"`
	Telemetry *benchTelemetry `json:"telemetry"`
}

type benchTelemetry struct {
	AccountingProvider string         `json:"accounting_provider"`
	AccountingStatus   string         `json:"accounting_status"`
	WallMS             *int64         `json:"wall_ms"`
	Turns              *int           `json:"turns"`
	ToolCalls          *int           `json:"tool_calls"`
	InputTokens        *int64         `json:"input_tokens"`
	CacheReadTokens    *int64         `json:"cache_read_tokens"`
	CacheWriteTokens   *int64         `json:"cache_write_tokens"`
	OutputTokens       *int64         `json:"output_tokens"`
	ReasoningTokens    *int64         `json:"reasoning_tokens"`
	ByModel            []benchByModel `json:"by_model"`
}

// benchByModel carries token kinds only; the producer's per-model dollar fields are not declared.
type benchByModel struct {
	Model            string `json:"model"`
	Turns            *int   `json:"turns"`
	InputTokens      *int64 `json:"input_tokens"`
	CacheReadTokens  *int64 `json:"cache_read_tokens"`
	CacheWriteTokens *int64 `json:"cache_write_tokens"`
	OutputTokens     *int64 `json:"output_tokens"`
	ReasoningTokens  *int64 `json:"reasoning_tokens"`
}

type benchGroundTruthFile struct {
	Kind  string `json:"kind"`
	Cases []struct {
		CaseIndex int    `json:"case_index"`
		Class     string `json:"class"`
		Override  string `json:"override"`
	} `json:"cases"`
}

type benchTrack2File struct {
	Kind string `json:"kind"`
	Rows []struct {
		Candidate string `json:"candidate"`
		Case      string `json:"case"`
		Score     int    `json:"score"`
		NoFooter  bool   `json:"no_footer"`
	} `json:"rows"`
}

// sidecar is the provenance of one optional file beside report.json.
type sidecar struct {
	EpistemicState string `json:"epistemic_state"`
	Note           string `json:"note,omitempty"`
}

// benchMeta is one run's listing entry and the header of a run detail.
type benchMeta struct {
	RunID          string `json:"run_id"`
	SourceDir      string `json:"source_dir"`
	CreatedAt      string `json:"created_at"`
	Seat           string `json:"seat"`
	Node           string `json:"node"`
	DryRun         bool   `json:"dry_run"`
	CaseCount      int    `json:"case_count"`
	CandidateCount int    `json:"candidate_count"`
	EpistemicState string `json:"epistemic_state"`
	Note           string `json:"note,omitempty"`
}

type benchListBody struct {
	SearchedDirs []string    `json:"searched_dirs"`
	Runs         []benchMeta `json:"runs"`
}

type benchCandidateRef struct {
	Index    int    `json:"index"`
	Label    string `json:"label"`
	Harness  string `json:"harness,omitempty"`
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
}

type benchLeaderRow struct {
	Index            int         `json:"index"`
	Label            string      `json:"label"`
	Harness          string      `json:"harness,omitempty"`
	Model            string      `json:"model,omitempty"`
	Thinking         string      `json:"thinking,omitempty"`
	Cases            int         `json:"cases"`
	Valid            int         `json:"valid"`
	Agree            int         `json:"agree"`
	FalsePass        int         `json:"false_pass"`
	FalseReject      int         `json:"false_reject"`
	Timeouts         int         `json:"timeouts"`
	NoFooter         int         `json:"no_footer"`
	Blocked          int         `json:"blocked"`
	Errors           int         `json:"errors"`
	PassRate         *float64    `json:"pass_rate"`
	RealDefectRecall *float64    `json:"real_defect_recall"`
	FalseAlarmRate   *float64    `json:"false_alarm_rate"`
	MedianWallMS     *int64      `json:"median_wall_ms"`
	AvgWallMS        int64       `json:"avg_wall_ms"`
	Tokens           benchTokens `json:"tokens"`
	Track2AvgScore   *float64    `json:"track2_avg_score,omitempty"`
}

type benchMatrixCell struct {
	CandidateIndex int    `json:"candidate_index"`
	Label          string `json:"label"`
	Status         string `json:"status"`
	Verdict        string `json:"verdict"`
	Error          string `json:"error,omitempty"`
}

type benchMatrixRow struct {
	CaseIndex        int               `json:"case_index"`
	RunID            string            `json:"run_id"`
	ItemID           string            `json:"item_id"`
	BaselineVerdict  string            `json:"baseline_verdict"`
	BaselineModel    string            `json:"baseline_model"`
	GroundTruthClass string            `json:"ground_truth_class"`
	Disagreement     bool              `json:"disagreement"`
	Cells            []benchMatrixCell `json:"cells"`
}

type benchRunBody struct {
	Meta        benchMeta           `json:"meta"`
	Provenance  map[string]sidecar  `json:"provenance"`
	Candidates  []benchCandidateRef `json:"candidates"`
	Leaderboard []benchLeaderRow    `json:"leaderboard"`
	Cases       []benchMatrixRow    `json:"cases"`
}

// benchRoots lists the directories a request searches, in order. Explicit --benchmarks-dir
// values replace discovery; otherwise the two backtest roots under YOLO_DURABLE_DIR are used.
func benchRoots(s *server) []string {
	if len(s.benchmarksDirs) > 0 {
		roots := make([]string, 0, len(s.benchmarksDirs))
		for _, dir := range s.benchmarksDirs {
			if abs, err := filepath.Abs(dir); err == nil {
				roots = append(roots, abs)
			}
		}
		return roots
	}
	durable := os.Getenv("YOLO_DURABLE_DIR")
	if durable == "" {
		return nil
	}
	return []string{filepath.Join(durable, "tillr-backtest"), filepath.Join(durable, "tillr-benchmark")}
}

// discoverBenchRuns lists each root when it holds report.json, and each direct child directory
// that does. A missing or unreadable root is skipped. Ids are unique within one listing.
func discoverBenchRuns(roots []string) []benchRun {
	seen := map[string]bool{}
	var runs []benchRun
	add := func(dir string) {
		if seen[dir] {
			return
		}
		if _, err := os.Stat(filepath.Join(dir, benchReportFile)); err != nil {
			return
		}
		seen[dir] = true
		run := benchRun{ID: filepath.Base(dir), Dir: dir}
		report, err := readBenchReport(dir)
		if err != nil {
			run.Err = err.Error()
		} else {
			run.Report = report
		}
		runs = append(runs, run)
	}
	for _, root := range roots {
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			continue
		}
		add(root)
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				add(filepath.Join(root, e.Name()))
			}
		}
	}
	used := map[string]int{}
	for i := range runs {
		used[runs[i].ID]++
		if n := used[runs[i].ID]; n > 1 {
			runs[i].ID = runs[i].ID + "-" + strconv.Itoa(n)
		}
	}
	return runs
}

func readBenchReport(dir string) (*benchReport, error) {
	raw, err := readBounded(filepath.Join(dir, benchReportFile), benchReportLimit)
	if err != nil {
		return nil, err
	}
	var report benchReport
	if err := json.Unmarshal(raw, &report); err != nil || report.Kind != "backtest.report" {
		return nil, fmt.Errorf("report.json is not a backtest report")
	}
	return &report, nil
}

// readBounded reads a whole file no larger than limit. A larger file is an error, never a clipped read.
func readBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", filepath.Base(path), limit)
	}
	return raw, nil
}

// benchSidecars loads ground truth, the Track 2 sidecar and calibration beside report.json.
func benchSidecars(dir string) (*benchGroundTruthFile, *benchTrack2File, map[string]sidecar) {
	gt, gtProv := loadGroundTruth(dir)
	t2, t2Prov := loadTrack2(dir)
	return gt, t2, map[string]sidecar{"ground_truth": gtProv, "track2": t2Prov, "calibration": loadCalibration(dir)}
}

func loadGroundTruth(dir string) (*benchGroundTruthFile, sidecar) {
	raw, err := readBounded(filepath.Join(dir, benchGroundTruth), benchSidecarLimit)
	if os.IsNotExist(err) {
		return nil, sidecar{EpistemicState: "unrecorded", Note: "no ground truth recorded"}
	}
	if err != nil {
		return nil, sidecar{EpistemicState: "unreadable", Note: err.Error()}
	}
	var gt benchGroundTruthFile
	if json.Unmarshal(raw, &gt) != nil || gt.Kind != benchGroundTruthKind {
		return nil, sidecar{EpistemicState: "unreadable", Note: "ground-truth.json is not a ground truth file"}
	}
	return &gt, sidecar{EpistemicState: "recorded"}
}

// loadTrack2 reads every top-level *.json whose kind is backtest.track2, whatever its name.
// Two such files cannot be told apart, so the sidecar is unreadable and names both.
func loadTrack2(dir string) (*benchTrack2File, sidecar) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, sidecar{EpistemicState: "unreadable", Note: err.Error()}
	}
	var found []string
	var parsed *benchTrack2File
	malformed := ""
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasSuffix(name, ".json") {
			continue
		}
		switch name {
		case benchReportFile, benchGroundTruth, benchCalibration:
			continue
		}
		raw, err := readBounded(filepath.Join(dir, name), benchSidecarLimit)
		if err != nil {
			continue
		}
		var probe struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(raw, &probe) != nil || probe.Kind != benchTrack2Kind {
			continue
		}
		found = append(found, name)
		var t2 benchTrack2File
		if json.Unmarshal(raw, &t2) != nil {
			malformed = name
			continue
		}
		parsed = &t2
	}
	switch {
	case len(found) == 0:
		return nil, sidecar{EpistemicState: "unrecorded", Note: "no Track 2 file recorded"}
	case len(found) > 1:
		return nil, sidecar{EpistemicState: "unreadable", Note: "more than one Track 2 file: " + strings.Join(found, ", ")}
	case malformed != "":
		return nil, sidecar{EpistemicState: "unreadable", Note: malformed + " is not a Track 2 file"}
	}
	return parsed, sidecar{EpistemicState: "recorded"}
}

func loadCalibration(dir string) sidecar {
	raw, err := readBounded(filepath.Join(dir, benchCalibration), benchSidecarLimit)
	if os.IsNotExist(err) {
		return sidecar{EpistemicState: "unrecorded", Note: "no calibration control recorded"}
	}
	if err != nil {
		return sidecar{EpistemicState: "unreadable", Note: err.Error()}
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return sidecar{EpistemicState: "unreadable", Note: "calibration.json is not a JSON object"}
	}
	return sidecar{EpistemicState: "recorded"}
}

func runMeta(run benchRun) benchMeta {
	m := benchMeta{RunID: run.ID, SourceDir: run.Dir}
	if run.Report == nil {
		m.EpistemicState = "unreadable"
		m.Note = run.Err
		return m
	}
	r := run.Report
	m.CreatedAt, m.Seat, m.Node, m.DryRun = r.CreatedAt, r.Seat, r.Node, r.DryRun
	m.CaseCount, m.CandidateCount = len(r.Cohort), len(r.Candidates)
	m.EpistemicState = "recorded"
	return m
}

// benchListing answers GET /api/v1/benchmarks.
func (s *server) benchListing(r *store.Reader, req *http.Request) (any, *apiFailure) {
	roots := benchRoots(s)
	body := benchListBody{SearchedDirs: append([]string{}, roots...), Runs: []benchMeta{}}
	for _, run := range discoverBenchRuns(roots) {
		body.Runs = append(body.Runs, runMeta(run))
	}
	sort.SliceStable(body.Runs, func(i, j int) bool { return body.Runs[i].CreatedAt > body.Runs[j].CreatedAt })
	return cleanBench(body)
}

func findBenchRun(s *server, id string) (benchRun, bool) {
	for _, run := range discoverBenchRuns(benchRoots(s)) {
		if run.ID == id {
			return run, true
		}
	}
	return benchRun{}, false
}

// benchDetail answers GET /api/v1/benchmarks/{id}.
func (s *server) benchDetail(r *store.Reader, req *http.Request) (any, *apiFailure) {
	run, ok := findBenchRun(s, req.PathValue("id"))
	if !ok {
		return nil, failure(codeUnknownRoute, "no benchmark run with that id")
	}
	body := benchRunBody{Meta: runMeta(run), Candidates: []benchCandidateRef{},
		Leaderboard: []benchLeaderRow{}, Cases: []benchMatrixRow{}}
	if run.Report == nil {
		body.Provenance = map[string]sidecar{"ground_truth": {EpistemicState: "unreadable"},
			"track2": {EpistemicState: "unreadable"}, "calibration": {EpistemicState: "unreadable"}}
		return cleanBench(body)
	}
	gt, t2, prov := benchSidecars(run.Dir)
	body.Provenance = prov
	r2 := run.Report
	truth := map[int]string{}
	if gt != nil {
		for _, c := range gt.Cases {
			truth[c.CaseIndex] = c.Class
			if c.Override != "" {
				truth[c.CaseIndex] = c.Override
			}
		}
	}
	for i, cand := range r2.Candidates {
		specs := cellsForLabel(r2.Cells, cand.Label)
		ref := benchCandidateRef{Index: i, Label: cand.Label}
		if len(specs) > 0 {
			ref.Harness, ref.Model, ref.Thinking = specs[0].Candidate.Harness, specs[0].Candidate.Model, specs[0].Candidate.Thinking
		}
		body.Candidates = append(body.Candidates, ref)
		body.Leaderboard = append(body.Leaderboard, leaderRow(i, cand, ref, specs, t2))
	}
	for _, c := range r2.Cohort {
		body.Cases = append(body.Cases, matrixRow(c, r2.Candidates, r2.Cells, truth))
	}
	return cleanBench(body)
}

func cellsForLabel(cells []benchCell, label string) []benchCell {
	var out []benchCell
	for _, c := range cells {
		if c.Candidate.Label == label {
			out = append(out, c)
		}
	}
	return out
}

// benchTokens sums one candidate's recorded token counts by kind.
type benchTokens struct {
	Input      int64 `json:"input"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
	Output     int64 `json:"output"`
	Reasoning  int64 `json:"reasoning"`
	Total      int64 `json:"total"`
}

func tokensByKind(cells []benchCell) benchTokens {
	var t benchTokens
	add := func(dst *int64, src *int64) {
		if src != nil {
			*dst += *src
		}
	}
	for _, c := range cells {
		t.Total += c.Outcome.Tokens
		if tel := c.Telemetry; tel != nil {
			add(&t.Input, tel.InputTokens)
			add(&t.CacheRead, tel.CacheReadTokens)
			add(&t.CacheWrite, tel.CacheWriteTokens)
			add(&t.Output, tel.OutputTokens)
			add(&t.Reasoning, tel.ReasoningTokens)
		}
	}
	return t
}

func leaderRow(index int, cand benchCandidate, ref benchCandidateRef, cells []benchCell, t2 *benchTrack2File) benchLeaderRow {
	row := benchLeaderRow{Index: index, Label: cand.Label, Harness: ref.Harness, Model: ref.Model, Thinking: ref.Thinking,
		Cases: cand.Cases, Valid: cand.Valid, Agree: cand.Agree, FalsePass: cand.FalsePass, FalseReject: cand.FalseReject,
		Timeouts: cand.Timeouts, NoFooter: cand.NoFooter, Blocked: cand.Blocked, Errors: cand.Errors,
		RealDefectRecall: cand.RealDefectRecall, FalseAlarmRate: cand.FalseAlarmRate,
		AvgWallMS: cand.AvgWallMS, Tokens: tokensByKind(cells)}
	if cand.Cases > 0 {
		rate := float64(cand.Agree) / float64(cand.Cases)
		row.PassRate = &rate
	}
	var walls []int64
	for _, c := range cells {
		if c.Outcome.WallMS > 0 {
			walls = append(walls, c.Outcome.WallMS)
		}
	}
	if len(walls) > 0 {
		sort.Slice(walls, func(i, j int) bool { return walls[i] < walls[j] })
		mid := walls[len(walls)/2]
		if len(walls)%2 == 0 {
			mid = (walls[len(walls)/2-1] + walls[len(walls)/2]) / 2
		}
		row.MedianWallMS = &mid
	}
	if t2 != nil {
		total, n := 0, 0
		for _, t := range t2.Rows {
			if t.Candidate == cand.Label {
				total += t.Score
				n++
			}
		}
		if n > 0 {
			avg := float64(total) / float64(n)
			row.Track2AvgScore = &avg
		}
	}
	return row
}

// matrixRow builds one case row. A row disagrees when its verdicts differ, when any verdict
// differs from the baseline, or when a protocol failure sits beside a verdict.
func matrixRow(c benchCase, cands []benchCandidate, cells []benchCell, truth map[int]string) benchMatrixRow {
	row := benchMatrixRow{CaseIndex: c.Index, RunID: c.RunID, ItemID: c.ItemID,
		BaselineVerdict: c.BaselineVerdict, BaselineModel: c.BaselineModel,
		GroundTruthClass: truth[c.Index], Cells: []benchMatrixCell{}}
	verdicts := map[string]bool{}
	okCount, protoCount := 0, 0
	for i, cand := range cands {
		mc := benchMatrixCell{CandidateIndex: i, Label: cand.Label, Status: "absent"}
		for _, cell := range cells {
			if cell.Case.Index == c.Index && cell.Candidate.Label == cand.Label {
				mc.Status, mc.Verdict, mc.Error = cell.Outcome.Status, cell.Outcome.Verdict, cell.Error
				break
			}
		}
		switch {
		case mc.Status == "ok":
			okCount++
		case mc.Status != "absent":
			protoCount++
		}
		if mc.Verdict != "" {
			verdicts[mc.Verdict] = true
			if c.BaselineVerdict != "" && mc.Verdict != c.BaselineVerdict {
				row.Disagreement = true
			}
			if t := row.GroundTruthClass; (t == "real_defect" && mc.Verdict == "PASS") || ((t == "clean" || t == "false_alarm") && mc.Verdict == "FAIL") {
				row.Disagreement = true
			}
		}
		row.Cells = append(row.Cells, mc)
	}
	if len(verdicts) > 1 || (okCount > 0 && protoCount > 0) {
		row.Disagreement = true
	}
	return row
}

type benchText struct {
	Text           string `json:"text"`
	Truncated      bool   `json:"truncated"`
	EpistemicState string `json:"epistemic_state"`
	Note           string `json:"note,omitempty"`
}

type benchCheck struct {
	Command  string `json:"command"`
	ExitCode *int   `json:"exit_code"`
	IsError  bool   `json:"is_error"`
	Output   string `json:"output"`
}

type benchCellBody struct {
	RunID        string            `json:"run_id"`
	Case         benchMatrixRow    `json:"case"`
	Candidate    benchCandidateRef `json:"candidate"`
	Status       string            `json:"status"`
	Verdict      string            `json:"verdict"`
	VerdictNote  string            `json:"verdict_note,omitempty"`
	Committed    bool              `json:"committed"`
	Error        string            `json:"error,omitempty"`
	WallMS       int64             `json:"wall_ms"`
	Tokens       int64             `json:"tokens"`
	Telemetry    *benchTelemetry   `json:"telemetry,omitempty"`
	Diff         benchText         `json:"diff"`
	Reasoning    benchText         `json:"reasoning"`
	CheckOutputs []benchCheck      `json:"check_outputs"`
	Track2       sidecar           `json:"track2"`
	Calibration  sidecar           `json:"calibration"`
}

// benchRoots lists the directories a request searches, in order. Explicit --benchmarks-dir

// benchCellDetail answers GET /api/v1/benchmarks/{id}/cells/{caseIndex}/{candidate}.
func (s *server) benchCellDetail(r *store.Reader, req *http.Request) (any, *apiFailure) {
	run, ok := findBenchRun(s, req.PathValue("id"))
	if !ok || run.Report == nil {
		return nil, failure(codeUnknownRoute, "no readable benchmark run with that id")
	}
	caseIndex, err := strconv.Atoi(req.PathValue("caseIndex"))
	if err != nil {
		return nil, failure(codeUnknownRoute, "the case index is not a number")
	}
	candIndex, err := strconv.Atoi(req.PathValue("candidate"))
	rep := run.Report
	if err != nil || candIndex < 0 || candIndex >= len(rep.Candidates) {
		return nil, failure(codeUnknownRoute, "the candidate index is out of range")
	}
	label := rep.Candidates[candIndex].Label
	var cell *benchCell
	for i := range rep.Cells {
		if rep.Cells[i].Case.Index == caseIndex && rep.Cells[i].Candidate.Label == label {
			cell = &rep.Cells[i]
			break
		}
	}
	if cell == nil {
		return nil, failure(codeUnknownRoute, "no cell for that case and candidate")
	}
	_, t2, prov := benchSidecars(run.Dir)
	// The canonical run root is absolute, so a relative durable directory or work root cannot
	// make the confinement check compare a relative path with an absolute one.
	runRoot := run.Dir
	if abs, err := filepath.Abs(run.Dir); err == nil {
		runRoot = abs
	}
	if resolved, err := filepath.EvalSymlinks(runRoot); err == nil {
		runRoot = resolved
	}
	body := benchCellBody{RunID: run.ID, Status: cell.Outcome.Status, Verdict: cell.Outcome.Verdict,
		VerdictNote: cell.Outcome.VerdictNote, Committed: cell.Committed, Error: cell.Error,
		WallMS: cell.Outcome.WallMS, Tokens: cell.Outcome.Tokens, Calibration: prov["calibration"],
		Track2:    sidecar{EpistemicState: prov["track2"].EpistemicState, Note: prov["track2"].Note},
		Case:      benchMatrixRow{CaseIndex: cell.Case.Index, RunID: cell.Case.RunID, ItemID: cell.Case.ItemID, BaselineVerdict: cell.Case.BaselineVerdict, BaselineModel: cell.Case.BaselineModel, Cells: []benchMatrixCell{}},
		Candidate: benchCandidateRef{Index: candIndex, Label: label, Harness: cell.Candidate.Harness, Model: cell.Candidate.Model, Thinking: cell.Candidate.Thinking},
		Telemetry: cell.Telemetry,
		Diff:      readDiff(runRoot, cell.GitDiffFile, cell.Error),
		Reasoning: readReasoning(runRoot, cell.Artifact),
	}
	if t2 != nil && prov["track2"].EpistemicState == "recorded" {
		body.Track2 = sidecar{EpistemicState: "recorded", Note: "no Track 2 row for this cell"}
		for _, t := range t2.Rows {
			if t.Candidate == label && t.Case == cell.Case.RunID {
				body.Track2 = sidecar{EpistemicState: "recorded", Note: fmt.Sprintf("score %d, no_footer %t", t.Score, t.NoFooter)}
				break
			}
		}
	}
	for _, c := range cell.CheckOutputs {
		body.CheckOutputs = append(body.CheckOutputs, benchCheck{Command: c.Command, ExitCode: c.ExitCode, IsError: c.IsError, Output: c.Output})
	}
	if body.CheckOutputs == nil {
		body.CheckOutputs = []benchCheck{}
	}
	return cleanBench(body)
}

// readDiff reads the recorded diff from <run-root>/artifacts/<base>, bounded.
func readDiff(runRoot, recorded, cellError string) benchText {
	if recorded == "" {
		note := "no diff was captured"
		if cellError != "" {
			note = "no diff was captured; see the cell's error"
		}
		return benchText{EpistemicState: "unrecorded", Note: note}
	}
	text, truncated, state, note := readConfined(runRoot, recorded, benchDiffLimit, false)
	return benchText{Text: text, Truncated: truncated, EpistemicState: state, Note: note}
}

// readReasoning returns the assistant text of the recorded stream, bounded.
func readReasoning(runRoot, recorded string) benchText {
	text, truncated, state, note := readConfined(runRoot, recorded, benchReasonLimit, true)
	return benchText{Text: text, Truncated: truncated, EpistemicState: state, Note: note}
}

// readConfined opens <run-root>/artifacts/<base name of recorded>. It keeps only the base
// name, resolves symlinks, and refuses any file that resolves outside the run root.
func readConfined(runRoot, recorded string, limit int64, stream bool) (string, bool, string, string) {
	if recorded == "" {
		return "", false, "unrecorded", "nothing was recorded"
	}
	base := filepath.Base(recorded)
	if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return "", false, "unreadable", "the recorded path has no usable name"
	}
	path := filepath.Join(runRoot, "artifacts", base)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, "absent", "the artifact is not in the run directory"
		}
		return "", false, "unreadable", "the artifact cannot be opened"
	}
	rel, err := filepath.Rel(runRoot, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false, "unreadable", "the artifact resolves outside the run directory"
	}
	if stream {
		text, truncated, err := readAssistantText(resolved, limit)
		if err != nil {
			return "", false, "unreadable", "the stream cannot be read"
		}
		return text, truncated, "recorded", ""
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", false, "unreadable", "the file cannot be read"
	}
	if info.Size() > limit {
		f, err := os.Open(resolved)
		if err != nil {
			return "", false, "unreadable", "the file cannot be opened"
		}
		defer f.Close()
		buf := make([]byte, limit)
		n, _ := io.ReadFull(f, buf)
		return string(buf[:n]), true, "recorded", ""
	}
	raw, err := readBounded(resolved, limit)
	if err != nil {
		return "", false, "unreadable", "the file cannot be read"
	}
	return string(raw), false, "recorded", ""
}

// readAssistantText extracts the assistant text blocks of a pi JSON stream: every message_end or
// turn_end line whose role is assistant. It reads at most benchStreamLimit bytes.
func readAssistantText(path string, limit int64) (string, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	var out []string
	scanner := bufio.NewScanner(io.LimitReader(f, benchStreamLimit))
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for scanner.Scan() {
		var line struct {
			Type    string `json:"type"`
			Message struct {
				Role    string `json:"role"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(scanner.Bytes(), &line) != nil {
			continue
		}
		if (line.Type != "message_end" && line.Type != "turn_end") || line.Message.Role != "assistant" {
			continue
		}
		var parts []string
		for _, block := range line.Message.Content {
			if block.Type == "text" {
				parts = append(parts, block.Text)
			}
		}
		if len(parts) > 0 {
			out = append(out, strings.Join(parts, "\n"))
		}
	}
	text := strings.Join(out, "\n\n")
	streamClipped := false
	if st, err := os.Stat(path); err == nil && st.Size() > benchStreamLimit {
		streamClipped = true
	}
	if int64(len(text)) > limit {
		return text[:limit], true, nil
	}
	return text, streamClipped, nil
}

// cleanBench is the post-guard pass of design section 2.3. It records, before the guard runs,
// every copied string holding a currency character or an escape spelling of one. Then it runs
