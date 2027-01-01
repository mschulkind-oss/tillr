package bench

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func snapshotFixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "base", "--allow-empty"}} {
		if _, err := git(t.Context(), root, nil, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(root, ".tillr", "state.db")
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
 CREATE TABLE items(item_id TEXT PRIMARY KEY, title TEXT, task TEXT, body_ref TEXT);
 INSERT INTO items VALUES ('item-a','Replay me','Reproduce the bug','');
 CREATE TABLE item_criteria(item_id TEXT, criterion_id TEXT, text TEXT);
 INSERT INTO item_criteria VALUES ('item-a','test','The failure stays fixed');
 CREATE TABLE request_amendments(item_id TEXT, seq INTEGER, statement_json TEXT);
 INSERT INTO request_amendments VALUES ('item-a',1,'{"summary":"Narrow scope"}');
 CREATE TABLE runs(run_id TEXT PRIMARY KEY, item_id TEXT, started_at INTEGER, state TEXT, artifact_refs TEXT);
 INSERT INTO runs VALUES ('run-a','item-a',10,'finished','[{"kind":"log","ref":"missing.log"}]');
 CREATE TABLE events(seq INTEGER PRIMARY KEY, ts INTEGER, kind TEXT, object_type TEXT, object_id TEXT, revision INTEGER, payload TEXT);
 INSERT INTO events VALUES (1,1,'item.add','item','item-a',NULL,'{}'),
  (2,2,'run.allocate','run','run-a',NULL,'{}'),
  (3,3,'drain.refusal','run','run-a',NULL,'{"base_sha":"base","head_sha":"candidate"}'),
  (4,4,'drain.obstacle-hold','item','item-a',NULL,'{"run_id":"run-a"}'),
  (5,5,'item.decision','decision','decision-a',NULL,'{"scope":{"kind":"items","ref":"item-x, item-a, item-z"}}'),
  (6,6,'run.allocate','run','run-b',NULL,'{}'),
  (7,11,'land.landing','landing','landing-a',NULL,'{"item_id":"item-a","run_id":"unprojected","base_sha":"b2","head_sha":"c2"}');`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return root, path
}

func TestClosedLoopSnapshot(t *testing.T) {
	root, path := snapshotFixture(t)
	read := func(path string) []byte {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := read(path)
	capture := func() (closedLoopSnapshot, []byte) {
		t.Helper()
		out := filepath.Join(t.TempDir(), "bundle")
		if err := CaptureClosedLoopSnapshot(t.Context(), root, "item-a", out); err != nil {
			t.Fatal(err)
		}
		var snapshot closedLoopSnapshot
		if err := json.Unmarshal(read(filepath.Join(out, "snapshot.json")), &snapshot); err != nil {
			t.Fatal(err)
		}
		return snapshot, read(filepath.Join(out, "events.jsonl"))
	}
	first, log := capture()
	second, again := capture()
	if len(first.InputDigest) != 64 || first.InputDigest != second.InputDigest || !bytes.Equal(log, again) || !bytes.Equal(before, read(path)) {
		t.Fatal("capture changed input identity, event log or database")
	}
	if first.SchemaVersion != 1 || first.CapturedAt.IsZero() || len(first.RepoHead) != 40 || first.Item["task"] != "Reproduce the bug" || len(first.Amendments) != 1 || len(first.Criteria) != 1 {
		t.Fatalf("snapshot = %+v", first)
	}
	if len(first.Events) != 6 || first.Events[3].Seq != 4 || first.Events[4].Seq != 5 || first.Events[5].Seq != 7 || bytes.Count(log, []byte("\n")) != 6 {
		t.Fatalf("events = %s", log)
	}
	if len(first.Attempts) != 2 || first.Attempts[0].BaseSHA != "base" || first.Attempts[0].CandidateSHA != "candidate" || first.Attempts[1].RunID != "unprojected" || first.Attempts[1].CandidateSHA != "c2" {
		t.Fatalf("attempts = %+v", first.Attempts)
	}
	if !strings.Contains(strings.Join(first.Omissions, "\n"), "run-a: log artifact unavailable") || !strings.Contains(strings.Join(first.Omissions, "\n"), "unprojected: run metadata unavailable") {
		t.Fatalf("omissions = %v", first.Omissions)
	}
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.Exec(`UPDATE items SET task='changed'`); err != nil {
		t.Fatal(err)
	}
	changed, _ := capture()
	if changed.InputDigest == first.InputDigest {
		t.Fatal("changed brief preserved input digest")
	}
}

func TestClosedLoopSnapshotMissingItem(t *testing.T) {
	root, _ := snapshotFixture(t)
	out := filepath.Join(t.TempDir(), "bundle")
	if err := CaptureClosedLoopSnapshot(t.Context(), root, "other", out); err == nil || !strings.Contains(err.Error(), "item \"other\" not found") {
		t.Fatalf("missing item: %v", err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("missing item created a bundle: %v", err)
	}
}

func TestClosedLoopSnapshotReadsLiveWAL(t *testing.T) {
	root, path := snapshotFixture(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; UPDATE items SET task='committed in WAL'`); err != nil {
		t.Fatal(err)
	}
	walPath := path + "-wal"
	wal, err := os.ReadFile(walPath)
	if err != nil || len(wal) == 0 {
		t.Fatalf("fixture WAL: %d bytes, %v", len(wal), err)
	}
	out := filepath.Join(t.TempDir(), "bundle")
	if err := CaptureClosedLoopSnapshot(t.Context(), root, "item-a", out); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(out, "snapshot.json"))
	if err != nil || !bytes.Contains(raw, []byte(`"brief": "committed in WAL"`)) {
		t.Fatalf("WAL edit not captured: %s (%v)", raw, err)
	}
	if after, err := os.ReadFile(walPath); err != nil || !bytes.Equal(wal, after) {
		t.Fatalf("capture changed WAL: %v", err)
	}
}

