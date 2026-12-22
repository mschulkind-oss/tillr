package originwatch

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/settings"
)

func TestOriginWatchSupervisorWakesValidLineRestartsAndTearsDownGroup(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-bridge")
	count := filepath.Join(dir, "count")
	args := filepath.Join(dir, "args")
	pids := filepath.Join(dir, "pids")
	script := `#!/bin/sh
count_file=` + strconv.Quote(count) + `
args_file=` + strconv.Quote(args) + `
pids_file=` + strconv.Quote(pids) + `
printf '%s\n' "$*" >> "$args_file"
n=0; test -f "$count_file" && n=$(cat "$count_file"); n=$((n+1)); echo "$n" > "$count_file"
if test "$n" = 1; then
  echo 'not-json'
  echo '{"kind":"other"}'
  echo '{"kind":"origin.pushed","sha":"remote-1"}'
  echo 'first failure' >&2
  exit 7
fi
sleep 60 & child=$!
printf '%s %s\n' "$$" "$child" > "$pids_file"
wait "$child"
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var diagnostics []Telemetry
	wake := make(chan struct{}, 10)
	seedCalls := 0
	sup, err := Start(context.Background(), Options{
		Root:      dir,
		BridgeBin: bin,
		Watchers: []settings.OriginWatch{{
			Name: "adapter", Mode: "adapter", Branch: "main", Adapter: []string{"fake"},
		}},
		Since: func(context.Context) (string, error) {
			seedCalls++
			return "local-" + strconv.Itoa(seedCalls), nil
		},
		Wake: func() { wake <- struct{}{} },
		Record: func(_ context.Context, tel Telemetry) {
			mu.Lock()
			diagnostics = append(diagnostics, tel)
			mu.Unlock()
		},
		Backoff: func(int) time.Duration { return time.Millisecond },
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-wake:
	case <-time.After(5 * time.Minute):
		sup.Close()
		t.Fatal("valid event did not wake")
	}
	select {
	case <-wake:
		sup.Close()
		t.Fatal("malformed or wrong-kind line woke the drain")
	default:
	}
	restarted := make(chan struct{})
	go func() {
		for {
			if _, err := os.Stat(pids); err == nil && len(readFileLines(t, count)) >= 1 {
				close(restarted)
				return
			}
			runtime.Gosched()
		}
	}()
	select {
	case <-restarted:
	case <-time.After(5 * time.Minute):
		sup.Close()
		t.Fatal("watcher was not restarted")
	}
	sup.Close()
	if raw := liveProcesses(t, pids); raw != "" {
		t.Fatalf("watcher process group survived Close: %s", raw)
	}
	invocations := readFileLines(t, args)
	if len(invocations) < 2 {
		t.Fatalf("invocations = %q", invocations)
	}
	if !strings.Contains(invocations[0], "--since-sha local-1") || !strings.Contains(invocations[1], "--since-sha local-2") {
		t.Fatalf("restart did not reseed current trunk: %q", invocations)
	}
	mu.Lock()
	defer mu.Unlock()
	var skipped, exited int
	for _, d := range diagnostics {
		switch d.Kind {
		case "drain.origin-watch-line-skipped":
			skipped++
		case "drain.origin-watch-exited":
			exited++
			if d.Exit != 7 || !strings.Contains(d.Stderr, "first failure") {
				t.Errorf("exit telemetry = %+v", d)
			}
		}
	}
	if skipped != 2 || exited < 1 {
		t.Fatalf("diagnostics skipped=%d exited=%d all=%+v", skipped, exited, diagnostics)
	}
}

func readFileLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	text := strings.TrimSpace(string(b))
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func liveProcesses(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var live []string
	for _, field := range strings.Fields(string(b)) {
		pid, err := strconv.Atoi(field)
		if err == nil {
			stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
			if err == nil && !strings.Contains(string(stat), ") Z ") {
				live = append(live, strings.TrimSpace(string(stat)))
			}
		}
	}
	return strings.Join(live, "; ")
}
