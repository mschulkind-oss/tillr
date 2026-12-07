import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { mkdtempSync, mkdirSync, readFileSync, rmSync, unlinkSync, writeFileSync, existsSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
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

test('stop-at-gap streams park without treating it as a settle or a pause gap', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'park-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const pause = join(dir, 'pause');
  const stream = '{"type":"session"}\n{"type":"parked","toolCallId":"call","toolName":"land"}\n';
  const r = spawnSync(tillrRunBin(), ['pi-stop-at-gap', pause, 'sh', '-c', 'printf %s "$1"; touch "$2"; sleep .2', 'sh', stream, pause], { encoding: 'utf8', timeout: 5000 });
  assert.equal(r.status, 0);
  assert.equal(r.stdout, stream);
});

test('stop-at-gap journal query names outstanding wake tasks and fails closed for an unknown process', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'wake-journal-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const journal = join(dir, 'journal.sqlite');
  execFileSync('python3', ['-c', `import sqlite3, sys
with sqlite3.connect(sys.argv[1]) as db:
    db.executescript('''
        CREATE TABLE instances(instance_id, process_id, started_at, disabled_at, pi_session_id);
        CREATE TABLE tasks(task_key, started_by_instance, completion_policy, ended_at);
        CREATE TABLE deliveries(delivery_key, task_key, wake_requested);
        CREATE TABLE delivery_events(delivery_key, event);
        INSERT INTO instances VALUES ('run', 123, 456, NULL, 'session'), ('previous', 99, 100, NULL, 'session'), ('other', 100, 100, NULL, 'other');
        INSERT INTO tasks VALUES ('owed', 'run', 'wake', NULL),
            ('prior-owed', 'previous', 'wake', NULL), ('other-owed', 'other', 'wake', NULL),
            ('observed', 'run', 'wake', 789), ('quiet', 'run', 'none', NULL);
        INSERT INTO deliveries VALUES ('delivery', 'observed', 1);
        INSERT INTO delivery_events VALUES ('delivery', 'observed');
    ''')`, journal]);
  const wakes = (pid) => JSON.parse(execFileSync(tillrRunBin(), ['pi-stop-at-gap', '--owed-wakes', pid, '456'], {
    env: { ...process.env, PI_BACKGROUND_TASK_JOURNAL: journal }, encoding: 'utf8',
  }));
  assert.deepEqual(wakes('123'), ['owed', 'prior-owed']);
  assert.equal(wakes('124'), null);
});

test('land and obstacle succeed when another container registered the same process id', async (t) => {
  const { cwd, base, change, offer } = landFixture(t);
  const dir = join(cwd, '..');
  const old = { ...process.env };
  t.after(() => { process.env = old; });
  change();
  const journal = join(dir, 'journal.sqlite');
  const now = Date.now();
  execFileSync('python3', ['-c', `import sqlite3, sys
with sqlite3.connect(sys.argv[1]) as db:
    db.executescript('''
        CREATE TABLE instances(instance_id, process_id, started_at, disabled_at, pi_session_id);
        CREATE TABLE tasks(task_key, started_by_instance, completion_policy, ended_at);
        CREATE TABLE deliveries(delivery_key, task_key, wake_requested);
        CREATE TABLE delivery_events(delivery_key, event);
    ''')
    db.execute("INSERT INTO instances VALUES ('this-inst', ?, ?, NULL, 'sess-this')", (int(sys.argv[2]), int(sys.argv[3])))
    db.execute("INSERT INTO instances VALUES ('other-inst', ?, ?, NULL, 'sess-other')", (int(sys.argv[2]), int(sys.argv[3]) + 1))
    db.execute("INSERT INTO tasks VALUES ('other-wake', 'other-inst', 'wake', NULL)")
`, journal, String(process.pid), String(now)]);

  Object.assign(process.env, {
    YOLO_DURABLE_DIR: dir,
    TILLR_GOAL_BASE: base,
    PI_BACKGROUND_TASK_JOURNAL: journal,
  });
  const ctx = { cwd, sessionManager: { getSessionId: () => 'sess-this', getSessionFile: () => '/actual/session.jsonl', getBranch: () => [] } };
  const tools = {};
  landTool({ on() {}, registerTool: value => { tools.land = value; } });
  obstacleTool({ on() {}, registerTool: value => { tools.obstacle = value; } });

  let settled = await settle(tools.land.execute('call-land', {}, undefined, undefined, ctx));
  assert.equal(settled.kind, 'result', settled.error?.message);
  assert.equal(settled.result.park, true);
  rmSync(offer);

  settled = await settle(tools.obstacle.execute('call-obstacle', { kind: 'owner', question: 'which?' }, undefined, undefined, ctx));
  assert.equal(settled.kind, 'result', settled.error?.message);
  assert.equal(settled.result.park, true);
  rmSync(offer);

  execFileSync('python3', ['-c', `import sqlite3, sys
with sqlite3.connect(sys.argv[1]) as db:
    db.execute("INSERT INTO tasks VALUES ('this-wake', 'this-inst', 'wake', NULL)")
`, journal]);
  settled = await settle(tools.land.execute('call-land-2', {}, undefined, undefined, ctx));
  assert.equal(settled.kind, 'failed');
  assert.match(settled.error.message, /this-wake/);
  settled = await settle(tools.obstacle.execute('call-obstacle-2', { kind: 'owner', question: 'which?' }, undefined, undefined, ctx));
  assert.equal(settled.kind, 'failed');
  assert.match(settled.error.message, /this-wake/);
});

