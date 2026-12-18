package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const (
	nullReasonNoObservations = "zero_observations_in_isolated_home"
	nullReasonCmdFailed      = "accounting_command_failed"
	nullReasonNotProvided    = "not_provided_by_basic_accounting"
)

// BacktestByModelTelemetry holds per-model usage breakdown from tokenbadger run-summary.
type BacktestByModelTelemetry struct {
	Model                  string   `json:"model"`
	Turns                  *int     `json:"turns,omitempty"`
	InputTokens            *int64   `json:"input_tokens,omitempty"`
	CacheReadTokens        *int64   `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens       *int64   `json:"cache_write_tokens,omitempty"`
	OutputTokens           *int64   `json:"output_tokens,omitempty"`
	ReasoningTokens        *int64   `json:"reasoning_tokens,omitempty"`
	ActualUSD              *float64 `json:"actual_usd,omitempty"`
	ShadowUSD              *float64 `json:"shadow_usd,omitempty"`
	BlendedUSD             *float64 `json:"blended_usd,omitempty"`
	PPICostUSD             *float64 `json:"ppi_cost_usd,omitempty"`
	PPIIndex               *float64 `json:"ppi_index,omitempty"`
	PPIEffectiveUSDPerMTok *float64 `json:"ppi_effective_usd_per_mtok,omitempty"`
}

// BacktestTelemetry records per-cell token, cache, timing, and cost telemetry
// with explicit null_reasons instead of silent zero substitution.
type BacktestTelemetry struct {
	AccountingProvider     string                     `json:"accounting_provider"`
	AccountingStatus       string                     `json:"accounting_status"`
	WallMs                 *int64                     `json:"wall_ms,omitempty"`
	Turns                  *int                       `json:"turns,omitempty"`
	ToolCalls              *int                       `json:"tool_calls,omitempty"`
	InputTokens            *int64                     `json:"input_tokens,omitempty"`
	CacheReadTokens        *int64                     `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens       *int64                     `json:"cache_write_tokens,omitempty"`
	OutputTokens           *int64                     `json:"output_tokens,omitempty"`
	ReasoningTokens        *int64                     `json:"reasoning_tokens,omitempty"`
	CacheHitPct            *float64                   `json:"cache_hit_pct,omitempty"`
	ColdDrops              *int                       `json:"cold_drops,omitempty"`
	ColdDropWindowSec      int                        `json:"cold_drop_window_sec,omitempty"`
	EligiblePairsUnder5m   *int                       `json:"eligible_pairs_under_5m,omitempty"`
	TTFTGrain              string                     `json:"ttft_grain,omitempty"`
	TTFTMsP50              *float64                   `json:"ttft_ms_p50,omitempty"`
	TTFTMsP90              *float64                   `json:"ttft_ms_p90,omitempty"`
	TTFTProvenance         string                     `json:"ttft_provenance,omitempty"`
	ActualUSD              *float64                   `json:"actual_usd,omitempty"`
	ActualBasis            string                     `json:"actual_basis,omitempty"`
	ShadowUSD              *float64                   `json:"shadow_usd,omitempty"`
	ShadowBasis            string                     `json:"shadow_basis,omitempty"`
	BlendedUSD             *float64                   `json:"blended_usd,omitempty"`
	PPIAnchor              string                     `json:"ppi_anchor,omitempty"`
	PPIShapeSource         string                     `json:"ppi_shape_source,omitempty"`
	PPIIndex               *float64                   `json:"ppi_index,omitempty"`
	PPIEffectiveUSDPerMTok *float64                   `json:"ppi_effective_usd_per_mtok,omitempty"`
	PPICostUSD             *float64                   `json:"ppi_cost_usd,omitempty"`
	ByModel                []BacktestByModelTelemetry `json:"by_model,omitempty"`
	NullReasons            map[string]string          `json:"null_reasons,omitempty"`
	Warnings               []string                   `json:"warnings,omitempty"`
}

// accountingRequest carries the isolated run context needed to summarize telemetry.
type accountingRequest struct {
	RunHome      string
	Harness      string
	Seat         string
	WallMs       int64
	Tokens       int64
	CostUSD      float64
	Since        *time.Time
	AsOf         *time.Time
	PPIShape     string
	PPIShapeFile string
	PPIAnchor    string
	CardVersion  string
}

type accountingProvider interface {
	Name() string
	SummarizeRun(ctx context.Context, req accountingRequest) (BacktestTelemetry, error)
}

