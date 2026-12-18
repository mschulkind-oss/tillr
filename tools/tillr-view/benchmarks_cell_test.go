package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cellBenchJSON is the report for the drill-down tests: case 0 has one cell per candidate.
// The budget candidate's cell has no diff and an error, the way a failed diff capture looks.
const cellBenchJSON = `{"kind":"backtest.report","seat":"s","node":"n","created_at":"2026-01-01T00:00:00Z","dry_run":false,
"cohort":[{"Index":0,"RunID":"r0","ItemID":"item-a","BaselineVerdict":"PASS","BaselineModel":"m"}],
"candidates":[{"label":"cost-control","cases":1,"agree":1,"valid":1,"avg_wall_ms":1000},{"label":"budget","cases":1,"blocked":1,"errors":1,"avg_wall_ms":2000}],
"cells":[
{"Case":{"Index":0,"RunID":"r0","ItemID":"item-a","BaselineVerdict":"PASS","BaselineModel":"m"},"Candidate":{"Label":"cost-control","Harness":"pi","Model":"p/m"},"Outcome":{"Status":"ok","Verdict":"PASS","Tokens":10,"WallMS":1000},"Artifact":"work/artifacts/s0.jsonl","Error":"","Committed":true,"git_diff_file":"work/artifacts/d0.diff","check_outputs":[]},
{"Case":{"Index":0,"RunID":"r0","ItemID":"item-a","BaselineVerdict":"PASS","BaselineModel":"m"},"Candidate":{"Label":"budget","Harness":"pi","Model":"p/m"},"Outcome":{"Status":"blocked","Tokens":10,"WallMS":2000},"Artifact":"","Error":"diff capture failed","Committed":false,"git_diff_file":"","check_outputs":[]}]}`

// writeCellRun lays out a run whose artifacts sit in its artifacts directory.
func writeCellRun(t *testing.T, dir, diff, stream string) string {
	t.Helper()
	writeBenchRun(t, dir, map[string]string{"report.json": cellBenchJSON})
	if err := os.MkdirAll(filepath.Join(dir, "artifacts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "artifacts", "d0.diff"), []byte(diff), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "artifacts", "s0.jsonl"), []byte(stream), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// assistantStream encodes one assistant text block per line in a pi JSON stream.
func assistantStream(t *testing.T, text string) string {
	t.Helper()
	line, err := json.Marshal(map[string]any{"type": "message_end",
		"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": text}}}})
	if err != nil {
		t.Fatal(err)
	}
	return string(line) + "\n"
}

type cellBody struct {
	Data struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Diff   struct {
			Text           string `json:"text"`
			Truncated      bool   `json:"truncated"`
			EpistemicState string `json:"epistemic_state"`
		} `json:"diff"`
		Reasoning struct {
			Text           string `json:"text"`
			Truncated      bool   `json:"truncated"`
			EpistemicState string `json:"epistemic_state"`
		} `json:"reasoning"`
	} `json:"data"`
}

func getCell(t *testing.T, h *serveHarness, run, cand string) (cellBody, []byte) {
	t.Helper()
	status, body := h.getRaw("/api/v1/benchmarks/" + run + "/cells/0/" + cand)
	if status != 200 {
		t.Fatalf("cell route answered %d: %s", status, body)
	}
	var out cellBody
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decoding cell: %v: %s", err, body)
	}
	return out, body
}

func TestBenchCellReadsDiffAndReasoningFromArtifacts(t *testing.T) {
	root := t.TempDir()
	writeCellRun(t, filepath.Join(root, "run"), "+added line\n", assistantStream(t, "the verdict is sound"))
	h := newServeHarness(t)
	h.srv.benchmarksDirs = []string{root}
	cell, body := getCell(t, h, "run", "0")
	if cell.Data.Diff.Text != "+added line\n" || cell.Data.Diff.EpistemicState != "recorded" {
		t.Errorf("diff %+v, want the recorded artifact", cell.Data.Diff)
	}
	if !strings.Contains(cell.Data.Reasoning.Text, "the verdict is sound") {
		t.Errorf("reasoning %+v, want the assistant text", cell.Data.Reasoning)
	}
	assertBenchPriceless(t, "cell", body)
}

func TestBenchCellFailedDiffCaptureIsUnrecordedBesideError(t *testing.T) {
	root := t.TempDir()
	writeCellRun(t, filepath.Join(root, "run"), "", "")
	h := newServeHarness(t)
	h.srv.benchmarksDirs = []string{root}
	cell, _ := getCell(t, h, "run", "1")
	if cell.Data.Error != "diff capture failed" {
		t.Errorf("error %q, want the recorded error beside the diff", cell.Data.Error)
	}
	if cell.Data.Diff.EpistemicState != "unrecorded" || cell.Data.Diff.Text != "" {
		t.Errorf("diff %+v, want an unrecorded diff, never an empty diff", cell.Data.Diff)
	}
}

