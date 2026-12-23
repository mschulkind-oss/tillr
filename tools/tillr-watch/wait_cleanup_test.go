package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// A quiet timeout must survive a competing write lock that outlasts the waiter's
// cleanup budget: the waiting marker cannot be cleared, but the result is still the
// honest timeout, with the cleanup failure named on stderr.
func TestWatchWaitQuietTimeoutSurvivesCleanupLockExpiry(t *testing.T) {
	s, rules := fixture(t, false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ticks := make(chan time.Time)
	deadline := make(chan time.Time, 1)
	idle := make(chan struct{}, 4)

	holderDB, err := sql.Open("sqlite", s.Path()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer holderDB.Close()
	holderConn, err := holderDB.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holderConn.Close()

	hooks := &waitTestHooks{
		deadline: deadline,
		openOpts: []store.OpenOption{store.WithBusyTimeout(20 * time.Millisecond)},
		onIdle: func(bool) {
			select {
			case idle <- struct{}{}:
			default:
			}
		},
	}

	var code int
	var out, stderr bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		code = runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--no-notify"}, &out, &stderr, ticks, hooks)
	}()

	select {
	case <-idle:
	case <-done:
		t.Fatalf("wait exited before becoming idle: code=%d out=%q stderr=%q", code, out.String(), stderr.String())
	case <-time.After(hangGuard):
		t.Fatal("wait did not reach initial idle")
	}

	// Hold the write lock across the quiet timeout and the whole cleanup budget.
	if _, err := holderConn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	released := false
	defer func() {
		if !released {
			_, _ = holderConn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()
	deadline <- time.Now()

	select {
	case <-done:
	case <-time.After(hangGuard):
		t.Fatal("wait did not finish after quiet timeout")
	}
	if _, err := holderConn.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	released = true

	if code != record.ExitNegative {
		t.Fatalf("quiet timeout under held lock: code=%d, want %d; out=%q stderr=%q", code, record.ExitNegative, out.String(), stderr.String())
	}
	if !strings.Contains(out.String(), "tillr watch: timed out with no pending notices") {
		t.Fatalf("quiet timeout result lost: out=%q", out.String())
	}
	msg := stderr.String()
	if !strings.Contains(msg, "could not clear the waiting marker") || !strings.Contains(msg, "result unchanged") {
		t.Fatalf("cleanup failure not diagnosed on stderr: %q", msg)
	}
	if strings.Contains(msg, "waiter stopped on store error") || strings.Contains(out.String(), "waiter stopped") {
		t.Fatalf("cleanup budget misreported as store failure: stderr=%q out=%q", msg, out.String())
	}
}

// The cleanup classifier keeps honest results and reports only real store failures.
func TestEndWaitCleanupResultPrecedence(t *testing.T) {
	budget := fmt.Errorf("store: beginning the write transaction: %w", context.DeadlineExceeded)
	busy := fmt.Errorf("store: beginning the write transaction: %w", errBusyForTest{})
	realErr := errors.New("store: committing the write transaction: disk I/O error")
	storeErr := errors.New("prior store failure")

	cases := []struct {
		name      string
		code      int
		resultErr error
		cleanup   error
		wantCode  int
		wantErr   bool
		wantDiag  bool
	}{
		{"delivered notices keep success on budget expiry", 0, nil, budget, 0, false, true},
		{"quiet timeout keeps its code on budget expiry", record.ExitNegative, nil, budget, record.ExitNegative, false, true},
		{"quiet timeout keeps its code on busy lock", record.ExitNegative, nil, busy, record.ExitNegative, false, true},
		{"delivered notices keep success on busy lock", 0, nil, busy, 0, false, true},
		{"genuine store failure is still a store error", record.ExitNegative, nil, realErr, waitStoreErrorCode, true, false},
		{"genuine store failure after notices is a store error", 0, nil, realErr, waitStoreErrorCode, true, false},
		{"earlier error is never replaced", waitStoreErrorCode, storeErr, budget, waitStoreErrorCode, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			code, err := endWaitCleanupResult(tc.code, tc.resultErr, tc.cleanup, &stderr)
			if code != tc.wantCode {
				t.Fatalf("code=%d, want %d (stderr=%q)", code, tc.wantCode, stderr.String())
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v, want error=%t", err, tc.wantErr)
			}
			if tc.resultErr != nil && !errors.Is(err, tc.resultErr) {
				t.Fatalf("earlier error replaced: %v", err)
			}
			if tc.wantErr && tc.resultErr == nil && !errors.Is(err, tc.cleanup) {
				t.Fatalf("store error does not wrap cleanup cause: %v", err)
			}
			if got := stderr.Len() > 0; got != tc.wantDiag {
				t.Fatalf("diagnostic=%t, want %t: %q", got, tc.wantDiag, stderr.String())
			}
			if tc.wantDiag {
				msg := stderr.String()
				if !strings.Contains(msg, tc.cleanup.Error()) {
					t.Fatalf("diagnostic omits the underlying error: %q", msg)
				}
				if named := strings.Contains(msg, "write lock"); named != store.IsBusy(tc.cleanup) {
					t.Fatalf("lock named=%t for cleanup %v: %q", named, tc.cleanup, msg)
				}
			}
		})
	}
}

// errBusyForTest satisfies store.IsBusy's SQLite code interface with SQLITE_BUSY.
type errBusyForTest struct{}

func (errBusyForTest) Error() string { return "database is locked (5)" }
func (errBusyForTest) Code() int     { return 5 }
