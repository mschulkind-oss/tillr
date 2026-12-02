import { randomUUID } from "node:crypto";
import { readFileSync, renameSync, unlinkSync, writeFileSync } from "node:fs";
import { join, posix } from "node:path";

export const MAX_OUTSIDE_WORK_PER_CALL = 16;
export const MAX_OUTSIDE_WORK_TITLE_BYTES = 200;
export const MAX_OUTSIDE_WORK_WORDS_BYTES = 16 * 1024;
export const MAX_OUTSIDE_WORK_CAUSE_KEY_BYTES = 160;
export const MAX_OUTSIDE_WORK_PATHS = 32;
export const MAX_OUTSIDE_WORK_CRITERIA = 4;
export const MAX_OUTSIDE_WORK_CRITERION_BYTES = 500;
export const MAX_OUTSIDE_WORK_BLOCK_REASON_BYTES = 200;

export const SURFACE_WORK_CALLS_FILE = "surface-work-calls.json";

export const outsideWorkEntrySchema = {
	type: "object",
	properties: {
		title: { type: "string" },
		words: { type: "string" },
		cause_key: { type: "string" },
		paths: { type: "array", items: { type: "string" } },
		criteria: { type: "array", items: { type: "string" } },
		seat: { type: "string", enum: ["build", "design"] },
	},
	required: ["title", "words"],
	additionalProperties: false,
};

