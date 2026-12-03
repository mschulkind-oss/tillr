package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

func pyStr(p *string) string {
	if p == nil {
		return "None"
	}
	return *p
}

func pyInt(p *int64) string {
	if p == nil {
		return "None"
	}
	return strconv.FormatInt(*p, 10)
}

func pyFloat(p *float64) string {
	if p == nil {
		return "None"
	}
	return strconv.FormatFloat(*p, 'g', -1, 64)
}

func sliceClock(ts string) string {
	if len(ts) <= 11 {
		return ""
	}
	end := 23
	if len(ts) < end {
		end = len(ts)
	}
	return ts[11:end]
}

func slice19(ts string) string {
	if len(ts) <= 19 {
		return ts
	}
	return ts[:19]
}

func renderTick(result TickResult) string {
	if result.TickID == "" {
		return fmt.Sprintf("tick: no rows (%s)", result.Reason)
	}
	lines := []string{fmt.Sprintf("tick %s — %d observed row(s)", result.TickID, len(result.Rows))}
	if len(result.Rows) == 0 {
		lines = append(lines, "  (no obs.event row carries this tick_id; the store answered nothing either — an empty tick, not a verified quiet one)")
	}
	for _, row := range result.Rows {
		clock := sliceClock(row.TS)
		ec := ""
		if row.ExitCode != nil {
			ec = fmt.Sprintf(" rc=%d", *row.ExitCode)
		}
		lane := "-"
		if row.Lane != nil && *row.Lane != "" {
			lane = *row.Lane
		}
		item := "-"
		if row.Item != nil && *row.Item != "" {
			item = *row.Item
		}
		summary := ""
		if row.Summary != nil {
			summary = *row.Summary
		}
		lines = append(lines, fmt.Sprintf("  %s %-8s %-5s %-16s %s%s", clock, lane, item, row.Kind, summary, ec))
	}
	return strings.Join(lines, "\n")
}

func renderAudit(result *AuditResult) string {
	if result == nil {
		return "audit: no run row — no store row and no trace directory for that run-id"
	}
	run := result.Run
	lines := []string{
		fmt.Sprintf("run %s  lane=%s item=%s store_state=%s exit=%s",
			run.RunID, pyStr(run.LaneID), pyStr(run.ItemID), pyStr(run.StoreState), pyInt(run.ExitCode)),
		fmt.Sprintf("  log %s [%s]  proc [%s]",
			pyStr(run.LogPath), pyStr(run.LogState), pyStr(run.ProcState)),
		fmt.Sprintf("  base_sha=%s head_sha=%s tree_sha=%s",
			pyStr(run.BaseSHA), pyStr(run.HeadSHA), pyStr(run.TreeSHA)),
	}
	if run.Detail != "" {
		lines = append(lines, fmt.Sprintf("  detail: %s", run.Detail))
	}
	for _, note := range result.Unreadable {
		lines = append(lines, fmt.Sprintf("  unreadable: %s", note))
	}
	if result.RecordPath != nil && *result.RecordPath != "" {
		lines = append(lines, fmt.Sprintf("  run_record %s", *result.RecordPath))
	}
	tokStr := "not recorded"
	if result.TokensTotal != nil {
		tokStr = strconv.FormatInt(*result.TokensTotal, 10)
	}
	costStr := "not recorded"
	if result.CostUSD != nil {
		costStr = fmt.Sprintf("$%.6f", *result.CostUSD)
	}
	lines = append(lines, fmt.Sprintf("  asked: %d model turn(s), tokens=%s, cost=%s", len(result.Turns), tokStr, costStr))
	limitTurns := len(result.Turns)
	if limitTurns > 10 {
		limitTurns = 10
	}
	for _, turn := range result.Turns[:limitTurns] {
		lines = append(lines, fmt.Sprintf("    turn %s thinking=%s in=%s out=%s $%s %sms",
			pyStr(turn.Model), pyStr(turn.Thinking), pyInt(turn.TokensIn),
			pyInt(turn.TokensOut), pyFloat(turn.CostUSD), pyInt(turn.DurationMs)))
	}
	if len(result.Commands) > 0 {
		lines = append(lines, fmt.Sprintf("  ran: %d observed call(s)", len(result.Commands)))
	}
	limitCmds := len(result.Commands)
	if limitCmds > 25 {
		limitCmds = 25
	}
	for _, cmd := range result.Commands[:limitCmds] {
		ec := ""
		if cmd.ExitCode != nil {
			ec = fmt.Sprintf(" rc=%d", *cmd.ExitCode)
		}
		summary := ""
		if cmd.Summary != nil {
			summary = *cmd.Summary
		}
		lines = append(lines, fmt.Sprintf("    %s %-10s %s%s", sliceClock(cmd.TS), cmd.Kind, summary, ec))
	}
	if len(result.Claims) > 0 {
		lines = append(lines, "  claims:")
	}
	for _, claim := range result.Claims {
		reason := ""
		if claim.DiscrepancyReason != "" {
			reason = " — " + claim.DiscrepancyReason
		}
		lines = append(lines, fmt.Sprintf("    %-10s %-14s %s%s", claim.ObservedStatus, claim.ClaimKind, claim.ClaimText, reason))
	}
	return strings.Join(lines, "\n")
}

