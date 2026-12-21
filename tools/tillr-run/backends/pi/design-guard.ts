import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";

export interface ParentToolLimits {
	stripped_tools: string[];
	uncapped_commands: string[];
	shell_warn_at: number;
	shell_cap: number;
	read_warn_at: number;
	read_cap: number;
	read_bonus_per_batch: number;
	scout_unlock_on_fail: boolean;
}

export interface SubagentPolicy {
	version?: number;
	seat?: string;
	agents?: Record<string, { fallbacks?: unknown[] }>;
	parent_limits?: ParentToolLimits;
}

export const PARALLEL_SCOUT_SYNTAX =
	'subagent({ workflow: "parallel", args: { tasks: [{ agent: "scout", task: "..." }] } })';

export function splitShellSegments(command: string): string[] {
	const segments: string[] = [];
	let current = "";
	let inSingle = false;
	let inDouble = false;
	let escaped = false;
	for (let i = 0; i < command.length; i++) {
		const ch = command[i];
		if (escaped) {
			current += ch;
			escaped = false;
			continue;
		}
		if (ch === "\\" && !inSingle) {
			current += ch;
			escaped = true;
			continue;
		}
		if (ch === "'" && !inDouble) {
			inSingle = !inSingle;
			current += ch;
			continue;
		}
		if (ch === '"' && !inSingle) {
			inDouble = !inDouble;
			current += ch;
			continue;
		}
		if (!inSingle && !inDouble) {
			if ((ch === "&" && command[i + 1] === "&") || (ch === "|" && command[i + 1] === "|")) {
				segments.push(current);
				current = "";
				i++;
				continue;
			}
			if (ch === ";" || ch === "|" || ch === "\n") {
				segments.push(current);
				current = "";
				continue;
			}
		}
		current += ch;
	}
	if (current.length > 0) {
		segments.push(current);
	}
	return segments;
}

// Environment assignments allowed before an uncapped command; others (PATH, GIT_SSH_COMMAND,
// GOFLAGS) can run a different program, so they keep the command capped.
const UNCAPPED_ENV_NAMES = new Set(["GOMAXPROCS", "CGO_ENABLED", "CI"]);

function stripUncappedEnvPrefix(part: string): string {
	let rest = part;
	for (;;) {
		const space = rest.indexOf(" ");
		if (space < 0) return rest;
		const word = rest.slice(0, space);
		const eq = word.indexOf("=");
		if (eq < 0 || !UNCAPPED_ENV_NAMES.has(word.slice(0, eq))) return rest;
		rest = rest.slice(space + 1).trimStart();
	}
}

function shellWords(part: string): string[] {
	const words: string[] = [];
	let current = "";
	let quote = "";
	let escaped = false;
	const flush = () => {
		if (current !== "") {
			words.push(current);
			current = "";
		}
	};
	for (const ch of part) {
		if (escaped) {
			current += ch;
			escaped = false;
			continue;
		}
		if (ch === "\\" && quote !== "'") {
			escaped = true;
			continue;
		}
		if (quote) {
			if (ch === quote) quote = "";
			else current += ch;
			continue;
		}
		if (ch === "'" || ch === '"') {
			quote = ch;
			continue;
		}
		if (/\s/.test(ch)) flush();
		else current += ch;
	}
	if (escaped) current += "\\";
	flush();
	return words;
}

const GIT_VALUE_GLOBAL_OPTIONS = new Set([
	"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--config-env", "--exec-path",
]);
const GIT_BOOLEAN_GLOBAL_OPTIONS = new Set([
	"-p", "--paginate", "-P", "--no-pager", "--no-replace-objects", "--bare",
	"--literal-pathspecs", "--glob-pathspecs", "--noglob-pathspecs", "--icase-pathspecs",
	"--no-optional-locks", "--no-advice",
]);

function isGitBookkeepingCommand(part: string): boolean {
	const words = shellWords(part);
	if (words[0] !== "git") return false;
	for (let i = 1; i < words.length;) {
		const word = words[i];
		if (word === "--") {
			i++;
			if (["add", "commit", "status", "diff"].includes(words[i] ?? "")) return true;
			return false;
		}
		if (GIT_BOOLEAN_GLOBAL_OPTIONS.has(word)) {
			i++;
			continue;
		}
		if (GIT_VALUE_GLOBAL_OPTIONS.has(word)) {
			if (i + 1 >= words.length) return false;
			i += 2;
			continue;
		}
		if ([...GIT_VALUE_GLOBAL_OPTIONS].some((option) => word.startsWith(option + "=") ||
			((option === "-C" || option === "-c") && word.startsWith(option) && word.length > option.length))) {
			i++;
			continue;
		}
		return ["add", "commit", "status", "diff"].includes(word);
	}
	return false;
}

