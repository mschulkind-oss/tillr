package drain_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/boundedoutput"
)

func TestStageFactsCarriedCapsPromptAndKeepsFullLog(t *testing.T) {
	f := newStageFixture(t, fencedItemRecord("item_041", "in-queue", "tools/tillr-drain"))
	spec := f.spec("lane-1")
	spec.BaseAdvanceNote = strings.Repeat("界", 4096/len("界")+100) + "\nunique-facts-tail"
	if err := f.stager().Stage(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	brief, err := os.ReadFile(filepath.Join(f.laneRoot, "lane-1", drain.BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	factsStart := strings.Index(string(brief), "## Facts carried\n\n")
	if factsStart < 0 {
		t.Fatal("staged brief missing Facts carried")
	}
	facts := string(brief)[factsStart+len("## Facts carried\n\n"):]
	if method := strings.Index(facts, "\n\n## Method"); method >= 0 {
		facts = facts[:method]
	}
	logPath := filepath.Join(f.laneRoot, "lane-1", "scratch", spec.RunID, "facts-carried.log")
	pointer := "[truncated; full output: " + logPath + "]"
	if !strings.Contains(facts, pointer) {
		t.Fatalf("Facts carried lacks full log pointer %q", pointer)
	}
	if len(facts) > boundedoutput.MaxBytes {
		t.Fatalf("Facts carried is %d bytes, want <= %d", len(facts), boundedoutput.MaxBytes)
	}
	full, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(full), "unique-facts-tail") {
		t.Fatal("Facts carried log did not preserve the full facts")
	}
}

// TestStageEvidenceFactsCarried: staging writes the run's evidence snapshot and a bounded log
// under its scratch directory and renders the trust contract and digest in "Facts carried"
// (D-ER4). The negative control is a base with no registry entry: the contract still shows,
// and it says so rather than naming a failure.
func TestStageEvidenceFactsCarried(t *testing.T) {
	t.Parallel()
	f := newStageFixture(t, fencedItemRecord("item_041", "in-queue", "tools/tillr-drain"))
	registry := filepath.Join(f.root, ".git", "tillr-gate", "evidence")
	for _, sub := range []string{"by-commit", "by-key", "logs"} {
		if err := os.MkdirAll(filepath.Join(registry, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(registry, "by-commit", f.base+".json"),
		`{"format":3,"commit":"`+f.base+`","tree":"t","checks":{"drain-suite":{"fingerprint":"fp1","result":"fail","time":"2026-11-28T00:00:00Z"},"gate-docs":{"fingerprint":"fp2","result":"pass","time":"2026-11-28T00:00:00Z"}}}`)
	writeFile(t, filepath.Join(registry, "logs", "fp1-run.log"), strings.Repeat("noise\n", 20000)+"--- FAIL: TestBoom\n")
	writeFile(t, filepath.Join(registry, "by-key", "fp1.fail.json"),
		`{"format":3,"cases":[{"name":"TestBoom","where":"boom_test.go:12","assertion":"got 1, want 2","reproduce":"go test ./drain -run '^TestBoom$'"}],"log_copy":"`+filepath.Join(registry, "logs", "fp1-run.log")+`"}`)
	if err := f.stager().Stage(context.Background(), f.spec("lane-1")); err != nil {
		t.Fatal(err)
	}
	scratchDir := filepath.Join(f.laneRoot, "lane-1", "scratch", "run-item_041-1")
	snapshot, err := os.ReadFile(filepath.Join(scratchDir, "evidence.json"))
	if err != nil {
		t.Fatalf("no evidence snapshot staged: %v", err)
	}
	if !strings.Contains(string(snapshot), "TestBoom") || !strings.Contains(string(snapshot), f.base) {
		t.Fatalf("snapshot lacks the recorded failure:\n%s", snapshot)
	}
	log, err := os.ReadFile(filepath.Join(scratchDir, "evidence-logs", "fp1.log"))
	if err != nil || len(log) > 64*1024 || !strings.Contains(string(log), "--- FAIL: TestBoom") {
		t.Fatalf("failure log not copied within its cap (len %d): %v", len(log), err)
	}
	brief, err := os.ReadFile(filepath.Join(f.laneRoot, "lane-1", drain.BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	facts := string(brief)[strings.Index(string(brief), "## Facts carried"):]
	for _, want := range []string{"$TILLR_EVIDENCE_FILE", "trust it", "reproduce only this case", "-count=5", "TestBoom", "got 1, want 2", "gate-docs"} {
		if !strings.Contains(facts, want) {
			t.Errorf("Facts carried lacks %q:\n%s", want, facts)
		}
	}

	bare := newStageFixture(t, fencedItemRecord("item_041", "in-queue", "tools/tillr-drain"))
	if err := bare.stager().Stage(context.Background(), bare.spec("lane-1")); err != nil {
		t.Fatal(err)
	}
	brief, _ = os.ReadFile(filepath.Join(bare.laneRoot, "lane-1", drain.BriefFile))
	if !strings.Contains(string(brief), "holds no recorded check result") || strings.Contains(string(brief), "TestBoom") {
		t.Errorf("unrecorded base should say so without naming a failure:\n%s", brief)
	}
}
