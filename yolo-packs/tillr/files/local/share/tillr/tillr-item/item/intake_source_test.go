package item_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

func openIntakeTestStore(t *testing.T) *store.Store {
	t.Helper()
	return openTemplateStore(t, filepath.Join(t.TempDir(), "store.db"))
}

func readStoredIntakeSource(t *testing.T, s *store.Store, itemID string) string {
	t.Helper()
	var got string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT intake_source FROM items WHERE item_id = ?`, itemID).Scan(&got)
	}); err != nil {
		t.Fatalf("read intake_source for %s: %v", itemID, err)
	}
	return got
}

func applyTestItem(t *testing.T, s *store.Store, payload map[string]any, receipt item.MoveReceipt) error {
	t.Helper()
	ctx := context.Background()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	env := record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          item.RecordKind,
		ID:            "rec-" + payload["item_id"].(string),
		Producer:      record.Producer{System: record.System, Utility: item.Utility, Version: item.Version},
		CreatedAt:     time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
		Payload:       raw,
	}
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.ApplyWithReceipt(ctx, tx, env, receipt)
		return err
	})
}

func TestIntakeSourceSchemaClosedSet(t *testing.T) {
	want := []string{
		item.IntakeSourceSyncDesign,
		item.IntakeSourceSyncPlan,
		item.IntakeSourceSyncBlock,
		item.IntakeSourceIdea,
		item.IntakeSourceComment,
		item.IntakeSourceRequest,
		item.IntakeSourceDocTriage,
		item.IntakeSourceSplit,
		item.IntakeSourceGenerated,
		item.IntakeSourceApply,
		item.IntakeSourceAlertTriage,
	}
	got := item.IntakeSources()
	if len(got) != len(want) {
		t.Fatalf("IntakeSources len=%d want %d", len(got), len(want))
	}
	for i, v := range want {
		if got[i] != v {
			t.Fatalf("IntakeSources[%d]=%q want %q", i, got[i], v)
		}
		if !item.ValidIntakeSource(v) {
			t.Fatalf("ValidIntakeSource(%q)=false", v)
		}
	}
	for _, bad := range []string{"", "unknown", "manual", "sync"} {
		if item.ValidIntakeSource(bad) {
			t.Fatalf("ValidIntakeSource(%q)=true", bad)
		}
	}
}

func TestIntakeSourceApplyImmutability(t *testing.T) {
	s := openIntakeTestStore(t)
	base := map[string]any{
		"item_id":       "item-imm-1",
		"title":         "Immutable source",
		"state":         "in-queue",
		"intake_source": item.IntakeSourceRequest,
		"criteria":      []map[string]any{{"criterion_id": "c1", "text": "works"}},
	}
	if err := applyTestItem(t, s, base, item.MoveReceipt{}); err != nil {
		t.Fatalf("initial apply: %v", err)
	}
	if got := readStoredIntakeSource(t, s, "item-imm-1"); got != item.IntakeSourceRequest {
		t.Fatalf("stored intake_source=%q want %q", got, item.IntakeSourceRequest)
	}

	// Omitting intake_source on update leaves stored value unchanged.
	updateOmitted := map[string]any{
		"item_id":  "item-imm-1",
		"title":    "Immutable source updated",
		"state":    "in-queue",
		"criteria": []map[string]any{{"criterion_id": "c1", "text": "works"}},
	}
	if err := applyTestItem(t, s, updateOmitted, item.MoveReceipt{IntakeSource: item.IntakeSourceApply}); err != nil {
		t.Fatalf("update omitted: %v", err)
	}
	if got := readStoredIntakeSource(t, s, "item-imm-1"); got != item.IntakeSourceRequest {
		t.Fatalf("after omitted update intake_source=%q want %q", got, item.IntakeSourceRequest)
	}

	// Naming the same value succeeds.
	updateSame := map[string]any{
		"item_id":       "item-imm-1",
		"title":         "Immutable source same",
		"state":         "in-queue",
		"intake_source": item.IntakeSourceRequest,
		"criteria":      []map[string]any{{"criterion_id": "c1", "text": "works"}},
	}
	if err := applyTestItem(t, s, updateSame, item.MoveReceipt{}); err != nil {
		t.Fatalf("update same: %v", err)
	}

	// Naming a different value is refused as intake-source-immutable.
	updateDiff := map[string]any{
		"item_id":       "item-imm-1",
		"title":         "Immutable source changed",
		"state":         "in-queue",
		"intake_source": item.IntakeSourceIdea,
		"criteria":      []map[string]any{{"criterion_id": "c1", "text": "works"}},
	}
	err := applyTestItem(t, s, updateDiff, item.MoveReceipt{})
	rej, ok := item.RejectionOf(err)
	if !ok || rej.Rule != "intake-source-immutable" {
		t.Fatalf("update diff err=%v want intake-source-immutable", err)
	}
	if got := readStoredIntakeSource(t, s, "item-imm-1"); got != item.IntakeSourceRequest {
		t.Fatalf("after rejected update intake_source=%q want %q", got, item.IntakeSourceRequest)
	}

	// Invalid value is refused.
	bad := map[string]any{
		"item_id":       "item-imm-bad",
		"title":         "Bad source",
		"state":         "in-queue",
		"intake_source": "bogus-door",
		"criteria":      []map[string]any{{"criterion_id": "c1", "text": "works"}},
	}
	err = applyTestItem(t, s, bad, item.MoveReceipt{})
	rej, ok = item.RejectionOf(err)
	if !ok || rej.Rule != "invalid-intake-source" {
		t.Fatalf("invalid intake_source err=%v want invalid-intake-source", err)
	}
}

func TestIntakeSourceCreationStampingAcrossDoors(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	t.Run("request_and_split", func(t *testing.T) {
		s := openIntakeTestStore(t)
		var reqID string
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			env, err := item.FileRequest(ctx, tx, item.RequestFiling{
				Words:       []byte("Add a helper for intake_source.\n"),
				Title:       "Add helper",
				Paths:       []string{"tools/tillr-item/"},
				Destination: item.Destination{To: "last"},
				At:          at,
				By:          "owner",
				Via:         "cli",
				FiledBy:     "owner",
			})
			if err != nil {
				return err
			}
			var out struct {
				ItemID string `json:"item_id"`
			}
			if err := json.Unmarshal(env.Payload, &out); err != nil {
				return err
			}
			reqID = out.ItemID
			return nil
		}); err != nil {
			t.Fatalf("FileRequest: %v", err)
		}
		if got := readStoredIntakeSource(t, s, reqID); got != item.IntakeSourceRequest {
			t.Fatalf("request intake_source=%q want %q", got, item.IntakeSourceRequest)
		}

		var partIDs map[string]string
		reqTrue := true
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			partIDs, err = item.FileSplit(ctx, tx, reqID, item.SplitStatement{
				Parts: []item.SplitPart{
					{
						Label:    "part-a",
						Title:    "Part A",
						Share:    "Do part A",
						Takes:    "nothing",
						Required: &reqTrue,
						Criteria: []string{"part A works"},
					},
					{
						Label:    "part-b",
						Title:    "Part B",
						Share:    "Do part B",
						Takes:    "nothing",
						Required: &reqTrue,
						Criteria: []string{"part B works"},
					},
				},
			}, at.Add(time.Minute))
			return err
		}); err != nil {
			t.Fatalf("FileSplit: %v", err)
		}
		partID := partIDs["part-a"]
		if got := readStoredIntakeSource(t, s, partID); got != item.IntakeSourceSplit {
			t.Fatalf("split part intake_source=%q want %q", got, item.IntakeSourceSplit)
		}
	})

	t.Run("idea", func(t *testing.T) {
		s := openIntakeTestStore(t)
		root := t.TempDir()
		words := []byte("Remember to add intake_source.\n")
		sum := sha256.Sum256(words)
		hash := hex.EncodeToString(sum[:])
		var ideaID string
		intakeCfg := settings.Intake{Dir: "docs/ideas", Paths: []string{"docs/design/"}}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			env, err := item.Idea(ctx, tx, words, hash, filepath.Join(root, "docs/ideas"), intakeCfg, item.Destination{To: "last"}, at, "owner", "cli")
			if err != nil {
				return err
			}
			var out struct {
				ItemID string `json:"item_id"`
			}
			if err := json.Unmarshal(env.Payload, &out); err != nil {
				return err
			}
			ideaID = out.ItemID
			return nil
		}); err != nil {
			t.Fatalf("Idea: %v", err)
		}
		if got := readStoredIntakeSource(t, s, ideaID); got != item.IntakeSourceIdea {
			t.Fatalf("idea intake_source=%q want %q", got, item.IntakeSourceIdea)
		}
	})

	t.Run("doc_triage", func(t *testing.T) {
		s := openIntakeTestStore(t)
		root := t.TempDir()
		docPath := filepath.Join(root, "docs/design/sample.md")
		if err := os.MkdirAll(filepath.Dir(docPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(docPath, []byte("# Sample\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var triageID string
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			env, err := item.DocTriage(ctx, tx, item.DocTriageRequest{
				Root:        root,
				Title:       "Triage sample",
				Docs:        []string{"docs/design/sample.md"},
				Destination: item.Destination{To: "last"},
				At:          at,
				By:          "owner",
				Via:         "cli",
			})
			if err != nil {
				return err
			}
			var out struct {
				ItemID string `json:"item_id"`
			}
			if err := json.Unmarshal(env.Payload, &out); err != nil {
				return err
			}
			triageID = out.ItemID
			return nil
		}); err != nil {
			t.Fatalf("DocTriage: %v", err)
		}
		if got := readStoredIntakeSource(t, s, triageID); got != item.IntakeSourceDocTriage {
			t.Fatalf("doc-triage intake_source=%q want %q", got, item.IntakeSourceDocTriage)
		}
	})

	t.Run("comment", func(t *testing.T) {
		s := openIntakeTestStore(t)
		root := t.TempDir()
		docPath := filepath.Join(root, "docs/design/sample.md")
		if err := os.MkdirAll(filepath.Dir(docPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(docPath, []byte("---\ntitle: Sample\n---\n\n# Sample\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var commentID string
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			commentID, err = item.TakeComments(ctx, tx, root, "docs/design/sample.md", []item.ReviewComment{
				{ID: "c-1", Comment: "Clarify this", CreatedAt: float64(at.UnixMilli())},
			}, at)
			return err
		}); err != nil {
			t.Fatalf("TakeComments: %v", err)
		}
		if got := readStoredIntakeSource(t, s, commentID); got != item.IntakeSourceComment {
			t.Fatalf("comment intake_source=%q want %q", got, item.IntakeSourceComment)
		}
	})

	t.Run("sync_design_landing", func(t *testing.T) {
		s := openIntakeTestStore(t)
		root := t.TempDir()
		content := []byte("---\ntitle: Alpha\nstatus: in-review\nstage: DESIGN\n---\n\n# Alpha\n")
		var rep item.SyncReport
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			rep, err = item.SyncDesignLanding(ctx, tx, item.SyncDesignLandingInput{
				Root:       root,
				DocPath:    "docs/design/alpha.md",
				DocContent: content,
				At:         at,
				Index: func() *vantage.VantageIndex {
					idx := vantage.ParseIndex([]byte(`{"index":{"config":{"stages":{"DESIGN":"open"}},"documents":[{"path":"docs/design/alpha.md","status":"in-review","stage":"DESIGN","questions":[]}]}}`), "test")
					return &idx
				}(),
			})
			return err
		}); err != nil {
			t.Fatalf("SyncDesignLanding: %v", err)
		}
		if len(rep.Created) != 1 {
			t.Fatalf("created=%v want 1 item", rep.Created)
		}
		if got := readStoredIntakeSource(t, s, rep.Created[0]); got != item.IntakeSourceSyncDesign {
			t.Fatalf("sync-design intake_source=%q want %q", got, item.IntakeSourceSyncDesign)
		}
	})

	t.Run("sync_plan_and_sync_block", func(t *testing.T) {
		s := openIntakeTestStore(t)
		idx := vantage.ParseIndex([]byte(`{"index":{"config":{"stages":{"DESIGN":"open","DECIDED":"ready"}},"documents":[{"path":"docs/design/beta.md","status":"accepted","stage":"DECIDED","questions":[]},{"path":"docs/design/beta-plan.md","status":"accepted","stage":"DECIDED","questions":[]},{"path":"docs/design/gamma.md","status":"accepted","stage":"DECIDED","questions":[]}]}}`), "test")
		docs := []item.SyncDocument{
			{Path: "docs/roadmap.md", Content: []byte("# Roadmap\n\n1. [Beta](design/beta.md)\n2. [Gamma](design/gamma.md)\n")},
			{Path: "docs/design/beta.md", Content: []byte("---\ntitle: Beta\nstatus: accepted\nstage: DECIDED\n---\n\n# Beta\n")},
			{Path: "docs/design/gamma.md", Content: []byte("---\ntitle: Gamma\nstatus: accepted\nstage: DECIDED\n---\n\n# Gamma\n")},
			{Path: "docs/design/beta-plan.md", Content: []byte("---\ntitle: Beta Plan\nstatus: accepted\nstage: DECIDED\nplanning-actions: none\ndepends-on:\n  - beta.md\n---\n\n# Beta Plan\n\n## Tasks\n\n### Task b1: Do beta\n\n- **Seat:** build\n- **After:** none\n- **Waits on questions:** none\n- **Criteria:**\n  - **c1:** Beta works.\n")},
			{Path: "docs/design/legacy-block.md", Content: []byte("# Legacy\n\n<!-- tillr: item id=\"item-legacy-blk\" paths=\"tools/tillr-item/\" -->\n\n- **c1:** works\n")},
		}
		var rep item.SyncReport
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			rep, err = item.Sync(ctx, tx.Reader(), tx, item.SyncInput{
				Documents: docs,
				At:        at,
				Index:     &idx,
			})
			return err
		}); err != nil {
			t.Fatalf("Sync: %v", err)
		}
		if len(rep.Findings) > 0 {
			t.Fatalf("Sync findings=%+v created=%v", rep.Findings, rep.Created)
		}
		if got := readStoredIntakeSource(t, s, "item-design-design-gamma"); got != item.IntakeSourceSyncDesign {
			t.Fatalf("sync-design intake_source=%q want %q", got, item.IntakeSourceSyncDesign)
		}
		if got := readStoredIntakeSource(t, s, "item-beta-b1"); got != item.IntakeSourceSyncPlan {
			t.Fatalf("sync-plan intake_source=%q want %q", got, item.IntakeSourceSyncPlan)
		}
		if got := readStoredIntakeSource(t, s, "item-legacy-blk"); got != item.IntakeSourceSyncBlock {
			t.Fatalf("sync-block intake_source=%q want %q", got, item.IntakeSourceSyncBlock)
		}
	})
}

func TestIntakeSourceBackfillPrecedence(t *testing.T) {
	s := openIntakeTestStore(t)
	ctx := context.Background()

	insertBare := func(id, bodyRef, workflow string) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(
				`INSERT INTO items (item_id, title, body_ref, state, workflow, updated_at) VALUES (?, ?, ?, 'in-queue', ?, 1000)`,
				id, id, bodyRef, workflow,
			)
			return err
		}); err != nil {
			t.Fatalf("insert bare %s: %v", id, err)
		}
	}

	// 1. comment (even if request_words also exists)
	commentID := "item-comments-sample-1"
	insertBare(commentID, "", "")
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO request_words(item_id, words_hash, words, input_hash, filed_by) VALUES (?, 'h1', 'w', 'i1', 'owner')`, commentID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 2. idea (even if request_words also exists)
	ideaID := "item-legacy-idea"
	insertBare(ideaID, "", "")
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO idea_intake(item_id, words_hash, words_size, words_path, intake_path) VALUES (?, 'ih1', 1, 'w', 'i')`, ideaID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO request_words(item_id, words_hash, words, input_hash, filed_by) VALUES (?, 'h2', 'w', 'i2', 'owner')`, ideaID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 3. split before request (split part also has request_words row)
	parentID := "item-parent-split"
	insertBare(parentID, "", "")
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO request_words(item_id, words_hash, words, input_hash, filed_by) VALUES (?, 'ph1', 'parent words', 'pi1', 'owner')`, parentID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var realSplitPartID string
	reqTrue := true
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		parts, err := item.FileSplit(ctx, tx, parentID, item.SplitStatement{
			Parts: []item.SplitPart{
				{
					Label:    "a",
					Title:    "Part A",
					Share:    "Do A",
					Takes:    "nothing",
					Required: &reqTrue,
					Criteria: []string{"done"},
				},
				{
					Label:    "b",
					Title:    "Part B",
					Share:    "Do B",
					Takes:    "nothing",
					Required: &reqTrue,
					Criteria: []string{"done"},
				},
			},
		}, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC))
		if err != nil {
			return err
		}
		realSplitPartID = parts["a"]
		_, err = tx.Exec(`UPDATE items SET intake_source = '' WHERE item_id = ?`, realSplitPartID)
		return err
	}); err != nil {
		t.Fatalf("setup split part: %v", err)
	}

	// 4. request (even if doc-triage workflow is set)
	requestID := "item-legacy-request"
	insertBare(requestID, "", item.DocTriageWorkflow)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO request_words(item_id, words_hash, words, input_hash, filed_by) VALUES (?, 'h4', 'w', 'i4', 'owner')`, requestID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 5. doc-triage (even if id starts with item-design-)
	triageID := "item-design-triage-looks-like-design"
	insertBare(triageID, "", item.DocTriageWorkflow)

	// 6. sync-design
	designID := "item-design-alpha"
	insertBare(designID, "", "")

	// 7. generated (covers loop prefixes & disabled repair, even with plan body_ref)
	genID := "fixer-main-abc123"
	insertBare(genID, "docs/design/foo-plan.md#task", "")
	disabledID := "repair-disabled-abc123"
	insertBare(disabledID, "", "")

	// 8. sync-plan
	planID := "item-plan-task-1"
	insertBare(planID, "docs/design/alpha-plan.md#task-1", "")

	// 9. sync-block (via item.add filed_by="sync")
	blockID := "item-block-1"
	if err := applyTestItem(t, s, map[string]any{
		"item_id":  blockID,
		"title":    "Block item",
		"body_ref": "docs/design/alpha.md#item-block-1",
		"state":    "in-queue",
		"criteria": []map[string]any{{"criterion_id": "c1", "text": "done"}},
	}, item.MoveReceipt{FiledBy: item.SyncFiler}); err != nil {
		t.Fatalf("insert sync-block: %v", err)
	}

	// 10. apply (fallback)
	applyID := "item-legacy-apply"
	insertBare(applyID, "", "")

	// Stored non-empty intake_source is returned directly without backfill.
	storedID := "item-comments-explicit-request"
	if err := applyTestItem(t, s, map[string]any{
		"item_id":       storedID,
		"title":         "Stored",
		"state":         "in-queue",
		"intake_source": item.IntakeSourceRequest,
		"criteria":      []map[string]any{{"criterion_id": "c1", "text": "done"}},
	}, item.MoveReceipt{}); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		id   string
		want string
	}{
		{commentID, item.IntakeSourceComment},
		{ideaID, item.IntakeSourceIdea},
		{realSplitPartID, item.IntakeSourceSplit},
		{requestID, item.IntakeSourceRequest},
		{triageID, item.IntakeSourceDocTriage},
		{designID, item.IntakeSourceSyncDesign},
		{genID, item.IntakeSourceGenerated},
		{disabledID, item.IntakeSourceGenerated},
		{planID, item.IntakeSourceSyncPlan},
		{blockID, item.IntakeSourceSyncBlock},
		{applyID, item.IntakeSourceApply},
		{storedID, item.IntakeSourceRequest},
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		for _, tc := range cases {
			got, err := item.ResolveIntakeSource(r, tc.id)
			if err != nil {
				t.Fatalf("ResolveIntakeSource(%s): %v", tc.id, err)
			}
			if got != tc.want {
				t.Errorf("ResolveIntakeSource(%s)=%q want %q", tc.id, got, tc.want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestIntakeSourceCharterAllowlist(t *testing.T) {
	ctx := context.Background()
	s := openIntakeTestStore(t)

	// 1. A charter that lists intake_sources without "apply" rejects creating a new item with it.
	restricted, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	restricted.IntakeSources = []string{item.IntakeSourceRequest, item.IntakeSourceIdea}
	raw, err := json.Marshal(restricted)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(ctx, s, raw); err != nil {
		t.Fatal(err)
	}
	err = applyTestItem(t, s, map[string]any{
		"item_id":       "item-allow-1",
		"title":         "Apply blocked",
		"state":         "in-queue",
		"intake_source": item.IntakeSourceApply,
		"criteria":      []map[string]any{{"criterion_id": "c1", "text": "done"}},
	}, item.MoveReceipt{})
	rej, ok := item.RejectionOf(err)
	if !ok || rej.Rule != "intake-source-not-allowed" {
		t.Fatalf("expected intake-source-not-allowed rejection, got %v", err)
	}
	if !strings.Contains(err.Error(), "tillr item request") || !strings.Contains(err.Error(), "tillr item idea") {
		t.Fatalf("expected accepted commands in error, got %v", err)
	}

	// 2. Existing row with intake_source "apply" remains updatable under the restricted charter.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at, intake_source) VALUES ('item-legacy-apply-row', 'Legacy', 'in-queue', 0, 'apply')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := applyTestItem(t, s, map[string]any{
		"item_id":  "item-legacy-apply-row",
		"title":    "Updated legacy",
		"state":    "in-queue",
		"criteria": []map[string]any{{"criterion_id": "c1", "text": "done"}},
	}, item.MoveReceipt{IntakeSource: item.IntakeSourceApply}); err != nil {
		t.Fatalf("updating existing apply row failed: %v", err)
	}
	if got := readStoredIntakeSource(t, s, "item-legacy-apply-row"); got != item.IntakeSourceApply {
		t.Fatalf("stored intake_source=%q want %q", got, item.IntakeSourceApply)
	}

	// 3. Charter omitting intake_sources allows creating an item with intake_source "apply".
	d, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	d.IntakeSources = nil
	raw, err = json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(ctx, s, raw); err != nil {
		t.Fatal(err)
	}
	if err := applyTestItem(t, s, map[string]any{
		"item_id":       "item-allow-2",
		"title":         "Apply allowed",
		"state":         "in-queue",
		"intake_source": item.IntakeSourceApply,
		"criteria":      []map[string]any{{"criterion_id": "c1", "text": "done"}},
	}, item.MoveReceipt{}); err != nil {
		t.Fatalf("apply with omitted intake_sources failed: %v", err)
	}
	if got := readStoredIntakeSource(t, s, "item-allow-2"); got != item.IntakeSourceApply {
		t.Fatalf("stored intake_source=%q want %q", got, item.IntakeSourceApply)
	}
}
