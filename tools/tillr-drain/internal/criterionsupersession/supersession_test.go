package criterionsupersession

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

func sample() map[string][]item.CriterionSupersession {
	return map[string][]item.CriterionSupersession{"c1": {{
		CriterionID: "c1", Seq: 1, PriorText: "old text", PriorHash: "h-old", NewText: "new text", NewHash: "h-new",
		Reason: "was unmeasurable", By: "design", At: "2026-12-04T00:00:00Z",
	}}}
}

func TestFormatSaysReplacedNeverAdded(t *testing.T) {
	got := Format(sample())
	for _, want := range []string{"old text", "new text", "was unmeasurable", "replaced", "Criterion c1"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(strings.ToLower(strings.ReplaceAll(got, "not an added criterion", "")), "added") {
		t.Fatalf("brief says added:\n%s", got)
	}
	if Format(nil) != "" {
		t.Fatal("empty history must render nothing")
	}
}

func TestVerdictStaleOnReplacedHash(t *testing.T) {
	if !VerdictStale([]byte(`{"verdicts":[{"criterion_id":"c1","criterion_hash":"h-old"}]}`), sample()) {
		t.Fatal("verdict naming replaced hash must be stale")
	}
	if VerdictStale([]byte(`{"verdicts":[{"criterion_id":"c1","criterion_hash":"bogus"}]}`), sample()) {
		t.Fatal("unrelated hash is a form error, not stale")
	}
	if VerdictStale([]byte(`not json`), sample()) {
		t.Fatal("unreadable verdict is not stale")
	}
}
