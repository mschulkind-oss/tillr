package policy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-run/extract"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRefusedWindowRequiresPinnedHeaderAndRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		state      string
		exit       int
		want       bool
	}{
		{"spent", "rate limit kind: five_hour\nfraction: 1\nstatus: rejected\nreset: 1794794400\n---\n", run.StateExited, 1, true},
		{"Claude refusal with zero exit", "rate limit kind: five_hour\nfraction: 1\nstatus: rejected\nreset: 1794794400\n---\n", run.StateExited, 0, true},
		{"undelimited body", "rate limit kind: five_hour\nfraction: 1\nstatus: rejected\nreset: 1794794400\n", run.StateExited, 1, false},
		{"body is not facts", "---\nrate limit kind: five_hour\nfraction: 1\nstatus: rejected\nreset: 1794794400\n", run.StateExited, 1, false},
		{"unknown fraction", "rate limit kind: five_hour\nfraction: unknown\nstatus: rejected\nreset: 1794794400\n---\n", run.StateExited, 1, false},
		{"malformed reset", "rate limit kind: five_hour\nfraction: 1\nstatus: rejected\nreset: nope\n---\n", run.StateExited, 1, false},
		{"allowed window", "rate limit kind: five_hour\nfraction: 1\nstatus: allowed\nreset: 1794794400\n---\n", run.StateExited, 0, false},
		{"wall", "rate limit kind: five_hour\nfraction: 1\nstatus: rejected\nreset: 1794794400\n---\n", run.StateTimedOut, 124, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "report.md")
			if err := os.WriteFile(path, []byte("# run report\n"+tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			rec := run.Record{State: tc.state, ExitCode: &tc.exit, ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}}}
			kind, fraction, reset, ok := RefusedWindow(rec)
			if ok != tc.want {
				t.Fatalf("got %v want %v", ok, tc.want)
			}
			if ok && (kind != "five_hour" || fraction != 1 || !reset.Equal(time.Unix(1794794400, 0))) {
				t.Fatalf("%s %v %v", kind, fraction, reset)
			}
		})
	}
}

func extractClaudeRateLimitedReport(t *testing.T, backend, streamPath, reportPath string) {
	t.Helper()
	args := []string{
		"--dialect", "claude", "--backend", backend, "--model", "test-model",
		"--effort", "medium", "--exit-code", "1", "--out", reportPath, streamPath,
	}
	var output bytes.Buffer
	if code := extract.RunCLI(args, nil, &output, &output); code != extract.ExitIncomplete {
		t.Fatalf("extract-report exit = %d, want %d for incomplete rate-limited stream: %s", code, extract.ExitIncomplete, output.String())
	}
}

func TestRefusedWindowAcceptsClaudePlainTextFiveHourQuota(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	streamPath := filepath.Join(tmpDir, "stream.txt")
	reportPath := filepath.Join(tmpDir, "report.md")
	if err := os.WriteFile(streamPath, []byte("You've hit your 5-hour limit · resets 11am (America/New_York)\n"), 0600); err != nil {
		t.Fatal(err)
	}
	extractClaudeRateLimitedReport(t, "claude-build", streamPath, reportPath)
	exit := 1
	rec := run.Record{State: run.StateExited, ExitCode: &exit, ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}}}
	kind, fraction, reset, ok := RefusedWindow(rec)
	if !ok || kind != "five_hour" || fraction != 1 || !reset.After(time.Now().Add(-time.Minute)) {
		t.Fatalf("RefusedWindow = (%q, %v, %v, %v), want future five_hour refusal", kind, fraction, reset, ok)
	}
}

