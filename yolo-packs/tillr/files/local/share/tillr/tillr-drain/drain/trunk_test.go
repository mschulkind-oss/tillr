package drain

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// The item id a red sha names is `fixer-main-<red_sha12>`: twelve hex characters, lower
// case, and no more. It is the deduplication key, so two spellings of one sha that
// disagreed would file two fixers that fight over one branch.
func TestTrunkFixerIDNamesTwelveHexCharacters(t *testing.T) {
	sha := "9083ABC6F62ED2C584BF31419BCC59FBC0C2FF0E"
	want := "fixer-main-9083abc6f62e"
	if got := TrunkFixerID(sha); got != want {
		t.Fatalf("TrunkFixerID(%q) = %q, want %q", sha, got, want)
	}
	if !IsTrunkFixer(want) {
		t.Fatalf("%q is not recognised as a fixer", want)
	}
	if got := TrunkFixerSHA(want); got != "9083abc6f62e" {
		t.Fatalf("TrunkFixerSHA(%q) = %q, want the sha prefix", want, got)
	}
	if IsTrunkFixer("item_041") {
		t.Fatal("an ordinary item is read as a fixer")
	}
	// A short or empty sha still produces a readable id rather than panicking on the slice.
	if got := TrunkFixerID("abc"); got != "fixer-main-abc" {
		t.Fatalf("a short sha produced %q", got)
	}
}

// The gate's own code is never in a fixer's fence. This is the recursion exemption made
// real: a fixer that could edit the gate could make the red disappear by weakening the
// judge, which is the one repair that must never be available.
func TestGateCodePathsAreNeverInAFixerFence(t *testing.T) {
	for _, path := range []string{
		"tools/gate/done.py",
		"tools/gate/checks/go-build.json",
		"tools/tillr-gate/run.go",
		"tools/tillr-loop/main.go",
		"tools/tillr-drain/drain/fixer_gate.go",
		"yolo-packs/tillr/files/local/share/tillr/tillr-drain/drain/fixer_gate.go",
	} {
		if !GateCode(path) {
			t.Fatalf("%q is not recognised as the gate's own code", path)
		}
	}
	if GateCode("tools/tillr-drain/drain/loop.go") {
		t.Fatal("the drain's own code is read as the gate's")
	}
	fence := TrunkFixerFence(
		[]string{"tools/gate/done.py", "tools/tillr-drain/drain/loop.go", "src/app.go"},
		[]string{"tools/gate/checks/go-build.json", "src/app.go", "src/lib.go"},
	)
	want := []string{"src/app.go", "src/lib.go", "tools/tillr-drain/drain/loop.go"}
	if !reflect.DeepEqual(fence, want) {
		t.Fatalf("the fence is %v, want %v (union, deduplicated, gate code removed, sorted)", fence, want)
	}
	if len(TrunkFixerFence([]string{"tools/gate/done.py"}, []string{"tools/gate/checks/go-build.json"})) != 0 {
		t.Fatal("a fence naming only gate code survived the subtraction")
	}
}

func TestFixerFenceDropsAbsoluteAndTraversingPaths(t *testing.T) {
	fence, dropped := trunkFixerPaths(
		[]string{"src/app.go", "/durable/output", "../outside", "src/../../escape", "src/app.go"},
		[]string{"src/", "/durable/output", "./src/", ".", ".."},
	)
	if want := []string{"src/", "src/app.go"}; !reflect.DeepEqual(fence, want) {
		t.Fatalf("fence = %v, want %v", fence, want)
	}
	want := []string{".", "..", "../outside", "./src/", "/durable/output", "src/../../escape"}
	if !reflect.DeepEqual(dropped, want) {
		t.Fatalf("dropped = %v, want %v", dropped, want)
	}
}

// The watched paths of the failing checks are taken in check-id order, so the same failure
// produces the same fence twice.
func TestCheckWatchesIsStableAndDeduplicated(t *testing.T) {
	watches := map[string][]string{
		"b": {"src/b.go", "src/shared.go"},
		"a": {"src/a.go", "src/shared.go"},
	}
	got := CheckWatches(watches, []string{"b", "a"})
	want := []string{"src/a.go", "src/shared.go", "src/b.go"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CheckWatches = %v, want %v", got, want)
	}
}

// An open fixer is the first fixer item the store holds in a non-terminal state; a landed
// fixer releases the queue.
func TestTrunkFixerOpenReadsOnlyNonTerminalFixers(t *testing.T) {
	if got := trunkFixerOpen([]itemRow{{ItemID: "item_041", State: StateInQueue}}); got != "" {
		t.Fatalf("an ordinary item was read as an open fixer: %q", got)
	}
	if got := trunkFixerOpen([]itemRow{{ItemID: "fixer-main-abc", State: StateLanded}}); got != "" {
		t.Fatalf("a landed fixer still holds the queue: %q", got)
	}
	if got := trunkFixerOpen([]itemRow{
		{ItemID: "item_041", State: StateInQueue},
		{ItemID: "fixer-main-abc", State: StateInQueue},
	}); got != "fixer-main-abc" {
		t.Fatalf("an open fixer was not found: %q", got)
	}
}

