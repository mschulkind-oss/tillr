import { readFileSync } from "node:fs";
import { join } from "node:path";

const pollIntervalMs = 50;

function readRecord(path: string): any | undefined {
	try {
		return JSON.parse(readFileSync(path, "utf8"));
	} catch {
		// A writer may be replacing a record; retry on the next poll.
		return undefined;
	}
}

function waitForPoll(signal?: AbortSignal): Promise<void> {
	return new Promise((resolve, reject) => {
		if (signal?.aborted) {
			reject(signal.reason ?? new DOMException("Aborted", "AbortError"));
			return;
		}
		const timer = setTimeout(() => {
			signal?.removeEventListener("abort", abort);
			resolve();
		}, pollIntervalMs);
		const abort = () => {
			clearTimeout(timer);
			signal?.removeEventListener("abort", abort);
			reject(signal?.reason ?? new DOMException("Aborted", "AbortError"));
		};
		signal?.addEventListener("abort", abort, { once: true });
	});
}

/** Resolve a just-published Pi ending offer without relying on parked-tool-calls. */
export async function awaitEndingCall(result: any, callId: string, durable: string, signal?: AbortSignal) {
	if (process.env.TILLR_ENDING_CAPABILITY !== "call-blocks" || result?.park !== true) return result;
	const answerPath = join(durable, "landing-answer.json");
	const settledPath = join(durable, "landing-settled.json");
	for (;;) {
		if (signal?.aborted) throw signal.reason ?? new DOMException("Aborted", "AbortError");
		const answer = readRecord(answerPath);
		if (answer?.call_id === callId && typeof answer.text === "string" && answer.text.trim()) {
			return {
				content: [{ type: "text", text: answer.text }],
				details: answer,
				isError: answer.kind !== "surfaced",
			};
		}
		const settled = readRecord(settledPath);
		if (settled?.call_id === callId) {
			return {
				content: [{ type: "text", text: "Landing settled." }],
				details: settled,
				isError: false,
			};
		}
		await waitForPoll(signal);
	}
}
