package mechanic

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr/store"
)

func restartFixture(t *testing.T, bin string) (string, RestartOptions) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	exe := filepath.Join(dir, "tillr-drain")
	if err := os.WriteFile(exe, []byte(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	return path, RestartOptions{
		StorePath: path, Role: restart.RoleDrain, Reason: "fixed binary", MechanicRunID: "run-m1",
		Candidate: func(context.Context) (string, error) { return exe, nil },
	}
}

func countKind(t *testing.T, path, where string, args ...any) int {
	t.Helper()
	s, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE `+where, args...).Scan(&n)
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRequestRestartFilesOnceAndRefusesDuplicateAndOtherRoles(t *testing.T) {
	path, opts := restartFixture(t, "v1")
	ctx := context.Background()
	req, err := RequestRestart(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if req.RequestedBy != "mechanic" || req.RunID != "run-m1" || req.CandidateDigest == "" {
		t.Fatalf("request = %+v", req)
	}
	if n := countKind(t, path, `kind = ? AND json_extract(payload,'$.requested_by') = 'mechanic'`, restart.RequestKind); n != 1 {
		t.Fatalf("requests = %d", n)
	}
	_, err = RequestRestart(ctx, opts)
	if err == nil || drainmodel.ExitCode(err) != 2 {
		t.Fatalf("duplicate err = %v", err)
	}
	opts.Role = restart.RoleView
	_, err = RequestRestart(ctx, opts)
	if err == nil || drainmodel.ExitCode(err) != 2 {
		t.Fatalf("view err = %v", err)
	}
	if n := countKind(t, path, `kind = ? AND json_extract(payload,'$.ability') = 'request-restart' AND json_extract(payload,'$.outcome') = 'ok'`, ActionKind); n != 1 {
		t.Fatalf("ok actions = %d", n)
	}
	if n := countKind(t, path, `kind = ? AND json_extract(payload,'$.ability') = 'request-restart' AND json_extract(payload,'$.outcome') = 'refused'`, ActionKind); n != 2 {
		t.Fatalf("refused actions = %d", n)
	}
	if n := countKind(t, path, `kind = ?`, restart.RequestKind); n != 1 {
		t.Fatalf("refusals must not file: requests = %d", n)
	}
}

func TestRequestRestartRefusesAlreadyCurrent(t *testing.T) {
	path, opts := restartFixture(t, "v1")
	exe, _ := opts.Candidate(context.Background())
	if err := restart.PublishBuild(context.Background(), path, restart.BuildFact{Role: restart.RoleDrain, Digest: restart.FileDigest(exe), PID: 1}); err != nil {
		t.Fatal(err)
	}
	_, err := RequestRestart(context.Background(), opts)
	if err == nil || drainmodel.ExitCode(err) != 2 {
		t.Fatalf("err = %v", err)
	}
	if n := countKind(t, path, `kind = ?`, restart.RequestKind); n != 0 {
		t.Fatalf("requests = %d", n)
	}
}
