package main_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func faceRun(t *testing.T, stdin string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(itemBin(t), args...)
	cmd.Stdin = bytes.NewReader([]byte(stdin))
	out, err := cmd.CombinedOutput()
	if e, ok := err.(*exec.ExitError); ok {
		return e.ExitCode(), string(out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, string(out)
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
