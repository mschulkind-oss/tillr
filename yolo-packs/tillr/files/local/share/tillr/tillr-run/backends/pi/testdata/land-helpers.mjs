import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { cpSync, mkdtempSync, mkdirSync, rmSync, writeFileSync, existsSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { executeLand } from '../land.ts';

export const adapter = fileURLToPath(new URL('../', import.meta.url));
const tillrRunDir = fileURLToPath(new URL('../../../', import.meta.url));
let builtRunDir;
let builtRunBin;
let templateRepoDir;
let templateBaseSHA;

export function copyTemplateRepo(cwd) {
  if (!templateRepoDir) {
    templateRepoDir = mkdtempSync(join(tmpdir(), 'land-tmpl-'));
    const git = (...args) => execFileSync('git', args, { cwd: templateRepoDir, encoding: 'utf8' }).trim();
    git('init', '-q');
    writeFileSync(join(templateRepoDir, 'in'), 'base');
    git('add', 'in');
    git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'test');
    templateBaseSHA = git('rev-parse', 'HEAD');
  }
  cpSync(templateRepoDir, cwd, { recursive: true });
  return templateBaseSHA;
}

export function tillrRunBin() {
  if (!builtRunBin) {
    if (process.env.TILLR_RUN_BIN) {
      builtRunBin = process.env.TILLR_RUN_BIN;
      return builtRunBin;
    }
    const scratchBase = process.env.YOLO_DURABLE_DIR || tmpdir();
    mkdirSync(scratchBase, { recursive: true });
    // One directory per tillr-run source tree, reused by every invocation under this temp root:
    // repeated, cancelled or killed runs rebuild into it instead of leaving a new directory each time.
    const key = createHash('sha256').update(tillrRunDir).digest('hex').slice(0, 16);
    builtRunDir = join(scratchBase, `tillr-run-bin-${key}`);
    mkdirSync(builtRunDir, { recursive: true });
    builtRunBin = join(builtRunDir, 'tillr-run');
    execFileSync('go', ['build', '-o', builtRunBin, '.'], { cwd: tillrRunDir, stdio: 'inherit' });
    process.env.TILLR_RUN_BIN = builtRunBin;
  }
  return builtRunBin;
}

export function cleanupTillrRunBin() {
  if (templateRepoDir) {
    rmSync(templateRepoDir, { recursive: true, force: true });
    templateRepoDir = undefined;
    templateBaseSHA = undefined;
  }
}

export function landFixture(t) {
  const dir = mkdtempSync(join(tmpdir(), 'land-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const cwd = join(dir, 'repo');
  mkdirSync(cwd);
  const git = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8' }).trim();
  const commit = () => git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'test');
  const put = (name, data) => writeFileSync(join(dir, name), data);
  const state = (value) => put('landing-state.json', JSON.stringify(value));
  const base = copyTemplateRepo(cwd);
  const forbidden = () => { throw new Error('unexpected wake query'); };
  const land = (id = 'call', wakes = () => [], answered, transcript = '/actual/session.jsonl') => executeLand(id, cwd, dir, base, wakes, answered, transcript);
  const offer = join(dir, 'landing-offer.json');
  const refuses = (attempt, reason) => {
    assert.throws(attempt, reason);
    assert.equal(existsSync(offer), false, 'a rejected call must not write an offer');
  };
  const change = () => { put('repo/in', 'change'); git('add', 'in'); commit(); return git('rev-parse', 'HEAD'); };
  return { dir, put, state, cwd, git, base, forbidden, land, offer, refuses, change };
}

export const settle = (execution) => execution.then((result) => ({ kind: 'result', result }), (error) => ({ kind: 'failed', error }));
