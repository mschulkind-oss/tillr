package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSplitFaceFilesDesignStatementFromStdin(t *testing.T) {
	root := scratch(t, "split")
	workflow := filepath.Join(root, "config/tillr/workflows/planned-build@v1.json")
	if err := os.MkdirAll(filepath.Dir(workflow), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(workflow, []byte(`{}`), 0644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	path := filepath.Join(root, "board.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var parent string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{Words: []byte("Build and test it"), Title: "Parent", Express: true, Destination: item.Destination{To: "last"}, At: time.Now().UTC()})
		parent = env.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if code, out := invoke(t, "split", "--help"); code != 0 || !strings.Contains(string(out), "JSON statement from stdin") {
		t.Fatalf("help exited %d: %s", code, out)
	}
	cmd := exec.Command(drainBin(t), "split", "--root", root, "--store", path, "--item", parent)
	cmd.Stdin = strings.NewReader(`{"parts":[{"label":"build","title":"Build","share":"Build it","required":true},{"label":"test","title":"Test","share":"Test it","follows":["build"],"required":true}],"coverage":{}}`)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("split: %v: %s", err, &stderr)
	}
	var ids map[string]string
	if err := json.Unmarshal(out, &ids); err != nil || len(ids) != 2 || ids["build"] == "" || ids["test"] == "" {
		t.Fatalf("part IDs: %s (%v)", out, err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		for _, id := range ids {
			var express bool
			if err := r.QueryRow(`SELECT express FROM items WHERE item_id=?`, id).Scan(&express); err != nil {
				return err
			}
			if !express {
				t.Errorf("part %s lost express standing", id)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSplitFacesByMechanic(t *testing.T) {
	root := scratch(t, "split-mech")
	path := filepath.Join(root, "board.db")
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	run := func(stdin string, args ...string) (int, string) {
		cmd := exec.Command(drainBin(t), args...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(out)
		}
		return 0, string(out)
	}
	// A worded user item is never split directly by the mechanic (P3).
	if code, out := run(`{"parts":[]}`, "split", "--root", root, "--store", path, "--item", "item-owner", "--by", "mechanic", "--mechanic-run-id", "run-m"); code == 0 || !strings.Contains(out, "split-call --by mechanic") {
		t.Fatalf("direct split of a user item: exit %d: %s", code, out)
	}
	// split-call needs --by mechanic.
	if code, _ := run(`{}`, "split-call", "--root", root, "--store", path, "--item", "item-owner"); code == 0 {
		t.Fatal("split-call without --by mechanic succeeded")
	}
	if code, out := run(`{"causes":{"a":"x"}}`, "split-call", "--root", root, "--store", path, "--item", "item-owner", "--by", "mechanic", "--mechanic-run-id", "run-m"); code == 0 || !strings.Contains(out, "at least two parts") {
		t.Fatalf("one-part proposal: exit %d: %s", code, out)
	}
}

// A real trunk-fixer-shaped item (rank 000, express, a fence, one trunk-green criterion and no
// request words) is split by `split --by mechanic` into two parts, and the ok
// drain.mechanic-action links them.
func TestSplitByMechanicFilesRealFixerIntoParts(t *testing.T) {
	root := scratch(t, "split-fixer")
	ctx := context.Background()
	path := filepath.Join(root, "board.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const fixer = "fixer-main-abcdef123456"
	body, err := json.Marshal(map[string]any{
		"item_id": fixer, "title": "fix the broken trunk at abcdef123456", "state": "in-queue",
		"blocked_by": []string{}, "rank": "000", "express": true,
		"allowed_paths": []string{"tools/a/", "tools/b/"}, "seat": "build",
		"criteria": []map[string]string{{"criterion_id": "trunk-green", "text": "the full gate is green at abcdef123456 (red: go-test-a, go-test-b), and the next proof passes", "state": "not-done"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	env := record.Envelope{RecordVersion: record.SupportedVersion, Kind: item.RecordKind, ID: "item-" + fixer,
		Producer: record.Producer{System: record.System, Utility: item.Utility, Version: item.Version}, CreatedAt: time.Now().UTC(), Payload: body}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error { _, err := item.Apply(ctx, tx, env); return err }); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(drainBin(t), "split", "--root", root, "--store", path, "--item", fixer, "--by", "mechanic", "--mechanic-run-id", "run-m1")
	cmd.Stdin = strings.NewReader(`{"parts":[` +
		`{"label":"a","title":"fix a","share":"the a cause","required":true,"failing":["go-test-a"],"leaves":{"b":"go-test-b"}},` +
		`{"label":"b","title":"fix b","share":"the b cause","required":true,"failing":["go-test-b"],"leaves":{"a":"go-test-a"}}],` +
		`"coverage":{"trunk-green":[{"closing_check":true}]}}`)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("split --by mechanic: %v: %s", err, &stderr)
	}
	var ids map[string]string
	if err := json.Unmarshal(out, &ids); err != nil || len(ids) != 2 {
		t.Fatalf("part IDs: %s (%v)", out, err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		for _, id := range ids {
			var express bool
			if err := r.QueryRow(`SELECT express FROM items WHERE item_id=?`, id).Scan(&express); err != nil {
				return err
			}
			if !express {
				t.Errorf("part %s lost express standing", id)
			}
		}
		var outcome, linked string
		if err := r.QueryRow(`SELECT json_extract(payload,'$.outcome'), json_extract(payload,'$.linked_ids') FROM events WHERE kind='drain.mechanic-action' AND json_extract(payload,'$.ability')='split-item' AND json_extract(payload,'$.item_id')=?`, fixer).Scan(&outcome, &linked); err != nil {
			return err
		}
		if outcome != "ok" || !strings.Contains(linked, ids["a"]) || !strings.Contains(linked, ids["b"]) {
			t.Errorf("mechanic action = %s %s", outcome, linked)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// `split-call --by mechanic` pins the donor and the design seat's brief carries the proposed
// cause-to-part map as `cause -> part` lines.
func TestSplitCallByMechanicBriefCarriesCauseMap(t *testing.T) {
	root := scratch(t, "split-call")
	gitRun := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	gitRun("init", "-q")
	gitRun("commit", "-q", "--allow-empty", "-m", "donor")
	ctx := context.Background()
	path := filepath.Join(root, "board.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var parent string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{Words: []byte("Build and test it"), Title: "Parent", Destination: item.Destination{To: "last"}, At: time.Now().UTC()})
		parent = env.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(drainBin(t), "split-call", "--root", root, "--store", path, "--item", parent, "--by", "mechanic", "--mechanic-run-id", "run-m2")
	cmd.Stdin = strings.NewReader(`{"causes":{"flaky timeout":"stability","wrong parser":"parser"}}`)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if _, err := cmd.Output(); err != nil {
		t.Fatalf("split-call --by mechanic: %v: %s", err, &stderr)
	}
	var call *item.SplitCall
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		call, err = item.PendingSplitCall(r, parent)
		return err
	}); err != nil || call == nil || call.Caller != item.SplitCallerMechanic {
		t.Fatalf("pending split call = %+v (%v)", call, err)
	}
	proposal, err := docintake.ReadMechanicProposal(ctx, path, *call)
	if err != nil {
		t.Fatal(err)
	}
	facts := docintake.SplitCallBriefFacts(*call, "", "") + "\n\n" + proposal
	for _, line := range []string{"flaky timeout -> stability", "wrong parser -> parser"} {
		if !strings.Contains(facts, line) {
			t.Errorf("brief lacks %q:\n%s", line, facts)
		}
	}
}