// resolveAccountingProvider selects an accountingProvider for mode ("auto", "tokenbadger", or "basic").
// Explicit "tokenbadger" never silently falls back to "basic".
func resolveAccountingProvider(mode string, lookPath func(string) (string, error)) (accountingProvider, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	normalized := strings.ToLower(strings.TrimSpace(mode))
	if normalized == "" {
		normalized = "auto"
	}
	switch normalized {
	case "basic":
		return &basicAccountingProvider{}, nil
	case "tokenbadger":
		bin, err := lookPath("tokenbadger")
		if err != nil || strings.TrimSpace(bin) == "" {
			return nil, fmt.Errorf("accounting provider unavailable: tokenbadger binary not found on PATH")
		}
		return &tokenBadgerProvider{bin: bin}, nil
	case "auto":
		bin, err := lookPath("tokenbadger")
		if err != nil || strings.TrimSpace(bin) == "" {
			return &basicAccountingProvider{}, nil
		}
		return &tokenBadgerProvider{bin: bin}, nil
	default:
		return nil, fmt.Errorf("unsupported accounting mode %q (want auto, tokenbadger, or basic)", mode)
	}
}

type basicAccountingProvider struct{}

func (p *basicAccountingProvider) Name() string { return "basic" }

func (p *basicAccountingProvider) SummarizeRun(_ context.Context, req accountingRequest) (BacktestTelemetry, error) {
	tel := BacktestTelemetry{
		AccountingProvider: p.Name(),
		AccountingStatus:   "ok",
		NullReasons:        make(map[string]string),
	}
	if req.WallMs >= 0 {
		w := req.WallMs
		tel.WallMs = &w
	}
	if req.Tokens > 0 {
		tok := req.Tokens
		tel.InputTokens = &tok
	}
	if req.CostUSD > 0 {
		cost := req.CostUSD
		tel.ActualUSD = &cost
	}
	fillTelemetryNullReasons(&tel, nullReasonNotProvided)
	return tel, nil
}

type tokenBadgerProvider struct {
	bin string
}

func (p *tokenBadgerProvider) Name() string { return "tokenbadger-run-summary" }

func (p *tokenBadgerProvider) SummarizeRun(ctx context.Context, req accountingRequest) (BacktestTelemetry, error) {
	if strings.TrimSpace(req.RunHome) == "" {
		err := errors.New("run_home is required for tokenbadger accounting")
		return p.errorTelemetry(err.Error()), err
	}
	args := []string{
		"run-summary",
		"--home", req.RunHome,
		"--no-default-homes",
		"--agent", mapRunSummaryAgent(req.Harness),
		"--ppi-shape", selectPPIShape(req.PPIShape),
		"--format", "json",
	}
	if v := strings.TrimSpace(req.PPIShapeFile); v != "" {
		args = append(args, "--ppi-shape-file", v)
	}
	if v := strings.TrimSpace(req.PPIAnchor); v != "" {
		args = append(args, "--ppi-anchor", v)
	}
	if v := strings.TrimSpace(req.CardVersion); v != "" {
		args = append(args, "--card-version", v)
	}
	if req.Since != nil {
		args = append(args, "--since", req.Since.UTC().Format(time.RFC3339))
	}
	if req.AsOf != nil {
		args = append(args, "--as-of", req.AsOf.UTC().Format(time.RFC3339))
	}

	stdout, stderr, exitCode, err := runTokenBadgerCLI(ctx, p.bin, args)
	switch exitCode {
	case 0:
		tel, parseErr := decodeRunSummaryJSON(stdout, p.Name())
		if parseErr != nil {
			return p.errorTelemetry(parseErr.Error()), parseErr
		}
		return tel, nil
	case 1:
		tel := p.noObservationsTelemetry()
		if trimmed := bytes.TrimSpace(stdout); len(trimmed) > 0 {
			var out runSummaryOutput
			if json.Unmarshal(trimmed, &out) == nil && len(out.Warnings) > 0 {
				tel.Warnings = out.Warnings
			}
		}
		return tel, nil
	default:
		msg := fmt.Sprintf("tokenbadger run-summary failed (exit %d): %s", exitCode, strings.TrimSpace(stderr))
		if err != nil && strings.TrimSpace(stderr) == "" {
			msg = fmt.Sprintf("tokenbadger run-summary failed (exit %d): %v", exitCode, err)
		}
		return p.errorTelemetry(msg), errors.New(msg)
	}
}

func (p *tokenBadgerProvider) noObservationsTelemetry() BacktestTelemetry {
	tel := BacktestTelemetry{
		AccountingProvider: p.Name(),
		AccountingStatus:   "no_observations",
		NullReasons:        make(map[string]string),
	}
	fillTelemetryNullReasons(&tel, nullReasonNoObservations)
	return tel
}

