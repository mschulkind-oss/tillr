package triage

import (
	"strings"
	"testing"
)

func TestNormalizeToolingErrorCanonicalizesTempPathsAndPIDs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		a    string
		b    string
	}{
		{
			name: "tmp tc pid and seq",
			a:    "open /tmp/tc-12345-1/n/notify: no such file or directory",
			b:    "open /tmp/tc-98765-2/n/notify: no such file or directory",
		},
		{
			name: "var tmp vs tmp tc",
			a:    "stat /var/tmp/tc-101-1: no such file or directory",
			b:    "stat /tmp/tc-202-4: no such file or directory",
		},
		{
			name: "bare tc name",
			a:    "top writer tc-1277606-1 exceeded quota",
			b:    "top writer tc-9999999-3 exceeded quota",
		},
		{
			name: "go-build temp dir",
			a:    "exec /tmp/go-build384910293/b001/exe/main: permission denied",
			b:    "exec /tmp/go-build918273645/b001/exe/main: permission denied",
		},
		{
			name: "pid token formats",
			a:    "worker pid=4213 exited unexpectedly",
			b:    "worker PID: 9991 exited unexpectedly",
		},
		{
			name: "lane scratch and worktree with tc path",
			a:    "in /lanes/item-a/worktree log /lanes/item-a/scratch/run-1/out: /tmp/tc-11-1 missing",
			b:    "in /lanes/item-b/worktree log /lanes/item-b/scratch/run-2/out: /tmp/tc-22-9 missing",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			na := NormalizeToolingError(tc.a)
			nb := NormalizeToolingError(tc.b)
			if na == "" || na != nb {
				t.Fatalf("NormalizeToolingError mismatch:\n  a: %q\n  b: %q", na, nb)
			}
		})
	}
}

func TestSameToolingDefectDeduplicatesByNormalizedCommandAndError(t *testing.T) {
	t.Parallel()

	// Same normalized command with different PATHS and PID-varying evidence matches.
	if !SameToolingDefect(
		"just check-ci", []string{"tools/gate/checks/ci.json"}, "open /tmp/tc-111-1: no such file or directory",
		"just  check-ci", []string{"tools/tillr-gate/run.go"}, "open /tmp/tc-222-3: no such file or directory",
	) {
		t.Fatal("expected same normalized command with different PATHS and PID-varying evidence to match")
	}

	// Same normalized command with different PATHS and different evidence phrasing matches.
	if !SameToolingDefect(
		"just check-ci", []string{"a.go"}, "lane 1 saw /tmp/tc-111-1 fail",
		"just check-ci", []string{"b.go"}, "check-ci failed in lane 2",
	) {
		t.Fatal("expected same normalized command with different PATHS and different evidence phrasing to match")
	}

	// Different commands with identical normalized PID-varying error and same leading tool match.
	if !SameToolingDefect(
		"just check-a", []string{"a.go"}, "open /tmp/tc-111-1: no such file or directory",
		"just check-b", []string{"b.go"}, "open /tmp/tc-222-1: no such file or directory",
	) {
		t.Fatal("expected different commands with identical normalized error and same leading tool to match")
	}

	// Different commands with different errors do not match.
	if SameToolingDefect(
		"just check-a", []string{"a.go"}, "error alpha",
		"just check-b", []string{"b.go"}, "error beta",
	) {
		t.Fatal("expected different commands with different errors not to match")
	}

	// Empty command and empty error never match.
	if SameToolingDefect("", []string{"a.go"}, "", "", []string{"a.go"}, "") {
		t.Fatal("expected empty command and empty error not to match")
	}
}

func TestIsEphemeralToolingCommandSkipsShellAndGitPlumbing(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		"git rev-parse --verify HEAD",
		"git merge-base main HEAD",
		"/usr/bin/awk -F: '{print $1}' file",
		"FOO=1 sed -i s/a/b/ file",
		"sh -c 'echo hi'",
		"[ -f go.mod ]",
		"rg needle",
	} {
		if !IsEphemeralToolingCommand(command) {
			t.Fatalf("IsEphemeralToolingCommand(%q) = false, want true", command)
		}
	}
}

func TestIsEphemeralToolingCommandKeepsRepoToolDefects(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		"just check-ci",
		"tillr-gate check",
		"go test ./internal/triage",
		"go test -run 'TestAlpha|TestBeta' ./internal/triage",
		"cd tools/tillr && go test ./...",
		"make test",
		"npm run lint",
		"python3 -m pytest",
		"python3 scripts/go-affected-test.py",
		"tools/tillr-drain/bin/tillr-drain loop",
		"",
	} {
		if IsEphemeralToolingCommand(command) {
			t.Fatalf("IsEphemeralToolingCommand(%q) = true, want false", command)
		}
	}
}

