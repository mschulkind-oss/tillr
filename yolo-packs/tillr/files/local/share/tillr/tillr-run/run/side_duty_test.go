package run

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestRecordRunSideDuties(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "tillr.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	sideDutyDir := filepath.Join(dir, "side-duties")
	if err := os.MkdirAll(sideDutyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tsv := "harness-record\twriting harness failed\ncompile-cache\tmkdir failed\nshell-trace\tshim missing\n"
	if err := os.WriteFile(filepath.Join(sideDutyDir, "failures.tsv"), []byte(tsv), 0o644); err != nil {
		t.Fatal(err)
	}

	report := "# run report\n\nmodel: unknown\nunparseable lines: 3\ntokens: unknown\ncost usd: unknown\n\n---\nRESULT: done\n"
	t0 := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	recordRunSideDuties(ctx, s, t0, "pi", StateExited, sideDutyDir, nil, "extractor exited 4", []byte(report), os.ErrNotExist, os.ErrNotExist)

	var active []string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT object_id FROM events WHERE kind = ? ORDER BY object_id`, SideDutyFailedKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			active = append(active, id)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{"compile-cache", "harness-record", "run-evidence", "shell-trace", "spend-extract", "stream-parse", "usage-extract"}
	if len(active) != len(want) {
		t.Fatalf("recorded duties = %v, want %v", active, want)
	}
	for i := range want {
		if active[i] != want[i] {
			t.Fatalf("recorded duties[%d] = %q, want %q (all: %v)", i, active[i], want[i], active)
		}
	}

	// Clean subsequent run clears all seven duties.
	cleanSideDutyDir := filepath.Join(dir, "side-duties-clean")
	cleanReport := "# run report\n\nmodel: claude-sonnet\nunparseable lines: 0\ntokens: 100\ncost usd: 0.01\n\n---\nRESULT: done\n"
	toks := int64(100)
	cost := 0.01
	recordRunSideDuties(ctx, s, t0.Add(time.Second), "pi", StateExited, cleanSideDutyDir, &Usage{Tokens: &toks, CostUSD: &cost}, "", []byte(cleanReport), nil, nil)

	var cleared int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, SideDutyClearedKind).Scan(&cleared)
	}); err != nil {
		t.Fatal(err)
	}
	if cleared != len(want) {
		t.Fatalf("cleared duties = %d, want %d", cleared, len(want))
	}
}
