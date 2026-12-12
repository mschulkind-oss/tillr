package drain

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr/store"
)

func openTestStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func TestStoreAndGitReadErrorsD37(t *testing.T) {
	rule := holdrules.For(ReasonStoreReadFailed)
	if rule.Class != "waits on work" || !strings.Contains(rule.Mover, "drain") {
		t.Fatalf("holdrules.For(%q) = %+v, want waits on work / drain mover", ReasonStoreReadFailed, rule)
	}

	ctx := context.Background()

	t.Run("itemGuidanceBrief malformed JSON", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			seed func(t *testing.T, tx *store.Tx)
		}{
			{
				name: "item.conflict",
				seed: func(t *testing.T, tx *store.Tx) {
					// idx_events_payload_run_id evaluates json_extract(payload, '$.run_id') on insert;
					// drop it here to simulate a pre-index corrupted row and exercise Go-side decoding.
					if _, err := tx.Exec(`DROP INDEX IF EXISTS idx_events_payload_run_id`); err != nil {
						t.Fatal(err)
					}
					if _, err := tx.Exec(
						`INSERT INTO events (kind, ts, actor, object_type, object_id, payload) VALUES ('item.conflict', 1000, 'test', 'item', 'item-a', ?)`,
						`{bad json`,
					); err != nil {
						t.Fatal(err)
					}
				},
			},
			{
				name: "drain.held",
				seed: func(t *testing.T, tx *store.Tx) {
					if _, err := tx.Exec(`DROP INDEX IF EXISTS idx_events_payload_run_id`); err != nil {
						t.Fatal(err)
					}
					if _, err := tx.Exec(
						`INSERT INTO events (kind, ts, actor, object_type, object_id, payload) VALUES (?, 1000, 'test', 'item', 'item-a', ?)`,
						obstacles.HeldKind, `{bad json`,
					); err != nil {
						t.Fatal(err)
					}
				},
			},
			{
				name: "runs.artifact_refs",
				seed: func(t *testing.T, tx *store.Tx) {
					if _, err := tx.Exec(
						`INSERT INTO retries (retry_id, item_id, supersedes_run_id, requested_by, reason, requested_at) VALUES ('ret-1', 'item-a', 'run-1', 'operator', 'why', 1000)`,
					); err != nil {
						t.Fatal(err)
					}
					if _, err := tx.Exec(
						`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, artifact_refs, event_seq) VALUES ('run-1', 'item-a', 'lane-1', 'codex', 'exited', 1000, 2000, ?, 1)`,
						`{bad json`,
					); err != nil {
						t.Fatal(err)
					}
				},
			},
			{
				name: "drain.design-retry",
				seed: func(t *testing.T, tx *store.Tx) {
					if _, err := tx.Exec(
						`INSERT INTO events (kind, ts, actor, object_type, object_id, payload) VALUES (?, 1000, 'test', 'item', 'item-a', ?)`,
						DesignRetryKind, `{"item_id":"item-a","requested_at":"not-a-time"}`,
					); err != nil {
						t.Fatal(err)
					}
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, storePath := openTestStore(t)
				if err := s.WriteTx(ctx, func(tx *store.Tx) error {
					tc.seed(t, tx)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				s.Close()

				_, err := itemGuidanceBrief(ctx, storePath, "item-a", t.TempDir())
				if err == nil || !isStoreReadFailure(err) {
					t.Fatalf("itemGuidanceBrief(%s) err = %v, want storeReadError", tc.name, err)
				}
			})
		}
	})

	t.Run("acceptedBuildRetryCommand malformed artifact_refs", func(t *testing.T) {
		s, _ := openTestStore(t)
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, artifact_refs, event_seq)
				 VALUES ('run-bad-refs', 'item-a', 'lane-1', 'codex', 'exited', 1000, 2000, ?, 1)`,
				`{bad json`,
			)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			_, err := acceptedBuildRetryCommand(r, "item-a", "run-bad-refs")
			if err == nil {
				t.Fatal("acceptedBuildRetryCommand succeeded on malformed artifact_refs, want error")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("holdLocal and heldFor propagate store errors", func(t *testing.T) {
		missingStore := filepath.Join(t.TempDir(), "missing.sqlite3")
		l := &Loop{
			cfg:  LoopConfig{Store: missingStore, Now: time.Now},
			held: map[string]heldItem{},
		}
		if err := l.holdLocal(ctx, "item-a", ReasonItemUnstagleable); err == nil {
			t.Fatal("holdLocal on missing store succeeded, want error")
		}

		s, _ := openTestStore(t)
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`DROP TABLE items`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		l.held["item-a"] = heldItem{reason: ReasonItemUnstagleable, at: time.Now()}
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			_, _, err := l.heldFor(r, "item-a")
			if err == nil {
				t.Fatal("heldFor with dropped items table succeeded, want error")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("rollingUnknownStreak propagates store error", func(t *testing.T) {
		s, storePath := openTestStore(t)
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`DROP TABLE rolling_runs`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		s.Close()
		l := &Loop{cfg: LoopConfig{Store: storePath, Now: time.Now}}
		if _, err := l.rollingUnknownStreak(ctx); err == nil {
			t.Fatal("rollingUnknownStreak with dropped rolling_runs succeeded, want error")
		}
	})

	t.Run("LaneStager.Stage holds store-read-failed on itemGuidanceBrief or trunk-red notice error", func(t *testing.T) {
		s, storePath := openTestStore(t)
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, seat) VALUES('item-a', 'Title', 'in-queue', 1000, '')`); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES('item-a', 'c1', 'criterion 1', 'not-done')`); err != nil {
				return err
			}
			if _, err := tx.Exec(`DROP INDEX IF EXISTS idx_events_payload_run_id`); err != nil {
				return err
			}
			_, err := tx.Exec(
				`INSERT INTO events (kind, ts, actor, object_type, object_id, payload) VALUES ('item.conflict', 1000, 'test', 'item', 'item-a', ?)`,
				`{bad json`,
			)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		s.Close()
		root := t.TempDir()
		runGit := func(dir string, args ...string) string {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
			return strings.TrimSpace(string(out))
		}
		runGit(root, "init")
		runGit(root, "config", "user.name", "Test")
		runGit(root, "config", "user.email", "test@example.com")
		runGit(root, "commit", "--allow-empty", "-m", "init")
		baseSHA := runGit(root, "rev-parse", "HEAD")
		laneDir := filepath.Join(root, ".tillr", "lanes", "lane-1")
		if err := os.MkdirAll(laneDir, 0755); err != nil {
			t.Fatal(err)
		}
		wt := filepath.Join(laneDir, "worktree")
		runGit(root, "worktree", "add", "--detach", wt, baseSHA)
		tmpl := filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")
		l := &Loop{cfg: LoopConfig{Store: storePath, Now: time.Now, Report: io.Discard}}
		stager := &LaneStager{Root: root, Store: storePath, LaneRoot: filepath.Join(root, ".tillr", "lanes"), Template: tmpl}
		err := stager.Stage(ctx, StageSpec{
			ItemID:     "item-a",
			RunID:      "run-1",
			LaneID:     "lane-1",
			WorkingDir: "worktree",
			BaseSHA:    baseSHA,
		})
		if err == nil || !isStoreReadFailure(err) {
			t.Fatalf("Stage err = %v, want storeReadError", err)
		}
		if _, noticeErr := openTrunkRedNotice(ctx, filepath.Join(t.TempDir(), "missing.sqlite3")); noticeErr == nil {
			t.Fatal("openTrunkRedNotice on missing store succeeded, want error")
		}

		// Verify holdStageFailed records ReasonStoreReadFailed when store is writable.
		ws, writeStorePath := openTestStore(t)
		if err := ws.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(
				`INSERT INTO items(item_id, title, state, updated_at, seat) VALUES('item-a', 'Title', 'in-queue', 1000, '')`,
			)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		ws.Close()
		l.cfg.Store = writeStorePath
		if holdErr := l.holdStageFailed(ctx, Decision{ItemID: "item-a", LaneID: "lane-1"}, "stage", err); holdErr != nil {
			t.Fatalf("holdStageFailed: %v", holdErr)
		}
		rs, err := store.OpenRead(ctx, writeStorePath)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		if err := rs.ReadTx(ctx, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			f, ok := faults["item-a"]
			if !ok || f.Reason != ReasonStoreReadFailed {
				t.Fatalf("fault = (%v, %+v), want ReasonStoreReadFailed", ok, f)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("isObstacleCallRun propagates query error", func(t *testing.T) {
		s, _ := openTestStore(t)
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`DROP TABLE events`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			if _, err := isObstacleCallRun(r, "run-1"); err == nil {
				t.Fatal("isObstacleCallRun with dropped events table succeeded, want error")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRewriteTranslateAndPathErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("rewriteTranslate returns store error (S28) while keeping alias lookup (X11)", func(t *testing.T) {
		s, storePath := openTestStore(t)
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO trunk_rewrites(old_sha, new_sha, recorded_at) VALUES('old-sha-1', 'new-sha-1', '2026-12-01T00:00:00Z')`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		s.Close()

		root := t.TempDir()
		registerRewriteStore(root, storePath)
		a, tip, err := rewriteTranslate(ctx, root, "old-sha-1", "tip-sha")
		if err != nil || a != "new-sha-1" || tip != "tip-sha" {
			t.Fatalf("rewriteTranslate(valid) = (%q, %q, %v), want (new-sha-1, tip-sha, nil)", a, tip, err)
		}

		// Corrupt/remove the registered store: rewriteTranslate must return an error.
		if err := os.Remove(storePath); err != nil {
			t.Fatal(err)
		}
		if _, _, err := rewriteTranslate(ctx, root, "old-sha-1", "tip-sha"); err == nil {
			t.Fatal("rewriteTranslate on missing store succeeded, want error")
		}
	})

	t.Run("rangePaths returns git error (D16)", func(t *testing.T) {
		l := &Loop{cfg: LoopConfig{Root: t.TempDir()}}
		if _, err := l.rangePaths(ctx, "deadbeef", "cafebabe"); err == nil {
			t.Fatal("rangePaths in non-git dir succeeded, want error")
		}
		if _, err := l.rangePaths(ctx, "", "cafebabe"); err == nil {
			t.Fatal("rangePaths ls-tree in non-git dir succeeded, want error")
		}
	})

	t.Run("ProcessSteps.changedPaths returns git diff error (D16)", func(t *testing.T) {
		ps := &ProcessSteps{}
		_, err := ps.changedPaths(Candidate{
			BaseSHA:  "deadbeef",
			HeadSHA:  "cafebabe",
			Worktree: t.TempDir(),
		})
		if err == nil {
			t.Fatal("changedPaths in non-git worktree succeeded, want error")
		}
	})
}

