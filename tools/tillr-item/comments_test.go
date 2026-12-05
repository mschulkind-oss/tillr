package main_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestCommentsTakeZeroOneFive(t *testing.T) {
	for _, n := range []int{0, 1, 5} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			root := scratch(t, "comments")
			doc := "docs/design/example.md"
			if err := os.MkdirAll(filepath.Join(root, "docs/design"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, doc), []byte("# Example design\n\n## Shape\n\nA passage.\n"), 0644); err != nil {
				t.Fatal(err)
			}
			comments := []map[string]any{}
			for i := 0; i < n; i++ {
				comments = append(comments, map[string]any{"id": fmt.Sprintf("comment-%d", i), "comment": "Why this shape?", "created_at": 1700000000, "captured_block": "A passage.", "anchor": map[string]any{"source_line": 5}, "reactions": []any{}})
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/r/fixture/review" || r.URL.Query().Get("path") != doc {
					t.Errorf("request %s", r.URL)
				}
				if n == 0 {
					fmt.Fprint(w, "null")
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"file_path": doc, "comments": comments})
			}))
			defer server.Close()
			path := filepath.Join(root, "state.db")
			code, out := run(t, "comments", "take", "--store", path, "--root", root, "--repo", "fixture", "--doc", doc, "--vantage", server.URL)
			if code != 0 {
				t.Fatalf("comments take exited %d: %s", code, out)
			}
			if n == 0 {
				if len(out) != 0 {
					t.Fatalf("empty intake printed %s", out)
				}
				return
			}
			id := strings.TrimSpace(string(out))
			if id != "item-comments-example-1" {
				t.Fatalf("id %q", id)
			}
			s, err := store.OpenRead(context.Background(), path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			err = s.ReadTx(context.Background(), func(r *store.Reader) error {
				var seat, title, fence, rank string
				if err := r.QueryRow("SELECT seat,title,allowed_paths,rank FROM items WHERE item_id=?", id).Scan(&seat, &title, &fence, &rank); err != nil {
					return err
				}
				if seat != "design" || title != fmt.Sprintf("Answer %d review comments on Example design", n) || !strings.Contains(fence, doc) || rank != "" {
					t.Fatalf("item %s %s %s %s", seat, title, fence, rank)
				}
				var count int
				if err := r.QueryRow("SELECT count(*) FROM item_criteria WHERE item_id=?", id).Scan(&count); err != nil {
					return err
				}
				if count != 3 {
					t.Fatalf("criteria %d", count)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCommentCLISingleAndShow(t *testing.T) {
	root := scratch(t, "comment-cli")
	doc := "docs/design/example.md"
	if err := os.MkdirAll(filepath.Join(root, "docs/design"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, doc), []byte("# Example design\n\n## Shape\n\nA passage.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(root, "state.db")
	code, out := run(t, "comment", "--store", storePath, "--root", root, "--doc", doc, "--question", "OQ-1", "--body", "Use option A.")
	if code != 0 {
		t.Fatalf("comment exited %d: %s", code, out)
	}
	id := strings.TrimSpace(string(out))
	if id != "item-comments-example-1" {
		t.Fatalf("id = %q, want item-comments-example-1", id)
	}

	s, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		batch, err := item.ReadCommentBatch(r, id)
		if err != nil {
			return err
		}
		if batch == nil || batch.Source != "cli" || len(batch.Comments) != 1 {
			t.Fatalf("unexpected batch: %+v", batch)
		}
		if batch.Comments[0].QuestionID != "OQ-1" || batch.Comments[0].Comment != "Use option A." {
			t.Fatalf("unexpected comment: %+v", batch.Comments[0])
		}
		rows, err := r.Query("SELECT criterion_id, text FROM item_criteria WHERE item_id=? ORDER BY criterion_id", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		criteria := map[string]string{}
		for rows.Next() {
			var cid, text string
			if err := rows.Scan(&cid, &text); err != nil {
				return err
			}
			criteria[cid] = text
		}
		if len(criteria) != 3 {
			t.Fatalf("criteria count = %d, want 3", len(criteria))
		}
		if !strings.Contains(criteria["c1"], "replies.jsonl") ||
			!strings.Contains(criteria["c2"], "configured document gate checks") ||
			strings.Contains(criteria["c2"], "uvx") ||
			!strings.Contains(criteria["c3"], "replies.jsonl") {
			t.Fatalf("unexpected neutral criteria: %+v", criteria)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}

	// `comment show <id>` returns the batch and item state.
	code, showOut := run(t, "comment", "show", "--store", storePath, "--root", root, id)
	if code != 0 {
		t.Fatalf("comment show exited %d: %s", code, showOut)
	}
	var shown struct {
		ItemID   string               `json:"item_id"`
		Document string               `json:"document"`
		Source   string               `json:"source"`
		State    string               `json:"state"`
		Comments []item.ReviewComment `json:"comments"`
	}
	if err := json.Unmarshal(showOut, &shown); err != nil {
		t.Fatalf("unmarshal show output: %v (%s)", err, showOut)
	}
	if shown.ItemID != id || shown.Document != doc || shown.Source != "cli" || shown.State != "in-queue" || len(shown.Comments) != 1 {
		t.Fatalf("unexpected show output: %+v", shown)
	}
}

func TestCommentCLIBatchFileAndStdin(t *testing.T) {
	root := scratch(t, "comment-batch")
	if err := os.MkdirAll(filepath.Join(root, "docs/design"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/design/one.md"), []byte("# One\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/design/two.md"), []byte("# Two\n"), 0644); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(root, "state.db")

	ndjson := "{\"doc\":\"docs/design/one.md\",\"question\":\"OQ-1\",\"body\":\"First\"}\n" +
		"{\"doc\":\"docs/design/two.md\",\"anchor\":\"## Scope\",\"body\":\"Second\"}\n" +
		"{\"doc\":\"docs/design/one.md\",\"anchor\":\"A line\",\"body\":\"Third\"}\n"

	cmd := exec.Command(itemBin(t), "comment", "--store", storePath, "--root", root, "--batch", "-")
	cmd.Stdin = strings.NewReader(ndjson)
	cmd.Env = append(os.Environ(), "BOARD_DB=", "XDG_STATE_HOME="+scratch(t, "state-batch"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("comment --batch - failed: %v\n%s", err, out)
	}
	lines := strings.Fields(string(out))
	if len(lines) != 2 || lines[0] != "item-comments-one-1" || lines[1] != "item-comments-two-1" {
		t.Fatalf("unexpected batch ids: %v", lines)
	}

	s, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		b1, err := item.ReadCommentBatch(r, "item-comments-one-1")
		if err != nil {
			return err
		}
		if b1 == nil || b1.Source != "cli" || len(b1.Comments) != 2 {
			t.Fatalf("batch one = %+v", b1)
		}
		b2, err := item.ReadCommentBatch(r, "item-comments-two-1")
		if err != nil {
			return err
		}
		if b2 == nil || b2.Source != "cli" || len(b2.Comments) != 1 || b2.Comments[0].SelectedText != "## Scope" {
			t.Fatalf("batch two = %+v", b2)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCommentCLIWait(t *testing.T) {
	root := scratch(t, "comment-wait")
	doc := "docs/design/example.md"
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[comments]\nvantage_url = 'http://localhost:8001'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "docs/design"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, doc), []byte("# Example\n"), 0644); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(root, "state.db")
	// Pre-create store so the background updater can open it.
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	go func() {
		st, err := store.Open(context.Background(), storePath, true)
		if err != nil {
			return
		}
		defer st.Close()
		for {
			var found bool
			_ = st.ReadTx(context.Background(), func(r *store.Reader) error {
				return r.QueryRow("SELECT EXISTS(SELECT 1 FROM items WHERE item_id='item-comments-example-1')").Scan(&found)
			})
			if found {
				_ = st.WriteTx(context.Background(), func(tx *store.Tx) error {
					if _, err := tx.Exec("UPDATE items SET state='landed' WHERE item_id='item-comments-example-1'"); err != nil {
						return err
					}
					// The item is landed and the canonical receipt row is written in one step;
					// TestCommentWaitKeepsWaitingOnPendingReceipt holds the pending case.
					if _, err := tx.Exec(receiptDDL); err != nil {
						return err
					}
					if _, err := tx.Exec("INSERT INTO comment_deliveries(run_id,item_id,document,blob_id,body,written,source,landed_commit,delivered_at,touched,summaries) VALUES('run-1','item-comments-example-1','docs/design/example.md','blob','',0,'cli','abc123','','[\"docs/design/example.md\"]','[{\"id\":\"cli-1\",\"round\":0,\"summary\":\"Saved section Shape; code is not built yet.\"}]')"); err != nil {
						return err
					}
					_, err := tx.Exec("UPDATE comment_deliveries SET written=1, delivered_at='2026-12-03T10:00:00Z'")
					return err
				})
				return
			}
		}
	}()

	code, out := run(t, "comment", "--store", storePath, "--root", root, "--doc", doc, "--anchor", "# Example", "--body", "Clarify.", "--wait", "--timeout", "5s")
	if code != 0 {
		t.Fatalf("comment --wait exited %d: %s", code, out)
	}
	var waited struct {
		ItemID       string   `json:"item_id"`
		State        string   `json:"state"`
		Delivered    bool     `json:"delivered"`
		LandedCommit string   `json:"landed_commit"`
		DeliveredAt  string   `json:"delivered_at"`
		TouchedPaths []string `json:"touched_paths"`
		Summaries    []struct {
			ID      string `json:"id"`
			Summary string `json:"summary"`
		} `json:"summaries"`
		Link string `json:"link"`
	}
	if err := json.Unmarshal(out, &waited); err != nil {
		t.Fatalf("unmarshal wait output: %v (%s)", err, out)
	}
	if waited.ItemID != "item-comments-example-1" || !waited.Delivered || waited.LandedCommit != "abc123" || waited.DeliveredAt == "" ||
		len(waited.TouchedPaths) != 1 || waited.TouchedPaths[0] != doc || len(waited.Summaries) != 1 || !strings.Contains(waited.Summaries[0].Summary, "not built yet") ||
		waited.Link != "http://localhost:8001/#/"+doc {
		t.Fatalf("unexpected wait output: %+v", waited)
	}
	// `show` renders the same receipt later.
	code, showOut := run(t, "comment", "show", "--store", storePath, "--root", root, waited.ItemID)
	if code != 0 {
		t.Fatalf("show exited %d: %s", code, showOut)
	}
	var shown map[string]json.RawMessage
	if err := json.Unmarshal(showOut, &shown); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"landed_commit", "touched_paths", "summaries", "delivered_at", "link"} {
		if _, ok := shown[key]; !ok {
			t.Errorf("show lacks %q: %s", key, showOut)
		}
	}
}

const receiptDDL = `CREATE TABLE IF NOT EXISTS comment_deliveries (
 run_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, document TEXT NOT NULL,
 blob_id TEXT NOT NULL, body TEXT NOT NULL, written INTEGER NOT NULL DEFAULT 0,
 source TEXT NOT NULL DEFAULT '', landed_commit TEXT NOT NULL DEFAULT '', delivered_at TEXT NOT NULL DEFAULT '',
 touched TEXT NOT NULL DEFAULT '', summaries TEXT NOT NULL DEFAULT '')`

// A landed item whose receipt is still pending on the checkout does not unblock --wait.
func TestCommentWaitKeepsWaitingOnPendingReceipt(t *testing.T) {
	root := scratch(t, "comment-wait-pending")
	doc := "docs/design/example.md"
	if err := os.MkdirAll(filepath.Join(root, "docs/design"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, doc), []byte("# Example\n"), 0644); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(root, "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	go func() {
		st, err := store.Open(context.Background(), storePath, true)
		if err != nil {
			return
		}
		defer st.Close()
		for {
			var found bool
			_ = st.ReadTx(context.Background(), func(r *store.Reader) error {
				return r.QueryRow("SELECT EXISTS(SELECT 1 FROM items WHERE item_id='item-comments-example-1')").Scan(&found)
			})
			if found {
				_ = st.WriteTx(context.Background(), func(tx *store.Tx) error {
					if _, err := tx.Exec("UPDATE items SET state='landed' WHERE item_id='item-comments-example-1'"); err != nil {
						return err
					}
					if _, err := tx.Exec(receiptDDL); err != nil {
						return err
					}
					_, err := tx.Exec("INSERT INTO comment_deliveries(run_id,item_id,document,blob_id,body,written,source,landed_commit) VALUES('run-1','item-comments-example-1','docs/design/example.md','blob','',0,'cli','abc123')")
					return err
				})
				return
			}
		}
	}()
	code, out := run(t, "comment", "--store", storePath, "--root", root, "--doc", doc, "--anchor", "# Example", "--body", "Clarify.", "--wait", "--timeout", "1s")
	if code == 0 || len(out) != 0 {
		t.Fatalf("--wait unblocked before the receipt was written: exit %d %s", code, out)
	}
}

func TestRequestRefusesQuestionFlag(t *testing.T) {
	root := scratch(t, "req-question")
	storePath := filepath.Join(root, "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	cmd := exec.Command(itemBin(t), "request", "--store", storePath, "--root", root, "--title", "Answer OQ-1", "--question", "OQ-1")
	cmd.Stdin = strings.NewReader("Please answer OQ-1.")
	cmd.Env = append(os.Environ(), "BOARD_DB=", "XDG_STATE_HOME="+scratch(t, "state-req"))
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() == 0 {
		t.Fatalf("expected non-zero exit for request --question, got err=%v out=%s", err, out)
	}
	if !strings.Contains(string(out), "tillr item comment") {
		t.Fatalf("expected refusal pointing to tillr item comment, got: %s", out)
	}
}
