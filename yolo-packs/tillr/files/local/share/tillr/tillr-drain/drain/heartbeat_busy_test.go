package drain

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// The 2026-11-18 drain stops: the session heartbeat's write waited out the busy timeout
// behind another writer, and the failed heartbeat cancelled the loop's work and stopped
// it. A heartbeat that meets a held write lock now reports that its beat was not
// recorded and keeps beating; the next tick records the session again, and nothing was
// cancelled. The lock is held on another connection and the heartbeat's open has a zero
// busy timeout, so the beat meets the held lock at once rather than after a wait.
func TestABusyStoreDoesNotStopTheHeartbeat(t *testing.T) {
	f, l := passFixture(t, "item-a")
	var offset atomic.Int64
	base := l.cfg.Now()
	l.cfg.Now = func() time.Time { return base.Add(time.Duration(offset.Load())) }
	if err := l.refreshSession(context.Background(), l.cfg.Now().Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	l.sessionOptions = []store.OpenOption{store.WithBusyTimeout(0)}
	report := &lockedBuffer{}
	l.cfg.Report = report
	ticks := make(chan time.Time)
	l.heartbeatClock = func() heartbeatTicker { return heartbeatTicker{C: ticks, Stop: func() {}} }

	holder, err := store.Open(context.Background(), f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	holding, release := make(chan struct{}), make(chan struct{})
	held := make(chan error, 1)
	go func() {
		held <- holder.WriteTx(context.Background(), func(*store.Tx) error { close(holding); <-release; return nil })
	}()
	<-holding

	ctx, cancelWork := context.WithCancel(context.Background())
	defer cancelWork()
	var cancelled atomic.Bool
	stop := l.keepSessionAlive(ctx, func() { cancelled.Store(true); cancelWork() })
	offset.Add(int64(time.Second))
	ticks <- l.cfg.Now()
	waitUntil(t, func() bool {
		return cancelled.Load() || strings.Contains(report.String(), "the session heartbeat was not recorded")
	})
	if cancelled.Load() {
		t.Fatal("a busy store's heartbeat cancelled the loop's work")
	}
	close(release)
	if err := <-held; err != nil {
		t.Fatal(err)
	}
	offset.Add(int64(time.Second))
	want := l.cfg.Now().UnixMilli()
	ticks <- l.cfg.Now()
	waitUntil(t, func() bool { return refreshedAt(t, f.storePath, l.sessionID) == want })
	if err := stop(); err != nil {
		t.Fatalf("the heartbeat answered %v after a busy beat", err)
	}
	if cancelled.Load() {
		t.Fatal("the heartbeat cancelled the loop's work")
	}
}

func waitUntil(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(hangGuard)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("the awaited condition never held")
		}
		time.Sleep(time.Millisecond)
	}
}

