import assert from "node:assert/strict";
import { mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import endingGuard from "../ending-guard.ts";

function fakePi() {
	const handlers = {};
	const tools = {};
	return {
		handlers,
		tools,
		on(name, fn) {
			handlers[name] = fn;
		},
		registerTool(tool) {
			tools[tool.name] = tool;
		},
	};
}

async function withContract(contract, fn) {
	const saved = { ...process.env };
	const dir = mkdtempSync(join(tmpdir(), "ending-guard-"));
	process.env.TILLR_NODE_ENDING_CONTRACT = JSON.stringify(contract);
	process.env.YOLO_DURABLE_DIR = join(dir, "durable");
	mkdirSync(process.env.YOLO_DURABLE_DIR);
	const cwd = process.cwd();
	process.chdir(dir);
	try {
		return await fn(dir);
	} finally {
		process.chdir(cwd);
		for (const key of Object.keys(process.env)) if (!(key in saved)) delete process.env[key];
		Object.assign(process.env, saved);
		rmSync(dir, { recursive: true, force: true });
	}
}

const verdictContract = { kind: "verdict", required_tools: ["verdict", "obstacle"], max_nudges: 2 };
const finishContract = { kind: "report", required_tools: ["finish_node", "obstacle"], max_nudges: 2 };

async function callTool(pi, name, args) {
	return pi.tools[name].execute("call-1", args, undefined, undefined, { cwd: process.cwd(), sessionManager: {} });
}

test("verdict tool registers and accepts done, failed, and blocked", () =>
	withContract(verdictContract, async (dir) => {
		const pi = fakePi();
		endingGuard(pi);
		assert.ok(pi.tools.verdict, "verdict tool must register for verdict nodes");
		assert.equal(pi.tools.finish_node, undefined);
		for (const result of ["done", "failed", "blocked"]) {
			const out = await callTool(pi, "verdict", { result, summary: `judged ${result}` });
			assert.match(out.content[0].text, new RegExp(`^RESULT: ${result}\\n`));
		}
		const record = JSON.parse(readFileSync(join(process.env.YOLO_DURABLE_DIR, "ending.json"), "utf8"));
		assert.equal(record.result, "blocked");
		assert.equal(record.kind, "verdict");
	}));

test("verdict refuses done when blockers are listed", () =>
	withContract(verdictContract, async () => {
		const pi = fakePi();
		endingGuard(pi);
		await assert.rejects(
			callTool(pi, "verdict", { result: "done", summary: "x", blockers: ["criterion 2 unmet"] }),
			/done.*blockers/,
		);
		const out = await callTool(pi, "verdict", { result: "failed", summary: "x", blockers: ["criterion 2 unmet"] });
		assert.match(out.content[0].text, /^RESULT: failed/);
	}));

test("verdict checks required artifacts exist and are non-empty", () =>
	withContract({ ...verdictContract, required_artifacts: ["review.md"] }, async (dir) => {
		const pi = fakePi();
		endingGuard(pi);
		await assert.rejects(callTool(pi, "verdict", { result: "done", summary: "x" }), /review\.md/);
		writeFileSync(join(process.cwd(), "review.md"), "");
		try {
			await assert.rejects(callTool(pi, "verdict", { result: "done", summary: "x" }), /review\.md/);
			writeFileSync(join(process.cwd(), "review.md"), "findings\n");
			const out = await callTool(pi, "verdict", { result: "done", summary: "x" });
			assert.match(out.content[0].text, /^RESULT: done/);
		} finally {
			rmSync(join(process.cwd(), "review.md"), { force: true });
		}
	}));

test("non-verdict nodes register finish_node, not verdict", () =>
	withContract(finishContract, async () => {
		const pi = fakePi();
		endingGuard(pi);
		assert.ok(pi.tools.finish_node);
		assert.equal(pi.tools.verdict, undefined);
	}));

test("agent_end nudges naming the required tool, capped at max_nudges", () =>
	withContract(verdictContract, async () => {
		const pi = fakePi();
		endingGuard(pi);
		const silentEnd = { messages: [{ role: "assistant", content: [{ type: "text", text: "Looks fine." }], stopReason: "stop" }] };
		const settle = () => pi.handlers.agent_before_settle({ entries: [], continue: false, outcome: "completed" }, {});
		for (let i = 0; i < 2; i++) {
			pi.handlers.agent_end(silentEnd);
			const result = await settle();
			assert.equal(result.continue, true);
			const nudge = result.entries.at(-1);
			assert.match(nudge.content, /verdict/);
			assert.match(nudge.content, /obstacle/);
		}
		pi.handlers.agent_end(silentEnd);
		const after = await settle();
		assert.notEqual(after?.continue, true, "guard must stop nudging after max_nudges");
	}));

test("agent_end does not nudge once the ending tool succeeded", () =>
	withContract(verdictContract, async () => {
		const pi = fakePi();
		endingGuard(pi);
		pi.handlers.agent_end({
			messages: [
				{ role: "toolResult", toolName: "verdict", isError: false, content: [{ type: "text", text: "RESULT: done" }] },
				{ role: "assistant", content: [{ type: "text", text: "done" }], stopReason: "stop" },
			],
		});
		const result = await pi.handlers.agent_before_settle({ entries: [], continue: false, outcome: "completed" }, {});
		assert.notEqual(result?.continue, true);
	}));

test("an errored ending tool call does not satisfy the guard", () =>
	withContract(verdictContract, async () => {
		const pi = fakePi();
		endingGuard(pi);
		pi.handlers.agent_end({
			messages: [
				{ role: "toolResult", toolName: "verdict", isError: true, content: [{ type: "text", text: "refused" }] },
				{ role: "assistant", content: [{ type: "text", text: "giving up" }], stopReason: "stop" },
			],
		});
		const result = await pi.handlers.agent_before_settle({ entries: [], continue: false, outcome: "completed" }, {});
		assert.equal(result.continue, true);
	}));

test("no contract in the environment means the guard does nothing", () => {
	const saved = process.env.TILLR_NODE_ENDING_CONTRACT;
	delete process.env.TILLR_NODE_ENDING_CONTRACT;
	try {
		const pi = fakePi();
		endingGuard(pi);
		assert.deepEqual(Object.keys(pi.tools), []);
		assert.equal(pi.handlers.agent_end, undefined);
	} finally {
		if (saved !== undefined) process.env.TILLR_NODE_ENDING_CONTRACT = saved;
	}
});

const conflictContract = { kind: "conflict-answer", required_tools: ["finish_node", "obstacle"], max_nudges: 2 };

test("conflict-answer finish_node is refused without an accepted answer", () =>
	withContract(conflictContract, async (dir) => {
		const pi = fakePi();
		endingGuard(pi);
		await assert.rejects(
			() => callTool(pi, "finish_node", { summary: "Looked, no answer." }),
			(err) => {
				for (const want of ["amendment-statement.json", "left-undone-answer.json", "split-statement.json", "NO-AMENDMENT:", "OBSTACLE: owner", "NEXT-ACTOR: build"]) {
					assert.match(err.message, new RegExp(want.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")));
				}
				return true;
			},
		);
		assert.throws(() => readFileSync(join(process.env.YOLO_DURABLE_DIR, "ending.json")), /ENOENT/);
	}));

test("conflict-answer finish_node is accepted with an answer line", () =>
	withContract(conflictContract, async () => {
		const pi = fakePi();
		endingGuard(pi);
		const out = await callTool(pi, "finish_node", { summary: "**NEXT-ACTOR:** owner — needs a ruling" });
		assert.match(out.content[0].text, /^Node finished: /);
		const record = JSON.parse(readFileSync(join(process.env.YOLO_DURABLE_DIR, "ending.json"), "utf8"));
		assert.equal(record.kind, "conflict-answer");
	}));

test("conflict-answer refuses directories named as answer files", () =>
	withContract(conflictContract, async () => {
		for (const name of ["amendment-statement.json", "left-undone-answer.json", "split-statement.json"]) {
			mkdirSync(join(process.env.YOLO_DURABLE_DIR, name));
		}
		const pi = fakePi();
		endingGuard(pi);
		await assert.rejects(() => callTool(pi, "finish_node", { summary: "Empty directories." }), /needs an accepted answer/);
	}));

test("conflict-answer refuses a backtick-wrapped OBSTACLE: owner, as the drain does", () =>
	withContract(conflictContract, async () => {
		const pi = fakePi();
		endingGuard(pi);
		await assert.rejects(() => callTool(pi, "finish_node", { summary: "`OBSTACLE: owner`" }), /needs an accepted answer/);
	}));

test("conflict-answer accepts NEXT-ACTOR : build with a reason, as DesignNextActor does", () =>
	withContract(conflictContract, async () => {
		const pi = fakePi();
		endingGuard(pi);
		const out = await callTool(pi, "finish_node", { summary: "NEXT-ACTOR : build — continue the fix" });
		assert.match(out.content[0].text, /^Node finished: /);
	}));

test("conflict-answer accepts a report-only answer at an absolute report path", () =>
	withContract(conflictContract, async (dir) => {
		const report = join(dir, "report.md");
		writeFileSync(report, "# Report\n\nNO-AMENDMENT: the criterion already holds\n");
		const pi = fakePi();
		endingGuard(pi);
		const out = await callTool(pi, "finish_node", { summary: "See report.", report_path: report });
		assert.match(out.content[0].text, /^Node finished: /);
	}));

test("non-conflict finish_node is unchanged by the answer rules", () =>
	withContract(finishContract, async () => {
		const pi = fakePi();
		endingGuard(pi);
		const out = await callTool(pi, "finish_node", { summary: "Plain report, no answer line." });
		assert.match(out.content[0].text, /^Node finished: /);
	}));

test("conflict-answer accepts NO-AMENDMENT in durable report.md when report_path is omitted and with markdown/bullet formatting", () =>
	withContract(conflictContract, async (dir) => {
		writeFileSync(join(dir, "durable", "report.md"), "# Ruling\n\n- **NO-AMENDMENT:** preserve existing design thresholds\n");
		const pi = fakePi();
		endingGuard(pi);
		const out = await callTool(pi, "finish_node", { summary: "Preserved existing thresholds." });
		assert.match(out.content[0].text, /^Node finished: /);
	}));
