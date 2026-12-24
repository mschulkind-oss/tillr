package run

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestSessionIDCollisionIsPreModelAndSkipsExtractorAlarms(t *testing.T) {
	code := 1
	stderr := "Error: Session ID 503f6d2a-32b9-48b6-a09a-fa476150913e is already in use.\n"
	if !sessionIDCollisionLaunch(StateExited, EndNormalExit, &code, stderr) {
		t.Fatal("Claude session-id collision was not classified as a pre-model launch failure")
	}

	ctx := context.Background()
	dir := t.TempDir()
	s, err := store.Open(ctx, filepath.Join(dir, "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	refused := sessionIDCollisionLaunch(StateExited, EndNormalExit, &code, stderr)
	recordRunSideDuties(ctx, s, time.Now(), "claude", StateExited, filepath.Join(dir, "side-duties"), nil, "backend reported no spend measurement", nil, os.ErrNotExist, os.ErrNotExist, refused)
	fixtureCount := 0
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind IN (?, ?)`, SideDutyFailedKind, SideDutyClearedKind).Scan(&fixtureCount)
	}); err != nil {
		t.Fatal(err)
	}
	if fixtureCount != 0 {
		t.Fatalf("session collision emitted %d extractor side-duty events", fixtureCount)
	}
}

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
	recordRunSideDuties(ctx, s, t0, "pi", StateExited, sideDutyDir, nil, "extractor exited 4", []byte(report), os.ErrNotExist, os.ErrNotExist, false)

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
	recordRunSideDuties(ctx, s, t0.Add(time.Second), "pi", StateExited, cleanSideDutyDir, &Usage{Tokens: &toks, CostUSD: &cost}, "", []byte(cleanReport), nil, nil, false)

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

func TestInspectReportSideDutiesAgyCostExemption(t *testing.T) {
	tests := []struct {
		name    string
		backend string
		command []string
	}{
		{name: "agy", backend: "agy"},
		{name: "agy-designer", backend: "agy-designer"},
		{name: "agy-build", backend: "agy-build"},
		{name: "run-agy runner", backend: "custom", command: []string{"/path/to/backends/agy/run-agy"}},
		{name: "run-agy backend name", backend: "run-agy"},
		{name: "report backend header", backend: "custom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			headerBackend := tt.backend
			if tt.name == "report backend header" {
				headerBackend = "agy-build"
			}
			body := []byte("# run report\n\nbackend: " + headerBackend + "\nunparseable lines: 0\ntokens: 100\ncost usd: unknown\n\n---\nRESULT: done\n")
			_, unknown := inspectReportSideDuties(string(body), tt.backend, tt.command...)
			if len(unknown) != 0 {
				t.Fatalf("unknown fields = %v, want []", unknown)
			}
		})
	}

	missingTokens := []byte("# run report\n\nbackend: agy\nunparseable lines: 0\ntokens: unknown\ncost usd: unknown\n\n---\nRESULT: done\n")
	_, unknown := inspectReportSideDuties(string(missingTokens), "agy")
	if len(unknown) != 1 || unknown[0] != "tokens" {
		t.Fatalf("agy missing-tokens fields = %v, want [tokens]", unknown)
	}

	for _, backend := range []string{"pi", "claude"} {
		body := []byte("# run report\n\nbackend: " + backend + "\nunparseable lines: 0\ntokens: 100\ncost usd: unknown\n\n---\nRESULT: done\n")
		_, unknown := inspectReportSideDuties(string(body), backend)
		if len(unknown) != 1 || unknown[0] != "cost usd" {
			t.Fatalf("%s unknown fields = %v, want [cost usd]", backend, unknown)
		}
	}

}

func TestRecordRunSideDutiesAgyCostExemption(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name    string
		backend string
		command []string
	}{
		{name: "agy", backend: "agy"},
		{name: "agy-designer", backend: "agy-designer"},
		{name: "agy-build", backend: "agy-build"},
		{name: "custom run-agy", backend: "custom", command: []string{"/path/to/backends/agy/run-agy"}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := store.Open(ctx, filepath.Join(dir, "tillr.db"), true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()

			costReport := []byte("# run report\n\nbackend: " + tt.backend + "\nunparseable lines: 0\ntokens: 100\ncost usd: unknown\n\n---\nRESULT: done\n")
			toks := int64(100)
			seedReport := []byte("# run report\n\nbackend: pi\nunparseable lines: 0\ntokens: 100\ncost usd: unknown\n\n---\nRESULT: done\n")
			recordRunSideDuties(ctx, s, t0, "pi", StateExited, dir, &Usage{Tokens: &toks}, "", seedReport, nil, nil, false)
			recordRunSideDuties(ctx, s, t0.Add(time.Second), tt.backend, StateExited, dir, &Usage{Tokens: &toks}, "", costReport, nil, nil, false, tt.command...)

			var cleared int
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = 'usage-extract'`, SideDutyClearedKind).Scan(&cleared)
			}); err != nil {
				t.Fatal(err)
			}
			if cleared != 1 {
				t.Fatalf("usage-extract cleared events = %d, want 1", cleared)
			}
		})
	}

	for _, tt := range []struct {
		name    string
		backend string
	}{
		{name: "missing agy tokens", backend: "agy"},
		{name: "missing pi cost", backend: "pi"},
		{name: "missing claude cost", backend: "claude"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := store.Open(ctx, filepath.Join(dir, "tillr.db"), true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			toks := int64(100)
			var report []byte
			if tt.backend == "agy" {
				report = []byte("# run report\n\nbackend: agy\nunparseable lines: 0\ntokens: unknown\ncost usd: unknown\n\n---\nRESULT: done\n")
			} else {
				report = []byte("# run report\n\nbackend: " + tt.backend + "\nunparseable lines: 0\ntokens: 100\ncost usd: unknown\n\n---\nRESULT: done\n")
			}
			var usage *Usage
			if tt.backend == "agy" {
				usage = &Usage{CostUSD: nil}
			} else {
				usage = &Usage{Tokens: &toks}
			}
			recordRunSideDuties(ctx, s, t0, tt.backend, StateExited, dir, usage, "", report, nil, nil, false)
			var detail string
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				return r.QueryRow(`SELECT json_extract(payload, '$.detail') FROM events WHERE kind = ? AND object_id = 'usage-extract' ORDER BY seq DESC LIMIT 1`, SideDutyFailedKind).Scan(&detail)
			}); err != nil {
				t.Fatal(err)
			}
			want := "report missing cost usd"
			if tt.backend == "agy" {
				want = "report missing tokens"
			}
			if detail != want {
				t.Fatalf("usage-extract detail = %q, want %q", detail, want)
			}
		})
	}
}

