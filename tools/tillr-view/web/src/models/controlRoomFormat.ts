import type { ItemView, WaitingRow } from "./types";

export type CategoryLabel = "Feature" | "Fix" | "Doc" | "Maintenance";

export function formatCategoryBadge(category?: string): CategoryLabel | null {
  switch ((category ?? "").toLowerCase()) {
    case "feature": return "Feature";
    case "fix": return "Fix";
    case "doc": return "Doc";
    case "maintenance": return "Maintenance";
    default: return null;
  }
}

export type PlainStateLabel = "Running" | "Waiting" | "Blocked" | "Needs you" | "Failing" | "Landed";

export interface PlainStateBadge {
  label: PlainStateLabel;
  symbol: string;
  tone: "running" | "waiting" | "blocked" | "needs-you" | "failing" | "landed";
}

export function plainItemState(rowClass: string, projectedState?: string, why?: string): PlainStateBadge {
  if (rowClass === "landed" || projectedState === "landed") {
    return { label: "Landed", symbol: "✓", tone: "landed" };
  }
  if (rowClass === "alarm" || projectedState === "failing" || why === "gate-failed") {
    return { label: "Failing", symbol: "✕", tone: "failing" };
  }
  if (rowClass === "needs you" || rowClass === "needs a cause") {
    return { label: "Needs you", symbol: "▲", tone: "needs-you" };
  }
  if (rowClass === "moving" || projectedState === "running") {
    return { label: "Running", symbol: "▶", tone: "running" };
  }
  if (rowClass === "waits on work" || projectedState === "blocked") {
    return { label: "Blocked", symbol: "⏸", tone: "blocked" };
  }
  return { label: "Waiting", symbol: "◷", tone: "waiting" };
}

export function milestoneBucket(raw?: string): string {
  const trimmed = (raw ?? "").trim();
  if (!trimmed || trimmed === "Unmilestoned") return "Unmilestoned";
  if (trimmed === "Fixer" || trimmed === "Fixers") return "Fixers";
  if (trimmed === "Request" || trimmed === "Requests") return "Requests";
  return trimmed;
}

export function formatDurationMS(ms?: number | null): string | null {
  if (ms === null || ms === undefined || !Number.isFinite(ms) || ms < 0) return null;
  const totalSec = Math.round(ms / 1000);
  if (totalSec < 60) return `${totalSec}s`;
  const mins = Math.floor(totalSec / 60);
  const secs = totalSec % 60;
  if (mins < 60) return secs > 0 ? `${mins}m ${secs}s` : `${mins}m`;
  const hrs = Math.floor(mins / 60);
  const remMins = mins % 60;
  return remMins > 0 ? `${hrs}h ${remMins}m` : `${hrs}h`;
}

export function plainSkipReason(row: WaitingRow, itemsById: Map<string, ItemView>): string {
  const questions = row.question_refs && row.question_refs.length > 0 ? row.question_refs : row.question_holds;
  if (questions && questions.length > 0) {
    const first = questions[0];
    const docName = first.title || first.ref || row.document || "linked design doc";
    return `Waiting on open question in ${docName}`;
  }
  if (row.blocked_on && row.blocked_on.length > 0) {
    const names = row.blocked_on.map(b => {
      if (typeof b === "string") return itemsById.get(b)?.title || b;
      return (b.target ? itemsById.get(b.target)?.title : undefined) || b.name || b.display || b.target || "prerequisite";
    });
    return `Waiting on ${names.join(", ")}`;
  }
  if (row.human_phrase) {
    if (row.why === "shared-path-held") return "Shares files with active lane";
    return row.human_phrase;
  }
  if (row.why === "shared-path-held") return "Shares files with active lane";
  if (row.why === "ready") return "Ready to run";
  if (row.why === "not yet planned") return "Waiting for next planning cycle";
  if (row.why) return row.why;
  return "Waiting";
}
