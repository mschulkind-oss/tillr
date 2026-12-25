package mechanic

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	_ "github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

type ev struct {
	kind, objType, objID string
	payload              map[string]any
}

func init() {
	for _, kind := range []string{"drain.stale-base", "drain.refusal"} {
		if err := event.Register(kind, "drain"); err != nil {
			panic(err)
		}
	}
}

func compute(t *testing.T, id string, evs []ev) Readings {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, e := range evs {
			body, _ := json.Marshal(e.payload)
			oid := e.objID
			if _, err := tx.Append(event.Event{Kind: e.kind, ObjectType: e.objType, ObjectID: &oid, Payload: body, At: time.Unix(1, 0).UTC()}); err != nil {
				return err
			}
		}
		return nil
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var got Readings
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = Compute(r, id, settings.DefaultMechanicSettings(), Trunk{Reading: 4, GreenSHA: "g", TrunkSHA: "t"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func refusal(run, step string, causes ...string) ev {
	cs := []map[string]string{}
	for _, c := range causes {
		cs = append(cs, map[string]string{"cause": c})
	}
	return ev{"drain.refusal", "run", run, map[string]any{"item_id": "a", "step": step, "refusal_causes": cs}}
}

func TestReadingsCountVerdictsOnly(t *testing.T) {
	t.Parallel()
	got := compute(t, "a", []ev{
		{"item.add", "item", "a", map[string]any{"item_id": "a"}},
		refusal("r1", "gate", "gate:x", "gate:y"),
		refusal("r2", "gate", "gate:x"),
		refusal("r3", "verify-no-verdict"),
		refusal("r4", "gate-stall-rerun"),
		{"drain.refusal", "run", "r5", map[string]any{"item_id": "a", "step": "land", "detail": "the lander answered refused verdict-error"}},
		{"drain.refusal", "run", "r6", map[string]any{"item_id": "a", "step": "conflict", "conflict_paths": []string{"p.go"}}},
		{"drain.refusal", "run", "r7", map[string]any{"item_id": "b", "step": "gate"}},
		{"drain.refusal", "run", "r8", map[string]any{"item_id": "a", "step": "gate", "seat": "mechanic"}},
	})
	if got.NonConvergingRefusals.Reading != 3 || got.NonConvergingRefusals.Threshold != 5 || got.NonConvergingRefusals.Held {
		t.Fatalf("refusals = %+v", got.NonConvergingRefusals)
	}
	if want := []string{"conflict:p.go", "gate:x", "gate:y"}; !reflect.DeepEqual(got.DistinctFailingCauses.Causes, want) || got.DistinctFailingCauses.Reading != 3 {
		t.Fatalf("causes = %+v", got.DistinctFailingCauses)
	}
	if got.MechanicRefusals.Reading != 1 || got.EpochAnchor.Kind != "item.add" || got.Standing != "fixed-by-ruling" || got.RulingRef != "R-MC1" {
		t.Fatalf("readings = %+v", got)
	}
	if got.UnprovedTrunkLandings.Reading != 4 || got.UnprovedTrunkLandings.Threshold != 10 {
		t.Fatalf("trunk = %+v", got.UnprovedTrunkLandings)
	}
}

func TestClosedConflictRollbackDoesNotResetEpoch(t *testing.T) {
	t.Parallel()
	got := compute(t, "a", []ev{
		{"item.conflict", "item", "a", map[string]any{"conflict_id": "c1", "status": "answered", "objector_head_sha": "stale"}},
		refusal("r1", "conflict"),
		refusal("r2", "conflict"),
		{"item.conflict", "item", "a", map[string]any{"conflict_id": "c1", "status": "closed", "objector_head_sha": "stale"}},
		{"item.conflict", "item", "a", map[string]any{"conflict_id": "c1", "status": "answered", "objector_head_sha": "stale"}},
		refusal("r3", "conflict"),
	})
	if got.NonConvergingRefusals.Reading != 3 || got.NonConvergingRefusals.Held {
		t.Fatalf("rollback pinned the refusal count: %+v", got.NonConvergingRefusals)
	}
	if got.EpochAnchor.Kind != "item.conflict" || got.EpochAnchor.Seq != 1 {
		t.Fatalf("rollback changed the convergence anchor: %+v", got.EpochAnchor)
	}
}

// answerEv is an answered item.conflict event for one answer (D-MC11's identity fields).
func answerEv(run string) ev {
	return ev{"item.conflict", "item", "a", map[string]any{"conflict_id": "c1", "status": "answered", "design_run_id": run, "design_answer": "fix it", "objector_head_sha": "stale"}}
}

// TestRepeatedAnswerDoesNotResetEpoch pins D-MC11 on the drain's reader: an answer the item
// already recorded does not start a new epoch, with or without a closed event between the
// copies, and a new answer directly after closed does.
func TestRepeatedAnswerDoesNotResetEpoch(t *testing.T) {
	t.Parallel()
	closed := ev{"item.conflict", "item", "a", map[string]any{"conflict_id": "c1", "status": "closed", "design_run_id": "d1"}}
	t.Run("repeat after closed", func(t *testing.T) {
		got := compute(t, "a", []ev{answerEv("d1"), refusal("r1", "conflict"), closed, answerEv("d1"), refusal("r2", "conflict")})
		if got.NonConvergingRefusals.Reading != 2 || got.EpochAnchor.Seq != 1 {
			t.Fatalf("repeated answer reset the epoch: %+v anchor=%+v", got.NonConvergingRefusals, got.EpochAnchor)
		}
	})
	t.Run("repeat without closed", func(t *testing.T) {
		got := compute(t, "a", []ev{answerEv("d1"), refusal("r1", "conflict"), answerEv("d1"), refusal("r2", "conflict")})
		if got.NonConvergingRefusals.Reading != 2 || got.EpochAnchor.Seq != 1 {
			t.Fatalf("repeated answer reset the epoch: %+v anchor=%+v", got.NonConvergingRefusals, got.EpochAnchor)
		}
	})
	t.Run("new answer after closed", func(t *testing.T) {
		got := compute(t, "a", []ev{answerEv("d1"), refusal("r1", "conflict"), refusal("r2", "conflict"), closed, answerEv("d2"), refusal("r3", "conflict")})
		if got.NonConvergingRefusals.Reading != 1 || got.EpochAnchor.Seq != 5 {
			t.Fatalf("new answer did not start an epoch: %+v anchor=%+v", got.NonConvergingRefusals, got.EpochAnchor)
		}
	})
}

func TestReadingsResetOnEpochEvents(t *testing.T) {
	t.Parallel()
	resets := map[string]ev{
		"split-filing":  {"item.update", "item", "a", map[string]any{"waiting_on": map[string]any{"source": "split"}}},
		"split-answer":  {"item.split-answer", "item", "a", map[string]any{"status": "split"}},
		"conflict":      {"item.conflict", "item", "a", map[string]any{"status": "answered"}},
		"stale-base":    {"drain.stale-base", "item", "a", map[string]any{"item_id": "a"}},
		"wait-released": {"item.wait-released", "item", "a", map[string]any{}},
	}
	for name, reset := range resets {
		t.Run(name, func(t *testing.T) {
			got := compute(t, "a", []ev{refusal("r1", "gate", "gate:x"), reset, refusal("r2", "gate", "gate:y")})
			if got.NonConvergingRefusals.Reading != 1 || !reflect.DeepEqual(got.DistinctFailingCauses.Causes, []string{"gate:y"}) {
				t.Fatalf("readings = %+v", got)
			}
		})
	}
	t.Run("non-resets", func(t *testing.T) {
		got := compute(t, "a", []ev{
			refusal("r1", "gate", "gate:x"),
			{"item.update", "item", "a", map[string]any{"waiting_on": map[string]any{"source": "question"}}},
			{"item.split-answer", "item", "a", map[string]any{"status": "no-split"}},
			{"item.conflict", "item", "a", map[string]any{"status": "raised"}},
			{"item.wait-released", "item", "other", map[string]any{}},
		})
		if got.NonConvergingRefusals.Reading != 1 {
			t.Fatalf("readings = %+v", got)
		}
	})
}
