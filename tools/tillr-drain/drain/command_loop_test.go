package drain

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

type commandSteps struct {
	workflowSteps
	repairThird  bool
	escapeCommit bool
}

func (s *commandSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.runs = append(s.runs, req)
	target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
	if s.firstHead == "" {
		s.firstHead = runGit(s.t, target, "rev-parse", "HEAD")
	}
	if req.Backend == "command" && !s.escapeCommit {
		return s.runCommand(ctx, req)
	}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return run.Record{}, "", err
	}
	defer st.Close()
	if req.Backend == "command" {
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/generated.txt"), "generated\n")
		runGit(s.t, target, "add", ".")
		runGit(s.t, target, "commit", "-qm", "regenerate")
		rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: "command", State: run.StateExited, ExitCode: countPtr(0), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", EndCause: run.EndNormalExit}
		err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		return rec, "", err
	}
	contents := "built\n"
	if strings.HasSuffix(req.RunID, "-n4") || (s.repairThird && strings.HasSuffix(req.RunID, "-n3")) {
		contents = "recovered\n"
	}
	writeForkFile(s.t, filepath.Join(target, "tools/item-a/result.txt"), contents)
	runGit(s.t, target, "add", ".")
	runGit(s.t, target, "commit", "-qm", "build")
	report := "RESULT: done\n"
	path := filepath.Join(s.f.laneRoot, req.LaneID, "report.md")
	if err := os.WriteFile(path, []byte(report), 0644); err != nil {
		return run.Record{}, "", err
	}
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}}}
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, err
}

// Like tillr-run exec in production, run.Exec needs a separate process: its Linux
// subreaper must not reap the stage Git processes of concurrent drain tests.
func (s *commandSteps) runCommand(ctx context.Context, req run.Request) (run.Record, string, error) {
	request, err := json.Marshal(req)
	if err != nil {
		return run.Record{}, "", err
	}
	self, err := os.Executable()
	if err != nil {
		return run.Record{}, "", err
	}
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestCommandWorkflowExecHelper$")
	cmd.Env = append(os.Environ(), "TILLR_TEST_COMMAND_STORE="+s.f.storePath, "TILLR_TEST_COMMAND_LANES="+s.f.laneRoot, "TILLR_TEST_COMMAND_BACKENDS="+filepath.Join(s.f.root, "absent-backends"))
	cmd.Stdin = bytes.NewReader(request)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return run.Record{}, "", fmt.Errorf("command workflow executor: %w\n%s%s", err, out, stderr.String())
	}
	var rec run.Record
	if err := json.Unmarshal(out, &rec); err != nil {
		return run.Record{}, "", fmt.Errorf("decode command workflow record: %w\n%s%s", err, out, stderr.String())
	}
	return rec, logTail(rec.ArtifactRefs), nil
}

