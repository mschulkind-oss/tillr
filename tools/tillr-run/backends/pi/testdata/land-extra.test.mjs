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

test('keep-going nudges a plain ending for land without inspecting git', (t) => {
  const old = { ...process.env };
  t.after(() => { process.env = old; });
  process.env.TILLR_GOAL_BASE = 'base';
  process.env.TILLR_CALL_SUSPENDS = '1';
  process.env.TILLR_OWED_WAKES_WAIT_MS = '0';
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
  const sessionDirName = `--${dir.slice(1).replaceAll('/', '-')}--`;
  mkdirSync(join(dir, 'sessions', sessionDirName), { recursive: true });
  put(`sessions/${sessionDirName}/timestamp_id.jsonl`, JSON.stringify({ type: 'session', id: 'id', cwd: dir }) + '\n');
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

