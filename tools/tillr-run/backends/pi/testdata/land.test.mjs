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

const adapter = fileURLToPath(new URL('../', import.meta.url));
const tillrRunDir = fileURLToPath(new URL('../../../', import.meta.url));
let builtRunDir;
let builtRunBin;

function tillrRunBin() {
  if (!builtRunBin) {
    const scratchBase = process.env.YOLO_DURABLE_DIR || tmpdir();
    mkdirSync(scratchBase, { recursive: true });
    builtRunDir = mkdtempSync(join(scratchBase, 'tillr-run-bin-'));
    builtRunBin = join(builtRunDir, 'tillr-run');
    execFileSync('go', ['build', '-o', builtRunBin, '.'], { cwd: tillrRunDir, stdio: 'inherit' });
    process.env.TILLR_RUN_BIN = builtRunBin;
  }
  return builtRunBin;
}

test.before(() => {
  tillrRunBin();
});

test.after(() => {
  if (builtRunDir) {
    rmSync(builtRunDir, { recursive: true, force: true });
  }
});

function landFixture(t) {
  const dir = mkdtempSync(join(tmpdir(), 'land-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const cwd = join(dir, 'repo');
  mkdirSync(cwd);
  const git = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8' }).trim();
  const commit = () => git('-c', 'user.name=Test', '-c', 'user.email=test@example.org', 'commit', '-qm', 'test');
  const put = (name, data) => writeFileSync(join(dir, name), data);
  const state = (value) => put('landing-state.json', JSON.stringify(value));
  git('init', '-q');
  put('repo/in', 'base'); git('add', 'in'); commit();
  const base = git('rev-parse', 'HEAD');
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
const settle = (execution) => execution.then((result) => ({ kind: 'result', result }), (error) => ({ kind: 'failed', error }));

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

test('keep-going nudges a plain ending for land without inspecting git', (t) => {
  const old = { ...process.env };
  t.after(() => { process.env = old; });
  process.env.TILLR_GOAL_BASE = 'base';
  process.env.TILLR_CALL_SUSPENDS = '1';
  const handlers = {};
  keepGoing({ on: (name, fn) => { handlers[name] = fn; } });
  handlers.agent_end({ messages: [{ role: 'assistant', stopReason: 'stop' }] });
  return handlers.agent_before_settle({ outcome: 'completed' }).then(result => {
    assert.equal(result.continue, true);
    assert.match(result.entries[0].content, /without calling `land`/);
  });
});

test('keep-going tells a builder to wait instead of pushing for land while a command it started is still running', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'keep-going-wait-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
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
    db.execute("INSERT INTO instances VALUES ('inst-1', ?, ?, NULL, 'sess-wait')", (int(sys.argv[2]), int(sys.argv[3])))
    db.execute("INSERT INTO tasks VALUES ('test-run', 'inst-1', 'wake', NULL)")
`, journal, String(process.pid), String(now)]);

  const old = { ...process.env };
  t.after(() => { process.env = old; });
  Object.assign(process.env, {
    TILLR_GOAL_BASE: 'base',
    TILLR_CALL_SUSPENDS: '1',
    TILLR_RUN_BIN: tillrRunBin(),
    PI_BACKGROUND_TASK_JOURNAL: journal,
  });
  const handlers = {};
  keepGoing({ on: (name, fn) => { handlers[name] = fn; } });
  const ctx = { sessionManager: { getSessionId: () => 'sess-wait' } };
  handlers.agent_end({ messages: [{ role: 'assistant', stopReason: 'stop', content: [{ type: 'text', text: 'Waiting for test-run.' }] }] });
  let result = await handlers.agent_before_settle({ outcome: 'completed', entries: [] }, ctx);
  assert.equal(result?.continue, true);
  assert.match(result.entries[0].content, /wait/i);
  assert.match(result.entries[0].content, /test-run/);
  assert.doesNotMatch(result.entries[0].content, /You ended without calling `land`/);

  execFileSync('python3', ['-c', `import sqlite3, sys
with sqlite3.connect(sys.argv[1]) as db:
    db.execute("UPDATE tasks SET ended_at = ? WHERE task_key = 'test-run'", (int(sys.argv[2]),))
    db.execute("INSERT INTO deliveries VALUES ('del-1', 'test-run', 1)")
    db.execute("INSERT INTO delivery_events VALUES ('del-1', 'observed')")
`, journal, String(now + 100)]);
  result = await handlers.agent_before_settle({ outcome: 'completed', entries: [] }, ctx);
  assert.equal(result?.continue, true);
  assert.match(result.entries[0].content, /You ended without calling `land`/);
});

test('run-pi keeps footer argv and opens an answer session without stdin', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'run-pi-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const put = (name, value, options) => writeFileSync(join(dir, name), value, options);
  mkdirSync(join(dir, 'yolo-patched', 'pi-subagents'), { recursive: true });
  mkdirSync(join(dir, 'yolo-patched', 'pi-background-tasks'), { recursive: true });
  const brief = '- **Target:** test (lane worktree)\n' + ['Header', 'Task', 'Scope and boundaries', 'Seats', 'Settled decisions', 'Facts carried', 'Method', 'Verification commands', 'Report shape', 'Stop conditions'].map(heading => `## ${heading}\n`).join('');
  put('brief.md', brief);
  put('base_sha', 'base\n');
  put('brace-literals', '0\n');
  put('ending-capability', 'footer\n');
  put('pi', '#!/bin/sh\nprintf "%s\\n" "$@"\nprintf "STDIN:"\ncat\n', { mode: 0o700 });
  const run = (resumePrompt = join(dir, 'brief.md')) => {
    const r = spawnSync(join(adapter, 'run-pi'), ['--backend', 'pi', '--effort', 'low', '--model', 'model', '--brief', 'brief.md', '--session-id', 'id'], {
      cwd: dir, encoding: 'utf8', env: { ...process.env, TILLR_PI_FEATURES: 'parked-tool-calls', PATH: `${dir}:${process.env.PATH}`, PI_CODING_AGENT_DIR: dir,
        YOLO_DURABLE_DIR: dir, TILLR_SESSION_MODE: 'resume', TILLR_PAUSE_REQUEST: '', TILLR_READ_ONLY_GROUP: '', TILLR_RESUME_PROMPT_FILE: resumePrompt },
    });
    assert.equal(r.status, 0, r.stderr || String(r.error ?? ''));
    return r.stdout;
  };
  const footer = `--print\n--mode\njson\n--model\nmodel\n--thinking\nlow\n--session\nid\n-e\n${adapter}keep-going.ts\n--no-extensions\n--no-skills\n--no-context-files\n--no-prompt-templates\n-e\n${join(dir, 'yolo-patched', 'pi-subagents')}\n-e\n${join(dir, 'yolo-patched', 'pi-background-tasks')}\nSTDIN:${brief}`;
  assert.equal(run(), footer);
  put('ending-capability', 'call-suspends\n');
  put('brief.md', brief.replace('## Report shape', '## Finishing'));
  const chosen = footer.replace('## Report shape', '## Finishing').replace('--no-extensions', `-e\n${adapter}land.ts\n-e\n${adapter}obstacle.ts\n-e\n${adapter}surface_work.ts\n-e\n${adapter}rebase_trunk.ts\n--no-extensions`);
  assert.equal(run(), chosen);
  put('landing-answer.json', JSON.stringify({ call_id: 'call', text: 'answer' }));
  put('session.jsonl', [JSON.stringify({ type: 'session', id: 's' }), JSON.stringify({ type: 'message', id: 'a', parentId: null, message: { role: 'assistant', content: [{ type: 'toolCall', id: 'call' }] } })].join('\n') + '\n');
  put('landing-transcript', join(dir, 'session.jsonl'));
  assert.equal(run(''), chosen.replace(/STDIN:.*/s, 'STDIN:'));
  assert.equal(readFileSync(join(dir, 'landing-delivery'), 'utf8').trim(), 'tool-result');
});

function answerLaunchFixture(t) {
  const dir = mkdtempSync(join(tmpdir(), 'run-pi-answer-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const put = (name, value, options) => writeFileSync(join(dir, name), value, options);
  mkdirSync(join(dir, 'yolo-patched', 'pi-subagents'), { recursive: true });
  mkdirSync(join(dir, 'yolo-patched', 'pi-background-tasks'), { recursive: true });
  put('brief.md', '- **Target:** test (lane worktree)\n' + ['Header', 'Task', 'Scope and boundaries', 'Seats', 'Settled decisions', 'Facts carried', 'Method', 'Verification commands', 'Finishing', 'Stop conditions'].map(heading => `## ${heading}\n`).join(''));
  put('base_sha', 'base\n'); put('brace-literals', '0\n'); put('ending-capability', 'call-suspends\n');
  put('landing-answer.json', JSON.stringify({ call_id: 'call', text: 'answer text\nnext line' }));
  put('landing-transcript', join(dir, 'session.jsonl'));
  put('pi', `#!/bin/sh\nprintf '%s\\n' "$(cat landing-delivery)" >> launches\nprintf '%s\\n' "$(cat)" >> launches\nif [ "$(cat landing-delivery)" = tool-result ]; then\n  case "\${FAIL_MODE:-}" in\n    refusal) printf '%s\\n' '{"type":"error","message":"No unanswered tool call or trailing tool result to continue"}'; exit 1 ;;\n    other) echo unrelated; exit 7 ;;\n  esac\nfi\n`, { mode: 0o700 });
  const call = { type: 'message', id: 'a', parentId: null, message: { role: 'assistant', content: [{ type: 'toolCall', id: 'call' }] } };
  const result = { type: 'message', id: 'b', parentId: 'a', message: { role: 'toolResult', toolCallId: 'call' } };
  const other = { type: 'message', id: 'c', parentId: 'b', message: { role: 'toolResult', toolCallId: 'other' } };
  const compact = { type: 'compaction', id: 'c', parentId: 'a' };
  const run = (entries, mode = '') => {
    rmSync(join(dir, 'launches'), { force: true });
    if (entries !== null) put('session.jsonl', [JSON.stringify({ type: 'session', id: 's' }), ...entries.map(JSON.stringify)].join('\n') + '\n');
    return spawnSync(join(adapter, 'run-pi'), ['--backend', 'pi', '--effort', 'low', '--model', 'model', '--brief', 'brief.md', '--session-id', 'id'], {
      cwd: dir, encoding: 'utf8', env: { ...process.env, TILLR_PI_FEATURES: 'parked-tool-calls', PATH: `${dir}:${process.env.PATH}`, PI_CODING_AGENT_DIR: dir, YOLO_DURABLE_DIR: dir,
        TILLR_SESSION_MODE: 'resume', TILLR_PAUSE_REQUEST: '', TILLR_READ_ONLY_GROUP: '', TILLR_RESUME_PROMPT_FILE: '', FAIL_MODE: mode },
    });
  };
  return { dir, put, call, result, other, compact, run };
}

test('transcript no longer holds the unanswered call: refuse with call-not-held', (t) => {
  const { dir, call, result, other, compact, run } = answerLaunchFixture(t);
  for (const entries of [[call, result, other], [call, compact]]) {
    const r = run(entries); assert.equal(r.status, 2);
    assert.match(r.stderr, /call-not-held/);
    assert.equal(readFileSync(join(dir, 'landing-delivery'), 'utf8').trim(), 'call-not-held');
    assert.equal(existsSync(join(dir, 'launches')), false);
  }
});

test('process dies after saving the result: continue from the trailing result', (t) => {
  const { dir, call, result, run } = answerLaunchFixture(t);
  let r = run([call, result]); assert.equal(r.status, 0, r.stderr);
  assert.equal(readFileSync(join(dir, 'launches'), 'utf8'), 'tool-result\n\n');
});

test('missing transcript path: refuse with call-not-held instead of message', (t) => {
  const { dir, call, run } = answerLaunchFixture(t);
  rmSync(join(dir, 'landing-transcript'));
  const r = run([call]); assert.equal(r.status, 2);
  assert.match(r.stderr, /call-not-held/);
  assert.equal(readFileSync(join(dir, 'landing-delivery'), 'utf8').trim(), 'call-not-held');
  assert.equal(existsSync(join(dir, 'launches')), false);
});

test('recorded transcript is gone: refuse the resume before launching Pi', (t) => {
  const { dir, run } = answerLaunchFixture(t);
  const r = run(null);
  assert.equal(r.status, 1);
  assert.match(r.stderr, /Pi landing transcript not found/);
  assert.equal(existsSync(join(dir, 'launches')), false);
  assert.equal(existsSync(join(dir, 'landing-delivery')), false);
});

test('stored transcript with old session-root prefix resolves under current session root', (t) => {
  const { dir, put, call, run } = answerLaunchFixture(t);
  const rel = join('--workspace-old--', 'session.jsonl');
  mkdirSync(join(dir, 'sessions', '--workspace-old--'), { recursive: true });
  put(join('sessions', rel), [JSON.stringify({ type: 'session', id: 's' }), JSON.stringify(call)].join('\n') + '\n');
  put('landing-transcript', join('/old-session-root/agent/sessions', rel) + '\n');
  const r = run(null);
  assert.equal(r.status, 0, r.stderr);
  assert.equal(readFileSync(join(dir, 'launches'), 'utf8'), 'tool-result\n\n');
  assert.equal(readFileSync(join(dir, 'landing-delivery'), 'utf8').trim(), 'tool-result');
  assert.equal(readFileSync(join(dir, 'landing-transcript'), 'utf8').trim(), join(dir, 'sessions', rel));
});

test('harness refuses promptless continuation: record call-not-held without retrying as message', (t) => {
  const { dir, put, call, run } = answerLaunchFixture(t);
  let r = run([call], 'refusal'); assert.equal(r.status, 1);
  assert.equal(readFileSync(join(dir, 'launches'), 'utf8'), 'tool-result\n\n');
  assert.equal(readFileSync(join(dir, 'landing-delivery'), 'utf8').trim(), 'call-not-held');
  assert.match(readFileSync(join(dir, 'stream.err'), 'utf8'), /No unanswered tool call or trailing tool result to continue/);
  r = run([call], 'other'); assert.equal(r.status, 7, r.stderr);
  assert.equal(readFileSync(join(dir, 'launches'), 'utf8'), 'tool-result\n\n');
  assert.equal(readFileSync(join(dir, 'landing-delivery'), 'utf8').trim(), 'tool-result');
  put('landing-answer.json', '{}');
  r = run([call]); assert.equal(r.status, 2); assert.equal(existsSync(join(dir, 'launches')), false);
});

test('land and obstacle refuse in-session when pi has no session file (P26)', async (t) => {
  const { cwd, base, change } = landFixture(t);
  change();
  const dir = join(cwd, '..');
  const old = { ...process.env };
  t.after(() => { process.env = old; });
  Object.assign(process.env, { YOLO_DURABLE_DIR: dir, TILLR_GOAL_BASE: base });
  const ctx = { cwd, sessionManager: { getSessionFile: () => undefined, getBranch: () => [] } };
  const tools = {};
  landTool({ on() {}, registerTool: value => { tools.land = value; } });
  obstacleTool({ on() {}, registerTool: value => { tools.obstacle = value; } });
  let settled = await settle(tools.land.execute('call', {}, undefined, undefined, ctx));
  assert.equal(settled.kind, 'failed');
  assert.match(settled.error.message, /no session file/);
  settled = await settle(tools.obstacle.execute('call', { kind: 'owner', question: 'which?' }, undefined, undefined, ctx));
  assert.equal(settled.kind, 'failed');
  assert.match(settled.error.message, /no session file/);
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

  assert.throws(
    () => executeLand('c1', cwd, dir, base, () => [], () => false, '/actual/session.jsonl', [{ reason: 'other-seat', evidence: 'ev' }]),
    /quote or criterion_id/,
  );
  assert.throws(
    () => executeLand('c1', cwd, dir, base, () => [], () => false, '/actual/session.jsonl', [{ criterion_id: 'c5', reason: 'bad', evidence: 'ev' }]),
    /reason must be one of/,
  );
  assert.throws(
    () => executeLand('c1', cwd, dir, base, () => [], () => false, '/actual/session.jsonl', [{ quote: 'x', reason: 'other-seat', evidence: '   ' }]),
    /evidence must be non-empty/,
  );
  assert.equal(existsSync(offer), false);

  const entries = [
    { quote: 'Mark slice built.', reason: 'other-seat', evidence: 'only design marks slices built' },
    { criterion_id: 'c5', reason: 'tree-does-not-establish', evidence: 'missing table' },
  ];
  const res = executeLand('c-ok', cwd, dir, base, () => [], () => false, '/tmp/sess.jsonl', entries);
  assert.equal(res.park, true);
  const recorded = JSON.parse(readFileSync(offer, 'utf8'));
  assert.equal(recorded.commit, head);
  assert.deepEqual(recorded.left_undone, entries);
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
