package main_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// positionalFace is one single-item face in the positional <id> matrix. idFlag is the flag
// that carries the id on the flag-only spelling; rest is every flag the face needs apart
// from --store and the id, and it includes a --reason so the alias pair can be exercised.
type positionalFace struct {
	face   string
	idFlag string
	rest   []string
	// multiItem faces (wait-condition) take several ids, so a second id is not a conflict.
	multiItem bool
}

var positionalFaces = []positionalFace{
	{face: "show", idFlag: "--item"},
	{face: "close", idFlag: "--item", rest: []string{"--reason", "r", "--by", "owner", "--now", "2026-12-15T00:00:00Z"}},
	{face: "reopen", idFlag: "--item", rest: []string{"--reason", "r", "--by", "owner", "--now", "2026-12-15T00:00:00Z"}},
	{face: "rank", idFlag: "--item", rest: []string{"--rank", "tok", "--now", "2026-12-15T00:00:00Z"}},
	{face: "schedule", idFlag: "--item", rest: []string{"--due", "2030-01-01T00:00:00Z", "--by", "owner", "--now", "2026-12-15T00:00:00Z"}},
	{face: "dep", idFlag: "--item", rest: []string{"--add", "item-other", "--by", "owner", "--now", "2026-12-15T00:00:00Z"}},
	{face: "state", idFlag: "--item", rest: []string{"--state", "in-queue", "--reason", "r", "--by", "owner", "--now", "2026-12-15T00:00:00Z"}},
	{face: "supersede", idFlag: "--item", rest: []string{"--criterion", "c1", "--text", "t", "--reason", "r", "--by", "owner", "--now", "2026-12-15T00:00:00Z"}},
	{face: "place", idFlag: "--item", rest: []string{"--to", "last", "--reason", "reorder", "--now", "2026-12-15T00:00:00Z"}},
	{face: "class", idFlag: "--id", rest: []string{"--express", "--reason", "r", "--by", "owner", "--now", "2026-12-15T00:00:00Z"}},
	{face: "wait-question", idFlag: "--item", rest: []string{"--none", "--reason", "r", "--by", "owner", "--now", "2026-12-15T00:00:00Z"}},
	{face: "wait-condition", idFlag: "--id", multiItem: true, rest: []string{"--condition", "models present", "--reason", "r", "--by", "owner", "--now", "2026-12-15T00:00:00Z"}},
}

// seededPositionalStore returns a fresh store holding one item, so each case starts from the
// same board and no case sees another's writes.
func seededPositionalStore(t *testing.T, id string) string {
	t.Helper()
	db := filepath.Join(scratch(t, "positional-matrix"), "board.sqlite3")
	seed, err := store.InitFixture(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	if code, out := apply(t, db, envelope(t, "item.record", id, base(id, "matrix title "+id))); code != 0 {
		t.Fatalf("seed apply: %d %s", code, out)
	}
	return db
}

// positionalArgs builds one spelling of a face's command. where is "flag" (id in the id
// flag), "leading" (id before the flags), or "trailing" (id after the flags). extra is
// appended after the face's own flags.
func positionalArgs(f positionalFace, db, where string, id string, extra ...string) []string {
	args := []string{f.face}
	switch where {
	case "leading":
		args = append(args, id)
	case "flag":
		args = append(args, f.idFlag, id)
	}
	args = append(args, "--store", db)
	args = append(args, f.rest...)
	args = append(args, extra...)
	if where == "trailing" {
		args = append(args, id)
	}
	return args
}

func TestPositionalIDMatrix(t *testing.T) {
	const id = "item-matrix"
	for _, f := range positionalFaces {
		t.Run(f.face, func(t *testing.T) {
			// Positive: the same item resolves whether the id is a flag, leading, or trailing.
			flagCode, flagOut := run(t, positionalArgs(f, seededPositionalStore(t, id), "flag", id)...)
			if flagCode == 2 {
				t.Fatalf("flag-only %s exit=2: %s", f.face, flagOut)
			}
			for _, where := range []string{"leading", "trailing"} {
				code, out := run(t, positionalArgs(f, seededPositionalStore(t, id), where, id)...)
				if code != flagCode {
					t.Fatalf("%s %s positional exit=%d, flag-only exit=%d: %s", f.face, where, code, flagCode, out)
				}
			}

			// Negative: a positional id that disagrees with the id flag is a usage error.
			if !f.multiItem {
				if code, out := run(t, positionalArgs(f, seededPositionalStore(t, id), "leading", id, f.idFlag, "item-other")...); code != 2 {
					t.Fatalf("%s conflicting flag and positional exit=%d, want 2: %s", f.face, code, out)
				}
				if code, out := run(t, append(positionalArgs(f, seededPositionalStore(t, id), "leading", id), id)...); code != 2 {
					t.Fatalf("%s duplicate positional exit=%d, want 2: %s", f.face, code, out)
				}
			}
			if code, out := run(t, positionalArgs(f, seededPositionalStore(t, id), "leading", "")...); code != 2 {
				t.Fatalf("%s empty leading positional exit=%d, want 2: %s", f.face, code, out)
			}
			if code, out := run(t, positionalArgs(f, seededPositionalStore(t, id), "trailing", "")...); code != 2 {
				t.Fatalf("%s empty trailing positional exit=%d, want 2: %s", f.face, code, out)
			}

			// Negative: --reason and --why set to different text is a usage error.
			if hasReasonFlag(f.rest) {
				if code, out := run(t, positionalArgs(f, seededPositionalStore(t, id), "flag", id, "--why", "different")...); code != 2 {
					t.Fatalf("%s --reason and --why conflict exit=%d, want 2: %s", f.face, code, out)
				}
			}
		})
	}
}

func hasReasonFlag(rest []string) bool {
	for _, a := range rest {
		if a == "--reason" {
			return true
		}
	}
	return false
}

// TestPositionalAnswerConditionTakesNoItem pins answer-condition, which names a condition
// and no item: a positional id is a usage error, and --reason/--why still conflict.
func TestPositionalAnswerConditionTakesNoItem(t *testing.T) {
	db := seededPositionalStore(t, "item-answer")
	base := []string{"--store", db, "--condition", "models present", "--by", "owner", "--now", "2026-12-15T00:00:00Z"}
	if code, out := run(t, append([]string{"answer-condition", "item-answer", "--why", "fact"}, base...)...); code != 2 {
		t.Fatalf("answer-condition with a positional id exit=%d, want 2: %s", code, out)
	}
	if code, out := run(t, append([]string{"answer-condition", "--reason", "a", "--why", "b"}, base...)...); code != 2 {
		t.Fatalf("answer-condition --reason and --why conflict exit=%d, want 2: %s", code, out)
	}
}
