import { execFileSync } from "node:child_process";
import { randomUUID } from "node:crypto";
import { readFileSync, renameSync, unlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { forkProblem, OBSTACLE_OPTIONAL, OBSTACLE_REQUIRED, queryOwedWakesAsync, SEAT_NEEDS_ATTEMPT, writeAdapterFault } from "./keep-going.ts";
import { checkObstacleTrunkGuard, readEffectiveBase } from "./rebase_trunk.ts";
import { awaitEndingCall } from "./ending-call.ts";

function readRecord(path: string) {
	try {
		return JSON.parse(readFileSync(path, "utf8"));
	} catch (error: any) {
		if (error.code !== "ENOENT") throw error;
		return undefined;
	}
}

const park = { content: [], details: {}, park: true };

export interface ObstacleArgs {
	kind: string;
	criteria?: string;
	evidence?: string;
	decisions?: string;
	paths?: string;
	checks?: string;
	base?: string;
	command?: string;
	tried?: string;
	missing?: string;
	question?: string;
	fork?: string;
}

export function validateObstacleArgs(args: ObstacleArgs): { kind: string; fields: Record<string, string> } {
	const kind = typeof args?.kind === "string" ? args.kind.trim().toLowerCase() : "";
	const kinds = Object.keys(OBSTACLE_REQUIRED).sort();
	const required = OBSTACLE_REQUIRED[kind];
	if (!required) {
		throw new Error(`Invalid obstacle kind ${JSON.stringify(args?.kind ?? "")}; expected one of ${kinds.join(", ")}.`);
	}
	const fields: Record<string, string> = {};
	const missing: string[] = [];
	for (const name of required) {
		const raw = (args as Record<string, unknown>)[name.toLowerCase()];
		const value = typeof raw === "string" ? raw.trim() : "";
		if (!value) missing.push(name.toLowerCase());
		else fields[name] = value;
	}
	if (missing.length) {
		throw new Error(`The ${kind} obstacle is missing required field(s): ${missing.join(", ")}.`);
	}
	for (const name of OBSTACLE_OPTIONAL[kind] ?? []) {
		const raw = (args as Record<string, unknown>)[name.toLowerCase()];
		const value = typeof raw === "string" ? raw.trim() : "";
		if (value) fields[name] = value;
	}
	if (kind === "tooling") {
		const entries = fields.PATHS.split(/[\s,]+/).map((p) => p.replace(/^[`*-]+|[`*-]+$/g, "")).filter(Boolean);
		if (!entries.length) {
			throw new Error(`The ${kind} obstacle is missing required field(s): paths.`);
		}
		for (const path of entries) {
			if (path.startsWith("/") || path === ".." || path.startsWith("../")) {
				throw new Error(`The ${kind} obstacle's paths must be repository-relative, and ${path} is not.`);
			}
		}
	}
	if (kind === "delivery") {
		const problem = forkProblem(fields.FORK);
		if (problem) throw new Error(`The ${kind} obstacle's fork ${problem}.`);
	}
	return { kind, fields };
}

export function defaultAttempted(cwd: string, base: string): boolean {
	const git = (...args: string[]) => execFileSync("git", args, { cwd, encoding: "utf8" });
	const head = git("rev-parse", "--verify", "HEAD").trim();
	if (head !== base) return true;
	const status = git("status", "--porcelain=v1", "--untracked-files=all").trim();
	return status.length > 0;
}

type ObstaclePrepared =
	| { result: unknown }
	| { path: string; effectiveBase: string; obstacle: ReturnType<typeof validateObstacleArgs> };

function prepareObstacle(
	callId: string, args: ObstacleArgs, cwd: string, durable: string, base: string,
	answered: (id: string) => boolean, attempted?: () => boolean,
): ObstaclePrepared {
	if (!durable || !base) throw new Error("The run's scratch or base is not staged.");
	const effectiveBase = readEffectiveBase(durable, base);
	const didAttempt = attempted ?? (() => defaultAttempted(cwd, effectiveBase));
	const answer = readRecord(join(durable, "landing-answer.json"));
	if (answer !== undefined && answer?.call_id === callId) {
		if (typeof answer.text !== "string" || !answer.text.trim()) throw new Error("The obstacle answer has no text.");
		return { result: { content: [{ type: "text", text: answer.text }], details: answer, isError: true } };
	}
	const path = join(durable, "landing-offer.json");
	const offer = readRecord(path);
	if (offer?.call_id === callId) return { result: park };
	// A parked call never gets a tool result, so an offer whose call already has one never
	// parked: pi failed it after the write. Leaving it would refuse every later ending call.
	if (offer !== undefined && typeof offer?.call_id === "string" && answered(offer.call_id)) unlinkSync(path);
	else if (offer !== undefined) throw new Error(`Another ending call is open: ${offer?.call_id}.`);
	const state = readRecord(join(durable, "landing-state.json"));
	const open = state?.open?.find((entry: { call_id: string }) => entry.call_id !== callId && !answered(entry.call_id));
	if (open) throw new Error(`Another ending call is open: ${open.call_id}.`);
	if (state?.open?.some((entry: { call_id: string }) => entry.call_id === callId)) return { result: park };
	if (answer !== undefined && !answered(answer?.call_id)) throw new Error("The staged landing answer belongs to a different call.");

	const obstacle = validateObstacleArgs(args);
	if (obstacle.kind === "trunk") {
		const guard = checkObstacleTrunkGuard(durable, cwd, base, obstacle.fields.CHECKS);
		if (guard) throw new Error(guard);
	}
	if (obstacle.kind === "seat" && !didAttempt()) {
		throw new Error(SEAT_NEEDS_ATTEMPT);
	}
	return { path, effectiveBase, obstacle };
}

function finishObstacle(
	prep: { path: string; effectiveBase: string; obstacle: ReturnType<typeof validateObstacleArgs> },
	callId: string, wakes: string[], transcript: string,
) {
	if (wakes.length) throw new Error(`Wait for these background task wakes before calling obstacle: ${wakes.join(", ")}.`);

	const temp = `${prep.path}.${randomUUID()}`;
	try {
		writeFileSync(temp, JSON.stringify({ call_id: callId, tool: "obstacle", base: prep.effectiveBase, obstacle: prep.obstacle, transcript }) + "\n", { mode: 0o600, flag: "wx" });
		renameSync(temp, prep.path);
	} finally {
		try { unlinkSync(temp); } catch (error: any) { if (error.code !== "ENOENT") throw error; }
	}
	return park;
}

export function executeObstacle(
	callId: string, args: ObstacleArgs, cwd: string, durable: string, base: string,
	owedWakes: () => string[], answered: (id: string) => boolean = () => false, transcript = "",
	attempted?: () => boolean,
) {
	const prep = prepareObstacle(callId, args, cwd, durable, base, answered, attempted);
	if ("result" in prep) return prep.result;
	if (!transcript) throw new Error("Pi has no session file; cannot offer obstacle.");
	let wakes: string[];
	try {
		wakes = owedWakes();
	} catch (error: any) {
		writeAdapterFault(durable, callId, "owed-wakes-unanswered", error?.message ? String(error.message) : String(error), transcript);
		throw error;
	}
	return finishObstacle(prep, callId, wakes, transcript);
}

export default function obstacle(pi: any) {
	const since = Math.floor(Date.now() - process.uptime() * 1000) - 1000;
	pi.registerTool({
		name: "obstacle",
		label: "Obstacle",
		description: "Report an obstacle that prevents finishing this run, ending the run until resolved. Provide kind and that kind's required fields.",
		parameters: {
			type: "object",
			required: ["kind"],
			properties: {
				kind: { type: "string", enum: Object.keys(OBSTACLE_REQUIRED).sort() },
				criteria: { type: "string" },
				evidence: { type: "string" },
				decisions: { type: "string", description: "For a definition obstacle, optionally list the settled decision IDs the request breaks: `<id>, ...` or `<path>#<id>`." },
				paths: { type: "string", description: "For a tooling obstacle, name the tool’s repository-relative paths." },
				checks: { type: "string" },
				base: { type: "string" },
				command: { type: "string" },
				tried: { type: "string" },
				missing: { type: "string" },
				question: { type: "string" },
				fork: { type: "string", description: "For a delivery obstacle, name the one fork from the repository fork catalog the change belongs in." },
			},
			additionalProperties: false,
		},
		// Pi settles execute's value with `.then`, so it must be a promise; async also turns a
		// throw into a rejection.
		async execute(callId: string, args: ObstacleArgs, signal: AbortSignal, _update: unknown, ctx: { cwd: string; sessionManager: { getSessionId?(): string; getSessionFile(): string | undefined; getBranch(): { type: string; message?: { role: string; toolCallId?: string } }[] } }) {
			const { YOLO_DURABLE_DIR, TILLR_GOAL_BASE } = process.env;
			if (!YOLO_DURABLE_DIR || !TILLR_GOAL_BASE) throw new Error("The run's scratch or base is not staged.");
			const sessionId = typeof ctx.sessionManager.getSessionId === "function" ? ctx.sessionManager.getSessionId() : "";
			const answered = (id: string) => ctx.sessionManager.getBranch().some((entry) =>
				entry.type === "message" && entry.message?.role === "toolResult" && entry.message.toolCallId === id);
			const sessionFile = ctx.sessionManager.getSessionFile();
			if (!sessionFile) throw new Error("Pi has no session file; cannot offer obstacle.");
			const prep = prepareObstacle(callId, args, ctx.cwd, YOLO_DURABLE_DIR, TILLR_GOAL_BASE, answered);
			if ("result" in prep) return awaitEndingCall(prep.result, callId, YOLO_DURABLE_DIR, signal);
			let wakes: string[];
			try {
				wakes = await queryOwedWakesAsync(since, "reporting an obstacle", sessionId);
			} catch (error: any) {
				writeAdapterFault(YOLO_DURABLE_DIR, callId, "owed-wakes-unanswered", error?.message ? String(error.message) : String(error), sessionFile);
				throw error;
			}
			return awaitEndingCall(finishObstacle(prep, callId, wakes, sessionFile), callId, YOLO_DURABLE_DIR, signal);
		},
	});
}
