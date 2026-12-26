import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";
import test from "node:test";

import {
	DISCOVERY_INITIAL_INTERVAL_MS,
	DISCOVERY_MAX_INTERVAL_MS,
	LONG_GATE_AFTER_MS,
	TILLR_PI_STATUS_HOST_SYMBOL,
	WIDGET_KEY,
	decideSessionMode,
	formatStatuslineWidget,
	nextDiscoveryDelayMs,
	getTillrPiStatusHost,
	parseStatuslineOutput,
	registerTillrStatus,
	truncateToWidth,
	visibleWidth,
} from "../yolo-packs/tillr/files/extensions/tillr-status.ts";

const __dirname = dirname(fileURLToPath(import.meta.url));
const EXTENSION_PATH = join(__dirname, "..", "yolo-packs", "tillr", "files", "extensions", "tillr-status.ts");

function makeTheme() {
	return {
		fg(color, text) {
			return `<${color}>${text}</${color}>`;
		},
	};
}

function makeFakePi() {
	const handlers = new Map();
	const commands = new Map();
	return {
		handlers,
		commands,
		on(event, fn) {
			handlers.set(event, fn);
		},
		registerCommand(name, spec) {
			commands.set(name, spec);
		},
	};
}

function makeFakeCtx({ cwd = "/repo", hasUI = true } = {}) {
	const notifications = [];
	const widgetCalls = [];
	let currentFactory = null;
	let renderRequests = 0;
	const tui = {
		requestRender() {
			renderRequests++;
		},
	};
	return {
		cwd,
		hasUI,
		notifications,
		widgetCalls,
		get renderRequests() {
			return renderRequests;
		},
		renderCurrent(width = 120, theme) {
			if (!currentFactory) return null;
			const comp = currentFactory(tui, theme);
			return comp.render(width);
		},
		ui: {
			setWidget(key, factory, opts) {
				widgetCalls.push({ key, mounted: Boolean(factory), opts });
				currentFactory = factory ?? null;
				if (factory) {
					factory(tui, undefined);
				}
			},
			notify(msg, level) {
				notifications.push({ msg, level });
			},
		},
	};
}

const SAMPLE_ACTIVE_PAYLOAD = {
	text: "tillr 2/4 lanes · 3 queued · 1 blocked · green 4m · 82% cache · steady · ⚠ 1 alarm",
	running_lanes: 2,
	target_lanes: 4,
	queued: 3,
	blocked: 1,
	alarms: 1,
	congestion_state: "steady",
	cache_hit_pct: 82.4,
	time_goodput_pct: 74.6,
	gate_queue_wait_p50_ms: 1450,
};

test("extension source never touches SQLite directly and shells out only to tillr-view statusline", () => {
	const src = readFileSync(EXTENSION_PATH, "utf8");
	assert.doesNotMatch(src, /sqlite/i, "extension must not reference sqlite");
	assert.doesNotMatch(src, /\breadFile(Sync)?\b/, "extension must not read state.db bytes directly");
	assert.match(src, /"tillr-view"/);
	assert.match(src, /"statusline"/);
	assert.match(src, /"--json"/);
});

test("parseStatuslineOutput parses valid JSON and ignores leading diagnostic lines", () => {
	const raw = `warning: slow startup\n${JSON.stringify(SAMPLE_ACTIVE_PAYLOAD)}\n`;
	const parsed = parseStatuslineOutput(raw);
	assert.deepEqual(parsed, SAMPLE_ACTIVE_PAYLOAD);

	assert.equal(parseStatuslineOutput(""), null);
	assert.equal(parseStatuslineOutput("not json\n"), null);
	assert.equal(parseStatuslineOutput('{"running_lanes": 2}\n'), null);
});

test("formatStatuslineWidget preserves revisioned tillr labels at priority 1", () => {
	const payload = parseStatuslineOutput(JSON.stringify({
		...SAMPLE_ACTIVE_PAYLOAD,
		text: "3 queued · tillr@1b97c9e1 5/10 lanes",
		revision: "1b97c9e1",
	}));
	assert.equal(payload?.revision, "1b97c9e1");

	const [line] = formatStatuslineWidget(payload, 200, makeTheme());
	assert.ok(
		line.startsWith("<accent>tillr@1b97c9e1</accent> <success>5/10 lanes</success><dim> · </dim><muted>3 queued</muted>"),
		line,
	);
});

test("formatStatuslineWidget formats active, idle, paused, and stale states with theming", () => {
	const theme = makeTheme();
	const activeLines = formatStatuslineWidget(SAMPLE_ACTIVE_PAYLOAD, 400, theme);
	assert.equal(activeLines.length, 1);
	assert.match(activeLines[0], /<accent>tillr<\/accent> <success>2\/4 lanes<\/success>/);
	assert.match(activeLines[0], /<warning>1 blocked<\/warning>/);
	assert.match(activeLines[0], /<success>green 4m<\/success>/);
	assert.match(activeLines[0], /<error>⚠ 1 alarm<\/error>/);
	assert.doesNotMatch(activeLines[0], /gp |gate |82% cache|steady/);

	const idleLines = formatStatuslineWidget(
		{
			...SAMPLE_ACTIVE_PAYLOAD,
			text: "tillr stopped · 2 queued",
			running_lanes: 0,
			target_lanes: 0,
			alarms: 0,
			time_goodput_pct: 0,
			gate_queue_wait_p50_ms: 0,
		},
		200,
		theme,
	);
	assert.equal(idleLines.length, 1);
	assert.match(idleLines[0], /<accent>tillr<\/accent> <dim>stopped<\/dim>/);
	assert.doesNotMatch(idleLines[0], /gp /);

	const legacyIdleLines = formatStatuslineWidget(
		{
			...SAMPLE_ACTIVE_PAYLOAD,
			text: "tillr idle",
			running_lanes: 0,
			target_lanes: 0,
			alarms: 0,
			time_goodput_pct: 0,
			gate_queue_wait_p50_ms: 0,
		},
		200,
		theme,
	);
	assert.match(legacyIdleLines[0], /<accent>tillr<\/accent> <dim>idle<\/dim>/);

	const staleLines = formatStatuslineWidget(SAMPLE_ACTIVE_PAYLOAD, 200, undefined, {
		status: "slow_probe",
		consecutiveFailures: 2,
	});
	assert.match(staleLines[0], /stale/);

	const emptyLanesLines = formatStatuslineWidget({ ...SAMPLE_ACTIVE_PAYLOAD, lanes: [] }, 200, theme);
	assert.equal(emptyLanesLines.length, 1);
});

