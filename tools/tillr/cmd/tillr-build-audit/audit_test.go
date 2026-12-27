package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func entry(result string) buildEntry {
	return buildEntry{
		TS:            "2026-01-01T00:00:00Z",
		Binary:        "tillr-run",
		ModuleTreeSHA: "abc123",
		CommitSHA:     "def456",
		Trimpath:      true,
		Result:        result,
	}
}

func TestBuildAuditPassesWhenSecondBuildIsCacheHit(t *testing.T) {
	report := reconcile([]buildEntry{entry("rebuilt"), entry("cache_hit")})
	if report.failed() {
		t.Fatalf("cache hit after one rebuild was flagged: %+v", report)
	}
	if report.Hits != 1 || report.Rebuilds != 1 {
		t.Fatalf("hits=%d rebuilds=%d, want 1 and 1", report.Hits, report.Rebuilds)
	}
}

func TestBuildAuditFlagsDuplicateRebuild(t *testing.T) {
	report := reconcile([]buildEntry{entry("rebuilt"), entry("rebuilt")})
	if len(report.Duplicates) != 1 || report.Duplicates[0].Rebuilds != 2 {
		t.Fatalf("duplicate rebuild not flagged: %+v", report.Duplicates)
	}
	if !report.failed() {
		t.Fatal("duplicate rebuild did not fail the strict check")
	}
}

func TestBuildAuditFlagsBuildWithoutTrimpath(t *testing.T) {
	plain := entry("rebuilt")
	plain.Trimpath = false
	report := reconcile([]buildEntry{plain})
	if len(report.NoTrimpath) != 1 || !report.failed() {
		t.Fatalf("build without -trimpath not flagged: %+v", report)
	}
}

func TestBuildAuditReadsTelemetryLines(t *testing.T) {
	log := `{"ts":"2026-01-01T00:00:00Z","binary":"tillr-run","module_tree_sha":"abc123","commit_sha":"def456","cgo_enabled":false,"trimpath":true,"result":"rebuilt","duration_ms":12,"workspace":"/w","launch_id":"l1"}

{"ts":"2026-01-01T00:00:01Z","binary":"tillr-run","module_tree_sha":"abc123","commit_sha":"def456","cgo_enabled":false,"trimpath":true,"result":"cache_hit","duration_ms":1,"workspace":"/w","launch_id":"l2"}
`
	entries, err := readLog(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	if report := reconcile(entries); report.failed() || report.Hits != 1 {
		t.Fatalf("parsed log reconciled wrong: %+v", report)
	}
	if _, err := readLog(strings.NewReader(`{"binary":"x","result":"maybe"}` + "\n")); err == nil {
		t.Fatal("unknown result was accepted")
	}
}

func TestBuildAuditStrictExitCode(t *testing.T) {
	log := t.TempDir() + "/telemetry.jsonl"
	writeLog(t, log, `{"binary":"tillr-run","module_tree_sha":"abc","cgo_enabled":false,"trimpath":true,"result":"rebuilt"}`+"\n"+
		`{"binary":"tillr-run","module_tree_sha":"abc","cgo_enabled":false,"trimpath":true,"result":"rebuilt"}`+"\n")
	var out, errOut bytes.Buffer
	if code := run([]string{"--log", log}, &out, &errOut); code != 0 {
		t.Fatalf("non-strict run exited %d", code)
	}
	if code := run([]string{"--log", log, "--strict"}, &out, &errOut); code != 1 {
		t.Fatalf("strict run with a duplicate exited %d, want 1", code)
	}
	if !strings.Contains(out.String(), "duplicate rebuild: tillr-run") {
		t.Fatalf("report did not name the duplicate:\n%s", out.String())
	}
}

func writeLog(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBuildAuditDocsOnlyCommitIsNotDuplicate(t *testing.T) {
	// A docs-only commit moves the green commit, so the binary embeds a new stamp and is
	// rebuilt once at the new commit. Two builds of the same tree at two commits are two keys.
	before := entry("rebuilt")
	after := entry("rebuilt")
	after.CommitSHA = "9999999"
	if report := reconcile([]buildEntry{before, after}); report.failed() {
		t.Fatalf("rebuild at a new green commit was flagged as duplicate: %+v", report.Duplicates)
	}
}

func TestBuildAuditKeepsProofAndUnprovedBuildsApart(t *testing.T) {
	proved := entry("rebuilt")
	proved.ProofHash = "aaa"
	unproved := entry("rebuilt")
	unproved.ProofHash = "bbb"
	if report := reconcile([]buildEntry{proved, unproved}); report.failed() {
		t.Fatalf("proved and unproved builds at one commit were flagged as duplicate: %+v", report.Duplicates)
	}
}

func TestBuildAuditFlagsRebuildAtSameCommitAndProof(t *testing.T) {
	first := entry("rebuilt")
	first.CommitSHA = "def456"
	first.ProofHash = "aaa"
	second := first
	if report := reconcile([]buildEntry{first, second}); len(report.Duplicates) != 1 {
		t.Fatalf("same binary, tree, commit and proof rebuilt twice not flagged: %+v", report)
	}
}