func TestCommandWorkflowExecHelper(t *testing.T) {
	path := os.Getenv("TILLR_TEST_COMMAND_STORE")
	if path == "" {
		return
	}
	var req run.Request
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.Context(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	env, execErr := run.Exec(t.Context(), st, req, run.ExecOptions{LaneRoot: os.Getenv("TILLR_TEST_COMMAND_LANES"), BackendsDir: os.Getenv("TILLR_TEST_COMMAND_BACKENDS"), Now: time.Now()})
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if len(env.Payload) == 0 {
		t.Fatalf("command executor returned no record: %v", execErr)
	}
	if _, err := os.Stdout.Write(env.Payload); err != nil {
		t.Fatal(err)
	}
	os.Exit(0) // Keep the test runner's PASS line out of the record.
}

func commandLoopFixture(t *testing.T, mode, access string, commandFirst bool) (refusalLoopFixture, *Loop, *commandSteps) {
	f, l, _ := workflowLoopFixtureSetup(t, 1, "", func(f refusalLoopFixture) {
		script := `#!/bin/sh
mode="$1"
if [ "$mode" = "write" ] || [ "$mode" = "dirty" ] || [ "$mode" = "escape-commit" ]; then
  printf 'generated\n' > tools/item-a/generated.txt
  if [ "$mode" != "dirty" ]; then
    git add .
    git commit -qm regenerate
  fi
fi
if [ "$mode" = "wall" ]; then exec sleep infinity; fi
if [ "$mode" = "report-pass" ]; then echo 'RESULT: failed'; fi
if [ "$mode" = "report-blocked-pass" ]; then echo 'RESULT: blocked'; fi
if [ "$mode" = "report-fail" ]; then echo 'RESULT: done'; fi
if [ "$mode" = "fail" ] || [ "$mode" = "report-fail" ]; then exit 1; fi
if [ "$mode" = "fault" ]; then exit 2; fi
exit 0
`
		scriptPath := filepath.Join(f.root, "tools/item-a/check.sh")
		if err := os.MkdirAll(filepath.Dir(scriptPath), 0755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, scriptPath, script)
		if err := os.Chmod(scriptPath, 0o755); err != nil {
			t.Fatal(err)
		}
		argv := []string{scriptPath, mode}
		if mode == "missing" {
			argv = []string{filepath.Join(f.root, "does-not-exist")}
		}
		raw, _ := json.Marshal(map[string]any{"check": CommandEntry{Argv: argv, Flags: map[string]string{}}})
		writeForkFile(t, filepath.Join(f.root, "config/tillr/commands.json"), string(raw))
		stage := map[string]any{"id": "check", "kind": "command", "command_ref": "check", "access": access}
		if mode == "wall" {
			stage["timeout_ms"] = 50
		} else {
			stage["timeout_ms"] = 30000
		}
		stages := []any{map[string]any{"id": "work", "kind": "agent", "seat": "build", "access": "write"}, stage}
		edges := []any{map[string]any{"from_node": "work", "to_node": "check"}}
		if !commandFirst && mode != "pass" && mode != "report-pass" && mode != "report-blocked-pass" && mode != "write" {
			stages = append(stages, map[string]any{"id": "after", "kind": "agent", "seat": "build", "access": "write"})
			edges = append(edges, map[string]any{"from_node": "check", "to_node": "after"})
		}
		if commandFirst {
			stages = []any{stage, stages[0]}
			edges = []any{map[string]any{"from_node": "check", "to_node": "work"}}
		}
		raw, _ = json.Marshal(map[string]any{"name": "scout-then-build", "version": 1, "stages": stages, "edges": edges})
		writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), string(raw))
	}, `UPDATE items SET workflow='scout-then-build@v1', body_ref='' WHERE item_id='item-a'; UPDATE items SET state='closed' WHERE item_id='item-b'`)
	steps := &commandSteps{workflowSteps: workflowSteps{t: t, f: f}, escapeCommit: mode == "escape-commit"}
	l.cfg.Steps = steps
	return f, l, steps
}