test("formatStatuslineWidget renders active lane rows beneath summary line", () => {
	const theme = makeTheme();
	const payload = {
		...SAMPLE_ACTIVE_PAYLOAD,
		lanes: [
			{
				lane: "lane-1",
				item_id: "item-1",
				title: "Implement statusline lanes",
				seat: "build",
				elapsed: "1m",
				state: "running",
			},
			{
				lane: "lane-2",
				item_id: "item-2",
				title: "Verify gate checks",
				seat: "verify",
				elapsed_ms: 42_000,
				state: "gating",
			},
		],
	};

	const lines = formatStatuslineWidget(payload, 200, theme);
	assert.equal(lines.length, 3);
	assert.match(lines[0], /<accent>tillr<\/accent> <success>2\/4 lanes<\/success>/);
	assert.match(lines[1], /^ {2}<accent>build\s*<\/accent>/);
	assert.doesNotMatch(lines[1], /item-1|running/);
	assert.match(lines[1], /<dim>1m\s*<\/dim>/);
	assert.match(lines[1], /Implement statusline lanes/);
	assert.match(lines[2], /^ {2}<warning>verify\s*<\/warning>/);
	assert.doesNotMatch(lines[2], /item-2|gating/);
	assert.match(lines[2], /<dim>42s\s*<\/dim>/);
});

test("formatStatuslineWidget bounds active lane rows and appends overflow line", () => {
	const lanes = Array.from({ length: 8 }, (_, idx) => ({
		lane: `lane-${idx + 1}`,
		item_id: `item-${idx + 1}`,
		title: `Task number ${idx + 1}`,
		seat: "build",
		elapsed: `${idx + 1}m`,
		state: "running",
	}));
	const lines = formatStatuslineWidget({ ...SAMPLE_ACTIVE_PAYLOAD, lanes }, 120);
	assert.equal(lines.length, 8);
	assert.match(lines[0], /^⚠ 1 alarm · tillr 2\/4 lanes/);
	assert.match(lines[1], /Task number 1/);
	assert.match(lines[6], /Task number 6/);
	assert.doesNotMatch(lines.slice(1, 7).join("\n"), /item-[1-6]/);
	assert.equal(lines[7], "  +2 more");
});

test("formatStatuslineWidget uses full width for single column when lanes <= 6 on wide terminal", () => {
	const longTitle = "x".repeat(150);
	const lanes = Array.from({ length: 3 }, (_, idx) => ({
		lane: `lane-${idx + 1}`,
		item_id: `item-${idx + 1}`,
		title: longTitle,
		seat: "build",
		elapsed: `${idx + 1}m`,
		state: "running",
	}));
	const lines = formatStatuslineWidget({ ...SAMPLE_ACTIVE_PAYLOAD, lanes }, 200);
	assert.equal(lines.length, 4);
	for (let i = 1; i < lines.length; i++) {
		assert.ok(!lines[i].includes(" │ "), `expected single column, got: ${lines[i]}`);
		assert.ok(visibleWidth(lines[i]) > 130, `expected > 130 visible width, got ${visibleWidth(lines[i])}`);
		assert.ok(visibleWidth(lines[i]) <= 200, `expected <= 200 visible width, got ${visibleWidth(lines[i])}`);
	}
});

test("formatStatuslineWidget uses two columns when lanes > 6 on wide terminal", () => {
	const lanes = Array.from({ length: 8 }, (_, idx) => ({
		lane: `lane-${idx + 1}`,
		item_id: `item-${idx + 1}`,
		title: `Task number ${idx + 1}`,
		seat: "build",
		elapsed: `${idx + 1}m`,
		state: "running",
	}));
	const lines = formatStatuslineWidget({ ...SAMPLE_ACTIVE_PAYLOAD, lanes }, 200);
	assert.equal(lines.length, 5);
	for (let i = 1; i < lines.length; i++) {
		assert.ok(lines[i].includes(" │ "), `expected two-column separator on row ${i}: ${lines[i]}`);
	}
	const joined = lines.slice(1).join("\n");
	for (let idx = 1; idx <= 8; idx++) {
		assert.match(joined, new RegExp(`Task number ${idx}\\b`));
	}
	assert.doesNotMatch(joined, /item-[1-8]/);
	assert.doesNotMatch(joined, /\+\d+ more/);
	for (const line of lines) {
		assert.ok(visibleWidth(line) <= 200, `expected <= 200 visible width, got ${visibleWidth(line)}`);
	}
});

test("formatStatuslineWidget caps two-column layout at 12 lanes with overflow", () => {
	const lanes = Array.from({ length: 14 }, (_, idx) => ({
		lane: `lane-${idx + 1}`,
		item_id: `item-${idx + 1}`,
		title: `Task number ${idx + 1}`,
		seat: "build",
		elapsed: `${idx + 1}m`,
		state: "running",
	}));
	const lines = formatStatuslineWidget({ ...SAMPLE_ACTIVE_PAYLOAD, lanes }, 200);
	assert.equal(lines.length, 8);
	for (let i = 1; i <= 6; i++) {
		assert.ok(lines[i].includes(" │ "), `expected two-column separator on row ${i}: ${lines[i]}`);
	}
	assert.equal(lines[7], "  +2 more");
	for (const line of lines) {
		assert.ok(visibleWidth(line) <= 200, `expected <= 200 visible width, got ${visibleWidth(line)}`);
	}
});

test("formatStatuslineWidget stays single column when lanes > 6 on narrow terminal", () => {
	const lanes = Array.from({ length: 8 }, (_, idx) => ({
		lane: `lane-${idx + 1}`,
		item_id: `item-${idx + 1}`,
		title: `Task number ${idx + 1}`,
		seat: "build",
		elapsed: `${idx + 1}m`,
		state: "running",
	}));
	const lines = formatStatuslineWidget({ ...SAMPLE_ACTIVE_PAYLOAD, lanes }, 100);
	assert.equal(lines.length, 8);
	for (let i = 1; i <= 6; i++) {
		assert.ok(!lines[i].includes(" │ "), `expected single column on narrow terminal: ${lines[i]}`);
	}
	assert.equal(lines[7], "  +2 more");
});

