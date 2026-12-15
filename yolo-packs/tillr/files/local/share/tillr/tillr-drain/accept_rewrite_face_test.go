package main

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// runAcceptRewriteFace calls the face in-process and returns its exit code with
// everything it printed to stdout and stderr.
func runAcceptRewriteFace(t *testing.T, args ...string) (int, string) {
	t.Helper()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	code := acceptRewriteFace(args)
	os.Stdout, os.Stderr = oldOut, oldErr
	outW.Close()
	errW.Close()
	stdout, _ := io.ReadAll(outR)
	stderr, _ := io.ReadAll(errR)
	return code, string(stdout) + string(stderr)
}

// The accept-rewrite help names the rewrite-history scenario and carries a concrete command.
func TestAcceptRewriteHelpNamesRewriteHistoryScenario(t *testing.T) {
	code, out := runAcceptRewriteFace(t, "--help")
	if code != 0 {
		t.Fatalf("accept-rewrite --help exit = %d, want 0: %s", code, out)
	}
	for _, want := range []string{
		"trunk-rewritten: <lost> -> <current>",
		"`tillr-drain rewrite-history --root DIR --commit-map PATH`",
		"Example",
		"tillr-drain accept-rewrite --root ~/src/tillr --lost 4b1c9d2 --current 8e07a53 --by owner",
		"--now 2026-11-20T01:36:20Z",
	} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("accept-rewrite --help lacks %q:\n%s", want, out)
		}
	}
}

// A missing-flag refusal is a usage error: it names the flags and does not print the help.
func TestAcceptRewriteMissingFlagsRefusesWithoutHelp(t *testing.T) {
	code, out := runAcceptRewriteFace(t, "--root", t.TempDir(), "--lost", "4b1c9d2")
	if code == 0 || !strings.Contains(string(out), "accept-rewrite needs --root <repository>") {
		t.Fatalf("missing flags: exit %d, out %s", code, out)
	}
	if strings.Contains(string(out), "Example") {
		t.Fatalf("a usage refusal printed the help:\n%s", out)
	}
}

// When the lost tip differs from the recorded one, the refusal names the accept-rewrite
// command with --lost set to the recorded tip.
func TestAcceptRewriteRefusalHintNamesNextCommand(t *testing.T) {
	root, storePath, oldTip, newTip, _ := setupFaceRepoAndStore(t)
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE trunk_history SET lost_tip = ? WHERE id = 1`, oldTip)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	code, out := runAcceptRewriteFace(t, "--root", root, "--store", storePath, "--lost", newTip, "--current", newTip, "--by", "owner", "--why", "wrong lost tip", "--now", "2026-11-20T01:36:20Z")
	if code == 0 {
		t.Fatalf("accept with a different lost tip succeeded: %s", out)
	}
	want := "tillr-drain accept-rewrite --root <repository> --lost " + oldTip
	if !strings.Contains(string(out), want) {
		t.Fatalf("refusal lacks next step %q:\n%s", want, out)
	}
}

// Without a recorded rewrite there is nothing to accept, so the refusal gives no
// accept-rewrite next step. The observed tip is the current trunk tip, so no rewrite
// is recorded.
func TestAcceptRewriteRefusalWithoutRecordedRewriteGivesNoHint(t *testing.T) {
	root, storePath, _, newTip, _ := setupFaceRepoAndStore(t)
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE trunk_history SET observed_tip = ?, lost_tip = '' WHERE id = 1`, newTip)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	code, out := runAcceptRewriteFace(t, "--root", root, "--store", storePath, "--lost", newTip, "--current", newTip, "--by", "owner", "--why", "nothing recorded", "--now", "2026-11-20T01:36:20Z")
	if code == 0 {
		t.Fatalf("accept with no recorded rewrite succeeded: %s", out)
	}
	if strings.Contains(out, "next step") {
		t.Fatalf("refusal with no recorded rewrite names a next step:\n%s", out)
	}
}
