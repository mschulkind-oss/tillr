package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestFixerInheritedGateFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		changed             string
		mixed, other, cycle bool
		outcome             string
		held, attached      bool
	}{
		{name: "disjoint", changed: "docs/guide.md", outcome: GatePassedInherited},
		{name: "mixed", changed: "docs/guide.md", mixed: true},
		{name: "self", changed: "src/input", attached: true},
		{name: "other", changed: "src/input", other: true, held: true},
		{name: "transitive cycle", changed: "src/input", other: true, cycle: true, attached: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l := oqgp7Fixture(t)
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			fixer, err := l.fileTrunkFixer(ctx, base, []string{"named"}, GateOutcome{SuspectPaths: []string{"base.txt"}})
			if err != nil {
				t.Fatal(err)
			}
			failing := []string{"unnamed"}
			if tc.mixed {
				failing = append(failing, "named/module")
			}
			steps := &oqgp7ReplaySteps{recordingSteps: &recordingSteps{}, storePath: f.storePath,
				replays: map[string]ReplayOutcome{base: {Known: true, Red: failing}}}
			l.cfg.Steps = steps
			if tc.other {
				other, err := l.fileTrunkFixer(ctx, "000-other", []string{"unnamed"}, GateOutcome{SuspectPaths: []string{"src/input"}})
				if err != nil {
					t.Fatal(err)
				}
				if tc.cycle {
					middle, err := l.fileTrunkFixer(ctx, "middle-commit", []string{"middle"}, GateOutcome{SuspectPaths: []string{"base.txt"}})
					if err != nil {
						t.Fatal(err)
					}
					for id, target := range map[string]string{other: middle, middle: fixer} {
						if err := steps.ItemState(ctx, id, "", StateBlocked, item.WaitingOn{Waiter: "item:" + target, Reason: "test dependency"}); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			c := Candidate{ItemID: fixer, BaseSHA: base, RunID: "fixer-run"}
			gate := GateOutcome{Outcome: GateFailed, FailingChecks: failing, CandidateChangedPaths: []string{tc.changed}, CheckWatches: map[string][]string{"unnamed": {"src/input"}}}
			out, held, err := l.settleTrunkAlreadyRed(ctx, &c, gate, &LoopResult{})
			if err != nil || out != tc.outcome || held != tc.held {
				t.Fatalf("outcome=%q held=%v err=%v", out, held, err)
			}
			named, err := l.fixerNamedChecks(ctx, fixer)
			if err != nil || allIn([]string{"unnamed"}, named) != tc.attached {
				t.Fatalf("named=%v err=%v", named, err)
			}
			if tc.attached && (!strings.Contains(c.RefusalDetail, base[:12]) || !strings.Contains(c.RefusalDetail, "unnamed")) {
				t.Fatalf("refusal did not name the check and red commit: %q", c.RefusalDetail)
			}
		})
	}
}

type fixerGateFixtureSteps struct {
	*ProcessSteps
}

func (s *fixerGateFixtureSteps) ItemState(ctx context.Context, id, run, state string, waiting ...item.WaitingOn) error {
	// The fixture runs the real lander without staging a worker graph. Use the
	// existing fixture writer for item completion, not a synthetic worker receipt.
	return (&fixerLandSteps{storePath: s.Store}).ItemState(ctx, id, run, state, waiting...)
}

func (s *fixerGateFixtureSteps) Verdict(ctx context.Context, c Candidate, verdict string) error {
	return (&fixerLandSteps{storePath: s.Store}).Verdict(ctx, c, verdict)
}

var (
	fixerGateToolsOnce sync.Once
	fixerGateToolsPath string
	fixerGateToolsErr  error
)

func fixerGateToolsDir(t *testing.T, repo string) string {
	t.Helper()
	fixerGateToolsOnce.Do(func() {
		dir, err := os.MkdirTemp("", "fixer-gate-tools-")
		if err != nil {
			fixerGateToolsErr = err
			return
		}
		RegisterTestCleanup(func() { _ = os.RemoveAll(dir) })
		if gateBin := os.Getenv("TILLR_DRAIN_TEST_GATE_BIN"); gateBin != "" {
			if raw, err := os.ReadFile(gateBin); err == nil {
				_ = os.WriteFile(filepath.Join(dir, "tillr-gate"), raw, 0o755)
			}
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		for _, tool := range []string{"tillr-land", "tillr-gate"} {
			bin := filepath.Join(dir, tool)
			if _, err := os.Stat(bin); err == nil {
				continue
			}
			wg.Add(1)
			go func(tool, bin string) {
				defer wg.Done()
				cmd := exec.Command("go", "build", "-buildvcs=false", "-o", bin, ".")
				cmd.Dir = filepath.Join(repo, "tools", tool)
				if out, err := cmd.CombinedOutput(); err != nil {
					mu.Lock()
					if fixerGateToolsErr == nil {
						fixerGateToolsErr = fmt.Errorf("build %s: %v: %s", tool, err, out)
					}
					mu.Unlock()
				}
			}(tool, bin)
		}
		wg.Wait()
		fixerGateToolsPath = dir
	})
	if fixerGateToolsErr != nil {
		t.Fatal(fixerGateToolsErr)
	}
	return fixerGateToolsPath
}

func TestFixerGateJudgesOwnDiffThenNamedChecksAndLands(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy multi-lane/integration stress test; run without -short")
	}
	t.Parallel()
	ctx := context.Background()
	repo, _ := repositoryFile(t, "tools/tillr-loop/go.mod")
	declareSiblingInputs(t)
	tmp := fixerGateToolsDir(t, repo)
	childEnv := []string{
		"PATH=" + tmp + string(os.PathListSeparator) + os.Getenv("PATH"),
		"TILLR_LOOP_REGISTRY=",
		"TILLR_INSTALL_ROOT=" + filepath.Join(repo, "tools"),
	}
	const testPath = "tools/tillr-drain/repair_test.go"
	const namedID = "fixture-suite"
	const retiredID = "go-test:tools/tillr-drain:example.invalid/repair:TestVariants/failover=true"
	const skippedID = "go-test:tools/tillr-drain:example.invalid/repair:TestVariants/skipped"
	for _, tc := range []struct {
		name, repair, want string
		names              []string
		lands              bool
	}{
		{"no name", "repaired", "pass", nil, true},
		{"named failure", "still red", "fail", []string{namedID}, false},
		{"named unavailable", "unavailable", "error", []string{namedID}, false},
		{"removed subtest", "repaired", "pass", []string{retiredID, namedID}, true},
		{"removed subtest with failure", "still red", "fail", []string{retiredID, namedID}, false},
		{"skipped subtest", "repaired", "error", []string{skippedID}, false},
		{"phase 2 refuses after phase 1 passes", "repaired // ordinary red", "fail", []string{namedID}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, l := passFixture(t)
			write := func(path, text string) {
				path = filepath.Join(f.root, path)
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				writeForkFile(t, path, text)
			}
			write("tools/gate/repo-gate", "#!/bin/sh\nexec "+filepath.Join(repo, "tools", "gate", "repo-gate")+" \"$@\"\n")
			if err := os.Chmod(filepath.Join(f.root, "tools", "gate", "repo-gate"), 0o755); err != nil {
				t.Fatal(err)
			}
			write("tools/tillr-drain/go.mod", "module example.invalid/repair\n\ngo 1.22\n")
			write("tools/tillr-drain/repair.go", "package repair\n")
			test := func(value string) string {
				if val, comment, ok := strings.Cut(value, " // "); ok {
					value = val
					return `package repair
import "testing"
// ` + comment + `
func TestBroken(t *testing.T) { if "` + value + `" != "repaired" { t.Fatal("repair test still red") } }
func TestVariants(t *testing.T) {
	t.Parallel()
    t.Run("skipped", func(t *testing.T) { t.Skip("fixture skipped") })
}
`
				}
				return `package repair
import "testing"
func TestBroken(t *testing.T) { if "` + value + `" != "repaired" { t.Fatal("repair test still red") } }
func TestVariants(t *testing.T) {
	t.Parallel()
    t.Run("skipped", func(t *testing.T) { t.Skip("fixture skipped") })
}
`
			}
			write(testPath, test("repaired"))
			// The named check is a heavy whole-tree declaration. Only the subtests that
			// exercise go-test subtest retirement or skip need `go test`; the rest check the
			// fixture file directly in shell to avoid compiling a module per subtest.
			// The unavailable case declares a tool no machine has, so the check cannot be judged.
			suiteCmd := `["sh","-c","if grep -q '\"still red\"' tools/tillr-drain/repair_test.go; then echo '--- FAIL: TestBroken (0.00s)'; echo 'repair test still red'; exit 1; fi"]`
			suiteTools := `["sh"]`
			if allIn([]string{retiredID}, tc.names) || allIn([]string{skippedID}, tc.names) {
				suiteCmd = `["sh","-c","cd tools/tillr-drain && exec go test -run '^TestBroken$'"]`
				suiteTools = `["sh","go"]`
			}
			if tc.name == "named unavailable" {
				suiteTools = `["sh","fixture-tool-nobody-installs"]`
			}
			write("tools/gate/checks/fixture-suite.json", `{"id":"fixture-suite","label":"fixture suite","scope":"tree","tier":"heavy","timeout_ms":600000,"reads":["tools/tillr-drain/"],"tools":`+suiteTools+`,"command":`+suiteCmd+`}`)
			write("tools/gate/checks/fixture-change.json", `{"id":"fixture-change","label":"fixture change","scope":"change","tier":"fast","budget_ms":2000,"reads":["tools/tillr-drain/"],"command":["sh","-c","! grep -q 'ordinary red' tools/tillr-drain/repair_test.go"]}`)
			write("tools/gate/checks/fixture-fast.json", `{"id":"fixture-fast","label":"fixture fast","scope":"tree","tier":"fast","budget_ms":2000,"reads":["tools/tillr-drain/"],"command":["true"]}`)
			// go_build_needed and tillr-gate both read go-build.json, so use a real declaration.
			write("tools/gate/checks/go-build.json", `{"id":"go-build","label":"fixture build","scope":"tree","tier":"fast","budget_ms":2000,"reads":["unrelated/"],"command":["true"]}`)
			runGit(t, f.root, "add", ".")
			runGit(t, f.root, "commit", "-qm", "green fixture")
			green := runGit(t, f.root, "rev-parse", "HEAD")
			runGit(t, f.root, "update-ref", "refs/tillr/green", green)
			removed := allIn([]string{retiredID}, tc.names)
			redTest := test("broken on trunk")
			if removed {
				redTest = strings.Replace(redTest, "func TestVariants(t *testing.T) {", `func TestVariants(t *testing.T) {
    t.Run("failover=true", func(t *testing.T) { t.Fatal("old dispatch test") })`, 1)
			}
			write(testPath, redTest)
			runGit(t, f.root, "add", ".")
			runGit(t, f.root, "commit", "-qm", "break the rolling test after green")
			base := runGit(t, f.root, "rev-parse", "HEAD")
			id, err := l.fileSingleScopedFixer(ctx, TrunkFixerID(base), "", base, tc.names, tc.names, GateOutcome{SuspectPaths: []string{testPath}}, "", "")
			if err != nil {
				t.Fatal(err)
			}
			if removed {
				write(testPath, test("broken on trunk"))
				runGit(t, f.root, "commit", "-qam", "replace the old dispatch subtest")
				base = runGit(t, f.root, "rev-parse", "HEAD")
			}
			lane := l.lanePath("lane-1")
			if err := os.MkdirAll(filepath.Dir(lane), 0755); err != nil {
				t.Fatal(err)
			}
			runGit(t, f.root, "worktree", "add", "-q", "-b", LaneBranch(f.laneRoot, "lane-1"), lane, base)
			writeForkFile(t, filepath.Join(lane, testPath), test(tc.repair))
			runGit(t, lane, "add", testPath)
			runGit(t, lane, "commit", "-qm", "fix: repair the rolling test")
			head := runGit(t, lane, "rev-parse", "HEAD")
			for _, file := range []string{FenceFile, ItemFenceFile} {
				writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), file), testPath+"\n")
			}
			steps := &ProcessSteps{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Now: time.Now,
				GateProgram: "tillr-loop gate", LandProgram: "tillr-loop land", FixerGateProgram: DefaultFixerGateProgram,
				ChildEnv: childEnv}
			l.cfg.Steps = &fixerGateFixtureSteps{ProcessSteps: steps}
			c := Candidate{ItemID: id, RunID: "run-fixer", LaneID: "lane-1", BaseSHA: base, HeadSHA: head, Worktree: lane}
			seedRunRecordFiles(t, f.root, l.laneDirPath("lane-1"), c.RunID, "", base)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				req := run.Request{RunID: c.RunID, ItemID: id, LaneID: "lane-1", Backend: "fixture"}
				return appendEffect(tx, dispatchStartedKind, req.RunID, pendingWork{
					Decision: Decision{ItemID: id, LaneID: "lane-1", RunRequest: &req},
					BaseSHA:  base,
				}, l.cfg.Now())
			})
			var result LoopResult
			_, landed, err := l.Verify(ctx, c, &result, nil)
			if err != nil && !(tc.want == "error" && errors.Is(err, errItemFaultHeld)) {
				steps, _ := os.ReadFile(filepath.Join(RunDir(f.root, c.RunID), StepsFile))
				logs, _ := filepath.Glob(filepath.Join(RunDir(f.root, c.RunID), "logs", "*.log"))
				for _, path := range logs {
					if raw, e := os.ReadFile(path); e == nil {
						t.Logf("%s: %s", filepath.Base(path), raw)
					}
				}
				t.Fatalf("verify: %v; steps: %s", err, steps)
			}
			if tc.want == "error" && (!errors.Is(err, errItemFaultHeld) || result.Rejected != 0) {
				t.Fatalf("unanswered named check did not hold: %v %+v", err, result)
			}
			if landed != tc.lands || (!tc.lands && runGit(t, f.root, "rev-parse", "HEAD") != base) {
				t.Fatalf("landed=%v want %v: %+v", landed, tc.lands, result)
			}
			if tc.want == "fail" && result.RefusedSteps[RefusalGate] != 1 {
				t.Fatalf("no gate refusal: %+v", result)
			}
			runDir := RunDir(f.root, c.RunID)
			var verdict struct {
				Result string `json:"result"`
				Checks []struct {
					ID     string `json:"check_id"`
					LogRef string `json:"log_ref"`
				} `json:"checks"`
			}
			payload, _ := readRecordPayload(filepath.Join(runDir, GateVerdictRecord))
			if json.Unmarshal(payload, &verdict) != nil || verdict.Result != tc.want {
				t.Fatalf("gate verdict: %s, want %s", payload, tc.want)
			}
			if err := l.readStore(ctx, func(r *store.Reader) error {
				var count int
				var saved string
				if err := r.QueryRow(`SELECT COUNT(*), COALESCE(MAX(json_extract(payload,'$.result')), '') FROM events WHERE kind=? AND object_id=?`, GateVerdictKind, c.RunID).Scan(&count, &saved); err != nil {
					return err
				}
				if count != 1 || saved != tc.want {
					t.Fatalf("stored gate judgment: %d records at %q, want one at %q", count, saved, tc.want)
				}
				if removed {
					if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, itemFaultKind, id).Scan(&count); err != nil {
						return err
					}
					if count != 0 {
						t.Fatalf("a removed subtest recorded %d fault holds", count)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if len(verdict.Checks) == 0 {
				t.Fatalf("gate did not log its checks: %s", payload)
			}
			var parts []string
			if raw, err := os.ReadFile(filepath.Join(runDir, "logs", "fixer-named.log")); err == nil {
				parts = append(parts, string(raw))
			}
			for _, chk := range verdict.Checks {
				if chk.LogRef == "" {
					continue
				}
				logPath := chk.LogRef
				if strings.HasSuffix(logPath, ".triage.log") {
					logPath = strings.TrimSuffix(logPath, ".triage.log") + ".log"
				}
				if raw, err := os.ReadFile(logPath); err == nil {
					parts = append(parts, string(raw))
				}
			}
			text := strings.Join(parts, "\n")
			ordinaryRan := strings.Contains(text, "fixture-change") && strings.Contains(text, "fixture-fast")
			namedRan := strings.Contains(text, "fixer named check "+namedID+":")
			expectPhase2 := tc.lands || len(tc.names) == 0 || tc.name == "phase 2 refuses after phase 1 passes"
			if ordinaryRan != expectPhase2 || namedRan != allIn([]string{namedID}, tc.names) {
				t.Fatalf("unexpected phase execution (ordinaryRan=%v want %v, namedRan=%v want %v):\n%s",
					ordinaryRan, expectPhase2, namedRan, allIn([]string{namedID}, tc.names), text)
			}
			if tc.name == "named unavailable" && (!strings.Contains(text, "fixer named check "+namedID+": could not judge") || !strings.Contains(text, "fixture-tool-nobody-installs")) {
				t.Fatalf("missing unknown evidence:\n%s", text)
			}
			if tc.name == "skipped subtest" && !strings.Contains(text, skippedID+": could not judge\ntest or enclosing test skipped at this commit") {
				t.Fatalf("skipped subtest must remain unjudged:\n%s", text)
			}
			if removed {
				for _, check := range verdict.Checks {
					if check.ID == retiredID {
						t.Fatalf("removed subtest was not omitted: %s", payload)
					}
				}
				if !strings.Contains(text, retiredID+": dropped (test not present at this commit)") {
					t.Fatalf("missing dropped-subtest evidence:\n%s", text)
				}
			}
			if tc.name == "named failure" && !strings.Contains(text, "TestBroken") {
				t.Fatalf("missing named failure evidence:\n%s", text)
			}
		})
	}
}

