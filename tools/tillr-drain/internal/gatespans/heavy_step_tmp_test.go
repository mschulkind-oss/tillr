package gatespans

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func heavyStepTmpRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("TILLR_EPHEMERAL_DIR", root)
	t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "0")
	t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "0")
	return root
}

func TestHeavyStepUsesAndCleansStepTmpOnPassFailAndCancel(t *testing.T) {
	root := heavyStepTmpRoot(t)
	runCase := func(t *testing.T, mode string) {
		t.Helper()
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "tools", "gate", "checks"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "tools", "gate", "checks", "unit.json"), []byte(`{"id":"unit","label":"unit","scope":"tree","tier":"heavy","command":["true"]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{
			{"init", "-q"},
			{"config", "user.name", "Test"},
			{"config", "user.email", "test@example.invalid"},
			{"commit", "--allow-empty", "-q", "-m", "init"},
		} {
			if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		laneRoot := t.TempDir()
		verdictJSON := `{"kind":"gate.verdict","payload":{"checks":[{"check_id":"unit","result":"pass"}]}}`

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
printf '%%s\n' %q
exit 0
`, seenEnvPath, verdictJSON)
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
			GateProgram: script,
			LaneRoot:    laneRoot,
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

		_, err := JudgeHeavy(ctx, cfg, dir, "unit")
		switch mode {
		case "pass":
			if err != nil {
				t.Fatalf("JudgeHeavy pass: %v", err)
			}
		case "fail":
			if err == nil {
				t.Fatal("JudgeHeavy fail: expected error, got nil")
			}
		case "cancel":
			if err == nil {
				t.Fatal("JudgeHeavy cancel: expected error, got nil")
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
		if filepath.Dir(stepTmp) != root || !strings.HasPrefix(filepath.Base(stepTmp), "th-") {
			t.Fatalf("TMPDIR = %q, want th-* under %q", stepTmp, root)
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

	for i := 0; i < 2; i++ {
		for _, mode := range []string{"pass", "fail", "cancel"} {
			t.Run(fmt.Sprintf("%s-%d", mode, i), func(t *testing.T) {
				runCase(t, mode)
				if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
					t.Fatalf("heavy scratch after %s: %v (%v)", mode, entries, err)
				}
				if runtime.GOOS == "linux" {
					fds, err := os.ReadDir("/proc/self/fd")
					if err != nil {
						t.Fatal(err)
					}
					for _, fd := range fds {
						target, _ := os.Readlink(filepath.Join("/proc/self/fd", fd.Name()))
						if strings.HasPrefix(target, root+string(os.PathSeparator)) {
							t.Errorf("heavy scratch FD %s still open after %s: %s", fd.Name(), mode, target)
						}
					}
				}
			})
		}
	}
}

func TestHeavyStepPreservesBoundedArtifactsOnlyOnFailure(t *testing.T) {
	heavyStepTmpRoot(t)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "tools", "gate", "checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tools", "gate", "checks", "unit.json"), []byte(`{"id":"unit","label":"unit","scope":"tree","tier":"heavy","command":["true"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.invalid"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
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
	for _, args := range [][]string{
		{"add", "."},
		{"commit", "-q", "-m", "init"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	passLane := t.TempDir()
	passScript := filepath.Join(dir, "pass.sh")
	if err := os.WriteFile(passScript, []byte(`#!/bin/sh
set -eu
printf 'ok\n' > "$TMPDIR/diag.log"
printf '{"kind":"gate.verdict","payload":{"checks":[{"check_id":"unit","result":"pass"}]}}\n'
exit 0
`), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := JudgeHeavy(context.WithValue(t.Context(), HeavyUnownedKey{}, true), HeavyJudgeConfig{
		GateProgram: passScript,
		LaneRoot:    passLane,
	}, dir, "unit"); err != nil {
		t.Fatalf("JudgeHeavy pass: %v", err)
	}
	var passArt []string
	_ = filepath.Walk(passLane, func(p string, info os.FileInfo, walkErr error) error {
		if walkErr == nil && info.IsDir() && strings.HasPrefix(filepath.Base(p), "th-artifacts") {
			passArt = append(passArt, p)
		}
		return nil
	})
	if len(passArt) != 0 {
		t.Fatalf("passing heavy step created artifacts dirs: %v", passArt)
	}

	failLane := t.TempDir()
	failScript := filepath.Join(dir, "fail.sh")
	if err := os.WriteFile(failScript, []byte(`#!/bin/sh
set -eu
mkdir -p "$TMPDIR/go-build99" "$TMPDIR/sub"
printf 'skip\n' > "$TMPDIR/go-build99/cache.txt"
printf 'heavy detail\n' > "$TMPDIR/sub/diag.log"
dd if=/dev/zero bs=1048576 count=17 2>/dev/null | tr '\0' 'B' > "$TMPDIR/sub/big.log"
exit 3
`), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := JudgeHeavy(context.WithValue(t.Context(), HeavyUnownedKey{}, true), HeavyJudgeConfig{
		GateProgram: failScript,
		LaneRoot:    failLane,
	}, dir, "unit"); err == nil {
		t.Fatal("expected error from failing heavy step")
	}
	var artDir string
	_ = filepath.Walk(failLane, func(p string, info os.FileInfo, walkErr error) error {
		if walkErr == nil && info.IsDir() && strings.HasPrefix(filepath.Base(p), "th-artifacts") {
			artDir = p
		}
		return nil
	})
	if artDir == "" {
		t.Fatal("expected -artifacts dir under failLane")
	}
	if _, err := os.Stat(filepath.Join(artDir, "go-build99")); !os.IsNotExist(err) {
		t.Fatalf("go-build99 should not be preserved, stat err=%v", err)
	}
	if data, err := os.ReadFile(filepath.Join(artDir, "sub", "diag.log")); err != nil || strings.TrimSpace(string(data)) != "heavy detail" {
		t.Fatalf("diag.log = %q (err=%v), want heavy detail", string(data), err)
	}
	var total int64
	if err := filepath.Walk(artDir, func(_ string, info os.FileInfo, walkErr error) error {
		if walkErr == nil && !info.IsDir() {
			total += info.Size()
		}
		return walkErr
	}); err != nil {
		t.Fatalf("walk artifacts: %v", err)
	}
	if total == 0 || total > MaxHeavyArtifactsBytes {
		t.Fatalf("preserved bytes = %d, want in (0, %d]", total, MaxHeavyArtifactsBytes)
	}
}
