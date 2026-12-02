package drain_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// The why summary counts the current UTC day's operator hand actions by kind, and a
// day boundary leaves out the day before.
func TestWhySummaryCountsTodaysHandActionsByKind(t *testing.T) {
	t.Parallel()
	path := fixture(t, itemRecordRanked("ready", "in-queue", "a"), itemRecord("x", "in-queue"), itemRecord("y", "in-queue"), itemRecord("old", "in-queue"))
	ctx := context.Background()
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	day := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := item.CloseAs(ctx, tx, "x", "refused on unrelated findings", "operator", day, 2); err != nil {
			return err
		}
		if _, err := item.Close(ctx, tx, "y", "not wanted", "owner", day); err != nil {
			return err
		}
		_, err := item.Close(ctx, tx, "old", "yesterday", "operator", day.AddDate(0, 0, -1))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ref := policy(t, "true")
	code, out := invoke(t, "why", "--store", path, "--policy", ref, "--lanes", "lane-1", "--now", "2026-11-16T12:00:00Z", "--json")
	if code != 0 {
		t.Fatalf("why: %d %s", code, out)
	}
	var answer drain.WhyAnswer
	if err := json.Unmarshal(out, &answer); err != nil {
		t.Fatal(err)
	}
	if got := answer.Summary.HandActions; len(got) != 1 || got["2"] != 1 {
		t.Fatalf("hand actions today: %v", got)
	}
	if line := answer.Summary.String(); !strings.Contains(line, "operator hand actions today [1 close-sliced (2)]") {
		t.Fatalf("summary line: %s", line)
	}
}
