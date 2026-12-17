package heavyrun

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

// A heavy-proof failure whose log says the host ran out of space is environmental:
// it must not bisect to a FirstRed landing, auto-revert, or file a fixer.
func TestHeavyHostNoSpaceFailureSpawnsNoRevertOrFirstRed(t *testing.T) {
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	heavyCommit(t, root, "bad")
	logPath := filepath.Join(t.TempDir(), "unit.log")
	if err := os.WriteFile(logPath, []byte("write /tmp/go-build123/x.o: no space left on device\nFAIL\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := heavyFixture(t, root, func(_ context.Context, _, _ string) ([]HeavyCheck, error) {
		return []HeavyCheck{{CheckID: "unit", Result: "fail", Detail: "exit status 1", LogPath: logPath}}, nil
	})
	reverts, fixes := 0, 0
	runner.Revert = func(context.Context, string, string, []HeavyCheck, HeavyReplay) (RevertOutcome, error) {
		reverts++
		return RevertOutcome{}, nil
	}
	runner.Fix = func(context.Context, string, []HeavyCheck) error { fixes++; return nil }
	out, err := runner.Run(context.Background())
	if err == nil {
		t.Fatalf("host ENOSPC must end the proof as environmental, got outcome %+v", out)
	}
	var ce *CodeError
	if !errors.As(err, &ce) || ce.Code != record.ExitExternal {
		t.Fatalf("err=%v, want an external (environmental) fault", err)
	}
	if reverts != 0 || fixes != 0 {
		t.Fatalf("reverts=%d fixes=%d, want none for host ENOSPC", reverts, fixes)
	}
	if got := heavyGit(t, root, "for-each-ref", "--format=%(objectname)", GreenRef); got != base {
		t.Fatalf("green moved to %s", got)
	}
}

// A clean triage log must not hide ENOSPC in the full-output log: every available log is inspected.
func TestHeavyHostNoSpaceInFullLogAfterCleanTriageLogSpawnsNoRevert(t *testing.T) {
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	heavyCommit(t, root, "bad")
	dir := t.TempDir()
	refLog := filepath.Join(dir, "triage.log")
	fullLog := filepath.Join(dir, "full.log")
	if err := os.WriteFile(refLog, []byte("FAIL\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fullLog, []byte("write /tmp/go-build9/x.o: no space left on device\nFAIL\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := heavyFixture(t, root, func(_ context.Context, _, _ string) ([]HeavyCheck, error) {
		return []HeavyCheck{{CheckID: "unit", Result: "fail", Detail: "exit status 1", LogRef: refLog, LogPath: fullLog}}, nil
	})
	reverts, fixes := 0, 0
	runner.Revert = func(context.Context, string, string, []HeavyCheck, HeavyReplay) (RevertOutcome, error) {
		reverts++
		return RevertOutcome{}, nil
	}
	runner.Fix = func(context.Context, string, []HeavyCheck) error { fixes++; return nil }
	out, err := runner.Run(context.Background())
	if err == nil {
		t.Fatalf("ENOSPC in the full log must end the proof as environmental, got outcome %+v", out)
	}
	var ce *CodeError
	if !errors.As(err, &ce) || ce.Code != record.ExitExternal {
		t.Fatalf("err=%v, want an external (environmental) fault", err)
	}
	if reverts != 0 || fixes != 0 {
		t.Fatalf("reverts=%d fixes=%d, want none for host ENOSPC", reverts, fixes)
	}
}
