import { posix } from "node:path";

export const MAX_WORKING_METHODS_PER_RUN = 3;
export const MAX_METHOD_KEY_BYTES = 64;
export const MAX_METHOD_SUMMARY_BYTES = 120;
export const MAX_METHOD_COMMANDS = 8;
export const MAX_METHOD_COMMAND_BYTES = 80;
export const MAX_METHOD_PATHS = 16;
export const MAX_METHOD_SYMPTOM_BYTES = 160;
export const MAX_METHOD_RECIPE_BYTES = 600;
export const MAX_METHOD_RECIPE_LINES = 8;
export const MAX_METHOD_RETIRE_WHEN_BYTES = 200;

const METHOD_KEY_SHAPE = /^[a-z0-9][a-z0-9._/-]*$/;
const FORBIDDEN_ITEM_ID = /\bitem-[a-z0-9-]+\b/;
const FORBIDDEN_RUN_ID = /\brun-[a-z0-9-]+-a[0-9]+\b/;

const ALLOWED_KEYS = new Set([
	"method_key",
	"summary",
	"commands",
	"paths",
	"symptom",
	"recipe",
	"retire_when",
]);

export interface WorkingMethodEntry {
	method_key: string;
	summary: string;
	commands: string[];
	paths?: string[];
	symptom?: string;
	recipe: string;
	retire_when: string;
}

export const workingMethodEntrySchema = {
	type: "object",
	properties: {
		method_key: { type: "string" },
		summary: { type: "string" },
		commands: { type: "array", items: { type: "string" } },
		paths: { type: "array", items: { type: "string" } },
		symptom: { type: "string" },
		recipe: { type: "string" },
		retire_when: { type: "string" },
	},
	required: ["method_key", "summary", "commands", "recipe", "retire_when"],
	additionalProperties: false,
};

function utf8Bytes(s: string): number {
	return Buffer.byteLength(s, "utf8");
}

function collapseSpace(s: string): string {
	return s.trim().split(/\s+/).filter(Boolean).join(" ");
}

function normalizeRecipe(raw: string): string {
	const lines = raw.replace(/\r\n/g, "\n").split("\n").map((line) => line.replace(/[ \t\r]+$/, ""));
	while (lines.length > 0 && lines[0] === "") lines.shift();
	while (lines.length > 0 && lines[lines.length - 1] === "") lines.pop();
	return lines.join("\n");
}

function cleanRepoPath(raw: string, prefix: string): string {
	if (raw.includes("\\")) {
		throw new Error(`${prefix} ${JSON.stringify(raw)} must be a cleaned repo-relative prefix.`);
	}
	let p = raw.trim().replace(/\/+$/, "");
	if (!p || p.startsWith("/")) {
		throw new Error(`${prefix} ${JSON.stringify(raw)} must be a cleaned repo-relative prefix.`);
	}
	p = posix.normalize(p);
	if (p === "" || p === "." || p === ".." || p.startsWith("../")) {
		throw new Error(`${prefix} ${JSON.stringify(raw)} must be a cleaned repo-relative prefix.`);
	}
	return p;
}

function checkForbiddenTokens(text: string, prefix: string): void {
	const itemMatch = text.match(FORBIDDEN_ITEM_ID);
	if (itemMatch) {
		throw new Error(`${prefix} names an item id (${JSON.stringify(itemMatch[0])}); write it in repository terms.`);
	}
	const runMatch = text.match(FORBIDDEN_RUN_ID);
	if (runMatch) {
		throw new Error(`${prefix} names a run id (${JSON.stringify(runMatch[0])}); write it in repository terms.`);
	}
	if (text.includes(".yolo/durable") || text.includes("YOLO_DURABLE_DIR")) {
		throw new Error(`${prefix} cites a durable scratch path; write the command, not the scratch location.`);
	}
}