func renderCost(report CostReport) string {
	if len(report.Rows) == 0 {
		return "cost: no llm.turn row — no run log held a model turn (see `audit <run-id>`)"
	}
	head := fmt.Sprintf("%-22s %-58s %4s %5s %8s %12s %12s %12s %12s %12s %12s",
		"lane", "route", "runs", "retry", "wall_s", "tokens", "tok_in", "cache_r", "tok_out", "think", "cost_usd")
	lines := []string{head}
	for _, row := range report.Rows {
		lane := row.Lane
		if len(lane) > 22 {
			lane = lane[:22]
		}
		wallStr := "0"
		if row.LLMWallS != 0 {
			wallStr = strconv.FormatFloat(row.LLMWallS, 'f', -1, 64)
		}
		tokTotalStr := "not recorded"
		if row.HasTokens {
			tokTotalStr = strconv.FormatInt(row.TokTotal, 10)
		}
		tokInStr, cacheRStr, tokOutStr, thinkStr := "not recorded", "not recorded", "not recorded", "not recorded"
		if row.HasBreakdown {
			tokInStr = strconv.FormatInt(row.TokIn, 10)
			cacheRStr = strconv.FormatInt(row.TokCacheR, 10)
			tokOutStr = strconv.FormatInt(row.TokOut, 10)
			thinkStr = strconv.FormatInt(row.TokThink, 10)
		}
		costStr := "not recorded"
		if row.CostUSD != nil {
			costStr = fmt.Sprintf("%.6f", *row.CostUSD)
		}
		lines = append(lines, fmt.Sprintf(
			"%-22s %-58s %4d %5d %8s %12s %12s %12s %12s %12s %12s",
			lane, row.Route, row.Runs, row.RetryTurns, wallStr,
			tokTotalStr, tokInStr, cacheRStr, tokOutStr, thinkStr, costStr,
		))
	}
	totalStr := "not recorded"
	if report.TotalCost != nil {
		totalStr = fmt.Sprintf("$%.6f", *report.TotalCost)
	}
	lines = append(lines, fmt.Sprintf("total: %s", totalStr))
	if len(report.Models) > 0 {
		lines = append(lines, "per-model:")
		lines = append(lines, fmt.Sprintf("%-40s %4s %12s %12s", "model", "runs", "tokens", "cost_usd"))
		for _, m := range report.Models {
			tokStr := "not recorded"
			if m.Tokens != nil {
				tokStr = strconv.FormatInt(*m.Tokens, 10)
			}
			costStr := "not recorded"
			if m.CostUSD != nil {
				costStr = fmt.Sprintf("%.6f", *m.CostUSD)
			}
			lines = append(lines, fmt.Sprintf("%-40s %4d %12s %12s", m.Model, m.Runs, tokStr, costStr))
		}
	}
	lines = append(lines, "(retry = turns whose stop_reason is error/abort; llm.retry rows are Slice 3, so a 429 retried inside one turn is not counted)")
	return strings.Join(lines, "\n")
}

