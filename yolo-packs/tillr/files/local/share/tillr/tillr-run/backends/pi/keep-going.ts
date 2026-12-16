// keep-going: the in-run half of "a run has a goal". run-pi loads this extension into a
// worker whose goal is a commit (a lane worktree run that is not a read-only node) and
// exports the lane's base sha as TILLR_GOAL_BASE. When the session is about to settle, it
// checks the goal against the worktree; if the goal is unmet and the worker named no
// blocker, it answers in the SAME session with what is missing and the run continues.
// Nothing is counted, no new run is started, and nothing is reported as ended.
//
// The only endings it lets settle:
//   - the goal is met: HEAD moved off the base, the worktree is clean, and the last
//     message carries a RESULT footer;
//   - a planned piece needs no change: HEAD is still its staged base, the worktree
//     is clean, and the worker ends with `RESULT: done`;
//   - the worker named a complete obstacle: `RESULT: blocked` (or the legacy
//     `RESULT: trunk-broken`) with an `OBSTACLE: <kind>` line and every field that kind
//     requires (the drain's obstacle.go holds the same rule; testdata/obstacle-cases.json
//     is the one set of cases both are tested against). A blocked report without one is
//     a missing output and is answered like any other unmet goal;
//   - an identical repeat: the session ends again with the same tree and the same report
//     (whitespace aside) as when it was last told to keep going, so the nudge changed
//     nothing. A different report on an unchanged tree is not a repeat: a worker that only
//     read files and then quit again is told again;
//   - an ending that is not the model's: an error, an abort, a length stop, or a pause the
//     runner requested (TILLR_PAUSE_REQUEST exists). Those have their own routes.
//
// Why (measured 2026-11-18): Sol 6.2 at medium ended 19 of 61 drain runs with
// "RESULT: failed" and "no blocker established" after one to five read-only commands. In
// an interactive session a human says "continue"; an unattended run had nobody to say it.

import { spawn, spawnSync } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, renameSync, rmSync, unlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";

export function resolveEffectiveBase(durable: string | undefined, fallbackBase: string): string {
	if (durable) {
		try {
			const raw = JSON.parse(readFileSync(join(durable, "rebased-base.json"), "utf8"));
			const nodeSha = typeof raw?.effective_node_base_sha === "string" ? raw.effective_node_base_sha.trim() : "";
			if (nodeSha) return nodeSha;
			const sha = typeof raw?.effective_base_sha === "string" ? raw.effective_base_sha.trim() : "";
			if (sha) return sha;
		} catch {
			// Absent or unreadable rebased-base.json falls back to staged base.
		}
	}
	return fallbackBase.trim();
}

function owedWakesArgs(since: number, sessionId: string): string[] {
	const args = ["pi-stop-at-gap", "--owed-wakes"];
	if (sessionId) args.push("--session", sessionId);
	args.push(String(process.pid), String(since));
	return args;
}

function parseOwedWakesOutput(
	status: number | null,
	stdout: string,
	stderrText: string,
	error: Error | undefined,
	verb: string,
): string[] {
	if (error) {
		throw new Error(`Cannot determine whether this Pi session owes a background task wake: ${error.message}`);
	}
	const stderr = stderrText.trim();
	if (status !== 0) {
		const detail = stderr || stdout.trim() || `exit ${status}`;
		throw new Error(`Cannot determine whether this Pi session owes a background task wake: ${detail}`);
	}
	let wakes: unknown;
	try {
		wakes = JSON.parse(stdout);
	} catch (parseErr: any) {
		const detail = stderr || parseErr?.message || "invalid JSON";
		throw new Error(`Cannot determine whether this Pi session owes a background task wake: ${detail}`);
	}
	if (!Array.isArray(wakes)) {
		throw new Error(
			stderr
				? `Cannot determine whether this Pi session owes a background task wake: ${stderr}`
				: `Cannot determine whether this Pi session owes a background task wake; check its journal before ${verb}.`,
		);
	}
	return wakes;
}