test('resumed session is not held by a finished wake task from a dead process, but still held by running or live-process wakes', async (t) => {
  const { cwd, base, change, offer } = landFixture(t);
  const dir = join(cwd, '..');
  const old = { ...process.env };
  t.after(() => { process.env = old; });
  change();
  const journal = join(dir, 'journal.sqlite');
  const now = Date.now();
  const priorStart = now - 60_000;
  const runSql = (sql, ...args) => execFileSync('python3', ['-c', `import sqlite3, sys
with sqlite3.connect(sys.argv[1]) as db:
    db.execute(sys.argv[2], sys.argv[3:])`, journal, sql, ...args]);
  execFileSync('python3', ['-c', `import sqlite3, sys
with sqlite3.connect(sys.argv[1]) as db:
    db.executescript('''
        CREATE TABLE instances(instance_id, process_id, started_at, disabled_at, pi_session_id);
        CREATE TABLE tasks(task_key, started_by_instance, completion_policy, ended_at);
        CREATE TABLE deliveries(delivery_key, task_key, wake_requested);
        CREATE TABLE delivery_events(delivery_key, event);
    ''')
    db.execute("INSERT INTO instances VALUES ('previous', ?, ?, NULL, 'session')", (int(sys.argv[2]), int(sys.argv[3])))
    db.execute("INSERT INTO instances VALUES ('current', ?, ?, NULL, 'session')", (int(sys.argv[4]), int(sys.argv[5])))
    # Earlier process died after these wake tasks finished, before observing completion.
    db.execute("INSERT INTO tasks VALUES ('prior-ended-no-delivery', 'previous', 'wake', ?)", (int(sys.argv[3]) + 500,))
    db.execute("INSERT INTO tasks VALUES ('prior-ended-enqueued', 'previous', 'wake', ?)", (int(sys.argv[3]) + 600,))
    db.execute("INSERT INTO deliveries VALUES ('d-prior', 'prior-ended-enqueued', 1)")
    db.execute("INSERT INTO delivery_events VALUES ('d-prior', 'enqueued')")
`, journal, String(process.pid + 1), String(priorStart), String(process.pid), String(now)]);

  Object.assign(process.env, {
    YOLO_DURABLE_DIR: dir,
    TILLR_GOAL_BASE: base,
    PI_BACKGROUND_TASK_JOURNAL: journal,
  });
  const ctx = { cwd, sessionManager: { getSessionFile: () => '/actual/session.jsonl', getBranch: () => [] } };
  const tools = {};
  landTool({ on() {}, registerTool: value => { tools.land = value; } });
  obstacleTool({ on() {}, registerTool: value => { tools.obstacle = value; } });

  // Criterion 5: land and obstacle are no longer refused for the dead process's finished tasks.
  let settled = await settle(tools.land.execute('call-land', {}, undefined, undefined, ctx));
  assert.equal(settled.kind, 'result', settled.error?.message);
  assert.equal(settled.result.park, true);
  rmSync(offer);

  settled = await settle(tools.obstacle.execute('call-obstacle', { kind: 'owner', question: 'which?' }, undefined, undefined, ctx));
  assert.equal(settled.kind, 'result', settled.error?.message);
  assert.equal(settled.result.park, true);
  rmSync(offer);

  // Criterion 6a: a wake task that finished in the live process without being observed still holds the session.
  runSql("INSERT INTO tasks VALUES ('live-ended-unobserved', 'current', 'wake', ?)", String(now + 1));
  settled = await settle(tools.land.execute('call-land-2', {}, undefined, undefined, ctx));
  assert.equal(settled.kind, 'failed');
  assert.match(settled.error.message, /live-ended-unobserved/);
  settled = await settle(tools.obstacle.execute('call-obstacle-2', { kind: 'owner', question: 'which?' }, undefined, undefined, ctx));
  assert.equal(settled.kind, 'failed');
  assert.match(settled.error.message, /live-ended-unobserved/);
  runSql("DELETE FROM tasks WHERE task_key = 'live-ended-unobserved'");

  // Criterion 6b: a wake task still running (even from the earlier process) still holds the session.
  runSql("INSERT INTO tasks VALUES ('prior-still-running', 'previous', 'wake', NULL)");
  settled = await settle(tools.land.execute('call-land-3', {}, undefined, undefined, ctx));
  assert.equal(settled.kind, 'failed');
  assert.match(settled.error.message, /prior-still-running/);
  settled = await settle(tools.obstacle.execute('call-obstacle-3', { kind: 'owner', question: 'which?' }, undefined, undefined, ctx));
  assert.equal(settled.kind, 'failed');
  assert.match(settled.error.message, /prior-still-running/);
});

