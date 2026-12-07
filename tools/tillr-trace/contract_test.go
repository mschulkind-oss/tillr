package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func checkTraceContractFile(t *testing.T, rel string, want []byte) {
	t.Helper()
	path := filepath.Join("contract", filepath.FromSlash(rel))
	if os.Getenv("TILLR_CONTRACT_UPDATE") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("contract/%s is missing: %v (rewrite with TILLR_CONTRACT_UPDATE=1)", rel, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("contract/%s differs from what tillr-trace now produces; rewrite with TILLR_CONTRACT_UPDATE=1.\n--- committed\n%s\n--- produced\n%s", rel, got, want)
	}
}

func TestContractBashShimPlace(t *testing.T) {
	const shimName = "bash-shim.sh"
	if _, err := os.Stat(shimName); err != nil {
		t.Fatalf("%s missing: %v", shimName, err)
	}
	checkTraceContractFile(t, "places/bash-shim.txt", []byte(shimName+"\n"))
}

func TestContractShimExample(t *testing.T) {
	work := t.TempDir()
	traceDir := filepath.Join(work, "loop", "run-seed-01")
	if err := os.MkdirAll(traceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", "go test ./...")
	cmd.Dir = work
	cmd.Env = shimEnv(t, traceDir, "run-seed-01", "TILLR_REPO_ROOT="+work)
	_ = cmd.Run()

	rows := shimRows(t, traceDir)
	if len(rows) == 0 {
		t.Fatal("bash-shim.sh produced no proc-exec.jsonl row")
	}
	row := rows[0]
	wantKeys := []string{
		"cmd", "cwd", "duration_ms", "exit_code", "kind", "lane_id",
		"pid", "ppid", "repo_rel_cwd", "run_id", "seam", "span_id", "ts", "ts_end",
	}
	gotKeys := make([]string, 0, len(row))
	for k := range row {
		gotKeys = append(gotKeys, k)
	}
	sort.Strings(gotKeys)
	if strings.Join(gotKeys, ",") != strings.Join(wantKeys, ",") {
		t.Fatalf("shim keys = %v, want %v", gotKeys, wantKeys)
	}
	// Pin deterministic example values for the dynamic runtime fields.
	row["ts"] = "2026-11-16T00:00:01.000Z"
	row["ts_end"] = "2026-11-16T00:00:02.000Z"
	row["duration_ms"] = 1000
	row["pid"] = 1001
	row["ppid"] = 1000
	row["cwd"] = "/workspace"
	row["repo_rel_cwd"] = "."
	row["exit_code"] = 0
	row["span_id"] = "sh-00001"
	pretty, err := json.MarshalIndent(row, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	checkTraceContractFile(t, "shim/proc-exec.json", append(pretty, '\n'))
}

func seedContractStore(t *testing.T, storePath string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(storePath), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, rel := range []string{
		filepath.Join("..", "tillr-run", "contract", "seed", "runs.sql"),
		filepath.Join("..", "tillr-drain", "contract", "seed", "dispatches.sql"),
	} {
		raw, err := os.ReadFile(rel)
		if err != nil {
			t.Fatalf("read seed %s: %v", rel, err)
		}
		if _, err := db.Exec(string(raw)); err != nil {
			t.Fatalf("exec seed %s: %v", rel, err)
		}
	}
}

func renderRunContractDoc(t *testing.T, work, runID string) []byte {
	t.Helper()
	t.Chdir(work)

	c, err := newCorpus("trace", "state.db", "loop")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	known, err := c.known(runID)
	if err != nil {
		t.Fatal(err)
	}
	if known {
		if err := c.load([]string{runID}, nil, true); err != nil {
			t.Fatal(err)
		}
	}
	doc := qRun(c.DB, runID)
	doc.ShimRefusals, doc.ShimBypasses = runShimRecords(runID, c.runDirs()[runID])
	for i := range doc.Events {
		if doc.Events[i].Kind == Unreadable {
			doc.Events[i].TsStart = "2026-11-16T00:02:00.000Z"
		}
	}
	for i := range doc.Claims {
		doc.Claims[i].ObservedAt = "2026-11-16T00:02:00Z"
	}
	var buf bytes.Buffer
	if err := writeRun(doc, &buf); err != nil {
		t.Fatal(err)
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, buf.Bytes(), "", "  "); err != nil {
		t.Fatal(err)
	}
	pretty.WriteByte('\n')
	return pretty.Bytes()
}

func renderInSubtest(t *testing.T, name, work, runID string) []byte {
	t.Helper()
	var out []byte
	t.Run(name, func(t *testing.T) {
		out = renderRunContractDoc(t, work, runID)
	})
	return out
}

func TestContractRunExamples(t *testing.T) {
	// 1. Canary run (full log + proc-exec.jsonl + store seed).
	work := t.TempDir()
	storePath := filepath.Join(work, "state.db")
	seedContractStore(t, storePath)
	loopDir := filepath.Join(work, "loop")
	runDir := filepath.Join(loopDir, "run-seed-01")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	canaryLog, err := os.ReadFile(filepath.Join("testdata", "canary-run.log"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "run-seed-01.log"), canaryLog, 0o644); err != nil {
		t.Fatal(err)
	}
	procLine := `{"kind":"proc.exec","seam":"bash-shim","ts":"2026-11-12T19:10:02.000Z","ts_end":"2026-11-12T19:10:03.000Z","duration_ms":1000,"run_id":"run-seed-01","lane_id":"lane-1","pid":1001,"ppid":1000,"cwd":"/workspace","repo_rel_cwd":".","exit_code":0,"span_id":"sh-00001","cmd":"go test ./..."}` + "\n"
	if err := os.WriteFile(filepath.Join(runDir, "proc-exec.jsonl"), []byte(procLine), 0o644); err != nil {
		t.Fatal(err)
	}
	checkTraceContractFile(t, "run/canary.json", renderInSubtest(t, "canary", work, "run-seed-01"))

	// 2. Run without a log (seeded in store, empty loop dir).
	workNoLog := t.TempDir()
	storeNoLog := filepath.Join(workNoLog, "state.db")
	seedContractStore(t, storeNoLog)
	checkTraceContractFile(t, "run/no-log.json", renderInSubtest(t, "no-log", workNoLog, "run-seed-01"))

	// 3. Unknown run.
	checkTraceContractFile(t, "run/unknown.json", renderInSubtest(t, "unknown", workNoLog, "run-unknown"))
}
