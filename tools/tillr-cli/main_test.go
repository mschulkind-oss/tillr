package main_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/testbin"
)

var wrapperBin = testbin.New("tillr", ".", ".")

func TestMain(m *testing.M) {
	os.Exit(func() int {
		defer wrapperBin.Cleanup()
		// Shared binaries built by tests in this package live under one root the run removes.
		if root, err := os.MkdirTemp("", "tillr-cli-test-"); err == nil {
			defer os.RemoveAll(root)
			os.Setenv("TILLR_CLI_TEST_SHARED_ROOT", root)
		}
		return m.Run()
	}())
}

// nouns is the dispatch set under test, spelled here rather than imported so a wrapper
// that narrowed or widened it disagrees with this list instead of agreeing with itself.
var nouns = []string{"store", "item", "land", "drain", "run", "gate", "view", "watch", "trace", "notify", "doctor", "operator", "policy", "escalation"}

// stubScript is one fake tillr-<noun>. It records that it ran and the argv it was handed,
// copies stdin to stdout, writes one line to stderr, and exits with the code the test
// chose -- so a wrapper that reordered, dropped, added or translated anything leaves a
// record of it, and a wrapper that refused leaves neither record behind.
const stubScript = `#!/bin/sh
printf 'ran' > "$TILLR_STUB_DIR/%[1]s.ran"
: > "$TILLR_STUB_DIR/%[1]s.argv"
for arg in "$@"; do printf '<%%s>\n' "$arg" >> "$TILLR_STUB_DIR/%[1]s.argv"; done
cat
printf '%[1]s on stderr\n' >&2
exit %[2]d
`

// stub is one fake binary's noun and the exit code it answers with.
type stub struct {
	noun string
	exit int
}

// stubDir writes one stub per spec into a fresh directory and answers its path. It is the
// whole of PATH's front, so nothing but these binaries answers a noun.
func stubDir(t *testing.T, specs ...stub) string {
	t.Helper()
	dir := t.TempDir()
	for _, spec := range specs {
		script := filepath.Join(dir, "tillr-"+spec.noun)
		body := fmt.Sprintf(stubScript, spec.noun, spec.exit)
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatalf("writing stub %s: %v", spec.noun, err)
		}
	}
	return dir
}

// runWrapper runs the built wrapper with args, the stub directory in front of PATH, and
// stdin fed from the argument. It answers the exit code and the two streams.
func runWrapper(t *testing.T, dir, stdin string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(wrapperBin.Path(t), args...)
	cmd.Env = append(os.Environ(),
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"TILLR_STUB_DIR="+dir,
	)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		exit, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("running wrapper with %v: %v", args, err)
		}
		return exit.ExitCode(), stdout.String(), stderr.String()
	}
	return 0, stdout.String(), stderr.String()
}

// recorded answers whether the given noun's stub ran, and the argv it saw if it did.
func recorded(t *testing.T, dir, noun string) (bool, string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, noun+".argv"))
	if os.IsNotExist(err) {
		return false, ""
	}
	if err != nil {
		t.Fatalf("reading %s's argv record: %v", noun, err)
	}
	return true, string(raw)
}

// expectArgv is the argv record of a stub handed exactly these arguments, one per line in
// angle brackets, so an empty argument is visible instead of vanishing into a blank line.
func expectArgv(args ...string) string {
	var want strings.Builder
	for _, arg := range args {
		fmt.Fprintf(&want, "<%s>\n", arg)
	}
	return want.String()
}

// TestDispatchPassesArgvStdioAndExitCode is the pass-through pin: every one of the
// nouns reaches its own binary, gets the arguments after the noun byte for byte, gets
// this wrapper's stdin and stdout as its own, and answers the caller with its own exit
// code -- including the non-zero ones, which are the child's outcome and not a wrapper
// verdict about it.
func TestDispatchPassesArgvStdioAndExitCode(t *testing.T) {
	t.Parallel()
	specs := []stub{
		{"store", 0},
		{"item", 1},
		{"land", 2},
		{"drain", 3},
		{"run", 4},
		{"gate", 6},
		{"view", 7},
		{"watch", 2},
		{"trace", 5},
	}
	for _, spec := range specs {
		spec := spec
		t.Run(spec.noun, func(t *testing.T) {
			t.Parallel()
			// A directory per subtest, so "no other noun ran" is a claim about this
			// invocation rather than about the ones before it.
			dir := stubDir(t, specs...)
			code, stdout, stderr := runWrapper(t, dir, "piped through\n", spec.noun, "alpha", "beta gamma")
			if code != spec.exit {
				t.Errorf("exit code = %d, want the child's %d", code, spec.exit)
			}
			if stdout != "piped through\n" {
				t.Errorf("stdout = %q, want the stdin the stub copied through", stdout)
			}
			if stderr != spec.noun+" on stderr\n" {
				t.Errorf("stderr = %q, want only the stub's line", stderr)
			}
			ran, argv := recorded(t, dir, spec.noun)
			if !ran {
				t.Fatalf("tillr-%s did not run", spec.noun)
			}
			if want := expectArgv("alpha", "beta gamma"); argv != want {
				t.Errorf("argv = %q, want %q", argv, want)
			}
			for _, other := range nouns {
				if other == spec.noun {
					continue
				}
				if ran, _ := recorded(t, dir, other); ran {
					t.Errorf("tillr %s also ran tillr-%s", spec.noun, other)
				}
			}
		})
	}
}

