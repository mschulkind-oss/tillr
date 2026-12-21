package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// cycleStore answers a migrated store with no handle open.
func cycleStore(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "board.sqlite3")
	s, err := Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// growLog commits rows of nearly a page each until the log holds at least frames frames
// since it last restarted.
func growLog(t *testing.T, s *Store, prefix string, frames int) {
	t.Helper()
	value := strings.Repeat("x", 4000)
	for i := 0; ReadLog(s.path).Frames < frames; i++ {
		if err := s.WriteTx(context.Background(), func(tx *Tx) error {
			for j := 0; j < 100; j++ {
				if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES (?, ?)`, fmt.Sprintf("%s-%d-%d", prefix, i, j), value); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// cycleWrites answers the counter every cycle's two writes increment (restartKey): 0 before
// any cycle, and 2 more for every cycle that ran both its writes.
func cycleWrites(t *testing.T, path string) int {
	t.Helper()
	r, err := OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var n int
	err = r.db.QueryRow(`SELECT CAST(value AS INTEGER) FROM meta WHERE key = ?`, restartKey).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// realBusy answers a genuine SQLITE_BUSY from the driver: a second writer with no busy
// timeout meets the first's write lock.
func realBusy(t *testing.T, path string) error {
	t.Helper()
	ctx := context.Background()
	holder, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	conn, err := holder.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(ctx, `ROLLBACK`)
	other, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	_, err = other.Exec(`BEGIN IMMEDIATE`)
	if !IsBusy(err) {
		t.Fatalf("a second writer with no busy timeout answered %v, not SQLITE_BUSY", err)
	}
	return err
}

// Two closes' cycles at once defeat each other's restart: each pin holds a reader slot the
// other's restart write needs. So a close takes the owner's lock file exclusively, without
// waiting, for the length of its cycle, and a second close that finds it held skips cleanly,
// leaving no record of a cycle it did not run. Here the second close happens inside the
// first's cycle, between its checkpoint and its restart write.
func TestASecondCloseSkipsWhileAnotherCloseRunsItsCycle(t *testing.T) {
	path := cycleStore(t)
	_, read := captureSQLiteTrace(t, true)
	first, err := Open(context.Background(), path, false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Open(context.Background(), path, false)
	if err != nil {
		t.Fatal(err)
	}
	growLog(t, first, "grown", CheckpointFrames)
	inside := false
	previous := afterCheckpoint
	afterCheckpoint = func() {
		if inside {
			return
		}
		inside = true
		if err := second.Close(); err != nil {
			t.Error(err)
		}
	}
	defer func() { afterCheckpoint = previous }()
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if !inside {
		t.Fatal("the first close ran no cycle, so the second close never met one")
	}
	if got := cycleWrites(t, path); got != 2 {
		t.Fatalf("the cycle counter is %d after two closes past the threshold, want 2: the second close ran a cycle inside the first's", got)
	}
	if log := read(); !strings.Contains(log, "reason=owner-or-cycle-running") {
		t.Errorf("the second close's skip was not traced:\n%s", log)
	}
	// The claim is released with the cycle: the lock file is free again.
	lock, err := os.Open(lockPath(path))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := flock(lock, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("the lock file is still held after the cycle ended: %v", err)
	}
	flock(lock, syscall.LOCK_UN)
}

// A close records the log it cycled at (lastCycleKey) and does not cycle again until the
// log has grown CheckpointFrames past that record, or restarted since: the record's salt
// is what tells a new log from the old one. Here a cycle that a reader kept from restarting
// records a long log; a maintenance checkpoint then restarts it, and the log grows again
// past the threshold but by less than CheckpointFrames past the old record. Without the
// salt that close would read "cycled at this log" and skip.
func TestACloseCyclesAgainOnceTheLogHasRestartedSinceItsRecord(t *testing.T) {
	path := cycleStore(t)
	ctx := context.Background()
	s, err := Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	growLog(t, s, "first", CheckpointFrames)
	// A reader's snapshot keeps the checkpoint from copying the newest frames, so the
	// restart write finds a log that is not fully copied and does not restart it.
	reader, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := reader.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pin.QueryRow(`SELECT count(*) FROM meta`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	saltBefore := logSalt(path)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	pin.Rollback()
	reader.Close()
	if logSalt(path) != saltBefore {
		t.Fatal("the cycle restarted the log although a reader held frames back; the record this test needs is not made")
	}
	recorded := ReadLog(path).Frames
	if cycleWrites(t, path) != 2 {
		t.Fatalf("the first close ran no cycle (counter %d)", cycleWrites(t, path))
	}
	if c, err := Checkpoint(ctx, path); err != nil || !c.Restarted {
		t.Fatalf("the maintenance checkpoint did not restart the log: %+v %v", c, err)
	}
	s, err = Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	growLog(t, s, "second", CheckpointFrames)
	if grown := ReadLog(path).Frames; grown-recorded >= CheckpointFrames {
		t.Fatalf("the new log (%d frames) is CheckpointFrames past the record (%d), so the frames clause alone allows the cycle and the salt clause is not what is tested", grown, recorded)
	}
	before := cycleWrites(t, path)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if got := cycleWrites(t, path) - before; got != 2 {
		t.Fatalf("the close past the threshold on a restarted log ran %d cycle writes, want 2: the record of the old log stopped it", got)
	}
}

// A handle whose sidecar could not be attached runs without one: the field is nil, the open
// traces sidecar.unavailable, its commits still never checkpoint, and its close does not
// run a cycle, whose pin would have been the sidecar.
func TestAHandleWithoutASidecarSkipsTheCloseCycle(t *testing.T) {
	path := cycleStore(t)
	_, read := captureSQLiteTrace(t, true)
	failSidecar = func() error { return errors.New("the sidecar cannot be attached (test)") }
	s, err := Open(context.Background(), path, false)
	failSidecar = nil
	if err != nil {
		t.Fatal(err)
	}
	if s.sidecar != nil {
		t.Fatal("a sidecar that could not be attached is still the handle's sidecar")
	}
	// Another handle keeps this one's close from being the store's last, which would
	// checkpoint the log on SQLite's own account.
	other, err := OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := other.ReadTx(context.Background(), func(r *Reader) error {
		var n int
		return r.QueryRow(`SELECT count(*) FROM meta`).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	growLog(t, s, "unpinned", CheckpointFrames)
	if log := ReadLog(path); log.Frames < CheckpointFrames {
		t.Fatalf("the log holds %d frames: a commit checkpointed", log.Frames)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if got := cycleWrites(t, path); got != 0 {
		t.Fatalf("a handle without a sidecar ran a close cycle (counter %d)", got)
	}
	log := read()
	for _, want := range []string{"phase=sidecar.unavailable ", "reason=no-sidecar"} {
		if !strings.Contains(log, want) {
			t.Errorf("the trace lacks %q:\n%s", want, log)
		}
	}
}

// A pin whose read waits out the busy timeout skips the cycle and is not an error: the
// cycle answers PinBusy, traces pin.busy, and the next cycle runs normally.
func TestABusyPinSkipsTheCycleWithoutAnError(t *testing.T) {
	path := cycleStore(t)
	ctx := context.Background()
	busy := realBusy(t, path)
	_, read := captureSQLiteTrace(t, true)
	owner, err := OwnCheckpoints(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	beforePin = func() error { return busy }
	c, err := owner.Checkpoint(ctx)
	beforePin = nil
	if err != nil {
		owner.Close(ctx)
		t.Fatalf("a busy pin failed the cycle: %v", err)
	}
	if !c.PinBusy || c.Restarted || c.ran {
		t.Fatalf("a busy pin answered %+v, want PinBusy and no checkpoint", c)
	}
	if !strings.Contains(read(), "phase=pin.busy ") {
		t.Error("the busy pin was not traced as pin.busy")
	}
	if c, err := owner.Checkpoint(ctx); err != nil || !c.Restarted {
		t.Fatalf("the next cycle did not restart the log: %+v %v", c, err)
	}
	if _, err := owner.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

type codedErr struct {
	msg  string
	code int
}

func (e codedErr) Error() string { return e.msg }
func (e codedErr) Code() int     { return e.code }

func TestIsBusyRecognizesBusyAndLockingProtocol(t *testing.T) {
	path := cycleStore(t)
	if err := realBusy(t, path); !IsBusy(err) {
		t.Fatalf("IsBusy(real SQLITE_BUSY) = false for %v", err)
	}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"plain error", errors.New("other"), false},
		{"sqlite error 1", codedErr{"error (1)", 1}, false},
		{"sqlite busy 5", codedErr{"database is locked (5)", 5}, true},
		{"sqlite busy extended", codedErr{"database is locked (517)", 5 | (2 << 8)}, true},
		{"sqlite locking protocol 15", fmt.Errorf("store: reading the event head: %w", codedErr{"locking protocol (15)", 15}), true},
		{"sqlite locking protocol extended", codedErr{"locking protocol (271)", 15 | (1 << 8)}, true},
	}
	for _, tc := range cases {
		if got := IsBusy(tc.err); got != tc.want {
			t.Errorf("%s: IsBusy(%v) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
}

// fenceClosed answers whether the store's read fence is closed to new reads now.
func fenceClosed(path string) bool {
	f := fenceFor(path)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

// waitFor polls until cond holds, failing the test at a generous deadline: the deadline
// bounds a hang, and no assertion is made about how long the wait took.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(hangGuard)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("gave up waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// Dense short reads from many goroutines and a concurrent writer used to leave SQLite no
// instant with a free reader slot, so a cycle's restart write almost never restarted the
// log (docs/reference/store-checkpoint-restart.md, section 1). The read fence and the cycle's
// catch-up copy make every cycle restart it.
func TestDenseShortReadsWithConcurrentWritersRestartEveryCycle(t *testing.T) {
	path := cycleStore(t)
	ctx := context.Background()
	owner, err := OwnCheckpoints(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	writer, err := Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var writes atomic.Int64
	for i := 0; i < 8; i++ {
		reader, err := OpenRead(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer reader.Close()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if err := reader.ReadTx(ctx, func(r *Reader) error {
					var n int
					err := r.QueryRow(`SELECT count(*) FROM meta`).Scan(&n)
					time.Sleep(2 * time.Millisecond)
					return err
				}); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if err := writer.WriteTx(ctx, func(tx *Tx) error {
				_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES (?, 'v')`, fmt.Sprintf("dense-%d", i))
				return err
			}); err != nil {
				t.Error(err)
				return
			}
			writes.Add(1)
			time.Sleep(time.Millisecond)
		}
	}()
	const cycles = 10
	for i := 0; i < cycles; i++ {
		before := writes.Load()
		waitFor(t, "a write to land before the cycle", func() bool { return writes.Load() > before })
		c, err := owner.Checkpoint(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !c.Restarted || c.FenceTimedOut {
			t.Errorf("cycle %d under dense reads and writes: %+v, want the log restarted with no fence timeout", i, c)
		}
	}
	close(stop)
	wg.Wait()
	if fenceClosed(path) {
		t.Error("the read fence is still closed after the cycles")
	}
}

