package run

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/settings"
)

func writeTests(t *testing.T, dir string, n int) {
	t.Helper()
	var b strings.Builder
	b.WriteString("package mod\n\nimport \"testing\"\n\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "func TestCase%d(t *testing.T) {}\n\n", i)
	}
	b.WriteString("func helperTestNot(t *testing.T) {}\n")
	mustWrite(t, filepath.Join(dir, "cases_test.go"), b.String(), 0o644)
}

func TestGoShimWholeSuite(t *testing.T) {
	r := newLaneRig(t)
	mustWrite(t, filepath.Join(r.realBin, "go"), "#!/bin/sh\necho real-go \"$@\"\n", 0o755)
	mod := filepath.Join(r.lane1, "tools", "mod")
	mustWrite(t, filepath.Join(mod, "go.mod"), "module mod\n\ngo 1.21\n", 0o644)
	big := filepath.Join(mod, "big")
	small := filepath.Join(mod, "small")
	writeTests(t, big, 26)
	writeTests(t, small, 25)
	writeTests(t, filepath.Join(mod, "internal", "ec2runner", "ci"), 1)
	fx := filepath.Join(filepath.Dir(r.realBin), "tmp", "fx")
	mustWrite(t, filepath.Join(fx, "go.mod"), "module fx\n\ngo 1.21\n", 0o644)
	writeTests(t, fx, 40)
	// Edited tests: an untracked test file in the lane.
	mustWrite(t, filepath.Join(mod, "edited", "edited_test.go"), "package mod\n\nimport \"testing\"\n\nfunc TestEditedOne(t *testing.T) {}\n", 0o644)

	refused := []string{
		"cd tools/mod && go test ./...",
		"cd tools/mod && go test -count=1 -v ./...",
		"cd tools/mod && go test ./big",
		"cd tools/mod && go test ./big/...",
		"cd tools/mod && go test -run . ./big",
		"cd tools/mod && go test -run '.*' ./...",
		"go -C tools/mod test ./...",
		"cd tools/mod/big && go test",
		"cd tools/mod && go test -skip TestCase1 -timeout 5m ./...",
		"cd tools/mod && TILLR_SHIM_BYPASS_GO_WHOLE_SUITE='the whole module is needed here' go test ./...",
		// Fuzz-only runs need an explicit empty -run plus a non-empty -fuzz; anything else stays refused.
		"cd tools/mod && go test -fuzz='^FuzzX$' ./big",
		"cd tools/mod && go test -run . -fuzz='^FuzzX$' ./big",
		"cd tools/mod && go test -run='^$' -fuzz= ./big",
		"cd tools/mod && go test -run '^$' -run . -fuzz '^FuzzX$' ./big",
		"cd tools/mod && go test -run TestCase3 -run . ./big",
	}
	passed := []string{
		"cd tools/mod && go build ./...",
		"cd tools/mod && go vet ./...",
		"cd tools/mod && go list ./...",
		"cd tools/mod && go tool cover -h",
		"cd tools/mod && go test -c ./big",
		"cd tools/mod && go test -exec true ./...",
		"cd tools/mod && go test ./big -run '^TestCase3$'",
		"cd tools/mod && go test -run=TestCase3 ./...",
		"cd tools/mod && go test -run='^$' -fuzz='^FuzzX$' -fuzztime=2s ./big",
		"cd tools/mod && go test -run '^$' -fuzz '^FuzzX$' -fuzztime 2s ./big",
		"cd tools/mod && go test ./small",
		"cd tools/mod && go test -count=1 ./small/...",
		"cd tools/mod && go test ./small/...",
		"cd tools/mod && go test -count=1 ./internal/ec2runner/ci/...",
		"cd tools/mod && go test -list . ./...",
		"cd " + fx + " && go test ./...",
		"cd " + fx + " && go test -count=1 .",
	}
	for _, shell := range []string{"/bin/sh", "bash"} {
		for _, cmd := range refused {
			cmd = "cd " + r.lane1 + " && " + cmd
			out, errOut, code := r.run(t, nil, shell, "-c", cmd)
			if code != 1 || strings.Contains(out, "real-go") || !strings.Contains(errOut, "tillr-shim (go/whole-suite)") ||
				!strings.Contains(errOut, "go test -exec true ./...") || !strings.Contains(errOut, "has no `tools/tillr-gate`") ||
				!strings.Contains(errOut, "not by a test verdict") || strings.Contains(errOut, "shards tools/mod -k 6") {
				t.Errorf("%s %q: exit %d out %q err %q", shell, cmd, code, out, errOut)
			}
			if strings.Contains(errOut, "TILLR_SHIM_BYPASS") {
				t.Errorf("the refusal advertises a bypass variable: %q", errOut)
			}
		}
		for _, cmd := range passed {
			if !strings.HasPrefix(cmd, "cd /") {
				cmd = "cd " + r.lane1 + " && " + cmd
			}
			out, errOut, code := r.run(t, nil, shell, "-c", cmd)
			if code != 0 || !strings.Contains(out, "real-go") {
				t.Errorf("%s %q: exit %d out %q err %q", shell, cmd, code, out, errOut)
			}
		}
	}
	// The diff-derived command names edited tests.
	_, errOut, _ := r.sh(t, "cd "+r.lane1+"/tools/mod && go test ./...")
	if !strings.Contains(errOut, "go test ./edited -run '^(TestEditedOne)$'") {
		t.Errorf("no diff-derived -run command: %q", errOut)
	}
	log := r.refusals(t)
	for _, want := range []string{`"kind":"shim.refusal"`, `"tool":"go"`, `"rule":"whole-suite"`, `"target":"tools/mod"`} {
		if !strings.Contains(log, want) {
			t.Errorf("refusal log lacks %s: %s", want, log)
		}
	}
	if strings.Contains(log, `"kind":"shim.bypass"`) {
		t.Errorf("a whole-suite bypass was recorded: %s", log)
	}
	// A loop-written grant lets one run through.
	grant := filepath.Join(r.store, "suite-grants", "run-1", "tools__mod.json")
	mustWrite(t, grant, `{"module":"tools/mod","reason":"broad change","granted_by":"drain"}`, 0o644)
	out, errOut, code := r.sh(t, "cd "+r.lane1+"/tools/mod && go test ./...")
	if code != 0 || !strings.Contains(out, "real-go") {
		t.Errorf("granted run: exit %d out %q err %q", code, out, errOut)
	}
	if !exists(grant+".used") || exists(grant) {
		t.Errorf("grant was not spent")
	}
	if _, _, code := r.sh(t, "cd "+r.lane1+"/tools/mod && go test ./..."); code != 1 {
		t.Errorf("a spent grant allowed a second run: exit %d", code)
	}
}

