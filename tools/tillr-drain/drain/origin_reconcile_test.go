package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/originreconcile"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/store"
)

// originFixture is a pass fixture whose origin cursor is already at the trunk tip.
func originFixture(t *testing.T, ids ...string) (refusalLoopFixture, *Loop) {
	t.Helper()
	f, l := passFixture(t, ids...)
	refreshOrigin(t, l)
	return f, l
}

func refreshOrigin(t *testing.T, l *Loop) {
	t.Helper()
	if _, err := l.refreshDocuments(context.Background(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
}

// commitExternally puts one commit on the trunk the way a pull does: with no landing row.
func commitExternally(t *testing.T, f refusalLoopFixture, path, message string) string {
	t.Helper()
	full := filepath.Join(f.root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, full, message+"\n")
	runGit(t, f.root, "add", "--", path)
	runGit(t, f.root, "commit", "-m", message)
	return runGit(t, f.root, "rev-parse", TrunkRef)
}

func originCursor(t *testing.T, f refusalLoopFixture) string {
	t.Helper()
	var sha string
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		sha, _, err = readOriginCursor(r)
		return err
	})
	return sha
}

func originEvents(t *testing.T, f refusalLoopFixture, kind string) []map[string]any {
	t.Helper()
	var out []map[string]any
	fixtureRead(t, f, func(r *store.Reader) error {
		raws, err := originColumn(r, "events", `SELECT payload FROM events WHERE kind = ? ORDER BY seq`, kind)
		for _, raw := range raws {
			var payload map[string]any
			if err := json.Unmarshal([]byte(raw), &payload); err != nil {
				return err
			}
			out = append(out, payload)
		}
		return err
	})
	return out
}

// storeState is what a repeated pass must leave alone.
func storeState(t *testing.T, f refusalLoopFixture) string {
	t.Helper()
	var out string
	fixtureRead(t, f, func(r *store.Reader) error {
		var seq, outbox int
		var items, cursor string
		if err := r.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM events`).Scan(&seq); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM external_ticket_outbox`).Scan(&outbox); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT group_concat(item_id||state||updated_at||COALESCE(resolves_via,'')) FROM items`).Scan(&items); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT cursor_sha||updated_at FROM origin_reconcile_cursor`).Scan(&cursor); err != nil {
			return err
		}
		out = fmt.Sprint(seq, outbox, items, cursor)
		return nil
	})
	return out
}