func (p *tokenBadgerProvider) errorTelemetry(warning string) BacktestTelemetry {
	tel := BacktestTelemetry{
		AccountingProvider: p.Name(),
		AccountingStatus:   "error",
		NullReasons:        make(map[string]string),
	}
	if strings.TrimSpace(warning) != "" {
		tel.Warnings = []string{warning}
	}
	fillTelemetryNullReasons(&tel, nullReasonCmdFailed)
	return tel
}

func runTokenBadgerCLI(ctx context.Context, bin string, args []string) (stdout []byte, stderr string, exitCode int, err error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	runErr := cmd.Run()
	if runErr == nil {
		return outBuf.Bytes(), errBuf.String(), 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		return outBuf.Bytes(), errBuf.String(), exitErr.ExitCode(), runErr
	}
	return outBuf.Bytes(), errBuf.String(), -1, runErr
}

func mapRunSummaryAgent(harness string) string {
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case "pi", "claude", "codex", "copilot", "gemini", "agy":
		return strings.ToLower(strings.TrimSpace(harness))
	default:
		return "all"
	}
}

func selectPPIShape(override string) string {
	if v := strings.TrimSpace(override); v != "" {
		return v
	}
	return "run"
}

type runSummaryByModel struct {
	Model  string `json:"model"`
	Turns  *int   `json:"turns"`
	Tokens struct {
		Input      *int64 `json:"input"`
		CacheRead  *int64 `json:"cache_read"`
		CacheWrite *int64 `json:"cache_write"`
		Output     *int64 `json:"output"`
		Reasoning  *int64 `json:"reasoning"`
	} `json:"tokens"`
	ActualUSD              *float64 `json:"actual_usd"`
	ShadowUSD              *float64 `json:"shadow_usd"`
	BlendedUSD             *float64 `json:"blended_usd"`
	PPICostUSD             *float64 `json:"ppi_cost_usd"`
	PPIIndex               *float64 `json:"ppi_index"`
	PPIEffectiveUSDPerMTok *float64 `json:"ppi_effective_usd_per_mtok"`
}

type runSummaryOutput struct {
	SchemaVersion int                 `json:"schema_version"`
	ByModel       []runSummaryByModel `json:"by_model"`
	Tokens        struct {
		Input      *int64 `json:"input"`
		CacheRead  *int64 `json:"cache_read"`
		CacheWrite *int64 `json:"cache_write"`
		Output     *int64 `json:"output"`
		Reasoning  *int64 `json:"reasoning"`
	} `json:"tokens"`
	Cache struct {
		CacheHitPct          *float64 `json:"cache_hit_pct"`
		ColdDrops            *int     `json:"cold_drops"`
		ColdDropWindowSec    int      `json:"cold_drop_window_sec"`
		EligiblePairsUnder5m *int     `json:"eligible_pairs_under_5m"`
	} `json:"cache"`
	Activity struct {
		Turns          *int     `json:"turns"`
		ToolCalls      *int     `json:"tool_calls"`
		WallMs         *int64   `json:"wall_ms"`
		TTFTGrain      string   `json:"ttft_grain"`
		TTFTMsP50      *float64 `json:"ttft_ms_p50"`
		TTFTMsP90      *float64 `json:"ttft_ms_p90"`
		TTFTProvenance string   `json:"ttft_provenance"`
	} `json:"activity"`
	Pricing struct {
		ActualUSD              *float64 `json:"actual_usd"`
		ActualBasis            string   `json:"actual_basis"`
		ShadowUSD              *float64 `json:"shadow_usd"`
		ShadowBasis            string   `json:"shadow_basis"`
		BlendedUSD             *float64 `json:"blended_usd"`
		PPIAnchor              string   `json:"ppi_anchor"`
		PPIShapeSource         string   `json:"ppi_shape_source"`
		PPICostUSD             *float64 `json:"ppi_cost_usd"`
		PPIEffectiveUSDPerMTok *float64 `json:"ppi_effective_usd_per_mtok"`
		PPIIndex               *float64 `json:"ppi_index"`
	} `json:"pricing"`
	NullReasons map[string]string `json:"null_reasons"`
	Warnings    []string          `json:"warnings"`
}

