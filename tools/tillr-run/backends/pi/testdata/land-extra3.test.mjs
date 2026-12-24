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

function requestBrief(dir, words) {
  const path = join(dir, 'request-brief.md');
  writeFileSync(path, `# Item — Title\n\n## Task\n\nDo the work.\n\n## Saved request words (verbatim; ${Buffer.byteLength(words)} bytes)\n${words}`);
  return path;
}

test.before(() => {
  tillrRunBin();
});

test.after(() => {
  cleanupTillrRunBin();
});

test('land accepts optional left_undone entries and rejects malformed ones before parking', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'land-left-undone-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const cwd = join(dir, 'repo');
  mkdirSync(cwd);
  const git = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8' }).trim();
  git('init', '-q');
  writeFileSync(join(cwd, 'in'), 'base');
  git('add', 'in');
  git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'base');
  const base = git('rev-parse', 'HEAD');
  writeFileSync(join(cwd, 'in'), 'changed');
  git('add', 'in');
  git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'change');
  const head = git('rev-parse', 'HEAD');
  const offer = join(dir, 'landing-offer.json');
  const brief = requestBrief(dir, 'Mark slice built. Keep the table.');

  assert.throws(
    () => executeLand('c1', cwd, dir, base, () => [], () => false, '/actual/session.jsonl', [{ reason: 'other-seat', evidence: 'ev' }], undefined, brief),
    /quote or criterion_id/,
  );
  assert.throws(
    () => executeLand('c1', cwd, dir, base, () => [], () => false, '/actual/session.jsonl', [{ criterion_id: 'c5', reason: 'bad', evidence: 'ev' }], undefined, brief),
    /reason must be one of/,
  );
  assert.throws(
    () => executeLand('c1', cwd, dir, base, () => [], () => false, '/actual/session.jsonl', [{ quote: 'x', reason: 'other-seat', evidence: '   ' }], undefined, brief),
    /evidence must be non-empty/,
  );
  assert.equal(existsSync(offer), false);

  const entries = [
    { quote: 'Mark `slice`  built.', reason: 'other-seat', evidence: 'only design marks slices built' },
    { criterion_id: 'c5', reason: 'tree-does-not-establish', evidence: 'missing table' },
  ];
  const canonicalEntries = [
    { quote: 'Mark slice built.', reason: 'other-seat', evidence: 'only design marks slices built' },
    entries[1],
  ];
  const res = executeLand('c-ok', cwd, dir, base, () => [], () => false, '/tmp/sess.jsonl', entries, undefined, brief);
  assert.equal(res.park, true);
  const recorded = JSON.parse(readFileSync(offer, 'utf8'));
  assert.equal(recorded.commit, head);
  assert.deepEqual(recorded.left_undone, canonicalEntries);
});

test('land refuses left_undone on a non-request brief and a quote missing from the saved request words', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'land-left-undone-refuse-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const cwd = join(dir, 'repo');
  mkdirSync(cwd);
  const git = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8' }).trim();
  git('init', '-q');
  writeFileSync(join(cwd, 'in'), 'base');
  git('add', 'in');
  git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'base');
  const base = git('rev-parse', 'HEAD');
  writeFileSync(join(cwd, 'in'), 'changed');
  git('add', 'in');
  git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'change');
  const offer = join(dir, 'landing-offer.json');
  const entries = [{ criterion_id: 'c2', reason: 'tree-contradicts', evidence: 'tree disagrees' }];

  const syncPlan = join(dir, 'sync-plan-brief.md');
  writeFileSync(syncPlan, '# Item — Sync plan\n\n## Task\n\nUpdate the plan.\n');
  assert.throws(
    () => executeLand('c-sync', cwd, dir, base, () => [], () => false, '/tmp/sess.jsonl', entries, undefined, syncPlan),
    /only supported on filed requests/,
  );
  assert.equal(existsSync(offer), false);

  const brief = requestBrief(dir, 'Mark slice built. Keep the table.');
  assert.throws(
    () => executeLand('c-para', cwd, dir, base, () => [], () => false, '/tmp/sess.jsonl', [{ quote: 'sanitizeTicket and aggregation', reason: 'other-seat', evidence: 'sibling owns it' }], undefined, brief),
    /not found in the saved request words[\s\S]*call land again[\s\S]*Saved request words:\n/,
  );
  assert.equal(existsSync(offer), false);
});

