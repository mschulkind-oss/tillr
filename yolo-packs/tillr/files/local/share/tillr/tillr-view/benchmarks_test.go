package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// benchReportJSON is a report with three candidates whose labels carry the price-named
// fixtures: a plain cost-control label, budget$ (a currency character in the label) and budget.
// Every candidate carries the dollar fields the producer records, which no response may copy.
const benchReportJSON = `{"schema_version":1,"kind":"backtest.report","seat":"s","node":"n",
"created_at":"2026-01-01T00:00:00Z","dry_run":false,
"cohort":[{"Index":0,"RunID":"r0","ItemID":"item-a","BaselineVerdict":"PASS","BaselineModel":"m","BaselineCostUSD":1.5,"BaselineTokens":10,"BaselineWallMS":100}],
"candidates":[
{"label":"cost-control","cases":1,"total_cost_usd":0.5,"actual_usd":0.4,"shadow_usd":0.3,"blended_usd":0.2,"mpi_effective_usd_per_mtok":1,"baseline_usd":2,"avg_usd":1,"effective_usd":1,"actual_basis":"x","shadow_basis":"y","mpi_profile":"z","mpi_index":1,"total_tokens":10,"avg_wall_ms":1000,"agree":1,"false_pass":0,"false_reject":0,"timeouts":1,"no_footer":0,"blocked":0,"valid":1,"errors":0,"real_defect_recall":null,"false_alarm_rate":null},
{"label":"budget$","cases":1,"total_cost_usd":0.5,"total_tokens":10,"avg_wall_ms":2000,"agree":0,"false_pass":0,"false_reject":0,"timeouts":0,"no_footer":1,"blocked":0,"valid":0,"errors":0,"real_defect_recall":null,"false_alarm_rate":null},
{"label":"budget","cases":1,"total_cost_usd":0.5,"total_tokens":10,"avg_wall_ms":3000,"agree":0,"false_pass":0,"false_reject":0,"timeouts":0,"no_footer":0,"blocked":1,"valid":0,"errors":1,"real_defect_recall":null,"false_alarm_rate":null}],
"cells":[
{"Case":{"Index":0,"RunID":"r0","ItemID":"item-a","BaselineVerdict":"PASS","BaselineModel":"m"},"Candidate":{"Label":"cost-control","Harness":"pi","Model":"p/m","Thinking":""},"Outcome":{"Status":"ok","Verdict":"PASS","Tokens":10,"WallMS":1000,"CostUSD":0.5},"Artifact":"artifacts/s0.jsonl","Error":"","Committed":true,"git_diff_file":"artifacts/d0.diff","check_outputs":[],"telemetry":{"accounting_provider":"pi","accounting_status":"ok","wall_ms":1000,"actual_usd":1.25,"by_model":[{"model":"p/m","input_tokens":5,"cost_usd":0.1}]}},
{"Case":{"Index":0,"RunID":"r0","ItemID":"item-a","BaselineVerdict":"PASS","BaselineModel":"m"},"Candidate":{"Label":"budget$","Harness":"pi","Model":"p/m","Thinking":""},"Outcome":{"Status":"ok","Verdict":"FAIL","Tokens":10,"WallMS":2000,"CostUSD":0.5},"Artifact":"artifacts/s1.jsonl","Error":"","Committed":true,"git_diff_file":"artifacts/d1.diff","check_outputs":[],"telemetry":{"accounting_provider":"pi","accounting_status":"ok","wall_ms":2000}},
{"Case":{"Index":0,"RunID":"r0","ItemID":"item-a","BaselineVerdict":"PASS","BaselineModel":"m"},"Candidate":{"Label":"budget","Harness":"pi","Model":"p/m","Thinking":""},"Outcome":{"Status":"blocked","Verdict":"","Tokens":10,"WallMS":3000,"CostUSD":0.5},"Artifact":"","Error":"blocked","Committed":false,"git_diff_file":"","check_outputs":[],"telemetry":{"accounting_provider":"pi","accounting_status":"ok","wall_ms":3000}}]}`

// writeBenchRun lays out one run directory from a name-to-body map.
func writeBenchRun(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// compactBench strips insignificant whitespace so substring checks see the wire spelling.
func compactBench(t *testing.T, body []byte) string {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, body); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

type benchListed struct {
	Data struct {
		SearchedDirs []string `json:"searched_dirs"`
		Runs         []struct {
			RunID          string `json:"run_id"`
			EpistemicState string `json:"epistemic_state"`
			Note           string `json:"note"`
		} `json:"runs"`
	} `json:"data"`
}

func listBenchRuns(t *testing.T, h *serveHarness) (benchListed, []byte) {
	t.Helper()
	status, body := h.getRaw("/api/v1/benchmarks")
	if status != 200 {
		t.Fatalf("list status %d: %s", status, body)
	}
	var out benchListed
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decoding list: %v: %s", err, body)
	}
	return out, body
}