func TestGoShimShards(t *testing.T) {
	r := newLaneRig(t)
	mustWrite(t, filepath.Join(r.realBin, "go"), "#!/bin/sh\necho real-go \"$@\"\n", 0o755)
	gateMod := filepath.Join(r.lane1, "tools", "tillr-gate")
	mustWrite(t, filepath.Join(gateMod, "go.mod"), "module github.com/mschulkind-oss/tillr-gate\n\ngo 1.21\n", 0o644)
	mod := filepath.Join(r.lane1, "tools", "mod")
	mustWrite(t, filepath.Join(mod, "go.mod"), "module mod\n\ngo 1.21\n", 0o644)
	mustWrite(t, filepath.Join(mod, "edited", "edited_test.go"), "package mod\n\nimport \"testing\"\n\nfunc TestEditedOne(t *testing.T) {}\n", 0o644)
	fx := filepath.Join(filepath.Dir(r.realBin), "tmp", "fx")
	mustWrite(t, filepath.Join(fx, "go.mod"), "module fx\n\ngo 1.21\n", 0o644)

	refused := []struct {
		cmd     string
		wantMod string
	}{
		{"go run -C tools/tillr-gate . shards tools/mod -k 6", "tools/mod"},
		{"go run -C=tools/tillr-gate . shards -k 6 tools/mod", "tools/mod"},
		{"cd tools/tillr-gate && go run . shards ../mod -k 6", "tools/mod"},
		{"go run ./tools/tillr-gate shards tools/mod", "tools/mod"},
		{"go run -C tools/tillr-gate . shards", "tools/tillr-gate"},
		{"TILLR_SHIM_BYPASS_GO_WHOLE_SUITE='needed' go run -C tools/tillr-gate . shards tools/mod -k 6", "tools/mod"},
	}
	passed := []string{
		"go run -C tools/tillr-gate . shards -h",
		"go run -C tools/tillr-gate . shards --edge-digest mod/pkg",
		"go run -C tools/tillr-gate . shards " + fx + " -k 6",
		"go run -C tools/tillr-gate . gate --help",
		"go run -C tools/mod . shards tools/mod",
	}
	for _, shell := range []string{"/bin/sh", "bash"} {
		for _, tc := range refused {
			cmd := "cd " + r.lane1 + " && " + tc.cmd
			out, errOut, code := r.run(t, nil, shell, "-c", cmd)
			if code != 1 || strings.Contains(out, "real-go") || !strings.Contains(errOut, "tillr-shim (go/whole-suite)") ||
				!strings.Contains(errOut, "go test -exec true ./...") || !strings.Contains(errOut, "declared-gate/lane-shim mismatch") ||
				!strings.Contains(errOut, "do not report this policy refusal in CHECKS") || !strings.Contains(errOut, "shards "+tc.wantMod+" -k 6") {
				t.Errorf("%s %q: exit %d out %q err %q", shell, tc.cmd, code, out, errOut)
			}
			if strings.Contains(errOut, "TILLR_SHIM_BYPASS") {
				t.Errorf("the refusal advertises a bypass variable: %q", errOut)
			}
		}
		for _, cmd := range passed {
			out, errOut, code := r.run(t, nil, shell, "-c", "cd "+r.lane1+" && "+cmd)
			if code != 0 || !strings.Contains(out, "real-go") {
				t.Errorf("%s %q: exit %d out %q err %q", shell, cmd, code, out, errOut)
			}
		}
	}
	// The diff-derived command names edited tests.
	_, errOut, _ := r.sh(t, "cd "+r.lane1+" && go run -C tools/tillr-gate . shards tools/mod -k 6")
	if !strings.Contains(errOut, "go test ./edited -run '^(TestEditedOne)$'") {
		t.Errorf("no diff-derived -run command: %q", errOut)
	}
	// A loop-written grant lets `go run -C tools/tillr-gate . shards` through without spending it
	// (tillr-gate shards itself spends it), except on the reserved proof slot class.
	grant := filepath.Join(r.store, "suite-grants", "run-1", "tools__mod.json")
	mustWrite(t, grant, `{"module":"tools/mod","reason":"broad change","granted_by":"drain"}`, 0o644)
	if _, _, code := r.sh(t, "cd "+r.lane1+" && go run -C tools/tillr-gate . shards tools/mod --slot-class proof"); code != 1 {
		t.Errorf("proof slot class should be refused even with a grant: exit %d", code)
	}
	out, errOut, code := r.sh(t, "cd "+r.lane1+" && go run -C tools/tillr-gate . shards tools/mod -k 6")
	if code != 0 || !strings.Contains(out, "real-go") {
		t.Errorf("granted shards run: exit %d out %q err %q", code, out, errOut)
	}
	if !exists(grant) {
		t.Errorf("go shim spent the grant before tillr-gate shards could")
	}
}