test('surface_work and outside_work on land and no_change enforce bounds, persist offers, and leave obstacle unchanged', () => {
  const dir = mkdtempSync(join(tmpdir(), 'pi-outside-work-'));
  const cwd = join(dir, 'repo');
  mkdirSync(cwd);
  const run = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8' });
  run('init', '-q');
  run('config', 'user.name', 'Test');
  run('config', 'user.email', 'test@example.com');
  writeFileSync(join(cwd, 'a.txt'), 'base\n');
  run('add', 'a.txt');
  run('commit', '-q', '-m', 'base');
  const base = run('rev-parse', 'HEAD').trim();
  const briefPath = join(dir, 'brief.md');
  writeFileSync(briefPath, '# item-pi — Pi `Current` Title\n\n## Task\n');
  const offerPath = join(dir, 'landing-offer.json');

  // Mid-run surface_work works at base SHA and validates all bounds synchronously pre-park.
  assert.throws(
    () => executeSurfaceWork('sw-1', { mode: 'continue', title: 'pi current title', words: 'details' }, cwd, dir, base, () => [], () => false, '', briefPath),
    /current item's own title/,
  );
  assert.throws(
    () => executeSurfaceWork('sw-1', { mode: 'continue', title: 'Valid', words: 'ok', cause_key: 'bad key' }, cwd, dir, base, () => [], () => false, '', briefPath),
    /ASCII graphic/,
  );
  assert.throws(
    () => executeSurfaceWork('sw-1', { mode: 'continue', title: 'Valid', words: 'ok', paths: ['../escape.go'] }, cwd, dir, base, () => [], () => false, '', briefPath),
    /must not escape/,
  );
  assert.throws(
    () => executeSurfaceWork('sw-1', { mode: 'continue', title: 'Valid', words: 'ok', criteria: ['1', '2', '3', '4', '5'] }, cwd, dir, base, () => [], () => false, '', briefPath),
    /at most 4/,
  );
  assert.throws(
    () => executeSurfaceWork('sw-1', { mode: 'continue', title: 'Valid', words: 'ok', seat: 'owner' }, cwd, dir, base, () => [], () => false, '', briefPath),
    /must be "build" or "design"/,
  );
  assert.equal(existsSync(offerPath), false);

  const swPark = executeSurfaceWork(
    'sw-block',
    { mode: 'block', title: 'Broken prereq', words: 'fails in build', cause_key: 'pkg/a.go:fail', paths: ['pkg/a.go'], seat: 'design' },
    cwd, dir, base, () => [], () => false, '/tmp/s.jsonl', briefPath,
  );
  assert.equal(swPark.park, true);
  const swRecorded = JSON.parse(readFileSync(offerPath, 'utf8'));
  assert.equal(swRecorded.tool, 'surface_work');
  assert.equal(swRecorded.surface_work.mode, 'block');
  assert.equal(swRecorded.surface_work.block_reason, 'Broken prereq');
  assert.equal(swRecorded.surface_work.seat, 'design');
  unlinkSync(offerPath);

  // Answer kind=surfaced returns isError: false; kind=refused returns isError: true.
  writeFileSync(join(dir, 'landing-answer.json'), JSON.stringify({ call_id: 'sw-ok', kind: 'surfaced', text: 'filed item-1' }));
  const ansOk = executeSurfaceWork('sw-ok', { mode: 'continue', title: 'x', words: 'y' }, cwd, dir, base, () => []);
  assert.equal(ansOk.isError, false);
  writeFileSync(join(dir, 'landing-answer.json'), JSON.stringify({ call_id: 'sw-ref', kind: 'refused', text: 'cycle' }));
  const ansRef = executeSurfaceWork('sw-ref', { mode: 'block', title: 'x', words: 'y' }, cwd, dir, base, () => []);
  assert.equal(ansRef.isError, true);
  unlinkSync(join(dir, 'landing-answer.json'));

  // 16-call bound on surface_work.
  writeFileSync(join(dir, 'surface-work-calls.json'), JSON.stringify(Array.from({ length: 16 }, (_, i) => `prev-${i}`)));
  assert.throws(
    () => executeSurfaceWork('sw-17', { mode: 'continue', title: 'Valid', words: 'ok' }, cwd, dir, base, () => [], () => false, '', briefPath),
    /at most 16 times/,
  );

  // no_change accepts outside_work and persists it.
  const ncPark = executeNoChange(
    'nc-1',
    { cause: 'c', evidence: 'e', why_no_change: 'w', outside_work: [{ title: 'Followup', words: 'details' }] },
    cwd, dir, base, () => [], () => false, '', briefPath,
  );
  assert.equal(ncPark.park, true);
  const ncRecorded = JSON.parse(readFileSync(offerPath, 'utf8'));
  assert.equal(ncRecorded.tool, 'no_change');
  assert.equal(ncRecorded.outside_work.length, 1);
  unlinkSync(offerPath);

  // land accepts outside_work and rejects > 16 entries.
  writeFileSync(join(cwd, 'a.txt'), 'changed\n');
  run('add', 'a.txt');
  run('commit', '-q', '-m', 'change');
  assert.throws(
    () => executeLand('l-bad', cwd, dir, base, () => [], () => false, '/actual/session.jsonl', undefined, Array.from({ length: 17 }, (_, i) => ({ title: `T${i}`, words: 'w' })), briefPath),
    /at most 16 entries/,
  );
  const landPark = executeLand(
    'l-ok', cwd, dir, base, () => [], () => false, '/actual/session.jsonl', undefined,
    [{ title: 'Separate defect', words: 'repro command' }], briefPath,
  );
  assert.equal(landPark.park, true);
  const landRecorded = JSON.parse(readFileSync(offerPath, 'utf8'));
  assert.equal(landRecorded.outside_work.length, 1);
  assert.equal(landRecorded.outside_work[0].title, 'Separate defect');

  // Tool registration leaves obstacle without outside_work and exposes surface_work.
  const registered = new Map();
  const fakePi = { registerTool: (def) => registered.set(def.name, def) };
  landTool(fakePi);
  noChangeTool(fakePi);
  obstacleTool(fakePi);
  surfaceWorkTool(fakePi);
  assert.ok(registered.get('land').parameters.properties.outside_work);
  assert.ok(registered.get('no_change').parameters.properties.outside_work);
  assert.ok(registered.get('surface_work'));
  assert.equal(registered.get('obstacle').parameters.properties.outside_work, undefined);
});