func TestBenchCellRelativeWorkRootReadsByBaseName(t *testing.T) {
	// The recorded paths name "work/artifacts", a relative work root; only the base name is read.
	root := t.TempDir()
	writeCellRun(t, filepath.Join(root, "run"), "+rel\n", assistantStream(t, "relative"))
	h := newServeHarness(t)
	h.srv.benchmarksDirs = []string{root}
	cell, _ := getCell(t, h, "run", "0")
	if cell.Data.Diff.Text != "+rel\n" || !strings.Contains(cell.Data.Reasoning.Text, "relative") {
		t.Errorf("relative work root: diff %+v reasoning %+v", cell.Data.Diff, cell.Data.Reasoning)
	}
}

func TestBenchCellRelativeDurableDirectoryReads(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeCellRun(t, filepath.Join(root, "run"), "+relative root\n", assistantStream(t, "x"))
	rel, err := filepath.Rel(wd, root)
	if err != nil {
		t.Fatal(err)
	}
	h := newServeHarness(t)
	h.srv.benchmarksDirs = []string{rel}
	cell, _ := getCell(t, h, "run", "0")
	if cell.Data.Diff.Text != "+relative root\n" || cell.Data.Diff.EpistemicState != "recorded" {
		t.Errorf("relative durable directory %q: diff %+v", rel, cell.Data.Diff)
	}
}

func TestBenchCellMovedRunDirectoryReadsFromNewLocation(t *testing.T) {
	root := t.TempDir()
	first := writeCellRun(t, filepath.Join(root, "first"), "+moved\n", assistantStream(t, "moved"))
	moved := filepath.Join(root, "moved")
	if err := os.Rename(first, moved); err != nil {
		t.Fatal(err)
	}
	h := newServeHarness(t)
	h.srv.benchmarksDirs = []string{root}
	cell, _ := getCell(t, h, "moved", "0")
	if cell.Data.Diff.Text != "+moved\n" || cell.Data.Diff.EpistemicState != "recorded" {
		t.Errorf("moved run: diff %+v, want the artifact read from its new place", cell.Data.Diff)
	}
}

func TestBenchCellSymlinkEscapeIsRefused(t *testing.T) {
	root := t.TempDir()
	run := writeCellRun(t, filepath.Join(root, "run"), "", assistantStream(t, "ok"))
	secret := filepath.Join(root, "secret.diff")
	if err := os.WriteFile(secret, []byte("TOPSECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(run, "artifacts", "d0.diff")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(run, "artifacts", "d0.diff")); err != nil {
		t.Fatal(err)
	}
	h := newServeHarness(t)
	h.srv.benchmarksDirs = []string{root}
	cell, body := getCell(t, h, "run", "0")
	if cell.Data.Diff.EpistemicState != "unreadable" || strings.Contains(string(body), "TOPSECRET") {
		t.Errorf("symlink escape: diff %+v, want unreadable and no secret text", cell.Data.Diff)
	}
}

func TestBenchCellLargeDiffIsTruncated(t *testing.T) {
	root := t.TempDir()
	writeCellRun(t, filepath.Join(root, "run"), strings.Repeat("a", benchDiffLimit+10), assistantStream(t, "x"))
	h := newServeHarness(t)
	h.srv.benchmarksDirs = []string{root}
	cell, _ := getCell(t, h, "run", "0")
	if !cell.Data.Diff.Truncated || len(cell.Data.Diff.Text) != benchDiffLimit {
		t.Errorf("diff truncated=%t len=%d, want a bounded read", cell.Data.Diff.Truncated, len(cell.Data.Diff.Text))
	}
}

func TestBenchCellUnknownCandidateIsRefused(t *testing.T) {
	root := t.TempDir()
	writeCellRun(t, filepath.Join(root, "run"), "", "")
	h := newServeHarness(t)
	h.srv.benchmarksDirs = []string{root}
	if status, body := h.getRaw("/api/v1/benchmarks/run/cells/0/9"); status == 200 {
		t.Errorf("out-of-range candidate answered 200: %s", body)
	}
	if status, body := h.getRaw("/api/v1/benchmarks/run/cells/7/0"); status == 200 {
		t.Errorf("case with no cell answered 200: %s", body)
	}
}
