package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// pricedBenchJSON is a run whose candidates, cells and telemetry carry every dollar field the
// producer records. The budget$ label keeps its currency character; budget is a separate row.
const pricedBenchJSON = `{"kind":"backtest.report","seat":"s","node":"n","created_at":"2026-01-01T00:00:00Z","dry_run":false,
"cohort":[{"Index":0,"RunID":"r0","ItemID":"item-a","BaselineVerdict":"PASS","BaselineModel":"m","BaselineCostUSD":1.5}],
"candidates":[
{"label":"cost-control","cases":1,"total_cost_usd":0.5,"actual_usd":0.4,"shadow_usd":0.3,"blended_usd":0.2,"mpi_effective_usd_per_mtok":1,"baseline_usd":2,"avg_usd":1,"effective_usd":1,"actual_basis":"x","shadow_basis":"y","mpi_profile":"z","mpi_index":1,"avg_wall_ms":1000,"agree":1,"valid":1,"timeouts":1},
{"label":"budget$","cases":1,"total_cost_usd":0.5,"avg_wall_ms":2000,"no_footer":1},
{"label":"budget","cases":1,"total_cost_usd":0.5,"avg_wall_ms":3000,"blocked":1,"errors":1}],
"cells":[
{"Case":{"Index":0,"RunID":"r0","ItemID":"item-a","BaselineVerdict":"PASS","BaselineModel":"m"},"Candidate":{"Label":"cost-control","Harness":"pi","Model":"p/m"},"Outcome":{"Status":"ok","Verdict":"PASS","Tokens":10,"WallMS":1000,"CostUSD":0.5},"Artifact":"work/artifacts/s0.jsonl","Error":"","Committed":true,"git_diff_file":"work/artifacts/d0.diff","check_outputs":[],"telemetry":{"accounting_provider":"pi","accounting_status":"ok","wall_ms":1000,"actual_usd":1.25,"by_model":[{"model":"p/m","input_tokens":5,"cost_usd":0.1,"actual_usd":1.25}]}},
{"Case":{"Index":0,"RunID":"r0","ItemID":"item-a","BaselineVerdict":"PASS","BaselineModel":"m"},"Candidate":{"Label":"budget$","Harness":"pi","Model":"p/m"},"Outcome":{"Status":"ok","Verdict":"FAIL","Tokens":10,"WallMS":2000,"CostUSD":0.5},"Artifact":"work/artifacts/s1.jsonl","Error":"","Committed":true,"git_diff_file":"work/artifacts/d1.diff","check_outputs":[],"telemetry":{"accounting_provider":"pi","accounting_status":"ok","wall_ms":2000}},
{"Case":{"Index":0,"RunID":"r0","ItemID":"item-a","BaselineVerdict":"PASS","BaselineModel":"m"},"Candidate":{"Label":"budget","Harness":"pi","Model":"p/m"},"Outcome":{"Status":"blocked","Tokens":10,"WallMS":3000,"CostUSD":0.5},"Artifact":"","Error":"blocked","Committed":false,"git_diff_file":"","check_outputs":[],"telemetry":{"accounting_provider":"pi","accounting_status":"ok","wall_ms":3000}}]}`

// pricedReasoning holds the copied reasoning lines the fixture names; each is one line of the
// assistant text block.
var pricedReasoning = []string{
	`{"actual_usd":1.25,"ok":true}`,
	`[{"key":"avg_usd","value":3}]`,
	`effective_usd=5`,
	`{"actual_u$sd":1.25}`,
	`effective_u€sd=5`,
	`{"co$st":1,"ok":true}`,
	`co€st=2`,
	`schema \u0024`,
	`£ kept`,
	`{"\u20ac":1}`,
	`{"\u0024schema":1}`,
}

// pricedDiff holds the diff lines the fixture names, including the plain $HOME and JSON-shaped
// context lines.
var pricedDiff = strings.Join([]string{
	`+$HOME/bin`,
	` {"$schema":1}`,
	`+{"\u0024schema":1}`,
	`+{"\u20ac":1}`,
	`+  "baseline_usd": 4,`,
	`+{"blended_usd":3}`,
	`+ActualUSD float64`,
	`+{"note":"{\"shadow_usd\":2}","mpi_profile":"list"}`,
	`+{"note":"{\"shadow_u\\u0024sd\":2}"}`,
	`+{"ok":"kept"}`,
}, "\n") + "\n"

// rfc3339Stamp matches an RFC3339 timestamp, the wall-clock form the snapshot writes.
var rfc3339Stamp = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)

