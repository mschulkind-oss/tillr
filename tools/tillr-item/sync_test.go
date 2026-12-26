package main_test

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/store"
)

// syncRepo is a git repository with the given tracked files, plus one untracked document
// whose block must never be read.
func syncRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := scratch(t, "sync-repo")
	gitIn := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	gitIn("init", "-q", "-b", "main")
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitIn("add", "-A")
	gitIn("commit", "-q", "-m", "fixture")
	untracked := "### Draft\n<!-- tillr: item id=\"item-untracked\" paths=\"x/\" -->\n- **c1:** never read\n"
	if err := os.WriteFile(filepath.Join(dir, "docs", "draft.md"), []byte(untracked), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

const syncGood = "### Good\n<!-- tillr: item id=\"item-good\" paths=\"docs/\" -->\n- **c1:** it holds\n"

type syncRecord struct {
	Kind    string `json:"kind"`
	Payload struct {
		DryRun   bool     `json:"dry_run"`
		Created  []string `json:"created"`
		Findings []struct {
			File string `json:"file"`
			Rule string `json:"rule"`
		} `json:"findings"`
		Warnings []struct {
			File    string `json:"file"`
			Rule    string `json:"rule"`
			Message string `json:"message"`
		} `json:"warnings"`
		UnsharedOpen   int `json:"unshared_open"`
		StaleDocBlocks int `json:"stale_doc_blocks"`
	} `json:"payload"`
}

func TestSyncFaceDesignWithoutItemIsRetiredForMirroredRoadmaps(t *testing.T) {
	repo := syncRepo(t, map[string]string{
		"docs/roadmap.md":        "# Roadmap\n[Design](design/example.md)\n",
		"docs/design/example.md": "---\nstage: DESIGN\n---\n# Design\n",
	})
	cmd := filepath.Join(scratch(t, "sync-design-index"), "index.sh")
	stub := "#!/bin/sh\nprintf '%s\\n' '{\"index\":{\"config\":{\"stages\":{\"DESIGN\":\"open\",\"DECIDED\":\"ready\",\"BUILT\":\"built\",\"CURRENT\":\"done\"}},\"documents\":[{\"path\":\"docs/design/example.md\",\"status\":\"in-review\",\"stage\":\"DESIGN\",\"questions\":[]}]}}'\n"
	if err := os.WriteFile(cmd, []byte(stub), 0755); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(scratch(t, "sync-design-warning"), "state.db")
	for _, extra := range [][]string{{"--dry-run"}, {}} {
		args := append([]string{"sync", "--store", db, "--root", repo, "--questions-cmd", cmd, "--json"}, extra...)
		code, out := run(t, args...)
		if code != 0 {
			t.Fatalf("sync exited %d: %s", code, out)
		}
		var record struct {
			Payload struct {
				Warnings []struct {
					Rule string `json:"rule"`
				} `json:"warnings"`
				Findings []any    `json:"findings"`
				Created  []string `json:"created"`
				Updated  []string `json:"updated"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(out, &record); err != nil {
			t.Fatal(err)
		}
		p := record.Payload
		if len(p.Warnings) != 0 || len(p.Findings) != 0 || len(p.Created) != 1 || p.Created[0] != "item-design-design-example" {
			t.Fatalf("mirrored design sync record: %s", out)
		}
	}
	code, out := run(t, "sync", "--store", db, "--root", repo, "--questions-cmd", cmd)
	if code != 0 || strings.Contains(string(out), "design-without-item") {
		t.Fatalf("second sync text: exit %d: %s", code, out)
	}
}

func TestSyncFaceRefusesCloneOfHeldItem(t *testing.T) {
	repo := syncRepo(t, map[string]string{"docs/original.md": syncGood})
	db := filepath.Join(scratch(t, "sync-clone-store"), "state.db")
	if code, out := run(t, "sync", "--store", db, "--root", repo, "--json"); code != 0 {
		t.Fatalf("initial sync exited %d: %s", code, out)
	}
	cloneRepo := syncRepo(t, map[string]string{
		"docs/clone.md": strings.ReplaceAll(syncGood, "item-good", "item-good-v2") +
			strings.ReplaceAll(syncGood, "item-good", "item-sibling"),
	})
	for _, extra := range [][]string{nil, {"--dry-run"}} {
		args := append([]string{"sync", "--store", db, "--root", cloneRepo, "--json"}, extra...)
		code, out := run(t, args...)
		rec := decodeSync(t, out)
		if code != 1 || len(rec.Payload.Findings) != 1 || rec.Payload.Findings[0].Rule != "clone-of-held-item" || len(rec.Payload.Created) != 0 {
			t.Fatalf("clone sync exited %d: %s", code, out)
		}
		for _, want := range []string{"item-good-v2", "item-good", "tillr drain retry --item item-good"} {
			if !strings.Contains(string(out), want) {
				t.Fatalf("finding omits %q: %s", want, out)
			}
		}
	}
}

func decodeSync(t *testing.T, out []byte) syncRecord {
	t.Helper()
	var rec syncRecord
	if err := json.Unmarshal(out, &rec); err != nil {
		t.Fatalf("the sync record is not JSON: %v\n%s", err, out)
	}
	if rec.Kind != "item.sync" {
		t.Fatalf("kind %q, want item.sync", rec.Kind)
	}
	return rec
}

// A store initialized by the store face has every item table, empty (b0c26afac). Preview
// must leave them empty, append no events, and not change the store's content.
func TestSyncDryRunFreshStore(t *testing.T) {
	repo := syncRepo(t, map[string]string{"docs/good.md": syncGood})
	dir := scratch(t, "sync-fresh-store")
	db := filepath.Join(dir, "state.db")
	storeBin := filepath.Join(dir, "tillr-store")
	build := exec.Command("go", "build", "-o", storeBin, ".")
	build.Dir = "../tillr-store"
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building tillr-store: %v\n%s", err, out)
	}
	if out, err := exec.Command(storeBin, "init", "--store", db).CombinedOutput(); err != nil {
		t.Fatalf("initializing the store: %v\n%s", err, out)
	}
	assertEmpty := func() {
		t.Helper()
		s, err := store.OpenRead(context.Background(), db)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			var events int
			if err := r.QueryRow(`SELECT count(*) FROM events`).Scan(&events); err != nil {
				return err
			}
			rows, err := r.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE 'item%'`)
			if err != nil {
				return err
			}
			var names []string
			for rows.Next() {
				var n string
				if err := rows.Scan(&n); err != nil {
					rows.Close()
					return err
				}
				names = append(names, n)
			}
			if err := rows.Close(); err != nil {
				return err
			}
			if len(names) == 0 {
				t.Fatal("initialized store holds no item tables, want them created empty")
			}
			for _, n := range names {
				var count int
				if err := r.QueryRow(`SELECT count(*) FROM "` + n + `"`).Scan(&count); err != nil {
					return err
				}
				if count != 0 {
					t.Fatalf("fresh store table %s holds %d rows, want none", n, count)
				}
			}
			if events != 0 {
				t.Fatalf("fresh store holds %d events, want none", events)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	assertEmpty()
	// The store's content, not its file: a commit stays in the write-ahead log, so the
	// database file's bytes do not move when a face writes (store.Fingerprint).
	before, err := store.Fingerprint(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	code, out := run(t, "sync", "--store", db, "--root", repo, "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("fresh-store preview exited %d: %s", code, out)
	}
	if rec := decodeSync(t, out); !rec.Payload.DryRun || strings.Join(rec.Payload.Created, ",") != "item-good" {
		t.Fatalf("fresh-store preview record %+v", rec.Payload)
	}
	assertEmpty()
	after, err := store.Fingerprint(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatal("preview changed the fresh store's content")
	}
}

// The face's exit contract: 0 when every block was read, 1 when a finding was recorded
// after the good documents were written, 2 for usage, 4 when git cannot list the documents.
// --dry-run creates no store, and an untracked document is never read.
func TestSyncFaceExitCodesAndOutput(t *testing.T) {
	repo := syncRepo(t, map[string]string{"docs/good.md": syncGood})
	db := filepath.Join(scratch(t, "sync-store"), "state.db")

	code, out := run(t, "sync", "--store", db, "--root", repo, "--now", "2026-11-15T12:00:00Z", "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("dry run exited %d: %s", code, out)
	}
	if rec := decodeSync(t, out); !rec.Payload.DryRun || strings.Join(rec.Payload.Created, ",") != "item-good" {
		t.Fatalf("dry run record %+v", rec.Payload)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("a dry run created the store")
	}

	code, out = run(t, "sync", "--store", db, "--root", repo, "--now", "2026-11-15T12:00:00Z")
	if code != 0 || !strings.Contains(string(out), "created 1") || !strings.Contains(string(out), "unshared_open: 0") || !strings.Contains(string(out), "stale_doc_blocks: 0") {
		t.Fatalf("sync exited %d:\n%s", code, out)
	}

	bad := syncRepo(t, map[string]string{
		"docs/good.md": syncGood,
		"docs/bad.md":  "### Bad\n<!-- tillr: item id=\"item-bad\" paths=\"docs/\" state=\"landed\" -->\n- **c1:** x\n",
	})
	db2 := filepath.Join(scratch(t, "sync-store"), "state.db")
	code, out = run(t, "sync", "--store", db2, "--root", bad, "--json")
	if code != 1 {
		t.Fatalf("a finding exited %d, want 1: %s", code, out)
	}
	rec := decodeSync(t, out)
	if strings.Join(rec.Payload.Created, ",") != "item-good" || len(rec.Payload.Findings) != 1 || rec.Payload.Findings[0].Rule != "unknown-attribute" {
		t.Fatalf("record %+v", rec.Payload)
	}

	if code, _ := run(t, "sync", "--root", repo); code != 2 {
		t.Fatalf("sync with no --store exited %d, want 2", code)
	}
	if code, _ := run(t, "sync", "--store", db, "--now", "yesterday"); code != 2 {
		t.Fatalf("a bad --now exited %d, want 2", code)
	}
	// The scratch root lives inside some repository, so a fresh directory there is a
	// subdirectory of it: usage, not a repository root.
	if code, _ := run(t, "sync", "--store", db, "--root", filepath.Join(repo, "docs")); code != 2 {
		t.Fatalf("a subdirectory root exited %d, want 2", code)
	}
	// A git that cannot answer at all is exit 4: GIT_DIR names nothing.
	cmd := exec.Command(itemBin(t), "sync", "--store", db, "--root", repo)
	cmd.Env = append(os.Environ(), "GIT_DIR="+filepath.Join(scratch(t, "no-git"), "missing"))
	if err := cmd.Run(); err == nil {
		t.Fatalf("sync answered with no git repository")
	} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 4 {
		t.Fatalf("a git that cannot answer exited %v, want 4", err)
	}
	if code, out := run(t, "sync", "--help"); code != 0 || !strings.Contains(string(out), "sync") {
		t.Fatalf("sync --help exited %d: %s", code, out)
	}
}

// hangGuard is how long a test waits for an event that is certain to happen before it
// treats the test as hung rather than slow.
const hangGuard = 5 * time.Minute

func TestSyncDoesNotHoldWriteLockDuringVantageIndex(t *testing.T) {
	repo := syncRepo(t, map[string]string{
		"docs/roadmap.md":       "# Roadmap\n\n1. [Sample](design/sample.md)\n",
		"docs/design/sample.md": "---\ntitle: Sample Design\nstage: DECIDED\n---\n\n# Sample Design\n",
	})
	db := filepath.Join(scratch(t, "sync-lock-store"), "state.db")
	// Initialize the store first so concurrent writers open an existing WAL store.
	s, err := store.Open(context.Background(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	work := scratch(t, "sync-lock-signal")
	started := filepath.Join(work, "started")
	if err := syscall.Mkfifo(started, 0o600); err != nil {
		t.Fatal(err)
	}
	release := filepath.Join(work, "release")
	script := filepath.Join(work, "questions.sh")
	body := `#!/bin/sh
printf '\n' > "` + started + `"
while [ ! -f "` + release + `" ]; do sleep 0.01; done
cat <<'EOF'
{"index":{"refused":false,"documents":[{"path":"docs/design/sample.md","status":"accepted","stage":"DECIDED","questions":[]}]}}
EOF
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	startedCh := make(chan error, 1)
	go func() {
		f, err := os.Open(started)
		if err == nil {
			_, err = io.ReadAll(f)
			_ = f.Close()
		}
		startedCh <- err
	}()
	startedDone := false
	defer func() {
		if startedDone {
			return
		}
		if f, err := os.OpenFile(started, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = f.Close()
		}
		<-startedCh
	}()

	cmd := exec.Command(itemBin(t), "sync", "--store", db, "--root", repo, "--roadmap", "docs/roadmap.md", "--questions-cmd", script, "--json")
	var outBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.WriteFile(release, nil, 0o600)
		_ = cmd.Wait()
	}()

	timer := time.NewTimer(hangGuard)
	defer timer.Stop()
	select {
	case err := <-startedCh:
		startedDone = true
		if err != nil {
			t.Fatalf("waiting for questions-cmd start: %v", err)
		}
	case <-timer.C:
		t.Fatalf("questions-cmd did not start in time")
	}

	// While tillr-item sync is waiting on the external Vantage index command,
	// another writer must be able to acquire the store's write lock immediately.
	concurrent, err := store.Open(context.Background(), db, false, store.WithBusyTimeout(0))
	if err != nil {
		t.Fatal(err)
	}
	defer concurrent.Close()
	if err := concurrent.WriteTx(context.Background(), func(*store.Tx) error { return nil }); err != nil {
		t.Fatalf("concurrent write blocked while tillr-item sync ran vantage index: %v", err)
	}

	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("tillr-item sync failed: %v\n%s", err, outBuf.String())
	}
	rec := decodeSync(t, []byte(outBuf.String()))
	if len(rec.Payload.Created) != 1 || rec.Payload.Created[0] != "item-design-design-sample" {
		t.Fatalf("created = %v, want [item-design-design-sample]", rec.Payload.Created)
	}
}

func TestSyncFaceQueuesDisabledTestRepairs(t *testing.T) {
	sel := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestSyncCLI"
	repo := syncRepo(t, map[string]string{
		".tillr.toml": "[gate]\ndisabled_tests = \"tools/gate/disabled-tests.json\"\n",
		"tools/gate/disabled-tests.json": `{
  "version": 1,
  "disabled": [
    {"selector": "` + sel + `", "source": "hand"}
  ]
}
`,
		"docs/roadmap.md": syncGood,
	})
	db := filepath.Join(scratch(t, "sync-disabled-cli"), "state.db")
	code, out := run(t, "sync", "--store", db, "--root", repo, "--json")
	if code != 0 {
		t.Fatalf("sync exited %d: %s", code, out)
	}
	rec := decodeSync(t, []byte(out))
	var repairID string
	for _, id := range rec.Payload.Created {
		if strings.HasPrefix(id, "repair-disabled-") {
			repairID = id
		}
	}
	if repairID == "" {
		t.Fatalf("created = %v, want a repair-disabled-* item", rec.Payload.Created)
	}

	// The repair sync files carries the disabled-test kind that admits it past a cutoff.
	rs, err := store.OpenRead(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	var kind string
	if err := rs.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT repair_kind FROM items WHERE item_id = ?`, repairID).Scan(&kind)
	}); err != nil {
		t.Fatal(err)
	}
	rs.Close()
	if kind != cutoffadmission.RepairDisabledTest {
		t.Fatalf("%s repair_kind = %q, want %q", repairID, kind, cutoffadmission.RepairDisabledTest)
	}

	// Second sync with nothing new uncovered files nothing.
	code2, out2 := run(t, "sync", "--store", db, "--root", repo, "--json")
	if code2 != 0 {
		t.Fatalf("second sync exited %d: %s", code2, out2)
	}
	rec2 := decodeSync(t, []byte(out2))
	if len(rec2.Payload.Created) != 0 || rec2.Payload.UnsharedOpen != 0 {
		t.Fatalf("second sync created=%v unshared_open=%d, want empty and 0", rec2.Payload.Created, rec2.Payload.UnsharedOpen)
	}
}

func TestSyncDesignDirsMonorepo(t *testing.T) {
	t.Run("glob-and-root-design-dirs", func(t *testing.T) {
		repo := syncRepo(t, map[string]string{
			".tillr.toml": "[sync]\ndesign_dirs = [\"docs/design\", \"tools/*/docs/design\"]\n",
			"docs/roadmap.md": "# Roadmap\n" +
				"- [Root](design/root.md)\n" +
				"- [Alpha](../tools/alpha/docs/design/alpha.md)\n" +
				"- [Beta Sub](../tools/beta/docs/design/sub/beta.md)\n",
			"docs/design/root.md": "# Root Design\n",
			"tools/alpha/docs/design/alpha.md": "# Alpha Design\n\n" +
				"### Alpha block\n" +
				"<!-- tillr: item id=\"item-alpha-block\" paths=\"tools/alpha/\" -->\n\n" +
				"- **c1:** Alpha works.\n",
			"tools/beta/docs/design/sub/beta.md": "# Beta Design\n",
			"tools/alpha/notes.md": "### Unscanned\n" +
				"<!-- tillr: item id=\"item-unscanned\" paths=\"tools/alpha/\" -->\n\n" +
				"- **c1:** Should not be scanned.\n",
		})
		db := filepath.Join(scratch(t, "sync-design-dirs-glob"), "state.db")
		code, out := run(t, "sync", "--store", db, "--root", repo, "--json")
		if code != 0 {
			t.Fatalf("sync exited %d: %s", code, out)
		}
		rec := decodeSync(t, []byte(out))
		created := map[string]bool{}
		for _, id := range rec.Payload.Created {
			created[id] = true
		}
		for _, want := range []string{
			"item-alpha-block",
			"item-design-design-root",
			"item-design-tools-beta-docs-design-sub-beta",
		} {
			if !created[want] {
				t.Fatalf("missing expected created item %q in %v", want, rec.Payload.Created)
			}
		}
		if created["item-unscanned"] {
			t.Fatalf("unconfigured file outside design_dirs was scanned: %v", rec.Payload.Created)
		}
	})

	t.Run("explicit-subdir-without-root-docs", func(t *testing.T) {
		repo := scratch(t, "sync-repo-no-root-docs")
		gitIn := func(args ...string) {
			cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		gitIn("init", "-q", "-b", "main")
		files := map[string]string{
			".tillr.toml": "[sync]\ndesign_dirs = [\"tools/alpha/docs/design\"]\n",
			"tools/alpha/docs/design/only.md": "### Only block\n" +
				"<!-- tillr: item id=\"item-only-tool\" paths=\"tools/alpha/\" -->\n\n" +
				"- **c1:** Works without root docs/.\n",
			"tools/beta/docs/design/other.md": "### Other block\n" +
				"<!-- tillr: item id=\"item-other-tool\" paths=\"tools/beta/\" -->\n\n" +
				"- **c1:** Not in configured design_dirs.\n",
		}
		for name, content := range files {
			full := filepath.Join(repo, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		gitIn("add", ".")
		gitIn("commit", "-q", "-m", "fixture")
		db := filepath.Join(scratch(t, "sync-design-dirs-no-root"), "state.db")
		code, out := run(t, "sync", "--store", db, "--root", repo, "--json")
		if code != 0 {
			t.Fatalf("sync exited %d: %s", code, out)
		}
		rec := decodeSync(t, []byte(out))
		if len(rec.Payload.Created) != 1 || rec.Payload.Created[0] != "item-only-tool" {
			t.Fatalf("created = %v, want [item-only-tool]", rec.Payload.Created)
		}
	})

	t.Run("default-unset-preserves-docs-only-scanning", func(t *testing.T) {
		repo := syncRepo(t, map[string]string{
			"docs/design/root.md": "### Root block\n" +
				"<!-- tillr: item id=\"item-root-only\" paths=\"docs/\" -->\n\n" +
				"- **c1:** Root works.\n",
			"tools/alpha/docs/design/alpha.md": "### Alpha block\n" +
				"<!-- tillr: item id=\"item-alpha-ignored\" paths=\"tools/alpha/\" -->\n\n" +
				"- **c1:** Should be ignored when design_dirs is unset.\n",
		})
		db := filepath.Join(scratch(t, "sync-design-dirs-default"), "state.db")
		code, out := run(t, "sync", "--store", db, "--root", repo, "--json")
		if code != 0 {
			t.Fatalf("sync exited %d: %s", code, out)
		}
		rec := decodeSync(t, []byte(out))
		if len(rec.Payload.Created) != 1 || rec.Payload.Created[0] != "item-root-only" {
			t.Fatalf("created = %v, want [item-root-only]", rec.Payload.Created)
		}
	})
}

func TestSyncLegacyPlanTaskInvalidWarningContinues(t *testing.T) {
	repo := syncRepo(t, map[string]string{
		"docs/roadmap.md": "# Roadmap\n" +
			"- [Legacy](design/legacy.md)\n" +
			"- [Good](design/good.md)\n",
		"docs/design/legacy.md": "---\ntitle: Legacy\nstage: DECIDED\n---\n# Legacy\n",
		// Legacy plan missing planning-actions: none and missing criteria -> plan-task-invalid.
		"docs/design/legacy-plan.md": "---\ntitle: Legacy Plan\nstage: DECIDED\ndepends-on:\n  - legacy.md\n---\n# Legacy Plan\n\n## Tasks\n\n### Task t1: Broken legacy task\n- **After:** none\n- **Seat:** build\n",
		"docs/design/good.md":        "---\ntitle: Good\nstage: DECIDED\n---\n# Good\n",
		"docs/design/good-plan.md":   "---\ntitle: Good Plan\nstage: DECIDED\nplanning-actions: none\ndepends-on:\n  - good.md\n---\n# Good Plan\n\n## Tasks\n\n### Task t1: Valid task\n- **After:** none\n- **Seat:** build\n- **Criteria:**\n  - **c1:** Valid task works.\n",
		"docs/other.md": "### Valid inline block\n" +
			"<!-- tillr: item id=\"item-valid-inline\" paths=\"docs/\" -->\n\n" +
			"- **c1:** Inline block syncs despite legacy plan warning.\n",
	})

	db := filepath.Join(scratch(t, "sync-legacy-plan-warning"), "state.db")
	code, out := run(t, "sync", "--store", db, "--root", repo, "--json")
	if code != 0 {
		t.Fatalf("sync with legacy plan-task-invalid exited %d, want 0:\n%s", code, out)
	}
	rec := decodeSync(t, []byte(out))
	if len(rec.Payload.Findings) != 0 {
		t.Fatalf("findings = %+v, want empty (plan-task-invalid must be non-fatal warning)", rec.Payload.Findings)
	}
	hasWarning := false
	for _, w := range rec.Payload.Warnings {
		if w.Rule == "plan-task-invalid" && w.File == "docs/design/legacy-plan.md" {
			hasWarning = true
		}
	}
	if !hasWarning {
		t.Fatalf("warnings = %+v, want structured plan-task-invalid warning for docs/design/legacy-plan.md", rec.Payload.Warnings)
	}
	created := map[string]bool{}
	for _, id := range rec.Payload.Created {
		created[id] = true
	}
	if !created["item-good-t1"] || !created["item-valid-inline"] {
		t.Fatalf("valid files were not synced: created = %v", rec.Payload.Created)
	}
	if created["item-legacy-t1"] {
		t.Fatalf("invalid legacy plan task should be skipped, but created = %v", rec.Payload.Created)
	}

	// Text mode also exits 0 and prints the structured warning line.
	codeText, textOut := run(t, "sync", "--store", db, "--root", repo)
	if codeText != 0 {
		t.Fatalf("text sync exited %d, want 0:\n%s", codeText, textOut)
	}
	if !strings.Contains(string(textOut), "warning: docs/design/legacy-plan.md:") || !strings.Contains(string(textOut), "plan-task-invalid:") {
		t.Fatalf("text output missing structured plan-task-invalid warning:\n%s", textOut)
	}

	// Genuine I/O / git failure still exits non-zero (ExitExternal = 4).
	notARepo := t.TempDir()
	codeErr, errOut := run(t, "sync", "--store", db, "--root", notARepo)
	if codeErr != 4 {
		t.Fatalf("non-git root exited %d, want 4:\n%s", codeErr, errOut)
	}
}
