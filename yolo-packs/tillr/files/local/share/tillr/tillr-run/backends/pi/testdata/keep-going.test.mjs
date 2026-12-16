import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";
import keepGoing, { allowsNoChange, decide, isReadOnlyBrief } from "../keep-going.ts";

const tillrRunDir = fileURLToPath(new URL("../../../", import.meta.url));
let builtRunDir;
let builtRunBin;
let testJournalDir;
let testJournalPath;

test.before(() => {
	testJournalDir = mkdtempSync(join(tmpdir(), "tillr-kg-journal-"));
	testJournalPath = join(testJournalDir, "journal.sqlite");
	execFileSync("python3", ["-c", `import sqlite3, sys
with sqlite3.connect(sys.argv[1]) as db:
    db.executescript('''
        CREATE TABLE instances(instance_id, process_id, started_at, disabled_at, pi_session_id);
        CREATE TABLE tasks(task_key, started_by_instance, completion_policy, ended_at);
        CREATE TABLE deliveries(delivery_key, task_key, wake_requested);
        CREATE TABLE delivery_events(delivery_key, event);
    ''')
    db.execute("INSERT INTO instances VALUES ('inst-1', ?, ?, NULL, '')", (int(sys.argv[2]), int(sys.argv[3])))
`, testJournalPath, String(process.pid), String(Date.now())]);
	process.env.PI_BACKGROUND_TASK_JOURNAL = testJournalPath;
	if (process.env.TILLR_RUN_BIN) {
		builtRunBin = process.env.TILLR_RUN_BIN;
		return;
	}
	const scratchBase = process.env.YOLO_DURABLE_DIR || tmpdir();
	mkdirSync(scratchBase, { recursive: true });
	builtRunDir = mkdtempSync(join(scratchBase, "tillr-run-kg-bin-"));
	builtRunBin = join(builtRunDir, "tillr-run");
	execFileSync("go", ["build", "-o", builtRunBin, "."], { cwd: tillrRunDir, stdio: "inherit" });
	process.env.TILLR_RUN_BIN = builtRunBin;
});

test.after(() => {
	if (builtRunDir) {
		rmSync(builtRunDir, { recursive: true, force: true });
	}
	if (testJournalDir) {
		rmSync(testJournalDir, { recursive: true, force: true });
	}
});

test("call-suspends settles complete obstacles and nudges plain or incomplete stops", async (t) => {
	const prev = { ...process.env };
	t.after(() => { process.env = prev; });
	process.env.TILLR_GOAL_BASE = "base";
	process.env.TILLR_CALL_SUSPENDS = "1";
	process.env.TILLR_OWED_WAKES_WAIT_MS = "0";
	const handlers = {};
	keepGoing({
		on(name, fn) { handlers[name] = fn; },
		async exec(_cmd, args) {
			return { code: 0, stdout: args[1] === "git rev-parse HEAD" ? "base\n" : "" };
		},
	});
	async function end(content) {
		handlers.agent_end({ messages: [{ role: "assistant", content, stopReason: "stop" }] });
		return handlers.agent_before_settle({ entries: [], outcome: "completed" });
	}
	assert.equal(await end("OBSTACLE: owner\nQUESTION: Which option?\nRESULT: blocked"), undefined);
	assert.equal(await end("OBSTACLE: access\nMISSING: AWS_PROFILE host credential\nEVIDENCE: Unable to locate credentials\nRESULT: blocked"), undefined);
	assert.match((await end("OBSTACLE: access\nMISSING: AWS_PROFILE\nRESULT: blocked")).entries[0].content, /EVIDENCE/);
	assert.match((await end("OBSTACLE: owner\nRESULT: blocked")).entries[0].content, /QUESTION/);
	assert.match((await end("OBSTACLE: seat\nTRIED: Read files\nMISSING: Implementation\nRESULT: blocked")).entries[0].content, /unchanged from the base/);
	assert.match((await end("RESULT: done")).entries[0].content, /Call `land`/);
});