func TestClosedLoopSnapshotReadsClosedWAL(t *testing.T) {
	root, path := snapshotFixture(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; UPDATE items SET task='checkpointed brief'`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	assertNoSidecars := func() {
		t.Helper()
		for _, suffix := range []string{"-wal", "-shm"} {
			if _, err := os.Stat(path + suffix); !os.IsNotExist(err) {
				t.Fatalf("expected no %s sidecar: %v", suffix, err)
			}
		}
	}
	assertNoSidecars()
	snapshot := captureSnapshot(t, root)
	assertNoSidecars()
	if snapshot.Brief != "checkpointed brief" {
		t.Fatalf("brief = %q", snapshot.Brief)
	}
}

func TestClosedLoopSnapshotCapturesCallOfferedSHAs(t *testing.T) {
	root, path := snapshotFixture(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO events VALUES (8,12,'call.offered','call','call-a',NULL,
		'{"item_id":"item-a","run_id":"run-a","base":"offer-base","commit":"offer-commit"}');`); err != nil {
		t.Fatal(err)
	}
	snapshot := captureSnapshot(t, root)
	if len(snapshot.Attempts) != 2 || snapshot.Attempts[0].RunID != "run-a" || snapshot.Attempts[0].BaseSHA != "offer-base" || snapshot.Attempts[0].CandidateSHA != "offer-commit" {
		t.Fatalf("attempts = %+v", snapshot.Attempts)
	}
}

func captureSnapshot(t *testing.T, root string) closedLoopSnapshot {
	t.Helper()
	out := filepath.Join(t.TempDir(), "bundle")
	if err := CaptureClosedLoopSnapshot(t.Context(), root, "item-a", out); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(out, "snapshot.json"))
	if err != nil {
		t.Fatal(err)
	}
	var snapshot closedLoopSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}