func TestCommandWorkflowOutcomesAndPreservation(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy multi-lane/integration stress test; run without -short")
	}
	t.Parallel()
	// An exit-2 "fault" mode is not repeated here: the unopted exit-77 case below asserts the
	// same command-fault hold, and "missing" and "wall" cover the two other fault causes.
	for _, mode := range []string{"pass", "report-pass", "report-blocked-pass", "fail", "report-fail", "missing", "wall", "write", "dirty", "escape-commit"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			access := "read_only"
			if mode == "write" || mode == "dirty" {
				access = "write"
			}
			f, l, steps := commandLoopFixture(t, mode, access, false)
			report := &lockedBuffer{}
			l.cfg.Report = report
			base := runGit(t, f.root, "rev-parse", "HEAD")
			count := runGit(t, f.root, "rev-list", "--count", "HEAD")
			result := &LoopResult{}
			good := mode == "pass" || mode == "report-pass" || mode == "report-blocked-pass" || mode == "write"
			want := "node-failed: check"
			if mode == "missing" || mode == "wall" {
				want = ReasonCommandFault
			}
			if mode == "dirty" || mode == "escape-commit" {
				want = ScopeEscape
			}
			pass := func() {
				if _, err := l.pass(context.Background(), result); err != nil {
					t.Fatal(err)
				}
				drainOwned(t, l, result)
			}
			// A pass can defer a transition when the store is busy. Wait for the
			// actual outcome, then take another pass to check quiescence.
			deadline := time.Now().Add(hangGuard)
			for {
				pass()
				settled := good && result.Landed > 0
				if !settled {
					for _, p := range mustPlan(t, l) {
						if p.decision.ItemID != "item-a" || p.decision.Action != ActionHold {
							continue
						}
						if p.decision.Reason == ReasonStageFailed {
							t.Fatalf("unexpected staging hold:\n%s", report.String())
						}
						settled = !good && len(steps.runs) >= 2 && p.decision.Reason == want
					}
				}
				if settled {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("command workflow did not settle: runs %+v result %+v\n%s", steps.runs, result, report.String())
				}
			}
			pass()
			if len(steps.runs) != 2 || steps.runs[1].Backend != "command" {
				t.Fatalf("runs %+v", steps.runs)
			}
			if good {
				if steps.gates != 1 || result.Landed != 1 {
					t.Fatalf("gate %d result %+v", steps.gates, result)
				}
				if runGit(t, f.root, "rev-list", "--count", base+"..HEAD") != "1" {
					t.Fatal("not one landed commit")
				}
				if mode == "write" {
					for _, name := range []string{"result.txt", "generated.txt"} {
						if _, err := os.Stat(filepath.Join(f.root, "tools/item-a", name)); err != nil {
							t.Fatal(err)
						}
					}
				}
			} else {
				if steps.gates != 0 || runGit(t, f.root, "rev-parse", "HEAD") != base || runGit(t, f.root, "rev-list", "--count", "HEAD") != count {
					t.Fatal("failed command gated or moved trunk")
				}
				found := false
				for _, p := range mustPlan(t, l) {
					if p.decision.ItemID == "item-a" {
						found = true
						if p.decision.Action != ActionHold || p.decision.Reason != want {
							t.Fatalf("want %s: %+v", want, p.decision)
						}
					}
				}
				if !found {
					t.Fatal("failed item missing from planner")
				}
				if blob := runGit(t, f.root, "show", "refs/tillr/runs/"+steps.runs[1].RunID+":tools/item-a/result.txt"); blob != "built" {
					t.Fatalf("builder not pinned: %s", blob)
				}
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				var backend, route string
				var usage int
				if err := tx.QueryRow(`SELECT backend,COALESCE(route,''), usage_tokens IS NOT NULL OR usage_cost_usd IS NOT NULL FROM runs WHERE run_id=?`, steps.runs[1].RunID).Scan(&backend, &route, &usage); err != nil {
					return err
				}
				if backend != "command" || route != "" || usage != 0 {
					t.Errorf("command metadata %s %s %d", backend, route, usage)
				}
				var n int
				if err := tx.QueryRow(`SELECT COUNT(*) FROM backend_windows`).Scan(&n); err != nil {
					return err
				}
				if n != 0 {
					t.Errorf("quota windows %d", n)
				}
				return nil
			})
		})
	}
}

func TestCommandFirstIgnoresBackendQuota(t *testing.T) {
	f, l, steps := commandLoopFixture(t, "pass", "read_only", true)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO backend_windows(backend,kind,fraction,status,reset_at,run_id) VALUES('fixture','weekly',1,'refused',?,'window')`, l.cfg.Now().Add(time.Hour).UnixMilli())
		return err
	})
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == "item-a" && (p.decision.RunRequest == nil || p.decision.RunRequest.Backend != "command" || p.decision.Action != ActionDispatch) {
			t.Fatalf("command quota-routed %+v", p.decision)
		}
	}
	result := &LoopResult{}
	for i := 0; i < 3; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if len(steps.runs) != 1 || !strings.HasSuffix(steps.runs[0].RunID, "-n1") {
		t.Fatalf("runs %+v", steps.runs)
	}
}

func TestCommandFailureEdgeRunsOnlyFailureSuccessor(t *testing.T) {
	f, l, steps := commandLoopFixture(t, "fail", "read_only", false)
	raw := `{"name":"scout-then-build","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"},{"id":"check","kind":"command","command_ref":"check","access":"read_only"},{"id":"success","kind":"agent","seat":"build","access":"write"},{"id":"recover","kind":"agent","seat":"build","access":"write"}],"edges":[{"from_node":"work","to_node":"check"},{"from_node":"check","to_node":"success","when_outcome":"pass"},{"from_node":"check","to_node":"recover","when_outcome":"fail"}],"exit":{"requires_nodes":["recover"],"requires_candidate":"commit_required"}}`
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), raw)
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "failure edge fixture")
	result := &LoopResult{}
	for i := 0; i < 8; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if len(steps.runs) != 3 || !strings.HasSuffix(steps.runs[2].RunID, "-n4") || steps.gates != 1 || result.Landed != 1 {
		t.Fatalf("runs %+v gates %d result %+v", steps.runs, steps.gates, result)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM node_runs WHERE node_id='success' AND outcome!='skipped'`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Errorf("pass branch ran after failure")
		}
		return nil
	})
}