func TestTrunkRepairGateUsesRepairPriorityClass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	work := t.TempDir()
	outFile := filepath.Join(t.TempDir(), "niceness.txt")
	gateProg := executable(t, fmt.Sprintf(`nice > %q
exit 0
`, outFile))
	prio := newNicePriority("test")
	defer prio.Close()
	repairNice, _ := prio.NiceTarget(ProcessClassRepair)
	gateNice, _ := prio.NiceTarget(ProcessClassGate)
	steps := &ProcessSteps{
		Root:             root,
		Store:            gateTimingStore(t, root),
		GateProgram:      gateProg,
		FixerGateProgram: gateProg,
		Now:              time.Now,
		priority:         prio,
	}

	for _, tc := range []struct {
		name   string
		itemID string
		runID  string
		want   int
	}{
		{name: "ordinary candidate", itemID: "item-ordinary-1", runID: "run-item-ordinary-1", want: gateNice},
		{name: "revert gate", itemID: RevertItemID("deadbeef1234"), runID: "run-revert-deadbeef1234-cafebabe5678", want: repairNice},
		{name: "trunk fixer gate", itemID: TrunkFixerID("deadbeef1234"), runID: "run-fixer-main-deadbeef1234-a1-n1", want: repairNice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(outFile)
			c := Candidate{
				ItemID:   tc.itemID,
				LaneID:   "lane-1",
				RunID:    tc.runID,
				Worktree: work,
				BaseSHA:  "1111111111111111111111111111111111111111",
				HeadSHA:  "2222222222222222222222222222222222222222",
			}
			if _, err := steps.Gate(ctx, c); err != nil {
				t.Fatalf("Gate: %v", err)
			}
			got, err := os.ReadFile(outFile)
			if err != nil {
				t.Fatalf("read %s: %v", outFile, err)
			}
			if strings.TrimSpace(string(got)) != strconv.Itoa(tc.want) {
				t.Fatalf("gate nice = %q, want %d", strings.TrimSpace(string(got)), tc.want)
			}
		})
	}

	t.Run("fixer-gate named check", func(t *testing.T) {
		_ = os.Remove(outFile)
		c := Candidate{
			ItemID:   TrunkFixerID("deadbeef1234"),
			LaneID:   "lane-1",
			RunID:    "run-fixer-main-deadbeef1234-a1-n1",
			Worktree: work,
			BaseSHA:  "1111111111111111111111111111111111111111",
			HeadSHA:  "2222222222222222222222222222222222222222",
		}
		res, out := steps.fixerCheck(ctx, c, "legacy-suite")
		if res != "pass" {
			t.Fatalf("fixerCheck = %q (%s), want pass", res, out)
		}
		got, err := os.ReadFile(outFile)
		if err != nil {
			t.Fatalf("read %s: %v", outFile, err)
		}
		if strings.TrimSpace(string(got)) != strconv.Itoa(repairNice) {
			t.Fatalf("fixerCheck nice = %q, want %d", strings.TrimSpace(string(got)), repairNice)
		}
	})
}