test('land and no_change resolve effective_base_sha from rebased-base.json', () => {
  const dir = mkdtempSync(join(tmpdir(), 'rebased-base-'));
  const cwd = join(dir, 'repo');
  mkdirSync(cwd);
  const git = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8' }).trim();
  git('init', '-q');
  writeFileSync(join(cwd, 'f'), 'v1\n');
  git('add', 'f');
  git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'base');
  const stagedBase = git('rev-parse', 'HEAD');
  writeFileSync(join(cwd, 'f'), 'v2\n');
  git('add', 'f');
  git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'rebased-base');
  const effectiveBase = git('rev-parse', 'HEAD');
  writeFileSync(join(dir, 'rebased-base.json'), JSON.stringify({
    staged_base_sha: stagedBase,
    previous_base_sha: stagedBase,
    effective_base_sha: effectiveBase,
    rebased_from_head: stagedBase,
    rebased_to_head: effectiveBase,
    trunk_green_seq: 1,
  }));

  // HEAD == effective_base_sha must be rejected by land even though HEAD != stagedBase.
  assert.throws(
    () => executeLand('c-empty', cwd, dir, stagedBase, () => [], undefined, '/actual/session.jsonl'),
    /HEAD is still the current base/,
  );

  // no_change succeeds at HEAD == effective_base_sha and records base: effectiveBase.
  const ncPark = executeNoChange('c-nc', { cause: 'c', evidence: 'e', why_no_change: 'w' }, cwd, dir, stagedBase, () => []);
  assert.equal(ncPark.park, true);
  const ncOffer = JSON.parse(readFileSync(join(dir, 'landing-offer.json'), 'utf8'));
  assert.equal(ncOffer.base, effectiveBase);
  unlinkSync(join(dir, 'landing-offer.json'));

  // After committing on top of effectiveBase, land records base: effectiveBase.
  writeFileSync(join(cwd, 'f'), 'v3\n');
  git('add', 'f');
  git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'worker');
  const head = git('rev-parse', 'HEAD');
  const landPark = executeLand('c-land', cwd, dir, stagedBase, () => [], undefined, '/actual/session.jsonl');
  assert.equal(landPark.park, true);
  const landOffer = JSON.parse(readFileSync(join(dir, 'landing-offer.json'), 'utf8'));
  assert.equal(landOffer.base, effectiveBase);
  assert.equal(landOffer.commit, head);
});

test('land offers an empty commit made after staging when the node base is pinned at it', () => {
  const dir = mkdtempSync(join(tmpdir(), 'postage-empty-'));
  const cwd = join(dir, 'repo');
  mkdirSync(cwd);
  const git = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8' }).trim();
  const commit = (...args) => git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-q', ...args);
  git('init', '-q');
  writeFileSync(join(cwd, 'f'), 'v1\n');
  git('add', 'f');
  commit('-m', 'base');
  writeFileSync(join(cwd, 'f'), 'v2\n');
  git('add', 'f');
  commit('-m', 'staged work');
  const staged = git('rev-parse', 'HEAD');
  commit('--allow-empty', '-m', 'empty post-stage commit');
  const postStage = git('rev-parse', 'HEAD');
  writeFileSync(join(dir, 'rebased-base.json'), JSON.stringify({
    staged_base_sha: staged,
    previous_base_sha: staged,
    effective_base_sha: postStage,
    effective_node_base_sha: postStage,
    rebased_from_head: staged,
    rebased_to_head: '',
    trunk_green_seq: 1,
  }));

  // The node base is pinned at the post-stage commit, so the staged base is recovered from
  // rebased-base.json and the offer names the empty commit on top of it.
  const park = executeLand('c-postage', cwd, dir, postStage, () => [], undefined, '/actual/session.jsonl');
  assert.equal(park.park, true);
  const offer = JSON.parse(readFileSync(join(dir, 'landing-offer.json'), 'utf8'));
  assert.equal(offer.base, staged);
  assert.equal(offer.commit, postStage);
});

