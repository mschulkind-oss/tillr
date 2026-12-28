import { randomUUID } from "node:crypto";
import { readFileSync, renameSync, unlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { queryOwedWakesAsync, writeAdapterFault } from "./keep-going.ts";
import {
	currentItemTitle,
	MAX_OUTSIDE_WORK_PER_CALL,
	readSurfaceWorkCalls,
	recordSurfaceWorkCall,
	validateOutsideWorkEntry,
} from "./outside_work.ts";
import { readEffectiveBase } from "./rebase_trunk.ts";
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

export interface SurfaceWorkArgs {
	mode?: string;
	block_reason?: string;
	title?: string;
	words?: string;
	cause_key?: string;
	paths?: string[];
	criteria?: string[];
	seat?: string;
}

type SurfaceWorkPrepared =
	| { result: unknown }
	| { path: string };

function prepareSurfaceWork(
	callId: string, durable: string, base: string,
	answered: (id: string) => boolean,
): SurfaceWorkPrepared {
	if (!durable || !base) throw new Error("The run's scratch or base is not staged.");
	const answer = readRecord(join(durable, "landing-answer.json"));
	if (answer !== undefined && answer?.call_id === callId) {
		if (typeof answer.text !== "string" || !answer.text.trim()) throw new Error("The surface_work answer has no text.");
		return {
			result: {
				content: [{ type: "text", text: answer.text }],
				details: answer,
				isError: answer.kind !== "surfaced",
			},
		};
	}
	const path = join(durable, "landing-offer.json");
	const offer = readRecord(path);
	if (offer?.call_id === callId) return { result: park };
	if (offer !== undefined && typeof offer?.call_id === "string" && answered(offer.call_id)) unlinkSync(path);
	else if (offer !== undefined) throw new Error(`Another ending call is open: ${offer?.call_id}.`);
	const state = readRecord(join(durable, "landing-state.json"));
	const open = state?.open?.find((entry: { call_id: string }) => entry.call_id !== callId && !answered(entry.call_id));
	if (open) throw new Error(`Another ending call is open: ${open.call_id}.`);
	if (state?.open?.some((entry: { call_id: string }) => entry.call_id === callId)) return { result: park };
	// A staged answer whose call is neither open nor answered in this session is left over from a
	// prior session. An answer for a call still open here is refused by the open-call check above.
	return { path };
}

function finishSurfaceWork(
	prep: { path: string },
	callId: string, args: SurfaceWorkArgs, durable: string, base: string,
	wakes: string[], transcript: string, briefPath?: string,
) {
	if (wakes.length) throw new Error(`Wait for these background task wakes before calling surface_work: ${wakes.join(", ")}.`);

	const calls = readSurfaceWorkCalls(durable);
	if (calls.length >= MAX_OUTSIDE_WORK_PER_CALL && !calls.includes(callId)) {
		throw new Error(`surface_work may be called at most ${MAX_OUTSIDE_WORK_PER_CALL} times per run.`);
	}

	const surfaceWork = validateOutsideWorkEntry(args, "surface_work", true, currentItemTitle(briefPath));
	const effectiveBase = readEffectiveBase(durable, base);

	const temp = `${prep.path}.${randomUUID()}`;
	try {
		writeFileSync(
			temp,
			JSON.stringify({ call_id: callId, tool: "surface_work", base: effectiveBase, surface_work: surfaceWork, transcript }) + "\n",
			{ mode: 0o600, flag: "wx" },
		);
		renameSync(temp, prep.path);
	} finally {
		try {
			unlinkSync(temp);
		} catch (error: any) {
			if (error.code !== "ENOENT") throw error;
		}
	}
	recordSurfaceWorkCall(durable, callId);
	return park;
}

export function executeSurfaceWork(
	callId: string, args: SurfaceWorkArgs, _cwd: string, durable: string, base: string,
	owedWakes: () => string[], answered: (id: string) => boolean = () => false, transcript = "",
	briefPath?: string,
) {
	const prep = prepareSurfaceWork(callId, durable, base, answered);
	if ("result" in prep) return prep.result;
	let wakes: string[];
	try {
		wakes = owedWakes();
	} catch (error: any) {
		writeAdapterFault(durable, callId, "owed-wakes-unanswered", error?.message ? String(error.message) : String(error), transcript);
		throw error;
	}
	return finishSurfaceWork(prep, callId, args, durable, base, wakes, transcript, briefPath);
}

export default function surfaceWork(pi: any) {
	const since = Math.floor(Date.now() - process.uptime() * 1000) - 1000;
	pi.registerTool({
		name: "surface_work",
		label: "Surface Work",
		description: "Surface broken work outside this item mid-run: mode \"continue\" files/attaches and resumes in-turn; mode \"block\" preserves progress and parks on the prerequisite.",
		parameters: {
			type: "object",
			required: ["mode", "title", "words"],
			properties: {
				mode: { type: "string", enum: ["continue", "block"] },
				block_reason: { type: "string" },
				title: { type: "string" },
				words: { type: "string" },
				cause_key: { type: "string" },
				paths: { type: "array", items: { type: "string" } },
				criteria: { type: "array", items: { type: "string" } },
				seat: { type: "string", enum: ["build", "design"] },
			},
			additionalProperties: false,
		},
		async execute(callId: string, args: SurfaceWorkArgs, signal: AbortSignal, _update: unknown, ctx: any) {
			const { YOLO_DURABLE_DIR, TILLR_GOAL_BASE } = process.env;
			if (!YOLO_DURABLE_DIR || !TILLR_GOAL_BASE) throw new Error("The run's scratch or base is not staged.");
			const sessionId = typeof ctx.sessionManager?.getSessionId === "function" ? ctx.sessionManager.getSessionId() : "";
			const answered = (id: string) => ctx.sessionManager.getBranch().some((entry: any) =>
				entry.type === "message" && entry.message?.role === "toolResult" && entry.message.toolCallId === id);
			const transcript = ctx.sessionManager.getSessionFile() ?? "";
			const prep = prepareSurfaceWork(callId, YOLO_DURABLE_DIR, TILLR_GOAL_BASE, answered);
			if ("result" in prep) return awaitEndingCall(prep.result, callId, YOLO_DURABLE_DIR, signal);
			let wakes: string[];
			try {
				wakes = await queryOwedWakesAsync(since, "calling surface_work", sessionId);
			} catch (error: any) {
				writeAdapterFault(YOLO_DURABLE_DIR, callId, "owed-wakes-unanswered", error?.message ? String(error.message) : String(error), transcript);
				throw error;
			}
			return awaitEndingCall(finishSurfaceWork(prep, callId, args, YOLO_DURABLE_DIR, TILLR_GOAL_BASE, wakes, transcript), callId, YOLO_DURABLE_DIR, signal);
		},
	});
}
