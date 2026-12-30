package run

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestRecordRunSideDutiesSuppressesWallTimeoutAndAgySpend(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	sideDutyDir := filepath.Join(dir, "side-duties")
	t0 := time.Unix(1000, 0).UTC()

	// 1. Wall timeout (exit 124 / EndTimeLimit) must not emit side-duty-failed alarms.
	code124 := 124
	if !wallTimedOut(StateTimedOut, EndTimeLimit, &code124) {
		t.Fatal("wallTimedOut returned false for timed-out/124")
	}
	recordRunSideDuties(ctx, s, t0, "agy", StateTimedOut, sideDutyDir, nil, "extractor exited 4", []byte("unparseable"), nil, nil, true, "run-agy")

	// 2. Subscription-backed AGY run with tokens must not emit spend-extract alarm.
	toks := int64(500)
	recordRunSideDuties(ctx, s, t0.Add(time.Second), "agy", StateExited, sideDutyDir, &Usage{Tokens: &toks}, "the extractor answered exit status 4", []byte("# run report\n\nbackend: agy\nunparseable lines: 0\ntokens: 500\ncost usd: unknown\n\n---\nRESULT: done\n"), nil, nil, false, "run-agy")

	var failedCount int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, SideDutyFailedKind).Scan(&failedCount)
	}); err != nil {
		t.Fatal(err)
	}
	if failedCount != 0 {
		t.Fatalf("SideDutyFailedKind count = %d, want 0", failedCount)
	}
}
