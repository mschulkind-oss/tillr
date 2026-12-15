package main

import (
	"errors"
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/record"
)

// TestScopeGlobFlagsCollectRepeatedGlobs pins the repeatable --scope-owns and --shared-path
// flags: each occurrence is kept in order, and a glob the scope grammar refuses fails the
// usage exit at parse time rather than landing against a scope that was never given.
func TestScopeGlobFlagsCollectRepeatedGlobs(t *testing.T) {
	fs := newFlagSet("pass")
	var owns, shared []string
	scopeGlobFlag(fs, "scope-owns", "owns", &owns)
	scopeGlobFlag(fs, "shared-path", "shared", &shared)
	if err := parseFlags(fs, []string{"--scope-owns", "pkg/a/**", "--scope-owns", "docs/", "--shared-path", "*.md"}); err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if want := []string{"pkg/a/**", "docs/"}; !slices.Equal(owns, want) {
		t.Fatalf("owns = %v, want %v", owns, want)
	}
	if want := []string{"*.md"}; !slices.Equal(shared, want) {
		t.Fatalf("shared = %v, want %v", shared, want)
	}
}

func TestScopeGlobFlagRefusesMalformedGlobs(t *testing.T) {
	for _, bad := range []string{"", "/abs/path", "./rel", "a/../b"} {
		fs := newFlagSet("pass")
		var owns []string
		scopeGlobFlag(fs, "scope-owns", "owns", &owns)
		err := parseFlags(fs, []string{"--scope-owns", bad})
		var exit *land.ExitError
		if err == nil || !errors.As(err, &exit) || exit.Code != record.ExitUsage {
			t.Fatalf("--scope-owns %q: err = %v, want a usage error", bad, err)
		}
		if len(owns) != 0 {
			t.Fatalf("--scope-owns %q was kept: %v", bad, owns)
		}
	}
}
