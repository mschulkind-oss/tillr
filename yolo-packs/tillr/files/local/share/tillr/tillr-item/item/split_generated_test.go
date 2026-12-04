package item

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// fileFixerLikeTrunk files a parent the way the drain's trunk fixer path does: rank 000,
// express, a fence, one trunk-green criterion naming its red list, and no request words.
func fileFixerLikeTrunk(t *testing.T, s *store.Store, id string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"item_id": id, "title": "fix the broken trunk at abcdef123456", "state": "in-queue",
		"blocked_by": []string{}, "rank": "000", "express": true,
		"allowed_paths": []string{"tools/a/", "tools/b/"}, "seat": "build",
		"criteria": []map[string]string{{"criterion_id": "trunk-green", "text": "the full gate is green at abcdef123456 (red: go-test-a, go-test-b), and the next proof passes", "state": "not-done"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	env := record.Envelope{RecordVersion: record.SupportedVersion, Kind: RecordKind, ID: "item-" + id,
		Producer:  record.Producer{System: record.System, Utility: Utility, Version: Version},
		CreatedAt: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC), Payload: body}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := Apply(context.Background(), tx, env)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func generatedStatement() SplitStatement {
	return SplitStatement{
		Parts: []SplitPart{
			{Label: "a", Title: "fix a", Share: "the go-test-a cause", Leaves: map[string]string{"b": "go-test-b"}, Required: boolPtr(true), Failing: []string{"go-test-a"}},
			{Label: "b", Title: "fix b", Share: "the go-test-b cause", Leaves: map[string]string{"a": "go-test-a"}, Required: boolPtr(true), Failing: []string{"go-test-b"}},
		},
		Coverage: map[string][]SplitCoverage{"trunk-green": {{ClosingCheck: true}}},
	}
}

func TestFileSplitGeneratedFixerWithoutWords(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const parent = "fixer-main-abcdef123456"
	fileFixerLikeTrunk(t, s, parent)
	at := time.Date(2026, 12, 4, 1, 0, 0, 0, time.UTC)

	file := func(st SplitStatement) (map[string]string, error) {
		var ids map[string]string
		err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			ids, err = FileSplit(ctx, tx, parent, st, at)
			return err
		})
		return ids, err
	}

	whole := generatedStatement()
	whole.Donor = &SplitDonor{SHA: "d", BaseSHA: "b"}
	whole.Parts[0].Takes = SplitTakesWhole
	if _, err := file(whole); err == nil || !strings.Contains(err.Error(), "donor whole") {
		t.Fatalf("takes whole must be refused, got %v", err)
	}
	unowned := generatedStatement()
	unowned.Parts[1].Failing = nil
	if _, err := file(unowned); err == nil || !strings.Contains(err.Error(), "go-test-b") {
		t.Fatalf("an unowned failing entry must be refused, got %v", err)
	}
	unknown := generatedStatement()
	unknown.Parts[1].Failing = []string{"go-test-b", "go-test-z"}
	if _, err := file(unknown); err == nil || !strings.Contains(err.Error(), "go-test-z") {
		t.Fatalf("an unknown failing entry must be refused, got %v", err)
	}

	ids, err := file(generatedStatement())
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 {
		t.Fatalf("want 2 parts, got %v", ids)
	}
	for label, id := range ids {
		var express bool
		var paths string
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			if err := r.QueryRow(`SELECT express, allowed_paths FROM items WHERE item_id=?`, id).Scan(&express, &paths); err != nil {
				return err
			}
			words, err := RequestWords(r, id)
			if err != nil {
				return err
			}
			if !strings.Contains(string(words), "Assigned failing checks and tests: go-test-"+label) || !strings.Contains(string(words), parent) {
				t.Fatalf("part %s words lack the generated brief: %q", label, words)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !express || !strings.Contains(paths, "tools/a/") {
			t.Fatalf("part %s must inherit express and the fence, got express=%v paths=%s", label, express, paths)
		}
	}
}

func TestFileSplitWordedUserItemWithoutWordsStillRefused(t *testing.T) {
	ctx := context.Background()
	s, id := openSplitTestStore(t)
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := FileSplit(ctx, tx, id, generatedStatement(), time.Now().UTC())
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "no saved request words") {
		t.Fatalf("a non-generated parent with no words must be refused, got %v", err)
	}
}
