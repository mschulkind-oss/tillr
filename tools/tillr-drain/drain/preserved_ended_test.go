package drain

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/endeddispose"
	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func appendRunEvent(t *testing.T, storePath, kind, run string, payload any) {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	body, _ := json.Marshal(payload)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: kind, ObjectType: "run", ObjectID: &run, Payload: body, At: time.Now().UTC()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPreservedFactsCitesEndedSaves(t *testing.T) {
	f, _, d, _ := savedFixture(t)
	ctx := context.Background()
	spec := StageSpec{ItemID: d.ItemID}
	none, err := preservedFacts(ctx, f.storePath, StageSpec{ItemID: "item-other"})
	if err != nil || strings.Contains(none, "ended-item") {
		t.Fatalf("no ended saves must add nothing: %q / %v", none, err)
	}
	own := preserved.EndedWorkSaved{RunID: "run-own", ItemID: d.ItemID, Ref: preserved.EndedPrefix + "run-own", Repository: f.root, Summary: "own"}
	appendRunEvent(t, f.storePath, preserved.EndedKind, "run-own", own)
	appendRunEvent(t, f.storePath, preserved.EndedKind, "run-own", own) // duplicate event
	promo := preserved.EndedWorkSaved{RunID: "run-promo", ItemID: "item-closed", Ref: preserved.EndedPrefix + "run-promo", Repository: f.root, Summary: "promo"}
	appendRunEvent(t, f.storePath, preserved.EndedKind, "run-promo", promo)
	appendRunEvent(t, f.storePath, endeddispose.DisposedKind, "run-promo", endeddispose.Disposed{RunID: "run-promo", Disposition: endeddispose.Promote, TargetItem: d.ItemID})
	facts, err := preservedFacts(ctx, f.storePath, spec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(facts, preserved.EndedPrefix+"run-own") != 3 || !strings.Contains(facts, "git -C "+f.root+" show --stat "+preserved.EndedPrefix+"run-own") {
		t.Fatalf("own save not cited exactly once with commands: %s", facts)
	}
	if !strings.Contains(facts, preserved.EndedPrefix+"run-promo") {
		t.Fatalf("promoted save not cited: %s", facts)
	}
	appendRunEvent(t, f.storePath, endeddispose.PrunedKind, "run-promo", endeddispose.Pruned{RunID: "run-promo", Ref: preserved.EndedPrefix + "run-promo"})
	facts, _ = preservedFacts(ctx, f.storePath, spec)
	if strings.Contains(facts, "run-promo") || !strings.Contains(facts, "run-own") {
		t.Fatalf("pruned save still cited or own lost: %s", facts)
	}
}