func TestOriginReconcileSettlesTheItemACommitNames(t *testing.T) {
	for _, tc := range []struct{ name, message, kind string }{
		{"item id", "feat: finish item-a by hand", "explicit-id"},
		{"external ticket", "fix: the reported fault (FB-42)", "external-ticket"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := originFixture(t, "item-a", "item-b")
			seedTicketLinkForDrainTest(t, f, "item-a", "fb", "FB-42")
			var req string
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			for _, p := range mustPlan(t, l) {
				if p.decision.ItemID != "item-a" {
					continue
				}
				if ok, _, err := l.applyPlan(context.Background(), p, base, l.cfg.Now()); err != nil || !ok {
					t.Fatalf("claim: %v %v", ok, err)
				}
				req = p.decision.RunRequest.RunID
			}
			worker := exec.Command("sleep", "60")
			worker.Env = append(os.Environ(), "TILLR_RUN_ID="+req, "TILLR_LOOP_STORE="+f.storePath)
			if err := worker.Start(); err != nil {
				t.Fatal(err)
			}
			stopped := make(chan error, 1)
			go func() { stopped <- worker.Wait() }()
			t.Cleanup(func() { _ = worker.Process.Kill() })
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES(?,'item-a','lane-1','fixture','running',1,0,0)`, req); err != nil {
					return err
				}
				_, err := item.SetState(context.Background(), tx, "item-b", "blocked", l.cfg.Now(), item.WaitingOn{Waiter: "item:item-a", Reason: "needs item-a"})
				return err
			})

			sha := commitExternally(t, f, "outside.txt", tc.message)
			refreshOrigin(t, l)

			var state, by, via, dependent string
			fixtureRead(t, f, func(r *store.Reader) error {
				if err := r.QueryRow(`SELECT state, lifecycle_by, resolves_via FROM items WHERE item_id='item-a'`).Scan(&state, &by, &via); err != nil {
					return err
				}
				return r.QueryRow(`SELECT state FROM items WHERE item_id='item-b'`).Scan(&dependent)
			})
			if state != StateResolvedElsewhere || by != "tillr-drain/origin-reconcile" || via != "commit:"+sha {
				t.Errorf("item-a is %s by %s via %s", state, by, via)
			}
			if dependent != "in-queue" {
				t.Errorf("the waiting dependent is %s, want in-queue", dependent)
			}
			if n := storeCount(t, f, `SELECT COUNT(*) FROM runs WHERE item_id='item-a' AND state='running'`); n != 0 {
				t.Errorf("%d runs of the settled item still run", n)
			}
			if n := storeCount(t, f, `SELECT COUNT(*) FROM lanes WHERE state='leased'`); n != 0 {
				t.Errorf("%d lanes still leased", n)
			}
			select {
			case <-stopped:
			case <-time.After(hangGuard):
				t.Error("the item's live worker was not stopped")
			}
			if statuses, _ := readOutboxStatusesAndPayloads(t, f, "item-a"); len(statuses) == 0 || statuses[len(statuses)-1] != "resolved" {
				t.Errorf("outbox statuses = %v, want the last to be resolved", statuses)
			}
			got, _ := json.Marshal(originEvents(t, f, originreconcile.ObservedKind))
			want := fmt.Sprintf(`[{"changed_paths":["outside.txt"],"commit_sha":%q,"external_tickets":["FB-42"],"item_id":"item-a","match_kind":%q,"subject":%q}]`, sha, tc.kind, tc.message)
			if string(got) != want {
				t.Errorf("observed events = %s\nwant %s", got, want)
			}
			if cursor := originCursor(t, f); cursor != sha {
				t.Errorf("cursor = %s, want %s", cursor, sha)
			}
			for _, p := range mustPlan(t, l) {
				if p.decision.ItemID == "item-a" && p.decision.Action == ActionDispatch {
					t.Errorf("the settled item was dispatched again: %+v", p.decision)
				}
			}

			before := storeState(t, f)
			_, restarted := passFixtureForExisting(t, f)
			restarted.cfg.Now = func() time.Time { return l.cfg.Now().Add(time.Hour) }
			restarted.reconcileOrigin(context.Background(), sha)
			// A crash between settling and moving the cursor repeats the whole range.
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE origin_reconcile_cursor SET cursor_sha=?`, base)
				return err
			})
			restarted.cfg.Now = l.cfg.Now
			restarted.reconcileOrigin(context.Background(), sha)
			if after := storeState(t, f); after != before {
				t.Errorf("a second run changed the store:\n%s\n%s", before, after)
			}
		})
	}
}

