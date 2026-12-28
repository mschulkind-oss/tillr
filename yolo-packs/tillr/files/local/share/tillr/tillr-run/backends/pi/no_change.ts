import { execFileSync } from "node:child_process";
import { randomUUID } from "node:crypto";
import { readFileSync, renameSync, unlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { queryOwedWakesAsync, resolveEffectiveBase, writeAdapterFault } from "./keep-going.ts";
import { currentItemTitle, outsideWorkEntrySchema, validateOutsideWorkList } from "./outside_work.ts";
import { validateWorkingMethodsList, workingMethodEntrySchema } from "./working_methods.ts";
import { awaitEndingCall } from "./ending-call.ts";

function readRecord(path: string) {
	try { return JSON.parse(readFileSync(path, "utf8")); }
	catch (error: any) { if (error.code !== "ENOENT") throw error; return undefined; }
}

const park = { content: [], details: {}, park: true };

export interface NoChangeArgs { cause?: string; evidence?: string; why_no_change?: string; outside_work?: unknown; working_methods?: unknown; }

export function validateNoChangeArgs(args: NoChangeArgs): { cause: string; evidence: string; why_no_change: string } {
	const cause = typeof args?.cause === "string" ? args.cause.trim() : "";
	const evidence = typeof args?.evidence === "string" ? args.evidence.trim() : "";
	const whyNoChange = typeof args?.why_no_change === "string" ? args.why_no_change.trim() : "";
	const missing = [["cause", cause], ["evidence", evidence], ["why_no_change", whyNoChange]].filter(([, v]) => !v).map(([k]) => k);
	if (missing.length) throw new Error(`no_change is missing required field(s): ${missing.join(", ")}.`);
	return { cause, evidence, why_no_change: whyNoChange };
}

type NoChangePrepared =
	| { result: unknown }
	| { path: string; effectiveBase: string; state: any };

function prepareNoChange(
	callId: string, durable: string, base: string,
	answered: (id: string) => boolean,
): NoChangePrepared {
	if (!durable || !base) throw new Error("The run's scratch or base is not staged.");
	const effectiveBase = resolveEffectiveBase(durable, base);
	const answer = readRecord(join(durable, "landing-answer.json"));
	if (answer !== undefined && answer?.call_id === callId) {
		if (typeof answer.text !== "string" || !answer.text.trim()) throw new Error("The no_change answer has no text.");
		return { result: { content: [{ type: "text", text: answer.text }], details: answer, isError: true } };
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
	return { path, effectiveBase, state };
}

function finishNoChange(
	prep: { path: string; effectiveBase: string; state: any },
	callId: string, args: NoChangeArgs, cwd: string, base: string,
	wakes: string[], transcript: string, briefPath?: string,
) {
	if (wakes.length) throw new Error(`Wait for these background task wakes before calling no_change: ${wakes.join(", ")}.`);

	const finding = validateNoChangeArgs(args);
	const normalizedOutsideWork = validateOutsideWorkList(args?.outside_work, currentItemTitle(briefPath));
	const normalizedWorkingMethods = validateWorkingMethodsList(args?.working_methods);
	const git = (...gitArgs: string[]) => execFileSync("git", gitArgs, { cwd, encoding: "utf8" });
	if (git("rev-parse", "--verify", "HEAD").trim() !== prep.effectiveBase) {
		throw new Error(`A commit exists at HEAD (HEAD is not the ${prep.effectiveBase !== base ? "current" : "staged"} base); call \`land\` instead.`);
	}
	const status = git("status", "--porcelain=v1", "--untracked-files=all").trim();
	if (status.length > 0) {
		throw new Error(`The worktree is not clean; commit and call \`land\`, or remove uncommitted paths before calling no_change:\n${status}`);
	}
	const refusal = prep.state?.refused?.find((e: any) =>
		e.tool === "no_change" && e.base === prep.effectiveBase &&
		typeof e.finding?.cause === "string" && e.finding.cause.trim() === finding.cause &&
		typeof e.finding?.evidence === "string" && e.finding.evidence.trim() === finding.evidence &&
		typeof e.finding?.why_no_change === "string" && e.finding.why_no_change.trim() === finding.why_no_change,
	);
	if (refusal) {
		throw new Error(`This no_change finding was already refused. Provide new evidence or make the required change.\n${refusal.answer ?? ""}`);
	}
	const payload: Record<string, unknown> = { call_id: callId, tool: "no_change", base: prep.effectiveBase, finding, transcript };
	if (normalizedOutsideWork) payload.outside_work = normalizedOutsideWork;
	if (normalizedWorkingMethods) payload.working_methods = normalizedWorkingMethods;
	const temp = `${prep.path}.${randomUUID()}`;
	try {
		writeFileSync(temp, JSON.stringify(payload) + "\n", { mode: 0o600, flag: "wx" });
		renameSync(temp, prep.path);
	} finally {
		try { unlinkSync(temp); } catch (error: any) { if (error.code !== "ENOENT") throw error; }
	}
	return park;
}

export function executeNoChange(
	callId: string, args: NoChangeArgs, cwd: string, durable: string, base: string,
	owedWakes: () => string[], answered: (id: string) => boolean = () => false, transcript = "",
	briefPath?: string,
) {
	const prep = prepareNoChange(callId, durable, base, answered);
	if ("result" in prep) return prep.result;
	let wakes: string[];
	try {
		wakes = owedWakes();
	} catch (error: any) {
		writeAdapterFault(durable, callId, "owed-wakes-unanswered", error?.message ? String(error.message) : String(error), transcript);
		throw error;
	}
	return finishNoChange(prep, callId, args, cwd, base, wakes, transcript, briefPath);
}

export default function noChange(pi: any) {
	const since = Math.floor(Date.now() - process.uptime() * 1000) - 1000;
	pi.registerTool({
		name: "no_change",
		label: "No Change",
		description: "Report a reproduced finding that nothing in the repository needs changing, ending this run.",
		parameters: {
			type: "object",
			required: ["cause", "evidence", "why_no_change"],
			properties: {
				cause: { type: "string" },
				evidence: { type: "string" },
				why_no_change: { type: "string" },
				outside_work: {
					type: "array",
					description: "Optional list of outside-work defects discovered while working (surface-and-continue).",
					items: outsideWorkEntrySchema,
				},
				working_methods: {
					type: "array",
					description: "Optional list of up to 3 reusable working methods discovered during this run (repository terms only; no item or run IDs).",
					items: workingMethodEntrySchema,
				},
			},
			additionalProperties: false,
		},
		async execute(callId: string, args: NoChangeArgs, signal: AbortSignal, _update: unknown, ctx: any) {
			const { YOLO_DURABLE_DIR, TILLR_GOAL_BASE } = process.env;
			if (!YOLO_DURABLE_DIR || !TILLR_GOAL_BASE) throw new Error("The run's scratch or base is not staged.");
			const sessionId = typeof ctx.sessionManager?.getSessionId === "function" ? ctx.sessionManager.getSessionId() : "";
			const answered = (id: string) => ctx.sessionManager.getBranch().some((entry: any) =>
				entry.type === "message" && entry.message?.role === "toolResult" && entry.message.toolCallId === id);
			const transcript = ctx.sessionManager.getSessionFile() ?? "";
			const prep = prepareNoChange(callId, YOLO_DURABLE_DIR, TILLR_GOAL_BASE, answered);
			if ("result" in prep) return awaitEndingCall(prep.result, callId, YOLO_DURABLE_DIR, signal);
			let wakes: string[];
			try {
				wakes = await queryOwedWakesAsync(since, "calling no_change", sessionId);
			} catch (error: any) {
				writeAdapterFault(YOLO_DURABLE_DIR, callId, "owed-wakes-unanswered", error?.message ? String(error.message) : String(error), transcript);
				throw error;
			}
			return awaitEndingCall(finishNoChange(prep, callId, args, ctx.cwd, TILLR_GOAL_BASE, wakes, transcript), callId, YOLO_DURABLE_DIR, signal);
		},
	});
}