func TestCommandSkippableExit77AndUnoptedFault(t *testing.T) {
	for _, skippable := range []bool{true, false} {
		name := "unopted-77"
		if skippable {
			name = "skippable-77"
		}
		t.Run(name, func(t *testing.T) {
			f, l, steps := workflowLoopFixture(t, "")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-b'`)
				return err
			})
			script := "import sys; sys.exit(77)\n"
			scriptPath := filepath.Join(f.root, "tools/item-a/skip77.py")
			if err := os.MkdirAll(filepath.Dir(scriptPath), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, scriptPath, script)
			cmdCfg, _ := json.Marshal(map[string]any{"probe": map[string]any{"argv": []string{"python3", scriptPath}, "flags": map[string]string{}}})
			writeForkFile(t, filepath.Join(f.root, "config/tillr/commands.json"), string(cmdCfg))
			raw, _ := json.Marshal(map[string]any{
				"name":    "scout-then-build",
				"version": 1,
				"stages": []map[string]any{
					{"id": "probe", "kind": "command", "command_ref": "probe", "access": "read_only", "skippable": skippable},
				},
				"edges": []any{},
				"exit":  map[string]any{"requires_nodes": []string{"probe"}, "requires_candidate": "commit_optional"},
			})
			writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), string(raw))
			runGit(t, f.root, "add", ".")
			runGit(t, f.root, "commit", "-qm", "skippable exit 77 fixture")
			cs := &commandSteps{workflowSteps: workflowSteps{f: f, t: t}}
			l.cfg.Steps = cs

			result := &LoopResult{}
			for i := 0; i < 4; i++ {
				if _, err := l.pass(context.Background(), result); err != nil {
					t.Fatal(err)
				}
				drainOwned(t, l, result)
			}
			_ = steps
			if skippable {
				var outcome string
				fixtureWrite(t, f, func(tx *store.Tx) error {
					return tx.QueryRow(`SELECT outcome FROM node_runs WHERE item_id='item-a' AND node_id='probe'`).Scan(&outcome)
				})
				if outcome != "skipped" {
					t.Fatalf("probe outcome = %q, want skipped", outcome)
				}
				for _, p := range mustPlan(t, l) {
					if p.decision.ItemID == "item-a" && p.decision.Position != "landed" {
						t.Fatalf("skippable exit 77 did not land: %+v", p.decision)
					}
				}
			} else {
				var outcome string
				fixtureWrite(t, f, func(tx *store.Tx) error {
					return tx.QueryRow(`SELECT outcome FROM node_runs WHERE item_id='item-a' AND node_id='probe'`).Scan(&outcome)
				})
				if outcome != "fault" {
					t.Fatalf("unopted 77 outcome = %q, want fault", outcome)
				}
				found := false
				for _, p := range mustPlan(t, l) {
					if p.decision.ItemID == "item-a" {
						found = true
						if p.decision.Action != ActionHold || p.decision.Reason != ReasonCommandFault {
							t.Fatalf("want %s hold, got %+v", ReasonCommandFault, p.decision)
						}
					}
				}
				if !found {
					t.Fatal("faulted item missing from planner")
				}
			}
		})
	}
}