func TestGoShimOffForARunThatDoesNotLand(t *testing.T) {
	r := newLaneRigWith(t, false)
	mustWrite(t, filepath.Join(r.realBin, "go"), "#!/bin/sh\necho real-go \"$@\"\n", 0o755)
	mod := filepath.Join(r.lane1, "tools", "mod")
	mustWrite(t, filepath.Join(mod, "go.mod"), "module mod\n\ngo 1.21\n", 0o644)
	if out, _, code := r.sh(t, "cd "+mod+" && go test ./..."); code != 0 || !strings.Contains(out, "real-go") {
		t.Errorf("exit %d out %q", code, out)
	}
}

func TestGoShimRefusalNamesEvidenceReproduce(t *testing.T) {
	r := newLaneRig(t)
	mustWrite(t, filepath.Join(r.realBin, "go"), "#!/bin/sh\necho real-go \"$@\"\n", 0o755)
	mod := filepath.Join(r.lane1, "tools", "mod")
	mustWrite(t, filepath.Join(mod, "go.mod"), "module mod\n\ngo 1.21\n", 0o644)
	ev := filepath.Join(filepath.Dir(r.realBin), "evidence.json")
	// Compact JSON with an escaped quote and an escaped ampersand, as encoding/json writes it.
	mustWrite(t, ev, `{"checks":[{"id":"c","cases":[{"name":"TestA","reproduce":"go -C tools/mod test ./x -run '^TestA$' -count=1 && true"},{"name":"TestB","reproduce":"echo \"hi\""}]}]}`, 0o644)
	// A worker that points the variable elsewhere only changes the remedy text, never the log.
	_, errOut, code := r.run(t, []string{"TILLR_EVIDENCE_FILE=" + ev, "TILLR_SHIM_LOG=/dev/null", "TILLR_TRACE_DIR=/nonexistent"}, "/bin/sh", "-c", "cd "+mod+" && go test ./...")
	if code != 1 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"go -C tools/mod test ./x -run '^TestA$' -count=1 && true", `echo "hi"`, "$TILLR_EVIDENCE_FILE"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("remedy lacks %q: %s", want, errOut)
		}
	}
	if log := r.refusals(t); !strings.Contains(log, `"rule":"whole-suite"`) {
		t.Errorf("refusal not logged to the pinned path: %q", log)
	}
}

