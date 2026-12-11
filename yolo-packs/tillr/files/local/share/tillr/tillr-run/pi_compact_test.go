package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPiCompactByIDReportsMeasurements(t *testing.T) {
	for _, mode := range []string{"success", "refused", "wrong-session", "no-usage", "missing-tokens", "exit", "journal"} {
		t.Run(mode, func(t *testing.T) {
			dir := scratch(t, "pi-compact")
			binDir := filepath.Join(dir, "bin")
			capture := filepath.Join(dir, "commands")
			writeExecutable(t, filepath.Join(binDir, "pi"), `#!/usr/bin/env python3
import json,os,sys
assert sys.argv[1:5] == ['--mode','rpc','--session','11111111-1111-4111-8111-111111111111'],sys.argv
mode=os.environ['COMPACT_MODE']
for line in sys.stdin.buffer:
 c=json.loads(line)
 with open(os.environ['CAPTURE'],'a') as f: f.write(c['type']+'\n')
 if mode=='exit': sys.exit(1)
 data={'sessionId':'11111111-1111-4111-8111-111111111111','sessionFile':os.environ['TRANSCRIPT']}
 if c['type']=='get_state' and mode=='wrong-session': data={'sessionId':'different'}
 if c['type']=='compact':
  data={'tokensBefore':50000,'estimatedTokensAfter':20000,'usage':{'totalTokens':1200,'cost':{'total':0.125}}}
  if mode=='no-usage': del data['usage']
  if mode=='missing-tokens': del data['estimatedTokensAfter']
 print(json.dumps({'type':'response','id':c['id'],'success':mode!='refused','data':data,'error':'refused'}),flush=True)
`)
			wd, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(ensureTillrRunBin(t), "pi-compact", "--backend", "pi-designer", "--model", "fixture-model", "--effort", "medium", "--session-id", "11111111-1111-4111-8111-111111111111", "--pi-dir", filepath.Join(wd, "backends", "pi"))
			transcript := filepath.Join(dir, "session.jsonl")
			if err := os.WriteFile(transcript, []byte("session\n"), 0644); err != nil {
				t.Fatal(err)
			}
			journal := filepath.Join(dir, "journal.json")
			if err := os.WriteFile(journal, []byte(`{"session_id":"11111111-1111-4111-8111-111111111111","transcript":"old-log","offset":0}`), 0644); err != nil {
				t.Fatal(err)
			}
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"), "COMPACT_MODE="+mode, "CAPTURE="+capture, "TRANSCRIPT="+transcript)
			if mode == "journal" {
				cmd.Env = append(cmd.Env, "TILLR_COMPACTION_JOURNAL="+journal)
			}
			out, err := cmd.CombinedOutput()
			if mode != "success" && mode != "no-usage" && mode != "journal" {
				if err == nil {
					t.Fatalf("accepted %s: %s", mode, out)
				}
				return
			}
			if err != nil {
				t.Fatalf("%v %s", err, out)
			}
			var receipt struct {
				Before int      `json:"tokens_before"`
				After  int      `json:"tokens_after"`
				Cost   *float64 `json:"cost_usd"`
			}
			if err = json.Unmarshal(out, &receipt); err != nil {
				t.Fatal(err)
			}
			if receipt.Before != 50000 || receipt.After != 20000 || (mode == "success" && (receipt.Cost == nil || *receipt.Cost != 0.125)) || (mode == "no-usage" && receipt.Cost != nil) {
				t.Fatalf("receipt %s", out)
			}
			raw, _ := os.ReadFile(capture)
			if mode == "journal" {
				raw, e := os.ReadFile(journal)
				if e != nil {
					t.Fatal(e)
				}
				var j struct {
					Transcript string `json:"transcript"`
					Offset     int64  `json:"offset"`
				}
				if e = json.Unmarshal(raw, &j); e != nil {
					t.Fatal(e)
				}
				if j.Transcript != transcript || j.Offset != 8 {
					t.Fatalf("journal %s", raw)
				}
			}
			if strings.TrimSpace(string(raw)) != "get_state\ncompact" {
				t.Fatalf("commands %s", raw)
			}
		})
	}
}

