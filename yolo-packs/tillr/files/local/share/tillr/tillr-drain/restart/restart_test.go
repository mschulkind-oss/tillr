package restart

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

var errScenarioRed = errors.New("scenario suite failed")

func fixedRestartTime() time.Time {
	return time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
}

func writeTestFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o755)
}

func splitEnvKV(kv string) (string, string, bool) {
	return strings.Cut(kv, "=")
}

func TestNewRestarterRequiresCheckCallback(t *testing.T) {
	if _, err := NewRestarter(Restarter{Role: RoleDrain}); err == nil {
		t.Fatal("NewRestarter with nil Check succeeded, want error")
	}
	rs, err := NewRestarter(Restarter{
		Role:  RoleDrain,
		Check: func(context.Context, string) error { return nil },
	})
	if err != nil {
		t.Fatalf("NewRestarter with Check: %v", err)
	}
	if rs == nil {
		t.Fatal("NewRestarter returned nil")
	}

	unchecked := &Restarter{Role: RoleDrain}
	if _, _, err := unchecked.Settle(context.Background()); err == nil {
		t.Fatal("Settle with nil Check succeeded, want error")
	}
	if err := unchecked.Replace(context.Background(), Request{ID: "r1"}, nil, nil); err == nil {
		t.Fatal("Replace with nil Check succeeded, want error")
	}
}

func TestRestartHandoffAcceptsOlderSchemaWithoutMigrating(t *testing.T) {
	if store.SchemaVersion <= 1 {
		t.Skip("no older supported schema exists")
	}

	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "board.sqlite3")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	older := store.SchemaVersion - 1
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DELETE FROM schema_migrations`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES(?, 0)`, older)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	req, err := File(ctx, storePath, RoleDrain, fixedRestartTime())
	if err != nil {
		t.Fatalf("File across schema upgrade: %v", err)
	}
	assertSchemaVersion := func(want int) {
		t.Helper()
		reader, err := store.OpenRead(ctx, storePath)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		version, err := reader.SchemaVersion()
		if err != nil {
			t.Fatal(err)
		}
		if version != want {
			t.Fatalf("schema version = %d, want %d", version, want)
		}
	}
	assertSchemaVersion(older)

	rs := &Restarter{Store: storePath, Role: RoleDrain, Now: fixedRestartTime}
	want := Answer{
		RequestID: req.ID,
		Answer:    AnswerRestarted,
		FromBuild: "old",
		ToBuild:   "new",
	}
	if err := rs.Record(ctx, want); err != nil {
		t.Fatal(err)
	}

	got, err := AwaitAnswer(ctx, storePath, req.ID, time.Millisecond)
	if err != nil {
		t.Fatalf("AwaitAnswer across schema upgrade: %v", err)
	}
	if got.RequestID != req.ID || got.Answer != AnswerRestarted {
		t.Fatalf("answer = %+v, want restarted request %q", got, req.ID)
	}
	answers, err := ReadAnswers(ctx, storePath)
	if err != nil {
		t.Fatalf("ReadAnswers across schema upgrade: %v", err)
	}
	if answers[RoleDrain].RequestID != req.ID {
		t.Fatalf("latest drain answer = %+v, want request %q", answers[RoleDrain], req.ID)
	}
	assertSchemaVersion(older)
}