type twoPhaseFixerSteps struct {
	*recordingSteps
	answers     map[string]string
	phase1Calls []string
	gateCalls   int
	gateOutcome GateOutcome
	writeGate   func(c Candidate)
}

func (s *twoPhaseFixerSteps) fixerCheck(_ context.Context, _ Candidate, id string) (string, string) {
	s.phase1Calls = append(s.phase1Calls, id)
	ans := s.answers[id]
	if ans == "" {
		ans = "pass"
	}
	return ans, "output for " + id + ": " + ans
}

func (s *twoPhaseFixerSteps) Gate(_ context.Context, c Candidate) (GateOutcome, error) {
	s.gateCalls++
	if s.writeGate != nil {
		s.writeGate(c)
	}
	return s.gateOutcome, nil
}

func TestSettleFixerGateTargetedFirstAndFailFast(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	broad := "go-test-tillr-drain"
	narrow := "suite/sub"
	leaf := "go-test:tools/tillr-drain:./drain:TestTargeted"

	t.Run("stops on first Fail and skips remaining Phase 1 and Phase 2", func(t *testing.T) {
		f, l := passFixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		fixerID, err := l.fileSingleScopedFixer(ctx, TrunkFixerID(base), "", base, []string{broad, narrow, leaf}, []string{broad, narrow, leaf}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/fixer_gate.go"}}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		steps := &twoPhaseFixerSteps{
			recordingSteps: &recordingSteps{},
			answers: map[string]string{
				leaf:   "fail",
				narrow: "pass",
				broad:  "pass",
			},
			gateOutcome: GateOutcome{Outcome: GatePassed},
		}
		l.cfg.Steps = steps

		c := Candidate{ItemID: fixerID, LaneID: "lane-1", RunID: "run-tg4-fail", Worktree: f.root, BaseSHA: base, HeadSHA: base}
		var gate GateOutcome
		var res LoopResult
		accepted, err := l.settleFixerGate(ctx, &c, &gate, &res)
		if err != nil || accepted || res.Rejected != 1 {
			t.Fatalf("settleFixerGate = (accepted=%v, rejected=%d, err=%v), want (false, 1, nil)", accepted, res.Rejected, err)
		}
		if !slices.Equal(steps.phase1Calls, []string{leaf}) {
			t.Fatalf("phase1Calls = %v, want only %v (narrowest-first, fail-fast)", steps.phase1Calls, []string{leaf})
		}
		if steps.gateCalls != 0 {
			t.Fatalf("Phase 2 Gate was called %d times, want 0 after Phase 1 Fail", steps.gateCalls)
		}
		payload, ok := readRecordPayload(filepath.Join(RunDir(f.root, c.RunID), GateVerdictRecord))
		if !ok {
			t.Fatal("expected gate.verdict.json to be written on Phase 1 Fail")
		}
		var verdict struct {
			Result string `json:"result"`
			Checks []struct {
				CheckID string `json:"check_id"`
				Result  string `json:"result"`
				LogRef  string `json:"log_ref"`
			} `json:"checks"`
		}
		if err := json.Unmarshal(payload, &verdict); err != nil || verdict.Result != GateFailed {
			t.Fatalf("verdict = %s, err=%v, want result=%s", payload, err, GateFailed)
		}
		if len(verdict.Checks) != 1 || verdict.Checks[0].CheckID != leaf || verdict.Checks[0].LogRef == "" {
			t.Fatalf("verdict checks = %+v, want failing check %q with log_ref", verdict.Checks, leaf)
		}
		logBytes, err := os.ReadFile(verdict.Checks[0].LogRef)
		if err != nil || !strings.Contains(string(logBytes), "output for "+leaf+": fail") {
			t.Fatalf("failing log_ref %q = %q (err=%v)", verdict.Checks[0].LogRef, string(logBytes), err)
		}
	})

	t.Run("stops on first Unavailable and records gateFault", func(t *testing.T) {
		f, l := passFixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		fixerID, err := l.fileSingleScopedFixer(ctx, TrunkFixerID(base), "", base, []string{broad, narrow, leaf}, []string{broad, narrow, leaf}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/fixer_gate.go"}}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		steps := &twoPhaseFixerSteps{
			recordingSteps: &recordingSteps{},
			answers: map[string]string{
				leaf:   "pass",
				narrow: "error",
				broad:  "pass",
			},
			gateOutcome: GateOutcome{Outcome: GatePassed},
		}
		l.cfg.Steps = steps

		c := Candidate{ItemID: fixerID, LaneID: "lane-1", RunID: "run-tg4-unavail", Worktree: f.root, BaseSHA: base, HeadSHA: base}
		var gate GateOutcome
		var res LoopResult
		accepted, err := l.settleFixerGate(ctx, &c, &gate, &res)
		if accepted || !errors.Is(err, errItemFaultHeld) || res.Rejected != 0 {
			t.Fatalf("settleFixerGate = (accepted=%v, rejected=%d, err=%v), want (false, 0, errItemFaultHeld)", accepted, res.Rejected, err)
		}
		if !slices.Equal(steps.phase1Calls, []string{leaf, narrow}) {
			t.Fatalf("phase1Calls = %v, want %v (stop on Unavailable)", steps.phase1Calls, []string{leaf, narrow})
		}
		if steps.gateCalls != 0 {
			t.Fatalf("Phase 2 Gate was called %d times, want 0 after Phase 1 Unavailable", steps.gateCalls)
		}
		payload, ok := readRecordPayload(filepath.Join(RunDir(f.root, c.RunID), GateVerdictRecord))
		if !ok {
			t.Fatal("expected gate.verdict.json to be written on Phase 1 Unavailable")
		}
		var verdict struct {
			Result string `json:"result"`
		}
		if err := json.Unmarshal(payload, &verdict); err != nil || verdict.Result != GateErrored {
			t.Fatalf("verdict = %s, err=%v, want result=%s", payload, err, GateErrored)
		}
	})
}

