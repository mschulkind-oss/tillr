package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/testbin"
)

var (
	workflowToolWarmOnce sync.Once
	workflowToolTestBins []*testbin.Binary
	workflowToolTestMu   sync.Mutex
)

func cleanupWorkflowToolTestBins() {
	workflowToolTestMu.Lock()
	bins := append([]*testbin.Binary(nil), workflowToolTestBins...)
	workflowToolTestBins = nil
	workflowToolTestMu.Unlock()
	for _, b := range bins {
		b.Cleanup()
	}
}

func seedWorkflowToolCacheFromTestBin(name, moduleDir, pkg string, env []string) bool {
	cacheDir := resolveWorkflowToolCacheDir()
	if cacheDir == "" {
		return false
	}
	moduleDirs, err := collectWorkflowModuleDirs(moduleDir)
	if err != nil {
		return false
	}
	digest, err := hashWorkflowToolSources(name, moduleDirs, env)
	if err != nil {
		return false
	}
	cachedBin := filepath.Join(cacheDir, name+"-"+digest)
	if info, statErr := os.Stat(cachedBin); statErr == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
		return true
	}
	b := testbin.New(name, moduleDir, pkg)
	workflowToolTestMu.Lock()
	workflowToolTestBins = append(workflowToolTestBins, b)
	workflowToolTestMu.Unlock()
	srcBin, err := b.Resolve()
	if err != nil {
		return false
	}
	if mkErr := os.MkdirAll(cacheDir, 0o755); mkErr != nil {
		return false
	}
	tmpFile, tmpErr := os.CreateTemp(cacheDir, name+"-"+digest+".tmp-*")
	if tmpErr != nil {
		return false
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	_ = os.Remove(tmpPath)
	if err := os.Link(srcBin, tmpPath); err != nil {
		data, rerr := os.ReadFile(srcBin)
		if rerr != nil {
			return false
		}
		if werr := os.WriteFile(tmpPath, data, 0o755); werr != nil {
			_ = os.Remove(tmpPath)
			return false
		}
	}
	if err := os.Rename(tmpPath, cachedBin); err != nil {
		_ = os.Remove(tmpPath)
		return false
	}
	return true
}

func warmWorkflowToolBinaries(root string) {
	workflowToolWarmOnce.Do(func() {
		env := workflowGoEnv()
		tmp, err := os.MkdirTemp("", "workflow-warm-*")
		if err != nil {
			return
		}
		defer os.RemoveAll(tmp)
		var wg sync.WaitGroup
		for _, tool := range [][2]string{{"tillr-workflow-check", "tillr-drain"}, {"tillr-watch", "tillr-watch"}} {
			wg.Add(1)
			go func(name, module string) {
				defer wg.Done()
				pkg := "."
				if name == "tillr-workflow-check" {
					pkg = "./cmd/workflow-check"
				}
				modDir := resolveToolModule(root, module)
				if seedWorkflowToolCacheFromTestBin(name, modDir, pkg, env) {
					return
				}
				_, _ = ensureWorkflowToolPackage(name, modDir, pkg, env, tmp)
			}(tool[0], tool[1])
		}
		wg.Wait()
	})
}

var (
	workflowRepoTmplOnce sync.Once
	workflowRepoTmplDir  string
	workflowRepoTmplBase string
	workflowRepoTmplErr  error
)

