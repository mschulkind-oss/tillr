import assert from 'node:assert/strict';
import { execFileSync, spawn, spawnSync } from 'node:child_process';
import { mkdtempSync, mkdirSync, readdirSync, readFileSync, rmSync, unlinkSync, writeFileSync, existsSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import test from 'node:test';
import landTool, { executeLand } from '../land.ts';
import noChangeTool, { executeNoChange } from '../no_change.ts';
import obstacleTool, { executeObstacle } from '../obstacle.ts';
import rebaseTrunkTool, { checkTurnGapTrunkGreen, executeRebaseTrunk } from '../rebase_trunk.ts';
import surfaceWorkTool, { executeSurfaceWork } from '../surface_work.ts';
import { awaitEndingCall } from '../ending-call.ts';
import keepGoing, { queryOwedWakesAsync } from '../keep-going.ts';
import { adapter, tillrRunBin, cleanupTillrRunBin, landFixture, settle } from './land-helpers.mjs';

test.before(() => {
  tillrRunBin();
});

test.after(() => {
  cleanupTillrRunBin();
});

test('land rejects invalid offers', (t) => {
  const { put, state, cwd, git, forbidden, land, refuses, change } = landFixture(t);
  refuses(() => land('call', forbidden), /no commit/);
  const head = change();
  put('repo/in', 'staged'); git('add', 'in'); put('repo/new', 'untracked');
  refuses(() => land(), /in\nnew/);
  git('reset', '--hard', 'HEAD'); rmSync(join(cwd, 'new'));
  state({ refused: [{ commit: head, answer: 'gate evidence' }] });
  refuses(() => land(), /new commit is required[\s\S]*gate evidence/);
  state({ open: [{ call_id: 'other' }] });
  refuses(() => land(), /open: other/);
  assert.equal(land('other', forbidden).park, true);
  state({});
  refuses(() => land('call', () => ['task-1']), /task-1/);
  refuses(() => land('call', () => { throw new Error('journal unknown'); }), /journal unknown/);
});

test('a landing answer left by a prior session does not block a new land offer', (t) => {
  const { put, state, land, offer, base, change } = landFixture(t);
  const commit = change();
  state({});
  put('landing-answer.json', JSON.stringify({ call_id: 'old', kind: 'refused', text: 'stale' }));
  assert.equal(land('new').park, true);
  assert.deepEqual(JSON.parse(readFileSync(offer)), { call_id: 'new', commit, base, transcript: '/actual/session.jsonl' });
});

test('land ignores old report-only refusals but honors content refusals', (t) => {
  const { land, offer, state, change, refuses, base } = landFixture(t);
  const commit = change();
  const report = { commit, summary: 'old summary', answer: 'Criterion c2 (report): missing results', report_only: true };
  const content = { commit, answer: 'Criterion c1 (content): missing test' };
  state({ refused: [report, content] });
  refuses(() => land('next'), /new commit is required[\s\S]*c1 \(content\)/);
  state({ refused: [report] });
  assert.equal(land('next').park, true);
  assert.deepEqual(JSON.parse(readFileSync(offer)), { call_id: 'next', commit, base, transcript: '/actual/session.jsonl' });
});

test('killed before the offer exists: replay writes the offer and parks', (t) => {
  const { put, land, offer, base, change } = landFixture(t);
  const head = change();
  put('repo/outside', 'uncommitted work');
  assert.throws(() => land(), /uncommitted paths[\s\S]*outside/);
  rmSync(join(offer, '..', 'repo', 'outside'));
  assert.equal(land().park, true);
  assert.deepEqual(JSON.parse(readFileSync(offer)), { call_id: 'call', commit: head, base, transcript: '/actual/session.jsonl' });
});

test('session opened with no answer yet: land parks again', (t) => {
  const { land, forbidden, change } = landFixture(t);
  change();
  assert.equal(land().park, true);
  assert.equal(land('call', forbidden).park, true);
  const second = land('other');
  assert.equal(second.isError, false);
  assert.equal(second.details.already_accepted, true);
  assert.equal(second.details.call_id, 'call');
  assert.match(second.content[0].text, /already accepted/);
});

test('process dies before saving the result: replay returns the same answer', (t) => {
  const { land, forbidden, offer, state, put, change } = landFixture(t);
  change();
  const answer = { call_id: 'call', kind: 'refused', stage: 'gate', text: 'run tests' };
  put('landing-answer.json', JSON.stringify(answer));
  state({ open: [{ call_id: 'call' }] });
  const expected = { content: [{ type: 'text', text: answer.text }], details: answer, isError: true };
  assert.deepEqual(land('call', forbidden), expected);
  assert.deepEqual(land('call', forbidden), expected);
  assert.equal(existsSync(offer), false);
  assert.equal(land('next', () => [], id => id === 'call', '/session/file.jsonl').park, true);
  assert.equal(JSON.parse(readFileSync(offer)).transcript, '/session/file.jsonl');
});

// Pi's agent loop settles a tool call with `execution.then(...)` on whatever execute returned,
// so a plain object comes back as "execution.then is not a function" after the offer is
// already on disk. Drive the registered tools through that same settlement.

test('registered land and obstacle settle through pi as promises, parking and refusing', async (t) => {
  const { cwd, base, change, offer } = landFixture(t);
  const dir = join(cwd, '..');
  const old = { ...process.env };
  t.after(() => { process.env = old; });
  writeFileSync(join(dir, 'tillr-run'), '#!/bin/sh\nprintf "[]\\n"\n', { mode: 0o700 });
  Object.assign(process.env, { YOLO_DURABLE_DIR: dir, TILLR_GOAL_BASE: base, BOARD_DRAIN_BRIEF: join(dir, 'brief.md'), TILLR_RUN_BIN: join(dir, 'tillr-run') });
  const ctx = { cwd, sessionManager: { getSessionFile: () => '/actual/session.jsonl', getBranch: () => [] } };
  const tools = {};
  landTool({ on() {}, registerTool: value => { tools.land = value; } });
  obstacleTool({ on() {}, registerTool: value => { tools.obstacle = value; } });
  let settled = await settle(tools.land.execute('call', {}, undefined, undefined, ctx));
  assert.equal(settled.kind, 'failed');
  assert.match(settled.error.message, /no commit/);
  change();
  settled = await settle(tools.land.execute('call', {}, undefined, undefined, ctx));
  assert.equal(settled.kind, 'result');
  assert.equal(settled.result.park, true);
  rmSync(offer);
  settled = await settle(tools.obstacle.execute('call', { kind: 'owner', question: 'which?' }, undefined, undefined, ctx));
  assert.equal(settled.kind, 'result');
  assert.equal(settled.result.park, true);
  delete process.env.TILLR_GOAL_BASE;
  settled = await settle(tools.obstacle.execute('call', { kind: 'owner', question: 'which?' }, undefined, undefined, ctx));
  assert.equal(settled.kind, 'failed');
});

test('a second land call after an accepted one is answered as already accepted', async (t) => {
  const { cwd, base, change, offer } = landFixture(t);
  const dir = join(cwd, '..');
  const old = { ...process.env };
  t.after(() => { process.env = old; });
  writeFileSync(join(dir, 'tillr-run'), '#!/bin/sh\nprintf "[]\\n"\n', { mode: 0o700 });
  Object.assign(process.env, { YOLO_DURABLE_DIR: dir, TILLR_GOAL_BASE: base, BOARD_DRAIN_BRIEF: join(dir, 'brief.md'), TILLR_RUN_BIN: join(dir, 'tillr-run') });
  const ctx = { cwd, sessionManager: { getSessionFile: () => '/actual/session.jsonl', getBranch: () => [] } };
  const tools = {};
  landTool({ on() {}, registerTool: value => { tools.land = value; } });
  const commit = change();
  const first = await settle(tools.land.execute('call-1', {}, undefined, undefined, ctx));
  assert.equal(first.kind, 'result');
  assert.equal(first.result.park, true);
  const second = await settle(tools.land.execute('call-2', {}, undefined, undefined, ctx));
  assert.equal(second.kind, 'result');
  assert.equal(second.result.park, undefined);
  assert.equal(second.result.isError, false);
  assert.deepEqual(second.result.details, { already_accepted: true, call_id: 'call-1' });
  assert.match(second.result.content[0].text, /call-1.*already accepted/);
  assert.equal(JSON.parse(readFileSync(offer)).call_id, 'call-1');
  assert.equal(JSON.parse(readFileSync(offer)).commit, commit);
});

test('call-blocks waits for matching answer or settlement for all ending tools', async (t) => {
  const old = { ...process.env };
  t.after(() => { process.env = old; });
  process.env.TILLR_ENDING_CAPABILITY = 'call-blocks';

  const cases = [
    ['land', landTool, () => ({}), true],
    ['obstacle', obstacleTool, () => ({ kind: 'owner', question: 'which?' }), false],
    ['no_change', noChangeTool, () => ({ cause: 'reproduced', evidence: 'verified', why_no_change: 'nothing to modify' }), false],
    ['surface_work', surfaceWorkTool, () => ({ mode: 'continue', title: 'outside issue', words: 'A separate issue needs attention.' }), false],
  ];
  for (const [name, register, args, needsCommit] of cases) {
    for (const terminal of ['surfaced', 'refused', 'settled']) {
      await t.test(`${name} ${terminal}`, async (t) => {
        const { cwd, base, change } = landFixture(t);
        const durable = join(cwd, '..');
        const prior = { ...process.env };
        t.after(() => { process.env = prior; });
        writeFileSync(join(durable, 'tillr-run'), '#!/bin/sh\nprintf "[]\\n"\n', { mode: 0o700 });
        Object.assign(process.env, { YOLO_DURABLE_DIR: durable, TILLR_GOAL_BASE: base, BOARD_DRAIN_BRIEF: join(durable, 'brief.md'), TILLR_RUN_BIN: join(durable, 'tillr-run') });
        if (needsCommit) change();
        const tools = {};
        register({ on() {}, registerTool: value => { tools[value.name] = value; } });
        const ctx = { cwd, sessionManager: { getSessionFile: () => '/actual/session.jsonl', getBranch: () => [] } };
        const controller = new AbortController();
        const pending = tools[name].execute('call-1', args(), controller.signal, undefined, ctx);
        const offer = join(durable, 'landing-offer.json');
        for (let i = 0; i < 200 && !existsSync(offer); i++) await new Promise(resolve => setTimeout(resolve, 5));
        assert.equal(existsSync(offer), true, `${name} did not publish an offer`);
        if (terminal === 'settled') {
          writeFileSync(join(durable, 'landing-settled.json'), JSON.stringify({ call_id: 'call-1', outcome: 'landed' }));
        } else {
          // A partial atomic-replacement window is ignored until a complete matching record arrives.
          writeFileSync(join(durable, 'landing-answer.json'), '{');
          await new Promise(resolve => setTimeout(resolve, 60));
          writeFileSync(join(durable, 'landing-answer.json'), JSON.stringify({ call_id: 'call-1', kind: terminal, text: `${terminal} answer` }));
        }
        const result = await pending;
        assert.equal(result.isError, terminal === 'refused');
        assert.match(result.content[0].text, terminal === 'settled' ? /Landing settled/ : new RegExp(`${terminal} answer`));
        controller.abort();
      });
    }
  }
});

test('call-blocks ignores stale terminal records and honors AbortSignal', async (t) => {
  const old = { ...process.env };
  t.after(() => { process.env = old; });
  process.env.TILLR_ENDING_CAPABILITY = 'call-blocks';
  const durable = mkdtempSync(join(tmpdir(), 'call-blocks-abort-'));
  t.after(() => rmSync(durable, { recursive: true, force: true }));
  writeFileSync(join(durable, 'landing-answer.json'), JSON.stringify({ call_id: 'old', kind: 'refused', text: 'stale' }));
  writeFileSync(join(durable, 'landing-settled.json'), '{');
  const controller = new AbortController();
  const waiting = awaitEndingCall({ park: true }, 'current', durable, controller.signal);
  setTimeout(() => controller.abort(new Error('test abort')), 60);
  await assert.rejects(waiting, /test abort/);
});

test('call-blocks binds sequential refused and settled offers to their own call ids', async (t) => {
  const { cwd, base, change } = landFixture(t);
  const durable = join(cwd, '..');
  const old = { ...process.env };
  t.after(() => { process.env = old; });
  writeFileSync(join(durable, 'tillr-run'), '#!/bin/sh\nprintf "[]\\n"\n', { mode: 0o700 });
  Object.assign(process.env, { TILLR_ENDING_CAPABILITY: 'call-blocks', YOLO_DURABLE_DIR: durable, TILLR_GOAL_BASE: base, BOARD_DRAIN_BRIEF: join(durable, 'brief.md'), TILLR_RUN_BIN: join(durable, 'tillr-run') });
  change();
  const tools = {};
  landTool({ on() {}, registerTool: value => { tools[value.name] = value; } });
  let answeredCall = '';
  const ctx = { cwd, sessionManager: { getSessionFile: () => '/actual/session.jsonl', getBranch: () => answeredCall ? [{ type: 'message', message: { role: 'toolResult', toolCallId: answeredCall } }] : [] } };
  const first = tools.land.execute('C1', {}, undefined, undefined, ctx);
  const offer = join(durable, 'landing-offer.json');
  for (let i = 0; i < 200 && !existsSync(offer); i++) await new Promise(resolve => setTimeout(resolve, 5));
  writeFileSync(join(durable, 'landing-answer.json'), JSON.stringify({ call_id: 'C1', kind: 'refused', text: 'fix required' }));
  assert.equal((await first).isError, true);
  answeredCall = 'C1';
  const second = tools.land.execute('C2', {}, undefined, undefined, ctx);
  for (let i = 0; i < 200; i++) {
    try { if (JSON.parse(readFileSync(offer, 'utf8')).call_id === 'C2') break; } catch {}
    await new Promise(resolve => setTimeout(resolve, 5));
  }
  assert.equal(JSON.parse(readFileSync(offer, 'utf8')).call_id, 'C2');
  writeFileSync(join(durable, 'landing-settled.json'), JSON.stringify({ call_id: 'C2', outcome: 'landed' }));
  const result = await second;
  assert.equal(result.isError, false);
  assert.match(result.content[0].text, /Landing settled/);
});

test('a retired fence obstacle is not offered', (t) => {
  const { cwd, base, refuses, forbidden } = landFixture(t);
  const paths = 'tests/new.go, refs/heads/patch/pi, .forks/lanes/<fork-lane>/pi/';
  refuses(() => executeObstacle('call', { kind: 'fence', paths, evidence: 'needed' }, cwd, join(cwd, '..'), base, forbidden, undefined, '/actual/session.jsonl'),
    /Invalid obstacle kind/);
});

test('an offer whose call already has a result is stale and does not strand the run', (t) => {
  const { land, offer, change, put } = landFixture(t);
  const head = change();
  const dir = join(offer, '..');
  const stale = { call_id: 'failed', commit: head, base: 'base', summary: 'summary', transcript: '' };
  put('landing-offer.json', JSON.stringify(stale));
  const second = land('next', () => [], () => false);
  assert.equal(second.isError, false);
  assert.equal(second.details.already_accepted, true);
  assert.equal(second.details.call_id, 'failed');
  assert.match(second.content[0].text, /already accepted/);
  assert.equal(land('next', () => [], id => id === 'failed').park, true);
  assert.equal(JSON.parse(readFileSync(offer)).call_id, 'next');
  put('landing-offer.json', JSON.stringify(stale));
  const report = (answered) => executeObstacle('obstacle', { kind: 'owner', question: 'which?' }, join(dir, 'repo'), dir, 'base', () => [], answered, '/actual/session.jsonl');
  assert.throws(() => report(() => false), /ending call is open: failed/);
  assert.equal(report(id => id === 'failed').park, true);
  assert.equal(JSON.parse(readFileSync(offer)).call_id, 'obstacle');
});

test('registered land passes the session file and never writes landing-transcript', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'land-execute-'));
  const old = { ...process.env };
  t.after(() => { process.env = old; rmSync(dir, { recursive: true, force: true }); });
  const cwd = join(dir, 'repo'); mkdirSync(cwd);
  const git = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8' }).trim();
  const commit = () => git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'test');
  git('init', '-q'); writeFileSync(join(cwd, 'in'), 'base'); git('add', 'in'); commit();
  const base = git('rev-parse', 'HEAD');
  writeFileSync(join(cwd, 'in'), 'changed'); git('add', 'in'); commit();
  writeFileSync(join(dir, 'fence.txt'), 'in\n');
  writeFileSync(join(dir, 'tillr-run'), '#!/bin/sh\nprintf "[]\\n"\n', { mode: 0o700 });
  Object.assign(process.env, { YOLO_DURABLE_DIR: dir, TILLR_GOAL_BASE: base, BOARD_DRAIN_BRIEF: join(dir, 'brief.md'), TILLR_RUN_BIN: join(dir, 'tillr-run') });
  const handlers = {}; let tool;
  landTool({ on: (name, fn) => { handlers[name] = fn; }, registerTool: value => { tool = value; } });
  const ctx = { cwd, sessionManager: { getSessionFile: () => '/actual/session.jsonl', getBranch: () => [] } };
  await tool.execute('call', {},  undefined, undefined, ctx);
  assert.equal(JSON.parse(readFileSync(join(dir, 'landing-offer.json'))).transcript, '/actual/session.jsonl');
  writeFileSync(join(dir, 'landing-answer.json'), '{}');
  if (handlers.session_start) handlers.session_start({}, ctx);
  assert.equal(existsSync(join(dir, 'landing-transcript')), false);
});


