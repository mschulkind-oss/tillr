package restart

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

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
