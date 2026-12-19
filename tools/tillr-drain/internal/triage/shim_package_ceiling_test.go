package triage

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/settings"
)

// ceilingFixture writes a fixture module tools/fixmod (module example.com/fixmod) with one
// package per tests entry, holding that many top-level Test functions, plus the optional
// .tillr.toml text and any extra files, under a fresh root whose symlinks are resolved.
func ceilingFixture(t *testing.T, toml string, tests map[string]int, extra map[string]string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mod := filepath.Join(root, "tools", "fixmod")
	write := func(file, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(mod, "go.mod"), "module example.com/fixmod\n\ngo 1.21\n")
	for name, n := range tests {
		var b strings.Builder
		fmt.Fprintf(&b, "package %s\n\nimport \"testing\"\n\n", name)
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, "func TestCase%02d(t *testing.T) {}\n", i)
		}
		write(filepath.Join(mod, name, name+"_test.go"), b.String())
	}
	if toml != "" {
		write(filepath.Join(root, ".tillr.toml"), toml)
	}
	for file, body := range extra {
		write(filepath.Join(root, file), body)
	}
	return root
}

// failLines builds go test evidence: one FAIL line per package, each with its named failures
// printed before it.
func failLines(pkg string, tests []string, suffix string) string {
	var b strings.Builder
	for _, name := range tests {
		fmt.Fprintf(&b, "--- FAIL: %s (0.00s)\n", name)
	}
	fmt.Fprintf(&b, "FAIL\t%s%s\n", pkg, suffix)
	return b.String()
}

const (
	fixBig   = "example.com/fixmod/big"
	fixSmall = "example.com/fixmod/small"
	gateDecl = `{"id": "fast-check", "scope": "tree", "tier": "fast", "command": ["true"]}`
)

// ceilingCase is one fixture scenario and what its criterion must and must not name.
type ceilingCase struct {
	name        string
	toml        string
	tests       map[string]int
	gate        bool
	evidence    string
	mustContain []string
	mustAbsent  []string
	noCommand   bool // the criterion names no shim-judged go command
}