test("formatStatuslineWidget clamps summary, lane rows, and overflow line to width", () => {
	const lanes = Array.from({ length: 8 }, (_, idx) => ({
		lane: `lane-${idx + 1}`,
		item_id: `item-very-long-${idx + 1}`,
		title: "A very long lane title that should be truncated cleanly",
		seat: "build",
		elapsed: "12m",
		state: "running",
	}));
	const width = 24;
	const lines = formatStatuslineWidget({ ...SAMPLE_ACTIVE_PAYLOAD, lanes }, width);
	assert.equal(lines.length, 8);
	for (const line of lines) {
		assert.ok(visibleWidth(line) <= width, `expected visibleWidth <= ${width}, got ${visibleWidth(line)}: ${line}`);
	}

	const ansiLines = formatStatuslineWidget(
		{
			...SAMPLE_ACTIVE_PAYLOAD,
			lanes: [
				{
					lane: "lane-1",
					item_id: "item-1",
					title: "Long title requiring ANSI truncation",
					seat: "build",
					elapsed: "3m",
					state: "running",
				},
			],
		},
		20,
		{ fg: (_color, text) => `\x1b[32m${text}\x1b[0m` },
	);
	assert.equal(ansiLines.length, 2);
	for (const line of ansiLines) {
		assert.ok(visibleWidth(line) <= 20);
		assert.ok(line.endsWith("\x1b[0m"));
	}
});

test("truncateToWidth respects visible terminal width and closes ANSI sequences", () => {
	const colored = "\x1b[32mtillr 2/4 lanes · 3 queued\x1b[0m";
	const truncated = truncateToWidth(colored, 10);
	assert.equal(visibleWidth(truncated), 10);
	assert.ok(truncated.endsWith("\x1b[0m"));
});

test("discovery decisions and bounded backoff are pure and deterministic", () => {
	for (const disposed of [false, true]) {
		for (const enabled of [false, true]) {
			for (const hasUI of [false, true]) {
				for (const storeExists of [false, true]) {
					const mode = decideSessionMode({ disposed, enabled, hasUI, storeExists });
					const expected = disposed || !enabled || !hasUI
						? "inactive"
						: storeExists ? "polling" : "discovering";
					assert.equal(mode, expected);
				}
			}
		}
	}

	assert.equal(DISCOVERY_INITIAL_INTERVAL_MS, 3_000);
	assert.equal(DISCOVERY_MAX_INTERVAL_MS, 15_000);
	assert.deepEqual(
		[0, 1, 2, 3, 100].map((count) => nextDiscoveryDelayMs(count, 3_000, 15_000)),
		[3_000, 6_000, 12_000, 15_000, 15_000],
	);
	assert.equal(nextDiscoveryDelayMs(1, 4, 3), 4);
	assert.equal(nextDiscoveryDelayMs(0, Number.NaN, 0), 3_000);
});

test("registerTillrStatus is inert inside tillr/subagent child workers", () => {
	const pi1 = makeFakePi();
	registerTillrStatus(pi1, { env: { TILLR_RUN_ID: "run-1" } });
	assert.equal(pi1.handlers.size, 0);
	assert.equal(pi1.commands.size, 0);

	const pi2 = makeFakePi();
	registerTillrStatus(pi2, { env: { PI_SUBAGENT_CHILD: "1" } });
	assert.equal(pi2.handlers.size, 0);
});

test("registerTillrStatus does not spawn when .tillr/state.db is absent", async () => {
	const pi = makeFakePi();
	let fetches = 0;
	registerTillrStatus(pi, {
		env: {},
		checkExists: () => false,
		fetchStatusline: async () => {
			fetches++;
			return { payload: SAMPLE_ACTIVE_PAYLOAD };
		},
	});
	const ctx = makeFakeCtx();
	pi.handlers.get("session_start")({}, ctx);
	await new Promise((r) => setTimeout(r, 10));
	assert.equal(fetches, 0);
	assert.equal(ctx.widgetCalls.length, 0);
});

test("registerTillrStatus quietly discovers a store created during the session", async (t) => {
	t.mock.timers.enable({ apis: ["setTimeout", "setInterval"] });
	const pi = makeFakePi();
	const hostTarget = {};
	let exists = false;
	let fetches = 0;
	registerTillrStatus(pi, {
		env: {},
		hostTarget,
		checkExists: () => exists,
		discoveryIntervalMs: 3_000,
		discoveryMaxIntervalMs: 15_000,
		intervalMs: 3_000,
		fetchStatusline: async () => {
			fetches++;
			return { payload: SAMPLE_ACTIVE_PAYLOAD };
		},
	});
	const received = [];
	getTillrPiStatusHost(hostTarget).subscribe((snapshot) => received.push(snapshot));
	const ctx = makeFakeCtx();
	pi.handlers.get("session_start")({}, ctx);

	assert.equal(received.length, 1, "absent entry publishes once");
	assert.equal(received[0].payload, null);
	t.mock.timers.tick(3_000);
	t.mock.timers.tick(6_000);
	assert.equal(fetches, 0);
	assert.equal(received.length, 1, "continued absence stays quiet");
	assert.equal(ctx.widgetCalls.length, 0);

	exists = true;
	t.mock.timers.tick(12_000);
	await Promise.resolve();
	await Promise.resolve();
	assert.equal(fetches, 1);
	assert.equal(ctx.widgetCalls.at(-1).mounted, true);
	assert.equal(received.at(-1).payload, SAMPLE_ACTIVE_PAYLOAD);

	pi.handlers.get("session_shutdown")({}, ctx);
});

test("registerTillrStatus recovers when a store disappears and returns", async (t) => {
	t.mock.timers.enable({ apis: ["setTimeout", "setInterval"] });
	const pi = makeFakePi();
	const hostTarget = {};
	let exists = true;
	let fetches = 0;
	registerTillrStatus(pi, {
		env: {},
		hostTarget,
		checkExists: () => exists,
		discoveryIntervalMs: 3_000,
		discoveryMaxIntervalMs: 15_000,
		intervalMs: 10,
		fetchStatusline: async () => {
			fetches++;
			return { payload: SAMPLE_ACTIVE_PAYLOAD };
		},
	});
	const received = [];
	getTillrPiStatusHost(hostTarget).subscribe((snapshot) => received.push(snapshot));
	const ctx = makeFakeCtx();
	pi.handlers.get("session_start")({}, ctx);
	await Promise.resolve();
	await Promise.resolve();
	assert.equal(fetches, 1);

	exists = false;
	t.mock.timers.tick(10);
	await Promise.resolve();
	assert.equal(fetches, 1, "absent poll does not spawn a status process");
	assert.equal(ctx.widgetCalls.at(-1).mounted, false);
	assert.equal(received.length, 2, "absence publishes one transition snapshot");
	t.mock.timers.tick(3_000);
	t.mock.timers.tick(6_000);
	assert.equal(received.length, 2, "repeat probes remain quiet");

	exists = true;
	t.mock.timers.tick(12_000);
	await Promise.resolve();
	await Promise.resolve();
	assert.equal(fetches, 2);
	assert.equal(ctx.widgetCalls.at(-1).mounted, true);
	assert.equal(received.at(-1).payload, SAMPLE_ACTIVE_PAYLOAD);

	pi.handlers.get("session_shutdown")({}, ctx);
});

