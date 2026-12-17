import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { OBSTACLE_OPTIONAL, OBSTACLE_REQUIRED } from "../keep-going.ts";
import { validateObstacleArgs } from "../obstacle.ts";

// The one closed set the pi obstacle tool must accept and refuse is the shared obstacle contract
// (tillr-run contract obstacle/fields.txt): the claude tool enum is pinned to it by its Go test, and
// the settle parser's kinds (tillr-drain names/obstacle-kinds.txt) are pinned to it by tillr-drain's
// parity test. Reading only this module's contract keeps the test inside the lane's confinement.
const contract = new URL("../../../../", import.meta.url);
const fieldLines = readFileSync(new URL("tillr-run/contract/obstacle/fields.txt", contract), "utf8").split("\n").filter((line) => line && !line.startsWith("#"));
const settleKinds = fieldLines.map((line) => line.split(": ")[0]);

test("the pi obstacle tool accepts exactly the settle parser's kinds", () => {
	assert.deepEqual(Object.keys(OBSTACLE_REQUIRED).sort(), [...settleKinds].sort());
});

test("the pi obstacle tool's fields match the shared obstacle contract", () => {
	const fromContract = {};
	for (const line of fieldLines) {
		const [kind, rest] = line.split(": ");
		const [required, optional = ""] = rest.split("; ");
		fromContract[kind] = { required: required.split(" ").filter(Boolean), optional: optional.split(" ").filter(Boolean) };
	}
	assert.deepEqual(Object.keys(fromContract).sort(), [...settleKinds].sort());
	for (const kind of settleKinds) {
		assert.deepEqual(OBSTACLE_REQUIRED[kind], fromContract[kind].required, kind);
		assert.deepEqual(OBSTACLE_OPTIONAL[kind] ?? [], fromContract[kind].optional, kind);
	}
});

test("the pi obstacle tool rejects unknown kinds at call time, naming the settle kinds", () => {
	const expected = `expected one of ${[...settleKinds].sort().join(", ")}.`;
	for (const kind of ["delivery", "fence", "time"]) {
		assert.throws(() => validateObstacleArgs({ kind, fork: "pi", evidence: "e" }), (error) => error.message.startsWith(`Invalid obstacle kind "${kind}"`) && error.message.endsWith(expected));
	}
});