func TestOriginReconcileRecordsAPathOverlapOnly(t *testing.T) {
	f, l := originFixture(t, "item-a")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths='["pkg/"]' WHERE item_id='item-a'`)
		return err
	})
	sha := commitExternally(t, f, "pkg/file.go", "refactor: tidy")
	refreshOrigin(t, l)
	refreshOrigin(t, l)
	if state := itemStateOf(t, f.storePath, "item-a"); state != "in-queue" {
		t.Errorf("item-a is %s, want in-queue", state)
	}
	got, _ := json.Marshal(originEvents(t, f, originreconcile.CandidateKind))
	want := fmt.Sprintf(`[{"commit_sha":%q,"item_id":"item-a","overlapping_paths":["pkg/file.go"],"subject":"refactor: tidy"}]`, sha)
	if string(got) != want {
		t.Errorf("candidate events = %s, want %s", got, want)
	}
	if !isIdleTelemetryEvent(originreconcile.CandidateKind, "item") {
		t.Error("a candidate event wakes an idle loop")
	}
}

func TestOriginReconcileIgnoresALocalLanding(t *testing.T) {
	f, l := originFixture(t, "item-a")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	sha := commitExternally(t, f, "outside.txt", "feat: finish item-a")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return land.SeedLandings(tx, land.SeedLanding{LandingID: "landing-x", ItemID: "item-x", RunID: "run-x", TrunkBefore: base, TrunkAfter: sha})
	})
	l.reconcileOrigin(context.Background(), sha)
	if state := itemStateOf(t, f.storePath, "item-a"); state != "in-queue" {
		t.Errorf("a local landing moved item-a to %s", state)
	}
	if n := len(originEvents(t, f, originreconcile.ObservedKind)); n != 0 || originCursor(t, f) != sha {
		t.Errorf("%d observations, cursor %s; want none and %s", n, originCursor(t, f), sha)
	}
}

func TestOriginReconcileSkipsAClaimedItem(t *testing.T) {
	f, l := originFixture(t, "item-a")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return land.SeedLandingClaims(tx, land.SeedLandingClaim{RunID: "run-a", ItemID: "item-a", TrunkBefore: base, ClaimedAt: 1})
	})
	sha := commitExternally(t, f, "outside.txt", "feat: finish item-a")
	l.reconcileOrigin(context.Background(), sha)
	if state := itemStateOf(t, f.storePath, "item-a"); state != "in-queue" || originCursor(t, f) != base {
		t.Fatalf("a claimed item is %s and the cursor is at %s", state, originCursor(t, f))
	}
	// The store itself refuses when the claim is taken after the pass read its snapshot.
	settled, err := originEffects{l}.Settle(context.Background(), "item-a", []originreconcile.Observed{{CommitSHA: sha, ItemID: "item-a"}})
	if settled || err != nil {
		t.Fatalf("settling a claimed item = %v, %v; want it skipped", settled, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return land.ClearLandingClaims(tx, "run-a") })
	l.reconcileOrigin(context.Background(), sha)
	if state := itemStateOf(t, f.storePath, "item-a"); state != StateResolvedElsewhere {
		t.Errorf("after the claim ended item-a is %s", state)
	}
}

func TestOriginReconcileAttributesDocumentSync(t *testing.T) {
	f, l := originFixture(t, "item-a")
	sha := commitExternally(t, f, "docs/design/a.md", "docs: mark the design built")
	commitExternally(t, f, "outside.txt", "chore: unrelated")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET design_doc='docs/design/a.md' WHERE item_id='item-a'`); err != nil {
			return err
		}
		_, err := item.SetStateWithReceipt(context.Background(), tx, "item-a", StateResolvedElsewhere, l.cfg.Now().Add(time.Second),
			item.MoveReceipt{By: "tillr-item/sync", ResolvesVia: "doc:docs/design/a.md", Reason: "built"})
		return err
	})
	refreshOrigin(t, l)
	refreshOrigin(t, l)
	got := originEvents(t, f, originreconcile.ObservedKind)
	if len(got) != 1 || got[0]["commit_sha"] != sha || got[0]["match_kind"] != "doc-sync" {
		t.Errorf("observed events = %v, want one doc-sync at %s", got, sha)
	}
}

