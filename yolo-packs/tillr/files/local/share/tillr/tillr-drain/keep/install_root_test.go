package keep

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResolveDrainExecutable(t *testing.T) {
	t.Setenv("TILLR_LAUNCHER", "/custom/launcher/tillr-drain")
	if got := resolveDrainExecutable(""); got != "/custom/launcher/tillr-drain" {
		t.Fatalf("resolveDrainExecutable(\"\") = %q, want /custom/launcher/tillr-drain", got)
	}

	t.Setenv("TILLR_LAUNCHER", "/custom/programs/tillr-drain/run")
	if got := resolveDrainExecutable(""); got != "/custom/programs/tillr-drain/run" {
		t.Fatalf("resolveDrainExecutable(\"\") = %q, want /custom/programs/tillr-drain/run", got)
	}

	// When TILLR_LAUNCHER names the umbrella `tillr` launcher (as happens under
	// `tillr drain keep`), resolveDrainExecutable must not re-exec `tillr` with `loop`.
	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tillrLauncher := filepath.Join(binDir, "tillr")
	if err := os.WriteFile(tillrLauncher, []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_LAUNCHER", tillrLauncher)
	t.Setenv("PATH", "")
	if got := resolveDrainExecutable(""); got != "tillr-drain" {
		t.Fatalf("resolveDrainExecutable(\"\") with tillr launcher and no sibling = %q, want tillr-drain", got)
	}

	// With a sibling `tillr-drain` launcher next to `tillr`, resolveDrainExecutable picks it.
	drainLauncher := filepath.Join(binDir, "tillr-drain")
	if err := os.WriteFile(drainLauncher, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveDrainExecutable(""); got != drainLauncher {
		t.Fatalf("resolveDrainExecutable(\"\") with sibling drain launcher = %q, want %q", got, drainLauncher)
	}

	// With a pack programs/<name>/run layout, sibling tillr-drain/run is picked.
	progTillr := filepath.Join(tmp, "programs", "tillr", "run")
	progDrain := filepath.Join(tmp, "programs", "tillr-drain", "run")
	if err := os.MkdirAll(filepath.Dir(progTillr), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(progDrain), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(progTillr, []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(progDrain, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_LAUNCHER", progTillr)
	if got := resolveDrainExecutable(""); got != progDrain {
		t.Fatalf("resolveDrainExecutable(\"\") with sibling programs/tillr-drain/run = %q, want %q", got, progDrain)
	}

	// Inside a go test binary (basename keep.test, not matching drainNameRE),
	// resolveDrainExecutable falls back to "tillr-drain".
	t.Setenv("TILLR_LAUNCHER", "")
	if got := resolveDrainExecutable(""); got != "tillr-drain" {
		t.Fatalf("resolveDrainExecutable(\"\") = %q, want tillr-drain", got)
	}
}

func TestResolveDrainExecutableSelfRolling(t *testing.T) {
	tmp := t.TempDir()
	durableDir := filepath.Join(tmp, "durable")
	liveBinDir := filepath.Join(durableDir, "bin")
	if err := os.MkdirAll(liveBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	liveDrain := filepath.Join(liveBinDir, "tillr-drain")
	if err := os.WriteFile(liveDrain, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	packDir := filepath.Join(tmp, "pack")
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		t.Fatal(err)
	}
	packTillr := filepath.Join(packDir, "tillr")
	packDrain := filepath.Join(packDir, "tillr-drain")
	if err := os.WriteFile(packTillr, []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(packDrain, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("YOLO_DURABLE_DIR", durableDir)
	t.Setenv("TILLR_LAUNCHER", packTillr)

	// Non-self-rolling repo preserves TILLR_LAUNCHER even when liveDrain exists.
	nonSelfRollRepo := filepath.Join(tmp, "consumer-repo")
	if err := os.MkdirAll(nonSelfRollRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nonSelfRollRepo, ".tillr.toml"), []byte("[trunk]\nbranch = \"main\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := resolveDrainExecutable(nonSelfRollRepo); got != packDrain {
		t.Fatalf("non-self-rolling repo: resolveDrainExecutable() = %q, want %q", got, packDrain)
	}

	// Self-rolling repo via tools/tillr-roll/go.mod prefers liveDrain over pack TILLR_LAUNCHER.
	selfRollRepo := filepath.Join(tmp, "self-roll-repo")
	if err := os.MkdirAll(filepath.Join(selfRollRepo, "tools", "tillr-roll"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(selfRollRepo, "tools", "tillr-roll", "go.mod"), []byte("module example.com/tillr-roll\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := resolveDrainExecutable(selfRollRepo); got != liveDrain {
		t.Fatalf("self-rolling repo (go.mod): resolveDrainExecutable() = %q, want %q", got, liveDrain)
	}

	// Self-rolling repo via configured [roll] command also prefers liveDrain.
	rollCfgRepo := filepath.Join(tmp, "roll-cfg-repo")
	if err := os.MkdirAll(rollCfgRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rollCfgRepo, ".tillr.toml"), []byte("[roll]\ncommand = \"./roll.sh\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := resolveDrainExecutable(rollCfgRepo); got != liveDrain {
		t.Fatalf("self-rolling repo ([roll] command): resolveDrainExecutable() = %q, want %q", got, liveDrain)
	}

	// Non-executable liveDrain falls back to TILLR_LAUNCHER.
	if err := os.Chmod(liveDrain, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := resolveDrainExecutable(selfRollRepo); got != packDrain {
		t.Fatalf("non-executable liveDrain: resolveDrainExecutable() = %q, want %q", got, packDrain)
	}

	// Missing liveDrain falls back to TILLR_LAUNCHER.
	if err := os.Remove(liveDrain); err != nil {
		t.Fatal(err)
	}
	if got := resolveDrainExecutable(selfRollRepo); got != packDrain {
		t.Fatalf("missing liveDrain: resolveDrainExecutable() = %q, want %q", got, packDrain)
	}
}

func TestKeeperSelfRollingRepoPrefersLiveBinAndStripsPackEnv(t *testing.T) {
	tmp := t.TempDir()
	durableDir := filepath.Join(tmp, "durable")
	liveBinDir := filepath.Join(durableDir, "bin")
	if err := os.MkdirAll(liveBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	packDir := filepath.Join(tmp, "pack")
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		t.Fatal(err)
	}

	workRoot := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(filepath.Join(workRoot, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workRoot, "tools", "tillr-roll"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workRoot, "tools", "tillr-roll", "go.mod"), []byte("module example.com/tillr-roll\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workRoot, ".tillr.toml"), []byte("[trunk]\nbranch = \"main\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	packInvoked := filepath.Join(tmp, "pack-invoked.txt")
	packTillr := filepath.Join(packDir, "tillr")
	packDrain := filepath.Join(packDir, "tillr-drain")
	if err := os.WriteFile(packTillr, []byte("#!/bin/sh\ntouch \""+packInvoked+"\"\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(packDrain, []byte("#!/bin/sh\ntouch \""+packInvoked+"\"\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	childLog := filepath.Join(tmp, "live-child.txt")
	liveDrain := filepath.Join(liveBinDir, "tillr-drain")
	liveScript := `#!/bin/sh
{
  printf 'ARG1=%s\n' "$1"
  printf 'PATH=%s\n' "$PATH"
  printf 'TILLR_LAUNCHER=%s\n' "${TILLR_LAUNCHER-__UNSET__}"
  printf 'TILLR_INSTALL_ROOT=%s\n' "${TILLR_INSTALL_ROOT-__UNSET__}"
} > "` + childLog + `.tmp"
mv "` + childLog + `.tmp" "` + childLog + `"
exec sleep 5
`
	if err := os.WriteFile(liveDrain, []byte(liveScript), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("YOLO_DURABLE_DIR", durableDir)
	t.Setenv("TILLR_LAUNCHER", packTillr)
	t.Setenv("TILLR_INSTALL_ROOT", "/pack/install/root")
	t.Setenv("PATH", packDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var out, errBuf bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- Run([]string{"--root", workRoot}, &out, &errBuf)
	}()

	deadline := time.Now().Add(hangGuard)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(childLog); err == nil {
			break
		}
		select {
		case code := <-done:
			t.Fatalf("keep.Run exited %d before %s appeared: stderr=%s stdout=%s", code, childLog, errBuf.String(), out.String())
		case <-time.After(50 * time.Millisecond):
		}
	}

	var stopOut, stopErr bytes.Buffer
	_ = Run([]string{"--root", workRoot, "--stop"}, &stopOut, &stopErr)

	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("keep.Run exited %d: stderr=%s stdout=%s", code, errBuf.String(), out.String())
		}
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for keeper to stop")
	}

	if _, err := os.Stat(packInvoked); err == nil {
		t.Fatalf("keeper invoked pack binary instead of %s", liveDrain)
	}
	gotRaw, err := os.ReadFile(childLog)
	if err != nil {
		t.Fatalf("read child log: %v (stdout=%s stderr=%s)", err, out.String(), errBuf.String())
	}
	got := string(gotRaw)
	if !strings.Contains(got, "ARG1=loop\n") {
		t.Fatalf("expected ARG1=loop in child log, got:\n%s", got)
	}
	if !strings.Contains(got, "PATH="+liveBinDir+string(os.PathListSeparator)) {
		t.Fatalf("expected PATH to start with %s%s, got:\n%s", liveBinDir, string(os.PathListSeparator), got)
	}
	if !strings.Contains(got, "TILLR_LAUNCHER=__UNSET__\n") {
		t.Fatalf("expected TILLR_LAUNCHER to be stripped, got:\n%s", got)
	}
	if !strings.Contains(got, "TILLR_INSTALL_ROOT=__UNSET__\n") {
		t.Fatalf("expected TILLR_INSTALL_ROOT to be stripped, got:\n%s", got)
	}
}

func TestKeeperWithTillrLauncherStartsDrainLoopNotTillr(t *testing.T) {
	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	workRoot := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(filepath.Join(workRoot, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workRoot, ".tillr.toml"), []byte("[trunk]\nbranch = \"main\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	tillrLog := filepath.Join(tmp, "tillr-invoked.txt")
	tillrLauncher := filepath.Join(binDir, "tillr")
	if err := os.WriteFile(tillrLauncher, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" > \""+tillrLog+"\"\necho 'tillr: \"loop\" is not a tillr noun' >&2\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	drainArgsLog := filepath.Join(tmp, "drain-args.txt")
	drainLauncher := filepath.Join(binDir, "tillr-drain")
	if err := os.WriteFile(drainLauncher, []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" > \""+drainArgsLog+".tmp\"\nmv \""+drainArgsLog+".tmp\" \""+drainArgsLog+"\"\nexec sleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TILLR_LAUNCHER", tillrLauncher)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var out, errBuf bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- Run([]string{"--root", workRoot}, &out, &errBuf)
	}()

	deadline := time.Now().Add(hangGuard)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(drainArgsLog); err == nil {
			break
		}
		select {
		case code := <-done:
			t.Fatalf("keep.Run exited %d before %s appeared: stderr=%s stdout=%s", code, drainArgsLog, errBuf.String(), out.String())
		case <-time.After(50 * time.Millisecond):
		}
	}

	var stopOut, stopErr bytes.Buffer
	_ = Run([]string{"--root", workRoot, "--stop"}, &stopOut, &stopErr)

	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("keep.Run exited %d: stderr=%s stdout=%s", code, errBuf.String(), out.String())
		}
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for keeper to stop")
	}

	if _, err := os.Stat(tillrLog); err == nil {
		t.Fatalf("keeper invoked tillr instead of tillr-drain")
	}
	gotArg, err := os.ReadFile(drainArgsLog)
	if err != nil {
		t.Fatalf("read drain args log: %v (stdout=%s stderr=%s)", err, out.String(), errBuf.String())
	}
	if strings.TrimSpace(string(gotArg)) != "loop" {
		t.Fatalf("tillr-drain first arg = %q, want %q", strings.TrimSpace(string(gotArg)), "loop")
	}
}

func TestKeeperPropagatesInstallRootToLoopAndGateAdapter(t *testing.T) {
	repo := repoRoot(t)
	tmp := t.TempDir()

	// Build tillr-loop so we can verify end-to-end runner resolution in the adapter.
	loopBin := filepath.Join(tmp, "tillr-loop")
	buildCmd := exec.Command("go", "build", "-o", loopBin, ".")
	buildCmd.Dir = filepath.Join(repo, "tools", "tillr-loop")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build tillr-loop: %v\n%s", err, out)
	}

	// Custom TILLR_INSTALL_ROOT and stub tillr-gate on PATH.
	customInstallRoot := filepath.Join(tmp, "custom-install-root")
	if err := os.MkdirAll(customInstallRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	runnerLog := filepath.Join(tmp, "runner-path.txt")

	fakeBin := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	gateBin := filepath.Join(fakeBin, "tillr-gate")
	if err := os.WriteFile(gateBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "tillr-land"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "tillr-item"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Set up a pack home where HOME/.local/share/tillr has a tillr-drain source dir,
	// and a stub `go` builds a `tillr-drain` child that invokes `tillr-loop self-check`.
	home := filepath.Join(tmp, "home")
	packShare := filepath.Join(home, ".local", "share", "tillr")
	if err := os.MkdirAll(filepath.Join(packShare, "tillr-drain"), 0o755); err != nil {
		t.Fatal(err)
	}

	envLog := filepath.Join(tmp, "child-install-root.txt")
	loopErrLog := filepath.Join(tmp, "loop-err.txt")
	workRoot := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(filepath.Join(workRoot, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workRoot, ".tillr.toml"), []byte("[trunk]\nbranch = \"main\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Stub go builds a tillr-drain script that records TILLR_INSTALL_ROOT and invokes tillr-loop describe.
	goStub := `#!/bin/sh
if [ "$1" = build ]; then
  cat > "$3" <<'EOF'
#!/bin/sh
printf '%s\n' "$TILLR_INSTALL_ROOT" > "` + envLog + `"
"` + loopBin + `" self-check --root "` + workRoot + `" --worktree "` + workRoot + `" --store "` + filepath.Join(workRoot, ".tillr") + `" --run run-1 --base HEAD --head HEAD --lane lane-1 --item item-1 >"` + runnerLog + `.tmp" 2>"` + loopErrLog + `" || true
mv "` + runnerLog + `.tmp" "` + runnerLog + `"
exec sleep 5
EOF
  chmod +x "$3"
else
  exit 1
fi
`
	if err := os.WriteFile(filepath.Join(fakeBin, "go"), []byte(goStub), 0o755); err != nil {
		t.Fatal(err)
	}

	launcher := filepath.Join(repo, "yolo-packs", "tillr", "programs", "tillr-drain", "run")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, "cache"))
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TILLR_LAUNCHER", launcher)
	t.Setenv("TILLR_INSTALL_ROOT", customInstallRoot)

	var out, errBuf bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- Run([]string{"--root", workRoot}, &out, &errBuf)
	}()

	deadline := time.Now().Add(hangGuard)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(runnerLog); err == nil {
			break
		}
		select {
		case code := <-done:
			t.Fatalf("keep.Run exited %d before %s appeared: stderr=%s stdout=%s", code, runnerLog, errBuf.String(), out.String())
		case <-time.After(50 * time.Millisecond):
		}
	}

	// Stop the keeper so Run exits cleanly.
	var stopOut, stopErr bytes.Buffer
	_ = Run([]string{"--root", workRoot, "--stop"}, &stopOut, &stopErr)

	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("keep.Run exited %d: stderr=%s stdout=%s", code, errBuf.String(), out.String())
		}
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for keeper to stop")
	}

	gotEnv, err := os.ReadFile(envLog)
	if err != nil {
		t.Fatalf("read child env log: %v (stdout=%s stderr=%s)", err, out.String(), errBuf.String())
	}
	if strings.TrimSpace(string(gotEnv)) != customInstallRoot {
		t.Fatalf("child TILLR_INSTALL_ROOT = %q, want %q", strings.TrimSpace(string(gotEnv)), customInstallRoot)
	}

	gotRunner, err := os.ReadFile(runnerLog)
	if err != nil {
		loopOut, _ := os.ReadFile(loopErrLog)
		t.Fatalf("read runner log: %v (tillr-loop stderr: %s)", err, string(loopOut))
	}
	wantGateArg := "--gate " + gateBin + " --gate-arg change-gate"
	if !strings.Contains(string(gotRunner), wantGateArg) {
		loopOut, _ := os.ReadFile(loopErrLog)
		t.Fatalf("tillr-loop self-check did not resolve %q:\nstdout:\n%s\nstderr:\n%s", wantGateArg, string(gotRunner), string(loopOut))
	}
}
