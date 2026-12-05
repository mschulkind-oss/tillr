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

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func requestRun(t *testing.T, words string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(itemBin(t), append([]string{"request"}, args...)...)
	cmd.Stdin = bytes.NewReader([]byte(words))
	out, err := cmd.CombinedOutput()
	if e, ok := err.(*exec.ExitError); ok {
		return e.ExitCode(), string(out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, string(out)
}

// The face reads the words from standard input, files the item last by default with the
// seat's default workflow and the named fence, answers the same item on an identical
// refile, and refuses a fence-less request with its rule and a nonzero exit.
func TestRequestFaceFilesTheWords(t *testing.T) {
	path, s := placeFixture(t, "a")
	root := scratch(t, "request-root")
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
	const words = "Remove the tillr-trace index cache; readers answer from source records.\n"
	args := []string{"--store", path, "--root", root, "--title", "Remove the index cache", "--now", "2026-11-18T22:15:00-05:00"}
	code, out := requestRun(t, words, args...)
	if code != 0 {
		t.Fatalf("%d: %s", code, out)
	}
	for _, want := range []string{`"kind":"item.request"`, `"item_id":"item-request-`, `"place":2`, `"workflow":"single-worker@v1"`, `"seat":"build"`} {
		if !strings.Contains(out, want) {
			t.Errorf("answer lacks %s: %s", want, out)
		}
	}
	// Passing --path is accepted and ignored with a notice.
	code, out = requestRun(t, "Request with deprecated path.\n", "--store", path, "--root", root, "--title", "Deprecated path", "--path", "docs/", "--now", "2026-11-18T22:15:30-05:00")
	if code != 0 || !strings.Contains(out, "notice: --path is deprecated") {
		t.Fatalf("request with --path: %d %s", code, out)
	}
	var stored string
	var express int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT words, express FROM request_words JOIN items USING(item_id)`).Scan(&stored, &express)
	}); err != nil || stored != words || express != 1 {
		t.Fatalf("stored words=%q express=%d err=%v", stored, express, err)
	}
	code, again := requestRun(t, words, args...)
	if code != 0 || !strings.Contains(again, `"place":2`) || !strings.Contains(again, `"kind":"item.request"`) {
		t.Fatalf("refile %d: %s", code, again)
	}
	code, out = requestRun(t, words, append(append([]string{}, args...), "--ordinary")...)
	if code == 0 || !strings.Contains(out, "request-differs") {
		t.Fatalf("toggling --ordinary on existing request: %d %s", code, out)
	}
	const ordinaryWords = "Keep this one on the ordinary queue.\n"
	ordArgs := []string{"--store", path, "--root", root, "--title", "Ordinary request", "--ordinary", "--now", "2026-11-18T22:16:00-05:00"}
	code, out = requestRun(t, ordinaryWords, ordArgs...)
	if code != 0 {
		t.Fatalf("ordinary request %d: %s", code, out)
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT express FROM items WHERE title='Ordinary request'`).Scan(&express)
	}); err != nil || express != 0 {
		t.Fatalf("ordinary express=%d err=%v", express, err)
	}
	code, again = requestRun(t, ordinaryWords, ordArgs...)
	if code != 0 || !strings.Contains(again, `"place":4`) || !strings.Contains(again, `"kind":"item.request"`) {
		t.Fatalf("ordinary refile %d: %s", code, again)
	}
	noOrdArgs := []string{"--store", path, "--root", root, "--title", "Ordinary request", "--now", "2026-11-18T22:16:00-05:00"}
	code, out = requestRun(t, ordinaryWords, noOrdArgs...)
	if code == 0 || !strings.Contains(out, "request-differs") {
		t.Fatalf("dropping --ordinary on existing ordinary request: %d %s", code, out)
	}
	code, out = requestRun(t, "Something else.\n", "--store", path, "--root", root, "--title", "Wrong workflow", "--workflow", "missing@v1")
	if code == 0 || !strings.Contains(out, "flag provided but not defined: -workflow") {
		t.Fatalf("a request naming --workflow: %d %s", code, out)
	}
	if exitOf(exec.Command(itemBin(t), "request", "--help").Run()) != 0 {
		t.Fatal("request --help failed")
	}
}