func TestOriginReconcileCursorCases(t *testing.T) {
	f, l := passFixture(t, "item-a")
	first := commitExternally(t, f, "outside.txt", "feat: finish item-a")
	refreshOrigin(t, l)
	if state := itemStateOf(t, f.storePath, "item-a"); state != "in-queue" {
		t.Errorf("bootstrap settled from history: item-a is %s", state)
	}
	if got := originEvents(t, f, originreconcile.CursorInitializedKind); len(got) != 1 || got[0]["cursor_sha"] != first || originCursor(t, f) != first {
		t.Errorf("bootstrap events = %v, cursor %s", got, originCursor(t, f))
	}

	before := storeState(t, f)
	refreshOrigin(t, l)
	if after := storeState(t, f); after != before {
		t.Errorf("an equal tip changed the store:\n%s\n%s", before, after)
	}

	runGit(t, f.root, "commit", "--amend", "-m", "feat: finish item-a again")
	second := runGit(t, f.root, "rev-parse", TrunkRef)
	l.reconcileOrigin(context.Background(), second)
	got := originEvents(t, f, originreconcile.CursorRewrittenKind)
	if len(got) != 1 || got[0]["old_cursor"] != first || got[0]["new_head"] != second || originCursor(t, f) != second {
		t.Errorf("rewrite events = %v, cursor %s", got, originCursor(t, f))
	}
	if state := itemStateOf(t, f.storePath, "item-a"); state != "in-queue" {
		t.Errorf("a rewritten history settled item-a to %s", state)
	}

	// A cursor commit that no longer exists is a rewrite; an unreadable tip is an error.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE origin_reconcile_cursor SET cursor_sha=?`, strings.Repeat("1", 40))
		return err
	})
	l.reconcileOrigin(context.Background(), second)
	if n := len(originEvents(t, f, originreconcile.CursorRewrittenKind)); n != 2 || originCursor(t, f) != second {
		t.Errorf("%d rewrite events and cursor %s after the cursor commit was pruned", n, originCursor(t, f))
	}
	var report strings.Builder
	l.cfg.Report = &report
	l.reconcileOrigin(context.Background(), strings.Repeat("2", 40))
	if originCursor(t, f) != second || len(originEvents(t, f, originreconcile.CursorRewrittenKind)) != 2 || !strings.Contains(report.String(), "the next pass tries again") {
		t.Errorf("a git error moved the cursor to %s or was not reported: %q", originCursor(t, f), report.String())
	}
}

func TestOriginReconcileOverTheLimit(t *testing.T) {
	f, l := originFixture(t, "item-a", "item-b")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths='["**"]' WHERE item_id='item-b'`)
		return err
	})
	commitExternally(t, f, "outside.txt", "feat: finish item-a")
	for range originreconcile.MaxExternalCommitsPerPass {
		runGit(t, f.root, "commit", "--allow-empty", "-m", "chore: more")
	}
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	l.reconcileOrigin(context.Background(), tip)
	if state := itemStateOf(t, f.storePath, "item-a"); state != StateResolvedElsewhere {
		t.Errorf("item-a is %s", state)
	}
	if n := len(originEvents(t, f, originreconcile.CandidateKind)); n != 0 {
		t.Errorf("%d candidates from a batch over the limit", n)
	}
	got, _ := json.Marshal(originEvents(t, f, originreconcile.TruncatedKind))
	if want := fmt.Sprintf(`[{"cursor_sha":%q,"external_count":51,"limit":50,"tip":%q}]`, base, tip); string(got) != want {
		t.Errorf("truncated events = %s, want %s", got, want)
	}
}

// A merge changes what it brought in against its first parent, and a commit with no parent
// changes everything it holds.
func TestOriginReconcileChangedPaths(t *testing.T) {
	f, l := passFixture(t, "item-a")
	branch := runGit(t, f.root, "rev-parse", "--abbrev-ref", "HEAD")
	runGit(t, f.root, "checkout", "-q", "-b", "side")
	commitExternally(t, f, "side é.txt", "feat: side")
	runGit(t, f.root, "checkout", "-q", branch)
	commitExternally(t, f, "main.txt", "feat: main")
	runGit(t, f.root, "merge", "-q", "--no-ff", "-m", "merge side", "side")
	merge := runGit(t, f.root, "rev-parse", "HEAD")
	paths, err := originEffects{l}.ChangedPaths(context.Background(), merge)
	if err != nil || len(paths) != 1 || paths[0] != "side é.txt" {
		t.Errorf("merge paths = %q, %v", paths, err)
	}
	tree := runGit(t, f.root, "rev-parse", "HEAD^{tree}")
	root := runGit(t, f.root, "commit-tree", tree, "-m", "root")
	want := strings.Count(runGit(t, f.root, "ls-tree", "-r", "--name-only", root), "\n") + 1
	if paths, err = (originEffects{l}).ChangedPaths(context.Background(), root); err != nil || len(paths) != want {
		t.Errorf("root commit paths = %q, %v; want all %d", paths, err, want)
	}
}
