package main_test

import (
	"strings"
	"testing"
)

func TestLoopDefaultNodeTimeoutFlagRejectsExplicitZero(t *testing.T) {
	code, out := invoke(t, "loop", "--check", "--root", t.TempDir(), "--default-node-timeout", "0")
	if code == 0 {
		t.Fatalf("loop --default-node-timeout 0 exit 0, want refusal:\n%s", out)
	}
	for _, want := range []string{"--default-node-timeout must be a positive duration", "omit the flag"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("loop --default-node-timeout 0 output missing %q:\n%s", want, out)
		}
	}
}
