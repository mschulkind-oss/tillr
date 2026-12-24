package watch

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func TestTelemetryDBPathTier2Storage(t *testing.T) {
	root := t.TempDir()
	statePath := filepath.Join(root, ".tillr", "state.db")
	if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[storage]\nscratch_dir = \"scratch\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_SCRATCH_DIR", "")
	want := filepath.Join(root, "scratch", settings.RepoStorageScope(root), "telemetry.db")
	if got := telemetryDBPath(statePath); got != want {
		t.Fatalf("telemetryDBPath = %q, want %q", got, want)
	}
}

func TestTillrStoreSourceMergesSiblingTelemetryDB(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.db")

	const stateKind = "watch-test.telemetry-merge"
	_ = event.Register(stateKind, "watch-test")

	s, err := store.Open(ctx, statePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		id := "sess-1"
		_, err := tx.Append(event.Event{
			Kind:       stateKind,
			ObjectType: "session",
			ObjectID:   &id,
			At:         base,
			Payload:    []byte(`{"session_id":"sess-1"}`),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Create sibling telemetry.db with drain.loop-pass and drain.process-cpu samples.
	telPath := filepath.Join(dir, "telemetry.db")
	telDB, err := sql.Open("sqlite", telPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := telDB.ExecContext(ctx, `
CREATE TABLE telemetry_samples (
	seq         INTEGER PRIMARY KEY AUTOINCREMENT,
	ts          INTEGER NOT NULL,
	kind        TEXT NOT NULL,
	object_type TEXT NOT NULL DEFAULT '',
	object_id   TEXT NOT NULL DEFAULT '',
	subject_key TEXT NOT NULL DEFAULT '',
	payload     TEXT NOT NULL DEFAULT '{}'
);
INSERT INTO telemetry_samples (ts, kind, object_type, object_id, subject_key, payload)
VALUES (?, 'drain.loop-pass', 'session', 'sess-1', 'sess-1', '{"session_id":"sess-1","wall_ms":15}'),
       (?, 'drain.process-cpu', 'session', 'sess-1', 'sess-1', '{"session_id":"sess-1","max_cpu_percent":92,"max_role":"drain-loop"}');
`, base.Add(time.Minute).UnixMilli(), base.Add(2*time.Minute).UnixMilli()); err != nil {
		telDB.Close()
		t.Fatal(err)
	}
	if err := telDB.Close(); err != nil {
		t.Fatal(err)
	}

	src := NewTillrStoreSource(s)
	src.Clock = func() time.Time { return base.Add(3 * time.Minute) }

	// WatchTargets includes both state.db-wal and telemetry.db-wal when telemetry.db exists.
	targets, _ := src.WatchTargets()
	if len(targets) != 2 || targets[0] != statePath+"-wal" || targets[1] != telPath+"-wal" {
		t.Fatalf("WatchTargets = %v, want [%s-wal %s-wal]", targets, statePath, telPath)
	}

	// Cross-tier ReadWindow merges state.db and telemetry.db in timestamp order.
	obs, _, _, err := src.ReadWindow(ctx, base.Add(-time.Minute).UnixMilli(), []string{stateKind, "drain.loop-pass", "drain.process-cpu"})
	if err != nil {
		t.Fatalf("ReadWindow: %v", err)
	}
	if len(obs) != 3 {
		t.Fatalf("ReadWindow got %d observations, want 3: %+v", len(obs), obs)
	}
	if obs[0].Kind != stateKind || obs[1].Kind != "drain.loop-pass" || obs[2].Kind != "drain.process-cpu" {
		t.Fatalf("unexpected merged order: %q, %q, %q", obs[0].Kind, obs[1].Kind, obs[2].Kind)
	}
	if obs[1].Seq <= telemetrySeqOffset || obs[2].Seq <= telemetrySeqOffset {
		t.Fatalf("expected telemetry seqs above offset %d, got %d and %d", telemetrySeqOffset, obs[1].Seq, obs[2].Seq)
	}
	if obs[1].Lookup("object_id") != "sess-1" || obs[2].Lookup("max_role") != "drain-loop" {
		t.Fatalf("unexpected decoded fields: obs[1]=%+v obs[2]=%+v", obs[1].Fields, obs[2].Fields)
	}
}

func TestTillrStoreSourceReadsSlice1TelemetryDBWithoutCompatColumns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.db")
	s, err := store.Open(ctx, statePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	telDB, err := sql.Open("sqlite", filepath.Join(dir, "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = telDB.ExecContext(ctx, `CREATE TABLE telemetry_samples (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  kind TEXT NOT NULL,
  subject_key TEXT NOT NULL DEFAULT '',
  ts_ms INTEGER NOT NULL,
  value REAL NOT NULL,
  is_error INTEGER NOT NULL DEFAULT 0,
  payload TEXT NOT NULL DEFAULT '{}'
);
INSERT INTO telemetry_samples (ts_ms, kind, subject_key, value, payload)
VALUES (?, 'drain.loop-pass', 'sess-slice1', 12, '{"session_id":"sess-slice1","wall_ms":12}')`, base.UnixMilli())
	if err != nil {
		_ = telDB.Close()
		t.Fatal(err)
	}
	if err := telDB.Close(); err != nil {
		t.Fatal(err)
	}

	src := NewTillrStoreSource(s)
	src.Clock = func() time.Time { return base.Add(time.Minute) }
	obs, _, _, err := src.ReadWindow(ctx, base.Add(-time.Minute).UnixMilli(), []string{"drain.loop-pass"})
	if err != nil {
		t.Fatalf("ReadWindow Slice-1 telemetry.db: %v", err)
	}
	if len(obs) != 1 || obs[0].TS != base.UnixMilli() || obs[0].Lookup("session_id") != "sess-slice1" {
		t.Fatalf("ReadWindow Slice-1 got %+v, want one observation", obs)
	}
}

func TestTillrStoreSourcePrefersTelemetryAndFallsBackToLegacyState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.db")
	s, err := store.Open(ctx, statePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	_ = event.Register("drain.fast-gate-timing", "watch-test")
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		id := "run-legacy"
		_, err := tx.Append(event.Event{Kind: "drain.fast-gate-timing", ObjectType: "run", ObjectID: &id, At: base, Payload: []byte(`{"run_id":"run-legacy","wall_ms":10}`)})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	src := NewTillrStoreSource(s)
	src.Clock = func() time.Time { return base.Add(time.Minute) }
	obs, _, _, err := src.ReadWindow(ctx, base.Add(-time.Minute).UnixMilli(), []string{"drain.fast-gate-timing"})
	if err != nil || len(obs) != 1 || obs[0].Lookup("run_id") != "run-legacy" {
		t.Fatalf("legacy fallback = (%+v, %v), want state row", obs, err)
	}

	telDB, err := sql.Open("sqlite", filepath.Join(dir, "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := telDB.ExecContext(ctx, `CREATE TABLE telemetry_samples (seq INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, kind TEXT NOT NULL, object_type TEXT NOT NULL DEFAULT '', object_id TEXT NOT NULL DEFAULT '', subject_key TEXT NOT NULL DEFAULT '', payload TEXT NOT NULL DEFAULT '{}'); INSERT INTO telemetry_samples (ts, kind, object_id, subject_key, payload) VALUES (?, 'drain.fast-gate-timing', 'run-new', 'run-new', '{"run_id":"run-new","wall_ms":20}')`, base.Add(30*time.Second).UnixMilli()); err != nil {
		_ = telDB.Close()
		t.Fatal(err)
	}
	if err := telDB.Close(); err != nil {
		t.Fatal(err)
	}
	obs, _, _, err = src.ReadWindow(ctx, base.Add(-time.Minute).UnixMilli(), []string{"drain.fast-gate-timing"})
	if err != nil || len(obs) != 1 || obs[0].Lookup("run_id") != "run-new" {
		t.Fatalf("telemetry preference = (%+v, %v), want only telemetry row", obs, err)
	}
}

func TestTillrStoreSourceDropsStaleTelemetryCacheWhenEmpty(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.db")
	s, err := store.Open(ctx, statePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	telDB, err := sql.Open("sqlite", filepath.Join(dir, "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := telDB.ExecContext(ctx, `CREATE TABLE telemetry_samples (seq INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, kind TEXT NOT NULL, object_type TEXT NOT NULL DEFAULT '', object_id TEXT NOT NULL DEFAULT '', subject_key TEXT NOT NULL DEFAULT '', payload TEXT NOT NULL DEFAULT '{}')`); err != nil {
		_ = telDB.Close()
		t.Fatal(err)
	}
	if err := telDB.Close(); err != nil {
		t.Fatal(err)
	}

	const kind = "drain.fast-gate-timing"
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	legacy := Observation{Seq: 7, TS: now.UnixMilli(), Kind: kind}
	stale := Observation{Seq: telemetrySeqOffset + 1, TS: now.UnixMilli(), Kind: kind}
	cache := &evalCache{kinds: map[string]*kindCache{kind: {
		loadedFromTS:  now.UnixMilli(),
		loadedFromSeq: 0,
		lastSeq:       0,
		gen:           4,
		retainedKeys:  map[string]struct{}{"item_id": {}, "seat": {}, "object_type": {}, "object_id": {}, "revision": {}},
		events:        []Observation{legacy, stale},
	}}}
	rules := []Rule{{ID: "stale-telemetry", Enabled: true, Reads: Reads{Events: []string{kind}}, When: When{Pattern: PredicateMatch}}}
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return NewTillrStoreSource(s).syncKinds(rd, cache, rules, now, nil, 0, nil)
	}); err != nil {
		t.Fatal(err)
	}
	kc := cache.kinds[kind]
	if kc.gen != 5 {
		t.Fatalf("gen = %d, want 5 after stale telemetry eviction", kc.gen)
	}
	if len(kc.events) != 1 || kc.events[0].Seq != legacy.Seq {
		t.Fatalf("events = %+v, want only legacy state observation", kc.events)
	}
}

func TestTillrStoreSourceMergesSiblingTelemetryDBRelativePath(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	t.Chdir(dir)

	statePath := filepath.Join(".tillr", "state.db")
	s, err := store.Open(ctx, statePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	telPath := filepath.Join(".tillr", "telemetry.db")
	telDB, err := sql.Open("sqlite", telPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := telDB.ExecContext(ctx, `
CREATE TABLE telemetry_samples (
	seq         INTEGER PRIMARY KEY AUTOINCREMENT,
	ts          INTEGER NOT NULL,
	kind        TEXT NOT NULL,
	object_type TEXT NOT NULL DEFAULT '',
	object_id   TEXT NOT NULL DEFAULT '',
	subject_key TEXT NOT NULL DEFAULT '',
	payload     TEXT NOT NULL DEFAULT '{}'
);
INSERT INTO telemetry_samples (ts, kind, object_type, object_id, subject_key, payload)
VALUES (?, 'drain.loop-pass', 'session', 'sess-rel', 'sess-rel', '{"session_id":"sess-rel","wall_ms":12}');
`, base.Add(time.Minute).UnixMilli()); err != nil {
		telDB.Close()
		t.Fatal(err)
	}
	if err := telDB.Close(); err != nil {
		t.Fatal(err)
	}

	src := NewTillrStoreSource(s)
	src.Clock = func() time.Time { return base.Add(2 * time.Minute) }

	obs, _, _, err := src.ReadWindow(ctx, base.UnixMilli(), []string{"drain.loop-pass"})
	if err != nil {
		t.Fatalf("ReadWindow with relative store path %q: %v", statePath, err)
	}
	if len(obs) != 1 || obs[0].Kind != "drain.loop-pass" || obs[0].Lookup("object_id") != "sess-rel" {
		t.Fatalf("ReadWindow with relative store path got %+v, want 1 drain.loop-pass for sess-rel", obs)
	}
}

func TestIsTelemetryKindRoutesMigratedHousekeepingKinds(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"drain.capacity", "drain.slot-idle", "drain.slot-idle-cleared", "drain.store-busy", "drain.cgroup-pids", "drain.read-face-timing", "drain.fast-gate-timing"} {
		if !isTelemetryKind(kind) {
			t.Fatalf("isTelemetryKind(%q) = false, want true (telemetry.db writer)", kind)
		}
	}
	// Domain-state kinds stay on state.db until their readers migrate.
	for _, kind := range []string{"drain.heavy-progress", "drain.backend-probe", "drain.ci-probe-error"} {
		if isTelemetryKind(kind) {
			t.Fatalf("isTelemetryKind(%q) = true, want false (domain state stays in state.db)", kind)
		}
	}
}
