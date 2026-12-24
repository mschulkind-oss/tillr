package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRebaseTillrArtifactPath(t *testing.T) {
	tmp := t.TempDir()
	targetTillr := filepath.Join(tmp, "ctx", "other", ".tillr")
	targetLog := filepath.Join(targetTillr, "items", "foo", "scratch", "run-1.log")
	if err := os.MkdirAll(filepath.Dir(targetLog), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetLog, []byte("log\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	recorded := "/workspace/.tillr/items/foo/scratch/run-1.log"
	if got := rebaseTillrArtifactPath(targetTillr, recorded); got != targetLog {
		t.Fatalf("rebaseTillrArtifactPath = %q, want %q", got, targetLog)
	}

	missing := "/workspace/.tillr/items/foo/scratch/missing.log"
	if got := rebaseTillrArtifactPath(targetTillr, missing); got != missing {
		t.Fatalf("rebaseTillrArtifactPath(missing) = %q, want %q", got, missing)
	}

	if got := resolveRecordedArtifactPath(recorded, "", filepath.Join(tmp, "nonexistent", ".tillr"), targetTillr); got != targetLog {
		t.Fatalf("resolveRecordedArtifactPath = %q, want %q", got, targetLog)
	}
}

func TestResolveBacktestCaseCrossRepo(t *testing.T) {
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "ctx", "other")
	tillrDir := filepath.Join(repo, ".tillr")
	loopDir := filepath.Join(tillrDir, "loop")
	runID := "run-item-1-a1-n1"
	runDir := filepath.Join(loopDir, runID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "base_sha"), []byte("deadbeef\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "brief.md"), []byte("check it\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rebasedLog := filepath.Join(tillrDir, "items", "item-1", "scratch", runID+".log")
	if err := os.MkdirAll(filepath.Dir(rebasedLog), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rebasedLog, []byte("{\"type\":\"message_end\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rebasedReport := filepath.Join(tillrDir, "items", "item-1", "scratch", runID+".report.md")
	if err := os.WriteFile(rebasedReport, []byte("RESULT: done\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	refsBytes, err := json.Marshal([]map[string]string{
		{"kind": "log", "ref": "/workspace/.tillr/items/item-1/scratch/" + runID + ".log"},
		{"kind": "report", "ref": "/workspace/.tillr/items/item-1/scratch/" + runID + ".report.md"},
	})
	if err != nil {
		t.Fatal(err)
	}
	refs := string(refsBytes)
	c, reason := resolveBacktestCase(loopDir, repo, backtestRunRow{
		RunID:  runID,
		ItemID: "item-1",
		Seat:   "review",
		Refs:   &refs,
	})
	if reason != "" {
		t.Fatalf("resolveBacktestCase skipped with %q, want empty reason", reason)
	}
	if c.BaselineVerdict != "PASS" || c.BaseSHA != "deadbeef" {
		t.Fatalf("unexpected BacktestCase: %+v", c)
	}
}
