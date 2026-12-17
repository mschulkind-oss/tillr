import { statSync, writeFileSync } from "node:fs";
import { join } from "node:path";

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
