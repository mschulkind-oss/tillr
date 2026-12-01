package roll

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type webRun struct {
	npm       [][]string
	node      int
	viewTags  bool
	viewBuilt bool
	buildEnvs []string
}

// webDeps fakes node and npm; every other command runs for real. failBuild makes `npm run build` fail.
func webDeps(rec *webRun, failBuild bool) *Deps {
	return &Deps{
		Stdout: io.Discard,
		Stderr: io.Discard,
		TestCommit: func(root, source, work, tip, store string, old map[string]BuildFact, buildEnv []string) error {
			return nil
		},
		Run: func(args []string, opts RunOpts) (CmdResult, error) {
			switch args[0] {
			case "node":
				rec.node++
				return CmdResult{}, nil
			case "npm":
				rec.npm = append(rec.npm, append([]string(nil), args...))
				if args[3] == "run" {
					rec.buildEnvs = append(rec.buildEnvs, strings.Join(opts.Env, "\n"))
					if failBuild {
						return CmdResult{}, errors.New("tsc: compile error")
					}
					dist := filepath.Join(args[2], "dist")
					if err := os.MkdirAll(dist, 0o755); err != nil {
						return CmdResult{}, err
					}
					return CmdResult{}, os.WriteFile(filepath.Join(dist, "index.html"), []byte("<html>"), 0o644)
				}
				if args[3] == "ci" {
					return CmdResult{}, os.MkdirAll(filepath.Join(args[2], "node_modules"), 0o755)
				}
			case "go":
				if len(args) > 1 && args[1] == "build" && strings.HasSuffix(opts.Dir, "tillr-view") {
					rec.viewBuilt = true
					for _, a := range args {
						if a == "observatory" {
							rec.viewTags = true
						}
					}
				}
			}
			return Run(args, opts, nil)
		},
	}
}

