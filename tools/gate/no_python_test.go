package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestNoPythonCleanRepoPasses(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	findings, err := noPythonFindings(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("expected clean repo, got findings: %v", findings)
	}
}

func TestNoPythonRefusesTrackedPyAndExtensionlessShebang(t *testing.T) {
	t.Parallel()
	bin := buildRepoGateForTest(t)
	_, id := loadTestContext(t)
	personal := id[0]

	initRepo := func(t *testing.T) string {
		t.Helper()
		repo := t.TempDir()
		env := append(os.Environ(),
			"GIT_CONFIG_COUNT=2",
			"GIT_CONFIG_KEY_0=user.name",
			"GIT_CONFIG_VALUE_0="+personal[0],
			"GIT_CONFIG_KEY_1=user.email",
			"GIT_CONFIG_VALUE_1="+personal[1],
		)
		cmd := exec.Command("git", "init", "-q")
		cmd.Dir = repo
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
		return repo
	}

	addAndCheck := func(t *testing.T, repo, rel string, content []byte, wantCode int, wantSub string) {
		t.Helper()
		dst := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, content, 0o644); err != nil {
			t.Fatal(err)
		}
		add := exec.Command("git", "add", "--", rel)
		add.Dir = repo
		if out, err := add.CombinedOutput(); err != nil {
			t.Fatalf("git add %s: %v: %s", rel, err, out)
		}
		cmd := exec.Command(bin, "no-python")
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				t.Fatalf("no-python: %v", err)
			}
		}
		if code != wantCode {
			t.Fatalf("%s: exit=%d want=%d out=%s", rel, code, wantCode, out)
		}
		if wantSub != "" && !strings.Contains(string(out), wantSub) {
			t.Fatalf("%s: missing %q in %s", rel, wantSub, out)
		}
	}

	// 1. Tracked .py file fails
	repo1 := initRepo(t)
	addAndCheck(t, repo1, "example.py", []byte("print(1)\n"), 1, "tracked Python file: example.py")

	// 2. Extensionless file with Python shebang fails
	repo2 := initRepo(t)
	addAndCheck(t, repo2, "bin/helper", []byte("#!/usr/bin/env python3\nprint(1)\n"), 1, "extensionless Python shebang: bin/helper")

	// 3. Previously exempted .py files under tools/tillr-gate/ now fail
	for _, rel := range []string{
		"tools/tillr-gate/change-gate.py",
		"tools/tillr-gate/tree-check.py",
		"tools/tillr-gate/classify.py",
	} {
		repo3 := initRepo(t)
		addAndCheck(t, repo3, rel, []byte("print(1)\n"), 1, "tracked Python file: "+rel)
	}
}

func TestNoPythonCheckDeclaration(t *testing.T) {
	t.Parallel()
	root, id := loadTestContext(t)
	personal := id[0]

	raw, err := os.ReadFile(filepath.Join(root, "tools", "gate", "checks", "no-python.json"))
	if err != nil {
		t.Fatal(err)
	}
	var decl struct {
		Command []string `json:"command"`
	}
	if err := json.Unmarshal(raw, &decl); err != nil {
		t.Fatal(err)
	}
	if len(decl.Command) < 2 {
		t.Fatalf("unexpected no-python command: %v", decl.Command)
	}

	runDecl := func(t *testing.T, dir string) (int, string) {
		t.Helper()
		cmd := exec.Command(decl.Command[0], decl.Command[1:]...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err == nil {
			return 0, string(out)
		}
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(out)
		}
		t.Fatalf("run no-python declaration: %v", err)
		return -1, ""
	}

	// Clean repo passes.
	if code, out := runDecl(t, root); code != 0 {
		t.Fatalf("clean repo exit=%d out=%s", code, out)
	}

	initRepo := func(t *testing.T) string {
		t.Helper()
		repo := t.TempDir()
		env := append(os.Environ(),
			"GIT_CONFIG_COUNT=2",
			"GIT_CONFIG_KEY_0=user.name",
			"GIT_CONFIG_VALUE_0="+personal[0],
			"GIT_CONFIG_KEY_1=user.email",
			"GIT_CONFIG_VALUE_1="+personal[1],
		)
		cmd := exec.Command("git", "init", "-q")
		cmd.Dir = repo
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
		return repo
	}

	stage := func(t *testing.T, repo, rel string, content []byte) {
		t.Helper()
		dst := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, content, 0o644); err != nil {
			t.Fatal(err)
		}
		add := exec.Command("git", "add", "--", rel)
		add.Dir = repo
		if out, err := add.CombinedOutput(); err != nil {
			t.Fatalf("git add %s: %v: %s", rel, err, out)
		}
	}

	// Tracked .py file fails.
	repo1 := initRepo(t)
	stage(t, repo1, "example.py", []byte("print(1)\n"))
	if code, out := runDecl(t, repo1); code != 1 || !strings.Contains(out, "tracked Python file: example.py") {
		t.Fatalf("example.py: exit=%d out=%s", code, out)
	}

	// Extensionless file with Python shebang fails.
	repo2 := initRepo(t)
	stage(t, repo2, "bin/helper", []byte("#!/usr/bin/env python3\nprint(1)\n"))
	if code, out := runDecl(t, repo2); code != 1 || !strings.Contains(out, "extensionless Python shebang: bin/helper") {
		t.Fatalf("bin/helper: exit=%d out=%s", code, out)
	}

	// Extensionless non-Python file passes.
	repo3 := initRepo(t)
	stage(t, repo3, "bin/helper", []byte("#!/bin/sh\necho ok\n"))
	if code, out := runDecl(t, repo3); code != 0 {
		t.Fatalf("sh helper: exit=%d out=%s", code, out)
	}
}
