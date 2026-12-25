package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// The item id a red sha names is `fixer-main-<red_sha12>`: twelve hex characters, lower
// case, and no more. It is the deduplication key, so two spellings of one sha that
// disagreed would file two fixers that fight over one branch.
func TestTrunkFixerIDNamesTwelveHexCharacters(t *testing.T) {
	t.Parallel()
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

func TestBlockedFixerDeduplicatesLaterRedSHAForSameCheck(t *testing.T) {
	ctx := context.Background()
	f, l, _, _ := fixerRoutingFixture(t)
	red1 := "1111111111111111111111111111111111111111"
	red2 := "2222222222222222222222222222222222222222"

	gate := GateOutcome{SuspectPaths: []string{"base.txt"}}
	first, err := l.fileTrunkFixer(ctx, red1, []string{"lint-tree"}, gate)
	if err != nil {
		t.Fatalf("file first fixer: %v", err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, StateBlocked, first)
		return err
	})

	second, err := l.fileTrunkFixer(ctx, red2, []string{"lint-tree"}, gate)
	if err != nil {
		t.Fatalf("file later fixer: %v", err)
	}
	if second != first {
		t.Fatalf("later red SHA fixer = %q, want existing blocked fixer %q", second, first)
	}
}

// The gate's own code is never in a fixer's fence. This is the recursion exemption made
// real: a fixer that could edit the gate could make the red disappear by weakening the
// judge, which is the one repair that must never be available.
func TestGateCodePathsAreNeverInAFixerFence(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

// The gate's own verdict names the failing checks, and the plan names what they watch. The
// fixer's fence is built from both, so this read is the hinge between the gate and the
// repair.
func TestGateFailureContextReadsTheVerdictAndPlan(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

// A generated fixer-main-* item is filed express, so a red trunk check never waits on
// the ordinary lane pool behind lower-priority roadmap work.
func TestFiledTrunkFixerIsExpress(t *testing.T) {
	ctx := context.Background()
	f, l, _, _ := fixerRoutingFixture(t)
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "another red tip")
	red := runGit(t, f.root, "rev-parse", TrunkRef)
	id, err := l.fileTrunkFixer(ctx, red, []string{"go-tool/unit"}, GateOutcome{SuspectPaths: []string{"base.txt"}})
	if err != nil {
		t.Fatalf("fileTrunkFixer: %v", err)
	}
	var express bool
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT express FROM items WHERE item_id=?`, id).Scan(&express)
	})
	if !express {
		t.Fatalf("%s filed with express=false, want true", id)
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
	fixerRunID := "run-" + fixer + "-a1"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		nowMS := l.cfg.Now().UnixMilli()
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES(?, ?, 'desk-trunk-fixer', 'fixture', 'running', ?, 0)`, fixerRunID, fixer, nowMS); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT OR REPLACE INTO lanes(lane_id, state, run_id, leased_until) VALUES('desk-trunk-fixer', 'running', ?, ?)`, fixerRunID, nowMS+int64(time.Hour/time.Millisecond))
		return err
	})
	l.active[fixerRunID] = true
	defer delete(l.active, fixerRunID)
	for _, id := range []string{"item-declared", "item-spare"} {
		d := planFor(t, l, id)
		if d.Action != ActionDispatch {
			t.Fatalf("%s decision while fixer running = %+v, want dispatch (not %s)", id, d, d.Reason)
		}
	}
}

func TestFixHeavyChecks_MultiPackageAndSharedSignatureScoping(t *testing.T) {
	h := newRevertHarness(t, nil)
	ctx := context.Background()
	tip := h.land("item-a", "a", "a")
	logDir := t.TempDir()
	writeLog := func(name, body string) string {
		p := filepath.Join(logDir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	checks := []HeavyCheck{
		{
			CheckID: "go-test:tools/tillr-drain:./drain:TestAlpha",
			Result:  "fail",
			Reads:   []string{"tools/tillr-drain/drain/"},
			LogPath: writeLog("alpha.log", "=== RUN   TestAlpha\n    helper_test.go:42: got 1, want 2\n--- FAIL: TestAlpha (0.01s)\n"),
		},
		{
			CheckID: "go-test:tools/tillr-drain:./drain:TestBeta",
			Result:  "fail",
			Reads:   []string{"tools/tillr-drain/drain/"},
			LogPath: writeLog("beta.log", "=== RUN   TestBeta\n    helper_test.go:42: got 1, want 2\n--- FAIL: TestBeta (0.02s)\n"),
		},
		{
			CheckID: "go-test:tools/tillr-drain:./drain:TestGamma",
			Result:  "fail",
			Reads:   []string{"tools/tillr-drain/drain/"},
			LogPath: writeLog("gamma.log", "=== RUN   TestGamma\n    gamma_test.go:9: distinct failure\n--- FAIL: TestGamma (0.01s)\n"),
		},
		{
			CheckID: "go-test:tools/tillr-drain:./fixer:TestDelta",
			Result:  "fail",
			Reads:   []string{"tools/tillr-drain/fixer/"},
			LogPath: writeLog("delta.log", "=== RUN   TestDelta\n    helper_test.go:42: got 1, want 2\n--- FAIL: TestDelta (0.01s)\n"),
		},
		{
			CheckID: "tillr-docs",
			Result:  "fail",
			Reads:   []string{"docs/"},
			Detail:  "broken anchor in docs/readme.md",
		},
	}
	if err := h.loop.fixHeavyChecks(ctx, tip, checks); err != nil {
		t.Fatalf("fixHeavyChecks: %v", err)
	}
	fixers := h.fixers()
	if len(fixers) != 4 {
		t.Fatalf("got %d fixers %v, want four cause scopes", len(fixers), fixers)
	}
	checksByFixer := map[string][]string{}
	for _, id := range fixers {
		text := h.fixerText(id)
		_, selectorList, ok := strings.Cut(text, "(red: ")
		if ok {
			selectorList, _, _ = strings.Cut(selectorList, ")")
			for _, check := range []string{"TestAlpha", "TestBeta", "TestGamma", "TestDelta", "tillr-docs"} {
				if strings.Contains(selectorList, check) {
					checksByFixer[id] = append(checksByFixer[id], check)
				}
			}
		}
	}
	var shared []string
	for _, checks := range checksByFixer {
		if slices.Contains(checks, "TestAlpha") || slices.Contains(checks, "TestBeta") {
			shared = checks
		}
	}
	if !slices.Contains(shared, "TestAlpha") || !slices.Contains(shared, "TestBeta") || len(shared) != 2 {
		t.Fatalf("shared signature scope = %v, want only Alpha and Beta", shared)
	}
	for _, want := range []string{"TestGamma", "TestDelta", "tillr-docs"} {
		matches := 0
		for _, checks := range checksByFixer {
			if slices.Contains(checks, want) {
				matches++
			}
		}
		if matches != 1 {
			t.Fatalf("%s selector coverage = %d scopes, want exactly one: %v", want, matches, checksByFixer)
		}
	}
}

func TestFixHeavyChecks_EmptyLogGuardRecordsAlarmInsteadOfFixer(t *testing.T) {
	h := newRevertHarness(t, nil)
	ctx := context.Background()
	tip := h.land("item-a", "a", "a")
	emptyLog := filepath.Join(t.TempDir(), "empty.log")
	if err := os.WriteFile(emptyLog, []byte("=== RUN   TestPass\n--- PASS: TestPass (0.00s)\nPASS\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	checks := []HeavyCheck{
		{CheckID: "unit-empty-detail", Result: "fail", Reads: []string{"a"}},
		{CheckID: "unit-passing-log", Result: "fail", Reads: []string{"b"}, LogPath: emptyLog},
	}
	if err := h.loop.fixHeavyChecks(ctx, tip, checks); err != nil {
		t.Fatalf("fixHeavyChecks: %v", err)
	}
	if fixers := h.fixers(); len(fixers) != 0 {
		t.Fatalf("empty/unextractable red checks must not file fixers, got %v", fixers)
	}
	gotAlarms := activeAlarmKinds(t, h.loop.cfg.Store)
	if _, ok := gotAlarms[alarms.TrunkReplayUnknown]; !ok {
		t.Fatalf("expected %s alarm, got %+v", alarms.TrunkReplayUnknown, gotAlarms)
	}
}

func TestAcquitRedDoesNotReattachTerminalFixer(t *testing.T) {
	ctx := context.Background()
	for _, terminalState := range []string{StateResolvedElsewhere, StateLanded, "closed"} {
		t.Run(terminalState, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			red := ownerCommit(t, f.root, "terminal-red.txt")
			gate := GateOutcome{FailingChecks: []string{"go-tool/unit"}, SuspectPaths: []string{"src/a.go"}}
			first := Candidate{ItemID: "item-a", RunID: "run-item-a-a1", LaneID: "lane-1", BaseSHA: red}
			var result LoopResult
			firstHeld, err := l.acquitRedWithPaths(ctx, &first, gate, red, gate.FailingChecks, []string{"src/a.go"}, &result)
			if err != nil || !firstHeld || first.TrunkFixer == nil {
				t.Fatalf("initial acquittal = (held=%v fixer=%+v err=%v), want open fixer hold", firstHeld, first.TrunkFixer, err)
			}
			resetItem := func() {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := item.SetState(ctx, tx, "item-a", StateInQueue, l.cfg.Now(), item.WaitingOn{})
					return err
				})
			}
			resetItem()
			second := Candidate{ItemID: "item-a", RunID: "run-item-a-a2", LaneID: "lane-1", BaseSHA: red}
			secondHeld, err := l.acquitRedWithPaths(ctx, &second, gate, red, gate.FailingChecks, []string{"src/a.go"}, &result)
			if err != nil || !secondHeld || second.TrunkFixer == nil {
				t.Fatalf("repeat acquittal = (held=%v fixer=%+v err=%v), want scoped open fixer hold", secondHeld, second.TrunkFixer, err)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id LIKE 'fixer-main-%'`, terminalState)
				return err
			})
			resetItem()
			scoped := Candidate{ItemID: "item-a", RunID: "run-item-a-a3", LaneID: "lane-1", BaseSHA: red}
			scopedHeld, err := l.acquitRedWithPaths(ctx, &scoped, gate, red, gate.FailingChecks, []string{"src/a.go"}, &result)
			if err != nil || !scopedHeld || scoped.TrunkFixer == nil {
				t.Fatalf("scoped reroute = (held=%v fixer=%+v err=%v), want the open scoped fixer", scopedHeld, scoped.TrunkFixer, err)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, terminalState, scoped.TrunkFixer.FixerID)
				return err
			})
			resetItem()
			var attachmentsBefore int
			fixtureRead(t, f, func(r *store.Reader) error {
				return r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, FixerAttachedKind).Scan(&attachmentsBefore)
			})

			candidate := Candidate{ItemID: "item-a", RunID: "run-item-a-a4", LaneID: "lane-1", BaseSHA: red}
			held, err := l.acquitRedWithPaths(ctx, &candidate, gate, red, gate.FailingChecks, []string{"src/a.go"}, &result)
			if err != nil {
				t.Fatalf("acquitRedWithPaths: %v", err)
			}
			if held {
				state, terminal, stateErr := l.terminalTrunkFixerState(ctx, scoped.TrunkFixer.FixerID)
				t.Fatalf("candidate was blocked behind fixer %s (state=%q terminal=%v err=%v): %+v", scoped.TrunkFixer.FixerID, state, terminal, stateErr, candidate.TrunkFixer)
			}
			if candidate.TrunkAcquitted || candidate.TrunkFixer != nil {
				t.Fatalf("terminal fixer leaked into candidate hold: acquitted=%v fixer=%+v", candidate.TrunkAcquitted, candidate.TrunkFixer)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var state string
				if err := r.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&state); err != nil {
					return err
				}
				if state != StateInQueue {
					t.Fatalf("item-a state = %q, want %q", state, StateInQueue)
				}
				waiting, _, err := item.ReadWaitingOn(r, "item-a")
				if err != nil {
					return err
				}
				if waiting != nil {
					t.Fatalf("item-a still waits on terminal fixer: %+v", waiting)
				}
				var attachments int
				if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, FixerAttachedKind).Scan(&attachments); err != nil {
					return err
				}
				if attachments != attachmentsBefore {
					t.Fatalf("terminal fixer attachment events changed from %d to %d", attachmentsBefore, attachments)
				}
				return nil
			})
		})
	}
}

