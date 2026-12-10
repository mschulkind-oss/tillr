import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";
import test from "node:test";

import {
	WIDGET_KEY,
	formatStatuslineWidget,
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

test("formatStatuslineWidget formats active, idle, paused, and stale states with theming", () => {
	const theme = makeTheme();
	const activeLines = formatStatuslineWidget(SAMPLE_ACTIVE_PAYLOAD, 400, theme);
	assert.equal(activeLines.length, 1);
	assert.match(activeLines[0], /<accent>tillr<\/accent> <success>2\/4 lanes<\/success>/);
	assert.match(activeLines[0], /<warning>1 blocked<\/warning>/);
	assert.match(activeLines[0], /<success>green 4m<\/success>/);
	assert.match(activeLines[0], /<error>⚠ 1 alarm<\/error>/);
	assert.match(activeLines[0], /gp 75%/);
	assert.match(activeLines[0], /gate 1\.4s/);

	const idleLines = formatStatuslineWidget(
		{
			...SAMPLE_ACTIVE_PAYLOAD,
			text: "tillr idle · 2 queued",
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
	assert.match(idleLines[0], /<accent>tillr<\/accent> <dim>idle<\/dim>/);
	assert.doesNotMatch(idleLines[0], /gp /);

	const staleLines = formatStatuslineWidget(SAMPLE_ACTIVE_PAYLOAD, 200, undefined, {
		status: "slow_probe",
		consecutiveFailures: 2,
	});
	assert.match(staleLines[0], /stale/);
});

test("truncateToWidth respects visible terminal width and closes ANSI sequences", () => {
	const colored = "\x1b[32mtillr 2/4 lanes · 3 queued\x1b[0m";
	const truncated = truncateToWidth(colored, 10);
	assert.equal(visibleWidth(truncated), 10);
	assert.ok(truncated.endsWith("\x1b[0m"));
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
