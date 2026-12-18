package main_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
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
	allowApplyInCharterIfUnset(t, storePath)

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

func TestShowIntakeSourceStampedAndBackfilled(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	storePath := filepath.Join(root, ".tillr", "state.db")

	// 1. Stamped request item.
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	var reqID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Show intake_source on item.\n"),
			Title:       "Stamped request",
			Paths:       []string{"tools/tillr-item/"},
			Destination: item.Destination{To: "last"},
			At:          time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
			By:          "owner",
			Via:         "cli",
			FiledBy:     "owner",
		})
		if err != nil {
			return err
		}
		var p struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return err
		}
		reqID = p.ItemID
		return nil
	}); err != nil {
		s.Close()
		t.Fatalf("FileRequest: %v", err)
	}
	s.Close()

	// 2. Stamped apply item via CLI.
	allowApplyInCharterIfUnset(t, storePath)
	applyFile := writeApplyRecordFile(t, root, "apply.json", map[string]any{
		"item_id":  "item-cli-stamped",
		"title":    "Stamped apply",
		"state":    "in-queue",
		"criteria": []map[string]any{{"criterion_id": "c1", "text": "works"}},
	})
	code, out := run(t, "apply", "--store", storePath, "--input", applyFile, "--now", "2026-12-02T00:01:00Z")
	if code != 0 {
		t.Fatalf("apply failed (%d): %s", code, out)
	}

	// 3. Legacy empty intake_source rows (backfilled by ResolveIntakeSource).
	s, err = store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at, intake_source) VALUES ('item-design-legacy', 'Legacy design', 'in-queue', 0, '')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at, intake_source) VALUES ('item-bare-legacy', 'Legacy bare', 'in-queue', 0, '')`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	for _, tc := range []struct {
		id         string
		wantSource string
		wantWords  string
	}{
		{reqID, item.IntakeSourceRequest, "Door: Request (request)"},
		{"item-cli-stamped", item.IntakeSourceApply, "Door: Structured record (apply)"},
		{"item-design-legacy", item.IntakeSourceSyncDesign, "Door: Roadmap design sync (sync-design)"},
		{"item-bare-legacy", item.IntakeSourceApply, "Door: Structured record (apply)"},
	} {
		// Structured JSON record.
		code, out := run(t, "show", "--store", storePath, "--item", tc.id)
		if code != 0 {
			t.Fatalf("show %s failed (%d): %s", tc.id, code, out)
		}
		var env struct {
			Payload struct {
				IntakeSource string `json:"intake_source"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(out, &env); err != nil {
			t.Fatalf("decode show %s: %v (%s)", tc.id, err, out)
		}
		if env.Payload.IntakeSource != tc.wantSource {
			t.Errorf("show %s JSON intake_source=%q want %q", tc.id, env.Payload.IntakeSource, tc.wantSource)
		}

		// Human-readable --text output.
		code, textOut := run(t, "show", "--store", storePath, "--item", tc.id, "--text")
		if code != 0 {
			t.Fatalf("show --text %s failed (%d): %s", tc.id, code, textOut)
		}
		if !strings.Contains(string(textOut), tc.wantWords) {
			t.Errorf("show --text %s missing %q in:\n%s", tc.id, tc.wantWords, textOut)
		}
	}
}

// setIntakeSources stores the git-lean charter with the given intake_sources allowlist.
func setIntakeSources(t *testing.T, db string, sources []string) {
	t.Helper()
	ctx := context.Background()
	d, err := definition.GitLean()
	if err != nil {
		t.Fatalf("GitLean: %v", err)
	}
	d.IntakeSources = sources
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatalf("marshal charter: %v", err)
	}
	s, err := store.Open(ctx, db, true)
	if err != nil {
		t.Fatalf("open store for charter: %v", err)
	}
	defer s.Close()
	if _, err := definition.Set(ctx, s, raw); err != nil {
		t.Fatalf("set charter: %v", err)
	}
}

func TestApplyFaceCharterIntakeSourcesAllowlist(t *testing.T) {
	dir := scratch(t, "apply-charter-allowlist")
	storePath := filepath.Join(dir, "state.db")

	// 1. A charter whose intake_sources omit "apply" refuses creating a new item via bare CLI apply.
	var doors []string
	for _, src := range item.IntakeSources() {
		if src != item.IntakeSourceApply {
			doors = append(doors, src)
		}
	}
	setIntakeSources(t, storePath, doors)
	newPath := writeApplyRecordFile(t, dir, "new-apply", map[string]any{
		"item_id":  "item-cli-blocked",
		"title":    "Blocked bare apply",
		"state":    "in-queue",
		"criteria": []map[string]any{{"criterion_id": "c1", "text": "works"}},
	})
	code, out := run(t, "apply", "--store", storePath, "--input", newPath, "--now", "2026-12-02T00:00:00Z")
	if code == 0 {
		t.Fatalf("expected refusal on default charter, got exit 0: %s", out)
	}
	var rejEnv record.Envelope
	if err := json.Unmarshal(out, &rejEnv); err != nil {
		t.Fatalf("decode rejection: %v (%s)", err, out)
	}
	var rej struct {
		Rule   string `json:"rule"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(rejEnv.Payload, &rej); err != nil {
		t.Fatalf("decode rejection payload: %v", err)
	}
	if rej.Rule != "intake-source-not-allowed" {
		t.Fatalf("rule=%q want intake-source-not-allowed", rej.Rule)
	}
	for _, cmd := range []string{"tillr item sync", "tillr item idea", "tillr item comments take", "tillr item request", "tillr item doc-triage"} {
		if !strings.Contains(rej.Reason, cmd) {
			t.Errorf("rejection reason %q does not name accepted command %q", rej.Reason, cmd)
		}
	}

	// 2. Existing row (even with intake_source "apply") remains updatable under default charter.
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at, intake_source) VALUES ('item-existing-apply', 'Legacy apply row', 'in-queue', 0, 'apply')`)
		return err
	}); err != nil {
		s.Close()
		t.Fatalf("insert legacy row: %v", err)
	}
	s.Close()

	updatePath := writeApplyRecordFile(t, dir, "update-apply", map[string]any{
		"item_id":  "item-existing-apply",
		"title":    "Updated legacy apply row",
		"state":    "in-queue",
		"criteria": []map[string]any{{"criterion_id": "c1", "text": "works"}},
	})
	code, out = run(t, "apply", "--store", storePath, "--input", updatePath, "--now", "2026-12-02T00:01:00Z")
	if code != 0 {
		t.Fatalf("updating existing apply row failed (%d): %s", code, out)
	}

	// 3. Charter omitting intake_sources accepts bare CLI apply.
	setIntakeSources(t, storePath, nil)
	code, out = run(t, "apply", "--store", storePath, "--input", newPath, "--now", "2026-12-02T00:02:00Z")
	if code != 0 {
		t.Fatalf("apply with omitted intake_sources failed (%d): %s", code, out)
	}
}
