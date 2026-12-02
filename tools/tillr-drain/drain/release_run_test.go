package drain

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestReleaseRunDescribeValidation(t *testing.T) {
	hooks, log := hookStub(t, []string{"complete-item", "release-run"}, "")
	root := filepath.Dir(log)
	itemBin := filepath.Join(root, "item")
	writeForkFile(t, itemBin, "#!/bin/sh\necho '--store --item --state --now --reason --by --resolves-via --require-verdicts'\n")
	if err := os.Chmod(itemBin, 0755); err != nil {
		t.Fatal(err)
	}
	steps := &ProcessSteps{Root: root, Store: "store", ItemBin: itemBin}
	steps.ConfigureHooks(hooks, nil)
	if err := steps.CheckPrograms(context.Background(), nil); err != nil {
		t.Fatalf("CheckPrograms with release-run: %v", err)
	}

	for _, omit := range []string{"release-run", "--end-cause", "--lane", "--node", "--run", "--item", "--store", "--root"} {
		t.Run("missing_"+omit, func(t *testing.T) {
			badHooks, badLog := hookStub(t, []string{"release-run"}, omit)
			badRoot := filepath.Dir(badLog)
			badSteps := &ProcessSteps{Root: badRoot, Store: "store"}
			badSteps.ConfigureHooks(badHooks, nil)
			err := badSteps.CheckPrograms(context.Background(), nil)
			if err == nil || !strings.Contains(err.Error(), "release-run") {
				t.Fatalf("expected release-run describe refusal for missing %s, got %v", omit, err)
			}
		})
	}
}

func releaseRunTestSetup(t *testing.T, hookScript string) (*Loop, string, string, string, string) {
	t.Helper()
	ctx := context.Background()
	root := scratchUnderDurable(t)
	laneRoot := filepath.Join(root, "lanes")
	db := filepath.Join(root, "state.db")
	s, err := store.Open(ctx, db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	hookPath := filepath.Join(root, "hook.sh")
	writeForkFile(t, hookPath, hookScript)
	if err := os.Chmod(hookPath, 0755); err != nil {
		t.Fatal(err)
	}
	def := definition.Definition{
		Name:          "non-landing-release",
		Version:       1,
		States:        []string{"in-queue", "blocked", "closed", "done"},
		Ready:         "in-queue",
		Blocked:       "blocked",
		Closed:        "closed",
		Finished:      []string{"done", "closed"},
		Transitions:   []definition.Transition{{From: "in-queue", To: "done"}, {From: "in-queue", To: "blocked"}},
		Completes:     "hook",
		Retention:     "keep",
		BriefTemplate: "template.md",
		Hooks: &definition.Hooks{
			Argv:  []string{hookPath},
			Names: []string{"complete-item", "release-run"},
		},
	}
	rawDef, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(ctx, s, rawDef); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(2000, 0).UTC()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, seat) VALUES('item-a', 'Item A', 'in-queue', ?, '')`, now.UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES('item-a', 1, 'build', 'run-item-a-a1-n1', 'running')`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	steps := &ProcessSteps{Root: root, Store: db, LaneRoot: laneRoot}
	steps.ConfigureHooks(def.Hooks, nil)
	l := &Loop{
		cfg: LoopConfig{
			Root:     root,
			Store:    db,
			LaneRoot: laneRoot,
			Steps:    steps,
			Now:      func() time.Time { return now },
			Report:   io.Discard,
		},
		nonLanding: true,
	}
	return l, root, laneRoot, db, hookPath
}

func seedLeasedOrphanRun(t *testing.T, db, laneRoot, runID, laneID string, deadOwner LoopOwner, now time.Time) string {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, node, backend, state, started_at, finished_at) VALUES(?, 'item-a', ?, 'build', 'fixture', ?, ?, 0)`,
			runID, laneID, run.StateRunning, now.UnixMilli()); err != nil {
			return err
		}
		if _, err := run.LeaseLane(tx, laneID, runID, nil, now); err != nil {
			return err
		}
		d := Decision{
			Action:  ActionDispatch,
			ItemID:  "item-a",
			LaneID:  laneID,
			Attempt: 1,
			RunRequest: &run.Request{
				RunID:  runID,
				ItemID: "item-a",
				LaneID: laneID,
				NodeID: "build",
			},
		}
		return appendEffect(tx, dispatchStartedKind, runID, pendingWork{
			Decision: d,
			Owner:    &deadOwner,
		}, now)
	}); err != nil {
		t.Fatal(err)
	}
	scratchDir := run.ScratchDir(filepath.Join(laneRoot, laneID), runID)
	if err := os.MkdirAll(scratchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scratchDir, "lease.token"), []byte("tok-1"), 0o644); err != nil {
		t.Fatal(err)
	}
	return scratchDir
}

func TestReleaseRunOrphanReapOrderingAndIdempotency(t *testing.T) {
	ctx := context.Background()
	callsFile := filepath.Join(t.TempDir(), "calls.log")
	hookScript := `#!/bin/sh
