import { execFileSync, spawnSync } from "node:child_process";
import { randomUUID } from "node:crypto";
import { readFileSync, renameSync, unlinkSync, writeFileSync } from "node:fs";
import { basename, dirname, join } from "node:path";
import { queryOwedWakesAsync, resolveEffectiveBase, writeAdapterFault } from "./keep-going.ts";
import { awaitEndingCall } from "./ending-call.ts";
import { currentItemTitle, outsideWorkEntrySchema, validateOutsideWorkList } from "./outside_work.ts";
import { validateWorkingMethodsList, workingMethodEntrySchema } from "./working_methods.ts";

function readRecord(path: string) {
	try {
		return JSON.parse(readFileSync(path, "utf8"));
	} catch (error: any) {
		if (error.code !== "ENOENT") throw error;
		return undefined;
	}
}

function runOfferChecks(cwd: string, durable: string, base: string, head: string, callId: string): void {
	const args = ["offer-check", "--cwd", cwd, "--durable", durable, "--base", base, "--head", head];
	if (callId) args.push("--call-id", callId);
	const result = spawnSync(process.env.TILLR_RUN_BIN || "tillr-run", args, { cwd, encoding: "utf8" });
	if (result.error) {
		throw new Error(`tillr-run offer-check failed: ${result.error.message}`);
	}
	if (result.status !== 0) {
		const detail = String(result.stdout ?? "").trim() || String(result.stderr ?? "").trim() || `tillr-run offer-check exited ${result.status ?? "non-zero"}`;
		throw new Error(detail);
	}
}

const park = { content: [], details: {}, park: true };

const VALID_LEFT_UNDONE_REASONS = new Set([
	"other-seat",
	"tree-does-not-establish",
	"tree-contradicts",
	"ruling-forbids",
]);

// savedRequestWords returns the saved request words of a filed request's brief, or undefined
// when the brief is not one; left_undone is only supported on filed requests.
function savedRequestWords(briefPath?: string): string | undefined {
	const target = briefPath || process.env.BOARD_DRAIN_BRIEF;
	if (!target) return undefined;
	let raw: string;
	try {
		raw = readFileSync(target, "utf8");
	} catch {
		return undefined;
	}
	const match = /^## Saved request words \(verbatim; \d+ bytes\)\n/m.exec(raw);
	return match ? raw.slice(match.index + match[0].length) : undefined;
}

function canonicalLeftUndoneQuote(quote: string, requestWords: string): string | undefined {
	const normalize = (input: string) => {
		let text = "";
		const starts: number[] = [];
		const ends: number[] = [];
		let pendingSpaceStart = -1;
		let pendingSpaceEnd = -1;
		const append = (value: string, start: number, end: number) => {
			for (let j = 0; j < value.length; j++) {
				starts.push(start);
				ends.push(end);
			}
			text += value;
		};
		for (let i = 0; i < input.length;) {
			const char = String.fromCodePoint(input.codePointAt(i) ?? 0);
			const end = i + char.length;
			if (char === "`") {
				i = end;
				continue;
			}
			if (/\s/u.test(char)) {
				if (pendingSpaceStart < 0) pendingSpaceStart = i;
				pendingSpaceEnd = end;
				i = end;
				continue;
			}
			if (pendingSpaceStart >= 0 && text) append(" ", pendingSpaceStart, pendingSpaceEnd);
			pendingSpaceStart = -1;
			pendingSpaceEnd = -1;
			append(char, i, end);
			i = end;
		}
		return { text, starts, ends };
	};
	const quoted = normalize(quote);
	if (!quoted.text) return undefined;
	const saved = normalize(requestWords);
	const at = saved.text.indexOf(quoted.text);
	if (at < 0) return undefined;
	return requestWords.slice(saved.starts[at], saved.ends[at + quoted.text.length - 1]);
}