func TestCommandPreconditionSkipAndRequiresNodesHoldOnFail(t *testing.T) {
	t.Run("precondition-skip-zero-agent-launch", func(t *testing.T) {
		f, l, _ := workflowLoopFixture(t, "")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-b'`)
			return err
		})
		scriptPath := filepath.Join(f.root, "tools/item-a/pre77.py")
		if err := os.MkdirAll(filepath.Dir(scriptPath), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, scriptPath, "import sys; sys.exit(77)\n")
		cmdCfg, _ := json.Marshal(map[string]any{"pre": map[string]any{"argv": []string{"python3", scriptPath}, "flags": map[string]string{}}})
		writeForkFile(t, filepath.Join(f.root, "config/tillr/commands.json"), string(cmdCfg))
		raw, _ := json.Marshal(map[string]any{
			"name":    "scout-then-build",
			"version": 1,
			"stages": []map[string]any{
				{"id": "work", "kind": "agent", "seat": "build", "access": "write", "precondition": map[string]any{"command_ref": "pre"}},
			},
			"edges": []any{},
			"exit":  map[string]any{"requires_nodes": []string{"work"}, "requires_candidate": "commit_optional"},
		})
		writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), string(raw))
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-qm", "precondition skip fixture")
		cs := &commandSteps{workflowSteps: workflowSteps{f: f, t: t}}
		l.cfg.Steps = cs

		result := &LoopResult{}
		for i := 0; i < 4; i++ {
			if _, err := l.pass(context.Background(), result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)
		}
		if len(cs.runs) != 1 || cs.runs[0].Backend != "command" {
			t.Fatalf("expected only precondition command run, got %+v", cs.runs)
		}
		var outcome string
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return tx.QueryRow(`SELECT outcome FROM node_runs WHERE item_id='item-a' AND node_id='work'`).Scan(&outcome)
		})
		if outcome != "skipped" {
			t.Fatalf("work outcome = %q, want skipped; plan=%+v", outcome, mustPlan(t, l))
		}
	})

	t.Run("requires-nodes-hold-on-fail", func(t *testing.T) {
		f, l, _ := workflowLoopFixture(t, "")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-b'`)
			return err
		})
		prePath := filepath.Join(f.root, "tools/item-a/pre0.py")
		cmdPath := filepath.Join(f.root, "tools/item-a/cmd1.py")
		if err := os.MkdirAll(filepath.Dir(prePath), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, prePath, "import sys; sys.exit(0)\n")
		writeForkFile(t, cmdPath, "import sys; sys.exit(1)\n")
		cmdCfg, _ := json.Marshal(map[string]any{
			"pre": map[string]any{"argv": []string{"python3", prePath}, "flags": map[string]string{}},
			"cmd": map[string]any{"argv": []string{"python3", cmdPath}, "flags": map[string]string{}},
		})
		writeForkFile(t, filepath.Join(f.root, "config/tillr/commands.json"), string(cmdCfg))
		raw, _ := json.Marshal(map[string]any{
			"name":    "scout-then-build",
			"version": 1,
			"stages": []map[string]any{
				{"id": "check", "kind": "command", "command_ref": "cmd", "access": "read_only", "skippable": true, "precondition": map[string]any{"command_ref": "pre"}},
			},
			"edges": []any{},
			"exit":  map[string]any{"requires_nodes": []string{"check"}, "requires_candidate": "commit_optional"},
		})
		writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), string(raw))
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-qm", "precondition 0 command 1 fixture")
		cs := &commandSteps{workflowSteps: workflowSteps{f: f, t: t}}
		l.cfg.Steps = cs

		result := &LoopResult{}
		for i := 0; i < 4; i++ {
			if _, err := l.pass(context.Background(), result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)
		}
		found := false
		for _, p := range mustPlan(t, l) {
			if p.decision.ItemID == "item-a" {
				found = true
				if p.decision.Action != ActionHold || p.decision.Reason != "node-failed: check" {
					t.Fatalf("want node-failed: check, got %+v", p.decision)
				}
			}
		}
		if !found {
			t.Fatal("failed skippable stage missing from planner")
		}
	})
}