test('obstacle accepts all six kinds, rejects missing required fields, and replays answers', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'obstacle-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const cwd = join(dir, 'repo');
  mkdirSync(cwd);
  const git = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8' }).trim();
  git('init', '-q');
  writeFileSync(join(cwd, 'in'), 'base');
  git('add', 'in');
  git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'test');
  const base = git('rev-parse', 'HEAD');
  const put = (name, data) => writeFileSync(join(dir, name), data);
  const offer = join(dir, 'landing-offer.json');
  const run = (args, { id = 'call', wakes = () => [], answered, transcript = '/actual/session.jsonl', attempted } = {}) =>
    executeObstacle(id, args, cwd, dir, base, wakes, answered, transcript, attempted);

  for (const args of [
    { kind: 'definition', criteria: 'c1', evidence: 'contradicts tree' },
    { kind: 'definition', criteria: 'c1', evidence: 'contradicts tree', decisions: 'D-1, d.md#R-2' },
    { kind: 'trunk', checks: 'go-build', base: '0123456789ab' },
    { kind: 'tooling', command: 'go test ./...', evidence: 'timed out', paths: 'tools/a_test.go' },
    { kind: 'seat', tried: 'two designs', missing: 'cannot keep both locks' },
    { kind: 'access', missing: 'AWS_PROFILE', evidence: 'no credentials' },
    { kind: 'owner', question: 'which option should we ship?' },
    { kind: 'delivery', fork: 'pi' },
  ]) {
    rmSync(offer, { force: true });
    const res = run(args, { attempted: () => true });
    assert.equal(res.park, true, args.kind);
    const recorded = JSON.parse(readFileSync(offer, 'utf8'));
    assert.equal(recorded.tool, 'obstacle');
    assert.equal(recorded.base, base);
    assert.equal(recorded.obstacle.kind, args.kind);
  }
  rmSync(offer, { force: true });

  for (const [args, pattern] of [
    [{ kind: 'unknown' }, /Invalid obstacle kind/],
    [{ kind: 'fence', paths: 'tools/a.go', evidence: 'outside' }, /Invalid obstacle kind/],
    [{ kind: 'definition', criteria: 'c1' }, /missing required field.*evidence/],
    [{ kind: 'trunk', checks: 'go-build' }, /missing required field.*base/],
    [{ kind: 'tooling', command: 'go test', evidence: 'hung' }, /missing required field.*paths/],
    [{ kind: 'seat', missing: 'something' }, /missing required field.*tried/],
    [{ kind: 'access', missing: 'AWS_PROFILE' }, /missing required field.*evidence/],
    [{ kind: 'access', evidence: 'no credentials' }, /missing required field.*missing/],
    [{ kind: 'owner' }, /missing required field.*question/],
    [{ kind: 'delivery' }, /missing required field.*fork/],
    [{ kind: 'delivery', fork: 'pi tillr-pi' }, /one fork name/],
    [{ kind: 'delivery', fork: '.forks/pi' }, /one fork name/],
  ]) {
    assert.throws(() => run(args, { attempted: () => true }), pattern);
    assert.equal(existsSync(offer), false);
  }
  assert.throws(() => run({ kind: 'seat', tried: 'read files', missing: 'impl' }), /names no attempt/);
  assert.equal(existsSync(offer), false);

  const answer = { call_id: 'call', kind: 'obstacle-answer', text: 'Design answer commit: abc' };
  put('landing-answer.json', JSON.stringify(answer));
  assert.deepEqual(run({ kind: 'definition', criteria: 'c1', evidence: 'e' }), {
    content: [{ type: 'text', text: answer.text }],
    details: answer,
    isError: true,
  });

  let registered;
  obstacleTool({ registerTool: (value) => { registered = value; } });
  assert.equal(registered.name, 'obstacle');
  assert.deepEqual(registered.parameters.required, ['kind']);
  assert.deepEqual(registered.parameters.properties.kind.enum, ['access', 'definition', 'delivery', 'owner', 'seat', 'tooling', 'trunk']);
});

