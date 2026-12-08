package run_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestApplyTimeoutMSForwarding(t *testing.T) {
	req := run.Request{
		Backend: "agy",
		Command: []string{"/path/run-agy", "--backend", "agy", "--model", "gemini-flash-low", "--", "--extra"},
	}
	req.ApplyTimeoutMS(900000)
	if req.TimeoutMS != 900000 {
		t.Fatalf("TimeoutMS = %d, want 900000", req.TimeoutMS)
	}
	want := []string{"/path/run-agy", "--backend", "agy", "--model", "gemini-flash-low", "--timeout", "900", "--", "--extra"}
	if !reflect.DeepEqual(req.Command, want) {
		t.Fatalf("Command = %v, want %v", req.Command, want)
	}

	// Updating an existing --timeout replaces the value in place.
	req.ApplyTimeoutMS(1500)
	wantUpdated := []string{"/path/run-agy", "--backend", "agy", "--model", "gemini-flash-low", "--timeout", "2", "--", "--extra"}
	if !reflect.DeepEqual(req.Command, wantUpdated) {
		t.Fatalf("updated Command = %v, want %v", req.Command, wantUpdated)
	}

	// Command-backend requests never receive --timeout.
	cmdReq := run.Request{
		Backend: "command",
		Command: []string{"sh", "-c", "true"},
	}
	cmdReq.ApplyTimeoutMS(900000)
	if cmdReq.TimeoutMS != 900000 {
		t.Fatalf("command TimeoutMS = %d, want 900000", cmdReq.TimeoutMS)
	}
	if !reflect.DeepEqual(cmdReq.Command, []string{"sh", "-c", "true"}) {
		t.Fatalf("command backend Command modified: %v", cmdReq.Command)
	}
}