// The gate's own verdict names the failing checks, and the plan names what they watch. The
// fixer's fence is built from both, so this read is the hinge between the gate and the
// repair.
func TestGateFailureContextReadsTheVerdictAndPlan(t *testing.T) {
	root := t.TempDir()
	runID := "run-1"
	dir := filepath.Join(root, ".tillr", "loop", runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("creating the record directory: %v", err)
	}
	verdict := `{"record_version":1,"kind":"gate.verdict","id":"v1","producer":{"system":"tillr","utility":"gate","version":"0.1.0"},"created_at":"2026-11-13T06:21:56Z","payload":{"result":"fail","checks":[{"check_id":"unit","result":"fail"},{"check_id":"lint","result":"pass"}]}}`
	plan := `{"record_version":1,"kind":"gate.plan","id":"p1","producer":{"system":"tillr","utility":"gate","version":"0.1.0"},"created_at":"2026-11-13T06:21:56Z","payload":{"checks":[{"check_id":"unit","reads":["src/"],"writes":["out/"]}]}}`
	if err := os.WriteFile(filepath.Join(dir, GateVerdictRecord), []byte(verdict), 0o644); err != nil {
		t.Fatalf("writing the verdict: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, GatePlanRecord), []byte(plan), 0o644); err != nil {
		t.Fatalf("writing the plan: %v", err)
	}
	steps := &ProcessSteps{Root: root}
	checks, _, watches := steps.gateFailureContext(Candidate{RunID: runID})
	if !reflect.DeepEqual(checks, []string{"unit"}) {
		t.Fatalf("the failing checks are %v, want [unit]", checks)
	}
	if !reflect.DeepEqual(watches["unit"], []string{"src/", "out/"}) {
		t.Fatalf("the unit check watches %v, want [src/ out/]", watches["unit"])
	}
}

func writeDeclFixture(t *testing.T, toml string) string {
	t.Helper()
	wt := t.TempDir()
	for rel, body := range map[string]string{
		".tillr.toml":              toml,
		"custom/checks/c.json":     `{"id":"c-custom","reads":["a/"],"writes":["b/"]}`,
		"tools/gate/checks/d.json": `{"id":"d-default","reads":["z/"]}`,
	} {
		p := filepath.Join(wt, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return wt
}

func TestGateDeclarationReadsIgnoreUnknownCandidateKeys(t *testing.T) {
	wt := writeDeclFixture(t, "[gate]\nchecks_dir = \"custom/checks\"\ndisabled_tests = [\"pkg:TestX\"]\n[future]\nk = 1\n")
	steps := &ProcessSteps{Root: t.TempDir()}
	_, _, watches := steps.gateFailureContext(Candidate{Worktree: wt})
	if !reflect.DeepEqual(watches["c-custom"], []string{"a/", "b/"}) || watches["d-default"] != nil {
		t.Fatalf("watches = %v", watches)
	}
	reads := steps.gateCheckReads(Candidate{Worktree: wt}, nil)
	if !reflect.DeepEqual(reads["c-custom"], []string{"a/"}) || reads["d-default"] != nil {
		t.Fatalf("reads = %v", reads)
	}
}

func TestGateDeclarationReadsDoNotFallBackOnInvalidChecksDir(t *testing.T) {
	wt := writeDeclFixture(t, "[gate]\nchecks_dir = \"../x\"\n")
	steps := &ProcessSteps{Root: t.TempDir()}
	_, _, watches := steps.gateFailureContext(Candidate{Worktree: wt})
	reads := steps.gateCheckReads(Candidate{Worktree: wt}, nil)
	if len(watches) != 0 || len(reads) != 0 {
		t.Fatalf("watches = %v, reads = %v; want none", watches, reads)
	}
}

func TestBlockedSupersededFixerAutoResolvesAndAllowsNewFixer(t *testing.T) {
	ctx := context.Background()
	f, l, oldFixer, oldRed := fixerRoutingFixture(t)
	now := l.cfg.Now().UTC()

	// Park the old fixer in blocked (conflict-owner) with a prior RefusalKind whose
	// HeadSHA != BaseSHA (the exact state fixerKeepsLive used to treat as live).
	runID := "run-" + oldFixer + "-a1"
	recordFixerRunExit(t, f, runID, oldFixer, "lane-1", "fixture", now, now.Add(time.Second), 0, run.EndNormalExit, "fixture/test", 10, 0.01)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffect(tx, RefusalKind, runID, refusalPayload{
			Step:    RefusalConflict,
			ItemID:  oldFixer,
			LaneID:  "lane-1",
			BaseSHA: oldRed,
			HeadSHA: oldRed + "head",
		}, now); err != nil {
			return err
		}
		if err := item.RecordConflict(tx, item.Conflict{
			ConflictID: "conflict-" + runID,
			ItemID:     oldFixer,
			RunID:      runID,
			Status:     "owner",
			WaitingOn:  "owner",
			Text:       "conflict-owner",
		}, now); err != nil {
			return err
		}
		_, err := item.SetState(ctx, tx, oldFixer, StateBlocked, now, item.WaitingOn{
			Waiter: "owner",
			Reason: "conflict-owner",
		})
		return err
	})

	// Advance trunk and refs/tillr/green past oldRed, then add a newer red tip.
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "green tip")
	greenTip := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, greenTip)

	runGit(t, f.root, "commit", "--allow-empty", "-qm", "newer red tip")
	newRed := runGit(t, f.root, "rev-parse", TrunkRef)
	newFixer := TrunkFixerID(newRed)

	// trunkFixerOpenInRepo ignores the superseded blocked fixer, while still
	// reporting a non-superseded fixer.
	if got := trunkFixerOpenInRepo(ctx, f.root, []itemRow{{ItemID: oldFixer, State: StateBlocked}}); got != "" {
		t.Fatalf("trunkFixerOpenInRepo returned superseded blocked fixer %q, want empty", got)
	}
	if got := trunkFixerOpenInRepo(ctx, f.root, []itemRow{
		{ItemID: oldFixer, State: StateBlocked},
		{ItemID: newFixer, State: StateBlocked},
	}); got != newFixer {
		t.Fatalf("trunkFixerOpenInRepo = %q, want non-superseded %q", got, newFixer)
	}

	// openFixerFor ignores the superseded blocked fixer as well.
	if open, err := l.openFixerFor(ctx, []string{"go-tool/unit"}); err != nil {
		t.Fatalf("openFixerFor: %v", err)
	} else if open != "" {
		t.Fatalf("openFixerFor = %q, want empty for superseded fixer", open)
	}

	// Filing a fixer for the newer red tip on the same check auto-resolves oldFixer
	// and creates a fresh fixer-main-<new> without requiring a separate pass first.
	filed, err := l.fileTrunkFixer(ctx, newRed, []string{"go-tool/unit"}, GateOutcome{SuspectPaths: []string{"base.txt"}})
	if err != nil {
		t.Fatalf("fileTrunkFixer: %v", err)
	}
	if filed != newFixer {
		t.Fatalf("fileTrunkFixer = %q, want %q", filed, newFixer)
	}
	if got := fixerState(t, f, oldFixer); got != StateResolvedElsewhere {
		t.Fatalf("oldFixer state = %q, want %q", got, StateResolvedElsewhere)
	}
	if got := fixerState(t, f, newFixer); got != StateInQueue {
		t.Fatalf("newFixer state = %q, want %q", got, newFixer)
	}
}