func renderDiscrepancies(rows []DiscrepancyRow, includeUnverified bool) string {
	if len(rows) == 0 {
		what := "disproved claim"
		if includeUnverified {
			what = "claim"
		}
		return fmt.Sprintf("discrepancies: none (no %s in the runs read)", what)
	}
	lines := []string{fmt.Sprintf("discrepancies: %d row(s)", len(rows))}
	for _, row := range rows {
		lines = append(lines, fmt.Sprintf("  %s %-10s %s %-14s %s",
			slice19(row.ObservedAt), row.ObservedStatus, row.RunID, row.ClaimKind, row.ClaimText))
		if row.DiscrepancyReason != "" {
			lines = append(lines, fmt.Sprintf("      %s", row.DiscrepancyReason))
		}
	}
	return strings.Join(lines, "\n")
}

func renderSlowRun(r SlowRunReport) string {
	lines := []string{
		fmt.Sprintf("slow run %s  total_wall_ms=%d  unaccounted_ms=%d  procs=%d",
			r.RunID, r.TotalWallMS, r.UnaccountedMS, r.ProcSummary.TotalProcs),
	}
	if r.CheckFilter != "" {
		lines[0] += "  check=" + r.CheckFilter
	}
	if len(r.Phases) > 0 {
		lines = append(lines, "phases:")
		lines = append(lines, fmt.Sprintf("  %-14s %10s %8s %8s", "phase", "wall_ms", "share%", "exit"))
		for _, ph := range r.Phases {
			exitStr := "-"
			if ph.ExitCode != nil {
				exitStr = strconv.Itoa(*ph.ExitCode)
			}
			lines = append(lines, fmt.Sprintf("  %-14s %10d %7.2f%% %8s", ph.Phase, ph.WallMS, ph.SharePct, exitStr))
		}
	}
	if len(r.GateChecks) > 0 {
		lines = append(lines, "gate_checks:")
		lines = append(lines, fmt.Sprintf("  %-24s %-8s %-6s %10s %10s %s", "check_id", "exec", "res", "wall_ms", "cpu_ms", "cpu_source"))
		for _, ch := range r.GateChecks {
			lines = append(lines, fmt.Sprintf("  %-24s %-8s %-6s %10d %10d %s",
				ch.CheckID, ch.Execution, ch.Result, ch.WallMS, ch.CPUTimeMS, ch.CPUSource))
		}
	}
	if len(r.Bottlenecks) > 0 {
		lines = append(lines, "bottlenecks:")
		for _, b := range r.Bottlenecks {
			lines = append(lines, fmt.Sprintf("  %-16s %-24s %s", b.Kind, b.Name, b.Detail))
		}
	}
	if len(r.Unreadable) > 0 {
		lines = append(lines, "unreadable:")
		for _, u := range r.Unreadable {
			lines = append(lines, fmt.Sprintf("  %-28s [%s] %s", u.Artifact, u.State, u.Detail))
		}
	}
	return strings.Join(lines, "\n")
}

