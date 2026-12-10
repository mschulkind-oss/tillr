package goflags

import (
	"slices"
	"strings"
	"testing"
)

func TestEnsureTrimpathMap(t *testing.T) {
	t.Run("adds trimpath when unset", func(t *testing.T) {
		env := map[string]string{}
		EnsureTrimpathMap(env)
		if env["GOFLAGS"] != "-trimpath" {
			t.Fatalf("GOFLAGS = %q, want -trimpath", env["GOFLAGS"])
		}
	})

	t.Run("preserves existing flags and appends trimpath", func(t *testing.T) {
		env := map[string]string{"GOFLAGS": "-mod=mod -tags=foo"}
		EnsureTrimpathMap(env)
		if env["GOFLAGS"] != "-mod=mod -tags=foo -trimpath" {
			t.Fatalf("GOFLAGS = %q", env["GOFLAGS"])
		}
	})

	t.Run("does not duplicate existing trimpath", func(t *testing.T) {
		for _, initial := range []string{"-trimpath", "-mod=mod -trimpath", "-trimpath=true"} {
			env := map[string]string{"GOFLAGS": initial}
			EnsureTrimpathMap(env)
			if env["GOFLAGS"] != initial {
				t.Fatalf("initial %q became %q", initial, env["GOFLAGS"])
			}
		}
	})

	t.Run("respects explicit trimpath=false in GOFLAGS", func(t *testing.T) {
		env := map[string]string{"GOFLAGS": "-mod=mod -trimpath=false"}
		if TrimpathEnabled(env) {
			t.Fatal("expected TrimpathEnabled=false for -trimpath=false")
		}
		EnsureTrimpathMap(env)
		if env["GOFLAGS"] != "-mod=mod -trimpath=false" {
			t.Fatalf("GOFLAGS = %q, want unchanged", env["GOFLAGS"])
		}
	})

	t.Run("respects TILLR_GATE_TRIMPATH opt-out values", func(t *testing.T) {
		for _, val := range []string{"0", "false", "FALSE", "off", "no"} {
			env := map[string]string{TrimpathEnv: val}
			if TrimpathEnabled(env) {
				t.Fatalf("expected TrimpathEnabled=false for %s=%q", TrimpathEnv, val)
			}
			EnsureTrimpathMap(env)
			if _, ok := env["GOFLAGS"]; ok {
				t.Fatalf("expected GOFLAGS unset when %s=%q, got %q", TrimpathEnv, val, env["GOFLAGS"])
			}
		}
	})
}

func TestEnsureTrimpathSlice(t *testing.T) {
	base := []string{"PATH=/usr/bin", "GOFLAGS=-mod=mod"}
	got := EnsureTrimpathSlice(base)
	if !slices.Contains(got, "GOFLAGS=-mod=mod -trimpath") {
		t.Fatalf("got %v, want GOFLAGS=-mod=mod -trimpath", got)
	}
	if !slices.Contains(base, "GOFLAGS=-mod=mod") {
		t.Fatalf("mutated input slice: %v", base)
	}

	optedOut := EnsureTrimpathSlice([]string{"PATH=/usr/bin", TrimpathEnv + "=0"})
	for _, entry := range optedOut {
		if strings.HasPrefix(entry, "GOFLAGS=") {
			t.Fatalf("unexpected GOFLAGS when opted out: %v", optedOut)
		}
	}
}
