package triage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// shimDirFixture is a repository whose tools/fixmod module holds a big package (26 tests, over the
// default ceiling of 25) and a small one (3 tests), with the given files written under root.
func shimDirFixture(t *testing.T, extra map[string]string) string {
	t.Helper()
	return ceilingFixture(t, "", map[string]int{"big": 26, "small": 3}, extra)
}

// shimDirCase is one command and whether the classifier flags it as a whole-suite run from root.
type shimDirCase struct {
	name    string
	command string
	flagged bool
}

func shimDirCases() []shimDirCase {
	return []shimDirCase{
		{name: "cd into the module then the big package", command: "cd tools/fixmod && go test ./big", flagged: true},
		{name: "pushd into the module", command: "pushd tools/fixmod && go test ./big", flagged: true},
		{name: "cd into the small package", command: "cd tools/fixmod/small && go test ./", flagged: false},
		{name: "cd chain reaches the small package", command: "cd tools/fixmod/big; cd ../small && go test ./", flagged: false},
		{name: "cd chain reaches the big package", command: "cd tools/fixmod; cd big && go test ./", flagged: true},
		{name: "big package named from a small cwd", command: "cd tools/fixmod/small && go test ./../big", flagged: true},
		{name: "env -C runs in the big package", command: "env -C tools/fixmod/big go test ./", flagged: true},
		{name: "env -C runs in the small package", command: "env -C tools/fixmod/small go test ./", flagged: false},
		{name: "subshell cd into small does not persist", command: "cd tools/fixmod; (cd small); go test ./big", flagged: true},
		{name: "subshell cd into big is restored", command: "(cd tools/fixmod/big); go test ./tools/fixmod/small", flagged: false},
		{name: "pipeline element cd does not persist", command: "cd tools/fixmod | cat; go test ./big", flagged: false},
		{name: "cd outside a pipeline persists", command: "cd tools/fixmod; go test ./big", flagged: true},
		{name: "narrowed run is exempt in the module", command: "cd tools/fixmod && go test ./big -run '^TestCase01$'", flagged: false},
		{name: "go -C relative to the cwd", command: "cd tools/fixmod && go -C small test ./", flagged: false},
		{name: "go -C up from the big package", command: "cd tools/fixmod/big && go -C .. test ./big", flagged: true},
		{name: "cd to an unknown operand is not classified", command: "cd - && go test ./big", flagged: false},
		{name: "cd to a substituted operand is not classified", command: "cd $(echo tools/fixmod) && go test ./big", flagged: false},
		{name: "sh -c script carries its own cd", command: "cd tools/fixmod && sh -c 'cd big && go test ./'", flagged: true},
		{name: "no cd keeps the root verdict", command: "go test ./big", flagged: false},
		{name: "go -C without cd keeps its verdict", command: "go -C tools/fixmod test ./big", flagged: true},
	}
}

func TestShimDirWholeSuiteFollowsTheWorkingDirectory(t *testing.T) {
	t.Parallel()
	root := shimDirFixture(t, nil)
	for _, c := range shimDirCases() {
		t.Run(c.name, func(t *testing.T) {
			if got := NeedsShimCompatibleReproduction(root, c.command); got != c.flagged {
				t.Fatalf("NeedsShimCompatibleReproduction(%q) = %v, want %v", c.command, got, c.flagged)
			}
		})
	}
}

// TestShimDirMatchesTheShell runs each command under sh with a stub go on PATH that records the
// directory it runs in, and checks the directories the classifier gives the go commands are the
// ones the shell runs them in. go -C is excluded: it changes directory inside go, not the shell.
func TestShimDirMatchesTheShell(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh on PATH")
	}
	cmds := []string{
		"cd tools/fixmod && go test ./big",
		"(cd tools/fixmod/small); go test ./",
		"cd tools/fixmod | cat; go test ./big",
		"env -C tools/fixmod/big go test ./",
		"cd tools/fixmod && sh -c 'cd big && go test ./'",
		"cd tools/fixmod/big; cd ../small && go test ./",
		"go test ./big; cd tools/fixmod && go test ./big",
	}
	for _, command := range cmds {
		t.Run(command, func(t *testing.T) {
			root := shimDirFixture(t, nil)
			stub := t.TempDir()
			logFile := filepath.Join(t.TempDir(), "dirs")
			script := "#!/bin/sh\necho \"$(pwd -P)\" >> \"$SHIM_DIR_LOG\"\n"
			if err := os.WriteFile(filepath.Join(stub, "go"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("sh", "-c", command)
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "PATH="+stub+string(os.PathListSeparator)+os.Getenv("PATH"), "SHIM_DIR_LOG="+logFile)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("sh -c %q: %v\n%s", command, err, out)
			}
			data, err := os.ReadFile(logFile)
			if err != nil {
				t.Fatal(err)
			}
			realRoot, err := filepath.EvalSymlinks(root)
			if err != nil {
				t.Fatal(err)
			}
			var shellDirs []string
			for _, line := range strings.Fields(string(data)) {
				rel, err := filepath.Rel(realRoot, line)
				if err != nil {
					t.Fatal(err)
				}
				shellDirs = append(shellDirs, filepath.ToSlash(rel))
			}
			var classified []string
			shimSimpleCommandsDir(command, root, func(toks []string, dir string) {
				if len(toks) == 0 || filepath.Base(toks[0]) != "go" {
					return
				}
				rel, ok := relWithin(root, dir)
				if !ok {
					rel = "?"
				}
				classified = append(classified, rel)
			})
			if strings.Join(classified, ",") != strings.Join(shellDirs, ",") {
				t.Fatalf("classified go directories %v, shell ran go in %v", classified, shellDirs)
			}
		})
	}
}

