// max-turns: enforces TILLR_MAX_TURNS inside Pi runs (for example, the classify seat's
// bounded turn budget). When TILLR_MAX_TURNS is a positive integer, this extension counts
// completed turns, blocks further tool calls once the ceiling is reached, records a
// structured budget-exhausted ending in YOLO_DURABLE_DIR/ending.json (when staged), and
// aborts the session so it cannot spin into unbounded loops.

import { writeFileSync } from "node:fs";
import { join } from "node:path";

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
	let exhausted = false;

	pi.on("tool_call", () => {
		if (!exhausted) return;
		return {
			block: true,
			reason: `turn budget exhausted (TILLR_MAX_TURNS=${limit})`,
		};
	});

	pi.on("turn_end", (_event: any, ctx: any) => {
		turns += 1;
		if (turns < limit) return;
		exhausted = true;
		recordBudgetExhausted(process.env.YOLO_DURABLE_DIR, limit);
		if (typeof ctx?.abort === "function") {
			ctx.abort();
		}
	});
}
