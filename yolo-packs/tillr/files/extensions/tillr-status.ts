/**
 * Live tillr status widget for Pi (below-editor panel).
 *
 * Completely inert when `.tillr/state.db` is absent, in headless/non-UI sessions,
 * or inside tillr/subagent child workers. Shells out exclusively to
 * `tillr-view statusline --store <cwd>/.tillr/state.db --json` (never touching
 * `.tillr/state.db` directly) and degrades gracefully when `tillr-view` or the
 * store is absent.
 */

import { execFile } from "node:child_process";
import { existsSync, readFileSync, statSync } from "node:fs";
import { dirname, join } from "node:path";
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";

const ANSI_SGR_RE = /\x1b\[[0-9;]*m/g;

export const WIDGET_KEY = "tillr-status";
export const TILLR_PI_STATUS_HOST_SYMBOL = Symbol.for("tillr.pi-status.v1");
export const LOWER_PANEL_PRIORITY = 30;
export const POLL_INTERVAL_MS = 3_000;
export const DISCOVERY_INITIAL_INTERVAL_MS = 3_000;
export const DISCOVERY_MAX_INTERVAL_MS = 15_000;
export const TICK_INTERVAL_MS = 1_000;
export const QUIET_AFTER_MS = 30_000;
export const STALLED_AFTER_MS = 60_000;
export const LONG_GATE_AFTER_MS = 300_000;
export const EXEC_TIMEOUT_MS = 5_000;
export const SLOW_PROBE_MAX_FAILURES = 2;
export const SLOW_PROBE_MAX_AGE_MS = 90_000;
export const STATUSLINE_CACHE_TTL_MS = 30_000;
export const FAILURE_BACKOFF_CAP_MS = 30_000;
export const MAX_VISIBLE_LANES = 6;
/** Explicit warning shown whenever no live loop owns the store, even while worker runs remain. */
export const LOOP_STOPPED_SEGMENT = "⚠ LOOP STOPPED";
export const TWO_COLUMN_MIN_WIDTH = 140;
const EXEC_MAX_BUFFER = 256 * 1024;

/** Compact summary of one active lane emitted by `tillr-view statusline --json`. */
export interface TillrStatuslineLane {
	lane: string;
	item_id: string;
	title: string;
	seat?: string;
	elapsed_ms?: number;
	elapsed?: string;
	turns?: number;
	cost_usd?: number;
	spent?: string;
	log_path?: string;
	state: string;
	/** Age in ms of the lane log's last write when the payload was produced. */
	last_activity_ms?: number;
	step?: string;
	/** Worker state from the log tail: tool, streaming, thinking, or waiting. */
	activity?: string;
	tool?: string;
	tool_target?: string;
}

/** Local clock context that lets lane rows keep counting between polls. */
export interface TillrLiveClock {
	nowMs: number;
	receivedAtMs: number;
}

/** Structured JSON payload emitted by `tillr-view statusline --json`. */
export interface TillrStatuslinePayload {
	text: string;
	revision?: string;
	running_lanes: number;
	examining_lanes?: number;
	occupied_lanes?: number;
	max_examining_age_ms?: number;
	target_lanes: number;
	queued: number;
	blocked: number;
	alarms: number;
	congestion_state: string;
	cache_hit_pct: number;
	time_goodput_pct: number;
	gate_queue_wait_p50_ms: number;
	/** False when no live loop session owns the store. Absent from payloads that do not state it. */
	loop_active?: boolean;
	lanes?: TillrStatuslineLane[];
}

export interface TillrPollHealth {
	status: "ok" | "slow_probe";
	consecutiveFailures?: number;
	lastSuccessAgeMs?: number;
	error?: string;
}

export interface TillrPiStatusSnapshot {
	cwd: string;
	storePath: string;
	payload: TillrStatuslinePayload | null;
	health: TillrPollHealth;
	enabled: boolean;
	updatedAtMs: number;
}

export type TillrStatusListener = (snapshot: TillrPiStatusSnapshot) => void;

export interface TillrFooterRenderContext {
	snapshot: TillrPiStatusSnapshot;
	width: number;
	theme?: ThemeLike;
	defaultLines: string[];
}

export interface TillrFooterHook {
	id: string;
	priority?: number;
	/**
	 * Return lines to render for the statusline widget, `[]` to suppress the default
	 * widget (e.g. when rendering in a custom footer), or `null`/`undefined` to defer.
	 */
	render(ctx: TillrFooterRenderContext): string[] | null | undefined;
}

export interface TillrInspectorContext {
	snapshot: TillrPiStatusSnapshot;
	args?: string;
	ctx?: ExtensionContext | null;
}

export interface TillrInspectorHook {
	id: string;
	label?: string;
	priority?: number;
	open(ctx: TillrInspectorContext): void | Promise<void>;
}

/**
 * Generic Pi plugin host exposed on `globalThis[Symbol.for("tillr.pi-status.v1")]`.
 * Downstream extensions can subscribe to statusline snapshots, query the latest
 * snapshot, and register footer or inspector hooks without coupling to tillr internals.
 */
export interface TillrPiStatusHost {
	readonly version: 1;
	getSnapshot(): TillrPiStatusSnapshot | null;
	subscribe(listener: TillrStatusListener, options?: { immediate?: boolean }): () => void;
	refresh(): Promise<TillrPiStatusSnapshot | null>;
	registerFooterHook(hook: TillrFooterHook): () => void;
	registerInspectorHook(hook: TillrInspectorHook): () => void;
	openInspector(args?: string): Promise<boolean>;
	getFooterHooks(): readonly TillrFooterHook[];
	getInspectorHooks(): readonly TillrInspectorHook[];
}

export function getTillrPiStatusHost(
	target: Record<symbol, unknown> = globalThis as unknown as Record<symbol, unknown>,
): TillrPiStatusHost | undefined {
	return target[TILLR_PI_STATUS_HOST_SYMBOL] as TillrPiStatusHost | undefined;
}

export interface FetchStatuslineResult {
	payload: TillrStatuslinePayload | null;
	missingBinary?: boolean;
	error?: string;
}

export interface ThemeLike {
	fg(color: string, text: string): string;
}

export interface RegisterTillrStatusDeps {
	checkExists?: (path: string) => boolean;
	fetchStatusline?: (storePath: string, cwd: string) => Promise<FetchStatuslineResult>;
	intervalMs?: number;
	discoveryIntervalMs?: number;
	discoveryMaxIntervalMs?: number;
	now?: () => number;
	env?: Record<string, string | undefined>;
	hostTarget?: Record<symbol, unknown>;
}

export function decideSessionMode(input: {
	disposed: boolean;
	enabled: boolean;
	hasUI: boolean;
	storeExists: boolean;
}): "inactive" | "discovering" | "polling" {
	if (input.disposed || !input.enabled || !input.hasUI) return "inactive";
	return input.storeExists ? "polling" : "discovering";
}

export function nextDiscoveryDelayMs(
	absentProbes: number,
	initialMs: number,
	maxMs: number,
): number {
	const safeInitial =
		Number.isFinite(initialMs) && initialMs > 0
			? Math.max(1, Math.floor(initialMs))
			: DISCOVERY_INITIAL_INTERVAL_MS;
	const safeMax =
		Number.isFinite(maxMs) && maxMs > 0
			? Math.max(safeInitial, Math.floor(maxMs))
			: Math.max(safeInitial, DISCOVERY_MAX_INTERVAL_MS);
	const safeCount =
		Number.isFinite(absentProbes) && absentProbes > 0
			? Math.min(Math.floor(absentProbes), 16)
			: 0;
	return Math.min(safeMax, safeInitial * 2 ** safeCount);
}


export function visibleWidth(text: string): number {
	return [...text.replace(ANSI_SGR_RE, "")].length;
}

export function truncateToWidth(text: string, maxWidth: number, ellipsis = "…"): string {
	if (maxWidth <= 0) return "";
	if (visibleWidth(text) <= maxWidth) return text;
	const ellipsisWidth = [...ellipsis].length;
	const target = Math.max(0, maxWidth - ellipsisWidth);
	let out = "";
	let count = 0;
	let i = 0;
	let sawAnsi = false;
	while (i < text.length && count < target) {
		if (text[i] === "\x1b" && text[i + 1] === "[") {
			const end = text.indexOf("m", i + 2);
			if (end !== -1) {
				out += text.slice(i, end + 1);
				sawAnsi = true;
				i = end + 1;
				continue;
			}
		}
		const cp = text.codePointAt(i)!;
		const ch = String.fromCodePoint(cp);
		out += ch;
		count++;
		i += ch.length;
	}
	return `${out}${ellipsis}${sawAnsi ? "\x1b[0m" : ""}`;
}

function asNumber(value: unknown): number {
	return typeof value === "number" && Number.isFinite(value) ? value : 0;
}

function asString(value: unknown): string {
	return typeof value === "string" ? value : "";
}

function asOptionalNumber(value: unknown): number | undefined {
	return typeof value === "number" && Number.isFinite(value) ? value : undefined;
}

function asOptionalString(value: unknown): string | undefined {
	return typeof value === "string" && value.length > 0 ? value : undefined;
}

function parseStatuslineLane(raw: unknown): TillrStatuslineLane | null {
	if (!raw || typeof raw !== "object") return null;
	const rec = raw as Record<string, unknown>;
	const lane: TillrStatuslineLane = {
		lane: asString(rec.lane),
		item_id: asString(rec.item_id),
		title: asString(rec.title),
		state: asString(rec.state) || "running",
	};
	const seat = asOptionalString(rec.seat);
	if (seat !== undefined) lane.seat = seat;
	const elapsedMs = asOptionalNumber(rec.elapsed_ms);
	if (elapsedMs !== undefined) lane.elapsed_ms = elapsedMs;
	const elapsed = asOptionalString(rec.elapsed);
	if (elapsed !== undefined) lane.elapsed = elapsed;
	const turns = asOptionalNumber(rec.turns);
	if (turns !== undefined) lane.turns = turns;
	const costUsd = asOptionalNumber(rec.cost_usd);
	if (costUsd !== undefined) lane.cost_usd = costUsd;
	const spent = asOptionalString(rec.spent);
	if (spent !== undefined) lane.spent = spent;
	const logPath = asOptionalString(rec.log_path);
	if (logPath !== undefined) lane.log_path = logPath;
	const lastActivity = asOptionalNumber(rec.last_activity_ms);
	if (lastActivity !== undefined) lane.last_activity_ms = lastActivity;
	for (const key of ["step", "activity", "tool", "tool_target"] as const) {
		const v = asOptionalString(rec[key]);
		if (v !== undefined) lane[key] = v;
	}
	return lane;
}

/**
 * Parse the last JSON object line emitted by `tillr-view statusline --json`.
 * Returns null on empty or malformed output.
 */
export function parseStatuslineOutput(stdout: string): TillrStatuslinePayload | null {
	const lines = stdout.split(/\r?\n/);
	for (let i = lines.length - 1; i >= 0; i--) {
		const trimmed = lines[i]?.trim();
		if (!trimmed || !trimmed.startsWith("{")) continue;
		try {
			const raw = JSON.parse(trimmed) as Record<string, unknown>;
			if (typeof raw.text !== "string") continue;
			const payload: TillrStatuslinePayload = {
				text: raw.text,
				running_lanes: asNumber(raw.running_lanes),
				target_lanes: asNumber(raw.target_lanes),
				queued: asNumber(raw.queued),
				blocked: asNumber(raw.blocked),
				alarms: asNumber(raw.alarms),
				congestion_state: asString(raw.congestion_state),
				cache_hit_pct: asNumber(raw.cache_hit_pct),
				time_goodput_pct: asNumber(raw.time_goodput_pct),
				gate_queue_wait_p50_ms: asNumber(raw.gate_queue_wait_p50_ms),
			};
			for (const key of ["examining_lanes", "occupied_lanes", "max_examining_age_ms"] as const) {
				const value = asOptionalNumber(raw[key]);
				if (value !== undefined) payload[key] = value;
			}
			if (typeof raw.revision === "string") payload.revision = raw.revision;
			if (typeof raw.loop_active === "boolean") payload.loop_active = raw.loop_active;
			if (Array.isArray(raw.lanes)) {
				payload.lanes = raw.lanes
					.map((entry) => parseStatuslineLane(entry))
					.filter((entry): entry is TillrStatuslineLane => entry !== null);
			}
			return payload;
		} catch {
			// Skip non-JSON diagnostic lines.
		}
	}
	return null;
}

/**
 * Read `<store_dir>/statusline.json` if it is fresh and its recorded `state.db` / `state.db-wal`
 * mtimes still match the files on disk. Returns null on miss/mismatch.
 */
export function readFreshStatuslineCache(
	storePath: string,
	nowMs = Date.now(),
): TillrStatuslinePayload | null {
	try {
		const dir = dirname(storePath);
		const raw = readFileSync(join(dir, "statusline.json"), "utf8");
		const snap = JSON.parse(raw) as {
			updated_at_ms?: number;
			state_mtime_ms?: number;
			wal_mtime_ms?: number;
			payload?: unknown;
		};
		if (typeof snap?.updated_at_ms !== "number") return null;
		const ageMs = nowMs - snap.updated_at_ms;
		if (ageMs > STATUSLINE_CACHE_TTL_MS || ageMs < -5_000) return null;
		const stateMtimeMs = Math.trunc(statSync(storePath).mtimeMs);
		let walMtimeMs = 0;
		try {
			walMtimeMs = Math.trunc(statSync(`${storePath}-wal`).mtimeMs);
		} catch {
			walMtimeMs = 0;
		}
		if (stateMtimeMs !== Math.trunc(snap.state_mtime_ms ?? 0)) return null;
		if (walMtimeMs !== Math.trunc(snap.wal_mtime_ms ?? 0)) return null;
		return parseStatuslineOutput(JSON.stringify(snap.payload));
	} catch {
		return null;
	}
}

/**
 * Invoke `tillr-view statusline --store <storePath> --json` asynchronously.
 * Checks `<store_dir>/statusline.json` first for sub-millisecond reads when fresh.
 * Never accesses `.tillr/state.db` directly.
 *
 * External contract: exported for the external `agy-tillr-status.mjs`
 * Antigravity footer adapter; keep this export and its signature intact.
 */
export function fetchStatusline(
	storePath: string,
	cwd: string,
	timeoutMs = EXEC_TIMEOUT_MS,
): Promise<FetchStatuslineResult> {
	const cached = readFreshStatuslineCache(storePath);
	if (cached) {
		return Promise.resolve({ payload: cached });
	}
	return new Promise((resolve) => {
		execFile(
			"tillr-view",
			["statusline", "--store", storePath, "--json"],
			{
				cwd,
				timeout: timeoutMs,
				maxBuffer: EXEC_MAX_BUFFER,
			},
			(err, stdout) => {
				if (err) {
					const code = (err as NodeJS.ErrnoException).code;
					resolve({
						payload: null,
						missingBinary: code === "ENOENT",
						error: err.message,
					});
					return;
				}
				const payload = parseStatuslineOutput(stdout);
				if (!payload) {
					resolve({ payload: null, error: "invalid statusline JSON" });
					return;
				}
				resolve({ payload });
			},
		);
	});
}

function styleSegment(
	segment: string,
	fg: (color: string, text: string) => string,
	loopStopped = false,
): string {
	const trimmed = segment.trim();
	if (!trimmed) return "";

	const tillrPrefix = trimmed.match(/^(tillr(?:@[0-9a-f]+)?) (.*)$/i);
	if (tillrPrefix) {
		const [, label, rest] = tillrPrefix;
		if (rest === "stopped" || rest === "idle") {
			return `${fg("accent", label)} ${fg("dim", rest)}`;
		}
		if (rest === "paused") {
			return `${fg("accent", label)} ${fg("warning", "paused")}`;
		}
		// A stopped loop's lane counts describe orphaned work, not a healthy loop.
		return `${fg("accent", label)} ${fg(loopStopped ? "warning" : "success", rest)}`;
	}
	if (trimmed.startsWith("⚠")) {
		return fg("error", trimmed);
	}
	if (trimmed === "red" || trimmed.startsWith("red ") || trimmed.startsWith("✗ red")) {
		return fg("error", trimmed);
	}
	if (trimmed === "green" || trimmed.startsWith("green ") || trimmed.startsWith("✓ green")) {
		return fg("success", trimmed);
	}
	if (trimmed.startsWith("gate age ") || /^\d+ gating$/.test(trimmed)) {
		return fg("warning", trimmed);
	}
	if (trimmed === "slow" || trimmed === "stale" || trimmed.startsWith("stalled ") || trimmed.startsWith("slow (")) {
		return fg("warning", trimmed);
	}
	if (trimmed.startsWith("starved:") || trimmed === "congested") {
		return fg("warning", trimmed);
	}
	if (trimmed.endsWith(" blocked") || trimmed.endsWith(" held") || trimmed.endsWith(" (fallback)")) {
		return fg("warning", trimmed);
	}
	return fg("muted", trimmed);
}

function formatCompactElapsed(ms: number): string {
	const totalSeconds = Math.max(0, Math.floor(ms / 1_000));
	const seconds = totalSeconds % 60;
	if (totalSeconds < 60) return `${totalSeconds}s`;
	const minutes = Math.floor(totalSeconds / 60) % 60;
	const pad = (n: number) => String(n).padStart(2, "0");
	if (totalSeconds < 3_600) return `${Math.floor(totalSeconds / 60)}m${pad(seconds)}s`;
	return `${Math.floor(totalSeconds / 3_600)}h${pad(minutes)}m${pad(seconds)}s`;
}

interface LaneRowCells {
	seat: string;
	seatColor: string;
	elapsed: string;
	elapsedColor: string;
	turn: string;
	cost: string;
	activity: string;
	activityColor: string;
	title: string;
}

interface LaneColumnWidths {
	seat: number;
	elapsed: number;
	turn: number;
	cost: number;
	activity: number;
	title: number;
}

function cleanLaneTitle(lane: TillrStatuslineLane): string {
	let title = lane.title.trim();
	if (!title) return lane.item_id.trim() || lane.lane.trim() || "lane";
	title = title.replace(/^bash\s+cd\s+\S+(?:\s*(?:&&|;)\s*)?/i, "");
	if (/^item-request-[\w-]+$/i.test(lane.item_id.trim())) {
		title = title.replace(new RegExp(`^${lane.item_id.trim().replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}\\s*(?:[:—-]\\s*)?`, "i"), "");
	}
	return title.trim() || lane.item_id.trim() || lane.lane.trim() || "lane";
}

function laneRowCells(lane: TillrStatuslineLane, live?: TillrLiveClock): LaneRowCells {
	const sinceReceivedMs = live ? Math.max(0, live.nowMs - live.receivedAtMs) : 0;
	const hasElapsedMs = typeof lane.elapsed_ms === "number" && Number.isFinite(lane.elapsed_ms);
	const elapsed = live && hasElapsedMs
		? formatCompactElapsed((lane.elapsed_ms as number) + sinceReceivedMs)
		: lane.elapsed?.trim() || (hasElapsedMs ? formatCompactElapsed(lane.elapsed_ms as number) : "");
	const examining = lane.state === "gating" || lane.state === "examining";
	const longGate = examining && hasElapsedMs &&
		(lane.elapsed_ms as number) + sinceReceivedMs >= LONG_GATE_AFTER_MS;
	const cost = lane.spent?.trim() ||
		(typeof lane.cost_usd === "number" && lane.cost_usd > 0 ? `$${lane.cost_usd.toFixed(2)}` : "");
	let activity = "";
	let activityColor = "dim";
	if (typeof lane.last_activity_ms === "number" && Number.isFinite(lane.last_activity_ms)) {
		const age = lane.last_activity_ms + sinceReceivedMs;
		const label = age >= QUIET_AFTER_MS ? "quiet" : lane.activity?.trim() || "active";
		activity = `${label} ${formatCompactElapsed(age)}`;
		activityColor = age >= STALLED_AFTER_MS ? "warning" : age < QUIET_AFTER_MS ? "success" : "dim";
	}
	return {
		seat: lane.seat?.trim() || lane.lane.trim() || "lane",
		seatColor: examining ? "warning" : "accent",
		elapsed,
		elapsedColor: longGate ? "warning" : "dim",
		turn: typeof lane.turns === "number" ? `t${lane.turns}` : "",
		cost,
		activity,
		activityColor,
		title: cleanLaneTitle(lane),
	};
}

function laneColumnWidths(rows: LaneRowCells[], width: number): LaneColumnWidths {
	// Each column starts at a fixed minimum so the row does not shift as values roll over
	// (for example 9m59s to 10m00s); it grows only when a row value exceeds that minimum, up to the limit.
	const fit = (values: string[], min: number, limit: number) =>
		Math.min(limit, Math.max(min, ...values.map(visibleWidth)));
	const widths: LaneColumnWidths = {
		seat: fit(rows.map((row) => row.seat), 7, 10),
		elapsed: fit(rows.map((row) => row.elapsed || "0s"), 6, 8),
		turn: fit(rows.map((row) => row.turn || "t0"), 3, 4),
		cost: fit(rows.map((row) => row.cost || "$0"), 6, 7),
		activity: fit(rows.map((row) => row.activity || "active 0s"), 13, 13),
		title: 0,
	};
	const fixed = Object.values(widths).reduce((sum, value) => sum + value, 0);
	widths.title = Math.max(0, width - 2 - fixed - 5);
	return widths;
}

function styledColumn(
	fg: (color: string, text: string) => string,
	color: string,
	value: string,
	width: number,
): string {
	const fitted = truncateToWidth(value, width);
	return fg(color, fitted + " ".repeat(Math.max(0, width - visibleWidth(fitted))));
}

function formatLaneTable(
	lanes: TillrStatuslineLane[],
	width: number,
	fg: (color: string, text: string) => string,
	live?: TillrLiveClock,
): string[] {
	const rows = lanes.map((lane) => laneRowCells(lane, live));
	const cols = laneColumnWidths(rows, width);
	const sep = fg("dim", " ");
	return rows.map((row) => {
		const cells = [
			styledColumn(fg, row.seatColor, row.seat, cols.seat),
			styledColumn(fg, row.elapsedColor, row.elapsed, cols.elapsed),
			styledColumn(fg, "dim", row.turn, cols.turn),
			styledColumn(fg, "dim", row.cost, cols.cost),
			styledColumn(fg, row.activityColor, row.activity, cols.activity),
		];
		if (cols.title > 0) cells.push(styledColumn(fg, "dim", row.title, cols.title));
		return truncateToWidth(`  ${cells.join(sep)}`, width);
	});
}

/**
 * Format the Pi widget lines from a `tillr-view statusline --json` payload:
 * the summary line followed by bounded compact rows for active lanes.
 *
 * External contract: exported for the external `agy-tillr-status.mjs`
 * Antigravity footer adapter; keep this export and its signature intact.
 */
export function formatStatuslineWidget(
	payload: TillrStatuslinePayload,
	width: number,
	theme?: ThemeLike,
	pollHealth?: TillrPollHealth,
	live?: TillrLiveClock,
): string[] {
	if (width <= 0) return [];
	const fg = (color: string, text: string) => (theme ? theme.fg(color, text) : text);
	const sep = fg("dim", " · ");

	const rawText = payload.text.trim();
	if (!rawText) return [];
	const loopStopped = payload.loop_active === false;
	const sinceReceivedMs = live ? Math.max(0, live.nowMs - live.receivedAtMs) : 0;
	const gateAges = (payload.lanes ?? [])
		.filter((lane) => lane.state === "gating" || lane.state === "examining")
		.map((lane) => lane.elapsed_ms)
		.filter((age): age is number => typeof age === "number" && Number.isFinite(age));
	const gateAgeMs = payload.max_examining_age_ms ?? (gateAges.length > 0 ? Math.max(...gateAges) : undefined);
	const oldestGateMs = gateAgeMs === undefined ? undefined : gateAgeMs + sinceReceivedMs;

	const priority = (segment: string): number => {
		if (segment.startsWith("⚠") || segment === "stale" || segment === "slow" || segment.startsWith("stalled ")) return 0;
		if (/^tillr(?:@[0-9a-f]+)? /i.test(segment) || segment.startsWith("keeper dead") || segment.startsWith("starved:")) return 1;
		if (/^\d+\/\d+ express$|^\d+ express$/.test(segment)) return 2;
		if (/^(?:\d+ )?(?:ready|queued|blocked)$| held\)/.test(segment)) return 3;
		if (segment.startsWith("✗ red") || segment.startsWith("✓ ") || /^(?:red|green|heavy fault|stale heavy fault)\b/.test(segment) || segment.startsWith("proof running")) return 4;
		if (segment.startsWith("cpu ") || segment.endsWith("(fallback)") || /^profile: /.test(segment)) return 5;
		return 6;
	};
	const rawSegments = rawText
		.split(" · ")
		.map((part) => part.replace(/\s+[0-9a-f]{7,40}\b/gi, ""))
		.filter((part) => {
			return !/^charter: /.test(part) && !/^(?:\d+% cache|headroom|steady|congested|gate (?!age ))/.test(part);
		});
	if ((payload.examining_lanes ?? 0) > 0 && !rawText.includes("gating")) {
		rawSegments.push(`${payload.examining_lanes} gating`);
	}
	if (oldestGateMs !== undefined && oldestGateMs >= LONG_GATE_AFTER_MS) {
		const gateAgeSegment = `gate age ${formatCompactElapsed(oldestGateMs)}`;
		const existing = rawSegments.findIndex((part) => part.startsWith("gate age "));
		if (existing >= 0) rawSegments[existing] = gateAgeSegment;
		else rawSegments.push(gateAgeSegment);
	}
	// Older tillr-view text may omit the marker: a stopped loop is never shown without it.
	if (loopStopped && !rawSegments.some((part) => part.includes("LOOP STOPPED"))) {
		rawSegments.unshift(LOOP_STOPPED_SEGMENT);
	}
	if (pollHealth?.status === "slow_probe") {
		if (pollHealth.lastSuccessAgeMs != null && pollHealth.lastSuccessAgeMs >= SLOW_PROBE_MAX_AGE_MS) {
			rawSegments.push(`stalled ${formatCompactElapsed(pollHealth.lastSuccessAgeMs)}`);
		} else {
			rawSegments.push("slow");
		}
	}
	const segments = rawSegments
		.sort((a, b) => priority(a) - priority(b))
		.map((part) => styleSegment(part, fg, loopStopped))
		.filter(Boolean);
	const lines = [truncateToWidth(segments.join(sep), width)];
	const lanes = payload.lanes ?? [];
	if (lanes.length > 0) {
		if (lanes.length > MAX_VISIBLE_LANES && width >= TWO_COLUMN_MIN_WIDTH) {
			const visible = lanes.slice(0, MAX_VISIBLE_LANES * 2);
			const rows = Math.ceil(visible.length / 2);
			const leftLanes = visible.slice(0, rows);
			const rightLanes = visible.slice(rows);
			const leftWidth = Math.floor((width - 3) / 2);
			const rightWidth = width - 3 - leftWidth;
			const left = formatLaneTable(leftLanes, leftWidth, fg, live);
			const right = formatLaneTable(rightLanes, rightWidth, fg, live);
			const colSep = fg("dim", " │ ");
			for (let i = 0; i < rows; i++) {
				const leftRow = left[i] ?? "";
				const rightRow = right[i] ?? "";
				const pad = " ".repeat(Math.max(0, leftWidth - visibleWidth(leftRow)));
				lines.push(truncateToWidth(`${leftRow}${pad}${colSep}${rightRow.trimStart()}`, width));
			}
			const overflow = lanes.length - visible.length;
			if (overflow > 0) lines.push(truncateToWidth(fg("dim", `  +${overflow} more`), width));
		} else {
			const visible = lanes.slice(0, MAX_VISIBLE_LANES);
			lines.push(...formatLaneTable(visible, width, fg, live));
			const overflow = lanes.length - visible.length;
			if (overflow > 0) lines.push(truncateToWidth(fg("dim", `  +${overflow} more`), width));
		}
	}
	return lines;
}

