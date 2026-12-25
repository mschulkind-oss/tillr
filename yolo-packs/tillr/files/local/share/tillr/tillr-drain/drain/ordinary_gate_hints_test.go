package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

// hintedGateEnv starts candidate's detached gate and answers the hint variables in its spec.
func hintedGateEnv(t *testing.T, steps *ProcessSteps, candidate Candidate) map[string]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	handle, err := steps.startOrAttachDetachedGate(ctx, candidate)
	if err != nil {
		t.Fatal(err)
	}
	defer steps.stopDetachedGate(handle)
	raw, err := os.ReadFile(filepath.Join(handle.dir, gateSpecFile))
	if err != nil {
		t.Fatal(err)
	}
	var spec detachedGateSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	hints := map[string]string{}
	for _, entry := range spec.Env {
		name, value, _ := strings.Cut(entry, "=")
		if name == "TILLR_GATE_FAIL_FAST" || strings.HasPrefix(name, "TILLR_GATE_PRIORITY_UNITS") || name == "TILLR_GATE_HINT_CHECKS" {
			hints[name] = value
		}
	}
	return hints
}

func TestOrdinaryGateExportsKnownRedHints(t *testing.T) {
	f, l := passFixture(t, "item-a")
	checks := filepath.Join(f.root, "tools/gate/checks")
	if err := os.MkdirAll(checks, 0o755); err != nil {
		t.Fatal(err)
	}
	for id, scope := range map[string]string{"suite-a": "tree", "suite-b": "change"} {
		writeForkFile(t, filepath.Join(checks, id+".json"), `{"id":"`+id+`","scope":"`+scope+`","tier":"heavy","reads":["pkg/"]}`)
	}
	runGit(t, f.root, "add", "tools")
	runGit(t, f.root, "commit", "-qm", "declare checks")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	lane := l.lanePath("lane-1")
	commit := func(path string) string {
		t.Helper()
		runGit(t, lane, "reset", "-q", "--hard", base)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(lane, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(lane, path), "changed\n")
		runGit(t, lane, "add", path)
		runGit(t, lane, "commit", "-qm", "change "+path)
		return runGit(t, lane, "rev-parse", "HEAD")
	}
	watermark := func(status string) {
		t.Helper()
		dir := filepath.Join(f.root, ".git", "tillr-gate")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeJSONAtomic(filepath.Join(dir, heavy.CheckWatermarksFile), heavy.CheckWatermarks{
			Version: heavy.CheckWatermarksVersion,
			Checks: map[string]heavy.CheckWatermark{"suite-a": {
				CheckID: "suite-a", Status: status, Reads: []string{"pkg/"}, FailingUnits: []string{"pkg/x:TestBroken"},
			}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	steps := &ProcessSteps{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, GateProgram: executable(t, "exit 0"), Now: l.cfg.Now,
		// A hint inherited from the loop's own environment must never reach an ordinary gate.
		BaseEnv: []string{
			"PATH=" + os.Getenv("PATH"), "TILLR_GATE_FAIL_FAST=1", "TILLR_GATE_PRIORITY_UNITS=/stale",
			"TILLR_GATE_HINT_CHECKS=stale", "TILLR_GATE_PRIORITY_UNITS_BY_CHECK=/stale",
		},
	}
	candidate := func(run, path string) Candidate {
		return Candidate{ItemID: "item-a", RunID: run, LaneID: "lane-1", Worktree: lane, BaseSHA: base, HeadSHA: commit(path)}
	}

	watermark("red")
	hints := hintedGateEnv(t, steps, candidate("run-red", "pkg/x.go"))
	if hints["TILLR_GATE_FAIL_FAST"] != "1" || hints["TILLR_GATE_HINT_CHECKS"] != "suite-a,suite-b" {
		t.Fatalf("red overlapping trunk hints = %v", hints)
	}
	if shared, ok := hints["TILLR_GATE_PRIORITY_UNITS"]; ok {
		t.Fatalf("shared priority units exported: %q", shared)
	}
	var byCheck map[string]string
	raw, err := os.ReadFile(hints["TILLR_GATE_PRIORITY_UNITS_BY_CHECK"])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &byCheck); err != nil {
		t.Fatal(err)
	}
	if len(byCheck) != 1 || !filepath.IsAbs(byCheck["suite-a"]) {
		t.Fatalf("units by check = %v, want only suite-a at an absolute path", byCheck)
	}
	var units []string
	if raw, err = os.ReadFile(byCheck["suite-a"]); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &units); err != nil || !slices.Equal(units, []string{"pkg/x:TestBroken"}) {
		t.Fatalf("suite-a units = %v, %v", units, err)
	}

	fork := candidate("run-fork", "pkg/x.go")
	fork.BaseRef = "refs/heads/patch/example"
	repair := candidate("run-repair", "pkg/x.go")
	repair.ItemID = "heavy-repair-suite-a"
	unhinted := candidate("run-unhinted", "pkg/x.go")
	unhinted.SkipGateHints = true
	for name, c := range map[string]Candidate{
		"disjoint change": candidate("run-disjoint", "docs/a.md"),
		"fork delivery":   fork,
		"trunk repair":    repair,
		"full re-gate":    unhinted,
	} {
		if hints := hintedGateEnv(t, steps, c); len(hints) != 0 {
			t.Errorf("%s: hints = %v, want none", name, hints)
		}
	}
	for _, status := range []string{"green", "unknown"} {
		watermark(status)
		if hints := hintedGateEnv(t, steps, candidate("run-"+status, "pkg/x.go")); len(hints) != 0 {
			t.Errorf("%s watermark: hints = %v, want none", status, hints)
		}
	}
}

func TestOrdinaryGateUsesOpenFixerSelectors(t *testing.T) {
	const selector = "go-test:tools/tillr:github.com/mschulkind-oss/tillr/internal/cli:TestBroken"
	const unit = "github.com/mschulkind-oss/tillr/internal/cli:TestBroken"
	f, l := passFixture(t, "item-a")
	before := runGit(t, f.root, "rev-parse", TrunkRef)
	checks := filepath.Join(f.root, "tools/gate/checks")
	if err := os.MkdirAll(checks, 0o755); err != nil {
		t.Fatal(err)
	}
	for id, scope := range map[string]string{"go-test-tillr": "tree", "go-affected": "change"} {
		writeForkFile(t, filepath.Join(checks, id+".json"), `{"id":"`+id+`","scope":"`+scope+`","tier":"heavy","reads":["tools/"]}`)
	}
	runGit(t, f.root, "add", "tools")
	runGit(t, f.root, "commit", "-qm", "declare checks")
	red := runGit(t, f.root, "rev-parse", TrunkRef)
	fixerID := TrunkFixerPrefix + red[:12]
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,state,title,updated_at) VALUES(?,?,'fix trunk',1)`, fixerID, StateInQueue); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state) VALUES(?,'trunk-green',?,'not-done')`,
			fixerID, "trunk is green (red: "+selector+")"); err != nil {
			return err
		}
		return appendEffectOn(tx, FixerLogsKind, "item", fixerID, map[string]any{"fixer_item": fixerID, "red_sha": red}, l.cfg.Now())
	})

	lane := l.lanePath("lane-1")
	runGit(t, lane, "reset", "-q", "--hard", red)
	if err := os.MkdirAll(filepath.Join(lane, "tools/tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "tools/tillr/a.go"), "package tillr\n")
	runGit(t, lane, "add", "tools/tillr/a.go")
	runGit(t, lane, "commit", "-qm", "change tillr")
	head := runGit(t, lane, "rev-parse", "HEAD")
	steps := &ProcessSteps{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, GateProgram: executable(t, "exit 0"), Now: l.cfg.Now}
	disabled := filepath.Join(lane, "tillr-disabled-tests.json")

	for i, tc := range []struct {
		name     string
		green    map[string]string // check ID -> green commit
		globally bool
		disable  bool
		hinted   bool
	}{
		{name: "open fixer", hinted: true},
		{name: "older green on the same check", green: map[string]string{selector: before}, hinted: true},
		{name: "green on another check", green: map[string]string{"go-test-tillr": red}, hinted: true},
		{name: "same check proved green at the red commit", green: map[string]string{selector: red}},
		{name: "same check green descends from red commit", green: map[string]string{selector: head}},
		{name: "only selector is disabled", disable: true},
		{name: "global green at the red commit", globally: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(f.root, ".git", "tillr-gate")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			wm := heavy.CheckWatermarks{Version: heavy.CheckWatermarksVersion, Checks: map[string]heavy.CheckWatermark{}}
			for id, commit := range tc.green {
				wm.Checks[id] = heavy.CheckWatermark{CheckID: id, Status: "green", GreenCommit: commit}
			}
			if err := writeJSONAtomic(filepath.Join(dir, heavy.CheckWatermarksFile), wm); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(disabled); err != nil {
				t.Fatal(err)
			}
			if tc.disable {
				writeForkFile(t, disabled, `{"version":1,"disabled":[{"selector":"`+selector+`","source":"hand"}]}`)
			}
			if tc.globally {
				runGit(t, f.root, "update-ref", GreenRef, red)
			}
			hints := hintedGateEnv(t, steps, Candidate{
				ItemID: "item-a", RunID: "run-" + string(rune('a'+i)), LaneID: "lane-1", Worktree: lane, BaseSHA: red, HeadSHA: head,
			})
			if !tc.hinted {
				if len(hints) != 0 {
					t.Fatalf("hints = %v, want none", hints)
				}
				return
			}
			if hints["TILLR_GATE_HINT_CHECKS"] != "go-affected,go-test-tillr" {
				t.Fatalf("hints = %v, want both Go checks", hints)
			}
			raw, err := os.ReadFile(hints["TILLR_GATE_PRIORITY_UNITS_BY_CHECK"])
			if err != nil {
				t.Fatal(err)
			}
			var byCheck map[string]string
			if err := json.Unmarshal(raw, &byCheck); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"go-affected", "go-test-tillr"} {
				units, err := os.ReadFile(byCheck[id])
				if err != nil || !strings.Contains(string(units), unit) {
					t.Fatalf("%s units = %q, %v", id, units, err)
				}
			}
		})
	}
}