test("disable and shutdown stop absent-store discovery until re-enabled", async (t) => {
	t.mock.timers.enable({ apis: ["setTimeout", "setInterval"] });
	const pi = makeFakePi();
	let exists = false;
	let probes = 0;
	let fetches = 0;
	registerTillrStatus(pi, {
		env: {},
		checkExists: () => {
			probes++;
			return exists;
		},
		discoveryIntervalMs: 3_000,
		intervalMs: 60_000,
		fetchStatusline: async () => {
			fetches++;
			return { payload: SAMPLE_ACTIVE_PAYLOAD };
		},
	});
	const ctx = makeFakeCtx();
	pi.handlers.get("session_start")({}, ctx);
	const initialProbes = probes;
	const cmd = pi.commands.get("tillr-status");
	await cmd.handler("off", ctx);

	exists = true;
	t.mock.timers.tick(60_000);
	assert.equal(probes, initialProbes);
	assert.equal(fetches, 0);
	assert.equal(ctx.widgetCalls.length, 0);

	await cmd.handler("on", ctx);
	t.mock.timers.tick(3_000);
	await Promise.resolve();
	await Promise.resolve();
	assert.equal(fetches, 1, "re-enable discovers a store already present");

	await cmd.handler("off", ctx);
	exists = false;
	await cmd.handler("on", ctx);
	pi.handlers.get("session_shutdown")({}, ctx);
	const atShutdown = probes;
	t.mock.timers.tick(60_000);
	assert.equal(probes, atShutdown, "shutdown leaves no discovery callback active");
});

test("a pending manual refresh cannot notify a superseded session", async () => {
	const pi = makeFakePi();
	let calls = 0;
	let resolveManual;
	const manual = new Promise((resolve) => {
		resolveManual = resolve;
	});
	registerTillrStatus(pi, {
		env: {},
		intervalMs: 60_000,
		checkExists: () => true,
		fetchStatusline: async (_storePath, cwd) => {
			calls++;
			if (calls === 2) return manual;
			return { payload: { ...SAMPLE_ACTIVE_PAYLOAD, text: `status for ${cwd}` } };
		},
	});
	const ctxA = makeFakeCtx({ cwd: "/repo-a" });
	pi.handlers.get("session_start")({}, ctxA);
	await Promise.resolve();
	await Promise.resolve();

	const pending = pi.commands.get("tillr-status").handler("refresh", ctxA);
	const ctxB = makeFakeCtx({ cwd: "/repo-b" });
	pi.handlers.get("session_switch")({}, ctxB);
	await Promise.resolve();
	await Promise.resolve();
	resolveManual({ payload: { ...SAMPLE_ACTIVE_PAYLOAD, text: "late A" } });
	await pending;

	assert.equal(ctxA.notifications.length, 0);
	assert.equal(ctxA.widgetCalls.at(-1).mounted, false, "the old session is unmounted");
	assert.equal(getTillrPiStatusHost().getSnapshot().cwd, "/repo-b");
	pi.handlers.get("session_shutdown")({}, ctxB);
});

test("a pending manual refresh stays silent after disable or shutdown", async (t) => {
	for (const trigger of ["off", "shutdown"]) {
		await t.test(trigger, async () => {
			const pi = makeFakePi();
			let calls = 0;
			let resolveManual;
			const manual = new Promise((resolve) => {
				resolveManual = resolve;
			});
			registerTillrStatus(pi, {
				env: {},
				intervalMs: 60_000,
				checkExists: () => true,
				fetchStatusline: async () => {
					calls++;
					return calls === 2 ? manual : { payload: SAMPLE_ACTIVE_PAYLOAD };
				},
			});
			const ctx = makeFakeCtx();
			pi.handlers.get("session_start")({}, ctx);
			await Promise.resolve();
			await Promise.resolve();
			const command = pi.commands.get("tillr-status");
			const pending = command.handler("refresh", ctx);

			if (trigger === "off") await command.handler("off", ctx);
			else pi.handlers.get("session_shutdown")({}, ctx);
			resolveManual({ payload: { ...SAMPLE_ACTIVE_PAYLOAD, text: "late result" } });
			await pending;

			if (trigger === "off") {
				assert.deepEqual(ctx.notifications.map((n) => n.msg), ["tillr status widget hidden"]);
				pi.handlers.get("session_shutdown")({}, ctx);
			} else {
				assert.equal(ctx.notifications.length, 0);
			}
		});
	}
});

test("registerTillrStatus mounts widget on valid statusline payload and unmounts on shutdown", async () => {
	const pi = makeFakePi();
	const fetchedPaths = [];
	registerTillrStatus(pi, {
		env: {},
		intervalMs: 60_000,
		checkExists: (p) => p === "/repo/.tillr/state.db",
		fetchStatusline: async (storePath) => {
			fetchedPaths.push(storePath);
			return { payload: SAMPLE_ACTIVE_PAYLOAD };
		},
	});
	const ctx = makeFakeCtx({ cwd: "/repo" });
	pi.handlers.get("session_start")({}, ctx);
	await new Promise((r) => setTimeout(r, 10));

	assert.deepEqual(fetchedPaths, ["/repo/.tillr/state.db"]);
	assert.equal(ctx.widgetCalls.length, 1);
	assert.equal(ctx.widgetCalls[0].key, WIDGET_KEY);
	assert.equal(ctx.widgetCalls[0].mounted, true);

	const lines = ctx.renderCurrent(200);
	assert.equal(lines.length, 1);
	assert.match(lines[0], /tillr 2\/4 lanes/);

	pi.handlers.get("session_shutdown")({}, ctx);
	assert.equal(ctx.widgetCalls.at(-1).mounted, false);
});

