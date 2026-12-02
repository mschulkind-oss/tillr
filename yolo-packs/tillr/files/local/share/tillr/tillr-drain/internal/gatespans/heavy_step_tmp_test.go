package gatespans

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestHeavyStepUsesAndCleansStepTmpOnPassFailAndCancel(t *testing.T) {
	t.Parallel()
	runCase := func(t *testing.T, mode string) {
		t.Helper()
		dir := t.TempDir()
		laneRoot := t.TempDir()
		spansDir := filepath.Join(dir, ".tillr")
		if err := os.MkdirAll(spansDir, 0o755); err != nil {
			t.Fatal(err)
		}
		spans := GateSpansFile{
			CheckSpans: []GateSpan{{CheckID: "unit", Kind: "script", Label: "unit", Status: "PASS", AttributesJSON: `{}`}},
		}
		rawSpans, err := json.Marshal(spans)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(spansDir, "gate-spans.json"), rawSpans, 0o644); err != nil {
			t.Fatal(err)
		}

		seenEnvPath := filepath.Join(dir, "seen-env")
		readyPath := filepath.Join(dir, "ready")
		script := filepath.Join(dir, "step.sh")
		var body string
		switch mode {
		case "pass":
			body = fmt.Sprintf(`#!/bin/sh
set -eu
printf '%%s\n%%s\n%%s\n%%s' "$TMPDIR" "$GOTMPDIR" "$TILLR_NOTIFY_DIR" "$NODE_DISABLE_COMPILE_CACHE" > %q
printf 'scratch\n' > "$TMPDIR/work.txt"
cp %q "$TILLR_GATE_SPANS_OUT"
exit 0
`, seenEnvPath, filepath.Join(spansDir, "gate-spans.json"))
		case "fail":
			body = fmt.Sprintf(`#!/bin/sh
set -eu
printf '%%s\n%%s\n%%s\n%%s' "$TMPDIR" "$GOTMPDIR" "$TILLR_NOTIFY_DIR" "$NODE_DISABLE_COMPILE_CACHE" > %q
printf 'scratch\n' > "$TMPDIR/work.txt"
exit 3
`, seenEnvPath)
		case "cancel":
			body = fmt.Sprintf(`#!/bin/sh
set -eu
printf '%%s\n%%s\n%%s\n%%s' "$TMPDIR" "$GOTMPDIR" "$TILLR_NOTIFY_DIR" "$NODE_DISABLE_COMPILE_CACHE" > %q
printf 'scratch\n' > "$TMPDIR/work.txt"
: > %q
while true; do sleep 1; done
`, seenEnvPath, readyPath)
		}
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}

		cfg := HeavyJudgeConfig{
			HeavyLegacyProgram: script,
			LaneRoot:           laneRoot,
		}
		ctx := context.WithValue(t.Context(), HeavyUnownedKey{}, true)
		var cancel context.CancelFunc
		if mode == "cancel" {
			if err := syscall.Mkfifo(readyPath, 0o600); err != nil {
				t.Fatalf("mkfifo: %v", err)
			}
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
			go func() {
				if f, err := os.Open(readyPath); err == nil {
					_ = f.Close()
					cancel()
				}
			}()
		}

		_, err = RunHeavyLegacy(ctx, cfg, dir, "")
		switch mode {
		case "pass":
			if err != nil {
				t.Fatalf("RunHeavyLegacy pass: %v", err)
			}
		case "fail":
			if err == nil {
				t.Fatal("RunHeavyLegacy fail: expected error, got nil")
			}
		case "cancel":
			if err == nil {
				t.Fatal("RunHeavyLegacy cancel: expected error, got nil")
			}
		}

		rawSeen, err := os.ReadFile(seenEnvPath)
		if err != nil {
			t.Fatalf("reading seen-env: %v", err)
		}
		lines := strings.Split(string(rawSeen), "\n")
		if len(lines) != 4 {
			t.Fatalf("seen-env = %q, want 4 lines", string(rawSeen))
		}
		stepTmp, gotTmp, notifyDir, nodeDisable := lines[0], lines[1], lines[2], lines[3]
		if !strings.HasPrefix(stepTmp, "/tmp/th-") {
			t.Fatalf("TMPDIR = %q, want /tmp/th-*", stepTmp)
		}
		if gotTmp != stepTmp {
			t.Fatalf("GOTMPDIR = %q, want %q", gotTmp, stepTmp)
		}
		if notifyDir != filepath.Join(stepTmp, "n") {
			t.Fatalf("TILLR_NOTIFY_DIR = %q, want %q", notifyDir, filepath.Join(stepTmp, "n"))
		}
		if nodeDisable != "1" {
			t.Fatalf("NODE_DISABLE_COMPILE_CACHE = %q, want 1", nodeDisable)
		}
		if _, err := os.Stat(stepTmp); !os.IsNotExist(err) {
			t.Fatalf("step tmp %q still exists after %s (stat err=%v)", stepTmp, mode, err)
		}
	}

	t.Run("pass", func(t *testing.T) { runCase(t, "pass") })
	t.Run("fail", func(t *testing.T) { runCase(t, "fail") })
	t.Run("cancel", func(t *testing.T) { runCase(t, "cancel") })
}
