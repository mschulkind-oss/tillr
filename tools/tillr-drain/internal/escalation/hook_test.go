package escalation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// hangGuard bounds every hook and store call in this file so a hung child fails the
// test instead of stalling the run.
const hangGuard = 5 * time.Minute

// writeHookScript writes a POSIX shell hook whose describe prints describeOut and
// exits describeExit, and whose run appends the handler ID it receives to runLog.
func writeHookScript(t *testing.T, describeOut string, describeExit int) (argv []string, runLog string) {
	t.Helper()
	dir := t.TempDir()
	runLog = filepath.Join(dir, "runs.log")
	script := "#!/bin/sh\n" +
		"case \"$1\" in\n" +
		"  describe) printf '%s' '" + describeOut + "'; exit " + strconv.Itoa(describeExit) + " ;;\n" +
		"  run) echo \"$2\" >> '" + runLog + "' ;;\n" +
		"  *) exit 9 ;;\n" +
		"esac\n"
	path := filepath.Join(dir, "hook.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{path}, runLog
}

func TestDescribeHookReturnsAdvertisedHandlers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	argv, _ := writeHookScript(t, `{"handlers":["hook:check-upstream-health","hook:sync-schema"]}`, 0)
	got, err := DescribeHook(ctx, argv)
	if err != nil {
		t.Fatal(err)
	}
	if !got["hook:check-upstream-health"] || !got["hook:sync-schema"] || len(got) != 2 {
		t.Fatalf("advertised = %v, want both hook handlers", got)
	}
}

func TestDescribeHookRefusesBadCapabilityRecords(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	cases := []struct {
		name     string
		out      string
		exitCode int
	}{
		{"failing describe", `{"handlers":["hook:a"]}`, 1},
		{"not JSON", `handlers: hook:a`, 0},
		{"handler without hook prefix", `{"handlers":["drain:proveTrunkOrFileFixer"]}`, 0},
		{"bare hook prefix", `{"handlers":["hook:"]}`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			argv, _ := writeHookScript(t, tc.out, tc.exitCode)
			if got, err := DescribeHook(ctx, argv); err == nil {
				t.Fatalf("DescribeHook = %v, nil error; want refusal", got)
			}
		})
	}
	if _, err := DescribeHook(ctx, nil); err == nil {
		t.Fatal("empty argv: want refusal")
	}
}

func TestRunHookExecutesAdvertisedHandler(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	argv, runLog := writeHookScript(t, `{"handlers":["hook:check-upstream-health"]}`, 0)
	if err := RunHook(ctx, argv, "hook:check-upstream-health"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(runLog)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hook:check-upstream-health\n" {
		t.Fatalf("run log = %q, want the handler ID passed as one argument", data)
	}
}

func TestRunHookNeverExecutesUnadvertisedHandler(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	argv, runLog := writeHookScript(t, `{"handlers":["hook:check-upstream-health"]}`, 0)
	if err := RunHook(ctx, argv, "hook:missing"); err == nil {
		t.Fatal("RunHook of an unadvertised handler: want refusal")
	}
	if _, err := os.Stat(runLog); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unadvertised handler ran: run log stat err = %v", err)
	}
}

func TestDescribeHookRejectsNonStrictDescribeJSON(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	for _, out := range []string{`{}`, `null`, `{"hooks": {}}`, `{"handlers":["hook:sync-schema"]} {}`} {
		argv, _ := writeHookScript(t, out, 0)
		if _, err := DescribeHook(ctx, argv); err == nil {
			t.Fatalf("describe %s: want error", out)
		}
	}
}
