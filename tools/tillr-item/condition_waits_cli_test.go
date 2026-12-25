package main_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func faceRun(t *testing.T, stdin string, args ...string) (int, string) {
	t.Helper()
	code, out := runWithIO(t, stdin, nil, true, args...)
	return code, string(out)
}

func conditionWaitCount(t *testing.T, s *store.Store, where string) int {
	t.Helper()
	var n int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM item_condition_waits WHERE ` + where).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// The three condition faces end to end: file with --wait-condition, hold two more items by
// hand in one call, drop one, and release every waiter with one answer.
func TestConditionFacesHoldDropAndAnswer(t *testing.T) {
	path, s := placeFixture(t, "a", "b")
	root := scratch(t, "condition-root")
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
	code, out := requestRun(t, "needs weights\n", "--store", path, "--root", root, "--title", "Needs weights", "--wait-condition", "Models  Present", "--condition-why", "weights missing")
	if code != 0 {
		t.Fatalf("request --wait-condition: %d %s", code, out)
	}
	if n := conditionWaitCount(t, s, `source='request' AND condition_key='models present'`); n != 1 {
		t.Fatalf("request waits = %d", n)
	}
	if code, out := faceRun(t, "", "wait-condition", "--store", path, "--id", "0", "--id", "1", "--condition", "models present", "--why", "needs weights", "--by", "owner"); code != 0 {
		t.Fatalf("wait-condition: %d %s", code, out)
	}
	if n := conditionWaitCount(t, s, `source='hand'`); n != 2 {
		t.Fatalf("hand waits = %d", n)
	}
	if code, _ := faceRun(t, "", "wait-condition", "--store", path, "--id", "0", "--condition", "models present", "--drop"); code != 2 {
		t.Fatalf("drop without --why exit = %d, want 2", code)
	}
	if code, out := faceRun(t, "", "wait-condition", "--store", path, "--id", "0", "--condition", "models present", "--drop", "--why", "scope changed"); code != 0 {
		t.Fatalf("drop: %d %s", code, out)
	}
	if code, out := faceRun(t, "", "answer-condition", "--store", path, "--condition", "model present", "--by", "owner", "--why", "typo"); code != 2 || !strings.Contains(out, "models present") {
		t.Fatalf("typo answer: %d %s", code, out)
	}
	if code, out := faceRun(t, "", "answer-condition", "--store", path, "--condition", "Models Present", "--by", "owner", "--why", "weights present"); code != 0 {
		t.Fatalf("answer: %d %s", code, out)
	}
	if n := conditionWaitCount(t, s, `1=1`); n != 0 {
		t.Fatalf("waits left after the answer = %d", n)
	}
}

// triageConditionCLI settles a pending key through the face: both or neither of --confirm
// and --rename-to exit 2, a confirm and a rename each succeed, and the moved wait keeps its
// item.
func TestTriageConditionCLI(t *testing.T) {
	path, s := placeFixture(t, "a", "b")
	execSQL := func(query string, args ...any) {
		t.Helper()
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(query, args...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	execSQL(`INSERT INTO outside_conditions(condition_key, label, triage_status, created_at) VALUES('gpu weights','gpu weights','pending','2026-12-24T00:00:00Z')`)
	execSQL(`INSERT INTO item_condition_waits(item_id, condition_key, reason, source, held_run_id, created_at) VALUES('0','gpu weights','needs it','worker-obstacle','run-0','2026-12-24T00:00:00Z')`)
	execSQL(`INSERT INTO outside_conditions(condition_key, label, triage_status, created_at) VALUES('odd','odd','pending','2026-12-24T00:00:00Z')`)
	execSQL(`INSERT INTO item_condition_waits(item_id, condition_key, reason, source, held_run_id, created_at) VALUES('1','odd','needs it','worker-obstacle','run-1','2026-12-24T00:00:00Z')`)

	base := []string{"triage-condition", "--store", path, "--by", "tillr-triage", "--why", "reason"}
	withArgs := func(extra ...string) []string { return append(append([]string{}, base...), extra...) }
	if code, out := faceRun(t, "", withArgs("--condition", "gpu weights")...); code != 2 {
		t.Fatalf("neither flag exit = %d (%s)", code, out)
	}
	if code, out := faceRun(t, "", withArgs("--condition", "gpu weights", "--confirm", "--rename-to", "models present")...); code != 2 {
		t.Fatalf("both flags exit = %d (%s)", code, out)
	}
	if code, out := faceRun(t, "", "triage-condition", "--store", path, "--condition", "gpu weights", "--confirm", "--why", "reason"); code != 2 {
		t.Fatalf("missing --by exit = %d (%s)", code, out)
	}
	if code, out := faceRun(t, "", withArgs("--condition", "gpu weights", "--confirm")...); code != 0 {
		t.Fatalf("confirm: %d %s", code, out)
	}
	if n := conditionWaitCount(t, s, `item_id='0' AND condition_key='gpu weights' AND held_run_id='run-0'`); n != 1 {
		t.Fatalf("confirm lost the held wait")
	}
	if code, out := faceRun(t, "", withArgs("--condition", "odd", "--rename-to", "gpu weights")...); code != 0 {
		t.Fatalf("rename: %d %s", code, out)
	}
	if n := conditionWaitCount(t, s, `item_id='1' AND condition_key='gpu weights' AND held_run_id='run-1'`); n != 1 {
		t.Fatalf("rename did not move item 1 with its held run")
	}
}
