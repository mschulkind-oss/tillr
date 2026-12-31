package run

import (
	"context"
	"os"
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

func TestReadSpendSuppressesExit4WhenHeaderHasUsage(t *testing.T) {
	dir := t.TempDir()
	backendsDir := filepath.Join(dir, "backends")
	adapterDir := filepath.Join(backendsDir, "pi")
	if err := os.MkdirAll(adapterDir, 0o755); err != nil {
		t.Fatal(err)
	}
	extractor := filepath.Join(adapterDir, "extract-report")
	script := `#!/bin/sh
out=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --out) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
cat >"$out" <<'EOF'
# run report

backend: pi
tokens: 1200
cost usd: 0.04

---
RESULT: done
EOF
exit 4
`
	if err := os.WriteFile(extractor, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	laneDir := filepath.Join(dir, "lane")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "run.log")
	if err := os.WriteFile(logPath, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	code := 0
	usage, note := readSpend(context.Background(), backendsDir, extractor, "pi", laneDir, logPath, &code, "")
	if note != "" {
		t.Fatalf("readSpend note = %q, want empty when exit 4 still extracted usage", note)
	}
	if usage == nil || usage.Tokens == nil || *usage.Tokens != 1200 || usage.CostUSD == nil || *usage.CostUSD != 0.04 {
		t.Fatalf("usage = %+v, want tokens=1200 cost=0.04", usage)
	}

	// Exit 4 with unknown usage must still report the failure note.
	unknownScript := `#!/bin/sh
out=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --out) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
cat >"$out" <<'EOF'
# run report

backend: pi
tokens: unknown
cost usd: unknown

---
EOF
exit 4
`
	if err := os.WriteFile(extractor, []byte(unknownScript), 0o755); err != nil {
		t.Fatal(err)
	}
	usage2, note2 := readSpend(context.Background(), backendsDir, extractor, "pi", laneDir, logPath, &code, "")
	if note2 == "" {
		t.Fatalf("readSpend note = empty, want failure note when exit 4 has no usage (usage=%+v)", usage2)
	}
}