function spawnOwedWakes(
	bin: string,
	args: string[],
): Promise<{ status: number | null; stdout: string; stderr: string; error?: Error }> {
	return new Promise((resolve) => {
		const child = spawn(bin, args, { stdio: ["ignore", "pipe", "pipe"] });
		let stdout = "";
		let stderr = "";
		let settled = false;
		child.stdout?.setEncoding("utf8");
		child.stderr?.setEncoding("utf8");
		child.stdout?.on("data", (chunk: string) => { stdout += chunk; });
		child.stderr?.on("data", (chunk: string) => { stderr += chunk; });
		child.on("error", (error: Error) => {
			if (settled) return;
			settled = true;
			resolve({ status: null, stdout, stderr, error });
		});
		child.on("close", (status: number | null) => {
			if (settled) return;
			settled = true;
			resolve({ status, stdout, stderr });
		});
	});
}

function owedWakesWaitMs(): number {
	const raw = process.env.TILLR_OWED_WAKES_WAIT_MS;
	if (raw === undefined || raw.trim() === "") return 5000;
	const parsed = Number(raw);
	if (!Number.isFinite(parsed) || parsed < 0) return 5000;
	return parsed;
}

export function queryOwedWakes(since: number, verb = "offering", sessionId = ""): string[] {
	const args = owedWakesArgs(since, sessionId);
	const result = spawnSync(
		process.env.TILLR_RUN_BIN || "tillr-run",
		args,
		{ encoding: "utf8" },
	);
	return parseOwedWakesOutput(
		result.status,
		String(result.stdout ?? ""),
		String(result.stderr ?? ""),
		result.error,
		verb,
	);
}

// Async variant that yields to the Node.js event loop when the journal has not yet
// recorded an instance row for this session (pi-background-tasks opens the journal with
// deferConnect: true and retries SQLITE_BUSY on a timer in this same process).
export async function queryOwedWakesAsync(since: number, verb = "offering", sessionId = ""): Promise<string[]> {
	const bin = process.env.TILLR_RUN_BIN || "tillr-run";
	const args = owedWakesArgs(since, sessionId);
	const deadline = Date.now() + owedWakesWaitMs();
	let delayMs = 50;
	for (;;) {
		const res = await spawnOwedWakes(bin, args);
		try {
			return parseOwedWakesOutput(res.status, res.stdout, res.stderr, res.error, verb);
		} catch (error) {
			if (!res.stderr.trim().startsWith("no instance row for ") || Date.now() >= deadline) {
				throw error;
			}
		}
		const sleepMs = Math.min(delayMs, Math.max(0, deadline - Date.now()));
		await new Promise((resolve) => setTimeout(resolve, sleepMs));
		delayMs = Math.min(delayMs * 2, 500);
	}
}

export function writeAdapterFault(durable: string, callId: string, kind: string, detail: string, transcript = ""): void {
	if (!durable) return;
	const path = join(durable, "adapter-fault.json");
	if (existsSync(path)) return;
	const runId = process.env.BOARD_DRAIN_RUN || process.env.TILLR_RUN_ID || "";
	const sessionId = process.env.BOARD_DRAIN_SESSION || "";
	const record: Record<string, string> = {
		kind,
		call_id: callId,
		detail,
		at: new Date().toISOString(),
	};
	if (runId) record.run_id = runId;
	if (sessionId) record.session_id = sessionId;
	if (transcript) record.transcript = transcript;
	const temp = `${path}.${randomUUID()}`;
	try {
		writeFileSync(temp, JSON.stringify(record) + "\n", { mode: 0o600, flag: "wx" });
		renameSync(temp, path);
	} finally {
		try { unlinkSync(temp); } catch (error: any) { if (error.code !== "ENOENT") throw error; }
	}
}

export type Footer = "done" | "blocked" | "failed" | "trunk-broken" | "no_change";

export interface Tree {
	head: string;
	status: string;
	content: string;
	offerCheckFailure?: string;
	gitError?: string;
}

export interface GoalInput {
	base: string;
	outcome: string | undefined;
	stopReason: string | undefined;
	text: string;
	tree: Tree;
	previous: string | undefined;
	paused: boolean;
	readOnly?: boolean;
	allowUnchangedPiece?: boolean;
	allowNoChange?: boolean;
	artifactsDir?: string;
}

export type GoalDecision =
	| { action: "settle"; reason: string }
	| { action: "continue"; fingerprint: string; message: string };