set -eu
if [ "$1" = "release-run" ]; then
  echo "$*|TILLR_LANE_DIR=${TILLR_LANE_DIR:-}|TILLR_SCRATCH_DIR=${TILLR_SCRATCH_DIR:-}" >> "` + callsFile + `"
  exit 0
fi
exit 0
`
	l, _, laneRoot, db, _ := releaseRunTestSetup(t, hookScript)
	now := l.cfg.Now()
	here, err := currentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	deadOwner := LoopOwner{PID: 999998, Start: "dead-start", Domain: here.Domain, UID: here.UID}
	scratchDir := seedLeasedOrphanRun(t, db, laneRoot, "run-item-a-a1-n1", "lane-1", deadOwner, now)

	prevOwnerDead := procguard.OwnerDead
	procguard.OwnerDead = func(o, _ *LoopOwner) (bool, error) { return o != nil && *o == deadOwner, nil }
	t.Cleanup(func() { procguard.OwnerDead = prevOwnerDead })

	reaped, err := l.reapDeadAndExpired(ctx, now.Add(time.Minute), nil)
	if err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}
	if !reaped {
		t.Fatal("expected reaped=true")
	}

	rawCalls, err := os.ReadFile(callsFile)
	if err != nil {
		t.Fatalf("read calls: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawCalls)), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 release-run call, got %d: %s", len(lines), rawCalls)
	}
	line := lines[0]
	for _, want := range []string{
		"--item item-a",
		"--run run-item-a-a1-n1",
		"--node build",
		"--lane lane-1",
		"--end-cause lease-reclaimed",
		"TILLR_LANE_DIR=" + filepath.Join(laneRoot, "lane-1"),
		"TILLR_SCRATCH_DIR=" + scratchDir,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("release-run call %q missing %q", line, want)
		}
	}

	// Verify drain.run-released was recorded and lane was released after release-run.
	s, err := store.OpenRead(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var released int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE object_type='run' AND object_id='run-item-a-a1-n1' AND kind=?`, runReleasedKind).Scan(&released); err != nil {
			return err
		}
		if released != 1 {
			t.Fatalf("drain.run-released count = %d, want 1", released)
		}
		var laneState string
		if err := r.QueryRow(`SELECT state FROM lanes WHERE lane_id='lane-1'`).Scan(&laneState); err != nil {
			return err
		}
		if laneState != run.LaneStateIdle {
			t.Fatalf("lane-1 state = %q, want %q after release-run succeeded", laneState, run.LaneStateIdle)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Idempotent recovery: calling ensureRunReleased again must NOT invoke release-run a second time.
	if err := l.ensureRunReleased(ctx, releaseRunRequest{ItemID: "item-a", RunID: "run-item-a-a1-n1", NodeID: "build", LaneID: "lane-1"}); err != nil {
		t.Fatalf("second ensureRunReleased: %v", err)
	}
	rawCalls2, _ := os.ReadFile(callsFile)
	if string(rawCalls2) != string(rawCalls) {
		t.Fatalf("duplicate release-run call after drain.run-released:\nbefore: %s\nafter: %s", rawCalls, rawCalls2)
	}
}