func TestWhyLookupErrorsAndUnknownPresence(t *testing.T) {
	ctx := context.Background()

	t.Run("Why prints lookup error beside affected run-link-missing row", func(t *testing.T) {
		s, _ := openTestStore(t)
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(
				`INSERT INTO items(item_id, title, state, updated_at, seat) VALUES('item-a', 'Title', 'in-queue', 1000, '')`,
			); err != nil {
				return err
			}
			// Insert a run with malformed artifact_refs so acceptedBuildRetryCommand fails inside runLinkMissingHold.
			_, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, artifact_refs, event_seq)
				 VALUES ('run-1', 'item-a', 'lane-1', 'codex', 'exited', 1000, 2000, '{bad json', 1)`,
			)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			_, _, _, err := runLinkMissingHold(r, "item-a", "run-1")
			if err == nil {
				t.Fatal("runLinkMissingHold succeeded on malformed artifact_refs, want error")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("LiveLoopLanes returns ErrLoopPresenceUnknown when presence cannot be checked", func(t *testing.T) {
		s, storePath := openTestStore(t)
		lanesJSON, _ := json.Marshal([]string{"lane-1"})
		here, err := currentLoopOwner()
		if err != nil {
			t.Fatal(err)
		}
		// Different UID on the same domain/boot so LiveLoopLanes checks presence via openForWriting(loopPresencePath(...)).
		owner := LoopOwner{
			Domain: here.Domain,
			PID:    999999,
			UID:    here.UID + 1,
		}
		ownerJSON, _ := json.Marshal(owner)
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(
				`INSERT INTO drain_sessions (session_id, started_at, refreshed_at, next_pass_at, loop_owner, lanes) VALUES ('sess-1', 1000, 1000, 2000, ?, ?)`,
				string(ownerJSON), string(lanesJSON),
			)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		identity, err := processStoreIdentity(storePath)
		if err != nil {
			t.Fatal(err)
		}
		// Make the presence file path a directory so openForWriting fails and presence cannot be checked.
		if err := os.MkdirAll(loopPresencePath(identity, owner), 0755); err != nil {
			t.Fatal(err)
		}

		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			_, ok, err := LiveLoopLanes(r, storePath, time.Now().UTC())
			if ok || !errors.Is(err, ErrLoopPresenceUnknown) {
				t.Fatalf("LiveLoopLanes = (ok=%v, err=%v), want (false, ErrLoopPresenceUnknown)", ok, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