test('land refuses committed unformatted Go files with their names until formatted', (t) => {
  const { cwd, git, land, offer, refuses } = landFixture(t);
  const repoRoot = fileURLToPath(new URL('../../../../../', import.meta.url));
  writeFileSync(join(cwd, '.justfile'), readFileSync(join(repoRoot, '.justfile')));
  mkdirSync(join(cwd, 'tools/gate/checks'), { recursive: true });
  writeFileSync(join(cwd, 'tools/gate/checks/format.json'), readFileSync(join(repoRoot, 'tools/gate/checks/format.json')));
  mkdirSync(join(cwd, 'tools/example'), { recursive: true });
  writeFileSync(join(cwd, 'tools/example/unformatted.go'), 'package example\nfunc bad(){println(1)}\n');
  git('add', '.justfile', 'tools/gate/checks/format.json', 'tools/example/unformatted.go');
  git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'unformatted');
  refuses(() => land(), /tools\/example\/unformatted\.go/);
  execFileSync('just', ['format'], { cwd });
  git('add', 'tools/example/unformatted.go');
  git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-q', '--amend', '--no-edit');
  assert.equal(land().park, true);
  assert.equal(existsSync(offer), true);
});

test('land succeeds invoking just format when TMPDIR points to a missing directory or regular file', (t) => {
  const { dir, cwd, git, land, offer } = landFixture(t);
  const repoRoot = fileURLToPath(new URL('../../../../../', import.meta.url));
  writeFileSync(join(cwd, '.justfile'), readFileSync(join(repoRoot, '.justfile')));
  mkdirSync(join(cwd, 'tools/gate/checks'), { recursive: true });
  writeFileSync(join(cwd, 'tools/gate/checks/format.json'), readFileSync(join(repoRoot, 'tools/gate/checks/format.json')));
  mkdirSync(join(cwd, 'tools/example'), { recursive: true });
  writeFileSync(join(cwd, 'tools/example/formatted.go'), 'package example\n\nfunc ok() { println(1) }\n');
  git('add', '.justfile', 'tools/gate/checks/format.json', 'tools/example/formatted.go');
  git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'formatted');

  const prevTmp = process.env.TMPDIR;
  t.after(() => {
    if (prevTmp === undefined) delete process.env.TMPDIR;
    else process.env.TMPDIR = prevTmp;
  });

  const missingTmp = join(dir, 'tr-438667-1');
  process.env.TMPDIR = missingTmp;
  assert.equal(land().park, true);
  assert.equal(existsSync(offer), true);
  assert.equal(existsSync(missingTmp), true);

  rmSync(offer, { force: true });
  const fileTmp = join(dir, 'not-a-dir');
  writeFileSync(fileTmp, 'x\n');
  process.env.TMPDIR = fileTmp;
  assert.equal(land().park, true);
  assert.equal(existsSync(offer), true);
});

test('no_change validates clean base and finding, parks offer, and rejects repeats', (t) => {
  const { dir, cwd, base, git, offer, put } = landFixture(t);
  const run = (args, id = 'nc-1') => executeNoChange(id, args, cwd, dir, base, () => [], () => false, '/t.jsonl');
  assert.throws(() => run({ cause: 'c' }), /missing required field.*evidence/);
  const finding = { cause: 'sibling fix', evidence: 'go test passed', why_no_change: 'already green' };
  assert.equal(run(finding).park, true);
  const written = JSON.parse(readFileSync(offer, 'utf8'));
  assert.deepEqual(written, { call_id: 'nc-1', tool: 'no_change', base, finding, transcript: '/t.jsonl' });
  rmSync(offer, { force: true });

  put('landing-state.json', JSON.stringify({ refused: [{ tool: 'no_change', base, finding, answer: 'need proof' }] }));
  assert.throws(() => run(finding, 'nc-2'), /already refused/);
  rmSync(join(dir, 'landing-state.json'), { force: true });

  writeFileSync(join(cwd, 'dirty.txt'), 'x\n');
  assert.throws(() => run(finding, 'nc-3'), /not clean/);
  git('add', 'dirty.txt');
  git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'change');
  assert.throws(() => run(finding, 'nc-4'), /commit exists at HEAD/);

  let registered;
  noChangeTool({ registerTool: (v) => { registered = v; } });
  assert.equal(registered.name, 'no_change');
});

