package main_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

func TestSupersedeCLI(t *testing.T) {
	db := filepath.Join(scratch(t, "supersede"), "state.db")
	seeded := base("item_sup_1", "an item")
	seeded.State = "in-queue"
	seeded.Criteria = []criterion{{CriterionID: "c1", Text: "the tests pass", State: ""}}
	if code, out := apply(t, db, envelope(t, "item.record", "rec-1", seeded)); code != 0 {
		t.Fatalf("apply: %d %s", code, out)
	}

	// Unfrozen criterion cannot be superseded.
	code, out := run(t, "supersede", "--store", db, "--item", "item_sup_1", "--criterion", "c1",
		"--text", "new text", "--reason", "not needed yet", "--by", "design", "--now", "2026-12-03T10:00:00Z")
	if code != 1 || !strings.Contains(string(out), "criterion-not-frozen") {
		t.Fatalf("unfrozen supersede = (%d, %s), want exit 1 with criterion-not-frozen", code, out)
	}

	// Record a mechanical defective verdict to freeze c1.
	verdictPayload := map[string]any{
		"item_id":        "item_sup_1",
		"criterion_id":   "c1",
		"criterion_hash": item.CriterionHash("the tests pass"),
		"verdict":        "defective",
		"claim_class":    "verification-only",
		"reason":         "premise expired",
		"evidence":       []string{"check:red"},
		"actor_kind":     "mechanical",
		"actor":          "gate",
		"evaluated_head": "abc123",
	}
	if code, out := run(t, "verdict", "record", "--store", db, "--input", input(t, envelope(t, "item.verdict", "v-1", verdictPayload)), "--now", "2026-12-03T10:01:00Z"); code != 0 {
		t.Fatalf("verdict: %d %s", code, out)
	}

	// Missing reason is rejected (exit 1).
	code, out = run(t, "supersede", "--store", db, "--item", "item_sup_1", "--criterion", "c1",
		"--text", "standing replacement", "--reason", "  ", "--by", "design", "--now", "2026-12-03T10:02:00Z")
	if code != 1 || !strings.Contains(string(out), "criterion-reason") {
		t.Fatalf("empty reason supersede = (%d, %s), want exit 1 with criterion-reason", code, out)
	}

	// Missing --by is usage error (exit 2).
	code, _ = run(t, "supersede", "--store", db, "--item", "item_sup_1", "--criterion", "c1",
		"--text", "standing replacement", "--reason", "updated bar", "--now", "2026-12-03T10:02:00Z")
	if code != 2 {
		t.Fatalf("empty --by supersede = %d, want exit 2", code)
	}

	// Valid supersede succeeds, updates standing text, resets state, and surfaces in show.
	code, out = run(t, "supersede", "--store", db, "--item", "item_sup_1", "--criterion", "c1",
		"--text", "standing replacement", "--reason", "updated bar", "--by", "design", "--now", "2026-12-03T10:02:00Z")
	if code != 0 {
		t.Fatalf("supersede: %d %s", code, out)
	}

	code, out = run(t, "show", "--store", db, "--item", "item_sup_1")
	if code != 0 {
		t.Fatalf("show: %d %s", code, out)
	}
	var shown struct {
		Payload struct {
			Criteria []struct {
				CriterionID   string                       `json:"criterion_id"`
				Text          string                       `json:"text"`
				State         string                       `json:"state"`
				Supersessions []item.CriterionSupersession `json:"supersessions"`
			} `json:"criteria"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &shown); err != nil {
		t.Fatal(err)
	}
	if len(shown.Payload.Criteria) != 1 {
		t.Fatalf("criteria = %+v", shown.Payload.Criteria)
	}
	c := shown.Payload.Criteria[0]
	if c.Text != "standing replacement" || c.State != "" || len(c.Supersessions) != 1 {
		t.Fatalf("unexpected criterion after supersede: %+v", c)
	}
	if c.Supersessions[0].PriorText != "the tests pass" || c.Supersessions[0].Reason != "updated bar" || c.Supersessions[0].By != "design" {
		t.Fatalf("unexpected supersession record: %+v", c.Supersessions[0])
	}
}

// TestSupersedeHelpSaysItReplacesACriterionNotAnItem pins the pointer an operator needs
// when re-cutting an item: supersede never retires the item itself (TILLR-357).
func TestSupersedeHelpSaysItReplacesACriterionNotAnItem(t *testing.T) {
	code, out := run(t, "supersede", "--help")
	if code != 0 {
		t.Fatalf("supersede --help exited %d, want 0: %s", code, out)
	}
	for _, want := range []string{
		"Usage: tillr-item supersede",
		"replaces one frozen criterion",
		"does not retire the item",
		"tillr-item close",
		"tillr-item state",
		"-criterion",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("supersede --help missing %q:\n%s", want, out)
		}
	}
}