export function registerTillrStatus(
	pi: ExtensionAPI,
	deps: RegisterTillrStatusDeps = {},
): void {
	const env = deps.env ?? process.env;
	if (env.TILLR_RUN_ID || env.PI_SUBAGENT_CHILD) return;

	const checkExists = deps.checkExists ?? existsSync;
	const fetch = deps.fetchStatusline ?? fetchStatusline;
	const intervalMs = deps.intervalMs ?? POLL_INTERVAL_MS;
	const discoveryIntervalMs =
		deps.discoveryIntervalMs ?? DISCOVERY_INITIAL_INTERVAL_MS;
	const discoveryMaxIntervalMs =
		deps.discoveryMaxIntervalMs ?? DISCOVERY_MAX_INTERVAL_MS;
	const now = deps.now ?? Date.now;
	const hostTarget =
		deps.hostTarget ?? (globalThis as unknown as Record<symbol, unknown>);

	let enabled = true;
	let disposed = false;
	let generation = 0;
	let mode: "inactive" | "discovering" | "polling" = "inactive";
	let inFlightGen: number | null = null;
	let absentProbes = 0;
	let widgetMounted = false;
	let discoveryTimer: ReturnType<typeof setTimeout> | null = null;
	let pollTimer: ReturnType<typeof setInterval> | null = null;
	let tickTimer: ReturnType<typeof setInterval> | null = null;
	let lastCtx: ExtensionContext | null = null;
	let widgetTui: { requestRender?: () => void } | null = null;
	let latestPayload: TillrStatuslinePayload | null = null;
	let latestSnapshot: TillrPiStatusSnapshot | null = null;
	let lastSuccessAtMs: number | undefined;
	let consecutiveFailures = 0;
	let nextAllowedPollAtMs = 0;
	let lastPollError: string | undefined;

	const listeners = new Set<TillrStatusListener>();
	let footerHooks: TillrFooterHook[] = [];
	let inspectorHooks: TillrInspectorHook[] = [];

	const safeCheckExists = (path: string): boolean => {
		try {
			return checkExists(path);
		} catch {
			return false;
		}
	};

	const stopTick = () => {
		if (tickTimer !== null) {
			clearInterval(tickTimer);
			tickTimer = null;
		}
	};

	const stopAllTimers = () => {
		stopTick();
		if (discoveryTimer !== null) {
			clearTimeout(discoveryTimer);
			discoveryTimer = null;
		}
		if (pollTimer !== null) {
			clearInterval(pollTimer);
			pollTimer = null;
		}
	};

	const currentHealth = (): TillrPollHealth => {
		if (consecutiveFailures >= SLOW_PROBE_MAX_FAILURES) {
			return {
				status: "slow_probe",
				consecutiveFailures,
				lastSuccessAgeMs:
					lastSuccessAtMs != null
						? Math.max(0, now() - lastSuccessAtMs)
						: undefined,
				error: lastPollError,
			};
		}
		return { status: "ok" };
	};

	const publishSnapshot = (ctx: ExtensionContext | null) => {
		const cwd = ctx?.cwd ?? latestSnapshot?.cwd ?? "";
		const storePath = cwd ? join(cwd, ".tillr", "state.db") : "";
		const snapshot: TillrPiStatusSnapshot = {
			cwd,
			storePath,
			payload: latestPayload,
			health: currentHealth(),
			enabled,
			updatedAtMs: now(),
		};
		latestSnapshot = snapshot;
		for (const listener of [...listeners]) {
			try {
				listener(snapshot);
			} catch {
				// Isolate downstream subscriber errors.
			}
		}
	};

	const unmountWidget = (ctx: ExtensionContext | null) => {
		if (!widgetMounted) return;
		if (ctx?.hasUI) {
			try {
				ctx.ui.setWidget(WIDGET_KEY, undefined);
			} catch {
				// Context may already be invalidated during reload/teardown.
			}
		}
		widgetMounted = false;
		widgetTui = null;
		stopTick();
	};

	const renderLines = (width: number, theme?: ThemeLike): string[] => {
		if (!enabled) return [];
		if (!latestPayload) {
			if (mode === "polling" && consecutiveFailures > 0 && lastPollError) {
				const fg = (color: string, text: string) => (theme ? theme.fg(color, text) : text);
				return [truncateToWidth(`${fg("accent", "tillr")}${fg("dim", " · ")}${fg("warning", "slow (probe timed out)")}`, width)];
			}
			return [];
		}
		const defaultLines = formatStatuslineWidget(
			latestPayload,
			width,
			theme,
			currentHealth(),
			lastSuccessAtMs != null
				? { nowMs: now(), receivedAtMs: lastSuccessAtMs }
				: undefined,
		);
		if (footerHooks.length > 0 && latestSnapshot) {
			for (const hook of footerHooks) {
				try {
					const overridden = hook.render({
						snapshot: latestSnapshot,
						width,
						theme,
						defaultLines,
					});
					if (Array.isArray(overridden)) return overridden;
				} catch {
					// Isolate downstream footer hook errors.
				}
			}
		}
		return defaultLines;
	};

	const renderWidget = (ctx: ExtensionContext) => {
		const hasDegradedStatus = mode === "polling" && consecutiveFailures > 0 && Boolean(lastPollError);
		if (disposed || !enabled || !ctx.hasUI || (!latestPayload && !hasDegradedStatus)) {
			unmountWidget(ctx);
			return;
		}
		if (widgetMounted && widgetTui?.requestRender) {
			widgetTui.requestRender();
			syncTick();
			return;
		}
		ctx.ui.setWidget(
			WIDGET_KEY,
			(tui, theme) => {
				widgetTui = tui as unknown as { requestRender?: () => void };
				return {
					render: (width: number) => renderLines(width, theme),
					invalidate: () => {},
				};
			},
			{ placement: "belowEditor", ...{ priority: LOWER_PANEL_PRIORITY } },
		);
		widgetMounted = true;
		syncTick();
	};

	function scheduleTick(): void {
		const active =
			widgetMounted &&
			!disposed &&
			enabled &&
			mode === "polling" &&
			lastCtx?.hasUI &&
			(latestPayload?.lanes?.length ?? 0) > 0;
		if (!active) {
			stopTick();
			return;
		}
		if (tickTimer !== null) return;
		const gen = generation;
		let handle: ReturnType<typeof setInterval>;
		handle = setInterval(() => {
			if (tickTimer !== handle || gen !== generation) return;
			if (disposed || !enabled || mode !== "polling" || !widgetMounted) return;
			widgetTui?.requestRender?.();
		}, TICK_INTERVAL_MS);
		tickTimer = handle;
		(tickTimer as unknown as { unref?: () => void }).unref?.();
	}

	function syncTick(): void {
		scheduleTick();
	}

	const enterInactive = () => {
		stopAllTimers();
		mode = "inactive";
	};

	let scheduleDiscovery: () => void;
	let enterDiscovering: (ctx: ExtensionContext, publishAbsent: boolean) => void;
	let enterPolling: (ctx: ExtensionContext, refreshNow: boolean) => void;

	const refresh = async (ctx: ExtensionContext, force = false) => {
		if (disposed || !enabled || !ctx.hasUI || lastCtx !== ctx) return;
		const storePath = join(ctx.cwd, ".tillr", "state.db");
		if (!safeCheckExists(storePath)) {
			if (mode !== "discovering") enterDiscovering(ctx, true);
			return;
		}
		if (mode !== "polling") enterPolling(ctx, false);
		if (inFlightGen === generation) return;
		if (!force && nextAllowedPollAtMs > 0 && now() < nextAllowedPollAtMs) {
			publishSnapshot(ctx);
			renderWidget(ctx);
			return;
		}
		const gen = generation;
		inFlightGen = gen;
		try {
			const res = await fetch(storePath, ctx.cwd);
			if (
				disposed ||
				!enabled ||
				gen !== generation ||
				lastCtx !== ctx ||
				!ctx.hasUI
			)
				return;
			if (!safeCheckExists(storePath)) {
				enterDiscovering(ctx, true);
				return;
			}
			if (res.payload) {
				latestPayload = res.payload;
				lastSuccessAtMs = now();
				consecutiveFailures = 0;
				nextAllowedPollAtMs = 0;
				lastPollError = undefined;
			} else if (res.missingBinary) {
				latestPayload = null;
				consecutiveFailures++;
				lastPollError = res.error ?? "tillr-view not found";
				nextAllowedPollAtMs = now() + FAILURE_BACKOFF_CAP_MS;
			} else {
				// Never discard latestPayload on slow/timed-out probes while the store exists:
				// keep showing the last known footer with a `slow` / `stalled` badge.
				consecutiveFailures++;
				lastPollError = res.error ?? "poll failed";
				const backoffMs = Math.min(
					FAILURE_BACKOFF_CAP_MS,
					intervalMs * 2 ** consecutiveFailures,
				);
				nextAllowedPollAtMs = now() + backoffMs;
			}
			publishSnapshot(ctx);
			renderWidget(ctx);
		} finally {
			if (inFlightGen === gen) inFlightGen = null;
		}
	};

	scheduleDiscovery = () => {
		if (
			mode !== "discovering" ||
			disposed ||
			!enabled ||
			!lastCtx?.hasUI ||
			discoveryTimer !== null
		)
			return;
		const gen = generation;
		const delay = nextDiscoveryDelayMs(
			absentProbes,
			discoveryIntervalMs,
			discoveryMaxIntervalMs,
		);
		let handle: ReturnType<typeof setTimeout>;
		handle = setTimeout(() => {
			if (discoveryTimer !== handle || gen !== generation) return;
			discoveryTimer = null;
			if (disposed || !enabled || mode !== "discovering" || !lastCtx?.hasUI)
				return;
			const storePath = join(lastCtx.cwd, ".tillr", "state.db");
			if (!safeCheckExists(storePath)) {
				absentProbes++;
				scheduleDiscovery();
				return;
			}
			absentProbes = 0;
			enterPolling(lastCtx, true);
		}, delay);
		discoveryTimer = handle;
		(discoveryTimer as unknown as { unref?: () => void }).unref?.();
	};

	enterDiscovering = (ctx, publishAbsent) => {
		stopAllTimers();
		unmountWidget(ctx);
		mode = "discovering";
		absentProbes = 0;
		latestPayload = null;
		lastSuccessAtMs = undefined;
		consecutiveFailures = 0;
		nextAllowedPollAtMs = 0;
		lastPollError = undefined;
		if (publishAbsent) publishSnapshot(ctx);
		scheduleDiscovery();
	};

	enterPolling = (ctx, refreshNow) => {
		if (discoveryTimer !== null) {
			clearTimeout(discoveryTimer);
			discoveryTimer = null;
		}
		if (pollTimer !== null) clearInterval(pollTimer);
		mode = "polling";
		absentProbes = 0;
		const gen = generation;
		let handle: ReturnType<typeof setInterval>;
		handle = setInterval(() => {
			if (pollTimer !== handle || gen !== generation) return;
			if (disposed || !enabled || mode !== "polling" || !lastCtx?.hasUI) return;
			void refresh(lastCtx).catch(() => {});
		}, intervalMs);
		pollTimer = handle;
		(pollTimer as unknown as { unref?: () => void }).unref?.();
		if (refreshNow) void refresh(ctx, true).catch(() => {});
	};

	const resetSessionState = () => {
		latestPayload = null;
		latestSnapshot = null;
		lastSuccessAtMs = undefined;
		consecutiveFailures = 0;
		nextAllowedPollAtMs = 0;
		lastPollError = undefined;
		absentProbes = 0;
	};

	const startPolling = (ctx: ExtensionContext) => {
		const prevCtx = lastCtx;
		stopAllTimers();
		if (prevCtx && prevCtx !== ctx) unmountWidget(prevCtx);
		disposed = false;
		generation++;
		resetSessionState();
		lastCtx = ctx;
		const storeExists = ctx.hasUI
			? safeCheckExists(join(ctx.cwd, ".tillr", "state.db"))
			: false;
		const nextMode = decideSessionMode({
			disposed,
			enabled,
			hasUI: ctx.hasUI,
			storeExists,
		});
		if (nextMode === "inactive") {
			enterInactive();
			if (ctx.hasUI && !enabled) {
				publishSnapshot(ctx);
				renderWidget(ctx);
			}
			return;
		}
		if (nextMode === "discovering") {
			enterDiscovering(ctx, true);
			return;
		}
		enterPolling(ctx, true);
	};

	const prepareCommandContext = (ctx: ExtensionContext): boolean => {
		if (disposed || !ctx.hasUI) return false;
		if (lastCtx !== ctx) {
			const prevCtx = lastCtx;
			stopAllTimers();
			if (prevCtx) unmountWidget(prevCtx);
			generation++;
			resetSessionState();
			lastCtx = ctx;
		}
		return true;
	};

	const synchronizeLifecycle = (ctx: ExtensionContext) => {
		const storeExists = safeCheckExists(join(ctx.cwd, ".tillr", "state.db"));
		const nextMode = decideSessionMode({
			disposed,
			enabled,
			hasUI: ctx.hasUI,
			storeExists,
		});
		if (nextMode === "inactive") enterInactive();
		else if (nextMode === "discovering" && mode !== "discovering")
			enterDiscovering(ctx, true);
		else if (nextMode === "polling" && mode !== "polling")
			enterPolling(ctx, false);
	};

	const host: TillrPiStatusHost = {
		version: 1,
		getSnapshot() {
			return latestSnapshot;
		},
		subscribe(listener, options) {
			listeners.add(listener);
			if (options?.immediate && latestSnapshot) {
				try {
					listener(latestSnapshot);
				} catch {
					// Isolate downstream subscriber errors.
				}
			}
			return () => {
				listeners.delete(listener);
			};
		},
		async refresh() {
			if (lastCtx && !disposed) {
				nextAllowedPollAtMs = 0;
				synchronizeLifecycle(lastCtx);
				await refresh(lastCtx, true);
			}
			return latestSnapshot;
		},
		registerFooterHook(hook) {
			footerHooks = [...footerHooks.filter((h) => h.id !== hook.id), hook].sort(
				(a, b) => (b.priority ?? 0) - (a.priority ?? 0),
			);
			if (lastCtx && !disposed) renderWidget(lastCtx);
			return () => {
				footerHooks = footerHooks.filter((h) => h !== hook);
				if (lastCtx && !disposed) renderWidget(lastCtx);
			};
		},
		registerInspectorHook(hook) {
			inspectorHooks = [
				...inspectorHooks.filter((h) => h.id !== hook.id),
				hook,
			].sort((a, b) => (b.priority ?? 0) - (a.priority ?? 0));
			return () => {
				inspectorHooks = inspectorHooks.filter((h) => h !== hook);
			};
		},
		async openInspector(args?: string) {
			const hook = inspectorHooks[0];
			if (!hook || !latestSnapshot) return false;
			await hook.open({ snapshot: latestSnapshot, args, ctx: lastCtx });
			return true;
		},
		getFooterHooks() {
			return [...footerHooks];
		},
		getInspectorHooks() {
			return [...inspectorHooks];
		},
	};
	hostTarget[TILLR_PI_STATUS_HOST_SYMBOL] = host;

	pi.on("session_start", (_event, ctx) => {
		startPolling(ctx);
	});

	pi.on("session_switch", (_event, ctx) => {
		startPolling(ctx);
	});

	pi.on("session_shutdown", () => {
		disposed = true;
		generation++;
		enterInactive();
		latestPayload = null;
		latestSnapshot = null;
		listeners.clear();
		footerHooks = [];
		inspectorHooks = [];
		if (hostTarget[TILLR_PI_STATUS_HOST_SYMBOL] === host) {
			delete hostTarget[TILLR_PI_STATUS_HOST_SYMBOL];
		}
		const ctx = lastCtx;
		lastCtx = null;
		unmountWidget(ctx);
	});

	pi.registerCommand("tillr-status", {
		description:
			"Control live tillr statusline widget (on | off | refresh | inspect)",
		handler: async (args, ctx) => {
			const trimmed = (args ?? "").trim();
			const arg = trimmed.toLowerCase();
			if (arg === "off") {
				if (disposed) return;
				enabled = false;
				generation++;
				enterInactive();
				publishSnapshot(ctx);
				renderWidget(ctx);
				if (ctx.hasUI) ctx.ui.notify("tillr status widget hidden", "info");
				return;
			}
			if (arg === "on") {
				if (disposed) return;
				enabled = true;
				nextAllowedPollAtMs = 0;
				startPolling(ctx);
				if (ctx.hasUI) ctx.ui.notify("tillr status widget enabled", "info");
				return;
			}
			if (arg === "inspect" || arg.startsWith("inspect ")) {
				if (!enabled || !prepareCommandContext(ctx)) return;
				const inspectArgs = trimmed.slice("inspect".length).trim() || undefined;
				synchronizeLifecycle(ctx);
				const cmdGen = generation;
				if (!latestSnapshot) await refresh(ctx, true);
				if (
					disposed ||
					!enabled ||
					cmdGen !== generation ||
					lastCtx !== ctx ||
					!ctx.hasUI
				)
					return;
				const opened = await host.openInspector(inspectArgs);
				if (
					disposed ||
					!enabled ||
					cmdGen !== generation ||
					lastCtx !== ctx ||
					!ctx.hasUI
				)
					return;
				if (!opened)
					ctx.ui.notify("no tillr inspector hook registered", "info");
				return;
			}
			if (!prepareCommandContext(ctx)) return;
			enabled = true;
			nextAllowedPollAtMs = 0;
			synchronizeLifecycle(ctx);
			const cmdGen = generation;
			await refresh(ctx, true);
			if (
				disposed ||
				!enabled ||
				cmdGen !== generation ||
				lastCtx !== ctx ||
				!ctx.hasUI
			)
				return;
			ctx.ui.notify(
				latestPayload ? latestPayload.text : "tillr status unavailable",
				"info",
			);
		},
	});
}

export default function tillrStatus(pi: ExtensionAPI): void {
	registerTillrStatus(pi);
}