test('land offers an empty commit made after staging when a no-op rebase recorded it', () => {
  const dir = mkdtempSync(join(tmpdir(), 'postage-noop-'));
  const cwd = join(dir, 'repo');
  mkdirSync(cwd);
  const git = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8' }).trim();
  const commit = (...args) => git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-q', ...args);
  git('init', '-q');
  writeFileSync(join(cwd, 'f'), 'v1\n');
  git('add', 'f');
  commit('-m', 'base');
  writeFileSync(join(cwd, 'f'), 'v2\n');
  git('add', 'f');
  commit('-m', 'staged work');
  const staged = git('rev-parse', 'HEAD');
  commit('--allow-empty', '-m', 'empty post-stage commit');
  const postStage = git('rev-parse', 'HEAD');
  // A no-op rebase records the existing HEAD as both its source and its target.
  writeFileSync(join(dir, 'rebased-base.json'), JSON.stringify({
    staged_base_sha: staged,
    previous_base_sha: staged,
    effective_base_sha: postStage,
    effective_node_base_sha: postStage,
    rebased_from_head: postStage,
    rebased_to_head: postStage,
    trunk_green_seq: 1,
  }));

  const park = executeLand('c-postage-noop', cwd, dir, postStage, () => [], undefined, '/actual/session.jsonl');
  assert.equal(park.park, true);
  const offer = JSON.parse(readFileSync(join(dir, 'landing-offer.json'), 'utf8'));
  assert.equal(offer.base, staged);
  assert.equal(offer.commit, postStage);
});

test('land still refuses an unchanged staged HEAD after a no-op rebase record', () => {
  const dir = mkdtempSync(join(tmpdir(), 'postage-noop-refuse-'));
  const cwd = join(dir, 'repo');
  mkdirSync(cwd);
  const git = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8' }).trim();
  const commit = (...args) => git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-q', ...args);
  git('init', '-q');
  writeFileSync(join(cwd, 'f'), 'v1\n');
  git('add', 'f');
  commit('-m', 'base');
  const staged = git('rev-parse', 'HEAD');
  writeFileSync(join(dir, 'rebased-base.json'), JSON.stringify({
    staged_base_sha: staged,
    previous_base_sha: staged,
    effective_base_sha: staged,
    effective_node_base_sha: staged,
    rebased_from_head: staged,
    rebased_to_head: staged,
    trunk_green_seq: 1,
  }));

  assert.throws(
    () => executeLand('c-noop-unchanged', cwd, dir, staged, () => [], undefined, '/actual/session.jsonl'),
    /HEAD is still the staged base/,
  );
});

test('surface_work resolves effective_base_sha from rebased-base.json', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'rebased-base-sw-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const cwd = join(dir, 'repo');
  mkdirSync(cwd);
  const stagedBase = 'a'.repeat(40);
  const effectiveBase = 'b'.repeat(40);
  writeFileSync(join(dir, 'rebased-base.json'), JSON.stringify({
    staged_base_sha: stagedBase,
    previous_base_sha: stagedBase,
    effective_base_sha: effectiveBase,
    rebased_from_head: stagedBase,
    rebased_to_head: effectiveBase,
    trunk_green_seq: 1,
  }));

  const swPark = executeSurfaceWork(
    'sw-rebased',
    { mode: 'continue', title: 'Unrelated defect', words: 'repro steps' },
    cwd, dir, stagedBase, () => [], () => false, '',
  );
  assert.equal(swPark.park, true);
  const swOffer = JSON.parse(readFileSync(join(dir, 'landing-offer.json'), 'utf8'));
  assert.equal(swOffer.tool, 'surface_work');
  assert.equal(swOffer.base, effectiveBase);
});

