package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func writeFakeTokenBadger(t *testing.T, script string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "tokenbadger")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestResolveAccountingProvider(t *testing.T) {
	if _, err := resolveAccountingProvider("tokenbadger", func(string) (string, error) {
		return "", errors.New("not found")
	}); err == nil {
		t.Fatal("expected error when tokenbadger explicitly requested but missing")
	}

	p, err := resolveAccountingProvider("auto", func(string) (string, error) {
		return "", errors.New("not found")
	})
	if err != nil {
		t.Fatalf("auto resolve failed: %v", err)
	}
	if p.Name() != "basic" {
		t.Fatalf("auto fallback provider = %q, want basic", p.Name())
	}
}

func TestTokenBadgerRunSummaryModes(t *testing.T) {
	runHome := t.TempDir()

	t.Run("exit 0 decodes json", func(t *testing.T) {
		bin := writeFakeTokenBadger(t, `cat <<'EOF'
{"schema_version":1,"tokens":{"input":100,"cache_read":50,"output":25},"cache":{"cache_hit_pct":33.3},"activity":{"turns":2,"tool_calls":3},"timing":{"wall_ms":420},"cost":{"actual_usd":0.012,"mpi_profile":"workhorse","mpi_index":1.25}}
EOF
`)
		p := &tokenBadgerProvider{bin: bin}
		tel, err := p.SummarizeRun(context.Background(), accountingRequest{
			RunHome: runHome, Harness: "pi", Seat: "build",
		})
		if err != nil {
			t.Fatalf("SummarizeRun: %v", err)
		}
		if tel.AccountingStatus != "ok" || tel.InputTokens == nil || *tel.InputTokens != 100 {
			t.Fatalf("unexpected telemetry: %+v", tel)
		}
		if tel.ActualUSD == nil || *tel.ActualUSD != 0.012 {
			t.Fatalf("unexpected actual_usd: %+v", tel)
		}
	})

	t.Run("exit 2 returns null with zero_observations_in_isolated_home", func(t *testing.T) {
		bin := writeFakeTokenBadger(t, "exit 2\n")
		p := &tokenBadgerProvider{bin: bin}
		tel, err := p.SummarizeRun(context.Background(), accountingRequest{
			RunHome: runHome, Harness: "claude", Seat: "review",
		})
		if err != nil {
			t.Fatalf("exit 2 should not return error, got %v", err)
		}
		if tel.AccountingStatus != "no_observations" {
			t.Fatalf("status = %q, want no_observations", tel.AccountingStatus)
		}
		if tel.ActualUSD != nil || tel.InputTokens != nil {
			t.Fatalf("expected nil metrics on exit 2: %+v", tel)
		}
		if tel.NullReasons["actual_usd"] != nullReasonNoObservations {
			t.Fatalf("null_reasons[actual_usd] = %q", tel.NullReasons["actual_usd"])
		}
	})

	t.Run("exit 1 returns explicit error", func(t *testing.T) {
		bin := writeFakeTokenBadger(t, "echo 'boom' >&2; exit 1\n")
		p := &tokenBadgerProvider{bin: bin}
		tel, err := p.SummarizeRun(context.Background(), accountingRequest{
			RunHome: runHome, Harness: "codex", Seat: "build",
		})
		if err == nil {
			t.Fatal("expected error on exit 1")
		}
		if tel.AccountingStatus != "error" || tel.NullReasons["actual_usd"] != nullReasonCmdFailed {
			t.Fatalf("unexpected error telemetry: %+v", tel)
		}
	})
}