test("call-blocks settles after landing and nudges a plain stop before settlement", async (t) => {
	const dir = mkdtempSync(join(tmpdir(), "keep-going-call-blocks-"));
	t.after(() => rmSync(dir, { recursive: true, force: true }));
	const oldEnv = { ...process.env };
	t.after(() => {
		for (const key of Object.keys(process.env)) if (!(key in oldEnv)) delete process.env[key];
		Object.assign(process.env, oldEnv);
	});
	process.env.TILLR_GOAL_BASE = "base";
	process.env.TILLR_ENDING_CAPABILITY = "call-blocks";
	delete process.env.TILLR_CALL_SUSPENDS;
	delete process.env.BOARD_DRAIN_BRIEF;
	process.env.TILLR_OWED_WAKES_WAIT_MS = "0";
	process.env.TILLR_RUN_BIN = builtRunBin;

	async function endIn(durable) {
		process.env.YOLO_DURABLE_DIR = durable;
		const handlers = {};
		keepGoing({
			on(name, fn) { handlers[name] = fn; },
			async exec() { return { code: 0, stdout: "" }; },
		});
		handlers.agent_end({ messages: [{ role: "assistant", content: "Still working", stopReason: "stop" }] });
		return handlers.agent_before_settle({ entries: [], outcome: "completed" });
	}

	const landed = join(dir, "landed");
	mkdirSync(landed);
	writeFileSync(join(landed, "landing-settled.json"), "{}\n");
	const settled = await endIn(landed);
	assert.equal(settled.entries.at(-1).data.action, "settle");
	assert.equal(settled.entries.at(-1).data.reason, "the landing call settled");

	const unsettled = join(dir, "unsettled");
	mkdirSync(unsettled);
	const nudged = await endIn(unsettled);
	assert.equal(nudged.continue, true);
	assert.match(nudged.entries.at(-1).content, /You ended without calling `land` or `obstacle`/);
});

test("a planned write piece can report verified completion at a clean, unchanged HEAD", async (t) => {
	const dir = mkdtempSync(join(tmpdir(), "keep-going-piece-"));
	t.after(() => rmSync(dir, { recursive: true, force: true }));
	const brief = join(dir, "brief.md");
	const section = "## Workflow node\n\nRun only node work/piece-mirror on the build seat; access: write.\n" +
		"An unchanged piece may finish without a commit.\n";
	const report = "Verified: pack sync left the mirror unchanged.\n\nRESULT: done";
	const run = async ({ calls, body = section, status = "", head = "piece-base", text = report }) => {
		writeFileSync(brief, body);
		process.env.BOARD_DRAIN_BRIEF = brief;
		process.env.TILLR_GOAL_BASE = "piece-base";
		delete process.env.TILLR_READ_ONLY_GROUP;
		process.env.TILLR_CALL_SUSPENDS = calls ? "1" : "";
		process.env.TILLR_OWED_WAKES_WAIT_MS = "0";
		const handlers = {};
		keepGoing({
			on(name, fn) { handlers[name] = fn; },
			async exec(_cmd, args) {
				const stdout = args[1] === "git rev-parse HEAD" ? head : args[1].startsWith("git status") ? status : "";
				return { code: 0, stdout };
			},
		});
		handlers.agent_end({ messages: [{ role: "assistant", content: text, stopReason: "stop" }] });
		return (await handlers.agent_before_settle({ entries: [], outcome: "completed" }))?.continue;
	};
	const env = { ...process.env };
	t.after(() => { process.env = env; });
	for (const calls of [false, true]) {
		assert.equal(await run({ calls }), undefined);
		assert.equal(await run({ calls, status: "?? scratch\n" }), true);
		assert.equal(await run({ calls, text: "Still working" }), true);
		assert.equal(await run({ calls, body: "Brief\n## Saved request words (verbatim; 123 bytes)\n" + section }), true);
	}
	assert.equal(await run({ calls: true, head: "new-commit" }), true);
});

