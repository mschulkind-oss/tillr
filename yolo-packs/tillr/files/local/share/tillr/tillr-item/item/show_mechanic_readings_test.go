package item_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

func init() {
	for _, kind := range []string{"drain.refusal", "drain.stale-base"} {
		if err := event.Register(kind, "drain"); err != nil {
			panic(err)
		}
	}
}

func showMechanicFields(t *testing.T, events [][3]string) map[string]json.RawMessage {
	t.Helper()
	ctx := context.Background()
	s := syncStore(t)
	root := scratch(t)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES ('item-m','M','in-queue',0)`); err != nil {
			return err
		}
		for _, e := range events {
			object := e[1]
			if _, err := tx.Append(event.Event{Kind: e[0], ObjectType: "item", ObjectID: &object, Payload: json.RawMessage(e[2]), At: time.Unix(1, 0).UTC()}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		shown, err := item.ShowWithQuestions(r, "item-m", root, vantage.Preloaded(root, vantage.ParseIndex([]byte(`{"index":{"documents":[]}}`), "fixture")))
		if err != nil {
			return err
		}
		return json.Unmarshal(shown.Payload, &fields)
	})
	if err != nil {
		t.Fatal(err)
	}
	return fields
}

func TestShowAttachesNewestCurrentEpochMechanicReadings(t *testing.T) {
	fields := showMechanicFields(t, [][3]string{
		{"drain.refusal", "run-1", `{"item_id":"item-m","step":"gate","mechanic_readings":{"n":1}}`},
		{"drain.refusal", "run-2", `{"item_id":"item-m","step":"gate","mechanic_readings":{"n":2}}`},
		{"drain.refusal", "run-3", `{"item_id":"item-other","step":"gate","mechanic_readings":{"n":9}}`},
		{"drain.refusal", "run-4", `{"item_id":"item-m","step":"no-op"}`},
	})
	if got := string(fields["mechanic_readings"]); got != `{"n":2}` {
		t.Fatalf("mechanic_readings = %s", got)
	}
}

func TestShowOmitsMechanicReadingsAfterEpochReset(t *testing.T) {
	refusal := [3]string{"drain.refusal", "run-1", `{"item_id":"item-m","step":"gate","mechanic_readings":{"n":1}}`}
	for name, reset := range map[string][3]string{
		"stale-base":    {"drain.stale-base", "run-x", `{"item_id":"item-m"}`},
		"wait-released": {"item.wait-released", "item-m", `{}`},
		"conflict":      {"item.conflict", "item-m", `{"status":"answered"}`},
		"split-answer":  {"item.split-answer", "item-m", `{"status":"split"}`},
	} {
		t.Run(name, func(t *testing.T) {
			if _, ok := showMechanicFields(t, [][3]string{refusal, reset})["mechanic_readings"]; ok {
				t.Fatal("mechanic_readings survived the reset")
			}
		})
	}
	if _, ok := showMechanicFields(t, nil)["mechanic_readings"]; ok {
		t.Fatal("mechanic_readings present with no refusal")
	}
}

// TestShowKeepsReadingsAcrossRepeatedConflictAnswer pins D-MC11 on tillr item show: a
// repeat of an answer the item already recorded, even after a closed event, does not reset
// the readings, while a new answer does.
func TestShowKeepsReadingsAcrossRepeatedConflictAnswer(t *testing.T) {
	refusal := [3]string{"drain.refusal", "run-1", `{"item_id":"item-m","step":"gate","mechanic_readings":{"n":1}}`}
	answer := `{"conflict_id":"c1","status":"answered","design_run_id":"d1","design_answer":"fix it"}`
	closed := `{"conflict_id":"c1","status":"closed","design_run_id":"d1"}`
	repeated := showMechanicFields(t, [][3]string{{"item.conflict", "item-m", answer}, refusal, {"item.conflict", "item-m", closed}, {"item.conflict", "item-m", answer}})
	if _, ok := repeated["mechanic_readings"]; !ok {
		t.Fatal("a repeated conflict answer reset the readings")
	}
	fresh := showMechanicFields(t, [][3]string{{"item.conflict", "item-m", answer}, refusal, {"item.conflict", "item-m", closed}, {"item.conflict", "item-m", `{"conflict_id":"c1","status":"answered","design_run_id":"d2","design_answer":"fix it"}`}})
	if _, ok := fresh["mechanic_readings"]; ok {
		t.Fatal("a new conflict answer did not reset the readings")
	}
}