// Ordinary store readers may spend longer than the old 250 ms fence window on a large
// read. A checkpoint must let such a reader finish without reporting FenceTimedOut.
func TestCheckpointWaitsFor450msStoreReader(t *testing.T) {
	path := cycleStore(t)
	ctx := context.Background()
	owner, err := OwnCheckpoints(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	reader, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	opened := make(chan struct{})
	readDone := make(chan error, 1)
	go func() {
		readDone <- reader.ReadTx(ctx, func(r *Reader) error {
			var n int
			if err := r.QueryRow(`SELECT count(*) FROM meta`).Scan(&n); err != nil {
				return err
			}
			close(opened)
			time.Sleep(450 * time.Millisecond)
			return nil
		})
	}()
	<-opened

	c, err := owner.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-readDone; err != nil {
		t.Fatal(err)
	}
	if !c.Restarted || c.FenceTimedOut {
		t.Fatalf("checkpoint with a 450ms store reader = %+v, want RESTART with no fence timeout", c)
	}
}

// A read left open ends the fence at its bound, not when the read ends: the cycle reports
// FenceTimedOut, reopens the fence, and the reads queued behind it proceed while the open
// read is still open. That is what keeps a defective caller from stalling a loop's heartbeat.
func TestAReadLeftOpenEndsTheFenceAtItsBound(t *testing.T) {
	path := cycleStore(t)
	ctx := context.Background()
	owner, err := OwnCheckpoints(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	stuck, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer stuck.Close()
	opened, release := make(chan struct{}), make(chan struct{})
	stuckDone := make(chan error, 1)
	go func() {
		stuckDone <- stuck.ReadTx(ctx, func(r *Reader) error {
			var n int
			if err := r.QueryRow(`SELECT count(*) FROM meta`).Scan(&n); err != nil {
				return err
			}
			close(opened)
			<-release
			return nil
		})
	}()
	<-opened
	type result struct {
		c   Checkpointed
		err error
	}
	cycle := make(chan result, 1)
	go func() {
		c, err := owner.Checkpoint(ctx)
		cycle <- result{c, err}
	}()
	waitFor(t, "the cycle to close the fence", func() bool { return fenceClosed(path) })
	queued, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer queued.Close()
	queuedDone := make(chan error, 1)
	go func() {
		queuedDone <- queued.ReadTx(ctx, func(r *Reader) error {
			var n int
			return r.QueryRow(`SELECT count(*) FROM meta`).Scan(&n)
		})
	}()
	res := <-cycle
	if res.err != nil {
		t.Fatal(res.err)
	}
	if !res.c.FenceTimedOut {
		t.Errorf("a read left open answered %+v, want FenceTimedOut", res.c)
	}
	if err := <-queuedDone; err != nil {
		t.Errorf("the queued read failed: %v", err)
	}
	select {
	case <-stuckDone:
		t.Fatal("the open read ended before it was released")
	default:
	}
	if fenceClosed(path) {
		t.Error("the read fence is still closed after the cycle")
	}
	close(release)
	if err := <-stuckDone; err != nil {
		t.Fatal(err)
	}
}

// A read begun inside another read's callback on the same goroutine passes the closed
// fence: waiting there would make the outer read wait on itself, and the cycle would wait
// out its whole budget for it.
func TestANestedReadOnTheSameGoroutinePassesAClosedFence(t *testing.T) {
	path := cycleStore(t)
	ctx := context.Background()
	owner, err := OwnCheckpoints(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	outer, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer outer.Close()
	inner, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer inner.Close()
	type result struct {
		c   Checkpointed
		err error
	}
	cycle := make(chan result, 1)
	err = outer.ReadTx(ctx, func(r *Reader) error {
		var n int
		if err := r.QueryRow(`SELECT count(*) FROM meta`).Scan(&n); err != nil {
			return err
		}
		go func() {
			c, err := owner.Checkpoint(ctx)
			cycle <- result{c, err}
		}()
		waitFor(t, "the cycle to close the fence", func() bool { return fenceClosed(path) })
		return inner.ReadTx(ctx, func(r *Reader) error {
			return r.QueryRow(`SELECT count(*) FROM meta`).Scan(&n)
		})
	})
	if err != nil {
		t.Fatalf("the nested read failed: %v", err)
	}
	res := <-cycle
	if res.err != nil {
		t.Fatal(res.err)
	}
	if res.c.FenceTimedOut {
		t.Errorf("the nested read made the cycle time out: %+v", res.c)
	}
}

// holdStuckRead begins a read transaction on its own handle, holds it open with a snapshot,
// and answers the function that ends it. The read's call site is this helper's goroutine.
func holdStuckRead(t *testing.T, path string) (release func()) {
	t.Helper()
	ctx := context.Background()
	r, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	opened, stop, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- r.ReadTx(ctx, func(rd *Reader) error {
			var n int
			if err := rd.QueryRow(`SELECT count(*) FROM meta`).Scan(&n); err != nil {
				return err
			}
			close(opened)
			<-stop
			return nil
		})
	}()
	<-opened
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			if err := <-done; err != nil {
				t.Error(err)
			}
			r.Close()
		})
	}
}

