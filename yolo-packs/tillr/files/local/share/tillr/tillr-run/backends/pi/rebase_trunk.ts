import { execFileSync } from "node:child_process";
import { randomUUID } from "node:crypto";
import { mkdirSync, readFileSync, renameSync, unlinkSync, writeFileSync } from "node:fs";
import { basename, dirname, join, resolve } from "node:path";

export interface TrunkGreenStatus {
	seq?: number;
	state?: string;
	staged_base_sha?: string;
	target_sha?: string;
	green_sha?: string;
	repaired_checks?: string[];
	reason?: string;
	updated_at?: string;
}

export interface TrunkGreenAck {
	target_sha: string;
	seq?: number;
	state?: string;
	updated_at?: string;
}

export interface TrunkOverlapStatus {
	seq?: number;
	target_sha?: string;
	overlapping_paths?: string[];
	updated_at?: string;
}

export interface TrunkOverlapAck {
	target_sha: string;
	seq?: number;
	updated_at?: string;
}

function readJsonRecord<T>(path: string): T | undefined {
	try {
		return JSON.parse(readFileSync(path, "utf8")) as T;
	} catch (error: any) {
		if (error?.code === "ENOENT") return undefined;
		return undefined;
	}
}

function shortSHA(sha: string): string {
	const trimmed = sha.trim();
	return trimmed.length > 12 ? trimmed.slice(0, 12) : trimmed;
}

export function resolveLaneDir(durableDir: string, cwd: string): string {
	const cleanDurable = durableDir?.trim() ? resolve(durableDir.trim()) : "";
	if (cleanDurable) {
		const parent = dirname(cleanDurable);
		const parentName = basename(parent);
		if (parentName === "scratch" || parentName === "durable") {
			return dirname(parent);
		}
	}
	const laneRoot = process.env.TILLR_LANE_ROOT?.trim();
	const laneID = process.env.TILLR_LANE_ID?.trim();
	if (laneRoot && laneID) {
		return join(laneRoot, laneID);
	}
	if (cwd?.trim()) {
		return dirname(resolve(cwd.trim()));
	}
	return "";
}

export function readEffectiveBase(durableDir: string, fallbackBase: string): string {
	if (durableDir?.trim()) {
		const rb = readJsonRecord<{ effective_base_sha?: string }>(join(durableDir, "rebased-base.json"));
		const sha = typeof rb?.effective_base_sha === "string" ? rb.effective_base_sha.trim() : "";
		if (sha) return sha;
	}
	return (fallbackBase ?? "").trim();
}

export function readTrunkGreen(laneDir: string): TrunkGreenStatus | undefined {
	if (!laneDir?.trim()) return undefined;
	return readJsonRecord<TrunkGreenStatus>(join(laneDir, "trunk-green.json"));
}

function writeTrunkGreenAckAtomic(durableDir: string, ack: TrunkGreenAck): void {
	mkdirSync(durableDir, { recursive: true });
	const targetPath = join(durableDir, "trunk-green-ack.json");
	const tempPath = join(durableDir, `.trunk-green-ack.json.${randomUUID()}.tmp`);
	try {
		writeFileSync(tempPath, `${JSON.stringify(ack, null, 2)}\n`, { mode: 0o644 });
		renameSync(tempPath, targetPath);
	} finally {
		try {
			unlinkSync(tempPath);
		} catch (error: any) {
			if (error?.code !== "ENOENT") throw error;
		}
	}
}

export function readTrunkOverlap(laneDir: string): TrunkOverlapStatus | undefined {
	if (!laneDir?.trim()) return undefined;
	return readJsonRecord<TrunkOverlapStatus>(join(laneDir, "trunk-overlap.json"));
}

function writeTrunkOverlapAckAtomic(durableDir: string, ack: TrunkOverlapAck): void {
	mkdirSync(durableDir, { recursive: true });
	const targetPath = join(durableDir, "trunk-overlap-ack.json");
	const tempPath = join(durableDir, `.trunk-overlap-ack.json.${randomUUID()}.tmp`);
	try {
		writeFileSync(tempPath, `${JSON.stringify(ack, null, 2)}\n`, { mode: 0o644 });
		renameSync(tempPath, targetPath);
	} finally {
		try {
			unlinkSync(tempPath);
		} catch (error: any) {
			if (error?.code !== "ENOENT") throw error;
		}
	}
}

function formatOverlapPaths(paths: string[]): string {
	const cleaned = paths.map((p) => p.trim()).filter(Boolean);
	if (cleaned.length === 0) return "shared files";
	if (cleaned.length <= 10) return cleaned.join(", ");
	return `${cleaned.slice(0, 10).join(", ")} (+${cleaned.length - 10} more)`;
}

