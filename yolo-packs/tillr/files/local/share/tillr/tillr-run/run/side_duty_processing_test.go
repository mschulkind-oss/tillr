package run

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// A genuine processing error in a run's side duties stays visible: a failed spend extraction,
// a report missing its usage fields, and a stream with unparseable lines each record a failed
// side-duty event carrying its detail. None is hidden by the other duties' outcomes.
func TestGenuineProcessingErrorsRecordVisibleSideDuties(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := store.Open(ctx, filepath.Join(dir, "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	sideDutyDir := filepath.Join(dir, "side-duties")
	if err := os.MkdirAll(sideDutyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	report := "# run report\n\nmodel: claude-sonnet\nunparseable lines: 1\ntokens: unknown\ncost usd: unknown\n\n---\nRESULT: done\n"
	at := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	recordRunSideDuties(ctx, s, at, "pi", StateExited, sideDutyDir, nil, "the extractor answered exit status 4", []byte(report), nil, nil, false)

	details := map[string]string{}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT object_id, coalesce(json_extract(payload, '$.detail'), '') FROM events WHERE kind = ?`, SideDutyFailedKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, detail string
			if err := rows.Scan(&id, &detail); err != nil {
				return err
			}
			details[id] = detail
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"spend-extract": "the extractor answered exit status 4",
		"usage-extract": "report missing tokens, cost usd",
		"stream-parse":  "stream had 1 unparseable line(s)",
	}
	for duty, detail := range want {
		got, ok := details[duty]
		if !ok {
			t.Fatalf("%s failure not recorded; recorded = %v", duty, details)
		}
		if got != detail {
			t.Fatalf("%s detail = %q, want %q", duty, got, detail)
		}
	}
}