func refreshedAt(t *testing.T, path, session string) int64 {
	t.Helper()
	s, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var at int64
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT refreshed_at FROM drain_sessions WHERE session_id = ?`, session).Scan(&at)
	}); err != nil {
		t.Fatal(err)
	}
	return at
}

// The 2026-11-28 08:43 ET stop: a beat that met a held write lock was reported and the
// heartbeat went on, but the same tick's checkpoint cycle then refreshed the session
// again, met the same lock, and that refresh's busy error ended the session. A due
// checkpoint behind a held lock is a cycle not run this tick, never a failed heartbeat.
func TestABusyStoreDoesNotStopTheHeartbeatWhenACheckpointIsDue(t *testing.T) {
	f, l := passFixture(t, "item-a")
	var offset atomic.Int64
	base := l.cfg.Now()
	l.cfg.Now = func() time.Time { return base.Add(time.Duration(offset.Load())) }
	if err := l.refreshSession(context.Background(), l.cfg.Now().Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	keeper, err := openWALKeeper(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	l.walKeeper = keeper
	defer l.closeWALKeeper()
	l.sessionOptions = []store.OpenOption{store.WithBusyTimeout(0)}
	report := &lockedBuffer{}
	l.cfg.Report = report
	ticks := make(chan time.Time)
	l.heartbeatClock = func() heartbeatTicker { return heartbeatTicker{C: ticks, Stop: func() {}} }

	holder, err := store.Open(context.Background(), f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	holding, release := make(chan struct{}), make(chan struct{})
	held := make(chan error, 1)
	go func() {
		held <- holder.WriteTx(context.Background(), func(*store.Tx) error { close(holding); <-release; return nil })
	}()
	<-holding

	ctx, cancelWork := context.WithCancel(context.Background())
	defer cancelWork()
	var cancelled atomic.Bool
	stop := l.keepSessionAlive(ctx, func() { cancelled.Store(true); cancelWork() })
	offset.Add(int64(time.Second))
	ticks <- l.cfg.Now()
	waitUntil(t, func() bool {
		return cancelled.Load() || strings.Contains(report.String(), "the checkpoint did not run, the store was busy")
	})
	if cancelled.Load() {
		t.Fatalf("a busy store's due checkpoint ended the session:\n%s", report.String())
	}
	close(release)
	if err := <-held; err != nil {
		t.Fatal(err)
	}
	offset.Add(int64(time.Second))
	want := l.cfg.Now().UnixMilli()
	ticks <- l.cfg.Now()
	waitUntil(t, func() bool { return refreshedAt(t, f.storePath, l.sessionID) >= want })
	if err := stop(); err != nil {
		t.Fatalf("the heartbeat answered %v after a busy checkpoint", err)
	}
	if cancelled.Load() {
		t.Fatal("the heartbeat cancelled the loop's work")
	}
}

// The writer that held the store on 2026-11-28 at 08:43 ET was the loop's own child, the
// background `tillr-item sync`: it created 13 companion-plan items placed from their design,
// and placing each one read every item.update event's payload once per item in the queue
// (591 items by 1,986 updates on the live store), all inside its write transaction. A
// snapshot of that store reproduced a 49-second hold. This drives the real binary, with
// a store holding the same kind of history, against a live session whose heartbeat has a
// checkpoint due: every beat and the checkpoint's refresh must be recorded while the sync
// writes, not reported busy, and nothing may end the session.
func TestTheSessionHeartbeatIsRecordedWhileItemSyncPlacesItemsFromASource(t *testing.T) {
	f, l := passFixture(t, "item-a")
	bin := buildTillrItemForTest(t)
	steps := &ProcessSteps{Root: f.root, Store: f.storePath, ItemBin: bin}
	gitAdd := func(rel, body string) {
		t.Helper()
		path := filepath.Join(f.root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, path, body)
		if out, err := exec.Command("git", "-C", f.root, "add", "--", rel).CombinedOutput(); err != nil {
			t.Fatalf("git add %s: %v\n%s", rel, err, out)
		}
	}
	block := func(id, from string) string {
		mark := ""
		if from != "" {
			mark = fmt.Sprintf(` from="%s"`, from)
		}
		return fmt.Sprintf("### %s\n<!-- tillr: item id=\"%s\" paths=\"tools/thing/\"%s -->\n- **c1:** works\n\n", id, id, mark)
	}

	// The queue: a source and 600 other items, then 3,000 update events of the size the
	// live store's carry, none placed from the source. With a per-item scan, placing the 16
	// new items reads those payloads 600 times each and holds the lock past the session's
	// five-second busy timeout.
	const queued, updates, placedCount = 600, 3000, 16
	var seed strings.Builder
	seed.WriteString("# Seed\n\n" + block("item-source", ""))
	for i := range queued {
		seed.WriteString(block(fmt.Sprintf("item-queued-%04d", i), ""))
	}
	gitAdd("docs/seed.md", seed.String())
	if _, err := steps.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	filler := strings.Repeat("x", 4000)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for i := range updates {
			id := fmt.Sprintf("item-queued-%04d", i%queued)
			payload := fmt.Sprintf(`{"item_id":%q,"placed_from":"item-elsewhere","note":%q}`, id, filler)
			if _, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, 'item.update', 'item', ?, ?)`, int64(i), id, payload); err != nil {
				return err
			}
		}
		return nil
	})
	var placed strings.Builder
	placed.WriteString("# Placed\n\n")
	for i := range placedCount {
		placed.WriteString(block(fmt.Sprintf("item-placed-%02d", i), "item-source"))
	}
	gitAdd("docs/placed.md", placed.String())

	var offset atomic.Int64
	base := l.cfg.Now()
	l.cfg.Now = func() time.Time { return base.Add(time.Duration(offset.Load())) }
	if err := l.refreshSession(context.Background(), l.cfg.Now().Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	keeper, err := openWALKeeper(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	l.walKeeper = keeper
	defer l.closeWALKeeper()
	report := &lockedBuffer{}
	l.cfg.Report = report
	ticks := make(chan time.Time)
	l.heartbeatClock = func() heartbeatTicker { return heartbeatTicker{C: ticks, Stop: func() {}} }

	ctx, cancelWork := context.WithCancel(context.Background())
	defer cancelWork()
	var cancelled atomic.Bool
	stop := l.keepSessionAlive(ctx, func() { cancelled.Store(true); cancelWork() })
	synced := make(chan error, 1)
	go func() {
		_, err := steps.Sync(context.Background())
		synced <- err
	}()
	var delivered int
	var last int64
	beat := time.NewTicker(100 * time.Millisecond)
	defer beat.Stop()
	for running := true; running; {
		select {
		case err := <-synced:
			if err != nil {
				t.Fatalf("tillr-item sync: %v", err)
			}
			running = false
		case <-beat.C:
			offset.Add(int64(time.Second))
			select {
			case ticks <- l.cfg.Now():
				delivered++
				last = l.cfg.Now().UnixMilli()
			case <-ctx.Done():
			}
		}
	}
	if err := stop(); err != nil {
		t.Fatalf("the heartbeat answered %v while tillr-item sync wrote:\n%s", err, report.String())
	}
	if cancelled.Load() {
		t.Fatalf("the heartbeat ended the session while tillr-item sync wrote:\n%s", report.String())
	}
	if got := report.String(); strings.Contains(got, "store was busy") {
		t.Fatalf("a heartbeat write met the sync's write lock:\n%s", got)
	}
	if delivered == 0 {
		t.Fatal("no heartbeat ran while tillr-item sync wrote")
	}
	if at := refreshedAt(t, f.storePath, l.sessionID); at < last {
		t.Fatalf("the session heartbeat was last recorded at %d; the last beat was at %d", at, last)
	}
	read, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	var created int
	if err := read.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'item-placed-%'`).Scan(&created)
	}); err != nil {
		t.Fatal(err)
	}
	if created != placedCount {
		t.Fatalf("tillr-item sync created %d placed items; want %d", created, placedCount)
	}
}