test("read-only step may stop without a commit while a writing step still may not", async (t) => {
	const dir = mkdtempSync(join(tmpdir(), "keep-going-readonly-"));
	t.after(() => rmSync(dir, { recursive: true, force: true }));
	const planBrief = join(dir, "plan-brief.md");
	writeFileSync(planBrief, [
		"## Workflow node",
		"",
		"Run only node plan on the plan seat; access: read_only.",
		"Read only: do not change files in the target or commit.",
	].join("\n"));
	const writeBrief = join(dir, "write-brief.md");
	writeFileSync(writeBrief, [
		"## Workflow node",
		"",
		"Run only node work on the build seat; access: write.",
	].join("\n"));

	assert.equal(isReadOnlyBrief(planBrief), true);
	assert.equal(isReadOnlyBrief(writeBrief), false);

	const tree = { head: "base123456789", status: "", content: "hash" };
	const readOnlyDone = decide({
		base: "base123456789",
		outcome: "completed",
		stopReason: "stop",
		text: "Plan summary.\n\nRESULT: done",
		tree,
		previous: undefined,
		paused: false,
		readOnly: true,
	});
	assert.equal(readOnlyDone.action, "settle");

	const writeDone = decide({
		base: "base123456789",
		outcome: "completed",
		stopReason: "stop",
		text: "Finished.\n\nRESULT: done",
		tree,
		previous: undefined,
		paused: false,
		readOnly: false,
	});
	assert.equal(writeDone.action, "continue");
	assert.match(writeDone.message, /there is no commit/);

	const oldEnv = {
		TILLR_GOAL_BASE: process.env.TILLR_GOAL_BASE,
		TILLR_CALL_SUSPENDS: process.env.TILLR_CALL_SUSPENDS,
		TILLR_READ_ONLY_GROUP: process.env.TILLR_READ_ONLY_GROUP,
		BOARD_DRAIN_BRIEF: process.env.BOARD_DRAIN_BRIEF,
	};
	t.after(() => {
		for (const [k, v] of Object.entries(oldEnv)) {
			if (v === undefined) delete process.env[k];
			else process.env[k] = v;
		}
	});

	delete process.env.TILLR_CALL_SUSPENDS;
	delete process.env.TILLR_READ_ONLY_GROUP;
	process.env.TILLR_GOAL_BASE = "base123456789";

	const runStep = async (briefPath, text) => {
		process.env.BOARD_DRAIN_BRIEF = briefPath;
		const handlers = {};
		keepGoing({
			on(name, fn) { handlers[name] = fn; },
			async exec(_cmd, args) {
				if (args[1] === "git rev-parse HEAD") return { code: 0, stdout: "base123456789\n" };
				return { code: 0, stdout: "" };
			},
		});
		handlers.agent_end({ messages: [{ role: "assistant", content: text, stopReason: "stop" }] });
		return handlers.agent_before_settle({ entries: [], outcome: "completed" });
	};

	const planResult = await runStep(planBrief, "Plan summary.\n\nRESULT: done");
	assert.equal(planResult.continue, undefined);
	assert.equal(planResult.entries.at(-1).data.action, "settle");

	const writeResult = await runStep(writeBrief, "Finished.\n\nRESULT: done");
	assert.equal(writeResult.continue, true);
	assert.match(writeResult.entries.at(-1).content, /there is no commit/);
});

