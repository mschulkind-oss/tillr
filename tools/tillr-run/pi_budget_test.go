package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestPiMaxTurnsExtensionBehavior(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available")
	}
	extPath, err := filepath.Abs(filepath.Join("backends", "pi", "max-turns.ts"))
	if err != nil {
		t.Fatal(err)
	}
	durable := t.TempDir()
	script := `
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import maxTurnsExt, { parseMaxTurns } from ` + strconv.Quote(extPath) + `;

assert.equal(parseMaxTurns(undefined), 0);
assert.equal(parseMaxTurns(""), 0);
assert.equal(parseMaxTurns("0"), 0);
assert.equal(parseMaxTurns("-5"), 0);
assert.equal(parseMaxTurns("abc"), 0);
assert.equal(parseMaxTurns("20"), 20);
assert.equal(parseMaxTurns("45"), 45);

process.env.TILLR_MAX_TURNS = "2";
process.env.YOLO_DURABLE_DIR = ` + "`" + durable + "`" + `;

const handlers = new Map();
const pi = { on(ev, fn) { handlers.set(ev, fn); } };
maxTurnsExt(pi);

let aborted = 0;
const ctx = { abort() { aborted += 1; } };

assert.equal(handlers.get("tool_call")(), undefined);
assert.equal(handlers.get("turn_end")({}, ctx), undefined);
assert.equal(aborted, 0);
assert.equal(handlers.get("tool_call")(), undefined);

assert.equal(handlers.get("turn_end")({}, ctx), undefined);
assert.equal(aborted, 1);
const blocked = handlers.get("tool_call")();
assert.equal(blocked.block, true);
assert.match(blocked.reason, /TILLR_MAX_TURNS=2/);

const ending = JSON.parse(readFileSync(join(` + "`" + durable + "`" + `, "ending.json"), "utf8"));
assert.equal(ending.cause, "budget-exhausted");
`
	cmd := exec.Command("node", "--input-type=module", "-e", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node max-turns.ts check failed: %v\n%s", err, out)
	}
}

func TestPiMaxTurnsWrapUpReminder(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available")
	}
	extPath, err := filepath.Abs(filepath.Join("backends", "pi", "max-turns.ts"))
	if err != nil {
		t.Fatal(err)
	}
	durable := t.TempDir()
	script := `
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import maxTurnsExt from ` + strconv.Quote(extPath) + `;

process.env.TILLR_MAX_TURNS = "5";
process.env.YOLO_DURABLE_DIR = ` + "`" + durable + "`" + `;

const handlers = new Map();
const pi = { on(ev, fn) { handlers.set(ev, fn); } };
maxTurnsExt(pi);

let aborted = 0;
const ctx = { abort() { aborted += 1; } };

// Turn 1: below warning threshold (5 - 3 = 2)
assert.equal(handlers.get("turn_end")({ outcome: "completed" }, ctx), undefined);
assert.equal(aborted, 0);

// Turn 2: 3 turns remain -> emit single wrap-up reminder, preserving prior entries
const existingEntry = { type: "custom", customType: "prior", data: {} };
const warnRes = handlers.get("turn_end")({ outcome: "completed", entries: [existingEntry] }, ctx);
assert.ok(warnRes && Array.isArray(warnRes.entries));
assert.equal(warnRes.entries.length, 2);
assert.deepEqual(warnRes.entries[0], existingEntry);
assert.equal(warnRes.entries[1].type, "custom_message");
assert.equal(warnRes.entries[1].customType, "tillr-turn-budget-warning");
assert.match(warnRes.entries[1].content, /3 turns remain before TILLR_MAX_TURNS=5/);
assert.equal(warnRes.continue, undefined);
assert.equal(aborted, 0);
assert.equal(handlers.get("tool_call")(), undefined);

// Turns 3 and 4: no duplicate reminder, still not aborted
assert.equal(handlers.get("turn_end")({ outcome: "completed" }, ctx), undefined);
assert.equal(handlers.get("turn_end")({ outcome: "completed" }, ctx), undefined);
assert.equal(aborted, 0);
assert.equal(handlers.get("tool_call")(), undefined);

// Turn 5: hard cap aborts and records budget-exhausted
assert.equal(handlers.get("turn_end")({ outcome: "completed" }, ctx), undefined);
assert.equal(aborted, 1);
const blocked = handlers.get("tool_call")();
assert.equal(blocked.block, true);
assert.match(blocked.reason, /TILLR_MAX_TURNS=5/);

const ending = JSON.parse(readFileSync(join(` + "`" + durable + "`" + `, "ending.json"), "utf8"));
assert.equal(ending.cause, "budget-exhausted");
assert.match(ending.detail, /TILLR_MAX_TURNS=5/);
`
	cmd := exec.Command("node", "--input-type=module", "-e", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node max-turns.ts wrap-up check failed: %v\n%s", err, out)
	}
}

func TestRunPiLoadsMaxTurnsExtensionOnlyWhenPositive(t *testing.T) {
	t.Parallel()
	runPi, err := filepath.Abs(filepath.Join("backends", "pi", "run-pi"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(runPi)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "max-turns.ts") || !strings.Contains(string(raw), "TILLR_MAX_TURNS") {
		t.Fatalf("run-pi missing TILLR_MAX_TURNS -> max-turns.ts wiring")
	}
}
