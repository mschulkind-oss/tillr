#!/usr/bin/env node
// Pi extension and CLI wrapper (`pi-tillr-audit`) enforcing composable audit loop
// mechanical checkpoints via `tillr-audit verify --json`.
//
// As a Pi extension: hooks `agent_end` and blocks turn completion whenever
// `TILLR_AUDIT_CYCLE` is bound to the session and has unsatisfied checkpoints.
//
// As a CLI wrapper: `node pi-tillr-audit.mjs --check [--store <path>] [--cycle <id>] [--bin <path>]`
// Exits 0 when no cycle is bound or all checkpoints pass; exits 2 with structured
// block JSON on stdout when mechanical checkpoints are unsatisfied.

import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import path from "node:path";

/**
 * Invoke `tillr-audit verify --json` and return a structured gate decision.
 *
 * @param {object} [opts]
 * @param {string} [opts.cycleId]
 * @param {string} [opts.storePath]
 * @param {string} [opts.auditBin]
 * @param {string} [opts.cwd]
 * @returns {{ block: boolean, exitCode: number, decision: string, hook: string, cycle_id: string, loop_id?: string, state?: string, reason: string, failures: Array<object>, raw?: object }}
 */
export function verifyAuditCycle(opts = {}) {
  const cycleId = (opts.cycleId ?? process.env.TILLR_AUDIT_CYCLE ?? "").trim();
  const storePath = (opts.storePath ?? process.env.TILLR_AUDIT_STORE ?? ".tillr/state.db").trim();
  const auditBin = (opts.auditBin ?? process.env.TILLR_AUDIT_BIN ?? "tillr-audit").trim();
  const cwd = opts.cwd ?? process.cwd();

  if (!cycleId) {
    return {
      block: false,
      exitCode: 0,
      decision: "allow",
      hook: "pi-tillr-audit",
      cycle_id: "",
      reason: "no active TILLR_AUDIT_CYCLE bound to session",
      failures: [],
    };
  }

  const proc = spawnSync(
    auditBin,
    ["verify", "--store", storePath, "--cycle", cycleId, "--json"],
    { cwd, encoding: "utf8" },
  );

  const stdout = (proc.stdout ?? "").trim();
  const stderr = (proc.stderr ?? "").trim();

  if (proc.error) {
    return {
      block: true,
      exitCode: 2,
      decision: "block",
      hook: "pi-tillr-audit",
      cycle_id: cycleId,
      reason: `failed to invoke ${auditBin}: ${proc.error.message}`,
      failures: [
        {
          id: "verifier.exec",
          kind: "verifier",
          reason: proc.error.message,
          hint: "ensure tillr-audit is on PATH or set TILLR_AUDIT_BIN",
        },
      ],
    };
  }

  let parsed = null;
  if (stdout) {
    try {
      parsed = JSON.parse(stdout);
    } catch {
      parsed = null;
    }
  }

  if (proc.status === 0 && parsed && parsed.ok === true) {
    return {
      block: false,
      exitCode: 0,
      decision: "allow",
      hook: "pi-tillr-audit",
      cycle_id: parsed.cycle_id ?? cycleId,
      loop_id: parsed.loop_id ?? "",
      state: parsed.state ?? "verified",
      reason: "all mechanical checkpoints satisfied",
      failures: [],
      raw: parsed,
    };
  }

  const failures = Array.isArray(parsed?.failures) ? parsed.failures : [];
  const loopId = parsed?.loop_id ?? "";
  const state = parsed?.state ?? "open";
  const failedIDs = failures.map((f) => f.id).filter(Boolean);

  let reason;
  if (failures.length > 0) {
    reason = `audit cycle ${cycleId}${loopId ? ` (${loopId})` : ""} has ${failures.length} unsatisfied checkpoint(s): ${failedIDs.join(", ")}`;
  } else {
    reason = stderr || stdout || `tillr-audit verify exited with status ${proc.status}`;
  }

  return {
    block: true,
    exitCode: 2,
    decision: "block",
    hook: "pi-tillr-audit",
    cycle_id: parsed?.cycle_id ?? cycleId,
    loop_id: loopId,
    state,
    reason,
    failures,
    raw: parsed ?? undefined,
  };
}

/**
 * Pi extension factory. Hooks `agent_end` to refuse closing a turn while an
 * active audit cycle has unmet mechanical checkpoints.
 */
export function createPiTillrAuditExtension(defaults = {}) {
  return function piTillrAudit(pi) {
    if (!pi || typeof pi.on !== "function") {
      return;
    }
    pi.on("agent_end", (_event, ctx) => {
      const verdict = verifyAuditCycle({
        cycleId: defaults.cycleId,
        storePath: defaults.storePath,
        auditBin: defaults.auditBin,
        cwd: ctx?.cwd ?? defaults.cwd,
      });
      if (!verdict.block) {
        return { block: false };
      }
      if (ctx?.ui && typeof ctx.ui.notify === "function") {
        ctx.ui.notify(verdict.reason, "warning");
      }
      return {
        block: true,
        decision: "block",
        reason: verdict.reason,
        cycle_id: verdict.cycle_id,
        loop_id: verdict.loop_id,
        failures: verdict.failures,
      };
    });
  };
}

export default createPiTillrAuditExtension();

function parseCLIArgs(argv) {
  const opts = { check: false };
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--check") {
      opts.check = true;
    } else if (arg === "--store" && i + 1 < argv.length) {
      opts.storePath = argv[++i];
    } else if (arg === "--cycle" && i + 1 < argv.length) {
      opts.cycleId = argv[++i];
    } else if (arg === "--bin" && i + 1 < argv.length) {
      opts.auditBin = argv[++i];
    } else if (arg === "-h" || arg === "--help") {
      opts.help = true;
    }
  }
  return opts;
}

const isMain =
  process.argv[1] &&
  path.resolve(process.argv[1]) === path.resolve(fileURLToPath(import.meta.url));

if (isMain) {
  const opts = parseCLIArgs(process.argv.slice(2));
  if (opts.help) {
    process.stdout.write(
      "usage: pi-tillr-audit.mjs --check [--store <path>] [--cycle <id>] [--bin <path>]\n",
    );
    process.exit(0);
  }
  const verdict = verifyAuditCycle(opts);
  process.stdout.write(JSON.stringify(verdict, null, 2) + "\n");
  if (verdict.block) {
    process.stderr.write(`pi-tillr-audit: ${verdict.reason}\n`);
  }
  process.exit(verdict.exitCode);
}
