package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOpenResultStoreRelocatesToTier2ScratchDirAndPublishesAtomically(t *testing.T) {
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	repo := filepath.Join(t.TempDir(), "repo-a")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "init", "-q")
	runGit(repo, "config", "user.name", "Test")
	runGit(repo, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "add", "a.txt")
	runGit(repo, "commit", "-qm", "init")

	wt := filepath.Join(t.TempDir(), "wt-a")
	runGit(repo, "worktree", "add", "-q", "-b", "wt-a", wt)

	repoOther := filepath.Join(t.TempDir(), "repo-b")
	if err := os.MkdirAll(repoOther, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(repoOther, "init", "-q")
	runGit(repoOther, "config", "user.name", "Test")
	runGit(repoOther, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repoOther, "b.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(repoOther, "add", "b.txt")
	runGit(repoOther, "commit", "-qm", "init")

	// When TILLR_SCRATCH_DIR is unset, openResultStore falls back to <git-common-dir>/tillr-gate.
	t.Setenv("TILLR_SCRATCH_DIR", "")
	fallbackStore, err := openResultStore(repo)
	if err != nil {
		t.Fatalf("openResultStore fallback: %v", err)
	}
	if !strings.HasSuffix(fallbackStore.dir, filepath.Join(".git", "tillr-gate", "results")) {
		t.Fatalf("fallback store dir = %q, want under .git/tillr-gate/results", fallbackStore.dir)
	}

	// When TILLR_SCRATCH_DIR is set, openResultStore relocates to a per-repo hashed subdir.
	scratch := t.TempDir()
	t.Setenv("TILLR_SCRATCH_DIR", scratch)

	s1, err := openResultStore(repo)
	if err != nil {
		t.Fatalf("openResultStore(repo): %v", err)
	}
	s2, err := openResultStore(wt)
	if err != nil {
		t.Fatalf("openResultStore(wt): %v", err)
	}
	sOther, err := openResultStore(repoOther)
	if err != nil {
		t.Fatalf("openResultStore(repoOther): %v", err)
	}

	if s1.dir != s2.dir || s1.evidence != s2.evidence {
		t.Fatalf("worktrees did not share relocated store: %+v vs %+v", s1, s2)
	}
	if s1.dir == sOther.dir {
		t.Fatalf("distinct repos collided on store dir %q", s1.dir)
	}
	if !strings.HasPrefix(s1.dir, scratch+string(filepath.Separator)) {
		t.Fatalf("relocated store dir %q not under TILLR_SCRATCH_DIR %q", s1.dir, scratch)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "tillr-gate")); !os.IsNotExist(err) {
		t.Fatalf("unexpected Tier-3 .git/tillr-gate created: err=%v", err)
	}

	// Atomic publish without fsync works end-to-end and leaves no temp files.
	key := "deadbeef01234567"
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res := storedResult{
		CheckID:    "fast-sample",
		Result:     ResultPass,
		DurationMS: 42,
		Time:       now,
		Tree:       "1111111111111111111111111111111111111111",
		Commit:     "2222222222222222222222222222222222222222",
	}
	if err := s1.publish(key, res); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if err := s1.recordCommit(res.Commit, res.Tree, res, key); err != nil {
		t.Fatalf("recordCommit: %v", err)
	}
	pass, fail, err := s2.read(key)
	if err != nil || pass == nil || fail != nil || pass.CheckID != "fast-sample" {
		t.Fatalf("read from sibling worktree = (%+v, %+v, %v), want pass fast-sample", pass, fail, err)
	}
	entries, err := os.ReadDir(s1.keyDir())
	if err != nil {
		t.Fatalf("ReadDir(keyDir): %v", err)
	}
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), ".result-") || strings.HasPrefix(ent.Name(), ".tmp-") {
			t.Fatalf("leftover temp file in keyDir: %s", ent.Name())
		}
	}
}

