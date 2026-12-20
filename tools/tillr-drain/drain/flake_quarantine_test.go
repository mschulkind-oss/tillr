package drain

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestPreGateQuarantinesUnrelatedFlakeAndLetsCandidateProceed(t *testing.T) {
	const sel = "go-test:tools/m:example.com/m:TestFlaky"
	root := scratchUnderDurable(t)
	runGit(t, root, "init", "-q", "-b", "main")
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(root, "docs", "guide.md"), "base\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "base")
	base := runGit(t, root, "rev-parse", "HEAD")

	storePath := filepath.Join(root, ".tillr", "state.db")
	s, err := store.InitFixture(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	l := &Loop{cfg: LoopConfig{Root: root, Store: storePath, Report: io.Discard}}
	cand := &Candidate{
		ItemID:                "item-docs",
		RunID:                 "run-docs-1",
		BaseSHA:               base,
		HeadSHA:               base,
		CandidateChangedPaths: []string{"docs/guide.md"},
	}
	gate := GateOutcome{
		Outcome:               GateFailed,
		FailingChecks:         []string{sel},
		CandidateChangedPaths: []string{"docs/guide.md"},
		RepairDetail:          "flaky_test.go:10: timeout",
	}
	quarantined, err := l.tryPreGateFlakeQuarantine(context.Background(), cand, gate)
	if err != nil {
		t.Fatalf("tryPreGateFlakeQuarantine: %v", err)
	}
	if !quarantined {
		t.Fatal("expected unrelated pre-gate flake to be quarantined")
	}

	// Verify event and deduplicated repair item.
	db, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var evCount, itemCount int
	_ = db.ReadTx(context.Background(), func(r *store.Reader) error {
		_ = r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='drain.flake-quarantined' AND json_extract(payload,'$.source')='pre-gate'`).Scan(&evCount)
		_ = r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'fixer-main-%'`).Scan(&itemCount)
		return nil
	})
	if evCount != 1 {
		t.Fatalf("flake-quarantined event count = %d, want 1", evCount)
	}
	if itemCount != 1 {
		t.Fatalf("flake-repair item count = %d, want 1", itemCount)
	}

	// A second pre-gate/worker claim on the same selector must deduplicate into the same item.
	cand2 := &Candidate{
		ItemID:                "item-worker",
		RunID:                 "run-worker-1",
		BaseSHA:               base,
		HeadSHA:               base,
		CandidateChangedPaths: []string{"docs/other.md"},
		FlakeClaims: []FlakeClaimEntry{{
			Selector: sel,
			Evidence: "unrelated to docs/other.md",
			Output:   "flaky_test.go:10: timeout",
		}},
	}
	if err := l.evaluateWorkerFlakeClaims(context.Background(), *cand2); err != nil {
		t.Fatalf("evaluateWorkerFlakeClaims: %v", err)
	}
	var itemCountAfter int
	var workerEv string
	_ = db.ReadTx(context.Background(), func(r *store.Reader) error {
		_ = r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'fixer-main-%'`).Scan(&itemCountAfter)
		_ = r.QueryRow(`SELECT json_extract(payload,'$.worker_evidence') FROM events WHERE kind='drain.flake-quarantined' AND json_extract(payload,'$.source')='worker'`).Scan(&workerEv)
		return nil
	})
	if itemCountAfter != 1 {
		t.Fatalf("expected deduplicated repair item count = 1, got %d", itemCountAfter)
	}
	if !strings.Contains(workerEv, "unrelated to docs/other.md") {
		t.Fatalf("worker_evidence = %q, want worker evidence recorded", workerEv)
	}
}

func TestPreGateRefusesChangeCausedFailure(t *testing.T) {
	const sel = "go-test:tools/m:example.com/m:TestCalc"
	root := scratchUnderDurable(t)
	runGit(t, root, "init", "-q", "-b", "main")
	if err := os.MkdirAll(filepath.Join(root, "tools", "m"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(root, "tools", "m", "calc.go"), "base\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "base")
	base := runGit(t, root, "rev-parse", "HEAD")

	storePath := filepath.Join(root, ".tillr", "state.db")
	s, err := store.InitFixture(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	l := &Loop{cfg: LoopConfig{Root: root, Store: storePath, Report: io.Discard}}
	cand := &Candidate{
		ItemID:                "item-calc",
		RunID:                 "run-calc-1",
		BaseSHA:               base,
		HeadSHA:               base,
		CandidateChangedPaths: []string{"tools/m/calc.go"},
	}
	gate := GateOutcome{
		Outcome:               GateFailed,
		FailingChecks:         []string{sel},
		CandidateChangedPaths: []string{"tools/m/calc.go"},
		RepairDetail:          "calc_test.go:5: failed",
	}
	quarantined, err := l.tryPreGateFlakeQuarantine(context.Background(), cand, gate)
	if err != nil {
		t.Fatalf("tryPreGateFlakeQuarantine: %v", err)
	}
	if quarantined {
		t.Fatal("change-caused pre-gate failure must be refused, not quarantined")
	}
	_ = json.Valid(nil)
}

func readFileIfExists(path string) (string, error) {
	raw, err := os.ReadFile(path)
	return string(raw), err
}