test("TILLR_ACCESS=read_only settles RESULT: done with no commit", async (t) => {
	const oldEnv = { ...process.env };
	t.after(() => {
		for (const k of Object.keys(process.env)) if (!(k in oldEnv)) delete process.env[k];
		Object.assign(process.env, oldEnv);
	});
	delete process.env.TILLR_CALL_SUSPENDS;
	delete process.env.TILLR_READ_ONLY_GROUP;
	delete process.env.BOARD_DRAIN_BRIEF;
	process.env.TILLR_GOAL_BASE = "base123456789";
	const run = async () => {
		const handlers = {};
		keepGoing({
			on(name, fn) { handlers[name] = fn; },
			async exec(_cmd, args) {
				if (args[1] === "git rev-parse HEAD") return { code: 0, stdout: "base123456789\n" };
				return { code: 0, stdout: "" };
			},
		});
		handlers.agent_end({ messages: [{ role: "assistant", content: "Design.\n\nRESULT: done", stopReason: "stop" }] });
		return handlers.agent_before_settle({ entries: [], outcome: "completed" });
	};
	delete process.env.TILLR_ACCESS;
	assert.equal((await run()).continue, true);
	process.env.TILLR_ACCESS = "read_only";
	const ro = await run();
	assert.equal(ro.continue, undefined);
	assert.equal(ro.entries.at(-1).data.action, "settle");
});

test("committed step with unformatted Go files is refused back to the builder with the file names until formatted", async (t) => {
	const { copyFileSync, mkdirSync } = await import("node:fs");
	const { spawnSync } = await import("node:child_process");
	const { fileURLToPath } = await import("node:url");
	const repoRoot = fileURLToPath(new URL("../../../../../", import.meta.url));
	const dir = mkdtempSync(join(tmpdir(), "keep-going-format-"));
	const prevCwd = process.cwd();
	const oldEnv = { ...process.env };
	t.after(() => {
		process.chdir(prevCwd);
		for (const k of Object.keys(process.env)) if (!(k in oldEnv)) delete process.env[k];
		Object.assign(process.env, oldEnv);
		rmSync(dir, { recursive: true, force: true });
	});

	const sh = (script) => {
		const r = spawnSync("sh", ["-c", script], {
			cwd: dir,
			encoding: "utf8",
			env: { ...process.env, GIT_AUTHOR_NAME: "t", GIT_AUTHOR_EMAIL: "t@t", GIT_COMMITTER_NAME: "t", GIT_COMMITTER_EMAIL: "t@t" },
		});
		assert.equal(r.status, 0, r.stderr || r.stdout);
		return r.stdout.trim();
	};
	sh("git init -q");
	copyFileSync(join(repoRoot, ".justfile"), join(dir, ".justfile"));
	mkdirSync(join(dir, "tools/gate/checks"), { recursive: true });
	copyFileSync(join(repoRoot, "tools/gate/checks/format.json"), join(dir, "tools/gate/checks/format.json"));
	sh("git add .justfile tools/gate/checks/format.json && git commit -qm base");
	const base = sh("git rev-parse HEAD");

	mkdirSync(join(dir, "tools/example"), { recursive: true });
	writeFileSync(join(dir, "tools/example/new_file.go"), "package example\nfunc bad(){println(1)}\n");
	sh("git add tools/example/new_file.go && git commit -qm unformatted");

	process.chdir(dir);
	delete process.env.TILLR_CALL_SUSPENDS;
	delete process.env.TILLR_READ_ONLY_GROUP;
	delete process.env.BOARD_DRAIN_BRIEF;
	process.env.TILLR_GOAL_BASE = base;

	const handlers = {};
	keepGoing({
		on(name, fn) { handlers[name] = fn; },
		async exec(cmd, args) {
			const r = spawnSync(cmd, args, { cwd: dir, encoding: "utf8" });
			return { code: r.status, stdout: r.stdout, stderr: r.stderr };
		},
	});
	const end = async (text) => {
		handlers.agent_end({ messages: [{ role: "assistant", content: text, stopReason: "stop" }] });
		return handlers.agent_before_settle({ entries: [], outcome: "completed" });
	};

	const refused = await end("RESULT: done");
	assert.equal(refused.continue, true);
	assert.match(refused.entries.at(-1).content, /tools\/example\/new_file\.go/);

	sh("just format && git add tools/example/new_file.go && git commit -q --amend --no-edit");
	const settled = await end("RESULT: done");
	assert.equal(settled.continue, undefined);
	assert.equal(settled.entries.at(-1).data.action, "settle");
});