func TestCommandSkipPropagationAndOptionalInputBrief(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-b'`)
		return err
	})
	prePath := filepath.Join(f.root, "tools/item-a/pre77.py")
	if err := os.MkdirAll(filepath.Dir(prePath), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, prePath, "import sys; sys.exit(77)\n")
	cmdCfg, _ := json.Marshal(map[string]any{"pre": map[string]any{"argv": []string{"python3", prePath}, "flags": map[string]string{}}})
	writeForkFile(t, filepath.Join(f.root, "config/tillr/commands.json"), string(cmdCfg))
	raw, _ := json.Marshal(map[string]any{
		"name":    "scout-then-build",
		"version": 1,
		"stages": []map[string]any{
			{"id": "a", "kind": "command", "command_ref": "pre", "access": "read_only", "skippable": true, "outputs": map[string]string{"info": "json"}},
			{"id": "b", "kind": "agent", "seat": "scout", "access": "read_only"},
			{"id": "c", "kind": "agent", "seat": "build", "access": "write", "inputs": map[string]any{"info": map[string]any{"type": "json", "optional": true}}},
		},
		"edges": []map[string]any{
			{"from_node": "a", "to_node": "b", "when_outcome": "pass"},
			{"from_node": "b", "to_node": "c"},
			{"from_node": "a", "to_node": "c", "from_output": "info", "to_input": "info"},
		},
		"exit": map[string]any{"requires_nodes": []string{"a", "b", "c"}, "requires_candidate": "commit_required"},
	})
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), string(raw))
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "A->B->C skip propagation fixture")
	cs := &commandSteps{workflowSteps: workflowSteps{f: f, t: t}}
	l.cfg.Steps = cs

	result := &LoopResult{}
	for i := 0; i < 6; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if cs.gates != 1 || result.Landed != 1 {
		t.Fatalf("gates=%d result=%+v", cs.gates, result)
	}
	var aOut, bOut, cOut string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_ = tx.QueryRow(`SELECT outcome FROM node_runs WHERE item_id='item-a' AND node_id='a'`).Scan(&aOut)
		_ = tx.QueryRow(`SELECT outcome FROM node_runs WHERE item_id='item-a' AND node_id='b'`).Scan(&bOut)
		_ = tx.QueryRow(`SELECT outcome FROM node_runs WHERE item_id='item-a' AND node_id='c'`).Scan(&cOut)
		return nil
	})
	if aOut != "skipped" || bOut != "skipped" || cOut != "passed" {
		t.Fatalf("outcomes a=%q b=%q c=%q", aOut, bOut, cOut)
	}
	if len(cs.runs) != 2 || cs.runs[1].NodeID != "c" {
		t.Fatalf("expected runs [a, c], got %+v", cs.runs)
	}
	briefBytes, err := os.ReadFile(filepath.Join(f.laneRoot, cs.runs[1].LaneID, "brief.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(briefBytes), "info: skipped (producer a precondition false)") {
		t.Fatalf("C brief missing optional skipped line:\n%s", string(briefBytes))
	}
}

type pilotCommandSteps struct {
	*commandSteps
	probe func() commandRequirement
}

func (s pilotCommandSteps) commandEnvironmentRequirement(string) commandRequirement { return s.probe() }