function runPiFixture(t, { capability, features, env = {} }) {
  const dir = mkdtempSync(join(tmpdir(), 'run-pi-call-blocks-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const put = (name, value, options) => writeFileSync(join(dir, name), value, options);
  mkdirSync(join(dir, 'yolo-patched', 'pi-subagents'), { recursive: true });
  mkdirSync(join(dir, 'yolo-patched', 'pi-background-tasks'), { recursive: true });
  const headings = ['Header', 'Task', 'Scope and boundaries', 'Seats', 'Settled decisions', 'Facts carried', 'Method', 'Verification commands', 'Finishing'];
  put('brief.md', '- **Target:** test (lane worktree)\n' + headings.map(heading => `## ${heading}\n`).join(''));
  put('base_sha', 'base\n');
  put('brace-literals', '0\n');
  put('ending-capability', capability);
  // `features` is the stub's `pi --features` behaviour: a shell command that writes its output.
  put('pi', `#!/bin/sh\nif [ "$1" = --features ]; then\n  ${features}\nfi\ncat > stdin\nexit 0\n`, { mode: 0o700 });
  const baseEnv = { ...process.env, PATH: `${dir}:${process.env.PATH}`, PI_CODING_AGENT_DIR: dir, YOLO_DURABLE_DIR: dir,
    TILLR_PAUSE_REQUEST: '', TILLR_READ_ONLY_GROUP: '' };
  for (const name of ['TILLR_PI_FEATURES', 'TILLR_CALL_BLOCKS', 'TILLR_ENDING_CAPABILITY', 'TILLR_GOAL_BASE']) delete baseEnv[name];
  const run = (extraEnv = {}) => spawnSync(join(adapter, 'run-pi'), ['--backend', 'pi', '--effort', 'low', '--model', 'model', '--brief', 'brief.md', '--session-id', 'id'], {
    cwd: dir, encoding: 'utf8', env: { ...baseEnv, ...env, ...extraEnv },
  });
  return { dir, put, run };
}

test('run-pi runs call-blocks on a pi whose --features is unknown or empty', (t) => {
  const features = [
    ['exits 1 with unknown option --features', 'echo "unknown option --features" >&2; exit 1'],
    ['lists no features', "printf '[]\\n'"],
  ];
  for (const [label, command] of features) {
    for (const env of [{}, { TILLR_CALL_BLOCKS: '1' }]) {
      t.test(`${label}, env ${JSON.stringify(env)}`, (t) => {
        const { dir, run } = runPiFixture(t, { capability: 'call-blocks\n', features: command, env });
        const r = run();
        assert.equal(r.status, 0, r.stderr);
        assert.match(readFileSync(join(dir, 'stdin'), 'utf8'), /## Task/);
      });
    }
  }
});

test('run-pi keeps refusing call-suspends without parked-tool-calls', (t) => {
  for (const features of ['echo "unknown option --features" >&2; exit 1', "printf '[]\\n'"]) {
    const { run } = runPiFixture(t, { capability: 'call-suspends\n', features });
    const r = run();
    
    assert.notEqual(r.status, 0);
    assert.match(r.stderr, /parked-tool-calls/);
  }
});

test('run-pi call-blocks with a pre-existing landing answer does not enter promptless replay', (t) => {
  const { dir, put, run } = runPiFixture(t, { capability: 'call-blocks\n', features: "printf '[]\\n'" });
  put('landing-answer.json', JSON.stringify({ call_id: 'call', text: 'answer text' }));
  const r = run({ TILLR_SESSION_MODE: 'resume', TILLR_RESUME_PROMPT_FILE: join(dir, 'brief.md') });
  assert.equal(r.status, 0, r.stderr);
  assert.equal(existsSync(join(dir, 'landing-delivery')), false);
  assert.match(readFileSync(join(dir, 'stdin'), 'utf8'), /## Task/);
});

test('repeated and killed tillr-run builds under one temp root reuse one tillr-run-bin dir', async (t) => {
  const scratch = mkdtempSync(join(tmpdir(), 'tr-bin-reuse-'));
  t.after(() => rmSync(scratch, { recursive: true, force: true }));
  const env = { ...process.env, YOLO_DURABLE_DIR: scratch };
  delete env.TILLR_RUN_BIN;
  const helpers = fileURLToPath(new URL('./land-helpers.mjs', import.meta.url));
  const script = `import { tillrRunBin } from ${JSON.stringify(helpers)}; console.log(tillrRunBin());`;
  const bins = () => readdirSync(scratch).filter((name) => name.startsWith('tillr-run-bin-'));
  for (let i = 0; i < 3; i++) {
    const r = spawnSync(process.execPath, ['--input-type=module', '-e', script], { env, encoding: 'utf8', timeout: 120000 });
    assert.equal(r.status, 0, r.stderr);
    assert.match(r.stdout, /tillr-run-bin-[^/]+\/tillr-run\n$/);
  }
  // The child builds (or reuses) the stable directory, then reports ready and waits. Only once it
  // is ready is it signalled; its exit listener is attached before the signal, and the exit must
  // be caused by that SIGTERM.
  const child = `import { tillrRunBin } from ${JSON.stringify(helpers)}; tillrRunBin(); console.log('ready'); setInterval(() => {}, 1000);`;
  const killed = spawn(process.execPath, ['--input-type=module', '-e', child], { env, stdio: ['ignore', 'pipe', 'inherit'] });
  const exited = new Promise((resolve) => killed.once('exit', (code, signal) => resolve({ code, signal })));
  const ready = new Promise((resolve) => killed.stdout.on('data', (d) => { if (String(d).includes('ready')) resolve(); }));
  await Promise.race([ready, exited.then((r) => { throw new Error(`child exited before ready: ${JSON.stringify(r)}`); })]);
  killed.kill('SIGTERM');
  const result = await exited;
  assert.equal(result.signal, 'SIGTERM', `child was not killed by SIGTERM: ${JSON.stringify(result)}`);
  assert.equal(bins().length, 1, `expected one reused dir, got ${bins().join(', ')}`);
});
