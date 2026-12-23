package main

import (
	"io"
	"testing"

	"github.com/mschulkind-oss/tillr-roll/roll"
)

func TestVerifyModulesFlagRunsModuleVerification(t *testing.T) {
	t.Setenv("YOLO_DURABLE_DIR", t.TempDir())
	t.Setenv("TILLR_ROLL_VERIFICATION", "after-merge")
	root := t.TempDir()
	const tip = "0123456789abcdef0123456789abcdef01234567"
	var failedStep string
	deps := &roll.Deps{
		Stdout: io.Discard,
		Stderr: io.Discard,
		Git: func(dir string, args ...string) (string, error) {
			if dir == "" {
				return root, nil
			}
			return tip, nil
		},
		Builds:        func(string) (map[string]roll.BuildFact, error) { return nil, nil },
		CleanCheckout: func(_, _, _, _ string) error { return nil },
		TestCommit: func(_, _, _, gotTip, _ string, _ map[string]roll.BuildFact, _ []string) error {
			if gotTip != tip {
				t.Fatalf("verification tip = %q, want %q", gotTip, tip)
			}
			return &roll.RollFailedError{Step: "verify modules", Detail: "test failure"}
		},
		RecordFailure: func(_, _, step, _ string) { failedStep = step },
	}
	if status := runMain([]string{"--no-request", "--verify-modules"}, deps); status != 1 || failedStep != "verify modules" {
		t.Fatalf("status=%d failedStep=%q, want status=1 and module verification failure", status, failedStep)
	}
}

func TestExecuteRequiresDurableDir(t *testing.T) {
	t.Setenv("YOLO_DURABLE_DIR", "")
	deps := &roll.Deps{
		Git: func(dir string, args ...string) (string, error) {
			return t.TempDir(), nil
		},
	}
	status, err := execute(false, "", deps)
	if err == nil || status != 1 {
		t.Fatalf("expected error for missing YOLO_DURABLE_DIR, got status=%d err=%v", status, err)
	}
}
