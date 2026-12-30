package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStatuslineCacheHitInvalidationAndFreshBypass(t *testing.T) {
	dir := t.TempDir()
	tillrDir := filepath.Join(dir, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(tillrDir, "state.db")
	// Write a non-SQLite dummy file: a cache hit must succeed without opening state.db.
	if err := os.WriteFile(storePath, []byte("not-a-db"), 0o644); err != nil {
		t.Fatal(err)
	}
	walPath := storePath + "-wal"
	if err := os.WriteFile(walPath, []byte("wal-v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	want := statuslinePayload{
		Revision:    shortStatuslineRevision(statuslineRevisionProvider()),
		Text:        "tillr stopped · 1 queued",
		Queued:      1,
		TargetLanes: 10,
		LoopActive:  false,
		Lanes:       []statuslineLane{{Lane: "l1", ItemID: "i1", Title: "one", State: "running"}, {Lane: "l2", ItemID: "i2", Title: "two", State: "running"}},
	}
	writeCachedStatusline(storePath, now, 12, want)

	// statuslineFace --json should serve from statusline.json without opening state.db.
	var out bytes.Buffer
	code := statuslineFace([]string{"--store", storePath, "--json", "--max-lanes", "1"}, &out)
	if code != 0 {
		t.Fatalf("statuslineFace cache hit exited %d", code)
	}
	var got statuslinePayload
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &got); err != nil {
		t.Fatalf("decode cached output: %v (%q)", err, out.String())
	}
	if got.Text != want.Text || len(got.Lanes) != 1 || got.Lanes[0].Lane != "l1" {
		t.Fatalf("unexpected cached payload: %+v", got)
	}

	// Expired TTL must miss (and fail trying to open dummy state.db).
	writeCachedStatusline(storePath, now.Add(-(statuslineCacheTTLMS+1000)*time.Millisecond), 12, want)
	if _, ok := readCachedStatusline(storePath, now, 12); ok {
		t.Fatal("expected expired cache snapshot to miss")
	}

	// Fresh snapshot invalidated when state.db-wal mtime changes.
	writeCachedStatusline(storePath, now, 12, want)
	if _, ok := readCachedStatusline(storePath, now, 12); !ok {
		t.Fatal("expected fresh cache snapshot to hit")
	}
	newTime := now.Add(2 * time.Second)
	if err := os.Chtimes(walPath, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	if _, ok := readCachedStatusline(storePath, now, 12); ok {
		t.Fatal("expected cache snapshot to miss after WAL mtime change")
	}

	// --fresh bypasses valid cache and tries to open dummy state.db (returning non-zero).
	writeCachedStatusline(storePath, now, 12, want)
	out.Reset()
	if code := statuslineFace([]string{"--store", storePath, "--json", "--fresh"}, &out); code == 0 {
		t.Fatal("expected --fresh to bypass cache and fail on dummy state.db")
	}
}