// pricedRoutes names the three benchmark routes the fixture is served through.
func pricedRoutes(t *testing.T, h *serveHarness) map[string][]byte {
	t.Helper()
	bodies := map[string][]byte{}
	paths := []string{"/api/v1/benchmarks", "/api/v1/benchmarks/priced",
		"/api/v1/benchmarks/priced/cells/0/0", "/api/v1/benchmarks/priced/cells/0/1", "/api/v1/benchmarks/priced/cells/0/2"}
	for _, path := range paths {
		status, body := h.getRaw(path)
		if status != 200 {
			t.Fatalf("%s answered %d: %s", path, status, body)
		}
		assertBenchPriceless(t, path, body)
		bodies[path] = body
	}
	return bodies
}

func TestBenchRoutesServePricelessFullFixtureOnEveryRoute(t *testing.T) {
	root := t.TempDir()
	run := writeBenchRun(t, filepath.Join(root, "priced"), map[string]string{"report.json": pricedBenchJSON})
	if err := os.MkdirAll(filepath.Join(run, "artifacts"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"d0.diff": pricedDiff, "d1.diff": "+x\n",
		"s0.jsonl": assistantStream(t, strings.Join(pricedReasoning, "\n")), "s1.jsonl": assistantStream(t, "budget reply"),
	} {
		if err := os.WriteFile(filepath.Join(run, "artifacts", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h := newServeHarness(t)
	h.srv.benchmarksDirs = []string{root}
	bodies := pricedRoutes(t, h)

	var detail struct {
		Data struct {
			Leaderboard []struct {
				Label string `json:"label"`
			} `json:"leaderboard"`
			CurrencySymbolsRemoved []string `json:"currency_symbols_removed"`
		} `json:"data"`
	}
	if err := json.Unmarshal(bodies["/api/v1/benchmarks/priced"], &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Data.Leaderboard) != 3 || detail.Data.Leaderboard[0].Label != "cost-control" ||
		detail.Data.Leaderboard[1].Label != "budget" || detail.Data.Leaderboard[2].Label != "budget" {
		t.Errorf("leaderboard %+v, want cost-control, budget and budget as three rows", detail.Data.Leaderboard)
	}
	joined := strings.Join(detail.Data.CurrencySymbolsRemoved, ",")
	if !strings.Contains(joined, "leaderboard[1].label") || strings.Contains(joined, "leaderboard[2].label") {
		t.Errorf("currency disclosure %q: budget$ must list its label and budget must not", joined)
	}

	var drill struct {
		Data struct {
			Diff struct {
				Text string `json:"text"`
			} `json:"diff"`
			Reasoning struct {
				Text string `json:"text"`
			} `json:"reasoning"`
			CurrencySymbolsRemoved []string `json:"currency_symbols_removed"`
			PriceFieldsRemoved     []string `json:"price_fields_removed"`
		} `json:"data"`
	}
	if err := json.Unmarshal(bodies["/api/v1/benchmarks/priced/cells/0/0"], &drill); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(drill.Data.Diff.Text, "ActualUSD float64") || strings.Contains(drill.Data.Diff.Text, "$HOME") {
		t.Errorf("diff text %q: ActualUSD must survive and $HOME must be removed", drill.Data.Diff.Text)
	}
	if !strings.Contains(drill.Data.Reasoning.Text, `"ok":true`) || !strings.Contains(drill.Data.Reasoning.Text, `schema \u0024`) ||
		!strings.Contains(drill.Data.Reasoning.Text, "kept") {
		t.Errorf("reasoning text %q: ok, the escape text and the £ line must come back", drill.Data.Reasoning.Text)
	}
	cells := strings.Join(drill.Data.CurrencySymbolsRemoved, ",")
	if !strings.Contains(cells, "diff") || !strings.Contains(cells, "reasoning") {
		t.Errorf("drill-down disclosure %q must list the diff and reasoning text fields", cells)
	}
	if len(drill.Data.PriceFieldsRemoved) == 0 {
		t.Errorf("drill-down lists no price fields removed from copied text")
	}
	for path, body := range bodies {
		// Timestamps such as generated_at come from the wall clock and can contain any digit run
		// (for example "11.25815795Z"), so drop them before scanning for price values.
		scanned := rfc3339Stamp.ReplaceAllString(string(body), "")
		for _, bad := range []string{"1.25", "shadow_usd", "actual_usd", "avg_usd", "blended_usd", "baseline_usd", "effective_usd"} {
			if strings.Contains(scanned, bad) && bad != "shadow_usd" {
				t.Errorf("%s carries %q: %s", path, bad, body)
			}
		}
	}
}