test('unreadable journal fails land and obstacle with journal path and reason, writes adapter-fault, and stops keep-going nudges', async (t) => {
  const { cwd, base, change, offer } = landFixture(t);
  const dir = join(cwd, '..');
  const journal = join(dir, 'journal.sqlite');
  writeFileSync(journal, 'not a sqlite database\n');
  writeFileSync(join(dir, 'brief.md'), '# brief\n');
  const old = { ...process.env };
  t.after(() => { process.env = old; });
  change();
  Object.assign(process.env, {
    YOLO_DURABLE_DIR: dir,
    TILLR_GOAL_BASE: base,
    TILLR_CALL_SUSPENDS: '1',
    TILLR_RUN_BIN: tillrRunBin(),
    BOARD_DRAIN_BRIEF: join(dir, 'brief.md'),
    PI_BACKGROUND_TASK_JOURNAL: journal,
  });
  const ctx = { cwd, sessionManager: { getSessionFile: () => '/actual/session.jsonl', getBranch: () => [] } };
  const tools = {};
  const handlers = {};
  landTool({ on() {}, registerTool: (v) => { tools.land = v; } });
  obstacleTool({ on() {}, registerTool: (v) => { tools.obstacle = v; } });
  keepGoing({
    on: (name, fn) => { handlers[name] = fn; },
    exec: async () => ({ code: 0, stdout: '', stderr: '' }),
  });

  // Actionable refusal (e.g. uncommitted file) still triggers keep-going nudge and writes no adapter-fault.
  writeFileSync(join(cwd, 'dirty.txt'), 'x\n');
  let settled = await settle(tools.land.execute('call-dirty', {}, undefined, undefined, ctx));
  assert.equal(settled.kind, 'failed');
  assert.match(settled.error.message, /dirty\.txt/);
  assert.equal(existsSync(join(dir, 'adapter-fault.json')), false);
  handlers.agent_end({ messages: [{ role: 'assistant', stopReason: 'stop', content: [{ type: 'text', text: 'stopped' }] }] });
  let nudge = await handlers.agent_before_settle({ outcome: 'completed', entries: [] });
  assert.equal(nudge?.continue, true);
  assert.match(nudge.entries[0].content, /ended without calling `land` or `obstacle`/);
  rmSync(join(cwd, 'dirty.txt'));

  // Unreadable journal: land still refuses, names the journal path and reason, writes adapter-fault.json, and keep-going stops nudging.
  settled = await settle(tools.land.execute('call-land', {}, undefined, undefined, ctx));
  assert.equal(settled.kind, 'failed');
  assert.equal(existsSync(offer), false);
  assert.ok(settled.error.message.includes(journal), `expected journal path ${journal} in error: ${settled.error.message}`);
  assert.match(settled.error.message, /not a database|cannot (?:open|query) journal/i);

  const faultPath = join(dir, 'adapter-fault.json');
  assert.equal(existsSync(faultPath), true, 'adapter-fault.json should be written');
  const fault = JSON.parse(readFileSync(faultPath, 'utf8'));
  assert.equal(fault.call_id, 'call-land');
  assert.ok(String(fault.detail).includes(journal), `expected journal path in fault detail: ${fault.detail}`);

  nudge = await handlers.agent_before_settle({ outcome: 'completed', entries: [] });
  assert.equal(nudge, undefined, 'keep-going must not nudge after adapter-fault.json is written');

  // obstacle also refuses with journal path and reason.
  settled = await settle(tools.obstacle.execute('call-obs', { kind: 'owner', question: 'which?' }, undefined, undefined, ctx));
  assert.equal(settled.kind, 'failed');
  assert.equal(existsSync(offer), false);
  assert.ok(settled.error.message.includes(journal), `expected journal path ${journal} in obstacle error: ${settled.error.message}`);
});

