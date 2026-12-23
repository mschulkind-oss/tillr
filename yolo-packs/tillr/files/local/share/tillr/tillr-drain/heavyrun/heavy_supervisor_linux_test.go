package heavyrun

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestRunOwnedHeavyReportsUnacknowledgedCleanup(t *testing.T) {
	for _, tc := range []struct {
		name, sabotage, markerState, cleanupError string
	}{
		{"marker exists", `mv "$1" "$1.saved" && mkdir "$1" && mv "$1.saved" "$1/marker"`, "marker still exists", "directory not empty"},
		{"marker stat fails", `mv "$2" "$2.saved" && ln -s "$2" "$2"`, "marker stat error:", "too many levels of symbolic links"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			checkout := filepath.Join(dir, "checkout")
			guardDir := filepath.Join(dir, strings.Repeat("a", 200), strings.Repeat("b", 200), strings.Repeat("c", 200), "guard\n dir")
			for _, path := range []string{checkout, guardDir} {
				if err := os.MkdirAll(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			guard := filepath.Join(guardDir, HeavyCleanupGuard)
			lock, err := os.Open(os.DevNull)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			owner, life, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close()
			defer life.Close()

			ctx := context.WithValue(t.Context(), HeavyOwnershipKey{}, HeavyOwnership{Lock: lock, Owner: owner, Guard: guard})
			cmd := exec.CommandContext(ctx, "sh", "-c", "printf 'judge stderr\n' >&2; "+tc.sabotage, "sh", guard, guardDir)
			cmd.Dir = checkout
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			err = RunOwnedHeavy(ctx, cmd, "legacy")
			if !CleanupLost(err) {
				t.Fatalf("expected fail-closed cleanup, got %v (stderr: %s)", err, &stderr)
			}
			if cmd.ProcessState.ExitCode() != 4 {
				t.Fatalf("unexpected supervisor exit: %v", cmd.ProcessState)
			}
			const prefix = "judge stderr\nheavy cleanup acknowledgement:"
			if !strings.HasPrefix(stderr.String(), prefix) || !strings.Contains(stderr.String(), tc.cleanupError) {
				t.Fatalf("stderr not forwarded or missing acknowledgement failure: %q", stderr.String())
			}
			detail := err.Error()
			for _, want := range []string{"cleanup not acknowledged; checkout retained", tc.markerState, "exit status 4", strconv.Quote(guard)} {
				if !strings.Contains(detail, want) {
					t.Errorf("fault detail missing %q: %q", want, detail)
				}
			}
			raw := strings.TrimPrefix(stderr.String(), "judge stderr\n")
			if len(raw) <= 512 {
				t.Fatalf("fixture cleanup stderr was too short to test truncation: %q", raw)
			}
			wantTail := strings.Join(strings.Fields(raw[len(raw)-512:]), " ")
			if !strings.Contains(detail, "cleanup stderr tail: "+strconv.Quote(wantTail)+";") || strings.ContainsAny(detail, "\r\n") {
				t.Errorf("expected bounded single-line cleanup stderr tail, got %q", detail)
			}
			retainedMarker := filepath.Join(guard, "marker")
			if tc.name == "marker stat fails" {
				retainedMarker = filepath.Join(guardDir+".saved", filepath.Base(guard))
				_, statErr := os.Stat(guard)
				if statErr == nil || os.IsNotExist(statErr) || !strings.Contains(statErr.Error(), tc.cleanupError) {
					t.Fatalf("expected a non-ENOENT marker stat failure, got %v", statErr)
				}
				if !strings.Contains(detail, "marker stat error: "+strconv.Quote(statErr.Error())) {
					t.Errorf("fault detail did not include the marker stat error: %q", detail)
				}
			}
			for _, path := range []string{checkout, retainedMarker} {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("cleanup did not retain %q: %v", path, err)
				}
			}
		})
	}
}
