package obstacles

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestNewHoldFormatsEveryObstacleKind(t *testing.T) {
	cases := []struct {
		kind          string
		fields        map[string]string
		checks        []string
		wantReason    string
		wantWhySub    []string
		wantMoverPref string
		wantMoverSub  string
	}{
		{
			kind:          "access",
			fields:        map[string]string{"MISSING": "AWS_PROFILE host credential for staging S3", "EVIDENCE": "aws sts get-caller-identity exited 253: Unable to locate credentials"},
			wantReason:    "obstacle-access",
			wantWhySub:    []string{"AWS_PROFILE host credential for staging S3", "Unable to locate credentials"},
			wantMoverPref: "drain; ",
			wantMoverSub:  "resolve the external access condition",
		},
		{
			kind:          "owner",
			fields:        map[string]string{"QUESTION": "Which exit code should unknown flags return?"},
			wantReason:    "conflict-design",
			wantWhySub:    []string{"Which exit code should unknown flags return?"},
			wantMoverPref: "design; ",
			wantMoverSub:  "contextualized Vantage OQ-*",
		},
		{
			kind:          "trunk",
			fields:        map[string]string{"CHECKS": "go-tool/unit, tillr-docs", "BASE": "abc1234"},
			checks:        []string{"go-tool/unit", "tillr-docs"},
			wantReason:    "obstacle-trunk",
			wantWhySub:    []string{"go-tool/unit, tillr-docs"},
			wantMoverPref: "drain; ",
			wantMoverSub:  "go-tool/unit, tillr-docs",
		},
		{
			kind:          "trunk",
			fields:        map[string]string{"CHECKS": "pytest tests/test_api.py", "BASE": "abc1234"},
			checks:        nil,
			wantReason:    "obstacle-trunk",
			wantWhySub:    []string{"command outside gate checks", "pytest tests/test_api.py"},
			wantMoverPref: "operator; ",
			wantMoverSub:  "pytest tests/test_api.py",
		},
		{
			kind:          "tooling",
			fields:        map[string]string{"COMMAND": "go test ./...", "EVIDENCE": "exec: gcc: executable file not found\nin $PATH", "PATHS": "tools/tillr-drain/"},
			wantReason:    "obstacle-tooling",
			wantWhySub:    []string{"go test ./...", "exec: gcc: executable file not found"},
			wantMoverPref: "operator; ",
			wantMoverSub:  "exec: gcc: executable file not found",
		},
		{
			kind:          "seat",
			fields:        map[string]string{"TRIED": "rewrote scheduler", "MISSING": "linearizability proof"},
			wantReason:    "obstacle-seat",
			wantWhySub:    []string{"tried: rewrote scheduler; missing: linearizability proof"},
			wantMoverPref: "operator; ",
			wantMoverSub:  "tried: rewrote scheduler; missing: linearizability proof",
		},
		{
			kind:          "definition",
			fields:        map[string]string{"CRITERIA": "request", "EVIDENCE": "flag --foo does not exist"},
			wantReason:    "obstacle-definition",
			wantWhySub:    []string{"flag --foo does not exist"},
			wantMoverPref: "operator; ",
			wantMoverSub:  "flag --foo does not exist",
		},
	}

	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			h := NewHold("item-request-1", "run-1", tc.kind, tc.fields, tc.checks, "abc1234", []string{"tools/tillr-drain/"})
			if h.ReasonCode() != tc.wantReason {
				t.Fatalf("ReasonCode() = %q, want %q", h.ReasonCode(), tc.wantReason)
			}
			why := h.WhyText()
			for _, sub := range tc.wantWhySub {
				if !strings.Contains(why, sub) {
					t.Fatalf("WhyText() = %q, lacks %q", why, sub)
				}
			}
			mover := h.MoverText()
			if !strings.HasPrefix(mover, tc.wantMoverPref) || !strings.Contains(mover, tc.wantMoverSub) {
				t.Fatalf("MoverText() = %q, want prefix %q and %q", mover, tc.wantMoverPref, tc.wantMoverSub)
			}
		})
	}
}