function validateLeftUndone(raw: unknown, requestWords: string | undefined) {
	if (raw === undefined) return undefined;
	if (requestWords === undefined) {
		throw new Error("left_undone is only supported on filed requests; this item is not one, so land without left_undone.");
	}
	if (!Array.isArray(raw)) throw new Error("left_undone must be an array.");
	const out = [];
	for (let i = 0; i < raw.length; i++) {
		const item = raw[i];
		if (!item || typeof item !== "object" || Array.isArray(item)) {
			throw new Error(`left_undone[${i}] must be an object.`);
		}
		const rec = item as Record<string, unknown>;
		const rawQuote = typeof rec.quote === "string" ? rec.quote : "";
		const quote = rawQuote ? canonicalLeftUndoneQuote(rawQuote, requestWords) : "";
		const criterionId = typeof rec.criterion_id === "string" ? rec.criterion_id.trim() : "";
		if (!quote && !rawQuote && !criterionId) {
			throw new Error(`left_undone[${i}] must provide a non-empty quote or criterion_id.`);
		}
		const reason = typeof rec.reason === "string" ? rec.reason.trim() : "";
		if (!VALID_LEFT_UNDONE_REASONS.has(reason)) {
			throw new Error(`left_undone[${i}].reason must be one of: ${[...VALID_LEFT_UNDONE_REASONS].join(", ")}.`);
		}
		const evidence = typeof rec.evidence === "string" ? rec.evidence.trim() : "";
		if (!evidence) {
			throw new Error(`left_undone[${i}].evidence must be non-empty.`);
		}
		if (rawQuote && !quote) {
			throw new Error(
				`Your LEFT-UNDONE quote ${JSON.stringify(rawQuote)} is not found in the saved request words, even after ignoring inline Markdown backticks and whitespace. ` +
				`Correct it or name a filer criterion_id, then call land again in this session; do not exit.\n\nSaved request words:\n${requestWords}`,
			);
		}
		const entry: Record<string, string> = { reason, evidence };
		if (quote) entry.quote = quote;
		if (criterionId) entry.criterion_id = criterionId;
		out.push(entry);
	}
	return out.length > 0 ? out : undefined;
}

function validateFlakeClaims(raw: unknown): Record<string, string>[] | undefined {
	if (raw === undefined) return undefined;
	if (!Array.isArray(raw)) throw new Error("flake_claims must be an array.");
	if (raw.length > 3) throw new Error("flake_claims may have at most 3 entries per run.");
	const out: Record<string, string>[] = [];
	for (let i = 0; i < raw.length; i++) {
		const item = raw[i];
		if (!item || typeof item !== "object" || Array.isArray(item)) {
			throw new Error(`flake_claims[${i}] must be an object.`);
		}
		const rec = item as Record<string, unknown>;
		const selector = typeof rec.selector === "string" ? rec.selector.trim() : "";
		const evidence = typeof rec.evidence === "string" ? rec.evidence.trim() : "";
		if (!selector) throw new Error(`flake_claims[${i}].selector must be non-empty.`);
		if (!evidence) throw new Error(`flake_claims[${i}].evidence must be non-empty.`);
		const entry: Record<string, string> = { selector, evidence };
		if (typeof rec.output === "string" && rec.output.trim()) entry.output = rec.output.trim();
		out.push(entry);
	}
	return out.length > 0 ? out : undefined;
}

function laneItemBase(durable: string, cwd: string): string {
	const laneRoot = (process.env.TILLR_LANE_ROOT || "").trim();
	const laneId = (process.env.TILLR_LANE_ID || "").trim();
	const candidates: string[] = [];
	if (laneRoot && laneId) candidates.push(join(laneRoot, laneId));
	if (durable) {
		const runsDir = dirname(durable);
		if (basename(runsDir) === "runs") candidates.push(dirname(runsDir));
	}
	if (cwd && basename(cwd) === "worktree") candidates.push(dirname(cwd));
	for (const dir of candidates) {
		try {
			const sha = readFileSync(join(dir, "item_base_sha"), "utf8").trim();
			if (sha) return sha;
		} catch {
			// Absent or unreadable; try next candidate.
		}
	}
	return "";
}

type LandPrepared =
	| { result: unknown }
	| { path: string; commit: string; effectiveBase: string };

function postStageBase(durable: string, cwd: string, supplied: string, head: string): string {
	const rb = readRecord(join(durable, "rebased-base.json"));
	// A rebase that moved HEAD onto head is not a pin. A no-op rebase (from == to == head)
	// did not move HEAD, so head is still the post-stage commit and the staged base applies.
	const rebasedTo = typeof rb?.rebased_to_head === "string" ? rb.rebased_to_head.trim() : "";
	const rebasedFrom = typeof rb?.rebased_from_head === "string" ? rb.rebased_from_head.trim() : "";
	if (rebasedTo === head && rebasedFrom !== head) return "";
	const candidates = [supplied.trim(), typeof rb?.staged_base_sha === "string" ? rb.staged_base_sha.trim() : ""];
	for (const cand of candidates) {
		if (!cand || cand === head) continue;
		try {
			execFileSync("git", ["merge-base", "--is-ancestor", cand, head], { cwd, stdio: "ignore" });
			return cand;
		} catch {
			// Not an ancestor of HEAD; try the next candidate.
		}
	}
	return "";
}

