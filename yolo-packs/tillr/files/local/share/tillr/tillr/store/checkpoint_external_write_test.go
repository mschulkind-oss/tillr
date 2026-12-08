package store

import (
	"context"
	"database/sql"
	"testing"
)

// An external process (such as tillr-run, tillr-watch, tillr-gate, or tillr-land) committing
// to the store during CheckpointOwner's unfenced bulk PASSIVE advances the WAL past
// CopiedFrames without incrementing this process's in-process writeQueue counter. Beat 2
// must detect the external frames and catch them up before restart-write so the WAL still
// restarts instead of growing monotonically across cycles.
func TestOwnerRestartsLogWhenExternalWriterCommitsDuringBulkPassive(t *testing.T) {
	path := cycleStore(t)
	ctx := context.Background()
	owner, err := OwnCheckpoints(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)

	// Open a raw connection that bypasses this process's writeQueue, simulating an
	// external process committing to state.db while bulk PASSIVE runs.
	extDB, err := sql.Open("sqlite", dsn(path, false, DefaultBusyTimeout))
	if err != nil {
		t.Fatal(err)
	}
	defer extDB.Close()
	extDB.SetMaxOpenConns(1)

	var extErr error
	wrote := false
	afterCheckpoint = func() {
		if wrote {
			return
		}
		wrote = true
		_, extErr = extDB.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES ('external-during-passive', '1')`)
	}
	defer func() { afterCheckpoint = nil }()

	c, err := owner.Checkpoint(ctx)
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if extErr != nil {
		t.Fatalf("external write during bulk PASSIVE: %v", extErr)
	}
	if !wrote {
		t.Fatal("afterCheckpoint hook did not run")
	}
	if !c.Restarted {
		t.Fatalf("Checkpoint with external write during bulk PASSIVE answered %+v, want Restarted=true", c)
	}
}
