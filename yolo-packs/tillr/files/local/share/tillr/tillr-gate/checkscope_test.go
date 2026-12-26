package main_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestChecksScopeCustomGoAffectedMixedLayout(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
		malformedEdges   bool
	}{
		{"consumer-go", "services/api/main.go", "package main\nfunc main() {}\n", false},
		{"consumer-config", "services/api/config.json", "{}\n", false},
		{"malformed-tillr-edges", "services/api/config.json", "{}\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := scratch(t, "mixed-layout")
			git(t, root, "init", "-q")
			writeFile(t, root, "tools/tillr-sample/go.mod", "module github.com/mschulkind-oss/tillr-sample\n\ngo 1.24\n")
			writeFile(t, root, "tools/tillr-sample/sample.go", "package sample\n")
			writeFile(t, root, "services/api/go.mod", "module example.org/api\n\ngo 1.24\n")
			if tc.malformedEdges {
				writeFile(t, root, "tools/gate/go-test-edges.json", "{invalid")
			}
			git(t, root, "add", ".")
			commitFixture(t, root, "base")
			writeFile(t, root, tc.path, tc.body)
			git(t, root, "add", tc.path)
			commitFixture(t, root, "add consumer input")

			// Neither the shell's $0 nor a mention of the built-in command selects tillr's modules.
			checks := scratch(t, "checks")
			writeFile(t, checks, "go-affected.json", `{
  "id": "go-affected",
  "label": "go-affected",
  "scope": "change",
  "tier": "heavy",
  "timeout_ms": 5000,
  "reads": ["services/api/"],
  "remember": false,
  "command": ["sh", "-c", "touch go-affected.ran # tillr-gate go-affected", "go-affected"]
}`)
			code, out := run(t, "checks", "--fast-tree", "--scope-to-change", "--base", "HEAD^", "--head", "HEAD",
				"--worktree", root, "--checks", checks, "--logs", scratch(t, "logs"))
			if code != 0 {
				t.Fatalf("checks exited %d: %s", code, out)
			}
			got := decodeVerdict(t, out).Payload.Checks
			if len(got) != 1 || got[0].CheckID != "go-affected" || got[0].Result != "pass" {
				t.Fatalf("want one passing go-affected check: %s", out)
			}
			if _, err := os.Stat(filepath.Join(root, "go-affected.ran")); err != nil {
				t.Fatalf("custom command marker: %v", err)
			}
		})
	}
}