function prepareLand(
	callId: string, cwd: string, durable: string, base: string,
	answered: (id: string) => boolean,
): LandPrepared {
	if (!durable || !base) throw new Error("The run's scratch or base is not staged.");
	let effectiveBase = resolveEffectiveBase(durable, base);
	const answer = readRecord(join(durable, "landing-answer.json"));
	if (answer !== undefined && answer?.call_id === callId) {
		if (typeof answer.text !== "string" || !answer.text.trim()) throw new Error("The landing answer has no text.");
		return { result: { content: [{ type: "text", text: answer.text }], details: answer, isError: true } };
	}
	const path = join(durable, "landing-offer.json");
	const offer = readRecord(path);
	if (offer?.call_id === callId) return { result: park };
	// A parked call never gets a tool result, so an offer whose call already has one never
	// parked: pi failed it after the write. Leaving it would refuse every later ending call.
	if (offer !== undefined && typeof offer?.call_id === "string" && answered(offer.call_id)) unlinkSync(path);
	else if (offer !== undefined) {
		return {
			result: {
				content: [{ type: "text", text: `Land call ${offer?.call_id ?? "unknown"} was already accepted. Make no other tool call; this session is ending.` }],
				details: { already_accepted: true, call_id: offer?.call_id },
				isError: false,
			},
		};
	}
	const state = readRecord(join(durable, "landing-state.json"));
	const open = state?.open?.find((entry: { call_id: string }) => entry.call_id !== callId && !answered(entry.call_id));
	if (open) throw new Error(`Another land call is open: ${open.call_id}.`);
	if (state?.open?.some((entry: { call_id: string }) => entry.call_id === callId)) return { result: park };
	// A staged answer whose call is neither open nor answered in this session is left over from a
	// prior session (clearStaleLandingSessionArtifacts empties the open list on a fresh session).
	// No live call can receive it, so it must not refuse this offer; an answer for a call still open
	// here is refused by the open-call check above.
	const git = (...args: string[]) => execFileSync("git", args, { cwd, encoding: "utf8" });
	const commit = git("rev-parse", "--verify", "HEAD").trim();
	if (commit === effectiveBase) {
		// When the node base was pinned at HEAD (e.g. after a restage or between-node
		// rebase) while the item's own base (item_base_sha) is still behind HEAD,
		// item_base_sha..HEAD is the commit range to offer; any prior refusal on
		// HEAD is still enforced below.
		const itemBase = laneItemBase(durable, cwd);
		if (itemBase && itemBase !== commit) {
			try {
				git("merge-base", "--is-ancestor", itemBase, commit);
				effectiveBase = itemBase;
			} catch {
				// itemBase is not an ancestor of HEAD; keep effectiveBase.
			}
		}
	}
	if (commit === effectiveBase) {
		// The node base was pinned at a commit made after the staged base, with no rebase
		// onto HEAD recorded: the staged base..HEAD is the commit range to offer.
		const staged = postStageBase(durable, cwd, base, commit);
		if (staged) effectiveBase = staged;
	}
	if (commit === effectiveBase) throw new Error(`There is no commit to offer: HEAD is still the ${effectiveBase !== base ? "current" : "staged"} base.`);

	const changed = new Set([
		...git("diff", "--name-only", "--no-renames", "-z").split("\0"),
		...git("diff", "--cached", "--name-only", "--no-renames", "-z").split("\0"),
		...git("ls-files", "--others", "--exclude-standard", "-z").split("\0"),
	]);
	const dirty = [...changed].filter((name) => name);
	if (dirty.length) throw new Error(`Commit or remove these uncommitted paths:\n${dirty.join("\n")}`);
	const refusal = state?.refused?.find((entry: { commit: string; report_only?: boolean }) =>
		entry.commit === commit && entry.report_only !== true);
	if (refusal) throw new Error(`This commit was already refused. A new commit is required.\n${refusal.answer}`);
	return { path, commit, effectiveBase };
}