func TestPiCompactBySessionFileAcrossWorktrees(t *testing.T) {
	const sid = "c7fc65d5-0ebc-4a35-8581-641cf9747625"

	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	piDir := filepath.Join(wd, "backends", "pi")

	makeFixture := func(t *testing.T, compactBehavior string) (slotB, transcript, journal, binDir string) {
		t.Helper()
		dir := scratch(t, "pi-compact-cross-wt")
		binDir = filepath.Join(dir, "bin")
		slotA := filepath.Join(dir, ".pool-lanes", "slot-1", "worktree")
		slotB = filepath.Join(dir, ".pool-lanes", "slot-2", "worktree")
		if err := os.MkdirAll(slotA, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(slotB, 0o755); err != nil {
			t.Fatal(err)
		}
		transcriptDir := filepath.Join(dir, "sessions", "--pool-lanes-slot-1-worktree--")
		if err := os.MkdirAll(transcriptDir, 0o755); err != nil {
			t.Fatal(err)
		}
		transcript = filepath.Join(transcriptDir, "2026-01-01T00-00-00-000Z_"+sid+".jsonl")
		if err := os.WriteFile(transcript, []byte("{\"type\":\"session\",\"id\":\""+sid+"\"}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		journal = filepath.Join(dir, "journal.json")
		if err := os.WriteFile(journal, []byte(`{"session_id":"`+sid+`","transcript":"`+transcript+`","offset":0}`), 0o644); err != nil {
			t.Fatal(err)
		}
		// Fake pi mirrors real Pi's cross-project behavior: passing bare UUID from slot-2
		// aborts before answering get_state, while passing the exact transcript path opens
		// the session in place.
		writeExecutable(t, filepath.Join(binDir, "pi"), `#!/usr/bin/env python3
import json, os, sys
target = sys.argv[sys.argv.index('--session') + 1]
if target == '`+sid+`' and os.getcwd() != '`+slotA+`':
    sys.stderr.write("Session found in different project: `+slotA+`\nFork this session into current directory? [y/N] Aborted.\n")
    sys.exit(0)
assert target == '`+transcript+`', f"unexpected target {target}"
for line in sys.stdin.buffer:
    c = json.loads(line)
    if c['type'] == 'get_state':
        data = {'sessionId': '`+sid+`', 'sessionFile': '`+transcript+`'}
        print(json.dumps({'type': 'response', 'id': c['id'], 'success': True, 'data': data}), flush=True)
    elif c['type'] == 'compact':
        if '`+compactBehavior+`' == 'fail':
            print(json.dumps({'type': 'response', 'id': c['id'], 'success': False, 'error': 'provider error'}), flush=True)
        elif '`+compactBehavior+`' == 'too-small':
            print(json.dumps({'type': 'response', 'id': c['id'], 'success': False, 'error': 'Nothing to compact (session too small)'}), flush=True)
        else:
            data = {'tokensBefore': 60000, 'estimatedTokensAfter': 18000, 'usage': {'totalTokens': 900, 'cost': {'total': 0.09}}}
            print(json.dumps({'type': 'response', 'id': c['id'], 'success': True, 'data': data}), flush=True)
`)
		return slotB, transcript, journal, binDir
	}

	t.Run("session-file succeeds from different pooled worktree", func(t *testing.T) {
		slotB, transcript, journal, binDir := makeFixture(t, "ok")
		cmd := exec.Command(ensureTillrRunBin(t), "pi-compact",
			"--backend", "pi-designer",
			"--model", "fixture-model",
			"--effort", "medium",
			"--session-id", sid,
			"--session-file", transcript,
			"--pi-dir", piDir,
		)
		cmd.Dir = slotB
		cmd.Env = append(os.Environ(),
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"TILLR_COMPACTION_JOURNAL="+journal,
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("pi-compact failed: %v\n%s", err, out)
		}
		var receipt struct {
			Before int `json:"tokens_before"`
			After  int `json:"tokens_after"`
		}
		if err := json.Unmarshal(out, &receipt); err != nil {
			t.Fatalf("unmarshal receipt %q: %v", out, err)
		}
		if receipt.Before != 60000 || receipt.After != 18000 {
			t.Fatalf("unexpected receipt: %+v", receipt)
		}
	})

	t.Run("pre-compact failure removes pre-created journal", func(t *testing.T) {
		slotB, _, journal, binDir := makeFixture(t, "ok")
		cmd := exec.Command(ensureTillrRunBin(t), "pi-compact",
			"--backend", "pi-designer",
			"--model", "fixture-model",
			"--effort", "medium",
			"--session-id", sid,
			"--pi-dir", piDir,
		)
		cmd.Dir = slotB
		cmd.Env = append(os.Environ(),
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"TILLR_COMPACTION_JOURNAL="+journal,
		)
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("expected failure when bare session-id used from different worktree, got: %s", out)
		}
		if _, err := os.Stat(journal); !os.IsNotExist(err) {
			t.Fatalf("expected pre-compact failure to clean up journal, stat err=%v", err)
		}
	})

	t.Run("in-flight compact failure preserves journal", func(t *testing.T) {
		slotB, transcript, journal, binDir := makeFixture(t, "fail")
		cmd := exec.Command(ensureTillrRunBin(t), "pi-compact",
			"--backend", "pi-designer",
			"--model", "fixture-model",
			"--effort", "medium",
			"--session-id", sid,
			"--session-file", transcript,
			"--pi-dir", piDir,
		)
		cmd.Dir = slotB
		cmd.Env = append(os.Environ(),
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"TILLR_COMPACTION_JOURNAL="+journal,
		)
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "provider error") {
			t.Fatalf("expected provider error, got err=%v out=%s", err, out)
		}
		if _, err := os.Stat(journal); err != nil {
			t.Fatalf("expected in-flight compact failure to preserve journal, stat err=%v", err)
		}
	})

	t.Run("nothing to compact exits 0 and removes journal", func(t *testing.T) {
		slotB, transcript, journal, binDir := makeFixture(t, "too-small")
		cmd := exec.Command(ensureTillrRunBin(t), "pi-compact",
			"--backend", "pi-designer",
			"--model", "fixture-model",
			"--effort", "medium",
			"--session-id", sid,
			"--session-file", transcript,
			"--pi-dir", piDir,
		)
		cmd.Dir = slotB
		cmd.Env = append(os.Environ(),
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"TILLR_COMPACTION_JOURNAL="+journal,
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("expected nothing-to-compact to succeed as no-op, got err=%v\n%s", err, out)
		}
		var receipt struct {
			Skipped bool   `json:"skipped"`
			Reason  string `json:"reason"`
		}
		if err := json.Unmarshal(out, &receipt); err != nil {
			t.Fatalf("unmarshal no-op receipt %q: %v", out, err)
		}
		if !receipt.Skipped || !strings.Contains(receipt.Reason, "Nothing to compact") {
			t.Fatalf("unexpected no-op receipt: %+v", receipt)
		}
		if _, err := os.Stat(journal); !os.IsNotExist(err) {
			t.Fatalf("expected nothing-to-compact no-op to remove journal, stat err=%v", err)
		}
	})

	t.Run("discovers session file from PI_CODING_AGENT_DIR when session-file omitted", func(t *testing.T) {
		slotB, transcript, journal, binDir := makeFixture(t, "ok")
		agentDir := filepath.Dir(filepath.Dir(filepath.Dir(transcript)))
		cmd := exec.Command(ensureTillrRunBin(t), "pi-compact",
			"--backend", "pi-designer",
			"--model", "fixture-model",
			"--effort", "medium",
			"--session-id", sid,
			"--pi-dir", piDir,
		)
		cmd.Dir = slotB
		cmd.Env = append(os.Environ(),
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"PI_CODING_AGENT_DIR="+agentDir,
			"TILLR_COMPACTION_JOURNAL="+journal,
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("expected pi-compact to discover session file and succeed, got err=%v\n%s", err, out)
		}
		var receipt struct {
			Before int `json:"tokens_before"`
			After  int `json:"tokens_after"`
		}
		if err := json.Unmarshal(out, &receipt); err != nil {
			t.Fatalf("unmarshal receipt %q: %v", out, err)
		}
		if receipt.Before != 60000 || receipt.After != 18000 {
			t.Fatalf("unexpected receipt: %+v", receipt)
		}
	})
}
