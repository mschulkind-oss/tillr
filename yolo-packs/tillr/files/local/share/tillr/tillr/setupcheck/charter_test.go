package setupcheck

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/settings"
)

func writeCharterBundle(t *testing.T, dir, name, defJSON string) string {
	t.Helper()
	bundleDir := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Join(bundleDir, "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "definition.json"), []byte(defJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	return bundleDir
}

func testCharterDefJSON(name, briefTpl, hookArg0 string) string {
	return `{"definition":` + `"` + name + `"` + `,"version":1,"states":["queued","blocked","closed","published"],"ready":"queued","blocked":"blocked","closed":"closed","finished":["published","closed"],"transitions":[{"from":"queued","to":"published"}],"prerequisites":[],"completes":"hook","brief_template":` + `"` + briefTpl + `"` + `,"hooks":{"argv":[` + `"` + hookArg0 + `"` + `],"names":["complete-item"]}}`
}

func TestCharterSearchPathPrecedence(t *testing.T) {
	root := t.TempDir()
	envDir1 := t.TempDir()
	envDir2 := t.TempDir()
	xdgHome := t.TempDir()
	xdgData1 := t.TempDir()
	xdgData2 := t.TempDir()

	t.Setenv("TILLR_CHARTER_PATH", envDir1+string(os.PathListSeparator)+envDir2)
	t.Setenv("XDG_DATA_HOME", xdgHome)
	t.Setenv("XDG_DATA_DIRS", xdgData1+string(os.PathListSeparator)+xdgData2)

	// Populate XDG_DATA_DIRS[1], XDG_DATA_DIRS[0], XDG_DATA_HOME, TILLR_CHARTER_PATH[1], TILLR_CHARTER_PATH[0], and repo-local.
	writeCharterBundle(t, filepath.Join(xdgData2, "tillr", "charters"), "alpha", testCharterDefJSON("alpha", "brief.md", "./hook.sh"))
	writeCharterBundle(t, filepath.Join(xdgData1, "tillr", "charters"), "alpha", testCharterDefJSON("alpha", "brief.md", "./hook.sh"))
	writeCharterBundle(t, filepath.Join(xdgHome, "tillr", "charters"), "alpha", testCharterDefJSON("alpha", "brief.md", "./hook.sh"))
	writeCharterBundle(t, envDir2, "alpha", testCharterDefJSON("alpha", "brief.md", "./hook.sh"))
	envWinner := writeCharterBundle(t, envDir1, "alpha", testCharterDefJSON("alpha", "brief.md", "./hook.sh"))

	// Without repo-local override, TILLR_CHARTER_PATH[0] wins.
	res, err := ResolveCharter(root, settings.Settings{CharterName: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Origin != "env" || res.CharterDir != envWinner {
		t.Fatalf("got origin=%q dir=%q, want origin=env dir=%q", res.Origin, res.CharterDir, envWinner)
	}

	// Repo-local config/tillr/charters/<name> overrides TILLR_CHARTER_PATH.
	repoWinner := writeCharterBundle(t, filepath.Join(root, "config", "tillr", "charters"), "alpha", testCharterDefJSON("alpha", "brief.md", "./hook.sh"))
	res, err = ResolveCharter(root, settings.Settings{CharterName: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Origin != "repo" || res.CharterDir != repoWinner {
		t.Fatalf("got origin=%q dir=%q, want origin=repo dir=%q", res.Origin, res.CharterDir, repoWinner)
	}

	// XDG_DATA_HOME beats XDG_DATA_DIRS.
	xdgHomeWinner := writeCharterBundle(t, filepath.Join(xdgHome, "tillr", "charters"), "beta", testCharterDefJSON("beta", "brief.md", "./hook.sh"))
	writeCharterBundle(t, filepath.Join(xdgData1, "tillr", "charters"), "beta", testCharterDefJSON("beta", "brief.md", "./hook.sh"))
	res, err = ResolveCharter(root, settings.Settings{CharterName: "beta"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Origin != "xdg-data-home" || res.CharterDir != xdgHomeWinner {
		t.Fatalf("got origin=%q dir=%q, want origin=xdg-data-home dir=%q", res.Origin, res.CharterDir, xdgHomeWinner)
	}

	// XDG_DATA_DIRS[0] beats XDG_DATA_DIRS[1].
	xdgDataWinner := writeCharterBundle(t, filepath.Join(xdgData1, "tillr", "charters"), "gamma", testCharterDefJSON("gamma", "brief.md", "./hook.sh"))
	writeCharterBundle(t, filepath.Join(xdgData2, "tillr", "charters"), "gamma", testCharterDefJSON("gamma", "brief.md", "./hook.sh"))
	res, err = ResolveCharter(root, settings.Settings{CharterName: "gamma"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Origin != "xdg-data-dirs" || res.CharterDir != xdgDataWinner {
		t.Fatalf("got origin=%q dir=%q, want origin=xdg-data-dirs dir=%q", res.Origin, res.CharterDir, xdgDataWinner)
	}

	// ListCharters deduplicates by name (first match wins) and includes built-in git-lean.
	listed, err := ListCharters(root)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]ResolvedCharter{}
	for _, item := range listed {
		byName[item.Name] = item
	}
	if byName["alpha"].CharterDir != repoWinner || byName["beta"].CharterDir != xdgHomeWinner || byName["gamma"].CharterDir != xdgDataWinner {
		t.Fatalf("ListCharters deduplication mismatch: %+v", byName)
	}
	if !byName[definition.GitLeanName].Builtin {
		t.Fatalf("expected built-in %s in ListCharters", definition.GitLeanName)
	}
}

func TestCharterBundleHelpersAndOverrides(t *testing.T) {
	root := t.TempDir()
	envDir := t.TempDir()
	t.Setenv("TILLR_CHARTER_PATH", envDir)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_DATA_DIRS", t.TempDir())

	bundleDir := writeCharterBundle(t, envDir, "chart", testCharterDefJSON("chart", "brief.md", "./bin/hook.sh"))
	bundleBrief := filepath.Join(bundleDir, "brief.md")
	if err := os.WriteFile(bundleBrief, []byte("bundle brief\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bundleCmds := filepath.Join(bundleDir, "commands.json")
	if err := os.WriteFile(bundleCmds, []byte(`{"step":{"argv":["/bin/true"],"flags":{}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(bundleDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	hookFile := filepath.Join(bundleDir, "bin", "hook.sh")
	if err := os.WriteFile(hookFile, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// RegisterCharterOverride overrides empty .tillr.toml and restores cleanly.
	restore := RegisterCharterOverride(root, CharterOverride{CharterRef: "chart"})
	tpl, ok, err := ResolveCharterBriefTemplate(root, settings.Settings{})
	if err != nil || !ok || tpl != bundleBrief {
		t.Fatalf("ResolveCharterBriefTemplate = (%q, %v, %v), want (%q, true, nil)", tpl, ok, err, bundleBrief)
	}
	cmds, ok, err := ResolveCharterCommandsFile(root)
	if err != nil || !ok || cmds != bundleCmds {
		t.Fatalf("ResolveCharterCommandsFile = (%q, %v, %v), want (%q, true, nil)", cmds, ok, err, bundleCmds)
	}

	// Repo config/tillr/commands.json overrides bundle commands.json.
	if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	repoCmds := filepath.Join(root, "config", "tillr", "commands.json")
	if err := os.WriteFile(repoCmds, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cmds, ok, err = ResolveCharterCommandsFile(root)
	if err != nil || !ok || cmds != repoCmds {
		t.Fatalf("repo ResolveCharterCommandsFile = (%q, %v, %v), want (%q, true, nil)", cmds, ok, err, repoCmds)
	}
	restore()

	// After restore, override is gone.
	res, err := ResolveCharter(root, settings.Settings{})
	if err != nil || res.Configured {
		t.Fatalf("expected unconfigured after restore, got %+v err=%v", res, err)
	}

	// ResolveHookArgv: relative path with separator resolves against charterDir; bare name stays untouched.
	relHooks := ResolveHookArgv(bundleDir, &definition.Hooks{Argv: []string{"./bin/hook.sh", "--flag"}, Names: []string{"complete-item"}})
	if relHooks.Argv[0] != hookFile {
		t.Fatalf("ResolveHookArgv rel = %q, want %q", relHooks.Argv[0], hookFile)
	}
	bareHooks := ResolveHookArgv(bundleDir, &definition.Hooks{Argv: []string{"my-hook-on-path"}, Names: []string{"complete-item"}})
	if bareHooks.Argv[0] != "my-hook-on-path" {
		t.Fatalf("ResolveHookArgv bare = %q, want unchanged", bareHooks.Argv[0])
	}
}