function finishLand(
	prep: { path: string; commit: string; effectiveBase: string },
	callId: string, cwd: string, durable: string,
	wakes: string[], transcript: string,
	leftUndone?: unknown, outsideWork?: unknown, briefPath?: string, flakeClaims?: unknown, workingMethods?: unknown,
) {
	if (wakes.length) throw new Error(`Wait for these background task wakes before calling land: ${wakes.join(", ")}.`);
	const normalizedLeftUndone = validateLeftUndone(leftUndone, savedRequestWords(briefPath));
	const normalizedOutsideWork = validateOutsideWorkList(outsideWork, currentItemTitle(briefPath));
	const normalizedFlakeClaims = validateFlakeClaims(flakeClaims);
	const normalizedWorkingMethods = validateWorkingMethodsList(workingMethods);
	runOfferChecks(cwd, durable, prep.effectiveBase, prep.commit, callId);

	const payload: Record<string, unknown> = { call_id: callId, commit: prep.commit, base: prep.effectiveBase, transcript };
	if (normalizedLeftUndone) payload.left_undone = normalizedLeftUndone;
	if (normalizedOutsideWork) payload.outside_work = normalizedOutsideWork;
	if (normalizedFlakeClaims) payload.flake_claims = normalizedFlakeClaims;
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

export function executeLand(
	callId: string, cwd: string, durable: string, base: string,
	owedWakes: () => string[], answered: (id: string) => boolean = () => false, transcript = "",
	leftUndone?: unknown, outsideWork?: unknown, briefPath?: string, flakeClaims?: unknown, workingMethods?: unknown,
) {
	const prep = prepareLand(callId, cwd, durable, base, answered);
	if ("result" in prep) return prep.result;
	if (!transcript) throw new Error("Pi has no session file; cannot offer land.");
	let wakes: string[];
	try {
		wakes = owedWakes();
	} catch (error: any) {
		writeAdapterFault(durable, callId, "owed-wakes-unanswered", error?.message ? String(error.message) : String(error), transcript);
		throw error;
	}
	return finishLand(prep, callId, cwd, durable, wakes, transcript, leftUndone, outsideWork, briefPath, flakeClaims, workingMethods);
}

export default function land(pi: any) {
	const since = Math.floor(Date.now() - process.uptime() * 1000) - 1000;
	pi.registerTool({
		name: "land",
		label: "Land",
		description: "Offer the commit at HEAD for landing, ending this run.",
		parameters: {
			type: "object",
			properties: {
				left_undone: {
					type: "array",
					description: "Optional list of sentences or criteria left undone due to a request flaw, with reason and evidence.",
					items: {
						type: "object",
						properties: {
							quote: { type: "string" },
							criterion_id: { type: "string" },
							reason: { type: "string", enum: ["other-seat", "tree-does-not-establish", "tree-contradicts", "ruling-forbids"] },
							evidence: { type: "string" },
						},
						required: ["reason", "evidence"],
						additionalProperties: false,
					},
				},
				outside_work: {
					type: "array",
					description: "Optional list of outside-work defects discovered while working (surface-and-continue).",
					items: outsideWorkEntrySchema,
				},
				flake_claims: {
					type: "array",
					description: "Optional list of failing tests judged unrelated to this change, with evidence for flake quarantine.",
					items: {
						type: "object",
						properties: {
							selector: { type: "string" },
							evidence: { type: "string" },
							output: { type: "string" },
						},
						required: ["selector", "evidence"],
						additionalProperties: false,
					},
				},
				working_methods: {
					type: "array",
					description: "Optional list of up to 3 reusable working methods discovered during this run (repository terms only; no item or run IDs).",
					items: workingMethodEntrySchema,
				},
			},
			additionalProperties: false,
		},
		// Pi settles execute's value with `.then`, so it must be a promise; async also turns a
		// throw into a rejection.
		async execute(callId: string, args: { left_undone?: unknown; outside_work?: unknown; flake_claims?: unknown; working_methods?: unknown }, signal: AbortSignal, _update: unknown, ctx: { cwd: string; sessionManager: { getSessionId?(): string; getSessionFile(): string | undefined; getBranch(): { type: string; message?: { role: string; toolCallId?: string } }[] } }) {
			const { YOLO_DURABLE_DIR, TILLR_GOAL_BASE } = process.env;
			if (!YOLO_DURABLE_DIR || !TILLR_GOAL_BASE) throw new Error("The run's scratch or base is not staged.");
			const sessionId = typeof ctx.sessionManager.getSessionId === "function" ? ctx.sessionManager.getSessionId() : "";
			const answered = (id: string) => ctx.sessionManager.getBranch().some((entry) =>
				entry.type === "message" && entry.message?.role === "toolResult" && entry.message.toolCallId === id);
			const sessionFile = ctx.sessionManager.getSessionFile();
			if (!sessionFile) throw new Error("Pi has no session file; cannot offer land.");
			const prep = prepareLand(callId, ctx.cwd, YOLO_DURABLE_DIR, TILLR_GOAL_BASE, answered);
			if ("result" in prep) return awaitEndingCall(prep.result, callId, YOLO_DURABLE_DIR, signal);
			let wakes: string[];
			try {
				wakes = await queryOwedWakesAsync(since, "offering", sessionId);
			} catch (error: any) {
				writeAdapterFault(YOLO_DURABLE_DIR, callId, "owed-wakes-unanswered", error?.message ? String(error.message) : String(error), sessionFile);
				throw error;
			}
			return awaitEndingCall(finishLand(prep, callId, ctx.cwd, YOLO_DURABLE_DIR, wakes, sessionFile, args?.left_undone, args?.outside_work, undefined, args?.flake_claims, args?.working_methods), callId, YOLO_DURABLE_DIR, signal);
		},
	});
}
