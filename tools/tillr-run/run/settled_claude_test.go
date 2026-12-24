package run

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A Claude session that printed its final result and stays alive is ended by the same
// idle-sample rule as a settled pi session; one that owes more work is not.
func TestClaudeFinalResultSettlesALingeringHarness(t *testing.T) {
	const (
		done     = `{"type":"result","subtype":"success","is_error":false,"result":"report\nRESULT: done","session_id":"s"}` + "\n"
		noFooter = `{"type":"result","subtype":"success","is_error":false,"result":"waiting on a background build","session_id":"s"}` + "\n"
		failed   = `{"type":"result","subtype":"success","is_error":true,"result":"RESULT: done","session_id":"s"}` + "\n"
		deferred = `{"type":"result","subtype":"success","is_error":false,"stop_reason":"tool_deferred","result":"","session_id":"s"}` + "\n"
		woken    = `{"type":"system","subtype":"init","session_id":"s"}` + "\n"
		working  = `{"type":"assistant","message":{"id":"m","role":"assistant","content":[{"type":"text","text":"checking"}]},"session_id":"s"}` + "\n"
		notice   = `{"type":"system","subtype":"commands_changed","session_id":"s"}` + "\n"
	)
	backends, err := filepath.Abs("../backends")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, backend, stream string
		ends                  bool
	}{
		{"final result", "claude-build", working + done, true},
		{"bare backend name", "claude", done, true},
		{"notice after the result", "claude-build", done + notice, true},
		{"woken, then a new final result", "claude-build", done + woken + working + done, true},
		{"no result yet", "claude-build", working, false},
		{"result without a footer", "claude-build", noFooter, false},
		{"failed result", "claude-build", failed, false},
		{"deferred delivery call", "claude-build", deferred, false},
		{"woken again", "claude-build", done + woken, false},
		{"working again", "claude-build", done + working, false},
		{"another harness's result event", "muse", done, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := settledScratch(t)
			log := filepath.Join(dir, "stream")
			if err := os.WriteFile(log, []byte(tc.stream), 0o600); err != nil {
				t.Fatal(err)
			}
			monitor := settledMonitor{
				log: log, stderr: filepath.Join(dir, "err"), durable: dir, backendDir: backends,
				adapter: filepath.Join(backends, "claude", "run-claude"), backend: tc.backend,
				cpu: func(int) (string, error) { return "idle", nil },
			}
			ended := false
			for i := 0; i < 2*SettledIdleSamples && !ended; i++ {
				ended = monitor.sample(context.Background(), 1)
			}
			if ended != tc.ends {
				t.Fatalf("ended = %v, want %v (settledAt %q)", ended, tc.ends, monitor.settledAt)
			}
		})
	}
}
