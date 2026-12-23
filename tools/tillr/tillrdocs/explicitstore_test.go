package tillrdocs

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

var (
	builtOnce sync.Once
	builtDir  string
	builtErr  error
)

// builtBinaries builds the eight binaries once for the package's explicit-store tests.
func builtBinaries(t *testing.T, root string) string {
	t.Helper()
	builtOnce.Do(func() {
		builtDir, builtErr = os.MkdirTemp("", "tillr-recipe-bin-*")
		if builtErr == nil {
			builtErr = BuildBinariesError(builtDir, root)
		}
	})
	if builtErr != nil {
		t.Fatalf("building the binaries: %v", builtErr)
	}
	return builtDir
}

func TestMain(m *testing.M) {
	code := m.Run()
	if builtDir != "" {
		os.RemoveAll(builtDir)
	}
	os.Exit(code)
}

func recipeOf(t *testing.T, root string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(root, SkillRelPath))
	if err != nil {
		t.Fatal(err)
	}
	section, err := RecipeSection(string(text))
	if err != nil {
		t.Fatal(err)
	}
	return section
}

func TestExplicitStoreRecipeStatesItsParts(t *testing.T) {
	section := recipeOf(t, repoRootForTest(t))
	if errs := RecipeErrors(section); len(errs) > 0 {
		t.Fatalf("the shipped recipe is incomplete: %v", errs)
	}
}

func TestExplicitStoreRecipeGuardFixtures(t *testing.T) {
	section := recipeOf(t, repoRootForTest(t))
	for name, mutate := range map[string]func(string) string{
		"no one-dispatcher statement": func(s string) string { return strings.ReplaceAll(s, "one dispatcher", "a single caller") },
		"no hold named":               func(s string) string { return strings.ReplaceAll(s, "run-link-missing", "a hold") },
		"no events read":              func(s string) string { return strings.ReplaceAll(s, "tillr view events", "tillr view status") },
		"no lane root":                func(s string) string { return strings.ReplaceAll(s, "--lane-root", "--lanes") },
		"no run exec":                 func(s string) string { return strings.ReplaceAll(s, "tillr run exec ", "tillr run request ") },
	} {
		if errs := RecipeErrors(mutate(section)); len(errs) == 0 {
			t.Errorf("%s: the guard accepted the mutated recipe", name)
		}
	}
	if _, err := RecipeSection("## Other\n"); err == nil {
		t.Errorf("a skill with no recipe section was accepted")
	}
}

func TestExplicitStoreRecipeCommandsAnswerHelp(t *testing.T) {
	root := repoRootForTest(t)
	if err := RecipeHelpError(builtBinaries(t, root), root); err != nil {
		t.Fatal(err)
	}
}

// The documented sequence runs as written on a fresh store outside Git.
func TestExplicitStoreRecipeRunsOutsideGit(t *testing.T) {
	root := repoRootForTest(t)
	bin := builtBinaries(t, root)
	script, err := RecipeScript(recipeOf(t, root))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var env []string
	for _, entry := range scrubHelpEnv(bin) {
		if !strings.HasPrefix(entry, "TILLR_") {
			env = append(env, entry)
		}
	}
	env = append(env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir), "TILLR_INSTALL_ROOT="+filepath.Join(dir, "no-install-root"))
	probe := exec.Command("git", "-C", dir, "rev-parse", "--git-dir")
	probe.Env = env
	if out, err := probe.CombinedOutput(); err == nil {
		t.Fatalf("the fixture directory is inside a Git checkout: %s", out)
	}
	run := func(script string) string {
		cmd := exec.Command("sh", "-ec", script)
		cmd.Dir = dir
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("the documented sequence failed: %v\n%s", err, out)
		}
		return string(out)
	}
	out := run(script)
	for _, want := range []string{
		`"kind":"store.report"`, `"kind":"item.record"`, `"kind":"run.record"`,
		`"state":"exited"`, `"end_cause":"normal-exit"`, `"spend_status":"not-applicable"`,
		`"kind":"run.status"`, `"kind":"view.status"`, `"kind":"view.events"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the documented sequence's output lacks %s:\n%s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "consumer", "state.db")); err != nil {
		t.Errorf("the store was not created where the recipe says: %v", err)
	}
}
