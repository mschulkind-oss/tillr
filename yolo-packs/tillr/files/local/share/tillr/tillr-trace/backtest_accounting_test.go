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

	t.Run("exit 0 decodes schema v1 json and passes --ppi-shape", func(t *testing.T) {
		argsLog := filepath.Join(t.TempDir(), "args.txt")
		bin := writeFakeTokenBadger(t, `printf '%s\n' "$@" > "`+argsLog+`"
cat <<'EOF'
{
  "schema_version": 1,
  "tokens": {"input": 100, "cache_read": 50, "cache_write": 10, "output": 25, "reasoning": 5},
  "cache": {"cache_hit_pct": 33.3, "cold_drops": 1, "cold_drop_window_sec": 300, "eligible_pairs_under_5m": 4},
  "activity": {"turns": 2, "tool_calls": 3, "wall_ms": 420, "ttft_grain": "turn", "ttft_ms_p50": 110.5, "ttft_ms_p90": 210.0, "ttft_provenance": "observed"},
  "pricing": {"actual_usd": 0.012, "actual_basis": "reported", "shadow_usd": 0.015, "shadow_basis": "card", "blended_usd": 0.013, "ppi_anchor": "claude-sonnet-4-6", "ppi_shape_source": "run", "ppi_cost_usd": 0.014, "ppi_effective_usd_per_mtok": 12.5, "ppi_index": 1.25},
  "by_model": [{"model": "claude-sonnet-4-6", "turns": 2, "tokens": {"input": 100, "cache_read": 50, "cache_write": 10, "output": 25, "reasoning": 5}, "actual_usd": 0.012, "shadow_usd": 0.015, "blended_usd": 0.013, "ppi_cost_usd": 0.014, "ppi_index": 1.25, "ppi_effective_usd_per_mtok": 12.5}]
}
EOF
`)
		p := &tokenBadgerProvider{bin: bin}
		tel, err := p.SummarizeRun(context.Background(), accountingRequest{
			RunHome: runHome, Harness: "pi", Seat: "build",
		})
		if err != nil {
			t.Fatalf("SummarizeRun: %v", err)
		}
		rawArgs, err := os.ReadFile(argsLog)
		if err != nil {
			t.Fatalf("read args log: %v", err)
		}
		gotArgs := string(rawArgs)
		if !containsLine(gotArgs, "--ppi-shape") || !containsLine(gotArgs, "run") {
			t.Fatalf("expected --ppi-shape run in args, got:\n%s", gotArgs)
		}
		if containsLine(gotArgs, "--mpi-profile") {
			t.Fatalf("unexpected --mpi-profile in args, got:\n%s", gotArgs)
		}
		if tel.AccountingStatus != "ok" || tel.InputTokens == nil || *tel.InputTokens != 100 {
			t.Fatalf("unexpected telemetry: %+v", tel)
		}
		if tel.WallMs == nil || *tel.WallMs != 420 || tel.TTFTGrain != "turn" || tel.TTFTMsP50 == nil || *tel.TTFTMsP50 != 110.5 || tel.TTFTMsP90 == nil || *tel.TTFTMsP90 != 210.0 {
			t.Fatalf("unexpected activity/timing telemetry: %+v", tel)
		}
		if tel.EligiblePairsUnder5m == nil || *tel.EligiblePairsUnder5m != 4 {
			t.Fatalf("unexpected eligible_pairs_under_5m: %+v", tel)
		}
		if tel.ActualUSD == nil || *tel.ActualUSD != 0.012 || tel.PPIAnchor != "claude-sonnet-4-6" || tel.PPIShapeSource != "run" {
			t.Fatalf("unexpected pricing telemetry: %+v", tel)
		}
		if tel.PPICostUSD == nil || *tel.PPICostUSD != 0.014 || tel.PPIIndex == nil || *tel.PPIIndex != 1.25 || tel.PPIEffectiveUSDPerMTok == nil || *tel.PPIEffectiveUSDPerMTok != 12.5 {
			t.Fatalf("unexpected ppi metrics: %+v", tel)
		}
		if len(tel.ByModel) != 1 || tel.ByModel[0].InputTokens == nil || *tel.ByModel[0].InputTokens != 100 || tel.ByModel[0].PPICostUSD == nil || *tel.ByModel[0].PPICostUSD != 0.014 {
			t.Fatalf("unexpected by_model telemetry: %+v", tel.ByModel)
		}
	})

	t.Run("forwards explicit ppi flags", func(t *testing.T) {
		argsLog := filepath.Join(t.TempDir(), "args.txt")
		bin := writeFakeTokenBadger(t, `printf '%s\n' "$@" > "`+argsLog+`"
echo '{"schema_version":1}'
`)
		p := &tokenBadgerProvider{bin: bin}
		if _, err := p.SummarizeRun(context.Background(), accountingRequest{
			RunHome:      runHome,
			Harness:      "claude",
			Seat:         "review",
			PPIShape:     "none",
			PPIShapeFile: "/tmp/shape.json",
			PPIAnchor:    "claude-sonnet-4-6",
			CardVersion:  "v1",
		}); err != nil {
			t.Fatalf("SummarizeRun: %v", err)
		}
		rawArgs, err := os.ReadFile(argsLog)
		if err != nil {
			t.Fatalf("read args log: %v", err)
		}
		gotArgs := string(rawArgs)
		for _, want := range []string{"--ppi-shape", "none", "--ppi-shape-file", "/tmp/shape.json", "--ppi-anchor", "claude-sonnet-4-6", "--card-version", "v1"} {
			if !containsLine(gotArgs, want) {
				t.Fatalf("missing %q in args:\n%s", want, gotArgs)
			}
		}
	})

	t.Run("exit 1 returns null with zero_observations_in_isolated_home", func(t *testing.T) {
		bin := writeFakeTokenBadger(t, `cat <<'EOF'
{"schema_version":1,"warnings":["no additive observations"]}
EOF
exit 1
`)
		p := &tokenBadgerProvider{bin: bin}
		tel, err := p.SummarizeRun(context.Background(), accountingRequest{
			RunHome: runHome, Harness: "claude", Seat: "review",
		})
		if err != nil {
			t.Fatalf("exit 1 should not return error, got %v", err)
		}
		if tel.AccountingStatus != "no_observations" {
			t.Fatalf("status = %q, want no_observations", tel.AccountingStatus)
		}
		if tel.ActualUSD != nil || tel.InputTokens != nil {
			t.Fatalf("expected nil metrics on exit 1: %+v", tel)
		}
		if tel.NullReasons["actual_usd"] != nullReasonNoObservations {
			t.Fatalf("null_reasons[actual_usd] = %q", tel.NullReasons["actual_usd"])
		}
		if len(tel.Warnings) != 1 || tel.Warnings[0] != "no additive observations" {
			t.Fatalf("warnings = %v, want [no additive observations]", tel.Warnings)
		}
	})

	t.Run("exit 2 returns explicit error", func(t *testing.T) {
		bin := writeFakeTokenBadger(t, "echo 'unknown flag: --mpi-profile' >&2; exit 2\n")
		p := &tokenBadgerProvider{bin: bin}
		tel, err := p.SummarizeRun(context.Background(), accountingRequest{
			RunHome: runHome, Harness: "codex", Seat: "build",
		})
		if err == nil {
			t.Fatal("expected error on exit 2")
		}
		if tel.AccountingStatus != "error" || tel.NullReasons["actual_usd"] != nullReasonCmdFailed {
			t.Fatalf("unexpected error telemetry: %+v", tel)
		}
	})
}

func containsLine(text, want string) bool {
	for _, line := range splitLines(text) {
		if line == want {
			return true
		}
	}
	return false
}

func splitLines(text string) []string {
	var out []string
	start := 0
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			out = append(out, text[start:i])
			start = i + 1
		}
	}
	if start < len(text) {
		out = append(out, text[start:])
	}
	return out
}
