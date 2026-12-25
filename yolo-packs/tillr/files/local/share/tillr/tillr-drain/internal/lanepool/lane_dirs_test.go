package lanepool

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func laneDirStore(t *testing.T) (context.Context, string) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return ctx, path
}

func TestLaneDirsStageAndReclaim(t *testing.T) {
	ctx, storePath := laneDirStore(t)
	root := t.TempDir()
	path := filepath.Join(root, "item-a")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	at := time.UnixMilli(100)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return UpsertLaneDir(tx, LaneDir{LaneID: "item-a", ItemID: "item-a", Path: path, State: "active", UpdatedAt: at})
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	dirs, err := ListLaneDirs(ctx, storePath, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) != 1 || dirs[0].LaneID != "item-a" || !dirs[0].UpdatedAt.Equal(at) {
		t.Fatalf("ListLaneDirs = %+v", dirs)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := DeleteIndexedLaneDir(ctx, storePath, "item-a"); err != nil {
		t.Fatal(err)
	}
	dirs, err = ListLaneDirs(ctx, storePath, root)
	if err != nil || len(dirs) != 0 {
		t.Fatalf("after reclaim: dirs=%+v err=%v", dirs, err)
	}
}

func TestLaneDirsOneTimeBackfillAndFlatPerSweepWork(t *testing.T) {
	ctx, storePath := laneDirStore(t)
	root := t.TempDir()
	if err := ReconcileLaneDirs(ctx, storePath, root); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(root, "item-active")
	if err := os.Mkdir(active, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 250; i++ {
		if err := os.Mkdir(filepath.Join(root, "historical-"+time.Duration(i).String()), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return UpsertLaneDir(tx, LaneDir{LaneID: "item-active", Path: active})
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	oldReadDir, oldStat := laneDirReadDir, laneDirStat
	readDirs, stats := 0, 0
	laneDirReadDir = func(name string) ([]os.DirEntry, error) {
		readDirs++
		return oldReadDir(name)
	}
	laneDirStat = func(name string) (os.FileInfo, error) {
		stats++
		return oldStat(name)
	}
	t.Cleanup(func() { laneDirReadDir, laneDirStat = oldReadDir, oldStat })

	dirs, err := ListLaneDirs(ctx, storePath, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) != 1 || dirs[0].LaneID != "item-active" {
		t.Fatalf("dirs = %+v", dirs)
	}
	if readDirs != 0 || stats != 1 {
		t.Fatalf("filesystem work = ReadDir %d, Stat %d; want 0, 1 despite historical entries", readDirs, stats)
	}
	dirs, err = ReadLaneDirs(ctx, storePath, root)
	if err != nil || len(dirs) != 1 || dirs[0].LaneID != "item-active" {
		t.Fatalf("read-only dirs = %+v, %v", dirs, err)
	}
	if readDirs != 0 || stats != 2 {
		t.Fatalf("read-only filesystem work = ReadDir %d, Stat %d; want 0, 1 additional Stat", readDirs, stats)
	}
}

func TestLaneDirsBackfillIsDeterministicAndDropsENOENT(t *testing.T) {
	ctx, storePath := laneDirStore(t)
	root := t.TempDir()
	for _, name := range []string{"item-z", "item-a", "lane-2"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := ReconcileLaneDirs(ctx, storePath, root); err != nil {
		t.Fatal(err)
	}
	dirs, err := ListLaneDirs(ctx, storePath, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) != 3 || dirs[0].LaneID != "item-a" || dirs[1].LaneID != "item-z" || dirs[2].LaneID != "lane-2" {
		t.Fatalf("deterministic backfill = %+v", dirs)
	}
	if err := os.Remove(filepath.Join(root, "item-z")); err != nil {
		t.Fatal(err)
	}
	dirs, err = ListLaneDirs(ctx, storePath, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) != 2 {
		t.Fatalf("ENOENT rows retained: %+v", dirs)
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var n int
		if err := r.QueryRow(`SELECT count(*) FROM lane_dirs WHERE lane_id='item-z'`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("stale lane row count = %d", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLaneDirsPreservedRowsRemainIndexed(t *testing.T) {
	ctx, storePath := laneDirStore(t)
	root := t.TempDir()
	path := filepath.Join(root, "item-held")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := UpsertLaneDir(tx, LaneDir{LaneID: "item-held", Path: path}); err != nil {
			return err
		}
		return MarkLaneDirPreserved(tx, "item-held", true, time.UnixMilli(2))
	}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	dirs, err := ListLaneDirs(ctx, storePath, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) != 1 || !dirs[0].Preserved {
		t.Fatalf("preserved dirs = %+v", dirs)
	}
}