test("registerTillrStatus degrades gracefully when tillr-view binary is missing", async () => {
	const pi = makeFakePi();
	registerTillrStatus(pi, {
		env: {},
		intervalMs: 60_000,
		checkExists: () => true,
		fetchStatusline: async () => ({
			payload: null,
			missingBinary: true,
			error: "spawn tillr-view ENOENT",
		}),
	});
	const ctx = makeFakeCtx();
	pi.handlers.get("session_start")({}, ctx);
	await new Promise((r) => setTimeout(r, 10));
	assert.equal(ctx.widgetCalls.length, 0);
	pi.handlers.get("session_shutdown")({}, ctx);
});

test("/tillr-status command toggles off, on, and refresh", async () => {
	const pi = makeFakePi();
	let calls = 0;
	registerTillrStatus(pi, {
		env: {},
		intervalMs: 60_000,
		checkExists: () => true,
		fetchStatusline: async () => {
			calls++;
			return { payload: SAMPLE_ACTIVE_PAYLOAD };
		},
	});
	const ctx = makeFakeCtx();
	pi.handlers.get("session_start")({}, ctx);
	await new Promise((r) => setTimeout(r, 10));
	assert.equal(calls, 1);
	assert.equal(ctx.widgetCalls.at(-1).mounted, true);

	const cmd = pi.commands.get("tillr-status");
	await cmd.handler("off", ctx);
	assert.equal(ctx.widgetCalls.at(-1).mounted, false);

	await cmd.handler("on", ctx);
	await new Promise((r) => setTimeout(r, 10));
	assert.equal(calls, 2);
	assert.equal(ctx.widgetCalls.at(-1).mounted, true);

	await cmd.handler("refresh", ctx);
	assert.equal(calls, 3);
	assert.equal(ctx.notifications.at(-1).msg, SAMPLE_ACTIVE_PAYLOAD.text);

	pi.handlers.get("session_shutdown")({}, ctx);
});

test("parseStatuslineOutput parses bounded lanes array when present", () => {
	const withLanes = {
		...SAMPLE_ACTIVE_PAYLOAD,
		lanes: [
			{
				lane: "lane-1",
				item_id: "item-1",
				title: "Implement statusline lanes",
				seat: "coder-high",
				elapsed_ms: 95_000,
				elapsed: "1m",
				turns: 4,
				cost_usd: 0.42,
				spent: "$0.42",
				log_path: "/repo/.tillr/lanes/lane-1/run-1.log",
				state: "running",
			},
		],
	};
	const parsed = parseStatuslineOutput(JSON.stringify(withLanes) + "\n");
	assert.deepEqual(parsed, withLanes);
});

test("TillrPiStatusHost exposes generic plugin host on globalThis[Symbol.for('tillr.pi-status.v1')]", async () => {
	const src = readFileSync(EXTENSION_PATH, "utf8");
	assert.doesNotMatch(src, /dotfiles/i, "tillr-status.ts must contain zero dotfiles-specific code");
	assert.equal(TILLR_PI_STATUS_HOST_SYMBOL, Symbol.for("tillr.pi-status.v1"));

	const pi = makeFakePi();
	let count = 0;
	registerTillrStatus(pi, {
		env: {},
		intervalMs: 60_000,
		checkExists: () => true,
		fetchStatusline: async () => {
			count++;
			return {
				payload: {
					...SAMPLE_ACTIVE_PAYLOAD,
					running_lanes: count,
				},
			};
		},
	});

	const host = getTillrPiStatusHost();
	assert.ok(host, "host should be registered on globalThis[Symbol.for('tillr.pi-status.v1')]");
	assert.equal(host.version, 1);
	assert.equal(globalThis[Symbol.for("tillr.pi-status.v1")], host);
	assert.equal(host.getSnapshot(), null);

	const received = [];
	const unsub = host.subscribe((snap) => received.push(snap));
	// Misbehaving listener must not break other subscribers.
	const unsubBad = host.subscribe(() => {
		throw new Error("boom");
	});

	const ctx = makeFakeCtx({ cwd: "/repo" });
	pi.handlers.get("session_start")({}, ctx);
	await new Promise((r) => setTimeout(r, 10));

	assert.equal(received.length, 1);
	assert.equal(received[0].cwd, "/repo");
	assert.equal(received[0].storePath, "/repo/.tillr/state.db");
	assert.equal(received[0].payload.running_lanes, 1);
	assert.equal(host.getSnapshot().payload.running_lanes, 1);

	// Immediate subscription receives the latest snapshot synchronously.
	const immediate = [];
	const unsubImm = host.subscribe((snap) => immediate.push(snap), { immediate: true });
	assert.equal(immediate.length, 1);
	assert.equal(immediate[0].payload.running_lanes, 1);
	unsubImm();

	// host.refresh() fetches a fresh snapshot and notifies subscribers.
	const refreshed = await host.refresh();
	assert.equal(refreshed.payload.running_lanes, 2);
	assert.equal(received.length, 2);

	unsub();
	unsubBad();

	// Shutdown clears host from globalThis.
	pi.handlers.get("session_shutdown")({}, ctx);
	assert.equal(getTillrPiStatusHost(), undefined);
});