func TestRequestFaceRefusesAnIdenticalClosedRequest(t *testing.T) {
	path, s := placeFixture(t, "a")
	const words = "Do the small thing.\n"
	args := []string{"--store", path, "--title", "Small thing"}
	if code, out := requestRun(t, words, args...); code != 0 {
		t.Fatalf("initial filing exited %d: %s", code, out)
	}
	var id string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id FROM request_words`).Scan(&id)
	}); err != nil {
		t.Fatal(err)
	}
	if code, out := run(t, "close", "--store", path, "--item", id, "--reason", "no longer needed", "--by", "owner"); code != 0 {
		t.Fatalf("close exited %d: %s", code, out)
	}
	code, out := requestRun(t, words, args...)
	if code == 0 || !strings.Contains(out, "matched closed item "+id) || !strings.Contains(out, "nothing was queued") {
		t.Fatalf("closed refile exited %d: %s", code, out)
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var state string
		var count int
		if err := r.QueryRow(`SELECT state, (SELECT count(*) FROM items) FROM items WHERE item_id=?`, id).Scan(&state, &count); err != nil {
			return err
		}
		if state != "closed" || count != 2 {
			t.Errorf("after refusal: state=%q, item count=%d; want closed and 2 items", state, count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "tillr item reopen --item "+id+" --reason <text> --by <who>") {
		t.Fatalf("closed refile lacks reopen instructions: %s", out)
	}
	if code, out := run(t, "reopen", "--store", path, "--item", id, "--reason", "work is needed again", "--by", "owner"); code != 0 {
		t.Fatalf("reopen exited %d: %s", code, out)
	}
	if code, out := requestRun(t, words, args...); code != 0 || !strings.Contains(out, `"place":2`) {
		t.Fatalf("reopened refile exited %d: %s", code, out)
	}
}

func requestRunStreams(t *testing.T, words string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(itemBin(t), append([]string{"request"}, args...)...)
	cmd.Stdin = bytes.NewReader([]byte(words))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if e, ok := err.(*exec.ExitError); ok {
		return e.ExitCode(), stdout.String(), stderr.String()
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, stdout.String(), stderr.String()
}

func TestRequestFaceUsesInstalledWorkflowsWhenRepoHasNone(t *testing.T) {
	path, s := placeFixture(t, "a")
	root := scratch(t, "consumer-repo")
	installRoot, err := filepath.Abs(filepath.Join("..", "..", "yolo-packs", "tillr", "files", "local", "share", "tillr"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_INSTALL_ROOT", installRoot)

	// Default build workflow (single-worker@v1) works with no config/tillr/workflows in root.
	code, out := requestRun(t, "File without repo workflows.\n", "--store", path, "--root", root, "--title", "Installed default build")
	if code != 0 || !strings.Contains(out, `"workflow":"single-worker@v1"`) {
		t.Fatalf("build request without repo workflows: %d %s", code, out)
	}
	// Default design workflow (single-worker@v1) works with no config/tillr/workflows in root.
	code, out = requestRun(t, "Design without repo workflows.\n", "--store", path, "--root", root, "--title", "Installed default design", "--seat", "design")
	if code != 0 || !strings.Contains(out, `"workflow":"single-worker@v1"`) {
		t.Fatalf("design request without repo workflows: %d %s", code, out)
	}
	var storedWorkflow string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT workflow FROM items WHERE title='Installed default build'`).Scan(&storedWorkflow)
	}); err != nil || storedWorkflow != "single-worker@v1" {
		t.Fatalf("stored workflow=%q err=%v", storedWorkflow, err)
	}

	// Operated repository workflow wins over the installed one of the same name.
	wfDir := filepath.Join(root, "config", "tillr", "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Put a workflow with top-level args at scouted-design@v1 in the repo; if repo wins,
	// RequestWorkflowCheck must refuse it with workflow-needs-args rather than using the
	// installed argless scouted-design@v1.
	if err := os.WriteFile(filepath.Join(wfDir, "scouted-design@v1.json"), []byte(`{"name":"scouted-design","version":1,"args":{"x":{"type":"strings","most":1}},"stages":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if rej, ok := item.RejectionOf(item.RequestWorkflowCheck(root, "scouted-design@v1")); !ok || rej.Rule != "workflow-needs-args" {
		t.Fatalf("expected repo workflow to win and be refused with workflow-needs-args, got %v", item.RequestWorkflowCheck(root, "scouted-design@v1"))
	}
}

func TestRequestFaceChecklistShowsStepsAndRejectsMissingFile(t *testing.T) {
	path, s := placeFixture(t, "a")
	root := scratch(t, "checklist-repo")
	clDir := filepath.Join(root, "config", "tillr", "checklists")
	if err := os.MkdirAll(clDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const clJSON = `{
  "checklist": "deliverable-procedure",
  "version": 1,
  "summary": "Reproduction and scenario runs required before landing.",
  "steps": [
    {"id": "repro-base", "text": "First reproduction run is executed and recorded."},
    {"id": "repro-repeat", "text": "Second independent reproduction run is executed and recorded."},
    {"id": "scenario-e2e", "text": "End-to-end scenario run passes and its output is recorded."}
  ]
}`
	if err := os.WriteFile(filepath.Join(clDir, "deliverable-procedure.json"), []byte(clJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	const words = "Deliver the feature with full checklist verification.\n"
	code, out := requestRun(t, words, "--store", path, "--root", root, "--title", "Checklist request", "--checklist", "deliverable-procedure", "--now", "2026-12-03T10:00:00Z")
	if code != 0 {
		t.Fatalf("request with checklist exited %d: %s", code, out)
	}
	var reqEnv struct {
		ItemID string `json:"item_id"`
	}
	var outer struct {
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal([]byte(out), &outer); err != nil {
		t.Fatalf("unmarshal request output: %v (%s)", err, out)
	}
	if err := json.Unmarshal(outer.Payload, &reqEnv); err != nil {
		t.Fatalf("unmarshal request payload: %v", err)
	}
	if reqEnv.ItemID == "" {
		t.Fatalf("expected non-empty item_id in %s", out)
	}

	showCode, showOut := run(t, "show", "--store", path, "--item", reqEnv.ItemID)
	if showCode != 0 {
		t.Fatalf("show exited %d: %s", showCode, showOut)
	}
	var showOuter struct {
		Payload struct {
			Criteria []struct {
				CriterionID string `json:"criterion_id"`
				Text        string `json:"text"`
				State       string `json:"state"`
				ClaimClass  string `json:"claim_class"`
			} `json:"criteria"`
			Checklists []struct {
				Name         string   `json:"name"`
				SHA256       string   `json:"sha256"`
				CriterionIDs []string `json:"criterion_ids"`
			} `json:"checklists"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(showOut), &showOuter); err != nil {
		t.Fatalf("unmarshal show output: %v (%s)", err, showOut)
	}
	if len(showOuter.Payload.Criteria) != 7 {
		t.Fatalf("criteria count = %d, want 7: %+v", len(showOuter.Payload.Criteria), showOuter.Payload.Criteria)
	}
	wantSteps := map[string]string{
		"c5": "First reproduction run is executed and recorded.",
		"c6": "Second independent reproduction run is executed and recorded.",
		"c7": "End-to-end scenario run passes and its output is recorded.",
	}
	for i, c := range showOuter.Payload.Criteria[4:] {
		cid := []string{"c5", "c6", "c7"}[i]
		if c.CriterionID != cid || c.Text != wantSteps[cid] || c.State != "" || c.ClaimClass != "verification-only" {
			t.Errorf("criterion[%d] = %+v, want id=%s text=%q", i+4, c, cid, wantSteps[cid])
		}
	}
	if len(showOuter.Payload.Checklists) != 1 || showOuter.Payload.Checklists[0].Name != "deliverable-procedure" || len(showOuter.Payload.Checklists[0].CriterionIDs) != 3 {
		t.Fatalf("checklists = %+v", showOuter.Payload.Checklists)
	}

	// Count rows before missing-checklist request.
	countRows := func() (int, int, int, int) {
		var items, criteria, wordsCount, events int
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			_ = r.QueryRow(`SELECT count(*) FROM items`).Scan(&items)
			_ = r.QueryRow(`SELECT count(*) FROM item_criteria`).Scan(&criteria)
			_ = r.QueryRow(`SELECT count(*) FROM request_words`).Scan(&wordsCount)
			_ = r.QueryRow(`SELECT count(*) FROM events`).Scan(&events)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return items, criteria, wordsCount, events
	}
	beforeItems, beforeCrit, beforeWords, beforeEvents := countRows()

	// Missing checklist must fail with exit 1, item.rejected / checklist-missing, and zero store writes.
	missCode, missStdout := requestRun(t, "Missing checklist request.\n", "--store", path, "--root", root, "--title", "Missing checklist", "--checklist", "missing-procedure")
	if missCode != 1 {
		t.Fatalf("missing checklist exit code = %d, want 1 (%s)", missCode, missStdout)
	}
	if !strings.Contains(missStdout, `"kind":"item.rejection"`) || !strings.Contains(missStdout, `"rule":"checklist-missing"`) || !strings.Contains(missStdout, "config/tillr/checklists/missing-procedure.json") {
		t.Fatalf("unexpected missing checklist stdout: %s", missStdout)
	}
	afterItems, afterCrit, afterWords, afterEvents := countRows()
	if afterItems != beforeItems || afterCrit != beforeCrit || afterWords != beforeWords || afterEvents != beforeEvents {
		t.Fatalf("store mutated on checklist-missing: before=(%d,%d,%d,%d) after=(%d,%d,%d,%d)",
			beforeItems, beforeCrit, beforeWords, beforeEvents, afterItems, afterCrit, afterWords, afterEvents)
	}
}