// An open fixer-main-* must not globally freeze unrelated ordinary items: when a fixer
// is open (queued or running), ordinary items continue dispatching onto available lanes,
// and the fixer still dispatches with priority.
func TestOrdinaryItemsDispatchWhileTrunkFixerOpen(t *testing.T) {
	f, l, fixer, _ := fixerRoutingFixture(t)

	// When the fixer is queued alongside ordinary items, the fixer dispatches first
	// and ordinary items also dispatch onto remaining available lanes.
	decisions := mustPlan(t, l)
	byItem := map[string]Decision{}
	for _, p := range decisions {
		byItem[p.decision.ItemID] = p.decision
	}
	if d := byItem[fixer]; d.Action != ActionDispatch {
		t.Fatalf("queued fixer decision = %+v, want dispatch", d)
	}
	if d := byItem["item-declared"]; d.Action != ActionDispatch {
		t.Fatalf("item-declared decision while fixer queued = %+v, want dispatch (not %s)", d, d.Reason)
	}

	// Simulate the fixer actively running on an express lane while ordinary items
	// remain queued: ordinary items still dispatch onto available ordinary lanes.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES(?, ?, 'desk-trunk-fixer', 'fixture', 'running', ?, 0)`, "run-"+fixer+"-a1", fixer, l.cfg.Now().UnixMilli())
		return err
	})
	for _, id := range []string{"item-declared", "item-spare"} {
		d := planFor(t, l, id)
		if d.Action != ActionDispatch {
			t.Fatalf("%s decision while fixer running = %+v, want dispatch (not %s)", id, d, d.Reason)
		}
	}
}