test('pi turn-gap trunk-green notices, rebase_trunk tool, and obstacle trunk guard', async (t) => {
  const laneDir = mkdtempSync(join(tmpdir(), 'pi-tg-'));
  t.after(() => rmSync(laneDir, { recursive: true, force: true }));
  const cwd = join(laneDir, 'worktree');
  const durable = join(laneDir, 'scratch', 'run-1');
  mkdirSync(cwd, { recursive: true });
  mkdirSync(durable, { recursive: true });

  const git = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8' }).trim();
  const commit = (msg) => git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', msg);
  git('init', '-q');
  git('checkout', '-qb', 'main');
  writeFileSync(join(cwd, 'a.txt'), 'base\n');
  git('add', 'a.txt');
  commit('base');
  const baseSha = git('rev-parse', 'HEAD');

  writeFileSync(join(cwd, 'a.txt'), 'trunk-fix\n');
  git('add', 'a.txt');
  commit('trunk-fix');
  const targetSha = git('rev-parse', 'HEAD');

  git('checkout', '-qb', 'lane-branch', baseSha);
  writeFileSync(join(cwd, 'b.txt'), 'worker\n');
  git('add', 'b.txt');
  commit('worker');

  // Absent trunk-green.json -> silent.
  assert.equal(checkTurnGapTrunkGreen(durable, cwd, baseSha), undefined);

  // state === "base-proved" -> silent, no ack, obstacle(trunk) still parks.
  writeFileSync(join(laneDir, 'trunk-green.json'), JSON.stringify({
    seq: 1,
    state: 'base-proved',
    staged_base_sha: baseSha,
    target_sha: targetSha,
  }));
  assert.equal(checkTurnGapTrunkGreen(durable, cwd, baseSha), undefined);
  assert.equal(existsSync(join(durable, 'trunk-green-ack.json')), false);

  // state === "check-repaired-on-tip" -> one notice via turn_end hook, ack written, second turn_end silent.
  writeFileSync(join(laneDir, 'trunk-green.json'), JSON.stringify({
    seq: 2,
    state: 'check-repaired-on-tip',
    staged_base_sha: baseSha,
    target_sha: targetSha,
    repaired_checks: ['go-test-a'],
  }));

  const registeredTools = new Map();
  const handlers = new Map();
  rebaseTrunkTool({
    registerTool: (def) => registeredTools.set(def.name, def),
    on: (name, fn) => handlers.set(name, fn),
  });
  assert.ok(registeredTools.has('rebase_trunk'));
  const turnEnd = handlers.get('turn_end');
  assert.ok(turnEnd);

  const prevDurable = process.env.YOLO_DURABLE_DIR;
  const prevBase = process.env.TILLR_GOAL_BASE;
  t.after(() => {
    if (prevDurable === undefined) delete process.env.YOLO_DURABLE_DIR; else process.env.YOLO_DURABLE_DIR = prevDurable;
    if (prevBase === undefined) delete process.env.TILLR_GOAL_BASE; else process.env.TILLR_GOAL_BASE = prevBase;
  });
  process.env.YOLO_DURABLE_DIR = durable;
  process.env.TILLR_GOAL_BASE = baseSha;

  const first = await turnEnd({ outcome: 'completed', entries: [] }, { cwd });
  assert.equal(first.continue, true);
  assert.equal(first.entries.length, 1);
  assert.match(first.entries[0].content, /rebase_trunk/);
  assert.equal(JSON.parse(readFileSync(join(durable, 'trunk-green-ack.json'), 'utf8')).target_sha, targetSha);

  const second = await turnEnd({ outcome: 'completed', entries: [] }, { cwd });
  assert.equal(second, undefined);

  // obstacle(kind: "trunk") for cleared check returns immediately in-process without parking.
  assert.throws(
    () => executeObstacle('obs-1', { kind: 'trunk', checks: 'go-test-a', base: baseSha }, cwd, durable, baseSha, () => [], undefined, '/actual/session.jsonl'),
    /already cleared/,
  );
  assert.equal(existsSync(join(durable, 'landing-offer.json')), false);

  // Unrelated check still parks.
  const unrelatedPark = executeObstacle('obs-2', { kind: 'trunk', checks: 'go-test-other', base: baseSha }, cwd, durable, baseSha, () => [], undefined, '/actual/session.jsonl');
  assert.equal(unrelatedPark.park, true);
  unlinkSync(join(durable, 'landing-offer.json'));

  // Calling rebase_trunk invokes tillr-run lane-rebase and advances rebased-base.json.
  const rebaseRes = executeRebaseTrunk(cwd, durable, baseSha);
  assert.notEqual(rebaseRes.isError, true);
  const rb = JSON.parse(readFileSync(join(durable, 'rebased-base.json'), 'utf8'));
  assert.equal(rb.effective_base_sha, targetSha);
});

