package shimbypass

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func writeLog(t *testing.T, root, run, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, run), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, run, LogName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadKeepsOnlyBypassesAcrossRuns(t *testing.T) {
	root := t.TempDir()
	writeLog(t, root, "run-a", `{"kind":"shim.refusal","tool":"go","rule":"whole-suite"}
{"kind":"shim.bypass","tool":"go","rule":"whole-suite","reason":"shards broken","argv":["test","./..."],"target":"x"}
not json
`)
	writeLog(t, root, "run-b", `{"kind":"shim.bypass","run_id":"run-b","tool":"git","rule":"push","reason":"r2"}`+"\n")
	got := Read(func(id string) string { return filepath.Join(root, id) }, []string{"run-a", "run-b", "run-a", "run-missing", ""})
	if len(got) != 2 || got[0].RunID != "run-a" || got[1].Tool != "git" {
		t.Fatalf("got %+v", got)
	}
	sec := Section(got)
	for _, want := range []string{"## Recorded shim bypasses", "run_id=run-a tool=go rule=whole-suite", `reason="shards broken"`, "shim_bypass_review", "run_id=run-b tool=git"} {
		if !strings.Contains(sec, want) {
			t.Fatalf("section missing %q:\n%s", want, sec)
		}
	}
}

func TestSectionNone(t *testing.T) {
	if got := Section(nil); got != "\n## Recorded shim bypasses\n\n(none)\n" {
		t.Fatalf("got %q", got)
	}
}

func TestFileReviewsDedupsCorroboratesAndSkipsUnjustified(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	bs := []Bypass{
		{RunID: "r1", Tool: "go", Rule: "whole-suite", Reason: "a"},
		{RunID: "r1", Tool: "go", Rule: "whole-suite", Reason: "b"},
		{RunID: "r1", Tool: "git", Rule: "push", Reason: "c"},
	}
	reviews := []item.ShimBypassReview{
		{Tool: "go", Rule: "whole-suite", Disposition: item.ShimBypassJustified, Note: "ok"},
		{Tool: "git", Rule: "push", Disposition: item.ShimBypassUnjustified, Note: "no"},
	}
	first, err := FileReviews(ctx, s, "item-1", bs, reviews, now)
	if err != nil || len(first) != 1 || first[0].Deduplicated || first[0].ItemID == "" {
		t.Fatalf("first = %+v, %v", first, err)
	}
	second, err := FileReviews(ctx, s, "item-2", bs[:1], reviews, now.Add(time.Minute))
	if err != nil || len(second) != 1 || !second[0].Deduplicated || second[0].ItemID != first[0].ItemID {
		t.Fatalf("second = %+v, %v", second, err)
	}
	var items, events int
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		if err := rd.QueryRow(`SELECT COUNT(*) FROM request_words WHERE dedup_key LIKE 'shim-bypass:%'`).Scan(&items); err != nil {
			return err
		}
		return rd.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=?`, item.ShimBypassCorroboratedKind).Scan(&events)
	}); err != nil {
		t.Fatal(err)
	}
	if items != 1 || events != 1 {
		t.Fatalf("items=%d corroboration events=%d, want 1 and 1", items, events)
	}
}
