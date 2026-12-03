package drain

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/flakequarantine"
	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPostGateQuarantinesUnrelatedFlakeAndAdvancesGreen(t *testing.T) {
	const sel = "go-test:tools/m:example.com/m:TestFlaky"
	calls := 0
	judge := func(_ context.Context, _ string, only string) ([]HeavyCheck, error) {
		calls++
		if only == "" && calls == 1 {
			return []HeavyCheck{{
				CheckID:      "unit",
				Result:       "fail",
				FailingUnits: []string{sel},
				Detail:       "flaky_test.go:12: transient timeout",
			}}, nil
		}
		return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
	}
	h := newRevertHarness(t, judge)
	if err := os.MkdirAll(filepath.Join(h.root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	landed := h.land("item-docs", "docs/readme.md", "docs update\n")

	h.proof()

	// Culprit was NOT reverted because the failure was judged an unrelated flake.
	if got := h.query(`SELECT json_extract(payload,'$.result') FROM events WHERE kind='drain.revert'`); len(got) != 0 {
		t.Fatalf("unrelated flake should not trigger revert, got %v", got)
	}
	// Quarantined test was added to disabled-tests.json.
	list, err := disabledtests.Load(filepath.Join(h.root, settings.DefaultDisabledTests))
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Disabled) != 1 || list.Disabled[0].Selector != sel {
		t.Fatalf("disabled list = %+v, want [%s]", list.Disabled, sel)
	}
	// One deduplicated flake-repair item was filed.
	if fixers := h.fixers(); len(fixers) != 1 || fixers[0] != TrunkFixerID(landed) {
		t.Fatalf("fixers = %v, want [%s]", fixers, TrunkFixerID(landed))
	}
	// Judgment evidence event was recorded.
	if ev := h.query(`SELECT json_extract(payload,'$.source') FROM events WHERE kind='drain.flake-quarantined'`); len(ev) != 1 || ev[0] != flakequarantine.SourcePostGate {
		t.Fatalf("flake-quarantined events = %v, want [%s]", ev, flakequarantine.SourcePostGate)
	}
}

func TestPostGateAutoRevertsChangeCausedFailureWithoutDisabling(t *testing.T) {
	const sel = "go-test:tools/m:example.com/m:TestCalc"
	judge := func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
		// Pass on green base (when calc.go has "v1"), fail on culprit (when calc.go has "v2").
		raw, err := readFileIfExists(filepath.Join(dir, "tools", "m", "calc.go"))
		if err == nil && strings.Contains(raw, "v2") {
			return []HeavyCheck{{
				CheckID:      "unit",
				Result:       "fail",
				FailingUnits: []string{sel},
				Detail:       "calc_test.go:9: expected v1",
			}}, nil
		}
		return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
	}
	h := newRevertHarness(t, judge)
	if err := os.MkdirAll(filepath.Join(h.root, "tools", "m"), 0o755); err != nil {
		t.Fatal(err)
	}
	green := h.land("item-base", "tools/m/calc.go", "package m\nconst v = \"v1\"\n")
	heavyGit(t, h.root, "update-ref", GreenRef, green)
	culprit := h.land("item-broke", "tools/m/calc.go", "package m\nconst v = \"v2\"\n")

	h.proof()

	// Must NOT disable TestCalc.
	list, err := disabledtests.Load(filepath.Join(h.root, settings.DefaultDisabledTests))
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Disabled) != 0 {
		t.Fatalf("change-caused failure must not be disabled: %+v", list.Disabled)
	}
	// Must auto-revert the culprit landing.
	reverted := h.query(`SELECT json_extract(payload,'$.landing') FROM events WHERE kind='drain.revert' AND json_extract(payload,'$.result')='reverted'`)
	if len(reverted) != 1 || reverted[0] != culprit {
		t.Fatalf("reverted = %v, want [%s]", reverted, culprit)
	}
}

func TestPostGateAutoRevertsWhenExceedingPerRunBlastRadiusCap(t *testing.T) {
	judge := func(_ context.Context, dir, _ string) ([]HeavyCheck, error) {
		raw, err := readFileIfExists(filepath.Join(dir, "docs", "readme.md"))
		if err == nil && strings.Contains(raw, "v2") {
			return []HeavyCheck{{
				CheckID: "unit",
				Result:  "fail",
				FailingUnits: []string{
					"go-test:tools/m:example.com/m:Test1",
					"go-test:tools/m:example.com/m:Test2",
					"go-test:tools/m:example.com/m:Test3",
					"go-test:tools/m:example.com/m:Test4",
				},
				Detail: "4 tests failed",
			}}, nil
		}
		return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
	}
	h := newRevertHarness(t, judge)
	if err := os.MkdirAll(filepath.Join(h.root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	green := h.land("item-base", "docs/readme.md", "v1\n")
	heavyGit(t, h.root, "update-ref", GreenRef, green)
	culprit := h.land("item-multi", "docs/readme.md", "v2\n")

	h.proof()

	list, err := disabledtests.Load(filepath.Join(h.root, settings.DefaultDisabledTests))
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Disabled) != 0 {
		t.Fatalf("blast-radius (>3) failure must not disable tests: %+v", list.Disabled)
	}
	reverted := h.query(`SELECT json_extract(payload,'$.landing') FROM events WHERE kind='drain.revert' AND json_extract(payload,'$.result')='reverted'`)
	if len(reverted) != 1 || reverted[0] != culprit {
		t.Fatalf("reverted = %v, want [%s]", reverted, culprit)
	}
}

func TestPostGateDeduplicatesFixerByCulpritCommit(t *testing.T) {
	judge := func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
		raw, err := readFileIfExists(filepath.Join(dir, "tools", "m", "calc.go"))
		var all []HeavyCheck
		if err == nil && strings.Contains(raw, "v2") {
			all = []HeavyCheck{
				{CheckID: "unit", Result: "fail", Detail: "--- FAIL: TestUnit (0.01s)\n    unit_test.go:1: fail"},
				{CheckID: "lint", Result: "fail", Detail: "ERROR: lint failed"},
			}
		} else {
			all = []HeavyCheck{{CheckID: "unit", Result: "pass"}, {CheckID: "lint", Result: "pass"}}
		}
		if only != "" {
			for _, c := range all {
				if c.CheckID == only {
					return []HeavyCheck{c}, nil
				}
			}
		}
		return all, nil
	}
	h := newRevertHarness(t, judge)
	h.loop.gatePolicy.AutoRevert = false
	if err := os.MkdirAll(filepath.Join(h.root, "tools", "m"), 0o755); err != nil {
		t.Fatal(err)
	}
	green := h.land("item-base", "tools/m/calc.go", "v1\n")
	heavyGit(t, h.root, "update-ref", GreenRef, green)
	culprit := h.land("item-broke", "tools/m/calc.go", "v2\n")

	h.proof()

	fixers := h.fixers()
	want := TrunkFixerID(culprit)
	if len(fixers) != 1 || fixers[0] != want {
		t.Fatalf("expected 1 culprit-deduplicated fixer %q, got %v", want, fixers)
	}
}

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