func TestChecksScopeToChangedReads(t *testing.T) {
	root := scratch(t, "changed-reads")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "core.hooksPath=/dev/null", "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name string, body []byte) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("tools/tïllr/main.go", []byte("package main\n"))
	write("docs/README.md", []byte("# Base\n"))
	git("add", ".")
	git("commit", "-qm", "base")
	write("docs/README.md", []byte("# Candidate\n"))
	git("commit", "-qam", "docs only")

	for _, tc := range []struct {
		id, scope string
		reads     []string
	}{
		{"go-build", "tree", []string{"tools/tïllr/"}},
		{"source-change", "change", []string{"tools/tïllr/main.go"}},
		{"repo-wide", "tree", []string{"."}},
		{"undeclared", "tree", nil},
	} {
		decl := map[string]any{"id": tc.id, "label": tc.id, "scope": tc.scope, "tier": "fast",
			"budget_ms": 5000, "command": []string{"touch", tc.id + ".ran"}}
		if tc.reads != nil {
			decl["reads"] = tc.reads
			decl["remember"] = false
		}
		raw, err := json.Marshal(decl)
		if err != nil {
			t.Fatal(err)
		}
		write("checks/"+tc.id+".json", raw)
	}

	run := func(base string, scoped, readsGo, measure bool) {
		t.Helper()
		args := []string{"checks", "--fast-tree", "--base", base, "--head", "HEAD", "--worktree", root,
			"--checks", "checks", "--logs", scratch(t, "logs")}
		if scoped {
			args = append(args, "--scope-to-change")
		}
		var stderr bytes.Buffer
		cmd := exec.Command(gateBinary(t), args...)
		cmd.Env = append(os.Environ(), "TILLR_FAST_TREE_TIMING=")
		if measure {
			cmd.Env = append(cmd.Env, "TILLR_FAST_TREE_TIMING=1")
		}
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("checks: %v\n%s", err, &stderr)
		}
		got := map[string]string{}
		want := map[string]string{"repo-wide": "pass", "undeclared": "pass"}
		for _, id := range []string{"go-build", "source-change"} {
			want[id] = "pass"
			if !readsGo {
				want[id] = "skipped: no changed path is read"
			}
		}
		for _, check := range decodeVerdict(t, out).Payload.Checks {
			got[check.CheckID] = check.Result
		}
		var verdict struct {
			Payload struct {
				WallMS *int64 `json:"wall_ms"`
				Checks []struct {
					CheckID   string `json:"check_id"`
					Execution string `json:"execution"`
					WallMS    *int64 `json:"wall_ms"`
				} `json:"checks"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(out, &verdict); err != nil {
			t.Fatal(err)
		}
		if (verdict.Payload.WallMS != nil) != measure {
			t.Fatalf("unexpected phase wall time: %s", out)
		}
		for _, check := range verdict.Payload.Checks {
			execution, timed := "", false
			if measure {
				execution = "not-run"
				if want[check.CheckID] == "pass" {
					execution, timed = "ran", true
				}
			}
			if check.Execution != execution || (check.WallMS != nil) != timed {
				t.Fatalf("check %s: want execution %q and timed=%t: %s", check.CheckID, execution, timed, out)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("results = %v, want %v", got, want)
		}
		for id, result := range want {
			marker := filepath.Join(root, id+".ran")
			if err := os.Remove(marker); result == "pass" && err != nil || result != "pass" && !os.IsNotExist(err) {
				t.Fatalf("execution marker for %s (%s): %v", id, result, err)
			}
		}
		if scoped && !strings.Contains(stderr.String(), "checks with no declared reads (always run): undeclared\n") {
			t.Fatalf("missing undeclared reads notice:\n%s", &stderr)
		}
		if !readsGo && !strings.Contains(stderr.String(), "skipped: no changed path is read: go-build, source-change\n") {
			t.Fatalf("missing skip notice:\n%s", &stderr)
		}
	}

	run("HEAD^", false, true, false) // Trunk proof does not opt in.
	run("HEAD^", true, false, true)
	run("HEAD^", true, false, true) // No reads means run, even with a remembered pass.
	git("mv", "tools/tïllr/main.go", "docs/moved.go")
	git("commit", "-qm", "rename out of declared reads")
	run("HEAD^", true, true, true) // Both the old path and the new path are considered.
}

func TestChecksScopeSkipIsNotCountedAsFailureOnStall(t *testing.T) {
	t.Setenv("TILLR_FAST_VERDICT_OUT", filepath.Join(scratch(t, "stalled-fast"), "fast.json"))
	gate := fakeGate(t, `#!/bin/sh
printf '%s\n' '{"payload":{"checks":[{"check_id":"go-build","result":"skipped: no changed path is read"},{"check_id":"blocked","result":"stalled","silent_samples":60}]}}' > "$TILLR_FAST_VERDICT_OUT"
exit 6
`)
	plan := planRecord(t, planIn{PlanID: "p-skip", BaseSHA: "base", TreeSHA: "tree", RegistryDigest: "d"})
	cmd := exec.Command(gateBinary(t), "run", "--input", plan, "--worktree", tree(t), "--gate", gate,
		"--output", filepath.Join(scratch(t, "verdict"), "verdict.json"))
	out, err := cmd.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 6 {
		t.Fatalf("exit = %v, want stalled\n%s", err, out)
	}
	if !bytes.Contains(out, []byte("1 skipped, 1 failed")) {
		t.Fatalf("the skipped check must not be counted as failed:\n%s", out)
	}
}

func TestChecksScopeToChangedReadsWithExclusion(t *testing.T) {
	root := scratch(t, "changed-reads-exclusion")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "core.hooksPath=/dev/null", "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name string, body []byte) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("tools/tïllr/main.go", []byte("package main\n"))
	write("tools/tïllr/README.md", []byte("# Tool\n"))
	write("tools/tïllr/docs/guide.md", []byte("# Guide\n"))
	git("add", ".")
	git("commit", "-qm", "base")

	for _, tc := range []struct {
		id, scope, tier string
		reads           []string
		remember        bool
	}{
		{"fast-recursive", "tree", "fast", []string{"tools/tïllr/", "!tools/tïllr/**/*.md"}, false},
		{"fast-top", "tree", "fast", []string{"tools/tïllr/", "!tools/tïllr/*.md"}, false},
		{"change-recursive", "change", "fast", []string{"tools/tïllr/", "!tools/tïllr/**/*.md"}, false},
		{"heavy-proof", "tree", "heavy", []string{"tools/tïllr/", "!tools/tïllr/**/*.md"}, true},
	} {
		decl := map[string]any{
			"id": tc.id, "label": tc.id, "scope": tc.scope, "tier": tc.tier,
			"reads":   tc.reads,
			"command": []string{"sh", "-c", "echo ran >> '" + filepath.Join(root, tc.id+".ran") + "'"},
		}
		if tc.tier == "fast" {
			decl["budget_ms"] = 5000
		} else {
			decl["timeout_ms"] = 5000
		}
		if !tc.remember {
			decl["remember"] = false
		}
		raw, err := json.Marshal(decl)
		if err != nil {
			t.Fatal(err)
		}
		write("checks/"+tc.id+".json", raw)
	}

	runFast := func(want map[string]string) {
		t.Helper()
		var stderr bytes.Buffer
		cmd := exec.Command(gateBinary(t), "checks", "--fast-tree", "--scope-to-change",
			"--base", "HEAD^", "--head", "HEAD", "--worktree", root,
			"--checks", "checks", "--logs", scratch(t, "fast-logs"))
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("fast checks: %v\n%s", err, &stderr)
		}
		got := map[string]string{}
		for _, check := range decodeVerdict(t, out).Payload.Checks {
			got[check.CheckID] = check.Result
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("fast results = %v, want %v", got, want)
		}
		for id, result := range want {
			marker := filepath.Join(root, id+".ran")
			_, statErr := os.Stat(marker)
			if result == "pass" && statErr != nil {
				t.Fatalf("expected %s to run: %v", id, statErr)
			}
			if result != "pass" && !os.IsNotExist(statErr) {
				t.Fatalf("expected %s not to run: %v", id, statErr)
			}
			_ = os.Remove(marker)
		}
	}

	runProof := func(wantMemory string, wantRuns int) {
		t.Helper()
		var stderr bytes.Buffer
		cmd := exec.Command(gateBinary(t), "checks", "--heavy-tree",
			"--base", "HEAD", "--head", "HEAD", "--worktree", root,
			"--checks", "checks", "--logs", scratch(t, "proof-logs"))
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("heavy checks: %v\n%s", err, &stderr)
		}
		var verdict struct {
			Payload struct {
				Checks []struct {
					CheckID string `json:"check_id"`
					Result  string `json:"result"`
					Memory  string `json:"memory"`
				} `json:"checks"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(out, &verdict); err != nil {
			t.Fatal(err)
		}
		if len(verdict.Payload.Checks) != 1 || verdict.Payload.Checks[0].CheckID != "heavy-proof" ||
			verdict.Payload.Checks[0].Result != "pass" || verdict.Payload.Checks[0].Memory != wantMemory {
			t.Fatalf("proof verdict = %+v, want memory=%q", verdict.Payload.Checks, wantMemory)
		}
		raw, err := os.ReadFile(filepath.Join(root, "heavy-proof.ran"))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(string(raw), "ran\n"); got != wantRuns {
			t.Fatalf("heavy-proof run count = %d, want %d", got, wantRuns)
		}
	}

	// Prime proof on base commit.
	runProof("passed", 1)

	// Commit 1: top-level excluded Markdown only.
	write("tools/tïllr/README.md", []byte("# Updated\n"))
	git("commit", "-qam", "top-level docs only")
	runFast(map[string]string{
		"fast-recursive":   "skipped: no changed path is read",
		"fast-top":         "skipped: no changed path is read",
		"change-recursive": "skipped: no changed path is read",
	})
	runProof("remembered", 1)

	// Commit 2: nested excluded Markdown only.
	write("tools/tïllr/docs/guide.md", []byte("# Updated guide\n"))
	git("commit", "-qam", "nested docs only")
	runFast(map[string]string{
		"fast-recursive":   "skipped: no changed path is read",
		"fast-top":         "pass",
		"change-recursive": "skipped: no changed path is read",
	})
	runProof("remembered", 1)

	// Commit 3: included Go source change.
	write("tools/tïllr/main.go", []byte("package main\nfunc main() {}\n"))
	git("commit", "-qam", "code change")
	runFast(map[string]string{
		"fast-recursive":   "pass",
		"fast-top":         "pass",
		"change-recursive": "pass",
	})
	runProof("passed", 2)
}

func TestChecksOfferSelectionAndCachedTreeHits(t *testing.T) {
	root := scratch(t, "offer-selection")
	// The results cache lives under TILLR_SCRATCH_DIR when it is set; a lane run sets it,
	// so clear it to keep the cache at <git-common-dir>/tillr-gate these tests assert.
	t.Setenv("TILLR_SCRATCH_DIR", "")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name string, body []byte) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("tools/main.go", []byte("package main\n"))
	write("docs/README.md", []byte("# Base\n"))
	for _, tc := range []struct {
		id, scope, tier string
		reads           []string
	}{
		{"fast-tree", "tree", "fast", []string{"tools/"}},
		{"fast-change", "change", "fast", []string{"tools/"}},
		{"fast-docs", "tree", "fast", []string{"docs/"}},
		{"heavy-change", "change", "heavy", []string{"tools/"}},
		{"heavy-tree", "tree", "heavy", []string{"tools/"}},
	} {
		decl := map[string]any{
			"id": tc.id, "label": tc.id, "scope": tc.scope, "tier": tc.tier,
			"reads":   tc.reads,
			"command": []string{"sh", "-c", "printf 'ran\\n' >> " + tc.id + ".ran"},
		}
		if tc.tier == "fast" {
			decl["budget_ms"] = 5000
		} else {
			decl["timeout_ms"] = 5000
		}
		raw, err := json.Marshal(decl)
		if err != nil {
			t.Fatal(err)
		}
		write("checks/"+tc.id+".json", raw)
	}
	git("add", ".")
	git("commit", "-qm", "base")

	write("tools/main.go", []byte("package main\nfunc main() {}\n"))
	git("commit", "-qam", "modify tools")

	runOffer := func() map[string]struct {
		Result string
		Memory string
	} {
		t.Helper()
		var stderr bytes.Buffer
		cmd := exec.Command(gateBinary(t), "checks", "--offer", "--scope-to-change",
			"--base", "HEAD^", "--head", "HEAD", "--worktree", root,
			"--checks", "checks", "--logs", scratch(t, "offer-logs"))
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("checks --offer: %v\n%s", err, &stderr)
		}
		var verdict struct {
			Payload struct {
				Result string `json:"result"`
				Checks []struct {
					CheckID string `json:"check_id"`
					Result  string `json:"result"`
					Memory  string `json:"memory"`
				} `json:"checks"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(out, &verdict); err != nil {
			t.Fatal(err)
		}
		if verdict.Payload.Result != "pass" {
			t.Fatalf("verdict result = %q, want pass\n%s", verdict.Payload.Result, out)
		}
		got := make(map[string]struct {
			Result string
			Memory string
		}, len(verdict.Payload.Checks))
		for _, c := range verdict.Payload.Checks {
			got[c.CheckID] = struct {
				Result string
				Memory string
			}{Result: c.Result, Memory: c.Memory}
		}
		return got
	}

	first := runOffer()
	if len(first) != 3 {
		t.Fatalf("selected checks = %v, want 3 (fast-tree, fast-change, fast-docs)", first)
	}
	if first["fast-tree"].Result != "pass" || first["fast-tree"].Memory != "passed" {
		t.Fatalf("first fast-tree = %+v, want pass/passed", first["fast-tree"])
	}
	if first["fast-change"].Result != "pass" {
		t.Fatalf("first fast-change = %+v, want pass", first["fast-change"])
	}
	if first["fast-docs"].Result != "skipped: no changed path is read" {
		t.Fatalf("first fast-docs = %+v, want skipped", first["fast-docs"])
	}
	for _, heavy := range []string{"heavy-change", "heavy-tree"} {
		if _, ok := first[heavy]; ok {
			t.Fatalf("heavy check %s should not be selected by --offer", heavy)
		}
		if _, err := os.Stat(filepath.Join(root, heavy+".ran")); !os.IsNotExist(err) {
			t.Fatalf("heavy check %s should not have executed", heavy)
		}
	}

	// Second run on the same HEAD hits treeFingerprint cache for fast-tree.
	second := runOffer()
	if second["fast-tree"].Result != "pass" || second["fast-tree"].Memory != "remembered" {
		t.Fatalf("second fast-tree = %+v, want pass/remembered", second["fast-tree"])
	}
	raw, err := os.ReadFile(filepath.Join(root, "fast-tree.ran"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), "ran\n"); got != 1 {
		t.Fatalf("fast-tree run count = %d, want 1 (cached hit)", got)
	}
	resultsDir := filepath.Join(root, ".git", "tillr-gate", "evidence", "by-key")
	if entries, err := os.ReadDir(resultsDir); err != nil || len(entries) == 0 {
		t.Fatalf("expected cached results under %s: entries=%v err=%v", resultsDir, entries, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".tillr", "state.db")); !os.IsNotExist(err) {
		t.Fatalf("state.db should not be touched by --offer")
	}
}

func TestChecksOfferMutualExclusion(t *testing.T) {
	for _, other := range []string{"--fast-tree", "--heavy-tree", "--live"} {
		cmd := exec.Command(gateBinary(t), "checks", "--offer", other,
			"--base", "HEAD", "--head", "HEAD", "--logs", scratch(t, "mutex-logs"))
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("expected non-zero exit for --offer %s, got 0\n%s", other, out)
		}
		if !bytes.Contains(out, []byte("mutually exclusive")) {
			t.Fatalf("expected mutually exclusive message for --offer %s, got:\n%s", other, out)
		}
	}
}

func TestChecksOfferEmptySelection(t *testing.T) {
	root := scratch(t, "offer-empty")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name string, body []byte) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("other/file.txt", []byte("base\n"))
	write("checks/fast-docs.json", []byte(`{"id":"fast-docs","label":"fast-docs","scope":"tree","tier":"fast","budget_ms":5000,"reads":["docs/"],"command":["touch","fast-docs.ran"]}`))
	write("checks/heavy-change.json", []byte(`{"id":"heavy-change","label":"heavy-change","scope":"change","tier":"heavy","timeout_ms":5000,"reads":["other/"],"command":["touch","heavy-change.ran"]}`))
	git("add", ".")
	git("commit", "-qm", "base")
	write("other/file.txt", []byte("changed\n"))
	git("commit", "-qam", "change other")

	var stderr bytes.Buffer
	cmd := exec.Command(gateBinary(t), "checks", "--offer", "--scope-to-change",
		"--base", "HEAD^", "--head", "HEAD", "--worktree", root,
		"--checks", "checks", "--logs", scratch(t, "empty-logs"))
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("checks --offer empty selection: %v\n%s", err, &stderr)
	}
	var verdict struct {
		Payload struct {
			Result string `json:"result"`
			Checks []struct {
				CheckID string `json:"check_id"`
				Result  string `json:"result"`
			} `json:"checks"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &verdict); err != nil {
		t.Fatal(err)
	}
	if verdict.Payload.Result != "pass" {
		t.Fatalf("verdict result = %q, want pass\n%s", verdict.Payload.Result, out)
	}
	if len(verdict.Payload.Checks) != 1 || verdict.Payload.Checks[0].CheckID != "fast-docs" || verdict.Payload.Checks[0].Result != "skipped: no changed path is read" {
		t.Fatalf("unexpected checks = %+v", verdict.Payload.Checks)
	}
	for _, marker := range []string{"fast-docs.ran", "heavy-change.ran"} {
		if _, err := os.Stat(filepath.Join(root, marker)); !os.IsNotExist(err) {
			t.Fatalf("check %s should not have executed", marker)
		}
	}
}

func TestChecksOfferSelectsAndCachesPassingTreeChecks(t *testing.T) {
	root := scratch(t, "offer-option-c")
	// The results cache lives under TILLR_SCRATCH_DIR when it is set; a lane run sets it,
	// so clear it to keep the cache at <git-common-dir>/tillr-gate these tests assert.
	t.Setenv("TILLR_SCRATCH_DIR", "")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name string, body []byte) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("tools/main.go", []byte("package main\n"))
	write("docs/README.md", []byte("# Base\n"))
	for _, tc := range []struct {
		id, scope, tier string
		offer           *bool
		budgetMS        int
		timeoutMS       int
		reads           []string
	}{
		{id: "fast-tree", scope: "tree", tier: "fast", budgetMS: 5000, reads: []string{"tools/"}},
		{id: "fast-opt-out", scope: "tree", tier: "fast", offer: new(false), budgetMS: 5000, reads: []string{"tools/"}},
		{id: "heavy-opt-in", scope: "tree", tier: "heavy", offer: new(true), budgetMS: 3000, timeoutMS: 30000, reads: []string{"tools/"}},
		{id: "heavy-default", scope: "tree", tier: "heavy", timeoutMS: 30000, reads: []string{"tools/"}},
		{id: "fast-docs", scope: "tree", tier: "fast", budgetMS: 5000, reads: []string{"docs/"}},
	} {
		decl := map[string]any{
			"id": tc.id, "label": tc.id, "scope": tc.scope, "tier": tc.tier,
			"reads":   tc.reads,
			"command": []string{"sh", "-c", "printf 'ran\\n' >> " + tc.id + ".ran"},
		}
		if tc.offer != nil {
			decl["offer"] = *tc.offer
		}
		if tc.budgetMS != 0 {
			decl["budget_ms"] = tc.budgetMS
		}
		if tc.timeoutMS != 0 {
			decl["timeout_ms"] = tc.timeoutMS
		}
		raw, err := json.Marshal(decl)
		if err != nil {
			t.Fatal(err)
		}
		write("checks/"+tc.id+".json", raw)
	}
	git("add", ".")
	git("commit", "-qm", "base")

	write("tools/main.go", []byte("package main\nfunc main() {}\n"))
	git("commit", "-qam", "modify tools")

	runMode := func(mode, checksDir string) map[string]struct {
		Result string
		Memory string
	} {
		t.Helper()
		var stderr bytes.Buffer
		cmd := exec.Command(gateBinary(t), "checks", mode, "--scope-to-change",
			"--base", "HEAD^", "--head", "HEAD", "--worktree", root,
			"--checks", checksDir, "--logs", scratch(t, "offer-logs"))
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("checks %s: %v\n%s", mode, err, &stderr)
		}
		var verdict struct {
			Payload struct {
				Result string `json:"result"`
				Checks []struct {
					CheckID string `json:"check_id"`
					Result  string `json:"result"`
					Memory  string `json:"memory"`
				} `json:"checks"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(out, &verdict); err != nil {
			t.Fatal(err)
		}
		if verdict.Payload.Result != "pass" {
			t.Fatalf("checks %s verdict result = %q, want pass\n%s", mode, verdict.Payload.Result, out)
		}
		got := make(map[string]struct {
			Result string
			Memory string
		}, len(verdict.Payload.Checks))
		for _, c := range verdict.Payload.Checks {
			got[c.CheckID] = struct {
				Result string
				Memory string
			}{Result: c.Result, Memory: c.Memory}
		}
		return got
	}

	offerGot := runMode("--offer", "checks")
	if len(offerGot) != 3 {
		t.Fatalf("--offer selected checks = %v, want 3 (fast-tree, heavy-opt-in, fast-docs)", offerGot)
	}
	if offerGot["fast-tree"].Result != "pass" || offerGot["fast-tree"].Memory != "passed" {
		t.Fatalf("fast-tree = %+v, want pass/passed", offerGot["fast-tree"])
	}
	if offerGot["heavy-opt-in"].Result != "pass" || offerGot["heavy-opt-in"].Memory != "passed" {
		t.Fatalf("heavy-opt-in = %+v, want pass/passed", offerGot["heavy-opt-in"])
	}
	if offerGot["fast-docs"].Result != "skipped: no changed path is read" {
		t.Fatalf("fast-docs = %+v, want skipped", offerGot["fast-docs"])
	}
	for _, excluded := range []string{"fast-opt-out", "heavy-default"} {
		if _, ok := offerGot[excluded]; ok {
			t.Fatalf("%s should not be selected by --offer", excluded)
		}
		if _, err := os.Stat(filepath.Join(root, excluded+".ran")); !os.IsNotExist(err) {
			t.Fatalf("%s should not have executed during --offer", excluded)
		}
	}

	resultsDir := filepath.Join(root, ".git", "tillr-gate", "evidence", "by-key")
	if entries, err := os.ReadDir(resultsDir); err != nil || len(entries) == 0 {
		t.Fatalf("expected cached results under %s: entries=%v err=%v", resultsDir, entries, err)
	}

	// A subsequent --fast-tree gate call marks the cached fast-tree check as remembered.
	fastGot := runMode("--fast-tree", "checks")
	if fastGot["fast-tree"].Result != "pass" || fastGot["fast-tree"].Memory != "remembered" {
		t.Fatalf("subsequent --fast-tree fast-tree = %+v, want pass/remembered", fastGot["fast-tree"])
	}
	if fastGot["fast-opt-out"].Result != "pass" || fastGot["fast-opt-out"].Memory != "passed" {
		t.Fatalf("subsequent --fast-tree fast-opt-out = %+v, want pass/passed", fastGot["fast-opt-out"])
	}
	raw, err := os.ReadFile(filepath.Join(root, "fast-tree.ran"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), "ran\n"); got != 1 {
		t.Fatalf("fast-tree run count = %d, want 1 (reused by --fast-tree)", got)
	}

	// Reject "offer": true with missing or > 10000 budget_ms.
	for _, bad := range []struct {
		name string
		body string
	}{
		{"missing-budget", `{"id":"bad","label":"bad","scope":"tree","tier":"heavy","offer":true,"timeout_ms":5000,"reads":["tools/"],"command":["true"]}`},
		{"over-cap-budget", `{"id":"bad","label":"bad","scope":"tree","tier":"heavy","offer":true,"budget_ms":10001,"timeout_ms":5000,"reads":["tools/"],"command":["true"]}`},
		{"over-cap-tree", `{"id":"bad","label":"bad","scope":"tree","tier":"fast","offer":true,"budget_ms":10001,"reads":["tools/"],"command":["true"]}`},
	} {
		dir := "bad-checks-" + bad.name
		write(dir+"/bad.json", []byte(bad.body))
		cmd := exec.Command(gateBinary(t), "checks", "--offer", "--scope-to-change",
			"--base", "HEAD^", "--head", "HEAD", "--worktree", root,
			"--checks", dir, "--logs", scratch(t, "bad-logs"))
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("%s: expected validation failure, got exit 0\n%s", bad.name, out)
		}
		if !bytes.Contains(out, []byte("budget_ms")) {
			t.Fatalf("%s: expected budget_ms validation error, got:\n%s", bad.name, out)
		}
	}
}

// A repository can name its own check go-affected without using tillr's Go module layout.
func TestChecksScopeHonorsCustomGoAffectedReads(t *testing.T) {
	root := scratch(t, "custom-go-affected")
	git(t, root, "init", "-q")
	const source = "internal/ghbroker/classify.go"
	writeFile(t, root, "go.mod", "module example.org/affected\n\ngo 1.24\n")
	writeFile(t, root, source, "package ghbroker\nconst Answer = 42\n")
	git(t, root, "add", ".")
	commitFixture(t, root, "base")

	probe := func(name, id string, scoped, wantRun bool) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			checks := scratch(t, "checks")
			writeFile(t, checks, "decl.json", `{
  "id": "`+id+`",
  "label": "Check changed Go packages",
  "scope": "change",
  "tier": "heavy",
  "timeout_ms": 5000,
  "reads": ["internal/", "cmd/"],
  "remember": false,
  "command": ["sh", "-c", "touch did-run; exit 1"]
}`)
			args := []string{"checks", "--fast-tree", "--base", "HEAD^", "--head", "HEAD",
				"--worktree", root, "--checks", checks, "--logs", scratch(t, "logs")}
			if scoped {
				args = append(args, "--scope-to-change")
			}
			code, out := run(t, args...)
			verdict := decodeVerdict(t, out).Payload
			markerErr := os.Remove(filepath.Join(root, "did-run"))
			if len(verdict.Checks) != 1 || verdict.Checks[0].CheckID != id {
				t.Fatalf("want one result for %s: %s", id, out)
			}
			result := verdict.Checks[0].Result
			if wantRun {
				if code != 1 || verdict.Result != "fail" || result != "fail" || markerErr != nil {
					t.Fatalf("want executed failure, got exit %d, verdict %q, check %q, marker: %v", code, verdict.Result, result, markerErr)
				}
			} else if code != 0 || verdict.Result != "pass" || result != "skipped: no changed path is read" || !os.IsNotExist(markerErr) {
				t.Fatalf("want skipped check, got exit %d, verdict %q, check %q, marker: %v", code, verdict.Result, result, markerErr)
			}
		})
	}

	writeFile(t, root, "README.md", "# Example\n")
	git(t, root, "add", "README.md")
	commitFixture(t, root, "docs only")
	probe("unread", "go-affected", true, false)

	writeFile(t, root, source, "package ghbroker\nconst Answer = 41\n")
	git(t, root, "add", source)
	commitFixture(t, root, "change declared input")
	probe("renamed", "repo-affected", true, true)
	probe("unscoped", "go-affected", false, true)
	probe("scoped", "go-affected", true, true)
}

func TestChecksScopeSkipsGoAffectedOnNonGoDiff(t *testing.T) {
	root := scratch(t, "skip-go-affected-non-go")
	git(t, root, "init", "-q")
	writeFile(t, root, "tools/tillr-gate/go.mod", "module github.com/mschulkind-oss/tillr-gate\n\ngo 1.24\n")
	writeFile(t, root, "tools/tillr-gate/main.go", "package main\nfunc main() {}\n")
	writeFile(t, root, "tools/tillr-gate/README.md", "# Sample\n")
	writeFile(t, root, "docs/guide.md", "# Guide\n")
	writeFile(t, root, "config/watched.json", `{"ok":true}`+"\n")
	writeFile(t, root, "tools/gate/go-test-edges.json", `{
  "github.com/mschulkind-oss/tillr-gate": {
    "reads": [
      "config/watched.json"
    ]
  }
}`)

	// Exercise the shipped argv so a wrapper change cannot silently disable
	// scoped selection. Stub only the executable the wrapper calls.
	decl, err := os.ReadFile(filepath.Join("..", "gate", "checks", "go-affected.json"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "checks/go-affected.json", string(decl))
	bin := scratch(t, "bin")
	stub := `#!/bin/sh
[ "$1" = go-affected ] || exit 1
: > go-affected.ran
`
	if err := os.WriteFile(filepath.Join(bin, "tillr-gate"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "checks/fast-ok.json", `{
  "id": "fast-ok",
  "label": "fast-ok",
  "scope": "tree",
  "tier": "fast",
  "budget_ms": 5000,
  "reads": ["."],
  "remember": false,
  "command": ["true"]
}`)
	git(t, root, "add", ".")
	commitFixture(t, root, "base")

	runCase := func(name, rel, content string, wantGoAffected bool) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			_ = os.Remove(filepath.Join(root, "go-affected.ran"))
			writeFile(t, root, rel, content)
			git(t, root, "add", rel)
			commitFixture(t, root, name)

			var stderr bytes.Buffer
			cmd := exec.Command(gateBinary(t), "checks", "--fast-tree", "--scope-to-change",
				"--base", "HEAD^", "--head", "HEAD", "--worktree", root,
				"--checks", "checks", "--logs", scratch(t, "logs-"+name))
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("checks failed: %v\nstderr=%s", err, stderr.String())
			}
			got := map[string]string{}
			for _, check := range decodeVerdict(t, out).Payload.Checks {
				got[check.CheckID] = check.Result
			}
			if got["fast-ok"] != "pass" {
				t.Fatalf("fast-ok = %q, want pass (checks=%v)", got["fast-ok"], got)
			}
			_, ran := os.Stat(filepath.Join(root, "go-affected.ran"))
			if wantGoAffected {
				if got["go-affected"] != "pass" {
					t.Fatalf("go-affected = %q, want pass (checks=%v)", got["go-affected"], got)
				}
				if ran != nil {
					t.Fatalf("expected go-affected.ran to exist: %v", ran)
				}
			} else {
				if got["go-affected"] != "skipped: no changed path is read" {
					t.Fatalf("go-affected = %q, want skipped (checks=%v)", got["go-affected"], got)
				}
				if !os.IsNotExist(ran) {
					t.Fatalf("expected go-affected.ran to not exist, got stat err=%v", ran)
				}
			}
		})
	}

	runCase("docs-only", "docs/guide.md", "# Updated guide\n", false)
	runCase("module-readme-only", "tools/tillr-gate/README.md", "# Updated sample\n", false)
	runCase("declared-edge-input", "config/watched.json", `{"ok":false}`+"\n", true)
	runCase("go-source", "tools/tillr-gate/main.go", "package main\nfunc main() { _ = 1 }\n", true)
}

func TestRepoScopedCheckDeclarationsAndFullRunFallback(t *testing.T) {
	root := scratch(t, "repo-scoped-decls")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "core.hooksPath=/dev/null", "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name string, body []byte) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Copy the four real repo declarations (go-build, go-vet, pack-sync, workflows),
	// replacing only their command with a marker writer so we test their exact reads.
	repoChecksDir := filepath.Join("..", "gate", "checks")
	ids := []string{"go-build", "go-vet", "pack-sync", "workflows"}
	for _, id := range ids {
		raw, err := os.ReadFile(filepath.Join(repoChecksDir, id+".json"))
		if err != nil {
			t.Fatalf("read %s.json: %v", id, err)
		}
		var decl map[string]any
		if err := json.Unmarshal(raw, &decl); err != nil {
			t.Fatalf("unmarshal %s.json: %v", id, err)
		}
		decl["command"] = []string{"sh", "-c", "echo ran > '" + filepath.Join(root, id+".ran") + "'"}
		decl["tools"] = []string{"sh"}
		decl["remember"] = false
		out, err := json.Marshal(decl)
		if err != nil {
			t.Fatal(err)
		}
		write("checks/"+id+".json", out)
	}

	git("init", "-q")
	write("README.md", []byte("# Base\n"))
	git("add", ".")
	git("commit", "-qm", "base")

	runCase := func(name, rel string, scoped bool, wantRan map[string]bool) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			for _, id := range ids {
				_ = os.Remove(filepath.Join(root, id+".ran"))
			}
			write(rel, []byte("// changed "+name+"\n"))
			git("add", ".")
			git("commit", "-qm", name)

			args := []string{"checks", "--fast-tree",
				"--base", "HEAD^", "--head", "HEAD", "--worktree", root,
				"--checks", "checks", "--logs", scratch(t, "logs-"+name)}
			if scoped {
				args = append(args, "--scope-to-change")
			}
			var stderr bytes.Buffer
			cmd := exec.Command(gateBinary(t), args...)
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("checks failed: %v\nstderr=%s", err, stderr.String())
			}
			got := map[string]string{}
			for _, check := range decodeVerdict(t, out).Payload.Checks {
				got[check.CheckID] = check.Result
			}
			for _, id := range ids {
				_, statErr := os.Stat(filepath.Join(root, id+".ran"))
				if wantRan[id] {
					if got[id] != "pass" || statErr != nil {
						t.Errorf("%s: want ran+pass, got result=%q statErr=%v", id, got[id], statErr)
					}
				} else {
					if got[id] != "skipped: no changed path is read" || !os.IsNotExist(statErr) {
						t.Errorf("%s: want skipped+not-run, got result=%q statErr=%v", id, got[id], statErr)
					}
				}
			}
		})
	}

	// Unscoped (full-run / trunk) runs all four checks even on README.md.
	runCase("unscoped-readme", "README.md", false, map[string]bool{
		"go-build": true, "go-vet": true, "pack-sync": true, "workflows": true,
	})
	// Scoped: pure README / docs skips all four.
	runCase("scoped-docs", "docs/guide.md", true, map[string]bool{})
	// Scoped: gate check JSON skips all four.
	runCase("scoped-gate-check-json", "tools/gate/checks/documents.json", true, map[string]bool{})
	// Scoped: tools/observatory skips all four.
	runCase("scoped-observatory", "tools/observatory/run.sh", true, map[string]bool{})
	// Scoped: top-level tools/*.json skips all four.
	runCase("scoped-tools-json", "tools/go-test-durations.json", true, map[string]bool{})
	// Scoped: markdown inside a mirrored Go module runs pack-sync only (not go-build/go-vet/workflows).
	runCase("scoped-module-md", "tools/tillr-drain/README.md", true, map[string]bool{
		"pack-sync": true,
	})
	// Scoped: tillr-gate Go source runs go-build, go-vet, pack-sync, and workflows. The
	// workflows check declares tools/tillr-gate/ in reads because tools/gate depends on
	// tillr-gate (commit 12a4e240), so its compiled repo-gate binary changes with it.
	runCase("scoped-tillr-gate-go", "tools/tillr-gate/run.go", true, map[string]bool{
		"go-build": true, "go-vet": true, "pack-sync": true, "workflows": true,
	})
	// Scoped: workflow Go test file skips workflows, runs go-build, go-vet, pack-sync.
	runCase("scoped-workflow-test", "tools/tillr-watch/main_test.go", true, map[string]bool{
		"go-build": true, "go-vet": true, "pack-sync": true,
	})
	// Scoped: workflow config runs workflows and pack-sync (not go-build/go-vet).
	runCase("scoped-workflow-config", "config/tillr/workflows/standard.json", true, map[string]bool{
		"pack-sync": true, "workflows": true,
	})
	// Scoped: definition.json runs workflows only.
	runCase("scoped-definition-json", "definition.json", true, map[string]bool{
		"workflows": true,
	})
	// Scoped: go.work runs go-build only.
	runCase("scoped-go-work", "go.work", true, map[string]bool{
		"go-build": true,
	})
	// Scoped: yolo-packs/tillr runs pack-sync only.
	runCase("scoped-pack-file", "yolo-packs/tillr/pack.json", true, map[string]bool{
		"pack-sync": true,
	})
}