func TestGoShimRunsRealGoWhenMiseShimsFirstOnPATH(t *testing.T) {
	for _, tc := range []struct {
		name           string
		duplicateAfter bool
	}{
		{"mise first", false},
		{"mise first and after lane shim", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLaneRig(t)
			mustWrite(t, filepath.Join(r.realBin, "go"), "#!/bin/sh\necho real-go \"$@\"\n", 0o755)
			miseShims := filepath.Join(filepath.Dir(r.realBin), "miseshims")
			// Simulate mise's shim fallback: `mise which go` exits 1 (inactive), and invoking
			// the `go` symlink falls back to the next `go` on PATH while guarding against
			// fallback recursion on the same tool in the same chain.
			miseScript := `#!/bin/sh
if [ "$1" = which ]; then
    exit 1
fi
case "${__TEST_MISE_CHAIN:-}" in
    *:go:*)
        echo "mise ERROR shim fallback recursion detected for go" >&2
        exit 1
        ;;
esac
export __TEST_MISE_CHAIN="${__TEST_MISE_CHAIN:-}:go:"
self_dir=$(cd "$(dirname "$0")" && pwd -P)
seen_self=0
IFS=:
for d in $PATH; do
    if [ "$d" = "$self_dir" ]; then
        seen_self=1
        continue
    fi
    [ "$seen_self" = 1 ] || continue
    if [ -x "$d/go" ]; then
        exec "$d/go" "$@"
    fi
done
exit 1
`
			mustWrite(t, filepath.Join(miseShims, "mise"), miseScript, 0o755)
			if err := os.Symlink("mise", filepath.Join(miseShims, "go")); err != nil {
				t.Fatal(err)
			}

			shimBin := lookupEnvValue(r.env, "TILLR_SHIM_BIN")
			pathValue := miseShims + ":" + shimBin
			if tc.duplicateAfter {
				pathValue += ":" + miseShims
			}
			pathValue += ":" + r.realBin + ":/usr/bin:/bin"

			for _, shell := range []string{"/bin/sh", "bash"} {
				out, errOut, code := r.run(t, []string{"PATH=" + pathValue}, shell, "-c", "go version")
				if code != 0 || !strings.Contains(out, "real-go version") || strings.Contains(errOut, "shim fallback recursion detected") {
					t.Errorf("%s %s: exit %d out %q err %q", tc.name, shell, code, out, errOut)
				}
			}
		})
	}
}

