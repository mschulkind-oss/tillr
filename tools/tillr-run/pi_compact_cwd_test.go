package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPiCompactRewritesMissingSessionHeaderCwd(t *testing.T) {
	const sid = "d8ad76e6-1fcd-4b46-9692-752df0858736"

	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	piDir := filepath.Join(wd, "backends", "pi")

	makeFakePi := func(t *testing.T, binDir string) {
		t.Helper()
		// Mirrors real Pi's assertSessionCwdExists: if the session JSONL header's
		// stored cwd does not exist on disk, exit 1 before answering get_state.
		writeExecutable(t, filepath.Join(binDir, "pi"), `#!/usr/bin/env python3
import json, os, sys
target = sys.argv[sys.argv.index('--session') + 1]
with open(target, 'r', encoding='utf-8') as f:
    header = json.loads(f.readline())
stored_cwd = header.get('cwd', '')
if stored_cwd and not os.path.isdir(stored_cwd):
    sys.stderr.write(f"Stored session working directory does not exist: {stored_cwd}\n")
    sys.exit(1)
for line in sys.stdin.buffer:
    c = json.loads(line)
    if c['type'] == 'get_state':
        data = {'sessionId': '`+sid+`', 'sessionFile': target}
        print(json.dumps({'type': 'response', 'id': c['id'], 'success': True, 'data': data}), flush=True)
    elif c['type'] == 'compact':
        data = {'tokensBefore': 55000, 'estimatedTokensAfter': 16000, 'usage': {'totalTokens': 800, 'cost': {'total': 0.08}}}
        print(json.dumps({'type': 'response', 'id': c['id'], 'success': True, 'data': data}), flush=True)
`)
	}

	t.Run("missing pooled slot cwd is rewritten to current worktree", func(t *testing.T) {
		dir := scratch(t, "pi-compact-missing-cwd")
		binDir := filepath.Join(dir, "bin")
		makeFakePi(t, binDir)

		gcSlot := filepath.Join(dir, ".pool-lanes", "slot-6")
		currentWorktree := filepath.Join(dir, "items", "item-graduate-design", "worktree")
		if err := os.MkdirAll(currentWorktree, 0o755); err != nil {
			t.Fatal(err)
		}
		// Resolve symlinks to match os.Getwd() inside the child process.
		wantWorktree, err := filepath.EvalSymlinks(currentWorktree)
		if err != nil {
			t.Fatal(err)
		}

		transcriptDir := filepath.Join(dir, "sessions", "--pool-lanes-slot-6--")
		if err := os.MkdirAll(transcriptDir, 0o755); err != nil {
			t.Fatal(err)
		}
		transcript := filepath.Join(transcriptDir, "2026-01-01T00-00-00-000Z_"+sid+".jsonl")
		bodyLines := []string{
			`{"type":"message","id":"m1","role":"user","content":"design prompt"}`,
			`{"type":"message","id":"m2","role":"assistant","content":"design reply"}`,
		}
		initialHeader := `{"type":"session","version":3,"id":"` + sid + `","timestamp":"2026-01-01T00:00:00.000Z","cwd":"` + gcSlot + `"}`
		if err := os.WriteFile(transcript, []byte(initialHeader+"\n"+strings.Join(bodyLines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		journal := filepath.Join(dir, "journal.json")
		if err := os.WriteFile(journal, []byte(`{"session_id":"`+sid+`","transcript":"`+transcript+`","offset":0}`), 0o644); err != nil {
			t.Fatal(err)
		}

		cmd := exec.Command(ensureTillrRunBin(t), "pi-compact",
			"--backend", "pi-designer",
			"--model", "fixture-model",
			"--effort", "medium",
			"--session-id", sid,
			"--session-file", transcript,
			"--pi-dir", piDir,
		)
		cmd.Dir = currentWorktree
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
		if receipt.Before != 55000 || receipt.After != 16000 {
			t.Fatalf("unexpected receipt: %+v", receipt)
		}

		updatedRaw, err := os.ReadFile(transcript)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(string(updatedRaw), "\n"), "\n")
		if len(lines) != 3 {
			t.Fatalf("expected 3 lines in rewritten transcript, got %d:\n%s", len(lines), updatedRaw)
		}
		var hdr map[string]any
		if err := json.Unmarshal([]byte(lines[0]), &hdr); err != nil {
			t.Fatalf("unmarshal header: %v", err)
		}
		if hdr["cwd"] != wantWorktree {
			t.Fatalf("header cwd = %v, want %q", hdr["cwd"], wantWorktree)
		}
		if hdr["id"] != sid || hdr["type"] != "session" || hdr["version"] != float64(3) || hdr["timestamp"] != "2026-01-01T00:00:00.000Z" {
			t.Fatalf("header metadata altered: %v", hdr)
		}
		if lines[1] != bodyLines[0] || lines[2] != bodyLines[1] {
			t.Fatalf("body lines altered:\ngot:  %q\nwant: %q", lines[1:], bodyLines)
		}

		journalRaw, err := os.ReadFile(journal)
		if err != nil {
			t.Fatal(err)
		}
		var j struct {
			Transcript string `json:"transcript"`
			Offset     int64  `json:"offset"`
		}
		if err := json.Unmarshal(journalRaw, &j); err != nil {
			t.Fatal(err)
		}
		if j.Transcript != transcript || j.Offset != int64(len(updatedRaw)) {
			t.Fatalf("journal = %+v, want transcript=%q offset=%d", j, transcript, len(updatedRaw))
		}
	})

	t.Run("existing slot cwd is preserved untouched", func(t *testing.T) {
		dir := scratch(t, "pi-compact-existing-cwd")
		binDir := filepath.Join(dir, "bin")
		makeFakePi(t, binDir)

		existingSlot := filepath.Join(dir, ".pool-lanes", "slot-1")
		currentWorktree := filepath.Join(dir, "items", "item-graduate-design", "worktree")
		if err := os.MkdirAll(existingSlot, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(currentWorktree, 0o755); err != nil {
			t.Fatal(err)
		}

		transcript := filepath.Join(dir, "2026-01-01T00-00-00-000Z_"+sid+".jsonl")
		original := `{"type":"session","version":3,"id":"` + sid + `","timestamp":"2026-01-01T00:00:00.000Z","cwd":"` + existingSlot + `"}` + "\n" +
			`{"type":"message","id":"m1","role":"user","content":"hello"}` + "\n"
		if err := os.WriteFile(transcript, []byte(original), 0o644); err != nil {
			t.Fatal(err)
		}

		cmd := exec.Command(ensureTillrRunBin(t), "pi-compact",
			"--backend", "pi-designer",
			"--model", "fixture-model",
			"--effort", "medium",
			"--session-id", sid,
			"--session-file", transcript,
			"--pi-dir", piDir,
		)
		cmd.Dir = currentWorktree
		cmd.Env = append(os.Environ(), "PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("pi-compact failed: %v\n%s", err, out)
		}

		after, err := os.ReadFile(transcript)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != original {
			t.Fatalf("transcript should not have been rewritten when cwd exists:\ngot:  %q\nwant: %q", string(after), original)
		}
	})
}
