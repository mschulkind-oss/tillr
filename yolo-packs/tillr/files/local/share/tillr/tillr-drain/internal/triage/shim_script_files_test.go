package triage

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// scriptFileCase is one command the classifier judges in the scriptFilesFixture repository. A
// case with noRun is judged only: the shell would not finish it (a cycle recurses forever, a
// chain past the depth bound reaches a refused run the classifier does not see), or the file it
// names cannot run under sh -c (missing, outside the root, not executable, or a python script).
type scriptFileCase struct {
	command string
	flagged bool
	noRun   bool
}

// scriptFileCases are the script file forms the classifier reads and the ones it leaves alone.
func scriptFileCases() []scriptFileCase {
	return []scriptFileCase{
		// Shell operands and sourced files run the body of the file as a command string.
		{command: "sh test.sh", flagged: true},
		{command: "bash test.sh", flagged: true},
		{command: "sh -e test.sh", flagged: true},
		{command: "sh targeted.sh", flagged: false},
		{command: ". ./test.sh", flagged: true},
		{command: "source ./test.sh", flagged: true},
		{command: ". ./targeted.sh", flagged: false},
		{command: "env A=1 sh test.sh", flagged: true},
		{command: "sh -- test.sh", flagged: true},
		{command: "sh missing.sh", flagged: false, noRun: true},
		{command: "sh ../outside.sh", flagged: false, noRun: true},
		{command: "sh noexec.sh", flagged: true},
		// Executable paths run as their shebang's shell, or as a shell with no shebang.
		{command: "./test.sh", flagged: true},
		{command: "./targeted.sh", flagged: false},
		{command: "./noexec.sh", flagged: false, noRun: true},
		{command: "./test.py", flagged: false, noRun: true},
		{command: "sh test.py", flagged: true, noRun: true},
		{command: "./missing.sh", flagged: false, noRun: true},
		// Positional parameters and $0 bind to the arguments the file is run with.
		{command: "sh pkgs.sh ./...", flagged: true},
		{command: "sh pkgs.sh ./small", flagged: false},
		{command: ". ./pkgs.sh ./...", flagged: true},
		{command: ". ./pkgs.sh ./small", flagged: false},
		{command: `sh -c 'go -C tools/fixmod test "$1"' x ./...`, flagged: true},
		{command: `sh -c 'go -C tools/fixmod test "$1"' x ./small`, flagged: false},
		{command: `sh -c 'go -C tools/fixmod test "${2:-./...}"' x ./small`, flagged: true},
		{command: `sh -c 'go -C tools/fixmod test "${2:-./...}"' x ./small ./small`, flagged: false},
		// A child shell's variables stay in the child; a sourced file's variables reach the caller.
		{command: "sh env.sh; go -C tools/fixmod test \"${pkg:-./small}\"", flagged: false},
		{command: ". ./env.sh; go -C tools/fixmod test \"$pkg\"", flagged: true},
		{command: "sh env.sh && . ./env.sh; go -C tools/fixmod test \"$pkg\"", flagged: true},
		{command: "pkg=./...; sh env.sh; go -C tools/fixmod test \"$pkg\"", flagged: true},
		{command: "FOO=./... sh env.sh; go -C tools/fixmod test ./small", flagged: false},
		// Cycles are read once, and the depth bound stops the chain.
		{command: "sh outer.sh", flagged: true, noRun: true},
		{command: "sh ping.sh", flagged: true, noRun: true},
		{command: "sh pong.sh", flagged: true, noRun: true},
		{command: "sh ping.sh", flagged: true, noRun: true},
		{command: "sh lim00.sh", flagged: true, noRun: true},
		{command: "sh deep00.sh", flagged: false, noRun: true},
		{command: "sh short00.sh", flagged: true},
	}
}