// assertBenchPriceless fails when a body carries a currency character, a price key, or a key containing cost.
func assertBenchPriceless(t *testing.T, path string, body []byte) {
	t.Helper()
	if strings.ContainsAny(string(body), "$€£¥") {
		t.Errorf("%s carries a currency character: %s", path, body)
	}
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("%s is not JSON: %v", path, err)
	}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, child := range x {
				lower := strings.ToLower(k)
				if strings.Contains(lower, "cost") || strings.Contains(lower, "usd") || regexp.MustCompile(`^(actual_basis|shadow_basis|mpi_profile|mpi_index)$`).MatchString(lower) {
					t.Errorf("%s has price key %q", path, k)
				}
				walk(child)
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	walk(decoded)
}

func TestBenchEmptyDiscoveryAnswersEmptyRunsWithSearchedRoots(t *testing.T) {
	durable := t.TempDir()
	t.Setenv("YOLO_DURABLE_DIR", durable)
	h := newServeHarness(t)
	listed, body := listBenchRuns(t, h)
	if !strings.Contains(compactBench(t, body), `"runs":[]`) {
		t.Errorf("empty discovery does not answer runs: []: %s", body)
	}
	want := []string{filepath.Join(durable, "tillr-backtest"), filepath.Join(durable, "tillr-benchmark")}
	if fmt.Sprint(listed.Data.SearchedDirs) != fmt.Sprint(want) {
		t.Errorf("searched roots %v, want %v", listed.Data.SearchedDirs, want)
	}
}

func TestBenchDefaultDiscoveryReadsBothBacktestRootsAndSkipsMissing(t *testing.T) {
	durable := t.TempDir()
	t.Setenv("YOLO_DURABLE_DIR", durable)
	writeBenchRun(t, filepath.Join(durable, "tillr-benchmark", "bench-one"), map[string]string{"report.json": benchReportJSON})
	h := newServeHarness(t)
	listed, _ := listBenchRuns(t, h)
	if len(listed.Data.Runs) != 1 || listed.Data.Runs[0].RunID != "bench-one" || listed.Data.Runs[0].EpistemicState != "recorded" {
		t.Fatalf("default discovery listed %+v, want bench-one recorded", listed.Data.Runs)
	}
}

func TestBenchCorruptReportStaysListedUnreadable(t *testing.T) {
	root := t.TempDir()
	writeBenchRun(t, filepath.Join(root, "broken"), map[string]string{"report.json": `{"kind":`})
	h := newServeHarness(t)
	h.srv.benchmarksDirs = []string{root, filepath.Join(root, "missing-root")}
	listed, _ := listBenchRuns(t, h)
	if len(listed.Data.Runs) != 1 || listed.Data.Runs[0].EpistemicState != "unreadable" {
		t.Fatalf("corrupt report listed as %+v, want one unreadable run", listed.Data.Runs)
	}
	status, body := h.getRaw("/api/v1/benchmarks/broken")
	if status != 200 {
		t.Fatalf("detail of unreadable run answered %d: %s", status, body)
	}
	assertBenchPriceless(t, "/api/v1/benchmarks/broken", body)
}

func TestBenchTrack2FileNamedReviewJSONIsLoaded(t *testing.T) {
	root := t.TempDir()
	track2 := `{"kind":"backtest.track2","rows":[{"candidate":"cost-control","case":"r0","score":3,"no_footer":false}]}`
	writeBenchRun(t, filepath.Join(root, "run"), map[string]string{"report.json": benchReportJSON, "review.json": track2})
	h := newServeHarness(t)
	h.srv.benchmarksDirs = []string{root}
	status, body := h.getRaw("/api/v1/benchmarks/run")
	if status != 200 {
		t.Fatalf("detail answered %d: %s", status, body)
	}
	var detail struct {
		Data struct {
			Provenance map[string]struct {
				EpistemicState string `json:"epistemic_state"`
			} `json:"provenance"`
			Leaderboard []struct {
				Label          string   `json:"label"`
				Track2AvgScore *float64 `json:"track2_avg_score"`
			} `json:"leaderboard"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Data.Provenance["track2"].EpistemicState != "recorded" {
		t.Fatalf("track2 provenance %+v, want recorded from review.json", detail.Data.Provenance["track2"])
	}
	if len(detail.Data.Leaderboard) == 0 || detail.Data.Leaderboard[0].Track2AvgScore == nil || *detail.Data.Leaderboard[0].Track2AvgScore != 3 {
		t.Fatalf("track2 score not carried to the leaderboard: %s", body)
	}
}

func TestBenchTwoCompetingTrack2FilesAreUnreadableAndNamed(t *testing.T) {
	root := t.TempDir()
	track2 := `{"kind":"backtest.track2","rows":[]}`
	writeBenchRun(t, filepath.Join(root, "run"), map[string]string{"report.json": benchReportJSON, "review.json": track2, "other.json": track2})
	h := newServeHarness(t)
	h.srv.benchmarksDirs = []string{root}
	status, body := h.getRaw("/api/v1/benchmarks/run")
	if status != 200 {
		t.Fatalf("detail answered %d: %s", status, body)
	}
	for _, name := range []string{"review.json", "other.json"} {
		if !strings.Contains(string(body), name) {
			t.Errorf("competing Track 2 files not named %s: %s", name, body)
		}
	}
	if !strings.Contains(compactBench(t, body), `"epistemic_state":"unreadable"`) {
		t.Errorf("competing Track 2 files not unreadable: %s", body)
	}
}

func TestBenchAbsentAndMalformedSidecarsAreNeverZeroOrPass(t *testing.T) {
	root := t.TempDir()
	writeBenchRun(t, filepath.Join(root, "absent"), map[string]string{"report.json": benchReportJSON})
	writeBenchRun(t, filepath.Join(root, "malformed"), map[string]string{"report.json": benchReportJSON, "ground-truth.json": `{"kind":"other"}`, "calibration.json": `[1]`})
	h := newServeHarness(t)
	h.srv.benchmarksDirs = []string{root}
	for run, want := range map[string]string{"absent": "unrecorded", "malformed": "unreadable"} {
		status, body := h.getRaw("/api/v1/benchmarks/" + run)
		if status != 200 {
			t.Fatalf("%s answered %d: %s", run, status, body)
		}
		var detail struct {
			Data struct {
				Provenance map[string]struct {
					EpistemicState string `json:"epistemic_state"`
				} `json:"provenance"`
				Cases []struct {
					GroundTruthClass string `json:"ground_truth_class"`
				} `json:"cases"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &detail); err != nil {
			t.Fatal(err)
		}
		if got := detail.Data.Provenance["ground_truth"].EpistemicState; got != want {
			t.Errorf("%s ground_truth provenance %q, want %q", run, got, want)
		}
		if got := detail.Data.Provenance["calibration"].EpistemicState; got != want {
			t.Errorf("%s calibration provenance %q, want %q", run, got, want)
		}
		if len(detail.Data.Cases) != 1 || detail.Data.Cases[0].GroundTruthClass != "" {
			t.Errorf("%s invented a ground truth class: %s", run, body)
		}
	}
}