func getWorkflowRepoTemplate(root string, personal [2]string) (string, string, error) {
	workflowRepoTmplOnce.Do(func() {
		repo, err := os.MkdirTemp("", "workflow-repo-tmpl-*")
		if err != nil {
			workflowRepoTmplErr = err
			return
		}
		registerTestBinDir(repo)
		gitEnv := append(os.Environ(),
			"GIT_CONFIG_COUNT=2",
			"GIT_CONFIG_KEY_0=user.name",
			"GIT_CONFIG_VALUE_0="+personal[0],
			"GIT_CONFIG_KEY_1=user.email",
			"GIT_CONFIG_VALUE_1="+personal[1],
		)
		runGit := func(args ...string) (string, error) {
			cmd := exec.Command("git", args...)
			cmd.Dir = repo
			cmd.Env = gitEnv
			out, err := cmd.CombinedOutput()
			if err != nil {
				return "", fmt.Errorf("git %v: %w: %s", args, err, out)
			}
			return strings.TrimSpace(string(out)), nil
		}

		if _, err := runGit("init", "-q"); err != nil {
			workflowRepoTmplErr = err
			return
		}
		if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("fixture\n"), 0o644); err != nil {
			workflowRepoTmplErr = err
			return
		}
		toolsDir := filepath.Join(repo, "tools")
		if err := os.MkdirAll(toolsDir, 0o755); err != nil {
			workflowRepoTmplErr = err
			return
		}
		for _, name := range []string{"tillr-watch", "tillr-drain", "tillr-item", "tillr-run", "tillr-land"} {
			if err := os.Symlink(filepath.Join(root, "tools", name), filepath.Join(toolsDir, name)); err != nil {
				workflowRepoTmplErr = err
				return
			}
		}
		tillrDir := filepath.Join(toolsDir, "tillr")
		if err := os.MkdirAll(tillrDir, 0o755); err != nil {
			workflowRepoTmplErr = err
			return
		}
		entries, err := os.ReadDir(filepath.Join(root, "tools", "tillr"))
		if err != nil {
			workflowRepoTmplErr = err
			return
		}
		for _, e := range entries {
			if e.Name() == "examples" {
				exDir := filepath.Join(tillrDir, "examples")
				if err := os.MkdirAll(exDir, 0o755); err != nil {
					workflowRepoTmplErr = err
					return
				}
				if err := copyDirRecursive(filepath.Join(root, "tools", "tillr", "examples", "recorded-verdict"), filepath.Join(exDir, "recorded-verdict")); err != nil {
					workflowRepoTmplErr = err
					return
				}
			} else {
				if err := os.Symlink(filepath.Join(root, "tools", "tillr", e.Name()), filepath.Join(tillrDir, e.Name())); err != nil {
					workflowRepoTmplErr = err
					return
				}
			}
		}

		cfgDir := filepath.Join(repo, "config", "tillr")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			workflowRepoTmplErr = err
			return
		}
		if err := copyDirRecursive(filepath.Join(root, "config", "tillr", "workflows"), filepath.Join(cfgDir, "workflows")); err != nil {
			workflowRepoTmplErr = err
			return
		}
		if err := os.MkdirAll(filepath.Join(cfgDir, "watch"), 0o755); err != nil {
			workflowRepoTmplErr = err
			return
		}
		if _, err := os.Stat(filepath.Join(root, "config", "tillr", "watch")); err == nil {
			if err := copyDirRecursive(filepath.Join(root, "config", "tillr", "watch"), filepath.Join(cfgDir, "watch")); err != nil {
				workflowRepoTmplErr = err
				return
			}
		}
		for _, fName := range []string{"backend-policy.json", "seats.json", "commands.json"} {
			data, err := os.ReadFile(filepath.Join(root, "config", "tillr", fName))
			if err != nil {
				workflowRepoTmplErr = err
				return
			}
			if err := os.WriteFile(filepath.Join(cfgDir, fName), data, 0o644); err != nil {
				workflowRepoTmplErr = err
				return
			}
		}

		if _, err := runGit("add", "."); err != nil {
			workflowRepoTmplErr = err
			return
		}
		if _, err := runGit("commit", "-qm", "chore: fixture"); err != nil {
			workflowRepoTmplErr = err
			return
		}
		base, err := runGit("rev-parse", "HEAD")
		if err != nil {
			workflowRepoTmplErr = err
			return
		}
		workflowRepoTmplDir = repo
		workflowRepoTmplBase = base
	})
	return workflowRepoTmplDir, workflowRepoTmplBase, workflowRepoTmplErr
}

func setupWorkflowRepo(t *testing.T) (string, string, string) {
	t.Helper()
	root, _ := loadTestContext(t)
	warmWorkflowToolBinaries(root)
	return setupChecklistRepo(t)
}

func setupChecklistRepo(t *testing.T) (string, string, string) {
	t.Helper()
	root, id := loadTestContext(t)
	personal := id[0]
	repo := t.TempDir()
	bin := buildRepoGateForTest(t)

	tmplDir, base, err := getWorkflowRepoTemplate(root, personal)
	if err != nil {
		t.Fatal(err)
	}
	if err := copyDirRecursive(tmplDir, repo); err != nil {
		t.Fatal(err)
	}
	return repo, bin, base
}

func commitWorkflowChange(t *testing.T, repo, msg string) string {
	t.Helper()
	_, id := loadTestContext(t)
	personal := id[0]
	gitEnv := append(os.Environ(),
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=user.name",
		"GIT_CONFIG_VALUE_0="+personal[0],
		"GIT_CONFIG_KEY_1=user.email",
		"GIT_CONFIG_VALUE_1="+personal[1],
	)
	for _, args := range [][]string{{"add", "."}, {"commit", "-qm", msg}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = gitEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = repo
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func runWorkflowsCheck(t *testing.T, bin, repo, base, head string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(bin, "workflows", base, head)
	cmd.Dir = repo
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatal(err)
		}
	}
	return code, stdout.String(), stderr.String()
}