func ceilingCases() []ceilingCase {
	bigOnly := map[string]int{"big": 26}
	smallAndBig := map[string]int{"big": 26, "small": 3}
	bigUnnarrowed := "`go -C tools/fixmod test ./big`"
	return []ceilingCase{
		{
			name: "over-ceiling package with no named test and a gate check", tests: bigOnly, gate: true,
			evidence:    failLines(fixBig, nil, "\t0.01s"),
			mustContain: []string{"`tillr-gate tree-check --only fast-check`"},
			mustAbsent:  []string{bigUnnarrowed},
			noCommand:   true,
		},
		{
			name: "over-ceiling package with no named test and no gate check", tests: bigOnly,
			evidence:    failLines(fixBig, nil, "\t0.01s"),
			mustContain: []string{"No shim-compatible reproduction could be derived for failing package " + fixBig + "."},
			mustAbsent:  []string{bigUnnarrowed, "`go -C"},
			noCommand:   true,
		},
		{
			name: "over-ceiling package with a named failing test keeps its -run command", tests: bigOnly,
			evidence:    failLines(fixBig, []string{"TestX"}, "\t0.01s"),
			mustContain: []string{"`go -C tools/fixmod test ./big -run '^(TestX)$'`"},
		},
		{
			name: "under-ceiling package with no named test gets the unnarrowed command", tests: map[string]int{"small": 3},
			evidence:    failLines(fixSmall, nil, "\t0.01s"),
			mustContain: []string{"`go -C tools/fixmod test ./small`"},
		},
		{
			name: "build-failed package gets the compile-only command", tests: bigOnly,
			evidence:    failLines(fixBig, nil, " [build failed]"),
			mustContain: []string{"`go -C tools/fixmod test ./big -exec true`"},
		},
		{
			name: "setup-failed package gets the compile-only command", tests: bigOnly,
			evidence:    failLines(fixBig, nil, " [setup failed]"),
			mustContain: []string{"`go -C tools/fixmod test ./big -exec true`"},
		},
		{
			name: "a raised ceiling lets a 26-test package through", tests: bigOnly,
			toml:        "[lanes]\nwhole_suite_test_ceiling = 40\n",
			evidence:    failLines(fixBig, nil, "\t0.01s"),
			mustContain: []string{"`go -C tools/fixmod test ./big`"},
		},
		{
			name: "an exempt module lets an over-ceiling package through", tests: bigOnly,
			toml:        "[lanes]\nwhole_suite_modules = [\"tools/fixmod\"]\n",
			evidence:    failLines(fixBig, nil, "\t0.01s"),
			mustContain: []string{"`go -C tools/fixmod test ./big`"},
		},
		{
			name: "an invalid settings file is the default with no exemptions", tests: bigOnly,
			toml:        "[lanes]\nwhole_suite_test_ceiling = \"forty\"\nwhole_suite_modules = [\"tools/fixmod\"]\n",
			evidence:    failLines(fixBig, nil, "\t0.01s"),
			mustAbsent:  []string{bigUnnarrowed},
			mustContain: []string{"No shim-compatible reproduction could be derived for failing package " + fixBig + "."},
			noCommand:   true,
		},
		{
			name: "a zero ceiling is the default", tests: bigOnly,
			toml:       "[lanes]\nwhole_suite_test_ceiling = 0\n",
			evidence:   failLines(fixBig, nil, "\t0.01s"),
			mustAbsent: []string{bigUnnarrowed},
			noCommand:  true,
		},
		{
			name: "mixed packages name the command they have and the gate check for the rest", tests: smallAndBig, gate: true,
			evidence: failLines(fixSmall, nil, "\t0.01s") + failLines(fixBig, nil, "\t0.01s"),
			mustContain: []string{
				"Reproduce with `go -C tools/fixmod test ./small`.",
				"For the rest, reproduce with `tillr-gate tree-check --only fast-check`.",
			},
			mustAbsent: []string{bigUnnarrowed},
		},
		{
			name: "mixed packages without a gate check name the unreproduced package", tests: smallAndBig,
			evidence: failLines(fixSmall, nil, "\t0.01s") + failLines(fixBig, nil, "\t0.01s"),
			mustContain: []string{
				"Reproduce with `go -C tools/fixmod test ./small`.",
				"No shim-compatible reproduction could be derived for failing package " + fixBig + ".",
			},
			mustAbsent: []string{bigUnnarrowed},
		},
	}
}

// ceilingCriterion is the criterion the drain writes for a whole-suite command over a fixture.
// A gate case names the fast-check declaration in the command, so GateCheckReproduction finds it.
func ceilingCriterion(t *testing.T, root string, c ceilingCase) string {
	t.Helper()
	command := "go test ./..."
	if c.gate {
		command = "go test ./... fast-check"
	}
	return DefectCriterionTextIn(root, command, c.evidence, "item-a")
}

func TestDefectCriterionTextInHonorsPackageCeiling(t *testing.T) {
	t.Parallel()
	for _, c := range ceilingCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			extra := map[string]string{}
			if c.gate {
				extra["tools/gate/checks/fast-check.json"] = gateDecl
			}
			root := ceilingFixture(t, c.toml, c.tests, extra)
			text := ceilingCriterion(t, root, c)
			for _, want := range c.mustContain {
				if !strings.Contains(text, want) {
					t.Fatalf("criterion lacks %q: %q", want, text)
				}
			}
			for _, bad := range c.mustAbsent {
				if strings.Contains(text, bad) {
					t.Fatalf("criterion names %q: %q", bad, text)
				}
			}
			if c.noCommand && strings.Contains(text, "`go -C ") {
				t.Fatalf("criterion names a go command where none is expected: %q", text)
			}
		})
	}
}