func TestReleaseRunFailedHoldAndRetryRecovery(t *testing.T) {
	ctx := context.Background()
	flagFile := filepath.Join(t.TempDir(), "allow-release")
	hookScript := `#!/bin/sh
set -eu
if [ "$1" = "release-run" ]; then
  if [ ! -f "` + flagFile + `" ]; then
    echo "external lock still held" >&2
    exit 1
  fi
  exit 0
fi
exit 0
`
	l, root, laneRoot, db, _ := releaseRunTestSetup(t, hookScript)
	now := l.cfg.Now()
	here, err := currentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	deadOwner := LoopOwner{PID: 999997, Start: "dead-start", Domain: here.Domain, UID: here.UID}
	scratchDir := seedLeasedOrphanRun(t, db, laneRoot, "run-item-a-a1-n1", "lane-1", deadOwner, now)

	prevOwnerDead := procguard.OwnerDead
	procguard.OwnerDead = func(o, _ *LoopOwner) (bool, error) { return o != nil && *o == deadOwner, nil }
	t.Cleanup(func() { procguard.OwnerDead = prevOwnerDead })

	if _, err := l.reapDeadAndExpired(ctx, now.Add(time.Minute), nil); err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}

	// Scratch directory must remain intact, lane must remain leased, and run-release-failed fault must be recorded.
	if _, err := os.Stat(filepath.Join(scratchDir, "lease.token")); err != nil {
		t.Fatalf("scratch file removed on release-run failure: %v", err)
	}
	s, err := store.Open(ctx, db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		f, ok := faults["item-a"]
		if !ok || f.Reason != ReasonRunReleaseFailed || f.RunID != "run-item-a-a1-n1" {
			t.Fatalf("faults[item-a] = %+v, want run-release-failed for run-item-a-a1-n1", f)
		}
		var laneState string
		if err := r.QueryRow(`SELECT state FROM lanes WHERE lane_id='lane-1'`).Scan(&laneState); err != nil {
			return err
		}
		if laneState != "leased" {
			t.Fatalf("lane-1 state = %q, want leased/quarantined on release-run failure", laneState)
		}
		var released int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE object_type='run' AND object_id='run-item-a-a1-n1' AND kind=?`, runReleasedKind).Scan(&released); err != nil {
			return err
		}
		if released != 0 {
			t.Fatalf("drain.run-released recorded on failure: %d", released)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// AuthorizeRetry without ReleaseRunForRetry succeeding must refuse.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{
			StorePath: db, ItemID: "item-a", RunID: "run-item-a-a1-n1", By: "operator", Why: "retry", At: now.Add(2 * time.Minute),
		})
		return err
	}); err == nil {
		t.Fatal("AuthorizeRetry succeeded before release-run succeeded")
	}

	// ReleaseRunForRetry while release-run still exits 1 must fail and keep hold.
	if err := ReleaseRunForRetry(ctx, db, root, laneRoot, "item-a", "run-item-a-a1-n1", now.Add(2*time.Minute)); err == nil {
		t.Fatal("ReleaseRunForRetry succeeded while hook exited 1")
	}

	// Allow release-run to exit 0, then ReleaseRunForRetry + AuthorizeRetry releases hold and lane.
	if err := os.WriteFile(flagFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ReleaseRunForRetry(ctx, db, root, laneRoot, "item-a", "run-item-a-a1-n1", now.Add(3*time.Minute)); err != nil {
		t.Fatalf("ReleaseRunForRetry after fix: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{
			StorePath: db, ItemID: "item-a", RunID: "run-item-a-a1-n1", By: "operator", Why: "external lock cleared", At: now.Add(3 * time.Minute),
		})
		return err
	}); err != nil {
		t.Fatalf("AuthorizeRetry after ReleaseRunForRetry: %v", err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if _, stillHeld := faults["item-a"]; stillHeld {
			t.Fatalf("item-a still held after retry recovery: %+v", faults["item-a"])
		}
		var laneState string
		if err := r.QueryRow(`SELECT state FROM lanes WHERE lane_id='lane-1'`).Scan(&laneState); err != nil {
			return err
		}
		if laneState != run.LaneStateIdle {
			t.Fatalf("lane-1 state = %q, want %q after retry recovery", laneState, run.LaneStateIdle)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseRunZeroSubprocessesOnGitLanding(t *testing.T) {
	ctx := context.Background()
	root := scratchUnderDurable(t)
	db := filepath.Join(root, "state.db")
	s, err := store.Open(ctx, db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// The default landing charter has Hooks == nil; ensureRunReleased and reapDeadAndExpired must spawn 0 subprocesses.
	steps := &ProcessSteps{Root: root, Store: db}
	steps.ConfigureHooks(nil, nil)
	l := &Loop{
		cfg: LoopConfig{
			Root:  root,
			Store: db,
			Steps: steps,
			Now:   func() time.Time { return time.Unix(2000, 0).UTC() },
		},
	}
	if err := l.ensureRunReleased(ctx, releaseRunRequest{ItemID: "item-a", RunID: "run-git-1", LaneID: "lane-1"}); err != nil {
		t.Fatalf("ensureRunReleased on %s: %v", definition.GitLandingName, err)
	}
	if _, err := l.reapDeadAndExpired(ctx, time.Unix(2100, 0).UTC(), nil); err != nil {
		t.Fatalf("reapDeadAndExpired on %s: %v", definition.GitLandingName, err)
	}
	_ = record.ExitOK
}