// fiveShortReads begins and ends five top-level read transactions on r.
func fiveShortReads(t *testing.T, r *Store) {
	for i := 0; i < 5; i++ {
		if err := r.ReadTx(context.Background(), func(rd *Reader) error {
			var n int
			return rd.QueryRow(`SELECT count(*) FROM meta`).Scan(&n)
		}); err != nil {
			t.Error(err)
		}
	}
}

// A cycle that misses the restart names the reads in its way: the read left open past the
// fence's budget, by its call site, kind and age, and the reads begun during the cycle, by
// call site and in all (docs/reference/store-checkpoint-restart.md, section 3).
func TestAMissedCycleNamesTheReadsInItsWay(t *testing.T) {
	path := cycleStore(t)
	ctx := context.Background()
	owner, err := OwnCheckpoints(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	short, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer short.Close()
	release := holdStuckRead(t, path)
	defer release()
	afterCheckpoint = func() { fiveShortReads(t, short) }
	defer func() { afterCheckpoint = nil }()
	before := symbolications.Load()
	c, err := owner.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c.Restarted || c.WriterBusy || c.PinBusy || !c.FenceTimedOut {
		t.Fatalf("a read left open answered %+v, want a missed cycle whose fence timed out", c)
	}
	if got := symbolications.Load() - before; got != 1 {
		t.Errorf("the missed cycle resolved call sites %d times, want 1", got)
	}
	if c.ReadStartsTotal != 5 {
		t.Errorf("ReadStartsTotal = %d, want 5", c.ReadStartsTotal)
	}
	startSite := storeFramePrefix + "fiveShortReads (checkpoint_cycle_test.go:"
	if len(c.ReadStarts) != 1 || !strings.HasPrefix(c.ReadStarts[0].Site, startSite) || c.ReadStarts[0].Starts != 5 {
		t.Errorf("ReadStarts = %+v, want five starts at %s...)", c.ReadStarts, startSite)
	}
	openSite := storeFramePrefix + "holdStuckRead.func1 (checkpoint_cycle_test.go:"
	if len(c.OpenReads) != 1 {
		t.Fatalf("OpenReads = %+v, want the one read left open", c.OpenReads)
	}
	o := c.OpenReads[0]
	if !strings.HasPrefix(o.Site, openSite) || o.Kind != "read_tx" || o.Count != 1 || o.MaxAgeMs < checkpointFenceBudget.Milliseconds() {
		t.Errorf("OpenReads[0] = %+v, want one read_tx at %s...) open at least the fence's budget", o, openSite)
	}
}

// A cycle that restarts the log resolves no call sites, however many reads it saw.
func TestARestartedCycleResolvesNoCallSites(t *testing.T) {
	path := cycleStore(t)
	ctx := context.Background()
	owner, err := OwnCheckpoints(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	short, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer short.Close()
	afterCheckpoint = func() { fiveShortReads(t, short) }
	defer func() { afterCheckpoint = nil }()
	before := symbolications.Load()
	c, err := owner.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Restarted {
		t.Fatalf("the cycle answered %+v, want Restarted", c)
	}
	if got := symbolications.Load() - before; got != 0 {
		t.Errorf("the restarted cycle resolved call sites %d times, want 0", got)
	}
	if c.ReadStartsTotal != 0 || c.ReadStarts != nil || c.OpenReads != nil {
		t.Errorf("the restarted cycle recorded reads: total %d, starts %+v, open %+v", c.ReadStartsTotal, c.ReadStarts, c.OpenReads)
	}
}

// A reader slot held by a connection outside this process's store handles (as another
// process holds one) misses the restart with no in-process read to name: the fence did not
// time out and both lists are empty.
func TestAMissedCycleBehindAnExternalReaderNamesNoReads(t *testing.T) {
	path := cycleStore(t)
	ctx := context.Background()
	owner, err := OwnCheckpoints(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	external, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer external.Close()
	conn, err := external.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN`); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(ctx, `ROLLBACK`)
	var n int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM meta`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	c, err := owner.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c.Restarted || c.WriterBusy || c.PinBusy || c.FenceTimedOut {
		t.Fatalf("an external reader answered %+v, want a missed cycle whose fence did not time out", c)
	}
	if c.ReadStartsTotal != 0 || c.ReadStarts == nil || len(c.ReadStarts) != 0 || c.OpenReads == nil || len(c.OpenReads) != 0 {
		t.Errorf("the cycle named in-process reads: total %d, starts %+v, open %+v", c.ReadStartsTotal, c.ReadStarts, c.OpenReads)
	}
}

// A fresh handle's setup (connecting, pinging, preparing) loads the schema inside a read
// transaction of its own, so it waits at a closed fence like any read: opening a handle is
// not a way past it.
func TestAFreshHandleOpenWaitsAtAClosedFence(t *testing.T) {
	path := cycleStore(t)
	ctx := context.Background()
	f := fenceFor(path)
	budget := checkpointFenceBudget
	if !f.holdAndDrain(ctx, &budget) {
		t.Fatal("the fence did not close on an idle store")
	}
	opened := make(chan error, 1)
	go func() {
		r, err := OpenRead(ctx, path)
		if err == nil {
			err = r.Close()
		}
		opened <- err
	}()
	waitFor(t, "the open to queue at the fence", func() bool {
		return f.waiters() > 0
	})
	select {
	case err := <-opened:
		t.Fatalf("a fresh handle opened through a closed fence (err %v)", err)
	default:
	}
	f.reopen()
	select {
	case err := <-opened:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(hangGuard):
		t.Fatal("the open did not finish after the fence reopened")
	}
}

// Dense loops that open a fresh handle, read, and close it hold reader slots through each
// open's schema load; the fence drains those too, so every cycle still restarts the log.
func TestDenseFreshHandleOpensRestartEveryCycle(t *testing.T) {
	path := cycleStore(t)
	ctx := context.Background()
	owner, err := OwnCheckpoints(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	writer, err := Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var opens atomic.Int64
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				r, err := OpenRead(ctx, path)
				if err != nil {
					t.Error(err)
					return
				}
				err = r.ReadTx(ctx, func(rd *Reader) error {
					var n int
					return rd.QueryRow(`SELECT count(*) FROM meta`).Scan(&n)
				})
				if cerr := r.Close(); err == nil {
					err = cerr
				}
				if err != nil {
					t.Error(err)
					return
				}
				opens.Add(1)
			}
		}()
	}
	for i := 0; i < 5; i++ {
		growLog(t, writer, fmt.Sprintf("fresh-%d", i), CheckpointFrames)
		before := opens.Load()
		waitFor(t, "an open to finish before the cycle", func() bool { return opens.Load() > before })
		c, err := owner.Checkpoint(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !c.Restarted || c.FenceTimedOut {
			t.Errorf("cycle %d under dense fresh opens: %+v, want the log restarted with no fence timeout", i, c)
		}
	}
	close(stop)
	wg.Wait()
	if fenceClosed(path) {
		t.Error("the read fence is still closed after the cycles")
	}
}
