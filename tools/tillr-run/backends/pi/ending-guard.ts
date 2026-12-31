import { execFileSync } from "node:child_process";
import { readFileSync, statSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";

// The ending a node must reach, resolved by tillr-drain's workflow contract and
// exported as TILLR_NODE_ENDING_CONTRACT. land nodes keep their own guard in
// land.ts and keep-going.ts, so this extension covers verdict and finish nodes.
interface EndingContract {
	kind: string;
	required_tools: string[];
	required_artifacts?: string[];
	max_nudges?: number;
}

const DEFAULT_MAX_NUDGES = 2;
const VERDICT_RESULTS = ["done", "failed", "blocked"];

function readContract(): EndingContract | undefined {
	const raw = process.env.TILLR_NODE_ENDING_CONTRACT;
	if (!raw) return undefined;
	const contract = JSON.parse(raw) as EndingContract;
	if (contract.kind === "land") return undefined;
	return contract;
}

function checkRequiredArtifacts(paths: string[] | undefined): void {
	for (const path of paths ?? []) {
		let size = 0;
		try {
			size = statSync(join(process.cwd(), path)).size;
		} catch {
			throw new Error(`required artifact ${path} is missing; write it before ending.`);
		}
		if (size === 0) throw new Error(`required artifact ${path} is empty; write it before ending.`);
	}
}

// Conflict-answer refusal (D-CAFG2 and D-CAFG3 of the conflict-answer finish-guard design). A
// conflict-answer finish_node is accepted only when one answer exists: HEAD moved past the start
// commit recorded in node-start-head, a non-empty answer file is in the durable directory, or the
// summary or report carries an answer line. Returns the refusal text, or undefined to accept.
const CONFLICT_ANSWER_FILES = ["amendment-statement.json", "left-undone-answer.json", "split-statement.json"];
const CONFLICT_ANSWER_REFUSAL =
	"finish_node on this conflict-answer node needs an accepted answer first. " +
	"Write one of: amendment-statement.json, left-undone-answer.json or split-statement.json in the run's durable directory; " +
	"or put a line NO-AMENDMENT: <reason>, OBSTACLE: owner, NEXT-ACTOR: owner or NEXT-ACTOR: build in the summary or report; " +
	"or commit your answer so HEAD moves past the node's start commit.";

function currentHead(): string | undefined {
	try {
		return execFileSync("git", ["rev-parse", "HEAD"], { cwd: process.cwd(), encoding: "utf8", stdio: ["ignore", "pipe", "ignore"] }).trim();
	} catch {
		return undefined;
	}
}

function committedSinceStart(durable: string): boolean {
	let start: string;
	try {
		start = readFileSync(join(durable, "node-start-head"), "utf8").trim();
	} catch {
		return false;
	}
	const head = currentHead();
	return head !== undefined && head !== start;
}

// stripMarkdownEmphasis mirrors settle.go: trim space, one leading and one trailing "**", trim space.
function stripMarkdownEmphasis(s: string): string {
	return s.trim().replace(/^\*\*/, "").replace(/\*\*$/, "").trim();
}

// drainNoAmendmentLine mirrors parseNoAmendmentReport: NO-AMENDMENT: (any case) with a reason,
// tolerating leading markdown headings (#), list bullets (- / *), or bolded label (**NO-AMENDMENT:**).
function drainNoAmendmentLine(raw: string): boolean {
	let t = raw.trim().replace(/^#+\s*/, "").replace(/^[-*]\s+/, "");
	t = stripMarkdownEmphasis(t).replace(/^\*\*NO-AMENDMENT:\*\*/i, "NO-AMENDMENT:");
	return t.length >= 13 && t.slice(0, 13).toUpperCase() === "NO-AMENDMENT:" && t.slice(13).trim() !== "";
}

// drainOwnerObstacleLine mirrors parseOwnerEscalation: OBSTACLE: owner after emphasis strip only.
function drainOwnerObstacleLine(raw: string): boolean {
	const t = stripMarkdownEmphasis(raw);
	return t.length >= 9 && t.slice(0, 9).toUpperCase() === "OBSTACLE:" && t.slice(9).trim().toLowerCase() === "owner";
}

// drainNextActorLine mirrors DesignNextActor: the NEXT-ACTOR field (trimmed of * and backticks, spaces
// tolerated before the colon) whose value's first word is owner or build.
function drainNextActorLine(raw: string): boolean {
	const line = raw.trim();
	const colon = line.indexOf(":");
	if (colon < 0) return false;
	const name = line.slice(0, colon).replace(/^[*`]+|[*`]+$/g, "").trim();
	if (name.toUpperCase() !== "NEXT-ACTOR") return false;
	const value = line.slice(colon + 1).trim().replace(/^[*` ]+/, "").toLowerCase();
	const word = /^[a-z]*/.exec(value)?.[0] ?? "";
	return word === "owner" || word === "build";
}

function hasAnswerLine(text: string): boolean {
	return text.split("\n").some((raw) => drainNoAmendmentLine(raw) || drainOwnerObstacleLine(raw) || drainNextActorLine(raw));
}

// isNonEmptyRegularFile: a regular file with content. Directories and empty files are not answers.
function isNonEmptyRegularFile(path: string): boolean {
	try {
		const info = statSync(path);
		return info.isFile() && info.size > 0;
	} catch {
		return false;
	}
}

function conflictAnswerRefusal(contract: EndingContract, summary: string, reportPath?: string): string | undefined {
	if (contract.kind !== "conflict-answer") return undefined;
	const durable = process.env.YOLO_DURABLE_DIR ?? "";
	if (durable && committedSinceStart(durable)) return undefined;
	for (const name of CONFLICT_ANSWER_FILES) {
		if (isNonEmptyRegularFile(join(durable, name))) return undefined;
	}
	if (hasAnswerLine(summary)) return undefined;
	if (reportPath) {
		try {
			if (hasAnswerLine(readFileSync(resolve(process.cwd(), reportPath), "utf8"))) return undefined;
		} catch {
			// unreadable report: no answer from it
		}
	}
	if (durable) {
		for (const name of ["report.md", "node-report.md"]) {
			try {
				if (hasAnswerLine(readFileSync(join(durable, name), "utf8"))) return undefined;
			} catch {
				// missing or unreadable default report: ignore
			}
		}
	}
	let note = "";
	if (!durable || !statSyncOrUndefined(join(durable, "node-start-head"))) {
		note = " (The commit answer could not be checked: node-start-head is missing from the durable directory.)";
	} else if (currentHead() === undefined) {
		note = " (The commit answer could not be checked: HEAD cannot be read.)";
	}
	return CONFLICT_ANSWER_REFUSAL + note;
}

function writeEndingRecord(record: Record<string, unknown>): void {
	const durable = process.env.YOLO_DURABLE_DIR;
	if (!durable) return;
	writeFileSync(join(durable, "ending.json"), JSON.stringify(record) + "\n");
}

// The guard is satisfied when an ending tool, or obstacle, returned without error during the run.
function endingSatisfied(messages: any[] | undefined, required: string[]): boolean {
	return (messages ?? []).some((message) =>
		message?.role === "toolResult" && message.isError !== true && required.includes(message.toolName));
}

const verdictSchema = {
	type: "object",
	properties: {
		result: { type: "string", enum: VERDICT_RESULTS },
		summary: { type: "string" },
		blockers: { type: "array", items: { type: "string" } },
		report_path: { type: "string" },
	},
	required: ["result", "summary"],
	additionalProperties: false,
};

const finishSchema = {
	type: "object",
	properties: {
		summary: { type: "string" },
		report_path: { type: "string" },
	},
	required: ["summary"],
	additionalProperties: false,
};

export default function endingGuard(pi: any) {
	const contract = readContract();
	if (!contract) return;
	const required = contract.required_tools;
	const maxNudges = contract.max_nudges ?? DEFAULT_MAX_NUDGES;
	let nudges = 0;
	let pendingNudge = false;

	if (contract.kind === "verdict") {
		pi.registerTool({
			name: "verdict",
			label: "Verdict",
			description: "End this judge node with its verdict: done, failed, or blocked.",
			parameters: verdictSchema,
			async execute(_callId: string, args: { result: string; summary: string; blockers?: string[]; report_path?: string }) {
				if (!VERDICT_RESULTS.includes(args.result)) throw new Error(`result must be one of: ${VERDICT_RESULTS.join(", ")}.`);
				if (args.result === "done" && args.blockers?.length) {
					throw new Error("result done is refused while blockers are listed; use failed or blocked.");
				}
				checkRequiredArtifacts(contract.required_artifacts);
				writeEndingRecord({ kind: contract.kind, result: args.result, summary: args.summary, blockers: args.blockers ?? [], report_path: args.report_path });
				return { content: [{ type: "text", text: `RESULT: ${args.result}\n${args.summary}` }], details: { result: args.result } };
			},
		});
	} else {
		pi.registerTool({
			name: "finish_node",
			label: "Finish node",
			description: "End this node after its required artifacts are written.",
			parameters: finishSchema,
			async execute(_callId: string, args: { summary: string; report_path?: string }) {
				checkRequiredArtifacts(contract.required_artifacts);
				const refusal = conflictAnswerRefusal(contract, args.summary, args.report_path);
				if (refusal) throw new Error(refusal);
				writeEndingRecord({ kind: contract.kind, summary: args.summary, report_path: args.report_path });
				return { content: [{ type: "text", text: `Node finished: ${args.summary}` }], details: {} };
			},
		});
	}

	pi.on("agent_end", (event: any) => {
		const messages = event?.messages ?? [];
		const last = [...messages].reverse().find((message: any) => message?.role === "assistant");
		pendingNudge = !endingSatisfied(messages, required) && last?.stopReason === "stop";
	});

	pi.on("agent_before_settle", (event: any) => {
		if (!pendingNudge) return undefined;
		pendingNudge = false;
		const pause = process.env.TILLR_PAUSE_REQUEST;
		if (pause && statSyncOrUndefined(pause)) return undefined;
		if (event?.outcome !== undefined && event.outcome !== "completed") return undefined;
		if (nudges >= maxNudges) return undefined;
		nudges++;
		const names = required.map((tool) => `\`${tool}\``).join(" or ");
		return {
			continue: true,
			entries: [...(event?.entries ?? []), {
				type: "custom_message",
				customType: "tillr-ending",
				content: `You ended without calling a required ending tool. Call ${names}.`,
				display: true,
			}],
		};
	});
}

function statSyncOrUndefined(path: string): boolean {
	try {
		statSync(path);
		return true;
	} catch {
		return false;
	}
}
