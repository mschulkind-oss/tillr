package main

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// assertWALTruncates proves no SQLite ReadTx snapshot is currently open on storePath
// by writing a row in WAL mode and verifying PRAGMA wal_checkpoint(TRUNCATE) reports
// busy == 0 and that a concurrent ReadTx on srv.store acquires the reader without blocking.
func assertWALTruncates(t *testing.T, srv *server, storePath string) {
	t.Helper()
	wdb, err := sql.Open("sqlite", storePath)
	if err != nil {
		t.Fatalf("open writer db: %v", err)
	}
	defer wdb.Close()
	if _, err := wdb.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatalf("enable WAL: %v", err)
	}
	if _, err := wdb.Exec(`CREATE TABLE IF NOT EXISTS _wal_probe(id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("create probe table: %v", err)
	}
	if _, err := wdb.Exec(`INSERT INTO _wal_probe DEFAULT VALUES`); err != nil {
		t.Fatalf("insert probe row: %v", err)
	}
	var busy, logFrames, checkpointed int
	if err := wdb.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed); err != nil {
		t.Fatalf("wal_checkpoint(TRUNCATE): %v", err)
	}
	if busy != 0 {
		t.Fatalf("wal_checkpoint(TRUNCATE) reported busy=%d (log=%d checkpointed=%d): a ReadTx is still pinning the WAL", busy, logFrames, checkpointed)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := srv.store.ReadTx(ctx, func(r *store.Reader) error {
		_, err := r.EventHeadSeq()
		return err
	}); err != nil {
		t.Fatalf("concurrent ReadTx blocked while external work was running: %v", err)
	}
}

func TestServeReadDoesNotHoldReadTxDuringGitFreshness(t *testing.T) {
	h := newServeHarness(t)
	h.srv.build = buildStamp{Revision: "abc123"}

	inGit := make(chan struct{})
	releaseGit := make(chan struct{})
	called := false
	h.srv.checkout = &checkoutWatch{
		root: h.dir,
		now:  time.Now,
		git: func(root string, args ...string) (string, int) {
			if !called {
				called = true
				close(inGit)
				<-releaseGit
			}
			return "abc123\n", 0
		},
	}

	done := make(chan int, 1)
	go func() {
		status, _, _ := h.get("/api/v1/snapshot")
		done <- status
	}()

	select {
	case <-inGit:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for checkout freshness git call")
	}
	assertWALTruncates(t, h.srv, h.store)
	close(releaseGit)

	select {
	case status := <-done:
		if status != http.StatusOK {
			t.Fatalf("snapshot status = %d, want 200", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for snapshot response")
	}
}

func TestGetPostClosesReadTxBeforePostFnRuns(t *testing.T) {
	h := newServeHarness(t)
	inPost := make(chan struct{})
	releasePost := make(chan struct{})

	handler := h.srv.getPost(
		func(r *store.Reader, req *http.Request) (any, *apiFailure) {
			head, err := r.EventHeadSeq()
			if err != nil {
				return nil, unreadable(err)
			}
			return head, nil
		},
		func(raw any, req *http.Request) (any, *apiFailure) {
			close(inPost)
			<-releasePost
			return map[string]any{"head": raw}, nil
		},
	)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler(rec, req)
	}()

	select {
	case <-inPost:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for postFn")
	}
	assertWALTruncates(t, h.srv, h.store)
	close(releasePost)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for getPost handler")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("getPost status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func TestTraceAndSlowRoutesDoNotHoldReadTxDuringSubprocess(t *testing.T) {
	h := newServeHarness(t)
	h.exec(`INSERT OR IGNORE INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, event_seq)
		VALUES('run-tx-probe', 'item-seed-01', 'lane-1', 'pi', 'finished', 1000, 2000, 1)`)

	for _, tc := range []struct {
		name  string
		path  string
		setup func(inSub, release chan struct{})
	}{
		{
			name: "slow",
			path: "/api/v1/runs/run-tx-probe/slow",
			setup: func(inSub, release chan struct{}) {
				h.srv.obs.trace = &traceReader{
					state: "present",
					bin:   "fake-trace",
					loadSlow: func(runID string) ([]byte, error) {
						close(inSub)
						<-release
						return []byte(`{"run":"run-tx-probe","spans":[]}`), nil
					},
				}
			},
		},
		{
			name: "timeline",
			path: "/api/v1/runs/run-tx-probe/timeline",
			setup: func(inSub, release chan struct{}) {
				h.srv.obs.trace = &traceReader{
					state: "present",
					bin:   "fake-trace",
					load: func(runID string) ([]byte, error) {
						close(inSub)
						<-release
						return []byte(`{"record_version":1,"kind":"trace.run","payload":{"spans":[]}}`), nil
					},
				}
			},
		},
		{
			name: "trace",
			path: "/api/v1/runs/run-tx-probe/trace",
			setup: func(inSub, release chan struct{}) {
				h.srv.obs.trace = &traceReader{
					state: "present",
					bin:   "fake-trace",
					load: func(runID string) ([]byte, error) {
						close(inSub)
						<-release
						return []byte(`{"record_version":1,"kind":"trace.run","payload":{"spans":[]}}`), nil
					},
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inSub := make(chan struct{})
			release := make(chan struct{})
			tc.setup(inSub, release)

			done := make(chan int, 1)
			go func() {
				status, _, _ := h.get(tc.path)
				done <- status
			}()

			select {
			case <-inSub:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for %s subprocess hook", tc.name)
			}
			assertWALTruncates(t, h.srv, h.store)
			close(release)

			select {
			case status := <-done:
				if status != http.StatusOK {
					t.Fatalf("%s status = %d, want 200", tc.path, status)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for %s response", tc.path)
			}
		})
	}
}

func TestRefactoredGitRoutesServeCleanlyOnGitCheckout(t *testing.T) {
	h := newServeHarness(t)
	runGitCmd := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", h.dir, "-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGitCmd("init", "-q")
	runGitCmd("commit", "--allow-empty", "-m", "init")

	for _, path := range []string{
		"/api/v1/snapshot",
		"/api/v1/control-room",
		"/api/v1/disabled-tests",
		"/api/v1/waiting",
		"/api/v1/running-work",
		"/api/v1/items/item-seed-02",
	} {
		status, _, body := h.get(path)
		if status != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, status, body)
		}
	}
	assertWALTruncates(t, h.srv, h.store)
}
