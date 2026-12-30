package restart

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr/store"
)

// storeAtSchema makes a store recorded at version. Below the current schema it also lacks
// what schema 10 added: a store that only has its version row rewound still has the
// projection tables and hides a projection written too early.
func storeAtSchema(t *testing.T, version int) string {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if version < store.SchemaVersion {
			if _, err := tx.Exec(`DROP TABLE active_item_pending_events;
				DROP TABLE active_item_work;
				DROP INDEX events_pending_item;
				DELETE FROM meta WHERE key IN ('projection_head_seq', 'pending_projection_rebuild_v2')
					OR key LIKE 'schema.applied.%'`); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM schema_migrations`); err != nil || version == 0 {
			return err
		}
		_, err := tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES(?, 0)`, version)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// assertUnmigrated fails if the store left version or gained anything schema 10 projects.
func assertUnmigrated(t *testing.T, path string, version int) {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, err := s.SchemaVersion(); err != nil || got != version {
		t.Errorf("schema version = %d (%v), want %d", got, err, version)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var n int
		if err := r.QueryRow(`SELECT (SELECT count(*) FROM sqlite_master WHERE name IN ('active_item_work', 'active_item_pending_events'))
			+ (SELECT count(*) FROM meta WHERE key = 'projection_head_seq')`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Errorf("the unmigrated store gained %d schema 10 projection tables or keys", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFilingLeavesOlderStoreUnmigrated(t *testing.T) {
	older := store.SchemaVersion - 1
	path := storeAtSchema(t, older)
	if _, err := File(context.Background(), path, RoleDrain, fixedRestartTime()); err != nil {
		t.Fatal(err)
	}
	assertUnmigrated(t, path, older)
}

func TestHandoffRefusesUnsupportedSchemas(t *testing.T) {
	ctx := context.Background()
	for _, version := range []int{0, store.SchemaVersion + 1} {
		path := storeAtSchema(t, version)
		if _, err := File(ctx, path, RoleDrain, fixedRestartTime()); err == nil {
			t.Errorf("schema %d: File succeeded", version)
		}
		if _, err := AwaitAnswer(ctx, path, "restart-drain-1", time.Millisecond); err == nil {
			t.Errorf("schema %d: AwaitAnswer succeeded", version)
		}
		if _, err := ReadAnswers(ctx, path); err == nil {
			t.Errorf("schema %d: ReadAnswers succeeded", version)
		}
	}
}

func TestAwaitAnswerSpansTheMigration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	path := storeAtSchema(t, store.SchemaVersion-1)
	req, err := File(ctx, path, RoleDrain, fixedRestartTime())
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		answer Answer
		err    error
	}
	done := make(chan result, 1)
	before := store.SQLQueriesIssued()
	go func() {
		answer, err := AwaitAnswer(ctx, path, req.ID, time.Millisecond)
		done <- result{answer, err}
	}()
	// Each poll issues one counted query, so a second one means the first poll read the
	// unmigrated store and came back pending.
	for store.SQLQueriesIssued() < before+2 {
		select {
		case r := <-done:
			t.Fatalf("AwaitAnswer returned before the migration: %+v, %v", r.answer, r.err)
		case <-ctx.Done():
			t.Fatal("AwaitAnswer never polled the unmigrated store")
		case <-time.After(time.Millisecond):
		}
	}
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rs := &Restarter{Store: path, Role: RoleDrain, Now: fixedRestartTime}
	if err := rs.Record(ctx, Answer{RequestID: req.ID, Answer: AnswerRestarted, FromBuild: "old", ToBuild: "new"}); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || r.answer.RequestID != req.ID || r.answer.Answer != AnswerRestarted {
		t.Fatalf("AwaitAnswer = %+v, %v; want restarted for %s", r.answer, r.err, req.ID)
	}
	if got, err := s.SchemaVersion(); err != nil || got != store.SchemaVersion {
		t.Errorf("schema version = %d (%v), want %d", got, err, store.SchemaVersion)
	}
}

// A replacement whose migration would fail is refused, and the running loop keeps a store
// it can still write.
func TestFailedMigrationPreflightRefusesReplacement(t *testing.T) {
	ctx := context.Background()
	older := store.SchemaVersion - 1
	path := storeAtSchema(t, older)
	s, err := store.Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	// A view under the table's name makes the replacement's own DDL fail.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE VIEW active_item_pending_events AS SELECT 1 AS seq`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	candidate := filepath.Join(t.TempDir(), "tillr-drain-next")
	if err := writeTestFile(candidate, "next-binary"); err != nil {
		t.Fatal(err)
	}
	req, err := File(ctx, path, RoleDrain, fixedRestartTime())
	if err != nil {
		t.Fatal(err)
	}
	rs, err := NewRestarter(Restarter{
		Store: path, Role: RoleDrain, Executable: candidate, Disk: FileDigest, Now: fixedRestartTime,
		Running: Build{Line: "build-1", Digest: "old-digest"},
		Check:   func(ctx context.Context, _ string) error { return store.CheckMigration(ctx, path) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, replace, err := rs.Settle(ctx); err != nil || replace {
		t.Fatalf("Settle = (replace=%v, err=%v), want (false, nil)", replace, err)
	}
	answer, err := AwaitAnswer(ctx, path, req.ID, time.Millisecond)
	if err != nil || answer.Answer != AnswerRefused {
		t.Fatalf("answer = %+v, %v; want refused", answer, err)
	}
	r, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if got, err := r.SchemaVersion(); err != nil || got != older {
		t.Errorf("schema version = %d (%v), want %d", got, err, older)
	}
}