func TestRecordRunSideDutiesMissingModelDoesNotLatch(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "tillr.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	sideDutyDir := filepath.Join(dir, "side-duties")
	toks := int64(100)
	cost := 0.01
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	// Report with model: unknown but valid tokens and cost usd must not latch usage-extract.
	reportUnknownModel := "# run report\n\nmodel: unknown\nunparseable lines: 0\ntokens: 100\ncost usd: 0.01\n\n---\nRESULT: done\n"
	recordRunSideDuties(ctx, s, t0, "pi", StateExited, sideDutyDir, &Usage{Tokens: &toks, CostUSD: &cost}, "", []byte(reportUnknownModel), nil, nil, false)

	// Report omitting the model line altogether must also not latch usage-extract.
	reportOmittedModel := "# run report\n\nunparseable lines: 0\ntokens: 100\ncost usd: 0.01\n\n---\nRESULT: done\n"
	recordRunSideDuties(ctx, s, t0.Add(time.Second), "pi", StateExited, sideDutyDir, &Usage{Tokens: &toks, CostUSD: &cost}, "", []byte(reportOmittedModel), nil, nil, false)

	var failedCount int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = 'usage-extract'`, SideDutyFailedKind).Scan(&failedCount)
	}); err != nil {
		t.Fatal(err)
	}
	if failedCount != 0 {
		t.Fatalf("usage-extract failed events = %d, want 0", failedCount)
	}

	// Missing tokens still latches usage-extract (and does not include model in detail).
	reportMissingTokens := "# run report\n\nmodel: unknown\nunparseable lines: 0\ntokens: unknown\ncost usd: 0.01\n\n---\nRESULT: done\n"
	recordRunSideDuties(ctx, s, t0.Add(2*time.Second), "pi", StateExited, sideDutyDir, &Usage{CostUSD: &cost}, "", []byte(reportMissingTokens), nil, nil, false)

	var detail string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT json_extract(payload, '$.detail') FROM events WHERE kind = ? AND object_id = 'usage-extract' ORDER BY seq DESC LIMIT 1`, SideDutyFailedKind).Scan(&detail)
	}); err != nil {
		t.Fatal(err)
	}
	if detail != "report missing tokens" {
		t.Fatalf("usage-extract detail = %q, want %q", detail, "report missing tokens")
	}

	// A subsequent run with model: unknown and valid tokens/cost clears the latched alarm.
	recordRunSideDuties(ctx, s, t0.Add(3*time.Second), "pi", StateExited, sideDutyDir, &Usage{Tokens: &toks, CostUSD: &cost}, "", []byte(reportUnknownModel), nil, nil, false)

	var clearedCount int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = 'usage-extract'`, SideDutyClearedKind).Scan(&clearedCount)
	}); err != nil {
		t.Fatal(err)
	}
	if clearedCount != 1 {
		t.Fatalf("usage-extract cleared events = %d, want 1", clearedCount)
	}
}