export function isUncappedCommand(command: string, uncappedPrefixes: string[]): boolean {
	const segments = splitShellSegments(command);
	for (const raw of segments) {
		const part = stripUncappedEnvPrefix(raw.trim());
		if (!part || part === "cd" || part.startsWith("cd ")) {
			continue;
		}
		if (isGitBookkeepingCommand(part)) continue;
		const matched = uncappedPrefixes.some((prefix) => part === prefix || part.startsWith(prefix + " "));
		if (!matched) {
			return false;
		}
	}
	return true;
}

export function isScoutSubagentCall(input: Record<string, unknown> | undefined): boolean {
	if (!input || typeof input !== "object") return false;
	if (input.action !== undefined) return false;
	if (input.agent === "scout") return true;
	if (input.workflow === "parallel" && input.args && typeof input.args === "object") {
		const tasks = (input.args as Record<string, unknown>).tasks;
		if (Array.isArray(tasks) && tasks.some((t) => t && typeof t === "object" && (t as Record<string, unknown>).agent === "scout")) {
			return true;
		}
	}
	if (input.workflow === true || (typeof input.workflow === "string" && input.workflow !== "")) {
		return true;
	}
	return false;
}

export function extractContentText(content: unknown): string {
	if (!Array.isArray(content)) return "";
	return content
		.filter((block): block is { type?: string; text?: string } => Boolean(block && typeof block === "object"))
		.map((block) => (typeof block.text === "string" ? block.text : ""))
		.join("\n");
}

export function isScoutFailureOrEmpty(event: { isError?: boolean; content?: unknown; details?: Record<string, unknown> }): boolean {
	if (event.isError) return true;
	if (event.details) {
		if (event.details.timedOut === true) return true;
		const results = event.details.results;
		if (Array.isArray(results) && results.some((result) => {
			if (!result || typeof result !== "object") return false;
			const child = result as Record<string, unknown>;
			return child.timedOut === true || Boolean(child.error) ||
				(typeof child.exitCode === "number" && child.exitCode !== 0);
		})) return true;
	}
	const text = extractContentText(event.content).trim();
	if (!text) return true;
	if (/\btimed?\s*out\b/i.test(text) && /\b(300|scout|subagent)\b/i.test(text)) {
		return true;
	}
	return false;
}

export class DesignGuard {
	readonly limits: ParentToolLimits;
	readonly strippedSet: Set<string>;
	readonly scoutFallbackChainLen: number;
	readonly onUnlock?: () => void;

	readCount = 0;
	shellCount = 0;
	completedScoutBatches = 0;
	scoutFailures = 0;
	unlocked = false;

	constructor(policy: SubagentPolicy, onUnlock?: () => void) {
		if (!policy.parent_limits) {
			throw new Error("DesignGuard requires parent_limits");
		}
		this.limits = policy.parent_limits;
		this.strippedSet = new Set(this.limits.stripped_tools || []);
		this.scoutFallbackChainLen = Array.isArray(policy.agents?.scout?.fallbacks) ? policy.agents!.scout!.fallbacks!.length : 0;
		this.onUnlock = onUnlock;
	}

	currentReadCap(): number {
		return this.limits.read_cap + this.completedScoutBatches * this.limits.read_bonus_per_batch;
	}

	onToolCall(toolName: string, input: Record<string, unknown> | undefined): { block: true; reason: string } | undefined {
		if (this.unlocked) return undefined;
		if (this.strippedSet.has(toolName)) {
			return {
				block: true,
				reason: `Tool "${toolName}" is disabled on design-seat runs. Use parallel Tier-1 scouts instead: ${PARALLEL_SCOUT_SYNTAX}.`,
			};
		}
		if (toolName === "bash") {
			const command = String(input?.command ?? "");
			if (!isUncappedCommand(command, this.limits.uncapped_commands || [])) {
				if (this.shellCount >= this.limits.shell_cap) {
					return {
						block: true,
						reason: `Non-check shell call cap (${this.limits.shell_cap}) reached. Delegate broad searches or test runs to parallel Tier-1 scouts: ${PARALLEL_SCOUT_SYNTAX}.`,
					};
				}
			}
		}
		if (toolName === "read") {
			const cap = this.currentReadCap();
			if (this.readCount >= cap) {
				return {
					block: true,
					reason: `Direct read call cap (${cap}) reached (${this.limits.read_cap} base + ${this.limits.read_bonus_per_batch} per completed scout batch). Delegate broad file surveys to parallel Tier-1 scouts: ${PARALLEL_SCOUT_SYNTAX}.`,
				};
			}
		}
		return undefined;
	}