func TestGoShimScratchCloneWholeSuite(t *testing.T) {
	r := newLaneRig(t)
	mustWrite(t, filepath.Join(r.realBin, "go"), "#!/bin/sh\necho real-go \"$@\"\n", 0o755)
	repoMod := filepath.Join(r.lane1, "tools", "mod")
	mustWrite(t, filepath.Join(repoMod, "go.mod"), "module github.com/example/repo-mod\n\ngo 1.21\n", 0o644)

	tmpDir := canonicalPath(lookupEnvValue(r.env, "TMPDIR"))
	scratchClone := filepath.Join(r.scratch, "cand", "tools", "mod")
	tmpClone := filepath.Join(tmpDir, "cand", "tools", "mod")
	for _, clone := range []string{scratchClone, tmpClone} {
		mustWrite(t, filepath.Join(clone, "go.mod"), "module github.com/example/repo-mod\n\ngo 1.21\n", 0o644)
		writeTests(t, filepath.Join(clone, "big"), 26)
	}

	scratchFx := filepath.Join(r.scratch, "fixture")
	tmpFx := filepath.Join(tmpDir, "fixture")
	for _, fx := range []string{scratchFx, tmpFx} {
		mustWrite(t, filepath.Join(fx, "go.mod"), "module example.com/fixture\n\ngo 1.21\n", 0o644)
		writeTests(t, filepath.Join(fx, "big"), 40)
	}

	for _, shell := range []string{"/bin/sh", "bash"} {
		for _, clone := range []string{scratchClone, tmpClone} {
			for _, cmd := range []string{"go test ./...", "go test ./big"} {
				out, errOut, code := r.run(t, nil, shell, "-c", "cd "+clone+" && "+cmd)
				if code != 1 || strings.Contains(out, "real-go") ||
					!strings.Contains(errOut, "tillr-shim (go/whole-suite)") ||
					!strings.Contains(errOut, "has no `tools/tillr-gate`") {
					t.Errorf("%s %s (%s): exit %d out %q err %q", shell, cmd, clone, code, out, errOut)
				}
			}
			out, errOut, code := r.run(t, nil, shell, "-c", "cd "+clone+" && go test ./big -run '^TestCase3$'")
			if code != 0 || !strings.Contains(out, "real-go") {
				t.Errorf("%s targeted in %s: exit %d out %q err %q", shell, clone, code, out, errOut)
			}
		}
		for _, fx := range []string{scratchFx, tmpFx} {
			out, errOut, code := r.run(t, nil, shell, "-c", "cd "+fx+" && go test ./...")
			if code != 0 || !strings.Contains(out, "real-go") {
				t.Errorf("%s synthetic fixture %s: exit %d out %q err %q", shell, fx, code, out, errOut)
			}
		}
	}

	// A matching loop-written suite grant allows one whole-suite run inside the scratch clone.
	grant := filepath.Join(r.store, "suite-grants", "run-1", "tools__mod.json")
	mustWrite(t, grant, `{"module":"tools/mod","reason":"scratch verify","granted_by":"drain"}`, 0o644)
	out, errOut, code := r.sh(t, "cd "+scratchClone+" && go test ./...")
	if code != 0 || !strings.Contains(out, "real-go") {
		t.Errorf("granted scratch clone run: exit %d out %q err %q", code, out, errOut)
	}
	if !exists(grant+".used") || exists(grant) {
		t.Errorf("grant was not spent")
	}
}