func TestBudgetExhaustedOutcome(t *testing.T) {
	root := t.TempDir()
	storePath := filepath.Join(root, "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	backendsDir := filepath.Join(root, "backends")
	adapterDir := filepath.Join(backendsDir, "fixture")
	if err := os.MkdirAll(adapterDir, 0o755); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(root, "child-env")
	adapter := filepath.Join(adapterDir, "run-fixture")
	if err := os.WriteFile(adapter, []byte(fmt.Sprintf(`#!/bin/sh
printf 'TILLR_MAX_TURNS=%%s\nTILLR_MAX_TOKENS=%%s\n' "${TILLR_MAX_TURNS-}" "${TILLR_MAX_TOKENS-}" > %q
echo "ok"
exit 0
`, envFile)), 0o755); err != nil {
		t.Fatal(err)
	}
	extractor := filepath.Join(adapterDir, "extract-report")
	if err := os.WriteFile(extractor, []byte(`#!/bin/sh
out=""
prev=""
for a in "$@"; do
  if [ "$prev" = "--out" ]; then out=$a; fi
  prev=$a
done
cat <<'EOF' > "$out"
---
tokens: 2500
cost_usd: 0.01
---
EOF
`), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(adapterDir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(adapterDir, "pause-kind"), []byte("stops-at-a-gap\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	req := run.Request{
		RunID:      "run-budget-1",
		ItemID:     "item-budget",
		LaneID:     "lane-budget",
		Backend:    "fixture",
		Command:    []string{adapter},
		WorkingDir: ".",
		TimeoutMS:  60000,
		MaxTurns:   5,
		MaxTokens:  1000,
		EnvRefs:    []string{},
	}
	env, err := run.Exec(context.Background(), s, req, run.ExecOptions{
		LaneRoot:    filepath.Join(root, "lanes"),
		BackendsDir: backendsDir,
		Now:         time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	rec := recordOf(t, env)
	if rec.EndCause != run.EndBudgetExhausted {
		t.Fatalf("EndCause = %q, want %q", rec.EndCause, run.EndBudgetExhausted)
	}
	if !run.IsExceptionEnd(rec.State, rec.EndCause) {
		t.Fatalf("IsExceptionEnd(%q, %q) = false, want true", rec.State, rec.EndCause)
	}
	gotEnv, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("read child env: %v", err)
	}
	wantEnv := "TILLR_MAX_TURNS=5\nTILLR_MAX_TOKENS=1000\n"
	if string(gotEnv) != wantEnv {
		t.Fatalf("child env = %q, want %q", string(gotEnv), wantEnv)
	}
}

func TestBudgetExhaustedStatedEnding(t *testing.T) {
	root := t.TempDir()
	storePath := filepath.Join(root, "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	backendsDir := filepath.Join(root, "backends")
	adapterDir := filepath.Join(backendsDir, "fixture")
	if err := os.MkdirAll(adapterDir, 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := filepath.Join(adapterDir, "run-fixture")
	if err := os.WriteFile(adapter, []byte(`#!/bin/sh
printf '{"cause":"budget-exhausted"}\n' > "$YOLO_DURABLE_DIR/ending.json"
echo "stopped at turn ceiling"
exit 0
`), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(adapterDir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(adapterDir, "pause-kind"), []byte("stops-at-a-gap\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	req := run.Request{
		RunID:      "run-budget-stated-1",
		ItemID:     "item-budget-stated",
		LaneID:     "lane-budget-stated",
		Backend:    "fixture",
		Command:    []string{adapter},
		WorkingDir: ".",
		TimeoutMS:  60000,
		MaxTurns:   3,
		EnvRefs:    []string{},
	}
	env, err := run.Exec(context.Background(), s, req, run.ExecOptions{
		LaneRoot:    filepath.Join(root, "lanes"),
		BackendsDir: backendsDir,
		Now:         time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	rec := recordOf(t, env)
	if rec.EndCause != run.EndBudgetExhausted {
		t.Fatalf("EndCause = %q, want %q", rec.EndCause, run.EndBudgetExhausted)
	}
	if rec.SettledAt != "" || rec.HarnessEndedAt != "" {
		t.Fatalf("expected empty SettledAt/HarnessEndedAt, got settled=%q harness_ended=%q", rec.SettledAt, rec.HarnessEndedAt)
	}
	if !run.IsExceptionEnd(rec.State, rec.EndCause) {
		t.Fatalf("IsExceptionEnd(%q, %q) = false, want true", rec.State, rec.EndCause)
	}
}

func TestBudgetValidation(t *testing.T) {
	if msg := (run.Backend{Adapter: "/bin/true", Model: "m", MaxTurns: -1}).Missing(); !strings.Contains(msg, "max_turns") {
		t.Fatalf("Backend.Missing() for negative MaxTurns = %q, want max_turns error", msg)
	}
	if msg := (run.Backend{Adapter: "/bin/true", Model: "m", MaxTokens: -1}).Missing(); !strings.Contains(msg, "max_tokens") {
		t.Fatalf("Backend.Missing() for negative MaxTokens = %q, want max_tokens error", msg)
	}
	b := run.Backend{Adapter: "/bin/true", Model: "m", MaxTurns: 12, MaxTokens: 5000}
	req := b.Request("item-1", "lane-1", "run-1", "pi")
	if req.MaxTurns != 12 || req.MaxTokens != 5000 {
		t.Fatalf("Backend.Request copied MaxTurns=%d MaxTokens=%d, want 12, 5000", req.MaxTurns, req.MaxTokens)
	}

	root := t.TempDir()
	s, err := store.Open(context.Background(), filepath.Join(root, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	for _, tc := range []struct {
		name string
		req  run.Request
		want string
	}{
		{
			name: "negative-max-turns",
			req: run.Request{
				RunID: "run-neg-turns", ItemID: "item-1", LaneID: "lane-1",
				Backend: "fixture", Command: []string{"/bin/true"}, WorkingDir: ".", MaxTurns: -1, EnvRefs: []string{},
			},
			want: "max_turns",
		},
		{
			name: "negative-max-tokens",
			req: run.Request{
				RunID: "run-neg-tokens", ItemID: "item-1", LaneID: "lane-1",
				Backend: "fixture", Command: []string{"/bin/true"}, WorkingDir: ".", MaxTokens: -5, EnvRefs: []string{},
			},
			want: "max_tokens",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := run.Exec(context.Background(), s, tc.req, run.ExecOptions{
				LaneRoot:    filepath.Join(root, "lanes"),
				BackendsDir: filepath.Join(root, "backends"),
				Now:         time.Now().UTC(),
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Exec err = %v, want error containing %q", err, tc.want)
			}
		})
	}
}