func TestOwingRefusesAnswerWithoutDigest(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "board.sqlite3")
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	rs, err := NewRestarter(Restarter{
		Role:    RoleDrain,
		Store:   storePath,
		Running: Build{Line: "build-2", Digest: "digest-2"},
		Check:   func(context.Context, string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.record(ctx, Answer{RequestID: "req-1", Answer: AnswerRestarted, FromBuild: "build-1", ToBuild: "build-2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rs.Owing(ctx); err == nil {
		t.Fatal("Owing succeeded on restarted answer without to_digest, want error")
	}
}

func TestScenarioAdmissionInSettleReplaceAndAdopt(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "board.sqlite3")
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	cand := filepath.Join(dir, "tillr-drain-next")
	if err := writeTestFile(cand, "next-binary"); err != nil {
		t.Fatal(err)
	}
	candDigest := FileDigest(cand)

	// 1. Failing ScenarioCheck refuses the restart.
	req1, err := File(ctx, storePath, RoleDrain, fixedRestartTime())
	if err != nil {
		t.Fatal(err)
	}
	rsRed, err := NewRestarter(Restarter{
		Store:      storePath,
		Role:       RoleDrain,
		Running:    Build{Line: "build-1", Digest: "old-digest"},
		Executable: cand,
		Disk:       FileDigest,
		Check:      func(context.Context, string) error { return nil },
		ScenarioCheck: func(context.Context, string, string) (string, error) {
			return "", errScenarioRed
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, replace, err := rsRed.Settle(ctx); err != nil || replace {
		t.Fatalf("Settle on red scenario = (replace=%v, err=%v), want (false, nil)", replace, err)
	}
	ans1, err := readAnswer(ctx, storePath, req1.ID)
	if err != nil || ans1 == nil || ans1.Answer != AnswerRefused {
		t.Fatalf("answer on red scenario = %+v, err=%v, want refused", ans1, err)
	}

	// 2. Recorded ScenarioAdmission admits Settle without calling ScenarioCheck,
	//    Replace passes TILLR_SCENARIO_RUN, and Adopt records ScenarioRun.
	const wantRun = "scenario-abc123-def456"
	if err := RecordScenarioAdmission(ctx, storePath, candDigest, "abc123", wantRun); err != nil {
		t.Fatal(err)
	}
	req2, err := File(ctx, storePath, RoleDrain, fixedRestartTime())
	if err != nil {
		t.Fatal(err)
	}
	rsGreen, err := NewRestarter(Restarter{
		Store:      storePath,
		Role:       RoleDrain,
		Running:    Build{Line: "build-1", Digest: "old-digest"},
		Executable: cand,
		Disk:       FileDigest,
		Check:      func(context.Context, string) error { return nil },
		ScenarioCheck: func(context.Context, string, string) (string, error) {
			t.Fatal("ScenarioCheck called despite recorded admission")
			return "", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	settledReq, replace, err := rsGreen.Settle(ctx)
	if err != nil || !replace || settledReq.ID != req2.ID {
		t.Fatalf("Settle on admitted build = (%q, %v, %v), want (%q, true, nil)", settledReq.ID, replace, err, req2.ID)
	}
	var gotEnv []string
	if err := rsGreen.Replace(ctx, settledReq, []string{cand}, func(_ string, _ []string, env []string) error {
		gotEnv = env
		return nil
	}); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	envMap := map[string]string{}
	for _, kv := range gotEnv {
		if k, v, ok := splitEnvKV(kv); ok {
			envMap[k] = v
		}
	}
	if envMap[ScenarioRunEnv] != wantRun {
		t.Fatalf("exec %s = %q, want %q", ScenarioRunEnv, envMap[ScenarioRunEnv], wantRun)
	}

	rsAdopted, err := NewRestarter(Restarter{
		Store:   storePath,
		Role:    RoleDrain,
		Running: Build{Line: "build-2", Digest: candDigest},
		Check:   func(context.Context, string) error { return nil },
		GetEnv:  func(k string) string { return envMap[k] },
	})
	if err != nil {
		t.Fatal(err)
	}
	adopted, err := rsAdopted.Adopt(ctx)
	if err != nil || !adopted {
		t.Fatalf("Adopt = (%v, %v), want (true, nil)", adopted, err)
	}
	ans2, err := readAnswer(ctx, storePath, req2.ID)
	if err != nil || ans2 == nil || ans2.Answer != AnswerRestarted || ans2.ScenarioRun != wantRun {
		t.Fatalf("adopted answer = %+v, err=%v, want restarted with scenario_run=%q", ans2, err, wantRun)
	}
}
