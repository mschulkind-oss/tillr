package roll

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func setupLifecycleFixture(t *testing.T, withWatch bool) (work, root, live, store, tip string) {
	t.Helper()
	work = t.TempDir()
	root = filepath.Join(work, "repo")
	live = filepath.Join(work, "bin")
	store = filepath.Join(root, ".tillr", "state.db")
	if err := os.MkdirAll(filepath.Join(root, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, module := range Modules {
		if module == "watch" && !withWatch {
			continue
		}
		dir := filepath.Join(root, "tools", "tillr-"+module)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if module == "view" {
			distDir := filepath.Join(dir, "web", "dist")
			if err := os.MkdirAll(distDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(distDir, "index.html"), []byte("<html>"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	tip = "0123456789abcdef0123456789abcdef01234567"
	return work, root, live, store, tip
}

func transitionPath(transitions []TransitionResult) []string {
	path := make([]string, 0, len(transitions)+1)
	if len(transitions) == 0 {
		return path
	}
	path = append(path, string(transitions[0].From))
	for _, tr := range transitions {
		path = append(path, string(tr.To))
	}
	return path
}

func TestApplyStandardInstallRollsBackMidInstallRenameFailure(t *testing.T) {
	work := t.TempDir()
	stage := filepath.Join(work, "stage")
	live := filepath.Join(work, "bin")
	if err := os.MkdirAll(stage, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}
	programs := []string{filepath.Join(stage, "tillr-a"), filepath.Join(stage, "tillr-b")}
	for i, program := range programs {
		if err := os.WriteFile(program, []byte("new-"+filepath.Base(program)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(live, filepath.Base(program)), []byte("old-"+filepath.Base(program)), 0o755); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			continue
		}
	}

	deps := &Deps{Rename: func(oldPath, newPath string) error {
		if oldPath == programs[1] {
			return errors.New("injected second rename failure")
		}
		return os.Rename(oldPath, newPath)
	}}
	retirement := NewWatchRetirement(live, deps)
	defer retirement.Close()
	session := &rollSession{
		programs:   programs,
		deps:       deps,
		retirement: retirement,
		marker:     filepath.Join(work, WatchRetire),
	}
	if _, err := session.ApplyStandardInstall(context.Background(), ApplyInstallInput{LiveDir: live, Tip: "tip", HasWatch: true}); err == nil {
		t.Fatal("ApplyStandardInstall succeeded, want rename failure")
	}
	for _, program := range programs {
		got, err := os.ReadFile(filepath.Join(live, filepath.Base(program)))
		if err != nil {
			t.Fatal(err)
		}
		if want := "old-" + filepath.Base(program); string(got) != want {
			t.Fatalf("live %s = %q, want %q", filepath.Base(program), got, want)
		}
	}
	if leftovers, err := filepath.Glob(filepath.Join(live, ".tillr-*.backup-*")); err != nil || len(leftovers) != 0 {
		t.Fatalf("install backups after rollback = %v, %v", leftovers, err)
	}
}

func TestApplyStandardInstallPublishesRolledStampAtomically(t *testing.T) {
	work := t.TempDir()
	stage := filepath.Join(work, "stage")
	live := filepath.Join(work, "bin")
	if err := os.MkdirAll(stage, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(stage, "tillr-drain")
	if err := os.WriteFile(program, []byte("new-drain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(live, "tillr-drain"), []byte("old-drain"), 0o755); err != nil {
		t.Fatal(err)
	}
	stamp := filepath.Join(work, Rolled)
	if err := os.WriteFile(stamp, []byte("old-tip\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var sawAtomicAttempt bool
	deps := &Deps{Rename: func(oldPath, newPath string) error {
		if newPath == stamp {
			tmp, err := os.ReadFile(oldPath)
			if err != nil {
				return err
			}
			old, err := os.ReadFile(stamp)
			if err != nil {
				return err
			}
			sawAtomicAttempt = filepath.Dir(oldPath) == filepath.Dir(stamp) &&
				string(tmp) == "new-tip\n" && string(old) == "old-tip\n"
			return errors.New("injected stamp rename failure")
		}
		return os.Rename(oldPath, newPath)
	}}
	retirement := NewWatchRetirement(live, deps)
	defer retirement.Close()
	session := &rollSession{
		programs:   []string{program},
		deps:       deps,
		retirement: retirement,
		marker:     filepath.Join(work, WatchRetire),
	}
	if _, err := session.ApplyStandardInstall(context.Background(), ApplyInstallInput{LiveDir: live, Tip: "new-tip", HasWatch: true}); err == nil {
		t.Fatal("ApplyStandardInstall succeeded, want stamp rename failure")
	}
	if !sawAtomicAttempt {
		t.Fatal("Rolled stamp was not replaced from a complete same-directory temporary file")
	}
	got, err := os.ReadFile(stamp)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "old-tip\n" {
		t.Fatalf("Rolled after failed publication = %q, want old stamp", got)
	}
	if got, err := os.ReadFile(filepath.Join(live, "tillr-drain")); err != nil || string(got) != "old-drain" {
		t.Fatalf("live drain after failed stamp publication = %q, %v; want old-drain", got, err)
	}
	if leftovers, err := filepath.Glob(filepath.Join(work, ".tillr-roll.commit-*")); err != nil || len(leftovers) != 0 {
		t.Fatalf("Rolled temp files = %v, %v", leftovers, err)
	}
}

func TestLifecycleStandardRestartPath(t *testing.T) {
	t.Setenv("TILLR_ROLL_VERIFICATION", "")
	_, root, live, store, tip := setupLifecycleFixture(t, false)
	if err := os.WriteFile(filepath.Join(live, "tillr-watch"), []byte("old-watch"), 0o755); err != nil {
		t.Fatal(err)
	}

	var calls int
	var restartMu sync.Mutex
	var restarted []string
	var retirement *WatchRetirement
	deps := &Deps{
		Stdout: io.Discard,
		Stderr: io.Discard,
		Builds: func(string) (map[string]BuildFact, error) {
			calls++
			if calls <= 2 {
				return map[string]BuildFact{
					"drain": {Seq: 1, Role: "drain", Revision: "old"},
					"view":  {Seq: 1, Role: "view", Revision: "old"},
				}, nil
			}
			drainDigest, err := Digest(filepath.Join(live, "tillr-drain"))
			if err != nil {
				return nil, err
			}
			viewDigest, err := Digest(filepath.Join(live, "tillr-view"))
			if err != nil {
				return nil, err
			}
			return map[string]BuildFact{
				"drain": {Seq: 2, Role: "drain", Revision: tip, Digest: drainDigest},
				"view":  {Seq: 2, Role: "view", Revision: tip, Digest: viewDigest},
			}, nil
		},
		CleanCheckout: func(_, _, dest, _ string) error {
			return copyDir(root, dest)
		},
		TestCommit: func(_, _, _, _, _ string, _ map[string]BuildFact, _ []string) error {
			t.Fatal("default roll ran module verification")
			return nil
		},
		Run: func(args []string, _ RunOpts) (CmdResult, error) {
			if len(args) >= 4 && args[0] == "go" && args[1] == "build" {
				for i := 0; i < len(args)-1; i++ {
					if args[i] == "-o" {
						if err := os.WriteFile(args[i+1], []byte("bin-"+filepath.Base(args[i+1])), 0o755); err != nil {
							return CmdResult{}, err
						}
					}
				}
			}
			return CmdResult{}, nil
		},
		Restart: func(_, _, role string) string {
			restartMu.Lock()
			restarted = append(restarted, role)
			restartMu.Unlock()
			return "restarted"
		},
	}

	retirement = NewWatchRetirement(live, deps)
	defer retirement.Close()
	session, err := newRollSession(root, live, tip, false, store, retirement, deps)
	if err != nil {
		t.Fatal(err)
	}
	defer session.close()

	status, err := session.run(context.Background())
	if err != nil || status != 0 {
		t.Fatalf("session.run = (%d, %v), want (0, nil)", status, err)
	}

	wantPath := []string{
		"initialized",
		"store_checked",
		"checked_out",
		"verified",
		"built",
		"smoked",
		"loop_checked",
		"installed",
		"awaiting_restart",
		"rolled",
	}
	if got := transitionPath(session.transitions); !reflect.DeepEqual(got, wantPath) {
		t.Fatalf("transition path = %v, want %v", got, wantPath)
	}
	restartMu.Lock()
	restartedCount := len(restarted)
	restartedCopy := append([]string(nil), restarted...)
	restartMu.Unlock()
	if restartedCount != 2 {
		t.Fatalf("restarted roles = %v, want 2 roles", restartedCopy)
	}
	if StampedCommit(live) != tip {
		t.Fatalf("StampedCommit = %q, want %q", StampedCommit(live), tip)
	}
	if pathExists(filepath.Join(live, "tillr-watch")) {
		t.Fatalf("expected live/tillr-watch to be moved aside when absent from commit")
	}
}

func TestLifecycleSchemaRollNoRequestAndAfterMerge(t *testing.T) {
	work, root, live, store, tip := setupLifecycleFixture(t, false)
	var tested bool
	deps := &Deps{
		Stdout: io.Discard,
		Stderr: io.Discard,
		GetEnv: func(k string) string {
			if k == "TILLR_ROLL_VERIFICATION" {
				return "after-merge"
			}
			return ""
		},
		Builds: func(string) (map[string]BuildFact, error) {
			return map[string]BuildFact{
				"drain": {Seq: 1, Role: "drain", Revision: "old"},
				"view":  {Seq: 1, Role: "view", Revision: "old"},
			}, nil
		},
		CleanCheckout: func(_, _, dest, _ string) error {
			return copyDir(root, dest)
		},
		TestCommit: func(_, _, _, _, _ string, _ map[string]BuildFact, _ []string) error {
			tested = true
			return nil
		},
		Run: func(args []string, _ RunOpts) (CmdResult, error) {
			if len(args) >= 4 && args[0] == "go" && args[1] == "build" {
				for i := 0; i < len(args)-1; i++ {
					if args[i] == "-o" {
						if err := os.WriteFile(args[i+1], []byte("bin-"+filepath.Base(args[i+1])), 0o755); err != nil {
							return CmdResult{}, err
						}
					}
				}
			}
			if len(args) >= 2 && strings.HasSuffix(args[0], DrainProgram) && args[1] == "loop" {
				return CmdResult{Stdout: SchemaRollRecord + "\n"}, nil
			}
			return CmdResult{}, nil
		},
	}

	retirement := NewWatchRetirement(live, deps)
	defer retirement.Close()
	session, err := newRollSession(root, live, tip, true, store, retirement, deps)
	if err != nil {
		t.Fatal(err)
	}
	defer session.close()

	status, err := session.run(context.Background())
	if err != nil || status != 0 {
		t.Fatalf("session.run = (%d, %v), want (0, nil)", status, err)
	}
	if tested {
		t.Fatalf("expected after-merge verification to skip TestCommit")
	}

	wantPath := []string{
		"initialized",
		"store_checked",
		"checked_out",
		"verified",
		"built",
		"smoked",
		"loop_checked",
		"schema_staged",
		"rolled",
	}
	if got := transitionPath(session.transitions); !reflect.DeepEqual(got, wantPath) {
		t.Fatalf("transition path = %v, want %v", got, wantPath)
	}
	if session.transitions[2].Guard != "SkipVerification" {
		t.Fatalf("verify guard = %q, want SkipVerification", session.transitions[2].Guard)
	}
	if session.transitions[6].Guard != "NeedsSchemaRoll" {
		t.Fatalf("apply_install guard = %q, want NeedsSchemaRoll", session.transitions[6].Guard)
	}
	if session.transitions[7].Guard != "NoRestartRequested" {
		t.Fatalf("finalize_roll guard = %q, want NoRestartRequested", session.transitions[7].Guard)
	}
	if !pathExists(filepath.Join(work, WatchRetire)) {
		t.Fatalf("expected %s marker to be published for schema-roll", WatchRetire)
	}
}

func TestLifecycleSchemaRollSequentialRestartAndRefusal(t *testing.T) {
	_, root, live, store, tip := setupLifecycleFixture(t, true)
	var restarted []string
	deps := &Deps{
		Stdout: io.Discard,
		Stderr: io.Discard,
		Builds: func(string) (map[string]BuildFact, error) {
			return map[string]BuildFact{
				"drain": {Seq: 1, Role: "drain", Revision: "old"},
				"view":  {Seq: 1, Role: "view", Revision: "old"},
			}, nil
		},
		CleanCheckout: func(_, _, dest, _ string) error {
			return copyDir(root, dest)
		},
		TestCommit: func(_, _, _, _, _ string, _ map[string]BuildFact, _ []string) error {
			return nil
		},
		Run: func(args []string, _ RunOpts) (CmdResult, error) {
			if len(args) >= 4 && args[0] == "go" && args[1] == "build" {
				for i := 0; i < len(args)-1; i++ {
					if args[i] == "-o" {
						if err := os.WriteFile(args[i+1], []byte("bin-"+filepath.Base(args[i+1])), 0o755); err != nil {
							return CmdResult{}, err
						}
					}
				}
			}
			if len(args) >= 2 && strings.HasSuffix(args[0], DrainProgram) && args[1] == "loop" {
				return CmdResult{Stdout: SchemaRollRecord + "\n"}, nil
			}
			return CmdResult{}, nil
		},
		Restart: func(_, _, role string) string {
			restarted = append(restarted, role)
			return "refused"
		},
	}

	retirement := NewWatchRetirement(live, deps)
	defer retirement.Close()
	session, err := newRollSession(root, live, tip, false, store, retirement, deps)
	if err != nil {
		t.Fatal(err)
	}
	defer session.close()

	status, err := session.run(context.Background())
	if err != nil || status != 1 {
		t.Fatalf("session.run = (%d, %v), want (1, nil)", status, err)
	}

	// On schema-roll, drain refusal must not request view restart.
	if !reflect.DeepEqual(restarted, []string{"drain"}) {
		t.Fatalf("restarted = %v, want [drain]", restarted)
	}
	wantPath := []string{
		"initialized",
		"store_checked",
		"checked_out",
		"verified",
		"built",
		"smoked",
		"loop_checked",
		"schema_staged",
		"awaiting_restart",
		"failed",
	}
	if got := transitionPath(session.transitions); !reflect.DeepEqual(got, wantPath) {
		t.Fatalf("transition path = %v, want %v", got, wantPath)
	}
	last := session.transitions[len(session.transitions)-1]
	if last.Guard != "RestartReportFailed" || last.Effect != "FailRestartReport" {
		t.Fatalf("last transition = (%q, %q), want (RestartReportFailed, FailRestartReport)", last.Guard, last.Effect)
	}
}

func TestLifecycleFailureTransitionPreservesStep(t *testing.T) {
	t.Setenv("TILLR_ROLL_VERIFICATION", "verify-modules")
	_, root, live, store, tip := setupLifecycleFixture(t, true)
	deps := &Deps{
		Stdout: io.Discard,
		Stderr: io.Discard,
		Builds: func(string) (map[string]BuildFact, error) {
			return map[string]BuildFact{}, nil
		},
		CleanCheckout: func(_, _, dest, _ string) error {
			return copyDir(root, dest)
		},
		TestCommit: func(_, _, _, _, _ string, _ map[string]BuildFact, _ []string) error {
			return &RollFailedError{Step: "test tillr-roll", Cause: errors.New("boom"), Detail: "test failed"}
		},
	}

	retirement := NewWatchRetirement(live, deps)
	defer retirement.Close()
	session, err := newRollSession(root, live, tip, true, store, retirement, deps)
	if err != nil {
		t.Fatal(err)
	}
	defer session.close()

	status, err := session.run(context.Background())
	if status != 1 || err == nil {
		t.Fatalf("session.run = (%d, %v), want (1, error)", status, err)
	}
	var rf *RollFailedError
	if !errors.As(err, &rf) || rf.Step != "test tillr-roll" {
		t.Fatalf("err = %v, want RollFailedError at step test tillr-roll", err)
	}
	wantPath := []string{
		"initialized",
		"store_checked",
		"checked_out",
		"failed",
	}
	if got := transitionPath(session.transitions); !reflect.DeepEqual(got, wantPath) {
		t.Fatalf("transition path = %v, want %v", got, wantPath)
	}
	if session.failStep != "test tillr-roll" || session.failDetail != "test failed" {
		t.Fatalf("captured failure = (%q, %q), want (test tillr-roll, test failed)", session.failStep, session.failDetail)
	}
}

func TestLifecycleHeldStates(t *testing.T) {
	t.Parallel()
	if !StateFailed.IsHeld() {
		t.Fatal("StateFailed must be held")
	}
	if locks := StateFailed.HeldLocks(); locks != nil {
		t.Fatalf("StateFailed.HeldLocks() = %v, want nil", locks)
	}
	for _, st := range []State{StateInitialized, StateAwaitingRestart, StateRolled} {
		if st.IsHeld() {
			t.Fatalf("state %q must not be held", st)
		}
		if locks := st.HeldLocks(); locks != nil {
			t.Fatalf("state %q HeldLocks() = %v, want nil", st, locks)
		}
	}
}