func TestWorkflowsRegistry(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	raw, err := os.ReadFile(filepath.Join(root, "tools", "gate", "checks", "workflows.json"))
	if err != nil {
		t.Fatal(err)
	}
	var reg struct {
		Scope     string   `json:"scope"`
		TimeoutMS int      `json:"timeout_ms"`
		Reads     []string `json:"reads"`
	}
	if err := json.Unmarshal(raw, &reg); err != nil {
		t.Fatal(err)
	}
	if reg.Scope != "change" || reg.TimeoutMS != 20000 {
		t.Fatalf("unexpected registry %+v", reg)
	}
	readSet := make(map[string]bool)
	for _, r := range reg.Reads {
		readSet[r] = true
	}
	for _, req := range []string{"definition.json", "config/tillr/", "config/tillr/workflows/", "tools/tillr-watch/", "tools/tillr-watch/rules/"} {
		if !readSet[req] {
			t.Fatalf("missing %s in workflows.json reads", req)
		}
	}
}

func TestWorkflowsUnrelatedSkips(t *testing.T) {
	t.Parallel()
	repo, bin, base := setupWorkflowRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("unrelated change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	head := commitWorkflowChange(t, repo, "docs: unrelated")
	if code, out, errOut := runWorkflowsCheck(t, bin, repo, base, head); code != 0 {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestWorkflowsCleanChangePassesAllSteps(t *testing.T) {
	t.Parallel()
	repo, bin, base := setupWorkflowRepo(t)
	rule := `[[rule]]
id = "test-clean-rule"
scope = "core"
severity = "warning"

[rule.reads]
events = ["drain.refusal"]

[rule.when]
pattern = "count_in_window"
match = "event.kind == \"drain.refusal\""
group_by = "item_id"
threshold = 5
window = "10m"

[rule.delivery]
remediation = "auto-item"
receiver = "foreground"

[rule.guidance]
summary = "Test clean rule for {{subject}}"
check = ["Check {{rule_id}}"]
do = ["Inspect {{subject}}"]
`
	if err := os.WriteFile(filepath.Join(repo, "config", "tillr", "watch", "test-clean.toml"), []byte(rule), 0o644); err != nil {
		t.Fatal(err)
	}
	head := commitWorkflowChange(t, repo, "feat: valid watch rule")
	if code, out, errOut := runWorkflowsCheck(t, bin, repo, base, head); code != 0 {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestWorkflowsInvalidWorkflowFailsStep1(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	repo, bin, base := setupWorkflowRepo(t)
	cycleData, err := os.ReadFile(filepath.Join(root, "tools", "tillr-drain", "drain", "testdata", "workflow-check", "cycle", "check@v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(repo, "config", "tillr", "workflows", "check@v1.json")
	if err := os.WriteFile(p, cycleData, 0o644); err != nil {
		t.Fatal(err)
	}
	head := commitWorkflowChange(t, repo, "feat: cyclic workflow")
	code, out, errOut := runWorkflowsCheck(t, bin, repo, base, head)
	if code != 1 || !strings.Contains(out, p) || !strings.Contains(out, "workflow-cycle") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestWorkflowsInvalidWatchRuleFailsStep2(t *testing.T) {
	t.Parallel()
	repo, bin, base := setupWorkflowRepo(t)
	badRule := `[[rule]]
id = "bad-rule"
scope = "core"
severity = "warning"

[rule.reads]
events = ["nonexistent.event.kind"]

[rule.when]
pattern = "count_in_window"
match = "event.kind == \"nonexistent.event.kind\""
group_by = "item_id"
threshold = 2
window = "5m"

[rule.delivery]
remediation = "auto-item"
receiver = "foreground"

[rule.guidance]
summary = "Bad rule {{subject}}"
check = ["Check"]
do = ["Do"]
`
	if err := os.WriteFile(filepath.Join(repo, "config", "tillr", "watch", "bad-rule.toml"), []byte(badRule), 0o644); err != nil {
		t.Fatal(err)
	}
	head := commitWorkflowChange(t, repo, "feat: invalid watch rule")
	code, out, errOut := runWorkflowsCheck(t, bin, repo, base, head)
	if code != 1 || !strings.Contains(out, "watch-lint-") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestWorkflowsInvalidRecordedVerdictFailsStep3(t *testing.T) {
	t.Parallel()
	repo, bin, base := setupWorkflowRepo(t)
	defnPath := filepath.Join(repo, "tools", "tillr", "examples", "recorded-verdict", "definition.json")
	raw, err := os.ReadFile(defnPath)
	if err != nil {
		t.Fatal(err)
	}
	var defn map[string]any
	if err := json.Unmarshal(raw, &defn); err != nil {
		t.Fatal(err)
	}
	defn["exit"] = map[string]any{"requires_candidate": "commit_required"}
	updated, _ := json.MarshalIndent(defn, "", "  ")
	if err := os.WriteFile(defnPath, append(updated, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	head := commitWorkflowChange(t, repo, "feat: invalid recorded-verdict charter")
	code, out, errOut := runWorkflowsCheck(t, bin, repo, base, head)
	if code != 1 || !strings.Contains(out, "watch-lint-") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestWorkflowsNewBackendPolicyVariantTriggersAndFails(t *testing.T) {
	t.Parallel()
	repo, bin, base := setupWorkflowRepo(t)
	variant := "{\n  \"default_backend\": \"pi\",\n  \"backends\": {\"pi\": {\"adapter\": \"pi\", \"model\": \"m\"}},\n  \"seats\": {\"scout\": \"pi\"}\n}\n"
	if err := os.WriteFile(filepath.Join(repo, "config", "tillr", "backend-policy.variant.json"), []byte(variant), 0o644); err != nil {
		t.Fatal(err)
	}
	head := commitWorkflowChange(t, repo, "feat: invalid backend-policy variant")
	code, out, errOut := runWorkflowsCheck(t, bin, repo, base, head)
	if code != 1 || !strings.Contains(out, "watch-lint-seat-unmapped") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestWorkflowsRecordedVerdictCommitRequiredWorkflowFailsStep3(t *testing.T) {
	t.Parallel()
	repo, bin, base := setupWorkflowRepo(t)
	wfPath := filepath.Join(repo, "tools", "tillr", "examples", "recorded-verdict", "config", "tillr", "workflows", "recorded-verdict@v1.json")
	raw, err := os.ReadFile(wfPath)
	if err != nil {
		t.Fatal(err)
	}
	var wf map[string]any
	if err := json.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	wf["exit"] = map[string]any{"requires_candidate": "commit_required", "requires_nodes": []string{"investigate"}}
	updated, _ := json.MarshalIndent(wf, "", "  ")
	if err := os.WriteFile(wfPath, append(updated, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	head := commitWorkflowChange(t, repo, "feat: commit_required workflow in recorded-verdict")
	code, out, errOut := runWorkflowsCheck(t, bin, repo, base, head)
	if code != 1 || !strings.Contains(out, "watch-lint-charter-candidate") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestWorkflowsChecklistsAbsentDirPasses(t *testing.T) {
	t.Parallel()
	repo, bin, base := setupWorkflowRepo(t)
	// Modify a file under config/tillr/ to trigger the workflows check while config/tillr/checklists/ is absent.
	if err := os.WriteFile(filepath.Join(repo, "config", "tillr", "commands.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	head := commitWorkflowChange(t, repo, "chore: update commands without checklists dir")
	if code, out, errOut := runWorkflowsCheck(t, bin, repo, base, head); code != 0 {
		t.Fatalf("expected pass with absent checklists dir, got code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestWorkflowsChecklistsValidFilePasses(t *testing.T) {
	t.Parallel()
	repo, bin, base := setupChecklistRepo(t)
	clDir := filepath.Join(repo, "config", "tillr", "checklists")
	if err := os.MkdirAll(clDir, 0o755); err != nil {
		t.Fatal(err)
	}
	valid := `{
  "checklist": "deliverable-procedure",
  "version": 1,
  "summary": "Reproduction and scenario runs required before landing.",
  "steps": [
    {
      "id": "repro-base",
      "text": "First reproduction run is executed and its result is recorded."
    },
    {
      "id": "scenario-e2e",
      "text": "One end-to-end scenario run passes and its output is recorded.",
      "claim_class": "verification-only"
    },
    {
      "id": "owner-signoff",
      "text": "Owner decision recorded for live rollout.",
      "claim_class": "owner-only"
    }
  ]
}
`
	if err := os.WriteFile(filepath.Join(clDir, "deliverable-procedure.json"), []byte(valid), 0o644); err != nil {
		t.Fatal(err)
	}
	head := commitWorkflowChange(t, repo, "feat: add valid deliverable-procedure checklist")
	if code, out, errOut := runWorkflowsCheck(t, bin, repo, base, head); code != 0 {
		t.Fatalf("expected valid checklist to pass, got code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestWorkflowsChecklistsInvalidFilesFail(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		filename string
		content  string
		wantErr  string
	}{
		{
			name:     "invalid slug filename",
			filename: "Bad_Name.json",
			content:  `{"checklist":"Bad_Name","version":1,"steps":[{"text":"One step."}]}`,
			wantErr:  "checklist-name",
		},
		{
			name:     "mismatched checklist name",
			filename: "good-slug.json",
			content:  `{"checklist":"other-slug","version":1,"steps":[{"text":"One step."}]}`,
			wantErr:  "\"checklist\" must equal \"good-slug\"",
		},
		{
			name:     "wrong version",
			filename: "good-slug.json",
			content:  `{"checklist":"good-slug","version":2,"steps":[{"text":"One step."}]}`,
			wantErr:  "\"version\" must equal 1",
		},
		{
			name:     "unknown key",
			filename: "good-slug.json",
			content:  `{"checklist":"good-slug","version":1,"extra":true,"steps":[{"text":"One step."}]}`,
			wantErr:  "unknown key \"extra\"",
		},
		{
			name:     "duplicate key",
			filename: "good-slug.json",
			content:  `{"checklist":"good-slug","version":1,"version":1,"steps":[{"text":"One step."}]}`,
			wantErr:  "duplicate key \"version\"",
		},
		{
			name:     "too many steps",
			filename: "good-slug.json",
			content:  `{"checklist":"good-slug","version":1,"steps":[{"text":"1"},{"text":"2"},{"text":"3"},{"text":"4"},{"text":"5"},{"text":"6"},{"text":"7"},{"text":"8"},{"text":"9"}]}`,
			wantErr:  "1..8 entries",
		},
		{
			name:     "invalid claim class",
			filename: "good-slug.json",
			content:  `{"checklist":"good-slug","version":1,"steps":[{"text":"One step.","claim_class":"bogus"}]}`,
			wantErr:  "claim_class",
		},
		{
			name:     "untyped owner criterion",
			filename: "good-slug.json",
			content:  `{"checklist":"good-slug","version":1,"steps":[{"text":"Owner decision recorded for rollout."}]}`,
			wantErr:  "owner-criterion-untyped",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, bin, base := setupChecklistRepo(t)
			clDir := filepath.Join(repo, "config", "tillr", "checklists")
			if err := os.MkdirAll(clDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(clDir, tc.filename), []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			head := commitWorkflowChange(t, repo, "feat: invalid checklist "+tc.name)
			code, out, errOut := runWorkflowsCheck(t, bin, repo, base, head)
			if code != 1 || !strings.Contains(errOut, tc.wantErr) {
				t.Fatalf("case %s: code=%d out=%s err=%s (want %q in stderr)", tc.name, code, out, errOut, tc.wantErr)
			}
		})
	}
}

func TestHashWorkflowToolSourcesIgnoresSiblingInputsAlias(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	module := filepath.Join(root, "tillr-drain")
	writeFixtureFile(t, module, "go.mod", `module example.com/drain

require example.com/dep v0.0.0
replace example.com/dep => ../dep
`)
	writeFixtureFile(t, module, "main.go", "package main\nimport _ \"example.com/dep\"\nfunc main() {}\n")
	writeFixtureFile(t, root, "dep/go.mod", "module example.com/dep\n")
	writeFixtureFile(t, root, "dep/dep.go", "package dep\nconst Value = 1\n")
	writeFixtureFile(t, root, "gate/check.go", "package gate\nconst Check = 1\n")
	writeFixtureFile(t, root, "assets/data.json", "{}")
	if err := os.Symlink("../assets", filepath.Join(module, ".assets")); err != nil {
		t.Fatal(err)
	}

	dirs, err := collectWorkflowModuleDirs(module)
	if err != nil {
		t.Fatal(err)
	}
	digest := func() string {
		t.Helper()
		key, err := hashWorkflowToolSources("tillr-workflow-check", dirs, nil)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	before := digest()
	alias := filepath.Join(module, ".sibling-inputs")
	if err := os.Symlink("..", alias); err != nil {
		t.Fatal(err)
	}
	withAlias := digest()
	if withAlias != before {
		t.Error("adding the drain test alias changed the workflow tool digest")
	}
	writeFixtureFile(t, root, "gate/check.go", "package gate\nconst Check = 2\n")
	afterSibling := digest()
	if afterSibling != withAlias {
		t.Error("editing an unrelated sibling changed the workflow tool digest")
	}
	writeFixtureFile(t, root, "dep/dep.go", "package dep\nconst Value = 2\n")
	afterDep := digest()
	if afterDep == afterSibling {
		t.Error("editing a local replacement did not change the workflow tool digest")
	}
	writeFixtureFile(t, root, "assets/data.json", "[]")
	if digest() == afterDep {
		t.Error("editing a file behind another directory symlink did not change the workflow tool digest")
	}

	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, root, "linked/linked.go", "package linked\nconst Value = 1\n")
	if err := os.Symlink("../linked", alias); err != nil {
		t.Fatal(err)
	}
	beforeEdit := digest()
	writeFixtureFile(t, root, "linked/linked.go", "package linked\nconst Value = 2\n")
	if digest() == beforeEdit {
		t.Error("editing source behind .sibling-inputs pointing to ../linked did not change the workflow tool digest")
	}
}

func TestWorkflowToolBinaryCacheReusesWithoutGo(t *testing.T) {
	modDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(modDir, "go.mod"), []byte("module example.com/tinytool\n\ngo 1.26.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainSrc := "package main\n\nfunc main() {}\n"
	if err := os.WriteFile(filepath.Join(modDir, "main.go"), []byte(mainSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	if os.Getenv("GOCACHE") == "" {
		if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
			if gc := strings.TrimSpace(string(out)); gc != "" {
				t.Setenv("GOCACHE", gc)
			}
		}
	}
	cacheRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheRoot)
	env := workflowGoEnv()
	fallbackDir := t.TempDir()

	bin1, err := ensureWorkflowToolBinary("tinytool", modDir, env, fallbackDir)
	if err != nil {
		t.Fatalf("first ensureWorkflowToolBinary: %v", err)
	}
	if !strings.HasPrefix(bin1, filepath.Join(cacheRoot, "tillr", "repo-gate", "tinytool-")) {
		t.Fatalf("expected cached binary path under XDG_CACHE_HOME, got %q", bin1)
	}

	// Second call with empty PATH must hit the cache and never invoke `go`.
	emptyPath := t.TempDir()
	t.Setenv("PATH", emptyPath)
	noGoEnv := make([]string, 0, len(env))
	for _, e := range env {
		if strings.HasPrefix(e, "PATH=") {
			noGoEnv = append(noGoEnv, "PATH="+emptyPath)
		} else {
			noGoEnv = append(noGoEnv, e)
		}
	}
	bin2, err := ensureWorkflowToolBinary("tinytool", modDir, noGoEnv, fallbackDir)
	if err != nil {
		t.Fatalf("second ensureWorkflowToolBinary (cache hit): %v", err)
	}
	if bin2 != bin1 {
		t.Fatalf("expected identical cached path %q, got %q", bin1, bin2)
	}
}

func TestIsWorkflowSelectedScoping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path string
		want bool
	}{
		{"definition.json", true},
		{"config/tillr/workflows/standard.json", true},
		{"config/tillr/backend-policy.json", true},
		{"tools/tillr-drain/workflow/check.go", true},
		{"tools/tillr-drain/cmd/workflow-check/main.go", true},
		{"tools/tillr-drain/go.mod", true},
		{"tools/tillr-watch/main.go", true},
		{"tools/tillr-watch/rules/core.toml", true},
		{"tools/tillr/store/store.go", true},
		{"tools/tillr-item/item/item.go", true},
		{"tools/gate/checks/workflows.json", true},
		{"tools/gate/workflows.go", true},
		// Non-workflow paths must not trigger workflows.
		{"README.md", false},
		{"docs/guide.md", false},
		{"tools/tillr-gate/run.go", false},
		{"tools/tillr-loop/main.go", false},
		{"tools/tillr-roll/main.go", false},
		{"tools/tillr-run/main.go", false},
		{"tools/tillr-land/main.go", false},
		{"tools/tillr-drain/drain/loop.go", false},
		{"tools/tillr-drain/workflow/check_test.go", false},
		{"tools/tillr-watch/main_test.go", false},
		{"tools/tillr/README.md", false},
		{"tools/tillr-item/README.md", false},
	}
	for _, tc := range cases {
		if got := isWorkflowSelected(tc.path); got != tc.want {
			t.Errorf("isWorkflowSelected(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
