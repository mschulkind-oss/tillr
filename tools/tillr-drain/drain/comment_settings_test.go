package drain_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// Accepted [comments] settings must let the loop start and drain without making
// any runtime HTTP requests to Vantage.
func TestLoopCommentsServerConnection(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/review") {
			calls.Add(1)
		}
		fmt.Fprint(w, `{"comments":[]}`)
	}))
	defer server.Close()
	f := newLoopFixture(t, stub(t, "adapter", "exit 0"))
	writeFile(t, filepath.Join(f.root, ".tillr.toml"), fmt.Sprintf("[comments]\nvantage_url = %q\nrepo = 'fixture'\npaths = ['docs/design/']\n", server.URL))
	st, err := store.Open(context.Background(), f.store, true)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	policy := filepath.Join(scratch(t, "reply-policy"), "policy.json")
	raw, err := json.Marshal(f.policy)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, policy, string(raw))
	db, err := sql.Open("sqlite", f.store)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS comment_deliveries(run_id TEXT PRIMARY KEY,item_id TEXT NOT NULL,document TEXT NOT NULL,blob_id TEXT NOT NULL,body TEXT NOT NULL,written INTEGER NOT NULL DEFAULT 0);
 INSERT INTO comment_deliveries(run_id,item_id,document,blob_id,body,written) VALUES('reply-run','item-comments-example-1','docs/design/example.md','blob','{"id":"question","round":0,"summary":"answer"}',1);`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	code, out := invoke(t, "loop", "--root", f.root, "--store", f.store, "--policy", policy, "--lane-root", f.laneRoot, "--item-bin", sibling(t, "item"), "--gate", "/bin/true", "--land", "/bin/true", "--verdict", "/bin/true", "--rolling=", "--exit-when-drained")
	if code != 0 {
		t.Fatalf("loop exited %d: %s", code, out)
	}
	if calls.Load() != 0 {
		t.Fatalf("loop made %d HTTP requests to Vantage, want 0 (exit %d): %s", calls.Load(), code, out)
	}
}
