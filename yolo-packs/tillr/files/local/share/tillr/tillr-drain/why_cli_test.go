package main_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
)

func TestWhyEmptyStoreAndMissingStore(t *testing.T) {
	t.Parallel()
	path := fixture(t)
	code, out := invoke(t, "why", "--store", path)
	if code != 0 || strings.TrimSpace(string(out)) != "definition: "+definition.GitLandingName+"\nlanes (store): none\nworktrees: 0 active (0 in use, 0 idle; no count limit, disk check only), 0 B worktrees + 0 B scratch / 0 B budget, 0 B run logs\nsummary: lanes 0/0 busy; reserved 0; workers 0; examining 0; running 0; could run now 0; owner-waiting 0; next [drain=0, design seat=0]; held []; operator hand actions today [none]\nno ordered work remains: queue is idle\nmedian cost, last 20 landed build items: unknown" {
		t.Fatalf("empty: %d %s", code, out)
	}
	path = filepath.Join(scratch(t, "absent-why"), "absent.db")
	code, _ = invoke(t, "why", "--store", path)
	if code == 0 {
		t.Fatal("missing store succeeded")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("missing store was created: %v", err)
	}
}
