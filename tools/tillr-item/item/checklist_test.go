package item_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func writeChecklistFile(t *testing.T, root, name, body string) string {
	t.Helper()
	dir := filepath.Join(root, "config", "tillr", "checklists")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name+".json")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func assertRejectionCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected rejection %q, got nil", want)
	}
	rej, ok := item.RejectionOf(err)
	if !ok {
		t.Fatalf("expected rejection %q, got non-rejection %T: %v", want, err, err)
	}
	if rej.Rule != want {
		t.Fatalf("rejection rule = %q, want %q (err=%v)", rej.Rule, want, err)
	}
}

func TestChecklistValidationAndCriteriaBudget(t *testing.T) {
	ctx := context.Background()
	root := requestRoot(t)

	// 1. checklist-name rejections: invalid slugs and symlink escape.
	for _, bad := range []string{"../escape", "BadUpper", "foo.json", "has space", "", "0starts-digit"} {
		_, err := item.ReadChecklists(root, []string{bad})
		assertRejectionCode(t, err, "checklist-name")
	}

	outside := filepath.Join(scratch(t), "outside.json")
	if err := os.WriteFile(outside, []byte(`{"checklist":"symlink-escape","version":1,"steps":[{"text":"Outside step"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	clDir := filepath.Join(root, "config", "tillr", "checklists")
	if err := os.MkdirAll(clDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(clDir, "symlink-escape.json")); err != nil {
		t.Fatal(err)
	}
	_, err := item.ReadChecklists(root, []string{"symlink-escape"})
	assertRejectionCode(t, err, "checklist-name")

	// 2. checklist-invalid and owner-criterion-untyped rejections.
	invalidCases := []struct {
		name string
		body string
		code string
	}{
		{"unknown-key", `{"checklist":"unknown-key","version":1,"extra":true,"steps":[{"text":"Step 1"}]}`, "checklist-invalid"},
		{"dup-key", `{"checklist":"dup-key","version":1,"version":1,"steps":[{"text":"Step 1"}]}`, "checklist-invalid"},
		{"name-mismatch", `{"checklist":"other-name","version":1,"steps":[{"text":"Step 1"}]}`, "checklist-invalid"},
		{"bad-version", `{"checklist":"bad-version","version":2,"steps":[{"text":"Step 1"}]}`, "checklist-invalid"},
		{"zero-steps", `{"checklist":"zero-steps","version":1,"steps":[]}`, "checklist-invalid"},
		{"nine-steps", `{"checklist":"nine-steps","version":1,"steps":[{"text":"1"},{"text":"2"},{"text":"3"},{"text":"4"},{"text":"5"},{"text":"6"},{"text":"7"},{"text":"8"},{"text":"9"}]}`, "checklist-invalid"},
		{"multiline-text", `{"checklist":"multiline-text","version":1,"steps":[{"text":"line1\nline2"}]}`, "checklist-invalid"},
		{"braces-text", `{"checklist":"braces-text","version":1,"steps":[{"text":"bad {{placeholder}}"}]}`, "checklist-invalid"},
		{"dup-step-text", `{"checklist":"dup-step-text","version":1,"steps":[{"text":"same"},{"text":"same"}]}`, "checklist-invalid"},
		{"bad-claim", `{"checklist":"bad-claim","version":1,"steps":[{"text":"Step 1","claim_class":"bogus"}]}`, "checklist-invalid"},
		{"trailing-token", `{"checklist":"trailing-token","version":1,"steps":[{"text":"Step 1"}]} {}`, "checklist-invalid"},
		{"owner-untyped", `{"checklist":"owner-untyped","version":1,"steps":[{"text":"Owner decision recorded for X"}]}`, "owner-criterion-untyped"},
	}
	for _, tc := range invalidCases {
		writeChecklistFile(t, root, tc.name, tc.body)
		_, err := item.ReadChecklists(root, []string{tc.name})
		assertRejectionCode(t, err, tc.code)
	}

	// 3. 4 fixed + 8 checklist + 4 filer = 16 ordered c1..c16 via item.Show, plus requestInputHash drift.
	var eightSteps []string
	for i := 1; i <= 8; i++ {
		eightSteps = append(eightSteps, fmt.Sprintf(`{"id":"s%d","text":"Checklist step %d"}`, i, i))
	}
	eightBody := fmt.Sprintf(`{"checklist":"eight-steps","version":1,"steps":[%s]}`, strings.Join(eightSteps, ","))
	writeChecklistFile(t, root, "eight-steps", eightBody)

	loadedEight, err := item.ReadChecklists(root, []string{"eight-steps", "eight-steps"})
	if err != nil {
		t.Fatalf("ReadChecklists(eight-steps): %v", err)
	}
	if len(loadedEight) != 1 || len(loadedEight[0].Steps) != 8 {
		t.Fatalf("deduped loadedEight = %+v", loadedEight)
	}

	s, err := store.InitFixture(ctx, filepath.Join(scratch(t), "budget.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	env, err := fileRequest(t, s, root, item.RequestFiling{
		Words:      []byte("Build with full 16 criteria budget.\n"),
		Title:      "Full 16 budget",
		Checklists: loadedEight,
		Criteria:   []string{"Filer 1", "Filer 2", "Filer 3", "Filer 4"},
		By:         "owner",
		Via:        "cli",
	})
	if err != nil {
		t.Fatalf("FileRequest 16 budget: %v", err)
	}
	var reqRes struct {
		ItemID string `json:"item_id"`
	}
	if err := json.Unmarshal(env.Payload, &reqRes); err != nil {
		t.Fatal(err)
	}

	var shown record.Envelope
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		shown, err = item.Show(r, reqRes.ItemID, root)
		return err
	}); err != nil {
		t.Fatalf("Show: %v", err)
	}
	var showPayload struct {
		Criteria []struct {
			CriterionID string `json:"criterion_id"`
			Text        string `json:"text"`
		} `json:"criteria"`
		Checklists []item.AppliedChecklist `json:"checklists"`
	}
	if err := json.Unmarshal(shown.Payload, &showPayload); err != nil {
		t.Fatal(err)
	}
	if len(showPayload.Criteria) != 16 {
		t.Fatalf("criteria count = %d, want 16", len(showPayload.Criteria))
	}
	for i, c := range showPayload.Criteria {
		wantID := fmt.Sprintf("c%d", i+1)
		if c.CriterionID != wantID {
			t.Fatalf("criteria[%d].criterion_id = %q, want %q (numeric ordering broken)", i, c.CriterionID, wantID)
		}
	}
	if len(showPayload.Checklists) != 1 || len(showPayload.Checklists[0].CriterionIDs) != 8 {
		t.Fatalf("show checklists = %+v", showPayload.Checklists)
	}
	if showPayload.Checklists[0].CriterionIDs[7] != "c12" {
		t.Fatalf("last checklist criterion id = %q, want c12", showPayload.Checklists[0].CriterionIDs[7])
	}

	// Modifying the checklist on disk changes requestInputHash -> request-differs on identical words.
	eightBodyEdited := strings.Replace(eightBody, "Checklist step 8", "Checklist step 8 edited", 1)
	writeChecklistFile(t, root, "eight-steps", eightBodyEdited)
	loadedEdited, err := item.ReadChecklists(root, []string{"eight-steps"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = fileRequest(t, s, root, item.RequestFiling{
		Words:      []byte("Build with full 16 criteria budget.\n"),
		Title:      "Full 16 budget",
		Checklists: loadedEdited,
		Criteria:   []string{"Filer 1", "Filer 2", "Filer 3", "Filer 4"},
		By:         "owner",
		Via:        "cli",
	})
	assertRejectionCode(t, err, "request-differs")

	// 4. 5 filer criteria without checklists still rejected as too-many-criteria; 9 checklist steps rejected as too-many-criteria.
	_, err = fileRequest(t, s, root, item.RequestFiling{
		Words:    []byte("Too many filer criteria.\n"),
		Title:    "Too many filer",
		Criteria: []string{"a", "b", "c", "d", "e"},
		By:       "owner",
		Via:      "cli",
	})
	assertRejectionCode(t, err, "too-many-criteria")

	writeChecklistFile(t, root, "one-step", `{"checklist":"one-step","version":1,"steps":[{"text":"Extra 9th step"}]}`)
	loadedOne, err := item.ReadChecklists(root, []string{"one-step"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = fileRequest(t, s, root, item.RequestFiling{
		Words:      []byte("Nine checklist steps across two files.\n"),
		Title:      "Too many checklist steps",
		Checklists: append(slices.Clone(loadedEight), loadedOne...),
		By:         "owner",
		Via:        "cli",
	})
	assertRejectionCode(t, err, "too-many-criteria")

	// 5. Exact-duplicate collapsing with compatible claim_class and rejection of incomparable classes.
	writeChecklistFile(t, root, "compat-a", `{"checklist":"compat-a","version":1,"steps":[{"text":"Shared step","claim_class":"verification-only"}]}`)
	writeChecklistFile(t, root, "compat-b", `{"checklist":"compat-b","version":1,"steps":[{"text":"Shared step","claim_class":"owner-only"}]}`)
	compatLoaded, err := item.ReadChecklists(root, []string{"compat-a", "compat-b"})
	if err != nil {
		t.Fatal(err)
	}
	compatEnv, err := fileRequest(t, s, root, item.RequestFiling{
		Words:      []byte("Compatible duplicate collapse.\n"),
		Title:      "Compat collapse",
		Checklists: compatLoaded,
		Criteria:   []string{"Shared step"},
		By:         "owner",
		Via:        "cli",
	})
	if err != nil {
		t.Fatalf("compatible collapse: %v", err)
	}
	var compatRes struct {
		ItemID string `json:"item_id"`
	}
	_ = json.Unmarshal(compatEnv.Payload, &compatRes)
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		sh, err := item.Show(r, compatRes.ItemID, root)
		if err != nil {
			return err
		}
		var sp struct {
			Criteria []struct {
				CriterionID string `json:"criterion_id"`
				Text        string `json:"text"`
				ClaimClass  string `json:"claim_class"`
			} `json:"criteria"`
		}
		_ = json.Unmarshal(sh.Payload, &sp)
		if len(sp.Criteria) != 5 || sp.Criteria[4].ClaimClass != item.ClaimOwnerOnly {
			t.Fatalf("expected 5 criteria with c5 claim_class=owner-only, got %+v", sp.Criteria)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	writeChecklistFile(t, root, "incompat-a", `{"checklist":"incompat-a","version":1,"steps":[{"text":"Conflict step","claim_class":"red-gate-triage"}]}`)
	writeChecklistFile(t, root, "incompat-b", `{"checklist":"incompat-b","version":1,"steps":[{"text":"Conflict step","claim_class":"direction"}]}`)
	incompatLoaded, err := item.ReadChecklists(root, []string{"incompat-a", "incompat-b"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = fileRequest(t, s, root, item.RequestFiling{
		Words:      []byte("Incomparable claim conflict.\n"),
		Title:      "Incompat conflict",
		Checklists: incompatLoaded,
		By:         "owner",
		Via:        "cli",
	})
	assertRejectionCode(t, err, "checklist-claim-conflict")

	// 6. RecordAmendment refuses replace and move on checklist-derived criteria with criterion-checklist and allows keep (locked like c1-c4 per OQ-IC1 Option A).
	stmtMap := map[string]any{
		"reasons": []map[string]string{{"flaw": "F1", "evidence": "Words are ambiguous"}},
		"criteria": map[string]map[string]string{
			"c5":  {"action": "replace", "new_text": "Altered checklist step", "reason": "Try replacing checklist step"},
			"c6":  {"action": "keep"},
			"c7":  {"action": "keep"},
			"c8":  {"action": "keep"},
			"c9":  {"action": "keep"},
			"c10": {"action": "keep"},
			"c11": {"action": "keep"},
			"c12": {"action": "keep"},
			"c13": {"action": "keep"},
			"c14": {"action": "keep"},
			"c15": {"action": "keep"},
			"c16": {"action": "keep"},
		},
	}
	stmtBytes, _ := json.Marshal(stmtMap)
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.RecordAmendment(ctx, tx, item.AmendmentInput{
			ItemID:      reqRes.ItemID,
			DesignRunID: "run-design-1",
			Statement:   stmtBytes,
			At:          time.Date(2026, 12, 3, 10, 5, 0, 0, time.UTC),
		})
		return err
	})
	assertRejectionCode(t, err, "criterion-checklist")
	if !strings.Contains(err.Error(), "c1-c4") || !strings.Contains(err.Error(), "keep only") {
		t.Fatalf("criterion-checklist error = %q, want lock explanation referencing c1-c4 and keep only", err.Error())
	}

	// Moving a checklist-derived criterion is also refused with criterion-checklist.
	moveStmtMap := map[string]any{
		"reasons": []map[string]string{{"flaw": "F1", "evidence": "Words are ambiguous"}},
		"criteria": map[string]map[string]string{
			"c5":  {"action": "move", "followup": "f1", "reason": "Try moving checklist step"},
			"c6":  {"action": "keep"},
			"c7":  {"action": "keep"},
			"c8":  {"action": "keep"},
			"c9":  {"action": "keep"},
			"c10": {"action": "keep"},
			"c11": {"action": "keep"},
			"c12": {"action": "keep"},
			"c13": {"action": "keep"},
			"c14": {"action": "keep"},
			"c15": {"action": "keep"},
			"c16": {"action": "keep"},
		},
	}
	moveStmtBytes, _ := json.Marshal(moveStmtMap)
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.RecordAmendment(ctx, tx, item.AmendmentInput{
			ItemID:      reqRes.ItemID,
			DesignRunID: "run-design-1",
			Statement:   moveStmtBytes,
			At:          time.Date(2026, 12, 3, 10, 5, 0, 0, time.UTC),
		})
		return err
	})
	assertRejectionCode(t, err, "criterion-checklist")

	// Keeping checklist-derived criteria (c5..c12) succeeds.
	keepStmtMap := map[string]any{
		"reasons": []map[string]string{{"flaw": "F1", "evidence": "Words are ambiguous"}},
		"criteria": map[string]map[string]string{
			"c5":  {"action": "keep"},
			"c6":  {"action": "keep"},
			"c7":  {"action": "keep"},
			"c8":  {"action": "keep"},
			"c9":  {"action": "keep"},
			"c10": {"action": "keep"},
			"c11": {"action": "keep"},
			"c12": {"action": "keep"},
			"c13": {"action": "replace", "new_text": "Clarified filer 1", "reason": "Clarify filer criterion while keeping checklist steps"},
			"c14": {"action": "keep"},
			"c15": {"action": "keep"},
			"c16": {"action": "keep"},
		},
	}
	keepStmtBytes, _ := json.Marshal(keepStmtMap)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.RecordAmendment(ctx, tx, item.AmendmentInput{
			ItemID:      reqRes.ItemID,
			DesignRunID: "run-design-1",
			Statement:   keepStmtBytes,
			At:          time.Date(2026, 12, 3, 10, 5, 0, 0, time.UTC),
		})
		return err
	}); err != nil {
		t.Fatalf("RecordAmendment keeping checklist criteria: %v", err)
	}

	// 7. SortCriteria natural c<N> ordering places c1..c16 in numeric order and non-c<N> lexically after.
	ids := []string{"c10", "trunk-green", "c2", "c16", "c1", "alpha"}
	item.SortCriteria(ids, func(s string) string { return s })
	wantOrder := []string{"c1", "c2", "c10", "c16", "alpha", "trunk-green"}
	if !slices.Equal(ids, wantOrder) {
		t.Fatalf("SortCriteria = %v, want %v", ids, wantOrder)
	}

	// 8. ApplyWithReceipt supports initial "checklists" and refuses changing checklists on update.
	applyPayload, _ := json.Marshal(map[string]any{
		"item_id":       "item-apply-checklist",
		"title":         "Apply checklist item",
		"state":         "in-queue",
		"seat":          "build",
		"workflow":      "single-worker@v1",
		"allowed_paths": []string{},
		"blocked_by":    []string{},
		"criteria":      []any{},
		"checklists":    []string{"one-step"},
	})
	applyEnv := record.Envelope{
		Kind:      item.RecordKind,
		ID:        "item-apply-checklist",
		CreatedAt: time.Date(2026, 12, 3, 10, 10, 0, 0, time.UTC),
		Payload:   applyPayload,
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.ApplyWithReceipt(ctx, tx, applyEnv, item.MoveReceipt{
			Checklists: loadedOne,
		})
		return err
	}); err != nil {
		t.Fatalf("ApplyWithReceipt with checklists: %v", err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		sh, err := item.Show(r, "item-apply-checklist", root)
		if err != nil {
			return err
		}
		var sp struct {
			Criteria []struct {
				CriterionID string `json:"criterion_id"`
				Text        string `json:"text"`
			} `json:"criteria"`
			Checklists []item.AppliedChecklist `json:"checklists"`
		}
		_ = json.Unmarshal(sh.Payload, &sp)
		if len(sp.Criteria) != 1 || sp.Criteria[0].Text != "Extra 9th step" || len(sp.Checklists) != 1 {
			t.Fatalf("applied checklist show = %+v", sp)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Updating existing item with different checklist is refused as checklist-immutable.
	applyUpdatePayload, _ := json.Marshal(map[string]any{
		"item_id":       "item-apply-checklist",
		"title":         "Apply checklist item",
		"state":         "in-queue",
		"seat":          "build",
		"workflow":      "single-worker@v1",
		"allowed_paths": []string{},
		"blocked_by":    []string{},
		"criteria":      []map[string]string{{"criterion_id": "c1", "text": "Extra 9th step", "claim_class": "verification-only"}},
		"checklists":    []string{"compat-a"},
	})
	applyUpdateEnv := applyEnv
	applyUpdateEnv.Payload = applyUpdatePayload
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.ApplyWithReceipt(ctx, tx, applyUpdateEnv, item.MoveReceipt{
			Checklists: compatLoaded[:1],
		})
		return err
	})
	assertRejectionCode(t, err, "checklist-immutable")
}
