package main

import (
	"testing"
	"time"
)

func TestLoopDefaultNodeTimeoutFlagRejectsNegative(t *testing.T) {
	code := dispatch([]string{"loop", "--check", "--root", t.TempDir(), "--default-node-timeout", "-1s"})
	if code == 0 {
		t.Fatalf("dispatch(loop --check --default-node-timeout -1s) = 0, want non-zero")
	}
}

func TestValidateDefaultNodeTimeoutRefusesZeroAndNegative(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Second} {
		if err := validateDefaultNodeTimeout(d); err == nil {
			t.Fatalf("validateDefaultNodeTimeout(%v) = nil, want refusal: zero must not fall back to the default", d)
		}
	}
	if err := validateDefaultNodeTimeout(90 * time.Minute); err != nil {
		t.Fatalf("validateDefaultNodeTimeout(90m) = %v, want nil: an explicit positive timeout is honored", err)
	}
}
