package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A plain command runs through a standalone `tillr-run exec`: no Git repository, no
// tillr-drain, and with the backends directory either omitted (the install root names
// nothing) or pointed at the shipped tree. Both spellings record the same outcome.
func TestExecRunsPlainCommandsStandalone(t *testing.T) {
	shipped, err := filepath.Abs("backends")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name        string
		command     string
		wantExit    int
		wantEnd     string
		backendsDir string
	}{
		{"true-default-dir", "/bin/true", 0, "normal-exit", ""},
		{"false-default-dir", "/bin/false", 1, "normal-exit", ""},
		{"true-shipped-dir", "/bin/true", 0, "normal-exit", shipped},
		{"false-shipped-dir", "/bin/false", 1, "normal-exit", shipped},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := scratch(t, "plain-command")
			db := filepath.Join(dir, "board.sqlite3")
			req := base("run_plain", tc.command)
			req.Backend = "command"
			reqPath := filepath.Join(dir, "request.json")
			if err := os.WriteFile(reqPath, []byte(envelope(t, "run.request", "req-plain", req)), 0o644); err != nil {
				t.Fatal(err)
			}
			args := []string{"exec", "--store", db, "--lane-root", filepath.Join(dir, "lanes"), "--input", reqPath}
			if tc.backendsDir != "" {
				args = append(args, "--backends-dir", tc.backendsDir)
			}
			cmd := exec.Command(ensureTillrRunBin(t), args...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "BOARD_DB=", "XDG_STATE_HOME="+filepath.Join(dir, "state"),
				"TILLR_INSTALL_ROOT="+filepath.Join(dir, "no-such-install-root"),
				"GIT_CEILING_DIRECTORIES="+filepath.Dir(dir))
			out, err := cmd.CombinedOutput()
			code := 0
			if exit, ok := err.(*exec.ExitError); ok {
				code = exit.ExitCode()
			} else if err != nil {
				t.Fatalf("exec failed to run: %v", err)
			}
			if code != tc.wantExit {
				t.Fatalf("exec exited %d, want %d: %s", code, tc.wantExit, out)
			}
			got := decode(t, out)
			if got.Payload.State != "exited" {
				t.Fatalf("the run state is %q, want \"exited\"", got.Payload.State)
			}
			if got.Payload.ExitCode == nil || *got.Payload.ExitCode != tc.wantExit {
				t.Fatalf("the record carries exit_code %v, want %d", got.Payload.ExitCode, tc.wantExit)
			}
			if raw, _ := payloadKey(t, out, "end_cause"); strings.Trim(string(raw), `"`) != tc.wantEnd {
				t.Fatalf("end_cause is %s, want %q", raw, tc.wantEnd)
			}
			if raw, _ := payloadKey(t, out, "spend_status"); string(raw) != `"not-applicable"` {
				t.Fatalf("spend_status is %s, want \"not-applicable\"", raw)
			}
			for _, kind := range []string{"run.allocate", "run.finish"} {
				if n := eventsOfKind(t, db, kind); n < 1 {
					t.Fatalf("the store holds no %s event", kind)
				}
			}
			if n := eventsOfKind(t, db, "run.usage"); n != 0 {
				t.Fatalf("a plain command has no model spend, yet the store holds %d run.usage events", n)
			}
		})
	}
}