test('pi turn-gap trunk-overlap notice and single-delivery ack deduplication', async (t) => {
  const laneDir = mkdtempSync(join(tmpdir(), 'pi-overlap-'));
  t.after(() => rmSync(laneDir, { recursive: true, force: true }));
  const cwd = join(laneDir, 'worktree');
  const durable = join(laneDir, 'scratch', 'run-1');
  mkdirSync(cwd, { recursive: true });
  mkdirSync(durable, { recursive: true });
  const baseSha = 'a'.repeat(40);
  const targetSha = 'b'.repeat(40);

  let turnEnd;
  const pi = {
    registerTool() {},
    on(event, fn) {
      if (event === 'turn_end') turnEnd = fn;
    },
  };
  rebaseTrunkTool(pi);

  t.after(() => {
    delete process.env.YOLO_DURABLE_DIR;
    delete process.env.TILLR_GOAL_BASE;
  });
  process.env.YOLO_DURABLE_DIR = durable;
  process.env.TILLR_GOAL_BASE = baseSha;

  writeFileSync(join(laneDir, 'trunk-overlap.json'), JSON.stringify({
    seq: 1,
    target_sha: targetSha,
    overlapping_paths: ['pkg/shared.go'],
    updated_at: '2026-12-08T00:00:00Z',
  }));

  const first = await turnEnd({ outcome: 'completed', entries: [] }, { cwd });
  assert.equal(first.continue, true);
  assert.equal(first.entries.length, 1);
  assert.equal(first.entries[0].customType, 'trunk-overlap-notice');
  assert.match(first.entries[0].content, /pkg\/shared\.go/);
  assert.match(first.entries[0].content, /rebase_trunk/);
  assert.equal(JSON.parse(readFileSync(join(durable, 'trunk-overlap-ack.json'), 'utf8')).target_sha, targetSha);

  const second = await turnEnd({ outcome: 'completed', entries: [] }, { cwd });
  assert.equal(second, undefined);
});

test('offer-check refusal returns in-session, short-circuits same SHA, and passes through unknown', (t) => {
  const { dir, put, cwd, git, offer } = landFixture(t);
  mkdirSync(join(cwd, 'tools/gate/checks'), { recursive: true });
  writeFileSync(join(cwd, 'tools/gate/checks/lint.json'), JSON.stringify({
    id: 'lint',
    label: 'lint',
    scope: 'tree',
    tier: 'fast',
    budget_ms: 5000,
    command: ['sh', '-c', "test ! -f bad.txt || { echo 'forbidden bad.txt'; exit 1; }"],
  }));
  git('add', 'tools/gate/checks/lint.json');
  git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'add lint');
  const base = git('rev-parse', 'HEAD');
  const callLand = (id) => executeLand(id, cwd, dir, base, () => [], undefined, '/actual/session.jsonl');

  // Commit C1 with bad.txt: land throws with check id + output, no landing-offer.json.
  put('repo/bad.txt', 'bad\n');
  git('add', 'bad.txt');
  git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'c1 bad');
  assert.throws(() => callLand('call-1'), /lint[\s\S]*forbidden bad\.txt/);
  assert.equal(existsSync(offer), false);

  const jsonlPath = join(dir, 'offer-checks.jsonl');
  const lines1 = readFileSync(jsonlPath, 'utf8').trim().split('\n');
  assert.equal(lines1.length, 1);
  assert.match(lines1[0], /"result":"fail"/);

  // Same-SHA short-circuit via offer_refused: no second offer-checks.jsonl line.
  assert.throws(() => callLand('call-1b'), /already failed offer checks/);
  assert.equal(existsSync(offer), false);
  const lines2 = readFileSync(jsonlPath, 'utf8').trim().split('\n');
  assert.equal(lines2.length, 1);

  // Unknown pass-through on C2 when tillr-gate exits 4 without config edits.
  rmSync(join(cwd, 'bad.txt'));
  git('add', '-A');
  git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'c2 fix');

  const stubDir = mkdtempSync(join(tmpdir(), 'stub-gate-'));
  t.after(() => rmSync(stubDir, { recursive: true, force: true }));
  const stubGate = join(stubDir, 'tillr-gate');
  writeFileSync(stubGate, '#!/bin/sh\necho "runner crashed" >&2\nexit 4\n', { mode: 0o755 });
  const prevGateBin = process.env.TILLR_GATE_BIN;
  process.env.TILLR_GATE_BIN = stubGate;
  t.after(() => {
    if (prevGateBin === undefined) delete process.env.TILLR_GATE_BIN;
    else process.env.TILLR_GATE_BIN = prevGateBin;
  });

  const parked = callLand('call-2');
  assert.equal(parked.park, true);
  assert.equal(existsSync(offer), true);
  const lines3 = readFileSync(jsonlPath, 'utf8').trim().split('\n');
  assert.equal(lines3.length, 2);
  assert.match(lines3[1], /"result":"unknown"/);
});

