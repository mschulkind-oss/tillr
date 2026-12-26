package main_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// editFixture files two open requests through the CLI and returns their ids.
func editFixture(t *testing.T) (path string, s *store.Store, root string, ids [2]string) {
	t.Helper()
	path, s = placeFixture(t, "edit")
	root = scratch(t, "edit-root")
	raw, err := os.ReadFile(filepath.Join("..", "..", "config", "tillr", "workflows", "planned-build@v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "config/tillr/workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config/tillr/workflows/planned-build@v1.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	for i, w := range []string{"First original wording.\n", "Second original wording.\n"} {
		code, out := requestRun(t, w, "--store", path, "--root", root, "--title", "Request "+string(rune('A'+i)), "--ordinary", "--now", "2026-12-05T10:00:00Z")
		if code != 0 {
			t.Fatalf("file %d: %d %s", i, code, out)
		}
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			return r.QueryRow(`SELECT item_id FROM items WHERE title=?`, "Request "+string(rune('A'+i))).Scan(&ids[i])
		}); err != nil {
			t.Fatal(err)
		}
	}
	return
}

// A repeated --item edits every named open item in one transaction. Both items take the
// same wording without a words_hash collision, keep their ids, and each gets an audit row
// carrying --by, --why, and the before and after values.
func TestEditCLIBatchSharedWordingKeepsIDsAndAuditsEach(t *testing.T) {
	path, s, root, ids := editFixture(t)
	const shared = "Shared corrected wording."
	code, out := run(t, "edit", "--store", path, "--root", root, "--item", ids[0], "--item", ids[1],
		"--words", shared, "--by", "planner", "--why", "align both requests", "--now", "2026-12-05T11:00:00Z")
	if code != 0 {
		t.Fatalf("edit: %d %s", code, out)
	}
	for _, id := range ids {
		var words, by, why, before, after string
		var n int
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			if err := r.QueryRow(`SELECT words FROM request_words WHERE item_id=?`, id).Scan(&words); err != nil {
				return err
			}
			if err := r.QueryRow(`SELECT COUNT(*) FROM item_edit_history WHERE item_id=?`, id).Scan(&n); err != nil {
				return err
			}
			return r.QueryRow(`SELECT edited_by, reason, before_json, after_json FROM item_edit_history WHERE item_id=?`, id).Scan(&by, &why, &before, &after)
		}); err != nil {
			t.Fatal(err)
		}
		if words != shared || n != 1 || by != "planner" || why != "align both requests" {
			t.Errorf("%s: words=%q rows=%d by=%q why=%q", id, words, n, by, why)
		}
		if !strings.Contains(before, "original wording") || !strings.Contains(after, shared) {
			t.Errorf("%s: before=%s after=%s", id, before, after)
		}
		code, shown := run(t, "show", "--store", path, "--item", id)
		if code != 0 || !strings.Contains(string(shown), "edit_history") {
			t.Errorf("show %s: %d %s", id, code, shown)
		}
	}
}

// A single edit by an actor the roles refuse leaves the store unchanged, and the batch is
// atomic: one refused item rolls back the whole edit.
func TestEditCLIRefusalsAreAtomic(t *testing.T) {
	path, s, root, ids := editFixture(t)
	if code, out := run(t, "edit", "--store", path, "--root", root, "--item", ids[0], "--title", "x", "--by", "worker", "--why", "no"); code == 0 {
		t.Fatalf("worker edit accepted: %s", out)
	}
	if code, out := run(t, "edit", "--store", path, "--root", root, "--item", ids[0], "--item", "item-missing", "--title", "T", "--by", "whale", "--why", "batch"); code == 0 {
		t.Fatalf("batch with a missing item accepted: %s", out)
	}
	var n int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM item_edit_history`).Scan(&n)
	}); err != nil || n != 0 {
		t.Fatalf("edit rows = %d err=%v, want 0", n, err)
	}
}

func TestEditAndRequestMilestoneCLI(t *testing.T) {
	path, s, root, ids := editFixture(t)
	const milestone = "Milestone 2: Active consumers"
	code, out := requestRun(t, "Milestoned request body.\n", "--store", path, "--root", root, "--title", "Milestoned request", "--milestone", milestone, "--ordinary", "--now", "2026-12-05T12:00:00Z")
	if code != 0 {
		t.Fatalf("request --milestone: %d %s", code, out)
	}
	var requested string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT roadmap_milestone FROM items WHERE title=?`, "Milestoned request").Scan(&requested)
	}); err != nil {
		t.Fatal(err)
	}
	if requested != milestone {
		t.Fatalf("request roadmap_milestone=%q, want %q", requested, milestone)
	}
	code, edited := run(t, "edit", "--store", path, "--root", root, "--item", ids[0], "--milestone", milestone, "--by", "planner", "--why", "assign roadmap membership", "--now", "2026-12-05T13:00:00Z")
	if code != 0 {
		t.Fatalf("edit --milestone: %d %s", code, edited)
	}
	var gotMilestone, gotTitle string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT roadmap_milestone, title FROM items WHERE item_id=?`, ids[0]).Scan(&gotMilestone, &gotTitle)
	}); err != nil {
		t.Fatal(err)
	}
	if gotMilestone != milestone || gotTitle != "Request A" {
		t.Fatalf("edited item milestone/title=%q/%q; want %q/Request A", gotMilestone, gotTitle, milestone)
	}
}
