import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { mkdtempSync, mkdirSync, readFileSync, rmSync, unlinkSync, writeFileSync, existsSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import landTool, { executeLand } from '../land.ts';
import noChangeTool, { executeNoChange } from '../no_change.ts';
import obstacleTool, { executeObstacle } from '../obstacle.ts';
import rebaseTrunkTool, { checkTurnGapTrunkGreen, executeRebaseTrunk } from '../rebase_trunk.ts';
import surfaceWorkTool, { executeSurfaceWork } from '../surface_work.ts';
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