// shimGoCommands answers the `go -C ...` commands a criterion names, each without its backticks.
func shimGoCommands(text string) []string {
	var cmds []string
	for i, seg := range strings.Split(text, "`") {
		if i%2 == 1 && strings.HasPrefix(seg, "go -C ") {
			cmds = append(cmds, seg)
		}
	}
	return cmds
}

// shQuote quotes s as one POSIX shell word.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shimJudgeScript sources the lane shim's libraries and calls shim__go_judge with the arguments
// a generated command gives after `go`.
func shimJudgeScript(lib, command string) string {
	args := strings.TrimPrefix(command, "go ")
	return ". " + shQuote(filepath.Join(lib, "shim-lib.sh")) + " && . " + shQuote(filepath.Join(lib, "paths.sh")) +
		" && . " + shQuote(filepath.Join(lib, "go.sh")) + " && shim__go_judge " + args
}

// shimJudge runs the lane shim's judgment of command the way tillr-run pins it for a lane over
// root: TILLR_GIT_LANDING, TILLR_TARGET_DIR, and the whole-suite ceiling and modules that root's
// .tillr.toml gives. It answers the shim's exit status.
func shimJudge(t *testing.T, root, lib, command string, ceiling int64, modules []string) int {
	t.Helper()
	cmd := exec.Command("sh", "-c", shimJudgeScript(lib, command))
	cmd.Dir = root
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"__SHIM_LIB=" + filepath.Join(lib, "shim-lib.sh"),
		"TILLR_GIT_LANDING=1",
		"TILLR_TARGET_DIR=" + root,
		"TILLR_GO_WHOLE_SUITE_CEILING=" + strconv.FormatInt(ceiling, 10),
		"TILLR_GO_WHOLE_SUITE_MODULES=" + strings.Join(modules, " "),
	}
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	t.Fatalf("running the shim judgment of %q: %v: %s", command, err, out)
	return -1
}

// pinnedWholeSuite reads root's whole-suite settings the way tillr-run pins them for the shim.
func pinnedWholeSuite(t *testing.T, root string) (int64, []string) {
	t.Helper()
	ws, err := settings.ReadLaneWholeSuite(root)
	if err != nil {
		return 25, nil
	}
	if ws.TestCeiling <= 0 {
		return 25, ws.Modules
	}
	return ws.TestCeiling, ws.Modules
}

func TestShimAcceptsEveryGeneratedPackageCommand(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is not available")
	}
	lib := filepath.Join(repoRootForTest(t), "tools", "tillr-run", "shims", "lib")
	for _, c := range ceilingCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			extra := map[string]string{}
			if c.gate {
				extra["tools/gate/checks/fast-check.json"] = gateDecl
			}
			root := ceilingFixture(t, c.toml, c.tests, extra)
			text := ceilingCriterion(t, root, c)
			cmds := shimGoCommands(text)
			ceiling, modules := pinnedWholeSuite(t, root)
			if c.noCommand {
				if len(cmds) != 0 {
					t.Fatalf("expected no generated go command, got %q", cmds)
				}
				return
			}
			if len(cmds) == 0 {
				t.Fatalf("expected a generated go command: %q", text)
			}
			for _, command := range cmds {
				if got := shimJudge(t, root, lib, command, ceiling, modules); got != 0 {
					t.Fatalf("the lane shim refuses %q with exit %d", command, got)
				}
			}
		})
	}
}

func TestShimRefusesTheUnnarrowedOverCeilingCommand(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is not available")
	}
	lib := filepath.Join(repoRootForTest(t), "tools", "tillr-run", "shims", "lib")
	root := ceilingFixture(t, "", map[string]int{"big": 26}, nil)
	ceiling, modules := pinnedWholeSuite(t, root)
	// shim__go_judge answers 1 for a refusal; any other status means the libraries did not load.
	if got := shimJudge(t, root, lib, "go -C tools/fixmod test ./big", ceiling, modules); got != 1 {
		t.Fatalf("the lane shim judged an unnarrowed 26-test package with exit %d, want refusal (1)", got)
	}
}