test("TillrPiStatusHost footer and inspector hooks compose cleanly", async () => {
	const hostTarget = {};
	const pi = makeFakePi();
	registerTillrStatus(pi, {
		env: {},
		hostTarget,
		intervalMs: 60_000,
		checkExists: () => true,
		fetchStatusline: async () => ({ payload: SAMPLE_ACTIVE_PAYLOAD }),
	});
	const host = getTillrPiStatusHost(hostTarget);
	const ctx = makeFakeCtx({ cwd: "/repo" });
	pi.handlers.get("session_start")({}, ctx);
	await new Promise((r) => setTimeout(r, 10));

	// Default rendering works before any hooks.
	assert.match(ctx.renderCurrent(200)[0], /tillr 2\/4 lanes/);

	// Higher-priority footer hook overrides default lines; deferring falls through.
	const unregLow = host.registerFooterHook({
		id: "low",
		priority: 1,
		render: ({ defaultLines }) => [...defaultLines, "extra-line"],
	});
	const unregHigh = host.registerFooterHook({
		id: "high",
		priority: 10,
		render: () => null, // defer
	});
	assert.equal(host.getFooterHooks().length, 2);
	assert.deepEqual(ctx.renderCurrent(200).length, 2);
	assert.equal(ctx.renderCurrent(200)[1], "extra-line");

	// Suppressing the standalone widget with [] works (e.g. combined footer consumer).
	const unregSuppress = host.registerFooterHook({
		id: "suppress",
		priority: 20,
		render: () => [],
	});
	assert.deepEqual(ctx.renderCurrent(200), []);

	unregSuppress();
	unregHigh();
	unregLow();
	assert.equal(host.getFooterHooks().length, 0);
	assert.equal(ctx.renderCurrent(200).length, 1);

	// Inspector hook registration & /tillr-status inspect command.
	const opened = [];
	const unregInspector = host.registerInspectorHook({
		id: "lane-drawer",
		label: "Lane Inspector",
		priority: 5,
		open(inspectCtx) {
			opened.push({ args: inspectCtx.args, lanes: inspectCtx.snapshot.payload.running_lanes });
		},
	});
	assert.equal(host.getInspectorHooks().length, 1);
	const cmd = pi.commands.get("tillr-status");
	await cmd.handler("inspect lane-1", ctx);
	assert.deepEqual(opened, [{ args: "lane-1", lanes: 2 }]);

	unregInspector();
	assert.equal(await host.openInspector("lane-1"), false);

	pi.handlers.get("session_shutdown")({}, ctx);
});

test("exports fetchStatusline and formatStatuslineWidget for external agy footer adapter", async () => {
	const mod = await import("../yolo-packs/tillr/files/extensions/tillr-status.ts");
	assert.equal(typeof mod.fetchStatusline, "function");
	assert.equal(typeof mod.formatStatuslineWidget, "function");
});

const LIVE_LANE = {
	lane: "lane-1",
	item_id: "item-1",
	title: "Live work",
	state: "running",
	elapsed_ms: 268_000,
	turns: 23,
	spent: "$0.04",
	last_activity_ms: 3_000,
	activity: "tool",
	tool: "bash",
	tool_target: "go test ./...",
};

test("formatStatuslineWidget counts elapsed and activity age up from the payload receive time", () => {
	const theme = makeTheme();
	const payload = { ...SAMPLE_ACTIVE_PAYLOAD, lanes: [LIVE_LANE] };
	const at = (nowMs) => formatStatuslineWidget(payload, 300, theme, undefined, { nowMs, receivedAtMs: 1_000 })[1];

	const first = at(1_000);
	assert.match(first, /<dim>4m28s\s*<\/dim>/);
	assert.match(first, /<dim>t23<\/dim>/);
	assert.match(first, /<dim>\$0\.04\s*<\/dim>/);
	assert.match(first, /<success>tool 3s\s*<\/success>/);
	assert.doesNotMatch(first, /bash go test|item-1|running/);
	assert.doesNotMatch(first, /[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏]/u);

	const later = at(6_000);
	assert.match(later, /<dim>4m33s\s*<\/dim>/);
	assert.match(later, /<success>tool 8s\s*<\/success>/);

	assert.match(at(1_000 + 27_000), /<dim>quiet 30s\s*<\/dim>/);
	assert.match(at(1_000 + 57_000), /<warning>quiet 1m00s\s*<\/warning>/);
});

test("formatStatuslineWidget formats elapsed with zero-padded seconds", () => {
	const row = (ms) =>
		formatStatuslineWidget({ ...SAMPLE_ACTIVE_PAYLOAD, lanes: [{ ...LIVE_LANE, elapsed_ms: ms }] }, 300, makeTheme(), undefined, {
			nowMs: 0,
			receivedAtMs: 0,
		})[1];
	assert.match(row(42_000), /<dim>42s\s*<\/dim>/);
	assert.match(row(245_000), /<dim>4m05s\s*<\/dim>/);
	assert.match(row(3_852_000), /<dim>1h04m12s<\/dim>/);
});

test("registerTillrStatus ticks renders each second without refetching and cleans up", async () => {
	const pi = makeFakePi();
	let fetches = 0;
	registerTillrStatus(pi, {
		env: {},
		intervalMs: 60_000,
		checkExists: () => true,
		fetchStatusline: async () => {
			fetches++;
			return { payload: { ...SAMPLE_ACTIVE_PAYLOAD, lanes: [LIVE_LANE] } };
		},
	});
	const ctx = makeFakeCtx();
	pi.handlers.get("session_start")({}, ctx);
	await new Promise((r) => setTimeout(r, 10));
	const before = ctx.renderRequests;
	await new Promise((r) => setTimeout(r, 2_300));
	assert.ok(ctx.renderRequests - before >= 2, `expected >=2 tick renders, got ${ctx.renderRequests - before}`);
	assert.equal(fetches, 1);

	pi.handlers.get("session_shutdown")({}, ctx);
	const after = ctx.renderRequests;
	await new Promise((r) => setTimeout(r, 1_300));
	assert.equal(ctx.renderRequests, after, "tick timer must stop on shutdown");
});

