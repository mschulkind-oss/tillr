package drain

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/rollargs"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr-roll/roll"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRollHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_ROLL_HELPER") != "post-landing" {
		return
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(root, "bin")
	storePath := os.Getenv("ROLL_FIXTURE_STORE")

	var steps []string
	deps := &roll.Deps{
		CleanCheckout: func(rootDir, tip, dest, shared string) error {
			for _, module := range roll.Modules {
				if err := os.MkdirAll(filepath.Join(dest, "tools", "tillr-"+module), 0o755); err != nil {
					return err
				}
			}
			viewDist := filepath.Join(dest, "tools", "tillr-view", "web", "dist")
			if err := os.MkdirAll(viewDist, 0o755); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(viewDist, "index.html"), []byte("<!doctype html>\n"), 0o644)
		},
		Stepped: func(step string, fn func() error) error {
			steps = append(steps, step)
			return fn()
		},
		TestCommit: func(root, source, work, tip, store string, old map[string]roll.BuildFact, buildEnv []string) error {
			return errors.New("roll suite should belong to after-merge proof")
		},
		Run: func(args []string, opts roll.RunOpts) (roll.CmdResult, error) {
			if len(args) >= 2 && args[0] == "go" && args[1] == "build" {
				target := ""
				for i := 0; i+1 < len(args); i++ {
					if args[i] == "-o" {
						target = args[i+1]
						break
					}
				}
				if target == "" {
					t.Fatalf("missing -o in go build args: %v", args)
				}
				if err := os.WriteFile(target, []byte("build "+filepath.Base(target)), 0o755); err != nil {
					return roll.CmdResult{}, err
				}
				return roll.CmdResult{}, nil
			}
			if want := os.Getenv("ROLL_FIXTURE_POLICY"); want != "" && len(args) >= 3 && args[1] == "loop" && args[2] == "--check" && !slices.Contains(args, "--policy="+want) {
				return roll.CmdResult{}, errors.New("policy <roll source>/config/tillr/backend-policy.json is an example policy (\"example\": true)")
			}
			if (len(args) == 2 && args[1] == "--help") || (len(args) >= 3 && args[1] == "loop" && args[2] == "--check") {
				info, err := os.Stat(args[0])
				if err != nil || !info.Mode().IsRegular() {
					t.Fatalf("expected regular file for %v: %v", args, err)
				}
				return roll.CmdResult{}, nil
			}
			if res, handled, err := rollFaceStandIn(args); handled {
				return res, err
			}
			return roll.Run(args, opts, nil)
		},
	}

	rc, err := roll.RollCommit(root, live, "landed", true, storePath, deps)
	if err != nil || rc != 0 {
		t.Fatalf("RollCommit(landed) = (%d, %v), want (0, nil)", rc, err)
	}
	if !slices.Contains(steps, "loop check") {
		t.Fatalf("expected 'loop check' in steps %v", steps)
	}
	got, err := os.ReadFile(filepath.Join(live, "tillr-drain"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "build tillr-drain" {
		t.Fatalf("live/tillr-drain = %q, want %q", string(got), "build tillr-drain")
	}

	// Module verification is opt-in (D-UD5, overturned 2026-12-22): a standalone roll that asks for it
	// must still belong to the after-merge proof.
	deps.GetEnv = func(string) string { return "verify-modules" }
	if _, err := roll.RollCommit(root, live, "manual", true, storePath, deps); err == nil || !strings.Contains(err.Error(), "roll suite should belong to after-merge proof") {
		t.Fatalf("expected after-merge proof error for standalone roll, got %v", err)
	}
	os.Exit(0)
}

func TestAfterMergeLandingRollInstallsWithoutRepeatingProof(t *testing.T) {
	t.Parallel()
	l, _, commit := actionFixture(t)
	ctx := context.Background()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	l.gatePolicy.LandingStrategy = "after-merge"
	// Exercise the actual roll orchestration. Replace the external build and smoke
	// commands with fixtures; attempting a suite would fail instead of installing.
	l.cfg.PostLanding.Roll = settings.Roll{
		Paths:   []string{"tools/tillr*/"},
		Command: fmt.Sprintf("GO_WANT_ROLL_HELPER=post-landing ROLL_FIXTURE_STORE=%q %q -test.run='^TestRollHelperProcess$'", l.cfg.Store, exe),
	}
	l.afterLanding(ctx, commit("tools/tillr-drain/change"))
	waitAction(t, &l.rollAction)
	if _, err := os.Stat(filepath.Join(l.cfg.Root, "bin", "tillr-drain")); err != nil {
		t.Fatalf("roll did not install: %v\n%s", err, l.cfg.Report)
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		state, err := restart.ReadState(r, restart.RoleDrain)
		if err == nil && len(state.Pending) != 1 {
			t.Fatalf("roll did not request a restart: %+v\n%s", state, l.cfg.Report)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// A loop started with --policy rolls even when the tracked policy of the repository is an
// example: the replacement's check is given the policy the running loop uses.
func TestPostLandingRollChecksReplacementWithRunningLoopPolicy(t *testing.T) {
	t.Parallel()
	l, _, commit := actionFixture(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(t.TempDir(), "policy.json")
	l.gatePolicy.LandingStrategy = "after-merge"
	l.cfg.Restart = &RestartConfig{Argv: []string{"/bin/tillr-drain", "loop", "--root", l.cfg.Root, "--policy", policy}}
	l.cfg.PostLanding.Roll = settings.Roll{
		Paths:   []string{"tools/tillr*/"},
		Command: fmt.Sprintf("GO_WANT_ROLL_HELPER=post-landing ROLL_FIXTURE_STORE=%q ROLL_FIXTURE_POLICY=%q %q -test.run='^TestRollHelperProcess$'", l.cfg.Store, policy, exe),
	}
	l.afterLanding(context.Background(), commit("tools/tillr-drain/change"))
	waitAction(t, &l.rollAction)
	if _, err := os.Stat(filepath.Join(l.cfg.Root, "bin", "tillr-drain")); err != nil {
		t.Fatalf("roll did not install: %v\n%s", err, l.cfg.Report)
	}
	if strings.Contains(l.cfg.Report.(*strings.Builder).String(), "failed") {
		t.Fatalf("roll reported a failure:\n%s", l.cfg.Report)
	}
}

func TestRollEnvNameMatchesRollProgram(t *testing.T) {
	t.Parallel()
	if rollargs.Env != roll.LoopArgsEnv {
		t.Fatalf("drain writes %q, roll reads %q", rollargs.Env, roll.LoopArgsEnv)
	}
}

func TestPostLandingRedScenarioSuiteStaysOnOldBinaryAndFilesTrunkFixer(t *testing.T) {
	t.Parallel()
	l, _, commit := actionFixture(t)
	l.cfg.LaneRoot = t.TempDir()
	tip := commit("tools/tillr/scenario/landing_lifecycle_test.go")
	l.cfg.PostLanding.Roll = settings.Roll{
		Paths: []string{"tools/tillr*/"},
		Command: `printf '%s\n' 'tillr-roll: scenario suite: scenario timeout: 4m30s' 'panic: test timed out after 4m30s' \
		  'running tests: TestScenarioTrunkFixer/pi (4m20s)' >&2; exit 1`,
	}
	ctx := context.Background()
	l.afterLanding(ctx, tip)
	waitAction(t, &l.rollAction)

	if _, err := os.Stat(filepath.Join(l.cfg.Root, "bin", "tillr-drain")); !os.IsNotExist(err) {
		t.Fatalf("red scenario roll should not install new binary, stat err=%v", err)
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		state, err := restart.ReadState(r, restart.RoleDrain)
		if err != nil {
			return err
		}
		if len(state.Pending) != 0 {
			t.Fatalf("red scenario roll requested restart: %+v", state.Pending)
		}
		var fixerID string
		if err := r.QueryRow(`SELECT item_id FROM items WHERE item_id LIKE 'fixer-main-%' LIMIT 1`).Scan(&fixerID); err != nil {
			t.Fatalf("expected trunk fixer for red scenario suite: %v", err)
		}
		if fixerID != TrunkFixerID(tip) {
			t.Fatalf("fixerID = %q, want %q", fixerID, TrunkFixerID(tip))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	runID := "run-" + TrunkFixerID(tip) + "-a1-n1"
	_, _, brief := stageTrunkFixerForTest(t, l.cfg.Root, l.cfg.LaneRoot, l.cfg.Store, TrunkFixerID(tip), tip, runID)
	for _, want := range []string{
		"go-test:tools/tillr:github.com/mschulkind-oss/tillr/scenario:TestScenarioTrunkFixer/pi",
		"case: TestScenarioTrunkFixer/pi", "scenario timeout: 4m30s", "running at the package timeout",
		"reproduce only this case: go -C tools/tillr test -count=1 -timeout 4m30s -run '^TestScenarioTrunkFixer$/^pi$' ./scenario",
	} {
		if !strings.Contains(brief, want) {
			t.Errorf("staged fixer brief lacks %q", want)
		}
	}
	if strings.Contains(brief, noCaseRecorded) {
		t.Error("staged fixer reports empty failure evidence")
	}
	logs, err := filepath.Glob(filepath.Join(RunDir(l.cfg.Root, runID), "fixer.logs", "*.log"))
	if err != nil || len(logs) != 1 {
		t.Fatalf("run-local scenario evidence = %v, %v; want one log", logs, err)
	}
}

func TestFileScenarioRollTrunkFailureRoutesFiveUnnamedTimeoutsToOneToolingDefect(t *testing.T) {
	l, _, commit := actionFixture(t)
	ctx := context.Background()
	// The five blocked fixers at the recovery watermark contained these package
	// durations and stack frames, but none recorded an active Go test name.
	for _, tc := range []struct{ event, frame, elapsed string }{
		{"301065", "launchDrainOnWorld.func1", "301.491s"},
		{"302273", "launchDrainOnWorld.func1", "301.730s"},
		{"304476", "os/exec.(*Cmd).watchCtx", "301.524s"},
		{"307840", "launchDrainOnWorld.func1", "301.592s"},
		{"314253", "StartScenarioProvider.func1", "301.269s"},
	} {
		tip := commit("recorded-roll-" + tc.event)
		detail := tc.frame + "() FAIL github.com/mschulkind-oss/tillr/scenario " + tc.elapsed + " FAIL"
		s, err := store.Open(ctx, l.cfg.Store, false)
		if err != nil {
			t.Fatal(err)
		}
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			return appendEffect(tx, "drain.roll-failed", tip, map[string]string{"step": "scenario suite", "detail": detail}, l.cfg.Now())
		})
		s.Close()
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			l.fileScenarioRollTrunkFailure(ctx, tip, "", errors.New("exit status 1"))
		}
	}
	if err := l.readStore(ctx, func(r *store.Reader) error {
		var fixers, defects, conflicts int
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'fixer-main-%'`).Scan(&fixers); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defects); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'item.conflict'`).Scan(&conflicts); err != nil {
			return err
		}
		if fixers != 0 || defects != 1 || conflicts != 0 {
			t.Fatalf("fixers=%d tooling defects=%d conflicts=%d; want 0, 1, 0", fixers, defects, conflicts)
		}
		var detail string
		if err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id LIKE 'defect-%'`).Scan(&detail); err != nil {
			return err
		}
		for _, want := range []string{"no named test", "focused reproduction command", "301.491s"} {
			if !strings.Contains(detail, want) {
				t.Errorf("tooling evidence lacks %q: %s", want, detail)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