// ordinaryHintFixture declares a scoped suite and changes one file in that scope.
func ordinaryHintFixture(t *testing.T) (refusalLoopFixture, *Loop, *ProcessSteps, Candidate) {
	t.Helper()
	f, l := passFixture(t, "item-a")
	checks := filepath.Join(f.root, "tools/gate/checks")
	if err := os.MkdirAll(checks, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(checks, "suite-a.json"), `{"id":"suite-a","scope":"tree","tier":"heavy","reads":["pkg/"]}`)
	runGit(t, f.root, "add", "tools")
	runGit(t, f.root, "commit", "-qm", "declare suite")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	lane := l.lanePath("lane-1")
	runGit(t, lane, "reset", "-q", "--hard", base)
	if err := os.MkdirAll(filepath.Join(lane, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "pkg/a.go"), "package a\n")
	runGit(t, lane, "add", "pkg")
	runGit(t, lane, "commit", "-qm", "change package")
	c := Candidate{ItemID: "item-a", RunID: "run-hints", LaneID: "lane-1", Worktree: lane, BaseSHA: base, HeadSHA: runGit(t, lane, "rev-parse", "HEAD")}
	s := &ProcessSteps{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, GateProgram: executable(t, "exit 0"), Now: l.cfg.Now}
	return f, l, s, c
}

