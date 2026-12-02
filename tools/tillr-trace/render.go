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
	if len(result.Turns) > 0 {
		var total float64
		var tokens int64
		for _, turn := range result.Turns {
			if turn.CostUSD != nil {
				total += *turn.CostUSD
			}
			if turn.TokensOut != nil {
				tokens += *turn.TokensOut
			}
		}
		lines = append(lines, fmt.Sprintf("  asked: %d model turn(s), %d output token(s), $%.6f", len(result.Turns), tokens, total))
	}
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

func renderCost(rows []CostRow) string {
	if len(rows) == 0 {
		return "cost: no llm.turn row — no run log held a model turn (see `audit <run-id>`)"
	}
	head := fmt.Sprintf("%-22s %-58s %4s %5s %8s %8s %9s %7s %6s %10s",
		"lane", "route", "runs", "retry", "wall_s", "tok_in", "cache_r", "tok_out", "think", "cost_usd")
	lines := []string{head}
	for _, row := range rows {
		lane := row.Lane
		if len(lane) > 22 {
			lane = lane[:22]
		}
		wallStr := "0"
		if row.LLMWallS != 0 {
			wallStr = strconv.FormatFloat(row.LLMWallS, 'f', -1, 64)
		}
		lines = append(lines, fmt.Sprintf(
			"%-22s %-58s %4d %5d %8s %8d %9d %7d %6d %10.6f",
			lane, row.Route, row.Runs, row.RetryTurns, wallStr,
			row.TokIn, row.TokCacheR, row.TokOut, row.TokThink, row.CostUSD,
		))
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
