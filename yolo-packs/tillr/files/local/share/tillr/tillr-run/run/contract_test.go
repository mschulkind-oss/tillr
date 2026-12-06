package run_test

// Readers of tools/tillr-run/contract (docs/design/tillr-utility-contracts.md, slice 4). The
// files are written by tools/tillr-run/extract/contract_test.go; these tests read them and
// never type report bytes of their own (RI-15).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func contractFile(t *testing.T, rel string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "contract", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("reading contract/%s: %v", rel, err)
	}
	return string(raw)
}

func contractNames(t *testing.T, rel string) []string {
	t.Helper()
	var names []string
	for _, line := range strings.Split(contractFile(t, rel), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			names = append(names, line)
		}
	}
	return names
}

// TestRunReadsEveryContractedAdapterPlace: each name the extractor's contract lists is accepted
// by the run's own reader, so a place the extractor adds cannot be one the run refuses.
func TestRunReadsEveryContractedAdapterPlace(t *testing.T) {
	for place, read := range map[string]func(string, string) (string, error){
		"ending-capability": run.ReadEndingCapability,
		"pause-kind":        run.ReadPauseKind,
	} {
		for _, name := range contractNames(t, "places/"+place+".txt") {
			backends := filepath.Join(scratch(t), "backends")
			dir := filepath.Join(backends, "fixture")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, place), []byte(name+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			adapter := filepath.Join(dir, "run-fixture")
			if err := os.WriteFile(adapter, []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "extract-report"), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			got, err := read(backends, adapter)
			if err != nil || got != name {
				t.Errorf("%s %q: the run's reader answered %q, %v; want it accepted", place, name, got, err)
			}
		}
	}
}

// TestRunReadsTheContractedReportHeader: the run takes spend from the header the contract's
// report examples carry, and every example's keys are the contracted key list in order.
func TestRunReadsTheContractedReportHeader(t *testing.T) {
	keys := contractNames(t, "report/header-keys.txt")
	for _, name := range []string{"done", "missing", "ended"} {
		report := contractFile(t, "report/"+name+".md")
		head := strings.SplitN(report, "\n---\n", 2)[0]
		var got []string
		for _, line := range strings.Split(head, "\n")[2:] {
			if line != "" {
				got = append(got, strings.SplitN(line, ": ", 2)[0])
			}
		}
		if strings.Join(got, "|") != strings.Join(keys, "|") {
			t.Errorf("report/%s.md header keys %v differ from header-keys.txt %v", name, got, keys)
		}
	}
}

func checkOrUpdateRunContractFile(t *testing.T, rel string, want []byte) {
	t.Helper()
	path := filepath.Join("..", "contract", filepath.FromSlash(rel))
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
		t.Errorf("contract/%s differs from what tillr-run now produces; rewrite with TILLR_CONTRACT_UPDATE=1.\n--- committed\n%s\n--- produced\n%s", rel, got, want)
	}
}

func TestContractRunStates(t *testing.T) {
	states := []string{
		run.StateExited,
		run.StateFailedToStart,
		run.StateInterrupted,
		run.StatePaused,
		run.StateRunning,
		run.StateTimedOut,
	}
	sort.Strings(states)
	checkOrUpdateRunContractFile(t, "names/run-states.txt", []byte(strings.Join(states, "\n")+"\n"))
}

func TestContractSeedRuns(t *testing.T) {
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(scratch(t), "seed.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	code := 0
	rec := run.Record{
		RunID:        "run-seed-01",
		LaneID:       "lane-1",
		Backend:      "pi",
		State:        run.StateExited,
		ExitCode:     &code,
		EndCause:     run.EndNormalExit,
		StartedAt:    "2026-11-16T00:00:00Z",
		FinishedAt:   "2026-11-16T00:01:00Z",
		ArtifactRefs: []run.ArtifactRef{},
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := run.Apply(ctx, tx, record.Envelope{Kind: run.RecordKind, Payload: raw})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var b strings.Builder
	b.WriteString("-- Seed schema and example row produced by tillr-run/run.\n")
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		for _, tbl := range []string{"lanes", "runs"} {
			var ddl string
			if err := r.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&ddl); err != nil {
				return fmt.Errorf("read %s DDL: %w", tbl, err)
			}
			b.WriteString(ddl)
			b.WriteString(";\n")
		}
		var runID, laneID, backend, state, artifactRefs string
		var exitCode int
		var startedAt, finishedAt int64
		if err := r.QueryRow(
			`SELECT run_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs FROM runs WHERE run_id=?`,
			rec.RunID,
		).Scan(&runID, &laneID, &backend, &state, &exitCode, &startedAt, &finishedAt, &artifactRefs); err != nil {
			return fmt.Errorf("read seeded run: %w", err)
		}
		fmt.Fprintf(&b,
			"INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs) VALUES ('%s', NULL, '%s', '%s', '%s', %d, %d, %d, '%s');\n",
			runID, laneID, backend, state, exitCode, startedAt, finishedAt, artifactRefs,
		)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	checkOrUpdateRunContractFile(t, "seed/runs.sql", []byte(b.String()))
}