func TestToolingCommandMatchesRepoPath(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		command string
		paths   []string
		want    bool
	}{
		{command: "wharf up --level blocks", paths: []string{"wharf/internal/setup/blocks.go"}, want: true},
		{command: "cd /workspace/repo && wharf up --level blocks", paths: []string{"wharf/internal/setup/blocks.go"}, want: true},
		{command: "python3 scripts/check.py", paths: []string{"scripts/check.py"}, want: true},
		{command: "pip install -r requirements.txt", paths: []string{"pyproject.toml"}, want: false},
		{command: "git status", paths: []string{"wharf/internal/setup/blocks.go"}, want: false},
	} {
		if got := ToolingCommandMatchesRepoPath(row.command, row.paths); got != row.want {
			t.Errorf("ToolingCommandMatchesRepoPath(%q, %q) = %v, want %v", row.command, row.paths, got, row.want)
		}
	}
}

func TestIsEphemeralToolingCommandClassifiesAdHocShellFailures(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		"grep -rn needle .",
		"jq . result.json",
		"go test ./... | tail -n 20",
		`python3 -c "print('hi')"`,
		`node -e "throw new Error('x')"`,
		"perl -pe 's/a/b/' file",
		"python3 -",
		"python3",
		"/tmp/probe.sh",
		"python3 /var/tmp/check.py",
		"python3 /workspace/.tillr/lanes/item-a/scratch/run-1/probe.py",
	} {
		if !IsEphemeralToolingCommand(command) {
			t.Errorf("IsEphemeralToolingCommand(%q) = false, want true", command)
		}
	}
}

func TestEphemeralToolingEvidenceKeyNormalizesTransientDetails(t *testing.T) {
	t.Parallel()
	a := EphemeralToolingEvidenceKey("grep  -rn  needle .", "open /tmp/tc-123-1: pid=44 failed")
	b := EphemeralToolingEvidenceKey("grep -rn needle .", "open /tmp/tc-987-2: PID: 99 failed")
	if a != b || !strings.HasPrefix(a, "tooling-ephemeral:") {
		t.Fatalf("ephemeral evidence keys differ:\n  %q\n  %q", a, b)
	}
	if detail := EphemeralToolingRefusalDetail("grep -rn needle ."); !strings.Contains(detail, "defect-") || !strings.Contains(detail, ObstacleContract) {
		t.Fatalf("refusal detail = %q, want worker guidance and obstacle contract", detail)
	}
}

func TestDefectItemIDForCollapsesPerRunCommentaryIntoOneDefect(t *testing.T) {
	t.Parallel()

	paths := []string{"scripts/go-affected-test.py"}
	base := DefectItemIDFor("python3 scripts/go-affected-test.py", paths)
	variants := []string{
		"python3 scripts/go-affected-test.py (offer check go-affected, run run-item-build [clipped",
		"python3 scripts/go-affected-test.py (gate check go-affected, run against HEAD cf123456)",
		`"python3 scripts/go-affected-test.py"`,
		"python3 scripts/go-affected-test.py run-item-build-7f3a",
		"python3 scripts/go-affected-test.py  (commit 0123abcd)",
	}
	for _, command := range variants {
		if got := DefectItemIDFor(command, paths); got != base {
			t.Fatalf("DefectItemIDFor(%q) = %s, want %s", command, got, base)
		}
	}
	if got := DefectItemIDFor("python3 scripts/other-test.py", paths); got == base {
		t.Fatalf("a different script hashed to the same defect item %s", base)
	}
}

func TestCanonicalDefectCommandKeepsExecutableAndScriptIdentity(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"python3 scripts/go-affected-test.py":                                         "python3 scripts/go-affected-test.py",
		"python3 scripts/go-affected-test.py (gate check, run against HEAD cf123456)": "python3 scripts/go-affected-test.py",
		"just   check-ci":                 "just check-ci",
		"go test ./drain/... (run 3 of 4": "go test ./drain/...",
		"(only commentary)":               "(only commentary)",
	}
	for in, want := range cases {
		if got := CanonicalDefectCommand(in); got != want {
			t.Fatalf("CanonicalDefectCommand(%q) = %q, want %q", in, got, want)
		}
	}
}