func TestBenchRoutesServePricelessFixtureWithLabels(t *testing.T) {
	root := t.TempDir()
	writeBenchRun(t, filepath.Join(root, "priced"), map[string]string{"report.json": benchReportJSON})
	h := newServeHarness(t)
	h.srv.benchmarksDirs = []string{root}

	_, listBody := listBenchRuns(t, h)
	assertBenchPriceless(t, "/api/v1/benchmarks", listBody)

	status, body := h.getRaw("/api/v1/benchmarks/priced")
	if status != 200 {
		t.Fatalf("run route answered %d: %s", status, body)
	}
	assertBenchPriceless(t, "/api/v1/benchmarks/priced", body)

	var detail struct {
		Data struct {
			Leaderboard []struct {
				Label    string `json:"label"`
				Timeouts int    `json:"timeouts"`
				NoFooter int    `json:"no_footer"`
				Blocked  int    `json:"blocked"`
				Errors   int    `json:"errors"`
				Cases    int    `json:"cases"`
			} `json:"leaderboard"`
			Cases []struct {
				Disagreement bool `json:"disagreement"`
				Cells        []struct {
					Label string `json:"label"`
				} `json:"cells"`
			} `json:"cases"`
			CurrencySymbolsRemoved []string `json:"currency_symbols_removed"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatal(err)
	}
	labels := []string{}
	for _, row := range detail.Data.Leaderboard {
		labels = append(labels, row.Label)
	}
	if fmt.Sprint(labels) != "[cost-control budget budget]" {
		t.Errorf("leaderboard labels %v, want cost-control, budget and budget as separate rows", labels)
	}
	if len(detail.Data.Leaderboard) != 3 {
		t.Fatalf("leaderboard has %d rows, want 3", len(detail.Data.Leaderboard))
	}
	if d := detail.Data.Leaderboard[0]; d.Timeouts != 1 || d.Cases != 1 {
		t.Errorf("cost-control row %+v, want timeouts 1", d)
	}
	if d := detail.Data.Leaderboard[1]; d.NoFooter != 1 {
		t.Errorf("budget$ row %+v, want no_footer 1 kept apart from verdicts", d)
	}
	if d := detail.Data.Leaderboard[2]; d.Blocked != 1 || d.Errors != 1 {
		t.Errorf("budget row %+v, want blocked 1 and errors 1", d)
	}
	if len(detail.Data.Cases) != 1 || len(detail.Data.Cases[0].Cells) != 3 || !detail.Data.Cases[0].Disagreement {
		t.Errorf("matrix %+v, want one row of three cells flagged as disagreement", detail.Data.Cases)
	}
	if !strings.Contains(strings.Join(detail.Data.CurrencySymbolsRemoved, ","), "leaderboard[1].label") {
		t.Errorf("budget$ label not disclosed in currency_symbols_removed: %v", detail.Data.CurrencySymbolsRemoved)
	}
	if strings.Contains(strings.Join(detail.Data.CurrencySymbolsRemoved, ","), "leaderboard[2].label") {
		t.Errorf("budget label wrongly disclosed: %v", detail.Data.CurrencySymbolsRemoved)
	}
}