// scriptFilesFixture is a ceilingFixture repository holding the script files the cases run: a
// whole-suite script, a targeted one, one that passes its arguments through, one that sets a
// variable, a mutually recursive pair, a self-recursive script, chains of nested scripts, a python
// script under a python shebang, and a file outside the root. The executable scripts are chmodded.
func scriptFilesFixture(t *testing.T) string {
	t.Helper()
	files := map[string]string{
		"test.sh":     "go -C tools/fixmod test ./...\n",
		"targeted.sh": "go -C tools/fixmod test ./small\n",
		"pkgs.sh":     "go -C tools/fixmod test \"$@\"\n",
		"env.sh":      "pkg=./...\n",
		"noexec.sh":   "go -C tools/fixmod test ./...\n",
		"outer.sh":    "sh outer.sh\ngo -C tools/fixmod test ./...\n",
		"ping.sh":     "sh pong.sh\ngo -C tools/fixmod test ./small\n",
		"pong.sh":     "sh ping.sh\ngo -C tools/fixmod test ./...\n",
		"test.py":     "#!/usr/bin/env python3\ngo -C tools/fixmod test ./...\n",
	}
	// Chains: each file runs the next, the last runs the whole suite.
	chain := func(prefix string, n int) {
		for i := 0; i < n; i++ {
			body := fmt.Sprintf("sh %s%02d.sh\n", prefix, i+1)
			if i == n-1 {
				body = "go -C tools/fixmod test ./...\n"
			}
			files[fmt.Sprintf("%s%02d.sh", prefix, i)] = body
		}
	}
	chain("lim", 16)
	chain("deep", 20)
	chain("short", 5)
	root := ceilingFixture(t, "", map[string]int{"big": 26, "small": 3}, files)
	for _, name := range []string{"test.sh", "targeted.sh", "pkgs.sh", "test.py", "lim00.sh", "short00.sh"} {
		if err := os.Chmod(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(root), "outside.sh"), []byte("go -C tools/fixmod test ./...\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// TestNeedsShimCompatibleReproductionReadsScriptFiles classifies the script file forms: a shell's
// operand, a sourced file, an executable path with a shell or no shebang, positional parameters,
// the child and sourced environments, cycles, and the depth bound.
func TestNeedsShimCompatibleReproductionReadsScriptFiles(t *testing.T) {
	t.Parallel()
	root := scriptFilesFixture(t)
	for _, c := range scriptFileCases() {
		if got := NeedsShimCompatibleReproduction(root, c.command); got != c.flagged {
			t.Errorf("NeedsShimCompatibleReproduction(%q) = %v, want %v", c.command, got, c.flagged)
		}
	}
}

// TestShimRefusesScriptFileWholeSuiteRuns runs the runnable script file cases under sh through the
// lane shim's go judgment: each flagged command is refused, each unflagged one passes.
func TestShimRefusesScriptFileWholeSuiteRuns(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is not available")
	}
	lib := filepath.Join(repoRootForTest(t), "tools", "tillr-run", "shims", "lib")
	root := scriptFilesFixture(t)
	bin := shellVariableStubGo(t, lib)
	for _, c := range scriptFileCases() {
		if c.noRun {
			continue
		}
		t.Run(c.command, func(t *testing.T) {
			t.Parallel()
			command := c.command
			// dash does not forward operands after the filename of the . builtin like bash does.
			// Set the shell's positional parameters first; an argument-less source keeps them
			// unchanged, so the test exercises the same script without depending on that shell
			// extension.
			if strings.HasPrefix(command, ". ./pkgs.sh ") {
				command = "set -- " + strings.TrimPrefix(command, ". ./pkgs.sh ") + "; . ./pkgs.sh"
			}
			cmd := exec.Command("sh", "-c", command)
			cmd.Dir = root
			cmd.Env = []string{
				"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
				"__SHIM_LIB=" + filepath.Join(lib, "shim-lib.sh"),
				"TILLR_GIT_LANDING=1",
				"TILLR_TARGET_DIR=" + root,
				"TILLR_GO_WHOLE_SUITE_CEILING=25",
				"TILLR_GO_WHOLE_SUITE_MODULES=",
			}
			out, err := cmd.CombinedOutput()
			refused := err != nil
			if refused != c.flagged {
				t.Fatalf("sh -c %q refused = %v, want %v; output: %s", c.command, refused, c.flagged, out)
			}
		})
	}
}
