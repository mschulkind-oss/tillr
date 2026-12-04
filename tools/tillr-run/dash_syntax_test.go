package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// backendScripts lists every shell script under backends/: *.sh files and run-* adapters.
func backendScripts(t *testing.T) []string {
	t.Helper()
	var out []string
	err := filepath.Walk("backends", func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		if base := filepath.Base(p); strings.HasSuffix(base, ".sh") || strings.HasPrefix(base, "run-") {
			out = append(out, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// `$((` opens arithmetic expansion in POSIX sh, so a command substitution wrapping a subshell
// must be written `$( (` — dash reads `$((printf ...) 2>&1)` as arithmetic and fails to parse.
// A line that opens `$((` and never closes it with `))` is that mistake.
func TestBackendScriptsHaveNoSubshellCommandSubstitutionGlued(t *testing.T) {
	for _, p := range backendScripts(t) {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, "$((") && !strings.Contains(line, "))") {
				t.Errorf("%s:%d: `$((` without a closing `))`; write `$( (` for a subshell: %s", p, i+1, line)
			}
		}
	}
}

// Every backend script parses under dash when dash is installed.
func TestBackendScriptsParseUnderDash(t *testing.T) {
	dash, err := exec.LookPath("dash")
	if err != nil {
		t.Skip("dash not installed")
	}
	for _, p := range backendScripts(t) {
		data, _ := os.ReadFile(p)
		if first, _, _ := strings.Cut(string(data), "\n"); strings.Contains(first, "bash") {
			continue
		}
		if out, err := exec.Command(dash, "-n", p).CombinedOutput(); err != nil {
			t.Errorf("dash -n %s: %v\n%s", p, err, out)
		}
	}
}
