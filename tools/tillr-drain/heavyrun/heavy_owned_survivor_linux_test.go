//go:build linux

package heavyrun

import (
	"bufio"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// startOwnedSurvivor starts one owned survivor for the proof described by marker and
// returns it only once it is in userspace. It works outside the checkout, holds no
// checkout descriptor, inherits no second owner token, and spawns no child: sh runs
// echo and read as builtins. The "ready" line is written after sh's exec has completed,
// so /proc/<pid>/environ is populated. cmd.Start alone is not enough on Linux: it returns
// once begin_new_exec closes the O_CLOEXEC error pipe, before the environment exists.
// The returned stop closes the survivor's stdin, reaps it, and is safe to call twice.
func startOwnedSurvivor(t *testing.T, marker HeavyCleanupMarker) (*exec.Cmd, func()) {
	t.Helper()
	cmd := exec.Command("sh", "-c", "echo ready >&2; read _")
	cmd.Dir = "/"
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, HeavyCleanupOwnerEnv+"=") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, HeavyCleanupOwnerEnv+"="+cleanupOwnerToken(marker))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	const hangGuard = 5 * time.Minute
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_ = stdin.Close()
			select {
			case <-waited:
			case <-time.After(hangGuard):
				_ = cmd.Process.Kill()
				<-waited
			}
		})
	}
	t.Cleanup(stop)
	line, err := bufio.NewReader(stderr).ReadString('\n')
	if err != nil || line != "ready\n" {
		t.Fatalf("survivor readiness=%q err=%v", line, err)
	}
	return cmd, stop
}
