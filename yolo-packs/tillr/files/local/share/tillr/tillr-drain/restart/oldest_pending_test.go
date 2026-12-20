package restart

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// TestOldestPendingIDNamesStretchStart pins the oldest_pending_id contract the
// drain-restart-unanswered rule relies on: a request filed with nothing pending names
// itself, a later request names the oldest unanswered one, a superseded answer names
// the next oldest still pending, and the final answer leaves it empty.
func TestOldestPendingIDNamesStretchStart(t *testing.T) {
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "board.sqlite3")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	at := fixedRestartTime()
	r1, err := FileWithOptions(ctx, storePath, RoleDrain, at)
	if err != nil {
		t.Fatal(err)
	}
	if r1.OldestPendingID != r1.ID {
		t.Fatalf("first request oldest_pending_id = %q, want its own id %q", r1.OldestPendingID, r1.ID)
	}
	r2, err := FileWithOptions(ctx, storePath, RoleDrain, at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	r3, err := FileWithOptions(ctx, storePath, RoleDrain, at.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if r2.OldestPendingID != r1.ID || r3.OldestPendingID != r1.ID {
		t.Fatalf("later requests oldest_pending_id = %q, %q; want %q", r2.OldestPendingID, r3.OldestPendingID, r1.ID)
	}

	rs, err := NewRestarter(Restarter{
		Role:    RoleDrain,
		Store:   storePath,
		Running: Build{Line: "build-1", Digest: "digest-1"},
		Check:   func(context.Context, string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	latest := func() Answer {
		t.Helper()
		var state State
		st, err := store.OpenRead(ctx, storePath)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.ReadTx(ctx, func(r *store.Reader) error {
			var rErr error
			state, rErr = ReadState(r, RoleDrain)
			return rErr
		}); err != nil {
			t.Fatal(err)
		}
		if state.Latest == nil {
			t.Fatal("no answer recorded")
		}
		return *state.Latest
	}

	if err := rs.record(ctx, Answer{RequestID: r1.ID, Answer: AnswerSuperseded, FromBuild: "build-1", ToBuild: "build-1"}); err != nil {
		t.Fatal(err)
	}
	if got := latest().OldestPendingID; got != r2.ID {
		t.Fatalf("superseded answer oldest_pending_id = %q, want %q", got, r2.ID)
	}
	if err := rs.record(ctx, Answer{RequestID: r2.ID, Answer: AnswerSuperseded, FromBuild: "build-1", ToBuild: "build-1"}); err != nil {
		t.Fatal(err)
	}
	if got := latest().OldestPendingID; got != r3.ID {
		t.Fatalf("second superseded answer oldest_pending_id = %q, want %q", got, r3.ID)
	}
	if err := rs.record(ctx, Answer{RequestID: r3.ID, Answer: AnswerRestarted, FromBuild: "build-1", ToBuild: "build-2", ToDigest: "digest-2"}); err != nil {
		t.Fatal(err)
	}
	if got := latest().OldestPendingID; got != "" {
		t.Fatalf("final answer oldest_pending_id = %q, want empty", got)
	}

	r4, err := FileWithOptions(ctx, storePath, RoleDrain, at.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if r4.OldestPendingID != r4.ID {
		t.Fatalf("request after settlement oldest_pending_id = %q, want its own id %q", r4.OldestPendingID, r4.ID)
	}
}