func renderSlowAggregate(r SlowAggregateReport) string {
	header := fmt.Sprintf("slow aggregate: %d run(s) scanned (requested=%d)", r.RunsScanned, r.RunsRequested)
	if r.CheckFilter != "" {
		header += "  check=" + r.CheckFilter
	}
	lines := []string{header}
	if len(r.Phases) > 0 {
		lines = append(lines, "phases:")
		lines = append(lines, fmt.Sprintf("  %-14s %6s %10s %10s %10s", "phase", "count", "p50_ms", "p95_ms", "max_ms"))
		for _, ph := range r.Phases {
			lines = append(lines, fmt.Sprintf("  %-14s %6d %10d %10d %10d", ph.Phase, ph.Count, ph.P50WallMS, ph.P95WallMS, ph.MaxWallMS))
		}
	}
	if len(r.GateChecks) > 0 {
		lines = append(lines, "gate_checks:")
		lines = append(lines, fmt.Sprintf("  %-24s %5s %9s %9s %9s %9s %8s %9s",
			"check_id", "runs", "p50_wall", "p95_wall", "p50_cpu", "p95_cpu", "cpu_over", "wall_over"))
		for _, ch := range r.GateChecks {
			lines = append(lines, fmt.Sprintf("  %-24s %5d %9d %9d %9d %9d %8d %9d",
				ch.CheckID, ch.Runs, ch.P50WallMS, ch.P95WallMS, ch.P50CPUTimeMS, ch.P95CPUTimeMS,
				ch.CPUBudgetOverruns, ch.WallTargetOverruns))
		}
	}
	if len(r.TopTests) > 0 {
		lines = append(lines, "top_tests:")
		lines = append(lines, fmt.Sprintf("  %-20s %-36s %5s %8s %8s %8s", "check_id", "test", "occ", "p50_ms", "p95_ms", "max_ms"))
		for _, tt := range r.TopTests {
			name := tt.Test
			if tt.Package != "" {
				name = tt.Package + "." + tt.Test
			}
			lines = append(lines, fmt.Sprintf("  %-20s %-36s %5d %8d %8d %8d",
				tt.CheckID, name, tt.Occurrences, tt.P50ElapsedMS, tt.P95ElapsedMS, tt.MaxElapsedMS))
		}
	}
	if len(r.StructuralCounts) > 0 {
		lines = append(lines, "structural_counts:")
		keys := make([]string, 0, len(r.StructuralCounts))
		for k := range r.StructuralCounts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			lines = append(lines, fmt.Sprintf("  %-26s %d", k, r.StructuralCounts[k]))
		}
	}
	if len(r.Unreadable) > 0 {
		lines = append(lines, "unreadable:")
		for _, u := range r.Unreadable {
			lines = append(lines, fmt.Sprintf("  %s %-28s [%s] %s", u.RunID, u.Artifact, u.State, u.Detail))
		}
	}
	return strings.Join(lines, "\n")
}

func renderCPU(r CPUReport) string {
	var lines []string
	header := "cpu summary"
	if r.Since != "" {
		header += " since=" + r.Since
	}
	if len(r.Sources) > 0 {
		header += " sources=" + strings.Join(r.Sources, ",")
	}
	lines = append(lines, header)

	g := r.GateCPU
	lines = append(lines, "pre-gate vs post-gate:")
	preShare := "-"
	if g.PreGateSharePct != nil {
		preShare = fmt.Sprintf("%.1f%%", *g.PreGateSharePct)
	}
	postShare := "-"
	if g.PostGateSharePct != nil {
		postShare = fmt.Sprintf("%.1f%%", *g.PostGateSharePct)
	}
	ratio := "-"
	if g.PreToPostRatio != nil {
		ratio = fmt.Sprintf("%.2fx", *g.PreToPostRatio)
	}
	lines = append(lines, fmt.Sprintf("  %-12s %12s %6s %8s", "gate", "cpu_ms", "runs", "share"))
	lines = append(lines, fmt.Sprintf("  %-12s %12d %6d %8s", "pre-gate", g.PreGateCPUMS, g.PreGateRuns, preShare))
	lines = append(lines, fmt.Sprintf("  %-12s %12d %6d %8s", "post-gate", g.PostGateCPUMS, g.PostGateRuns, postShare))
	lines = append(lines, fmt.Sprintf("  %-12s %12d %6d %8s", "total", g.TotalGateCPUMS, g.PreGateRuns+g.PostGateRuns, "ratio="+ratio))

	lines = append(lines, "per-lane cpu_ms:")
	if len(r.Lanes) == 0 {
		lines = append(lines, "  (no per-lane CPU measurements recorded)")
	} else {
		lines = append(lines, fmt.Sprintf("  %-18s %10s %10s %10s %10s %12s %10s",
			"lane_id", "agent_ms", "build_ms", "pre_gate", "post_gate", "staging_git", "total_ms"))
		for _, lane := range r.Lanes {
			lines = append(lines, fmt.Sprintf("  %-18s %10d %10d %10d %10d %12d %10d",
				lane.LaneID, lane.AgentMS, lane.BuildMS, lane.PreGateMS, lane.PostGateMS, lane.StagingGitMS, lane.TotalMS))
		}
		t := r.LanesTotal
		lines = append(lines, fmt.Sprintf("  %-18s %10d %10d %10d %10d %12d %10d",
			"total", t.AgentMS, t.BuildMS, t.PreGateMS, t.PostGateMS, t.StagingGitMS, t.TotalMS))
	}
	return strings.Join(lines, "\n")
}