test('working_methods on land and no_change enforce D-WM3 bounds, persist offers, and leave obstacle unchanged', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'pi-working-methods-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const cwd = join(dir, 'repo');
  mkdirSync(cwd);
  const run = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8' });
  run('init', '-q');
  run('config', 'user.name', 'Test');
  run('config', 'user.email', 'test@example.com');
  writeFileSync(join(cwd, 'a.txt'), 'base\n');
  run('add', 'a.txt');
  run('commit', '-q', '-m', 'base');
  const base = run('rev-parse', 'HEAD').trim();
  const validMethod = {
    method_key: 'pip/offline-wheelhouse',
    summary: 'Install Python packages from /opt/wheelhouse offline',
    commands: ['pip install', 'uv pip install'],
    paths: ['python/', 'requirements.txt'],
    symptom: 'Temporary failure in name resolution',
    recipe: 'pip install --no-index --find-links /opt/wheelhouse -r requirements.txt',
    retire_when: '.justfile wraps pip install with --find-links by default.',
  };

  // Rejects > 3 entries and forbidden tokens pre-park without writing landing-offer.json.
  assert.throws(
    () => executeNoChange(
      'nc-wm-too-many',
      { cause: 'c', evidence: 'e', why_no_change: 'w', working_methods: [validMethod, validMethod, validMethod, validMethod] },
      cwd, dir, base, () => [], () => false, '',
    ),
    /at most 3 entries/,
  );
  assert.throws(
    () => executeNoChange(
      'nc-wm-item-id',
      {
        cause: 'c', evidence: 'e', why_no_change: 'w',
        working_methods: [{ ...validMethod, summary: 'Workaround for item-abc-1' }],
      },
      cwd, dir, base, () => [], () => false, '',
    ),
    /item id/,
  );
  assert.throws(
    () => executeNoChange(
      'nc-wm-scratch',
      {
        cause: 'c', evidence: 'e', why_no_change: 'w',
        working_methods: [{ ...validMethod, recipe: 'cat $YOLO_DURABLE_DIR/foo' }],
      },
      cwd, dir, base, () => [], () => false, '',
    ),
    /durable scratch path/,
  );
  assert.equal(existsSync(join(dir, 'landing-offer.json')), false);

  // no_change accepts valid working_methods and persists it.
  const ncPark = executeNoChange(
    'nc-wm-ok',
    { cause: 'c', evidence: 'e', why_no_change: 'w', working_methods: [validMethod] },
    cwd, dir, base, () => [], () => false, '',
  );
  assert.equal(ncPark.park, true);
  const ncRecorded = JSON.parse(readFileSync(join(dir, 'landing-offer.json'), 'utf8'));
  assert.equal(ncRecorded.working_methods.length, 1);
  assert.equal(ncRecorded.working_methods[0].method_key, 'pip/offline-wheelhouse');
  unlinkSync(join(dir, 'landing-offer.json'));

  // Commit a change so land can be tested.
  writeFileSync(join(cwd, 'a.txt'), 'changed\n');
  execFileSync('git', ['add', 'a.txt'], { cwd });
  execFileSync('git', ['-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'change'], { cwd });

  // land rejects duplicate method_key pre-park.
  assert.throws(
    () => executeLand('l-wm-dup', cwd, dir, base, () => [], () => false, '/actual/session.jsonl', undefined, undefined, undefined, undefined, [validMethod, validMethod]),
    /repeated in one ending call/,
  );
  assert.equal(existsSync(join(dir, 'landing-offer.json')), false);

  // land accepts valid working_methods and persists it.
  const landPark = executeLand(
    'l-wm-ok', cwd, dir, base, () => [], () => false, '/actual/session.jsonl',
    undefined, undefined, undefined, undefined, [validMethod],
  );
  assert.equal(landPark.park, true);
  const landRecorded = JSON.parse(readFileSync(join(dir, 'landing-offer.json'), 'utf8'));
  assert.equal(landRecorded.working_methods.length, 1);
  assert.equal(landRecorded.working_methods[0].method_key, 'pip/offline-wheelhouse');

  // Tool registration exposes working_methods on land and no_change, not obstacle.
  const registered = new Map();
  const pi = { registerTool: (def) => registered.set(def.name, def) };
  landTool(pi);
  noChangeTool(pi);
  obstacleTool(pi);
  assert.ok(registered.get('land').parameters.properties.working_methods);
  assert.ok(registered.get('no_change').parameters.properties.working_methods);
  assert.equal(registered.get('obstacle').parameters.properties.working_methods, undefined);
});

test('land falls back to item_base_sha when staged base was pinned at HEAD', (t) => {
  const { dir, put, cwd, git } = landFixture(t);
  const base = git('rev-parse', 'HEAD');
  put('repo/work.txt', 'committed work\n');
  git('add', 'work.txt');
  git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'work');
  const head = git('rev-parse', 'HEAD');

  const laneDir = join(dir, 'lane-1');
  const durable = join(laneDir, 'runs', 'run-1');
  mkdirSync(durable, { recursive: true });

  const prevLaneRoot = process.env.TILLR_LANE_ROOT;
  const prevLaneId = process.env.TILLR_LANE_ID;
  t.after(() => {
    if (prevLaneRoot === undefined) delete process.env.TILLR_LANE_ROOT; else process.env.TILLR_LANE_ROOT = prevLaneRoot;
    if (prevLaneId === undefined) delete process.env.TILLR_LANE_ID; else process.env.TILLR_LANE_ID = prevLaneId;
  });
  delete process.env.TILLR_LANE_ROOT;
  delete process.env.TILLR_LANE_ID;

  // Without item_base_sha behind HEAD, HEAD == staged base is still rejected.
  assert.throws(
    () => executeLand('call-no-item-base', cwd, durable, head, () => [], undefined, '/actual/session.jsonl'),
    /HEAD is still the staged base/,
  );

  // With item_base_sha behind HEAD (e.g. after a between-node rebase), land falls back to item_base_sha and offers HEAD.
  writeFileSync(join(laneDir, 'item_base_sha'), `${base}\n`);
  const res = executeLand('call-item-base-fallback', cwd, durable, head, () => [], undefined, '/actual/session.jsonl');
  assert.equal(res.park, true);
  const recorded = JSON.parse(readFileSync(join(durable, 'landing-offer.json'), 'utf8'));
  assert.equal(recorded.commit, head);
  assert.equal(recorded.base, base);

  // A non-report-only refusal on HEAD is still enforced even when falling back to item_base_sha.
  unlinkSync(join(durable, 'landing-offer.json'));
  writeFileSync(join(durable, 'landing-state.json'), JSON.stringify({
    refused: [{ commit: head, answer: 'Criterion c1: failed' }],
  }));
  assert.throws(
    () => executeLand('call-refused-blocked', cwd, durable, head, () => [], undefined, '/actual/session.jsonl'),
    /This commit was already refused/,
  );
});

