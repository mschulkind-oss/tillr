package scenario_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/siblings"
)

// TestWrapLandWithBarrierResolvesWrappedLand proves that a tillr-loop taken
// from the wrapped bin directory resolves its tillr-land sibling to the wrapper,
// not to the unwrapped binary beside the source.
func TestWrapLandWithBarrierResolvesWrappedLand(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	for _, name := range []string{"tillr-loop", "tillr-land"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dst := wrapLandWithBarrier(t, src, "land-first")
	got, err := siblings.Resolve("", filepath.Join(dst, "tillr-loop"), "tillr-land", func(string) (string, error) {
		return "", errors.New("lookPath must not be consulted")
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dst, "tillr-land"); got != want {
		t.Fatalf("tillr-loop resolved tillr-land to %s, want wrapper %s", got, want)
	}
	body, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "land-first") {
		t.Fatalf("resolved tillr-land is not the barrier wrapper:\n%s", body)
	}
}
