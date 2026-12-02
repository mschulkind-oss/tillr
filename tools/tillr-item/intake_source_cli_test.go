package main_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func writeApplyRecordFile(t *testing.T, dir, name string, payload map[string]any) string {
	t.Helper()
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	env := record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          item.RecordKind,
		ID:            "rec-" + name,
		Producer:      record.Producer{System: record.System, Utility: item.Utility, Version: item.Version},
		CreatedAt:     time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
		Payload:       rawPayload,
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal env: %v", err)
	}
	p := filepath.Join(dir, name+".json")
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatalf("write input: %v", err)
	}
	return p
}

func TestApplyFaceIntakeSourceReserved(t *testing.T) {
	dir := scratch(t, "apply-intake-source")
	storePath := filepath.Join(dir, "state.db")

	// 1. Omitted intake_source on created row writes "apply".
	omittedPath := writeApplyRecordFile(t, dir, "omitted", map[string]any{
		"item_id":  "item-cli-omitted",
		"title":    "CLI omitted",
		"state":    "in-queue",
		"criteria": []map[string]any{{"criterion_id": "c1", "text": "works"}},
	})
	code, out := run(t, "apply", "--store", storePath, "--input", omittedPath, "--now", "2026-12-02T00:00:00Z")
	if code != 0 {
		t.Fatalf("apply omitted exit=%d out=%s", code, out)
	}

	// 2. Explicit "apply" on created row succeeds and writes "apply".
	explicitPath := writeApplyRecordFile(t, dir, "explicit-apply", map[string]any{
		"item_id":       "item-cli-explicit",
		"title":         "CLI explicit",
		"state":         "in-queue",
		"intake_source": item.IntakeSourceApply,
		"criteria":      []map[string]any{{"criterion_id": "c1", "text": "works"}},
	})
	code, out = run(t, "apply", "--store", storePath, "--input", explicitPath, "--now", "2026-12-02T00:00:00Z")
	if code != 0 {
		t.Fatalf("apply explicit exit=%d out=%s", code, out)
	}

	// 3. Any other intake_source is refused as intake-source-reserved.
	reservedPath := writeApplyRecordFile(t, dir, "reserved", map[string]any{
		"item_id":       "item-cli-reserved",
		"title":         "CLI reserved",
		"state":         "in-queue",
		"intake_source": item.IntakeSourceRequest,
		"criteria":      []map[string]any{{"criterion_id": "c1", "text": "works"}},
	})
	code, out = run(t, "apply", "--store", storePath, "--input", reservedPath, "--now", "2026-12-02T00:00:00Z")
	if code == 0 {
		t.Fatalf("expected refusal for reserved intake_source, got exit 0: %s", out)
	}
	var rejEnv record.Envelope
	if err := json.Unmarshal(out, &rejEnv); err != nil {
		t.Fatalf("decode rejection: %v (%s)", err, out)
	}
	var rej struct {
		Rule string `json:"rule"`
	}
	if err := json.Unmarshal(rejEnv.Payload, &rej); err != nil {
		t.Fatalf("decode rejection payload: %v", err)
	}
	if rej.Rule != "intake-source-reserved" {
		t.Fatalf("rule=%q want intake-source-reserved", rej.Rule)
	}

	// 4. Existing non-apply item updated via CLI apply with omitted intake_source keeps its stored source.
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("CLI update test.\n"),
			Title:       "CLI request",
			Paths:       []string{"tools/tillr-item/"},
			Destination: item.Destination{To: "last"},
			At:          time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
			By:          "owner",
			Via:         "cli",
			FiledBy:     "owner",
		})
		return err
	}); err != nil {
		s.Close()
		t.Fatalf("FileRequest: %v", err)
	}
	var reqID string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id FROM items WHERE intake_source = 'request' LIMIT 1`).Scan(&reqID)
	}); err != nil {
		s.Close()
		t.Fatalf("find request item: %v", err)
	}
	s.Close()

	updateReqOmitted := writeApplyRecordFile(t, dir, "update-req-omitted", map[string]any{
		"item_id":  reqID,
		"title":    "CLI request updated",
		"state":    "in-queue",
		"criteria": []map[string]any{{"criterion_id": "c1", "text": "works"}},
	})
	code, out = run(t, "apply", "--store", storePath, "--input", updateReqOmitted, "--now", "2026-12-02T00:01:00Z")
	if code != 0 {
		t.Fatalf("apply update omitted exit=%d out=%s", code, out)
	}

	// 5. Updating the request item with explicit intake_source="apply" is refused as intake-source-immutable.
	updateReqApply := writeApplyRecordFile(t, dir, "update-req-apply", map[string]any{
		"item_id":       reqID,
		"title":         "CLI request changed",
		"state":         "in-queue",
		"intake_source": item.IntakeSourceApply,
		"criteria":      []map[string]any{{"criterion_id": "c1", "text": "works"}},
	})
	code, out = run(t, "apply", "--store", storePath, "--input", updateReqApply, "--now", "2026-12-02T00:02:00Z")
	if code == 0 {
		t.Fatalf("expected intake-source-immutable, got exit 0: %s", out)
	}
	if err := json.Unmarshal(out, &rejEnv); err != nil {
		t.Fatalf("decode immutable rejection: %v (%s)", err, out)
	}
	if err := json.Unmarshal(rejEnv.Payload, &rej); err != nil {
		t.Fatalf("decode immutable payload: %v", err)
	}
	if rej.Rule != "intake-source-immutable" {
		t.Fatalf("rule=%q want intake-source-immutable", rej.Rule)
	}

	// Verify stored values.
	s, err = store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		for id, want := range map[string]string{
			"item-cli-omitted":  item.IntakeSourceApply,
			"item-cli-explicit": item.IntakeSourceApply,
			reqID:               item.IntakeSourceRequest,
		} {
			var got string
			if err := r.QueryRow(`SELECT intake_source FROM items WHERE item_id = ?`, id).Scan(&got); err != nil {
				t.Fatalf("read %s: %v", id, err)
			}
			if got != want {
				t.Errorf("%s intake_source=%q want %q", id, got, want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