func TestReadRebuildsCachedProjectionWhenStoreIsReset(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "reset.sqlite3")
	appendHold := func(itemID, runID string) {
		st, err := store.InitFixture(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		_ = st.Close()
		db, err := sql.Open("sqlite", "file:"+path)
		if err != nil {
			t.Fatal(err)
		}
		hold := NewHold(itemID, runID, "tooling", map[string]string{"COMMAND": runID}, nil, "", nil)
		raw, err := json.Marshal(hold)
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, 'item', ?, ?)`,
			1234, HeldKind, itemID, string(raw))
		if closeErr := db.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	readActive := func() map[string]Hold {
		rs, err := store.OpenRead(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		var active map[string]Hold
		if err := rs.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			active, _, err = Read(r)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return active
	}

	appendHold("item-old", "run-old")
	if active := readActive(); active["item-old"].RunID != "run-old" {
		t.Fatalf("cold active = %v", active)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(path + suffix)
	}
	appendHold("item-new", "run-new")
	active := readActive()
	if len(active) != 1 || active["item-new"].RunID != "run-new" {
		t.Fatalf("active after store reset = %v, want only item-new", active)
	}
}

func TestReadTracksReleaseAcrossOwnerUnblockAndTrunkClear(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "obstacles.sqlite3")
	st, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	appendEvt := func(t *testing.T, kind, objType, objID string, payload any, sec int) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, ?, ?, ?)`,
			1000+sec, kind, objType, objID, string(raw)); err != nil {
			t.Fatal(err)
		}
	}

	readCheck := func(t *testing.T, fn func(r *store.Reader) error) {
		t.Helper()
		rs, err := store.OpenRead(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		if err := rs.ReadTx(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}

	ownerHold := NewHold("item-owner", "run-owner-1", "owner", map[string]string{"QUESTION": "Proceed?"}, nil, "aaa", []string{"a/"})
	accessHold := NewHold("item-access", "run-access-1", "access", map[string]string{"MISSING": "AWS_PROFILE", "EVIDENCE": "no credentials"}, nil, "aaa", nil)
	trunkHold := NewHold("item-trunk", "run-trunk-1", "trunk", map[string]string{"CHECKS": "go-tool/unit"}, []string{"go-tool/unit"}, "aaa", []string{"a/"})

	appendEvt(t, HeldKind, "item", "item-owner", ownerHold, 1)
	appendEvt(t, HeldKind, "item", "item-access", accessHold, 2)
	appendEvt(t, HeldKind, "item", "item-trunk", trunkHold, 3)

	// Unrelated metadata update on the trunk item keeps its hold.
	appendEvt(t, "item.update", "item", "item-trunk", map[string]any{"state": "in-queue"}, 4)

	readCheck(t, func(r *store.Reader) error {
		active, released, err := Read(r)
		if err != nil {
			return err
		}
		if len(active) != 3 || len(released) != 0 {
			t.Fatalf("active=%v released=%v", active, released)
		}
		return nil
	})

	// Owner/access unblock (item.update -> in-queue) and trunk clear release all three.
	appendEvt(t, "item.update", "item", "item-owner", map[string]any{"state": "in-queue", "allowed_paths": []string{"a/"}}, 5)
	appendEvt(t, "item.update", "item", "item-access", map[string]any{"state": "in-queue"}, 6)
	appendEvt(t, ClearedKind, "item", "item-trunk", ClearPayload{ItemID: "item-trunk", RunID: "run-trunk-1", Reason: "checks green"}, 7)

	readCheck(t, func(r *store.Reader) error {
		active, released, err := Read(r)
		if err != nil {
			return err
		}
		if len(active) != 0 {
			t.Fatalf("expected all holds cleared, got %v", active)
		}
		if released["item-owner"] != "run-owner-1" || released["item-access"] != "run-access-1" || released["item-trunk"] != "run-trunk-1" {
			t.Fatalf("released = %v", released)
		}
		return nil
	})

	// A historical fence hold is released without any operator edit to the item.
	appendEvt(t, HeldKind, "item", "item-fence", Hold{ItemID: "item-fence", RunID: "run-fence-1", Kind: "fence", Mover: "operator", Action: "widen allowed_paths"}, 8)
	readCheck(t, func(r *store.Reader) error {
		active, released, err := Read(r)
		if err != nil {
			return err
		}
		if _, held := active["item-fence"]; held || released["item-fence"] != "run-fence-1" {
			t.Fatalf("retired fence hold: active=%v released=%v", active, released)
		}
		return nil
	})

	// Allocating the next run consumes the released marker.
	appendEvt(t, "run.allocate", "run", "run-trunk-2", map[string]string{"item_id": "item-trunk", "run_id": "run-trunk-2"}, 9)
	readCheck(t, func(r *store.Reader) error {
		_, released, err := Read(r)
		if err != nil {
			return err
		}
		if _, still := released["item-trunk"]; still {
			t.Fatalf("expected item-trunk release consumed after run.allocate: %v", released)
		}
		return nil
	})
}

func TestReadOmitsCloseRemedyWhenItemHasLandedRow(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "obstacles-landed.sqlite3")
	st, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := db.Exec(`CREATE TABLE landings (landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, result TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO landings (landing_id, item_id, result) VALUES ('l1', 'item-landed-owner', 'landed'), ('l2', 'item-landed-def', 'landed'), ('l3', 'item-refused', 'refused')`); err != nil {
		t.Fatal(err)
	}

	for i, h := range []Hold{
		NewHold("item-landed-owner", "run-lo-2", "owner", map[string]string{"QUESTION": "Keep old format?"}, nil, "aaa", []string{"a/"}),
		NewHold("item-landed-def", "run-ld-2", "definition", map[string]string{"CRITERIA": "request", "EVIDENCE": "flag removed"}, nil, "aaa", []string{"a/"}),
		NewHold("item-refused", "run-rf-2", "owner", map[string]string{"QUESTION": "Keep old format?"}, nil, "aaa", []string{"a/"}),
	} {
		raw, err := json.Marshal(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, 'item', ?, ?)`,
			2000+i, HeldKind, h.ItemID, string(raw)); err != nil {
			t.Fatal(err)
		}
	}

	rs, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		active, _, err := Read(r)
		if err != nil {
			return err
		}
		for _, id := range []string{"item-landed-owner", "item-landed-def"} {
			got := active[id].MoverText()
			if strings.Contains(got, "close") {
				t.Errorf("%s still offers close after landed row: %q", id, got)
			}
			if id == "item-landed-def" && !strings.Contains(got, "tillr drain retry --item "+id) {
				t.Errorf("%s missing working retry command: %q", id, got)
			}
		}
		if strings.Contains(active["item-refused"].MoverText(), "obstacle-owner") {
			t.Errorf("unlanded owner obstacle emitted retired hold: %q", active["item-refused"].MoverText())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadIgnoresPartialLandingsSchemaWithoutItemID(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "obstacles-partial-landings.sqlite3")
	st, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Matches synthetic heavy-status fixtures that create landings(trunk_after, result) without item_id.
	if _, err := db.Exec(`CREATE TABLE landings(trunk_after TEXT, result TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO landings(trunk_after, result) VALUES ('abc123', 'landed')`); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(NewHold("item-partial", "run-p1", "owner", map[string]string{"QUESTION": "Keep?"}, nil, "aaa", []string{"a/"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (2000, ?, 'item', 'item-partial', ?)`, HeldKind, string(raw)); err != nil {
		t.Fatal(err)
	}

	rs, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		active, _, err := Read(r)
		if err != nil {
			return err
		}
		if _, ok := active["item-partial"]; !ok {
			t.Fatalf("missing active hold: %+v", active)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLandedItemsForAndReadForItems(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "obstacles-scoped.sqlite3")
	st, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := db.Exec(`CREATE TABLE landings(item_id TEXT, result TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO landings(item_id, result) VALUES ('item-landed', 'landed'), ('item-refused', 'refused')`); err != nil {
		t.Fatal(err)
	}

	insertHold := func(ts int64, itemID, runID, question string) {
		t.Helper()
		raw, err := json.Marshal(NewHold(itemID, runID, "owner", map[string]string{"QUESTION": question}, nil, "aaa", []string{"a/"}))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, 'item', ?, ?)`, ts, HeldKind, itemID, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	insertHold(1000, "item-a", "run-a", "Question A?")
	insertHold(1001, "item-b", "run-b", "Question B?")
	insertHold(1002, "item-c", "run-c", "Question C?")
	if _, err := db.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (1003, ?, 'item', 'item-c', '{"item_id":"item-c"}')`, ClearedKind); err != nil {
		t.Fatal(err)
	}

	rs, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		qBefore := store.SQLQueriesIssued()
		emptyLanded, err := LandedItemsFor(r, nil)
		if err != nil {
			return err
		}
		if len(emptyLanded) != 0 {
			t.Fatalf("empty LandedItemsFor = %+v, want empty", emptyLanded)
		}
		if got := store.SQLQueriesIssued() - qBefore; got != 0 {
			t.Fatalf("empty LandedItemsFor issued %d queries, want 0", got)
		}

		landed, err := LandedItemsFor(r, []string{"item-landed", "item-refused"})
		if err != nil {
			return err
		}
		if len(landed) != 1 || !landed["item-landed"] {
			t.Fatalf("LandedItemsFor = %+v, want only item-landed", landed)
		}

		qBefore = store.SQLQueriesIssued()
		emptyActive, emptyRel, err := ReadForItems(r, nil, nil)
		if err != nil {
			return err
		}
		if len(emptyActive) != 0 || len(emptyRel) != 0 {
			t.Fatalf("empty ReadForItems = %+v, %+v", emptyActive, emptyRel)
		}
		if got := store.SQLQueriesIssued() - qBefore; got != 0 {
			t.Fatalf("empty ReadForItems issued %d queries, want 0", got)
		}

		active, _, err := ReadForItems(r, []string{"item-a", "item-c"}, []string{"run-a"})
		if err != nil {
			return err
		}
		if len(active) != 1 || active["item-a"].ItemID != "item-a" {
			t.Fatalf("ReadForItems active = %+v, want only item-a", active)
		}
		if _, ok := active["item-b"]; ok {
			t.Fatalf("unexpected out-of-scope item-b: %+v", active)
		}
		if _, ok := active["item-c"]; ok {
			t.Fatalf("cleared item-c still active: %+v", active)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLandedReadersIgnoreEarlyLandings(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "obstacles-kind.sqlite3")
	st, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE landings(item_id TEXT, result TEXT, kind TEXT NOT NULL DEFAULT 'final');
		INSERT INTO landings(item_id, result, kind) VALUES ('early-only', 'landed', 'early'), ('final-one', 'landed', 'final'), ('both', 'landed', 'early'), ('both', 'landed', 'final')`); err != nil {
		t.Fatal(err)
	}
	rs, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		if got, err := HasLanded(r, "early-only"); err != nil || got {
			t.Errorf("HasLanded(early-only) = %v, %v", got, err)
		}
		if got, err := HasLanded(r, "both"); err != nil || !got {
			t.Errorf("HasLanded(both) = %v, %v", got, err)
		}
		all, err := LandedItems(r)
		if err != nil || all["early-only"] || !all["final-one"] || !all["both"] {
			t.Errorf("LandedItems = %v, %v", all, err)
		}
		some, err := LandedItemsFor(r, []string{"early-only", "final-one", "both"})
		if err != nil || some["early-only"] || !some["final-one"] || !some["both"] {
			t.Errorf("LandedItemsFor = %v, %v", some, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadCrossTxCacheFrontierAndStoreReplacement(t *testing.T) {
	defaultObstacleCache.reset()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "obstacles-cache.db")
	st, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	appendEvent := func(kind, objectID string, payload any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (1, ?, 'item', ?, ?)`, kind, objectID, string(raw))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	appendEvent(HeldKind, "item-a", Hold{ItemID: "item-a", RunID: "run-a", Kind: "owner", Reason: "blocked", Fields: map[string]string{"BLOCKER": "blocked"}})

	ro, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	readAll := func() (map[string]Hold, map[string]string) {
		t.Helper()
		var active map[string]Hold
		var released map[string]string
		if err := ro.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			active, released, err = Read(r)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return active, released
	}
	active, _ := readAll()
	if _, ok := active["item-a"]; !ok {
		t.Fatalf("cold Read missing hold: %+v", active)
	}
	if defaultObstacleCache.fullRebuilds.Load() != 1 {
		t.Fatalf("full rebuilds = %d, want 1", defaultObstacleCache.fullRebuilds.Load())
	}

	appendEvent("drain.checkpoint-not-restarted", "drain-a", map[string]any{"checkpoint": 1})
	appendEvent("drain.quota-updated", "drain-a", map[string]any{"quota": 1})
	if _, err := os.Stat(storePath + "-wal"); err == nil {
		now := time.Now()
		if err := os.Chtimes(storePath+"-wal", now, now); err != nil {
			t.Fatal(err)
		}
	}
	active, _ = readAll()
	if _, ok := active["item-a"]; !ok {
		t.Fatalf("unrelated events/WAL touch lost hold: %+v", active)
	}
	if defaultObstacleCache.hits.Load() != 1 || defaultObstacleCache.fullRebuilds.Load() != 1 {
		t.Fatalf("unrelated cache counters = hits:%d inc:%d full:%d", defaultObstacleCache.hits.Load(), defaultObstacleCache.incremental.Load(), defaultObstacleCache.fullRebuilds.Load())
	}

	appendEvent(ClearedKind, "item-a", ClearPayload{ItemID: "item-a", RunID: "run-a"})
	active, released := readAll()
	if _, ok := active["item-a"]; ok || released["item-a"] != "run-a" {
		t.Fatalf("cleared Read = active:%+v released:%+v", active, released)
	}
	if defaultObstacleCache.incremental.Load() != 1 {
		t.Fatalf("incremental rebuilds = %d, want 1", defaultObstacleCache.incremental.Load())
	}

	ro.Close()
	st.Close()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(storePath + suffix)
	}
	st2, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	ro2, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro2.Close()
	if err := ro2.ReadTx(ctx, func(r *store.Reader) error {
		active, _, err = Read(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(active) != 0 {
		t.Fatalf("store replacement Read = %+v, want empty", active)
	}
}