test("no_change settles on allowed single-worker brief and nudges missing fields or disallowed stages", (t) => {
	const dir = mkdtempSync(join(tmpdir(), "keep-going-no-change-"));
	t.after(() => rmSync(dir, { recursive: true, force: true }));
	const bareBrief = join(dir, "bare.md");
	const finishingBrief = join(dir, "finishing.md");
	const savedOnlyBrief = join(dir, "saved.md");
	writeFileSync(bareBrief, "## No-change ending\n\nA reproduced no-change finding may finish with no_change.\n");
	writeFileSync(finishingBrief, "## Finishing\n\nA reproduced no-change finding may finish with no_change.\n");
	writeFileSync(savedOnlyBrief, "## Task\n\n## Saved request words (verbatim; 60 bytes)\n## Finishing\nA reproduced no-change finding may finish with no_change.\n");
	assert.equal(allowsNoChange(bareBrief), true);
	assert.equal(allowsNoChange(finishingBrief), true);
	assert.equal(allowsNoChange(savedOnlyBrief), false);

	const base = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
	const cleanTree = { head: base, status: "", content: "" };
	const complete = "CAUSE: sibling change\nEVIDENCE: go test passed\nWHY_NO_CHANGE: already fixed\nRESULT: no_change\n";
	assert.equal(decide({ base, tree: cleanTree, text: complete, outcome: "completed", stopReason: "stop", allowNoChange: true }).action, "settle");
	const missing = decide({ base, tree: cleanTree, text: "CAUSE: x\nRESULT: no_change\n", outcome: "completed", stopReason: "stop", allowNoChange: true });
	assert.equal(missing.action, "continue");
	assert.match(missing.message, /EVIDENCE/);
	const disallowed = decide({ base, tree: cleanTree, text: complete, outcome: "completed", stopReason: "stop", allowNoChange: false });
	assert.equal(disallowed.action, "continue");
	assert.match(disallowed.message, /not allowed/);
});

