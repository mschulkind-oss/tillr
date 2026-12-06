package item_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

func init() {
	if err := event.Register("drain.graph-completed", "drain"); err != nil {
		panic(err)
	}
}

// fixtureShow exercises the public show shape with a deterministic question index.
// Sync fixtures must not launch uvx or depend on a network-installed checker.
func fixtureShow(r *store.Reader, id, root string) (record.Envelope, error) {
	index := vantage.ParseIndex([]byte(`{"index":{"documents":[]}}`), "fixture")
	return item.ShowWithQuestions(r, id, root, vantage.Preloaded(root, index))
}

func TestShowWithQuestionsPreservesStoredPlaceWithoutRank(t *testing.T) {
	s := syncStore(t)
	exec(t, s, `INSERT INTO items(item_id,title,state,rank,design_doc,updated_at) VALUES ('item-show-shape','Shape','in-queue','k','docs/shape.md',0)`)
	root := scratch(t)
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/shape.md"), []byte("# Shape\n"), 0644); err != nil {
		t.Fatal(err)
	}
	source := vantage.Preloaded(root, vantage.ParseIndex([]byte(`{"index":{"documents":[{"path":"docs/shape.md","questions":[{"id":"OQ-S1","state":"open","title":"Still open"}]}]}}`), "fixture"))
	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		stored, err := item.ReadStored(r, "item-show-shape", root)
		if err != nil {
			return err
		}
		shown, err := item.ShowWithQuestions(r, "item-show-shape", root, source)
		if err != nil {
			return err
		}
		var before, after map[string]json.RawMessage
		if err := json.Unmarshal(stored.Payload, &before); err != nil {
			return err
		}
		if err := json.Unmarshal(shown.Payload, &after); err != nil {
			return err
		}
		if _, ok := after["rank"]; ok {
			t.Error("question annotation reintroduced the private rank")
		}
		if string(before["place"]) != "1" || string(after["place"]) != string(before["place"]) {
			t.Errorf("place changed: before %s, after %s", before["place"], after["place"])
		}
		if string(after["questions_status"]) != `"known"` || string(after["questions_source"]) != `"docs/shape.md"` {
			t.Errorf("question metadata missing: %s", shown.Payload)
		}
		var questions []item.Question
		if err := json.Unmarshal(after["questions"], &questions); err != nil {
			return err
		}
		if len(questions) != 1 || questions[0].QuestionID != "OQ-S1" {
			t.Errorf("questions %v", questions)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestShowFreshStoreWithoutNodeArtifactsTable(t *testing.T) {
	s := syncStore(t)
	exec(t, s, `INSERT INTO items(item_id,title,state,updated_at) VALUES ('item-fresh','Fresh','in-queue',0)`)
	root := scratch(t)
	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		shown, err := fixtureShow(r, "item-fresh", root)
		if err != nil {
			return err
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(shown.Payload, &fields); err != nil {
			return err
		}
		if _, ok := fields["node_outputs"]; ok {
			t.Errorf("unexpected node_outputs on fresh store: %s", fields["node_outputs"])
		}
		if _, ok := fields["graph_completed"]; ok {
			t.Errorf("unexpected graph_completed on fresh store: %s", fields["graph_completed"])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestShowIncludesNodeOutputsAndGraphCompletedReceipt(t *testing.T) {
	ctx := context.Background()
	s := syncStore(t)
	root := scratch(t)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,lifecycle_reason,lifecycle_by,resolves_via,updated_at) VALUES ('item-out','Out','in-queue','no commit by design','drain/graph-exit','no_commit',0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'resolved-elsewhere' WHERE item_id = 'item-out'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS node_artifacts (
			item_id TEXT NOT NULL,
			attempt INTEGER NOT NULL,
			node_id TEXT NOT NULL,
			run_id TEXT NOT NULL,
			name TEXT NOT NULL,
			type TEXT NOT NULL,
			sha256 TEXT NOT NULL,
			location TEXT NOT NULL,
			PRIMARY KEY(item_id,attempt,node_id,name)
		)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES ('item-out',1,'scout','run-1','findings','json','abc123','/tmp/findings.json')`); err != nil {
			return err
		}
		runObj := "run-1"
		if _, err := tx.Append(event.Event{
			Kind:       "drain.graph-completed",
			ObjectType: "run",
			ObjectID:   &runObj,
			Payload:    json.RawMessage(`{"item_id":"item-out","attempt":1,"landed":false,"reason":"no commit by design","record":"/tmp/graph-exit.json"}`),
			At:         time.Unix(1, 0).UTC(),
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		shown, err := fixtureShow(r, "item-out", root)
		if err != nil {
			return err
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(shown.Payload, &fields); err != nil {
			return err
		}
		if string(fields["lifecycle_reason"]) != `"no commit by design"` || string(fields["lifecycle_by"]) != `"drain/graph-exit"` || string(fields["resolves_via"]) != `"no_commit"` {
			t.Errorf("charter receipt fields missing: %s", shown.Payload)
		}
		var outputs []item.NodeOutput
		if err := json.Unmarshal(fields["node_outputs"], &outputs); err != nil {
			return err
		}
		if len(outputs) != 1 || outputs[0].NodeID != "scout" || outputs[0].Name != "findings" || outputs[0].SHA256 != "abc123" || outputs[0].Location != "/tmp/findings.json" {
			t.Errorf("node_outputs = %+v", outputs)
		}
		var receipt item.GraphCompletedReceipt
		if err := json.Unmarshal(fields["graph_completed"], &receipt); err != nil {
			return err
		}
		if receipt.Landed || receipt.Reason != "no commit by design" || receipt.Record != "/tmp/graph-exit.json" || receipt.Attempt != 1 {
			t.Errorf("graph_completed = %+v", receipt)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestShowReturnsStructuredBlockedOn(t *testing.T) {
	s := syncStore(t)
	exec(t, s, `INSERT INTO items(item_id,title,state,rank,design_doc,updated_at) VALUES ('item-show-blocked','Blocked','in-queue','k','docs/a.md',0)`)
	root := scratch(t)
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/a.md"), []byte("# A\n"), 0644); err != nil {
		t.Fatal(err)
	}
	indexJSON := `{"index":{"documents":[{"path":"docs/a.md","questions":[` +
		`{"id":"OQ-1","state":"blocked","title":"Blocked question","blockedOn":[` +
		`{"kind":"target","raw":"./b.md#OQ-2","target":"docs/b.md","fragment":"OQ-2"},` +
		`{"kind":"external","name":"owner-ready-to-run-a-round"}` +
		`]}]}` +
		`]}}`
	source := vantage.Preloaded(root, vantage.ParseIndex([]byte(indexJSON), "fixture"))
	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		shown, err := item.ShowWithQuestions(r, "item-show-blocked", root, source)
		if err != nil {
			return err
		}
		var payload struct {
			Questions []item.Question `json:"questions"`
		}
		if err := json.Unmarshal(shown.Payload, &payload); err != nil {
			return err
		}
		if len(payload.Questions) != 1 || len(payload.Questions[0].BlockedOn) != 2 {
			t.Fatalf("unexpected questions payload: %s", shown.Payload)
		}
		b0 := payload.Questions[0].BlockedOn[0]
		if b0.Kind != "target" || b0.Target != "docs/b.md" || b0.Fragment != "OQ-2" || b0.Display != "docs/b.md#OQ-2" {
			t.Fatalf("b0 = %+v, want target docs/b.md#OQ-2", b0)
		}
		b1 := payload.Questions[0].BlockedOn[1]
		if b1.Kind != "external" || b1.Name != "owner-ready-to-run-a-round" || b1.Display != "owner-ready-to-run-a-round" {
			t.Fatalf("b1 = %+v, want external owner-ready-to-run-a-round", b1)
		}
		text, err := item.FormatShowText(shown)
		if err != nil {
			return err
		}
		if !strings.Contains(text, "docs/b.md#OQ-2") || !strings.Contains(text, "owner-ready-to-run-a-round") {
			t.Fatalf("FormatShowText missing Display() strings:\n%s", text)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
