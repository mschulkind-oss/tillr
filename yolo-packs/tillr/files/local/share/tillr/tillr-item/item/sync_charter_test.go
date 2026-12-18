package item_test

import (
	"context"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func initCharterGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := osexec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Test User")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "init")
	return dir
}

func commitCharterFile(t *testing.T, dir, content string) {
	t.Helper()
	p := filepath.Join(dir, item.CharterRelPath)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", item.CharterRelPath},
		{"commit", "-m", "update charter"},
	} {
		cmd := osexec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func TestSyncCharterFromTrunkRef(t *testing.T) {
	ctx := context.Background()
	dir := initCharterGitRepo(t)
	dbPath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	runSync := func() item.SyncReport {
		t.Helper()
		var report item.SyncReport
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var syncErr error
			report, syncErr = item.Sync(ctx, tx.Reader(), tx, item.SyncInput{Root: dir, At: now})
			return syncErr
		}); err != nil {
			t.Fatalf("Sync: %v", err)
		}
		return report
	}

	// 1. Absent charter.json: store stays on the embedded git-lean default.
	rep := runSync()
	if len(rep.Findings) != 0 {
		t.Fatalf("expected no findings when charter absent, got %+v", rep.Findings)
	}
	rec, err := definition.ForStore(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Default {
		t.Fatalf("expected default definition when charter absent, got %+v", rec)
	}

	// 2. Uncommitted charter.json in worktree must be ignored (D-RL1).
	charterPath := filepath.Join(dir, item.CharterRelPath)
	if err := os.MkdirAll(filepath.Dir(charterPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(charterPath, []byte(`{"invalid": true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	rep = runSync()
	if len(rep.Findings) != 0 {
		t.Fatalf("uncommitted charter.json should be ignored, got %+v", rep.Findings)
	}

	// 3. Committed valid charter.json on refs/heads/main syncs into store.
	validCharter := `{
	  "definition": "repo-landing",
	  "version": 1,
	  "states": ["not-started", "blocked", "in-queue", "landed", "resolved-elsewhere", "closed"],
	  "ready": "in-queue",
	  "blocked": "blocked",
	  "closed": "closed",
	  "finished": ["landed", "resolved-elsewhere", "closed"],
	  "transitions": [
	    {"from": "not-started", "to": "in-queue"},
	    {"from": "in-queue", "to": "landed"},
	    {"from": "in-queue", "to": "resolved-elsewhere"},
	    {"from": "in-queue", "to": "closed"}
	  ],
	  "default_kind": "build",
	  "kinds": {
	    "build": {},
	    "idea": {
	      "default_seat": "design",
	      "express": true,
	      "allows_resolved_elsewhere": true
	    },
	    "design": {
	      "default_seat": "design",
	      "default_workflow": "scouted-design@v1"
	    }
	  },
	  "completes": "landing",
	  "retention": "keep"
	}`
	commitCharterFile(t, dir, validCharter)
	rep = runSync()
	if len(rep.Findings) != 0 {
		t.Fatalf("expected no findings for valid charter, got %+v", rep.Findings)
	}
	rec, err = definition.ForStore(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Default || rec.Parsed.Name != "repo-landing" || len(rec.Parsed.Kinds) != 3 {
		t.Fatalf("expected synced charter, got %+v", rec)
	}

	// Create an idea item and verify it gets kind="idea".
	intakeDir := filepath.Join(t.TempDir(), "intake")
	words := []byte("Build a thing\n")
	hash, err := item.IdeaHash(words)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Idea(ctx, tx, words, hash, intakeDir, settings.Intake{
			Dir:   "docs/ideas",
			Paths: []string{"docs/"},
		}, item.Destination{To: "first"}, now, "owner", "cli")
		return err
	}); err != nil {
		t.Fatalf("Idea: %v", err)
	}
	var ideaKind string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT kind FROM items LIMIT 1`).Scan(&ideaKind)
	}); err != nil {
		t.Fatal(err)
	}
	if ideaKind != "idea" {
		t.Fatalf("idea item kind = %q, want %q", ideaKind, "idea")
	}

	// 4. Malformed charter.json on trunk refuses to overwrite, emits charter-sync-failed, records meta error.
	prevSHA := rec.SHA256
	commitCharterFile(t, dir, `{"definition": "repo-landing", "version": 1, "unknown_key": true}`)
	rep = runSync()
	if len(rep.Findings) != 1 || rep.Findings[0].Rule != item.RuleCharterSyncFailed {
		t.Fatalf("expected charter-sync-failed finding, got %+v", rep.Findings)
	}
	recAfterInvalid, err := definition.ForStore(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if recAfterInvalid.SHA256 != prevSHA {
		t.Fatalf("store definition was overwritten on invalid charter")
	}
	var syncErr string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT value FROM meta WHERE key = ?`, item.CharterSyncErrorMetaKey).Scan(&syncErr)
	}); err != nil || syncErr == "" {
		t.Fatalf("expected charter.sync.error in meta, got %q (err=%v)", syncErr, err)
	}

	// 5. Removing an occupied kind ("idea") fails with OccupiedStatesError -> charter-sync-failed.
	withoutIdea := strings.Replace(validCharter, `"idea": {
	      "default_seat": "design",
	      "express": true,
	      "allows_resolved_elsewhere": true
	    },`, ``, 1)
	commitCharterFile(t, dir, withoutIdea)
	rep = runSync()
	if len(rep.Findings) != 1 || rep.Findings[0].Rule != item.RuleCharterSyncFailed {
		t.Fatalf("expected charter-sync-failed on occupied kind removal, got %+v", rep.Findings)
	}
	recAfterOccupied, err := definition.ForStore(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if recAfterOccupied.SHA256 != prevSHA {
		t.Fatalf("store definition was overwritten on occupied kind removal")
	}

	// 6. Repairing charter.json clears charter.sync.error and syncs cleanly.
	repairedCharter := strings.Replace(validCharter, `"express": true`, `"express": false`, 1)
	commitCharterFile(t, dir, repairedCharter)
	rep = runSync()
	if len(rep.Findings) != 0 {
		t.Fatalf("expected no findings after repair, got %+v", rep.Findings)
	}
	var errCount int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM meta WHERE key = ?`, item.CharterSyncErrorMetaKey).Scan(&errCount)
	}); err != nil || errCount != 0 {
		t.Fatalf("expected charter.sync.error cleared, count=%d err=%v", errCount, err)
	}
	recRepaired, err := definition.ForStore(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if recRepaired.SHA256 == prevSHA {
		t.Fatalf("expected repaired charter SHA to update")
	}
	_ = record.ExitOK
}