export function footerOf(text: string): Footer | undefined {
	const lines = text.trim().split("\n");
	const match = /^RESULT: (done|blocked|failed|trunk-broken|no_change)$/.exec((lines[lines.length - 1] ?? "").trim());
	return match ? (match[1] as Footer) : undefined;
}

// The closed set of obstacle kinds and each kind's required fields, as obstacle.go has them.
export const OBSTACLE_REQUIRED: Record<string, string[]> = {
	access: ["MISSING", "EVIDENCE"],
	definition: ["CRITERIA", "EVIDENCE"],
	trunk: ["CHECKS", "BASE"],
	tooling: ["COMMAND", "EVIDENCE", "PATHS"],
	seat: ["TRIED", "MISSING"],
	owner: ["QUESTION"],
	delivery: ["FORK"],
};

// Optional fields: a report may carry them, and omitting one never makes it incomplete.
export const OBSTACLE_OPTIONAL: Record<string, string[]> = {
	definition: ["DECISIONS"],
};

const FIELDS = new Set(["OBSTACLE", ...Object.values(OBSTACLE_REQUIRED).flat(), ...Object.values(OBSTACLE_OPTIONAL).flat()]);
export const NO_CHANGE_REQUIRED = ["CAUSE", "EVIDENCE", "WHY_NO_CHANGE"] as const;
const NO_CHANGE_FIELDS = new Set<string>(NO_CHANGE_REQUIRED);

function fieldLine(line: string, allowed: Set<string> = FIELDS): [string, string] | undefined {
	const at = line.indexOf(":");
	if (at < 0) return undefined;
	const label = line.slice(0, at).trim();
	const name = label.replace(/^[\s*`-]+|[\s*`-]+$/g, "").toUpperCase();
	if (!allowed.has(name)) return undefined;
	let value = line.slice(at + 1);
	if (name === "PATHS") {
		// Close **PATHS:** markup without stripping punctuation from an entry.
		const bare = label.replace(/^[-*] /, "").trim();
		const mark = ["**", "*", "`"].find((candidate) => bare.startsWith(candidate));
		if (mark && !bare.endsWith(mark) && value.startsWith(mark)) value = value.slice(mark.length);
		return [name, value.trim()];
	}
	return [name, value.trim().replace(/^[*`]+|[*`]+$/g, "").trim()];
}

// noChangeProblem answers what makes a no_change report incomplete, or "" when complete.
// A field's value runs from its line to the next field or the footer.
export function noChangeProblem(text: string): string {
	const fields: Record<string, string> = {};
	let current = "";
	let value: string[] = [];
	const flush = () => {
		if (current) fields[current] = value.join("\n").trim();
		current = "";
		value = [];
	};
	for (const line of text.split("\n")) {
		if (line.trim().startsWith("RESULT:")) {
			flush();
			continue;
		}
		const field = fieldLine(line, NO_CHANGE_FIELDS);
		if (field) {
			flush();
			[current, value] = [field[0], [field[1]]];
			continue;
		}
		if (current) value.push(line);
	}
	flush();
	const missing = NO_CHANGE_REQUIRED.filter((name) => !(fields[name] ?? "").trim()).map((name) => `\`${name}:\``);
	if (missing.length) return `the no_change finding is missing ${missing.join(", ")}`;
	return "";
}



// obstacleProblem answers what makes a blocked report's obstacle incomplete, or "" when it
// is complete. A field's value runs from its line to the next field or the footer.
export function obstacleProblem(text: string): string {
	let kind = "";
	const fields: Record<string, string> = {};
	let current = "";
	let value: string[] = [];
	const flush = () => {
		if (current) fields[current] = value.join("\n").trim();
		current = "";
		value = [];
	};
	for (const line of text.split("\n")) {
		if (line.trim().startsWith("RESULT:")) {
			flush();
			continue;
		}
		const field = fieldLine(line);
		if (field) {
			flush();
			if (field[0] === "OBSTACLE") kind = field[1].toLowerCase();
			else [current, value] = [field[0], [field[1]]];
			continue;
		}
		if (current) value.push(line);
	}
	flush();
	const kinds = Object.keys(OBSTACLE_REQUIRED).sort().join(", ");
	if (!kind) return `the report names no obstacle: a \`OBSTACLE: <kind>\` line is missing, where the kind is one of ${kinds}`;
	const required = OBSTACLE_REQUIRED[kind];
	if (!required) return `\`OBSTACLE: ${kind}\` is not an obstacle kind; the kinds are ${kinds}`;
	const missing = required.filter((name) => !(fields[name] ?? "").trim()).map((name) => `\`${name}:\``);
	if (missing.length) return `the ${kind} obstacle is missing ${missing.join(", ")}`;
	if (kind === "tooling") {
		for (const path of fields.PATHS.split(/[\s,]+/).map((p) => p.replace(/^[`*-]+|[`*-]+$/g, "")).filter(Boolean)) {
			if (path.startsWith("/") || path === ".." || path.startsWith("../")) return `the ${kind} obstacle's \`PATHS:\` must be repository-relative, and ${path} is not`;
		}
	}
	if (kind === "delivery") {
		const problem = forkProblem(fields.FORK);
		if (problem) return `the ${kind} obstacle's \`FORK:\` ${problem}`;
	}
	return "";
}