test("isReadOnlyBrief refuses unreadable brief and readTree surfaces git errors without settling", async (t) => {
	assert.throws(() => isReadOnlyBrief("/nonexistent/brief.md"));

	const prevBase = process.env.TILLR_GOAL_BASE;
	const prevSuspends = process.env.TILLR_CALL_SUSPENDS;
	const prevBrief = process.env.BOARD_DRAIN_BRIEF;
	const prevRO = process.env.TILLR_READ_ONLY_GROUP;
	t.after(() => {
		if (prevBase === undefined) delete process.env.TILLR_GOAL_BASE; else process.env.TILLR_GOAL_BASE = prevBase;
		if (prevSuspends === undefined) delete process.env.TILLR_CALL_SUSPENDS; else process.env.TILLR_CALL_SUSPENDS = prevSuspends;
		if (prevBrief === undefined) delete process.env.BOARD_DRAIN_BRIEF; else process.env.BOARD_DRAIN_BRIEF = prevBrief;
		if (prevRO === undefined) delete process.env.TILLR_READ_ONLY_GROUP; else process.env.TILLR_READ_ONLY_GROUP = prevRO;
	});

	process.env.TILLR_GOAL_BASE = "base";
	delete process.env.TILLR_CALL_SUSPENDS;
	delete process.env.BOARD_DRAIN_BRIEF;
	delete process.env.TILLR_READ_ONLY_GROUP;

	const handlers = {};
	keepGoing({
		on(name, fn) { handlers[name] = fn; },
		async exec(_cmd, args) {
			if (args[1] === "git rev-parse HEAD") return { code: 128, stdout: "", stderr: "fatal: not a git repository" };
			return { code: 0, stdout: "" };
		},
	});
	const end = async (text) => {
		handlers.agent_end({ messages: [{ role: "assistant", content: text, stopReason: "stop" }] });
		return handlers.agent_before_settle({ entries: [], outcome: "completed" });
	};
	const first = await end("RESULT: done");
	assert.equal(first.continue, true);
	assert.match(first.entries.at(-1).content, /fatal: not a git repository/);

	const second = await end("RESULT: done");
	assert.equal(second.continue, undefined);
	assert.equal(second.entries.at(-1).data.action, "settle");

	const changedReport = await end("Still broken.\n\nRESULT: done");
	assert.equal(changedReport.continue, true);
	assert.match(changedReport.entries.at(-1).content, /fatal: not a git repository/);

	const blocked = await end("OBSTACLE: tooling\nCOMMAND: git rev-parse HEAD\nEVIDENCE: fatal: not a git repository\nPATHS: tools/tillr-run/shims/lib/git.sh\nRESULT: blocked");
	assert.equal(blocked.continue, undefined);
	assert.equal(blocked.entries.at(-1).data.action, "settle");

	process.env.TILLR_CALL_SUSPENDS = "1";
	const suspendsHandlers = {};
	keepGoing({
		on(name, fn) { suspendsHandlers[name] = fn; },
		async exec(_cmd, args) {
			if (args[1] === "git rev-parse HEAD") return { code: 128, stdout: "", stderr: "fatal: not a git repository" };
			return { code: 0, stdout: "" };
		},
	});
	const endSuspends = async (text) => {
		suspendsHandlers.agent_end({ messages: [{ role: "assistant", content: text, stopReason: "stop" }] });
		return suspendsHandlers.agent_before_settle({ entries: [], outcome: "completed" });
	};
	assert.equal(await endSuspends("OBSTACLE: tooling\nCOMMAND: git rev-parse HEAD\nEVIDENCE: fatal: not a git repository\nPATHS: tools/tillr-run/shims/lib/git.sh\nRESULT: blocked"), undefined);
	const incompleteFirst = await endSuspends("OBSTACLE: tooling\nCOMMAND: git rev-parse HEAD\nRESULT: blocked");
	assert.equal(incompleteFirst.continue, true);
	assert.match(incompleteFirst.entries.at(-1).content, /fatal: not a git repository/);
	assert.equal(await endSuspends("OBSTACLE: tooling\nCOMMAND: git rev-parse HEAD\nRESULT: blocked"), undefined);
});

test("keep-going does not prompt again after loop_detected with action ended", async (t) => {
	const prevBase = process.env.TILLR_GOAL_BASE;
	const prevSuspends = process.env.TILLR_CALL_SUSPENDS;
	t.after(() => {
		if (prevBase === undefined) delete process.env.TILLR_GOAL_BASE; else process.env.TILLR_GOAL_BASE = prevBase;
		if (prevSuspends === undefined) delete process.env.TILLR_CALL_SUSPENDS; else process.env.TILLR_CALL_SUSPENDS = prevSuspends;
	});

	process.env.TILLR_GOAL_BASE = "base";
	process.env.TILLR_CALL_SUSPENDS = "1";

	const handlers = {};
	keepGoing({
		on(name, fn) { handlers[name] = fn; },
	});
	const sessionEntries = [
		{ type: "custom", customType: "loop_detected", data: { action: "ended", shape: "no-tool", streak: 5 } },
	];
	handlers.session_start({}, { sessionManager: { getEntries: () => sessionEntries } });
	// Even if session_start saw no loop_detected, a loop_detected recorded during the run stops nudging.
	const runtimeEntries = [];
	handlers.session_start({}, { sessionManager: { getEntries: () => runtimeEntries } });
	runtimeEntries.push({ type: "custom", customType: "loop_detected", data: { action: "ended", shape: "no-tool", streak: 5 } });
	handlers.agent_end({ messages: [{ role: "assistant", content: "stuck", stopReason: "stop" }] });
	const res = await handlers.agent_before_settle(
		{ entries: [], outcome: "completed" },
		{ sessionManager: { getEntries: () => runtimeEntries } },
	);
	assert.equal(res, undefined);
});

