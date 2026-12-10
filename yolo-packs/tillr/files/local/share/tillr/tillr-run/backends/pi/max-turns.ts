// max-turns: enforces TILLR_MAX_TURNS inside Pi runs (for example, the classify seat's
// bounded turn budget). When TILLR_MAX_TURNS is a positive integer, this extension counts
// completed turns, injects a single wrap-up reminder 3 turns before the cap (when the cap
// is at least 5), blocks further tool calls once the ceiling is reached, records a
// structured budget-exhausted ending in YOLO_DURABLE_DIR/ending.json (when staged), and
// aborts the session so it cannot spin into unbounded loops.

import { writeFileSync } from "node:fs";
import { join } from "node:path";

const WRAP_UP_REMAINING_TURNS = 3;
const WRAP_UP_MIN_LIMIT = 5;

export function parseMaxTurns(raw: string | undefined): number {
	if (!raw) return 0;
	const trimmed = raw.trim();
	if (!/^[1-9][0-9]*$/.test(trimmed)) return 0;
	const parsed = Number.parseInt(trimmed, 10);
	return Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
}

function recordBudgetExhausted(durableDir: string | undefined, maxTurns: number): void {
	if (!durableDir) return;
	try {
		const payload = {
			cause: "budget-exhausted",
			detail: `turn budget exhausted (TILLR_MAX_TURNS=${maxTurns})`,
		};
		writeFileSync(join(durableDir, "ending.json"), JSON.stringify(payload) + "\n", "utf8");
	} catch {
		// Fail-open: aborting the session still bounds the run.
	}
}

export default function maxTurnsExtension(pi: any) {
	const limit = parseMaxTurns(process.env.TILLR_MAX_TURNS);
	if (limit <= 0) return;

	let turns = 0;
	let warned = false;
	let exhausted = false;

	pi.on("tool_call", () => {
		if (!exhausted) return;
		return {
			block: true,
			reason: `turn budget exhausted (TILLR_MAX_TURNS=${limit})`,
		};
	});

	pi.on("turn_end", (event: any, ctx: any) => {
		turns += 1;
		if (turns >= limit) {
			exhausted = true;
			recordBudgetExhausted(process.env.YOLO_DURABLE_DIR, limit);
			if (typeof ctx?.abort === "function") {
				ctx.abort();
			}
			return;
		}
		if (
			!warned &&
			limit >= WRAP_UP_MIN_LIMIT &&
			turns === limit - WRAP_UP_REMAINING_TURNS &&
			(event?.outcome === undefined || event.outcome === "completed")
		) {
			warned = true;
			const remaining = limit - turns;
			const entries = Array.isArray(event?.entries) ? [...event.entries] : [];
			entries.push({
				type: "custom_message",
				customType: "tillr-turn-budget-warning",
				content: `Turn budget warning: ${remaining} turns remain before TILLR_MAX_TURNS=${limit} aborts this run. Stop exploring and immediately write your required output file and final response.`,
				display: true,
			});
			return { entries };
		}
	});
}
