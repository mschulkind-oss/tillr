package desk

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
)

func digestBase() ConflictAnswerInputs {
	return ConflictAnswerInputs{
		ConflictID:      "conflict-1",
		ObstacleKind:    "definition",
		BlockedCriteria: []string{"b", "a"},
		BodyRef:         "docs/design/x.md#item-1",
		Text:            "The block is ambiguous.",
		Statement:       "block-rev-1",
		Staged:          "base-sha-1",
		Feedback:        "refused at gate|fast-lint",
		Generation:      7,
	}
}

func TestConflictAnswerInputDigestDeterministic(t *testing.T) {
	a := ConflictAnswerInputDigest(digestBase())
	b := ConflictAnswerInputDigest(digestBase())
	if a != b {
		t.Fatalf("same inputs gave %s and %s", a, b)
	}
	if len(a) != 64 {
		t.Fatalf("digest %q is not a 64-char SHA-256 hex", a)
	}
	reordered := digestBase()
	reordered.BlockedCriteria = []string{"a", "b"}
	if got := ConflictAnswerInputDigest(reordered); got != a {
		t.Fatalf("criteria order changed the digest: %s != %s", got, a)
	}
}

func TestConflictAnswerInputDigestIgnoresLoopBoilerplate(t *testing.T) {
	base := ConflictAnswerInputDigest(digestBase())
	in := digestBase()
	in.Text += "\n\nDesign run run-9:\nrefused at gate\n\nThe design seat is dispatched again."
	if got := ConflictAnswerInputDigest(in); got != base {
		t.Fatalf("loop-appended text changed the digest")
	}
}

func TestConflictAnswerInputDigestSensitivity(t *testing.T) {
	base := ConflictAnswerInputDigest(digestBase())
	cases := map[string]func(*ConflictAnswerInputs){
		"identity conflict id": func(in *ConflictAnswerInputs) { in.ConflictID = "conflict-2" },
		"identity criteria":    func(in *ConflictAnswerInputs) { in.BlockedCriteria = []string{"a"} },
		"identity text":        func(in *ConflictAnswerInputs) { in.Text = "A different statement." },
		"statement revision":   func(in *ConflictAnswerInputs) { in.Statement = "block-rev-2" },
		"staged sha":           func(in *ConflictAnswerInputs) { in.Staged = "base-sha-2" },
		"feedback key":         func(in *ConflictAnswerInputs) { in.Feedback = "refused at gate|other" },
		"generation seq":       func(in *ConflictAnswerInputs) { in.Generation = 8 },
	}
	for name, mutate := range cases {
		in := digestBase()
		mutate(&in)
		if got := ConflictAnswerInputDigest(in); got == base {
			t.Errorf("changing %s left the digest unchanged", name)
		}
	}
}

func TestDesignRetryGenerationOf(t *testing.T) {
	runs := map[string]bool{"run-1": true}
	retries := []DesignRetryAt{
		{Seq: 3, Retry: runhistory.Retry{ItemID: "item-a", SupersedesRunID: "run-1", ReraisesConflict: "conflict-1"}},
		{Seq: 5, Retry: runhistory.Retry{ItemID: "item-a", SupersedesRunID: "run-1", ReraisesConflict: "conflict-other"}},
		{Seq: 9, Retry: runhistory.Retry{ItemID: "item-b", SupersedesRunID: "run-1", ReraisesConflict: "conflict-1"}},
	}
	if got := DesignRetryGenerationOf(retries, "item-a", "conflict-1", runs); got != 3 {
		t.Fatalf("named-conflict generation = %d, want 3", got)
	}
	if got := DesignRetryGenerationOf(retries, "item-a", "conflict-2", runs); got != 0 {
		t.Fatalf("unrelated conflict generation = %d, want 0", got)
	}
}

func TestDesignRetryGenerationEmptyReraisesFallback(t *testing.T) {
	runs := map[string]bool{"run-1": true}
	retries := []DesignRetryAt{
		{Seq: 4, Retry: runhistory.Retry{ItemID: "item-a", SupersedesRunID: "run-1"}},
		{Seq: 6, Retry: runhistory.Retry{ItemID: "item-a", SupersedesRunID: "run-unknown"}},
	}
	if got := DesignRetryGenerationOf(retries, "item-a", "conflict-1", runs); got != 4 {
		t.Fatalf("empty reraises_conflict fallback generation = %d, want 4", got)
	}
	if got := DesignRetryGenerationOf(retries, "item-a", "conflict-1", map[string]bool{}); got != 0 {
		t.Fatalf("no matching run generation = %d, want 0", got)
	}
}

func TestDesignUnansweredInputDigestPersists(t *testing.T) {
	mark := DesignUnanswered{ConflictID: "conflict-1", ItemID: "item-a", RunID: "run-1", InputDigest: "abc123"}
	raw, err := json.Marshal(mark)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"input_digest":"abc123"`) {
		t.Fatalf("marshalled record lacks input_digest: %s", raw)
	}
	var back DesignUnanswered
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.InputDigest != "abc123" {
		t.Fatalf("round trip InputDigest = %q", back.InputDigest)
	}
	raw, err = json.Marshal(DesignUnanswered{ConflictID: "conflict-1"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "input_digest") {
		t.Fatalf("empty input_digest should be omitted: %s", raw)
	}
}