func TestRefusedWindowAcceptsClaudeRateLimitedFixture(t *testing.T) {
	t.Parallel()
	fixture := filepath.Join("..", "..", "..", "tillr-run", "backends", "claude", "testdata", "rate-limited.jsonl")
	reportPath := filepath.Join(t.TempDir(), "report.md")
	extractClaudeRateLimitedReport(t, "claude", fixture, reportPath)
	exit := 1
	rec := run.Record{State: run.StateExited, ExitCode: &exit, ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}}}
	kind, fraction, reset, ok := RefusedWindow(rec)
	if !ok || kind != "five_hour" || fraction != 1.02 || !reset.Equal(time.Unix(1795128600, 0).UTC()) {
		t.Fatalf("RefusedWindow = (%q, %v, %v, %v), want (five_hour, 1.02, %v, true)", kind, fraction, reset, ok, time.Unix(1795128600, 0).UTC())
	}
}

func TestRefusedWindowAcceptsClaudeRateLimitedStreamWithBenignStderr(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	streamPath := filepath.Join(tmpDir, "stream.jsonl")
	reportPath := filepath.Join(tmpDir, "report.md")
	stream := "" +
		"yolo: claude: replaced or cleared AWS_ACCESS_KEY_ID\n" +
		`{"type":"system","subtype":"init","session_id":"sess-1","model":"claude-sonnet-4-5-20250929"}` + "\n" +
		`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1796449800,"rateLimitType":"five_hour","utilization":1.0}}` + "\n" +
		`{"type":"assistant","message":{"id":"msg_err","model":"<synthetic>","role":"assistant","usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"content":[{"type":"text","text":"You've hit your 5-hour limit"}]},"error":"rate_limit","is_api_error_message":true,"api_error_status":429,"api_error":"usage_limit_reached"}` + "\n" +
		`{"type":"result","subtype":"success","is_error":true,"num_turns":1,"duration_ms":937,"duration_api_ms":0,"total_cost_usd":0,"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"api_error_status":429,"api_error_type":"rate_limit_error","api_error":"usage_limit_reached","result":"You've hit your 5-hour limit","session_id":"sess-1"}` + "\n"
	if err := os.WriteFile(streamPath, []byte(stream), 0600); err != nil {
		t.Fatal(err)
	}
	extractClaudeRateLimitedReport(t, "claude-build", streamPath, reportPath)
	exit := 1
	rec := run.Record{
		State:      run.StateExited,
		ExitCode:   &exit,
		StderrTail: "yolo: claude: replaced or cleared AWS_ACCESS_KEY_ID",
		ArtifactRefs: []run.ArtifactRef{
			{Kind: "report", Ref: reportPath},
		},
	}
	kind, fraction, reset, ok := RefusedWindow(rec)
	wantReset := time.Unix(1796449800, 0).UTC()
	if !ok || kind != "five_hour" || fraction != 1 || !reset.Equal(wantReset) {
		t.Fatalf("RefusedWindow = (%q, %v, %v, %v), want (five_hour, 1, %v, true)", kind, fraction, reset, ok, wantReset)
	}
}