func TestGoShimWholeSuiteConfigured(t *testing.T) {
	r := newLaneRig(t)
	mustWrite(t, filepath.Join(r.realBin, "go"), "#!/bin/sh\necho real-go \"$@\"\n", 0o755)
	mod := filepath.Join(r.lane1, "tools", "mod")
	mustWrite(t, filepath.Join(mod, "go.mod"), "module mod\n\ngo 1.21\n", 0o644)
	writeTests(t, filepath.Join(mod, "small"), 25)
	writeTests(t, filepath.Join(mod, "big"), 26)
	other := filepath.Join(r.lane1, "tools", "other")
	mustWrite(t, filepath.Join(other, "go.mod"), "module other\n\ngo 1.21\n", 0o644)
	writeTests(t, filepath.Join(other, "big"), 40)

	install := func(t *testing.T, ceiling int64, modules []string) {
		t.Helper()
		env, err := InstallLaneShims(LaneShimSpec{
			DurableDir: r.scratch, RepoRoot: r.root, LaneRoot: filepath.Join(r.root, ".tillr", "lanes"), TargetDir: r.lane1,
			OutputDir: r.outputs, StoreDir: r.store, LaneBranch: "tillr/lane-01", ExecID: "exec-lane-01",
			WorkDir: r.lane1, LogDir: filepath.Dir(r.log), GitLanding: true,
			WholeSuiteTestCeiling: ceiling, WholeSuiteModules: modules,
		}, r.env)
		if err != nil {
			t.Fatal(err)
		}
		r.env = env
	}
	refused := func(t *testing.T, extra []string, cmd string) bool {
		t.Helper()
		out, errOut, code := r.run(t, extra, "/bin/sh", "-c", "cd "+r.lane1+" && "+cmd)
		if code == 1 && strings.Contains(errOut, "tillr-shim (go/whole-suite)") && !strings.Contains(out, "real-go") {
			return true
		}
		if code != 0 || !strings.Contains(out, "real-go") {
			t.Fatalf("%q: exit %d out %q err %q", cmd, code, out, errOut)
		}
		return false
	}

	t.Run("default ceiling refuses 26 tests and admits 25", func(t *testing.T) {
		install(t, 0, nil)
		if !refused(t, nil, "cd tools/mod/big && go test") || refused(t, nil, "cd tools/mod/small && go test") {
			t.Fatal("default ceiling did not refuse 26 tests and admit 25")
		}
	})

	t.Run("configured ceiling lowers the threshold", func(t *testing.T) {
		install(t, 10, nil)
		if !refused(t, nil, "cd tools/mod/small && go test") {
			t.Fatal("ceiling 10 admitted an unnarrowed 25-test package")
		}
	})

	t.Run("listed module is exempt; unlisted module stays refused", func(t *testing.T) {
		install(t, 0, []string{"tools/mod"})
		if refused(t, nil, "cd tools/mod && go test ./...") || refused(t, nil, "cd tools/mod/big && go test") {
			t.Fatal("listed module tools/mod was refused")
		}
		if !refused(t, nil, "cd tools/other && go test ./...") {
			t.Fatal("unlisted module tools/other was admitted")
		}
	})

	t.Run("worker environment cannot widen the configured values", func(t *testing.T) {
		install(t, 0, nil)
		if !refused(t, []string{"TILLR_GO_WHOLE_SUITE_CEILING=1000"}, "cd tools/mod/big && go test") {
			t.Fatal("worker-set ceiling bypassed the guard")
		}
		if !refused(t, []string{"TILLR_GO_WHOLE_SUITE_MODULES=tools/other"}, "cd tools/other && go test ./...") {
			t.Fatal("worker-set module list bypassed the guard")
		}
	})
}

