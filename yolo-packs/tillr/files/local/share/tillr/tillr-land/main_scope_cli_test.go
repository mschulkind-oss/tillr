package main_test

import (
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

// TestPassCLIScopeOwnsLandsAndRefuses runs `pass` with --scope-owns and --shared-path: an
// in-scope candidate lands, a candidate outside every glob is refused as scope-violation with
// the trunk unmoved, and a malformed glob is a usage error before anything runs.
func TestPassCLIScopeOwnsLandsAndRefuses(t *testing.T) {
	f := newFixture(t)
	if _, code, out := f.land(t, "run-scope-in", "pass", "--scope-owns", "candidate.txt"); code != 0 {
		t.Fatalf("in-scope pass exited %d: %s", code, out)
	} else if got := decodeLanding(t, out); got.Payload.Result != "landed" {
		t.Fatalf("in-scope pass is %s/%s, want landed", got.Payload.Result, got.Payload.Reason)
	}

	shared := newFixture(t)
	if _, code, out := shared.land(t, "run-scope-shared", "pass", "--scope-owns", "pkg/**", "--shared-path", "candidate.txt"); code != 0 {
		t.Fatalf("shared-path pass exited %d: %s", code, out)
	}

	out := newFixture(t)
	_, code, body := out.land(t, "run-scope-out", "pass", "--scope-owns", "pkg/**")
	if code != record.ExitNegative {
		t.Fatalf("out-of-scope pass exited %d, want %d: %s", code, record.ExitNegative, body)
	}
	if got := decodeLanding(t, body); got.Payload.Result != "refused" || got.Payload.Reason != "scope-violation" {
		t.Fatalf("out-of-scope pass is %s/%s, want refused/scope-violation", got.Payload.Result, got.Payload.Reason)
	}
	if out.trunk(t) != out.baseSHA {
		t.Fatalf("the trunk moved on a scope refusal: %s", out.trunk(t))
	}

	bad := newFixture(t)
	if _, code, body := bad.land(t, "run-scope-glob", "pass", "--scope-owns", "/abs/**"); code != record.ExitUsage {
		t.Fatalf("invalid glob pass exited %d, want %d: %s", code, record.ExitUsage, body)
	}
}

// TestOneCLIScopeOwnsLandsAndRefuses is the `one` face of the same scope flags: in-scope
// lands, out-of-scope refuses as scope-violation, and an invalid glob exits 2.
func TestOneCLIScopeOwnsLandsAndRefuses(t *testing.T) {
	gate := gateScript(t)
	oneArgs := func(f fixture, run string, scope ...string) []string {
		args := []string{"one", "--store", filepath.Join(scratch(t, "store"), "state.db"), "--repo", f.dir,
			"--branch", "candidate", "--trunk", f.ref, "--item", "item_042", "--run", run,
			"--gate", gate, "--now", "2026-11-10T00:00:00Z"}
		return append(args, scope...)
	}

	in := newFixture(t)
	if code, out := run(t, oneArgs(in, "run-one-in", "--scope-owns", "candidate.txt")...); code != 0 {
		t.Fatalf("in-scope one exited %d: %s", code, out)
	}

	out := newFixture(t)
	code, body := run(t, oneArgs(out, "run-one-out", "--scope-owns", "pkg/**", "--shared-path", "docs/*.md")...)
	if code != record.ExitNegative {
		t.Fatalf("out-of-scope one exited %d, want %d: %s", code, record.ExitNegative, body)
	}
	if got := decodeLanding(t, body); got.Payload.Result != "refused" || got.Payload.Reason != "scope-violation" {
		t.Fatalf("out-of-scope one is %s/%s, want refused/scope-violation", got.Payload.Result, got.Payload.Reason)
	}
	if out.trunk(t) != out.baseSHA {
		t.Fatalf("the trunk moved on a scope refusal: %s", out.trunk(t))
	}

	bad := newFixture(t)
	if code, body := run(t, oneArgs(bad, "run-one-glob", "--shared-path", "./docs/*.md")...); code != record.ExitUsage {
		t.Fatalf("invalid glob one exited %d, want %d: %s", code, record.ExitUsage, body)
	}
}