func TestRecordBackendWindowRaisesUnknownBackendStateAlarm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		write bool
		body  string
	}{
		{name: "unreadable", write: false},
		{name: "headerless", write: true, body: "rate limit kind: five_hour\nstatus: rejected\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			storePath := filepath.Join(dir, "store.db")
			s, err := store.Open(ctx, storePath, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			reportPath := filepath.Join(dir, "report.md")
			if tc.write {
				if err := os.WriteFile(reportPath, []byte(tc.body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			exit := 1
			rec := run.Record{
				RunID:        "run-1",
				Backend:      "pi",
				State:        run.StateExited,
				ExitCode:     &exit,
				ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
			}
			if err := RecordBackendWindow(ctx, storePath, func() time.Time { return now }, rec, nil, nil); err != nil {
				t.Fatalf("RecordBackendWindow: %v", err)
			}
			r, err := store.OpenRead(ctx, storePath)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			var active []alarms.Alarm
			if err := r.ReadTx(ctx, func(rd *store.Reader) error {
				var err error
				active, err = alarms.Read(rd, now, nil)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if len(active) != 1 || active[0].Kind != alarms.UnknownBackendState || active[0].Backend != "pi" {
				t.Fatalf("alarms = %+v, want one %s alarm for pi", active, alarms.UnknownBackendState)
			}
		})
	}
}

func TestBackendClosureWindowGenRefusesStaleExpiryAndProbe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	writeReport := func(reset time.Time) string {
		p := filepath.Join(dir, fmt.Sprintf("report-%d.md", reset.Unix()))
		body := fmt.Sprintf("# run report\nrate limit kind: five_hour\nfraction: 1\nstatus: rejected\nreset: %d\n---\n", reset.Unix())
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	exit := 1
	r1 := writeReport(now.Add(10 * time.Minute))
	rec1 := run.Record{RunID: "run-1", Backend: "pi", State: run.StateExited, ExitCode: &exit, ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: r1}}}
	if err := RecordBackendWindow(ctx, storePath, func() time.Time { return now }, rec1, nil, nil); err != nil {
		t.Fatal(err)
	}

	// Verify window_gen starts at 1 and state is closed.
	var gen int64
	var state string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT window_gen, closure_state FROM backend_windows WHERE backend='pi'`).Scan(&gen, &state)
	}); err != nil {
		t.Fatal(err)
	}
	if gen != 1 || state != BackendClosureClosed {
		t.Fatalf("got (%d, %q), want (1, %q)", gen, state, BackendClosureClosed)
	}

	// A newer refusal on the same backend increments window_gen to 2.
	r2 := writeReport(now.Add(20 * time.Minute))
	rec2 := run.Record{RunID: "run-2", Backend: "pi", State: run.StateExited, ExitCode: &exit, ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: r2}}}
	if err := RecordBackendWindow(ctx, storePath, func() time.Time { return now }, rec2, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT window_gen, closure_state FROM backend_windows WHERE backend='pi'`).Scan(&gen, &state)
	}); err != nil {
		t.Fatal(err)
	}
	if gen != 2 || state != BackendClosureClosed {
		t.Fatalf("after newer refusal: got (%d, %q), want (2, %q)", gen, state, BackendClosureClosed)
	}

	// Stale probe clear with window_gen=1 must be refused.
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		return ReopenBackendWindowWithGen(tx, "pi", 1, 99, now.Add(time.Minute))
	})
	var refErr *statemachine.RefusalError
	if !errors.As(err, &refErr) {
		t.Fatalf("stale ReopenBackendWindowWithGen err = %v, want *statemachine.RefusalError", err)
	}

	// Stale timer expiry with window_gen=1 after reset_at must also be refused.
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		return ExpireBackendWindow(tx, "pi", 1, now.Add(30*time.Minute))
	})
	if !errors.As(err, &refErr) {
		t.Fatalf("stale ExpireBackendWindow err = %v, want *statemachine.RefusalError", err)
	}

	// Timer expiry with matching window_gen=2 before reset_at is refused.
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		return ExpireBackendWindow(tx, "pi", 2, now.Add(5*time.Minute))
	})
	if !errors.As(err, &refErr) {
		t.Fatalf("early ExpireBackendWindow err = %v, want *statemachine.RefusalError", err)
	}

	// Timer expiry with matching window_gen=2 after reset_at succeeds and moves closed -> open (window_gen=3).
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return ExpireBackendWindow(tx, "pi", 2, now.Add(30*time.Minute))
	}); err != nil {
		t.Fatalf("matching ExpireBackendWindow: %v", err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT window_gen, closure_state FROM backend_windows WHERE backend='pi'`).Scan(&gen, &state)
	}); err != nil {
		t.Fatal(err)
	}
	if gen != 3 || state != BackendClosureOpen {
		t.Fatalf("after expiry: got (%d, %q), want (3, %q)", gen, state, BackendClosureOpen)
	}
}

func TestCloseBackendWindowTxRefreshesClosedGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	closeWindow := func(reset time.Time) {
		t.Helper()
		if err := db.WriteTx(ctx, func(tx *store.Tx) error {
			return closeBackendWindowTx(tx, "pi", "five_hour", 1, reset, "run-1", at)
		}); err != nil {
			t.Fatal(err)
		}
	}
	closeWindow(at.Add(time.Hour))
	reset := at.Add(2 * time.Hour)
	closeWindow(reset)
	closeWindow(at.Add(90 * time.Minute)) // An older refusal must not replace this window.
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		var gen, resetAt int64
		var state string
		if err := r.QueryRow(`SELECT window_gen, reset_at, closure_state FROM backend_windows WHERE backend='pi'`).Scan(&gen, &resetAt, &state); err != nil {
			return err
		}
		if gen != 2 || resetAt != reset.UnixMilli() || state != BackendClosureClosed {
			return fmt.Errorf("after refresh: generation %d, reset %d, state %q", gen, resetAt, state)
		}
		var transitions int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND object_type='backend_windows' AND object_id='pi' AND revision=2 AND json_extract(payload, '$.from')='closed' AND json_extract(payload, '$.to')='closed'`, statemachine.TransitionKind).Scan(&transitions); err != nil {
			return err
		}
		if transitions != 1 {
			return fmt.Errorf("refresh transitions recorded = %d, want 1", transitions)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reopen := func(gen int64) error {
		return db.WriteTx(ctx, func(tx *store.Tx) error {
			return ReopenBackendWindowWithGen(tx, "pi", gen, 99, at)
		})
	}
	var refusal *statemachine.RefusalError
	if err := reopen(1); !errors.As(err, &refusal) {
		t.Fatalf("stale reopen: %v, want *statemachine.RefusalError", err)
	}
	if err := reopen(2); err != nil {
		t.Fatalf("matching reopen: %v", err)
	}
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		var gen int64
		var state string
		if err := r.QueryRow(`SELECT window_gen, closure_state FROM backend_windows WHERE backend='pi'`).Scan(&gen, &state); err != nil {
			return err
		}
		if gen != 3 || state != BackendClosureOpen {
			return fmt.Errorf("after reopen: generation %d, state %q", gen, state)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A Claude 5-hour refusal can arrive as a rejected rate_limit_event without a
// utilization figure. The extracted report must still read as a refused window
// (fraction 1), or the post-gate reader falls through to judge-unreadable.
func TestRefusedWindowAcceptsClaudeRejectedWindowWithoutUtilization(t *testing.T) {
	t.Parallel()
	streamPath := filepath.Join(t.TempDir(), "stream.jsonl")
	reportPath := filepath.Join(t.TempDir(), "report.md")
	stream := "" +
		`{"type":"system","subtype":"init","session_id":"sess-1","model":"claude-sonnet-4-5-20250929"}` + "\n" +
		`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1796449800,"rateLimitType":"five_hour"}}` + "\n" +
		`{"type":"assistant","message":{"id":"msg_err","model":"<synthetic>","role":"assistant","usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"content":[{"type":"text","text":"You've hit your 5-hour limit"}]},"error":"rate_limit","is_api_error_message":true,"api_error_status":429,"api_error":"usage_limit_reached"}` + "\n" +
		`{"type":"result","subtype":"success","is_error":true,"num_turns":1,"total_cost_usd":0,"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"api_error_status":429,"api_error_type":"rate_limit_error","api_error":"usage_limit_reached","result":"You've hit your 5-hour limit","session_id":"sess-1"}` + "\n"
	if err := os.WriteFile(streamPath, []byte(stream), 0600); err != nil {
		t.Fatal(err)
	}
	extractClaudeRateLimitedReport(t, "claude-build", streamPath, reportPath)
	exit := 1
	rec := run.Record{State: run.StateExited, ExitCode: &exit, ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}}}
	kind, fraction, reset, ok := RefusedWindow(rec)
	wantReset := time.Unix(1796449800, 0).UTC()
	if !ok || kind != "five_hour" || fraction != 1 || !reset.Equal(wantReset) {
		t.Fatalf("RefusedWindow = (%q, %v, %v, %v), want (five_hour, 1, %v, true)", kind, fraction, reset, ok, wantReset)
	}
}
