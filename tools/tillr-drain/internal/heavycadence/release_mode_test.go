package heavycadence

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestReleaseModeStoreRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	st, err := ReadReleaseMode(ctx, storePath)
	if err != nil {
		t.Fatalf("initial ReadReleaseMode: %v", err)
	}
	if st.Enabled {
		t.Fatalf("initial Enabled = true, want false")
	}

	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	changes := 0
	changed, err := SetReleaseMode(ctx, storePath, true, "operator", "alice", t0, func(_ *store.Tx, prev *bool, next bool) error {
		changes++
		if prev != nil || !next {
			t.Fatalf("unexpected callback args: prev=%v next=%v", prev, next)
		}
		return nil
	})
	if err != nil || !changed || changes != 1 {
		t.Fatalf("enable: changed=%v changes=%d err=%v", changed, changes, err)
	}

	// Idempotent enable does not fire onChanged.
	changed, err = SetReleaseMode(ctx, storePath, true, "operator", "alice", t0.Add(time.Minute), func(_ *store.Tx, _ *bool, _ bool) error {
		changes++
		return nil
	})
	if err != nil || changed || changes != 1 {
		t.Fatalf("idempotent enable: changed=%v changes=%d err=%v", changed, changes, err)
	}

	st, err = ReadReleaseMode(ctx, storePath)
	if err != nil {
		t.Fatalf("ReadReleaseMode after enable: %v", err)
	}
	if !st.Enabled || st.Source != "operator" || st.UpdatedBy != "alice" {
		t.Fatalf("state = %+v", st)
	}

	changed, err = SetReleaseMode(ctx, storePath, false, "operator", "tillr-drain", t0.Add(2*time.Minute), func(_ *store.Tx, prev *bool, next bool) error {
		changes++
		if prev == nil || !*prev || next {
			t.Fatalf("unexpected disable args: prev=%v next=%v", prev, next)
		}
		return nil
	})
	if err != nil || !changed || changes != 2 {
		t.Fatalf("disable: changed=%v changes=%d err=%v", changed, changes, err)
	}

	st, err = ReadReleaseMode(ctx, storePath)
	if err != nil {
		t.Fatalf("ReadReleaseMode after disable: %v", err)
	}
	if st.Enabled {
		t.Fatalf("final Enabled = true, want false")
	}
}