func ordinaryHintWatermark(t *testing.T, root, status, green string) string {
	t.Helper()
	file := filepath.Join(root, ".git", "tillr-gate", heavy.CheckWatermarksFile)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(file, heavy.CheckWatermarks{Version: heavy.CheckWatermarksVersion, Checks: map[string]heavy.CheckWatermark{"suite-a": {CheckID: "suite-a", Status: status, GreenCommit: green, Reads: []string{"pkg/"}, FailingUnits: []string{"pkg/a:TestBroken"}}}}); err != nil {
		t.Fatal(err)
	}
	return file
}

func ordinaryHintFixer(t *testing.T, f refusalLoopFixture, l *Loop, id, red string) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,state,title,updated_at,allowed_paths) VALUES(?,?,'fix trunk',1,'["pkg/"]')`, id, StateInQueue); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state) VALUES(?,'trunk-green','trunk is green (red: suite-a)','not-done')`, id); err != nil {
			return err
		}
		return appendEffectOn(tx, FixerLogsKind, "item", id, map[string]any{"fixer_item": id, "red_sha": red}, l.cfg.Now())
	})
}

func TestOrdinaryGateHintsUseLoggedRedCommit(t *testing.T) {
	f, l, s, c := ordinaryHintFixture(t)
	old := runGit(t, f.root, "rev-parse", c.BaseSHA+"^")
	ordinaryHintFixer(t, f, l, TrunkFixerPrefix+old[:12], c.BaseSHA)
	ordinaryHintWatermark(t, f.root, "green", old)
	if hints := hintedGateEnv(t, s, c); hints["TILLR_GATE_HINT_CHECKS"] != "suite-a" {
		t.Fatalf("logged later red commit lost: %v", hints)
	}
}

