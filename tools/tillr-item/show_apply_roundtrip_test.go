package main_test

import (
	"bytes"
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
)

// TestShowWidenApplyRoundTripKeepsIntakeSource pipes an existing sync-design item through
// `show` -> widen allowed_paths -> `apply`: show's read-only derived fields (such as
// mechanic_readings) are ignored on apply, and the stored intake_source is preserved.
func init() {
	if err := event.Register("drain.refusal", "drain"); err != nil {
		panic(err)
	}
}

func TestShowWidenApplyRoundTripKeepsIntakeSource(t *testing.T) {
	ctx := context.Background()
	dir := scratch(t, "show-apply-roundtrip")
	storePath := filepath.Join(dir, "state.db")
	allowApplyInCharterIfUnset(t, storePath)

	const id = "item-design-roundtrip"
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env := record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          item.RecordKind,
			ID:            "rec-" + id,
			Producer:      record.Producer{System: record.System, Utility: item.Utility, Version: item.Version},
			CreatedAt:     time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
			Payload: json.RawMessage(`{"item_id":"` + id + `","title":"Design round trip","state":"in-queue",` +
				`"allowed_paths":["tools/tillr-item/"],"criteria":[{"criterion_id":"c1","text":"works"}]}`),
		}
		if _, err := item.ApplyFiledWithSource(ctx, tx, env, item.SyncFiler, item.IntakeSourceSyncDesign); err != nil {
			return err
		}
		// A drain refusal carrying mechanic_readings: show emits them as a read-only field.
		object := id
		_, err := tx.Append(event.Event{Kind: "drain.refusal", ObjectType: "item", ObjectID: &object,
			Payload: json.RawMessage(`{"item_id":"` + id + `","step":"gate","mechanic_readings":{"n":1}}`), At: time.Unix(1, 0).UTC()})
		return err
	}); err != nil {
		s.Close()
		t.Fatalf("file sync-design item: %v", err)
	}
	s.Close()

	code, shown := run(t, "show", id, "--store", storePath)
	if code != 0 {
		t.Fatalf("show exit=%d out=%s", code, shown)
	}
	codeJSON, shownJSON := run(t, "show", id, "--store", storePath, "--json")
	if codeJSON != 0 {
		t.Fatalf("show --json exit=%d out=%s", codeJSON, shownJSON)
	}
	if !bytes.Equal(shown, shownJSON) {
		t.Fatalf("show --json differed from default show:\ndefault:\n%s\n--json:\n%s", shown, shownJSON)
	}
	if codeBoth, outBoth := run(t, "show", id, "--store", storePath, "--json", "--text"); codeBoth == 0 {
		t.Fatalf("show --json --text unexpectedly succeeded: %s", outBoth)
	}
	var env map[string]any
	if err := json.Unmarshal(shown, &env); err != nil {
		t.Fatalf("decode show: %v (%s)", err, shown)
	}
	payload, ok := env["payload"].(map[string]any)
	if !ok {
		t.Fatalf("show carries no payload object: %s", shown)
	}
	if _, ok := payload["mechanic_readings"]; !ok {
		t.Fatalf("show carries no mechanic_readings to round-trip: %s", shown)
	}
	payload["allowed_paths"] = []string{"tools/tillr-item/", "tools/tillr/"}
	widened, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	inPath := filepath.Join(dir, "widened.json")
	if err := os.WriteFile(inPath, widened, 0o644); err != nil {
		t.Fatal(err)
	}

	code, out := run(t, "apply", "--store", storePath, "--input", inPath, "--now", "2026-12-17T00:00:00Z")
	if code != 0 {
		t.Fatalf("apply of show output exit=%d out=%s", code, out)
	}

	s, err = store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer s.Close()
	var intake, paths string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT intake_source FROM items WHERE item_id = ?`, id).Scan(&intake); err != nil {
			return err
		}
		return r.QueryRow(`SELECT allowed_paths FROM items WHERE item_id = ?`, id).Scan(&paths)
	}); err != nil {
		t.Fatal(err)
	}
	if intake != item.IntakeSourceSyncDesign {
		t.Errorf("intake_source=%q want %q", intake, item.IntakeSourceSyncDesign)
	}
	var got []string
	if err := json.Unmarshal([]byte(paths), &got); err != nil || len(got) != 2 {
		t.Errorf("allowed_paths=%s want the widened list", paths)
	}
}

// TestApplyIgnoresOnlyShowDerivedFields keeps unknown fields refused: only the keys show
// derives from the store are dropped before the unknown-field check.
func TestApplyIgnoresOnlyShowDerivedFields(t *testing.T) {
	dir := scratch(t, "apply-derived-only")
	storePath := filepath.Join(dir, "state.db")
	allowApplyInCharterIfUnset(t, storePath)
	bogus := writeApplyRecordFile(t, dir, "bogus", map[string]any{
		"item_id":           "item-derived-bogus",
		"title":             "Bogus field",
		"state":             "in-queue",
		"not_a_field":       1,
		"mechanic_readings": map[string]any{"n": 1},
		"criteria":          []map[string]any{{"criterion_id": "c1", "text": "works"}},
	})
	code, out := run(t, "apply", "--store", storePath, "--input", bogus, "--now", "2026-12-17T00:00:00Z")
	if code == 0 {
		t.Fatalf("apply with an unknown field succeeded: %s", out)
	}
	if !strings.Contains(string(out), `"unknown-field"`) || !strings.Contains(string(out), "not_a_field") {
		t.Fatalf("want unknown-field naming not_a_field, got %s", out)
	}
}

// TestApplyRefusesMalformedShowDerivedPayload keeps malformed input refused: a payload
// with trailing bytes after a show-derived field is not stripped into valid JSON.
func TestApplyRefusesMalformedShowDerivedPayload(t *testing.T) {
	dir := scratch(t, "apply-malformed-derived")
	storePath := filepath.Join(dir, "state.db")
	allowApplyInCharterIfUnset(t, storePath)
	good := writeApplyRecordFile(t, dir, "malformed", map[string]any{"item_id": "item-malformed-derived"})
	raw, err := os.ReadFile(good)
	if err != nil {
		t.Fatalf("read input: %v", err)
	}
	bad := strings.Replace(string(raw), `{"item_id":"item-malformed-derived"}`,
		`{"item_id":"item-malformed-derived","mechanic_readings":{}} trailing`, 1)
	if bad == string(raw) {
		t.Fatalf("could not inject malformed payload into %s", raw)
	}
	p := filepath.Join(dir, "malformed-trailing.json")
	if err := os.WriteFile(p, []byte(bad), 0o644); err != nil {
		t.Fatalf("write input: %v", err)
	}
	code, out := run(t, "apply", "--store", storePath, "--input", p, "--now", "2026-12-17T00:00:00Z")
	if code == 0 {
		t.Fatalf("apply accepted a malformed payload with trailing input: %s", out)
	}
}
