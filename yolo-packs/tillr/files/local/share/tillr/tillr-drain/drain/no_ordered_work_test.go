package drain_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestNoOrderedWorkEmptyQueueWhy(t *testing.T) {
	t.Parallel()
	root := fixtureRepo(t)
	storePath := fixture(t)
	pol := policy(t, "/bin/true")

	code, out := invoke(t, "why", "--json", "--store", storePath, "--root", root, "--policy", pol, "--lanes", "lane-1")
	if code != 0 {
		t.Fatalf("why --json exited %d: %s", code, out)
	}
	var got struct {
		NoOrderedWork *struct {
			Idle              bool     `json:"idle"`
			Summary           string   `json:"summary"`
			BlockingEntries   int      `json:"blocking_entries"`
			OpenQuestionLinks []string `json:"open_question_links"`
		} `json:"no_ordered_work"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal why json: %v\n%s", err, out)
	}
	if got.NoOrderedWork == nil || !got.NoOrderedWork.Idle {
		t.Fatalf("expected no_ordered_work.idle=true, got %+v", got.NoOrderedWork)
	}
	if got.NoOrderedWork.Summary != "no ordered work remains: queue is idle" {
		t.Fatalf("summary = %q", got.NoOrderedWork.Summary)
	}

	code, textOut := invoke(t, "why", "--store", storePath, "--root", root, "--policy", pol, "--lanes", "lane-1")
	if code != 0 {
		t.Fatalf("why text exited %d: %s", code, textOut)
	}
	if !strings.Contains(string(textOut), "no ordered work remains: queue is idle") {
		t.Fatalf("why text missing idle summary:\n%s", textOut)
	}
}

func TestNoOrderedWorkWaitingOnOpenQuestionsWhy(t *testing.T) {
	t.Parallel()
	root := fixtureRepo(t)
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/d.md"), []byte(rollupDesign), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/d-plan.md"), []byte(companionPlan("DECIDED", blobSHA(rollupDesign))), 0o644); err != nil {
		t.Fatal(err)
	}
	storePath := fixture(t, itemRecordWithDoc("item-d-t1", "in-queue", "docs/d.md"))
	setPlannerDefinition(t, storePath, questionGatedDefinition(t))
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_question_waits(item_id, ref_key, doc_path, question_id, reason, source) VALUES(?,?,?,?,?, 'plan')`,
			"item-d-t1", "docs/d.md#OQ-OD2", "docs/d.md", "OQ-OD2", "needs owner ruling")
		return err
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	idx := indexStub(t, map[string]any{
		"path":      "docs/d.md",
		"questions": []map[string]any{{"id": "OQ-OD2", "state": "open", "title": "Empty queue behavior"}},
	})
	pol := policy(t, "/bin/true")

	code, out := invoke(t, "why", "--json", "--store", storePath, "--root", root, "--questions-cmd", idx, "--policy", pol, "--lanes", "lane-1")
	if code != 0 {
		t.Fatalf("why --json exited %d: %s", code, out)
	}
	var got struct {
		NoOrderedWork *struct {
			Idle              bool     `json:"idle"`
			Summary           string   `json:"summary"`
			BlockingEntries   int      `json:"blocking_entries"`
			OpenQuestionLinks []string `json:"open_question_links"`
		} `json:"no_ordered_work"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal why json: %v\n%s", err, out)
	}
	if got.NoOrderedWork == nil || !got.NoOrderedWork.Idle {
		t.Fatalf("expected no_ordered_work.idle=true, got %+v", got.NoOrderedWork)
	}
	if got.NoOrderedWork.Summary != "no ordered work: 1 entry waits on your rulings" {
		t.Fatalf("summary = %q", got.NoOrderedWork.Summary)
	}
	if len(got.NoOrderedWork.OpenQuestionLinks) != 1 || got.NoOrderedWork.OpenQuestionLinks[0] != "docs/d.md#OQ-OD2" {
		t.Fatalf("open_question_links = %v", got.NoOrderedWork.OpenQuestionLinks)
	}

	code, textOut := invoke(t, "why", "--store", storePath, "--root", root, "--questions-cmd", idx, "--policy", pol, "--lanes", "lane-1")
	if code != 0 {
		t.Fatalf("why text exited %d: %s", code, textOut)
	}
	for _, want := range []string{
		"no ordered work: 1 entry waits on your rulings",
		"docs/d.md#OQ-OD2",
		"item-d-t1",
	} {
		if !strings.Contains(string(textOut), want) {
			t.Fatalf("why text missing %q:\n%s", want, textOut)
		}
	}
}

func TestNoOrderedWorkOmittedWhenReadyWorkRemains(t *testing.T) {
	t.Parallel()
	root := fixtureRepo(t)
	storePath := fixture(t, itemRecord("item-ready", "in-queue"))
	pol := policy(t, "/bin/true")

	code, out := invoke(t, "why", "--json", "--store", storePath, "--root", root, "--policy", pol, "--lanes", "lane-1")
	if code != 0 {
		t.Fatalf("why --json exited %d: %s", code, out)
	}
	var got struct {
		NoOrderedWork any `json:"no_ordered_work"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal why json: %v\n%s", err, out)
	}
	if got.NoOrderedWork != nil {
		t.Fatalf("expected no_ordered_work to be omitted when ready work remains, got %v", got.NoOrderedWork)
	}
}
