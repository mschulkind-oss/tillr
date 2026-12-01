package policy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRefusedWindowRequiresPinnedHeaderAndRefusal(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		state      string
		exit       int
		want       bool
	}{
		{"spent", "rate limit kind: five_hour\nfraction: 1\nstatus: rejected\nreset: 1794794400\n---\n", run.StateExited, 1, true},
		{"undelimited body", "rate limit kind: five_hour\nfraction: 1\nstatus: rejected\nreset: 1794794400\n", run.StateExited, 1, false},
		{"body is not facts", "---\nrate limit kind: five_hour\nfraction: 1\nstatus: rejected\nreset: 1794794400\n", run.StateExited, 1, false},
		{"unknown fraction", "rate limit kind: five_hour\nfraction: unknown\nstatus: rejected\nreset: 1794794400\n---\n", run.StateExited, 1, false},
		{"malformed reset", "rate limit kind: five_hour\nfraction: 1\nstatus: rejected\nreset: nope\n---\n", run.StateExited, 1, false},
		{"not a refusal", "rate limit kind: five_hour\nfraction: 1\nstatus: rejected\nreset: 1794794400\n---\n", run.StateExited, 0, false},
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

func TestRefusedWindowAcceptsClaudeRateLimitedFixture(t *testing.T) {
	extractor := filepath.Join("..", "..", "..", "tillr-run", "backends", "claude", "extract-report")
	fixture := filepath.Join("..", "..", "..", "tillr-run", "backends", "claude", "testdata", "rate-limited.jsonl")
	reportPath := filepath.Join(t.TempDir(), "report.md")
	cmd := exec.Command(extractor, "--backend", "claude", "--model", "test-model", "--effort", "medium", "--exit-code", "1", "--out", reportPath, fixture)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("expected non-zero exit for incomplete rate-limited stream, got 0: %s", out)
	}
	exit := 1
	rec := run.Record{State: run.StateExited, ExitCode: &exit, ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}}}
	kind, fraction, reset, ok := RefusedWindow(rec)
	if !ok || kind != "five_hour" || fraction != 1.02 || !reset.Equal(time.Unix(1795128600, 0).UTC()) {
		t.Fatalf("RefusedWindow = (%q, %v, %v, %v), want (five_hour, 1.02, %v, true)", kind, fraction, reset, ok, time.Unix(1795128600, 0).UTC())
	}
}

func TestRecordBackendWindowRaisesUnknownBackendStateAlarm(t *testing.T) {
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
