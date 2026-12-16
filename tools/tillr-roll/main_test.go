package main

import (
	"testing"

	"github.com/mschulkind-oss/tillr-roll/roll"
)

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