export function checkTurnGapTrunkOverlap(durableDir: string, cwd: string, stagedBase: string): string | undefined {
	if (!durableDir?.trim()) return undefined;
	const laneDir = resolveLaneDir(durableDir, cwd);
	if (!laneDir) return undefined;
	const to = readTrunkOverlap(laneDir);
	if (!to) return undefined;
	const target = typeof to.target_sha === "string" ? to.target_sha.trim() : "";
	const paths = Array.isArray(to.overlapping_paths) ? to.overlapping_paths.filter((p) => typeof p === "string" && p.trim()) : [];
	if (!target || paths.length === 0) return undefined;
	const effectiveBase = readEffectiveBase(durableDir, stagedBase);
	if (target === effectiveBase) return undefined;

	const ack = readJsonRecord<TrunkOverlapAck>(join(durableDir, "trunk-overlap-ack.json"));
	if (typeof ack?.target_sha === "string" && ack.target_sha.trim() === target) {
		return undefined;
	}

	writeTrunkOverlapAckAtomic(durableDir, {
		target_sha: target,
		seq: to.seq,
		updated_at: new Date().toISOString(),
	});

	const targetShort = shortSHA(target);
	const pathsLabel = formatOverlapPaths(paths);
	return (
		`Trunk overlap notice: a landing at ${targetShort} modified path(s) you are touching (${pathsLabel}). ` +
		`Call \`rebase_trunk\` (use \`reconcile: true\` if it reports a conflict) to rebase onto ${targetShort} and advance your recorded base, ` +
		`or keep working if you prefer to resolve later.`
	);
}

function isActionableState(state: string): boolean {
	return state === "green-advanced" || state === "check-repaired-on-tip";
}

export function checkTurnGapTrunkGreen(durableDir: string, cwd: string, stagedBase: string): string | undefined {
	if (!durableDir?.trim()) return undefined;
	const laneDir = resolveLaneDir(durableDir, cwd);
	if (!laneDir) return undefined;
	const tg = readTrunkGreen(laneDir);
	if (!tg) return undefined;
	const state = typeof tg.state === "string" ? tg.state.trim() : "";
	if (!isActionableState(state)) return undefined;
	const target = typeof tg.target_sha === "string" ? tg.target_sha.trim() : "";
	if (!target) return undefined;
	const effectiveBase = readEffectiveBase(durableDir, stagedBase);
	if (target === effectiveBase) return undefined;

	const ack = readJsonRecord<TrunkGreenAck>(join(durableDir, "trunk-green-ack.json"));
	if (typeof ack?.target_sha === "string" && ack.target_sha.trim() === target) {
		return undefined;
	}

	writeTrunkGreenAckAtomic(durableDir, {
		target_sha: target,
		seq: tg.seq,
		state,
		updated_at: new Date().toISOString(),
	});

	const oldShort = shortSHA(effectiveBase) || "base";
	const targetShort = shortSHA(target);
	const checks = Array.isArray(tg.repaired_checks) && tg.repaired_checks.length > 0
		? tg.repaired_checks.join(", ")
		: "trunk";
	return (
		`Trunk update: your base ${oldShort} had unproved/red checks (${checks}) that are now cleared at ${targetShort} (${state}). ` +
		`If base failures affect your tests or you are ready to verify before landing, call \`rebase_trunk\` to rebase onto ${targetShort} and advance your recorded base. ` +
		`If your work is unaffected right now, you may keep working.`
	);
}