// TestWrapperReadsNothingAfterTheNoun is the "no behavior of its own" pin: an argument
// that any wrapper tempted to be helpful would answer itself -- a help flag, a version
// flag, a bare word, an empty string, a flag-shaped value -- arrives at the child
// unchanged, and the wrapper prints none of its own output.
func TestWrapperReadsNothingAfterTheNoun(t *testing.T) {
	t.Parallel()
	dir := stubDir(t, stub{"store", 1})
	handed := []string{"--db=/nonexistent", "--help", "-h", "--version", "help", "", "two words", "--", "-x", "-", "json"}
	code, stdout, stderr := runWrapper(t, dir, "stdin payload", append([]string{"store"}, handed...)...)
	if code != 1 {
		t.Errorf("exit code = %d, want the child's 1", code)
	}
	if stdout != "stdin payload" {
		t.Errorf("stdout = %q, want the stdin the stub copied through", stdout)
	}
	if stderr != "store on stderr\n" {
		t.Errorf("stderr = %q, want only the stub's line: the wrapper answered an argument itself", stderr)
	}
	ran, argv := recorded(t, dir, "store")
	if !ran {
		t.Fatal("tillr-store did not run")
	}
	if want := expectArgv(handed...); argv != want {
		t.Errorf("argv = %q, want %q", argv, want)
	}
}

// TestUnknownNounIsRefusedNamingTheNouns pins the refusal: an unknown noun exits
// 2, names the nouns, writes nothing to stdout, and starts no process at all -- even
// though a binary for that very name is on PATH.
func TestUnknownNounIsRefusedNamingTheNouns(t *testing.T) {
	t.Parallel()
	dir := stubDir(t, stub{"bogus", 0})
	code, stdout, stderr := runWrapper(t, dir, "", "bogus", "--anything")
	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want nothing", stdout)
	}
	for _, noun := range nouns {
		if !strings.Contains(stderr, noun) {
			t.Errorf("stderr = %q, want it to name %q", stderr, noun)
		}
	}
	if ran, _ := recorded(t, dir, "bogus"); ran {
		t.Error("tillr-bogus ran: an unknown noun was dispatched instead of refused")
	}
	if !strings.Contains(stderr, `"bogus"`) {
		t.Errorf("stderr = %q, want it to name the refused noun", stderr)
	}
}

// TestNoNounIsRefusedNamingTheNouns pins the empty invocation: with nothing to dispatch,
// the wrapper explains the set instead of guessing or exiting silently.
func TestNoNounIsRefusedNamingTheNouns(t *testing.T) {
	t.Parallel()
	dir := stubDir(t, stub{"store", 0})
	code, stdout, stderr := runWrapper(t, dir, "")
	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want nothing", stdout)
	}
	for _, noun := range nouns {
		if !strings.Contains(stderr, noun) {
			t.Errorf("stderr = %q, want it to name %q", stderr, noun)
		}
	}
	if ran, _ := recorded(t, dir, "store"); ran {
		t.Error("tillr-store ran on an invocation that named no noun")
	}
}

// TestMissingBinaryIsAnExternalFailure pins the one failure that is neither the caller's
// mistake nor the noun's outcome: a real noun whose binary is not installed exits 4 and
// says which binary is missing, rather than reporting a usage error or a negative answer
// the noun never gave.
func TestMissingBinaryIsAnExternalFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir() // empty: nothing on this PATH answers any noun
	cmd := exec.Command(wrapperBin.Path(t), "watch", "status")
	cmd.Env = append(os.Environ(), "PATH="+dir, "TILLR_STUB_DIR="+dir)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	exit, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("running the wrapper without tillr-watch: %v", err)
	}
	if got := exit.ExitCode(); got != 4 {
		t.Errorf("exit code = %d, want 4", got)
	}
	if stdout.String() != "" {
		t.Errorf("stdout = %q, want nothing", stdout.String())
	}
	if !strings.Contains(stderr.String(), "tillr-watch is not on PATH") {
		t.Errorf("stderr = %q, want it to name the missing binary and PATH", stderr.String())
	}
}