export function normalizeOutsideWorkTitle(s: string): string {
	return s.replace(/`/g, "").toLowerCase().trim().split(/\s+/).filter(Boolean).join(" ");
}

export function currentItemTitle(briefPath?: string): string {
	const envTitle = process.env.TILLR_ITEM_TITLE?.trim();
	if (envTitle) return envTitle;
	const targetBrief = briefPath || process.env.BOARD_DRAIN_BRIEF;
	if (!targetBrief) return "";
	let raw: string;
	try {
		raw = readFileSync(targetBrief, "utf8");
	} catch {
		return "";
	}
	for (const line of raw.split("\n")) {
		const trimmed = line.trim();
		if (!trimmed) continue;
		if (trimmed.startsWith("# ")) {
			const idx = trimmed.indexOf(" — ", 2);
			if (idx !== -1) return trimmed.slice(idx + 3).trim();
		}
		break;
	}
	return "";
}

function utf8Bytes(s: string): number {
	return Buffer.byteLength(s, "utf8");
}

export function readSurfaceWorkCalls(durable: string): string[] {
	if (!durable) return [];
	try {
		const raw = readFileSync(join(durable, SURFACE_WORK_CALLS_FILE), "utf8");
		const parsed = JSON.parse(raw);
		return Array.isArray(parsed) ? parsed.filter((x): x is string => typeof x === "string") : [];
	} catch (error: any) {
		if (error.code === "ENOENT") return [];
		throw error;
	}
}

export function recordSurfaceWorkCall(durable: string, callId: string): void {
	if (!durable || !callId) return;
	const calls = readSurfaceWorkCalls(durable);
	if (calls.includes(callId)) return;
	calls.push(callId);
	const target = join(durable, SURFACE_WORK_CALLS_FILE);
	const temp = `${target}.${randomUUID()}`;
	try {
		writeFileSync(temp, JSON.stringify(calls) + "\n", { mode: 0o600, flag: "wx" });
		renameSync(temp, target);
	} finally {
		try {
			unlinkSync(temp);
		} catch (error: any) {
			if (error.code !== "ENOENT") throw error;
		}
	}
}

export function validateOutsideWorkEntry(
	raw: unknown,
	prefix: string,
	requireMode: boolean,
	currentTitle: string,
): Record<string, unknown> {
	if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
		throw new Error(`${prefix} must be an object.`);
	}
	const rec = raw as Record<string, unknown>;
	const title = typeof rec.title === "string" ? rec.title.trim() : "";
	if (!title || utf8Bytes(title) > MAX_OUTSIDE_WORK_TITLE_BYTES) {
		throw new Error(`${prefix}.title must be 1..${MAX_OUTSIDE_WORK_TITLE_BYTES} UTF-8 bytes.`);
	}
	if (/[\r\n]/.test(title)) {
		throw new Error(`${prefix}.title must be a single line.`);
	}
	if (title.includes("{{")) {
		throw new Error(`${prefix}.title must not contain \`{{\`.`);
	}
	if (currentTitle && normalizeOutsideWorkTitle(title) === normalizeOutsideWorkTitle(currentTitle)) {
		throw new Error(`${prefix}.title must not match the current item's own title.`);
	}

	const words = typeof rec.words === "string" ? rec.words : "";
	if (!words.trim() || utf8Bytes(words) > MAX_OUTSIDE_WORK_WORDS_BYTES) {
		throw new Error(`${prefix}.words must be non-empty and at most ${MAX_OUTSIDE_WORK_WORDS_BYTES} UTF-8 bytes.`);
	}

	const causeKey = typeof rec.cause_key === "string" ? rec.cause_key.trim() : "";
	if (causeKey) {
		if (utf8Bytes(causeKey) > MAX_OUTSIDE_WORK_CAUSE_KEY_BYTES) {
			throw new Error(`${prefix}.cause_key must be at most ${MAX_OUTSIDE_WORK_CAUSE_KEY_BYTES} bytes.`);
		}
		for (let i = 0; i < causeKey.length; i++) {
			const code = causeKey.charCodeAt(i);
			if (code < 0x21 || code > 0x7e) {
				throw new Error(`${prefix}.cause_key must contain only ASCII graphic characters.`);
			}
		}
	}

	const cleanPaths: string[] = [];
	if (rec.paths !== undefined) {
		if (!Array.isArray(rec.paths)) {
			throw new Error(`${prefix}.paths must be an array of strings.`);
		}
		if (rec.paths.length > MAX_OUTSIDE_WORK_PATHS) {
			throw new Error(`${prefix}.paths may have at most ${MAX_OUTSIDE_WORK_PATHS} entries.`);
		}
		for (let i = 0; i < rec.paths.length; i++) {
			const rawP = rec.paths[i];
			if (typeof rawP !== "string") {
				throw new Error(`${prefix}.paths[${i}] must be a string.`);
			}
			const p = rawP.trim().replace(/\\/g, "/");
			if (!p || p.startsWith("/")) {
				throw new Error(`${prefix}.paths[${i}] ${JSON.stringify(rawP)} must be repo-relative.`);
			}
			const cleaned = posix.normalize(p);
			if (cleaned === "." || cleaned === ".." || cleaned.startsWith("../") || cleaned.includes("/../")) {
				throw new Error(`${prefix}.paths[${i}] ${JSON.stringify(rawP)} must not escape the repository.`);
			}
			cleanPaths.push(cleaned);
		}
	}

	const cleanCriteria: string[] = [];
	if (rec.criteria !== undefined) {
		if (!Array.isArray(rec.criteria)) {
			throw new Error(`${prefix}.criteria must be an array of strings.`);
		}
		if (rec.criteria.length > MAX_OUTSIDE_WORK_CRITERIA) {
			throw new Error(`${prefix}.criteria may have at most ${MAX_OUTSIDE_WORK_CRITERIA} entries.`);
		}
		for (let i = 0; i < rec.criteria.length; i++) {
			const rawC = rec.criteria[i];
			if (typeof rawC !== "string") {
				throw new Error(`${prefix}.criteria[${i}] must be a string.`);
			}
			const c = rawC.trim();
			if (!c || utf8Bytes(c) > MAX_OUTSIDE_WORK_CRITERION_BYTES) {
				throw new Error(`${prefix}.criteria[${i}] must be 1..${MAX_OUTSIDE_WORK_CRITERION_BYTES} UTF-8 bytes.`);
			}
			if (/[\r\n]/.test(c)) {
				throw new Error(`${prefix}.criteria[${i}] must be a single line.`);
			}
			if (c.includes("{{")) {
				throw new Error(`${prefix}.criteria[${i}] must not contain \`{{\`.`);
			}
			cleanCriteria.push(c);
		}
	}

	const seat = typeof rec.seat === "string" && rec.seat.trim() ? rec.seat.trim() : "build";
	if (seat !== "build" && seat !== "design") {
		throw new Error(`${prefix}.seat ${JSON.stringify(seat)} must be "build" or "design".`);
	}

	const out: Record<string, unknown> = { title, words, seat };
	if (causeKey) out.cause_key = causeKey;
	if (cleanPaths.length > 0) out.paths = cleanPaths;
	if (cleanCriteria.length > 0) out.criteria = cleanCriteria;

	if (requireMode) {
		const mode = typeof rec.mode === "string" ? rec.mode.trim() : "";
		if (mode !== "continue" && mode !== "block") {
			throw new Error(`${prefix}.mode ${JSON.stringify(mode)} must be "continue" or "block".`);
		}
		out.mode = mode;
		if (mode === "block") {
			const reason = typeof rec.block_reason === "string" && rec.block_reason.trim()
				? rec.block_reason.trim()
				: title;
			if (/[\r\n]/.test(reason)) {
				throw new Error(`${prefix}.block_reason must be a single line.`);
			}
			if (utf8Bytes(reason) > MAX_OUTSIDE_WORK_BLOCK_REASON_BYTES) {
				throw new Error(`${prefix}.block_reason must be at most ${MAX_OUTSIDE_WORK_BLOCK_REASON_BYTES} UTF-8 bytes.`);
			}
			out.block_reason = reason;
		}
	}

	return out;
}

export function validateOutsideWorkList(raw: unknown, currentTitle: string): Record<string, unknown>[] | undefined {
	if (raw === undefined) return undefined;
	if (!Array.isArray(raw)) throw new Error("outside_work must be an array.");
	if (raw.length > MAX_OUTSIDE_WORK_PER_CALL) {
		throw new Error(`outside_work may have at most ${MAX_OUTSIDE_WORK_PER_CALL} entries.`);
	}
	const out: Record<string, unknown>[] = [];
	for (let i = 0; i < raw.length; i++) {
		out.push(validateOutsideWorkEntry(raw[i], `outside_work[${i}]`, false, currentTitle));
	}
	return out.length > 0 ? out : undefined;
}