	onToolResult(event: {
		toolName: string;
		input?: Record<string, unknown>;
		isError?: boolean;
		content?: unknown;
		details?: Record<string, unknown>;
	}): string | undefined {
		if (event.toolName === "bash") {
			const command = String(event.input?.command ?? "");
			if (!isUncappedCommand(command, this.limits.uncapped_commands || [])) {
				this.shellCount++;
				if (!this.unlocked && this.shellCount === this.limits.shell_warn_at) {
					return `[design-guard] Warning: ${this.shellCount}/${this.limits.shell_cap} non-check shell calls used. Delegate broad searches or test runs to parallel Tier-1 scouts: ${PARALLEL_SCOUT_SYNTAX}.`;
				}
			}
			return undefined;
		}
		if (event.toolName === "read") {
			this.readCount++;
			const cap = this.currentReadCap();
			if (!this.unlocked && this.readCount === this.limits.read_warn_at) {
				return `[design-guard] Warning: ${this.readCount}/${cap} direct read calls used. Delegate broad file surveys to parallel Tier-1 scouts: ${PARALLEL_SCOUT_SYNTAX}.`;
			}
			return undefined;
		}
		if (event.toolName === "subagent" && isScoutSubagentCall(event.input)) {
			if (isScoutFailureOrEmpty(event)) {
				this.scoutFailures++;
				const neededFailures = this.scoutFallbackChainLen > 0 ? 2 : 1;
				if (this.limits.scout_unlock_on_fail && !this.unlocked && this.scoutFailures >= neededFailures) {
					this.unlocked = true;
					this.onUnlock?.();
					return "[design-guard] Scout failed or timed out after fallback retry; parent read and bash limits are now unlocked for the remainder of this run (scout_fallback: true).";
				}
				if (this.limits.scout_unlock_on_fail && !this.unlocked) {
					return "[design-guard] Scout call failed. Retry once on the scout seat's fallback chain; if the retry also fails, parent read and bash limits will unlock automatically.";
				}
				return undefined;
			}
			this.scoutFailures = 0;
			this.completedScoutBatches++;
		}
		return undefined;
	}
}

function resolvePolicyPath(): string | undefined {
	if (process.env.TILLR_SUBAGENT_POLICY_FILE) {
		return process.env.TILLR_SUBAGENT_POLICY_FILE;
	}
	if (process.env.BOARD_DRAIN_BRIEF) {
		return join(dirname(process.env.BOARD_DRAIN_BRIEF), "subagent-policy.json");
	}
	return undefined;
}

export default function designGuardExtension(pi: any): void {
	const policyPath = resolvePolicyPath();
	if (!policyPath || !existsSync(policyPath)) return;
	let policy: SubagentPolicy;
	try {
		policy = JSON.parse(readFileSync(policyPath, "utf8")) as SubagentPolicy;
	} catch {
		return;
	}
	if (!policy?.parent_limits) return;

	const markerPaths = new Set<string>();
	if (process.env.TILLR_SCOUT_FALLBACK_FILE) {
		markerPaths.add(process.env.TILLR_SCOUT_FALLBACK_FILE);
	} else {
		markerPaths.add(join(dirname(policyPath), "scout-fallback"));
	}
	if (process.env.YOLO_DURABLE_DIR) {
		markerPaths.add(join(process.env.YOLO_DURABLE_DIR, "scout-fallback"));
	}

	const guard = new DesignGuard(policy, () => {
		for (const p of markerPaths) {
			try {
				writeFileSync(p, "1\n", "utf8");
			} catch {
				// fail-open
			}
		}
	});

	pi.on("tool_call", async (event: { toolName: string; input?: Record<string, unknown> }) => {
		return guard.onToolCall(event.toolName, event.input);
	});

	pi.on("tool_result", async (event: {
		toolName: string;
		input?: Record<string, unknown>;
		isError?: boolean;
		content?: unknown[];
		details?: Record<string, unknown>;
	}) => {
		const note = guard.onToolResult(event);
		if (!note) return undefined;
		const existing = Array.isArray(event.content) ? event.content : [];
		return {
			content: [...existing, { type: "text", text: note }],
		};
	});
}