func TestSettleFixerGatePhaseTwoAndEmptyIDs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	narrow := "suite/sub"
	leaf := "go-test:tools/tillr-drain:./drain:TestTargeted"
	unrelatedHeavy := "unrelated-heavy-suite"

	writePhase2Verdict := func(t *testing.T, root, base, tree, result string) func(Candidate) {
		return func(c Candidate) {
			path := filepath.Join(RunDir(root, c.RunID), GateVerdictRecord)
			writeTestRecordEnvelope(t, path, LegacyGateVerdictKind, "verdict-phase2", map[string]any{
				"verdict_id":      "verdict-phase2",
				"plan_id":         "plan-phase2",
				"registry_digest": "sha256:0000",
				"base_sha":        base,
				"tree_sha":        tree,
				"result":          result,
				"checks": []map[string]any{
					{"check_id": "fast-change", "result": result, "duration_ms": 1, "log_ref": ""},
				},
			})
		}
	}

	t.Run("all Phase 1 checks pass then Phase 2 emits binding verdict", func(t *testing.T) {
		f, l := passFixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		tree := runGit(t, f.root, "rev-parse", "HEAD^{tree}")
		fixerID, err := l.fileSingleScopedFixer(ctx, TrunkFixerID(base), "", base, []string{narrow, leaf}, []string{narrow, leaf}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/fixer_gate.go"}}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		steps := &twoPhaseFixerSteps{
			recordingSteps: &recordingSteps{},
			answers:        map[string]string{leaf: "pass", narrow: "pass"},
			gateOutcome:    GateOutcome{Outcome: GatePassed},
			writeGate:      writePhase2Verdict(t, f.root, base, tree, "pass"),
		}
		l.cfg.Steps = steps

		c := Candidate{ItemID: fixerID, LaneID: "lane-1", RunID: "run-tg4-pass", Worktree: f.root, BaseSHA: base, HeadSHA: base}
		var gate GateOutcome
		var res LoopResult
		accepted, err := l.settleFixerGate(ctx, &c, &gate, &res)
		if err != nil || !accepted {
			t.Fatalf("settleFixerGate = (accepted=%v, err=%v), want (true, nil)", accepted, err)
		}
		if !slices.Equal(steps.phase1Calls, []string{leaf, narrow}) {
			t.Fatalf("phase1Calls = %v, want %v", steps.phase1Calls, []string{leaf, narrow})
		}
		if steps.gateCalls != 1 {
			t.Fatalf("gateCalls = %d, want 1", steps.gateCalls)
		}
		if slices.Contains(steps.phase1Calls, unrelatedHeavy) {
			t.Fatalf("unrelated heavy check %q must never execute", unrelatedHeavy)
		}
		payload, ok := readRecordPayload(filepath.Join(RunDir(f.root, c.RunID), GateVerdictRecord))
		if !ok {
			t.Fatal("expected binding gate.verdict.json")
		}
		var verdict struct {
			BaseSHA string `json:"base_sha"`
			TreeSHA string `json:"tree_sha"`
			Result  string `json:"result"`
			Checks  []struct {
				CheckID string `json:"check_id"`
			} `json:"checks"`
		}
		if err := json.Unmarshal(payload, &verdict); err != nil || verdict.Result != "pass" || verdict.BaseSHA != base || verdict.TreeSHA != tree {
			t.Fatalf("verdict = %s, err=%v", payload, err)
		}
		if len(verdict.Checks) != 3 {
			t.Fatalf("verdict checks = %+v, want fast-change + 2 phase1 checks", verdict.Checks)
		}
	})

	t.Run("Phase 1 passes and Phase 2 fails notes Phase 1 passed", func(t *testing.T) {
		f, l := passFixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		tree := runGit(t, f.root, "rev-parse", "HEAD^{tree}")
		fixerID, err := l.fileTrunkFixer(ctx, base, []string{leaf}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/fixer_gate.go"}})
		if err != nil {
			t.Fatal(err)
		}
		steps := &twoPhaseFixerSteps{
			recordingSteps: &recordingSteps{},
			answers:        map[string]string{leaf: "pass"},
			gateOutcome:    GateOutcome{Outcome: GateFailed},
			writeGate:      writePhase2Verdict(t, f.root, base, tree, "fail"),
		}
		l.cfg.Steps = steps

		c := Candidate{ItemID: fixerID, LaneID: "lane-1", RunID: "run-tg4-p2-fail", Worktree: f.root, BaseSHA: base, HeadSHA: base}
		var gate GateOutcome
		var res LoopResult
		accepted, err := l.settleFixerGate(ctx, &c, &gate, &res)
		if err != nil || accepted || res.Rejected != 1 {
			t.Fatalf("settleFixerGate = (accepted=%v, rejected=%d, err=%v), want (false, 1, nil)", accepted, res.Rejected, err)
		}
		if !strings.Contains(c.RefusalDetail, "phase 1 targeted checks passed") {
			t.Fatalf("RefusalDetail = %q, want note that phase 1 passed", c.RefusalDetail)
		}
		payload, ok := readRecordPayload(filepath.Join(RunDir(f.root, c.RunID), GateVerdictRecord))
		if !ok {
			t.Fatal("expected gate.verdict.json")
		}
		var verdict struct {
			Result string `json:"result"`
			Checks []struct {
				CheckID string `json:"check_id"`
				Result  string `json:"result"`
			} `json:"checks"`
		}
		if err := json.Unmarshal(payload, &verdict); err != nil || verdict.Result != "fail" {
			t.Fatalf("verdict = %s, err=%v", payload, err)
		}
		var sawPhase1Pass bool
		for _, chk := range verdict.Checks {
			if chk.CheckID == leaf && chk.Result == "pass" {
				sawPhase1Pass = true
			}
		}
		if !sawPhase1Pass {
			t.Fatalf("verdict checks = %+v, want %q recorded as pass", verdict.Checks, leaf)
		}
	})

	t.Run("empty ids skips Phase 1 directly to Phase 2", func(t *testing.T) {
		f, l := passFixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		tree := runGit(t, f.root, "rev-parse", "HEAD^{tree}")
		fixerID, err := l.fileTrunkFixer(ctx, base, nil, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/fixer_gate.go"}})
		if err != nil {
			t.Fatal(err)
		}
		steps := &twoPhaseFixerSteps{
			recordingSteps: &recordingSteps{},
			gateOutcome:    GateOutcome{Outcome: GatePassed},
			writeGate:      writePhase2Verdict(t, f.root, base, tree, "pass"),
		}
		l.cfg.Steps = steps

		c := Candidate{ItemID: fixerID, LaneID: "lane-1", RunID: "run-tg4-empty", Worktree: f.root, BaseSHA: base, HeadSHA: base}
		var gate GateOutcome
		var res LoopResult
		accepted, err := l.settleFixerGate(ctx, &c, &gate, &res)
		if err != nil || !accepted {
			t.Fatalf("settleFixerGate = (accepted=%v, err=%v), want (true, nil)", accepted, err)
		}
		if len(steps.phase1Calls) != 0 {
			t.Fatalf("phase1Calls = %v, want 0 when len(ids) == 0", steps.phase1Calls)
		}
		if steps.gateCalls != 1 {
			t.Fatalf("gateCalls = %d, want 1", steps.gateCalls)
		}
	})

	t.Run("Phase 2 PreconditionError holds as candidate-record-mismatch", func(t *testing.T) {
		f, l := passFixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		fixerID, err := l.fileTrunkFixer(ctx, base, nil, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/fixer_gate.go"}})
		if err != nil {
			t.Fatal(err)
		}
		detail := gateNonAncestorDetail(base, base, "tillr-gate checks: could not judge: --base must resolve to an ancestor of --head", "")
		steps := &twoPhaseFixerSteps{
			recordingSteps: &recordingSteps{},
			gateOutcome: GateOutcome{
				Outcome:           GateErrored,
				ErrorDetail:       detail,
				PreconditionError: true,
			},
		}
		l.cfg.Steps = steps

		c := Candidate{ItemID: fixerID, LaneID: "lane-1", RunID: "run-tg4-precond", Worktree: f.root, BaseSHA: base, HeadSHA: base}
		var gate GateOutcome
		var res LoopResult
		accepted, err := l.settleFixerGate(ctx, &c, &gate, &res)
		if accepted || !errors.Is(err, errItemFaultHeld) {
			t.Fatalf("settleFixerGate = (accepted=%v, err=%v), want (false, errItemFaultHeld)", accepted, err)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			fault, held := faults[fixerID]
			if !held || fault.Reason != ReasonCandidateMismatch || fault.Detail != detail {
				t.Errorf("fixer fault = %+v (held %v), want %s with %q", fault, held, ReasonCandidateMismatch, detail)
			}
			return nil
		})
	})
}

type splitTestSteps struct {
	*twoPhaseFixerSteps
	tipRed       map[string]bool
	outputs      map[string]string
	blockedItem  string
	blockedState string
	blockedWait  item.WaitingOn
}

func (s *splitTestSteps) ItemState(_ context.Context, itemID, _, state string, wait ...item.WaitingOn) error {
	s.blockedItem = itemID
	s.blockedState = state
	if len(wait) > 0 {
		s.blockedWait = wait[0]
	}
	return nil
}

func (s *splitTestSteps) fixerCheck(ctx context.Context, c Candidate, id string) (string, string) {
	ans, out := s.twoPhaseFixerSteps.fixerCheck(ctx, c, id)
	if custom, ok := s.outputs[id]; ok {
		return ans, custom
	}
	return ans, out
}

func (s *splitTestSteps) Replay(_ context.Context, _ Candidate, _ string, checks []string) (ReplayOutcome, error) {
	var red []string
	for _, id := range checks {
		if s.tipRed[id] {
			red = append(red, id)
		}
	}
	return ReplayOutcome{Known: true, Red: red}, nil
}

func TestFixerGateRefusalSplitting(t *testing.T) {
	ctx := context.Background()
	testA := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestOwnA"
	testB := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/fixer:TestOtherB"
	testC := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/fixer:TestOtherC"

	t.Run("Case 1 disjoint: pre-existing T_new splits and lands pass-inherited", func(t *testing.T) {
		f, l := passFixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		fixerID, err := l.fileSingleScopedFixer(ctx, TrunkFixerID(base), "", base, []string{testA}, []string{testA}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/a.go"}}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		steps := &splitTestSteps{
			twoPhaseFixerSteps: &twoPhaseFixerSteps{
				recordingSteps: &recordingSteps{},
				answers:        map[string]string{testA: "pass"},
				gateOutcome: GateOutcome{
					Outcome:               GateFailed,
					FailingChecks:         []string{testB},
					CandidateChangedPaths: []string{"tools/tillr-drain/drain/a.go"},
					CheckReads:            map[string][]string{testB: {"tools/tillr-drain/fixer/"}},
				},
			},
			tipRed: map[string]bool{testB: true},
		}
		l.cfg.Steps = steps

		c := Candidate{ItemID: fixerID, LaneID: "lane-1", RunID: "run-case1-disjoint", Worktree: f.root, BaseSHA: base, HeadSHA: base}
		var gate GateOutcome
		var res LoopResult
		accepted, err := l.settleFixerGate(ctx, &c, &gate, &res)
		if err != nil || !accepted || gate.Outcome != GatePassedInherited || res.Rejected != 0 {
			t.Fatalf("settleFixerGate = (accepted=%v, outcome=%q, rejected=%d, err=%v), want (true, %q, 0, nil)", accepted, gate.Outcome, res.Rejected, err, GatePassedInherited)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT item_id, state FROM items WHERE item_id LIKE 'fixer-main-%' ORDER BY item_id`)
			if err != nil {
				return err
			}
			defer rows.Close()
			var splitFound bool
			for rows.Next() {
				var id, state string
				if err := rows.Scan(&id, &state); err != nil {
					return err
				}
				if id != fixerID && state == StateInQueue {
					splitFound = true
				}
			}
			if !splitFound {
				t.Errorf("expected a new scoped fixer in queue for %s", testB)
			}
			return nil
		})
	})

	t.Run("Case 1 intersecting: pre-existing T_new splits and lands pass-inherited without waiting on new fixer", func(t *testing.T) {
		f, l := passFixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		fixerID, err := l.fileSingleScopedFixer(ctx, TrunkFixerID(base), "", base, []string{testA}, []string{testA}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/a.go"}}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		steps := &splitTestSteps{
			twoPhaseFixerSteps: &twoPhaseFixerSteps{
				recordingSteps: &recordingSteps{},
				answers:        map[string]string{testA: "pass"},
				gateOutcome: GateOutcome{
					Outcome:               GateFailed,
					FailingChecks:         []string{testB},
					CandidateChangedPaths: []string{"tools/tillr-drain/fixer/b.go"},
					CheckReads:            map[string][]string{testB: {"tools/tillr-drain/fixer/"}},
				},
			},
			tipRed: map[string]bool{testB: true},
		}
		l.cfg.Steps = steps

		c := Candidate{ItemID: fixerID, LaneID: "lane-1", RunID: "run-case1-intersect", Worktree: f.root, BaseSHA: base, HeadSHA: base}
		var gate GateOutcome
		var res LoopResult
		accepted, err := l.settleFixerGate(ctx, &c, &gate, &res)
		if err != nil || !accepted || gate.Outcome != GatePassedInherited || c.TrunkAcquitted || c.TrunkFixer != nil || res.Rejected != 0 {
			t.Fatalf("settleFixerGate = (accepted=%v, outcome=%q, acq=%v, trunkFixer=%+v, rej=%d, err=%v), want (true, %q, false, nil, 0, nil)", accepted, gate.Outcome, c.TrunkAcquitted, c.TrunkFixer, res.Rejected, err, GatePassedInherited)
		}
		if steps.blockedItem == fixerID {
			t.Fatalf("ItemState(%q, %q, %+v) was set; intersecting split must not hold the fixer", steps.blockedItem, steps.blockedState, steps.blockedWait)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			var splitFound bool
			rows, err := r.Query(`SELECT item_id FROM items WHERE item_id LIKE 'fixer-main-%' AND item_id != ? AND state = ?`, fixerID, StateInQueue)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				splitFound = true
			}
			if !splitFound {
				t.Errorf("expected a new scoped fixer in queue for %s", testB)
			}
			return rows.Err()
		})
	})

	t.Run("Case 2: unpinnable whole-suite fixer narrows to two packages and resolves parent elsewhere", func(t *testing.T) {
		f, l := passFixture(t)
		// Create tools/tillr-drain/go.mod and package dirs so DeclarationGoSuiteFailures resolves the module path.
		for _, dir := range []string{
			filepath.Join(f.root, "tools", "tillr-drain", "drain"),
			filepath.Join(f.root, "tools", "tillr-drain", "fixer"),
		} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(f.root, "tools", "tillr-drain", "go.mod"), []byte("module github.com/mschulkind-oss/tillr-drain\n\ngo 1.23\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.root, "tools", "tillr-drain", "drain", "a.go"), []byte("package drain\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.root, "tools", "tillr-drain", "fixer", "b.go"), []byte("package fixer\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.root, "tools", "tillr-drain", "drain", "a_test.go"), []byte("package drain\n\nimport \"testing\"\n\nfunc TestOwnA(t *testing.T) {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.root, "tools", "tillr-drain", "fixer", "b_test.go"), []byte("package fixer\n\nimport \"testing\"\n\nfunc TestOtherB(t *testing.T) {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, f.root, "add", "tools/tillr-drain")
		runGit(t, f.root, "commit", "-m", "add go.mod and packages")
		base := runGit(t, f.root, "rev-parse", TrunkRef)

		suiteID := "go-test-tillr-drain"
		fixerID, err := l.fileSingleScopedFixer(ctx, TrunkFixerID(base), "", base, []string{suiteID}, []string{suiteID}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/"}}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		multiPkgLog := strings.Join([]string{
			"--- FAIL: TestOwnA (0.01s)",
			"    a_test.go:10: boom A",
			"FAIL\tgithub.com/mschulkind-oss/tillr-drain/drain\t0.02s",
			"--- FAIL: TestOtherB (0.01s)",
			"    b_test.go:20: boom B",
			"FAIL\tgithub.com/mschulkind-oss/tillr-drain/fixer\t0.02s",
		}, "\n")
		steps := &splitTestSteps{
			twoPhaseFixerSteps: &twoPhaseFixerSteps{
				recordingSteps: &recordingSteps{},
				answers:        map[string]string{suiteID: "fail"},
			},
			outputs: map[string]string{suiteID: multiPkgLog},
		}
		l.cfg.Steps = steps

		c := Candidate{ItemID: fixerID, LaneID: "lane-1", RunID: "run-case2-narrow", Worktree: f.root, BaseSHA: base, HeadSHA: base}
		var gate GateOutcome
		var res LoopResult
		accepted, err := l.settleFixerGate(ctx, &c, &gate, &res)
		if err != nil || accepted || !c.TrunkAcquitted || res.Rejected != 0 {
			t.Fatalf("settleFixerGate = (accepted=%v, acq=%v, rej=%d, err=%v), want (false, true, 0, nil)", accepted, c.TrunkAcquitted, res.Rejected, err)
		}
		if gotState := itemStateOf(t, f.storePath, fixerID); gotState != StateResolvedElsewhere {
			t.Fatalf("parent fixer state = %q, want %q", gotState, StateResolvedElsewhere)
		}
		var scopedCount int
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'fixer-main-%' AND item_id != ? AND state = ?`, fixerID, StateInQueue).Scan(&scopedCount)
		})
		if scopedCount != 2 {
			t.Fatalf("scoped fixers filed = %d, want 2", scopedCount)
		}
	})

	t.Run("Case 3: candidate-introduced regression returns RefusalGate without splitting", func(t *testing.T) {
		f, l := passFixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		fixerID, err := l.fileSingleScopedFixer(ctx, TrunkFixerID(base), "", base, []string{testA}, []string{testA}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/a.go"}}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		steps := &splitTestSteps{
			twoPhaseFixerSteps: &twoPhaseFixerSteps{
				recordingSteps: &recordingSteps{},
				answers:        map[string]string{testA: "pass"},
				gateOutcome: GateOutcome{
					Outcome:       GateFailed,
					FailingChecks: []string{testB},
				},
			},
			tipRed: map[string]bool{testB: false},
		}
		l.cfg.Steps = steps

		c := Candidate{ItemID: fixerID, LaneID: "lane-1", RunID: "run-case3-reg", Worktree: f.root, BaseSHA: base, HeadSHA: base}
		var gate GateOutcome
		var res LoopResult
		accepted, err := l.settleFixerGate(ctx, &c, &gate, &res)
		if err != nil || accepted || res.Rejected != 1 || res.RefusedSteps[RefusalGate] != 1 {
			t.Fatalf("settleFixerGate = (accepted=%v, rej=%d, steps=%v, err=%v), want (false, 1, gate:1, nil)", accepted, res.Rejected, res.RefusedSteps, err)
		}
	})

	t.Run("Case 4: S11 disjoint swap records signal without filing split_calls", func(t *testing.T) {
		f, l := passFixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		fixerID, err := l.fileSingleScopedFixer(ctx, TrunkFixerID(base), "", base, []string{testA}, []string{testA}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/a.go"}}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		steps := &splitTestSteps{
			twoPhaseFixerSteps: &twoPhaseFixerSteps{
				recordingSteps: &recordingSteps{},
				answers:        map[string]string{testA: "pass"},
				gateOutcome: GateOutcome{
					Outcome:       GateFailed,
					FailingChecks: []string{testB},
				},
			},
			tipRed: map[string]bool{testB: false, testC: false},
		}
		l.cfg.Steps = steps

		c1 := Candidate{ItemID: fixerID, LaneID: "lane-1", RunID: "run-case4-1", Worktree: f.root, BaseSHA: base, HeadSHA: base}
		var g1 GateOutcome
		var r1 LoopResult
		if accepted, err := l.settleFixerGate(ctx, &c1, &g1, &r1); err != nil || accepted || r1.Rejected != 1 {
			t.Fatalf("first refusal = (%v, %d, %v)", accepted, r1.Rejected, err)
		}

		steps.gateOutcome = GateOutcome{Outcome: GateFailed, FailingChecks: []string{testC}}
		c2 := Candidate{ItemID: fixerID, LaneID: "lane-1", RunID: "run-case4-2", Worktree: f.root, BaseSHA: base, HeadSHA: base}
		var g2 GateOutcome
		var r2 LoopResult
		accepted, err := l.settleFixerGate(ctx, &c2, &g2, &r2)
		if err != nil || accepted || r2.Rejected != 1 {
			t.Fatalf("second refusal = (%v, %d, %v)", accepted, r2.Rejected, err)
		}
		if !slices.Contains(c2.SplitSignals, "S11") {
			t.Fatalf("c2.SplitSignals = %v, want S11", c2.SplitSignals)
		}
		ref := refusalOf(t, f, "run-case4-2")
		if !slices.Contains(ref.SplitSignals, "S11") {
			t.Fatalf("recorded refusal SplitSignals = %+v, want S11", ref)
		}
		var splitCallCount int
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM split_calls WHERE item_id = ?`, fixerID).Scan(&splitCallCount)
		})
		if splitCallCount != 0 {
			t.Fatalf("split_calls count = %d, want 0 while OQ-SP2 is open", splitCallCount)
		}
	})

	t.Run("Store error during split filing records drain.item-fault without dropping T_new or landing", func(t *testing.T) {
		f, l := passFixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		fixerID, err := l.fileSingleScopedFixer(ctx, TrunkFixerID(base), "", base, []string{testA}, []string{testA}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/a.go"}}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		steps := &splitTestSteps{
			twoPhaseFixerSteps: &twoPhaseFixerSteps{
				recordingSteps: &recordingSteps{},
				answers:        map[string]string{testA: "pass"},
				gateOutcome: GateOutcome{
					Outcome:               GateFailed,
					FailingChecks:         []string{testB},
					CandidateChangedPaths: []string{"tools/tillr-drain/drain/a.go"},
					CheckReads:            map[string][]string{testB: {"tools/tillr-drain/fixer/"}},
				},
			},
			tipRed: map[string]bool{testB: true},
		}
		l.cfg.Steps = steps

		splitFixerFileHook = func(context.Context, string, []string) error {
			return errors.New("simulated store write error")
		}
		t.Cleanup(func() { splitFixerFileHook = nil })

		c := Candidate{ItemID: fixerID, LaneID: "lane-1", RunID: "run-split-store-err", Worktree: f.root, BaseSHA: base, HeadSHA: base}
		var gate GateOutcome
		var res LoopResult
		accepted, err := l.settleFixerGate(ctx, &c, &gate, &res)
		if accepted || !errors.Is(err, errItemFaultHeld) {
			t.Fatalf("settleFixerGate = (accepted=%v, err=%v), want (false, errItemFaultHeld)", accepted, err)
		}
		if gotState := itemStateOf(t, f.storePath, fixerID); gotState != StateInQueue {
			t.Fatalf("fixer state = %q, want %q", gotState, StateInQueue)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			fault, held := faults[fixerID]
			if !held || !strings.Contains(fault.Detail, "simulated store write error") {
				t.Errorf("fixer fault = %+v (held %v), want store error detail", fault, held)
			}
			return nil
		})
	})
}

func TestFixerCheckExportsFailFastAndPriorityUnits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("exports fail-fast and watermark failing_units to run scratch dir", func(t *testing.T) {
		f, _ := passFixture(t)
		gateDir := filepath.Join(f.root, ".git", "tillr-gate")
		if err := os.MkdirAll(gateDir, 0o755); err != nil {
			t.Fatal(err)
		}
		wm := heavy.CheckWatermarks{
			Version: heavy.CheckWatermarksVersion,
			Checks: map[string]heavy.CheckWatermark{
				"named-check": {
					CheckID:      "named-check",
					Status:       "red",
					FailingUnits: []string{"tools/example/pkg:TestBroken", "opaque-unit-42"},
				},
			},
		}
		rawWM, err := json.Marshal(wm)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(gateDir, heavy.CheckWatermarksFile), rawWM, 0o644); err != nil {
			t.Fatal(err)
		}

		envOut := filepath.Join(t.TempDir(), "captured.env")
		prog := executable(t, fmt.Sprintf("env > %q\nexit 0\n", envOut))
		laneRoot := t.TempDir()
		steps := &ProcessSteps{
			Root:             f.root,
			LaneRoot:         laneRoot,
			FixerGateProgram: prog,
			GateProgram:      prog,
		}
		c := Candidate{
			ItemID:   "fixer-main-abc",
			LaneID:   "lane-fixer",
			RunID:    "run-fixer-1",
			Worktree: f.root,
		}
		res, out := steps.fixerCheck(ctx, c, "named-check")
		if res != "pass" {
			t.Fatalf("fixerCheck = (%q, %q), want pass", res, out)
		}
		captured, err := os.ReadFile(envOut)
		if err != nil {
			t.Fatal(err)
		}
		envMap := map[string]string{}
		for _, line := range strings.Split(string(captured), "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				envMap[k] = v
			}
		}
		if envMap["TILLR_GATE_FAIL_FAST"] != "1" {
			t.Fatalf("TILLR_GATE_FAIL_FAST = %q, want 1", envMap["TILLR_GATE_FAIL_FAST"])
		}
		prioPath := envMap["TILLR_GATE_PRIORITY_UNITS"]
		if !filepath.IsAbs(prioPath) {
			t.Fatalf("TILLR_GATE_PRIORITY_UNITS = %q, want absolute path", prioPath)
		}
		wantScratch := run.ScratchDir(filepath.Join(laneRoot, c.LaneID), c.RunID)
		if !strings.HasPrefix(prioPath, wantScratch+string(filepath.Separator)) {
			t.Fatalf("TILLR_GATE_PRIORITY_UNITS = %q, want under run scratch %q", prioPath, wantScratch)
		}
		rawUnits, err := os.ReadFile(prioPath)
		if err != nil {
			t.Fatal(err)
		}
		var gotUnits []string
		if err := json.Unmarshal(rawUnits, &gotUnits); err != nil {
			t.Fatalf("unmarshal priority units: %v", err)
		}
		if !slices.Equal(gotUnits, []string{"tools/example/pkg:TestBroken", "opaque-unit-42"}) {
			t.Fatalf("priority units = %v, want [tools/example/pkg:TestBroken opaque-unit-42]", gotUnits)
		}

		// Outside fixerCheck, neither variable is exported even if present in BaseEnv.
		steps.BaseEnv = []string{
			"PATH=" + os.Getenv("PATH"),
			"TILLR_GATE_FAIL_FAST=1",
			"TILLR_GATE_PRIORITY_UNITS=" + prioPath,
		}
		nonFixerEnv := steps.checkProcessEnv(append(steps.baseEnv(), steps.ChildEnv...))
		for _, entry := range nonFixerEnv {
			if strings.HasPrefix(entry, "TILLR_GATE_FAIL_FAST=") || strings.HasPrefix(entry, "TILLR_GATE_PRIORITY_UNITS=") {
				t.Fatalf("non-fixer checkProcessEnv unexpectedly leaked %q", entry)
			}
		}
	})

	t.Run("falls back to drain.fixer-logs and omits priority units when empty", func(t *testing.T) {
		f, l := passFixture(t)
		fixerID := "fixer-main-logs-1"
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			return appendEffectOn(tx, FixerLogsKind, "item", fixerID, map[string]any{
				"fixer_item":    fixerID,
				"failing_units": []string{"opaque/from-logs:TestCase"},
			}, l.cfg.Now())
		}); err != nil {
			t.Fatal(err)
		}
		_ = s.Close()

		envOut := filepath.Join(t.TempDir(), "captured.env")
		prog := executable(t, fmt.Sprintf("env > %q\nexit 0\n", envOut))
		steps := &ProcessSteps{
			Root:             f.root,
			Store:            l.cfg.Store,
			LaneRoot:         t.TempDir(),
			FixerGateProgram: prog,
		}
		res, out := steps.fixerCheck(ctx, Candidate{
			ItemID:   fixerID,
			LaneID:   "lane-1",
			RunID:    "run-logs-1",
			Worktree: f.root,
		}, "named-check")
		if res != "pass" {
			t.Fatalf("fixerCheck = (%q, %q), want pass", res, out)
		}
		captured, err := os.ReadFile(envOut)
		if err != nil {
			t.Fatal(err)
		}
		var prioPath string
		var sawFailFast bool
		for _, line := range strings.Split(string(captured), "\n") {
			if line == "TILLR_GATE_FAIL_FAST=1" {
				sawFailFast = true
			}
			if v, ok := strings.CutPrefix(line, "TILLR_GATE_PRIORITY_UNITS="); ok {
				prioPath = v
			}
		}
		if !sawFailFast || prioPath == "" {
			t.Fatalf("expected TILLR_GATE_FAIL_FAST=1 and TILLR_GATE_PRIORITY_UNITS, got:\n%s", string(captured))
		}
		rawUnits, err := os.ReadFile(prioPath)
		if err != nil {
			t.Fatal(err)
		}
		var gotUnits []string
		if err := json.Unmarshal(rawUnits, &gotUnits); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(gotUnits, []string{"opaque/from-logs:TestCase"}) {
			t.Fatalf("priority units = %v, want [opaque/from-logs:TestCase]", gotUnits)
		}

		// When failing_units is empty, TILLR_GATE_PRIORITY_UNITS is omitted.
		envEmptyOut := filepath.Join(t.TempDir(), "captured-empty.env")
		progEmpty := executable(t, fmt.Sprintf("env > %q\nexit 0\n", envEmptyOut))
		steps.FixerGateProgram = progEmpty
		res, out = steps.fixerCheck(ctx, Candidate{
			ItemID:   "fixer-main-no-units",
			LaneID:   "lane-1",
			RunID:    "run-empty-1",
			Worktree: f.root,
		}, "named-check")
		if res != "pass" {
			t.Fatalf("fixerCheck empty = (%q, %q), want pass", res, out)
		}
		capturedEmpty, err := os.ReadFile(envEmptyOut)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(capturedEmpty), "TILLR_GATE_FAIL_FAST=1") {
			t.Fatalf("expected TILLR_GATE_FAIL_FAST=1 when units empty, got:\n%s", string(capturedEmpty))
		}
		if strings.Contains(string(capturedEmpty), "TILLR_GATE_PRIORITY_UNITS=") {
			t.Fatalf("expected TILLR_GATE_PRIORITY_UNITS to be omitted when empty, got:\n%s", string(capturedEmpty))
		}
	})
}