// TestGoShimConsumerRemedyUnblocksWholeSuite follows the refusal's own remedy (TILLR-319): in a
// repository without tools/tillr-gate, writing the printed [lanes] whole_suite_modules line to
// .tillr.toml admits the refused `go test ./...`, for a standalone tool module and for a module at
// the repository root. A repository with tools/tillr-gate keeps the grant remedy instead.
func TestGoShimConsumerRemedyUnblocksWholeSuite(t *testing.T) {
	remedy := regexp.MustCompile("`\\[lanes\\] (whole_suite_modules = \\[\"[^\"]*\"\\])`")
	setup := func(t *testing.T, module string) (*laneRig, string) {
		t.Helper()
		r := newLaneRig(t)
		mustWrite(t, filepath.Join(r.realBin, "go"), "#!/bin/sh\necho real-go \"$@\"\n", 0o755)
		mod := filepath.Join(r.lane1, module)
		mustWrite(t, filepath.Join(mod, "go.mod"), "module consumer\n\ngo 1.21\n", 0o644)
		writeTests(t, filepath.Join(mod, "big"), 26)
		return r, "cd " + mod + " && go test ./..."
	}

	for _, module := range []string{"fathom", "."} {
		t.Run("no gate, module "+module, func(t *testing.T) {
			r, cmd := setup(t, module)
			nested := filepath.Join(r.lane1, "nested")
			mustWrite(t, filepath.Join(nested, "go.mod"), "module nested\n\ngo 1.21\n", 0o644)
			_, errOut, code := r.sh(t, cmd)
			match := remedy.FindStringSubmatch(errOut)
			if code != 1 || match == nil {
				t.Fatalf("refusal names no whole_suite_modules remedy: exit %d err %q", code, errOut)
			}
			mustWrite(t, filepath.Join(r.root, ".tillr.toml"), "[lanes]\n"+match[1]+"\n", 0o644)
			cfg, err := settings.ReadLaneWholeSuite(r.root)
			if err != nil {
				t.Fatalf("the printed remedy is not a valid setting: %v", err)
			}
			r.env, err = InstallLaneShims(LaneShimSpec{
				DurableDir: r.scratch, RepoRoot: r.root, LaneRoot: filepath.Join(r.root, ".tillr", "lanes"), TargetDir: r.lane1,
				OutputDir: r.outputs, StoreDir: r.store, LaneBranch: "tillr/lane-01", ExecID: "exec-lane-01",
				WorkDir: r.lane1, LogDir: filepath.Dir(r.log), GitLanding: true,
				WholeSuiteTestCeiling: cfg.TestCeiling, WholeSuiteModules: cfg.Modules,
			}, r.env)
			if err != nil {
				t.Fatal(err)
			}
			if out, errOut, code := r.sh(t, cmd); code != 0 || !strings.Contains(out, "real-go test ./...") {
				t.Errorf("still refused after following the remedy: exit %d out %q err %q", code, out, errOut)
			}
			// The exemption is by exact path, so it never spreads to another module, even from the root.
			if _, errOut, code := r.sh(t, "cd "+nested+" && go test ./..."); code != 1 || !strings.Contains(errOut, "tillr-shim (go/whole-suite)") {
				t.Errorf("exempting %q admitted module nested: exit %d err %q", module, code, errOut)
			}
		})
	}

	t.Run("gate present", func(t *testing.T) {
		r, cmd := setup(t, "fathom")
		mustWrite(t, filepath.Join(r.lane1, "tools", "tillr-gate", "go.mod"), "module github.com/mschulkind-oss/tillr-gate\n\ngo 1.21\n", 0o644)
		_, errOut, code := r.sh(t, cmd)
		if code != 1 || !strings.Contains(errOut, "the loop stages the grant") || !strings.Contains(errOut, "shards fathom -k 6") {
			t.Errorf("gated refusal lacks the grant remedy: exit %d err %q", code, errOut)
		}
		if strings.Contains(errOut, "whole_suite_modules") {
			t.Errorf("gated refusal names the consumer opt-in: %q", errOut)
		}
	})
}
