package main

import (
	"testing"
)

func TestLoopDefaultNodeTimeoutFlagRejectsNegative(t *testing.T) {
	code := dispatch([]string{"loop", "--check", "--root", t.TempDir(), "--default-node-timeout", "-1s"})
	if code == 0 {
		t.Fatalf("dispatch(loop --check --default-node-timeout -1s) = 0, want non-zero")
	}
}