function parseReportedChecks(raw: string): string[] {
	return raw
		.split(/[\s,]+/)
		.map((part) => part.replace(/^[`'"]+|[`'"]+$/g, "").trim())
		.filter(Boolean);
}

export function checkObstacleTrunkGuard(
	durableDir: string,
	cwd: string,
	stagedBase: string,
	checksField = "",
): string | undefined {
	const laneDir = resolveLaneDir(durableDir, cwd);
	if (!laneDir) return undefined;
	const tg = readTrunkGreen(laneDir);
	if (!tg) return undefined;
	const state = typeof tg.state === "string" ? tg.state.trim() : "";
	if (!isActionableState(state)) return undefined;
	const target = typeof tg.target_sha === "string" ? tg.target_sha.trim() : "";
	if (!target) return undefined;
	const effectiveBase = readEffectiveBase(durableDir, stagedBase);
	if (target === effectiveBase) return undefined;

	if (state === "check-repaired-on-tip") {
		const repaired = Array.isArray(tg.repaired_checks)
			? new Set(tg.repaired_checks.map((c) => c.trim()).filter(Boolean))
			: new Set<string>();
		if (repaired.size === 0) return undefined;
		for (const c of parseReportedChecks(checksField)) {
			if (!repaired.has(c)) return undefined;
		}
	}

	const checksLabel = checksField.trim() ||
		(Array.isArray(tg.repaired_checks) && tg.repaired_checks.length > 0 ? tg.repaired_checks.join(", ") : "the reported check(s)");
	const targetShort = shortSHA(target);
	return `Trunk update already cleared ${checksLabel} at ${targetShort} (${state}). Call \`rebase_trunk\` to rebase onto ${targetShort} and re-run your check instead of filing a trunk obstacle.`;
}

export interface RebaseTrunkArgs {
	reconcile?: boolean;
}

export function executeRebaseTrunk(
	cwd: string,
	durableDir: string,
	stagedBase: string,
	args?: RebaseTrunkArgs,
) {
	if (!durableDir || !stagedBase) {
		throw new Error("The run's scratch or base is not staged.");
	}
	const bin = process.env.TILLR_RUN_BIN || "tillr-run";
	const cmdArgs = ["lane-rebase", "--json", "--worktree", cwd, "--durable-dir", durableDir, "--base", stagedBase];
	const laneDir = resolveLaneDir(durableDir, cwd);
	if (laneDir) {
		cmdArgs.push("--lane-dir", laneDir);
	}
	if (args?.reconcile) {
		cmdArgs.push("--reconcile");
	}
	try {
		const stdout = execFileSync(bin, cmdArgs, { cwd, encoding: "utf8" }).trim();
		let details: Record<string, unknown> = {};
		let text = stdout || "Rebased onto trunk target.";
		try {
			const parsed = JSON.parse(stdout) as Record<string, unknown>;
			details = parsed;
			if (typeof parsed.message === "string" && parsed.message.trim()) {
				text = parsed.message.trim();
			}
		} catch {
			// plain text output
		}
		return {
			content: [{ type: "text", text }],
			details,
		};
	} catch (error: any) {
		const stdout = typeof error?.stdout === "string" ? error.stdout.trim() : "";
		const stderr = typeof error?.stderr === "string" ? error.stderr.trim() : "";
		let details: Record<string, unknown> = {};
		let text = stderr || stdout || error?.message || "lane-rebase failed";
		if (stdout) {
			try {
				const parsed = JSON.parse(stdout) as Record<string, unknown>;
				details = parsed;
				if (typeof parsed.message === "string" && parsed.message.trim()) {
					text = parsed.message.trim();
				}
			} catch {
				// keep combined error text
			}
		}
		return {
			content: [{ type: "text", text }],
			details,
			isError: true,
		};
	}
}

export default function rebaseTrunk(pi: any) {
	pi.registerTool({
		name: "rebase_trunk",
		label: "Rebase Trunk",
		description: "Rebase the lane worktree onto the authorized target commit in <lane>/trunk-green.json or <lane>/trunk-overlap.json and advance the recorded base via tillr-run lane-rebase.",
		parameters: {
			type: "object",
			properties: {
				reconcile: {
					type: "boolean",
					description: "Advance base to target_sha and materialize conflict markers onto target_sha if the rebase conflicts.",
				},
			},
			additionalProperties: false,
		},
		async execute(_callId: string, args: RebaseTrunkArgs, _signal: unknown, _update: unknown, ctx: { cwd: string }) {
			const { YOLO_DURABLE_DIR, TILLR_GOAL_BASE } = process.env;
			if (!YOLO_DURABLE_DIR || !TILLR_GOAL_BASE) throw new Error("The run's scratch or base is not staged.");
			return executeRebaseTrunk(ctx.cwd, YOLO_DURABLE_DIR, TILLR_GOAL_BASE, args);
		},
	});

	pi.on("turn_end", async (event: any, ctx: any) => {
		if (event?.outcome !== undefined && event.outcome !== "completed") return;
		const { YOLO_DURABLE_DIR, TILLR_GOAL_BASE } = process.env;
		if (!YOLO_DURABLE_DIR || !TILLR_GOAL_BASE) return;
		const cwd = ctx?.cwd || process.cwd();
		const greenNotice = checkTurnGapTrunkGreen(YOLO_DURABLE_DIR, cwd, TILLR_GOAL_BASE);
		const overlapNotice = checkTurnGapTrunkOverlap(YOLO_DURABLE_DIR, cwd, TILLR_GOAL_BASE);
		if (!greenNotice && !overlapNotice) return;
		const entries = Array.isArray(event?.entries) ? [...event.entries] : [];
		if (greenNotice) {
			entries.push({
				type: "custom_message",
				customType: "trunk-green-notice",
				content: greenNotice,
				display: false,
			});
		}
		if (overlapNotice) {
			entries.push({
				type: "custom_message",
				customType: "trunk-overlap-notice",
				content: overlapNotice,
				display: false,
			});
		}
		return {
			entries,
			continue: true,
		};
	});
}
