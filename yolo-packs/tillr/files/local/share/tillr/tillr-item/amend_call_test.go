package main_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func amendCallRun(t *testing.T, args ...string) (int, string) {
	t.Helper()
	out, err := exec.Command(bin, append([]string{"amend-call"}, args...)...).CombinedOutput()
	if e, ok := err.(*exec.ExitError); ok {
		return e.ExitCode(), string(out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, string(out)
}

// The operator's face records a call with caller "operator", refuses an unknown flaw and an
// item that is not a filed request, and joins a second call onto the pending one.
func TestAmendCallFaceRecordsAnOperatorCall(t *testing.T) {
	path, s := placeFixture(t, "a")
	root := scratch(t, "amend-call-root")
	const words = "Mark this slice built, for every gate run.\n"
	if code, out := requestRun(t, words, "--store", path, "--root", root, "--title", "Amend", "--workflow", "single-worker@v1", "--now", "2026-11-18T22:15:00-05:00"); code != 0 {
		t.Fatalf("%d: %s", code, out)
	}
	var id string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id FROM request_words`).Scan(&id)
	}); err != nil {
		t.Fatal(err)
	}
	code, out := amendCallRun(t, id, "--store", path, "--flaw", "F1", "--evidence", "the slice table is the design seat's", "--now", "2026-11-29T10:00:00Z")
	if code != 0 || !strings.Contains(out, `"caller":"operator"`) || !strings.Contains(out, `"status":"pending"`) || !strings.Contains(out, `"flaws":["F1"]`) {
		t.Fatalf("%d: %s", code, out)
	}
	code, out = amendCallRun(t, id, "--store", path, "--flaw", "F4", "--evidence", "no cases named", "--now", "2026-11-29T10:01:00Z")
	if code != 0 || !strings.Contains(out, `"flaws":["F1","F4"]`) || !strings.Contains(out, `"coalesced":true`) {
		t.Fatalf("coalesce %d: %s", code, out)
	}
	if code, out = amendCallRun(t, id, "--store", path, "--flaw", "F9", "--evidence", "x"); code == 0 || !strings.Contains(out, "flaw-unknown") {
		t.Fatalf("unknown flaw %d: %s", code, out)
	}
	if code, out = amendCallRun(t, "0", "--store", path, "--flaw", "F1", "--evidence", "x"); code == 0 || !strings.Contains(out, "not-a-request") {
		t.Fatalf("document item %d: %s", code, out)
	}
	if code, out = amendCallRun(t, "--store", path, "--flaw", "F1", "--evidence", "x"); code != 2 {
		t.Fatalf("no id: %d %s", code, out)
	}
}
