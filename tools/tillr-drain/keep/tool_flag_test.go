package keep

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func TestExtractFlagValueSpellings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
		want string
		ok   bool
	}{
		{"long spaced", []string{"--tool", "alpha"}, "alpha", true},
		{"short spaced", []string{"-tool", "alpha"}, "alpha", true},
		{"long equals", []string{"--tool=alpha"}, "alpha", true},
		{"short equals", []string{"-tool=alpha"}, "alpha", true},
		{"last wins", []string{"--tool", "alpha", "--tool=beta"}, "beta", true},
		{"absent", []string{"--policy", "p.json"}, "", false},
		{"dangling flag has no value", []string{"--tool"}, "", false},
	} {
		got, ok := ExtractFlagValue(tc.args, "tool")
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: ExtractFlagValue(%q) = %q, %v; want %q, %v", tc.name, tc.args, got, ok, tc.want, tc.ok)
		}
	}
}

func TestWithForwardedFlagPrependsAndRefusesConflict(t *testing.T) {
	t.Parallel()
	got, err := withForwardedFlag([]string{"--policy", "p.json"}, "tool", "alpha")
	if err != nil || !slices.Equal(got, []string{"--tool", "alpha", "--policy", "p.json"}) {
		t.Fatalf("forwarded = %q, %v", got, err)
	}
	same, err := withForwardedFlag([]string{"--tool=alpha"}, "tool", "alpha")
	if err != nil || !slices.Equal(same, []string{"--tool=alpha"}) {
		t.Fatalf("matching loop argument = %q, %v; want unchanged", same, err)
	}
	if _, err := withForwardedFlag([]string{"--tool", "beta"}, "tool", "alpha"); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("conflicting --tool error = %v", err)
	}
	unchanged, err := withForwardedFlag([]string{"--policy", "p.json"}, "tool", "")
	if err != nil || !slices.Equal(unchanged, []string{"--policy", "p.json"}) {
		t.Fatalf("empty --tool forwarded %q, %v", unchanged, err)
	}
}

func TestResolveRestartArgsPreservesToolAndScopeLockDir(t *testing.T) {
	t.Parallel()
	running := func(int) ([]string, bool) {
		return []string{"loop", "--root", "/r", "--tool", "alpha", "--scope-lock-dir=/locks"}, true
	}
	args, _, _, _, _, err := resolveRestartArgs(t.TempDir(), nil, []int{1}, running)
	if err != nil {
		t.Fatalf("resolveRestartArgs: %v", err)
	}
	if !slices.Contains(args, "--tool") || !slices.Contains(args, "alpha") || !slices.Contains(args, "--scope-lock-dir") || !slices.Contains(args, "/locks") {
		t.Fatalf("restart args %q lost the running loop's --tool or --scope-lock-dir", args)
	}
	explicit, _, _, _, _, err := resolveRestartArgs(t.TempDir(), []string{"--tool", "beta"}, []int{1}, running)
	if err != nil {
		t.Fatalf("resolveRestartArgs explicit: %v", err)
	}
	if slices.Contains(explicit, "alpha") || !slices.Contains(explicit, "beta") {
		t.Fatalf("explicit --tool did not win over the running loop: %q", explicit)
	}
}

func TestLoopCommandForwardsTool(t *testing.T) {
	t.Parallel()
	cmd := LoopCommand(t.TempDir(), []string{"--tool", "alpha"})
	if !slices.Contains(cmd, "--tool") || !slices.Contains(cmd, "alpha") {
		t.Fatalf("LoopCommand = %q, want --tool alpha forwarded", cmd)
	}
}

func TestToolStopRefusesToolAndScopeLockDir(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--root", t.TempDir(), "--stop", "--tool", "alpha"},
		{"--root", t.TempDir(), "--stop", "--scope-lock-dir", "/locks"},
	} {
		var stdout, stderr bytes.Buffer
		if code := Run(args, &stdout, &stderr); code != 2 {
			t.Fatalf("Run(%q) = %d, want 2 (stderr %q)", args, code, stderr.String())
		}
		if !strings.Contains(stderr.String(), "--stop does not take --tool or --scope-lock-dir") {
			t.Fatalf("Run(%q) stderr = %q", args, stderr.String())
		}
	}
}