func TestRouteTrunkFixer_DeduplicatesAgainstRepairDisabledAndEmptyLogGuard(t *testing.T) {
	f, l := oqgp7Fixture(t)
	ctx := context.Background()
	const sel = "go-test:tools/tillr-drain:./drain:TestDisabledDup"
	const repairID = "repair-disabled-abcdef123456"

	// Seed an open repair-disabled-* item covering sel.
	payload, err := json.Marshal(map[string]any{
		"item_id":       repairID,
		"title":         "repair disabled test",
		"state":         StateInQueue,
		"blocked_by":    []string{},
		"rank":          TrunkFixerRank,
		"allowed_paths": []string{"tools/tillr-drain/drain/"},
		"seat":          TrunkFixerSeat,
		"criteria": []map[string]string{{
			"criterion_id": "trunk-green",
			"text":         "Disabled test: " + sel,
			"state":        "not-done",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	env := record.Envelope{
		RecordVersion: 1,
		Kind:          item.RecordKind,
		ID:            "item-" + repairID,
		Producer:      record.Producer{System: "tillr", Utility: Utility, Version: Version},
		CreatedAt:     l.cfg.Now().UTC(),
		Payload:       payload,
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.ApplyFiledWithSource(ctx, tx, env, Utility, item.IntakeSourceGenerated)
		return err
	})

	red := runGit(t, f.root, "rev-parse", TrunkRef)
	emptyLog := filepath.Join(t.TempDir(), "empty.log")
	if err := os.WriteFile(emptyLog, []byte("PASS\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	failLog := filepath.Join(t.TempDir(), "fail.log")
	if err := os.WriteFile(failLog, []byte("--- FAIL: TestDisabledDup (0.01s)\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	gotID, err := l.routeTrunkFixer(ctx, red, []string{sel, "chk-empty"}, GateOutcome{
		SuspectPaths: []string{"tools/tillr-drain/drain/"},
		CheckLogs:    map[string]string{sel: failLog, "chk-empty": emptyLog},
	}, "", "")
	if err != nil {
		t.Fatalf("routeTrunkFixer: %v", err)
	}
	if gotID != repairID {
		t.Fatalf("routeTrunkFixer = %q, want deduplicated %q", gotID, repairID)
	}
	s, err := store.Open(ctx, f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'fixer-main-%'`).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			t.Fatalf("expected 0 new fixer-main-* items, got %d", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRouteTrunkFixer_DeduplicatesScopesByTrunkSHA(t *testing.T) {
	f, l := oqgp7Fixture(t)
	ctx := context.Background()
	red := runGit(t, f.root, "rev-parse", TrunkRef)
	logA := filepath.Join(t.TempDir(), "a.log")
	logB := filepath.Join(t.TempDir(), "b.log")
	if err := os.WriteFile(logA, []byte("--- FAIL: TestA (0.01s)\nfirst diagnostic\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logB, []byte("--- FAIL: TestB (0.02s)\ndifferent diagnostic\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := l.routeTrunkFixer(ctx, red, []string{"check-a", "check-b"}, GateOutcome{
		SuspectPaths: []string{"tools/tillr-drain/drain/"},
		CheckLogs:    map[string]string{"check-a": logA, "check-b": logB},
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got == TrunkFixerID(red) {
		t.Fatalf("distinct causes reused unscoped trunk fixer ID %q", got)
	}
	gotAgain, err := l.routeTrunkFixer(ctx, red, []string{"check-a", "check-b"}, GateOutcome{
		SuspectPaths: []string{"tools/tillr-drain/drain/"},
		CheckLogs:    map[string]string{"check-a": logA, "check-b": logB},
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if gotAgain != got {
		t.Fatalf("repeated route ID = %q, want stable %q", gotAgain, got)
	}
	var count int
	var texts []string
	fixtureRead(t, f, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'fixer-main-%'`).Scan(&count); err != nil {
			return err
		}
		rows, err := r.Query(`SELECT c.text FROM items i JOIN item_criteria c USING(item_id) WHERE i.item_id LIKE 'fixer-main-%' ORDER BY i.item_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var text string
			if err := rows.Scan(&text); err != nil {
				return err
			}
			texts = append(texts, text)
		}
		return rows.Err()
	})
	if count != 2 {
		t.Fatalf("filed %d fixer items for two causes after repeat, want 2", count)
	}
	for _, check := range []string{"check-a", "check-b"} {
		found := 0
		for _, text := range texts {
			if strings.Contains(text, check) {
				found++
			}
		}
		if found != 1 {
			t.Fatalf("%s selector coverage = %d scopes, want exactly one: %v", check, found, texts)
		}
	}
}

func TestFileTrunkFixer_MergesDisjointCheckIntoBlockedSameSHA(t *testing.T) {
	f, l := oqgp7Fixture(t)
	ctx := context.Background()
	red := runGit(t, f.root, "rev-parse", TrunkRef)
	id := fixer.ScopedTrunkFixerID(red, "check:check-a", 2)
	id, err := l.fileSingleScopedFixer(ctx, id, "", red, []string{"check-a"}, []string{"check-a"}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/"}}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, StateBlocked, id)
		return err
	})
	otherID := fixer.ScopedTrunkFixerID(red, "check:check-b", 2)
	got, err := l.fileSingleScopedFixer(ctx, otherID, "", red, []string{"check-b"}, []string{"check-b"}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/b"}}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got != otherID || got == id {
		t.Fatalf("second fixer id = %q, want distinct scoped ID %q (blocked ID %s)", got, otherID, id)
	}
	var count int
	var text string
	fixtureRead(t, f, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'fixer-main-%'`).Scan(&count); err != nil {
			return err
		}
		return r.QueryRow(`SELECT c.text FROM items i JOIN item_criteria c USING(item_id) WHERE i.item_id=?`, id).Scan(&text)
	})
	if count != 2 || !strings.Contains(text, "check-a") || strings.Contains(text, "check-b") {
		t.Fatalf("disjoint check attached to blocked fixer: count=%d text=%q", count, text)
	}
}

func TestFixerPackageBusy_SerializesOverlapAndAllowsDisjointConcurrent(t *testing.T) {
	f, l := oqgp7Fixture(t)
	ctx := context.Background()
	l.cfg.Policy = &Policy{
		Backends: map[string]Backend{"fixture": {}},
		Seats:    map[string]string{TrunkFixerSeat: "fixture"},
	}
	l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3"}

	seedFixer := func(id, pkgSelector string, allowed []string) {
		payload, err := json.Marshal(map[string]any{
			"item_id":       id,
			"title":         "fix " + id,
			"state":         StateInQueue,
			"blocked_by":    []string{},
			"rank":          TrunkFixerRank,
			"allowed_paths": allowed,
			"seat":          TrunkFixerSeat,
			"criteria": []map[string]string{{
				"criterion_id": "trunk-green",
				"text":         "the full gate is green (red: " + pkgSelector + ")",
				"state":        "not-done",
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		env := record.Envelope{
			RecordVersion: 1,
			Kind:          item.RecordKind,
			ID:            "item-" + id,
			Producer:      record.Producer{System: "tillr", Utility: Utility, Version: Version},
			CreatedAt:     l.cfg.Now().UTC(),
			Payload:       payload,
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := item.ApplyFiledWithSource(ctx, tx, env, Utility, item.IntakeSourceGenerated)
			return err
		})
	}

	// Fixer 1 and Fixer 2 share package tools/tillr-drain/drain (even with disjoint paths);
	// Fixer 3 is in a disjoint package and disjoint fence.
	seedFixer("fixer-main-111111111111", "go-test:tools/tillr-drain:./drain:TestA", []string{"tools/tillr-drain/drain/a.go"})
	seedFixer("fixer-main-222222222222", "go-test:tools/tillr-drain:./drain:TestB", []string{"tools/tillr-drain/drain/b.go"})
	seedFixer("fixer-main-333333333333", "go-test:tools/tillr-view:.:TestView", []string{"tools/tillr-view/waiting.go"})

	decisions := mustPlan(t, l)
	byItem := map[string]Decision{}
	for _, p := range decisions {
		byItem[p.decision.ItemID] = p.decision
	}
	if d := byItem["fixer-main-111111111111"]; d.Action != ActionDispatch {
		t.Fatalf("fixer-1 = %+v, want dispatch", d)
	}
	if d := byItem["fixer-main-222222222222"]; d.Action != ActionHold || d.Reason != ReasonFixerPackageBusy || d.DeferredBy != "fixer-main-111111111111" {
		t.Fatalf("fixer-2 = %+v, want hold(%s) deferred_by=fixer-main-111111111111", d, ReasonFixerPackageBusy)
	}
	if d := byItem["fixer-main-333333333333"]; d.Action != ActionDispatch {
		t.Fatalf("fixer-3 (disjoint pkg) = %+v, want dispatch", d)
	}
}

func TestWhyFixerPackageBusy_ShowsActiveFixerAndFault(t *testing.T) {
	f, l := oqgp7Fixture(t)
	ctx := context.Background()
	l.cfg.Policy = &Policy{
		Backends: map[string]Backend{"fixture": {}},
		Seats:    map[string]string{TrunkFixerSeat: "fixture"},
	}
	l.cfg.Lanes = []string{"lane-1", "lane-2"}

	fixer1, err := l.fileTrunkFixer(ctx, "111111111111", []string{"go-test:tools/tillr-drain:./drain:TestA"}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/a.go"}})
	if err != nil {
		t.Fatal(err)
	}
	fixer2, err := l.fileTrunkFixer(ctx, "222222222222", []string{"go-test:tools/tillr-drain:./drain:TestB"}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/b.go"}})
	if err != nil {
		t.Fatal(err)
	}

	// When fixer1 is dispatchable (in-queue), planning dispatches fixer1 on lane-1 and
	// holds fixer2 under fixer-package-busy deferred by fixer1.
	plans, _, err := l.passPlans(ctx, l.cfg.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range plans {
		if p.decision.ItemID == fixer1 && p.decision.Action != ActionDispatch {
			t.Fatalf("fixer1 decision = %+v, want dispatch", p.decision)
		}
		if p.decision.ItemID == fixer2 {
			if p.decision.Action != ActionHold || p.decision.Reason != ReasonFixerPackageBusy || p.decision.DeferredBy != fixer1 {
				t.Fatalf("fixer2 decision = %+v, want hold(%s) deferred_by=%s", p.decision, ReasonFixerPackageBusy, fixer1)
			}
		}
	}
	// Record the hold decision so Why reads it from the store.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO dispatches(decision_id, item_id, action, reason, dispatched_at, deferred_by) VALUES('pkg-busy-1', ?, 'hold', ?, ?, ?)`,
			fixer2, ReasonFixerPackageBusy, l.cfg.Now().UnixMilli(), fixer1)
		return err
	})
	s, err := store.Open(ctx, f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var answer WhyAnswer
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		answer, err = Why(r, Pass{StorePath: f.storePath, Now: l.cfg.Now().UTC().Format(time.RFC3339), AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	foundWhy := false
	for _, row := range answer.Rows {
		if row.ItemID == fixer2 {
			if row.Class != "waits on work" || !strings.Contains(row.Mover, fixer1) {
				t.Fatalf("why row for %s = %+v, want class='waits on work' naming %s", fixer2, row, fixer1)
			}
			foundWhy = true
			break
		}
	}
	if !foundWhy {
		t.Fatalf("missing why row for %s", fixer2)
	}

	// Once fixer1 transitions to StateBlocked, it must no longer starve fixer2.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, StateBlocked, fixer1); err != nil {
			return err
		}
		return appendEffectOn(tx, "item.conflict", "item", fixer1, map[string]any{
			"conflict_id": "repair",
			"item_id":     fixer1,
			"run_id":      "run-fixer1",
			"text":        "needs tools/tillr-drain/fixer/outside.go outside fence",
			"status":      "owner",
			"waiting_on":  "owner",
		}, l.cfg.Now())
	})
	plans, _, err = l.passPlans(ctx, l.cfg.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range plans {
		if p.decision.ItemID == fixer2 && p.decision.Action != ActionDispatch {
			t.Fatalf("fixer2 decision after fixer1 blocked = %+v, want dispatch", p.decision)
		}
	}
}

func TestBroaderVerificationDiagnosticLinesInTrunkAndSteps(t *testing.T) {
	t.Run("rangePaths emits diagnostic line without base (D15)", func(t *testing.T) {
		root := t.TempDir()
		runGit := func(args ...string) string {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
			return strings.TrimSpace(string(out))
		}
		runGit("init", "-q")
		runGit("config", "user.name", "Test")
		runGit("config", "user.email", "test@example.com")
		if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hi\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit("add", "a.txt")
		runGit("commit", "-qm", "init")
		tip := runGit("rev-parse", "HEAD")

		var report bytes.Buffer
		l := &Loop{cfg: LoopConfig{Root: root, Report: &report}}
		paths, err := l.rangePaths(context.Background(), "", tip)
		if err != nil {
			t.Fatalf("rangePaths: %v", err)
		}
		if len(paths) != 1 || paths[0] != "a.txt" {
			t.Fatalf("rangePaths = %v, want [a.txt]", paths)
		}
		if got := report.String(); !strings.Contains(got, "no proved base") || !strings.Contains(got, "widening to all tracked files") {
			t.Fatalf("report = %q, want diagnostic naming missing base and tracked-file widening", got)
		}
	})

	t.Run("gateCheckReads emits diagnostic line when reads omitted (D20)", func(t *testing.T) {
		wt := t.TempDir()
		if err := os.MkdirAll(filepath.Join(wt, "tools/gate/checks"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wt, "tools/gate/checks/no-reads.json"), []byte(`{"id":"no-reads"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		var trace bytes.Buffer
		steps := &ProcessSteps{TraceWriter: &trace}
		reads := steps.gateCheckReads(Candidate{Worktree: wt}, nil)
		if !reflect.DeepEqual(reads["no-reads"], []string{"."}) {
			t.Fatalf("reads[no-reads] = %v, want [.]", reads["no-reads"])
		}
		if got := trace.String(); !strings.Contains(got, "no-reads") || !strings.Contains(got, "whole tree [.]") {
			t.Fatalf("trace = %q, want diagnostic naming check and whole-tree substitute", got)
		}
	})
}

func TestRouteTrunkFixer_CoalescesSubtestsAndSupersedesOlderOpenFixers(t *testing.T) {
	f, l := oqgp7Fixture(t)
	ctx := context.Background()

	seedOldFixer := func(id, text string, allowed []string) {
		payload, err := json.Marshal(map[string]any{
			"item_id":       id,
			"title":         "fix " + id,
			"state":         StateInQueue,
			"blocked_by":    []string{},
			"rank":          TrunkFixerRank,
			"allowed_paths": allowed,
			"seat":          TrunkFixerSeat,
			"criteria": []map[string]string{{
				"criterion_id": "trunk-green",
				"text":         text,
				"state":        "not-done",
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		env := record.Envelope{
			RecordVersion: 1,
			Kind:          item.RecordKind,
			ID:            "item-" + id,
			Producer:      record.Producer{System: "tillr", Utility: Utility, Version: Version},
			CreatedAt:     l.cfg.Now().UTC(),
			Payload:       payload,
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := item.ApplyFiledWithSource(ctx, tx, env, Utility, item.IntakeSourceGenerated)
			return err
		})
	}

	const (
		oldFixer1 = "fixer-main-66dd4c4974c4"
		oldFixer2 = "fixer-main-fc777405416f"
		pkgPrefix = "go-test:tools/tillr:github.com/mschulkind-oss/tillr/scenario:TestPlannedBuildHappy/"
	)
	seedOldFixer(oldFixer1, "Disabled test: "+pkgPrefix+"agy\nDisabled test: "+pkgPrefix+"mixed", []string{"tools/tillr/scenario/scenario_test.go"})
	seedOldFixer(oldFixer2, "the full gate is green at fc777405 (red: "+pkgPrefix+"native-bedrock)", []string{"tools/tillr/item/apply.go"})

	newRed := runGit(t, f.root, "rev-parse", TrunkRef)
	subtests := []string{
		pkgPrefix + "claude",
		pkgPrefix + "muse",
		pkgPrefix + "native",
		pkgPrefix + "pi",
		pkgPrefix + "plan-do-it-now",
	}
	checkLogs := map[string]string{}
	for _, sel := range subtests {
		p := filepath.Join(t.TempDir(), filepath.Base(sel)+".log")
		if err := os.WriteFile(p, []byte("scenario_test.go:64: tillr item apply --store /workspace/.yolo/durable/slot-0/repo/.tillr/state.db: exit status 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		checkLogs[sel] = p
	}

	gotID, err := l.routeTrunkFixer(ctx, newRed, subtests, GateOutcome{
		SuspectPaths: []string{"tools/tillr/cmd/item.go"},
		CheckLogs:    checkLogs,
	}, "", "")
	if err != nil {
		t.Fatalf("routeTrunkFixer: %v", err)
	}
	if gotID != oldFixer1 {
		t.Fatalf("routeTrunkFixer = %q, want %q", gotID, oldFixer1)
	}

	s, err := store.Open(ctx, f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var openCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'fixer-main-%' AND state = ?`, StateInQueue).Scan(&openCount); err != nil {
			return err
		}
		if openCount != 1 {
			t.Fatalf("open fixer count = %d, want 1", openCount)
		}
		var dupState, dupReason string
		if err := r.QueryRow(`SELECT state, COALESCE(close_reason, '') FROM items WHERE item_id = ?`, oldFixer2).Scan(&dupState, &dupReason); err != nil {
			return err
		}
		if dupState != "closed" || !strings.Contains(dupReason, "superseded by "+oldFixer1) {
			t.Fatalf("oldFixer2 = (%q, %q), want closed superseded by %s", dupState, dupReason, oldFixer1)
		}
		var keptText, keptFence string
		if err := r.QueryRow(`SELECT i.allowed_paths, c.text FROM items i JOIN item_criteria c USING(item_id) WHERE i.item_id = ? AND c.criterion_id='trunk-green'`, oldFixer1).Scan(&keptFence, &keptText); err != nil {
			return err
		}
		for _, want := range append(subtests, pkgPrefix+"native-bedrock") {
			if !strings.Contains(keptText, want) {
				t.Fatalf("kept fixer text missing %q:\n%s", want, keptText)
			}
		}
		if !strings.Contains(keptFence, "tools/tillr/item/apply.go") || !strings.Contains(keptFence, "tools/tillr/cmd/item.go") {
			t.Fatalf("kept fixer fence missing folded paths: %s", keptFence)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFileSingleScopedFixer_SkipsSupersededByCheckWatermark(t *testing.T) {
	f, l := oqgp7Fixture(t)
	ctx := context.Background()
	l.cfg.Lanes = []string{"lane-1"}

	oldRed := runGit(t, f.root, "rev-parse", TrunkRef)
	oldFixer, err := l.fileTrunkFixer(ctx, oldRed, []string{"go-tool/unit"}, GateOutcome{SuspectPaths: []string{"base.txt"}})
	if err != nil {
		t.Fatalf("fileTrunkFixer(oldRed): %v", err)
	}

	// Advance trunk and record check-watermarks.json with go-tool/unit green at a commit
	// after oldRed (while refs/tillr/green remains behind oldRed).
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "green for unit")
	unitGreen := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "new red tip")
	newRed := runGit(t, f.root, "rev-parse", TrunkRef)

	dir, err := heavy.Directory(ctx, f.root)
	if err != nil {
		t.Fatalf("heavy.Directory: %v", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	wm := heavy.CheckWatermarks{
		Version: heavy.CheckWatermarksVersion,
		Checks: map[string]heavy.CheckWatermark{
			"go-tool/unit": {
				CheckID:     "go-tool/unit",
				Status:      "green",
				GreenCommit: unitGreen,
			},
		},
	}
	rawWM, err := json.Marshal(wm)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, heavy.CheckWatermarksFile), rawWM, 0o644); err != nil {
		t.Fatal(err)
	}

	filed, err := l.fileTrunkFixer(ctx, newRed, []string{"go-tool/unit"}, GateOutcome{SuspectPaths: []string{"base.txt"}})
	if err != nil {
		t.Fatalf("fileTrunkFixer(newRed): %v", err)
	}
	wantNew := TrunkFixerID(newRed)
	if filed != wantNew || filed == oldFixer {
		t.Fatalf("fileTrunkFixer = %q, want new fixer %q (old superseded %q)", filed, wantNew, oldFixer)
	}
}

func TestRouteTrunkFixer_ParallelScopedFixersOnExpandedFailures(t *testing.T) {
	f, l := oqgp7Fixture(t)
	ctx := context.Background()

	tip1 := runGit(t, f.root, "rev-parse", TrunkRef)
	narrowID, err := l.fileTrunkFixer(ctx, tip1, []string{"go-test:tools/tillr-drain:./drain:TestA"}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/a.go"}})
	if err != nil {
		t.Fatalf("fileTrunkFixer(tip1): %v", err)
	}

	// On a newer tip, additional disjoint checks fail alongside TestA.
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "expanded failures")
	tip2 := runGit(t, f.root, "rev-parse", TrunkRef)
	_, err = l.fileTrunkFixer(ctx, tip2, []string{
		"go-test:tools/tillr-drain:./drain:TestA",
		"go-test:tools/tillr-view:.:TestView",
		"tillr-docs",
	}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/a.go", "tools/tillr-view/waiting.go", "docs/README.md"}})
	if err != nil {
		t.Fatalf("fileTrunkFixer(tip2): %v", err)
	}

	// Exact same failure set repeated on tip2 must not create duplicates.
	_, err = l.fileTrunkFixer(ctx, tip2, []string{
		"go-test:tools/tillr-drain:./drain:TestA",
		"go-test:tools/tillr-view:.:TestView",
		"tillr-docs",
	}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/a.go", "tools/tillr-view/waiting.go", "docs/README.md"}})
	if err != nil {
		t.Fatalf("fileTrunkFixer(tip2 repeat): %v", err)
	}

	s, err := store.Open(ctx, f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var openCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'fixer-main-%' AND state = ?`, StateInQueue).Scan(&openCount); err != nil {
			return err
		}
		if openCount != 3 {
			t.Fatalf("open fixer count = %d, want 3 (1 narrow %s + 2 new parallel scopes, no duplicates)", openCount, narrowID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFileSingleScopedFixer_BlockedFixerNonAbsorptionVsExactRepeat(t *testing.T) {
	f, l := oqgp7Fixture(t)
	ctx := context.Background()

	tip1 := runGit(t, f.root, "rev-parse", TrunkRef)
	blockedID, err := l.fileTrunkFixer(ctx, tip1, []string{"go-tool/unit"}, GateOutcome{SuspectPaths: []string{"base.txt"}})
	if err != nil {
		t.Fatalf("fileTrunkFixer(tip1): %v", err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, blockedID, StateBlocked, l.cfg.Now(), item.WaitingOn{
			Waiter: "owner",
			Reason: "conflict-owner",
		})
		return err
	})

	// 1. Exact-same-tip, exact-same-failure-set repeat attaches to blockedID without duplicating.
	repeatID, err := l.fileTrunkFixer(ctx, tip1, []string{"go-tool/unit"}, GateOutcome{SuspectPaths: []string{"base.txt"}})
	if err != nil {
		t.Fatalf("fileTrunkFixer(exact repeat): %v", err)
	}
	if repeatID != blockedID {
		t.Fatalf("exact repeat = %q, want %q", repeatID, blockedID)
	}

	// 2. Expanded failure set on the same tip does NOT attach to blockedID.
	expandedID, err := l.fileTrunkFixer(ctx, tip1, []string{"go-tool/unit", "go-tool/lint"}, GateOutcome{SuspectPaths: []string{"base.txt"}})
	if err != nil {
		t.Fatalf("fileTrunkFixer(expanded same tip): %v", err)
	}
	if expandedID == blockedID {
		t.Fatalf("expanded failure set on same tip attached to blocked fixer %q", blockedID)
	}

	// 3. Newer tip with same check does NOT attach to blockedID.
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "tip2")
	tip2 := runGit(t, f.root, "rev-parse", TrunkRef)
	newerID, err := l.fileTrunkFixer(ctx, tip2, []string{"go-tool/unit"}, GateOutcome{SuspectPaths: []string{"base.txt"}})
	if err != nil {
		t.Fatalf("fileTrunkFixer(tip2): %v", err)
	}
	if newerID != TrunkFixerID(tip2) || newerID == blockedID {
		t.Fatalf("newer tip = %q, want %q (not blocked %q)", newerID, TrunkFixerID(tip2), blockedID)
	}
	if got := fixerState(t, f, blockedID); got != StateBlocked {
		t.Fatalf("blocked fixer state = %q, want %s", got, StateBlocked)
	}
}

func TestFileSingleScopedFixer_DoesNotAttachToActiveItemFaultHold(t *testing.T) {
	f, l := oqgp7Fixture(t)
	ctx := context.Background()
	checks := []string{"go-affected"}
	tip1 := runGit(t, f.root, "rev-parse", TrunkRef)
	faultedID, err := l.routeTrunkFixer(ctx, tip1, checks, GateOutcome{}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return l.holdItemFaultTx(tx, Candidate{ItemID: faultedID}, ReasonStaleBase, "restage base did not advance")
	})
	if got := fixerState(t, f, faultedID); got != StateInQueue {
		t.Fatalf("fault-held fixer state = %q, want %q", got, StateInQueue)
	}

	gate := GateOutcome{RepairDetail: "new failure evidence"}
	repeatID, err := l.routeTrunkFixer(ctx, tip1, checks, gate, "", "")
	if err != nil || repeatID != faultedID {
		t.Fatalf("repeat of fault-held tip routed to (%q, %v), want (%q, nil)", repeatID, err, faultedID)
	}

	runGit(t, f.root, "commit", "--allow-empty", "-qm", "new red tip")
	tip2 := runGit(t, f.root, "rev-parse", TrunkRef)
	newID, err := l.routeTrunkFixer(ctx, tip2, checks, gate, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if want := TrunkFixerID(tip2); newID != want {
		t.Fatalf("newer tip routed to %q, want new fixer %q (not fault-held %q)", newID, want, faultedID)
	}
	if got := fixerState(t, f, newID); got != StateInQueue {
		t.Fatalf("new fixer state = %q, want %q", got, StateInQueue)
	}

	repeatID, err = l.routeTrunkFixer(ctx, tip2, checks, gate, "", "")
	if err != nil || repeatID != newID {
		t.Fatalf("repeat of newer tip routed to (%q, %v), want (%q, nil)", repeatID, err, newID)
	}
	if err := l.readStore(ctx, func(r *store.Reader) error {
		var text string
		if err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='trunk-green'`, faultedID).Scan(&text); err != nil {
			return err
		}
		if strings.Contains(text, gate.RepairDetail) {
			t.Fatalf("fault-held fixer received new failure evidence: %q", text)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSeedActiveFixers_ExcludesBlockedAndFaultedFixers(t *testing.T) {
	f, l := oqgp7Fixture(t)
	ctx := context.Background()
	l.cfg.Policy = &Policy{
		Backends: map[string]Backend{"fixture": {}},
		Seats:    map[string]string{TrunkFixerSeat: "fixture"},
	}
	l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3"}

	blockedID, err := l.fileTrunkFixer(ctx, "111111111111", []string{"go-test:tools/tillr-drain:./drain:TestA"}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/a.go"}})
	if err != nil {
		t.Fatal(err)
	}
	faultedID, err := l.fileTrunkFixer(ctx, "222222222222", []string{"go-test:tools/tillr-drain:./drain:TestB"}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/b.go"}})
	if err != nil {
		t.Fatal(err)
	}
	freshID, err := l.fileTrunkFixer(ctx, "333333333333", []string{"go-test:tools/tillr-drain:./drain:TestC"}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/c.go"}})
	if err != nil {
		t.Fatal(err)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, StateBlocked, blockedID); err != nil {
			return err
		}
		return appendEffectOn(tx, "drain.item-fault", "item", faultedID, map[string]any{
			"item_id": faultedID,
			"reason":  "gate-harness-error",
			"detail":  "broken test fault",
		}, l.cfg.Now())
	})

	decisions := mustPlan(t, l)
	byItem := map[string]Decision{}
	for _, p := range decisions {
		byItem[p.decision.ItemID] = p.decision
	}
	if d := byItem[freshID]; d.Action != ActionDispatch {
		t.Fatalf("fresh fixer %s = %+v, want dispatch (must not be starved by blocked %s or faulted %s)", freshID, d, blockedID, faultedID)
	}
}

func TestSettleTrunkAlreadyRed_TerminalFixerPromotesPassInherited(t *testing.T) {
	ctx := context.Background()
	f, l := oqgp7Fixture(t, "item-a")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	const check = "go-tool/unit"
	l.cfg.Steps = &oqgp7ReplaySteps{
		recordingSteps: &recordingSteps{},
		storePath:      f.storePath,
		replays:        map[string]ReplayOutcome{base: {Known: true, Red: []string{check}}},
	}
	gate := GateOutcome{
		Outcome:               GateFailed,
		FailingChecks:         []string{check},
		CandidateChangedPaths: []string{"src/a.go"},
		SuspectPaths:          []string{"src/a.go"},
		CheckReads:            map[string][]string{check: {"src/a.go"}},
	}
	first := Candidate{ItemID: "item-a", BaseSHA: base, RunID: "run-item-a-a0", LaneID: "lane-1"}
	firstHeld, err := l.acquitRedWithPaths(ctx, &first, gate, base, []string{check}, []string{"src/a.go"}, &LoopResult{})
	if err != nil || !firstHeld || first.TrunkFixer == nil {
		t.Fatalf("seed acquitRedWithPaths = (held=%v, fixer=%+v, err=%v), want open fixer", firstHeld, first.TrunkFixer, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id LIKE 'fixer-main-%'`, StateResolvedElsewhere); err != nil {
			return err
		}
		_, err := item.SetState(ctx, tx, "item-a", StateInQueue, l.cfg.Now(), item.WaitingOn{})
		return err
	})
	scoped := Candidate{ItemID: "item-a", BaseSHA: base, RunID: "run-item-a-a0b", LaneID: "lane-1"}
	scopedHeld, err := l.acquitRedWithPaths(ctx, &scoped, gate, base, []string{check}, []string{"src/a.go"}, &LoopResult{})
	if err != nil || !scopedHeld || scoped.TrunkFixer == nil {
		t.Fatalf("scoped acquitRedWithPaths = (held=%v, fixer=%+v, err=%v), want scoped open fixer", scopedHeld, scoped.TrunkFixer, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, StateResolvedElsewhere, scoped.TrunkFixer.FixerID); err != nil {
			return err
		}
		_, err := item.SetState(ctx, tx, "item-a", StateInQueue, l.cfg.Now(), item.WaitingOn{})
		return err
	})
	c := Candidate{ItemID: "item-a", BaseSHA: base, RunID: "run-item-a-a1"}
	out, held, err := l.settleTrunkAlreadyRed(ctx, &c, gate, &LoopResult{})
	if err != nil {
		t.Fatalf("settleTrunkAlreadyRed: %v", err)
	}
	if out != GatePassedInherited || held {
		t.Fatalf("settleTrunkAlreadyRed = (%q, held=%v), want (%q, false)", out, held, GatePassedInherited)
	}
	if c.RefusalDetail != "" {
		t.Fatalf("terminal fixer pass-inherited leaked refusal detail %q", c.RefusalDetail)
	}
}

func TestSettleGatePassedRedHeavy_TerminalFixerPromotesPassInherited(t *testing.T) {
	ctx := context.Background()
	f, l := oqgp7Fixture(t, "item-a")
	red := ownerCommit(t, f.root, "red.txt")
	const check = "go-test:tools/tillr-drain:./drain:TestRed"
	l.cfg.Steps = &s3RedHeavySteps{
		oqgp7ReplaySteps: &oqgp7ReplaySteps{recordingSteps: &recordingSteps{}, storePath: f.storePath},
		judgeRequiredFn: func(context.Context, string, string, string) (HeavyCheck, error) {
			return HeavyCheck{CheckID: check, Result: "fail"}, nil
		},
	}
	// Seed and close both the unscoped and scoped trunk fixers for (red, check).
	unscopedID, err := l.routeTrunkFixer(ctx, red, []string{check}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/red.go"}}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, StateResolvedElsewhere, unscopedID)
		return err
	})
	scopedID, err := l.routeTrunkFixer(ctx, red, []string{check}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/red.go"}}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, StateResolvedElsewhere, scopedID)
		return err
	})
	// Record the red heavy run on trunk so activeRedHeavyChecks sees it.
	dir, err := heavy.Directory(ctx, l.cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	heavyPayload, err := json.Marshal(HeavyRun{
		TipSHA: red,
		Checks: []HeavyCheck{{CheckID: check, Result: "fail", Reads: []string{"tools/tillr-drain/drain/"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "heavy.json"), heavyPayload, 0o644); err != nil {
		t.Fatal(err)
	}

	c := Candidate{ItemID: "item-a", BaseSHA: red, RunID: "run-item-a-a1"}
	gate := GateOutcome{
		Outcome:               GatePassed,
		CandidateChangedPaths: []string{"tools/tillr-drain/drain/red.go"},
	}
	held, refused, err := l.settleGatePassedRedHeavy(ctx, &c, &gate, &LoopResult{})
	if err != nil {
		t.Fatalf("settleGatePassedRedHeavy: %v", err)
	}
	if held || refused {
		t.Fatalf("settleGatePassedRedHeavy = (held=%v, refused=%v), want (false, false)", held, refused)
	}
	if gate.Outcome != GatePassedInherited {
		t.Fatalf("gate.Outcome = %q, want %q", gate.Outcome, GatePassedInherited)
	}
	if c.RefusalDetail != "" {
		t.Fatalf("terminal fixer pass-inherited leaked refusal detail %q", c.RefusalDetail)
	}
}