// forkProblem answers what makes a delivery obstacle's FORK value invalid, or "" when it is one fork name.
export function forkProblem(fork: string): string {
	const value = fork.trim();
	if (value.split(/\s+/).length !== 1 || /[,/]/.test(value)) return `must be one fork name with no comma or slash, and ${JSON.stringify(value)} is not`;
	return "";
}

// obstacleKind answers the kind a report's last OBSTACLE line names, lowercased, or "".
export function obstacleKind(text: string): string {
	let kind = "";
	for (const line of text.split("\n")) {
		const field = fieldLine(line);
		if (field && field[0] === "OBSTACLE") kind = field[1].toLowerCase();
	}
	return kind;
}

// What a seat obstacle from a run that changed nothing is missing (obstacle.go).
export const SEAT_NEEDS_ATTEMPT =
	"the seat obstacle names no attempt: the worktree is unchanged from the base, so there is nothing tried for another model to start from. Make the change you can, run its tests, and name a seat obstacle only when that attempt shows what this model cannot do";

// The worker's two endings, in the words every return to a worker carries (obstacle.go's
// ObstacleContract).
export const OBSTACLE_CONTRACT =
	"A worker run has two endings. The goal is the commit, ending `RESULT: done`. The only other ending is `RESULT: blocked` with a line `OBSTACLE: <kind>` and that kind's fields: `definition` (CRITERIA, EVIDENCE, and optional DECISIONS: the IDs of the settled decisions it breaks, as `<id>, ...` or `<path>#<id>`) when the item's words are wrong or contradict the tree; `trunk` (CHECKS, BASE) when the base is red and this change did not cause it; `tooling` (COMMAND, EVIDENCE, PATHS) when a tool or the harness is defective; `seat` (TRIED, MISSING) when an attempt you made and tested shows the task exceeds this model; `owner` (QUESTION) when only the owner can decide; `access` (MISSING, EVIDENCE) when credentials, a subscription, a spending limit, or a host setting outside the repository is missing; `delivery` (FORK, one fork name from bin/pi-forks.list, no comma or slash) when the change belongs in a fork checkout this run was not staged for. A merge conflict, a patch to reconcile, a failing test, a long suite and unfinished work are work to continue, not obstacles.";

function goalObstacleProblem(text: string, footer: Footer | undefined, committed: boolean, clean: boolean): string | undefined {
	if (footer !== "blocked" && footer !== "trunk-broken") return undefined;
	const problem = obstacleProblem(text);
	// A seat obstacle's evidence is the attempt itself (obstacle.go's SeatNeedsAttempt).
	return problem === "" && obstacleKind(text) === "seat" && !committed && clean ? SEAT_NEEDS_ATTEMPT : problem;
}

function unchangedPieceDone(allowed: boolean | undefined, footer: Footer | undefined, tree: Tree, base: string): boolean {
	return !!allowed && !tree.gitError && footer === "done" && tree.head === base && tree.status.trim() === "";
}

