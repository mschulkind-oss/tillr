package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestIsRetryableWriteErr(t *testing.T) {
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
		{"sqlite locked 6", codedErr{"database table is locked (6)", 6}, true},
		{"sqlite locked extended", codedErr{"database table is locked (262)", 6 | (1 << 8)}, true},
		{"sqlite locking protocol 15", fmt.Errorf("wrapped: %w", codedErr{"locking protocol (15)", 15}), true},
	}
	for _, tc := range cases {
		if got := isRetryableWriteErr(tc.err); got != tc.want {
			t.Errorf("%s: isRetryableWriteErr(%v) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
}

func TestWriteTxRetriesBusyReturnedFromTransactionBody(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "body-retry.db")
	s, err := Open(ctx, path, true, WithPrivateConnections())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	calls := 0
	err = s.WriteTx(ctx, func(tx *Tx) error {
		calls++
		if calls == 1 {
			return codedErr{"database is locked (5)", 5}
		}
		_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('body-retried', 'ok')`)
		return err
	})
	if err != nil {
		t.Fatalf("WriteTx did not retry SQLITE_BUSY from its transaction body: %v", err)
	}
	if calls != 2 {
		t.Fatalf("transaction body calls = %d, want 2", calls)
	}

	var got string
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key = 'body-retried'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "ok" {
		t.Fatalf("meta['body-retried'] = %q, want ok", got)
	}
}

func TestWriteTxRetriesTransientBusyLock(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "retry.db")
	s, err := Open(ctx, path, true, WithBusyTimeout(10*time.Millisecond), WithPrivateConnections())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Hold an external write lock longer than SQLite's 10ms busy_timeout so the first
	// BeginTx fails with SQLITE_BUSY and WriteTx must retry with backoff to succeed.
	release := holdWriteLock(t, path)
	go func() {
		time.Sleep(80 * time.Millisecond)
		release()
	}()

	err = s.WriteTx(ctx, func(tx *Tx) error {
		_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('retried', 'ok')`)
		return err
	})
	if err != nil {
		t.Fatalf("WriteTx failed under transient lock contention: %v", err)
	}

	var got string
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key = 'retried'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "ok" {
		t.Fatalf("meta['retried'] = %q, want %q", got, "ok")
	}
}

func TestWriteTxBoundedRetryFailsOnPersistentLock(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "persistent.db")
	s, err := Open(ctx, path, true, WithBusyTimeout(10*time.Millisecond), WithPrivateConnections())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	release := holdWriteLock(t, path)
	defer release()

	err = s.WriteTx(ctx, func(tx *Tx) error {
		_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('never', '1')`)
		return err
	})
	if !IsBusy(err) {
		t.Fatalf("WriteTx under persistent lock = %v, want SQLITE_BUSY", err)
	}
}

func TestWriteTxRetryRespectsContextCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()

	path := filepath.Join(t.TempDir(), "cancel.db")
	s, err := Open(context.Background(), path, true, WithBusyTimeout(10*time.Millisecond), WithPrivateConnections())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	release := holdWriteLock(t, path)
	defer release()

	err = s.WriteTx(ctx, func(tx *Tx) error {
		_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('never', '1')`)
		return err
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WriteTx with cancelled context = %v, want context.DeadlineExceeded", err)
	}
}

func TestWriteTxConcurrentWritersResilience(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "concurrent.db")
	initStore, err := Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := initStore.Close(); err != nil {
		t.Fatal(err)
	}

	const (
		writers     = 6
		writesPerGo = 8
	)
	var wg sync.WaitGroup
	errCh := make(chan error, writers*writesPerGo)

	// Add an independent external SQLite writer that periodically takes short write
	// locks outside the in-process writeQueue so SQLite busy_timeout and retry backoff
	// are exercised alongside concurrent store handles.
	extDB, err := sql.Open("sqlite", dsn(path, false, DefaultBusyTimeout))
	if err != nil {
		t.Fatal(err)
	}
	defer extDB.Close()
	extDB.SetMaxOpenConns(1)

	stopExt := make(chan struct{})
	extDone := make(chan struct{})
	go func() {
		defer close(extDone)
		for i := 0; ; i++ {
			select {
			case <-stopExt:
				return
			default:
			}
			tx, err := extDB.BeginTx(ctx, nil)
			if err != nil {
				errCh <- fmt.Errorf("external begin %d: %w", i, err)
				return
			}
			key := fmt.Sprintf("ext-%d", i)
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO meta (key, value) VALUES (?, '1')`, key); err != nil {
				tx.Rollback()
				errCh <- fmt.Errorf("external exec %d: %w", i, err)
				return
			}
			time.Sleep(2 * time.Millisecond)
			if err := tx.Commit(); err != nil {
				errCh <- fmt.Errorf("external commit %d: %w", i, err)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			h, err := Open(ctx, path, false, WithPrivateConnections())
			if err != nil {
				errCh <- fmt.Errorf("writer %d open: %w", id, err)
				return
			}
			defer h.Close()
			for j := 0; j < writesPerGo; j++ {
				key := fmt.Sprintf("w-%d-%d", id, j)
				if err := h.WriteTx(ctx, func(tx *Tx) error {
					_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES (?, 'ok')`, key)
					return err
				}); err != nil {
					errCh <- fmt.Errorf("writer %d write %d: %w", id, j, err)
					return
				}
			}
		}(w)
	}

	wg.Wait()
	close(stopExt)
	<-extDone
	close(errCh)

	for err := range errCh {
		t.Error(err)
	}

	check, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	var count int
	if err := check.db.QueryRow(`SELECT COUNT(*) FROM meta WHERE key LIKE 'w-%'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if want := writers * writesPerGo; count != want {
		t.Fatalf("committed writer rows = %d, want %d", count, want)
	}
}