func TestOrdinaryGateHintsIgnoreUnreadableSources(t *testing.T) {
	f, l, s, c := ordinaryHintFixture(t)
	file := ordinaryHintWatermark(t, f.root, "red", "")
	writeForkFile(t, file, "{corrupt")
	s.Store = filepath.Join(t.TempDir(), "absent", "state.db")
	if hints := hintedGateEnv(t, s, c); len(hints) != 0 {
		t.Fatalf("unreadable sources: %v", hints)
	}
	s.Store = f.storePath
	ordinaryHintFixer(t, f, l, TrunkFixerPrefix+c.BaseSHA[:12], c.BaseSHA)
	c.RunID = "run-readable-fixer"
	if hints := hintedGateEnv(t, s, c); hints["TILLR_GATE_HINT_CHECKS"] != "suite-a" {
		t.Fatalf("corrupt watermark hid readable fixer: %v", hints)
	}
}

func TestOrdinaryGateAttachKeepsHintFiles(t *testing.T) {
	f, _, s, c := ordinaryHintFixture(t)
	file := ordinaryHintWatermark(t, f.root, "red", "")
	s.GateProgram = executable(t, "sleep 60")
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	h, err := s.startOrAttachDetachedGate(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.stopDetachedGate(h)
	unit := filepath.Join(h.dir, "candidate-priority-units-suite-a.json")
	before, err := os.Stat(unit)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := os.ReadFile(filepath.Join(h.dir, gateSpecFile))
	if err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, file, "{corrupt")
	again, err := s.startOrAttachDetachedGate(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(unit)
	if err != nil {
		t.Fatal(err)
	}
	specAfter, err := os.ReadFile(filepath.Join(h.dir, gateSpecFile))
	if err != nil {
		t.Fatal(err)
	}
	if again.face.PID != h.face.PID || !before.ModTime().Equal(after.ModTime()) || string(spec) != string(specAfter) {
		t.Fatal("attach rewrote hints or restarted gate")
	}
}

func TestOrdinaryGateFullRegateDoesNotReuseHintedDone(t *testing.T) {
	f, _, s, c := ordinaryHintFixture(t)
	ordinaryHintWatermark(t, f.root, "red", "")
	s.GateProgram = executable(t, `if [ "${TILLR_GATE_FAIL_FAST:-}" = 1 ]; then exit 1; fi; exit 0`)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	first, err := s.startOrAttachDetachedGate(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	done, err := s.awaitDetachedGate(ctx, nil, first)
	if err != nil {
		t.Fatal(err)
	}
	if done.ExitCode != 1 {
		t.Fatalf("hinted exit = %d", done.ExitCode)
	}
	// gate.done.json can be visible while the supervisor is still alive.
	// Keep the old face live deterministically through the full re-gate.
	pid, startTicks, err := heavySupervisorIdentity()
	if err != nil {
		t.Fatal(err)
	}
	face, ok := readDetachedGateFace(first.dir)
	if !ok {
		t.Fatal("missing hinted gate face")
	}
	face.PID, face.StartTicks = pid, startTicks
	if err := writeJSONAtomic(filepath.Join(first.dir, GateFaceFile), face); err != nil {
		t.Fatal(err)
	}
	c.SkipGateHints = true
	full, err := s.startOrAttachDetachedGate(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if full.face.PID == pid {
		t.Fatal("full gate attached to completed hinted supervisor")
	}
	defer s.stopDetachedGate(full)
	done, err = s.awaitDetachedGate(ctx, nil, full)
	if err != nil {
		t.Fatal(err)
	}
	if done.ExitCode != 0 || full.preDone != nil {
		t.Fatalf("full gate reused hinted result: %+v", done)
	}
	if _, err := os.Stat(filepath.Join(full.dir, gateHintsFile)); !os.IsNotExist(err) {
		t.Fatalf("full gate retained hint marker: %v", err)
	}
}

func TestOrdinaryGateHintsWriteFailureRunsInFull(t *testing.T) {
	f, _, s, c := ordinaryHintFixture(t)
	ordinaryHintWatermark(t, f.root, "red", "")
	blocked := filepath.Join(t.TempDir(), "not-a-directory")
	writeForkFile(t, blocked, "blocked")
	if hints := s.ordinaryGateHintEnv(context.Background(), f.root, blocked, c); len(hints) != 0 {
		t.Fatalf("write failure exported hints: %v", hints)
	}
}

func TestOrdinaryGateRepairWorkGetsNoHints(t *testing.T) {
	f, _, s, c := ordinaryHintFixture(t)
	ordinaryHintWatermark(t, f.root, "red", "")
	s.BaseEnv = []string{"PATH=" + os.Getenv("PATH"), "TILLR_GATE_FAIL_FAST=1", "TILLR_GATE_PRIORITY_UNITS=/stale", "TILLR_GATE_HINT_CHECKS=stale", "TILLR_GATE_PRIORITY_UNITS_BY_CHECK=/stale"}
	for _, id := range []string{TrunkFixerPrefix + "abcdef", "heavy-repair-suite-a", "revert-main-abcdef", "disable-main-abcdef", "item-a"} {
		t.Run(id, func(t *testing.T) {
			if id == "item-a" {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE items SET trunk_repair=1 WHERE item_id='item-a'`)
					return err
				})
			}
			c.ItemID = id
			c.RunID = "run-no-hints-" + id
			if hints := hintedGateEnv(t, s, c); len(hints) != 0 {
				t.Fatalf("repair work inherited hints: %v", hints)
			}
		})
	}
}

func TestOrdinaryGateGlobalGreenCoversAncestorRed(t *testing.T) {
	f, l, s, c := ordinaryHintFixture(t)
	old := runGit(t, f.root, "rev-parse", c.BaseSHA+"^")
	ordinaryHintFixer(t, f, l, TrunkFixerPrefix+old[:12], old)
	runGit(t, f.root, "update-ref", GreenRef, c.BaseSHA)
	if hints := hintedGateEnv(t, s, c); len(hints) != 0 {
		t.Fatalf("globally repaired fixer still hinted: %v", hints)
	}
}

// A non-empty directory where the hints marker belongs must not refuse a fresh launch.
func TestOrdinaryGateMarkerObstructedByDirectory(t *testing.T) {
	f, _, s, c := ordinaryHintFixture(t)
	ordinaryHintWatermark(t, f.root, "red", "")
	s.GateProgram = executable(t, "sleep 60")
	obstacle := filepath.Join(RunDir(f.root, c.RunID), gateHintsFile)
	if err := os.MkdirAll(filepath.Join(obstacle, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	h, err := s.startOrAttachDetachedGate(ctx, c)
	if err != nil {
		t.Fatalf("obstructed marker refused the gate: %v", err)
	}
	defer s.stopDetachedGate(h)
}