func decodeRunSummaryJSON(data []byte, providerName string) (BacktestTelemetry, error) {
	var out runSummaryOutput
	if err := json.Unmarshal(bytes.TrimSpace(data), &out); err != nil {
		return BacktestTelemetry{}, fmt.Errorf("parse tokenbadger run-summary JSON: %w", err)
	}
	var byModel []BacktestByModelTelemetry
	if len(out.ByModel) > 0 {
		byModel = make([]BacktestByModelTelemetry, 0, len(out.ByModel))
		for _, m := range out.ByModel {
			byModel = append(byModel, BacktestByModelTelemetry{
				Model:                  m.Model,
				Turns:                  m.Turns,
				InputTokens:            m.Tokens.Input,
				CacheReadTokens:        m.Tokens.CacheRead,
				CacheWriteTokens:       m.Tokens.CacheWrite,
				OutputTokens:           m.Tokens.Output,
				ReasoningTokens:        m.Tokens.Reasoning,
				ActualUSD:              m.ActualUSD,
				ShadowUSD:              m.ShadowUSD,
				BlendedUSD:             m.BlendedUSD,
				PPICostUSD:             m.PPICostUSD,
				PPIIndex:               m.PPIIndex,
				PPIEffectiveUSDPerMTok: m.PPIEffectiveUSDPerMTok,
			})
		}
	}
	tel := BacktestTelemetry{
		AccountingProvider:     providerName,
		AccountingStatus:       "ok",
		WallMs:                 out.Activity.WallMs,
		Turns:                  out.Activity.Turns,
		ToolCalls:              out.Activity.ToolCalls,
		InputTokens:            out.Tokens.Input,
		CacheReadTokens:        out.Tokens.CacheRead,
		CacheWriteTokens:       out.Tokens.CacheWrite,
		OutputTokens:           out.Tokens.Output,
		ReasoningTokens:        out.Tokens.Reasoning,
		CacheHitPct:            out.Cache.CacheHitPct,
		ColdDrops:              out.Cache.ColdDrops,
		ColdDropWindowSec:      out.Cache.ColdDropWindowSec,
		EligiblePairsUnder5m:   out.Cache.EligiblePairsUnder5m,
		TTFTGrain:              out.Activity.TTFTGrain,
		TTFTMsP50:              out.Activity.TTFTMsP50,
		TTFTMsP90:              out.Activity.TTFTMsP90,
		TTFTProvenance:         out.Activity.TTFTProvenance,
		ActualUSD:              out.Pricing.ActualUSD,
		ActualBasis:            out.Pricing.ActualBasis,
		ShadowUSD:              out.Pricing.ShadowUSD,
		ShadowBasis:            out.Pricing.ShadowBasis,
		BlendedUSD:             out.Pricing.BlendedUSD,
		PPIAnchor:              out.Pricing.PPIAnchor,
		PPIShapeSource:         out.Pricing.PPIShapeSource,
		PPIIndex:               out.Pricing.PPIIndex,
		PPIEffectiveUSDPerMTok: out.Pricing.PPIEffectiveUSDPerMTok,
		PPICostUSD:             out.Pricing.PPICostUSD,
		ByModel:                byModel,
		NullReasons:            out.NullReasons,
		Warnings:               out.Warnings,
	}
	if tel.NullReasons == nil {
		tel.NullReasons = make(map[string]string)
	}
	return tel, nil
}

func fillTelemetryNullReasons(tel *BacktestTelemetry, reason string) {
	if tel.NullReasons == nil {
		tel.NullReasons = make(map[string]string)
	}
	setIfNil := func(isNil bool, field string) {
		if !isNil {
			return
		}
		if _, exists := tel.NullReasons[field]; !exists {
			tel.NullReasons[field] = reason
		}
	}
	setIfNil(tel.WallMs == nil, "wall_ms")
	setIfNil(tel.Turns == nil, "turns")
	setIfNil(tel.ToolCalls == nil, "tool_calls")
	setIfNil(tel.InputTokens == nil, "input_tokens")
	setIfNil(tel.CacheReadTokens == nil, "cache_read_tokens")
	setIfNil(tel.CacheWriteTokens == nil, "cache_write_tokens")
	setIfNil(tel.OutputTokens == nil, "output_tokens")
	setIfNil(tel.ReasoningTokens == nil, "reasoning_tokens")
	setIfNil(tel.CacheHitPct == nil, "cache_hit_pct")
	setIfNil(tel.ColdDrops == nil, "cold_drops")
	setIfNil(tel.TTFTMsP50 == nil, "ttft_ms_p50")
	setIfNil(tel.TTFTMsP90 == nil, "ttft_ms_p90")
	setIfNil(tel.ActualUSD == nil, "actual_usd")
	setIfNil(tel.ShadowUSD == nil, "shadow_usd")
	setIfNil(tel.BlendedUSD == nil, "blended_usd")
	setIfNil(tel.PPIIndex == nil, "ppi_index")
	setIfNil(tel.PPIEffectiveUSDPerMTok == nil, "ppi_effective_usd_per_mtok")
	setIfNil(tel.PPICostUSD == nil, "ppi_cost_usd")
}