export function validateWorkingMethodEntry(raw: unknown, prefix: string): WorkingMethodEntry {
	if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
		throw new Error(`${prefix} must be an object.`);
	}
	const rec = raw as Record<string, unknown>;
	for (const key of Object.keys(rec)) {
		if (!ALLOWED_KEYS.has(key)) {
			throw new Error(`${prefix} has unknown field ${JSON.stringify(key)}.`);
		}
	}

	if (typeof rec.method_key !== "string") {
		throw new Error(`${prefix}.method_key must be a string.`);
	}
	const methodKey = rec.method_key.trim();
	if (!methodKey || utf8Bytes(methodKey) > MAX_METHOD_KEY_BYTES || !METHOD_KEY_SHAPE.test(methodKey)) {
		throw new Error(`${prefix}.method_key must be 1..${MAX_METHOD_KEY_BYTES} ASCII bytes matching ${METHOD_KEY_SHAPE}.`);
	}

	if (typeof rec.summary !== "string") {
		throw new Error(`${prefix}.summary must be a string.`);
	}
	if (/[\r\n]/.test(rec.summary)) {
		throw new Error(`${prefix}.summary must be a single line.`);
	}
	const summary = collapseSpace(rec.summary);
	if (!summary || utf8Bytes(summary) > MAX_METHOD_SUMMARY_BYTES) {
		throw new Error(`${prefix}.summary must be 1..${MAX_METHOD_SUMMARY_BYTES} bytes.`);
	}

	if (!Array.isArray(rec.commands)) {
		throw new Error(`${prefix}.commands must be an array of strings.`);
	}
	if (rec.commands.length < 1 || rec.commands.length > MAX_METHOD_COMMANDS) {
		throw new Error(`${prefix}.commands must hold 1..${MAX_METHOD_COMMANDS} entries.`);
	}
	const commands: string[] = [];
	for (let i = 0; i < rec.commands.length; i++) {
		const rawCmd = rec.commands[i];
		if (typeof rawCmd !== "string") {
			throw new Error(`${prefix}.commands[${i}] must be a string.`);
		}
		const cmd = collapseSpace(rawCmd);
		if (!cmd || utf8Bytes(cmd) > MAX_METHOD_COMMAND_BYTES) {
			throw new Error(`${prefix}.commands[${i}] must be 1..${MAX_METHOD_COMMAND_BYTES} bytes.`);
		}
		commands.push(cmd);
	}

	const paths: string[] = [];
	if (rec.paths !== undefined) {
		if (!Array.isArray(rec.paths)) {
			throw new Error(`${prefix}.paths must be an array of strings.`);
		}
		if (rec.paths.length > MAX_METHOD_PATHS) {
			throw new Error(`${prefix}.paths must hold 0..${MAX_METHOD_PATHS} entries.`);
		}
		for (let i = 0; i < rec.paths.length; i++) {
			const rawP = rec.paths[i];
			if (typeof rawP !== "string") {
				throw new Error(`${prefix}.paths[${i}] must be a string.`);
			}
			paths.push(cleanRepoPath(rawP, `${prefix}.paths[${i}]`));
		}
	}

	let symptom = "";
	if (rec.symptom !== undefined) {
		if (typeof rec.symptom !== "string") {
			throw new Error(`${prefix}.symptom must be a string.`);
		}
		if (/[\r\n]/.test(rec.symptom)) {
			throw new Error(`${prefix}.symptom must be a single line.`);
		}
		symptom = collapseSpace(rec.symptom);
		if (utf8Bytes(symptom) > MAX_METHOD_SYMPTOM_BYTES) {
			throw new Error(`${prefix}.symptom must be at most ${MAX_METHOD_SYMPTOM_BYTES} bytes.`);
		}
	}

	if (typeof rec.recipe !== "string") {
		throw new Error(`${prefix}.recipe must be a string.`);
	}
	const recipe = normalizeRecipe(rec.recipe);
	if (!recipe || utf8Bytes(recipe) > MAX_METHOD_RECIPE_BYTES) {
		throw new Error(`${prefix}.recipe must be 1..${MAX_METHOD_RECIPE_BYTES} bytes.`);
	}
	const lineCount = recipe.split("\n").length;
	if (lineCount > MAX_METHOD_RECIPE_LINES) {
		throw new Error(`${prefix}.recipe must be at most ${MAX_METHOD_RECIPE_LINES} lines.`);
	}

	if (typeof rec.retire_when !== "string") {
		throw new Error(`${prefix}.retire_when must be a string.`);
	}
	if (/[\r\n]/.test(rec.retire_when)) {
		throw new Error(`${prefix}.retire_when must be a single line.`);
	}
	const retireWhen = collapseSpace(rec.retire_when);
	if (!retireWhen || utf8Bytes(retireWhen) > MAX_METHOD_RETIRE_WHEN_BYTES) {
		throw new Error(`${prefix}.retire_when must be 1..${MAX_METHOD_RETIRE_WHEN_BYTES} bytes.`);
	}

	for (const text of [methodKey, summary, symptom, recipe, retireWhen, ...commands, ...paths]) {
		checkForbiddenTokens(text, prefix);
	}

	const out: WorkingMethodEntry = {
		method_key: methodKey,
		summary,
		commands,
		recipe,
		retire_when: retireWhen,
	};
	if (paths.length > 0) out.paths = paths;
	if (symptom) out.symptom = symptom;
	return out;
}

export function validateWorkingMethodsList(raw: unknown): WorkingMethodEntry[] | undefined {
	if (raw === undefined) return undefined;
	if (!Array.isArray(raw)) {
		throw new Error("working_methods must be an array.");
	}
	if (raw.length > MAX_WORKING_METHODS_PER_RUN) {
		throw new Error(`working_methods may have at most ${MAX_WORKING_METHODS_PER_RUN} entries, got ${raw.length}.`);
	}
	const seen = new Set<string>();
	const out: WorkingMethodEntry[] = [];
	for (let i = 0; i < raw.length; i++) {
		const entry = validateWorkingMethodEntry(raw[i], `working_methods[${i}]`);
		if (seen.has(entry.method_key)) {
			throw new Error(`working_methods[${i}]: working method ${JSON.stringify(entry.method_key)} is repeated in one ending call.`);
		}
		seen.add(entry.method_key);
		out.push(entry);
	}
	return out.length > 0 ? out : undefined;
}