// TestHelpNamesTheNouns pins the wrapper's own surface (docs/reference/tillr-distribution.md,
// "Documentation split", makes `<bin> --help` layer 1): `tillr --help` prints Usage:,
// curated daily nouns in task order, all dispatchable nouns, Examples:, and doc pointers,
// exits 0 with no ANSI escapes, and starts none of the nouns. The wrapper still answers
// nothing that comes after a noun -- TestWrapperReadsNothingAfterTheNoun is the other
// half of that rule.
func TestHelpNamesTheNouns(t *testing.T) {
	t.Parallel()
	for _, flag := range []string{"--help", "-h"} {
		flag := flag
		t.Run(flag, func(t *testing.T) {
			t.Parallel()
			dir := stubDir(t, stub{"store", 4}, stub{"gate", 4})
			code, stdout, stderr := runWrapper(t, dir, "", flag)
			if code != 0 {
				t.Fatalf("%s exited %d, want 0: %s", flag, code, stderr)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want empty", stderr)
			}
			if strings.Contains(stdout, "\x1b") {
				t.Errorf("%s output contains ANSI escape sequence: %q", flag, stdout)
			}
			for _, section := range []string{"Usage:", "Daily nouns", "All nouns:", "Examples:", "tillr <noun> --help", "tools/tillr-cli/README.md"} {
				if !strings.Contains(stdout, section) {
					t.Errorf("%s does not contain %q:\n%s", flag, section, stdout)
				}
			}
			if strings.Contains(stdout, "tillr docs") {
				t.Errorf("%s must not invent `tillr docs`:\n%s", flag, stdout)
			}
			daily := []string{"doctor", "item", "drain", "gate", "view", "watch"}
			dailyIdx := strings.Index(stdout, "Daily nouns")
			allIdx := strings.Index(stdout, "All nouns:")
			if dailyIdx < 0 || allIdx <= dailyIdx {
				t.Fatalf("unexpected section order in:\n%s", stdout)
			}
			dailySection := stdout[dailyIdx:allIdx]
			prev := -1
			for _, noun := range daily {
				pos := strings.Index(dailySection, "\n  "+noun+" ")
				if pos <= prev {
					t.Errorf("daily noun %q not in task order in:\n%s", noun, dailySection)
				}
				prev = pos
			}
			examplesIdx := strings.Index(stdout, "Examples:")
			if examplesIdx < 0 {
				t.Fatalf("missing Examples: in:\n%s", stdout)
			}
			exampleCount := 0
			for _, line := range strings.Split(stdout[examplesIdx:], "\n") {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "tillr ") {
					exampleCount++
				}
			}
			if exampleCount < 2 {
				t.Errorf("Examples: has %d runnable invocations, want >= 2", exampleCount)
			}
			for _, noun := range nouns {
				if !strings.Contains(stdout, noun) {
					t.Errorf("%s does not name the noun %q: %q", flag, noun, stdout)
				}
			}
			for _, noun := range []string{"store", "gate"} {
				if ran, _ := recorded(t, dir, noun); ran {
					t.Errorf("tillr %s ran tillr-%s", flag, noun)
				}
			}
		})
	}
}

func TestWrapperAnswersVersionItself(t *testing.T) {
	t.Parallel()
	t.Run("default", func(t *testing.T) {
		dir := stubDir(t, stub{"store", 4})
		code, stdout, stderr := runWrapper(t, dir, "", "--version")
		if code != 0 {
			t.Fatalf("--version exited %d, want 0: %s", code, stderr)
		}
		if stderr != "" {
			t.Errorf("stderr = %q, want empty", stderr)
		}
		line := strings.TrimSuffix(stdout, "\n")
		if strings.Contains(line, "\n") {
			t.Fatalf("--version is multi-line: %q", stdout)
		}
		exe := wrapperBin.Path(t)
		for _, want := range []string{"green ", "digest ", "exe " + exe} {
			if !strings.Contains(line, want) {
				t.Errorf("--version = %q, missing %q", line, want)
			}
		}
		if ran, _ := recorded(t, dir, "store"); ran {
			t.Errorf("tillr --version ran tillr-store")
		}
	})

	t.Run("unset YOLO_DURABLE_DIR", func(t *testing.T) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestWrapperAnswersVersionItself/default$")
		cmd.Env = envWithout("YOLO_DURABLE_DIR")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("with YOLO_DURABLE_DIR unset: %v\n%s", err, out)
		}
	})
}

func envWithout(key string) []string {
	prefix := key + "="
	env := make([]string, 0, len(os.Environ()))
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, prefix) {
			env = append(env, entry)
		}
	}
	return env
}

func TestInitHintsStoreInit(t *testing.T) {
	dir := stubDir(t, stub{"store", 0})
	code, stdout, stderr := runWrapper(t, dir, "", "init")
	if code != 2 {
		t.Fatalf("tillr init exit = %d, want 2 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "tillr store init") {
		t.Fatalf("tillr init stderr = %q, want hint mentioning 'tillr store init'", stderr)
	}
	if ran, _ := recorded(t, dir, "store"); ran {
		t.Fatal("tillr init unexpectedly executed tillr-store")
	}
}