func writeWeb(t *testing.T, root, body string) {
	t.Helper()
	web := filepath.Join(root, WebDir)
	for rel, data := range map[string]string{
		"package.json":      `{"name":"x"}`,
		"package-lock.json": `{"lock":1}`,
		"index.html":        "<html>",
		"src/main.ts":       body,
	} {
		p := filepath.Join(web, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// recordView records a drain.build-started view fact at revision, as the running view would.
func recordView(t *testing.T, root, revision string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(root, ".tillr", "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	payload, _ := json.Marshal(map[string]any{"role": "view", "revision": revision})
	if _, err := db.Exec(`INSERT INTO events(ts, kind, payload) VALUES (0, 'drain.build-started', ?)`, string(payload)); err != nil {
		t.Fatal(err)
	}
}

// webFixture commits web sources (commit W), records the running view at W, then commits an
// unrelated Go change and returns its sha as the tip to roll.
func webFixture(t *testing.T) (root, live, tip, webCommit string, git func(...string) string) {
	root, live, git = setupRollFixture(t, t.TempDir(), "")
	writeWeb(t, root, "export {}")
	git("add", ".")
	git("commit", "-qm", "web")
	webCommit = git("rev-parse", "HEAD")
	recordView(t, root, webCommit)
	if err := os.WriteFile(filepath.Join(root, "tools", "tillr-drain", "main.go"), []byte("package main\nfunc main() { _ = 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("commit", "-qam", "go change")
	return root, live, git("rev-parse", "HEAD"), webCommit, git
}

func stampDist(t *testing.T, root string) {
	t.Helper()
	web := filepath.Join(root, WebDir)
	digest, err := webSourceDigest(web)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(web, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(web, "dist", "index.html"), []byte("<html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(web, webDigestStamp), []byte(digest+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestChangedWebInputsRunNpmBuildBeforeObservatoryBuild(t *testing.T) {
	root, live, _, _, git := webFixture(t)
	writeWeb(t, root, "export const changed = 1")
	git("commit", "-qam", "change web")
	tip := git("rev-parse", "HEAD")
	rec := &webRun{}
	status, err := Roll(root, live, true, false, tip, webDeps(rec, false))
	if err != nil || status != 0 {
		t.Fatalf("Roll: status=%d err=%v", status, err)
	}
	if len(rec.npm) != 2 || rec.npm[0][3] != "ci" || rec.npm[1][3] != "run" || rec.npm[1][4] != "build" {
		t.Fatalf("npm calls = %v, want ci then run build", rec.npm)
	}
	if !strings.Contains(rec.buildEnvs[0], "NODE_DISABLE_COMPILE_CACHE=1") {
		t.Fatalf("build env lacks NODE_DISABLE_COMPILE_CACHE=1")
	}
	if !rec.viewTags {
		t.Fatal("tillr-view was not built with -tags observatory")
	}
}

func TestMissingDigestMatchingDistRebuildsEvenWhenInputsUnchanged(t *testing.T) {
	root, live, tip, _, _ := webFixture(t)
	// A dist with no stamp does not match the tip's sources.
	if err := os.MkdirAll(filepath.Join(root, WebDir, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, WebDir, "dist", "index.html"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := &webRun{}
	if status, err := Roll(root, live, true, false, tip, webDeps(rec, false)); err != nil || status != 0 {
		t.Fatalf("Roll: status=%d err=%v", status, err)
	}
	if len(rec.npm) != 2 || !rec.viewTags {
		t.Fatalf("npm=%v tags=%v, want a rebuild", rec.npm, rec.viewTags)
	}
}

func TestUnchangedWebInputsReuseDistWithoutNodeOrNpm(t *testing.T) {
	root, live, tip, _, _ := webFixture(t)
	stampDist(t, root)
	rec := &webRun{}
	if status, err := Roll(root, live, true, false, tip, webDeps(rec, false)); err != nil || status != 0 {
		t.Fatalf("Roll: status=%d err=%v", status, err)
	}
	if len(rec.npm) != 0 || rec.node != 0 {
		t.Fatalf("npm=%v node=%d, want none", rec.npm, rec.node)
	}
	if !rec.viewTags {
		t.Fatal("reused dist was not embedded with -tags observatory")
	}
}

func TestNpmCiGatedByPlatformAndLockfile(t *testing.T) {
	lock := []byte(`{"lock":1}`)
	mods := filepath.Join(t.TempDir(), WebDir, "node_modules")
	if err := os.MkdirAll(mods, 0o755); err != nil {
		t.Fatal(err)
	}
	shared := strings.TrimSuffix(mods, filepath.Join(WebDir, "node_modules"))
	if got := reusableModules(shared, lock); got != "" {
		t.Fatalf("unstamped node_modules reusable: %q", got)
	}
	write := func(s string) {
		if err := os.WriteFile(filepath.Join(mods, webInstallStamp), []byte(s+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(installStamp(lock))
	if got := reusableModules(shared, lock); got != mods {
		t.Fatalf("current node_modules not reusable: %q", got)
	}
	write("plan9-mips " + strings.Fields(installStamp(lock))[1])
	if got := reusableModules(shared, lock); got != "" {
		t.Fatal("node_modules stamped for another platform was reused")
	}
	write(installStamp(lock))
	if got := reusableModules(shared, []byte(`{"lock":2}`)); got != "" {
		t.Fatal("node_modules for another lockfile was reused")
	}

	// End to end: current shared node_modules skips npm ci but still builds.
	root, live, _, _, git := webFixture(t)
	writeWeb(t, root, "export const changed = 2")
	git("commit", "-qam", "change web")
	tip := git("rev-parse", "HEAD")
	sharedMods := filepath.Join(root, WebDir, "node_modules")
	if err := os.MkdirAll(sharedMods, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sharedMods, webInstallStamp), []byte(installStamp([]byte(`{"lock":1}`))+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := &webRun{}
	if status, err := Roll(root, live, true, false, tip, webDeps(rec, false)); err != nil || status != 0 {
		t.Fatalf("Roll: status=%d err=%v", status, err)
	}
	if len(rec.npm) != 1 || rec.npm[0][3] != "run" {
		t.Fatalf("npm calls = %v, want only run build", rec.npm)
	}
}

func TestFrontEndBuildFailureRefusesAndLeavesLiveUntouched(t *testing.T) {
	root, live, _, _, git := webFixture(t)
	if err := os.WriteFile(filepath.Join(live, "tillr-view"), []byte("old-live"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeWeb(t, root, "export const broken = 1")
	git("commit", "-qam", "change web")
	tip := git("rev-parse", "HEAD")
	rec := &webRun{}
	status, err := Roll(root, live, true, false, tip, webDeps(rec, true))
	if status == 0 && err == nil {
		t.Fatal("Roll succeeded despite a failed front-end build")
	}
	if rec.viewBuilt {
		t.Fatal("tillr-view was built after the front-end build failed")
	}
	got, _ := os.ReadFile(filepath.Join(live, "tillr-view"))
	if string(got) != "old-live" {
		t.Fatalf("live tillr-view changed: %q", got)
	}
	if _, serr := os.Stat(filepath.Join(filepath.Dir(live), Rolled)); serr == nil {
		t.Fatal("rolled stamp written after failure")
	}
}

func TestRollCommitFailsWhenWebDistIndexIsAbsent(t *testing.T) {
	root, live, _, _, git := webFixture(t)
	if err := os.RemoveAll(filepath.Join(root, WebDir)); err != nil {
		t.Fatal(err)
	}
	git("commit", "-qam", "remove web package")
	tip := git("rev-parse", "HEAD")
	rec := &webRun{}
	status, err := RollCommit(root, live, tip, true, filepath.Join(root, ".tillr", "state.db"), webDeps(rec, false))
	if status == 0 || err == nil {
		t.Fatalf("RollCommit = (%d, %v), want failure when web/dist/index.html is absent", status, err)
	}
	if !strings.Contains(err.Error(), "web/dist/index.html") {
		t.Fatalf("error = %v, want mention of web/dist/index.html", err)
	}
	if rec.viewBuilt {
		t.Fatal("tillr-view build ran despite missing web/dist/index.html")
	}
}
