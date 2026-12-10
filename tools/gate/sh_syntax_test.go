package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestAmbiguousArithmetic(t *testing.T) {
	t.Parallel()
	bad := []string{
		"x=$((printf '%s\\n' foo) 2>&1)\n",
		"if ! e=$((printf '%s\\n' \"$A\" > \"$F\") 2>&1); then :; fi\n",
	}
	good := []string{
		"x=$((1 + 2))\n",
		"x=$(( (a + b) * 2 ))\n",
		"x=$(( ${n:-0} + 1 ))\n",
		"x=$( (printf '%s\\n' foo) 2>&1)\n",
		"x=$({ printf '%s\\n' foo; } 2>&1)\n",
		"# x=$((printf a) 2>&1)\n",
		"echo '$((printf a) 2>&1)'\n",
	}
	for _, s := range bad {
		if got := ambiguousArithmetic(s); len(got) != 1 {
			t.Errorf("%q: want one finding, got %v", s, got)
		}
	}
	for _, s := range good {
		if got := ambiguousArithmetic(s); len(got) != 0 {
			t.Errorf("%q: want clean, got %v", s, got)
		}
	}
}

func TestShSyntaxFindings(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-q")
	write := func(name, body string) {
		t.Helper()
		p := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		run("add", name)
	}
	write("clean.sh", "#!/bin/sh\necho \"$((1 + 2))\"\ne=$( (printf '%s\\n' foo) 2>&1)\n")
	write("bashy", "#!/bin/bash\ne=$((printf '%s\\n' foo) 2>&1)\n")
	got, err := shSyntaxFindings(repo)
	if err != nil || len(got) != 0 {
		t.Fatalf("clean repo: findings %v err %v", got, err)
	}
	write("bad", "#!/usr/bin/env sh\ne=$((printf '%s\\n' foo) 2>&1)\n")
	write("tools/tillr-run/backends/x/y.sh", "e=$((printf '%s\\n' foo) 2>&1)\n")
	got, err = shSyntaxFindings(repo)
	if err != nil || len(got) < 2 {
		t.Fatalf("bad repo: want findings for bad and y.sh, got %v err %v", got, err)
	}
}

func TestShSyntaxFindingsManyAndError(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-q")
	for i := 0; i < 120; i++ {
		p := filepath.Join(repo, fmt.Sprintf("f%03d.sh", i))
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho ok\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("add", ".")
	got, err := shSyntaxFindings(repo)
	if err != nil || len(got) != 0 {
		t.Fatalf("clean many: findings %v err %v", got, err)
	}

	if os.Geteuid() == 0 {
		return
	}
	for i := 0; i < 120; i++ {
		p := filepath.Join(repo, fmt.Sprintf("f%03d.sh", i))
		if err := os.Chmod(p, 0o000); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(p, 0o644)
	}
	if _, err := shSyntaxFindings(repo); err == nil {
		t.Fatal("expected error for unreadable tracked files, got nil")
	}
}

func TestShSyntaxDuplicateBadAndNonShSkipped(t *testing.T) {
	t.Parallel()
	if !hasKnownNonShExtension("a/b/c.go") || !hasKnownNonShExtension("README.MD") {
		t.Fatal("expected .go and .MD to be skipped as non-sh extensions")
	}
	if hasKnownNonShExtension("script.sh") || hasKnownNonShExtension("bin/noext") {
		t.Fatal("expected .sh and extensionless files not to be skipped")
	}

	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-q")
	bad := "#!/bin/sh\ne=$((printf '%s\\n' foo) 2>&1)\n"
	for _, name := range []string{"a.sh", "b.sh"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(bad), 0o755); err != nil {
			t.Fatal(err)
		}
		run("add", name)
	}
	got, err := shSyntaxFindings(repo)
	if err != nil {
		t.Fatalf("shSyntaxFindings: %v", err)
	}
	if len(got) < 2 {
		t.Fatalf("expected at least 2 findings for duplicate bad scripts, got %v", got)
	}
	if _, err := exec.LookPath("dash"); err == nil {
		synBad := "#!/bin/sh\nif true; then\n"
		for _, name := range []string{"c.sh", "d.sh"} {
			if err := os.WriteFile(filepath.Join(repo, name), []byte(synBad), 0o755); err != nil {
				t.Fatal(err)
			}
			run("add", name)
		}
		got, err = shSyntaxFindings(repo)
		if err != nil {
			t.Fatalf("shSyntaxFindings dash: %v", err)
		}
		if len(got) < 4 {
			t.Fatalf("expected findings for duplicate dash-syntax bad scripts too, got %v", got)
		}
	}
}