test("formatStatuslineWidget keeps urgent compact summary state before low-value noise", () => {
	const payload = {
		...SAMPLE_ACTIVE_PAYLOAD,
		text: "tillr 2/10 lanes · 1/2 express · charter: git-lean · 202 ready (3 held) · ✗ red 2h (proof 25m abcdef12) · copilot-bedrock-floor (fallback) · cpu 96% · 99% cache · ⚠ 1 alarm",
	};
	const line = formatStatuslineWidget(payload, 100)[0];
	assert.ok(line.startsWith("⚠ 1 alarm · tillr 2/10 lanes · 1/2 express"), line);
	assert.match(line, /202 ready \(3 held\)/);
	assert.match(line, /✗ red 2h \(proof 25m/);
	assert.doesNotMatch(line, /charter:|99% cache|abcdef12/);
	assert.ok(visibleWidth(line) <= 100, line);
	const narrow = formatStatuslineWidget(payload, 36)[0];
	assert.ok(narrow.startsWith("⚠ 1 alarm · tillr 2/10 lanes"), narrow);
	assert.ok(visibleWidth(narrow) <= 36, narrow);
});

test("formatStatuslineWidget aligns lane columns and cleans redundant identifiers and shell prefixes", () => {
	const lines = formatStatuslineWidget({
		...SAMPLE_ACTIVE_PAYLOAD,
		lanes: [
			{
				lane: "lane-1", item_id: "item-request-abcdef", title: "bash cd /workspace/.tillr/lanes/item-request-abcdef && Implement footer",
				seat: "build", elapsed: "1m", turns: 2, spent: "$0.01", state: "running", last_activity_ms: 2_000,
			},
			{
				lane: "lane-22", item_id: "item-request-123456", title: "Verify footer",
				seat: "verify", elapsed: "12m34s", turns: 20, spent: "$12.30", state: "gating", last_activity_ms: 44_000,
			},
		],
	}, 160);
	assert.equal(lines.length, 3);
	assert.equal(lines[1].indexOf("Implement footer"), lines[2].indexOf("Verify footer"));
	assert.doesNotMatch(lines.slice(1).join("\n"), /item-request-|running|gating|bash cd|\.tillr\/lanes/);
	assert.match(lines[1], /active 2s/);
	assert.match(lines[2], /quiet 44s/);
});

test("lane columns keep fixed minimum widths so a single row does not shift at elapsed or activity rollovers", () => {
	const laneAt = (elapsedMs, activityMs) => ({
		lane: "lane-1", item_id: "item-request-abc", title: "Implement footer", seat: "build",
		elapsed_ms: elapsedMs, turns: 2, spent: "$0.04", state: "running", last_activity_ms: activityMs,
	});
	const offsetsAt = (elapsedMs, activityMs) => {
		const line = formatStatuslineWidget(
			{ ...SAMPLE_ACTIVE_PAYLOAD, lanes: [laneAt(elapsedMs, activityMs)] },
			200,
			undefined,
			undefined,
			{ nowMs: 0, receivedAtMs: 0 },
		)[1];
		return { title: line.indexOf("Implement footer"), activity: line.search(/active|quiet/), line };
	};

	// Minimums: seat 7, elapsed 6, turn 3, cost 6, activity 13, plus two-space prefix and five separators.
	const expected = 2 + 7 + 6 + 3 + 6 + 13 + 5;
	assert.equal(offsetsAt(42_000, 2_000).title, expected);
	assert.equal(offsetsAt(42_000, 2_000).activity, expected - 13 - 1);

	for (const elapsedMs of [59_000, 60_000, 599_000, 600_000]) {
		for (const activityMs of [9_000, 10_000, 60_000]) {
			const { title, activity, line } = offsetsAt(elapsedMs, activityMs);
			assert.equal(title, expected, `title offset moved at elapsed ${elapsedMs}ms, activity ${activityMs}ms: ${line}`);
			assert.equal(activity, expected - 14, `activity offset moved at elapsed ${elapsedMs}ms, activity ${activityMs}ms: ${line}`);
		}
	}
});

test("lane columns expand only when a value exceeds its fixed minimum", () => {
	const line = formatStatuslineWidget(
		{
			...SAMPLE_ACTIVE_PAYLOAD,
			lanes: [{ lane: "lane-1", item_id: "item-request-abc", title: "Implement footer", seat: "verifier", elapsed_ms: 42_000, turns: 2, spent: "$0.04", state: "running", last_activity_ms: 2_000 }],
		},
		200,
		undefined,
		undefined,
		{ nowMs: 0, receivedAtMs: 0 },
	)[1];
	// Seat "verifier" is 8 characters, one over its minimum of 7, so only the seat column grows by one.
	assert.equal(line.indexOf("Implement footer"), 2 + 8 + 6 + 3 + 6 + 13 + 5);
});

test("parseStatuslineOutput carries loop_active only when the payload states it", () => {
	const stopped = parseStatuslineOutput(JSON.stringify({ ...SAMPLE_ACTIVE_PAYLOAD, loop_active: false }));
	assert.equal(stopped?.loop_active, false);
	const live = parseStatuslineOutput(JSON.stringify({ ...SAMPLE_ACTIVE_PAYLOAD, loop_active: true }));
	assert.equal(live?.loop_active, true);
	assert.equal(parseStatuslineOutput(JSON.stringify(SAMPLE_ACTIVE_PAYLOAD))?.loop_active, undefined);
});

test("a stopped loop with active workers never looks healthy and always shows LOOP STOPPED", () => {
	const stoppedWithWorkers = {
		...SAMPLE_ACTIVE_PAYLOAD,
		text: "tillr 2/4 lanes",
		running_lanes: 2,
		target_lanes: 4,
		queued: 0,
		blocked: 0,
		alarms: 0,
		loop_active: false,
		lanes: [],
	};
	const lines = formatStatuslineWidget(stoppedWithWorkers, 200, makeTheme());
	assert.equal(lines.length, 1);
	assert.match(lines[0], /<error>⚠ LOOP STOPPED<\/error>/);
	assert.match(lines[0], /<warning>2\/4 lanes<\/warning>/);
	assert.doesNotMatch(lines[0], /<success>/, "a stopped loop must not render any success-colored segment");
	assert.ok(lines[0].indexOf("LOOP STOPPED") < lines[0].indexOf("2/4 lanes"), "LOOP STOPPED leads the line");
});

test("LOOP STOPPED survives a narrow width because it leads the summary line", () => {
	const lines = formatStatuslineWidget(
		{ ...SAMPLE_ACTIVE_PAYLOAD, text: "tillr 2/4 lanes · keeper dead (pid 1)", loop_active: false },
		24,
	);
	assert.ok(lines[0].startsWith("⚠ LOOP STOPPED"), `got ${JSON.stringify(lines[0])}`);
});

test("LOOP STOPPED is added when the text omits it and never duplicated when it is present", () => {
	const omitted = formatStatuslineWidget(
		{ ...SAMPLE_ACTIVE_PAYLOAD, text: "keeper dead (pid 1) · tillr 1/2 lanes", loop_active: false, lanes: [] },
		200,
		makeTheme(),
	);
	assert.match(omitted[0], /<error>⚠ LOOP STOPPED<\/error>/);

	const present = formatStatuslineWidget(
		{ ...SAMPLE_ACTIVE_PAYLOAD, text: "⚠ LOOP STOPPED · tillr 2/4 lanes", loop_active: false, lanes: [] },
		200,
		makeTheme(),
	);
	assert.equal(present[0].split("LOOP STOPPED").length - 1, 1);
});

test("a live loop, or a payload that does not state loop_active, never shows LOOP STOPPED", () => {
	const live = formatStatuslineWidget({ ...SAMPLE_ACTIVE_PAYLOAD, loop_active: true, lanes: [] }, 200, makeTheme());
	assert.doesNotMatch(live[0], /LOOP STOPPED/);
	assert.match(live[0], /<success>2\/4 lanes<\/success>/);

	const legacy = formatStatuslineWidget({ ...SAMPLE_ACTIVE_PAYLOAD, lanes: [] }, 200, makeTheme());
	assert.doesNotMatch(legacy[0], /LOOP STOPPED/);
});


test("parseStatuslineOutput preserves optional examining occupancy and age fields", () => {
	const payload = {
		...SAMPLE_ACTIVE_PAYLOAD,
		examining_lanes: 3,
		occupied_lanes: 4,
		max_examining_age_ms: LONG_GATE_AFTER_MS,
	};
	assert.deepEqual(parseStatuslineOutput(JSON.stringify(payload)), payload);
	assert.deepEqual(parseStatuslineOutput(JSON.stringify(SAMPLE_ACTIVE_PAYLOAD)), SAMPLE_ACTIVE_PAYLOAD);
	for (const key of ["examining_lanes", "occupied_lanes", "max_examining_age_ms"]) {
		assert.equal(parseStatuslineOutput(JSON.stringify({ ...payload, [key]: 0 }))[key], 0);
		assert.equal(parseStatuslineOutput(JSON.stringify({ ...payload, [key]: "invalid" }))[key], undefined);
	}
});

test("formatStatuslineWidget renders occupied summary and only adds missing gating count", () => {
	const payload = {
		...SAMPLE_ACTIVE_PAYLOAD,
		text: "tillr 4/5 lanes (3 gating)",
		running_lanes: 1,
		examining_lanes: 3,
		occupied_lanes: 4,
	};
	const [line] = formatStatuslineWidget(payload, 400, makeTheme());
	assert.match(line, /4\/5 lanes \(3 gating\)/);
	assert.equal(line.match(/3 gating/g)?.length, 1);
	const [fallback] = formatStatuslineWidget({ ...payload, text: "tillr 4/5 lanes" }, 400, makeTheme());
	assert.match(fallback, /<warning>3 gating<\/warning>/);
	const [gateOnly] = formatStatuslineWidget({ ...payload, running_lanes: 0 }, 400);
	assert.match(gateOnly, /3 gating/);
});

test("formatStatuslineWidget surfaces gate age at the exact threshold and live ticks without duplication", () => {
	assert.equal(LONG_GATE_AFTER_MS, 300_000);
	const payload = {
		...SAMPLE_ACTIVE_PAYLOAD,
		text: "tillr 1/5 lanes (1 gating)",
		running_lanes: 0,
		examining_lanes: 1,
		occupied_lanes: 1,
		max_examining_age_ms: LONG_GATE_AFTER_MS - 1_000,
	};
	assert.doesNotMatch(formatStatuslineWidget(payload, 400)[0], /gate age/);
	const live = { receivedAtMs: 1_000, nowMs: 2_000 };
	assert.match(formatStatuslineWidget(payload, 400, makeTheme(), undefined, live)[0], /<warning>gate age 5m00s<\/warning>/);
	const withAge = { ...payload, text: `${payload.text} · gate age 5m`, max_examining_age_ms: LONG_GATE_AFTER_MS };
	const [line] = formatStatuslineWidget(withAge, 400, makeTheme(), undefined, live);
	assert.match(line, /<warning>gate age 5m01s<\/warning>/);
	assert.equal(line.match(/gate age/g)?.length, 1);
	assert.match(formatStatuslineWidget(withAge, 400, makeTheme())[0], /<warning>gate age 5m00s<\/warning>/);
});

test("formatStatuslineWidget falls back to oldest examining row but prefers aggregate age", () => {
	const payload = {
		...SAMPLE_ACTIVE_PAYLOAD,
		text: "tillr 3/5 lanes (2 gating)",
		examining_lanes: 2,
		lanes: [
			{ lane: "a", item_id: "a", title: "A", state: "gating", elapsed_ms: 300_000 },
			{ lane: "b", item_id: "b", title: "B", state: "examining", elapsed_ms: 360_000 },
			{ lane: "c", item_id: "c", title: "C", state: "running", elapsed_ms: 900_000 },
		],
	};
	assert.match(formatStatuslineWidget(payload, 400)[0], /gate age 6m00s/);
	assert.match(formatStatuslineWidget(payload, 400, undefined, undefined, { receivedAtMs: 0, nowMs: 2_000 })[0], /gate age 6m02s/);
	assert.match(formatStatuslineWidget({ ...payload, max_examining_age_ms: 420_000 }, 400)[0], /gate age 7m00s/);
	assert.doesNotMatch(formatStatuslineWidget({ ...payload, max_examining_age_ms: 0 }, 400)[0], /gate age/);
});

test("formatStatuslineWidget highlights gating and examining seats and long gate row ages", () => {
	for (const state of ["gating", "examining", "running"]) {
		const payload = {
			...SAMPLE_ACTIVE_PAYLOAD,
			lanes: [{ lane: "a", item_id: "a", title: "A", seat: "verify", state, elapsed_ms: LONG_GATE_AFTER_MS - 1_000 }],
		};
		const [, before] = formatStatuslineWidget(payload, 400, makeTheme());
		assert.match(before, /<dim>4m59s\s*<\/dim>/);
		const [, after] = formatStatuslineWidget(payload, 400, makeTheme(), undefined, { receivedAtMs: 1_000, nowMs: 2_000 });
		const color = state === "running" ? "dim" : "warning";
		assert.match(after, new RegExp(`<${color}>5m00s\\s*</${color}>`));
		const seatColor = state === "running" ? "accent" : "warning";
		assert.match(after, new RegExp(`<${seatColor}>verify\\s*</${seatColor}>`));
	}
});

test("formatStatuslineWidget does not fabricate gate age when clocks are unknown", () => {
	const payload = {
		...SAMPLE_ACTIVE_PAYLOAD,
		examining_lanes: 1,
		lanes: [{ lane: "a", item_id: "a", title: "A", state: "examining" }],
	};
	assert.doesNotMatch(formatStatuslineWidget(payload, 400, undefined, undefined, { receivedAtMs: 0, nowMs: 900_000 })[0], /gate age/);
	const [line] = formatStatuslineWidget({ ...payload, text: "tillr 1/5 lanes · gate 1s · gate age 5m" }, 400, makeTheme());
	assert.match(line, /<warning>gate age 5m<\/warning>/);
	assert.doesNotMatch(line, /gate 1s/);
});