func TestRunTreeCheckUsesTier1EphemeralDirAndSpillsToTier2(t *testing.T) {
	repo := t.TempDir()
	_, head := initTestRepo(t, repo)

	checksDir := filepath.Join(repo, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(checksDir, "one.json"),
		[]byte(`{"id":"one","label":"Fast tree check","scope":"tree","tier":"fast","budget_ms":1000,"command":["true"]}`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	captureChecksDir := func(t *testing.T) string {
		t.Helper()
		var gotChecks string
		code := runTreeCheck(
			[]string{"--only", "one", "--base", head, "--head", head, "--runner", "stub"},
			func(_ string, args []string) (int, string, string, error) {
				for i := 0; i+1 < len(args); i++ {
					if args[i] == "--checks" {
						gotChecks = args[i+1]
					}
				}
				payload, _ := json.Marshal(map[string]any{
					"payload": map[string]any{
						"checks": []map[string]any{
							{"check_id": "one", "result": "pass"},
						},
					},
				})
				return 0, string(payload) + "\n", "", nil
			},
		)
		if code != 0 {
			t.Fatalf("runTreeCheck exited %d, want 0", code)
		}
		return gotChecks
	}

	tier1 := t.TempDir()
	tier2 := t.TempDir()
	durable := t.TempDir()

	t.Run("uses Tier-1 TILLR_EPHEMERAL_DIR when headroom is sufficient", func(t *testing.T) {
		t.Setenv("TILLR_EPHEMERAL_DIR", tier1)
		t.Setenv("TILLR_SCRATCH_DIR", tier2)
		t.Setenv("YOLO_DURABLE_DIR", durable)
		t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "1")
		t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "0")

		got := captureChecksDir(t)
		if !strings.HasPrefix(got, tier1+string(filepath.Separator)) {
			t.Fatalf("fast-tree checks dir = %q, want under TILLR_EPHEMERAL_DIR %q", got, tier1)
		}
	})

	t.Run("spills to Tier-2 TILLR_SCRATCH_DIR when Tier-1 headroom is tight", func(t *testing.T) {
		t.Setenv("TILLR_EPHEMERAL_DIR", tier1)
		t.Setenv("TILLR_SCRATCH_DIR", tier2)
		t.Setenv("YOLO_DURABLE_DIR", durable)
		t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "1152921504606846976") // 1 EiB
		t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "0")

		got := captureChecksDir(t)
		if !strings.HasPrefix(got, tier2+string(filepath.Separator)) {
			t.Fatalf("fast-tree checks dir = %q, want spilled under TILLR_SCRATCH_DIR %q", got, tier2)
		}
	})

	t.Run("spills to YOLO_DURABLE_DIR fallback when Tier-1 headroom is tight and TILLR_SCRATCH_DIR is unset", func(t *testing.T) {
		t.Setenv("TILLR_EPHEMERAL_DIR", tier1)
		t.Setenv("TILLR_SCRATCH_DIR", "")
		t.Setenv("YOLO_DURABLE_DIR", durable)
		t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "0")
		t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "101")

		got := captureChecksDir(t)
		if !strings.HasPrefix(got, durable+string(filepath.Separator)) {
			t.Fatalf("fast-tree checks dir = %q, want spilled under YOLO_DURABLE_DIR %q", got, durable)
		}
	})
}

func TestStorageSettingsScratchDirDrivesSpilloverAndRunTmp(t *testing.T) {
	repo := t.TempDir()
	_, head := initTestRepo(t, repo)
	configured := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte("[storage]\nscratch_dir = \""+configured+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	checksDir := filepath.Join(repo, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(checksDir, "one.json"),
		[]byte(`{"id":"one","label":"Fast tree check","scope":"tree","tier":"fast","budget_ms":1000,"command":["true"]}`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)

	t.Setenv("TILLR_EPHEMERAL_DIR", t.TempDir())
	t.Setenv("TILLR_SCRATCH_DIR", "")
	t.Setenv("TILLR_RUN_TMPDIR", "")
	t.Setenv("YOLO_DURABLE_DIR", "")
	t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "1152921504606846976") // 1 EiB forces spill
	t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "0")

	var gotChecks string
	code := runTreeCheck(
		[]string{"--only", "one", "--base", head, "--head", head, "--runner", "stub"},
		func(_ string, args []string) (int, string, string, error) {
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "--checks" {
					gotChecks = args[i+1]
				}
			}
			payload, _ := json.Marshal(map[string]any{
				"payload": map[string]any{"checks": []map[string]any{{"check_id": "one", "result": "pass"}}},
			})
			return 0, string(payload) + "\n", "", nil
		},
	)
	if code != 0 {
		t.Fatalf("runTreeCheck exited %d, want 0", code)
	}
	if !strings.HasPrefix(gotChecks, configured+string(filepath.Separator)) {
		t.Fatalf("fast-tree checks dir = %q, want spilled under [storage] scratch_dir %q", gotChecks, configured)
	}

	// Run-tmp parent: with no env scratch, [storage] scratch_dir beats the fallback dir.
	fallback := t.TempDir()
	if got := resolveRunGoTmpParent(fallback); got != configured {
		t.Fatalf("resolveRunGoTmpParent = %q, want [storage] scratch_dir %q", got, configured)
	}
}
