package roll

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestSkipTestsStillBuildsSmokesAndInstalls(t *testing.T) {
	_, root, live, store, tip := setupLifecycleFixture(t, false)
	var stderr bytes.Buffer
	var tested, smoked, built, checked bool
	deps := &Deps{
		Stdout:        io.Discard,
		Stderr:        &stderr,
		VerifyModules: true,
		SkipTests:     true,
		Builds: func(string) (map[string]BuildFact, error) {
			return map[string]BuildFact{}, nil
		},
		CleanCheckout: func(_, _, dest, _ string) error { return copyDir(root, dest) },
		TestCommit: func(_, _, _, _, _ string, _ map[string]BuildFact, _ []string) error {
			tested = true
			return nil
		},
		Run: func(args []string, _ RunOpts) (CmdResult, error) {
			if len(args) >= 4 && args[0] == "go" && args[1] == "build" {
				built = true
				for i := 0; i+1 < len(args); i++ {
					if args[i] == "-o" {
						if err := os.MkdirAll(filepath.Dir(args[i+1]), 0o755); err != nil {
							return CmdResult{}, err
						}
						if err := os.WriteFile(args[i+1], []byte("binary"), 0o755); err != nil {
							return CmdResult{}, err
						}
					}
				}
			}
			if len(args) == 2 && args[1] == "--help" {
				smoked = true
			}
			if len(args) >= 3 && args[1] == "loop" && args[2] == "--check" {
				checked = true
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
		t.Fatalf("session.run = (%d, %v)", status, err)
	}
	if tested {
		t.Fatal("module verification ran with --skip-tests")
	}
	if !built || !smoked || !checked {
		t.Fatalf("built=%v smoked=%v loop checked=%v; all must still run", built, smoked, checked)
	}
	if StampedCommit(live) != tip {
		t.Fatalf("installed commit = %q, want %q", StampedCommit(live), tip)
	}
	want := "tillr-roll: --skip-tests set; skipping module verification"
	if !bytes.Contains(stderr.Bytes(), []byte(want)) {
		t.Fatalf("stderr %q missing %q", stderr.String(), want)
	}
}