test('land yields to the event loop and retries when no instance row is recorded yet', async (t) => {
  const { cwd, base, change, offer } = landFixture(t);
  const dir = join(cwd, '..');
  const old = { ...process.env };
  t.after(() => { process.env = old; });

  const readyFlag = join(dir, 'instance-ready');
  const fakeBin = join(dir, 'tillr-run');
  writeFileSync(
    fakeBin,
    `#!/bin/sh
if [ "$1" = "pi-stop-at-gap" ] && [ "$2" = "--owed-wakes" ]; then
  if [ -f "${readyFlag}" ]; then
    printf "[]\\n"
    exit 0
  fi
  printf "no instance row for session s1 pid 1 since 100 in journal /tmp/j.sqlite\\n" >&2
  printf "null\\n"
  exit 0
fi
exit 0
`,
    { mode: 0o700 },
  );

  Object.assign(process.env, {
    YOLO_DURABLE_DIR: dir,
    TILLR_GOAL_BASE: base,
    BOARD_DRAIN_BRIEF: join(dir, 'brief.md'),
    TILLR_RUN_BIN: fakeBin,
    TILLR_OWED_WAKES_WAIT_MS: '2000',
  });
  change();

  const ctx = { cwd, sessionManager: { getSessionId: () => 's1', getSessionFile: () => '/actual/session.jsonl', getBranch: () => [] } };
  const tools = {};
  landTool({ on() {}, registerTool: (value) => { tools.land = value; } });

  // Simulate pi-background-tasks inserting its instance row on a deferred timer
  // in the same Node.js process while land is waiting.
  const timer = setTimeout(() => { writeFileSync(readyFlag, '1'); }, 150);
  t.after(() => clearTimeout(timer));

  const settled = await settle(tools.land.execute('call-retry', {}, undefined, undefined, ctx));
  assert.equal(settled.kind, 'result', settled.error?.message);
  assert.equal(settled.result.park, true);
  assert.equal(existsSync(offer), true);
  assert.equal(existsSync(join(dir, 'adapter-fault.json')), false);

  // If the instance row never appears within TILLR_OWED_WAKES_WAIT_MS, land faults as before.
  unlinkSync(offer);
  unlinkSync(readyFlag);
  process.env.TILLR_OWED_WAKES_WAIT_MS = '120';
  const failed = await settle(tools.land.execute('call-timeout', {}, undefined, undefined, ctx));
  assert.equal(failed.kind, 'failed');
  assert.match(failed.error.message, /no instance row for session s1/);
  assert.equal(existsSync(join(dir, 'adapter-fault.json')), true);

  // Non-transient journal errors fail immediately without retrying.
  const callsLog = join(dir, 'calls.log');
  writeFileSync(
    fakeBin,
    `#!/bin/sh
echo call >> "${callsLog}"
printf "cannot stat journal /tmp/missing.sqlite: no such file\\n" >&2
printf "null\\n"
`,
    { mode: 0o700 },
  );
  process.env.TILLR_OWED_WAKES_WAIT_MS = '5000';
  await assert.rejects(
    () => queryOwedWakesAsync(100, 'offering', 's1'),
    /cannot stat journal \/tmp\/missing\.sqlite/,
  );
  assert.equal(readFileSync(callsLog, 'utf8').trim().split('\n').length, 1, 'non-transient journal error must not retry');
});
