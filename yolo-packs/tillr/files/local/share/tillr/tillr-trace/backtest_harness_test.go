package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseBacktestCandidateMultiHarness(t *testing.T) {
	c, err := parseBacktestCandidate("sonnet=claude:claude-sonnet-4-6:high")
	if err != nil {
		t.Fatalf("parse claude candidate: %v", err)
	}
	if c.Label != "sonnet" || c.Harness != "claude" || c.Model != "claude-sonnet-4-6" || c.Thinking != "high" {
		t.Fatalf("got %+v", c)
	}

	c2, err := parseBacktestCandidate("codex:gpt-5.4")
	if err != nil {
		t.Fatalf("parse codex candidate: %v", err)
	}
	if c2.Harness != "codex" || c2.Model != "gpt-5.4" || c2.Label != "codex:gpt-5.4" {
		t.Fatalf("got %+v", c2)
	}

	c3, err := parseBacktestCandidate("cheap=github-copilot/claude-haiku-5.5")
	if err != nil {
		t.Fatalf("parse default pi candidate: %v", err)
	}
	if c3.Harness != "pi" || c3.Model != "github-copilot/claude-haiku-5.5" || c3.Label != "cheap" {
		t.Fatalf("got %+v", c3)
	}
}

func TestMultiHarnessRunnerDispatch(t *testing.T) {
	binDir := t.TempDir()
	writeFakeBin := func(name, body string) string {
		p := filepath.Join(binDir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	claudeBin := writeFakeBin("claude", `printf '%s\n' "$@" > claude.argv
echo '{"type":"result","result":"RESULT: done","total_cost_usd":0.02,"usage":{"input_tokens":10,"output_tokens":5}}'`)
	codexBin := writeFakeBin("codex", `echo '{"type":"item.completed","item":{"type":"agent_message","text":"RESULT: failed"}}'
echo '{"type":"turn.completed","usage":{"input_tokens":20,"output_tokens":4}}'`)
	agyBin := writeFakeBin("agy", `echo '{"type":"result","result":"RESULT: done","cost_usd":0.03,"usage":{"input_tokens":30,"output_tokens":10}}'`)

	runner := MultiHarnessRunner{
		Bins: map[string]string{
			"claude": claudeBin,
			"codex":  codexBin,
			"agy":    agyBin,
		},
	}

	workDir := t.TempDir()
	scratchDir := filepath.Join(workDir, "scratch")
	promptFile := filepath.Join(workDir, "prompt.md")
	if err := os.WriteFile(promptFile, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		harness string
		model   string
		verdict string
		tokens  int64
	}{
		{"claude", "claude-sonnet-4-6", "PASS", 15},
		{"codex", "gpt-5.4", "FAIL", 24},
		{"agy", "gemini-3.1-pro", "PASS", 40},
	} {
		out := runner.RunCase(context.Background(), BacktestJob{
			Candidate:    BacktestCandidate{Label: tc.harness, Harness: tc.harness, Model: tc.model},
			Worktree:     workDir,
			PromptFile:   promptFile,
			ArtifactFile: filepath.Join(workDir, tc.harness+".jsonl"),
			ScratchDir:   scratchDir,
		})
		if out.Status != "ok" || out.Verdict != tc.verdict || out.Tokens != tc.tokens {
			t.Fatalf("%s: got %+v", tc.harness, out)
		}
		if tc.harness == "claude" {
			raw, err := os.ReadFile(filepath.Join(workDir, "claude.argv"))
			if err != nil {
				t.Fatal(err)
			}
			args := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
			format := slices.Index(args, "--output-format")
			if format < 0 || format+1 >= len(args) || args[format+1] != "stream-json" || !slices.Contains(args, "--verbose") {
				t.Fatalf("Claude argv must include --output-format stream-json and --verbose; got %q", args)
			}
			for _, flag := range []string{"--strict-mcp-config", "--dangerously-skip-permissions"} {
				if !slices.Contains(args, flag) {
					t.Fatalf("Claude argv lacks %s: %q", flag, args)
				}
			}
			addDir := slices.Index(args, "--add-dir")
			if addDir < 0 || addDir+3 >= len(args) || args[addDir+1] != workDir || args[addDir+2] != scratchDir || args[addDir+3] != "--" {
				t.Fatalf("Claude argv must add replay checkout %q and scratch %q, then end options with --; got %q", workDir, scratchDir, args)
			}
		}
		if tc.harness == "agy" && !strings.Contains("ok", out.Status) {
			t.Fatalf("agy unexpected status: %+v", out)
		}
	}
}