func TestPilotCommandPreflight(t *testing.T) {
	for _, diagnosed := range []bool{false, true} {
		t.Run(fmt.Sprintf("diagnosed=%t", diagnosed), func(t *testing.T) {
			f, l, steps := commandLoopFixture(t, "fault", "read_only", true)
			probes := 0
			pilot := pilotCommandSteps{steps, func() commandRequirement {
				probes++
				if diagnosed {
					return commandRequirement{diagnosed: true}
				}
				return commandRequirement{denied: true}
			}}
			l.cfg.Steps = pilot
			result := &LoopResult{}
			pass := func(loop *Loop) {
				if _, err := loop.pass(t.Context(), result); err != nil {
					t.Fatal(err)
				}
				drainOwned(t, loop, result)
			}
			var child, runID string
			for i := 0; i < 8 && runID == ""; i++ {
				pass(l)
				fixtureRead(t, f, func(r *store.Reader) error {
					err := r.QueryRow(`SELECT child_id,refused_run_id FROM recovery_episodes WHERE slot=?`, commandPreflightSlot).Scan(&child, &runID)
					if err == sql.ErrNoRows {
						return nil
					}
					return err
				})
			}
			if runID == "" || (child != "") != diagnosed {
				t.Fatalf("run=%q repair=%q", runID, child)
			}
			want := "command-environment-denied"
			if diagnosed {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					id := "command-repair-receipt"
					seq, err := tx.Append(event.Event{Kind: "land.landing", ObjectType: "landing", ObjectID: &id, At: l.cfg.Now(), Payload: []byte(`{}`)})
					if err != nil {
						return err
					}
					_, err = tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES(?,?,'repair-run','v','landed','base','head','base','tip',?)`, id, child, seq)
					return err
				})
				want = "command-repair-unproved"
			}
			restarted := f.loop(t, pilot, &itemContentStager{})
			for _, loop := range []*Loop{l, restarted, restarted} {
				if err := loop.reconcileRecoveryEpisodes(t.Context(), l.cfg.Now()); err != nil {
					t.Fatal(err)
				}
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				var n, actions int
				var outcome string
				if err := tx.QueryRow(`SELECT COUNT(*),SUM(action_count),MAX(outcome) FROM recovery_episodes WHERE slot=?`, commandPreflightSlot).Scan(&n, &actions, &outcome); err != nil {
					return err
				}
				if n != 1 || actions != 1 || outcome != want {
					t.Fatalf("episodes=%d actions=%d outcome=%q want=%q", n, actions, outcome, want)
				}
				_, err := AuthorizeRetry(t.Context(), tx, RetryRequest{Root: f.root, ItemID: "item-a", RunID: runID, By: "operator", Why: "retry", At: l.cfg.Now()})
				if err == nil || !strings.Contains(err.Error(), "passing read-only preflight") || !strings.Contains(err.Error(), "--acknowledge command-fixed") {
					t.Fatalf("retry preflight: %v", err)
				}
				return nil
			})
			if len(steps.runs) != 1 || (!diagnosed && probes != 1) || (diagnosed && probes != 2) {
				t.Fatalf("runs=%v environment probes=%d", steps.runs, probes)
			}
		})
	}
}

func TestCommandRetryPreflightAllowsAcknowledgeAndSkipsStaleEpisode(t *testing.T) {
	f, l, _ := judgeRouteFixture(t, "pass")
	now := l.cfg.Now()

	fixtureWrite(t, f, func(tx *store.Tx) error {
		rec := run.Record{
			RunID:      "run-item-a-a6-n2",
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "command",
			State:      run.StateExited,
			ExitCode:   countPtr(1),
			StartedAt:  now.Format(time.RFC3339),
			FinishedAt: now.Format(time.RFC3339),
		}
		if err := applyTerminal(tx, rec); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO recovery_episodes(episode_id,root_id,item_id,generation,refused_run_id,slot,cause,state,outcome,action_count,created_at,updated_at)
 VALUES('ep-1','item-a','item-a',0,'run-item-a-a6-n2','command-preflight','command-fault','awaiting','command-failure-unproved',1,?,?)`,
			now.UnixMilli(), now.UnixMilli())
		return err
	})

	// 1. Retrying the refused run without --acknowledge refuses and names --acknowledge command-fixed.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(t.Context(), tx, RetryRequest{
			Root: f.root, ItemID: "item-a", RunID: "run-item-a-a6-n2",
			By: "operator", Why: "retry", At: now.Add(time.Second),
		})
		if err == nil || !strings.Contains(err.Error(), "passing read-only preflight") || !strings.Contains(err.Error(), "--acknowledge command-fixed") {
			t.Fatalf("expected preflight refusal naming --acknowledge command-fixed, got: %v", err)
		}
		return nil
	})

	// 2. Retrying the refused run with Acknowledge: RetryAckCommandFixed succeeds.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := AuthorizeRetry(t.Context(), tx, RetryRequest{
			Root: f.root, ItemID: "item-a", RunID: "run-item-a-a6-n2",
			By: "operator", Why: "fixed on trunk", Acknowledge: RetryAckCommandFixed, At: now.Add(2 * time.Second),
		}); err != nil {
			t.Fatalf("AuthorizeRetry with RetryAckCommandFixed failed: %v", err)
		}
		return nil
	})

	// 3. Retrying a later attempt (a7 when the episode was a6-n2) is not blocked by the stale episode.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		rec := run.Record{
			RunID:      "run-item-a-a7-n1",
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "command",
			State:      run.StateExited,
			ExitCode:   countPtr(1),
			StartedAt:  now.Add(3 * time.Second).Format(time.RFC3339),
			FinishedAt: now.Add(3 * time.Second).Format(time.RFC3339),
		}
		if err := applyTerminal(tx, rec); err != nil {
			return err
		}
		if _, err := AuthorizeRetry(t.Context(), tx, RetryRequest{
			Root: f.root, ItemID: "item-a", RunID: "run-item-a-a7-n1",
			By: "operator", Why: "retry later attempt", At: now.Add(4 * time.Second),
		}); err != nil {
			t.Fatalf("AuthorizeRetry on later attempt a7 blocked by stale a6-n2 episode: %v", err)
		}
		return nil
	})
}