// justDirFixture writes a justfile in tools/fixmod whose check recipe runs the big package, and a
// root justfile whose check recipe is an echo.
func justDirFixture(t *testing.T) string {
	t.Helper()
	return shimDirFixture(t, map[string]string{
		"tools/fixmod/justfile": "check:\n    go test ./big\n",
		".justfile":             "check:\n    echo ok\n",
	})
}

func TestShimDirJustRecipesFollowTheirDirectory(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		command string
		flagged bool
	}{
		{name: "root justfile echo is not whole-suite", command: "just check", flagged: false},
		{name: "cd into the module runs its justfile", command: "cd tools/fixmod && just check", flagged: true},
		{name: "-d runs the module's recipe", command: "just -d tools/fixmod check", flagged: true},
		{name: "-f names the module's justfile", command: "just -f tools/fixmod/justfile check", flagged: true},
		{name: "-f names the root justfile from the module", command: "cd tools/fixmod && just -f ../../.justfile check", flagged: false},
		{name: "a -f outside root is not classified", command: "just -f ../justfile check", flagged: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := justDirFixture(t)
			if got := NeedsShimCompatibleReproduction(root, c.command); got != c.flagged {
				t.Fatalf("NeedsShimCompatibleReproduction(%q) = %v, want %v", c.command, got, c.flagged)
			}
		})
	}
}

// TestShimDirGateCheckMatchesTheRecipeDirectory checks the gate check matches the recipe by its
// justfile's directory as well as its name: a root check does not stand in for the module's.
func TestShimDirGateCheckMatchesTheRecipeDirectory(t *testing.T) {
	t.Parallel()
	root := justDirFixture(t)
	writeGateDecls(t, root, []string{"root-check", "mod-check"}, map[string]string{
		"root-check": `{"id": "root-check", "scope": "tree", "tier": "fast", "command": ["just", "check"]}`,
		"mod-check":  `{"id": "mod-check", "scope": "tree", "tier": "fast", "command": ["just", "-d", "tools/fixmod", "check"]}`,
	})
	cmds, none := GateCheckReproductions(root, "cd tools/fixmod && just check", "")
	if len(cmds) != 1 || !strings.Contains(cmds[0], "mod-check") {
		t.Fatalf("GateCheckReproductions = %v (none %v), want the mod-check command", cmds, none)
	}
	cmds, none = GateCheckReproductions(root, "just check", "")
	if len(cmds) != 0 || len(none) != 0 {
		t.Fatalf("root GateCheckReproductions = %v (none %v), want nothing: the root check is an echo", cmds, none)
	}
}

func TestShimDirDefectCriterionFollowsTheDirectory(t *testing.T) {
	t.Parallel()
	root := shimDirFixture(t, nil)
	const evidence = "--- FAIL: TestX (0.00s)\nFAIL\n"
	refused := DefectCriterionTextIn(root, "cd tools/fixmod && go test ./big", evidence, "item-a")
	if !strings.Contains(refused, "refused by the lane shim") {
		t.Fatalf("big-package criterion not refused: %q", refused)
	}
	plain := DefectCriterionTextIn(root, "cd tools/fixmod/small && go test ./", evidence, "item-a")
	if strings.Contains(plain, "refused by the lane shim") {
		t.Fatalf("small-package criterion refused: %q", plain)
	}
}

func TestDSTBugClass_WorktreeScopeAndCommandIndirection(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "clone")
	if err := os.MkdirAll(filepath.Join(root, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(root, "justfile"), []byte(`import "lib/check.just"
alias suite := whole
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "lib", "check.just"), []byte("whole:\n\tgo test ./...\n\nnarrow:\n\tgo test ./nested -run '^TestNarrow$'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "fixture")

	sibling := filepath.Join(base, "lanes", "lane-sibling", "scratch")
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sibling, "scratch.just"), []byte("check:\n\tgo test ./...\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sibling, filepath.Join(root, "sibling-scratch")); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, cwd, command string
		want               bool
	}{
		{"aliased imported recipe whole suite", filepath.Join(root, "nested"), "just suite", true},
		{"sibling lane scratch alias refused", filepath.Join(root, "nested"), "just -f ../sibling-scratch/scratch.just check", false},
		{"narrow sibling fixture permitted", filepath.Join(root, "nested"), "just -f ../lib/check.just narrow", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := commandRunsWholeSuite(root, tc.cwd, tc.command, map[string]bool{}, 0)
			if tc.want && !got {
				t.Fatalf("underlying whole-suite command from worktree cwd %q was not classified: %q", tc.cwd, tc.command)
			}
			if !tc.want && got {
				t.Fatalf("out-of-scope scratch or narrow command was misclassified: %q", tc.command)
			}
		})
	}
}