export function decide(input: GoalInput): GoalDecision {
	if (input.paused) return { action: "settle", reason: "a pause was requested" };
	if (input.outcome !== undefined && input.outcome !== "completed") return { action: "settle", reason: `the run's outcome is ${input.outcome}` };
	if (input.stopReason !== "stop") return { action: "settle", reason: `the turn ended by ${input.stopReason ?? "no stop reason"}, not by the model` };
	const footer = footerOf(input.text);
	const committed = input.tree.head !== "" && input.tree.head !== input.base;
	const clean = input.tree.status.trim() === "";
	const obstacle = goalObstacleProblem(input.text, footer, committed, clean);
	if (obstacle === "") return { action: "settle", reason: `the worker named a complete obstacle (RESULT: ${footer})` };
	if (input.tree.gitError) {
		const fingerprint = createHash("sha256")
			.update(["git-error", input.tree.gitError, input.text.trim().replace(/\s+/g, " ")].join("\0"))
			.digest("hex");
		if (fingerprint === input.previous) {
			return { action: "settle", reason: "identical repeat: the git error and the report are unchanged since the last nudge" };
		}
		return {
			action: "continue",
			fingerprint,
			message: `The goal check could not inspect git (${input.tree.gitError}); fix the git error before ending.`,
		};
	}
	const offerCheckFailure = input.tree.offerCheckFailure ?? "";
	if (committed && clean && !offerCheckFailure && footer && footer !== "no_change") return { action: "settle", reason: "the goal is met: a commit, a clean worktree and a report" };
	if (input.readOnly && clean && footer === "done") return { action: "settle", reason: "the goal is met: a read-only step with a clean worktree and a report" };
	if (unchangedPieceDone(input.allowUnchangedPiece, footer, input.tree, input.base)) {
		return { action: "settle", reason: "the goal is met: an unchanged piece with a clean worktree and a report" };
	}
	const noChangeIssue = footer === "no_change" && input.allowNoChange ? noChangeProblem(input.text) : undefined;
	const noChangeConflictingArtifacts = footer === "no_change" && input.allowNoChange && input.readOnly && input.artifactsDir
		? ["proposal"].filter((name) => existsSync(join(input.artifactsDir!, name)))
		: [];
	if (input.allowNoChange && footer === "no_change" && input.tree.head === input.base && clean && noChangeIssue === "" && noChangeConflictingArtifacts.length === 0) {
		return { action: "settle", reason: "the goal is met: a no_change finding with a clean worktree and required fields" };
	}
	const fingerprint = createHash("sha256")
		.update([input.tree.head, input.tree.status, input.tree.content, offerCheckFailure, input.text.trim().replace(/\s+/g, " ")].join("\0"))
		.digest("hex");
	if (fingerprint === input.previous) {
		return { action: "settle", reason: "identical repeat: the tree and the report are unchanged since the last nudge" };
	}
	if (committed && clean && footer === "done" && offerCheckFailure) {
		return { action: "continue", fingerprint, message: offerCheckFailure };
	}
	const missing: string[] = [];
	const needsCommit = !input.readOnly && !input.allowUnchangedPiece && !(input.allowNoChange && footer === "no_change");
	if (!committed && needsCommit) missing.push(`there is no commit: HEAD is still the base ${input.base.slice(0, 12)}`);
	if (!clean) {
		const paths = input.tree.status.trim().split("\n");
		const shown = paths.slice(0, 20).join("\n");
		missing.push(`these paths are uncommitted:\n${shown}${paths.length > 20 ? `\n(and ${paths.length - 20} more)` : ""}`);
	}
	if (!footer) missing.push("your last message has no RESULT footer");
	else if (footer === "done" && !committed && needsCommit) missing.push("it says RESULT: done, but nothing is committed");
	else if (footer === "done" && input.allowUnchangedPiece && !input.tree.head) missing.push("HEAD could not be verified");
	else if (footer === "failed") missing.push("RESULT: failed is not an ending");
	else if (footer === "no_change") {
		if (!input.allowNoChange) {
			missing.push("RESULT: no_change is not allowed on this stage");
		} else {
			if (committed) missing.push("a commit exists at HEAD: end with RESULT: done to deliver the commit, not RESULT: no_change");
			else if (!input.tree.head) missing.push("HEAD could not be verified");
			if (noChangeIssue) missing.push(noChangeIssue);
			if (noChangeConflictingArtifacts.length > 0) {
				missing.push(`RESULT: no_change cannot be used alongside ${noChangeConflictingArtifacts.map((name) => `\`${name}\``).join(" or ")} in the artifacts directory`);
			}
		}
	}
	if (obstacle) missing.push(`it says RESULT: blocked, but ${obstacle}`);
	const message = input.readOnly ? [
		`The run is not finished: ${missing.join("; ")}.`,
		"",
		"Do not write another report: a report that says the work is unfinished is answered with this message again. Finish the read-only task and end with RESULT: done, or name a complete obstacle.",
		"",
		OBSTACLE_CONTRACT,
	].join("\n") : input.allowUnchangedPiece ? [
		`The run is not finished: ${missing.join("; ")}.`,
		"Commit and verify any needed change, or verify that the piece already holds at its unchanged, clean base. Report the verification and end with RESULT: done, or name a complete obstacle.",
	].join("\n") : [
		`The run is not finished: ${missing.join("; ")}.`,
		"",
		// Measured 2026-11-18 at two post-nudge quit points of one Sol 6.2 run: an earlier
		// "keep going" wording continued 1 of 16 replays, this one 16 of 16. The model read a
		// softer nudge as a request for one more step and another report.
		"Do not write another report: nobody reads one until the commit exists, and a report that says the work is unfinished is answered with this message again. Your next message must be a tool call that moves the work forward. Decide the change, edit the files, run the tests, and commit.",
		"",
		`End your turn only when that commit exists and its verification has run, or when an obstacle holds and you name it completely. ${OBSTACLE_CONTRACT}`,
	].join("\n");
	return { action: "continue", fingerprint, message };
}

function workflowNodeSection(briefPath: string | undefined): string {
	if (!briefPath) return "";
	let text = readFileSync(briefPath, "utf8");
	const saved = text.search(/(?:^|\n)## Saved (?:idea|request) words \(verbatim; \d+ bytes\)\n/);
	if (saved >= 0) text = text.slice(0, saved);
	return /(?:^|\n)## Workflow node\n([\s\S]*?)(?=\n## |$)/.exec(text)?.[1] ?? "";
}

export function isReadOnlyBrief(briefPath: string | undefined): boolean {
	return /^Run only node .+ on the .+ seat; access: read_only\.$/m.test(workflowNodeSection(briefPath));
}

function allowsUnchangedPiece(briefPath: string | undefined): boolean {
	// The staged node header supplies this line before any piece prompt.
	return /^\nRun only node .+ on the .+ seat; access: write\.\nAn unchanged piece may finish without a commit\.$/m.test(workflowNodeSection(briefPath));
}

export function allowsNoChange(briefPath: string | undefined): boolean {
	if (!briefPath) return false;
	let text = "";
	try {
		text = readFileSync(briefPath, "utf8");
	} catch {
		return false;
	}
	const saved = text.search(/(?:^|\n)## Saved (?:idea|request) words \(verbatim; \d+ bytes\)\n/);
	if (saved >= 0) text = text.slice(0, saved);
	const node = /(?:^|\n)## Workflow node\n([\s\S]*?)(?=\n## |$)/.exec(text)?.[1] ?? "";
	if (/^\nRun only node .+ on the .+ seat; access: (?:read_only|write)\.\nA reproduced no-change finding may finish with no_change\.$/m.test(node)) {
		return true;
	}
	const ending = /(?:^|\n)## (?:Finishing|No-change ending)\n([\s\S]*?)(?=\n## |$)/.exec(text)?.[1] ?? "";
	return /^A reproduced no-change finding may finish with no_change\.$/m.test(ending);
}

function isReadOnlyStep(): boolean {
	return Boolean(process.env.TILLR_READ_ONLY_GROUP) || process.env.TILLR_ACCESS === "read_only" || isReadOnlyBrief(process.env.BOARD_DRAIN_BRIEF);
}

function textOf(message: any): string {
	const content = message?.content;
	if (!Array.isArray(content)) return typeof content === "string" ? content : "";
	return content.filter((c: any) => c?.type === "text").map((c: any) => c.text ?? "").join("");
}

async function runFooterOfferChecks(pi: any, cwd: string, durable: string | undefined, base: string, head: string): Promise<string | undefined> {
	let scratch = durable;
	let tempScratch: string | undefined;
	if (!scratch) {
		tempScratch = mkdtempSync(join(tmpdir(), "tillr-offer-"));
		scratch = tempScratch;
	}
	try {
		const bin = process.env.TILLR_RUN_BIN || "tillr-run";
		const r = await pi.exec(bin, ["offer-check", "--cwd", cwd, "--durable", scratch, "--base", base, "--head", head]);
		if (r?.code === 0) return undefined;
		return String(r?.stdout ?? "").trim() || String(r?.stderr ?? "").trim() || `tillr-run offer-check exited ${r?.code ?? "non-zero"}`;
	} finally {
		if (tempScratch) rmSync(tempScratch, { recursive: true, force: true });
	}
}

async function readTree(pi: any, base?: string, durable?: string, footer?: Footer): Promise<Tree> {
	const runGit = async (cmd: string, script: string): Promise<{ ok: boolean; stdout: string; err: string }> => {
		const r = await pi.exec("sh", ["-c", script]);
		if (r.code === 0) return { ok: true, stdout: String(r.stdout ?? ""), err: "" };
		const detail = String(r.stderr ?? "").trim() || String(r.stdout ?? "").trim() || `exit ${r.code ?? "non-zero"}`;
		return { ok: false, stdout: "", err: `${cmd} failed: ${detail}` };
	};
	const headRes = await runGit("git rev-parse HEAD", "git rev-parse HEAD");
	if (!headRes.ok) return { head: "", status: "", content: "", gitError: headRes.err };
	const statusRes = await runGit("git status", "git status --porcelain=v1 --untracked-files=all");
	if (!statusRes.ok) return { head: headRes.stdout.trim(), status: "", content: "", gitError: statusRes.err };
	const diffRes = await runGit("git diff HEAD", "git diff HEAD --binary");
	if (!diffRes.ok) return { head: headRes.stdout.trim(), status: statusRes.stdout, content: "", gitError: diffRes.err };
	const contentRes = await runGit("git hash-object", "{ git diff HEAD --binary; git ls-files -o --exclude-standard -z | xargs -0 -r git hash-object --; } | git hash-object --stdin");
	if (!contentRes.ok) return { head: headRes.stdout.trim(), status: statusRes.stdout, content: "", gitError: contentRes.err };
	const head = headRes.stdout.trim();
	const status = statusRes.stdout;
	let offerCheckFailure: string | undefined;
	if (base && head !== "" && head !== base && status.trim() === "" && footer === "done") {
		offerCheckFailure = await runFooterOfferChecks(pi, process.cwd(), durable, base, head);
	}
	return { head, status, content: contentRes.stdout.trim(), offerCheckFailure };
}

export default function keepGoing(pi: any) {
	const base = process.env.TILLR_GOAL_BASE;
	if (!base) return;
	const briefPath = process.env.BOARD_DRAIN_BRIEF;
	const allowUnchangedPiece = allowsUnchangedPiece(briefPath);
	const allowNoChange = allowsNoChange(briefPath);
	const artifactsDir = briefPath ? join(dirname(briefPath), "artifacts") : undefined;
	const since = Math.floor(Date.now() - process.uptime() * 1000) - 1000;
	let last: any;
	let previous: string | undefined;
	let entriesAtStart = 0;
	pi.on("session_start", (_event: any, ctx: any) => {
		const entries = ctx?.sessionManager?.getEntries?.();
		entriesAtStart = Array.isArray(entries) ? entries.length : 0;
	});
	pi.on("agent_end", (event: any) => {
		for (const message of event?.messages ?? []) if (message?.role === "assistant") last = message;
	});
	pi.on("agent_before_settle", async (event: any, ctx: any) => {
		const durable = process.env.YOLO_DURABLE_DIR;
		if (durable && existsSync(join(durable, "adapter-fault.json"))) return;
		if (process.env.TILLR_ENDING_CAPABILITY === "call-blocks" && durable && existsSync(join(durable, "landing-settled.json"))) {
			return { entries: [...(event?.entries ?? []), { type: "custom", customType: "tillr-goal", data: { action: "settle", reason: "the landing call settled" } }] };
		}
		const effectiveBase = resolveEffectiveBase(durable, base);
		const sessionEntries = ctx?.sessionManager?.getEntries?.();
		if (Array.isArray(sessionEntries)) {
			for (let i = entriesAtStart; i < sessionEntries.length; i++) {
				const entry = sessionEntries[i];
				if (entry?.type === "custom" && entry?.customType === "loop_detected" && entry?.data?.action === "ended") {
					return;
				}
			}
		}
		const pause = process.env.TILLR_PAUSE_REQUEST;
		if (process.env.TILLR_CALL_SUSPENDS === "1" || process.env.TILLR_ENDING_CAPABILITY === "call-blocks") {
			if ((pause && existsSync(pause)) || last?.stopReason !== "stop" ||
				(event?.outcome !== undefined && event.outcome !== "completed")) return;
			const text = textOf(last);
			const footer = footerOf(text);
			const gitErrorNudge = (gitError: string) => {
				const fingerprint = createHash("sha256")
					.update(["git-error", gitError, text.trim().replace(/\s+/g, " ")].join("\0"))
					.digest("hex");
				if (fingerprint === previous) return undefined;
				previous = fingerprint;
				return { continue: true, entries: [...(event?.entries ?? []), {
					type: "custom_message", customType: "tillr-goal",
					content: `The goal check could not inspect git (${gitError}); fix the git error before ending.`,
					display: true,
				}] };
			};
			if (allowUnchangedPiece && footer === "done") {
				const tree = await readTree(pi, effectiveBase);
				if (tree.gitError) return gitErrorNudge(tree.gitError);
				if (unchangedPieceDone(true, footer, tree, effectiveBase)) return;
			}
			let obstacle: string | undefined;
			if (footer === "blocked" || footer === "trunk-broken") {
				if (obstacleKind(text) !== "seat" && obstacleProblem(text) === "") return;
				const tree = await readTree(pi, effectiveBase);
				if (tree.gitError) return gitErrorNudge(tree.gitError);
				obstacle = goalObstacleProblem(text, footer, tree.head !== "" && tree.head !== effectiveBase, tree.status.trim() === "");
				if (obstacle === "") return;
			}

			let wakes: string[] = [];
			if (!obstacle) {
				const sessionId = typeof ctx?.sessionManager?.getSessionId === "function" ? ctx.sessionManager.getSessionId() : "";
				try {
					wakes = await queryOwedWakesAsync(since, "ending", sessionId);
				} catch {
					wakes = [];
				}
			}

			// Pi skips this hook for a parked call. Only a plain ending needs a nudge.
			return { continue: true, entries: [...(event?.entries ?? []), {
				type: "custom_message", customType: "tillr-goal",
				content: obstacle ? `Your obstacle is incomplete: ${obstacle}. ${OBSTACLE_CONTRACT}` :
					wakes.length > 0
						? `Wait for these running background tasks to finish before committing or calling \`land\`: ${wakes.join(", ")}. Use \`bg_wait\` if you need their result before continuing.`
						: allowNoChange
						? "You ended without calling `land`, `obstacle`, or `no_change`. Call `land` when your commit is ready, call `no_change` when reproductions show nothing in the repository needs changing, or call `obstacle` when an obstacle holds." +
						  (allowUnchangedPiece ? " If the piece already holds at its unchanged, clean base, end with RESULT: done instead." : "")
						: "You ended without calling `land` or `obstacle`. Call `land` when your commit is ready, or call `obstacle` when an obstacle holds." +
						  (allowUnchangedPiece ? " If the piece already holds at its unchanged, clean base, end with RESULT: done instead." : ""),
				display: true,
			}] };
		}
		const lastText = textOf(last);
		const decision = decide({
			base: effectiveBase,
			outcome: event?.outcome,
			stopReason: last?.stopReason,
			text: lastText,
			tree: await readTree(pi, effectiveBase, durable, footerOf(lastText)),
			previous,
			paused: !!pause && existsSync(pause),
			readOnly: isReadOnlyStep(),
			allowUnchangedPiece,
			allowNoChange,
			artifactsDir,
		});
		const entries = [...(event?.entries ?? [])];
		if (decision.action === "settle") {
			entries.push({ type: "custom", customType: "tillr-goal", data: { action: "settle", reason: decision.reason } });
			return { entries };
		}
		previous = decision.fingerprint;
		entries.push({ type: "custom_message", customType: "tillr-goal", content: decision.message, display: true });
		return { entries, continue: true };
	});
}