func TestAuthorizeRetryAcceptsBreakerFaultRunOverEarlierWorkerRun(t *testing.T) {
	f, l, _ := judgeRouteFixture(t, "pass")
	now := l.cfg.Now()

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, run.Record{
			RunID:      "run-item-a-a6-n2",
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "command",
			State:      run.StateExited,
			ExitCode:   countPtr(1),
			StartedAt:  now.Format(time.RFC3339),
			FinishedAt: now.Format(time.RFC3339),
		}); err != nil {
			return err
		}
		if err := applyTerminal(tx, run.Record{
			RunID:      "run-item-a-a7",
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "fixture",
			Seat:       "mechanic",
			Node:       "breaker-triage",
			State:      run.StateExited,
			ExitCode:   countPtr(0),
			StartedAt:  now.Add(time.Second).Format(time.RFC3339),
			FinishedAt: now.Add(time.Second).Format(time.RFC3339),
		}); err != nil {
			return err
		}
		return appendEffectOn(tx, itemFaultKind, "item", "item-a", ItemFault{
			ItemID: "item-a", RunID: "run-item-a-a7", LaneID: "lane-1", Reason: ReasonRetryCircuitBreaker,
		}, now.Add(time.Second))
	})
	if err := l.reconcileRecoveryEpisodes(t.Context(), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := AuthorizeRetry(t.Context(), tx, RetryRequest{
			Root: f.root, ItemID: "item-a", RunID: "run-item-a-a7",
			By: "owner", Why: "fixed on trunk", RaiseTokenCeiling: 30000000, At: now.Add(2 * time.Second),
		}); err != nil {
			t.Fatalf("AuthorizeRetry on breaker fault run-item-a-a7 failed: %v", err)
		}
		return nil
	})
}

func TestRetainedWorkflowRefreshesCommandRefFromCommandsJSON(t *testing.T) {
	f, l, _ := judgeRouteFixture(t, "pass")
	writeForkFile(t, filepath.Join(f.root, "config/tillr/commands.json"), `{"check":{"argv":["go","run","./cmd/new"]}}`)
	wf := `{"name":"retained-cmd","version":1,"stages":[{"id":"check","kind":"command","command_ref":"check","access":"read_only"}],"edges":[],"exit":{"requires_nodes":["check"]}}`
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/retained-cmd@v1.json"), wf)
	runGit(t, f.root, "add", "config/tillr")
	runGit(t, f.root, "commit", "-qm", "retained-cmd workflow")

	staleWF := &Workflow{
		Name:    "retained-cmd",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "check", Kind: "command", CommandRef: "check", Access: "read_only", Command: []string{"python3", "old.py"}},
		},
		Exit: &WorkflowExit{RequiresNodes: []string{"check"}},
	}
	staleBytes, err := json.Marshal(staleWF)
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET workflow='retained-cmd@v1' WHERE item_id='item-a'`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO workflow_selections(item_id, workflow, source, graph) VALUES('item-a', 'retained-cmd@v1', 'item', ?) ON CONFLICT(item_id) DO UPDATE SET workflow=excluded.workflow, source=excluded.source, graph=excluded.graph`, string(staleBytes))
		return err
	})

	d := decisionFor(t, l, "item-a").decision
	if d.Action != ActionDispatch || d.NodeIndex != 0 {
		t.Fatalf("decision = (%s, node=%d), want dispatch at node 0", d.Action, d.NodeIndex)
	}
	want := []string{"go", "run", "./cmd/new"}
	if d.RunRequest == nil || !slices.Equal(d.RunRequest.Command, want) {
		t.Fatalf("RunRequest.Command = %v, want refreshed %v", d.RunRequest.Command, want)
	}
	if d.Workflow == nil || !slices.Equal(d.Workflow.Stages[0].Command, want) {
		t.Fatalf("Workflow.Stages[0].Command = %v, want refreshed %v", d.Workflow.Stages[0].Command, want)
	}

	// Verify refreshDecisionCommandStage (used by loop.go and parallel.go) also
	// refreshes stale resolved_argv in-place for next-node/parallel dispatches.
	staleDecision := Decision{
		ItemID:     "item-a",
		NodeIndex:  1,
		Workflow:   &Workflow{Name: "two", Version: 1, Stages: []WorkflowStage{{ID: "work", Kind: "agent", Seat: "build", Access: "write"}, {ID: "check", Kind: "command", CommandRef: "check", Access: "read_only", Command: []string{"python3", "old.py"}}}},
		RunRequest: &run.Request{Backend: "command", Command: []string{"python3", "old.py"}},
	}
	refreshDecisionCommandStage(f.root, &staleDecision)
	if !slices.Equal(staleDecision.RunRequest.Command, want) {
		t.Fatalf("refreshDecisionCommandStage RunRequest.Command = %v, want %v", staleDecision.RunRequest.Command, want)
	}
	if !slices.Equal(staleDecision.Workflow.Stages[1].Command, want) {
		t.Fatalf("refreshDecisionCommandStage Stage.Command = %v, want %v", staleDecision.Workflow.Stages[1].Command, want)
	}
}
